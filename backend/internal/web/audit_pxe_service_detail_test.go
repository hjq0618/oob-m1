package web

// audit_pxe_service_detail_test.go —— E2 收口：装机服务启用 / 停用审计行可追溯、
// 可区分。走完整 HTTP + 中间件链路，断言两行 detail_masked 分别带 enabled 真值 /
// 假值与 dhcp_mode，且 actor / 时间字段非空。

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/audit"
)

// TestPxeService_AuditDetailEnableDisable —— 启用与停用各落一条 pxe_service 行：
// 启用行含 `"enabled":true`，停用行含 `"enabled":false`；两行均含 dhcp_mode。
func TestPxeService_AuditDetailEnableDisable(t *testing.T) {
	e := newTestEnv(t)
	const ct = "application/x-www-form-urlencoded"

	// 启用（E-51，confirm=1 二次确认；确认表单透传当前 dhcp_mode）。
	w := req(t, e.router, http.MethodPost, "/pxe/service/enable", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "confirm", "1", "dhcp_mode", "off")), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /pxe/service/enable → %d，期望 200", w.Code)
	}

	// 停用（E-52；表单不透传 dhcp_mode，摘要回读当前配置）。
	w = req(t, e.router, http.MethodPost, "/pxe/service/disable", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "confirm", "1")), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /pxe/service/disable → %d，期望 200", w.Code)
	}

	e.sink.Shutdown(context.Background())
	rows, err := e.sink.Query(audit.Filter{TargetKind: "pxe_service", Limit: 50})
	if err != nil {
		t.Fatalf("查询 pxe_service 审计行失败: %v", err)
	}

	var enabledRow, disabledRow *audit.Row
	for i := range rows {
		r := rows[i]
		if r.Op != "update" || r.TargetKind != "pxe_service" {
			continue
		}
		switch {
		case strings.Contains(r.DetailMasked, `"enabled":true`):
			enabledRow = &rows[i]
		case strings.Contains(r.DetailMasked, `"enabled":false`):
			disabledRow = &rows[i]
		}
	}
	if enabledRow == nil {
		t.Fatal("启用行未落 `\"enabled\":true` 摘要")
	}
	if disabledRow == nil {
		t.Fatal("停用行未落 `\"enabled\":false` 摘要")
	}

	for _, r := range []*audit.Row{enabledRow, disabledRow} {
		if r.Result != "ok" {
			t.Fatalf("成功行 result 应为 ok，得到 %q", r.Result)
		}
		if r.ActorType == "" || r.ActorID == "" || r.OccurredAt == "" {
			t.Fatalf("审计行缺 actor/时间字段: %+v", r)
		}
		if !strings.Contains(r.DetailMasked, `"dhcp_mode":`) {
			t.Fatalf("摘要缺 dhcp_mode 字段: %q", r.DetailMasked)
		}
	}
	if !strings.Contains(enabledRow.DetailMasked, `"dhcp_mode":"off"`) {
		t.Fatalf("启用行 dhcp_mode 应为 off，实际 %q", enabledRow.DetailMasked)
	}
	if !strings.Contains(disabledRow.DetailMasked, `"dhcp_mode":"off"`) {
		t.Fatalf("停用行 dhcp_mode 应为 off（回读当前配置），实际 %q", disabledRow.DetailMasked)
	}
}

// TestPxeServiceEnabledDerivation —— enabled 派生口径单测：enable→true、
// disable→false、optin 按 on 表单值；非 pxe_service 路径不命中。
func TestPxeServiceEnabledDerivation(t *testing.T) {
	cases := []struct {
		path string
		on   string
		want bool
		ok   bool
	}{
		{"/pxe/service/enable", "", true, true},
		{"/pxe/service/disable", "", false, true},
		{"/pxe/service/optin", "1", true, true},
		{"/pxe/service/optin", "0", false, true},
		{"/pxe/config", "", false, false},
	}
	for _, tc := range cases {
		got, ok := pxeServiceEnabled(tc.path, url.Values{"on": {tc.on}})
		if ok != tc.ok || got != tc.want {
			t.Errorf("pxeServiceEnabled(%q, on=%q) = %v,%v; want %v,%v",
				tc.path, tc.on, got, ok, tc.want, tc.ok)
		}
	}
}

// TestInstallAuditDetail_FailureHasContext —— F-07：一键装机失败审计说明不再为空，
// 应带错误码与脱敏后的目标摘要（MAC 只留尾四位）。
func TestInstallAuditDetail_FailureHasContext(t *testing.T) {
	gin.SetMode(gin.TestMode)
	c, _ := gin.CreateTestContext(httptest.NewRecorder())
	body := "target_ip=192.168.17.220&target_mac=00%3A0c%3A29%3A59%3A61%3A0e" +
		"&template_id=3&target_os=kylin&dhcp_mode=standalone"
	c.Request = httptest.NewRequest(http.MethodPost, "/pxe/install/once", strings.NewReader(body))
	c.Request.Header.Set("Content-Type", "application/x-www-form-urlencoded")

	got := installAuditDetail(c, auditPlan{Op: "create", Kind: "install"}, "T-85")
	for _, want := range []string{
		`"error":"T-85"`,
		`"target_ip":"192.168.17.220"`,
		`"mac_tail":"610e"`,
		`"template_id":"3"`,
		`"target_os":"kylin"`,
		`"dhcp_mode":"standalone"`,
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("装机审计摘要缺 %s，实际 %q", want, got)
		}
	}
	if strings.Contains(got, "00:0c:29") || strings.Contains(got, "59:61:0e") {
		t.Fatalf("审计摘要不应记录完整 MAC: %q", got)
	}
}
