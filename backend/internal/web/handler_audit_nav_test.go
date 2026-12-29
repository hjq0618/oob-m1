package web

// handler_audit_nav_test.go —— 「审计日志导航不能点」回归测试（QA #121）。
//
// 根因：handleAuditPage 的 isHX 分支原先无条件下发
//   HX-Retarget: #audit-query + HX-Reswap: outerHTML
// 顶部导航 hx-target="#main"（htmx 实际下发 HX-Target: main，元素 id 不带 #），
// 此时当前 DOM 中并不存在 #audit-query（该 id 只在进入审计页后才有），
// htmx 找不到交换目标 → 200 但页面无任何变化，表现为「点了没反应」。
// 页内筛选来自 #audit-query，该 retarget 才有意义且属 M5 冻结契约，必须保留。
//
// 本文件断言修复后的行为矩阵，防止复发。

import (
	"io/fs"
	"net/http"
	"strings"
	"testing"

	"oob-m1/internal/pipeline"
)

// navFirstID 返回 HTML 片段中第一个 id="..." 的值（根 id）。
func navFirstID(s string) string {
	i := strings.Index(s, `id="`)
	if i < 0 {
		return ""
	}
	rest := s[i+4:]
	j := strings.Index(rest, `"`)
	if j < 0 {
		return ""
	}
	return rest[:j]
}

// navHXHeaders 构造一组 htmx 请求头。
func navHXHeaders(extra map[string]string) map[string]string {
	h := map[string]string{"HX-Request": "true"}
	for k, v := range extra {
		h[k] = v
	}
	return h
}

// TestAuditNav_FromMainNoBadRetarget —— 顶部导航（#main）不得 retarget 到
// 当前 DOM 不存在的 #audit-query；否则 htmx 无目标可换，页面 200 却毫无变化。
// 同时覆盖 htmx 真实格式 "main"、容错格式 "#main" 与大小写变体。
func TestAuditNav_FromMainNoBadRetarget(t *testing.T) {
	e := newTestEnv(t)
	for _, ht := range []string{"main", "#main", "MAIN", " Main "} {
		w := req(t, e.router, http.MethodGet, "/audit", testHost,
			navHXHeaders(map[string]string{"HX-Target": ht}), nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("HX-Target=%q：GET /audit → %d，期望 200", ht, w.Code)
		}
		if got := w.Header().Get("HX-Retarget"); got != "" {
			t.Fatalf("HX-Target=%q：导航响应不得带 HX-Retarget（尤其不能是 #audit-query），实际 %q", ht, got)
		}
		if got := w.Header().Get("HX-Reswap"); got != "" {
			t.Fatalf("HX-Target=%q：导航响应不得覆盖 HX-Reswap，实际 %q（应由导航的 hx-swap=innerHTML 决定）", ht, got)
		}
		body := w.Body.String()
		if strings.Contains(body, "<html") {
			t.Fatalf("HX-Target=%q：导航响应必须是可塞进 #main 的片段，不能是整页 HTML", ht)
		}
		if navFirstID(body) != "audit-query" {
			t.Fatalf("HX-Target=%q：片段根 id 应为 audit-query，实际 %q", ht, navFirstID(body))
		}
	}
}

// TestAuditNav_FragmentRootUnique —— 片段根 id 唯一且为 audit-query；
// 避免 BUG-02 式重复 id，也确保 outerHTML 替换后结构稳定。
func TestAuditNav_FragmentRootUnique(t *testing.T) {
	e := newTestEnv(t)
	for _, headers := range []map[string]string{
		navHXHeaders(map[string]string{"HX-Target": "main"}),
		navHXHeaders(map[string]string{"HX-Target": "audit-query"}),
		navHXHeaders(nil),
	} {
		w := req(t, e.router, http.MethodGet, "/audit", testHost, headers, nil, "")
		body := w.Body.String()
		if w.Code != http.StatusOK {
			t.Fatalf("GET /audit → %d，期望 200", w.Code)
		}
		if got := navFirstID(body); got != "audit-query" {
			t.Fatalf("根 id 应为 audit-query，实际 %q（headers=%v）", got, headers)
		}
		if n := strings.Count(body, `id="audit-query"`); n != 1 {
			t.Fatalf(`id="audit-query" 应恰好出现 1 次，实际 %d 次（headers=%v）`, n, headers)
		}
	}
}

