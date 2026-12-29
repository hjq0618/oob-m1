package pipeline

import (
	"context"
	"sync"
	"testing"
	"time"

	"oob-m1/internal/audit"
	"oob-m1/internal/store"
)

// fakeRunner 是测试用 ItemRunner：按 mode 决定行为，绝不触达任何真实 BMC / 网络。
//   - "ok":    始终返回成功
//   - "fail":  始终返回失败（用于验证逐项重试 / 终态失败）
//   - "block": 阻塞直到 ctx 取消（用于验证 CancelJob 提前退出）
type fakeRunner struct {
	mode  string
	mu    sync.Mutex
	calls map[int64]int
}

func (f *fakeRunner) RunItem(ctx context.Context, spec ItemSpec) RunResult {
	f.mu.Lock()
	if f.calls == nil {
		f.calls = map[int64]int{}
	}
	f.calls[spec.AssetID]++
	f.mu.Unlock()

	switch f.mode {
	case "ok":
		return RunResult{OK: true, Stage: ItemOK, Detail: "ok"}
	case "fail":
		return RunResult{OK: false, ErrorCode: "T-FAKE-FAIL", Detail: "fake fail"}
	case "block":
		<-ctx.Done()
		return RunResult{OK: false, ErrorCode: "T-CANCELLED", Detail: "cancelled"}
	default:
		return RunResult{OK: true, Stage: ItemOK}
	}
}

func (f *fakeRunner) callCount(aid int64) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.calls[aid]
}

// newTestService 为每个测试构造独立 DB（store.Open + Migrate）与审计 sink，并在
// 收尾时 Close 服务、Flush 审计、关闭 DB。返回服务与可注入的 fake runner。
func newTestService(t *testing.T, cfg PipelineConfig) (*Service, *fakeRunner) {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/pipe.db")
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	sink := audit.New(db)
	svc := NewService(db, nil, nil, nil, cfg, sink)
	fake := &fakeRunner{mode: "ok"}
	svc.SetRunner(fake)

	t.Cleanup(func() {
		svc.Close()
		sink.Shutdown(context.Background())
		_ = db.Close()
	})
	return svc, fake
}

// waitDone 轮询任务直到 completed / canceled，超时则失败。
func waitDone(t *testing.T, svc *Service, id string) PipelineView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		v, ok := svc.JobDetail(id)
		if ok && (v.Status == StatusCompleted || v.Status == StatusCanceled) {
			return v
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish in time", id)
	return PipelineView{}
}

func TestCreateJobRequiresAssetIDs(t *testing.T) {
	svc, _ := newTestService(t, PipelineConfig{MaxConcurrency: 4, AuditOnTransition: true})
	_, err := svc.CreateJob(PipelineSpec{Action: "power-on", AssetIDs: nil})
	if err == nil {
		t.Fatal("expected error when no asset ids given")
	}
}

// TestCreateJobFanout: 多资产 fan-out，全部成功，状态机到达终态成功。
func TestCreateJobFanout(t *testing.T) {
	svc, _ := newTestService(t, PipelineConfig{MaxConcurrency: 4, AuditOnTransition: true})

	ids := []int64{1, 2, 3, 5, 8}
	v, err := svc.CreateJob(PipelineSpec{Action: "power-on", AssetIDs: ids, Note: "smoke"})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	if v.Status != StatusQueued && v.Status != StatusRunning {
		t.Fatalf("initial status want queued/running, got %q", v.Status)
	}

	done := waitDone(t, svc, v.ID)
	if done.Status != StatusCompleted {
		t.Fatalf("want completed, got %q", done.Status)
	}
	if len(done.Items) != len(ids) {
		t.Fatalf("want %d items, got %d", len(ids), len(done.Items))
	}
	for _, it := range done.Items {
		if it.Stage != ItemOK {
			t.Fatalf("asset %d: want stage %q, got %q", it.AssetID, ItemOK, it.Stage)
		}
		if it.Attempts != 1 {
			t.Fatalf("asset %d: want attempts 1, got %d", it.AssetID, it.Attempts)
		}
		// 视图绝不暴露 bmc_ip / 口令 / 密文：仅 AssetID 合法。
		if it.AssetID == 0 && len(ids) > 0 {
			t.Fatalf("asset id should be preserved, got 0")
		}
	}
}

