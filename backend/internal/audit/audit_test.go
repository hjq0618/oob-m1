package audit

import (
	"context"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"oob-m1/internal/store"
)

func newTestSink(t *testing.T) (*Sink, func()) {
	t.Helper()
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "audit_test.db")
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	s := New(db)
	cleanup := func() {
		s.Shutdown(context.Background())
		_ = db.Close()
	}
	return s, cleanup
}

func baseEvent(op, result string) Event {
	return Event{
		ActorType:  "unauthenticated-local",
		ActorID:    "local-single-tenant",
		Op:         op,
		TargetKind: "asset",
		TargetID:   1,
		Result:     result,
	}
}

// TestHashChainContinuity 验证防篡改链：首行 prev_hash='0'，后续每行 PrevHash 等于前驱 Hash。
func TestHashChainContinuity(t *testing.T) {
	s, cleanup := newTestSink(t)
	defer cleanup()

	s.Log(baseEvent("create", "ok"))
	s.Log(baseEvent("update", "ok"))
	s.Log(baseEvent("delete", "fail"))
	s.Shutdown(context.Background())

	rows, err := s.Query(Filter{Limit: 100})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(rows) != 3 {
		t.Fatalf("want 3 rows, got %d", len(rows))
	}
	// 最新优先：rows[0]=delete, rows[1]=update, rows[2]=create
	if rows[0].Op != "delete" || rows[1].Op != "update" || rows[2].Op != "create" {
		t.Fatalf("unexpected order: %s %s %s", rows[0].Op, rows[1].Op, rows[2].Op)
	}
	if rows[2].PrevHash != "0" {
		t.Fatalf("first row prev_hash want '0', got %q", rows[2].PrevHash)
	}
	if rows[0].PrevHash != rows[1].Hash {
		t.Fatalf("chain broken between delete and update")
	}
	if rows[1].PrevHash != rows[2].Hash {
		t.Fatalf("chain broken between update and create")
	}
	if len(rows[0].Hash) != 64 {
		t.Fatalf("hash want 64 hex chars, got %d", len(rows[0].Hash))
	}
}

// TestNonBlockingAndNoLoss 验证 Log 非阻塞且事件要么落库要么被计数丢弃，绝不静默丢失。
func TestNonBlockingAndNoLoss(t *testing.T) {
	s, cleanup := newTestSink(t)
	defer cleanup()

	const n = sinkCap + 200
	for i := 0; i < n; i++ {
		s.Log(baseEvent("probe", "ok"))
	}
	s.Shutdown(context.Background())

	// Shutdown 已排空 channel 并最后一次刷盘：所有被接受的事件必落库，被拒（满）事件必计数。
	// 二者之和恒等于 n，与 Query 的 Limit 上限无关，故用 Count() 而非受 Limit 钳制的结果集。
	written, err := s.Count()
	if err != nil {
		t.Fatalf("count: %v", err)
	}
	if int64(written)+s.DropCount() != n {
		t.Fatalf("loss invariant broken: written=%d drop=%d total=%d",
			written, s.DropCount(), n)
	}
}

// TestQueryFilter 验证只读过滤（按 op）正确。
func TestQueryFilter(t *testing.T) {
	s, cleanup := newTestSink(t)
	defer cleanup()

	s.Log(baseEvent("create", "ok"))
	s.Log(baseEvent("create", "fail"))
	s.Log(baseEvent("delete", "ok"))
	s.Shutdown(context.Background())

	rows, err := s.Query(Filter{Op: "create", Limit: 50})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("want 2 create rows, got %d", len(rows))
	}
}

// TestStats 验证只读聚合（按 op / result 计数 + 总量）。
func TestStats(t *testing.T) {
	s, cleanup := newTestSink(t)
	defer cleanup()

	s.Log(baseEvent("create", "ok"))
	s.Log(baseEvent("create", "fail"))
	s.Log(baseEvent("delete", "ok"))
	s.Shutdown(context.Background())

	st, err := s.Stats()
	if err != nil {
		t.Fatalf("stats: %v", err)
	}
	if st.Total != 3 {
		t.Fatalf("want total 3, got %d", st.Total)
	}
	if st.ByOp["create"] != 2 {
		t.Fatalf("want create 2, got %d", st.ByOp["create"])
	}
	if st.ByResult["ok"] != 2 {
		t.Fatalf("want ok 2, got %d", st.ByResult["ok"])
	}
}

