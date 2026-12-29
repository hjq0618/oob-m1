package pxe

// task.go —— 装机任务进程内状态机（零 schema 变更，BR-PXE-12/18）。
//
// 阶段仅由服务端可观测的引导事件驱动；「引导阶段完成(移交 OS)」后
// 不展示、不承诺 OS 内部安装进度。idle 超 OOB_PXE_TASK_TIMEOUT 无新事件 → T-84。

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync/atomic"
	"time"
)

// Stage 枚举：8 个主阶段 + 3 个旁路（PRD §4.5）。
type Stage string

const (
	StagePending    Stage = "待引导"
	StageBootIssued Stage = "已下发 PXE 启动"
	StageDHCP       Stage = "DHCP 已响应"
	StageBootFile   Stage = "引导文件已分发(iPXE)"
	StageScript     Stage = "脚本已下发"
	StageKernel     Stage = "内核+initrd 已分发"
	StageAnswer     Stage = "应答文件已分发"
	StageDone       Stage = "引导阶段完成(移交 OS)"
	StageFailed     Stage = "失败"
	StageTimeout    Stage = "超时"
	StageCancelled  Stage = "已取消(预留)"
	// StageSuperseded 是「被新目标顶替」的终态：单目标语义下重新下发时，旧的非终态
	// 任务一律落此终态并记录 SupersededBy，不删除（保留排障事实，列表默认隐藏）。
	StageSuperseded Stage = "已取代(新目标)"
	// StageAborted 是「随服务停用终止」的终态：停用=收工，进行中的任务不再推进，
	// 但也不假装成「人工取消」——两者是不同事实，排障时需要能区分。
	StageAborted Stage = "已终止(服务停用)"
)

// endReasons 是终态的固定展示文案（纯枚举，不插值输入）。
var endReasons = map[Stage]string{
	StageDone:       "已完成(引导阶段已移交 OS)",
	StageTimeout:    "已超时",
	StageCancelled:  "已取消(人工)",
	StageFailed:     "失败",
	StageSuperseded: "已取代(被新目标顶替)",
	StageAborted:    "已终止(随装机服务停用)",
}

// isTerminalStage 报告阶段是否已结束（展示/统计口径）：已完成、超时、取消、失败、已取代。
// 终态任务不参与超时判定、不再作为认领来源，默认列表不显示。
func isTerminalStage(s Stage) bool {
	switch s {
	case StageDone, StageTimeout, StageCancelled, StageFailed, StageSuperseded, StageAborted:
		return true
	}
	return false
}

// isStickyStage 是「事件不可再推进」的口径：取消 / 超时 / 已取代 / 已完成 / 随停用终止。
// 刻意不含「失败」——失败仍是可恢复态（旧口径允许随后的事件把它推到完成），
// 只锁住「已被人为或新目标终结」的几种状态，避免迟到事件把已取消任务顶回中间阶段。
func isStickyStage(s Stage) bool {
	switch s {
	case StageDone, StageTimeout, StageCancelled, StageSuperseded, StageAborted:
		return true
	}
	return false
}

// 认领态枚举（v4 A1/A4）：与阶段前进语义正交——阶段由引导事件推进，认领态表达
// 「目标机是否已被绑定」。unclaimed=监听中(未认领)，不生成 per-MAC chain/准入；
// claimed=已认领，ActualMAC 为实际登记 MAC。
const (
	ClaimStateUnclaimed = "unclaimed"
	ClaimStateClaimed   = "claimed"
)

// claimLabels 是认领态的固定展示文案（纯枚举，不插值输入）。
var claimLabels = map[string]string{
	ClaimStateUnclaimed: "监听中(未认领)",
	ClaimStateClaimed:   "已认领",
}

var stageOrder = []Stage{
	StagePending, StageBootIssued, StageDHCP, StageBootFile,
	StageScript, StageKernel, StageAnswer, StageDone,
}

func stageIndex(s Stage) int {
	for i, x := range stageOrder {
		if x == s {
			return i
		}
	}
	return -1
}

