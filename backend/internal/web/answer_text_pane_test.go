package web

import (
	"net/http"
	"strings"
	"testing"
)

// unwrapRawAnswerBody：纯文本应答 body 信封三态。
//   - 信封 {__fmt:"raw",answer_format,text} → 拆出（正文, 格式）
//   - 历史裸文本 → （原文, 空格式），由 pxe 层按 kickstart 兜底，老模板零回归
//   - 结构化 profile JSON / 不认识的信封 → 原样返回，不在这里猜格式
func TestUnwrapRawAnswerBody(t *testing.T) {
	cases := []struct {
		name       string
		body       string
		wantText   string
		wantFormat string
	}{
		{"kickstart 信封", `{"__fmt":"raw","answer_format":"kickstart","text":"# ks\ninstall\n"}`, "# ks\ninstall\n", "kickstart"},
		{"preseed 信封", `{"__fmt":"raw","answer_format":"preseed","text":"d-i pkgsel\n"}`, "d-i pkgsel\n", "preseed"},
		{"autoinstall 信封照原样暴露", `{"__fmt":"raw","answer_format":"autoinstall","text":"autoinstall:\n"}`, "autoinstall:\n", "autoinstall"},
		{"历史裸文本", "# legacy\ntext\n", "# legacy\ntext\n", ""},
		{"结构化 profile", `{"__fmt":"profile","target_os":"kylin"}`, `{"__fmt":"profile","target_os":"kylin"}`, ""},
		{"坏 JSON", `{not json`, `{not json`, ""},
		{"空正文", "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			text, format := unwrapRawAnswerBody(tc.body)
			if text != tc.wantText || format != tc.wantFormat {
				t.Fatalf("unwrap 结果不符: text=%q format=%q，期望 text=%q format=%q",
					text, format, tc.wantText, tc.wantFormat)
			}
		})
	}
}

// GET /pxe/templates/:name/raw：把内置模板的未渲染原文交给「加载 body 文本」按钮。
// 只认四份内置名，其余 404；正文必须是带 @@占位符@@ 的原始骨架（不是渲染结果）。
func TestPxe_TemplateRawEndpoint(t *testing.T) {
	e := newTestEnv(t)
	for _, name := range []string{"kickstart", "preseed"} {
		w := req(t, e.router, http.MethodGet, "/pxe/templates/"+name+"/raw", testHost, nil, nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s raw 应 200，得到 %d", name, w.Code)
		}
		body := w.Body.String()
		if !strings.Contains(body, `"name":"`+name+`"`) {
			t.Fatalf("%s raw 响应缺 name 字段: %s", name, body)
		}
		if !strings.Contains(body, "@@") {
			t.Fatalf("%s 骨架应保留未渲染占位符 @@...@@: %s", name, body)
		}
	}
	w := req(t, e.router, http.MethodGet, "/pxe/templates/../etc/passwd/raw", testHost, nil, nil, "")
	if w.Code == http.StatusOK {
		t.Fatalf("非白名单模板名必须拒绝，得到 200: %s", w.Body.String())
	}
	w = req(t, e.router, http.MethodGet, "/pxe/templates/unattend/raw", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("unattend 也是内置名，应 200，得到 %d", w.Code)
	}
}

// 应答模板区重排：结构化配置置顶且在主视线上，纯文本补充收进 details，
// 「查看四份默认模板」按钮与模板名 / 类型清单表已删除，格式下拉只有 kickstart / preseed。
func TestPxe_AnswerPaneLayout(t *testing.T) {
	src, err := FS.ReadFile("templates/pxe_config_page.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(src)
	profileIdx := strings.Index(page, `data-wb-profile-form`)
	textPaneIdx := strings.Index(page, `data-wb-answer-text-pane`)
	if profileIdx < 0 || textPaneIdx < 0 {
		t.Fatalf("结构化表单或纯文本折叠区缺失: profile=%d pane=%d", profileIdx, textPaneIdx)
	}
	if profileIdx > textPaneIdx {
		t.Fatalf("结构化配置必须排在纯文本补充之前：profile=%d pane=%d", profileIdx, textPaneIdx)
	}
	// 纯文本表单必须被 details 折叠包住
	for _, marker := range []string{`data-wb-load-skeleton="kickstart"`, `data-wb-load-skeleton="preseed"`,
		`data-wb-answer-format`} {
		idx := strings.Index(page, marker)
		if idx < 0 {
			t.Fatalf("缺少 %s", marker)
		}
		if idx < textPaneIdx {
			t.Fatalf("%s 应在纯文本折叠区内部（位于 pane 之后）", marker)
		}
	}
	// 渲染预览块与「将当前渲染结果存为模板」已整体下线：页面不再引用渲染片段，
	// 也不再有任何应答模板的另存入口（纯文本模板直接在表单里填正文保存）。
	for _, gone := range []string{`{{template "pxe_templates.html"`, `data-wb-save-current="answer"`,
		"渲染应答文件", `data-wb-quick-form" data-wb-template-form data-wb-template-kind="answer"`} {
		if strings.Contains(page, gone) {
			t.Fatalf("应答模板区不应再出现「%s」", gone)
		}
	}
	if n := strings.Count(page, `name="answer_format" data-wb-answer-format>`); n != 1 {
		t.Fatalf("应答格式下拉应恰好 1 个（纯文本表单），得到 %d", n)
	}
	if _, err := FS.ReadFile("templates/pxe_templates.html"); err == nil {
		t.Fatal("pxe_templates.html 已整体下线，不应再存在于模板目录")
	}
}
