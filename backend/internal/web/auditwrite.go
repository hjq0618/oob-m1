package web

// auditwrite.go —— 写操作审计接线（QA D-02：审计日志页长期 0 条）。
//
// 设计取舍：审计不逐个 handler 手写事件，而是用一个统一中间件按「路由模板 + 方法」
// 派生 op/target_kind，并在响应阶段取业务错误码判定 ok/fail。好处：
//  1. 新增写路由只要在 auditPlanFor 登记一行，就不会再漏记；
//  2. 错误码判定复用 toastResponse / templateError 的唯一出口，不另造一套口径；
//  3. 审计写入仍是异步 sink（audit.Sink.Log），绝不阻塞请求、也绝不因审计失败影响业务。
//
// op 取值受 002_add_audit_logs.up.sql 的 ck_audit_op CHECK 约束限制，此处只映射到
// 既有枚举（create/update/delete/import/export/probe/login/pipeline_*）。
// detail_masked 仅两类事件回显脱敏摘要：审计导出的筛选参数摘要；装机服务
// 启用/停用/总闸切换的可追溯摘要（enabled + dhcp_mode）。其余事件恒为空：
// 审计表绝不承载凭据、口令或正文内容。

import (
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/audit"
)

// ctxAuditFail 由各失败出口写入，供中间件判定 result=fail 与 error_code。
const ctxAuditFail = "audit.fail_code"

// auditPlan 是一条审计事件的「动作 + 目标种类」。
type auditPlan struct {
	Op   string
	Kind string
}

// auditPlanFor 把 gin 的路由模板（c.FullPath()）映射为审计动作。
// 未登记的路径返回 ok=false，表示「不审计」（读请求、状态探测、轮询等）。
func auditPlanFor(method, fullPath string) (auditPlan, bool) {
	if method != "POST" {
		return auditPlan{}, false
	}
	switch fullPath {
	case "/login":
		return auditPlan{"login", "session"}, true
	case "/logout":
		return auditPlan{"login", "session"}, true

	case "/assets":
		return auditPlan{"create", "asset"}, true
	case "/assets/:id/update":
		return auditPlan{"update", "asset"}, true
	case "/assets/:id/delete":
		return auditPlan{"delete", "asset"}, true
	case "/assets/import":
		return auditPlan{"import", "asset"}, true
	case "/assets/export":
		return auditPlan{"export", "asset"}, true
	case "/assets/probe", "/assets/:id/probe":
		return auditPlan{"probe", "asset"}, true
	case "/assets/:id/pxe/boot-once":
		return auditPlan{"update", "asset"}, true
	case "/assets/:id/ipmi/power", "/assets/:id/redfish/power":
		return auditPlan{"update", "asset"}, true
	case "/assets/:id/redfish/vmedia/mount", "/assets/:id/redfish/vmedia/unmount":
		return auditPlan{"update", "asset"}, true
	case "/assets/:id/redfish/firmware/update":
		return auditPlan{"update", "asset"}, true

	case "/templates":
		return auditPlan{"create", "template"}, true
	case "/templates/:id/update":
		return auditPlan{"update", "template"}, true
	case "/templates/:id/delete":
		return auditPlan{"delete", "template"}, true

	case "/pxe/config":
		return auditPlan{"update", "pxe_config"}, true
	case "/pxe/service/enable", "/pxe/service/disable", "/pxe/service/optin":
		return auditPlan{"update", "pxe_service"}, true
	case "/pxe/install/once":
		return auditPlan{"create", "install"}, true
	case "/pxe/iso/import":
		return auditPlan{"import", "iso"}, true
	case "/pxe/iso/boot":
		return auditPlan{"update", "iso"}, true
	case "/pxe/iso/delete":
		return auditPlan{"delete", "iso"}, true
	case "/pxe/resources/import":
		return auditPlan{"import", "pxe_resource"}, true
	case "/pxe/tasks/cancel":
		return auditPlan{"pipeline_cancel", "pxe_task"}, true

	case "/batch", "/batch/install":
		return auditPlan{"pipeline_create", "batch"}, true
	case "/batch/:id/cancel":
		return auditPlan{"pipeline_cancel", "batch"}, true
	case "/batch/:id/retry":
		return auditPlan{"pipeline_retry", "batch"}, true
	case "/batch/:id/skip":
		return auditPlan{"pipeline_skip", "batch"}, true

	case "/profile":
		return auditPlan{"create", "profile"}, true
	case "/profile/:name/update":
		return auditPlan{"update", "profile"}, true
	case "/profile/:name/delete":
		return auditPlan{"delete", "profile"}, true

	case "/profile/drivers":
		return auditPlan{"create", "profile_driver"}, true
	case "/profile/drivers/:id/update":
		return auditPlan{"update", "profile_driver"}, true
	case "/profile/drivers/:id/delete":
		return auditPlan{"delete", "profile_driver"}, true
	case "/profile/drivers/restore":
		return auditPlan{"update", "profile_driver"}, true

	case "/audit/retention":
		return auditPlan{"update", "audit_config"}, true
	case "/audit/export":
		return auditPlan{"export", "audit"}, true
	case "/audit/purge":
		// 清空全部审计记录：落到既有 delete 枚举（不新增 op 值，避免改 ck_audit_op 约束），
		// 目标种类沿用 audit；该行是清空后表里唯一的留痕。
		return auditPlan{"delete", "audit"}, true
	}
	return auditPlan{}, false
}