// Task 是进程内瞬时任务（不落库）。
type Task struct {
	ID        string
	AssetID   int64
	Protocol  string
	Stage     Stage
	CreatedAt time.Time
	UpdatedAt time.Time
	// MAC / IP 是本次装机目标机的准入标识（12 位小写 hex / 点分十进制），
	// 供 DHCP / TFTP / HTTP 事件按机器反查任务并推进阶段；空串表示未登记资产。
	MAC string
	IP  string

	// ClaimState / ActualMAC 是 v4 A1/A4 认领态：unclaimed=监听中(未认领)，
	// 此时 MAC 恒为空、不生成 per-MAC chain/准入；claimed=已认领，ActualMAC 为
	// 实际绑定的 12 位 hex MAC。阶段(Stage)推进语义不受认领态影响。
	ClaimState string
	ActualMAC  string

	// SupersededBy 记录「被哪条新任务顶替」（仅 StageSuperseded 有值）：单目标语义下
	// 重新下发时旧任务落终态而非删除，排障时能看清谁取代了谁。
	SupersededBy string

	// standby 上下文（仅未认领任务保存）：认领阶段据此为实际 MAC 补生成 per-MAC
	// chain 与准入登记，复用 PlanFromSpec 的同一口径，不另写一套计划计算。字段均为
	// 非凭据的网络/系统标量；menuName/baseURL 用于渲染 chain 正文。
	menuName  string
	chainName string
	baseURL   string
	netmask   string
	gateway   string
	hostname  string
	osType    string
	osVersion string
}

// ClaimContext 是一键装机备料后挂到未认领任务上的「认领上下文」快照。
// 由 web 层从 InstallPlan + 归一输入构造，认领阶段补登记准入时复用；不含产品密钥 /
// 口令等凭据。
type ClaimContext struct {
	MenuName  string
	ChainName string
	BaseURL   string
	TargetIP  string
	Netmask   string
	Gateway   string
	Hostname  string
	OSType    string
	OSVersion string
}

var errTaskNotFound = errors.New("pxe: task not found")

// TaskSettle 是「终止任务」的结算回执，供页面如实回显做了什么 / 没做什么。
type TaskSettle struct {
	MAC           string // 结算的机器（12 位 hex；空串=这条任务没绑 MAC）
	Artifacts     int    // 删掉的本次装机产物条数
	LeaseReleased bool   // 地址租约是否归还
	AdmissionKept bool   // 准入条目是否仍在册（终止任务恒为保留）
}

// RetryTask 是「重新下发启动项 + 重启」的任务侧准备：把一条终态任务按原参数复制成
// 全新任务（新 ID、阶段从「待处理」起），旧任务原样留作排障事实。
//
// 只建任务、不碰 BMC —— 重启由调用方（④启动目标机）负责；这里也不登记准入，
// 因为准入归②准入清单管。
func (s *Service) RetryTask(id string) (string, error) {
	s.mu.Lock()
	t, ok := s.tasks[id]
	if !ok {
		s.mu.Unlock()
		return "", NewErr(CodeTaskNotFound)
	}
	if !isTerminalStage(t.Stage) {
		// 活跃任务不能「重试」：那等于同一台机器上叠两条引导链。
		s.mu.Unlock()
		return "", NewErr(CodeGeneric)
	}
	ctx := ClaimContext{
		MenuName:  t.menuName,
		ChainName: t.chainName,
		BaseURL:   t.baseURL,
		TargetIP:  t.IP,
		Netmask:   t.netmask,
		Gateway:   t.gateway,
		Hostname:  t.hostname,
		OSType:    t.osType,
		OSVersion: t.osVersion,
	}
	mac, ip, assetID, protocol := t.ActualMAC, t.IP, t.AssetID, t.Protocol
	if mac == "" {
		mac = t.MAC
	}
	s.mu.Unlock()
	nt := s.createTaskWithClaim(mac, ip, assetID, protocol, ctx)
	return nt.ID, nil
}

// createTask 生成一个新任务（E-63 联动成功后调用）。
func (s *Service) createTask(assetID int64, protocol string) Task {
	return s.createTaskWith("", "", assetID, protocol)
}

// createTaskWith 带目标机 MAC / IP 登记任务，供协议事件按机器反查推进阶段。
func (s *Service) createTaskWith(macHex, ip string, assetID int64, protocol string) Task {
	return s.createTaskWithClaim(macHex, ip, assetID, protocol, ClaimContext{})
}