// TestPerItemRetry: 失败项在 PerItem 开启时重试，Attempts 达到 1+MaxRetries。
func TestPerItemRetry(t *testing.T) {
	cfg := PipelineConfig{
		MaxConcurrency:    2,
		AuditOnTransition: true,
		Retry:             RetryPolicy{MaxRetries: 2, Backoff: 0, PerItem: true},
	}
	svc, fake := newTestService(t, cfg)
	fake.mode = "fail"

	v, err := svc.CreateJob(PipelineSpec{Action: "power-on", AssetIDs: []int64{42}})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	done := waitDone(t, svc, v.ID)

	if len(done.Items) != 1 {
		t.Fatalf("want 1 item, got %d", len(done.Items))
	}
	it := done.Items[0]
	if it.Stage != ItemFailed {
		t.Fatalf("want stage %q, got %q", ItemFailed, it.Stage)
	}
	// 1 次初始 + 2 次重试 = 3 次调用。
	wantAttempts := 1 + cfg.Retry.MaxRetries
	if it.Attempts != wantAttempts {
		t.Fatalf("want attempts %d, got %d", wantAttempts, it.Attempts)
	}
	if fake.callCount(42) != wantAttempts {
		t.Fatalf("runner called %d times, want %d", fake.callCount(42), wantAttempts)
	}
}

// TestNoRetryWhenPerItemFalse: 关闭 PerItem 时失败项不重试，Attempts==1。
func TestNoRetryWhenPerItemFalse(t *testing.T) {
	cfg := PipelineConfig{
		MaxConcurrency:    2,
		AuditOnTransition: true,
		Retry:             RetryPolicy{MaxRetries: 5, Backoff: 0, PerItem: false},
	}
	svc, fake := newTestService(t, cfg)
	fake.mode = "fail"

	v, err := svc.CreateJob(PipelineSpec{Action: "power-on", AssetIDs: []int64{7}})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	done := waitDone(t, svc, v.ID)
	if done.Items[0].Attempts != 1 {
		t.Fatalf("want attempts 1 (no retry), got %d", done.Items[0].Attempts)
	}
	if fake.callCount(7) != 1 {
		t.Fatalf("runner called %d times, want 1", fake.callCount(7))
	}
}

// TestCancelJob: 运行中任务被取消，所有非终态项标记已取消，worker 提前退出。
func TestCancelJob(t *testing.T) {
	cfg := PipelineConfig{MaxConcurrency: 2, AuditOnTransition: true}
	svc, fake := newTestService(t, cfg)
	fake.mode = "block" // 阻塞直到 ctx 取消

	ids := []int64{1, 2, 3, 4}
	v, err := svc.CreateJob(PipelineSpec{Action: "power-on", AssetIDs: ids})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	// 立即取消：此时至少部分项在运行 / 待派发。
	if err := svc.CancelJob(v.ID); err != nil {
		t.Fatalf("CancelJob: %v", err)
	}
	done := waitDone(t, svc, v.ID)

	if done.Status != StatusCanceled {
		t.Fatalf("want canceled, got %q", done.Status)
	}
	for _, it := range done.Items {
		if it.Stage != ItemCancelled {
			t.Fatalf("asset %d: want stage %q, got %q", it.AssetID, ItemCancelled, it.Stage)
		}
	}
	// CancelJob 对未知 id 报错。
	if err := svc.CancelJob("nope"); err == nil {
		t.Fatal("CancelJob on unknown id should error")
	}
}

