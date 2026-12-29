package web

// auth.go —— 控制台登录 / 会话 / 准入守卫。
//
// 边界说明（必须一起读）：
//   - 认证只在 App.auth != nil 时启用。main 是唯一装配点；单元测试不注入 Auth，
//     因此既有测试与「未认证」调用链零回归。
//   - 会话只存进程内存（token → 过期时间），不写 DB / 日志。重启后需重新登录。
//   - Cookie 为 HttpOnly + SameSite=Strict；本工具只监听 127.0.0.1 且走 HTTP，
//     因此不设 Secure（否则本地 http 登录会失败）。
//   - CSRF 仍是进程级单 token（既有测试与全部表单都依赖它）：它的作用是让
//     「跨站页面」拿不到 token。认证 + SameSite=Strict 后再叠加 CSRF 双通道，
//     足以覆盖本工具的单机单用户场景；本文件不声称实现了「每请求 token」。

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

const (
	sessionCookieName = "oob_session"
	// 会话有效期 / 失败锁定窗口 / 单 IP 失败阈值。
	sessionTTL       = 12 * time.Hour
	loginLockWindow  = time.Minute
	loginMaxFailures = 5
)

// Auth 是单用户认证内核：口令摘要 + 内存会话表 + 登录失败限速。
type Auth struct {
	mu       sync.Mutex
	passHash [sha256.Size]byte
	sessions map[string]time.Time
	fails    map[string]failEntry
	ttl      time.Duration
	now      func() time.Time
}

type failEntry struct {
	count int
	until time.Time
}

// NewAuth 以已校验的非空口令构造认证内核。
func NewAuth(password string) *Auth {
	return &Auth{
		passHash: sha256.Sum256([]byte(password)),
		sessions: make(map[string]time.Time),
		fails:    make(map[string]failEntry),
		ttl:      sessionTTL,
		now:      time.Now,
	}
}

// Verify 常量时间比对口令。
func (a *Auth) Verify(password string) bool {
	got := sha256.Sum256([]byte(password))
	return subtle.ConstantTimeCompare(got[:], a.passHash[:]) == 1
}

// CreateSession 生成随机会话 token 并登记过期时间。
func (a *Auth) CreateSession() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	tok := base64.RawURLEncoding.EncodeToString(b)
	a.mu.Lock()
	a.sessions[tok] = a.now().Add(a.ttl)
	a.mu.Unlock()
	return tok, nil
}

// Lookup 判断 token 是否有效，并顺手回收过期会话。
func (a *Auth) Lookup(token string) bool {
	if token == "" {
		return false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	for k, exp := range a.sessions {
		if !now.Before(exp) {
			delete(a.sessions, k)
		}
	}
	exp, ok := a.sessions[token]
	return ok && now.Before(exp)
}

// Drop 注销一个会话（登出）。
func (a *Auth) Drop(token string) {
	a.mu.Lock()
	delete(a.sessions, token)
	a.mu.Unlock()
}

// allowAttempt 判断该来源当前是否还允许尝试登录（失败过多则锁一小段时间）。
func (a *Auth) allowAttempt(ip string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	e, ok := a.fails[ip]
	if !ok {
		return true
	}
	if a.now().Before(e.until) {
		return false
	}
	return true
}

// recordFail 记录一次失败；达到阈值后锁定窗口。
func (a *Auth) recordFail(ip string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	now := a.now()
	e := a.fails[ip]
	if now.Before(e.until) {
		return // 锁定期内不累加，避免把窗口无限延长
	}
	e.count++
	if e.count >= loginMaxFailures {
		e.until = now.Add(loginLockWindow)
		e.count = 0
	}
	a.fails[ip] = e
}

// clearFail 登录成功后清空该来源的失败计数。
func (a *Auth) clearFail(ip string) {
	a.mu.Lock()
	delete(a.fails, ip)
	a.mu.Unlock()
}

// LoginData 是登录页模板数据（不含任何口令/凭据）。
type LoginData struct {
	CSRFToken string
	Error     string
}

// authGuard 是全局准入守卫：未认证的请求一律回登录页。
// 放行清单：登录/登出、健康检查、静态资源（登录页自身要用）。
func (a *App) authGuard(c *gin.Context) {
	if a.auth == nil {
		c.Next()
		return
	}
	p := c.Request.URL.Path
	switch {
	case p == "/login", p == "/logout", p == "/health", p == "/favicon.ico":
		c.Next()
		return
	case strings.HasPrefix(p, "/static/"):
		c.Next()
		return
	}
	if tok, err := c.Cookie(sessionCookieName); err == nil && a.auth.Lookup(tok) {
		c.Next()
		return
	}
	// htmx 片段请求不能塞整页：用 HX-Redirect 让前端整页跳登录。
	if isHX(c) || strings.HasPrefix(p, "/ui/") {
		c.Header("HX-Redirect", "/login")
		c.AbortWithStatus(http.StatusUnauthorized)
		return
	}
	c.Redirect(http.StatusFound, "/login")
	c.Abort()
}

// handleLoginPage 渲染登录页；已认证时直接回首页。
func (a *App) handleLoginPage(c *gin.Context) {
	if a.auth == nil {
		c.Redirect(http.StatusFound, "/")
		return
	}
	if tok, err := c.Cookie(sessionCookieName); err == nil && a.auth.Lookup(tok) {
		c.Redirect(http.StatusFound, "/")
		return
	}
	a.renderLogin(c, http.StatusOK, "")
}

// handleLoginSubmit 校验口令并建立会话。口令错误只返回固定文案，绝不回显输入。
func (a *App) handleLoginSubmit(c *gin.Context) {
	if a.auth == nil {
		c.Redirect(http.StatusFound, "/")
		return
	}
	ip := c.ClientIP()
	if !a.auth.allowAttempt(ip) {
		c.Set(ctxAuditFail, "LOGIN-THROTTLED")
		c.Header("Retry-After", "60")
		a.renderLogin(c, http.StatusTooManyRequests, "尝试次数过多，请一分钟后再试")
		return
	}
	if !a.auth.Verify(c.PostForm("password")) {
		a.auth.recordFail(ip)
		c.Set(ctxAuditFail, "LOGIN-REJECT")
		a.renderLogin(c, http.StatusUnauthorized, "口令不正确")
		return
	}
	a.auth.clearFail(ip)
	tok, err := a.auth.CreateSession()
	if err != nil {
		a.html(c, http.StatusInternalServerError, StartupErrorHTML)
		return
	}
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(sessionCookieName, tok, int(sessionTTL.Seconds()), "/", "", false, true)
	c.Redirect(http.StatusSeeOther, "/")
}

// handleLogout 注销当前会话。
func (a *App) handleLogout(c *gin.Context) {
	if a.auth == nil {
		c.Redirect(http.StatusFound, "/")
		return
	}
	if tok, err := c.Cookie(sessionCookieName); err == nil {
		a.auth.Drop(tok)
	}
	c.SetSameSite(http.SameSiteStrictMode)
	c.SetCookie(sessionCookieName, "", -1, "/", "", false, true)
	c.Redirect(http.StatusSeeOther, "/login")
}

// renderLogin 渲染登录页（失败时回 C-19 常量页，避免把模板错误暴露给未认证用户）。
func (a *App) renderLogin(c *gin.Context, status int, msg string) {
	body, err := a.renderer.Render("login.html", LoginData{CSRFToken: a.csrf.Token(), Error: msg})
	if err != nil {
		c.Header("Cache-Control", "no-store")
		a.html(c, http.StatusInternalServerError, StartupErrorHTML)
		return
	}
	a.html(c, status, body)
}
