package redfish

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// sessionServer 模拟一个要求 X-Auth-Token 的 BMC；sessionOK=false 时 SessionService 返回 404。
func sessionServer(t *testing.T, sessionOK bool) (*httptest.Server, *[]string, *sync.Mutex) {
	t.Helper()
	var mu sync.Mutex
	var seen []string

	mux := http.NewServeMux()
	mux.HandleFunc("/redfish/v1", func(w http.ResponseWriter, r *http.Request) {
		tok := r.Header.Get("X-Auth-Token")
		basic := r.Header.Get("Authorization")
		mu.Lock()
		seen = append(seen, r.Method+" "+r.URL.Path+" token="+tok+" basic="+basic)
		mu.Unlock()
		if tok != "tok-1" && basic == "" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"RedfishVersion":"1.11.0","Systems":{"@odata.id":"/redfish/v1/Systems"},` +
			`"Chassis":{"@odata.id":"/redfish/v1/Chassis"},"Managers":{"@odata.id":"/redfish/v1/Managers"}}`))
	})
	mux.HandleFunc("/redfish/v1/Systems", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Systems/1"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Chassis", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Chassis/1"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Managers", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Members":[{"@odata.id":"/redfish/v1/Managers/1"}]}`))
	})
	mux.HandleFunc("/redfish/v1/Systems/1", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"Model":"Huawei 2288H V5","PowerState":"On"}`))
	})

	mux.HandleFunc("/redfish/v1/SessionService/Sessions", func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPost:
			if !sessionOK {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			mu.Lock()
			seen = append(seen, "POST session")
			mu.Unlock()
			w.Header().Set("X-Auth-Token", "tok-1")
			w.Header().Set("Location", "/redfish/v1/SessionService/Sessions/1")
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"@odata.id":"/redfish/v1/SessionService/Sessions/1"}`))
		case http.MethodDelete:
			w.WriteHeader(http.StatusNoContent)
		}
	})
	mux.HandleFunc("/redfish/v1/SessionService/Sessions/1", func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete {
			mu.Lock()
			seen = append(seen, "DELETE session")
			mu.Unlock()
			w.WriteHeader(http.StatusNoContent)
			return
		}
		w.WriteHeader(http.StatusMethodNotAllowed)
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, &seen, &mu
}

// TestSessionAuthToken 验证：建会话成功后业务请求带 X-Auth-Token，Close 删除会话。
func TestSessionAuthToken(t *testing.T) {
	srv, seen, mu := sessionServer(t, true)
	c := newRealClient(srv.URL, "Basic dGVzdDp0ZXN0", time.Second, 0, DefaultProfile())
	pass := []byte("test-pass")
	c.withSessionCred("admin", pass)

	res, err := c.Discover()
	if err != nil {
		t.Fatalf("Discover 失败：%v", err)
	}
	if res.Status != "ok" || res.Vendor != "huawei" {
		t.Fatalf("发现结果异常：%+v", res)
	}
	if len(pass) != 0 && pass[0] != 0 {
		t.Fatalf("会话建立后口令未清零：%v", pass)
	}
	if err := c.Close(); err != nil {
		t.Fatalf("Close 失败：%v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(*seen, "\n")
	if !strings.Contains(joined, "POST session") {
		t.Fatalf("未发起建会话请求：\n%s", joined)
	}
	if !strings.Contains(joined, "token=tok-1") {
		t.Fatalf("业务请求未带 X-Auth-Token：\n%s", joined)
	}
	if !strings.Contains(joined, "DELETE session") {
		t.Fatalf("Close 未删除会话：\n%s", joined)
	}
}

// TestSessionFallbackToBasic 验证：SessionService 404 时静默回退 Basic，功能不受影响。
func TestSessionFallbackToBasic(t *testing.T) {
	srv, seen, mu := sessionServer(t, false)
	c := newRealClient(srv.URL, "Basic dGVzdDp0ZXN0", time.Second, 0, DefaultProfile())
	pass := []byte("test-pass")
	c.withSessionCred("admin", pass)

	if _, err := c.Discover(); err != nil {
		t.Fatalf("回退 Basic 后 Discover 失败：%v", err)
	}
	if len(pass) != 0 && pass[0] != 0 {
		t.Fatalf("回退 Basic 后口令未清零：%v", pass)
	}
	mu.Lock()
	defer mu.Unlock()
	joined := strings.Join(*seen, "\n")
	if strings.Contains(joined, "token=tok-1") {
		t.Fatalf("会话不可用时不应出现 token 请求：\n%s", joined)
	}
	if !strings.Contains(joined, "basic=Basic dGVzdDp0ZXN0") {
		t.Fatalf("回退后未使用 Basic 认证：\n%s", joined)
	}
}

// TestSessionDisabledByEnv 验证 OOB_REDFISH_AUTH=basic 强制跳过会话。
func TestSessionDisabledByEnv(t *testing.T) {
	t.Setenv("OOB_REDFISH_AUTH", "basic")
	srv, seen, mu := sessionServer(t, true)
	c := newRealClient(srv.URL, "Basic dGVzdDp0ZXN0", time.Second, 0, DefaultProfile())
	c.withSessionCred("admin", []byte("test-pass"))

	if _, err := c.Discover(); err != nil {
		t.Fatalf("强制 Basic 后 Discover 失败：%v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if strings.Contains(strings.Join(*seen, "\n"), "POST session") {
		t.Fatalf("OOB_REDFISH_AUTH=basic 时不应建会话")
	}
}
