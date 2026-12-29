// Package audit 实现 M5 审计日志的写入与只读查询。
//
// 设计裁定（DEC-M5-01 / DEC-M5-04 / 04 §8 / 26 §4.5）：
//   - 写入只走服务端 sink：异步有界 channel（cap 1024）+ 单写 goroutine 串行 +
//     批量多行 INSERT（batchMax 50 / flush 200ms）+ best-effort 丢弃计数。
//   - 防篡改哈希链：每行 hash = SHA256(prev_hash || 规范化字段)；prev_hash 为前驱行 hash（首行 '0'）。
//   - append-only：本包只提供写入（服务端派生）与只读查询；除显式运维操作 ClearAll
//     （审计页「日志清空」，需二次确认）外无任何 UPDATE / DELETE 路径；ClearAll 与写入
//     共用同一条串行通道，清空后哈希链从 '0' 重新起链。
//   - 绝不 import internal/cred、绝不调用 Decrypt / CredentialOf；detail_masked 由调用方构造，不含密文。
//   - 复用 M1 DSN（单连接、journal_mode=DELETE），不切换 WAL、不调 SetMaxOpenConns。
package audit

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Event 是审计事件的结构化输入。actor 永远服务端派生（DEC-M5-01）；detail_masked 为
// 结构化掩码对象，绝不含量密 / 凭据值。
type Event struct {
	OccurredAt   time.Time
	ActorType    string // unauthenticated-local | session | service | system
	ActorID      string // 服务端派生（M5 恒 local-single-tenant）
	Op           string // 见 26 §4.5 ck_audit_op 枚举
	TargetKind   string
	TargetID     int64
	Result       string // ok | fail
	ErrorCode    string
	RequestID    string // 服务端派生请求标识
	DetailMasked string
	DurationMs   int64
}

// Row 是审计日志的一行（只读查询返回）。PrevHash / Hash 为防篡改链字段，
// 仅用于完整性校验，web 层对外 ViewModel 不应直接暴露（见 27 §5）。
type Row struct {
	ID           int64
	OccurredAt   string
	ActorType    string
	ActorID      string
	Op           string
	TargetKind   string
	TargetID     int64
	Result       string
	ErrorCode    string
	RequestID    string
	DetailMasked string
	DurationMs   int64
	PrevHash     string
	Hash         string
}

// pending 是刷盘前内存中带链信息的待写事件。
type pending struct {
	e    Event
	prev string
	hash string
}

// Filter 是只读查询过滤条件（全部可选；空字段表示不限制）。
type Filter struct {
	Since      string // occurred_at >= Since（RFC3339）
	Until      string // occurred_at <= Until（RFC3339）
	Op         string
	TargetKind string
	TargetID   int64 // 0 = 不限制
	RequestID  string
	Limit      int // <=0 或 >500 视为默认 100
}

// Stats 是审计统计聚合结果。
type Stats struct {
	Total    int
	ByOp     map[string]int
	ByResult map[string]int
}

// Sink 是审计写入的唯一入口。
type Sink struct {
	db   *sql.DB
	ch   chan Event
	ctrl chan clearReq // 清空请求走同一串行 goroutine，避免与在途批量写入交错
	done chan struct{}
	wg   sync.WaitGroup
	once sync.Once

	mu      sync.Mutex
	dropCnt int64
}

// clearReq 是一次清空请求；run 执行完后把结果写回 reply。
type clearReq struct{ reply chan clearResult }

// clearResult 是 ClearAll 的执行结果：删除行数与错误。
type clearResult struct {
	Deleted int
	Err     error
}

const (
	sinkCap      = 1024
	batchMax     = 50
	flushTimeout = 200 * time.Millisecond
)

// 审计查询页的分页口径：默认每页 20 条，可选 20/50/100，上限 100。
const (
	AuditDefaultPageSize = 20
	AuditMaxPageSize     = 100
)

