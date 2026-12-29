package web

// handler_audit_export_test.go —— F 组审计缺口修复（/audit/export 登记）。
//
// F1：POST /audit/export 登记为 op=export、target_kind=audit；成功记 result=ok，
// 记录含 actor / 时间 / 筛选参数摘要。
// F2：导出失败（查询失败 / CSV 写文件失败）同样记 result=fail，错误码进
// error_code 与摘要；对客响应契约保持 D-05（200 + T-97 Toast，不新增 4xx/5xx）。
//
// 边界：SOL 会话登记明确不在本轮范围（见交付说明未做项）。

import (
	"context"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/audit"
	"oob-m1/internal/store"
)

// TestAuditExport_PlanMapsToExportAudit —— 路由模板 /audit/export 必须映射为
// op=export、target_kind=audit；未登记则导出全程不落审计（QA D-02 同类缺口）。
func TestAuditExport_PlanMapsToExportAudit(t *testing.T) {
	plan, ok := auditPlanFor(http.MethodPost, "/audit/export")
	if !ok {
		t.Fatal("/audit/export 未登记审计计划")
	}
	if plan.Op != "export" || plan.Kind != "audit" {
		t.Fatalf("计划应为 {export, audit}，得到 %+v", plan)
	}
}

// TestAuditExport_RecordsOkAudit —— 成功导出落一条 ok 审计：含 actor/时间/参数摘要；
// 下拉含 audit；按 target_kind=audit 筛选能查回该记录。
func TestAuditExport_RecordsOkAudit(t *testing.T) {
	e := newTestEnv(t)
	const ct = "application/x-www-form-urlencoded"

	form := url.Values{
		"since":      {"2026-01-02T03:04"},
		"until":      {"2026-01-02T04:05"},
		"op":         {"create"},
		"target_id":  {"7"},
		"request_id": {"req-export-1"},
	}
	w := req(t, e.router, http.MethodPost, "/audit/export", testHost, csrfHeader(e),
		formBody(form), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /audit/export → %d，期望 200", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal("成功导出必须 Content-Disposition: attachment")
	}

	e.sink.Shutdown(context.Background())
	rows, err := e.sink.Query(audit.Filter{Op: "export", TargetKind: "audit", Limit: 50})
	if err != nil {
		t.Fatalf("查询导出审计失败: %v", err)
	}
	var found *audit.Row
	for i := range rows {
		r := rows[i]
		if r.Op == "export" && r.TargetKind == "audit" && r.Result == "ok" {
			found = &rows[i]
			break
		}
	}
	if found == nil {
		t.Fatal("成功导出未落 op=export / kind=audit / result=ok 审计记录")
	}
	if found.ActorType == "" || found.ActorID == "" || found.OccurredAt == "" {
		t.Fatalf("审计记录缺 actor/时间字段: %+v", found)
	}
	// 参数摘要：回显提交的公开筛选参数，绝不含凭据/口令/正文。
	for _, want := range []string{
		`"since":"2026-01-02T03:04"`,
		`"until":"2026-01-02T04:05"`,
		`"op":"create"`,
		`"target_id":"7"`,
		`"request_id":"req-export-1"`,
	} {
		if !strings.Contains(found.DetailMasked, want) {
			t.Fatalf("参数摘要缺 %q，实际 %q", want, found.DetailMasked)
		}
	}

	// 下拉含 audit；按 kind=audit 筛选的页面能查回这条导出记录。
	w = req(t, e.router, http.MethodGet, "/audit?target_kind=audit", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /audit?target_kind=audit → %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `value="audit"`) {
		t.Fatal("目标类型下拉缺少 audit 选项")
	}
	if !strings.Contains(body, `>导出<`) {
		t.Fatal("按 kind=audit 筛选未查回导出记录")
	}
}

// TestAuditExport_RecordsFailAudit —— 导出失败经 auditTrail 记 result=fail：
// 错误码进 error_code 与摘要。下游出口与 handleAuditExport 的 T-97 失败分支一致
// （toastResponse 写 ctxAuditFail）；本用例用最小路由复现该失败出口，验证中间件
// 对 export/audit 计划的 fail 判定与落库。
func TestAuditExport_RecordsFailAudit(t *testing.T) {
	e := newTestEnv(t)
	const ct = "application/x-www-form-urlencoded"

	r := gin.New()
	r.POST("/audit/export", e.app.auditTrail, func(c *gin.Context) {
		e.app.toastResponse(c, "T-97")
	})

	w := req(t, r, http.MethodPost, "/audit/export", testHost, csrfHeader(e),
		formBody(url.Values{"op": {"create"}}), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("失败出口契约应为 200（D-05），得到 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), Text("T-97")) {
		t.Fatal("失败出口应下发 T-97 Toast 文案")
	}

	e.sink.Shutdown(context.Background())
	rows, err := e.sink.Query(audit.Filter{Op: "export", TargetKind: "audit", Limit: 50})
	if err != nil {
		t.Fatalf("查询失败审计失败: %v", err)
	}
	var fail *audit.Row
	for i := range rows {
		r := rows[i]
		if r.Op == "export" && r.TargetKind == "audit" && r.Result == "fail" {
			fail = &rows[i]
			break
		}
	}
	if fail == nil {
		t.Fatal("导出失败未落 op=export / kind=audit / result=fail 审计记录")
	}
	if fail.ErrorCode != "T-97" {
		t.Fatalf("失败记录 error_code 应为 T-97，得到 %q", fail.ErrorCode)
	}
	if !strings.Contains(fail.DetailMasked, `"error":"T-97"`) {
		t.Fatalf("失败摘要应附错误码，实际 %q", fail.DetailMasked)
	}
}

// TestAuditExport_FailContractPreserved —— 真实 handler 在查询失败（库已关闭）时：
// 仍按 D-05 契约返回 200 + T-97 Toast，不下发 attachment；响应契约不得因补审计而改变。
// 说明：sink 与导出查询共用同一连接，连接关闭时审计落库也会失败，故本用例只断言
// 对客契约；fail 的落库判定由 TestAuditExport_RecordsFailAudit 在健康库上覆盖。
func TestAuditExport_FailContractPreserved(t *testing.T) {
	e := newTestEnv(t)

	db2, err := store.Open(t.TempDir() + "/audit-export-fail.db")
	if err != nil {
		t.Fatalf("备用临时库打开失败: %v", err)
	}
	if err := store.Migrate(db2); err != nil {
		t.Fatalf("备用临时库迁移失败: %v", err)
	}
	sink2 := audit.New(db2)
	t.Cleanup(func() { sink2.Shutdown(context.Background()) })
	_ = db2.Close() // 关闭底层连接，使 Export 查询失败
	e.app.SetAudit(sink2)

	const ct = "application/x-www-form-urlencoded"
	w := req(t, e.router, http.MethodPost, "/audit/export", testHost, csrfHeader(e),
		formBody(url.Values{}), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("查询失败契约应为 200（D-05），得到 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), Text("T-97")) {
		t.Fatal("查询失败应下发 T-97 Toast 文案")
	}
	if got := w.Header().Get("Content-Disposition"); got != "" {
		t.Fatalf("失败导出不得下发 attachment，实际 %q", got)
	}
}