// TestAuditNav_InPageFilterKeepsOuterHTML —— 页内筛选仍须由服务端保证
// outerHTML 整体替换 #audit-query（M5 冻结契约 TestM5_Audit_HXRetarget 同款断言），
// 覆盖真实格式、带 # 容错、以及不带 HX-Target 的程序化契约请求。
func TestAuditNav_InPageFilterKeepsOuterHTML(t *testing.T) {
	e := newTestEnv(t)
	cases := []struct {
		label   string
		headers map[string]string
	}{
		{"real audit-query", navHXHeaders(map[string]string{"HX-Target": "audit-query"})},
		{"#audit-query", navHXHeaders(map[string]string{"HX-Target": "#audit-query"})},
		{"no HX-Target (frozen contract)", navHXHeaders(nil)},
	}
	for _, tc := range cases {
		w := req(t, e.router, http.MethodGet, "/audit?op=pipeline_create", testHost, tc.headers, nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s：GET /audit?op=... → %d，期望 200", tc.label, w.Code)
		}
		if got := w.Header().Get("HX-Retarget"); got != "#audit-query" {
			t.Fatalf("%s：页内筛选须 HX-Retarget: #audit-query，实际 %q", tc.label, got)
		}
		if got := w.Header().Get("HX-Reswap"); got != "outerHTML" {
			t.Fatalf("%s：页内筛选须 HX-Reswap: outerHTML，实际 %q", tc.label, got)
		}
		if navFirstID(w.Body.String()) != "audit-query" {
			t.Fatalf("%s：筛选响应根 id 应为 audit-query", tc.label)
		}
	}
}

