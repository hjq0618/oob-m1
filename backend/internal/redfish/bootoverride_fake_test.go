package redfish

// bootoverride_fake_test.go —— 同包不同文件为 fakeClient 追加方法（原 client.go 零改动）。
// 覆盖：能力就绪成功 / BMC 失败 / 能力未就绪 / 非 Redfish / 无凭据 /
// realClient PATCH 请求体与路径（httptest 离线往返）。

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

var _ BootOverrideSetter = (*fakeClient)(nil)

// scenario:
//
//	"bootfail" —— 模拟 BMC 拒绝一次性启动覆盖（T-66 不支持）
//	其它       —— 成功
func (f *fakeClient) SetBootPxeOnce(systemPath string) error {
	if f.scenario == "bootfail" {
		return NewErr(CodeUnsupported)
	}
	return nil
}

var _ BootTargetSetter = (*fakeClient)(nil)

// SetBootTargetOnce 与 Pxe 同口径：scenario=bootfail 或空路径即 T-66。
func (f *fakeClient) SetBootTargetOnce(target, systemPath string) error {
	_ = target
	if f.scenario == "bootfail" || systemPath == "" {
		return NewErr(CodeUnsupported)
	}
	return nil
}

// legacyRFClient 刻意不实现 BootOverrideSetter：只嵌入 Client 接口。
type legacyRFClient struct{ Client }

// legacyTargetClient 刻意不实现 BootTargetSetter（老 Client 只有 Pxe 能力）：
// 用于断言 Hdd 覆盖在能力未就绪时必须 T-66 而不是 panic 或静默成功。
type legacyTargetClient struct{ Client }

var _ BootOverrideSetter = (*legacyTargetClient)(nil)

func (legacyTargetClient) SetBootPxeOnce(string) error { return nil }

func TestSetBootHddOnce_Success(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return NewFakeClient("ok") })
	id := insertAsset(t, db, tc, "RF-HDD", "10.8.1.1", "Redfish", true)
	r, err := s.SetBootHddOnce(id)
	if err != nil || r.Status != "ok" || r.Detail != "ok" {
		t.Fatalf("SetBootHddOnce(ok) 应成功，err=%v res=%+v", err, r)
	}
}

func TestSetBootHddOnce_CapabilityNotReady(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client {
		return legacyTargetClient{Client: NewFakeClient("ok")}
	})
	id := insertAsset(t, db, tc, "RF-HDD-LEGACY", "10.8.1.2", "Redfish", true)
	r, err := s.SetBootHddOnce(id)
	if err == nil || r.Status != "fail" || AsCode(err) != CodeUnsupported {
		t.Fatalf("能力未就绪应 T-66，err=%v res=%+v", err, r)
	}
}

func TestSetBootHddOnce_ProtocolAndCredentialGuards(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return NewFakeClient("ok") })
	notRF := insertAsset(t, db, tc, "IPMI-HDD", "10.8.1.3", "IPMI", true)
	if _, err := s.SetBootHddOnce(notRF); AsCode(err) != CodeNotRedfish {
		t.Fatalf("非 Redfish 应 T-60，得到 %v", err)
	}
	noCred := insertAsset(t, db, tc, "NoCred-HDD", "10.8.1.4", "Redfish", false)
	if _, err := s.SetBootHddOnce(noCred); AsCode(err) != CodeNoCred {
		t.Fatalf("无凭据应 T-61，得到 %v", err)
	}
}

func TestRealClient_SetBootHddOncePATCHBody(t *testing.T) {
	var mu sync.Mutex
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		body = string(b)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := newRealClient(srv.URL, "Basic dGVzdDp0ZXN0", 2*time.Second, 0, DefaultProfile())
	c.httpClient.Transport = srv.Client().Transport
	if err := c.SetBootTargetOnce("Hdd", DefaultProfile().System(defaultSystemID)); err != nil {
		t.Fatalf("SetBootTargetOnce(Hdd) 应成功，得到 %v", err)
	}
	mu.Lock()
	raw := body
	mu.Unlock()
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		t.Fatalf("请求体应为 JSON 对象: %v", err)
	}
	boot, ok := m["Boot"].(map[string]any)
	if !ok || boot["BootSourceOverrideEnabled"] != "Once" || boot["BootSourceOverrideTarget"] != "Hdd" {
		t.Fatalf("一次性 Hdd 覆盖请求体不符: %+v", m)
	}
	// 非白名单 target / 空路径：一律拒绝，且不发出请求。
	if err := c.SetBootTargetOnce("Hdd;rm", DefaultProfile().System(defaultSystemID)); AsCode(err) != CodeUnsupported {
		t.Fatalf("非白名单 target 应 T-66，得到 %v", err)
	}
	if err := c.SetBootTargetOnce("Hdd", ""); AsCode(err) != CodeUnsupported {
		t.Fatalf("空 systemPath 应 T-66，得到 %v", err)
	}
}

