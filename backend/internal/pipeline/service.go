package pipeline

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"sync"
	"time"

	"oob-m1/internal/asset"
	"oob-m1/internal/audit"
	"oob-m1/internal/ipmi"
	"oob-m1/internal/redfish"
)

// 审计 op 枚举（与 audit_logs.ck_audit_op 约束一致；由 M5 扩展的 5 个 pipeline_* 值）。
const (
	opCreate = "pipeline_create"
	opUpdate = "pipeline_update"
	opRetry  = "pipeline_retry"
	opSkip   = "pipeline_skip"
	opCancel = "pipeline_cancel"
)

// 任务（job）状态。
const (
	StatusQueued      = "queued"
	StatusRunning     = "running"
	StatusCompleted   = "completed"
	StatusCanceled    = "canceled"
	StatusInterrupted = "interrupted"
)

// 单条资产项（item）阶段：待处理 → 运行中 → 成功 | 失败 | 跳过 | 已取消。
const (
	ItemPending   = "待处理"
	ItemRunning   = "运行中"
	ItemOK        = "成功"
	ItemFailed    = "失败"
	ItemSkipped   = "跳过"
	ItemCancelled = "已取消"
)

// closeTimeout 是 Close() 等待所有 worker 退出的有界上限，避免关闭挂死。
const closeTimeout = 5 * time.Second

// 任务级重试 / 跳过的错误边界；web 层据此映射冻结文案码（T-93 / T-94 / T-98）。
var (
	// ErrJobNotFound 表示批量任务不存在（映射 T-93）。
	ErrJobNotFound = errors.New("pipeline: job not found")
	// ErrJobTerminal 表示任务已取消，取消后不可再重试 / 跳过（映射 T-94）。
	ErrJobTerminal = errors.New("pipeline: job already terminal")
	// ErrNoFailedItems 表示当前没有可处理的失败项，或上一次重试仍在执行中（映射 T-98）。
	ErrNoFailedItems = errors.New("pipeline: no failed items")
	// ErrJobFinished 表示任务已到达终态（完成 / 已取消 / 中断），无需也无法再取消（映射 T-106）。
	ErrJobFinished = errors.New("pipeline: job already finished")
)

// ItemSpec 是单个资产项的执行规格（不含任何凭据 / 密文）。
type ItemSpec struct {
	AssetID int64
	Action  string
}

// RunResult 是 ItemRunner 单次执行的脱敏结果。
type RunResult struct {
	OK        bool
	Stage     string // 成功时建议落到 ItemOK；其余情况由编排侧按 OK 决定
	ErrorCode string // 仅承载模板化业务码（T-xx），不含输入值
	Detail    string // 系统生成状态文本，绝不含密文 / 口令
}

// ItemRunner 是单条资产项的执行器（可注入；默认实现见 NewDefaultRunner）。
type ItemRunner interface {
	RunItem(ctx context.Context, spec ItemSpec) RunResult
}

// PipelineSpec 是批量任务创建规格。
type PipelineSpec struct {
	Action   string
	AssetIDs []int64
	Note     string
}

// PipelineItem 是单条资产项的可观测状态（绝不暴露 bmc_ip / 口令 / 密文）。
type PipelineItem struct {
	AssetID    int64
	Stage      string
	Attempts   int
	LastError  string
	LastDetail string
	UpdatedAt  string
}

// PipelineView 是批量任务的可观测视图（只读，绝不暴露凭据）。
type PipelineView struct {
	ID        string
	Action    string
	Status    string // queued|running|completed|canceled|interrupted
	Items     []PipelineItem
	CreatedAt string
	UpdatedAt string
	Retry     RetryPolicy
	Note      string
}

// FailedCount 返回处于失败终态的资产项数（只读计数，供批量任务列表）
func (v PipelineView) FailedCount() int {
	n := 0
	for _, it := range v.Items {
		if it.Stage == ItemFailed {
			n++
		}
	}
	return n
}

// itemState 是进程内单条资产项的瞬时状态。
type itemState struct {
	AssetID    int64
	Stage      string
	Attempts   int
	LastError  string
	LastDetail string
	CreatedAt  time.Time
	UpdatedAt  time.Time
}

