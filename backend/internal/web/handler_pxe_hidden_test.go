package web

// handler_pxe_hidden_test.go —— v4 D3：hidden 属性被作者级 display 规则覆盖的缺陷回归。
//
// 根因：UA 的 [hidden]{display:none} 优先级低于 .wb-form__grid{display:grid} 等
// 作者规则，target_os=windows 时被 JS 置 hidden 的 Linux 容量/分区行仍算出 display:grid。
// 本测试锁两条：
//   1. app.css 存在作者级 [hidden] { display: none !important }（!important 才压得过 grid/flex）；
//   2. 片段模板 Windows 分支容器在初始 HTML 带 hidden；OS-only 序列化门禁保持不变。
// 计算样式（getComputedStyle(...).display === "none"）由 D 路浏览器复验。

import (
	"regexp"
	"strings"
	"testing"
)

func TestCss_HiddenAttributeForcedNone(t *testing.T) {
	cssRaw, err := FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("读取 app.css 失败: %v", err)
	}
	css := string(cssRaw)

	// 精确匹配作者级规则声明（避免命中注释里提到的 [hidden]）；
	// !important 才能压过 .wb-form__grid / .wb-readonly 的 display:grid/flex。
	hiddenRule := regexp.MustCompile(`\[hidden\]\s*\{\s*display:\s*none\s*!important`)
	if !hiddenRule.MatchString(css) {
		t.Fatal("app.css 缺少作者级 [hidden] { display: none !important } 规则")
	}
	// 选择器必须是属性选择器 [hidden]，不得写成 input[type=hidden]（会影响表单隐藏控件）。
	if strings.Contains(css, "input[type=hidden]") || strings.Contains(css, `input[type="hidden"]`) {
		t.Fatal("[hidden] 规则不得写成 input[type=hidden]（会影响表单隐藏控件）")
	}
}

func TestPxeOsFragment_HiddenWindowsBranch(t *testing.T) {
	fragRaw, err := FS.ReadFile("templates/_pxe_os_fields.html")
	if err != nil {
		t.Fatalf("读取 _pxe_os_fields.html 失败: %v", err)
	}
	frag := string(fragRaw)

	// Windows 分支根容器在默认 OS=linux 渲染时带 hidden（条件 hidden：
	// {{if not .IsWindows}} hidden{{end}}）；其外层同时带 data-wb-os-only="windows"
	// 与 data-wb-profile-group="os:windows"。
	for _, marker := range []string{
		`data-wb-os-only="windows" data-wb-profile-group="os:windows"{{if not .IsWindows}} hidden{{end}}`,
		`data-wb-os-only="linux"`,
	} {
		if !strings.Contains(frag, marker) {
			t.Fatalf("片段缺少标记 %q", marker)
		}
	}

	// OS-only 序列化门禁标记保持存在（C3 判据，不因 CSS 修复移除）。
	if !strings.Contains(frag, `data-wb-os-only="linux"`) || !strings.Contains(frag, `data-wb-os-only="windows"`) {
		t.Fatal("片段缺少 data-wb-os-only 容器标记，C3 序列化门禁被破坏")
	}
}
