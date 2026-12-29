package web

// handler_pxecfg.go —— Wave1 装机配置页（E-81）、可复用模板 CRUD（E-82~E-85）、
// 批量装机（E-86）。模板持久化走 internal/store.TemplateRepo（003_add_templates），
// 经 App.SetTemplates 独立装配（web.New 五参签名不变）。
//
// 安全口径：
//   - 写端点全部 POST + 全局 csrfGuard 双通道（表单隐藏 csrf_token / X-CSRF-Token）。
//   - kind 为 4 值白名单（iso / answer / ipxe / batch），name 必填；body 为不透明文本，
//     服务端不做解析/求值。
//   - 列表 JSON 字段固定白名单 {id,name,description,body}，绝不泄漏 created_at 等内部列。
//   - 成功/失败 Toast 统一走 toast.go 的 ASCII 安全 helper，避免响应头中文乱码。

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/pxe"
	"oob-m1/internal/store"
)

// templateKinds 是装机模板的 4 值白名单（dataplane 与 gpl 均已从装机链剥离：
// 数据面配置由「装机服务」页管，引导镜像由随包 gpl-assets 清单按架构自动选）。
// 注意：DB 的 CHECK 约束仍含 dataplane / gpl 旧值，存量行由启动时的一次性迁移清理。
var templateKinds = map[string]bool{
	"iso":    true, // ISO 导入与内核提取描述符
	"answer": true, // 应答文件正文
	"ipxe":   true, // iPXE 脚本 / 启动菜单正文
	"batch":  true, // 一键装机方案（引用上述 3 类模板）
}

// templateJSON 是 GET /ui/templates 的唯一对外投影（app.js 消费）。
// Body 对结构化子项是 JSON 文本（前端 JSON.parse 回填各控件），
// 对文本子项是原文；服务端一律原样返回，不解析、不求值。
type templateJSON struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Body        string `json:"body"`
}

// PxeConfigPageData 对应 pxe_config_page.html。
// 6 个折叠子项内既有原来的 PXE 操作片段，也有新增的可复用模板 CRUD；
// 操作片段复用 pxe_*.html，视图数据在这里一次性装配，避免前端再发多次请求。
type PxeConfigPageData struct {
	Base
	Config    PxeConfigData
	Resources PxeResourcesData
	ISO       PxeIsoData
	// OsFields 是共享 OS 片段在 /pxe-config 页的零值投影：结构化方案由前端 JS 回填，
	// 服务端只需要一个类型稳定的 dot 供片段模板取值（WinVolumes 恒为空，走文本输入兜底）。
	OsFields OsFields
	// MenuTexts 是三份内置 iPXE 菜单模板原文（键为模板文件名），
	// 供页面 <script type="text/plain" data-wb-ipxe-menu="<key>"> 节点消费。
	MenuTexts map[string]string
	// Drivers 是 Windows 驱动库面板（第 3/5 项）：与介质导入同页，展示 + 上传 + 删除 + 重校验。
	Drivers PxeDriversData
}

// pxeConfigPageData 为装机配置页装配各原操作片段所需 viewmodel。
// 未装配 PXE 服务时仍返回完整结构（零值），页面保留操作骨架但不假报就位状态。
func (a *App) pxeConfigPageData(c *gin.Context) PxeConfigPageData {
	d := PxeConfigPageData{Base: a.base("pxe-config")}
	d.Config = PxeConfigData{Base: d.Base, NICs: listLocalIPv4()}
	d.Resources = PxeResourcesData{Base: d.Base}
	d.ISO = PxeIsoData{Base: d.Base}
	if a.pxe == nil {
		return d
	}
	// 菜单正文注入：不新增 HTTP 端点，整页装配时一次取齐；
	// nil 分支上面已返回，避免对未装配 PXE 的服务解引用。
	d.MenuTexts = a.pxe.MenuTemplateTexts()
	if cfg, err := a.pxe.Config(); err == nil {
		v := pxeConfigView(cfg)
		d.Config.Bind = v.Bind
		d.Config.DHCPPort = v.DHCPPort
		d.Config.TFTPPort = v.TFTPPort
		d.Config.HTTPPort = v.HTTPPort
		d.Config.DHCPMode = v.DHCPMode
		d.Config.AssetDir = v.AssetDir
		d.Config.NextServer = v.NextServer
		d.Config.ISOMaxBytes = v.ISOMaxBytes
		d.Config.SecureBootMode = v.SecureBootMode
		d.Config.TaskTimeout = v.TaskTimeout
		d.Config.PoolFrom = cfg.PoolFrom
		d.Config.PoolTo = cfg.PoolTo
		from, to, _ := cfg.EffectivePool()
		d.Config.PoolHint = poolHintText(from, to)
	}
	d.Config.NICDetail = listNICViews()
	d.Config.ConfigSourceNote = pxe.ConfigSourceNote()
	if entries, err := a.pxe.Resources(); err == nil {
		d.Resources.Items = pxeResourceItems(entries)
	}
	if entries, err := a.pxe.ISOList(); err == nil {
		d.ISO.Items = pxeIsoItems(entries)
		a.fillISODetectedMeta(d.ISO.Items)
	}
	// 驱动库面板与介质导入同页：整页装配时一次取齐，避免进页再发一次请求。
	d.Drivers = a.driverLibraryData("")
	d.Drivers.Base = d.Base
	return d
}

// E-81 GET /pxe-config —— 装机配置整页 / #main 片段。
// 5+1 个可折叠 <details> 由模板静态提供，列表数据经 GET /ui/templates 异步加载。
func (a *App) handlePxeConfigPage(c *gin.Context) {
	body, ok := a.renderOr500(c, "pxe_config_page.html", a.pxeConfigPageData(c))
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, body)
		return
	}
	a.renderPage(c, "pxe-config", body)
}