// job 是进程内批量任务的瞬时状态（不落库，重启即丢失）。
type job struct {
	ID        string
	numID     int64 // 与审计 target_id 对齐的数字 id
	Action    string
	Status    string
	Note      string
	Retry     RetryPolicy
	CreatedAt time.Time
	UpdatedAt time.Time

	Items map[int64]*itemState
	Order []int64 // 保序的 asset id 列表，稳定输出

	// active 标记该任务是否仍有 fan-out 控制器在执行（含任务级重试的下发）。
	// 由 s.mu 保护，并用作任务级重试的「幂等闸」：active 期间重复重试直接拒绝，
	// 保证同一批失败项绝不会被二次入队。
	active bool

	cancel     chan struct{}
	cancelOnce sync.Once
}

// Service 是批量编排的核心：创建任务、fan-out 执行、取消、审计旁路、优雅关闭。
type Service struct {
	db     *sql.DB
	cfg    PipelineConfig
	sink   *audit.Sink
	runner ItemRunner

	// 默认 runner 依赖（仅在 runner==nil 时构造 NewDefaultRunner 使用）。
	svc     *asset.Service
	ipmiSvc *ipmi.Service
	rfSvc   *redfish.Service

	mu     sync.Mutex // 保护 jobs / seq / closed
	jobs   map[string]*job
	seq    uint64
	closed bool

	// 审计 actor。默认值保持与「未启用认证」时一致的语义；
	// 控制台启用认证后由 SetActor 改写为真实身份，避免审计里出现假主体。
	actorType string
	actorID   string

	done      chan struct{}
	closeOnce sync.Once

	wg sync.WaitGroup
}

// NewService 构造批量编排服务。
// 若 runner 为 nil，则按传入的 db/svc/ipmi/redfish 构造默认 runner。
// 调用方保证 db 已打开；sink 可为 nil（审计旁路自动降级）。
func NewService(db *sql.DB, svc *asset.Service, ipmiSvc *ipmi.Service, redfishSvc *redfish.Service, cfg PipelineConfig, sink *audit.Sink) *Service {
	// 归一化（与 LoadPipelineConfig 互补，保证任意来源的 cfg 都合法）。
	if cfg.MaxConcurrency < 1 {
		cfg.MaxConcurrency = defaultMaxConcurrency
	}
	if cfg.Retry.Backoff < 0 {
		cfg.Retry.Backoff = 0
	}
	if cfg.Retry.MaxRetries < 0 {
		cfg.Retry.MaxRetries = 0
	}

	runner := ItemRunner(nil)
	if runner == nil {
		runner = NewDefaultRunner(db, svc, ipmiSvc, redfishSvc)
	}

	return &Service{
		db:      db,
		cfg:     cfg,
		sink:    sink,
		runner:  runner,
		svc:     svc,
		ipmiSvc: ipmiSvc,
		rfSvc:   redfishSvc,
		jobs:    make(map[string]*job),
		done:    make(chan struct{}),
	}
}

// SetRunner 覆盖执行器（供测试注入 fake runner；生产路径不调用）。
// 必须在 CreateJob 之前调用（单线程初始化期），避免并发读写 runner。
func (s *Service) SetRunner(r ItemRunner) {
	if r != nil {
		s.runner = r
	}
}

// CreateJob 创建批量任务并立即返回初始视图（状态 queued→running），
// 实际 fan-out 在后台 goroutine 中执行。无 asset id 时返回错误。
func (s *Service) CreateJob(spec PipelineSpec) (PipelineView, error) {
	if len(spec.AssetIDs) == 0 {
		return PipelineView{}, errors.New("pipeline: at least one asset id required")
	}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return PipelineView{}, errors.New("pipeline: service closed")
	}
	s.seq++
	id := strconv.FormatUint(s.seq, 10)
	now := time.Now().UTC()
	j := &job{
		ID:        id,
		numID:     int64(s.seq),
		Action:    spec.Action,
		Status:    StatusQueued,
		Note:      spec.Note,
		Retry:     s.cfg.Retry,
		CreatedAt: now,
		UpdatedAt: now,
		Items:     make(map[int64]*itemState, len(spec.AssetIDs)),
		Order:     make([]int64, 0, len(spec.AssetIDs)),
		cancel:    make(chan struct{}),
	}
	for _, aid := range spec.AssetIDs {
		j.Order = append(j.Order, aid)
		j.Items[aid] = &itemState{
			AssetID:   aid,
			Stage:     ItemPending,
			CreatedAt: now,
			UpdatedAt: now,
		}
	}
	s.jobs[id] = j
	s.wg.Add(1) // 与 Close 的 wg.Wait 经 s.mu 互斥，保证 Add 先于 Wait 的有序性。
	s.mu.Unlock()

	// 旁路审计：任务创建（仅系统生成状态文本，无凭据）。
	s.emit(opCreate, j.numID, "ok", "",
		fmt.Sprintf("batch job created (action=%s, assets=%d)", spec.Action, len(spec.AssetIDs)))

	go s.runJob(j)
	return s.toView(j), nil
}

