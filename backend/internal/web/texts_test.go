package web

// texts_test.go —— T-107（Windows 镜像索引越界）固定文案与模板降级说明回归。
// 文案零插值：不含路径 / 输入值 / 卷名原文；模板静态降级说明随预览区渲染。

import (
	"strings"
	"testing"
)

func TestText_T107FixedCopy(t *testing.T) {
	s := Text("T-107")
	if s == Text("T-22") {
		t.Fatal("T-107 必须有专属固定文案，不得回退通用 T-22")
	}
	if !strings.Contains(s, "介质卷清单") {
		t.Fatalf("T-107 文案须提示可用索引范围见介质卷清单: %q", s)
	}
	if !strings.Contains(s, "get-wiminfo") {
		t.Fatalf("T-107 文案须保留 WinPE get-wiminfo 兜底口径: %q", s)
	}
	// 零插值：不得出现路径分隔符 / 盘符 / 十六进制摘要 / 占位花括号。
	for _, bad := range []string{`\`, `:`, "{", "}", "f651cf4972bc"} {
		if strings.Contains(s, bad) {
			t.Fatalf("T-107 文案不得含 %q: %q", bad, s)
		}
	}
}

func TestPxeTemplates_VolumeFallbackHint(t *testing.T) {
	// 渲染预览块下线后，卷清单预检降级说明改由结构化 OS 字段区承载。
	srcRaw, err := FS.ReadFile("templates/_pxe_os_fields.html")
	if err != nil {
		t.Fatalf("读取 _pxe_os_fields.html 失败: %v", err)
	}
	src := string(srcRaw)
	const hint = "无法预检卷清单，实际以 WinPE 内 get-wiminfo 为准"
	if !strings.Contains(src, hint) {
		t.Fatalf("OS 字段区缺少卷清单未预检降级说明: %q", hint)
	}
}
