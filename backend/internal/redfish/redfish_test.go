package redfish

// redfish_test.go —— M3 Redfish 离线单测（镜像 M2 internal/ipmi/ipmi_test.go）。
// 全部用例无真机：fakeClient 覆盖错误映射，httptest.Server 覆盖 realClient 的
// REST 往返 / 状态归一化 / 重试 / imageURI 白名单。

import (
	"database/sql"
	"encoding/base64"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/store"
)

// testCipher 构造与 M2 同口径的主密钥 + 密码机（环境注入 + 合法信封）。
func testCipher(t *testing.T) *cred.Cipher {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 7)
	}
	t.Setenv(config.EnvMasterKey, base64.StdEncoding.EncodeToString(raw))
	mk, err := cred.LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	return cred.NewCipher(mk)
}

func testDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/rf-test.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// insertAsset 插入资产；withCred 时写入合法 envelope 密文，否则密文为空。
// 注意：cred.Cipher.Encrypt 的参数是 string，不是 []byte。
func insertAsset(t *testing.T, db *sql.DB, tc *cred.Cipher, name, ip, proto string, withCred bool) int64 {
	t.Helper()
	var enc string
	if withCred {
		e, err := tc.Encrypt("test-pw")
		if err != nil {
			t.Fatal(err)
		}
		enc = e
	}
	id, err := store.Insert(db, store.AssetWrite{
		Name: name, BMCIp: ip, Protocol: proto, Username: "admin",
		PasswordEnc: enc, Group: "G",
	})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// ---- fakeClient 场景 ----

func TestFakeClient_PowerScenarios(t *testing.T) {
	cases := map[string]string{
		"ok":       "", // 成功用 err == nil 判定，不用 AsCode(nil)
		"authfail": CodeAuth,
		"timeout":  CodeTimeout,
		"connect":  CodeConnect,
	}
	for scen, want := range cases {
		c := NewFakeClient(scen)
		res, err := c.Power("on")
		if want == "" {
			if err != nil {
				t.Fatalf("scenario=%s 期望成功，得到 %v", scen, err)
			}
			if res.Status != "ok" {
				t.Fatalf("scenario=%s 期望 Status=ok，得到 %+v", scen, res)
			}
			continue
		}
		if got := AsCode(err); got != want {
			t.Fatalf("scenario=%s 期望错误码 %q，得到 %q", scen, want, got)
		}
	}
}

func TestFakeClient_ReadScenarios(t *testing.T) {
	ok := NewFakeClient("ok")
	if r, err := ok.Discover(); err != nil || len(r.Systems) == 0 {
		t.Fatalf("Discover(ok) 应返回服务根集合，err=%v res=%+v", err, r)
	}
	if r, err := ok.Thermal(); err != nil || len(r.Temperatures) == 0 {
		t.Fatalf("Thermal(ok) 应非空，err=%v res=%+v", err, r)
	}
	if r, err := ok.Logs(); err != nil || len(r.Entries) == 0 {
		t.Fatalf("Logs(ok) 应非空，err=%v res=%+v", err, r)
	}
	if r, err := ok.Inventory(); err != nil || len(r.Items) == 0 {
		t.Fatalf("Inventory(ok) 应非空，err=%v res=%+v", err, r)
	}
	if r, err := ok.VMediaList(); err != nil || len(r.Media) == 0 {
		t.Fatalf("VMediaList(ok) 应非空，err=%v res=%+v", err, r)
	}
	if r, err := ok.FirmwareInventory(); err != nil || len(r.Inventory) == 0 {
		t.Fatalf("FirmwareInventory(ok) 应非空，err=%v res=%+v", err, r)
	}

	pf := NewFakeClient("parsefail")
	parseChecks := map[string]func() error{
		"thermal":   func() error { _, e := pf.Thermal(); return e },
		"logs":      func() error { _, e := pf.Logs(); return e },
		"inventory": func() error { _, e := pf.Inventory(); return e },
	}
	for name, fn := range parseChecks {
		if got := AsCode(fn()); got != CodeParse {
			t.Fatalf("parsefail/%s 应 T-65，得到 %q", name, got)
		}
	}

	un := NewFakeClient("unsupported")
	unsupportedChecks := map[string]func() error{
		"thermal":           func() error { _, e := un.Thermal(); return e },
		"logs":              func() error { _, e := un.Logs(); return e },
		"inventory":         func() error { _, e := un.Inventory(); return e },
		"vmedialist":        func() error { _, e := un.VMediaList(); return e },
		"vmediainsert":      func() error { _, e := un.VMediaInsert("Cd", "https://x/y.iso"); return e },
		"vmediaeject":       func() error { _, e := un.VMediaEject("Cd"); return e },
		"firmwareinventory": func() error { _, e := un.FirmwareInventory(); return e },
		"firmwareupdate":    func() error { _, e := un.FirmwareUpdate("https://x/f.bin"); return e },
	}
	for name, fn := range unsupportedChecks {
		if got := AsCode(fn()); got != CodeUnsupported {
			t.Fatalf("unsupported/%s 应 T-66，得到 %q", name, got)
		}
	}

	vm := NewFakeClient("vmediafail")
	if _, err := vm.VMediaList(); AsCode(err) != CodeVMedia {
		t.Fatalf("vmediafail/VMediaList 应 T-67，得到 %v", err)
	}
	if _, err := vm.VMediaInsert("Cd", "https://x/y.iso"); AsCode(err) != CodeVMedia {
		t.Fatalf("vmediafail/VMediaInsert 应 T-67，得到 %v", err)
	}
	if _, err := vm.VMediaEject("Cd"); AsCode(err) != CodeVMedia {
		t.Fatalf("vmediafail/VMediaEject 应 T-67，得到 %v", err)
	}

	fw := NewFakeClient("firmwarefail")
	if _, err := fw.FirmwareUpdate("https://x/f.bin"); AsCode(err) != CodeFirmware {
		t.Fatalf("firmwarefail 应 T-68，得到 %v", err)
	}

	nr := NewFakeClient("noserviceroot")
	if _, err := nr.Discover(); AsCode(err) != CodeNoServiceRoot {
		t.Fatalf("noserviceroot 应 T-69，得到 %v", err)
	}
}

// ---- Service 业务错误映射（DEC-M3-03 凭据路径）----

func TestService_BusinessErrorMapping(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return NewFakeClient("ok") })

	// 非 Redfish 资产（有凭据也应先判协议）→ T-60
	idNotRF := insertAsset(t, db, tc, "IPMI-1", "10.0.0.1", "IPMI", true)
	if _, err := s.Discover(idNotRF); AsCode(err) != CodeNotRedfish {
		t.Fatalf("非 Redfish 资产应 T-60，得到 %v", err)
	}

	// 无凭据的 Redfish 资产（密文为空）→ T-61
	idNoCred := insertAsset(t, db, tc, "NoCred", "10.0.0.2", "Redfish", false)
	if _, err := s.Discover(idNoCred); AsCode(err) != CodeNoCred {
		t.Fatalf("无凭据应 T-61，得到 %v", err)
	}

	// 正常 Redfish 资产 + clientForTest(ok) → 成功
	idOK := insertAsset(t, db, tc, "RF-OK", "10.0.0.3", "Redfish", true)
	if r, err := s.Discover(idOK); err != nil || r.Status != "ok" || len(r.Systems) == 0 {
		t.Fatalf("正常 Redfish 资产应成功，err=%v res=%+v", err, r)
	}

	// 覆盖 11 个 Service 方法的编排骨架均返回 ok
	all := map[string]func() (string, error){
		"discover":          func() (string, error) { r, e := s.Discover(idOK); return r.Status, e },
		"power":             func() (string, error) { r, e := s.Power(idOK, "on"); return r.Status, e },
		"thermal":           func() (string, error) { r, e := s.Thermal(idOK); return r.Status, e },
		"logs":              func() (string, error) { r, e := s.Logs(idOK); return r.Status, e },
		"inventory":         func() (string, error) { r, e := s.Inventory(idOK); return r.Status, e },
		"vmedialist":        func() (string, error) { r, e := s.VMediaList(idOK); return r.Status, e },
		"vmediainsert":      func() (string, error) { r, e := s.VMediaInsert(idOK, "Cd", "https://x/y.iso"); return r.Status, e },
		"vmediaeject":       func() (string, error) { r, e := s.VMediaEject(idOK, "Cd"); return r.Status, e },
		"firmwareinventory": func() (string, error) { r, e := s.FirmwareInventory(idOK); return r.Status, e },
		"firmwareupdate":    func() (string, error) { r, e := s.FirmwareUpdate(idOK, "https://x/f.bin"); return r.Status, e },
	}
	for name, fn := range all {
		st, err := fn()
		if err != nil || st != "ok" {
			t.Fatalf("%s(ok) 应成功，st=%q err=%v", name, st, err)
		}
	}

	// authfail 场景（只影响 Power）→ T-63，且结果带 fail/Detail
	s.SetClientForTest(func() Client { return NewFakeClient("authfail") })
	r, err := s.Power(idOK, "on")
	if AsCode(err) != CodeAuth || r.Status != "fail" || r.Detail != CodeAuth {
		t.Fatalf("认证失败应 T-63 且结果带 fail，err=%v res=%+v", err, r)
	}
}