// runJob 是单任务的 fan-out 控制器：对全部资产项有界并发执行，全部结束后收尾。
func (s *Service) runJob(j *job) {
	defer s.wg.Done()
	s.runItems(j, j.Order)
}

// runItems 是对「给定资产项集合」执行的 fan-out 控制器（E-87 重试复用同一实现，
// 只把入参换成失败项子集，绝不重写执行逻辑）：
// 有界并发启动各资产项，全部结束后收尾。
func (s *Service) runItems(j *job, ids []int64) {
	// 必须持锁读写 j.Status：CancelJob / ListJobs / JobDetail 并发访问同一字段。
	// 且仅当仍处于 queued 时才置 running —— 否则会覆盖「CreateJob 后立刻 CancelJob」
	// 已写入的 canceled，导致 finishJob 误把已取消任务判为 completed。
	// active 标记在此置位并在收尾后清除：RetryFailed 用它关闭「判定—入队」竞态窗口。
	s.mu.Lock()
	if j.Status == StatusQueued {
		s.setJobStatusLocked(j, StatusRunning)
	}
	j.active = true
	s.mu.Unlock()

	sem := make(chan struct{}, s.cfg.MaxConcurrency)
	var iwg sync.WaitGroup
	for _, aid := range ids {
		// 取消已触发：剩余未启动项直接标记取消，不再派发。
		if s.isCancelled(j) {
			s.setItemStage(j, aid, ItemCancelled, 0, "canceled", "job cancelled")
			continue
		}
		iwg.Add(1)
		// 占用并发槽；取消触发时不再阻塞，直接标记取消。
		select {
		case sem <- struct{}{}:
		case <-j.cancel:
			s.setItemStage(j, aid, ItemCancelled, 0, "canceled", "job cancelled")
			iwg.Done()
			continue
		}
		go func(aid int64) {
			defer iwg.Done()
			defer func() { <-sem }()
			s.runItem(j, aid)
		}(aid)
	}
	iwg.Wait()
	s.finishJob(j)

	// 收尾完成后才清除 active：保证 finishJob 期间到达的重复重试仍被幂等闸拦下。
	s.mu.Lock()
	j.active = false
	s.mu.Unlock()
}

// runItem 是单条资产项的执行状态机：运行 → 成功 | 失败(可重试) | 取消。
func (s *Service) runItem(j *job, aid int64) {
	ctx := s.itemCtx(j)
	calls := 0
	retries := 0
	for {
		// 进入下一轮前先检查取消（覆盖「从未启动运行」与「重试间隙」两种情况）。
		if s.isCancelled(j) {
			s.setItemStage(j, aid, ItemCancelled, calls, "canceled", "job cancelled")
			return
		}
		calls++
		s.setItemStage(j, aid, ItemRunning, calls, "", "")

		res := s.runner.RunItem(ctx, ItemSpec{AssetID: aid, Action: j.Action})
		if res.OK {
			stage := res.Stage
			if stage == "" {
				stage = ItemOK
			}
			s.setItemStage(j, aid, stage, calls, "", res.Detail)
			return
		}

		// 执行失败：若本任务已被取消，则归并为取消而非失败。
		if s.isCancelled(j) {
			s.setItemStage(j, aid, ItemCancelled, calls, "canceled", "job cancelled")
			return
		}

		// 逐项重试（仅当开启 PerItem 且未达上限）。
		if s.cfg.Retry.PerItem && retries < s.cfg.Retry.MaxRetries {
			retries++
			s.emit(opRetry, j.numID, "ok", "",
				fmt.Sprintf("item retry (asset=%d, attempt=%d)", aid, calls+1))
			select {
			case <-time.After(s.cfg.Retry.Backoff):
			case <-j.cancel:
				s.setItemStage(j, aid, ItemCancelled, calls, "canceled", "job cancelled")
				return
			case <-s.done:
				s.setItemStage(j, aid, ItemCancelled, calls, "shutdown", "service closing")
				return
			}
			continue
		}

		// 终态失败。
		s.setItemStage(j, aid, ItemFailed, calls, res.ErrorCode, res.Detail)
		return
	}
}

