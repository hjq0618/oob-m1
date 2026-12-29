package web

import (
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"oob-m1/internal/asset"
	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/probe"
	"oob-m1/internal/redfish"
	"oob-m1/internal/store"
)

// envWithRedfish 注入真实 *redfish.Service 并通过 SetClientForTest 把 transport
// 换成可控 fakeClient，从而端到端覆盖 web 层 E-30~E-40（真实 handler + 真实编排 +
// 假 BMC），无需真机。ipmi 侧用 stub 占位（M3 用例不触碰）。
func envWithRedfish(t *testing.T, scenario string) *testEnv {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 5)
	}
	t.Setenv(config.EnvMasterKey, base64.StdEncoding.EncodeToString(raw))
	mk, err := cred.LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	dbPath := t.TempDir() + "/web-redfish.db"
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ciph := cred.NewCipher(mk)
	svc := asset.NewService(db, ciph)
	rfSvc := redfish.NewService(db, ciph)
	rfSvc.SetClientForTest(func() redfish.Client { return redfish.NewFakeClient(scenario) })
	app, err := New(svc, probe.NewRunner(db), stubIPMI{}, rfSvc, "v1.0.0-test")
	if err != nil {
		t.Fatalf("web.New 失败（embed/ParseFS 自检）: %v", err)
	}
	return &testEnv{app: app, router: app.Router(), dbPath: dbPath}
}

