package audit

import (
	"context"
	"testing"
	"time"
)

// TestQueryPageAndFilteredStats 守护审计查询页的分页口径：
//   - QueryPage 按 id DESC 稳定翻页，页内不重不漏，末页取余；
//   - StatsFiltered 的总量 / 聚合与 Export 同一 WHERE，保证「总量、分页、导出」三处一致；
//   - 筛选条件（op）同时作用于三者。
func TestQueryPageAndFilteredStats(t *testing.T) {
	s, cleanup := newTestSink(t)
	defer cleanup()

	const n = 25
	for i := 0; i < n; i++ {
		op := "update"
		if i%5 == 0 {
			op = "create"
		}
		s.Log(baseEvent(op, "ok"))
	}
	s.Shutdown(context.Background())

	// 全量：3 页（10/10/5），页内 id 递减且与上一页不重叠。
	var seen []int64
	for page := 1; page <= 3; page++ {
		rows, err := s.QueryPage(Filter{}, page, 10)
		if err != nil {
			t.Fatalf("QueryPage page=%d: %v", page, err)
		}
		wantLen := 10
		if page == 3 {
			wantLen = 5
		}
		if len(rows) != wantLen {
			t.Fatalf("page=%d want %d rows, got %d", page, wantLen, len(rows))
		}
		for i := 1; i < len(rows); i++ {
			if rows[i-1].ID <= rows[i].ID {
				t.Fatalf("page=%d rows not id DESC: %d then %d", page, rows[i-1].ID, rows[i].ID)
			}
		}
		seen = append(seen, rows[0].ID)
	}
	// 第 4 页越界应返回空集而非报错（handler 侧会先把页码夹到页数内）。
	rows, err := s.QueryPage(Filter{}, 4, 10)
	if err != nil {
		t.Fatalf("QueryPage page=4: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("page=4 want 0 rows, got %d", len(rows))
	}

	stats, err := s.StatsFiltered(Filter{})
	if err != nil {
		t.Fatalf("StatsFiltered: %v", err)
	}
	if stats.Total != n {
		t.Fatalf("StatsFiltered total want %d, got %d", n, stats.Total)
	}
	exported, err := s.Export(Filter{})
	if err != nil {
		t.Fatalf("Export: %v", err)
	}
	if len(exported) != stats.Total {
		t.Fatalf("Export rows %d != StatsFiltered total %d", len(exported), stats.Total)
	}
	// 聚合与按行求和一致（翻成中文之前比较落库代码计数）。
	byOp := map[string]int{}
	for _, r := range exported {
		byOp[r.Op]++
	}
	for op, want := range byOp {
		if stats.ByOp[op] != want {
			t.Fatalf("ByOp[%s] want %d, got %d", op, want, stats.ByOp[op])
		}
	}

	// 筛选 op=create：总量 = ceil(n/5) = 5，分页与导出同口径。
	f := Filter{Op: "create"}
	fs, err := s.StatsFiltered(f)
	if err != nil {
		t.Fatalf("StatsFiltered(op): %v", err)
	}
	if fs.Total != 5 {
		t.Fatalf("filtered total want 5, got %d", fs.Total)
	}
	fe, err := s.Export(f)
	if err != nil {
		t.Fatalf("Export(op): %v", err)
	}
	if len(fe) != fs.Total {
		t.Fatalf("filtered export %d != filtered total %d", len(fe), fs.Total)
	}
	page1, err := s.QueryPage(f, 1, 20)
	if err != nil {
		t.Fatalf("QueryPage(op): %v", err)
	}
	if len(page1) != 5 {
		t.Fatalf("filtered page1 want 5, got %d", len(page1))
	}
	for _, r := range page1 {
		if r.Op != "create" {
			t.Fatalf("filtered page leaked op=%q", r.Op)
		}
	}
}

// TestClearAllDeletesRowsAndRestartsChain 守护审计页「日志清空」：
//   - ClearAll 在单写 goroutine 串行执行，先把在途事件刷盘再 DELETE，返回删除行数；
//   - 清空后表为空，之后再写入的行以 prev_hash='0' 重新起链（不会接在已删的链尾上）。
func TestClearAllDeletesRowsAndRestartsChain(t *testing.T) {
	s, cleanup := newTestSink(t)
	defer cleanup()

	const n = 12
	for i := 0; i < n; i++ {
		s.Log(baseEvent("update", "ok"))
	}
	waitCount(t, s, n)

	// 清空前再塞一条在途事件：ClearAll 必须先刷盘再删，否则这条会漏删。
	s.Log(baseEvent("create", "ok"))
	deleted, err := s.ClearAll()
	if err != nil {
		t.Fatalf("ClearAll: %v", err)
	}
	if deleted != n+1 {
		t.Fatalf("ClearAll deleted want %d, got %d", n+1, deleted)
	}
	waitCount(t, s, 0)

	// 清空后新写入的行必须从 '0' 起链。
	s.Log(baseEvent("update", "ok"))
	waitCount(t, s, 1)
	rows, err := s.QueryPage(Filter{}, 1, 10)
	if err != nil {
		t.Fatalf("QueryPage after clear: %v", err)
	}
	if len(rows) != 1 {
		t.Fatalf("after clear want 1 row, got %d", len(rows))
	}
	if rows[0].PrevHash != "0" {
		t.Fatalf("first row after clear prev_hash want \"0\", got %q", rows[0].PrevHash)
	}
}

// waitCount 轮询等待落库行数达到 want（sink 异步批量刷盘，最多等 3 秒）。
func waitCount(t *testing.T, s *Sink, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		n, err := s.Count()
		if err != nil {
			t.Fatalf("Count: %v", err)
		}
		if n == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("audit count want %d, got %d (timeout)", want, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