// isSuccessCode 判断一个对客文案码是否属于成功语义（OK-* 前缀）。
// 失败码统一是 T-*，审计中间件据此把「200 + 成功 Toast」记为 ok。
func isSuccessCode(code string) bool { return strings.HasPrefix(code, "OK-") }

// auditTrail 是「写操作即审计」的统一中间件。必须在 authGuard 之后挂载，
// 以便 actor 能区分「会话内操作」与「未认证本地操作」。
func (a *App) auditTrail(c *gin.Context) {
	if a.audit == nil {
		c.Next()
		return
	}
	start := time.Now()
	c.Next()

	plan, ok := auditPlanFor(c.Request.Method, c.FullPath())
	if !ok {
		return
	}
	errCode := c.GetString(ctxAuditFail)
	status := c.Writer.Status()
	result := "ok"
	if errCode != "" || status >= 400 {
		result = "fail"
	}

	actorType := "session"
	if _, err := c.Cookie(sessionCookieName); err != nil {
		actorType = "unauthenticated-local"
	}

	var targetID int64
	if v := c.Param("id"); v != "" {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil && n > 0 {
			targetID = n
		}
	}

	detail := auditExportDetail(c, plan, errCode)
	if detail == "" {
		detail = pxeServiceDetail(c, plan, a)
	}
	if detail == "" {
		detail = installAuditDetail(c, plan, errCode)
	}

	a.audit.Log(audit.Event{
		OccurredAt:   time.Now().UTC(),
		ActorType:    actorType,
		ActorID:      "local-single-tenant",
		Op:           plan.Op,
		TargetKind:   plan.Kind,
		TargetID:     targetID,
		Result:       result,
		ErrorCode:    errCode,
		RequestID:    c.GetString(ctxRequestID),
		DetailMasked: detail,
		DurationMs:   time.Since(start).Milliseconds(),
	})
}

// auditExportDetail 为审计导出事件构造脱敏参数摘要（detail_masked）。
// 仅回显导出表单里的公开筛选参数（时间窗 / op / kind / target_id / request_id），
// 绝不含凭据、口令或正文；失败时把错误码附进摘要可读字段。其它计划保持既有空摘要。
func auditExportDetail(c *gin.Context, plan auditPlan, errCode string) string {
	if plan.Op != "export" || plan.Kind != "audit" {
		return ""
	}
	_ = c.Request.ParseForm()
	form := c.Request.Form
	field := func(k string) string { return strings.TrimSpace(form.Get(k)) }
	parts := []string{
		`"since":` + strconv.Quote(field("since")),
		`"until":` + strconv.Quote(field("until")),
		`"op":` + strconv.Quote(field("op")),
		`"target_kind":` + strconv.Quote(field("target_kind")),
		`"target_id":` + strconv.Quote(field("target_id")),
		`"request_id":` + strconv.Quote(field("request_id")),
	}
	if errCode != "" {
		parts = append(parts, `"error":`+strconv.Quote(errCode))
	}
	return `{"filter":{` + strings.Join(parts, ",") + `}}`
}

