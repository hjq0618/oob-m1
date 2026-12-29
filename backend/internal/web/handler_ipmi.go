package web

// handler_ipmi.go —— M2 IPMI 模块表现层（E-20~E-27）。
//
// 安全口径（12_m2_api_contract.md §3.3 / D-05 铁律）：
//   - 凭据绝不在 web 层现形：仅经 a.ipmi（*ipmi.Service 接口，ipmiSvc）下发 BMC 操作；
//     web 层只取 a.svc.Get 的白名单视图（无凭据）。
//   - 业务/操作失败（T-50~T-58 / T-12）一律 200 + Toast，绝不返回 4xx。
//   - 高危电源动作（off/cycle/reset）二次确认：首次 POST 返回 #dialog-slot 确认片段，
//     确认 POST（confirm=1）才执行。
//   - E-24 SSE 仅 Host 白名单保护（CSRF 对 GET 跳过），零凭据承载。

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/asset"
	"oob-m1/internal/ipmi"
)

// ipmiPrecheck 取资产并前置判定：不存在→T-12；非 IPMI→T-50（D-05：200+Toast）。
// 通过返回 (asset, true)；否则已写响应并返回 false（调用方直接 return）。
func (a *App) ipmiPrecheck(c *gin.Context, id int64) (asset.AssetView, bool) {
	v, found, err := a.svc.Get(id)
	if err != nil {
		a.systemError(c)
		return asset.AssetView{}, false
	}
	if !found {
		a.notFoundOrToast(c)
		return asset.AssetView{}, false
	}
	if v.Protocol != "IPMI" {
		a.toastResponse(c, ipmi.CodeNotIPMI)
		return asset.AssetView{}, false
	}
	return v, true
}

// E-20 GET /assets/:id/ipmi —— IPMI 控制台整页/片段（根 #ipmi-console）。
func (a *App) handleIpmiConsole(c *gin.Context) {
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
	if v.Protocol != "IPMI" {
		// 非 IPMI：HX 态 200+Toast(T-50)；直连态渲染带提示的控制台页。
		if isHX(c) {
			a.toastResponse(c, ipmi.CodeNotIPMI)
			return
		}
	}
	data := IpmiConsoleData{
		Base:          a.base("assets"),
		AssetID:       v.ID,
		Name:          v.Name,
		BmcIP:         v.BMCIp,
		Protocol:      v.Protocol,
		HasCredential: v.HasCredential,
	}
	body, ok2 := a.renderOr500(c, "ipmi_console.html", data)
	if !ok2 {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, body)
		return
	}
	a.renderPage(c, "assets", body)
}

// E-21 POST /assets/:id/ipmi/power —— 电源操作（高危二次确认）。
func (a *App) handleIpmiPower(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	v, pass := a.ipmiPrecheck(c, id)
	if !pass {
		return
	}
	action := strings.TrimSpace(c.Request.FormValue("action"))
	highRisk := action == "off" || action == "cycle" || action == "reset"
	confirm := c.Request.FormValue("confirm")
	if highRisk && confirm != "1" {
		// 首次 POST：返回二次确认对话框（根 #dialog-slot，确认按钮 hx-post 同路径带 confirm=1）。
		a.retarget(c, "#dialog-slot", "outerHTML")
		body, ok2 := a.renderOr500(c, "ipmi_confirm.html", IpmiConfirmData{
			Base:       a.base("assets"),
			AssetID:    v.ID,
			Action:     action,
			TargetName: v.Name,
			TargetIP:   v.BMCIp,
		})
		if ok2 {
			a.html(c, http.StatusOK, body)
		}
		return
	}
	res, err := a.ipmi.Power(id, action)
	if err != nil {
		// 业务/操作失败（T-50~T-58）：200 + Toast（D-05）。
		a.toastResponse(c, ipmi.AsCode(err))
		return
	}
	// 成功：#ipmi-result 片段 + OOB 清空对话框 + OOB 成功 Toast。
	a.retarget(c, "#ipmi-result", "innerHTML")
	body, ok2 := a.renderOr500(c, "ipmi_result.html", PowerData{
		Base:       a.base("assets"),
		Action:     res.Action,
		Status:     res.Status,
		Detail:     res.Detail,
		PowerState: res.PowerState,
	})
	if !ok2 {
		return
	}
	body += dialogSlotClearHTML()
	c.Header("HX-Trigger", ToastTrigger("success", Text("OK-RF-POWER")))
	a.html(c, http.StatusOK, body)
}

// E-22 POST /assets/:id/ipmi/sensors —— 读取并渲染传感器表（#sensor-table）。
func (a *App) handleIpmiSensors(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.ipmiPrecheck(c, id); !pass {
		return
	}
	res, err := a.ipmi.Sensors(id)
	if err != nil {
		a.toastResponse(c, ipmi.AsCode(err))
		return
	}
	a.retarget(c, "#sensor-table", "innerHTML")
	body, ok2 := a.renderOr500(c, "sensor_table.html", SensorTableData{
		Base:     a.base("assets"),
		Readings: res.Readings,
	})
	if ok2 {
		a.html(c, http.StatusOK, body)
	}
}