// createRedfishAsset 直接经 store 插入 Redfish 资产并返回真实 id；pw 为空表示无凭据。
func createRedfishAsset(t *testing.T, e *testEnv, name, ip, pw string) int64 {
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
		Name: name, BMCIp: ip, Protocol: "Redfish", Username: "admin",
		PasswordEnc: enc, Group: "G",
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func rfPath(id int64, suffix string) string {
	return "/assets/" + strconv.FormatInt(id, 10) + "/redfish" + suffix
}

// rfPostW 保留 httptest 原始响应（code/header/body），便于断言 HX-* 头。
func rfPostW(t *testing.T, e *testEnv, path string, v url.Values, headers map[string]string) *testResp {
	t.Helper()
	h := csrfHeader(e)
	for k, val := range headers {
		h[k] = val
	}
	w := req(t, e.router, http.MethodPost, path, testHost, h,
		formBody(v), "application/x-www-form-urlencoded")
	return &testResp{code: w.Code, header: w.Header(), body: w.Body.String()}
}

type testResp struct {
	code   int
	header http.Header
	body   string
}

// TestRedfish_E30ConsolePrecheck 覆盖 E-30：不存在→T-12；非 Redfish→T-60；
// Redfish→控制台（有/无凭据提示）；且绝不渲染凭据。
func TestRedfish_E30ConsolePrecheck(t *testing.T) {
	e := envWithRedfish(t, "ok")
	hx := map[string]string{"HX-Request": "true"}

	// 不存在资产 → 200 + T-12 Toast（D-05）。
	w := req(t, e.router, http.MethodGet, "/assets/999/redfish", testHost, hx, nil, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-12")) {
		t.Fatalf("E-30 缺失资产应 200 + T-12，得到 %d %q", w.Code, w.Body.String())
	}

	// 非 Redfish 资产 → 200 + T-60 Toast。
	idIPMI := insertProto(t, e, "IPMI-1", "10.0.0.10", "IPMI")
	w = req(t, e.router, http.MethodGet, rfPath(idIPMI, ""), testHost, hx, nil, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-60")) {
		t.Fatalf("E-30 非 Redfish 应 200 + T-60，得到 %d %q", w.Code, w.Body.String())
	}

	// Redfish 有凭据 → 200 + #redfish-console。
	idOK := createRedfishAsset(t, e, "RF-1", "10.0.0.11", "pw")
	w = req(t, e.router, http.MethodGet, rfPath(idOK, ""), testHost, hx, nil, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="redfish-console"`) {
		t.Fatalf("E-30 Redfish 资产应 200 + #redfish-console，得到 %d", w.Code)
	}

	// Redfish 无凭据 → 仍渲染控制台并提示未配置凭据。
	idNo := createRedfishAsset(t, e, "RF-2", "10.0.0.12", "")
	w = req(t, e.router, http.MethodGet, rfPath(idNo, ""), testHost, hx, nil, "")
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `id="redfish-console"`) || !strings.Contains(body, "未配置凭据") {
		t.Fatalf("E-30 无凭据 Redfish 应 200 + 控制台 + 未配置凭据提示，得到 %d", w.Code)
	}
	// 脱敏：控制台片段不得出现口令/密文/账号值。
	for _, leak := range []string{"pw", "password_enc", "OOBAGE", "admin"} {
		if strings.Contains(body, leak) {
			t.Fatalf("E-30 控制台泄漏敏感字段 %q", leak)
		}
	}
}

// TestRedfish_E31Discover 覆盖发现成功、认证失败、无服务根、无凭据、非 Redfish。
func TestRedfish_E31Discover(t *testing.T) {
	// 成功 → #redfish-tree
	e := envWithRedfish(t, "ok")
	id := createRedfishAsset(t, e, "RF", "10.0.0.20", "pw")
	r := rfPostW(t, e, rfPath(id, "/discover"), url.Values{}, nil)
	if r.code != 200 || !strings.Contains(r.body, `id="redfish-tree"`) {
		t.Fatalf("E-31 应 200 + #redfish-tree，得到 %d %q", r.code, r.body)
	}
	if !strings.Contains(r.body, "1.0.0") {
		t.Fatal("E-31 发现树应展示 RedfishVersion")
	}
	if r.header.Get("HX-Reswap") != "outerHTML" {
		t.Fatal("E-31 片段必须以 outerHTML 替换，防重复 id（BUG-02）")
	}

	// 认证失败 → 200 + T-63
	e2 := envWithRedfish(t, "authfail")
	id2 := createRedfishAsset(t, e2, "RF", "10.0.0.21", "pw")
	r = rfPostW(t, e2, rfPath(id2, "/discover"), url.Values{}, nil)
	if r.code != 200 || !strings.Contains(r.body, Text("T-63")) {
		t.Fatalf("E-31 认证失败应 200 + T-63，得到 %d %q", r.code, r.body)
	}

	// 未发现服务根 → 200 + T-69
	e3 := envWithRedfish(t, "noserviceroot")
	id3 := createRedfishAsset(t, e3, "RF", "10.0.0.22", "pw")
	r = rfPostW(t, e3, rfPath(id3, "/discover"), url.Values{}, nil)
	if r.code != 200 || !strings.Contains(r.body, Text("T-69")) {
		t.Fatalf("E-31 无服务根应 200 + T-69，得到 %d %q", r.code, r.body)
	}

	// 无凭据 → 200 + T-61（且不发起 BMC 出向）
	idNo := createRedfishAsset(t, e, "RF-NOCRED", "10.0.0.23", "")
	r = rfPostW(t, e, rfPath(idNo, "/discover"), url.Values{}, nil)
	if r.code != 200 || !strings.Contains(r.body, Text("T-61")) {
		t.Fatalf("E-31 无凭据应 200 + T-61，得到 %d %q", r.code, r.body)
	}

	// 非 Redfish → 200 + T-60
	idIPMI := insertProto(t, e, "IPMI-2", "10.0.0.24", "IPMI")
	r = rfPostW(t, e, rfPath(idIPMI, "/discover"), url.Values{}, nil)
	if r.code != 200 || !strings.Contains(r.body, Text("T-60")) {
		t.Fatalf("E-31 非 Redfish 应 200 + T-60，得到 %d %q", r.code, r.body)
	}
}

// TestRedfish_E32PowerConfirm 覆盖高危二次确认 + 低危直执行 + 业务失败 Toast。
func TestRedfish_E32PowerConfirm(t *testing.T) {
	e := envWithRedfish(t, "ok")
	id := createRedfishAsset(t, e, "PWR", "10.0.0.30", "pw")

	// 高危动作（off）首次 POST → 200 + #dialog-slot 确认片段，未执行。
	r := rfPostW(t, e, rfPath(id, "/power"), url.Values{"action": {"off"}}, nil)
	if r.code != 200 || !strings.Contains(r.body, `id="dialog-slot"`) {
		t.Fatalf("E-32 高危首次应 200 + #dialog-slot，得到 %d %q", r.code, r.body)
	}
	if !strings.Contains(r.body, `name="confirm" value="1"`) {
		t.Fatal("确认片段必须携带 confirm=1 隐藏字段")
	}
	if !strings.Contains(r.body, `name="action" value="off"`) {
		t.Fatal("确认片段必须透传原始 action 隐藏字段")
	}
	if !strings.Contains(r.body, rfPath(id, "/power")) {
		t.Fatal("确认表单必须回 post 到原动作路径")
	}

	// 确认 POST（confirm=1）→ 200 + #redfish-power 结果 + OOB 清空对话框 + 成功 Toast。
	r = rfPostW(t, e, rfPath(id, "/power"), url.Values{"action": {"off"}, "confirm": {"1"}}, nil)
	if r.code != 200 || !strings.Contains(r.body, `id="redfish-power"`) {
		t.Fatalf("E-32 确认应 200 + #redfish-power，得到 %d %q", r.code, r.body)
	}
	if !strings.Contains(r.body, `hx-swap-oob="true"`) || !strings.Contains(r.header.Get("HX-Trigger"), "success") {
		t.Fatal("E-32 成功后应 OOB 清空对话框并下发成功 Toast")
	}

	// 低危动作（on）直接执行，不返回确认表单（可含成功后 OOB 清空对话框片段）。
	r = rfPostW(t, e, rfPath(id, "/power"), url.Values{"action": {"on"}}, nil)
	if r.code != 200 || !strings.Contains(r.body, `id="redfish-power"`) ||
		strings.Contains(r.body, `name="confirm" value="1"`) ||
		strings.Contains(r.body, "确认执行高危电源操作") {
		t.Fatalf("E-32 低危应直接 200 + #redfish-power 且不弹确认，得到 %d %q", r.code, r.body)
	}

	// 认证失败 → 200 + T-63（D-05）。
	e2 := envWithRedfish(t, "authfail")
	id2 := createRedfishAsset(t, e2, "PWR2", "10.0.0.31", "pw")
	r = rfPostW(t, e2, rfPath(id2, "/power"), url.Values{"action": {"on"}}, nil)
	if r.code != 200 || !strings.Contains(r.body, Text("T-63")) {
		t.Fatalf("E-32 认证失败应 200 + T-63，得到 %d %q", r.code, r.body)
	}
}

// TestRedfish_E33ToE39Reads 覆盖温度/日志/库存/介质状态/固件清单成功与错误归一化。
func TestRedfish_E33ToE39Reads(t *testing.T) {
	e := envWithRedfish(t, "ok")
	id := createRedfishAsset(t, e, "READ", "10.0.0.40", "pw")
	cases := []struct {
		suffix string
		root   string
	}{
		{"/thermal", "redfish-thermal"},
		{"/logs", "redfish-logs"},
		{"/inventory", "redfish-inventory"},
		{"/vmedia/status", "redfish-vmedia"},
		{"/firmware", "redfish-firmware"},
	}
	for _, tc := range cases {
		r := rfPostW(t, e, rfPath(id, tc.suffix), url.Values{}, nil)
		if r.code != 200 || !strings.Contains(r.body, `id="`+tc.root+`"`) {
			t.Fatalf("%s 应 200 + #%s，得到 %d %q", tc.suffix, tc.root, r.code, r.body)
		}
	}

	// 虚拟介质片段必须自带 htmx 原生轮询（非自有 setInterval）。
	r := rfPostW(t, e, rfPath(id, "/vmedia/status"), url.Values{}, nil)
	if !strings.Contains(r.body, `hx-trigger="every 5s"`) || !strings.Contains(r.body, rfPath(id, "/vmedia/status")) {
		t.Fatal("E-38 片段应带 hx-trigger=\"every 5s\" 轮询且指向 status 路径")
	}
	if strings.Contains(r.body, "setInterval") {
		t.Fatal("禁止自有 setInterval 字面量")
	}

	// 解析失败 → 200 + T-65；不支持 → 200 + T-66。
	eParse := envWithRedfish(t, "parsefail")
	idParse := createRedfishAsset(t, eParse, "PF", "10.0.0.41", "pw")
	r2 := rfPostW(t, eParse, rfPath(idParse, "/thermal"), url.Values{}, nil)
	if r2.code != 200 || !strings.Contains(r2.body, Text("T-65")) {
		t.Fatalf("解析失败应 200 + T-65，得到 %d %q", r2.code, r2.body)
	}
	eUnsup := envWithRedfish(t, "unsupported")
	idUnsup := createRedfishAsset(t, eUnsup, "UN", "10.0.0.42", "pw")
	r3 := rfPostW(t, eUnsup, rfPath(idUnsup, "/logs"), url.Values{}, nil)
	if r3.code != 200 || !strings.Contains(r3.body, Text("T-66")) {
		t.Fatalf("不支持应 200 + T-66，得到 %d %q", r3.code, r3.body)
	}
}

// TestRedfish_E36E37E40HighRiskWrites 覆盖挂载/卸载/固件升级二次确认与专用错误码。
func TestRedfish_E36E37E40HighRiskWrites(t *testing.T) {
	e := envWithRedfish(t, "ok")
	id := createRedfishAsset(t, e, "WRITE", "10.0.0.50", "pw")
	cases := []struct {
		suffix string
		action string
		root   string
		vals   url.Values
	}{
		{"/vmedia/mount", "vmedia/mount", "redfish-vmedia",
			url.Values{"vm_id": {"Cd"}, "image_uri": {"https://mirror.example.com/image.iso"}}},
		{"/vmedia/unmount", "vmedia/unmount", "redfish-vmedia",
			url.Values{"vm_id": {"Cd"}}},
		{"/firmware/update", "firmware/update", "redfish-firmware",
			url.Values{"image_uri": {"https://mirror.example.com/fw.bin"}}},
	}
	for _, tc := range cases {
		// 首次 POST → #dialog-slot 确认片段，且表单回 post 到原动作路径。
		r := rfPostW(t, e, rfPath(id, tc.suffix), tc.vals, nil)
		if r.code != 200 || !strings.Contains(r.body, `id="dialog-slot"`) {
			t.Fatalf("%s 首次应 200 + #dialog-slot，得到 %d %q", tc.suffix, r.code, r.body)
		}
		if !strings.Contains(r.body, rfPath(id, tc.suffix)) {
			t.Fatalf("%s 确认表单路径应为 %s", tc.suffix, rfPath(id, tc.suffix))
		}
		// 确认 POST → 对应结果片段 + 成功 Toast。
		confirm := url.Values{"confirm": {"1"}}
		for k, vals := range tc.vals {
			confirm[k] = vals
		}
		r = rfPostW(t, e, rfPath(id, tc.suffix), confirm, nil)
		if r.code != 200 || !strings.Contains(r.body, `id="`+tc.root+`"`) {
			t.Fatalf("%s 确认应 200 + #%s，得到 %d %q", tc.suffix, tc.root, r.code, r.body)
		}
		if !strings.Contains(r.header.Get("HX-Trigger"), "success") {
			t.Fatalf("%s 成功应下发 HX-Trigger Toast", tc.suffix)
		}
	}

	// 虚拟介质失败 → T-67；固件升级失败 → T-68。
	eVM := envWithRedfish(t, "vmediafail")
	idVM := createRedfishAsset(t, eVM, "VMF", "10.0.0.51", "pw")
	confirmVM := url.Values{"vm_id": {"Cd"}, "image_uri": {"https://x/y.iso"}, "confirm": {"1"}}
	r := rfPostW(t, eVM, rfPath(idVM, "/vmedia/mount"), confirmVM, nil)
	if r.code != 200 || !strings.Contains(r.body, Text("T-67")) {
		t.Fatalf("虚拟介质失败应 200 + T-67，得到 %d %q", r.code, r.body)
	}
	eFW := envWithRedfish(t, "firmwarefail")
	idFW := createRedfishAsset(t, eFW, "FWF", "10.0.0.52", "pw")
	confirmFW := url.Values{"image_uri": {"https://x/fw.bin"}, "confirm": {"1"}}
	r = rfPostW(t, eFW, rfPath(idFW, "/firmware/update"), confirmFW, nil)
	if r.code != 200 || !strings.Contains(r.body, Text("T-68")) {
		t.Fatalf("固件升级失败应 200 + T-68，得到 %d %q", r.code, r.body)
	}
}

// TestRedfish_Guards 覆盖 CSRF 双通道、方法守卫、Host 白名单、非 Redfish 前置。
func TestRedfish_Guards(t *testing.T) {
	e := envWithRedfish(t, "ok")
	id := createRedfishAsset(t, e, "GUARD", "10.0.0.60", "pw")
	path := rfPath(id, "/power")

	// 无 CSRF → 403（安全边界失败，零 BMC 出向）。
	w := req(t, e.router, http.MethodPost, path, testHost, nil,
		formBody(url.Values{"action": {"on"}}), "application/x-www-form-urlencoded")
	if w.Code != http.StatusForbidden {
		t.Fatalf("无 CSRF 应 403，得到 %d", w.Code)
	}
	// 表单 csrf_token 兜底通道 → 200。
	form := url.Values{"action": {"on"}, "csrf_token": {e.app.csrf.Token()}}
	w = req(t, e.router, http.MethodPost, path, testHost, nil,
		formBody(form), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="redfish-power"`) {
		t.Fatalf("csrf_token 表单兜底应 200，得到 %d", w.Code)
	}
	// GET 写端点 → 405。
	w = req(t, e.router, http.MethodGet, path, testHost, nil, nil, "")
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET 写端点应 405，得到 %d", w.Code)
	}
	// E-30 控制台 GET 必须放行（不被写路径守卫误杀）。
	w = req(t, e.router, http.MethodGet, rfPath(id, ""), testHost, nil, nil, "")
	if w.Code != 200 {
		t.Fatalf("E-30 GET 控制台应 200，得到 %d", w.Code)
	}
	// 非法 Host → 400（含 E-30 GET）。
	w = req(t, e.router, http.MethodGet, rfPath(id, ""), "evil.com", nil, nil, "")
	if w.Code != http.StatusBadRequest {
		t.Fatalf("非法 Host 应 400，得到 %d", w.Code)
	}
}
