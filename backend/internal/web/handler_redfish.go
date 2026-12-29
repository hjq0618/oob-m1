package web

// handler_redfish.go —— M3 Redfish 模块表现层（E-30~E-40）。
//
// 安全口径（16_m3_api_contract.md / D-05 铁律）：
//   - 凭据绝不在 web 层现形：仅经 a.redfish（*redfish.Service 接口）下发 BMC 操作；
//     web 层只取 a.svc.Get 的白名单视图（无 password_enc）。
//   - 业务/操作失败（T-60~T-69 / T-12）一律 200 + Toast，绝不返回 4xx。
//   - 高危动作（电源 off/cycle/reset/forceoff、虚拟介质挂载/卸载、固件升级）二次确认：
//     首次 POST 返回 #dialog-slot 确认片段，确认 POST（confirm=1）才执行。
//   - image_uri 仅作为下发到 BMC 的指令字符串透传，本工具不代 BMC 取回（防 SSRF）；
//     绝不插值进 Toast / 标题 / 日志（脱敏红线 + 防 XSS）。
//
// 片段根 id 与目标区域 id 同名（#redfish-tree / #redfish-power / ...），故统一
// 以 HX-Reswap: outerHTML 整体替换（M1 BUG-02 冻结裁定），避免嵌套重复 id；
// 尤其 #redfish-vmedia 自身带 htmx 轮询，若用 innerHTML 会产生双层轮询节点。

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/asset"
	"oob-m1/internal/redfish"
)

// redfishPrecheck 取资产并前置判定：不存在→T-12；非 Redfish→T-60（D-05：200+Toast）。
// 通过返回 (asset, true)；否则已写响应并返回 false（调用方直接 return）。
func (a *App) redfishPrecheck(c *gin.Context, id int64) (asset.AssetView, bool) {
	v, found, err := a.svc.Get(id)
	if err != nil {
		a.systemError(c)
		return asset.AssetView{}, false
	}
	if !found {
		a.notFoundOrToast(c)
		return asset.AssetView{}, false
	}
	if v.Protocol != "Redfish" {
		a.toastResponse(c, redfish.CodeNotRedfish)
		return asset.AssetView{}, false
	}
	return v, true
}

// redfishFragment 渲染片段并以 outerHTML 整体替换目标区域（BUG-02 防重复 id）。
func (a *App) redfishFragment(c *gin.Context, target, tmpl string, data any) {
	body, ok := a.renderOr500(c, tmpl, data)
	if !ok {
		return
	}
	a.retarget(c, target, "outerHTML")
	a.html(c, http.StatusOK, body)
}

// redfishActionSuccess 用于高危写动作确认后的成功响应：结果片段 + OOB 清空对话框
// + HX-Trigger 成功 Toast。okMsg 为系统固定文案，绝不插值用户输入。
func (a *App) redfishActionSuccess(c *gin.Context, target, tmpl string, data any, okMsg string) {
	body, ok := a.renderOr500(c, tmpl, data)
	if !ok {
		return
	}
	a.retarget(c, target, "outerHTML")
	body += dialogSlotClearHTML()
	c.Header("HX-Trigger", ToastTrigger("success", okMsg))
	a.html(c, http.StatusOK, body)
}

// redfishConfirm 渲染二次确认片段（根 #dialog-slot，outerHTML 整体替换）。
// Action 为系统枚举路径片段（power / vmedia/mount / vmedia/unmount / firmware/update）；
// Fields 仅透传业务参数隐藏字段，绝不承载凭据；Title/Summary 为固定文案不插值输入。
func (a *App) redfishConfirm(c *gin.Context, id int64, action, title, summary string, fields []ConfirmField) {
	a.redfishFragment(c, "#dialog-slot", "redfish_confirm.html", RedfishConfirmData{
		Base:    a.base("assets"),
		AssetID: id,
		Action:  action,
		Title:   title,
		Summary: summary,
		Fields:  fields,
	})
}

// E-30 GET /assets/:id/redfish —— Redfish 控制台整页/片段（根 #redfish-console）。
func (a *App) handleRedfishConsole(c *gin.Context) {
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
	if v.Protocol != "Redfish" && isHX(c) {
		a.toastResponse(c, redfish.CodeNotRedfish)
		return
	}
	body, ok2 := a.renderOr500(c, "redfish_console.html", RedfishConsoleData{
		Base:          a.base("assets"),
		AssetID:       v.ID,
		Name:          v.Name,
		BmcIP:         v.BMCIp,
		Protocol:      v.Protocol,
		HasCredential: v.HasCredential,
	})
	if !ok2 {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, body)
		return
	}
	a.renderPage(c, "assets", body)
}

// E-31 POST /assets/:id/redfish/discover —— 自动发现 ServiceRoot + 资源树。
func (a *App) handleRedfishDiscover(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	res, err := a.redfish.Discover(id)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishFragment(c, "#redfish-tree", "redfish_tree.html", RedfishTreeData{
		Base: a.base("assets"), Result: res,
	})
}

// E-32 POST /assets/:id/redfish/power —— 电源操作（高危二次确认）。
func (a *App) handleRedfishPower(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	action := strings.TrimSpace(c.Request.FormValue("action"))
	highRisk := action == "off" || action == "cycle" || action == "reset" || action == "forceoff"
	if highRisk && c.Request.FormValue("confirm") != "1" {
		a.redfishConfirm(c, id, "power", "确认执行高危电源操作",
			"该操作将向 BMC 下发断电/重启类指令，可能导致目标服务器业务中断，请确认后执行。",
			[]ConfirmField{{Name: "action", Value: action}})
		return
	}
	res, err := a.redfish.Power(id, action)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishActionSuccess(c, "#redfish-power", "redfish_power.html", RedfishPowerData{
		Base:              a.base("assets"),
		Action:            res.Action,
		Status:            res.Status,
		Detail:            res.Detail,
		CurrentPowerState: res.CurrentPowerState,
	}, Text("OK-RF-POWER"))
}

