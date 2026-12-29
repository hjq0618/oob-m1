package web

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"oob-m1/internal/asset"
	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/ipmi"
	"oob-m1/internal/probe"
	"oob-m1/internal/store"
)

// envWithIPMI 复用 newTestEnv 的加密/DB 装配，但注入真实 *ipmi.Service 并把
// transport 替换为可控 fakeClient，从而端到端覆盖 web 层 E-20~E-27 与 D-05 口径。
func envWithIPMI(t *testing.T, clientFn func() ipmi.Client) *testEnv {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 3)
	}
	t.Setenv(config.EnvMasterKey, base64.StdEncoding.EncodeToString(raw))
	mk, err := cred.LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	dbPath := t.TempDir() + "/web-ipmi.db"
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := asset.NewService(db, cred.NewCipher(mk))
	ipmiSvc := ipmi.NewService(db, cred.NewCipher(mk))
	ipmiSvc.SetClientForTest(clientFn)
	app, err := New(svc, probe.NewRunner(db), ipmiSvc, stubRedfish{}, "v1.0.0-test")
	if err != nil {
		t.Fatalf("web.New 失败: %v", err)
	}
	return &testEnv{app: app, router: app.Router(), dbPath: dbPath}
}

func insertProto(t *testing.T, e *testEnv, name, ip, proto string) int64 {
	t.Helper()
	db, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := store.Insert(db, store.AssetWrite{
		Name: name, BMCIp: ip, Protocol: proto, Group: "G",
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// createIpmiAsset 直接经 store 插入一个 IPMI 资产并返回其真实 id（凭据用与 env 同
// 口径的主密钥加密），避免依赖自增 id 顺序；pw 为空则表示无凭据。
func createIpmiAsset(t *testing.T, e *testEnv, name, ip, pw string) int64 {
	t.Helper()
	mk, err := cred.LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	ciph := cred.NewCipher(mk)
	var enc string
	if pw != "" {
		if enc, err = ciph.Encrypt(pw); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	id, err := store.Insert(db, store.AssetWrite{
		Name: name, BMCIp: ip, Protocol: "IPMI", Username: "admin",
		PasswordEnc: enc, Group: "G",
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// TestIpmi_E20ConsolePrecheck 覆盖 E-20 前置：不存在 → T-12；非 IPMI → T-50；
// IPMI → 控制台片段（根 #ipmi-console）。
func TestIpmi_E20ConsolePrecheck(t *testing.T) {
	e := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("ok") })

	// 不存在资产（HX 态）→ 200 + T-12 Toast（D-05：绝不 4xx）。
	w := req(t, e.router, http.MethodGet, "/assets/999/ipmi", testHost,
		map[string]string{"HX-Request": "true"}, nil, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-12")) {
		t.Fatalf("E-20 缺失资产应 200 + T-12，得到 %d %q", w.Code, w.Body.String())
	}

	// 非 IPMI 资产（HX 态）→ 200 + T-50 Toast。
	idR := insertProto(t, e, "Redfish-1", "10.0.0.10", "Redfish")
	w = req(t, e.router, http.MethodGet, "/assets/"+strconv.FormatInt(idR, 10)+"/ipmi", testHost,
		map[string]string{"HX-Request": "true"}, nil, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-50")) {
		t.Fatalf("E-20 非 IPMI 应 200 + T-50，得到 %d %q", w.Code, w.Body.String())
	}

	// IPMI 资产（有凭据）→ 200 + 控制台片段根 #ipmi-console。
	idOk := createIpmiAsset(t, e, "IPMI-1", "10.0.0.11", "pw")
	w = req(t, e.router, http.MethodGet, "/assets/"+strconv.FormatInt(idOk, 10)+"/ipmi", testHost,
		map[string]string{"HX-Request": "true"}, nil, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="ipmi-console"`) {
		t.Fatalf("E-20 IPMI 资产应 200 + #ipmi-console，得到 %d %q", w.Code, w.Body.String())
	}

	// IPMI 资产（无凭据）→ 仍渲染控制台，并提示未配置凭据（不泄漏凭据）。
	idNo := createIpmiAsset(t, e, "IPMI-2", "10.0.0.12", "")
	w = req(t, e.router, http.MethodGet, "/assets/"+strconv.FormatInt(idNo, 10)+"/ipmi", testHost,
		map[string]string{"HX-Request": "true"}, nil, "")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `id="ipmi-console"`) {
		t.Fatalf("E-20 无凭据 IPMI 应 200 + #ipmi-console，得到 %d", w.Code)
	}
	if !strings.Contains(body, "未配置凭据") {
		t.Fatal("无凭据 IPMI 控制台应提示「未配置凭据」")
	}
}

// TestIpmi_E21PowerHighRiskConfirm 覆盖 E-21：高危二次确认 + 低危直执行 +
// 业务失败 200+Toast（T-51/T-53）。
func TestIpmi_E21PowerHighRiskConfirm(t *testing.T) {
	e := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("ok") })
	createAsset(t, e, "PWR", "10.0.0.20", "pw")

	// 高危动作（off）首次 POST → 200 + #dialog-slot 二次确认片段。
	w := req(t, e.router, http.MethodPost, "/assets/1/ipmi/power", testHost, csrfHeader(e),
		formBody(url.Values{"action": {"off"}}), "application/x-www-form-urlencoded")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `id="dialog-slot"`) {
		t.Fatalf("E-21 高危首次应 200 + #dialog-slot，得到 %d %q", w.Code, body)
	}
	if !strings.Contains(body, `name="confirm" value="1"`) {
		t.Fatal("确认片段必须携带 confirm=1 隐藏字段")
	}

	// 确认 POST（confirm=1）→ 200 + #ipmi-result 成功片段。
	w = req(t, e.router, http.MethodPost, "/assets/1/ipmi/power", testHost, csrfHeader(e),
		formBody(url.Values{"action": {"off"}, "confirm": {"1"}}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="ipmi-result"`) {
		t.Fatalf("E-21 确认应 200 + #ipmi-result，得到 %d", w.Code)
	}

	// 低危动作（on）直接执行，无确认弹窗。
	w = req(t, e.router, http.MethodPost, "/assets/1/ipmi/power", testHost, csrfHeader(e),
		formBody(url.Values{"action": {"on"}}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="ipmi-result"`) {
		t.Fatalf("E-21 低危应直接 200 + #ipmi-result，得到 %d", w.Code)
	}

	// 无凭据资产 → 200 + T-51 Toast（openConn 判定）。
	e2 := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("ok") })
	createAsset(t, e2, "NOCRED", "10.0.0.21", "")
	w = req(t, e2.router, http.MethodPost, "/assets/1/ipmi/power", testHost, csrfHeader(e2),
		formBody(url.Values{"action": {"on"}}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-51")) {
		t.Fatalf("E-21 无凭据应 200 + T-51，得到 %d %q", w.Code, w.Body.String())
	}

	// 认证失败（BMC 侧）→ 200 + T-53 Toast（D-05 铁律）。
	e3 := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("authfail") })
	createAsset(t, e3, "AUTHF", "10.0.0.22", "pw")
	w = req(t, e3.router, http.MethodPost, "/assets/1/ipmi/power", testHost, csrfHeader(e3),
		formBody(url.Values{"action": {"on"}}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-53")) {
		t.Fatalf("E-21 认证失败应 200 + T-53，得到 %d %q", w.Code, w.Body.String())
	}

	// 电源状态查询（action=status）：低危、无确认弹窗，结果展示当前状态。
	w = req(t, e.router, http.MethodPost, "/assets/1/ipmi/power", testHost, csrfHeader(e),
		formBody(url.Values{"action": {"status"}}), "application/x-www-form-urlencoded")
	body = w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `id="ipmi-result"`) {
		t.Fatalf("E-21 status 应 200 + #ipmi-result，得到 %d", w.Code)
	}
	if !strings.Contains(body, "当前电源状态：开机") || strings.Contains(body, `name="confirm"`) {
		t.Fatalf("E-21 status 应展示「当前电源状态：开机」且不出二次确认表单，得到 %q", body)
	}
}

// TestIpmi_E22E27SensorsFru 覆盖 E-22（传感器表）与 E-27（FRU 表）。
func TestIpmi_E22E27SensorsFru(t *testing.T) {
	e := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("ok") })
	createAsset(t, e, "SF", "10.0.0.30", "pw")

	w := req(t, e.router, http.MethodPost, "/assets/1/ipmi/sensors", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="sensor-table"`) {
		t.Fatalf("E-22 应 200 + #sensor-table，得到 %d %q", w.Code, w.Body.String())
	}

	w = req(t, e.router, http.MethodPost, "/assets/1/ipmi/fru", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="fru-table"`) {
		t.Fatalf("E-27 应 200 + #fru-table，得到 %d %q", w.Code, w.Body.String())
	}
}

// TestIpmi_BootHdd 覆盖「下次硬盘启动」：成功渲染确认文案；BMC 拒绝走 200+Toast。
func TestIpmi_BootHdd(t *testing.T) {
	e := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("ok") })
	createAsset(t, e, "BOOTHDD", "10.0.0.50", "pw")

	w := req(t, e.router, http.MethodPost, "/assets/1/ipmi/boot/hdd", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `id="ipmi-result"`) {
		t.Fatalf("设定硬盘启动应 200 + #ipmi-result，得到 %d %q", w.Code, body)
	}
	if !strings.Contains(body, "已设为下次从硬盘启动") {
		t.Fatalf("成功态应展示读回确认文案，得到 %q", body)
	}

	e2 := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("bootfail") })
	createAsset(t, e2, "BOOTHDDFAIL", "10.0.0.51", "pw")
	w = req(t, e2.router, http.MethodPost, "/assets/1/ipmi/boot/hdd", testHost, csrfHeader(e2),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "BMC 返回非预期完成码") {
		t.Fatalf("BMC 拒绝应 200 + T-58 Toast 文案，得到 %d %q", w.Code, w.Body.String())
	}
}

// TestIpmi_E23E25E26SolLifecycle 覆盖 SOL 开启/输入/关闭 + 无会话 SSE 错误态。
func TestIpmi_E23E25E26SolLifecycle(t *testing.T) {
	e := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("sol") })
	createAsset(t, e, "SOL", "10.0.0.40", "pw")

	// E-23 开启 → 200 + #sol-terminal + StreamURL 指向 sol/stream。
	w := req(t, e.router, http.MethodPost, "/assets/1/ipmi/sol/start", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `id="sol-terminal"`) {
		t.Fatalf("E-23 应 200 + #sol-terminal，得到 %d %q", w.Code, body)
	}
	if !strings.Contains(body, "/assets/1/ipmi/sol/stream") {
		t.Fatal("E-23 终端必须携带 StreamURL 指向 sol/stream")
	}

	// E-25 输入（CR）→ 200 空响应 + HX-Reswap: none（回显经 SSE）。
	w = req(t, e.router, http.MethodPost, "/assets/1/ipmi/sol/input", testHost, csrfHeader(e),
		formBody(url.Values{"key": {"CR"}}), "application/x-www-form-urlencoded")
	if w.Code != 200 || w.Header().Get("HX-Reswap") != "none" {
		t.Fatalf("E-25 应 200 + HX-Reswap: none，得到 %d %q", w.Code, w.Header().Get("HX-Reswap"))
	}

	// E-26 关闭 → 200 + #sol-terminal 关闭态。
	w = req(t, e.router, http.MethodPost, "/assets/1/ipmi/sol/stop", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="sol-terminal"`) {
		t.Fatalf("E-26 应 200 + #sol-terminal，得到 %d", w.Code)
	}

	// E-24 无会话 → SSE event: error（T-56），仍 200（D-05）。
	eNo := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("ok") })
	createAsset(t, eNo, "NOSOL", "10.0.0.41", "pw")
	w = req(t, eNo.router, http.MethodGet, "/assets/1/ipmi/sol/stream", testHost, nil, nil, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "event: error") {
		t.Fatalf("E-24 无会话应 200 SSE event: error，得到 %d %q", w.Code, w.Body.String())
	}
}

// TestIpmi_E24SolStreamRoundtrip 覆盖 E-24 SSE 真实往返：开启后流推送 BMC 串口行。
func TestIpmi_E24SolStreamRoundtrip(t *testing.T) {
	e := envWithIPMI(t, func() ipmi.Client { return ipmi.NewFakeClient("sol") })
	createAsset(t, e, "STREAM", "10.0.0.50", "pw")

	// 先开启会话。
	w := req(t, e.router, http.MethodPost, "/assets/1/ipmi/sol/start", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != 200 {
		t.Fatalf("开启 SOL 失败: %d", w.Code)
	}

	// 在 goroutine 中消费 SSE 流；随后关闭会话使其自然结束。
	rec := httptest.NewRecorder()
	reqSSE := httptest.NewRequest(http.MethodGet, "/assets/1/ipmi/sol/stream", nil)
	reqSSE.Host = testHost
	done := make(chan struct{})
	go func() {
		e.router.ServeHTTP(rec, reqSSE)
		close(done)
	}()
	time.Sleep(20 * time.Millisecond)
	w = req(t, e.router, http.MethodPost, "/assets/1/ipmi/sol/stop", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != 200 {
		t.Fatalf("关闭 SOL 失败: %d", w.Code)
	}
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SSE 流未在会话关闭后及时结束")
	}
	if !strings.Contains(rec.Body.String(), "iDRAC6 Login") {
		t.Fatalf("E-24 SSE 应回显 SOL 数据，得到 %q", rec.Body.String())
	}
}
