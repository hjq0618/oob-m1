package web

import (
	"strings"
	"testing"
)

// TestAuditPage_PagingAndFilterBarContract 守护审计页的两项交互契约：
//   - 筛选项排在同一块 .wb-filter 栅格里（宽屏每行 4 项，最多两行），不再一列竖排；
//   - 结果分页：筛选表单固定带 page=1，翻页按钮 hx-include 当前筛选并回写 URL。
func TestAuditPage_PagingAndFilterBarContract(t *testing.T) {
	b, err := FS.ReadFile("templates/audit_logs.html")
	if err != nil {
		t.Fatalf("读取 audit_logs.html 失败: %v", err)
	}
	s := string(b)
	for _, want := range []string{
		`<form id="audit-filter" class="wb-filter wb-filter--audit"`,
		`hx-vals='{"page": 1}'`,
		`id="audit-size" name="size"`,
		`hx-include="#audit-filter"`,
		`第 {{.Page}} / {{.PageCount}} 页`,
		`共 {{.Stats.Total}} 条`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("audit_logs.html 缺少 %q", want)
		}
	}
	// 旧「一列竖排」的筛选结构不应回来（底部导出/保留那行 wb-form__row 不受影响）。
	legacy := "<div class=\"wb-form__row\">\n      <label class=\"wb-form__label\">起始"
	if strings.Contains(s, legacy) {
		t.Fatal("筛选区不应退回 wb-form__row 竖排结构")
	}
	// 每页只允许白名单档位。
	for _, size := range []string{`value="20"`, `value="50"`, `value="100"`} {
		if !strings.Contains(s, size) {
			t.Fatalf("每页档位缺少 %s", size)
		}
	}
}

// TestAuditPage_ClearButtonContract 守护「日志清空」按钮：排在导出之后、走 hx-post 到
// /audit/purge、目标为整块 #audit-query、必须带 csrf 隐藏字段与二次确认文案、且是危险按钮样式。
func TestAuditPage_ClearButtonContract(t *testing.T) {
	b, err := FS.ReadFile("templates/audit_logs.html")
	if err != nil {
		t.Fatalf("读取 audit_logs.html 失败: %v", err)
	}
	s := string(b)
	for _, want := range []string{
		`hx-post="/audit/purge"`,
		`hx-target="#audit-query"`,
		`hx-swap="outerHTML"`,
		`hx-confirm="确认清空全部审计日志`,
		`class="wb-btn wb-btn--danger">日志清空</button>`,
		`name="csrf_token"`,
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("audit_logs.html 缺少 %q", want)
		}
	}
	// 位置契约：清空按钮必须出现在「导出 CSV」之后（用户要求的排布）。
	if i, j := strings.Index(s, "导出 CSV"), strings.Index(s, "日志清空</button>"); i >= 0 && j >= 0 && j < i {
		t.Fatal("日志清空按钮必须在导出按钮之后")
	}
}
