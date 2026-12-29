package web

// handler_pxe_service_page_test.go —— 阶段 2 回归：GET /pxe-service 是可独立打开的一页
// （#page-pxe-service 根、状态行、数据面配置表单、三开关），HX 请求只回片段；
// 且页面文案规定「停用 = 准入保留」。

import (
	"net/http"
	"strings"
	"testing"
)

func TestPxe_ServicePage_RendersSections(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodGet, "/pxe-service", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe-service 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`id="page-pxe-service"`,
		`id="pxe-service"`,
		`id="pxe-config"`,  // 数据面配置表单挂载
		`name="pool_from"`, // 地址池字段
		`data-wb-nic-link`, // 选网卡联动
		`/pxe/service/enable`,
		`/pxe/service/disable`,
		`/pxe/service/optin`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("装机服务页缺少 %q", want)
		}
	}
	if !strings.Contains(body, "准入清单全保留") && !strings.Contains(body, "准入保留") {
		t.Fatalf("停用语义应写明准入保留")
	}
	// 「通用引导」开关已下线：页面不得残留徽章 / 按钮，也不得再指向该路由。
	for _, bad := range []string{"通用引导", "/pxe/service/generic-boot"} {
		if strings.Contains(body, bad) {
			t.Fatalf("装机服务页不得再出现 %q（通用引导已删除）", bad)
		}
	}
}

// 数据面配置块默认收起（details 不带 open），但仍置顶在服务状态区之前。
func TestPxe_ServicePage_DataPlaneCollapsedByDefault(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodGet, "/pxe-service", testHost, nil, nil, "")
	body := w.Body.String()
	sumIdx := strings.Index(body, "数据面配置（监听地址 / 端口 / 地址池）")
	stsIdx := strings.Index(body, `id="pxe-service"`)
	if sumIdx < 0 || stsIdx < 0 || sumIdx > stsIdx {
		t.Fatal("数据面配置块必须仍在服务状态区之前（置顶）")
	}
	tagStart := strings.LastIndex(body[:sumIdx], "<details")
	tagEnd := strings.Index(body[tagStart:], ">")
	if tagStart < 0 || tagEnd < 0 {
		t.Fatal("数据面配置应包在 <details> 里")
	}
	if openTag := body[tagStart : tagStart+tagEnd]; strings.Contains(openTag, " open") {
		t.Fatalf("数据面配置默认应收起（<details> 不得带 open），实际 %q", openTag)
	}
}

// 装机服务页不再展示准入登记表（含「释放」按钮）：准入统一在一键装机 ② 管理。
func TestPxe_ServicePage_NoAdmissionTable(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodGet, "/pxe-service", testHost, nil, nil, "")
	body := w.Body.String()
	for _, banned := range []string{"当前准入登记", `/pxe/admission/release`, "专用链"} {
		if strings.Contains(body, banned) {
			t.Fatalf("装机服务页不应再出现准入登记块（%q）", banned)
		}
	}
	if !strings.Contains(body, "② 准入清单") {
		t.Fatal("应保留指向「一键装机 → ② 准入清单」的说明")
	}
}

// HX 请求只回页面片段（不套 layout），导航跳转才能直接 innerHTML 到 #main。
func TestPxe_ServicePage_HXReturnsFragment(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodGet, "/pxe-service", testHost,
		map[string]string{"HX-Request": "true"}, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("HX GET /pxe-service 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	if strings.Contains(body, "<html") {
		t.Fatal("HX 请求不得返回整页 layout")
	}
	if !strings.Contains(body, `id="page-pxe-service"`) {
		t.Fatal("HX 请求应返回页面片段")
	}
}
