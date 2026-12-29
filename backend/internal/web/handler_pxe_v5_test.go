package web

// handler_pxe_v5_test.go —— v5 第一组（OOB-M1）回归：一键装机表单三层重排、
// OS 组真隐藏、install_mode 下线、Windows 卷候选下拉两态、分区新文案、空 asset_id 可提交。
// 后端 POST /pxe/install/once 字段名与语义不变；本文件只锁前端结构与门禁集合。

import (
	"net/http"
	"regexp"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

// v5RequiredNameRe 提取控件 name 与 required 属性（select/input 标签同行出现）。
var v5RequiredNameRe = regexp.MustCompile(`<(?:select|input)[^>]*required[^>]*name="([^"]+)"|<(?:select|input)[^>]*name="([^"]+)"[^>]*required`)

// TestPxeOneclick_Layer1RequiredOrder：首屏可见必填控件顺序固定为
// template_id → target_os → target_ip，必填 ≤5；asset_id 不再带 required。

// TestPxeOneclick_ProfileFieldMarkersPresent（DEF-1 回归）：/pxe 表单里被 JS
// profileFieldEl/Value 读取的控件必须带 data-wb-profile-field 标记；缺标记时 JS 取不到
// 控件，恒按 Linux 侧判定（切 windows 后 Linux 容器仍可见、win_* 被错误剔除）。
// 隐藏域 answer_id/dataplane_id 不属于 profile 字段，不得乱加该标记。

// TestPxeOneclick_LayersDefaultCollapsedWithSummaryBadges：第二层 / 第三层
// <details> 默认无 open；summary 右侧常驻生效值徽标（data-wb-summary 锚点）。

// TestPxeOsOnlyGroups_HiddenOnServerRender：服务端初渲染即按 IsWindows 落 hidden：
// Windows 模式 Linux 容器带 hidden；Linux 模式 Windows 控件带 hidden（1.5 缺陷回归）。
func TestPxeOsOnlyGroups_HiddenOnServerRender(t *testing.T) {
	e := newTestEnv(t)

	// Windows 模式：Linux 伞形内三个切片容器都必须带 hidden。
	winBody, err := e.app.renderer.Render("pxeOsFieldsLinux", OsFields{IsWindows: true})
	if err != nil {
		t.Fatalf("渲染 pxeOsFieldsLinux(IsWindows=true) 失败: %v", err)
	}
	linuxHiddenRe := regexp.MustCompile(`data-wb-os-only="linux"[^>]*hidden`)
	if n := len(linuxHiddenRe.FindAllString(winBody, -1)); n != 3 {
		t.Fatalf("Windows 模式下 3 个 Linux 切片容器都应带 hidden，实际计数=%d；body=%q", n, winBody)
	}

	// Linux 模式：Windows 伞形内三个切片容器都必须带 hidden。
	linBody, err := e.app.renderer.Render("pxeOsFieldsWindows", OsFields{})
	if err != nil {
		t.Fatalf("渲染 pxeOsFieldsWindows(IsWindows=false) 失败: %v", err)
	}
	winHiddenRe := regexp.MustCompile(`data-wb-os-only="windows"[^>]*hidden`)
	if n := len(winHiddenRe.FindAllString(linBody, -1)); n != 3 {
		t.Fatalf("Linux 模式下 3 个 Windows 切片容器都应带 hidden，实际计数=%d；body=%q", n, linBody)
	}
}

// TestPxeConfig_InstallModeAbsentAndWindowsGroupsHidden：/pxe-config 不再渲染
// install_mode；NTP / root 密码包进 os:!windows 组；附 Windows 固定说明。
func TestPxeConfig_InstallModeAbsentAndWindowsGroupsHidden(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-config → %d，期望 200", w.Code)
	}
	body := w.Body.String()

	if strings.Contains(body, `name="install_mode"`) {
		t.Fatal("install_mode 控件不得再出现在 /pxe-config 渲染结果中")
	}
	if !strings.Contains(body, `data-wb-profile-group="os:!windows"`) {
		t.Fatal("NTP / root 密码必须包进 os:!windows 条件组")
	}
	if !strings.Contains(body, "Windows 模式不使用这三项") {
		t.Fatal("Windows 模式必须给出固定说明「Windows 模式不使用这三项」")
	}
}