// E-23 POST /assets/:id/ipmi/sol/start —— 开启 SOL 会话（#sol-terminal）。
func (a *App) handleIpmiSolStart(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.ipmiPrecheck(c, id); !pass {
		return
	}
	sess, err := a.ipmi.SolStart(id)
	if err != nil {
		a.toastResponse(c, ipmi.AsCode(err))
		return
	}
	a.retarget(c, "#sol-terminal", "innerHTML")
	body, ok2 := a.renderOr500(c, "sol_terminal.html", SolTerminalData{
		Base:      a.base("assets"),
		AssetID:   id,
		StreamURL: "/assets/" + strconv.FormatInt(id, 10) + "/ipmi/sol/stream",
		SessionID: sess.ID,
	})
	if !ok2 {
		return
	}
	c.Header("HX-Trigger", ToastTrigger("success", Text("OK-SOL-OPEN")))
	a.html(c, http.StatusOK, body)
}

// E-24 GET /assets/:id/ipmi/sol/stream —— SSE 输出流（仅 Host 白名单）。
func (a *App) handleIpmiSolStream(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.sseError(c, "T-12")
		return
	}
	v, found, err := a.svc.Get(id)
	if err != nil {
		a.sseError(c, "T-22")
		return
	}
	if !found {
		a.sseError(c, "T-12")
		return
	}
	if v.Protocol != "IPMI" {
		a.sseError(c, ipmi.CodeNotIPMI)
		return
	}
	if _, ok2 := a.ipmi.GetSession(id); !ok2 {
		// 会话不存在/已关闭：立即结束流并下发 event: error（T-56）。
		a.sseError(c, ipmi.CodeSolNotFound)
		return
	}
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	c.Header("X-Accel-Buffering", "no") // 禁用反向代理缓冲，保证 SSE 实时
	a.ipmi.SolStream(id, c.Writer, c.Request)
}

// sseError 以 SSE 事件形式推送一条错误文案后立即结束流（仍 200，D-05 口径）。
func (a *App) sseError(c *gin.Context, code string) {
	c.Header("Content-Type", "text/event-stream; charset=utf-8")
	c.Header("Cache-Control", "no-store")
	msg := Text(code)
	_, _ = c.Writer.Write([]byte("event: error\ndata: " + msg + "\n\n"))
	if f, ok := c.Writer.(http.Flusher); ok {
		f.Flush()
	}
}

// E-25 POST /assets/:id/ipmi/sol/input —— 按键（回显经 E-24 SSE 推回）。
func (a *App) handleIpmiSolInput(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.ipmiPrecheck(c, id); !pass {
		return
	}
	raw := c.Request.FormValue("key")
	if err := a.ipmi.SolInput(id, solKeyBytes(raw)); err != nil {
		a.toastResponse(c, ipmi.AsCode(err))
		return
	}
	// 成功：最小确认（200 空片段），按键回显由 SSE 推回，不在此响应承载。
	c.Header("HX-Reswap", "none")
	a.html(c, http.StatusOK, "")
}

// solKeyBytes 把受控转义序列名映射为实际字节；其余按原始字节透传到 BMC
// （仅作字节，不解释为本工具指令；长度受控防止滥用）。
func solKeyBytes(raw string) []byte {
	switch raw {
	case "CR":
		return []byte{'\r'}
	case "C-c":
		return []byte{3}
	case "ESC":
		return []byte{27}
	case "C-d":
		return []byte{4}
	default:
		if len(raw) > 64 {
			raw = raw[:64]
		}
		return []byte(raw)
	}
}

// E-26 POST /assets/:id/ipmi/sol/stop —— 关闭会话（#sol-terminal 清空 + OOB Toast）。
func (a *App) handleIpmiSolStop(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.ipmiPrecheck(c, id); !pass {
		return
	}
	err := a.ipmi.SolStop(id)
	if err != nil {
		// T-56 幂等无害：仍提示会话不存在/已关闭。
		a.toastResponse(c, ipmi.AsCode(err))
		return
	}
	a.retarget(c, "#sol-terminal", "innerHTML")
	body, ok2 := a.renderOr500(c, "sol_terminal.html", SolTerminalData{
		Base:    a.base("assets"),
		AssetID: id,
		Closed:  true,
	})
	if !ok2 {
		return
	}
	c.Header("HX-Trigger", ToastTrigger("success", Text("OK-SOL-CLOSE")))
	a.html(c, http.StatusOK, body)
}

// E-27 POST /assets/:id/ipmi/fru —— FRU 读取（#fru-table）。
func (a *App) handleIpmiFru(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.ipmiPrecheck(c, id); !pass {
		return
	}
	res, err := a.ipmi.FRU(id)
	if err != nil {
		a.toastResponse(c, ipmi.AsCode(err))
		return
	}
	a.retarget(c, "#fru-table", "innerHTML")
	body, ok2 := a.renderOr500(c, "fru_table.html", FruTableData{
		Base:   a.base("assets"),
		Fields: res.Fields,
	})
	if ok2 {
		a.html(c, http.StatusOK, body)
	}
}

// POST /assets/:id/ipmi/boot/hdd —— 设置「下次从硬盘启动」（一次性）。
// 非高危：只改下一次启动设备，不触发重启，因此不做二次确认。
func (a *App) handleIpmiBootHdd(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	if _, pass := a.ipmiPrecheck(c, id); !pass {
		return
	}
	res, err := a.ipmi.SetBootHddOnce(id)
	if err != nil {
		a.toastResponse(c, ipmi.AsCode(err))
		return
	}
	a.retarget(c, "#ipmi-result", "innerHTML")
	body, ok2 := a.renderOr500(c, "ipmi_result.html", PowerData{
		Base:   a.base("assets"),
		Action: "boot-hdd",
		Status: res.Status,
		Detail: res.Detail,
	})
	if !ok2 {
		return
	}
	c.Header("HX-Trigger", ToastTrigger("success", Text("OK-BOOT-HDD")))
	a.html(c, http.StatusOK, body)
}
