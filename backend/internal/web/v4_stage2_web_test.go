package web

// v4_stage2_web_test.go —— v4 第 2 阶段 Web 层回归（A1/A2/A3/A4/D2/B3）：
//  ① target_mac 改可选：渲染页无 required、并列醒目监听模式提示；
//  ② 观测请求面板：空态文案、payload observedRequests 字段、刷新按钮；
//  ③ 任务/结果两态渲染：监听中（未认领）/ 已认领 · 实际 MAC；
//  ⑤ D2 预览网络摘要：空 plan 走 DHCP、静态 plan 回显 IP/掩码/网关。

import (
	"net/http"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

// ① A1：/pxe 渲染页 target_mac 不带 required，并列醒目提示含「监听模式」「只开一台」。

// regexpTargetMacTag 取出 target_mac 的控件标签（测试辅助，不引新框架）。
func regexpTargetMacTag(html string) string {
	idx := strings.Index(html, `name="target_mac"`)
	if idx < 0 {
		return ""
	}
	start := strings.LastIndex(html[:idx], "<input")
	if start < 0 {
		return ""
	}
	end := strings.Index(html[idx:], ">")
	if end < 0 {
		return ""
	}
	return html[start : idx+end+1]
}

// ② A2：观测面板空态文案 + payload observedRequests 字段 + 手动刷新按钮。
func TestV4_Console_ObservedPanelEmptyStateAndPayload(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe → %d，期望 200", w.Code)
	}
	body := w.Body.String()

	if !strings.Contains(body, "本次尚未监听到 DHCP 请求。监听模式下请先上电一台目标机。") {
		t.Errorf("缺少观测面板空态文案")
	}
	if !strings.Contains(body, `id="pxe-observed-body"`) || !strings.Contains(body, `id="pxe-observed-refresh"`) {
		t.Errorf("缺少观测面板表格容器 / 刷新按钮")
	}
	if !strings.Contains(body, `"observedRequests"`) {
		t.Errorf("console payload 缺少 observedRequests 字段")
	}
}

// ③ A3：任务列表两态渲染——未认领「监听中（未认领）」，已认领「已认领 · 实际 MAC」。
func TestV4_Tasks_ClaimStatesRender(t *testing.T) {
	e := newTestEnv(t)
	data := PxeTasksData{
		Tasks: []PxeTaskItem{
			{ID: "task-unclaimed", AssetID: 1, Stage: "pending", ClaimState: pxe.ClaimStateUnclaimed, ActualMAC: "", ClaimLabel: "监听中(未认领)"},
			{ID: "task-claimed", AssetID: 1, Stage: "booting", ClaimState: pxe.ClaimStateClaimed, ActualMAC: "001122334455", ActualMACColon: "00:11:22:33:44:55", ClaimLabel: "已认领"},
		},
	}
	body, err := e.app.renderer.Render("pxe_tasks.html", data)
	if err != nil {
		t.Fatalf("渲染 pxe_tasks.html 失败: %v", err)
	}
	if !strings.Contains(body, "监听中（未认领）") {
		t.Errorf("未认领态应渲染「监听中（未认领）」:\n%s", body)
	}
	if !strings.Contains(body, "已认领 · 实际 MAC") || !strings.Contains(body, "00:11:22:33:44:55") {
		t.Errorf("已认领态应渲染「已认领 · 实际 MAC <完整 MAC>」:\n%s", body)
	}
}
