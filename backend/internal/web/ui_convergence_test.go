package web

// ui_convergence_test.go —— 本轮 UI 收敛的回归断言：
//   ① 审计「起始时间晚于截止时间」不得静默生效（服务端兜底提示）；
//   ② 厂商 Profile 新建/修改/查看统一走 #form-slot 浮层，空态单行；
//   ③ 装机服务页「数据面配置 / 运行预检 / 服务开关」三块分区各自成框。

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// ① 起始 > 截止：服务端忽略时间段条件并给出提示，其余筛选照常。
func TestAudit_RangeReversedShowsError(t *testing.T) {
	e := newTestEnv(t)
	form := url.Values{}
	form.Set("csrf_token", e.app.csrf.Token())
	form.Set("since", "2027-01-01T00:00")
	form.Set("until", "2026-11-01T00:00")

	w := req(t, e.router, http.MethodGet, "/audit?"+form.Encode(), testHost,
		map[string]string{"HX-Request": "true"}, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /audit 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "起始时间不能晚于截止时间") {
		t.Fatal("起始晚于截止时必须显式提示，实际未出现提示文案")
	}
	if !strings.Contains(body, `role="alert"`) {
		t.Fatal("提示应以 role=alert 无障碍暴露")
	}
	// 非法区间被忽略后，不应再回填为已生效筛选。
	if strings.Contains(body, "2027-01-01T00:00") {
		t.Fatal("非法区间不应回填为已生效筛选")
	}
}

// ② Profile 新建与行内「修改」「查看」都指向 #form-slot 浮层。
func TestProfile_ListUsesModalSlot(t *testing.T) {
	e := newTestEnv(t)
	// 先建一条，保证走「有数据」分支而不是空态分支。
	if w := req(t, e.router, http.MethodPost, "/profile", testHost, csrfHeader(e),
		formBody(url.Values{"name": {"tui-list"}, "vendor": {"tui"}}), "application/x-www-form-urlencoded"); w.Code != http.StatusOK {
		t.Fatalf("创建 Profile 应 200，得到 %d", w.Code)
	}
	w := req(t, e.router, http.MethodGet, "/profile", testHost,
		map[string]string{"HX-Request": "true"}, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /profile 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`hx-get="/profile/templates"`,
		`hx-target="#form-slot"`,
		`/tui-list/edit`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("Profile 列表缺少 %q（新建/修改应走 #form-slot 浮层）", want)
		}
	}
	// 「查看」不得再指向页内不存在的挂载点（点了没反应的老问题）。
	if strings.Contains(body, "#profile-view-slot") {
		t.Fatal("「查看」不应再指向不存在的 #profile-view-slot")
	}
}

// ② 空态单行展示（目录说明不再断成多行）。
func TestProfile_EmptyStateIsInline(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/profile", testHost,
		map[string]string{"HX-Request": "true"}, nil, "")
	body := w.Body.String()
	if !strings.Contains(body, "暂无厂商 Profile") {
		t.Fatal("空态应给出「暂无厂商 Profile」文案")
	}
	if !strings.Contains(body, "wb-empty--inline") {
		t.Fatal("空态应使用 wb-empty--inline 单行容器")
	}
}

// ② 修改表单预填：GET /profile/:name/edit 回显既有字段，且以 POST 更新地址提交。
func TestProfile_EditPrefillsForm(t *testing.T) {
	e := newTestEnv(t)
	prof := "tui-test-profile"
	form := url.Values{"name": {prof}, "vendor": {"tui"}, "default_username": {"root"}}
	if w := req(t, e.router, http.MethodPost, "/profile", testHost, csrfHeader(e),
		formBody(form), "application/x-www-form-urlencoded"); w.Code != http.StatusOK {
		t.Fatalf("创建 Profile 应 200，得到 %d: %s", w.Code, w.Body.String())
	}

	w := req(t, e.router, http.MethodGet, "/profile/"+prof+"/edit", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /profile/:name/edit 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `value="`+prof+`"`) {
		t.Fatal("修改表单应预填名称")
	}
	if !strings.Contains(body, "/profile/"+prof+"/update") {
		t.Fatal("修改表单应提交到 /profile/:name/update")
	}
	if !strings.Contains(body, "修改") {
		t.Fatal("修改表单应有标题区分「新建/修改」")
	}
}

// ③ 服务页三块分区各自成框，仍在同一列堆叠。
func TestPxe_ServicePage_ThreeBoxes(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodGet, "/pxe-service", testHost, nil, nil, "")
	body := w.Body.String()
	if !strings.Contains(body, "wb-stack") {
		t.Fatal("服务页应为纵向堆叠容器 wb-stack")
	}
	if got := strings.Count(body, `<section class="wb-pxe-section"`); got < 3 {
		t.Fatalf("应有 3 个 wb-pxe-section（数据面配置/运行预检/服务开关），实际 %d 个", got)
	}
	for _, want := range []string{"运行预检", "服务开关", "数据面配置"} {
		if !strings.Contains(body, want) {
			t.Fatalf("缺少分区标题 %q", want)
		}
	}
	for _, want := range []string{`id="pxe-preflight-box"`, `id="pxe-switch-box"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("缺少分区容器 %q", want)
		}
	}
}