// New 构造审计 sink 并启动单写 goroutine。
func New(db *sql.DB) *Sink {
	s := &Sink{
		db:   db,
		ch:   make(chan Event, sinkCap),
		ctrl: make(chan clearReq),
		done: make(chan struct{}),
	}
	s.wg.Add(1)
	go s.run()
	return s
}

// Log 异步提交一条审计事件。channel 满则 best-effort 丢弃并计数，绝不阻塞调用方 /
// 绝不引发死锁（调用方路径绝不依赖审计落库）。
func (s *Sink) Log(e Event) {
	select {
	case s.ch <- e:
	default:
		s.mu.Lock()
		s.dropCnt++
		s.mu.Unlock()
		slog.Warn("audit sink dropped event (channel full)",
			"code", "E-INTERNAL", "action", "audit-drop", "result", "fail")
	}
}

// DropCount 返回因 channel 满被丢弃的事件计数（运维可观测）。
func (s *Sink) DropCount() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dropCnt
}

// run 是单写 goroutine：串行排出事件、批量刷盘；done 触发后排空并最后一次刷盘。
func (s *Sink) run() {
	defer s.wg.Done()
	batch := make([]Event, 0, batchMax)
	ticker := time.NewTicker(flushTimeout)
	defer ticker.Stop()
	flush := func() {
		if len(batch) == 0 {
			return
		}
		s.flush(batch)
		batch = batch[:0]
	}
	for {
		select {
		case e := <-s.ch:
			batch = append(batch, e)
			if len(batch) >= batchMax {
				flush()
			}
		case <-ticker.C:
			flush()
		case req := <-s.ctrl:
			// 清空前先把内存里在途事件刷盘，保证「删除的行数」与页面显示一致；
			// 之后的写入会重新读链尾（空表 → '0'），链从零起。
			flush()
			n, err := s.clearAllRows()
			req.reply <- clearResult{Deleted: n, Err: err}
		case <-s.done:
			// 排空剩余事件（非阻塞）后刷盘并退出。
			for {
				select {
				case e := <-s.ch:
					batch = append(batch, e)
				default:
					flush()
					return
				}
			}
		}
	}
}

// flush 把一批事件按防篡改链写入：读取链尾哈希 → 内存链式计算 → 单事务批量 INSERT。
// 仅单写 goroutine 调用，故读尾与写入之间无其他写入，链一致。
func (s *Sink) flush(batch []Event) {
	if len(batch) == 0 {
		return
	}
	var lastHash string
	if err := s.db.QueryRow("SELECT hash FROM audit_logs ORDER BY id DESC LIMIT 1").Scan(&lastHash); err != nil {
		if err != sql.ErrNoRows {
			slog.Error("audit read chain tail failed", "code", "E-INTERNAL", "action", "audit-chain", "result", "fail", "err", err.Error())
			return
		}
		lastHash = "0"
	}

	pend := make([]pending, 0, len(batch))
	prev := lastHash
	for _, e := range batch {
		if e.OccurredAt.IsZero() {
			e.OccurredAt = time.Now().UTC()
		}
		h := hashOf(prev, e)
		pend = append(pend, pending{e: e, prev: prev, hash: h})
		prev = h
	}

	if err := s.insertBatch(pend); err != nil {
		slog.Error("audit batch insert failed", "code", "E-INTERNAL", "action", "audit-write", "result", "fail", "err", err.Error())
	}
}

func (s *Sink) insertBatch(pend []pending) error {
	// SQLite 默认变量上限 999；每行 13 列，故单语句最多 76 行。
	// 分块写入（每块 50 行 = 650 变量），兼容正常刷盘与 shutdown 排空的大批事件。
	const maxRows = 50
	for start := 0; start < len(pend); start += maxRows {
		end := start + maxRows
		if end > len(pend) {
			end = len(pend)
		}
		if err := s.insertChunk(pend[start:end]); err != nil {
			return err
		}
	}
	return nil
}

