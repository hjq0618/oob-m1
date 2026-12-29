package web

import (
	"html/template"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/asset"
)

func isHX(c *gin.Context) bool { return strings.EqualFold(c.GetHeader("HX-Request"), "true") }

func parseID(c *gin.Context) (int64, bool) {
	n, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || n < 1 {
		return 0, false
	}
	return n, true
}

// toastResponse 是 D-05 下「带错误片段」的通用出口：200 + Toast + HX-Retarget。
// 同时把错误码写入上下文，供 auditTrail 判定 result=fail 与 error_code。
func (a *App) toastResponse(c *gin.Context, code string) {
	// 注意：toastResponse 同时承载成功码（OK-*）与失败码（T-*），
	// 审计只应记录失败码，否则成功操作会被误判成 fail。
	if !isSuccessCode(code) {
		c.Set(ctxAuditFail, code)
	}
	a.retarget(c, "#toast-stack", "beforeend")
	body, _ := a.renderer.Render("min_toast", MinimalMessage{Message: Text(code)})
	a.html(c, http.StatusOK, body)
}

func (a *App) newFormData() FormData {
	return FormData{
		Base: a.base("assets"), Mode: "new", FormAction: "/assets",
		Protocol: "IPMI", Options: a.options(),
	}
}

func (a *App) formFromView(v asset.AssetView) FormData {
	return FormData{
		Base: a.base("assets"), Mode: "edit",
		FormAction: "/assets/" + strconv.FormatInt(v.ID, 10) + "/update",
		Name:       v.Name, BmcIP: v.BMCIp, Protocol: v.Protocol, Vendor: v.Vendor,
		Username: v.Username, Group: v.Group, Port: v.Port, Tags: v.Tags,
		ID: v.ID, HasCredential: v.HasCredential,
		ProbeStatus: v.ProbeStatus, LastProbeAt: v.LastProbeAt,
		CreatedAt: v.CreatedAt, UpdatedAt: v.UpdatedAt,
		Options: a.options(),
	}
}

// formFromInput 用写请求的白名单字段回填（Password 恒空，不进入 ViewModel）。
func (a *App) formFromInput(in asset.Input, errs map[string]string, code string, id int64, isEdit bool, hasCred bool) FormData {
	action := "/assets"
	mode := "new"
	if isEdit {
		mode = "edit"
		action = "/assets/" + strconv.FormatInt(id, 10) + "/update"
	}
	d := FormData{
		Base: a.base("assets"), Mode: mode, FormAction: action,
		Name: in.Name, BmcIP: in.BMCIp, Protocol: in.Protocol, Vendor: in.Vendor,
		Username: in.Username, Group: in.Group, Port: in.Port, Tags: in.Tags,
		ID: id, HasCredential: hasCred,
		Errors:  fieldErrorsAsText(errs),
		Options: a.options(),
	}
	if code != "" {
		d.ErrorSummary = Text(code)
	} else if len(errs) > 0 {
		d.ErrorSummary = "请检查输入后重试"
	}
	return d
}

func (a *App) dashboardContent(c *gin.Context) (string, bool) {
	stats, ok := a.renderOr500(c, "dashboard_stats.html", a.statsData())
	if !ok {
		return "", false
	}
	sd := a.statsData()
	data := DashboardPageData{
		Base:      a.base("dashboard"),
		Total:     sd.Total,
		StatsHTML: template.HTML(innerOfFragment(stats, "dashboard-stats")),
	}
	body, ok := a.renderOr500(c, "dashboard.html", data)
	return body, ok
}

// E-01 GET / —— AppShell 整页（默认承载仪表盘内容）。
func (a *App) handleRoot(c *gin.Context) {
	content, ok := a.dashboardContent(c)
	if !ok {
		return
	}
	a.renderPage(c, "dashboard", content)
}

// E-02 GET /dashboard —— HX 态返回 #main 片段，否则整页。
func (a *App) handleDashboard(c *gin.Context) {
	content, ok := a.dashboardContent(c)
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, content)
		return
	}
	a.renderPage(c, "dashboard", content)
}

// E-03 GET /ui/dashboard/stats —— 统计片段（手动刷新，不轮询）。
// 该片段根 id 与其挂载点 #dashboard-stats 同名；客户端默认 hx-swap="innerHTML"
// 会把片段根嵌套进容器产生重复 id（BUG-02）。此处显式下发 HX-Reswap: outerHTML
// + HX-Retarget 覆盖客户端属性，使 #dashboard-stats 整体替换、不产生嵌套重复 id。
func (a *App) handleStats(c *gin.Context) {
	body, ok := a.renderOr500(c, "dashboard_stats.html", a.statsData())
	if ok {
		c.Header("HX-Retarget", "#dashboard-stats")
		c.Header("HX-Reswap", "outerHTML")
		a.html(c, http.StatusOK, body)
	}
}

// tableDataClamped 构造表格数据并钳制越界页码（F-12）：
// 请求页码 > 末页时回第 1 页，避免空页与「99/2」自相矛盾的分页显示；
// 正常分页行为与既有断言不变。PageAdjusted 置位后由分页模板给出可读提示。
func (a *App) tableDataClamped(q asset.ListQuery) (TableData, bool) {
	td, err := a.tableData(q)
	if err != nil {
		return TableData{}, false
	}
	if td.PageCount >= 1 && td.Page > td.PageCount {
		q.Page = 1
		td, err = a.tableData(q)
		if err != nil {
			return TableData{}, false
		}
		td.PageAdjusted = true
	}
	return td, true
}