// -----------------------------------------------------------------------------
// 事后篡改检测（M5-R-04 缓解措施「append-only / 不可篡改」的有效性证明）
//
// 与 TestHashChainContinuity 的分工：那条只验证「写入时」链连续（每行 prev_hash
// 等于前一行 hash），证明不了「事后有人改了数据能被发现」。本组测试在链写入完成
// 之后**绕过 Sink 写入路径、直接用 SQL 改库**，再断言校验器能检出。
//
// 关键分工说明：配套归档校验脚本 scripts/audit_archive.py 只校验 prev_hash 的
// **指向关系**，不复算 hash 内容。因此篡改**表尾最后一行**时（无后继行可比对）
// 脚本检不出，只能靠本文件里基于生产 hashOf 的**复算**发现 —— 见子测试「表尾末行」。
// -----------------------------------------------------------------------------

// chainProblemKind 标识链校验发现的异常类型。
type chainProblemKind string

const (
	// problemHashMismatch：本行字段被改、hash 列未改 —— 用 hashOf 复算后与库中 hash 不符。
	problemHashMismatch chainProblemKind = "hash_recompute_mismatch"
	// problemPrevHashBreak：prev_hash 指向断裂 —— 前驱行缺失或前驱行 hash 与预期不符。
	problemPrevHashBreak chainProblemKind = "prev_hash_break"
	// problemBadTimestamp：occurred_at 已无法按 RFC3339 解析（本身即篡改痕迹）。
	problemBadTimestamp chainProblemKind = "bad_occurred_at"
)

// chainProblem 是一条可定位到具体 id 的链异常。
type chainProblem struct {
	ID   int64
	Kind chainProblemKind
	Note string
}

func (p chainProblem) String() string {
	return fmt.Sprintf("{id=%d kind=%s %s}", p.ID, p.Kind, p.Note)
}

// verifyAuditChain 是「事后篡改检测器」：按 id 升序遍历整张审计表，
//  1. 用**生产代码同一个** hashOf（audit.go 的 hashOf，本包私有函数）复算每行 hash 并与库中存值比对 ——
//     能抓到「改了字段没改 hash」，且**不依赖后继行存在**（表尾行同样覆盖）；
//  2. 校验 prev_hash 指向连续性（prev_hash 应等于上一行的 hash，首行为 "0"）——
//     能抓到「整行被删除」，这类篡改各剩余行自身 hash 仍自洽，只有连续性会断。
//
// 返回 nil 表示链完好；非 nil 时逐条列出可疑行，便于断言定位到 id 与字段。
// 注意：这里刻意不另写一份「看起来一样」的哈希实现，否则测的是测试自己。
func verifyAuditChain(t *testing.T, s *Sink) []chainProblem {
	t.Helper()
	rows, err := s.Export(Filter{}) // 不限行数（最新优先）
	if err != nil {
		t.Fatalf("export for chain verify: %v", err)
	}
	// 翻转为 id 升序，便于按链方向遍历。
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}

	var problems []chainProblem
	expectPrev := "0"
	for _, r := range rows {
		if r.PrevHash != expectPrev {
			problems = append(problems, chainProblem{ID: r.ID, Kind: problemPrevHashBreak,
				Note: fmt.Sprintf("prev_hash 指向断裂：库中=%q 期望=%q（前驱行缺失，或前驱行 hash 被改）",
					r.PrevHash, expectPrev)})
		}
		occ, perr := time.Parse(time.RFC3339, r.OccurredAt)
		if perr != nil {
			problems = append(problems, chainProblem{ID: r.ID, Kind: problemBadTimestamp,
				Note: fmt.Sprintf("occurred_at=%q 无法解析为 RFC3339: %v", r.OccurredAt, perr)})
			expectPrev = r.Hash
			continue
		}
		// 从库中读回的字段重建 Event，用生产 hashOf 复算。
		recomputed := hashOf(r.PrevHash, Event{
			OccurredAt: occ, ActorType: r.ActorType, ActorID: r.ActorID,
			Op: r.Op, TargetKind: r.TargetKind, TargetID: r.TargetID,
			Result: r.Result, ErrorCode: r.ErrorCode, RequestID: r.RequestID,
			DetailMasked: r.DetailMasked, DurationMs: r.DurationMs,
		})
		if recomputed != r.Hash {
			problems = append(problems, chainProblem{ID: r.ID, Kind: problemHashMismatch,
				Note: fmt.Sprintf("hash 复算不一致（本行字段被篡改、hash 列未改）：库中=%s 复算=%s "+
					"[actor_type=%q op=%q target_kind=%q target_id=%d result=%q error_code=%q request_id=%q detail_masked=%q duration_ms=%d]",
					r.Hash, recomputed, r.ActorType, r.Op, r.TargetKind, r.TargetID,
					r.Result, r.ErrorCode, r.RequestID, r.DetailMasked, r.DurationMs)})
		}
		expectPrev = r.Hash
	}
	return problems
}