// ---- Profile 抽取容错 ----

func TestParse_ToleratesMissingFields(t *testing.T) {
	p := DefaultProfile()
	var nilMap map[string]any
	empty := map[string]any{}
	// 错类型字段：缺字段 / nil / 类型不符一律不 panic，返回空 / na。
	bad := map[string]any{
		"PowerState":        123,
		"Temperatures":      "not-an-array",
		"Members":           []any{1, "x", nil, true},
		"Entries":           map[string]any{"Id": 5},
		"Status":            []any{1, 2},
		"Name":              42,
		"Model":             []string{"a"},
		"SerialNumber":      true,
		"Id":                9,
		"Version":           map[string]any{"x": 1},
		"Inserted":          "maybe",
		"Image":             7,
		"MediaTypes":        5,
		"ConnectedVia":      []any{1},
		"FirmwareInventory": "oops",
	}
	for i, m := range []map[string]any{empty, nilMap, bad} {
		if got := p.ExtractPowerState(m); got != "" {
			t.Fatalf("case#%d ExtractPowerState 应为空串，得到 %q", i, got)
		}
		if got := p.ExtractTemperatures(m); len(got) != 0 {
			t.Fatalf("case#%d ExtractTemperatures 应为空，得到 %+v", i, got)
		}
		if got := p.ExtractLogs(m); len(got) != 0 {
			t.Fatalf("case#%d ExtractLogs 应为空，得到 %+v", i, got)
		}
		if got := p.ExtractInventory(m); len(got) != 0 {
			t.Fatalf("case#%d ExtractInventory 应为空，得到 %+v", i, got)
		}
		if got := p.ExtractVMedia(m); len(got) != 0 {
			t.Fatalf("case#%d ExtractVMedia 应为空，得到 %+v", i, got)
		}
		if got := p.ExtractFirmware(m); len(got) != 0 {
			t.Fatalf("case#%d ExtractFirmware 应为空，得到 %+v", i, got)
		}
	}

	// 半合法数据：错类型字段 → "" / "na"，合法字段正常抽取。
	partial := map[string]any{
		"Temperatures": []any{
			map[string]any{"Name": "CPU1", "ReadingCelsius": true, "Status": map[string]any{"Health": "Bogus"}},
			map[string]any{"Name": "CPU2", "ReadingCelsius": 41.5, "Status": map[string]any{"Health": "Warning"}},
		},
		"Members": []any{
			map[string]any{"Id": "1", "Severity": "Critical", "Created": "2026-01-01T00:00:00Z", "Message": "fan"},
		},
	}
	temps := p.ExtractTemperatures(partial)
	if len(temps) != 2 {
		t.Fatalf("应抽取 2 条温度，得到 %d", len(temps))
	}
	if temps[0].Status != "na" || temps[0].ReadingCelsius != "" {
		t.Fatalf("错类型字段应 → \"\"/na，得到 %+v", temps[0])
	}
	if temps[1].Status != "warn" || temps[1].ReadingCelsius != "41.5" {
		t.Fatalf("Warning/41.5 应归一化，得到 %+v", temps[1])
	}
	logs := p.ExtractLogs(partial)
	if len(logs) != 1 || logs[0].Severity != "Critical" {
		t.Fatalf("日志抽取不符，得到 %+v", logs)
	}

	// ParseJSONMap：真实 JSON 走一遍抽取；非对象 / 非法 JSON 返回 error。
	m, err := ParseJSONMap([]byte(`{"RedfishVersion":"1.9.0","PowerState":"On",` +
		`"Temperatures":[{"Name":"Inlet","ReadingCelsius":22,"Status":{"Health":"OK"}}],` +
		`"Members":[{"Id":"1","Severity":"OK","Created":"t","Message":"m"}]}`))
	if err != nil {
		t.Fatalf("ParseJSONMap 合法对象失败: %v", err)
	}
	if p.ExtractPowerState(m) != "On" {
		t.Fatal("PowerState 应为 On")
	}
	if tr := p.ExtractTemperatures(m); len(tr) != 1 || tr[0].Status != "ok" || tr[0].ReadingCelsius != "22" {
		t.Fatalf("温度抽取不符，得到 %+v", tr)
	}
	if le := p.ExtractLogs(m); len(le) != 1 || le[0].Severity != "OK" {
		t.Fatalf("日志抽取不符，得到 %+v", le)
	}
	for _, raw := range []string{`not json`, `null`, `[1,2]`} {
		if _, err := ParseJSONMap([]byte(raw)); err == nil {
			t.Fatalf("ParseJSONMap(%q) 应返回 error", raw)
		}
	}

	// 路径构造（DMTF 标准）。
	if p.ServiceRoot() != "/redfish/v1" ||
		p.System("System.Embedded.1") != "/redfish/v1/Systems/System.Embedded.1" ||
		p.Chassis("1") != "/redfish/v1/Chassis/1" ||
		p.Thermal("1") != "/redfish/v1/Chassis/1/Thermal" ||
		p.LogService("System.Embedded.1") != "/redfish/v1/Systems/System.Embedded.1/LogServices/Log1/Entries" ||
		p.VirtualMedia("System.Embedded.1") != "/redfish/v1/Systems/System.Embedded.1/VirtualMedia" ||
		p.UpdateService() != "/redfish/v1/UpdateService" {
		t.Fatal("defaultProfile 路径构造不符合 DMTF 标准")
	}
}

