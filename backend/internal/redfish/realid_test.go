package redfish

// realid_test.go —— T4（Discover 真实 id 写回）回归：
//   - Discover 成功后按 Systems[0]/Chassis[0] 写回 per-asset 缓存；
//   - openConn 把缓存 id 注入 realClient；systemIDOr/chassisIDOr 空回退默认；
//   - 各 Client 方法用真实 id 构造 DMTF 路径（不再硬编码 System.Embedded.1/1）。

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestRealClient_IDOrFallback(t *testing.T) {
	c := newRealClient("http://x", "", time.Second, 0, DefaultProfile())
	if c.systemIDOr() != defaultSystemID || c.chassisIDOr() != defaultChassisID {
		t.Fatalf("空 id 应回退默认: %q / %q", c.systemIDOr(), c.chassisIDOr())
	}
	c.systemID, c.chassisID = "Sys-Real-42", "Chassis-Real-7"
	if c.systemIDOr() != "Sys-Real-42" || c.chassisIDOr() != "Chassis-Real-7" {
		t.Fatalf("应返回真实 id: %q / %q", c.systemIDOr(), c.chassisIDOr())
	}
}

func TestDiscover_WritesBackRealIDs(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return NewFakeClient("ok") })
	id := insertAsset(t, db, tc, "RF-DISC", "10.7.0.1", "Redfish", true)

	res, err := s.Discover(id)
	if err != nil || res.Status != "ok" {
		t.Fatalf("Discover 应成功: err=%v res=%+v", err, res)
	}
	cv, ok := s.idCache.Load(id)
	if !ok {
		t.Fatal("Discover 后应写入 id 缓存")
	}
	ids := cv.(assetIDs)
	if ids.systemID != "System.Embedded.1" || ids.chassisID != "Chassis-1" {
		t.Fatalf("写回 id 不符: %+v", ids)
	}
}

func TestDiscover_FailDoesNotWriteCache(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	s.SetClientForTest(func() Client { return NewFakeClient("noserviceroot") })
	id := insertAsset(t, db, tc, "RF-DISC-FAIL", "10.7.0.2", "Redfish", true)
	_, _ = s.Discover(id)
	if _, ok := s.idCache.Load(id); ok {
		t.Fatal("Discover 失败不应写缓存")
	}
}

func TestOpenConn_InjectsCachedIDs(t *testing.T) {
	db := testDB(t)
	tc := testCipher(t)
	s := NewService(db, tc)
	id := insertAsset(t, db, tc, "RF-INJECT", "10.7.0.3", "Redfish", true)
	s.idCache.Store(id, assetIDs{systemID: "Sys-X", chassisID: "Ch-Y"})

	c, err := s.openConn(id)
	if err != nil {
		t.Fatalf("openConn 失败: %v", err)
	}
	rc, ok := c.(*realClient)
	if !ok {
		t.Fatalf("应返回 *realClient，得到 %T", c)
	}
	if rc.systemIDOr() != "Sys-X" || rc.chassisIDOr() != "Ch-Y" {
		t.Fatalf("缓存 id 未注入: %q / %q", rc.systemIDOr(), rc.chassisIDOr())
	}
}

func TestRealClient_UsesRealIDsInPaths(t *testing.T) {
	var mu sync.Mutex
	paths := make([]string, 0, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Members":[],"Status":{"Health":"OK"},"PowerState":"On"}`))
	}))
	defer srv.Close()

	c := newRealClient(srv.URL, "Basic dGVzdDp0ZXN0", 2*time.Second, 0, DefaultProfile())
	c.httpClient.Transport = srv.Client().Transport
	c.systemID, c.chassisID = "Sys-Real-9", "Ch-Real-8"

	_, _ = c.Power("on")
	_, _ = c.Thermal()
	_, _ = c.Logs()
	_, _ = c.Inventory()
	_, _ = c.VMediaList()

	mu.Lock()
	snapshot := append([]string(nil), paths...)
	mu.Unlock()
	joined := ""
	for _, p := range snapshot {
		joined += p + "\n"
	}
	for _, want := range []string{
		"/Systems/Sys-Real-9/Actions/ComputerSystem.Reset",
		"/Systems/Sys-Real-9",
		"/Chassis/Ch-Real-8/Thermal",
		"/Systems/Sys-Real-9/LogServices/Log1/Entries",
		"/Chassis/Ch-Real-8",
		"/Systems/Sys-Real-9/VirtualMedia",
	} {
		if !containsSubstr(joined, want) {
			t.Fatalf("路径应使用真实 id (%q)，实际:\n%s", want, joined)
		}
	}
	if containsSubstr(joined, "System.Embedded.1") || containsSubstr(joined, "/Chassis/1\"") {
		t.Fatalf("不应再出现硬编码默认 id:\n%s", joined)
	}
}

func containsSubstr(s, sub string) bool {
	if sub == "" {
		return true
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
