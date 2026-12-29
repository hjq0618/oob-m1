package web

// handler_pxecfg_iso_pane_test.go —— 「介质导入」区重排后的回归。
//
// 用户口径：
//  1. 模板管理置顶、用卡片框起来、每条模板一行、编辑/重命名走弹层；
//  2. 下线「将当前 ISO 产物存为模板」这个全局按钮（产物行内入口才是实际路径）；
//  3. 已导入产物与提取物默认折叠（导入/查看后自动展开）。

import (
	"net/http"
	"strings"
	"testing"
)

func TestPxeConfig_IsoPane_TemplatesFirstAndFoldedProducts(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-config 应 200，得到 %d", w.Code)
	}
	b := w.Body.String()

	// 1) 模板管理卡片在导入区之前（置顶），只留列表；「新增模板」按钮已删除
	//    （新增入口在产物行内的「存为模板」，编辑/重命名在行内按钮 + 弹层）。
	cardAt := strings.Index(b, `wb-card--templates`)
	isoAt := strings.Index(b, `id="pxe-iso"`)
	if cardAt < 0 || isoAt < 0 || cardAt > isoAt {
		t.Fatalf("模板管理卡片应排在 ISO 导入区之前（card=%d iso=%d）", cardAt, isoAt)
	}
	if !strings.Contains(b, `data-wb-template-list="iso"`) || !strings.Contains(b, `class="wb-card__title"`) {
		t.Fatal("ISO 区应含模板卡片与列表挂载点")
	}
	if strings.Contains(b, `data-wb-template-new`) || strings.Contains(b, "新增模板") {
		t.Fatal("「新增模板」按钮应已删除")
	}

	// 2) 全局「将当前 ISO 产物存为模板」按钮已下线（产物行内的 data-wb-iso-save-template 仍保留，
	//    它在 pxe_iso.html 里按行渲染，空库时页面不会出现，故对片段源文件断言）。
	if strings.Contains(b, "将当前 ISO 产物存为模板") {
		t.Fatal("全局 ISO 另存按钮应已删除")
	}
	frag, err := FS.ReadFile("templates/pxe_iso.html")
	if err != nil {
		t.Fatalf("读取镜像 pxe_iso.html 失败: %v", err)
	}
	if !strings.Contains(string(frag), "data-wb-iso-save-template") {
		t.Fatal("产物行内的「存为模板」入口应保留")
	}

	// 常驻创建表单已改为弹层：kind=iso 的表单只剩隐藏的 quick form 一份。
	if n := strings.Count(b, `data-wb-template-kind="iso"`); n != 1 {
		t.Fatalf("kind=iso 表单应只余隐藏 quick form 一份，实际 %d 份", n)
	}

	// 3) 整盘 ISO 单独一张表（始终渲染）；提取物不铺在页面上：行内「查看提取物」+ 隐藏数据源。
	if !strings.Contains(b, `class="wb-table-wrap wb-iso-list"`) {
		t.Fatal("整盘 ISO 应单表渲染（wb-iso-list）")
	}
	if !strings.Contains(string(frag), "data-wb-iso-extracts-view") {
		t.Fatal("整盘 ISO 行应有「查看提取物」入口")
	}
	if !strings.Contains(string(frag), `data-wb-iso-extract-source`) {
		t.Fatal("提取物应由隐藏数据源渲染，供弹层读取")
	}
	if strings.Contains(string(frag), `class="wb-iso-extracts"`) {
		t.Fatal("提取物折叠 details 已改为弹层查看，不应再存在")
	}

	// app.js 侧：ISO 编辑仍走弹层；「新增模板」按钮的委托处理已删除。
	js, err := FS.ReadFile("static/app.js")
	if err != nil {
		t.Fatalf("读取镜像 app.js 失败: %v", err)
	}
	code := string(js)
	for _, marker := range []string{
		"function openIsoTemplateDialog",
		"openIsoTemplateDialog(findTemplateItem('iso'",
		"function openIsoExtractDialog",
		"data-wb-iso-extract-source",
		"htmx.process(form)",
	} {
		if !strings.Contains(code, marker) {
			t.Fatalf("app.js 缺少 %q", marker)
		}
	}
	if strings.Contains(code, "结果另存") {
		t.Fatal("「存为模板」不应再自动填写描述")
	}
	if strings.Contains(code, "data-wb-template-new") {
		t.Fatal("app.js 不应再处理已删除的「新增模板」按钮")
	}
	if strings.Contains(code, "data-wb-iso-products") {
		t.Fatal("app.js 不应再引用旧的产物折叠块")
	}

	// 弹层表单必须带 data-wb-template-form / data-wb-body-field，才能复用 body 序列化链路。
	for _, marker := range []string{
		"form.setAttribute('data-wb-template-form', '')",
		"el.setAttribute('data-wb-body-field', bodyField)",
	} {
		if !strings.Contains(code, marker) {
			t.Fatalf("弹层表单缺少模板表单标记 %q", marker)
		}
	}
}

// TestPxeConfig_IsoSaveTemplateDialog_OwnsOSKey 守护「系统类型」字段的归属调整：
//   - 导入表单不再有 os_key 下拉（导入时 os_key 由后端分类器自动写入，表单字段无人读取）；
//   - os_key 改由「存为模板」弹层填写：每行按钮带解析结果 data-iso-oskey，弹层预填、可改、
//     可留空表示不指定；
//   - app.js 不再从页面下拉兜底 kylin（那会把 kylin 写进任意 ISO 模板，触发装机 T-101）。
func TestPxeConfig_IsoSaveTemplateDialog_OwnsOSKey(t *testing.T) {
	frag, err := FS.ReadFile("templates/pxe_iso.html")
	if err != nil {
		t.Fatalf("读取镜像 pxe_iso.html 失败: %v", err)
	}
	isoHTML := string(frag)
	if strings.Contains(isoHTML, "pxe-iso-oskey") || strings.Contains(isoHTML, `name="os_key"`) {
		t.Fatal("ISO 导入表单不应再有 os_key 下拉")
	}
	for _, want := range []string{
		"data-iso-oskey=\"{{.OSKey}}\"",
		"data-iso-name=\"{{.Name}}\"",
		"解析未归类",
	} {
		if !strings.Contains(isoHTML, want) {
			t.Fatalf("pxe_iso.html 缺少 %q", want)
		}
	}

	js, err := FS.ReadFile("static/app.js")
	if err != nil {
		t.Fatalf("读取镜像 app.js 失败: %v", err)
	}
	code := string(js)
	for _, want := range []string{
		"function openIsoSaveTemplateDialog",
		"openIsoSaveTemplateDialog(isoBtn)",
		"已按 ISO 内容自动识别为",
	} {
		if !strings.Contains(code, want) {
			t.Fatalf("app.js 缺少 %q", want)
		}
	}
	if strings.Contains(code, "pxe-iso-oskey") {
		t.Fatal("app.js 不应再引用已删除的导入区 os_key 下拉")
	}
	if strings.Contains(code, "override.os_key || (sel ?") {
		t.Fatal("app.js 不应再从页面下拉兜底 os_key")
	}
}
