package web

import (
	"crypto/subtle"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"oob-m1/internal/config"
)

// writeExactPaths / writeSuffixes 定义「纯写端点」集合，供方法守卫识别
// 「对写端点直接 GET → 405」。契约 §5.1：写操作全 POST。
//
// 注意：/assets 不在此集合 —— 它是 E-04 GET 列表页与 E-09 POST 创建的
// 双语义路径，GET 必须放行；其余非 POST 方法由 Gin 路由未注册处理。
// CSRF 守卫按方法判定，仍会对 POST /assets 校验 token，不受此集合影响。
var writeExactPaths = map[string]bool{
	"/assets/import": true,
	"/assets/export": true,
	"/assets/probe":  true,
}

var writeSuffixes = []string{"/update", "/delete", "/probe"}

// m5WriteExactPaths 是 M5 纯写端点（无对应 GET 读路径）：直接 GET → 405。
// 注意：/batch 与 /profile 是 GET(列表) / POST(创建) 双语义路径，与 /assets 同理，
// 不在此集合（交由路由未注册处理 GET/POST 之外的其他方法）。
var m5WriteExactPaths = map[string]bool{
	"/audit/export":    true,
	"/audit/retention": true,
	// E-87 日志清空：纯 POST 高危写（DELETE 全部审计行），GET 直接 405。
	"/audit/purge": true,
	// Wave1 E-86：批量装机为纯 POST 高危写（下发 pxe-once），GET 直接 405。
	"/batch/install": true,
	// 厂商驱动：恢复内置为纯 POST 写，GET 直接 405。
	"/profile/drivers/restore": true,
}

// wave1WritePath 判定 Wave1 模板 CRUD 的纯写端点。
// /ui/templates 是 GET 读、/pxe-config 是 GET 读，二者绝不能被判为写路径。
func wave1WritePath(p string) bool {
	if p == "/templates" {
		return true
	}
	if strings.HasPrefix(p, "/templates/") &&
		(strings.HasSuffix(p, "/update") || strings.HasSuffix(p, "/delete")) {
		return true
	}
	return false
}

// m5WritePath 精确判定 M5 子树的纯写端点（避免按前缀整体判写误杀 GET 读端点）。
// /batch/{id}/cancel|retry|skip、/profile/{name}/update|delete|oem/preview 均为纯 POST。
func m5WritePath(p string) bool {
	if m5WriteExactPaths[p] {
		return true
	}
	if strings.HasPrefix(p, "/batch/") &&
		(strings.HasSuffix(p, "/cancel") || strings.HasSuffix(p, "/retry") || strings.HasSuffix(p, "/skip")) {
		return true
	}
	if strings.HasPrefix(p, "/profile/") &&
		(strings.HasSuffix(p, "/update") || strings.HasSuffix(p, "/delete") || strings.HasSuffix(p, "/oem/preview")) {
		return true
	}
	return false
}

func isWritePath(p string) bool {
	if writeExactPaths[p] {
		return true
	}
	// M5：纯写端点精确判定（见 m5WriteExactPaths / m5WritePath）。
	if m5WritePath(p) {
		return true
	}
	// Wave1：模板 CRUD 纯写端点（见 wave1WritePath）。
	if wave1WritePath(p) {
		return true
	}
	// M4：E-50 控制台 /pxe（末尾无斜杠）是唯一 GET，放行；
	// 其余 /pxe/ 子树（E-51~E-62、E-64~E-66）一律仅 POST。
	// 注意前置早退必须下移到 /pxe/ 分支之后，否则 /pxe/... 永远判不到写路径。
	if p == "/pxe" {
		return false
	}
	// 应答骨架原文预览：GET /pxe/templates/:name/raw 是只读端点（只回内置模板原文，
	// 不接受任何入参、不落库），必须放行 GET；其余 /pxe/templates 写端点仍走 POST。
	if strings.HasPrefix(p, "/pxe/templates/") && strings.HasSuffix(p, "/raw") {
		return false
	}
	if strings.HasPrefix(p, "/pxe/") {
		return true
	}
	if !strings.HasPrefix(p, "/assets/") {
		return false
	}
	// M4 E-63：/assets/:id/pxe/boot-once 经 M2/M3 下发启动覆盖，高危写操作。
	if strings.Contains(p, "/pxe/") {
		return true
	}
	// IPMI 子树：E-21/22/23/25/26/27 为 POST（高危写操作），要求仅 POST；
	// E-20 控制台（/assets/:id/ipmi，末尾无斜杠）与 E-24 SSE（GET）排除。
	if strings.Contains(p, "/ipmi/") && !strings.HasSuffix(p, "/ipmi/sol/stream") {
		return true
	}
	// Redfish 子树：E-31~E-40 一律 POST（含 E-38 轮询），要求仅 POST；
	// E-30 控制台（/assets/:id/redfish，末尾无斜杠）不含 "/redfish/"，放行 GET。
	if strings.Contains(p, "/redfish/") {
		return true
	}
	for _, s := range writeSuffixes {
		if strings.HasSuffix(p, s) {
			return true
		}
	}
	return false
}