// createTaskWithClaim 未认领任务附带认领上下文（chain/准入所需的网络与系统标量）；
// 带 MAC 的已认领任务上下文留空即可（准入已在 PrepareInstall 内登记）。
func (s *Service) createTaskWithClaim(macHex, ip string, assetID int64, protocol string, ctx ClaimContext) Task {
	now := time.Now().UTC()
	// 归一为 12 位小写 hex；非法/空值落为空串（准入反查由 ObserveByMAC 再归一化兜底）。
	if _, hex, nerr := normalizeMAC(macHex); nerr == nil {
		macHex = hex
	}
	seq := atomic.AddUint64(&s.taskSeq, 1)
	t := Task{
		ID:        fmt.Sprintf("pxe-%d-%d", now.UnixNano(), seq),
		AssetID:   assetID,
		Protocol:  protocol,
		Stage:     StagePending,
		CreatedAt: now,
		UpdatedAt: now,
		MAC:       macHex,
		IP:        ip,
		menuName:  ctx.MenuName,
		chainName: ctx.ChainName,
		baseURL:   ctx.BaseURL,
		netmask:   ctx.Netmask,
		gateway:   ctx.Gateway,
		hostname:  ctx.Hostname,
		osType:    ctx.OSType,
		osVersion: ctx.OSVersion,
	}
	if macHex != "" {
		t.ClaimState = ClaimStateClaimed
		t.ActualMAC = macHex
	} else {
		t.ClaimState = ClaimStateUnclaimed
		t.ActualMAC = ""
	}
	s.mu.Lock()
	if s.tasks == nil {
		s.tasks = make(map[string]*Task)
	}
	cp := t
	s.tasks[t.ID] = &cp
	s.mu.Unlock()
	return t
}

// RegisterInstallTask 为一键装机登记一条「引导链已生成、等待目标机 PXE 引导」的任务。
// 用于目标机无 BMC / 覆盖下发失败的场景：任务列表至少能看到这次装机的存在（QA P1-3），
// 阶段从「待处理」开始，由后续引导事件推进。
func (s *Service) RegisterInstallTask(assetID int64, protocol string) string {
	t := s.createTask(assetID, protocol)
	return t.ID
}

// RegisterInstallTaskFor 带目标机 MAC / IP 登记任务（一键装机链路），
// 后续 DHCP / TFTP / HTTP 事件据此反查并推进阶段。
func (s *Service) RegisterInstallTaskFor(macHex, ip string, assetID int64, protocol string) string {
	t := s.createTaskWith(macHex, ip, assetID, protocol)
	return t.ID
}

// RegisterInstallTaskWithContext 与 RegisterInstallTaskFor 同口径，但为未认领任务
// 附带认领上下文；认领阶段（ClaimByMAC）据此补生成 per-MAC chain 与准入登记。
func (s *Service) RegisterInstallTaskWithContext(macHex, ip string, assetID int64, protocol string, ctx ClaimContext) string {
	t := s.createTaskWithClaim(macHex, ip, assetID, protocol, ctx)
	return t.ID
}

// Observe 由协议事件推进阶段（只前进不后退；旁路阶段直接落地）。
func (s *Service) Observe(taskID string, ev BootEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[taskID]
	if !ok {
		return
	}
	s.observeLocked(t, Stage(ev.Stage))
}

// observeLocked 在已持 mu 写锁的前提下推进单个任务阶段：只前进不后退；
// 失败 / 超时 / 取消等旁路阶段直接落地。
func (s *Service) observeLocked(t *Task, next Stage) {
	if t == nil || next == "" {
		return
	}
	// 终态不可复活：已取消 / 已超时 / 已取代 / 已完成 的任务不再接受任何引导事件
	// 推进（此前旁路阶段 stageIndex=-1，迟到事件会把已取消任务顶回 DHCP 等中间阶段，
	// 现场表现为「取消过的机器又活过来」）。失败仍是可恢复态，不在此列。
	if isStickyStage(t.Stage) {
		return
	}
	switch next {
	case StageFailed, StageTimeout, StageCancelled:
		t.Stage = next
	case StageDone:
		t.Stage = StageDone
	default:
		if stageIndex(next) > stageIndex(t.Stage) {
			t.Stage = next
		}
	}
	t.UpdatedAt = time.Now().UTC()
}

