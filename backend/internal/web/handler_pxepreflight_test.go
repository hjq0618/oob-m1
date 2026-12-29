package web

// handler_pxepreflight_test.go —— T2 GET /ui/pxe/preflight 契约：
// 只读 JSON、无需 CSRF、字段齐全、服务未就绪时返回 fail-closed 默认。

import (
	"encoding/json"
	"net/http"
	"testing"
)

func TestPxePreflight_ReturnsJSONFields(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/ui/pxe/preflight", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("preflight 应 200，得到 %d", w.Code)
	}
	var got struct {
		GPL          bool     `json:"gpl"`
		NextServer   bool     `json:"next_server"`
		DHCPMode     string   `json:"dhcp_mode"`
		DHCPSelfTest bool     `json:"dhcp_self_test"`
		Messages     []string `json:"messages"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("preflight 应为合法 JSON: %v body=%q", err, w.Body.String())
	}
	if got.DHCPMode != "proxy" || !got.GPL || !got.NextServer || !got.DHCPSelfTest {
		t.Fatalf("stub 预检字段不符: %+v", got)
	}
	if len(got.Messages) == 0 {
		t.Fatal("preflight 必须包含 messages")
	}
}

func TestPxePreflight_NoPXE_FailClosed(t *testing.T) {
	e := newTestEnvNoPXE(t)
	w := req(t, e.router, http.MethodGet, "/ui/pxe/preflight", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("preflight 应 200，得到 %d", w.Code)
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("应为合法 JSON: %v", err)
	}
	if got["gpl"] != false || got["dhcp_self_test"] != false {
		t.Fatalf("无 PXE 服务必须 fail-closed: %+v", got)
	}
}