// ---- realClient REST 往返 / 状态归一化 ----

type recordedReq struct {
	path        string
	method      string
	auth        string
	accept      string
	contentType string
	body        string
}

func TestRealClient_HTTPStatusNormalization(t *testing.T) {
	var mu sync.Mutex
	var recs []recordedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		recs = append(recs, recordedReq{
			path: r.URL.Path, method: r.Method,
			auth: r.Header.Get("Authorization"), accept: r.Header.Get("Accept"),
			contentType: r.Header.Get("Content-Type"), body: string(b),
		})
		mu.Unlock()
		switch r.URL.Path {
		case "/auth":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{}`))
		case "/missing":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{}`))
		case "/badjson":
			_, _ = w.Write([]byte(`{not-json`))
		case "/empty":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"RedfishVersion":"1.9.0","PowerState":"On"}`))
		}
	}))
	defer srv.Close()

	c := newRealClient(srv.URL, "Basic dGVzdDp0ZXN0", 2*time.Second, 0, DefaultProfile())
	c.httpClient.Transport = srv.Client().Transport // 离线单测：可替换 Transport

	if _, err := c.do(http.MethodGet, "/auth", nil); AsCode(err) != CodeAuth {
		t.Fatalf("401 应归一化为 T-63，得到 %v", err)
	}
	if _, err := c.do(http.MethodGet, "/missing", nil); AsCode(err) != CodeUnsupported {
		t.Fatalf("404 应归一化为 T-66，得到 %v", err)
	}
	if _, err := c.do(http.MethodGet, "/badjson", nil); AsCode(err) != CodeParse {
		t.Fatalf("JSON 解码失败应归一化为 T-65，得到 %v", err)
	}
	m, err := c.do(http.MethodGet, "/redfish/v1", nil)
	if err != nil {
		t.Fatalf("200 正常解析失败: %v", err)
	}
	if m["RedfishVersion"] != "1.9.0" || c.profile.ExtractPowerState(m) != "On" {
		t.Fatalf("200 解析结果不符: %+v", m)
	}
	// 204 No Content（POST Action 常见）+ 请求体 {}
	if m2, err := c.do(http.MethodPost, "/empty", map[string]any{}); err != nil || len(m2) != 0 {
		t.Fatalf("204 空体应视为成功空对象，err=%v m=%+v", err, m2)
	}

	mu.Lock()
	snapshot := append([]recordedReq(nil), recs...)
	mu.Unlock()
	if len(snapshot) != 5 {
		t.Fatalf("应记录 5 次请求，实际 %d", len(snapshot))
	}
	first := snapshot[0]
	if first.auth != "Basic dGVzdDp0ZXN0" || first.accept != "application/json" || first.contentType != "" {
		t.Fatalf("GET 请求头不符（Authorization/Accept/无请求体）: %+v", first)
	}
	last := snapshot[len(snapshot)-1]
	if last.method != http.MethodPost || last.contentType != "application/json" || last.body != "{}" {
		t.Fatalf("POST 应带 Content-Type 与 {} 请求体: %+v", last)
	}
}

func TestRealClient_ImageURIValidationNoFetch(t *testing.T) {
	var mu sync.Mutex
	var recs []recordedReq
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		recs = append(recs, recordedReq{path: r.URL.Path, body: string(b)})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1"}`))
	}))
	defer srv.Close()

	c := newRealClient(srv.URL, "", time.Second, 0, DefaultProfile())
	c.httpClient.Transport = srv.Client().Transport

	bad := []string{
		"", "ftp://files.example/x.iso", "file:///etc/passwd", "javascript:alert(1)",
		"//files.example/x.iso", "http://", "not-a-uri", `\\server\share\x.iso`,
	}
	for _, u := range bad {
		if _, err := c.VMediaInsert("Cd", u); AsCode(err) != CodeParse {
			t.Fatalf("VMediaInsert(%q) 应 T-65，得到 %v", u, err)
		}
		if _, err := c.FirmwareUpdate(u); AsCode(err) != CodeParse {
			t.Fatalf("FirmwareUpdate(%q) 应 T-65，得到 %v", u, err)
		}
	}
	mu.Lock()
	n := len(recs)
	mu.Unlock()
	if n != 0 {
		t.Fatalf("非法 imageURI 不应发出任何请求，实际 %d 次", n)
	}

	// 合法 URI：只作为 JSON 字段交给 BMC，本工具绝不代 BMC 取回该 URI。
	vr, err := c.VMediaInsert("Cd", "https://files.example/x.iso")
	if err != nil || vr.Status != "ok" {
		t.Fatalf("VMediaInsert 合法 URI 应成功，err=%v res=%+v", err, vr)
	}
	fr, err := c.FirmwareUpdate("http://files.example/fw.bin")
	if err != nil || fr.UpdateStatus != "Accepted" {
		t.Fatalf("FirmwareUpdate 合法 URI 应 Accepted，err=%v res=%+v", err, fr)
	}
	if _, err := c.VMediaEject("Cd"); err != nil {
		t.Fatalf("VMediaEject 应成功，得到 %v", err)
	}

	mu.Lock()
	snapshot := append([]recordedReq(nil), recs...)
	mu.Unlock()
	if len(snapshot) != 3 {
		t.Fatalf("合法调用应共 3 次请求，实际 %d", len(snapshot))
	}
	if !strings.Contains(snapshot[0].path, "/Actions/VirtualMedia.InsertMedia") ||
		!strings.Contains(snapshot[0].body, `"Image":"https://files.example/x.iso"`) {
		t.Fatalf("InsertMedia 请求不符: %+v", snapshot[0])
	}
	if !strings.Contains(snapshot[1].path, "/Actions/UpdateService.SimpleUpdate") ||
		!strings.Contains(snapshot[1].body, `"ImageURI":"http://files.example/fw.bin"`) {
		t.Fatalf("SimpleUpdate 请求不符: %+v", snapshot[1])
	}
	if snapshot[2].body != "{}" {
		t.Fatalf("EjectMedia 应发送 {} 请求体，得到 %q", snapshot[2].body)
	}
	for _, r := range snapshot {
		if !strings.HasPrefix(r.path, "/redfish/v1/") {
			t.Fatalf("请求不应打向镜像主机 / 非 Redfish 路径: %q", r.path)
		}
	}
}