// TestListJobsAndDetail: 列表与详情反映状态，未知 id 返回 false。
func TestListJobsAndDetail(t *testing.T) {
	svc, _ := newTestService(t, PipelineConfig{MaxConcurrency: 4, AuditOnTransition: true})

	v, err := svc.CreateJob(PipelineSpec{Action: "probe", AssetIDs: []int64{1, 2}})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	waitDone(t, svc, v.ID)

	list := svc.ListJobs()
	if len(list) != 1 {
		t.Fatalf("want 1 job in list, got %d", len(list))
	}
	if list[0].ID != v.ID {
		t.Fatalf("list id mismatch: %q != %q", list[0].ID, v.ID)
	}
	got, ok := svc.JobDetail(v.ID)
	if !ok {
		t.Fatal("JobDetail should return true for existing job")
	}
	if got.Status != StatusCompleted {
		t.Fatalf("want completed, got %q", got.Status)
	}
	if _, ok := svc.JobDetail("missing"); ok {
		t.Fatal("JobDetail on missing id should return false")
	}
}

// TestUnknownAction: 默认 runner 对未知动作返回 T-UNKNOWN-ACTION（直接验证默认 runner）。
func TestUnknownAction(t *testing.T) {
	// 此处不依赖真实 service：db/svc 均为 nil，仅验证动作路由与未知动作分支。
	r := NewDefaultRunner(nil, nil, nil, nil)
	res := r.RunItem(context.Background(), ItemSpec{AssetID: 1, Action: "frobnicate"})
	if res.OK {
		t.Fatal("unknown action should fail")
	}
	if res.ErrorCode != "T-UNKNOWN-ACTION" {
		t.Fatalf("want T-UNKNOWN-ACTION, got %q", res.ErrorCode)
	}
	resOK := r.RunItem(context.Background(), ItemSpec{AssetID: 1, Action: "probe"})
	if !resOK.OK {
		t.Fatalf("probe should succeed, got %+v", resOK)
	}
}

// TestRebuildFromAudit: 扫描审计，缺失终态的 batch 活动标记为 interrupted；
// 已完成任务不被视为中断。
func TestRebuildFromAudit(t *testing.T) {
	svc, _ := newTestService(t, PipelineConfig{MaxConcurrency: 4, AuditOnTransition: true})

	// 一个正常完成任务：会写入 pipeline_create + pipeline_update(ok) → 终态 → 不重建。
	v, err := svc.CreateJob(PipelineSpec{Action: "probe", AssetIDs: []int64{1, 2}})
	if err != nil {
		t.Fatalf("CreateJob: %v", err)
	}
	waitDone(t, svc, v.ID)

	// 注入一条「有起点但无终态」的 batch 审计记录，模拟进程退出前中断。
	db := svc.db
	if _, err := db.Exec(
		"INSERT INTO audit_logs (occurred_at,actor_type,actor_id,op,target_kind,target_id,result,prev_hash,hash) " +
			"VALUES ('2026-01-01T00:00:00Z','unauthenticated-local','local-single-tenant','pipeline_create','batch',999,'ok','0','deadbeef')"); err != nil {
		t.Fatalf("inject interrupted audit row: %v", err)
	}

	views := svc.RebuildFromAudit()
	// 已完成任务不应出现；被中断的 target_id=999 应出现且 status=interrupted。
	var foundInterrupted bool
	for _, vw := range views {
		if vw.ID == v.ID {
			t.Fatalf("completed job %s should not be reconstructed", v.ID)
		}
		if vw.ID == "999" {
			foundInterrupted = true
			if vw.Status != StatusInterrupted {
				t.Fatalf("want interrupted, got %q", vw.Status)
			}
		}
	}
	if !foundInterrupted {
		t.Fatal("expected interrupted reconstruction for target_id 999")
	}
}

// TestRebuildFromAuditEmpty: 空库返回空切片且不 panic。
func TestRebuildFromAuditEmpty(t *testing.T) {
	svc, _ := newTestService(t, PipelineConfig{MaxConcurrency: 4, AuditOnTransition: true})
	views := svc.RebuildFromAudit()
	if views == nil {
		t.Fatal("RebuildFromAudit must return non-nil slice")
	}
}