// ObserveByMAC 按目标机 MAC（12 位 hex 或冒号写法）反查任务并推进阶段。
// 找不到匹配任务时静默跳过，绝不 panic；同一阶段重复推进幂等（只前进不后退）。
func (s *Service) ObserveByMAC(macRaw, stage string) {
	macHex := normalizeMACKey(macRaw)
	if macHex == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.MAC == macHex {
			s.observeLocked(t, Stage(stage))
		}
	}
}

// ObserveByIP 按目标机 IP 反查任务并推进阶段（TFTP/HTTP 事件拿不到 MAC 时兜底）。
// 找不到匹配任务时静默跳过；重复推进幂等。
func (s *Service) ObserveByIP(ip, stage string) {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, t := range s.tasks {
		if t.IP == ip {
			s.observeLocked(t, Stage(stage))
		}
	}
}

// Tasks 返回全部任务快照（按创建时间倒序，稳定输出）。
func (s *Service) Tasks() ([]TaskView, error) {
	s.mu.RLock()
	out := make([]TaskView, 0, len(s.tasks))
	for _, t := range s.tasks {
		out = append(out, s.taskViewLocked(t))
	}
	s.mu.RUnlock()
	sort.Slice(out, func(i, j int) bool { return out[i].ID > out[j].ID })
	return out, nil
}

// hasUnclaimedInstallTask 报告是否存在「监听中(未认领)」的装机任务。
//
// F-05 用它判断「本次 DHCP 请求是否还有认领机会」：空 MAC 装机登记的是未认领
// 任务，认领钩子（ClaimByMAC）据此为实际 MAC 补生成 per-MAC chain 与准入登记。
// 没有未认领任务时，即使保留地址处于监听模式也没有可认领的对象 —— 此时仍按
// 准入拒绝，绝不因为「监听模式」把保留地址白送给出网段的任意机器。
func (s *Service) hasUnclaimedInstallTask() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	for _, t := range s.tasks {
		if t.ClaimState == ClaimStateUnclaimed && !isTerminalStage(t.Stage) {
			return true
		}
	}
	return false
}

// TaskStatus 返回单任务详情；不存在 → T-83；idle 超时 → T-84。
func (s *Service) TaskStatus(id string) (TaskView, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return TaskView{}, NewErr(CodeTaskNotFound)
	}
	timeout := s.cfg.TaskTimeout
	if timeout <= 0 {
		timeout = defaultTaskTimeout
	}
	if time.Since(t.UpdatedAt) > timeout && !isTerminalStage(t.Stage) {
		t.Stage = StageTimeout
		t.UpdatedAt = time.Now().UTC()
		v := s.taskViewLocked(t)
		return v, NewErr(CodeTaskTimeout)
	}
	return s.taskViewLocked(t), nil
}

// CancelTask 把任务标记为「已取消(预留)」；不存在 → T-83（幂等空态）。
func (s *Service) CancelTask(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return NewErr(CodeTaskNotFound)
	}
	if !isTerminalStage(t.Stage) {
		t.Stage = StageCancelled
		t.UpdatedAt = time.Now().UTC()
	}
	return nil
}

// CancelTaskSettle 是「终止任务」：把任务落「已取消」终态，并对这一台做结算 ——
// 删掉本次装机的产物（专用 chain / per-MAC menu / answer）与地址租约，
// **准入条目保留**（准入归②准入清单管，终止任务不代它做主）。
//
// 语义边界（必须在页面写清）：结算只影响「下次上电是否还会被引导」；如果目标机已经
// 取走了 chain、内核正在跑，本次安装不会因此中止 —— 也无从撤回已经发生的引导。
func (s *Service) CancelTaskSettle(id string) (settle TaskSettle, err error) {
	s.mu.Lock()
	t, ok := s.tasks[id]
	if !ok {
		s.mu.Unlock()
		return TaskSettle{}, NewErr(CodeTaskNotFound)
	}
	primary := t.ActualMAC
	if primary == "" {
		primary = t.MAC
	}
	if !isTerminalStage(t.Stage) {
		t.Stage = StageCancelled
		t.UpdatedAt = time.Now().UTC()
	}
	settle.MAC = primary
	s.mu.Unlock()

	if primary != "" {
		settle.Artifacts = s.RemoveTargetArtifacts(primary)
		s.clearLeaseForMAC(primary)
		settle.LeaseReleased = true
	}
	settle.AdmissionKept = s.hasTarget(primary)
	return settle, nil
}