// finishJob 在所有项结束后收尾：已取消的任务保持 canceled，否则置 completed。
func (s *Service) finishJob(j *job) {
	s.mu.Lock()
	// 取消信号是权威：即使 runJob 曾在 CancelJob 之前把状态置为 running，
	// 只要 j.cancel 已关闭或状态已是 canceled，终态必须归并为 canceled，
	// 绝不误写 completed / 绝不误发 ok final 审计事件。
	if s.isCancelled(j) || j.Status == StatusCanceled {
		j.Status = StatusCanceled
		j.UpdatedAt = time.Now().UTC()
		s.mu.Unlock()
		return
	}
	j.Status = StatusCompleted
	j.UpdatedAt = time.Now().UTC()
	s.mu.Unlock()
	// 旁路审计：任务完成（ok final，供 RebuildFromAudit 判定终态）。
	s.emit(opUpdate, j.numID, "ok", "",
		fmt.Sprintf("batch job completed (action=%s)", j.Action))
}

// ListJobs 返回全部任务视图（按 id 升序，稳定输出）。
func (s *Service) ListJobs() []PipelineView {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]PipelineView, 0, len(s.jobs))
	for _, j := range s.jobs {
		out = append(out, s.toViewLocked(j))
	}
	sortViewsByID(out)
	return out
}

// JobDetail 返回单任务详情；不存在返回 (zero, false)。
func (s *Service) JobDetail(id string) (PipelineView, bool) {
	s.mu.Lock()
	j, ok := s.jobs[id]
	s.mu.Unlock()
	if !ok {
		return PipelineView{}, false
	}
	return s.toView(j), true
}

// CancelJob 取消任务：标记任务 canceled，并把所有非终态项置为已取消；
// 正在运行的 worker 通过 j.cancel / ctx 取消观察并提前退出。
// 终态任务（完成 / 已取消 / 中断）直接返回 ErrJobFinished，不再触发取消信号、
// 也不回成功 Toast（F-13）。
func (s *Service) CancelJob(id string) error {
	s.mu.Lock()
	j, ok := s.jobs[id]
	s.mu.Unlock()
	if !ok {
		return fmt.Errorf("pipeline: job %s not found", id)
	}

	s.mu.Lock()
	terminal := isTerminalJobStatus(j.Status)
	s.mu.Unlock()
	if terminal {
		return ErrJobFinished
	}

	j.cancelOnce.Do(func() { close(j.cancel) })

	s.mu.Lock()
	if j.Status != StatusCompleted {
		j.Status = StatusCanceled
		j.UpdatedAt = time.Now().UTC()
	}
	for _, aid := range j.Order {
		it := j.Items[aid]
		if it == nil || !isTerminalStage(it.Stage) {
			s.setItemStageLocked(j, aid, ItemCancelled, attemptsOf(it), "canceled", "job cancelled")
		}
	}
	s.mu.Unlock()

	s.emit(opCancel, j.numID, "ok", "",
		fmt.Sprintf("batch job cancelled (action=%s)", j.Action))
	return nil
}