// TestAuditNav_FullPageRendersLayout —— 整页直连 GET /audit（非 htmx）仍走
// renderPage 返回 layout.html 外壳：含 <html>、顶部 6 条导航、#main 与 #audit-query，
// 且不带任何 HX-Retarget（无 htmx 上下文）。
func TestAuditNav_FullPageRendersLayout(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/audit", testHost, nil, nil, "")
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, "<html") {
		t.Fatalf("整页 GET /audit → %d，期望 200 + layout.html 外壳", w.Code)
	}
	for _, want := range []string{
		`<main id="main"`,
		`href="/audit" hx-get="/audit" hx-target="#main" hx-swap="innerHTML" hx-push-url="true"`,
		`id="audit-query"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("整页外壳缺少 %q", want)
		}
	}
	if got := w.Header().Get("HX-Retarget"); got != "" {
		t.Fatalf("整页响应不应带 HX-Retarget，实际 %q", got)
	}
}

// TestAuditNav_AllNavGET200NoBadRetarget —— 6 条顶部导航 + /batch/:id 详情
// 在真实导航头（HX-Target: main）下全部 200，且不得出现任何指向当前 DOM
// 不存在的 id 的 HX-Retarget（本仓库导航 handler 一律不应下发 retarget）。
func TestAuditNav_AllNavGET200NoBadRetarget(t *testing.T) {
	e := newTestEnv(t)

	// 先建一个 job，使 /batch/:id 走 200 分支（而非 T-93 Toast）。
	job, err := e.pipe.CreateJob(pipeline.PipelineSpec{Action: "power-on", AssetIDs: []int64{1}})
	if err != nil {
		t.Fatalf("准备 /batch/:id 测试数据失败: %v", err)
	}

	// Wave1 产品重组后顶部导航为 6 项：资产管理 / 装机配置 / 装机服务 /
	// 批量编排 / 厂商 Profile / 审计日志（仪表盘与 CSV 导入已并入资产管理）。
	paths := []string{
		"/assets", "/pxe-config", "/pxe", "/batch", "/profile", "/audit",
		"/batch/" + job.ID,
		// /dashboard 与 /import 路由保留供旧链接兼容，仍需 200。
		"/dashboard", "/import",
	}
	for _, p := range paths {
		w := req(t, e.router, http.MethodGet, p, testHost,
			navHXHeaders(map[string]string{"HX-Target": "main"}), nil, "")
		if w.Code != http.StatusOK {
			body := w.Body.String()
			if len(body) > 120 {
				body = body[:120]
			}
			t.Fatalf("导航 GET %s → %d，期望 200（body=%q）", p, w.Code, body)
		}
		if got := w.Header().Get("HX-Retarget"); got != "" {
			t.Fatalf("导航 GET %s 不得带 HX-Retarget，实际 %q（该 id 在导航时的 DOM 中可能不存在）", p, got)
		}
		if got := w.Header().Get("HX-Reswap"); got != "" {
			t.Fatalf("导航 GET %s 不得带 HX-Reswap，实际 %q", p, got)
		}
		if strings.Contains(w.Body.String(), "<html") {
			t.Fatalf("导航 GET %s 应返回片段而非整页 HTML", p)
		}
	}
}

// TestAuditNav_MethodGuardGETAllowed —— router.go 的 /audit GET 路由与
// middleware.go 的 isWritePath/methodGuard 不得把 /audit 误判为写路径（405），
// 同时 /audit/export、/audit/retention 两个纯写端点仍必须 405。
func TestAuditNav_MethodGuardGETAllowed(t *testing.T) {
	e := newTestEnv(t)

	w := req(t, e.router, http.MethodGet, "/audit", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /audit 被误判为写路径 → %d，期望 200", w.Code)
	}
	w = req(t, e.router, http.MethodGet, "/audit", testHost,
		navHXHeaders(map[string]string{"HX-Target": "main"}), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("HX GET /audit → %d，期望 200", w.Code)
	}

	for _, p := range []string{"/audit/export", "/audit/retention"} {
		w = req(t, e.router, http.MethodGet, p, testHost, nil, nil, "")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s → %d，纯写端点仍须 405", p, w.Code)
		}
	}
}

// TestAuditNav_FrontendContract —— 用户含义 ④/⑤ 的前端静态证据：
// 导航链接属性齐全且无禁用样式；页内筛选表单自带 hx-target/hx-swap（服务端
// 只需在页内场景兜底）；app.js 的高亮同步/历史监听存在，不会因 200 空交换抛错。
func TestAuditNav_FrontendContract(t *testing.T) {
	read := func(name string) string {
		b, err := fs.ReadFile(FS, name)
		if err != nil {
			t.Fatalf("读取内嵌 %s 失败: %v", name, err)
		}
		return string(b)
	}

	layout := read("templates/layout.html")
	// 用 "<a class=" 前缀，避免把容器 <span class="wb-nav__links"> 误计入。
	// 6 条：资产管理 / 装机模板（原「装机配置」）/ 装机服务（/pxe-service）/ 一键装机 /
	// 厂商 Profile / 审计日志。原「批量编排」入口已并入资产管理页的页内 tab，路径 /batch 不变。
	if n := strings.Count(layout, `<a class="wb-nav__link`); n != 6 {
		t.Fatalf("顶部导航应恰 6 条链接，实际 %d 条", n)
	}
	// 只统计完整导航属性组合：layout.html 的顶部注释里也有裸 hx-target="#main"，
	// 直接计数会多算 1 条。
	navAttrs := `hx-target="#main" hx-swap="innerHTML" hx-push-url="true"`
	if n := strings.Count(layout, navAttrs); n != 6 {
		t.Fatalf("6 条导航均须 %s，实际 %d 条", navAttrs, n)
	}
	auditLink := `href="/audit" hx-get="/audit" hx-target="#main" hx-swap="innerHTML" hx-push-url="true"`
	if !strings.Contains(layout, auditLink) {
		t.Fatalf("审计日志导航链接属性缺失或变更: %s", auditLink)
	}
	// 含义 ⑤：链接不能带 disabled / aria-disabled / pointer-events 禁用态。
	if strings.Contains(layout, `aria-disabled="true"`) || strings.Contains(layout, ` disabled`) {
		t.Fatal("导航链接不应带禁用属性")
	}

	audit := read("templates/audit_logs.html")
	// 模板首行注释也写有 id="audit-query"，故精确匹配根元素标签。
	if n := strings.Count(audit, `<div id="audit-query"`); n != 1 {
		t.Fatalf(`audit_logs.html 根元素 <div id="audit-query"> 应唯一，实际 %d 次`, n)
	}
	if !strings.Contains(audit, `hx-get="/audit" hx-target="#audit-query" hx-swap="outerHTML"`) {
		t.Fatal("页内筛选表单必须自带 hx-target=#audit-query + hx-swap=outerHTML")
	}

	css := read("static/app.css")
	i := strings.Index(css, ".wb-nav__link {")
	if i < 0 {
		t.Fatal("app.css 缺少 .wb-nav__link 规则")
	}
	block := css[i:]
	if j := strings.Index(block, "}"); j >= 0 {
		block = block[:j]
	}
	if strings.Contains(block, "pointer-events") {
		t.Fatalf(".wb-nav__link 规则不得含 pointer-events 禁用: %q", block)
	}

	js := read("static/app.js")
	for _, want := range []string{"function syncNavActive", "htmx:pushedIntoHistory", "popstate", "htmx:afterRequest"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 缺少 %q（导航高亮/解锁链路）", want)
		}
	}
}

// TestAuditPage_ExemptionStatement —— F-14 文案侧：审计页顶部边界声明必须明确
// 只读预览类操作不登记审计；SOL 会话当前未登记（遗留项）；审计导出已登记（op=export）。
func TestAuditPage_ExemptionStatement(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/audit", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /audit → %d，期望 200", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		"只读预览", "不登记审计", "SOL 会话", "遗留项",
		"审计导出已登记", "op=export",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/audit 边界声明缺少 %q", want)
		}
	}
	// 旧假口径不得残留：导出已登记，不得再写「审计导出当前未登记」。
	if strings.Contains(body, "审计导出当前未登记") {
		t.Fatal("边界声明仍残留旧假口径「审计导出当前未登记」")
	}
}