// E-33 POST /assets/:id/redfish/thermal —— 读取电源状态 / 温度 / 健康。
func (a *App) handleRedfishThermal(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	res, err := a.redfish.Thermal(id)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishFragment(c, "#redfish-thermal", "redfish_thermal.html", RedfishThermalData{
		Base: a.base("assets"), Result: res,
	})
}

// E-34 POST /assets/:id/redfish/logs —— 读取事件日志并归一化。
func (a *App) handleRedfishLogs(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	res, err := a.redfish.Logs(id)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishFragment(c, "#redfish-logs", "redfish_logs.html", RedfishLogsData{
		Base: a.base("assets"), Result: res,
	})
}

// E-35 POST /assets/:id/redfish/inventory —— 硬件库存清点。
func (a *App) handleRedfishInventory(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	res, err := a.redfish.Inventory(id)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishFragment(c, "#redfish-inventory", "redfish_inventory.html", RedfishInventoryData{
		Base: a.base("assets"), Result: res,
	})
}

// E-36 POST /assets/:id/redfish/vmedia/mount —— 虚拟介质挂载 ISO（高危二次确认）。
// image_uri 仅透传给 BMC，本工具不取回该 URI；绝不插值进标题/文案/日志。
func (a *App) handleRedfishVMediaMount(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	vmID := strings.TrimSpace(c.Request.FormValue("vm_id"))
	imageURI := strings.TrimSpace(c.Request.FormValue("image_uri"))
	if c.Request.FormValue("confirm") != "1" {
		a.redfishConfirm(c, id, "vmedia/mount", "确认挂载虚拟介质",
			"该操作将向 BMC 下发镜像挂载指令，可能改变目标服务器的启动介质，请确认后执行。",
			[]ConfirmField{
				{Name: "vm_id", Value: vmID},
				{Name: "image_uri", Value: imageURI},
			})
		return
	}
	res, err := a.redfish.VMediaInsert(id, vmID, imageURI)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishActionSuccess(c, "#redfish-vmedia", "redfish_vmedia.html", RedfishVMediaData{
		Base: a.base("assets"), AssetID: id, Result: res,
	}, Text("OK-RF-VMEDIA"))
}

// E-37 POST /assets/:id/redfish/vmedia/unmount —— 虚拟介质卸载（高危二次确认）。
func (a *App) handleRedfishVMediaUnmount(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	vmID := strings.TrimSpace(c.Request.FormValue("vm_id"))
	if c.Request.FormValue("confirm") != "1" {
		a.redfishConfirm(c, id, "vmedia/unmount", "确认卸载虚拟介质",
			"该操作将向 BMC 下发光盘/介质卸载指令，可能影响正在进行的安装或维护，请确认后执行。",
			[]ConfirmField{{Name: "vm_id", Value: vmID}})
		return
	}
	res, err := a.redfish.VMediaEject(id, vmID)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishActionSuccess(c, "#redfish-vmedia", "redfish_vmedia.html", RedfishVMediaData{
		Base: a.base("assets"), AssetID: id, Result: res,
	}, Text("OK-RF-VMEDIA"))
}

// E-38 POST /assets/:id/redfish/vmedia/status —— 虚拟介质状态（htmx 原生轮询）。
// 非高危只读点查，无二次确认、无成功 Toast。
func (a *App) handleRedfishVMediaStatus(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	res, err := a.redfish.VMediaList(id)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishFragment(c, "#redfish-vmedia", "redfish_vmedia.html", RedfishVMediaData{
		Base: a.base("assets"), AssetID: id, Result: res,
	})
}

// E-39 POST /assets/:id/redfish/firmware —— 固件清单读取（只读）。
func (a *App) handleRedfishFirmware(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	res, err := a.redfish.FirmwareInventory(id)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishFragment(c, "#redfish-firmware", "redfish_firmware.html", RedfishFirmwareData{
		Base: a.base("assets"), AssetID: id, Result: res,
	})
}

// E-40 POST /assets/:id/redfish/firmware/update —— 固件 SimpleUpdate（高危二次确认）。
// 本地 ISO 上传/托管延至 M4；M3 仅接受外部 image_uri 字符串并透传给 BMC。
func (a *App) handleRedfishFirmwareUpdate(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.redfishPrecheck(c, id); !pass {
		return
	}
	imageURI := strings.TrimSpace(c.Request.FormValue("image_uri"))
	if c.Request.FormValue("confirm") != "1" {
		a.redfishConfirm(c, id, "firmware/update", "确认触发固件升级",
			"该操作将向 BMC 下发 SimpleUpdate 指令，固件刷写可能导致设备长时间不可用，请确认后执行。",
			[]ConfirmField{{Name: "image_uri", Value: imageURI}})
		return
	}
	res, err := a.redfish.FirmwareUpdate(id, imageURI)
	if err != nil {
		a.toastResponse(c, redfish.AsCode(err))
		return
	}
	a.redfishActionSuccess(c, "#redfish-firmware", "redfish_firmware.html", RedfishFirmwareData{
		Base: a.base("assets"), AssetID: id, Result: res,
	}, Text("OK-RF-FIRMWARE"))
}
