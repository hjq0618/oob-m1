package web

// handler_stage5_switch_scope_test.go —— 开关归属契约（阶段 5）：
// 「启用总闸 / 启用装机服务 / 停用装机服务」只属于「装机服务」页（/pxe-service），
// 一键装机页（/pxe）只放 ①观测 → ⑤任务 的流程，不得再出现总闸与服务启停按钮；
// 数据面配置的 DHCP/TFTP 默认端口为标准 67/69。

import (
	"net/http"
	"strings"
	"testing"

	"oob-m1/internal/pxe"
)

// TestStage5_ConsoleHasNoServiceSwitches —— /pxe 页不含 optin / enable / disable 写按钮，
// 也不含总闸徽标；只保留只读服务状态与流程区块。
func TestStage5_ConsoleHasNoServiceSwitches(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()

	for _, bad := range []string{
		`/pxe/service/optin`,
		`/pxe/service/enable`,
		`/pxe/service/disable`,
	} {
		if strings.Contains(body, bad) {
			t.Fatalf("一键装机页不得包含服务开关端点 %s（应只在 /pxe-service）", bad)
		}
	}
	if strings.Contains(body, "总闸已开启") || strings.Contains(body, "总闸未开启") {
		t.Fatal("一键装机页不得再显示总闸徽标")
	}
	// 流程五区仍须齐全，避免误删。
	for _, want := range []string{"① 观测 · 监听到的 DHCP 请求", "② 准入清单", "③ 装机计划", "④ 启动目标机", "⑤ 任务与进度"} {
		if !strings.Contains(body, want) {
			t.Fatalf("一键装机页缺少流程区「%s」", want)
		}
	}
}

// TestStage5_ServicePageOwnsSwitches —— /pxe-service 页三类写按钮与三态徽标齐全。
func TestStage5_ServicePageOwnsSwitches(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-service", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe-service 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		`/pxe/service/optin`,
		`/pxe/service/enable`,
		`/pxe/service/disable`,
		`总闸`,
		`运行预检`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("装机服务页缺少「%s」", want)
		}
	}
	// 数据面配置默认端口为标准 67/69。
	if !strings.Contains(body, `name="dhcp_port"`) || !strings.Contains(body, `name="tftp_port"`) {
		t.Fatal("装机服务页应包含数据面配置的端口字段")
	}
}

// TestStage5_DataPlaneConfigComesFirst —— 装机服务页把「数据面配置」放在服务状态区之上：
// 先配监听地址 / 端口 / 地址池，再谈启停与总闸。
func TestStage5_DataPlaneConfigComesFirst(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-service", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /pxe-service 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	cfgIdx := strings.Index(body, `name="dhcp_port"`)
	stsIdx := strings.Index(body, `id="pxe-service"`)
	if cfgIdx < 0 || stsIdx < 0 {
		t.Fatalf("页面应同时含数据面配置与状态区（cfg=%d, sts=%d）", cfgIdx, stsIdx)
	}
	if cfgIdx > stsIdx {
		t.Fatal("数据面配置应排在服务状态区之前")
	}
}

// TestStage5_DefaultDataPlanePortsStandard —— 默认配置即 67/69，兼容入口不再改写端口。
func TestStage5_DefaultDataPlanePortsStandard(t *testing.T) {
	cfg := pxe.DefaultConfig()
	if cfg.DHCPPort != 67 || cfg.TFTPPort != 69 {
		t.Fatalf("数据面配置默认端口应为 67/69，实际 %d/%d", cfg.DHCPPort, cfg.TFTPPort)
	}
	cfg.DHCPMode = "standalone"
	pxe.ApplyDefaultLowPorts(&cfg)
	if cfg.DHCPPort != 67 || cfg.TFTPPort != 69 {
		t.Fatalf("兼容入口不得改坏默认端口，实际 %d/%d", cfg.DHCPPort, cfg.TFTPPort)
	}
	cfg.DHCPPort = 6767
	cfg.TFTPPort = 6969
	pxe.ApplyDefaultLowPorts(&cfg)
	if cfg.DHCPPort != 6767 || cfg.TFTPPort != 6969 {
		t.Fatalf("显式高位端口不得被改写，实际 %d/%d", cfg.DHCPPort, cfg.TFTPPort)
	}
}