// AbortActiveTasks 把全部非终态任务落「已终止(服务停用)」终态并做结算，
// 返回条数（停用=收工）。只改阶段、不删除：任务表是排障事实，列表默认隐藏终态任务。
//
// 结算口径（与「终止任务」完全一致）：删该台本次装机的产物 + 归还地址；
// 准入条目一律保留 —— 准入只由②准入清单增删，停用服务不代它做主。
func (s *Service) AbortActiveTasks() int {
	type macPair struct {
		primary string
		also    string
	}
	s.mu.Lock()
	now := time.Now().UTC()
	n := 0
	var macs []macPair
	for _, t := range s.tasks {
		if t == nil || isTerminalStage(t.Stage) {
			continue
		}
		t.Stage = StageAborted
		t.UpdatedAt = now
		n++
		primary := t.ActualMAC
		if primary == "" {
			primary = t.MAC
		}
		if primary != "" {
			macs = append(macs, macPair{primary, t.ActualMAC})
		}
	}
	s.mu.Unlock()
	// 产物删除与租约回收要拿别的锁，必须在任务锁释放后做（避免锁序颠倒）。
	for _, p := range macs {
		s.RemoveTargetArtifacts(p.primary)
		s.clearLeaseForMAC(p.primary)
		if p.also != "" && p.also != p.primary {
			s.RemoveTargetArtifacts(p.also)
			s.clearLeaseForMAC(p.also)
		}
	}
	return n
}

// SupersedeOtherTasks 是单目标语义的收口：把「除 keepTaskID 之外」的全部非终态任务
// 统一落为「已取代(新目标)」并记录被谁顶替，返回被取代的条数。
//
// 只标记、不删除：任务表是排障事实（停在哪个阶段、何时建的），删掉就再也问不出
// 「上一轮为什么没装起来」；展示层默认只显示活跃任务，需要时再展开全部。
// 终态任务（已完成/超时/已取消/失败）不动：人工取消与被动取代是两种事实，不合并。
func (s *Service) SupersedeOtherTasks(keepTaskID string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().UTC()
	n := 0
	for id, t := range s.tasks {
		if t == nil || id == keepTaskID || isTerminalStage(t.Stage) {
			continue
		}
		t.Stage = StageSuperseded
		t.SupersededBy = keepTaskID
		t.UpdatedAt = now
		n++
	}
	return n
}

func (s *Service) taskViewLocked(t *Task) TaskView {
	if t == nil {
		return TaskView{}
	}
	timeout := s.cfg.TaskTimeout
	if timeout <= 0 {
		timeout = defaultTaskTimeout
	}
	stale := time.Since(t.UpdatedAt) > timeout && !isTerminalStage(t.Stage)
	return TaskView{
		ID:           t.ID,
		AssetID:      t.AssetID,
		Protocol:     t.Protocol,
		Stage:        string(t.Stage),
		StageLabel:   string(t.Stage),
		CreatedAt:    t.CreatedAt.Format(time.RFC3339),
		UpdatedAt:    t.UpdatedAt.Format(time.RFC3339),
		HasTimeout:   stale || t.Stage == StageTimeout,
		ClaimState:   t.ClaimState,
		ActualMAC:    t.ActualMAC,
		ClaimLabel:   claimLabels[t.ClaimState],
		IsTerminal:   isTerminalStage(t.Stage),
		EndReason:    endReasons[t.Stage],
		SupersededBy: t.SupersededBy,
	}
}