func (s *Sink) insertChunk(chunk []pending) error {
	const cols = "(occurred_at,actor_type,actor_id,op,target_kind,target_id,result,error_code,request_id,detail_masked,duration_ms,prev_hash,hash)"
	var b strings.Builder
	args := make([]any, 0, len(chunk)*13)
	for i, p := range chunk {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString("(")
		for j := 0; j < 13; j++ {
			if j > 0 {
				b.WriteString(",")
			}
			b.WriteString("?")
		}
		b.WriteString(")")
		args = append(args,
			p.e.OccurredAt.UTC().Format(time.RFC3339),
			p.e.ActorType, p.e.ActorID, p.e.Op, p.e.TargetKind, p.e.TargetID,
			p.e.Result, p.e.ErrorCode, p.e.RequestID, p.e.DetailMasked, p.e.DurationMs,
			p.prev, p.hash,
		)
	}
	query := "INSERT INTO audit_logs " + cols + " VALUES " + b.String()
	if _, err := s.db.Exec(query, args...); err != nil {
		return err
	}
	return nil
}

// hashOf 计算本行哈希：SHA256(prev_hash ‖ 规范化字段)，字段以 UNIT SEPARATOR 连接避免拼接歧义。
func hashOf(prev string, e Event) string {
	fields := []string{
		prev,
		e.OccurredAt.UTC().Format(time.RFC3339),
		e.ActorType,
		e.ActorID,
		e.Op,
		e.TargetKind,
		strconv.FormatInt(e.TargetID, 10),
		e.Result,
		e.ErrorCode,
		e.RequestID,
		e.DetailMasked,
		strconv.FormatInt(e.DurationMs, 10),
	}
	sum := sha256.Sum256([]byte(strings.Join(fields, "\x1f")))
	return hex.EncodeToString(sum[:])
}

// auditWhere 把 Filter 编译成 WHERE 片段与绑定参数（Query / QueryPage / Count / Stats 共用，
// 保证「表格行数、分页总量、导出范围」三处口径完全一致）。
func auditWhere(f Filter) (string, []any) {
	q := " WHERE 1=1"
	args := make([]any, 0, 8)
	if f.Since != "" {
		q += " AND occurred_at >= ?"
		args = append(args, f.Since)
	}
	if f.Until != "" {
		q += " AND occurred_at <= ?"
		args = append(args, f.Until)
	}
	if f.Op != "" {
		q += " AND op = ?"
		args = append(args, f.Op)
	}
	if f.TargetKind != "" {
		q += " AND target_kind = ?"
		args = append(args, f.TargetKind)
	}
	if f.TargetID != 0 {
		q += " AND target_id = ?"
		args = append(args, f.TargetID)
	}
	if f.RequestID != "" {
		q += " AND request_id = ?"
		args = append(args, f.RequestID)
	}
	return q, args
}

