package web

// handler_pxe_iso_detect_test.go —— 介质 OS 检测在页面上的呈现与「重新检测」端点。

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestPxeISOList_ShowsDetectedBuild 守护「介质版本（检测）」列：
// 列表片段必须带检测徽标、来源标记与行内「重新检测」按钮（按钮按 sha12 定位）；
// Windows 与 Linux 共用同一列，Linux 的版本来自介质内 treeinfo / os-release / .disk/info。
func TestPxeISOList_ShowsDetectedBuild(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodPost, "/pxe/iso/list", testHost, csrfHeader(e), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe/iso/list 应 200，得到 %d", w.Code)
	}
	b := w.Body.String()
	if !strings.Contains(b, "介质版本（检测）") {
		t.Fatal("ISO 列表缺少「介质版本（检测）」列")
	}
	if strings.Contains(b, "系统版本（检测）") {
		t.Fatal("列名仍为旧的「系统版本（检测）」")
	}
	// 测试桩的 ISOList 只返回内核条目（无整盘 ISO 行），行内按钮对模板源文件断言。
	frag, err := FS.ReadFile("templates/pxe_iso.html")
	if err != nil {
		t.Fatalf("读取镜像 pxe_iso.html 失败: %v", err)
	}
	html := string(frag)
	for _, want := range []string{
		"重新检测",
		`hx-post="/pxe/iso/detect"`,
		`hx-vals='{"sha12":"{{.Sha12}}"}'`,
		"文件名推测",
		"{{.VersionLabel}}",
		"treeinfo",
		"os-release",
		".disk/info",
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("pxe_iso.html 缺少 %q", want)
		}
	}
	// 「重新检测」不再按 os_key 限定：Linux 行也要能重算。
	if strings.Contains(html, `{{if eq .OSKey "windows"}}<button`) {
		t.Fatal("重新检测按钮仍只对 windows 行渲染")
	}
}

// TestPxeISODetect_RecomputesAndRefreshes 守护重新检测端点：200 + 回给 #pxe-iso 片段，
// 且非法 sha12 走固定 T-xx Toast（不 500）。
func TestPxeISODetect_RecomputesAndRefreshes(t *testing.T) {
	e := newTestEnv(t)
	form := url.Values{"sha12": {"aaaaaaaaaaaa"}}
	w := req(t, e.router, http.MethodPost, "/pxe/iso/detect", testHost, csrfHeader(e), strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe/iso/detect 应 200，得到 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `id="pxe-iso"`) {
		t.Fatal("重新检测后应整体替换 #pxe-iso 片段")
	}

	w = req(t, e.router, http.MethodPost, "/pxe/iso/detect", testHost, csrfHeader(e), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("空 sha12 应 200 + Toast，得到 %d", w.Code)
	}
}