// E-82 GET /ui/templates?kind=<kind> —— 同源 XHR 列表（无凭据 / 无内部列）。
// kind 非法或仓库未装配时返回空数组，保证前端下拉不报错（fail-closed 但不 500）。
func (a *App) handleTemplatesList(c *gin.Context) {
	out := make([]templateJSON, 0)
	kind := strings.TrimSpace(c.Query("kind"))
	if !templateKinds[kind] || a.templates == nil {
		c.JSON(http.StatusOK, out)
		return
	}
	rows, err := a.templates.List(kind)
	if err != nil {
		c.JSON(http.StatusOK, out)
		return
	}
	for _, r := range rows {
		out = append(out, templateJSON{
			ID: r.ID, Name: r.Name, Description: r.Description, Body: r.Body,
		})
	}
	c.JSON(http.StatusOK, out)
}

// templateError 统一走 ASCII 安全响应头，而不是 OOB HTML 片段。
// 模板表单是 hx-swap="none"，响应体会被 htmx 直接丢弃；若沿用 toastResponse
// （OOB 片段写进 body），用户在保存失败时看不到任何提示 —— 与 Bug3 同源的可见性缺陷。
func (a *App) templateError(c *gin.Context, code string) {
	c.Set(ctxAuditFail, code)
	c.Header("HX-Trigger", ToastTrigger("error", Text(code)))
	a.html(c, http.StatusOK, "")
}

// templateForm 读取并校验模板写表单。ok=false 时已写好错误响应。
func (a *App) templateForm(c *gin.Context) (kind, name, body, description string, ok bool) {
	kind = strings.TrimSpace(c.PostForm("kind"))
	name = strings.TrimSpace(c.PostForm("name"))
	body = c.PostForm("body")
	description = strings.TrimSpace(c.PostForm("description"))
	if !templateKinds[kind] || name == "" || len(name) > 128 {
		a.templateError(c, "T-11")
		return "", "", "", "", false
	}
	if a.templates == nil {
		a.templateError(c, "T-22")
		return "", "", "", "", false
	}
	return kind, name, body, description, true
}

// E-83 POST /templates —— 新建模板（hx-swap=none，仅 Toast）。
func (a *App) handleTemplateCreate(c *gin.Context) {
	kind, name, body, description, ok := a.templateForm(c)
	if !ok {
		return
	}
	if !a.templateISOVersionReady(c, kind, body) {
		return
	}
	if _, err := a.templates.Create(kind, name, body, description); err != nil {
		a.templateWriteError(c, err)
		return
	}
	c.Header("HX-Trigger", ToastTrigger("success", Text("OK-W1-01")))
	a.html(c, http.StatusOK, "")
}

// templateISOVersionReady 是「存为模板」的服务端必填校验：kind=iso 且 body 带了
// iso_sha12 时，该介质必须已有版本记号，否则拒绝（T-124 固定文案，提示去补版本）。
// 不带 iso_sha12 的老模板（未锁介质）不受影响，保持零回归。
func (a *App) templateISOVersionReady(c *gin.Context, kind, body string) bool {
	if kind != "iso" || a.pxe == nil {
		return true
	}
	var v struct {
		ISOSha12 string `json:"iso_sha12"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &v) != nil {
		return true // 解析失败交给 repo / 既有校验，不在此重复拦截
	}
	sha12 := strings.TrimSpace(v.ISOSha12)
	if sha12 == "" {
		return true
	}
	row, err := a.pxe.ISOMeta(sha12)
	if err != nil || strings.TrimSpace(row.Version) == "" {
		c.Set(ctxAuditFail, "T-124")
		c.Header("HX-Trigger", ToastTrigger("error", Text("T-124")))
		a.html(c, http.StatusOK, "")
		return false
	}
	return true
}

// E-84 POST /templates/:id/update —— 全量更新可写字段。
func (a *App) handleTemplateUpdate(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.templateError(c, "T-11")
		return
	}
	kind, name, body, description, ok := a.templateForm(c)
	if !ok {
		return
	}
	if !a.templateISOVersionReady(c, kind, body) {
		return
	}
	if err := a.templates.Update(id, kind, name, body, description); err != nil {
		a.templateWriteError(c, err)
		return
	}
	c.Header("HX-Trigger", ToastTrigger("success", Text("OK-W1-02")))
	a.html(c, http.StatusOK, "")
}

// E-85 POST /templates/:id/delete —— 删除（app.js postForm XHR，Accept: application/json）。
func (a *App) handleTemplateDelete(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		c.Set(ctxAuditFail, "T-11")
		c.JSON(http.StatusBadRequest, gin.H{"ok": false})
		return
	}
	if a.templates == nil {
		c.Set(ctxAuditFail, "T-22")
		c.JSON(http.StatusServiceUnavailable, gin.H{"ok": false})
		return
	}
	if err := a.templates.Delete(id); err != nil {
		c.Set(ctxAuditFail, "T-12")
		c.JSON(http.StatusBadRequest, gin.H{"ok": false})
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true})
}

// templateWriteError 把 repo 错误收敛为固定文案 Toast，绝不回显 DB 原始错误串。
func (a *App) templateWriteError(c *gin.Context, err error) {
	code := "T-22"
	switch {
	case errors.Is(err, store.ErrTemplateDuplicateName):
		code = "OK-W1-ERR-01"
	case errors.Is(err, store.ErrTemplateNotFound):
		code = "T-12"
	}
	c.Set(ctxAuditFail, code)
	c.Header("HX-Trigger", ToastTrigger("error", Text(code)))
	a.html(c, http.StatusOK, "")
}