// queryRows 是 Query / Export / QueryPage 的共享只读查询（最新优先）。
// limit<=0 表示不限（导出用）；offset>0 时按 id DESC 跳过前 offset 行（翻页用）。
func (s *Sink) queryRows(f Filter, limit, offset int) ([]Row, error) {
	where, args := auditWhere(f)
	q := "SELECT id,occurred_at,actor_type,actor_id,op,target_kind,target_id,result,error_code,request_id,detail_masked,duration_ms,prev_hash,hash " +
		"FROM audit_logs" + where
	if limit > 0 {
		q += " ORDER BY id DESC LIMIT ? OFFSET ?"
		args = append(args, limit, maxInt(offset, 0))
	} else {
		q += " ORDER BY id DESC"
	}

	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("audit query: %w", err)
	}
	defer rows.Close()
	out := make([]Row, 0, 256)
	for rows.Next() {
		var r Row
		if err := rows.Scan(&r.ID, &r.OccurredAt, &r.ActorType, &r.ActorID, &r.Op,
			&r.TargetKind, &r.TargetID, &r.Result, &r.ErrorCode, &r.RequestID,
			&r.DetailMasked, &r.DurationMs, &r.PrevHash, &r.Hash); err != nil {
			return nil, fmt.Errorf("audit scan: %w", err)
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func maxInt(a, b int) int {
	if a > b {
		return a
	}
	return b
}

// StatsFiltered 只做聚合（总量 / 按操作 / 按结果），不取行，避免为统计把整表拉进内存；
// WHERE 与 QueryPage / Export 同源，保证「总量 / 分页 / 导出行数」三处一致。
func (s *Sink) StatsFiltered(f Filter) (Stats, error) {
	where, args := auditWhere(f)
	res := Stats{ByOp: map[string]int{}, ByResult: map[string]int{}}
	if err := s.db.QueryRow("SELECT COUNT(1) FROM audit_logs"+where, args...).Scan(&res.Total); err != nil {
		return Stats{}, fmt.Errorf("audit stats total: %w", err)
	}
	for _, g := range []struct {
		col string
		dst map[string]int
	}{{"op", res.ByOp}, {"result", res.ByResult}} {
		rows, err := s.db.Query("SELECT "+g.col+", COUNT(1) FROM audit_logs"+where+" GROUP BY "+g.col, args...)
		if err != nil {
			return Stats{}, fmt.Errorf("audit stats %s: %w", g.col, err)
		}
		for rows.Next() {
			var k string
			var n int
			if err := rows.Scan(&k, &n); err != nil {
				rows.Close()
				return Stats{}, fmt.Errorf("audit stats %s scan: %w", g.col, err)
			}
			g.dst[k] = n
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return Stats{}, fmt.Errorf("audit stats %s: %w", g.col, err)
		}
	}
	return res, nil
}

// QueryPage 返回第 page 页（从 1 起）的审计行；size<=0 用默认 20，上限 100。
func (s *Sink) QueryPage(f Filter, page, size int) ([]Row, error) {
	if page < 1 {
		page = 1
	}
	if size <= 0 {
		size = AuditDefaultPageSize
	}
	if size > AuditMaxPageSize {
		size = AuditMaxPageSize
	}
	return s.queryRows(f, size, (page-1)*size)
}

// Query 只读查询审计日志（最新优先，受 Filter 限制）。永不修改数据。
func (s *Sink) Query(f Filter) ([]Row, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 100
	} else if limit > 500 {
		limit = 500
	}
	return s.queryRows(f, limit, 0)
}

// Export 只读导出审计日志（不受 Query 的 500 上限约束，供 CSV 导出）。永不修改数据。
func (s *Sink) Export(f Filter) ([]Row, error) {
	return s.queryRows(f, 0, 0)
}

// Event 只读查询单条审计事件（按 id）。永不修改数据。
func (s *Sink) Event(id int64) (Row, bool, error) {
	rows, err := s.db.Query(
		"SELECT id,occurred_at,actor_type,actor_id,op,target_kind,target_id,result,error_code,request_id,detail_masked,duration_ms,prev_hash,hash "+
			"FROM audit_logs WHERE id = ?", id)
	if err != nil {
		return Row{}, false, fmt.Errorf("audit event: %w", err)
	}
	defer rows.Close()
	if !rows.Next() {
		return Row{}, false, nil
	}
	var r Row
	if err := rows.Scan(&r.ID, &r.OccurredAt, &r.ActorType, &r.ActorID, &r.Op,
		&r.TargetKind, &r.TargetID, &r.Result, &r.ErrorCode, &r.RequestID,
		&r.DetailMasked, &r.DurationMs, &r.PrevHash, &r.Hash); err != nil {
		return Row{}, false, fmt.Errorf("audit event scan: %w", err)
	}
	return r, true, nil
}

// ApplyRetention 落实审计保留策略：审计表为 append-only（DEC-M5-04），本方法
// 不删除任何行，仅返回「早于 days 天、可被归档」的记录数（信息性），并视为策略已记录。
// days 非法（<30 或 >1825）返回错误，由调用方转 T-99。
func (s *Sink) ApplyRetention(days int) (int, error) {
	if days < 30 || days > 1825 {
		return 0, fmt.Errorf("retention days out of range [30,1825]: %d", days)
	}
	// 审计表为 append-only（DEC-M5-04）：保留策略仅「归档」语义，绝不 DELETE。
	// cutoff 在 Go 侧计算后用参数绑定传入（SQLite 的 strftime 修饰符不支持占位符）。
	cutoff := time.Now().UTC().Add(-time.Duration(days) * 24 * time.Hour).Format(time.RFC3339)
	var n int
	if err := s.db.QueryRow(
		"SELECT COUNT(*) FROM audit_logs WHERE occurred_at < ?", cutoff).Scan(&n); err != nil {
		return 0, fmt.Errorf("audit retention count: %w", err)
	}
	return n, nil
}

// Stats 只读聚合审计统计（按 op / result 计数 + 总量）。永不修改数据。
func (s *Sink) Stats() (Stats, error) {
	res := Stats{ByOp: map[string]int{}, ByResult: map[string]int{}}
	rows, err := s.db.Query("SELECT op,result,COUNT(*) FROM audit_logs GROUP BY op,result")
	if err != nil {
		return res, fmt.Errorf("audit stats: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var op, result string
		var n int
		if err := rows.Scan(&op, &result, &n); err != nil {
			return res, fmt.Errorf("audit stats scan: %w", err)
		}
		res.ByOp[op] += n
		res.ByResult[result] += n
		res.Total += n
	}
	return res, rows.Err()
}

// Count 返回审计日志总行数（只读），用于运维与测试校验落库量，不受 Query 的 Limit 上限约束。
func (s *Sink) Count() (int, error) {
	var n int
	if err := s.db.QueryRow("SELECT COUNT(*) FROM audit_logs").Scan(&n); err != nil {
		return 0, fmt.Errorf("audit count: %w", err)
	}
	return n, nil
}

// ClearAll 清空全部审计记录（审计页「日志清空」的运维出口）。请求交给唯一的单写 goroutine
// 串行执行：先把内存中在途事件刷盘，再 DELETE 全表，避免与批量写入交错出现「刚写入的行没删掉」。
// 清空后哈希链从 '0' 重新起链（flush 读链尾为空时即归零）。
// 这是 DEC-M5-04 append-only 的唯一例外，调用方必须二次确认，且清空动作本身仍会被审计留痕。
func (s *Sink) ClearAll() (int, error) {
	reply := make(chan clearResult, 1)
	select {
	case s.ctrl <- clearReq{reply: reply}:
	case <-s.done:
		return 0, fmt.Errorf("audit clear: sink stopped")
	case <-time.After(10 * time.Second):
		return 0, fmt.Errorf("audit clear: writer busy")
	}
	select {
	case r := <-reply:
		return r.Deleted, r.Err
	case <-time.After(30 * time.Second):
		return 0, fmt.Errorf("audit clear: timeout")
	}
}

// clearAllRows 只允许单写 goroutine 调用（与 flush 串行，天然无并发写）。
func (s *Sink) clearAllRows() (int, error) {
	res, err := s.db.Exec("DELETE FROM audit_logs")
	if err != nil {
		return 0, fmt.Errorf("audit clear: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("audit clear rows: %w", err)
	}
	return int(n), nil
}

// Shutdown 有界等待写 goroutine 排空剩余事件后停止（幂等）。
func (s *Sink) Shutdown(ctx context.Context) {
	s.once.Do(func() { close(s.done) })
	done := make(chan struct{})
	go func() { s.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}