func (a *App) assetsContent(c *gin.Context, q asset.ListQuery) (string, bool) {
	td, ok := a.tableDataClamped(q)
	if !ok {
		return "", a.systemError(c)
	}
	table, ok := a.renderOr500(c, "asset_table.html", td)
	if !ok {
		return "", false
	}
	fb, ok := a.renderOr500(c, "filter_bar.html", FilterBarData{
		Base: a.base("assets"), Filter: filterState(q), Options: a.options(),
	})
	if !ok {
		return "", false
	}
	// Wave1：资产管理合并页的两个新增分区。dashboard_stats.html 的根 id 与
	// assets.html 外层容器 #dashboard-stats 同名，必须剥掉根避免重复 id（同 TableHTML）；
	// import_panel.html 的根 id=import-panel 与外层容器 #asset-import 不同名，整段注入
	// 保留原 id，沿用既有导入表单的 htmx 目标与 CSRF 隐藏域。
	stats, ok := a.renderOr500(c, "dashboard_stats.html", a.statsData())
	if !ok {
		return "", false
	}
	panel, ok := a.renderOr500(c, "import_panel.html", ImportPanelData{Base: a.base("assets")})
	if !ok {
		return "", false
	}
	body, ok := a.renderOr500(c, "assets.html", AssetsPageData{
		Base:          a.base("assets"),
		Total:         td.Total,
		FilterBarHTML: template.HTML(fb),
		TableHTML:     template.HTML(innerOfFragment(table, "asset-table")),
		StatsHTML:     template.HTML(innerOfFragment(stats, "dashboard-stats")),
		PanelHTML:     template.HTML(panel),
	})
	return body, ok
}

// E-04 GET /assets —— 资产列表整页 / #main 片段。
func (a *App) handleAssetsPage(c *gin.Context) {
	q := parseQuery(c.Request.URL.Query())
	content, ok := a.assetsContent(c, q)
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, content)
		return
	}
	a.renderPage(c, "assets", content)
}

// E-05 GET /ui/assets/table —— 表格 + 分页片段（筛选唯一数据源）。
func (a *App) handleTable(c *gin.Context) {
	q := parseQuery(c.Request.URL.Query())
	td, ok := a.tableDataClamped(q)
	if !ok {
		a.systemError(c)
		return
	}
	body, ok := a.renderOr500(c, "asset_table.html", td)
	if ok {
		// 筛选/翻页后同步刷新页头计数（QA P2-17）。
		a.html(c, http.StatusOK, body+a.totalLineOOB(q))
	}
}

// E-07 GET /ui/assets/new —— 空表单片段（password 恒空）。
func (a *App) handleNewForm(c *gin.Context) {
	body, ok := a.renderOr500(c, "asset_form.html", a.newFormData())
	if ok {
		a.html(c, http.StatusOK, body)
	}
}

// E-08 GET /ui/assets/{id}/edit —— 编辑表单；id 不存在按 D-05 用 200 + Toast(T-12)。
func (a *App) handleEditForm(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	v, found, err := a.svc.Get(id)
	if err != nil {
		a.systemError(c)
		return
	}
	if !found {
		a.notFoundOrToast(c)
		return
	}
	body, ok := a.renderOr500(c, "asset_form.html", a.formFromView(v))
	if ok {
		a.html(c, http.StatusOK, body)
	}
}

// E-11 GET /ui/assets/{id}/delete-confirm —— 删除二次确认片段。
func (a *App) handleDeleteConfirm(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	v, found, err := a.svc.Get(id)
	if err != nil {
		a.systemError(c)
		return
	}
	if !found {
		a.notFoundOrToast(c)
		return
	}
	body, ok := a.renderOr500(c, "confirm_dialog.html", ConfirmData{
		Base: a.base("assets"), ID: v.ID, TargetName: v.Name, TargetIP: v.BMCIp,
	})
	if ok {
		a.html(c, http.StatusOK, body)
	}
}

// E-13 GET /import —— 导入面板（multipart + csrf 隐藏字段）。
func (a *App) handleImportPage(c *gin.Context) {
	panel, ok := a.renderOr500(c, "import_panel.html", ImportPanelData{Base: a.base("import")})
	if !ok {
		return
	}
	body, ok := a.renderOr500(c, "import.html", ImportPageData{
		Base: a.base("import"), PanelHTML: template.HTML(panel),
	})
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, body)
		return
	}
	a.renderPage(c, "import", body)
}

// notFoundOrToast：htmx 请求 200 + Toast(T-12)；非 htmx 直连 404 最小错误片段。
func (a *App) notFoundOrToast(c *gin.Context) {
	if isHX(c) {
		a.toastResponse(c, "T-12")
		return
	}
	a.html(c, http.StatusNotFound, `<div class="wb-toast wb-toast--error" role="alert"><span>`+Text("T-12")+`</span></div>`)
}

// systemError：未预期异常 → 500 + C-19 脱敏页 / T-22。
func (a *App) systemError(c *gin.Context) bool {
	a.retarget(c, "#toast-stack", "beforeend")
	a.html(c, http.StatusInternalServerError, StartupErrorHTML)
	return false
}