// securityHeaders 对所有响应无例外下发统一安全头（含 Cache-Control: no-store）。
func (a *App) securityHeaders(c *gin.Context) {
	h := c.Writer.Header()
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Referrer-Policy", "no-referrer")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Frame-Options", "DENY")
	h.Set("Content-Security-Policy",
		"default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; "+
			"img-src 'self' data:; connect-src 'self'; form-action 'self'; "+
			"frame-ancestors 'none'; base-uri 'none'")
	c.Next()
}

// reject 是安全边界失败的唯一出口：403/400/405 + 最小 Toast(T-11) + HX-Retarget。
// 不进入业务、零数据变更、不刷新 token、不回显输入值。
func (a *App) reject(c *gin.Context, status int, tCode, eCode string) {
	slog.Warn("request rejected at guard", "code", eCode, "action", "guard", "result", "fail")
	c.Header("HX-Retarget", "#toast-stack")
	c.Header("HX-Reswap", "beforeend")
	body, err := a.renderer.Render("min_toast", MinimalMessage{Message: Text(tCode)})
	if err != nil {
		body = ""
	}
	c.Data(status, "text/html; charset=utf-8", []byte(body))
	c.Abort()
}

// hostGuard：Host 头精确匹配（含端口），非法 → 400，不进业务逻辑。
func (a *App) hostGuard(c *gin.Context) {
	if !config.HostAllowed(c.Request.Host) {
		a.reject(c, http.StatusBadRequest, "T-11", "E-HOST")
		return
	}
	c.Next()
}

// methodGuard：写端点仅 POST；直接 GET（或其他方法）→ 405。
func (a *App) methodGuard(c *gin.Context) {
	if !isWritePath(c.Request.URL.Path) {
		c.Next()
		return
	}
	m := c.Request.Method
	if m == http.MethodOptions {
		c.AbortWithStatus(http.StatusNoContent)
		return
	}
	if m != http.MethodPost {
		a.reject(c, http.StatusMethodNotAllowed, "T-11", "E-METHOD")
		return
	}
	c.Next()
}

// csrfGuard：DEC-03 双通道。头优先，为空回退表单字段 csrf_token；
// 常量时间比对；非 GET/HEAD/OPTIONS 一律校验。
// 只校验 header 会让 E-15 原生表单导出必然 403。
func (a *App) csrfGuard(c *gin.Context) {
	m := c.Request.Method
	if m == http.MethodGet || m == http.MethodHead || m == http.MethodOptions {
		c.Next()
		return
	}
	token := c.GetHeader("X-CSRF-Token")
	if token == "" {
		// 表单字段兜底（multipart 导入与原生表单导出必需）
		token = c.Request.FormValue("csrf_token")
	}
	want := a.csrf.Token()
	if token == "" || len(token) != len(want) ||
		subtle.ConstantTimeCompare([]byte(token), []byte(want)) != 1 {
		a.reject(c, http.StatusForbidden, "T-11", "E-CSRF")
		return
	}
	c.Next()
}

// structuredLog：仅 stdout 的脱敏结构化日志；不含请求体 / 口令 / 账号 / 密钥 /
// DB 路径 / CSRF token / Cookie / Header 全量。
func (a *App) structuredLog(c *gin.Context) {
	start := time.Now()
	c.Next()
	result := "ok"
	if c.Writer.Status() >= 400 {
		result = "fail"
	}
	slog.Info("http request",
		"action", c.Request.Method,
		"path", c.Request.URL.Path, // 不含 query，避免任何输入值进入日志
		"status", c.Writer.Status(),
		"result", result,
		"duration_ms", time.Since(start).Milliseconds())
}

// recovery：运行期 panic → 500 + C-19 级脱敏页 + HX-Retarget / HX-Trigger。
// 只输出固定文案，绝不把 panic 值 / 请求体写入日志或响应。
func (a *App) recovery(c *gin.Context, _ any) {
	slog.Error("panic recovered", "code", "E-INTERNAL", "action", "recovery", "result", "fail")
	c.Header("HX-Retarget", "#toast-stack")
	c.Header("HX-Trigger", ToastTrigger("error", Text("T-22")))
	c.Data(http.StatusInternalServerError, "text/html; charset=utf-8", []byte(StartupErrorHTML))
	c.Abort()
}
