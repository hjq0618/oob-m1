package web

// ui_localization_test.go —— 审计筛选下拉中文化 + 日期确认按钮；②「加入装机计划」主按钮配色。

import (
	"net/http"
	"strings"
	"testing"
)

// 审计页：操作 / 目标类型下拉显示中文名（value 仍是入库代码值），
// 日期区间旁有「确定」提交按钮，且筛选行为不变。
func TestAudit_FiltersAreChineseWithDateConfirm(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/audit", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /audit 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()

	// 中文标签可见；代码值仍在 value 上（否则筛选查不到）。
	for _, want := range []string{
		`>新增</option>`, `>修改</option>`, `>删除</option>`, `>批次取消</option>`,
		`>资产</option>`, `>装机模板</option>`, `>数据面配置</option>`, `>审计记录</option>`,
		`value="create"`, `value="asset"`, `value="pipeline_cancel"`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("审计筛选下拉缺少 %q", want)
		}
	}
	// 下拉里不得再把裸代码值当显示文本。
	for _, bad := range []string{`>pipeline_cancel</option>`, `>pxe_config</option>`} {
		if strings.Contains(body, bad) {
			t.Fatalf("下拉显示文本未中文化：%q", bad)
		}
	}
	// 日期区间改成「只读文本 + 自绘选择器」：面板自己带「确定」按钮（原生弹层没有）。
	if !strings.Contains(body, `data-wb-dtp`) || strings.Contains(body, `data-wb-date-confirm`) {
		t.Fatal("日期区间应为 data-wb-dtp 字段，且不应再有页面级 data-wb-date-confirm 按钮")
	}
	if !strings.Contains(body, `<input type="hidden" name="since"`) || !strings.Contains(body, `<input type="hidden" name="until"`) {
		t.Fatal("since/until 仍须作为表单字段提交（hidden 承载值）")
	}
	if strings.Contains(body, `type="datetime-local"`) {
		t.Fatal("不应再用原生 datetime-local（其弹层无「确定」）")
	}

	// 选择器脚本与样式必须随包下发：面板含 清除 / 今天 / **确定**，日格 + 时间输入齐全。
	js := req(t, e.router, http.MethodGet, "/static/app.js", testHost, nil, nil, "").Body.String()
	for _, want := range []string{"data-wb-dtp", "wb-dtp__grid", "data-dtp-ok", "data-dtp-clear", "data-dtp-today", "data-dtp-hour", "data-dtp-min"} {
		if !strings.Contains(js, want) {
			t.Fatalf("app.js 缺少日期选择器锚点 %q", want)
		}
	}
	if !strings.Contains(js, ">确定</button>") {
		t.Fatal("日期选择器面板缺少「确定」按钮")
	}
	css := req(t, e.router, http.MethodGet, "/static/app.css", testHost, nil, nil, "").Body.String()
	for _, want := range []string{".wb-dtp {", ".wb-dtp__grid", ".wb-dtp__day--sel", ".wb-dtp__foot"} {
		if !strings.Contains(css, want) {
			t.Fatalf("app.css 缺少日期选择器样式 %q", want)
		}
	}
}

// 审计页：已选中的中文项仍能按 value 回显 selected。
func TestAudit_FilterKeepsSelection(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/audit?op=create&target_kind=asset", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /audit?op=create&target_kind=asset 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `<option value="create" selected>新增</option>`) {
		t.Fatal("op=create 应回显「新增」为 selected")
	}
	if !strings.Contains(body, `<option value="asset" selected>资产</option>`) {
		t.Fatal("target_kind=asset 应回显「资产」为 selected")
	}
}

// ②「加入装机计划」应为主按钮（蓝色），排障时不会与普通次级按钮混淆。
func TestStage6_JoinPlanButtonIsPrimary(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `class="wb-btn wb-btn--primary" data-wb-adj-join`) {
		t.Fatal("「加入装机计划」应为 wb-btn--primary 主按钮")
	}
}