// seedAuditChain 写入 n 条审计记录并等待刷盘，返回按 id 升序的行（链已成形）。
// 每条记录的字段两两可区分，避免「改了这个字段恰好等于原值」导致检测假阴性。
func seedAuditChain(t *testing.T, s *Sink, n int) []Row {
	t.Helper()
	ops := []string{"create", "update", "probe", "export", "import", "delete"} // 均属 ck_audit_op 枚举
	if n > len(ops) {
		t.Fatalf("seedAuditChain: n=%d 超过可用 op 枚举长度 %d", n, len(ops))
	}
	for i := 0; i < n; i++ {
		e := baseEvent(ops[i], "ok")
		e.TargetID = int64(100 + i)
		e.RequestID = fmt.Sprintf("req-%d", i)
		e.DetailMasked = fmt.Sprintf(`{"seq":%d,"note":"original-%d"}`, i, i)
		e.DurationMs = int64(i + 1)
		e.OccurredAt = time.Date(2026, 11, 11, 22, 0, i, 0, time.UTC)
		s.Log(e)
	}
	s.Shutdown(context.Background()) // 排空并最后一次刷盘，之后链不再变化

	rows, err := s.Export(Filter{})
	if err != nil {
		t.Fatalf("export seeded chain: %v", err)
	}
	if len(rows) != n {
		t.Fatalf("seedAuditChain: want %d rows, got %d", n, len(rows))
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	return rows
}

// assertChainClean 断言校验器在「未被篡改」时报告为空 —— 防检测器恒真（假阳性）。
func assertChainClean(t *testing.T, s *Sink, stage string) {
	t.Helper()
	if got := verifyAuditChain(t, s); len(got) != 0 {
		t.Fatalf("%s：链完好却被判为篡改（校验器假阳性），实际检出 %d 处: %v", stage, len(got), got)
	}
}

// TestAudit_HashChainTamperDetected 验证「事后篡改」可被发现，覆盖三种典型篡改。
func TestAudit_HashChainTamperDetected(t *testing.T) {
	// A. 中间行字段被改、hash 列未改 → 靠 hash 复算检出。
	t.Run("中间行字段被篡改", func(t *testing.T) {
		s, cleanup := newTestSink(t)
		defer cleanup()
		rows := seedAuditChain(t, s, 5)
		assertChainClean(t, s, "篡改前基线")

		victim := rows[2] // 5 行里的中间行
		const tamperedDetail = `{"seq":99,"note":"TAMPERED-middle"}`
		// 绕过 Sink 写入路径，直接改库：只改字段，**不动 hash 列**（真实篡改者的做法）。
		if _, err := s.db.Exec(
			"UPDATE audit_logs SET detail_masked = ? WHERE id = ?", tamperedDetail, victim.ID); err != nil {
			t.Fatalf("模拟篡改 audit_logs.detail_masked (id=%d): %v", victim.ID, err)
		}

		got := verifyAuditChain(t, s)
		if len(got) != 1 {
			t.Fatalf("id=%d 的 detail_masked 被改为 %q、hash 未改，应恰好检出 1 处篡改，实际 %d 处: %v",
				victim.ID, tamperedDetail, len(got), got)
		}
		if got[0].ID != victim.ID {
			t.Fatalf("应定位到被篡改的 id=%d，实际定位到 id=%d: %v", victim.ID, got[0].ID, got[0])
		}
		if got[0].Kind != problemHashMismatch {
			t.Fatalf("id=%d 的 detail_masked 被篡改，应检出 %s，实际 %s: %v",
				victim.ID, problemHashMismatch, got[0].Kind, got[0])
		}
	})

	// B. 表尾最后一行字段被改、hash 列未改 → 无后继行可比对，只能靠 hash 复算检出。
	//    这是 Python 归档脚本（只校验 prev_hash 指向）检不出的场景，故为本测试的重点。
	t.Run("表尾末行字段被篡改", func(t *testing.T) {
		s, cleanup := newTestSink(t)
		defer cleanup()
		rows := seedAuditChain(t, s, 4)
		assertChainClean(t, s, "篡改前基线")

		victim := rows[len(rows)-1] // 表尾：其后没有任何行
		const tamperedDetail = `{"seq":99,"note":"TAMPERED-tail"}`
		if _, err := s.db.Exec(
			"UPDATE audit_logs SET detail_masked = ? WHERE id = ?", tamperedDetail, victim.ID); err != nil {
			t.Fatalf("模拟篡改 audit_logs.detail_masked (id=%d): %v", victim.ID, err)
		}

		got := verifyAuditChain(t, s)
		if len(got) == 0 {
			t.Fatalf("表尾行 id=%d 的 detail_masked 被改为 %q、hash 未改，却未检出篡改（检测失效）",
				victim.ID, tamperedDetail)
		}
		if len(got) != 1 {
			t.Fatalf("表尾行 id=%d 被篡改，应恰好检出 1 处（hash 复算不一致），实际 %d 处: %v",
				victim.ID, len(got), got)
		}
		if got[0].ID != victim.ID || got[0].Kind != problemHashMismatch {
			t.Fatalf("表尾行 id=%d 被篡改，应检出 id=%d 的 %s（表尾无后继行，不可能靠 prev_hash 检出），实际 %v",
				victim.ID, victim.ID, problemHashMismatch, got[0])
		}
	})

	// C. 整行被删除 → 各剩余行自身 hash 仍自洽，只有 prev_hash 指向会断。
	t.Run("删除中间行", func(t *testing.T) {
		s, cleanup := newTestSink(t)
		defer cleanup()
		rows := seedAuditChain(t, s, 5)
		assertChainClean(t, s, "删除前基线")

		victim := rows[2]   // 被删除的中间行
		follower := rows[3] // 缺口后的第一行：其 prev_hash 将指向一个不存在的 hash
		if _, err := s.db.Exec("DELETE FROM audit_logs WHERE id = ?", victim.ID); err != nil {
			t.Fatalf("模拟删除 audit_logs (id=%d): %v", victim.ID, err)
		}

		got := verifyAuditChain(t, s)
		if len(got) != 1 {
			t.Fatalf("删除 id=%d 后应恰好检出 1 处 prev_hash 断裂，实际 %d 处: %v", victim.ID, len(got), got)
		}
		if got[0].ID != follower.ID || got[0].Kind != problemPrevHashBreak {
			t.Fatalf("删除 id=%d 后应检出 id=%d 的 %s（缺口后首行链断裂），实际 %v",
				victim.ID, follower.ID, problemPrevHashBreak, got[0])
		}
	})
}

// TestAuditKindAuditAccepted 验证 target_kind=audit 可写入并按 kind 过滤查回。
// target_kind 在 002 表结构中无 CHECK 约束（自由 TEXT），新增 kind 不需要结构迁移。
func TestAuditKindAuditAccepted(t *testing.T) {
	s, cleanup := newTestSink(t)
	defer cleanup()

	s.Log(Event{
		ActorType:  "unauthenticated-local",
		ActorID:    "local-single-tenant",
		Op:         "export",
		TargetKind: "audit",
		TargetID:   0,
		Result:     "ok",
	})
	s.Shutdown(context.Background())

	rows, err := s.Query(Filter{TargetKind: "audit", Limit: 50})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(rows) != 1 || rows[0].TargetKind != "audit" || rows[0].Op != "export" {
		t.Fatalf("kind=audit 记录未落库 / 不可按 kind 过滤: %+v", rows)
	}
}

// TestAuditM5OpEnum 验证 M5 扩展的 pipeline_* op 可被写入（ck_audit_op 通过）。
func TestAuditM5OpEnum(t *testing.T) {
	s, cleanup := newTestSink(t)
	defer cleanup()

	for _, op := range []string{
		"pipeline_create", "pipeline_update", "pipeline_retry",
		"pipeline_skip", "pipeline_cancel",
	} {
		s.Log(Event{
			ActorType: "unauthenticated-local", ActorID: "local-single-tenant",
			Op: op, TargetKind: "batch", TargetID: 7, Result: "ok",
		})
	}
	s.Shutdown(context.Background())

	rows, err := s.Query(Filter{Limit: 50})
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	if len(rows) != 5 {
		t.Fatalf("want 5 pipeline rows, got %d", len(rows))
	}
}