func TestRealClient_RetryAndTransportErrors(t *testing.T) {
	var mu sync.Mutex
	var n503 int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n503++
		k := n503
		mu.Unlock()
		if k < 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()
	c := newRealClient(srv.URL, "", 2*time.Second, 2, DefaultProfile())
	c.httpClient.Transport = srv.Client().Transport
	if _, err := c.do(http.MethodGet, "/redfish/v1", nil); err != nil {
		t.Fatalf("503 重试后应成功，得到 %v", err)
	}
	mu.Lock()
	k := n503
	mu.Unlock()
	if k != 3 {
		t.Fatalf("retry=2 应共 3 次请求，实际 %d", k)
	}

	// 501 不重试，且归一化为 T-66。
	var n501 int
	srv501 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		n501++
		mu.Unlock()
		w.WriteHeader(http.StatusNotImplemented)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv501.Close()
	c501 := newRealClient(srv501.URL, "", time.Second, 2, DefaultProfile())
	c501.httpClient.Transport = srv501.Client().Transport
	if _, err := c501.do(http.MethodGet, "/redfish/v1", nil); AsCode(err) != CodeUnsupported {
		t.Fatalf("501 应 T-66，得到 %v", err)
	}
	mu.Lock()
	k501 := n501
	mu.Unlock()
	if k501 != 1 {
		t.Fatalf("501 不应重试，实际请求 %d 次", k501)
	}

	// 超时 → T-64。
	slow := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		time.Sleep(120 * time.Millisecond)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer slow.Close()
	ct := newRealClient(slow.URL, "", 20*time.Millisecond, 0, DefaultProfile())
	ct.httpClient.Transport = slow.Client().Transport
	if _, err := ct.do(http.MethodGet, "/redfish/v1", nil); AsCode(err) != CodeTimeout {
		t.Fatalf("超时应归一化为 T-64，得到 %v", err)
	}

	// 连接失败 → T-62（用一个确定已关闭的回环端口）。
	// 注：Windows 上向已关闭的 127.0.0.1 端口发起连接不会立即返回 RST（ECONNREFUSED），
	// 而是等到客户端超时后归一化为 T-64；Linux/macOS 则立即归一化为 T-62。
	// 二者都属于「不可达 / 传输层失败」这一类归一化结果，故此处同时接受 T-62 与 T-64。
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()
	cc := newRealClient("http://"+closedAddr, "", 300*time.Millisecond, 0, DefaultProfile())
	_, derr := cc.do(http.MethodGet, "/redfish/v1", nil)
	if code := AsCode(derr); code != CodeConnect && code != CodeTimeout {
		t.Fatalf("连接失败应归一化为 T-62 或 T-64（Windows 回环关闭端口表现为超时），得到 %v", code)
	}
}