// RetryFailed 是任务级重试（E-87）：只把「阶段为失败」的资产项重置为待处理并重新
// fan-out，成功 / 跳过 / 进行中的项一律不动（复用 runItems / runItem / setItemStage*，
// 执行逻辑唯一）。
//
// 错误边界（web 层据此映射冻结文案码）：
//   - 任务不存在 → ErrJobNotFound（T-93）；
//   - 任务已取消 → ErrJobTerminal（T-94）—— cancel channel 已关闭且不可复用，
//     任何「复活」都会在第一次取消检查时被判为已取消，故直接拒绝；
//   - 仍有 fan-out 在执行（含上一次重试尚未收尾）→ ErrNoFailedItems（T-98）；
//   - 无失败项 → ErrNoFailedItems（T-98）。
//
// 幂等实现选型：采用 job 内 in-flight 标记（job.active，持 s.mu 读写），而不是纯状态
// 判定。原因是 job.Status 在「全部项跑完」后即为 completed，无法区分「刚刚跑完」与
// 「重试已下发」两种情形，纯状态判定存在「判定—入队」竞态窗口；标记位在持锁区间内
// 完成「判定 + 置位 + 重置失败项 + wg.Add」，可保证重复提交绝不二次入队。
// 幂等窗口覆盖一次重试下发的全过程；重试收尾后若再次出现失败项，属新的一次人工决策，
// 允许再次重试。
func (s *Service) RetryFailed(id string) error {
	s.mu.Lock()
	j, ok := s.jobs[id]
	if !ok {
		s.mu.Unlock()
		return ErrJobNotFound
	}
	if j.Status == StatusCanceled {
		s.mu.Unlock()
		return ErrJobTerminal
	}
	if j.active {
		s.mu.Unlock()
		return ErrNoFailedItems
	}
	// 服务已进入关闭流程：绝不在此后再派发 goroutine（否则 wg.Wait 已返回，无法被回收）。
	if s.closed {
		s.mu.Unlock()
		return ErrNoFailedItems
	}
	failed := failedAssetIDsLocked(j)
	if len(failed) == 0 {
		s.mu.Unlock()
		return ErrNoFailedItems
	}
	now := time.Now().UTC()
	for _, aid := range failed {
		it := j.Items[aid]
		it.Stage = ItemPending
		it.LastError = ""
		it.LastDetail = ""
		it.UpdatedAt = now
	}
	j.active = true                        // 幂等闸：先置位再入队
	s.setJobStatusLocked(j, StatusRunning) // 已完成 / 待执行的任务重新进入执行中
	s.wg.Add(1)                            // 与 Close 的 wg.Wait 经 s.mu 互斥（同 CreateJob）
	action := j.Action
	numID := j.numID
	s.mu.Unlock()

	s.emit(opRetry, numID, "ok", "",
		fmt.Sprintf("batch job retry dispatched (action=%s, failed=%d)", action, len(failed)))

	go func() {
		defer s.wg.Done()
		s.runItems(j, failed)
	}()
	return nil
}

// SkipFailed 是任务级跳过（E-88）：把「阶段为失败」的资产项置为跳过，并把该批次推进
// 到终态（当且仅当已无待处理 / 运行中的项）。非失败项一律不动。
//
// 错误边界与 RetryFailed 一致：任务不存在 → ErrJobNotFound；已取消 → ErrJobTerminal；
// 无失败项 → ErrNoFailedItems（同时覆盖重复提交：第一次跳过已把失败项转为跳过）。
func (s *Service) SkipFailed(id string) error {
	s.mu.Lock()
	j, ok := s.jobs[id]
	if !ok {
		s.mu.Unlock()
		return ErrJobNotFound
	}
	if j.Status == StatusCanceled {
		s.mu.Unlock()
		return ErrJobTerminal
	}
	failed := failedAssetIDsLocked(j)
	if len(failed) == 0 {
		s.mu.Unlock()
		return ErrNoFailedItems
	}
	now := time.Now().UTC()
	for _, aid := range failed {
		it := j.Items[aid]
		it.Stage = ItemSkipped
		it.LastError = ""                     // 失败码已随状态转为「跳过」而失去语义
		it.LastDetail = "skipped by operator" // 系统生成状态文本，绝不含输入值 / 凭据
		it.UpdatedAt = now
	}
	j.UpdatedAt = now
	// 推进进度到终态：所有项均已终态时任务归并为已完成（与 finishJob 同口径）。
	// 终态审计事件仍由 fan-out 控制器的 finishJob 发出一条 ok final，避免重复写入。
	if j.Status != StatusCompleted && allItemsTerminalLocked(j) {
		j.Status = StatusCompleted
	}
	action := j.Action
	numID := j.numID
	s.mu.Unlock()

	s.emit(opSkip, numID, "ok", "",
		fmt.Sprintf("batch job failed items skipped (action=%s, skipped=%d)", action, len(failed)))
	return nil
}

