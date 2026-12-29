package web

// handler_pxe_observed_test.go —— 回归：
// ① GET /ui/pxe/observed 为只读 JSON，observedRequests 恒为数组（供面板 XHR 实时刷新）；
// ② 配置保存 / 服务启用两条预装机链路，standalone 默认端口即标准 67/69，
//    与一键装机共用 pxe.ApplyStandaloneDefaultPorts 口径。

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"

	"oob-m1/internal/pxe"
)

// TestPxe_ObservedEndpoint_ReturnsJSONArray：观测缓冲为空时也必须返回 JSON 对象且
// observedRequests 为数组（前端 Array.isArray 判定空态，不得是 null / 字符串）。
func TestPxe_ObservedEndpoint_ReturnsJSONArray(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetPXE(stubPXE{})

	w := req(t, e.router, http.MethodGet, "/ui/pxe/observed", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("GET /ui/pxe/observed 应 200，得到 %d", w.Code)
	}
	var body struct {
		ObservedRequests []consoleObservedJSON `json:"observedRequests"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("响应必须是合法 JSON: %v；body=%q", err, w.Body.String())
	}
	if body.ObservedRequests == nil {
		t.Fatal("observedRequests 必须是数组（空缓冲时为 []，不得为 null）")
	}
}

// TestPxe_ConfigSave_PoolCanBeCleared：地址池一旦设过，也必须能用「留空」清回默认。
// 旧实现把空值当作「未提交该字段」忽略，于是换网卡时旧池与新 bind 必然不同 /24，
// 保存恒定 T-85（文案还会被误读成「bind 不能改 / 主 Web 监听地址不可修改」）。
func TestPxe_ConfigSave_PoolCanBeCleared(t *testing.T) {
	e := newTestEnv(t)
	cfg := pxe.DefaultConfig()
	cfg.Bind = "192.168.17.1"
	cfg.PoolFrom = "192.168.17.96"
	cfg.PoolTo = "192.168.17.122"
	rec := &recordingPXE{cfg: cfg, repoReady: true}
	e.app.SetPXE(rec)

	v := makeV("csrf_token", e.app.csrf.Token(), "bind", "192.168.17.1",
		"pool_from", "", "pool_to", "")
	w := req(t, e.router, http.MethodPost, "/pxe/config", testHost, csrfHeader(e),
		formBody(v), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("保存配置应 200，得到 %d", w.Code)
	}
	if rec.savedCfg.PoolFrom != "" || rec.savedCfg.PoolTo != "" {
		t.Fatalf("留空必须清空地址池，实际 %q-%q", rec.savedCfg.PoolFrom, rec.savedCfg.PoolTo)
	}
	// 未提交该字段时保持当前值（表单局部提交不误清）。
	v2 := makeV("csrf_token", e.app.csrf.Token(), "bind", "192.168.17.1", "dhcp_mode", "off")
	w2 := req(t, e.router, http.MethodPost, "/pxe/config", testHost, csrfHeader(e),
		formBody(v2), "application/x-www-form-urlencoded")
	if w2.Code != http.StatusOK {
		t.Fatalf("保存配置应 200，得到 %d", w2.Code)
	}
	if rec.savedCfg.PoolFrom != "" || rec.savedCfg.PoolTo != "" {
		t.Fatalf("未提交地址池时不得凭空填值，实际 %q-%q", rec.savedCfg.PoolFrom, rec.savedCfg.PoolTo)
	}
}

// TestPxe_ConfigSave_StandaloneDefaultPortsShift：装机配置页直接保存 standalone（尚未装机）
// 时，默认端口就是 PXE ROM 广播的 67/69。
func TestPxe_ConfigSave_StandaloneDefaultPortsShift(t *testing.T) {
	e := newTestEnv(t)
	rec := &recordingPXE{cfg: pxe.DefaultConfig(), repoReady: true}
	e.app.SetPXE(rec)

	v := makeV("csrf_token", e.app.csrf.Token(), "bind", "192.168.17.1", "dhcp_mode", "standalone")
	w := req(t, e.router, http.MethodPost, "/pxe/config", testHost, csrfHeader(e),
		formBody(v), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("保存配置应 200，得到 %d", w.Code)
	}
	if rec.savedCfg.DHCPPort != 67 || rec.savedCfg.TFTPPort != 69 {
		t.Fatalf("standalone 保存配置的端口应为 67/69，实际 %d/%d",
			rec.savedCfg.DHCPPort, rec.savedCfg.TFTPPort)
	}
}

// TestPxe_ConfigSave_ProxyDefaultPorts：proxy 默认端口同样是 67/69，
// 便于与现场 DHCP 同端口共存（D3）。
func TestPxe_ConfigSave_ProxyDownshiftsDefaultPorts(t *testing.T) {
	e := newTestEnv(t)
	rec := &recordingPXE{cfg: pxe.DefaultConfig(), repoReady: true}
	e.app.SetPXE(rec)

	v := makeV("csrf_token", e.app.csrf.Token(), "bind", "192.168.17.1", "dhcp_mode", "proxy")
	w := req(t, e.router, http.MethodPost, "/pxe/config", testHost, csrfHeader(e),
		formBody(v), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("保存配置应 200，得到 %d", w.Code)
	}
	if rec.savedCfg.DHCPPort != 67 || rec.savedCfg.TFTPPort != 69 {
		t.Fatalf("proxy 默认端口应为 67/69，实际 %d/%d", rec.savedCfg.DHCPPort, rec.savedCfg.TFTPPort)
	}
}

// TestPxe_ConfigSave_DoesNotOverrideExplicitPorts：显式自定义端口不得被改写。
func TestPxe_ConfigSave_DoesNotOverrideExplicitPorts(t *testing.T) {
	e := newTestEnv(t)
	cfg := pxe.DefaultConfig()
	cfg.DHCPPort = 6768
	cfg.TFTPPort = 6970
	rec := &recordingPXE{cfg: cfg, repoReady: true}
	e.app.SetPXE(rec)

	v := makeV("csrf_token", e.app.csrf.Token(), "bind", "192.168.17.1",
		"dhcp_mode", "standalone", "dhcp_port", "6768", "tftp_port", "6970")
	w := req(t, e.router, http.MethodPost, "/pxe/config", testHost, csrfHeader(e),
		formBody(v), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("保存配置应 200，得到 %d", w.Code)
	}
	if rec.savedCfg.DHCPPort != 6768 || rec.savedCfg.TFTPPort != 6970 {
		t.Fatalf("显式端口不得被覆盖，实际 %d/%d", rec.savedCfg.DHCPPort, rec.savedCfg.TFTPPort)
	}
}

// TestPxe_Enable_StandaloneDefaultPortsShift：服务启用链路（无装机任务）standalone 时，
// 带给 Enable 的配置同样应是标准 67/69。
func TestPxe_Enable_StandaloneDefaultPortsShift(t *testing.T) {
	e := newTestEnv(t)
	cfg := pxe.DefaultConfig()
	cfg.DHCPMode = "standalone"
	rec := &recordingPXE{cfg: cfg, repoReady: true}
	e.app.SetPXE(rec)

	v := url.Values{"csrf_token": {e.app.csrf.Token()}, "confirm": {"1"}}
	w := req(t, e.router, http.MethodPost, "/pxe/service/enable", testHost, csrfHeader(e),
		formBody(v), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("启用服务应 200，得到 %d", w.Code)
	}
	if rec.enableCfg.DHCPMode != "standalone" ||
		rec.enableCfg.DHCPPort != 67 || rec.enableCfg.TFTPPort != 69 {
		t.Fatalf("Enable 必须带 standalone + 67/69，实际 %+v", rec.enableCfg)
	}
}