// ClaimByMAC 是 v4 第 2 阶段认领链路的 pxe 入口（接 B 路 ClaimHook）：目标机被
// DHCP 认领后，把一条「监听中(未认领)」任务推进为「已认领 · 实际 MAC」，并为实际
// MAC 补生成 per-MAC chain（boot/<12hex>.ipxe）与准入登记，复用 PlanFromSpec 的
// chain 正文口径与 SetBootTarget 准入口径，不另写一套计划计算。
//
// 并发与幂等：钩子在 standalone 唯一保留地址被首个被接受请求者认领时只回调一次；
// 本方法内部再判一次幂等——同 MAC 重复回调直接返回 nil，不重复生成 chain/准入。
// fail-soft：chain 落盘或准入登记任一失败，只记诊断与日志并保留「监听中」态，返回
// 错误由 web 层吞掉记录，绝不把 DHCP 应答路径弄挂。
func (s *Service) ClaimByMAC(macRaw string) error {
	macHex := macKey(macRaw)
	if macHex == "" {
		return errTaskNotFound
	}

	s.mu.Lock()
	var t *Task
	for _, cand := range s.tasks {
		if cand.ClaimState == ClaimStateUnclaimed && !isTerminalStage(cand.Stage) {
			t = cand
			break
		}
	}
	if t == nil {
		// 幂等兜底：已被同一 MAC 认领过 → 直接返回成功；否则视为无监听中任务。
		for _, cand := range s.tasks {
			if cand.ActualMAC == macHex {
				s.mu.Unlock()
				return nil
			}
		}
		s.mu.Unlock()
		return errTaskNotFound
	}
	ctx := ClaimContext{
		MenuName: t.menuName, ChainName: t.chainName,
		BaseURL:   t.baseURL,
		TargetIP:  t.IP,
		Netmask:   t.netmask,
		Gateway:   t.gateway,
		Hostname:  t.hostname,
		OSType:    t.osType,
		OSVersion: t.osVersion,
	}
	taskID := t.ID
	assetID := t.AssetID
	protocol := t.Protocol
	s.mu.Unlock()

	// 认领上下文齐备才补 chain / 准入；老路径登记的无上下文任务仅推进认领态。
	menuName := ctx.MenuName
	if ctx.MenuName != "" && ctx.BaseURL != "" {
		// 监听-认领链路的菜单是「无 MAC」时渲染的，默认项还是 local（安全默认）。
		// 认领之后这台机已被明确指定为本次装机目标，菜单必须默认安装项：
		// 否则上电后 30 秒超时自动落本地硬盘，空盘上 BIOS sanboot 必失败
		// （真机现象：Boot from SAN device 0x80 failed → Operating System not found）。
		// 重写失败不影响准入（宁可停在菜单手选，也不能让机器连 PXE 都起不来）。
		if err := s.flipMenuDefaultToInstall(ctx.MenuName, ctx.OSType); err != nil {
			fmt.Fprintf(os.Stderr, "menu default flip skipped %s: %v\n", ctx.MenuName, err)
		}
		// per-MAC 产物：认领后把菜单复制成 menu/<mac>.ipxe.cfg，专用 chain 指向它。
		// 与带 MAC 直接备料（menu 直接按 MAC 命名）逐字节一致；后续同一 IP 被别的
		// 机器复用时也不会把这一台的菜单改掉。
		macMenuName := "menu/" + macHex + ".ipxe.cfg"
		menuBody, rerr := os.ReadFile(filepath.Join(s.cfg.AssetDir, filepath.FromSlash(ctx.MenuName)))
		if rerr != nil {
			s.claimFailed(taskID, macHex, "per-MAC menu 读取", rerr)
			return rerr
		}
		if _, werr := s.writeRegistered(macMenuName, menuBody, "menu"); werr != nil {
			s.claimFailed(taskID, macHex, "per-MAC menu 落盘", werr)
			return werr
		}
		menuName = macMenuName
		macChainName := "boot/" + macHex + ".ipxe"
		// 与直接登记时的 chain 正文逐字节一致：优先原样复制本次备料生成的
		// boot/boot.ipxe（P3 起 chain 含 ${platform} 分支与 T-135 门禁，不能再
		// 用旧的单行 chain 模板重拼）；原文件读不到时才回退到旧格式。
		chainBody := "#!ipxe\nchain " + ctx.BaseURL + menuName + " || shell\n"
		if raw, rerr := os.ReadFile(filepath.Join(s.cfg.AssetDir, filepath.FromSlash(ctx.ChainName))); rerr == nil && len(raw) > 0 {
			// 监听态菜单名与认领后的 per-MAC 菜单名不同：把正文里的菜单 URL
			// 改写为 per-MAC 菜单，其余（${platform} 分支、?fw=、T-135 门禁）
			// 原样保留，才能与带 MAC 直接登记逐字节一致。
			chainBody = strings.ReplaceAll(string(raw), ctx.BaseURL+ctx.MenuName, ctx.BaseURL+menuName)
		}
		if _, werr := s.writeRegistered(macChainName, []byte(chainBody), "script"); werr != nil {
			s.claimFailed(taskID, macHex, "per-MAC chain 落盘", werr)
			return werr
		}
		// 专用 chain 被取走后回落本地硬盘：随本次发布一起登记（与带 MAC 直登一致）。
		if _, lerr := s.writeRegistered(localBootChainName, []byte(localBootChainBody), "script"); lerr != nil {
			s.claimFailed(taskID, macHex, "local chain 落盘", lerr)
			return lerr
		}
		if terr := s.SetBootTarget(BootTarget{
			MAC:       colonMAC(macHex),
			IP:        ctx.TargetIP,
			Netmask:   ctx.Netmask,
			Gateway:   ctx.Gateway,
			Hostname:  ctx.Hostname,
			OSType:    ctx.OSType,
			OSVersion: ctx.OSVersion,
			MenuName:  menuName,
			ChainName: macChainName,
			Once:      true,
			AssetID:   assetID,
			Protocol:  protocol,
		}); terr != nil {
			s.claimFailed(taskID, macHex, "准入登记", terr)
			return terr
		}
	}

	s.mu.Lock()
	if fresh, ok := s.tasks[taskID]; ok && fresh.ClaimState == ClaimStateUnclaimed {
		fresh.ClaimState = ClaimStateClaimed
		fresh.ActualMAC = macHex
		fresh.MAC = macHex
		if ctx.MenuName != "" {
			fresh.menuName = menuName
		}
		fresh.UpdatedAt = time.Now().UTC()
	}
	s.mu.Unlock()

	s.diag.Inc(DiagBootDispatch)
	slog.Info("pxe target claimed",
		"task", taskID, "mac_tail", macTail(macHex), "chain", "boot/"+macHex+".ipxe")
	return nil
}