// installAuditDetail 为一键装机审计行补上排障摘要（F-07）。
// 只回显公开的非敏感字段：失败码、目标 IP、MAC 尾四位、方案 ID、目标 OS、
// DHCP 模式；绝不携带口令、BMC 凭据或请求正文。MAC 只留尾四位用于定位目标机。
func installAuditDetail(c *gin.Context, plan auditPlan, errCode string) string {
	if plan.Op != "create" || plan.Kind != "install" {
		return ""
	}
	_ = c.Request.ParseForm()
	form := c.Request.Form
	field := func(k string) string { return strings.TrimSpace(form.Get(k)) }
	parts := make([]string, 0, 6)
	if errCode != "" {
		parts = append(parts, `"error":`+strconv.Quote(errCode))
	}
	if v := field("target_ip"); v != "" {
		parts = append(parts, `"target_ip":`+strconv.Quote(v))
	}
	if v := field("target_mac"); v != "" {
		tail := macTailForAudit(v)
		if tail != "" {
			parts = append(parts, `"mac_tail":`+strconv.Quote(tail))
		}
	}
	if v := field("template_id"); v != "" {
		parts = append(parts, `"template_id":`+strconv.Quote(v))
	}
	if v := field("target_os"); v != "" {
		parts = append(parts, `"target_os":`+strconv.Quote(v))
	}
	if v := field("dhcp_mode"); v != "" {
		parts = append(parts, `"dhcp_mode":`+strconv.Quote(v))
	}
	if len(parts) == 0 {
		return ""
	}
	return `{` + strings.Join(parts, ",") + `}`
}

// macTailForAudit 取 MAC 的末 4 位十六进制（去掉冒号/短横等分隔符后截取），
// 只用于定位目标机；解析不出来时返回空串，绝不回显原始输入。
func macTailForAudit(raw string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(raw)) {
		if (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') {
			b.WriteRune(r)
		}
	}
	hexPart := b.String()
	if len(hexPart) < 4 {
		return ""
	}
	return hexPart[len(hexPart)-4:]
}

// pxeServiceDetail 为装机服务生命周期事件（启用 / 停用 / 总闸切换）构造可追溯
// 摘要：{"enabled":true|false,"dhcp_mode":"off|standalone|proxy"}。
// enabled 由路由模板 + 总闸 on 表单派生；dhcp_mode 优先取确认表单透传值，
// 缺省时回读当前配置；均为公开状态值，不含凭据 / 口令 / 正文。其它计划返回空。
func pxeServiceDetail(c *gin.Context, plan auditPlan, a *App) string {
	if plan.Op != "update" || plan.Kind != "pxe_service" {
		return ""
	}
	_ = c.Request.ParseForm()
	form := c.Request.Form
	enabled, ok := pxeServiceEnabled(c.FullPath(), form)
	if !ok {
		return ""
	}
	mode := strings.TrimSpace(form.Get("dhcp_mode"))
	if mode == "" && a.pxe != nil {
		if cfg, err := a.pxe.Config(); err == nil {
			mode = strings.TrimSpace(cfg.DHCPMode)
		}
	}
	if mode != "off" && mode != "standalone" && mode != "proxy" {
		mode = ""
	}
	return `{"enabled":` + strconv.FormatBool(enabled) + `,"dhcp_mode":` + strconv.Quote(mode) + `}`
}

// pxeServiceEnabled 按路由模板与总闸表单值派生「动作后服务是否处于启用态」。
// 未登记的 pxe_service 子路径返回 ok=false。
func pxeServiceEnabled(fullPath string, form url.Values) (bool, bool) {
	switch fullPath {
	case "/pxe/service/enable":
		return true, true
	case "/pxe/service/disable":
		return false, true
	case "/pxe/service/optin":
		return strings.TrimSpace(form.Get("on")) == "1", true
	}
	return false, false
}

// ctxRequestID 与 structuredLog 共用的请求标识键（缺失时留空，仍可审计）。
const ctxRequestID = "request_id"
