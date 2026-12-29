package web

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

// newAuthedEnv 在既有测试装配体上启用认证并重建路由（Auth 是注入式，测试可控开关）。
func newAuthedEnv(t *testing.T, password string) (*testEnv, http.Handler) {
	t.Helper()
	e := newTestEnv(t)
	e.app.SetAuth(NewAuth(password))
	return e, e.app.Router()
}

const testAdminPassword = "s3cret-pass"

func findCookie(w *httptest.ResponseRecorder, name string) *http.Cookie {
	for _, c := range w.Result().Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}

// TestAuth_GuardRedirectsUnauthenticated 未认证的整页请求应被 302 到 /login。
func TestAuth_GuardRedirectsUnauthenticated(t *testing.T) {
	_, h := newAuthedEnv(t, testAdminPassword)
	w := req(t, h, http.MethodGet, "/assets", "127.0.0.1:8080", nil, nil, "")
	if w.Code != http.StatusFound {
		t.Fatalf("未认证应 302，实得 %d", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "/login" {
		t.Fatalf("应跳 /login，实得 %q", loc)
	}
}

// TestAuth_GuardAllowsWhitelist 健康检查与登录页不需认证。
func TestAuth_GuardAllowsWhitelist(t *testing.T) {
	_, h := newAuthedEnv(t, testAdminPassword)
	for _, p := range []string{"/health", "/login"} {
		w := req(t, h, http.MethodGet, p, "127.0.0.1:8080", nil, nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("%s 应放行 200，实得 %d", p, w.Code)
		}
	}
}

// TestAuth_HtmxUnauthenticatedGetsHXRedirect htmx 片段请求不能塞整页登录页。
func TestAuth_HtmxUnauthenticatedGetsHXRedirect(t *testing.T) {
	_, h := newAuthedEnv(t, testAdminPassword)
	w := req(t, h, http.MethodGet, "/ui/assets/table", "127.0.0.1:8080",
		map[string]string{"HX-Request": "true"}, nil, "")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("htmx 未认证应 401，实得 %d", w.Code)
	}
	if w.Header().Get("HX-Redirect") != "/login" {
		t.Fatalf("应下发 HX-Redirect，实得 %q", w.Header().Get("HX-Redirect"))
	}
}

// TestAuth_LoginSuccessSetsSessionCookie 正确口令 → 303 + 会话 cookie，且该 cookie 可访问业务页。
func TestAuth_LoginSuccessSetsSessionCookie(t *testing.T) {
	e, h := newAuthedEnv(t, testAdminPassword)

	body := formBody(url.Values{
		"csrf_token": {e.app.csrf.Token()},
		"password":   {testAdminPassword},
	})
	w := req(t, h, http.MethodPost, "/login", "127.0.0.1:8080", nil, body,
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("登录成功应 303，实得 %d", w.Code)
	}
	ck := findCookie(w, sessionCookieName)
	if ck == nil || ck.Value == "" {
		t.Fatalf("登录成功应下发 %s cookie", sessionCookieName)
	}
	if !ck.HttpOnly {
		t.Fatalf("会话 cookie 必须 HttpOnly")
	}

	w2 := req(t, h, http.MethodGet, "/assets", "127.0.0.1:8080",
		map[string]string{"Cookie": sessionCookieName + "=" + ck.Value}, nil, "")
	if w2.Code != http.StatusOK {
		t.Fatalf("持有效会话应 200，实得 %d", w2.Code)
	}
}

// TestAuth_LoginWrongPassword 口令错误 → 401、无 cookie、不回显输入。
func TestAuth_LoginWrongPassword(t *testing.T) {
	e, h := newAuthedEnv(t, testAdminPassword)
	body := formBody(url.Values{
		"csrf_token": {e.app.csrf.Token()},
		"password":   {"wrong-pass-xyz"},
	})
	w := req(t, h, http.MethodPost, "/login", "127.0.0.1:8080", nil, body,
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("口令错误应 401，实得 %d", w.Code)
	}
	if findCookie(w, sessionCookieName) != nil {
		t.Fatalf("口令错误不得下发会话 cookie")
	}
	if strings.Contains(w.Body.String(), "wrong-pass-xyz") {
		t.Fatalf("响应不得回显输入口令")
	}
}

// TestAuth_LoginRateLimited 连续失败达阈值后应 429 且带 Retry-After。
func TestAuth_LoginRateLimited(t *testing.T) {
	e, h := newAuthedEnv(t, testAdminPassword)
	bad := func() *httptest.ResponseRecorder {
		return req(t, h, http.MethodPost, "/login", "127.0.0.1:8080", nil,
			formBody(url.Values{
				"csrf_token": {e.app.csrf.Token()},
				"password":   {"nope"},
			}), "application/x-www-form-urlencoded")
	}
	for i := 0; i < loginMaxFailures; i++ {
		if w := bad(); w.Code != http.StatusUnauthorized {
			t.Fatalf("第 %d 次失败应 401，实得 %d", i+1, w.Code)
		}
	}
	w := bad()
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("超阈值应 429，实得 %d", w.Code)
	}
	if w.Header().Get("Retry-After") == "" {
		t.Fatalf("429 应带 Retry-After")
	}
}

// TestAuth_LogoutInvalidatesSession 登出清 cookie 且旧 token 失效。
func TestAuth_LogoutInvalidatesSession(t *testing.T) {
	e, h := newAuthedEnv(t, testAdminPassword)
	tok, err := e.app.auth.CreateSession()
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	w := req(t, h, http.MethodPost, "/logout", "127.0.0.1:8080",
		map[string]string{"Cookie": sessionCookieName + "=" + tok},
		formBody(url.Values{"csrf_token": {e.app.csrf.Token()}}),
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusSeeOther {
		t.Fatalf("登出应 303，实得 %d", w.Code)
	}
	// Go 的 SetCookie 用 Max-Age=0 表示删除，解析回来 MaxAge 为 0，故按空值判断。
	if ck := findCookie(w, sessionCookieName); ck == nil || ck.Value != "" {
		t.Fatalf("登出应清掉 cookie")
	}
	if e.app.auth.Lookup(tok) {
		t.Fatalf("登出后旧 token 必须失效")
	}
}

// TestAuth_SessionExpiry 会话到期后 Lookup 为 false，并顺手回收。
func TestAuth_SessionExpiry(t *testing.T) {
	a := NewAuth(testAdminPassword)
	now := time.Date(2026, 11, 21, 10, 0, 0, 0, time.UTC)
	a.now = func() time.Time { return now }
	tok, err := a.CreateSession()
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	if !a.Lookup(tok) {
		t.Fatalf("新会话应有效")
	}
	now = now.Add(sessionTTL)
	if a.Lookup(tok) {
		t.Fatalf("到期会话必须失效")
	}
	if len(a.sessions) != 0 {
		t.Fatalf("到期会话应被回收，剩余 %d", len(a.sessions))
	}
}

// TestAuth_DisabledWithoutInjection 未注入 Auth 时全站不校验（测试与 OOB_AUTH=off 的既有行为）。
func TestAuth_DisabledWithoutInjection(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/assets", "127.0.0.1:8080", nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("未启用认证应 200，实得 %d", w.Code)
	}
}
