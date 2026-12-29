package web

// handler_stage4_nav_test.go —— 阶段 4 契约：导航收敛为四页 + 厂商 Profile + 审计日志，
// 「批量编排」并入资产管理页的页内 tab（路径 /batch 不变），「装机配置」更名「装机模板」。

import (
	"net/http"
	"strings"
	"testing"
)

// TestStage4_NavSixEntriesAndRename —— 顶部导航 6 条、不再含 /batch 入口、
// 「装机配置」已改名「装机模板」且仍指向 /pxe-config。
func TestStage4_NavSixEntriesAndRename(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/assets", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /assets 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()

	if strings.Contains(body, `>装机配置</a>`) {
		t.Fatal("导航不得再出现旧名「装机配置」")
	}
	if !strings.Contains(body, `>装机模板</a>`) {
		t.Fatal("导航应出现「装机模板」")
	}
	// 顶栏不再有 /batch 入口：只在页内 tab 中出现，且 nav 属性组合不得命中顶栏。
	if strings.Contains(body, `href="/batch" hx-get="/batch" hx-target="#main" hx-swap="innerHTML" hx-push-url="true" data-wb-nav`) {
		t.Fatal("「批量编排」不应再是顶栏导航项（data-wb-nav）")
	}
	for _, want := range []string{"资产管理", "装机模板", "装机服务", "一键装机", "厂商 Profile", "审计日志"} {
		if !strings.Contains(body, ">"+want+"</a>") {
			t.Fatalf("导航缺少「%s」", want)
		}
	}
}

// TestStage4_BatchMergedIntoTab —— 资产页与批量页互为页内 tab，路径保持 /assets 与 /batch。
func TestStage4_BatchMergedIntoTab(t *testing.T) {
	e := newTestEnv(t)

	w := req(t, e.router, http.MethodGet, "/assets", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /assets 应 200，得到 %d", w.Code)
	}
	assets := w.Body.String()
	if !strings.Contains(assets, `aria-label="资产管理子页"`) {
		t.Fatal("资产页缺少页内 tab 条")
	}
	if !strings.Contains(assets, `href="/batch"`) {
		t.Fatal("资产页 tab 应提供 /batch 入口")
	}

	w = req(t, e.router, http.MethodGet, "/batch", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /batch 应 200，得到 %d", w.Code)
	}
	batch := w.Body.String()
	if !strings.Contains(batch, `aria-label="资产管理子页"`) || !strings.Contains(batch, `href="/assets"`) {
		t.Fatal("批量页 tab 应能回到 /assets")
	}
}

// TestStage4_TemplatePageRenamed —— 装机模板页标题与 tab 区文案均已改名。
func TestStage4_TemplatePageRenamed(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe-config 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "装机模板") {
		t.Fatal("装机模板页应出现「装机模板」标题")
	}
	if strings.Contains(body, `>装机配置<`) {
		t.Fatal("装机模板页不应再出现「装机配置」旧称")
	}
}