func TestSetBootPxeOnce_Success(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return NewFakeClient("ok") })
	id := insertAsset(t, db, tc, "RF-BOOT", "10.8.0.1", "Redfish", true)
	r, err := s.SetBootPxeOnce(id)
	if err != nil || r.Status != "ok" || r.Detail != "ok" {
		t.Fatalf("SetBootPxeOnce(ok) 应成功，err=%v res=%+v", err, r)
	}
}

func TestSetBootPxeOnce_BMCFail(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return NewFakeClient("bootfail") })
	id := insertAsset(t, db, tc, "RF-BOOTFAIL", "10.8.0.2", "Redfish", true)
	r, err := s.SetBootPxeOnce(id)
	if err == nil || r.Status != "fail" || AsCode(err) != CodeUnsupported {
		t.Fatalf("BMC 失败应返回 T-66，err=%v res=%+v", err, r)
	}
}

func TestSetBootPxeOnce_CapabilityNotReady(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return legacyRFClient{Client: NewFakeClient("ok")} })
	id := insertAsset(t, db, tc, "RF-LEGACY", "10.8.0.3", "Redfish", true)
	r, err := s.SetBootPxeOnce(id)
	if err == nil || r.Status != "fail" {
		t.Fatalf("能力未就绪应返回失败，err=%v res=%+v", err, r)
	}
}

func TestSetBootPxeOnce_ProtocolAndCredentialGuards(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return NewFakeClient("ok") })
	notRF := insertAsset(t, db, tc, "IPMI", "10.8.0.4", "IPMI", true)
	if _, err := s.SetBootPxeOnce(notRF); AsCode(err) != CodeNotRedfish {
		t.Fatalf("非 Redfish 应 T-60，得到 %v", err)
	}
	noCred := insertAsset(t, db, tc, "NoCred", "10.8.0.5", "Redfish", false)
	if _, err := s.SetBootPxeOnce(noCred); AsCode(err) != CodeNoCred {
		t.Fatalf("无凭据应 T-61，得到 %v", err)
	}
}

func TestRealClient_SetBootPxeOncePATCHBody(t *testing.T) {
	var mu sync.Mutex
	var method, path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		method, path, body = r.Method, r.URL.Path, string(b)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{}`))
	}))
	defer srv.Close()

	c := newRealClient(srv.URL, "Basic dGVzdDp0ZXN0", 2*time.Second, 0, DefaultProfile())
	c.httpClient.Transport = srv.Client().Transport
	if err := c.SetBootPxeOnce(DefaultProfile().System(defaultSystemID)); err != nil {
		t.Fatalf("SetBootPxeOnce 应成功，得到 %v", err)
	}
	mu.Lock()
	snapshot := struct{ method, path, body string }{method, path, body}
	mu.Unlock()
	if snapshot.method != http.MethodPatch || !strings.HasSuffix(snapshot.path, "/Systems/System.Embedded.1") {
		t.Fatalf("应 PATCH 标准 System 路径，得到 %+v", snapshot)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(snapshot.body), &m); err != nil {
		t.Fatalf("请求体应为 JSON 对象: %v", err)
	}
	boot, ok := m["Boot"].(map[string]any)
	if !ok || boot["BootSourceOverrideEnabled"] != "Once" ||
		boot["BootSourceOverrideTarget"] != "Pxe" {
		t.Fatalf("一次性 PXE 覆盖请求体不符: %+v", m)
	}
	// 空路径必须拒绝，且不发出任何请求。
	if err := c.SetBootPxeOnce(""); AsCode(err) != CodeUnsupported {
		t.Fatalf("空 systemPath 应 T-66，得到 %v", err)
	}
}