// claimFailed 认领补登记失败的 fail-soft 收口：记诊断 + 日志，任务保留「监听中」态。
func (s *Service) claimFailed(taskID, macHex, stage string, err error) {
	s.diag.Inc(DiagDistIntegrity)
	slog.Warn("pxe claim backfill failed, kept listening",
		"task", taskID, "mac_tail", macTail(macHex), "stage", stage, "err", err)
}

// flipMenuDefaultToInstall 把已认领目标机的菜单默认项从 local 改成安装项。
// 只做一次字面替换：认得模板里的 `choose --default local`，不认就原样返回
// （自定义 ipxe 正文可能根本没这个写法，此时保持用户原意，不猜测）。
func (s *Service) flipMenuDefaultToInstall(menuName, osType string) error {
	menuName = strings.TrimSpace(menuName)
	if !strings.HasPrefix(menuName, "menu/") || strings.Contains(menuName, "..") {
		return fmt.Errorf("非法菜单名 %q", menuName)
	}
	menuPath := filepath.Join(s.cfg.AssetDir, filepath.FromSlash(menuName))
	body, err := os.ReadFile(menuPath)
	if err != nil {
		return err
	}
	if !strings.Contains(string(body), "choose --default local") {
		return nil
	}
	item := "linux_install"
	if osType == "windows" {
		item = "win_install"
	}
	next := strings.Replace(string(body), "choose --default local", "choose --default "+item, 1)
	if next == string(body) {
		return nil
	}
	if _, err := s.writeRegistered(menuName, []byte(next), "menu"); err != nil {
		return err
	}
	return nil
}

// claimTarget 内部别名：保留阶段 1 占位钩子名，实际逻辑走 ClaimByMAC。
func (s *Service) claimTarget(macRaw string) error { return s.ClaimByMAC(macRaw) }

// stageLabel 供外部（web 层）按枚举取固定展示文案；保持纯枚举，不插值输入。
func stageLabel(s string) string { return strings.TrimSpace(s) }