// TestPxeWinPartition_Wording27：Windows 分区自动项新措辞在 /pxe 与共享片段生效，
// 旧措辞「自动（固定 UEFI 三分区）」不再出现。
func TestPxeWinPartition_Wording27(t *testing.T) {
	e := newTestEnv(t)
	// 单台一键装机表单已下线（统一走 ②→③→④），分区措辞的页面承载点改为装机模板页。
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe-config 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()

	if !strings.Contains(body, "自动（按固件：UEFI 三分区 / BIOS 两分区）") {
		t.Fatal("Windows 分区自动项必须为新措辞「自动（按固件：UEFI 三分区 / BIOS 两分区）」")
	}
	if strings.Contains(body, "自动（固定 UEFI 三分区）") {
		t.Fatal("旧措辞「自动（固定 UEFI 三分区）」不得残留")
	}

	// 共享片段两态都带新措辞。
	frag, err := e.app.renderer.Render("pxeOsWindowsDisk", OsFields{})
	if err != nil {
		t.Fatalf("渲染 pxeOsWindowsDisk 失败: %v", err)
	}
	if !strings.Contains(frag, "自动（按固件：UEFI 三分区 / BIOS 两分区）") {
		t.Fatal("共享片段 pxeOsWindowsDisk 必须带新分区措辞")
	}
}

// TestPxeWinVolumeDropdown_TwoStates：2.6 卷候选下拉两态——
// 有清单 → select（index+name+edition 文案）；无清单 → 文本输入 + 预检失败固定提示。
func TestPxeWinVolumeDropdown_TwoStates(t *testing.T) {
	e := newTestEnv(t)

	volumes := []OsWimVolume{
		{Index: 1, Name: "Windows Server 2019 Standard", Edition: "Core"},
		{Index: 2, Name: "Windows Server 2019 Datacenter", Edition: "Desktop Experience"},
	}
	withVols, err := e.app.renderer.Render("pxeOsWindowsImage", OsFields{WinVolumes: volumes})
	if err != nil {
		t.Fatalf("渲染带卷清单片段失败: %v", err)
	}
	if !strings.Contains(withVols, `<select`) || !strings.Contains(withVols, `name="win_image_key"`) {
		t.Fatal("有卷清单时 win_image_key 必须渲染为 <select> 候选下拉")
	}
	if !strings.Contains(withVols, `data-wb-win-volume-select`) {
		t.Fatal("卷下拉必须带 data-wb-win-volume-select 锚点")
	}
	if !strings.Contains(withVols, "2 — Windows Server 2019 Datacenter (Desktop Experience)") {
		t.Fatal("下拉选项文案必须为「index — name (edition)」格式")
	}
	if !strings.Contains(withVols, `data-wim-index="2"`) || !strings.Contains(withVols, `data-wim-name="Windows Server 2019 Datacenter"`) {
		t.Fatal("选项必须同时携带 index/name 提交值（index 模式提交序号、name 模式提交名称）")
	}

	noVols, err := e.app.renderer.Render("pxeOsWindowsImage", OsFields{})
	if err != nil {
		t.Fatalf("渲染无卷清单片段失败: %v", err)
	}
	if !strings.Contains(noVols, `<input`) || !strings.Contains(noVols, `name="win_image_key"`) {
		t.Fatal("无卷清单时 win_image_key 必须退回文本输入")
	}
	if strings.Contains(noVols, `data-wb-win-volume-select`) {
		t.Fatal("无卷清单时不得渲染卷下拉")
	}
	if !strings.Contains(noVols, "无法预检卷清单，实际以 WinPE 内 get-wiminfo 为准") {
		t.Fatal("无卷清单必须附固定预检失败提示")
	}
}

// TestPxeErrorField_WinMediaMismatchMapping（v6 B7）：T-101 介质/OS 错配高亮介质字段，
// T-107 镜像索引越界高亮 win_image_key；toast 原文由 pxeFieldError 一并渲染。
func TestPxeErrorField_WinMediaMismatchMapping(t *testing.T) {
	cases := map[string]string{
		pxe.CodeOSMediaMismatch:      "iso_sha12",
		pxe.CodeMediaNoMatch:         "iso_sha12",
		pxe.CodeImageIndexOutOfRange: "win_image_key",
		pxe.CodeDHCPModeInvalid:      "dhcp_mode",
	}
	for code, want := range cases {
		if got := pxeErrorField(code); got != want {
			t.Errorf("pxeErrorField(%s)=%q，期望 %q", code, got, want)
		}
	}
}
