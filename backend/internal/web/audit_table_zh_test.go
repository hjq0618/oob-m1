package web

// audit_table_zh_test.go —— 审计表格「操作 / 目标 / 结果」列中文化：
// 展示用中文名，落库代码值保持不变（导出、筛选、排查仍看代码）。

import (
	"strings"
	"testing"

	"oob-m1/internal/audit"
)

func TestAudit_RowViewLocalizesCodes(t *testing.T) {
	v := toAuditRowView(audit.Row{Op: "create", TargetKind: "asset", Result: "ok"})
	if v.OpText != "新增" || v.KindText != "资产" || v.ResultText != "成功" {
		t.Fatalf("中文列不符：op=%q kind=%q result=%q", v.OpText, v.KindText, v.ResultText)
	}
	// 代码值本身必须保留（导出/筛选口径依赖它）。
	if v.Op != "create" || v.TargetKind != "asset" || v.Result != "ok" {
		t.Fatalf("代码值被改写：%+v", v)
	}

	// 未收录的代码值原样回显，不能显示成空。
	v2 := toAuditRowView(audit.Row{Op: "power-on", TargetKind: "unknown_kind", Result: "miss"})
	if v2.OpText != "power-on" || v2.KindText != "unknown_kind" || v2.ResultText != "miss" {
		t.Fatalf("未收录代码应原样回显，得到 op=%q kind=%q result=%q", v2.OpText, v2.KindText, v2.ResultText)
	}
}

func TestAudit_StatsCountsAreChineseAndSorted(t *testing.T) {
	got := auditCountViews(map[string]int{"create": 3, "update": 1, "export": 2}, auditOpLabelMap)
	want := []AuditCountView{{Label: "新增", Count: 3}, {Label: "导出", Count: 2}, {Label: "修改", Count: 1}}
	if len(got) != len(want) {
		t.Fatalf("条数不符：%+v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("第 %d 项应为 %+v，得到 %+v", i, want[i], got[i])
		}
	}

	res := auditCountViews(map[string]int{"ok": 5, "fail": 2}, auditResultLabels)
	if res[0].Label != "成功" || res[0].Count != 5 || res[1].Label != "失败" {
		t.Fatalf("结果统计未中文化：%+v", res)
	}
}

// 模板必须用中文列字段，不得再直接渲染代码值。
func TestAuditTemplate_UsesChineseColumns(t *testing.T) {
	src, err := FS.ReadFile("templates/audit_logs.html")
	if err != nil {
		t.Fatalf("读取模板失败: %v", err)
	}
	body := string(src)
	for _, want := range []string{"{{.OpText}}", "{{.KindText}}", "{{.ResultText}}", ".Stats.ByOpText", ".Stats.ByResultText"} {
		if !strings.Contains(body, want) {
			t.Fatalf("审计模板缺少中文列 %q", want)
		}
	}
	for _, bad := range []string{"<td>{{.Op}}</td>", "<td>{{.TargetKind}}", "<td>{{.Result}}", ".Stats.ByOp}}"} {
		if strings.Contains(body, bad) {
			t.Fatalf("审计模板仍在直接渲染代码值：%q", bad)
		}
	}
}
