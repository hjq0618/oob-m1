package web

// handler_pxe_ui_gap_test.go —— 前端入口缺口的渲染契约（2026-12-05 补齐）：
//   1) Debian netboot 引导件替换：POST /pxe/iso/boot 后端早已存在，但页面上没有任何入口。
//      现在只允许出现在 Debian 介质行（其它行出现即为误操作入口）。
//   2) 目标固件 firmware：结构化应答表单必须有可选控件，三档取值齐全（auto/bios/uefi），
//      缺省必须是 auto（与后端 firmwareSetting 缺省一致，不选就等于「两套都备」）。

import (
	"net/http"
	"strings"
	"testing"
)

func TestPxeIso_DebianBootEntryOnlyOnDebianRows(t *testing.T) {
	e := newTestEnv(t)
	body, err := e.app.renderer.Render("pxe_iso.html", PxeIsoData{
		Items: []PxeIsoItem{
			{RelName: "iso/aaaaaaaaaaaa/debian-12.5.0-amd64-netinst.iso", Name: "debian-12.5.0-amd64-netinst.iso",
				Kind: "iso-image", OSKey: "debian", Sha12: "aaaaaaaaaaaa", VersionToken: "12", VersionLabel: "12"},
			{RelName: "iso/bbbbbbbbbbbb/Kylin.iso", Name: "Kylin.iso",
				Kind: "iso-image", OSKey: "kylin", Sha12: "bbbbbbbbbbbb", VersionToken: "V10", VersionLabel: "V10"},
		},
	})
	if err != nil {
		t.Fatalf("渲染 pxe_iso.html 失败：%v", err)
	}

	if n := strings.Count(body, "data-wb-iso-boot-open"); n != 1 {
		t.Fatalf("「替换 netboot 引导件」入口出现 %d 次，期望 1 次（仅 Debian 行）", n)
	}
	if !strings.Contains(body, `data-iso-sha12="aaaaaaaaaaaa"`) {
		t.Fatal("Debian 行的替换入口必须带该介质的 sha12，否则提交会打错目标")
	}
	if strings.Contains(body, `data-wb-iso-boot-open data-iso-sha12="bbbbbbbbbbbb"`) {
		t.Fatal("非 Debian 介质行不得出现引导件替换入口")
	}
}

func TestPxeConfig_FirmwareControl(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-config → %d，期望 200", w.Code)
	}
	body := w.Body.String()

	if !strings.Contains(body, `name="firmware"`) || !strings.Contains(body, `data-wb-profile-field="firmware"`) {
		t.Fatal("结构化应答表单缺少 firmware 控件（目标固件 BIOS/UEFI）")
	}
	for _, v := range []string{`value="auto"`, `value="bios"`, `value="uefi"`} {
		if !strings.Contains(body, v) {
			t.Fatalf("firmware 控件缺少取值 %s", v)
		}
	}
	// 缺省必须是 auto（与后端缺省一致）：auto 选项带 selected。
	if !strings.Contains(body, `value="auto" selected`) {
		t.Fatal("firmware 缺省必须是 auto（两套产物都备），不能默认 BIOS 或 UEFI")
	}
}
