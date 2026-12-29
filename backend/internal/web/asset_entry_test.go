package web

// asset_entry_test.go —— 资产管理页「新增资产 / 导入 CSV」入口语义：
//   - 新增资产必须 hx-get /ui/assets/new → #form-slot（该挂载点非空时以二级窗口浮层展示）；
//   - 资产页内的导入按钮不得再整页跳到 /import（本页已有 #asset-import 导入面板），
//     改为 data-wb-goto-import 由 app.js 滚到面板并聚焦文件框；
//   - 切换页面（#main 被替换）时 app.js 必须清空 #form-slot / #dialog-slot，
//     否则新增资产表单会残留到装机模板、装机服务等页面。

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func assetPageBody(t *testing.T) string {
	t.Helper()
	e := newTestEnv(t)
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/assets", nil)
	req.Host = testHost
	e.router.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("/assets 应 200，实际 %d", w.Code)
	}
	body, _ := io.ReadAll(w.Body)
	return string(body)
}

func TestAssets_AddEntryTargetsFormSlot(t *testing.T) {
	body := assetPageBody(t)
	if !strings.Contains(body, `hx-get="/ui/assets/new" hx-target="#form-slot"`) {
		t.Fatal("新增资产必须 hx-get /ui/assets/new 且 target #form-slot（浮层二级窗口）")
	}
	if strings.Count(body, `hx-get="/ui/assets/new"`) < 1 {
		t.Fatal("资产页至少要有页头的新增资产入口")
	}
	if !strings.Contains(body, "data-wb-goto-import") {
		t.Fatal("页头导入 CSV 应带 data-wb-goto-import")
	}
}

func TestAssets_ImportEntryStaysOnPage(t *testing.T) {
	body := assetPageBody(t)
	if !strings.Contains(body, "data-wb-goto-import") {
		t.Fatal("导入 CSV 按钮应带 data-wb-goto-import（滚到本页导入面板）")
	}
	if strings.Contains(body, `hx-get="/import" hx-target="#main"`) {
		t.Fatal("资产页内不应再有整页跳到 /import 的按钮（会跳错页）")
	}
	if !strings.Contains(body, `id="asset-import"`) {
		t.Fatal("资产页应保留页内导入面板 #asset-import")
	}
}

func TestAppShell_ClearsSlotsOnNav(t *testing.T) {
	js, err := FS.ReadFile("static/app.js")
	if err != nil {
		t.Fatalf("读 app.js: %v", err)
	}
	src := string(js)
	if !strings.Contains(src, "tgt.id !== 'main'") {
		t.Fatal("app.js 需在 #main 整体替换后清理挂载点")
	}
	if !strings.Contains(src, "formSlot.innerHTML = ''") {
		t.Fatal("app.js 需清空 #form-slot，避免新增资产表单残留到其它页面")
	}
	if !strings.Contains(src, "data-wb-goto-import") {
		t.Fatal("app.js 需实现 data-wb-goto-import 的页内滚动")
	}
	css, err := FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("读 app.css: %v", err)
	}
	if !strings.Contains(string(css), "#form-slot:not(:empty)") {
		t.Fatal("app.css 需把非空 #form-slot 渲染为二级窗口浮层")
	}
}