// RebuildFromAudit 是重启后（best-effort）的审计旁路重建：
// 扫描 audit_logs 中 target_kind='batch' 的事件，按 target_id 分组；
// 任何「有 pipeline_create 起点但缺少终态事件（pipeline_cancel 或 ok final）」的
// target_id 视为进程退出前中断，返回 status=interrupted 的只读视图。
// 绝不修改 / 删除审计行（audit 为 append-only）。
func (s *Service) RebuildFromAudit() []PipelineView {
	if s.db == nil {
		return []PipelineView{}
	}
	rows, err := s.db.Query(
		"SELECT target_id, op, result FROM audit_logs WHERE target_kind = ? ORDER BY id ASC",
		"batch")
	if err != nil {
		return []PipelineView{}
	}
	defer rows.Close()

	type rec struct{ op, result string }
	groups := map[int64][]rec{}
	for rows.Next() {
		var tid int64
		var op, result string
		if err := rows.Scan(&tid, &op, &result); err != nil {
			return []PipelineView{}
		}
		groups[tid] = append(groups[tid], rec{op, result})
	}

	out := make([]PipelineView, 0)
	for tid, recs := range groups {
		terminal := false
		for _, r := range recs {
			// 终态：显式取消，或 ok final（pipeline_update + result=ok）。
			if r.op == opCancel || (r.op == opUpdate && r.result == "ok") {
				terminal = true
				break
			}
		}
		if terminal {
			continue
		}
		out = append(out, PipelineView{
			ID:        strconv.FormatInt(tid, 10),
			Action:    "",
			Status:    StatusInterrupted,
			Items:     nil,
			CreatedAt: "",
			UpdatedAt: "",
			Retry:     s.cfg.Retry,
			Note:      "reconstructed from audit: batch activity interrupted before completion",
		})
	}
	return out
}

// Close 取消所有运行中的任务并有界等待 worker 退出（幂等）。
func (s *Service) Close() {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		s.closed = true
		for _, j := range s.jobs {
			j.cancelOnce.Do(func() { close(j.cancel) })
		}
		s.mu.Unlock()

		close(s.done)

		done := make(chan struct{})
		go func() { s.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(closeTimeout):
		}
	})
}

// ---- 内部辅助 ----

// itemCtx 返回随 j.cancel 或 s.done 关闭而取消的 context（不泄露：内部 goroutine 在
// 任一信号到达时调用 cancel 自身退出）。
func (s *Service) itemCtx(j *job) context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		select {
		case <-j.cancel:
		case <-s.done:
		case <-ctx.Done():
		}
		cancel()
	}()
	return ctx
}

// isCancelled 非阻塞判断任务是否已取消（仅读 channel，不持锁）。
func (s *Service) isCancelled(j *job) bool {
	select {
	case <-j.cancel:
		return true
	default:
		return false
	}
}

// SetActor 设定后续审计事件的执行主体。控制台启用认证后由 main 调用一次；
// 空值回落到「未认证本机」的默认主体，保证未启用认证时审计语义不变。
func (s *Service) SetActor(actorType, actorID string) {
	if actorType == "" {
		actorType = "unauthenticated-local"
	}
	if actorID == "" {
		actorID = "local-single-tenant"
	}
	s.mu.Lock()
	s.actorType, s.actorID = actorType, actorID
	s.mu.Unlock()
}

// actor 读取当前主体；未设置时返回默认值（与历史行为逐字一致）。
func (s *Service) actor() (string, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	at, aid := s.actorType, s.actorID
	if at == "" {
		at = "unauthenticated-local"
	}
	if aid == "" {
		aid = "local-single-tenant"
	}
	return at, aid
}

// emit 旁路写一条审计事件；sink 为 nil 或关闭审计开关时静默降级，绝不阻塞调用方。
func (s *Service) emit(op string, targetID int64, result, code, detail string) {
	if s.sink == nil || !s.cfg.AuditOnTransition {
		return
	}
	at, aid := s.actor()
	s.sink.Log(audit.Event{
		OccurredAt:   time.Now().UTC(),
		ActorType:    at,
		ActorID:      aid,
		Op:           op,
		TargetKind:   "batch",
		TargetID:     targetID,
		Result:       result,
		ErrorCode:    code,
		RequestID:    "",
		DetailMasked: detail,
		DurationMs:   0,
	})
}

// setJobStatusLocked 在持锁前提下设置任务状态。
func (s *Service) setJobStatusLocked(j *job, status string) {
	j.Status = status
	j.UpdatedAt = time.Now().UTC()
}

// setItemStageLocked 在持锁前提下更新单条资产项状态（含首次创建）。
func (s *Service) setItemStageLocked(j *job, aid int64, stage string, attempts int, code, detail string) {
	now := time.Now().UTC()
	it, ok := j.Items[aid]
	if !ok {
		it = &itemState{AssetID: aid, CreatedAt: now}
		j.Items[aid] = it
		j.Order = append(j.Order, aid)
	}
	it.Stage = stage
	it.Attempts = attempts
	it.LastError = code
	it.LastDetail = detail
	it.UpdatedAt = now
	j.UpdatedAt = now
}

