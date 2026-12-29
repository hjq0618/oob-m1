package web

// handler_pxe_admission_page_test.go —— 阶段 3 ② 准入清单区的页面门禁。
//
// 关注点：
//   - /pxe 页必须出现 #pxe-admission 区、容量提示与「加入准入清单」入口；
//   - 单台一键装机表单（#pxe-oneclick-form）必须已下线，避免旧入口回潮；
//   - 准入行渲染时带 MAC 十六进制主键与「选方案」下拉锚点。

import (
	"net/http"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

func TestPxeConsole_AdmissionSectionRendered(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()

	for _, want := range []string{
		`id="pxe-admission"`,
		"② 准入清单",
		`data-wb-adj-add`,
		`src="/static/pxe_admission.js"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("准入清单区缺少锚点 %q", want)
		}
	}

	// 旧单台一键装机表单已下线：不得残留表单根 / 旧提交入口。
	for _, gone := range []string{`id="pxe-oneclick-form"`, `id="pxe-oneclick-layer-1"`} {
		if strings.Contains(body, gone) {
			t.Fatalf("单台一键装机表单应已下线，仍出现 %q", gone)
		}
	}
}

// admissionRowPXE 给页面一个已登记的准入行，验证表格与「选方案」下拉的渲染。
type admissionRowPXE struct{ stubPXE }

func (admissionRowPXE) ListBootTargets() []pxe.BootTarget {
	return []pxe.BootTarget{{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", Hostname: "node-01",
		AssetID: 7, PlanID: 5, Once: true, OSType: "kylin", OSVersion: "10",
	}}
}

func TestPxeConsole_AdmissionRowRenders(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(admissionRowPXE{})

	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`data-wb-adjplan`,
		`data-wb-mac="000c2985df35"`,
		`192.168.17.98`,
		`/pxe/admission/delete`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("准入行渲染缺少 %q", want)
		}
	}
}
