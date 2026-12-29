package web

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestDriverPage_RendersBuiltinCatalogAndSearch(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/profile/drivers", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /profile/drivers → %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`id="profile-drivers"`, `data-wb-driver-search`, `id="driver-list"`,
		"华为", "Intel", "Microchip Adaptec", "内置",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("页面缺少 %q", want)
		}
	}
	if len(e.app.driverReg.List()) < 20 {
		t.Fatalf("内置条目不足: %d", len(e.app.driverReg.List()))
	}
}

func TestDriverCRUD_AndRestoreBuiltin(t *testing.T) {
	e := newTestEnv(t)

	// 新增手工条目。
	w := req(t, e.router, http.MethodPost, "/profile/drivers", testHost, csrfHeader(e),
		formBody(url.Values{
			"vendor":   {"测试厂商"},
			"category": {"nic"},
			"product":  {"X100"},
			"os_scope": {"Linux"},
			"url":      {"https://example.com/drivers"},
			"note":     {"测试备注"},
		}), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("新增 → %d: %s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "测试厂商") || !strings.Contains(w.Body.String(), "手工") {
		t.Fatalf("新增后列表未刷新: %s", w.Body.String())
	}
	var created string
	for _, it := range e.app.driverReg.List() {
		if it.Vendor == "测试厂商" {
			created = it.ID
		}
	}
	if created == "" {
		t.Fatal("新增条目未落库")
	}

	// 修改。
	w = req(t, e.router, http.MethodPost, "/profile/drivers/"+created+"/update", testHost, csrfHeader(e),
		formBody(url.Values{
			"vendor":   {"测试厂商"},
			"category": {"storage"},
			"product":  {"X200"},
			"url":      {"https://example.com/x2"},
		}), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "X200") {
		t.Fatalf("修改失败: %d %s", w.Code, w.Body.String())
	}

	// 删除内置条目后恢复。
	if err := e.app.driverReg.Delete("b-intel"); err != nil {
		t.Fatalf("删除内置: %v", err)
	}
	w = req(t, e.router, http.MethodPost, "/profile/drivers/restore", testHost, csrfHeader(e), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("恢复内置 → %d", w.Code)
	}
	if _, ok := e.app.driverReg.Get("b-intel"); !ok {
		t.Fatal("恢复内置未补回 Intel")
	}

	// 删除手工条目。
	w = req(t, e.router, http.MethodPost, "/profile/drivers/"+created+"/delete", testHost, csrfHeader(e), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("删除 → %d", w.Code)
	}
	if _, ok := e.app.driverReg.Get(created); ok {
		t.Fatal("删除未生效")
	}
}

func TestDriverCreate_RejectsNonHTTPS(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodPost, "/profile/drivers", testHost, csrfHeader(e),
		formBody(url.Values{
			"vendor":   {"X"},
			"category": {"nic"},
			"url":      {"http://example.com/a"},
		}), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-126")) {
		t.Fatalf("http 地址应被 T-126 拒绝: %d %s", w.Code, w.Body.String())
	}
}

func TestDriverWriteEndpoints_GET405(t *testing.T) {
	e := newTestEnv(t)
	for _, p := range []string{
		"/profile/drivers/restore",
		"/profile/drivers/x/update",
		"/profile/drivers/x/delete",
	} {
		w := req(t, e.router, http.MethodGet, p, testHost, nil, nil, "")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s → %d，期望 405", p, w.Code)
		}
	}
}