// setItemStage 加锁版 setItemStageLocked。
func (s *Service) setItemStage(j *job, aid int64, stage string, attempts int, code, detail string) {
	s.mu.Lock()
	s.setItemStageLocked(j, aid, stage, attempts, code, detail)
	s.mu.Unlock()
}

// toView 加锁转换任务为视图。
func (s *Service) toView(j *job) PipelineView {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.toViewLocked(j)
}

// toViewLocked 持锁前提下转换任务为视图。
func (s *Service) toViewLocked(j *job) PipelineView {
	items := make([]PipelineItem, 0, len(j.Order))
	for _, aid := range j.Order {
		it := j.Items[aid]
		if it == nil {
			items = append(items, PipelineItem{AssetID: aid, Stage: ItemPending})
			continue
		}
		items = append(items, PipelineItem{
			AssetID:    it.AssetID,
			Stage:      it.Stage,
			Attempts:   it.Attempts,
			LastError:  it.LastError,
			LastDetail: it.LastDetail,
			UpdatedAt:  it.UpdatedAt.Format(time.RFC3339),
		})
	}
	return PipelineView{
		ID:        j.ID,
		Action:    j.Action,
		Status:    j.Status,
		Items:     items,
		CreatedAt: j.CreatedAt.Format(time.RFC3339),
		UpdatedAt: j.UpdatedAt.Format(time.RFC3339),
		Retry:     j.Retry,
		Note:      j.Note,
	}
}

// isTerminalStage 判断单条资产项是否到达终态。
func isTerminalStage(stage string) bool {
	switch stage {
	case ItemOK, ItemFailed, ItemSkipped, ItemCancelled:
		return true
	}
	return false
}

// isTerminalJobStatus 判断任务级状态是否已到达终态（完成 / 已取消 / 中断）。
// 终态任务不可再取消、重试或跳过。
func isTerminalJobStatus(status string) bool {
	switch status {
	case StatusCompleted, StatusCanceled, StatusInterrupted:
		return true
	}
	return false
}

// attemptsOf 安全取项已尝试次数（nil 时 0）。
func attemptsOf(it *itemState) int {
	if it == nil {
		return 0
	}
	return it.Attempts
}

// failedAssetIDsLocked 持锁收集阶段为「失败」的资产项，按 j.Order 保持稳定顺序。
func failedAssetIDsLocked(j *job) []int64 {
	out := make([]int64, 0, len(j.Order))
	for _, aid := range j.Order {
		if it := j.Items[aid]; it != nil && it.Stage == ItemFailed {
			out = append(out, aid)
		}
	}
	return out
}

// allItemsTerminalLocked 持锁判断所有资产项是否均已到达终态。
func allItemsTerminalLocked(j *job) bool {
	for _, aid := range j.Order {
		if it := j.Items[aid]; it == nil || !isTerminalStage(it.Stage) {
			return false
		}
	}
	return true
}

// sortViewsByID 按字符串 id 升序稳定排序。
func sortViewsByID(vs []PipelineView) {
	for i := 1; i < len(vs); i++ {
		for j := i; j > 0 && vs[j-1].ID > vs[j].ID; j-- {
			vs[j-1], vs[j] = vs[j], vs[j-1]
		}
	}
}

// ---- 默认 ItemRunner ----

// defaultRunner 将已知动作映射到底层 service（ipmi / redfish / asset 查询协议路由）。
// 绝不读取 / 解密任何凭据；缺凭据或协议不匹配时返回带模板化错误码的失败结果，不崩溃。
type defaultRunner struct {
	db      *sql.DB
	svc     *asset.Service
	ipmiSvc *ipmi.Service
	rfSvc   *redfish.Service
}

// NewDefaultRunner 构造默认 ItemRunner。db/svc/ipmi/redfish 用于协议路由与动作派发；
// 任一为 nil 时对应能力降级为失败（不 panic）。
func NewDefaultRunner(db *sql.DB, svc *asset.Service, ipmiSvc *ipmi.Service, rfSvc *redfish.Service) ItemRunner {
	return &defaultRunner{db: db, svc: svc, ipmiSvc: ipmiSvc, rfSvc: rfSvc}
}

// RunItem 派发已知动作；未知动作返回 T-UNKNOWN-ACTION。绝不触达网络以外风险，
// 且对缺凭据 / 协议不匹配做安全降级。
func (r *defaultRunner) RunItem(ctx context.Context, spec ItemSpec) RunResult {
	switch spec.Action {
	case "probe":
		// 批量任务内的探活不做真实网络探测（无凭据、无协议派发），
		// 因此必须记「跳过」，不能伪装成成功（QA P2-15）。
		return RunResult{OK: true, Stage: ItemSkipped, Detail: "probe skipped (批量任务不执行真实探活，请在资产页手动探活)"}
	case "power-on", "power-off", "pxe-once":
		return r.dispatchAction(spec)
	default:
		return RunResult{OK: false, ErrorCode: "T-UNKNOWN-ACTION"}
	}
}

// dispatchAction 按资产协议路由到 ipmi / redfish 对应能力。
func (r *defaultRunner) dispatchAction(spec ItemSpec) RunResult {
	if r.svc == nil {
		return RunResult{OK: false, ErrorCode: "T-RUNNER-UNINIT", Detail: "asset service unavailable"}
	}
	v, found, err := r.svc.Get(spec.AssetID)
	if err != nil {
		return RunResult{OK: false, ErrorCode: "T-ASSET-LOOKUP", Detail: "asset lookup failed"}
	}
	if !found {
		return RunResult{OK: false, ErrorCode: "T-ASSET-NOT-FOUND", Detail: "asset not found"}
	}
	switch v.Protocol {
	case "IPMI":
		return r.runIPMI(spec)
	case "Redfish":
		return r.runRedfish(spec)
	default:
		return RunResult{OK: false, ErrorCode: "T-UNSUPPORTED-PROTOCOL", Detail: v.Protocol}
	}
}

func (r *defaultRunner) runIPMI(spec ItemSpec) RunResult {
	if r.ipmiSvc == nil {
		return RunResult{OK: false, ErrorCode: "T-RUNNER-UNINIT", Detail: "ipmi service unavailable"}
	}
	switch spec.Action {
	case "power-on", "power-off":
		res, _ := r.ipmiSvc.Power(spec.AssetID, powerAction(spec.Action))
		return ipmiResult(res.Status, res.Detail)
	case "pxe-once":
		res, _ := r.ipmiSvc.SetBootPxeOnce(spec.AssetID)
		return ipmiResult(res.Status, res.Detail)
	}
	return RunResult{OK: false, ErrorCode: "T-UNKNOWN-ACTION"}
}

func (r *defaultRunner) runRedfish(spec ItemSpec) RunResult {
	if r.rfSvc == nil {
		return RunResult{OK: false, ErrorCode: "T-RUNNER-UNINIT", Detail: "redfish service unavailable"}
	}
	switch spec.Action {
	case "power-on", "power-off":
		res, _ := r.rfSvc.Power(spec.AssetID, powerAction(spec.Action))
		return redfishResult(res.Status, res.Detail)
	case "pxe-once":
		res, _ := r.rfSvc.SetBootPxeOnce(spec.AssetID)
		return redfishResult(res.Status, res.Detail)
	}
	return RunResult{OK: false, ErrorCode: "T-UNKNOWN-ACTION"}
}

// ipmiResult 把 ipmi PowerResult/BootResult 归一为 RunResult（Detail 仅承载 T-xx 或固定文案）。
func ipmiResult(status, detail string) RunResult {
	if status == "ok" {
		return RunResult{OK: true, Stage: ItemOK, Detail: detail}
	}
	code := detail
	if code == "" {
		code = "T-IPMI-FAIL"
	}
	return RunResult{OK: false, ErrorCode: code, Detail: detail}
}

// redfishResult 同 ipmiResult，作用于 redfish 结果。
func redfishResult(status, detail string) RunResult {
	if status == "ok" {
		return RunResult{OK: true, Stage: ItemOK, Detail: detail}
	}
	code := detail
	if code == "" {
		code = "T-REDFISH-FAIL"
	}
	return RunResult{OK: false, ErrorCode: code, Detail: detail}
}

// powerAction 将管线动作映射为底层 service 的电源动作枚举。
func powerAction(action string) string {
	switch action {
	case "power-on":
		return "on"
	case "power-off":
		return "off"
	}
	return action
}
