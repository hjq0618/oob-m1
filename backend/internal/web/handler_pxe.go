package web

// handler_pxe.go —— M4 iPXE 装机服务表现层（E-50~E-66）。
//
// 安全口径（21_m4_api_contract.md / 20_m4_architecture.md DEC-M4-02/04/05）：
//   - E-50 唯一 GET（仅 Host 保护）；E-51~E-66 全 POST + CSRF 双通道 + 方法守卫。
//   - 业务/操作失败（T-70~T-86 / T-12）一律 200 + Toast，绝不 4xx（D-05 铁律）。
//   - 高危写二次确认（E-51/E-52/E-63）：首次 POST 返回 #dialog-slot 确认片段，
//     confirm=1 才执行；成功后 OOB 清空 #dialog-slot + HX-Trigger 成功 Toast。
//   - 凭据零接触：web 层只取 a.svc.Get 的白名单视图（无 password_enc）；绝不经手
//     BMC 凭据；E-63 仅透传 asset_id + protocol 枚举给 pxe.BootDispatcher。
//   - 片段根 id 与目标区域 id 同名，统一 HX-Reswap: outerHTML（BUG-02 防重复 id）；
//     E-64/E-65 轮询空态返回 #pxe-tasks 片段而非 Toast，避免 5s 轮询弹窗（脱敏裁定）。

import (
	"encoding/json"
	"fmt"
	"html/template"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/asset"
	"oob-m1/internal/pxe"
	"oob-m1/internal/store"
)

// pxeFieldError 表单校验类错误出口：Toast + HX-Trigger wbError{code,field} 字段级高亮。
// field 取表单 name；与现有 showToast 同头返回，统一在此拼装，不在每个分支手搓 JSON。
func (a *App) pxeFieldError(c *gin.Context, code, field string) {
	if !isSuccessCode(code) {
		c.Set(ctxAuditFail, code)
	}
	a.retarget(c, "#toast-stack", "beforeend")
	body, _ := a.renderer.Render("min_toast", MinimalMessage{Message: Text(code)})
	c.Header("HX-Trigger", WbErrorTrigger(code, field))
	a.html(c, http.StatusOK, body)
}

// pxeErrorField 把 pxe 错误码映射到对应表单字段名（供字段级高亮）；
// 非表单校验类错误返回空串，回退普通 Toast。
func pxeErrorField(code string) string {
	switch code {
	case pxe.CodeOSVersionSpace:
		return "os_version"
	case pxe.CodeDHCPModeInvalid:
		return "dhcp_mode"
	case pxe.CodePlanOSAnswerMismatch:
		return "target_os"
	case pxe.CodeMediaNoMatch, pxe.CodeOSMediaMismatch:
		return "iso_sha12"
	case pxe.CodeImageIndexOutOfRange:
		return "win_image_key"
	}
	return ""
}

// pxeInstallError 一键装机失败出口：按错误码映射字段级高亮，无映射时回退普通 Toast。
func (a *App) pxeInstallError(c *gin.Context, code string) {
	if field := pxeErrorField(code); field != "" {
		a.pxeFieldError(c, code, field)
		return
	}
	a.toastResponse(c, code)
}

// consolePlanJSON / consoleISOJSON / consoleDataJSON 是 /pxe 整页预填数据的投影。
// 只透出方案声明标量、模板引用 id 与介质清单；不含凭据、口令与应答正文。
type consolePlanJSON struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	TargetOS  string `json:"target_os,omitempty"`
	OSVersion string `json:"os_version,omitempty"`
	ISOSha12  string `json:"iso_sha12,omitempty"`
	AnswerID  string `json:"answer_id,omitempty"`
	IpxeID    string `json:"ipxe_id,omitempty"`
	IsoID     string `json:"iso_id,omitempty"`
}
type consoleISOJSON struct {
	SHA12 string `json:"sha12"`
	OSKey string `json:"os_key,omitempty"`
	Name  string `json:"name"`
	// WinVolumes 是该介质预检到的 install.wim 卷清单（preflight=ok 时非空）；
	// 仅 Windows 介质解析，Linux / 未归类介质留空。
	WinVolumes []OsWimVolume `json:"win_volumes,omitempty"`
	// Preflight 卷清单预检状态：ok / unclassified / no_install_wim /
	// parse_failed / not_preflight；Linux 介质留空（Windows 字段本就隐藏）。
	Preflight string `json:"preflight,omitempty"`
	// PreflightText 服务端产的原因文案（单一事实源），前端按当前选中介质直接展示。
	PreflightText string `json:"preflight_text,omitempty"`
}

// 卷清单预检状态枚举（payload isos[].preflight），与前端 pxe_console.js 重算口径对齐。
const (
	winPFOK           = "ok"
	winPFUnclassified = "unclassified"
	winPFNoInstallWIM = "no_install_wim"
	winPFParseFailed  = "parse_failed"
	winPFNotPreflight = "not_preflight"
)

// winPreflightText 是各预检状态的服务端文案（单一事实源）；前端不自行拼原因句。
var winPreflightText = map[string]string{
	winPFOK:           "候选卷来自当前介质预检；按索引提交序号，按名称提交镜像名。",
	winPFUnclassified: "该介质尚未归类为 Windows：卷清单暂不可用，实际索引以 WinPE 内 get-wiminfo 为准。",
	winPFNoInstallWIM: "该介质未提取 install.wim（仅 install.esd 或缺失）：卷清单暂不可用，实际索引以 WinPE 内 get-wiminfo 为准。",
	winPFParseFailed:  "install.wim 已就位但卷清单解析失败：卷清单暂不可用，实际索引以 WinPE 内 get-wiminfo 为准。",
	winPFNotPreflight: "卷清单信息不足，未能预检：实际索引以 WinPE 内 get-wiminfo 为准。",
}

// classifyWinPreflight 按介质归类与清单状态产出卷清单预检状态、文案与卷候选。
// 仅 os_key=windows 调 pxe.MediaWIMVolumes（清单无卷时触发就地回填，毫秒级）；
// Linux 介质不解析、不读 WIM。entries 为 ISOList 全量（含 wim 派生项），用于区分
// 「未提取 install.wim」与「有 wim 但解析失败」；listOK=false（清单暂不可用）按 not_preflight。
func classifyWinPreflight(entries []pxe.ISOEntry, listOK bool, sha12, osKey string) ([]OsWimVolume, string, string) {
	if osKey == "" {
		return nil, winPFUnclassified, winPreflightText[winPFUnclassified]
	}
	if osKey != "windows" {
		return nil, "", "" // Linux：Windows 字段按侧别隐藏，不做卷预检。
	}
	vols, ok := pxe.MediaWIMVolumes(sha12)
	if ok && len(vols) > 0 {
		out := make([]OsWimVolume, 0, len(vols))
		for _, v := range vols {
			out = append(out, OsWimVolume{Index: v.Index, Name: v.Name, Edition: v.Edition})
		}
		return out, winPFOK, winPreflightText[winPFOK]
	}
	if !listOK || sha12 == "" {
		return nil, winPFNotPreflight, winPreflightText[winPFNotPreflight]
	}
	hasWim := false
	wimRel := "iso/" + sha12 + "/sources/install.wim"
	for _, e := range entries {
		if e.Kind == "wim" && e.RelName == wimRel {
			hasWim = true
			break
		}
	}
	if !hasWim {
		return nil, winPFNoInstallWIM, winPreflightText[winPFNoInstallWIM]
	}
	return nil, winPFParseFailed, winPreflightText[winPFParseFailed]
}

// consoleAssetJSON 是选资产回填的白名单投影：只透出 id / 名称 / BMC IP / 协议；
// 不含凭据。资产模型当前没有「装机网卡 MAC」字段，故不回填 MAC（见报告 F-02 说明）。
type consoleAssetJSON struct {
	ID       int64  `json:"id"`
	Name     string `json:"name"`
	BMCIp    string `json:"bmc_ip,omitempty"`
	Protocol string `json:"protocol,omitempty"`
}
type consoleDataJSON struct {
	Plans            []consolePlanJSON     `json:"plans"`
	ISOs             []consoleISOJSON      `json:"isos"`
	Assets           []consoleAssetJSON    `json:"assets"`
	ObservedRequests []consoleObservedJSON `json:"observedRequests"`
}

// consoleObservedJSON 是监听到的 DHCP 请求面板的白名单投影（A2）：MAC 用 B 路
// 冒号小写完整形态原样展示；时间为本地可读串；不含请求体 / 引导器内部路径。
type consoleObservedJSON struct {
	MAC      string `json:"mac"`
	FirstAt  string `json:"first_at"`
	LastAt   string `json:"last_at"`
	BootFile string `json:"bootfile"`
	Count    int    `json:"count"`
}

// consolePayloadJSON 汇总方案（kind=batch）与已导入介质清单，序列化为整页预填 JSON。
// 解析失败 / 仓库未装配时返回空数组结构，前端按空态处理，绝不 500。
// consoleObservedList 把包级观测缓冲投影为白名单 JSON 数组（MAC 冒号小写、脱敏尾号口径
// 之外的完整 MAC 仅用于控制台「用这台」回填；不含请求体/内部路径）。整页 payload 与
// /ui/pxe/observed 实时刷新端点共用同一投影，避免两份字段清单分叉。
func consoleObservedList() []consoleObservedJSON {
	out := make([]consoleObservedJSON, 0)
	for _, r := range pxe.ObservedRequests() {
		out = append(out, consoleObservedJSON{
			MAC:      r.MAC,
			FirstAt:  r.FirstAt.Format("2006-01-02 15:04:05"),
			LastAt:   r.LastAt.Format("2006-01-02 15:04:05"),
			BootFile: r.BootFile,
			Count:    r.Count,
		})
	}
	return out
}

func (a *App) consolePayloadJSON() string {
	payload := consoleDataJSON{Plans: []consolePlanJSON{}, ISOs: []consoleISOJSON{}, Assets: []consoleAssetJSON{}, ObservedRequests: consoleObservedList()}
	if a.svc != nil {
		if rows, _, err := a.svc.List(asset.ListQuery{Size: 500}); err == nil {
			for _, v := range rows {
				payload.Assets = append(payload.Assets, consoleAssetJSON{
					ID: v.ID, Name: v.Name, BMCIp: v.BMCIp, Protocol: v.Protocol,
				})
			}
		}
	}
	if a.pxe != nil {
		entries, listErr := a.pxe.ISOList()
		listOK := listErr == nil
		for _, e := range entries {
			if e.Kind != "iso-image" {
				continue
			}
			iso := consoleISOJSON{SHA12: e.SHA12, OSKey: e.OSKey, Name: e.Name}
			vols, pf, pfText := classifyWinPreflight(entries, listOK, e.SHA12, e.OSKey)
			iso.WinVolumes, iso.Preflight, iso.PreflightText = vols, pf, pfText
			payload.ISOs = append(payload.ISOs, iso)
		}
	}
	if a.templates != nil {
		if rows, err := a.templates.List("batch"); err == nil {
			for _, r := range rows {
				plan := consolePlanJSON{ID: r.ID, Name: r.Name}
				var body map[string]json.RawMessage
				if json.Unmarshal([]byte(strings.TrimSpace(r.Body)), &body) == nil {
					for _, f := range batchScalarFields {
						v, ok := body[f]
						if !ok {
							continue
						}
						var s string
						if json.Unmarshal(v, &s) != nil || !safeBatchScalar(s) {
							continue
						}
						switch f {
						case "target_os":
							plan.TargetOS = s
						case "os_version":
							plan.OSVersion = s
						case "iso_sha12":
							plan.ISOSha12 = s
						}
					}
					for _, f := range batchTemplateRefs {
						v, ok := body[f]
						if !ok {
							continue
						}
						var s string
						if json.Unmarshal(v, &s) != nil {
							s = string(v) // 数字字面量兜底
						}
						switch f {
						case "answer_id":
							plan.AnswerID = s
						case "ipxe_id":
							plan.IpxeID = s
						case "iso_id":
							plan.IsoID = s
						}
					}
				}
				payload.Plans = append(payload.Plans, plan)
			}
		}
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

// firstPlanISOSha12 返回首个 kind=batch 方案 body 中声明的 iso_sha12（方案带入介质）。
// 仓库未装配 / 无方案 / 标量非法时返回空串，调用方按「未指定介质」降级；与
// consolePayloadJSON 的方案标量解析口径一致（白名单 batchScalarFields + safeBatchScalar）。
func firstPlanISOSha12(repo *store.TemplateRepo) string {
	if repo == nil {
		return ""
	}
	rows, err := repo.List("batch")
	if err != nil {
		return ""
	}
	for _, r := range rows {
		var body map[string]json.RawMessage
		if json.Unmarshal([]byte(strings.TrimSpace(r.Body)), &body) != nil {
			continue
		}
		v, ok := body["iso_sha12"]
		if !ok {
			continue
		}
		var s string
		if json.Unmarshal(v, &s) != nil || !safeBatchScalar(s) {
			continue
		}
		return s
	}
	return ""
}

// pxeFragment 渲染 M4 片段并以 outerHTML 整体替换目标区域（BUG-02 防重复 id）。
func (a *App) pxeFragment(c *gin.Context, target, tmpl string, data any) {
	body, ok := a.renderOr500(c, tmpl, data)
	if !ok {
		return
	}
	a.retarget(c, target, "outerHTML")
	a.html(c, http.StatusOK, body)
}

// pxeFragmentWithToast 渲染 M4 片段 + HX-Trigger 成功 Toast（无对话框需清空）。
// okMsg 为系统固定文案，绝不插值用户输入。
func (a *App) pxeFragmentWithToast(c *gin.Context, target, tmpl string, data any, okMsg string) {
	body, ok := a.renderOr500(c, tmpl, data)
	if !ok {
		return
	}
	a.retarget(c, target, "outerHTML")
	c.Header("HX-Trigger", ToastTrigger("success", okMsg))
	a.html(c, http.StatusOK, body)
}

// pxeActionSuccess 高危写动作确认后的成功响应：结果片段 + OOB 清空对话框 +
// HX-Trigger 成功 Toast。okMsg 为系统固定文案，绝不插值用户输入。
func (a *App) pxeActionSuccess(c *gin.Context, target, tmpl string, data any, okMsg string) {
	body, ok := a.renderOr500(c, tmpl, data)
	if !ok {
		return
	}
	a.retarget(c, target, "outerHTML")
	body += dialogSlotClearHTML()
	c.Header("HX-Trigger", ToastTrigger("success", okMsg))
	a.html(c, http.StatusOK, body)
}

// pxeServiceDataWithDiag 构造状态片段 ViewModel，并附带进程内 DHCP 诊断计数。
// 所有渲染 pxe_service.html 的路径都必须经此函数，确保 standalone 下诊断区恒有数据。
func (a *App) pxeServiceDataWithDiag(st pxe.ServiceStatus, lastStartErr string) PxeServiceData {
	diag := a.pxe.Diagnostics()
	diagCodes := []string{
		pxe.DiagDHCPDiscoverRecv,
		pxe.DiagDHCPLeaseSkip,
		pxe.DiagDHCPWriteFail,
		pxe.DiagDHCPMalformed,
		pxe.DiagDHCPDroppedOff,
		// B 路按原因拆分的六个跳过诊断码（与聚合码 DiagDHCPLeaseSkip 并存，口径不变）。
		pxe.DiagDHCPLeaseSkipNoReserved,
		pxe.DiagDHCPLeaseSkipMACMismatch,
		pxe.DiagDHCPLeaseSkipAddrOccupied,
		pxe.DiagDHCPLeaseSkipNotRegistered,
		pxe.DiagDHCPLeaseSkipNoBootfile,
		pxe.DiagDHCPLeaseSkipMsgType,
	}
	items := make([]PxeDiagItem, 0, len(diagCodes))
	// B3：当前模式不适用的诊断码先标记，展示侧隐藏恒 0 计数；计数器快照保留兼容老快照。
	na := a.pxe.DiagNotApplicable()
	for _, code := range diagCodes {
		items = append(items, PxeDiagItem{Code: code, Count: diag[code], NotApplicable: na[code]})
	}
	data := PxeServiceData{
		Base:            a.base("pxe"),
		Status:          st.State,
		DHCPMode:        st.DHCPMode,
		ListenerSummary: st.ListenerSummary,
		OptInEnabled:    st.OptIn,
		LastStartError:  lastStartErr,
		Diagnostics:     items,
	}
	// 最近一次租约跳过快照：仅展示已有诊断，不参与准入；无记录时页面显示「无」。
	if skip := a.pxe.LastLeaseSkip(); skip.Reason != "" {
		data.HasLastSkip = true
		data.LastSkipReason = leaseSkipReasonText(skip.Reason)
		data.LastSkipReqMAC = skip.ReqMACTail
		data.LastSkipOccupantMAC = skip.OccupantMACTail
		data.LastSkipReservedIP = skip.ReservedIP
		data.LastSkipAt = skip.At.Format("2006-01-02 15:04:05")
	}
	// 准入登记表不再在装机服务页展示（增删与观测统一在「一键装机 → ② 准入清单」），
	// 这里只保留急停态要用的台数。
	// D7：急停（总闸关闭）时状态仍保留，这里如实回显「还留着多少」，避免「看不见的保留」。
	if !st.OptIn {
		data.RetainedAdmission = len(a.pxe.ListBootTargets())
		if tasks, err := a.pxe.Tasks(); err == nil {
			for _, t := range tasks {
				if !t.IsTerminal {
					data.RetainedTasks++
				}
			}
		}
	}
	return data
}

// macHexOf 把冒号/短横/紧凑写法统一成 12 位小写 hex（用于准入释放按钮回传）。
func macHexOf(formatted string) string {
	s := strings.ToLower(strings.TrimSpace(formatted))
	s = strings.NewReplacer(":", "", "-", "", ".", "").Replace(s)
	return s
}

// pxeConfirm 渲染二次确认片段（根 #dialog-slot，outerHTML 整体替换）。
func (a *App) pxeConfirm(c *gin.Context, assetID int64, action, title, summary string, fields []ConfirmField) {
	a.pxeFragment(c, "#dialog-slot", "pxe_confirm.html", PxeConfirmData{
		Base:    a.base("pxe"),
		AssetID: assetID,
		Action:  action,
		Title:   title,
		Summary: summary,
		Fields:  fields,
	})
}

// pxeServiceView 把 pxe.ServiceStatus 投影到 web 展示子集（不含凭据）。
func pxeServiceView(s pxe.ServiceStatus) PxeServiceView {
	return PxeServiceView{
		Status:          s.State,
		DHCPMode:        s.DHCPMode,
		ListenerSummary: s.ListenerSummary,
		OptInEnabled:    s.OptIn,
	}
}

// pxeConfigView 把 pxe.PXEConfig 投影到 web 配置表单子集（HMACKey 恒不进展示）。
func pxeConfigView(cfg pxe.PXEConfig) PxeConfigView {
	return PxeConfigView{
		Bind:           cfg.Bind,
		DHCPPort:       cfg.DHCPPort,
		TFTPPort:       cfg.TFTPPort,
		HTTPPort:       cfg.HTTPPort,
		DHCPMode:       cfg.DHCPMode,
		AssetDir:       cfg.AssetDir,
		NextServer:     cfg.NextServer,
		ISOMaxBytes:    cfg.ISOMaxBytes,
		SecureBootMode: cfg.SecureBootMode,
		TaskTimeout:    cfg.TaskTimeout.String(),
	}
}

func pxeResourceItemView(e pxe.ResourceEntry) PxeResourceItem {
	return PxeResourceItem{
		Name:           e.Name,
		Arch:           e.Arch,
		Version:        e.Version,
		License:        e.License,
		Source:         e.Source,
		Kind:           e.Kind,
		Present:        e.Present,
		VerifyStatus:   e.VerifyStatus,
		ExpectedSHA256: e.ExpectedSHA256,
	}
}

func pxeResourceItems(entries []pxe.ResourceEntry) []PxeResourceItem {
	out := make([]PxeResourceItem, 0, len(entries))
	for _, e := range entries {
		if e.Kind != "gpl_binary" {
			continue
		}
		out = append(out, pxeResourceItemView(e))
	}
	return out
}

// pxeFailedResourceItems 抽出全部「校验失败 / 缺失」项（不限 gpl_binary），
// 供 E-56 失败片段展示明细；字段白名单与清单行一致，不携带 HMAC/口令。
func pxeFailedResourceItems(entries []pxe.ResourceEntry) []PxeResourceItem {
	out := make([]PxeResourceItem, 0)
	for _, e := range entries {
		if e.VerifyStatus == "校验失败" || e.VerifyStatus == "缺失" {
			out = append(out, pxeResourceItemView(e))
		}
	}
	return out
}

func pxeGPLLinksView(links []pxe.GPLBinary) []PxeGPLLink {
	out := make([]PxeGPLLink, 0, len(links))
	for _, l := range links {
		out = append(out, PxeGPLLink{Name: l.Name, Arch: l.Arch, URL: l.URL})
	}
	return out
}

func pxeIsoItems(entries []pxe.ISOEntry) []PxeIsoItem {
	out := make([]PxeIsoItem, 0, len(entries))
	for _, e := range entries {
		out = append(out, PxeIsoItem{
			RelName: e.RelName,
			Name:    e.Name,
			Kind:    e.Kind,
			Size:    e.Size,
			Sha256:  e.Sha256,
			OSKey:   e.OSKey,
			Sha12:   isoSha12OfRelName(e.RelName),
		})
	}
	return out
}

// isoSha12OfRelName 从清单名 iso/<sha12>/… 取目录段；不匹配时返回空串。
func isoSha12OfRelName(rel string) string {
	const prefix = "iso/"
	if !strings.HasPrefix(rel, prefix) {
		return ""
	}
	rest := rel[len(prefix):]
	if i := strings.IndexByte(rest, '/'); i > 0 {
		return rest[:i]
	}
	return ""
}

// fillISODetectedMeta 给整盘 ISO 行补齐 OS 检测结果（版本 / 展示名 / 来源）。
// Windows 读 install.wim 的 XML 拿 build；Linux 读介质里的 .treeinfo / etc/os-release /
// .disk/info 拿「发行版 + 版本」。只读 + 懒落库（首次检测写一行 iso_meta），绝不改模板或资产；
// 检测失败留空：页面显示「未判定」而不是猜一个版本。
func (a *App) fillISODetectedMeta(items []PxeIsoItem) {
	if a.pxe == nil {
		return
	}
	for i := range items {
		if items[i].Kind != "iso-image" || items[i].Sha12 == "" {
			continue
		}
		row, err := a.pxe.ISOMeta(items[i].Sha12)
		if err != nil {
			continue
		}
		items[i].DetectSource = row.Source
		items[i].Display = row.Display
		items[i].DetectedAt = row.DetectedAt
		items[i].VersionToken = row.Version
		items[i].BuildLabel = pxe.BuildLabel(int(row.Build))
		if row.Version == "" {
			// 待补版本：页面显示补版本入口；Windows 未检出 build 也走这里。
			items[i].NeedsVersion = true
			items[i].VersionLabel = ""
			continue
		}
		if items[i].OSKey == "windows" && row.Build > 0 {
			items[i].VersionLabel = items[i].BuildLabel
			continue
		}
		// Linux（或 Windows 只有人工版本）：优先展示介质内的发行版名，没有才用版本记号。
		if items[i].Display != "" {
			items[i].VersionLabel = items[i].Display
		} else {
			items[i].VersionLabel = row.Version
		}
	}
	a.fillISOBootPairing(items)
}

// fillISOBootPairing 给 Debian 介质行补「引导件 ↔ 安装树」配对提示。
// Windows / 其它 OS 行不调：它们没有 netboot 引导件这一概念。
func (a *App) fillISOBootPairing(items []PxeIsoItem) {
	if a.pxe == nil {
		return
	}
	for i := range items {
		if items[i].Kind != "iso-image" || items[i].OSKey != "debian" || items[i].Sha12 == "" {
			continue
		}
		p, err := a.pxe.DebianBootPairing(items[i].Sha12)
		if err != nil {
			continue
		}
		items[i].BootPairText, items[i].BootPairTone = bootPairingText(p)
	}
}

// bootPairingText 把配对事实讲成人话：哪一方是什么版本、后果是什么、该怎么做。
func bootPairingText(p pxe.DebianBootPairing) (string, string) {
	switch p.State {
	case pxe.BootPairMatched:
		return "引导件 " + p.KernelVersion + " ↔ 安装树匹配", "success"
	case pxe.BootPairMismatch:
		tree := strings.Join(p.TreeVersions, " / ")
		return "引导件 " + p.KernelVersion + " ≠ 安装树 " + tree + "：不配对，装机将报 No kernel modules were found", "danger"
	case pxe.BootPairUnknown:
		return "引导件 " + p.KernelVersion + "，但读不到安装树驱动模块版本（T-137 未补齐？）", "warning"
	default:
		return "未换 netboot 引导件：用的是 ISO 自带 initrd，网络装机可能缺网卡/存储驱动", "warning"
	}
}

// defaultOsFields 把 /pxe 一键装机页的 OS 结构化字段映射进 OsFields（v4 C1）。
// 首屏 GET 无表单回显值，按共享片段 pxeOsFields 的默认选项填；字段名与
// viewmodel_osfields.go 契约一一对应。product_key 不在 OsFields 内（当次填写、
// 不入库、不进模板 body），本函数不投影。
// 映射清单（OsFields 字段 ← 表单/方案键）：
//
//	IsWindows ← target_os == "windows"（首屏空 → false，Linux 组）
//	InstallMode ← install_mode（v5 第一组已下线，结构字段仅兼容老 body，不投影新表单）；
//	AnswerFormat ← answer_format；Partition ← partition
//	RootSize/BootSize/SwapSize/HomeSize ← root_size/boot_size/swap_size/home_size
//	LVM ← lvm；CustomPart ← custom_part；Desktop ← desktop
//	WinImageMode/WinImageKey/WinSourcePath/WinPartitionMode ← win_image_mode/win_image_key/
//	  win_source_path/win_partition_mode；WinPartitions ← win_partitions
func defaultOsFields() OsFields {
	return OsFields{
		IsWindows:        false,
		Override:         true,
		InstallMode:      "text",
		AnswerFormat:     "",
		Partition:        "auto",
		RootSize:         "0",
		BootSize:         "1",
		SwapSize:         "0",
		HomeSize:         "0",
		LVM:              false,
		CustomPart:       "",
		Desktop:          "none",
		WinImageMode:     "index",
		WinImageKey:      "",
		WinSourcePath:    "",
		WinPartitionMode: "auto",
		WinPartitions:    nil,
	}
}

func pxeTaskItems(tasks []pxe.TaskView) []PxeTaskItem {
	out := make([]PxeTaskItem, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, PxeTaskItem{
			ID:             t.ID,
			AssetID:        t.AssetID,
			Protocol:       t.Protocol,
			Stage:          t.Stage,
			StageLabel:     t.StageLabel,
			CreatedAt:      t.CreatedAt,
			UpdatedAt:      t.UpdatedAt,
			HasTimeout:     t.HasTimeout,
			ClaimState:     t.ClaimState,
			ActualMAC:      t.ActualMAC,
			ActualMACColon: pxe.ColonMAC(t.ActualMAC),
			ClaimLabel:     t.ClaimLabel,
			IsTerminal:     t.IsTerminal,
			EndReason:      t.EndReason,
			SupersededBy:   t.SupersededBy,
		})
	}
	return out
}

// formIntDefault 解析整数字段：空或非法时回退 def（不回显非法输入）。
func formIntDefault(s string, def int) int {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return def
	}
	return n
}

// formInt64Default 解析 int64 字段：空或非法时回退 def。
func formInt64Default(s string, def int64) int64 {
	s = strings.TrimSpace(s)
	if s == "" {
		return def
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return def
	}
	return n
}

// nicSnapshot 缓存本机网卡枚举结果。
// net.Interfaces + 每张网卡 iface.Addrs() 在 Windows 上逐张走系统调用，实测一次
// 100ms 以上；而 /pxe-config 一次装配要网卡 IPv4 与网卡明细两份、/pxe 首屏也要一份，
// 重复枚举会把整页装配拖到 200ms 以上（按钮点击「卡一下」的主因之一）。
// 网卡地址变化属人工操作，5 秒缓存不影响使用，却能把枚举从每页 2~3 次降到 0~1 次。
type nicSnapshot struct {
	at    time.Time
	ipv4  []string
	views []NICView
}

var (
	nicSnapMu sync.Mutex
	nicSnap   nicSnapshot
)

const nicSnapTTL = 5 * time.Second

// nicSnapshotNow 返回 5 秒内的网卡枚举快照，过期才重新枚举（单次枚举同时产出两份视图）。
func nicSnapshotNow() nicSnapshot {
	nicSnapMu.Lock()
	defer nicSnapMu.Unlock()
	if !nicSnap.at.IsZero() && time.Since(nicSnap.at) < nicSnapTTL {
		return nicSnap
	}
	ipv4, views := enumerateLocalNICs()
	nicSnap = nicSnapshot{at: time.Now(), ipv4: ipv4, views: views}
	return nicSnap
}

// enumerateLocalNICs 单次遍历网卡，同时产出 IPv4 候选与网卡明细视图。
func enumerateLocalNICs() ([]string, []NICView) {
	ipv4 := make([]string, 0, 4)
	views := make([]NICView, 0, 4)
	ifaces, err := net.Interfaces()
	if err != nil {
		return ipv4, views
	}
	for _, iface := range ifaces {
		if iface.Flags&net.FlagUp == 0 || iface.Flags&net.FlagLoopback != 0 {
			continue
		}
		addrs, aerr := iface.Addrs()
		if aerr != nil {
			continue
		}
		for _, a := range addrs {
			ipnet, ok := a.(*net.IPNet)
			if !ok {
				continue
			}
			ip := ipnet.IP.To4()
			if ip == nil || ip.IsLoopback() || ip.IsLinkLocalUnicast() {
				continue
			}
			ipv4 = append(ipv4, ip.String())
			ones, bits := ipnet.Mask.Size()
			if bits != 32 {
				continue
			}
			views = append(views, NICView{
				Name:     iface.Name,
				IP:       ip.String(),
				Mask:     net.IP(ipnet.Mask).String(), // 点分十进制（net.IPMask.String 是 hex，不能直接用）
				Prefix:   ones,
				Gateway:  fmt.Sprintf("%d.%d.%d.1", ip[0], ip[1], ip[2]),
				PoolFrom: fmt.Sprintf("%d.%d.%d.%d", ip[0], ip[1], ip[2], 98),
				PoolTo:   fmt.Sprintf("%d.%d.%d.%d", ip[0], ip[1], ip[2], 127),
				PoolSize: 30,
			})
		}
	}
	return ipv4, views
}

// listLocalIPv4 枚举本机非回环、非链路本地 IPv4 单播地址，供 bind 下拉选择。
// 仅用于展示候选监听 IP，不做网络可达性探测；管理员仍需在装机网段内挑选正确网卡。
func listLocalIPv4() []string {
	s := nicSnapshotNow()
	out := make([]string, len(s.ipv4))
	copy(out, s.ipv4)
	return out
}

// listNICViews 在 listLocalIPv4 的基础上补齐掩码、前缀长度、网关候选与推荐地址池，
// 供「装机服务」页选网卡后自动带出地址/掩码/网关/池（GET /ui/pxe/nics 与页面内联同源）。
//
// 口径：网关候选取同网段 .1（现场装机网段几乎都是 x.x.x.1，可再手改）；
// 推荐池沿用 .98–.127（30 个），刻意避开 DHCP 常占的 .128–.254。
// listNICViews 在 listLocalIPv4 的基础上补齐掩码、前缀长度、网关候选与推荐地址池，
// 供「装机服务」页选网卡后自动带出地址/掩码/网关/池（GET /ui/pxe/nics 与页面内联同源）。
//
// 口径：网关候选取同网段 .1（现场装机网段几乎都是 x.x.x.1，可再手改）；
// 推荐池沿用 .98–.127（30 个），刻意避开 DHCP 常占的 .128–.254。
func listNICViews() []NICView {
	s := nicSnapshotNow()
	out := make([]NICView, len(s.views))
	copy(out, s.views)
	return out
}

// bindMissingFromNICs 判断已保存 Bind 是否仍在本机网卡快照内。
// 空 Bind 或快照为空时不报缺失：前者本来就走默认网卡，后者是环境限制而非配置丢失。
func bindMissingFromNICs(bind string, nics []NICView) bool {
	bind = strings.TrimSpace(bind)
	if bind == "" || len(nics) == 0 {
		return false
	}
	for _, n := range nics {
		if strings.TrimSpace(n.IP) == bind {
			return false
		}
	}
	return true
}

// handlePxeNICs 是 GET /ui/pxe/nics：本机可装机网卡候选（只读 JSON）。
// 只暴露本机地址与推荐参数，不含任何凭据；无网卡时返回空数组而非报错。
func (a *App) handlePxeNICs(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"nics": listNICViews()})
}

// GET /pxe-service —— 装机服务页（状态行 + 数据面配置 + 三个开关）。
// 恒可打开：pxe 未装配时按「已停用」渲染骨架，配置区给出网卡候选但不假报就位。
// 准入清单在本页只读展示；增删走「一键装机 → ② 准入清单」。
func (a *App) handlePxeServicePage(c *gin.Context) {
	d := PxeServicePageData{Base: a.base("pxe-service")}
	d.Config = PxeConfigData{Base: d.Base, NICs: listLocalIPv4(), NICDetail: listNICViews()}
	d.Config.PoolHint = poolHintText("", "")
	if a.pxe != nil {
		st, _ := a.pxe.Status()
		d.Service = a.pxeServiceDataWithDiag(st, "")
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
	}
	d.Config.BindMissing = bindMissingFromNICs(d.Config.Bind, d.Config.NICDetail)
	d.Config.ConfigSourceNote = pxe.ConfigSourceNote()
	body, ok := a.renderOr500(c, "pxe_service_page.html", d)
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, body)
		return
	}
	a.renderPage(c, "pxe-service", body)
}

// poolHintText 把生效地址池渲染成一句可读摘要（供配置表单做占位提示，不进 Toast）。
func poolHintText(from, to string) string {
	if from == "" || to == "" {
		return "选择监听地址后自动推导为同网段 .98–.127（共 30 个）"
	}
	return fmt.Sprintf("%s–%s（共 30 个；避开 .128–.254 的 DHCP 段）", from, to)
}

// E-50 GET /pxe —— iPXE 装机服务控制台（根 #pxe-console）。
// 恒可打开：即便 pxe 未装配 / 未启用，也展示「已停用」态与暴露面提示。
// handlePxeObserved 是 GET /ui/pxe/observed：监听到的 DHCP 请求只读 JSON，供控制台
// 面板「刷新监听记录」XHR 实时拉取，不必整页刷新。投影口径与整页 payload 同源。
func (a *App) handlePxeObserved(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{"observedRequests": consoleObservedList()})
}

// handleAdvancedTemplate 只读下发当前目标 OS 对应的「高级：手写分区」预填模板。
// 只接受已枚举的 target_os / answer_format，不落库、不参与校验，纯展示用途。
func (a *App) handleAdvancedTemplate(c *gin.Context) {
	targetOS := strings.TrimSpace(c.Query("target_os"))
	osVersion := strings.TrimSpace(c.Query("os_version"))
	answerFormat := strings.TrimSpace(c.Query("answer_format"))
	switch targetOS {
	case "ubuntu", "centos-rhel", "kylin", "uos":
	default:
		c.String(http.StatusBadRequest, "unsupported target_os")
		return
	}
	if answerFormat != "" && answerFormat != "autoinstall" && answerFormat != "preseed" {
		c.String(http.StatusBadRequest, "unsupported answer_format")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.String(http.StatusOK, pxe.AdvancedTemplate(targetOS, osVersion, answerFormat))
}

func (a *App) handlePxeConsole(c *gin.Context) {
	data := PxeConsoleData{Base: a.base("pxe")}
	if a.pxe == nil {
		data.ExposedHint = "装机服务未装配"
		// 模板按 Service.Status 判断数据面是否运行；未装配时给出明确原因，不能只显示“已停用”。
		data.Service.Status = "装机服务未装配"
		data.ProgressBoundaryHint = "本工具仅展示服务端可观测的引导阶段，不展示操作系统内部安装进度。"
		a.renderPxeConsole(c, data)
		return
	}
	cv, err := a.pxe.Console()
	if err != nil {
		a.systemError(c)
		return
	}
	data.Service = pxeServiceView(cv.Service)
	data.Config = pxeConfigView(cv.Config)
	data.OptInEnabled = cv.OptInEnabled
	data.Bind = cv.Config.Bind
	data.DHCPPort = cv.Config.DHCPPort
	data.TFTPPort = cv.Config.TFTPPort
	data.HTTPPort = cv.Config.HTTPPort
	data.DHCPMode = cv.Config.DHCPMode
	data.NextServer = cv.Config.NextServer
	data.ResourceCount = cv.ResourceCount
	data.TaskCount = cv.TaskCount
	data.ExposedHint = cv.ExposedHint
	data.ProgressBoundaryHint = cv.ProgressBoundaryHint
	data.GPLDownloads = pxeGPLLinksView(pxe.GPLDownloadLinks())
	data.NICs = listLocalIPv4()
	// F-02：方案详情 + 介质清单随整页下发，供 pxe_console.js 联动预填与来源标注。
	// 已序列化 JSON 以 template.JS 透传，避免模板 JS 上下文二次字符串编码（N-new-1）。
	data.ConsoleDataJSON = template.JS(a.consolePayloadJSON())
	// ① 观测区标题里的「仅本次运行内（N 条，重启清空）」总条数。
	data.ObservedCount = len(consoleObservedList())
	// v4 C1：/pxe 页 OS 字段组映射进 OsFields，复用共享片段 pxeOsFields（不复制片段）。
	// GET 首屏无表单回显值，按片段默认选项填；IsWindows 随 target_os 由前端分组规则
	// 切换，首屏默认 Linux 组。
	data.OsFields = defaultOsFields()
	// 阶段 3：② 准入清单区首屏数据（服务端渲染）；写操作由前端整页刷新。
	data.Admission = a.pxeAdmissionView()
	data.Admission.CSRFToken = data.CSRFToken
	data.Admission.PoolHint = poolHintText(cv.Config.PoolFrom, cv.Config.PoolTo)
	// 阶段 3：③ 装机计划区（每台的方案 + 状态 + 可否备料）。
	data.Plan = a.pxePlanView()
	// 阶段 3：④ 启动目标机区（唯一碰 BMC 的地方；状态按本次请求记录）。
	data.Boot = a.pxeBootView()
	// 阶段 3：⑤ 任务与进度区首屏直接用 pxe_tasks.html 片段渲染（与轮询同一份数据），
	// 免得首屏只能看到「暂无装机任务」、要等 5 秒轮询才出现真实任务。
	data.TasksData = a.pxeTasksData(c, false)
	// 2.6：按方案带入（当前）介质预检 WIM 卷清单；无法解析 / 未预检时 WinVolumes 留空，
	// 模板退回文本输入并提示以 WinPE 内 get-wiminfo 为准。介质切换后的清单刷新由前端
	// 联动链路另行处理，本次只做首屏服务端投影。
	if sha12 := firstPlanISOSha12(a.templates); sha12 != "" {
		if vols, ok := pxe.MediaWIMVolumes(sha12); ok {
			for _, v := range vols {
				data.OsFields.WinVolumes = append(data.OsFields.WinVolumes, OsWimVolume{
					Index:   v.Index,
					Name:    v.Name,
					Edition: v.Edition,
				})
			}
		}
	}
	// 资源就位态：引导器需真实落盘且 SHA256 合法（非全 0、长度 64）；
	// 内核/initrd 需同时存在且就位。二者只影响控制台提示，不阻断任何操作。
	var hasKernel, hasInitrd bool
	if entries, rerr := a.pxe.Resources(); rerr == nil {
		for _, e := range entries {
			if !e.Present {
				continue
			}
			switch e.Kind {
			case "gpl_binary":
				sha := e.ExpectedSHA256
				if len(sha) == 64 && strings.Trim(sha, "0") != "" {
					data.LoaderReady = true
				}
			case "kernel":
				hasKernel = true
			case "initrd":
				hasInitrd = true
			}
		}
	}
	data.KernelReady = hasKernel && hasInitrd
	a.renderPxeConsole(c, data)
}

// renderPxeConsole 按 htmx 态决定整页或 #main 片段。
func (a *App) renderPxeConsole(c *gin.Context, data PxeConsoleData) {
	body, ok := a.renderOr500(c, "pxe_console.html", data)
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, body)
		return
	}
	a.renderPage(c, "pxe", body)
}

// E-51 POST /pxe/service/enable —— 显式 opt-in 启用（高危二次确认）。
func (a *App) handlePxeEnable(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	if c.Request.FormValue("confirm") != "1" {
		// 首次 POST（未二次确认）：返回 #dialog-slot 确认片段；
		// 携带当前 DHCP 模式以便 standalone 冲突警示条件渲染。
		cfg, _ := a.pxe.Config()
		a.pxeConfirm(c, 0, "enable", "确认启用装机服务",
			"启用后将对外开启 DHCP / TFTP / HTTP 监听并向内网提供 PXE 引导服务，请确认监听地址、端口与 DHCP 模式后再执行。",
			[]ConfirmField{{Name: "dhcp_mode", Value: cfg.DHCPMode}})
		return
	}
	cfg, _ := a.pxe.Config()
	// 默认端口已是标准 67/69，这里保留兼容入口只为既有链路口径一致；显式端口一律尊重。
	pxe.ApplyStandaloneDefaultPorts(&cfg)
	st, err := a.pxe.Enable(cfg, "1")
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	a.pxeActionSuccess(c, "#pxe-service", "pxe_service.html", a.pxeServiceDataWithDiag(st, ""), Text("OK-PXE-01"))
}

// E-52 POST /pxe/service/disable —— 停用（高危二次确认）。
//
// 语义 = 「收工」：先停监听，再释放全部准入（登记表 + 专用 chain + 租约），
// 并把仍在推进的任务落「已终止(服务停用)」。因此「停用 → 重新启用」不会悄悄
// 接着装上一次那台机器。要「只停监听、保留状态」请用关闭启用总闸（急停）。
func (a *App) handlePxeDisable(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	if c.Request.FormValue("confirm") != "1" {
		a.pxeConfirm(c, 0, "disable", "确认停用装机服务（收工）",
			"停用将关闭全部 PXE 监听、终止仍在推进的任务（落「已终止(服务停用)」）；③ 装机计划与 ④ 启动目标机保留，回头可直接重新启用接着装。关掉工具（退出程序）时 ③④ 才会清空，② 准入清单与模板始终保留。",
			nil)
		return
	}
	st, err := a.pxe.Disable("1")
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	a.pxeActionSuccess(c, "#pxe-service", "pxe_service.html", a.pxeServiceDataWithDiag(st, ""), Text("OK-PXE-02"))
}

// handlePxeAdmissionRelease 撤销单条准入（等价于「取消并释放」里释放那一步，但不动任务）。
func (a *App) handlePxeAdmissionRelease(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	mac := macHexOf(c.Request.FormValue("mac"))
	if mac == "" {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	if c.Request.FormValue("confirm") != "1" {
		a.pxeConfirm(c, 0, "release", "确认撤销该准入",
			"将撤销这台目标机的准入，回收它的专用引导链并释放地址租约：它下次上电不会再被引导安装。如果它已经在安装中，本次安装不会被中止。",
			nil)
		return
	}
	released := a.pxe.ReleaseTarget(mac)
	st, _ := a.pxe.Status()
	if released {
		a.pxeActionSuccess(c, "#pxe-service", "pxe_service.html", a.pxeServiceDataWithDiag(st, ""), Text("OK-PXE-02"))
		return
	}
	a.pxeFragmentWithToast(c, "#pxe-service", "pxe_service.html", a.pxeServiceDataWithDiag(st, ""), Text("OK-PXE-02"))
}

// E-53 POST /pxe/service/status —— 服务状态查看（轮询点查，无二次确认、无 Toast）。
func (a *App) handlePxeStatus(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	st, err := a.pxe.Status()
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	a.pxeFragment(c, "#pxe-service", "pxe_service.html", a.pxeServiceDataWithDiag(st, ""))
}

// E-54 POST /pxe/config —— 保存数据面配置（不触碰主 Web）。
func (a *App) handlePxeConfig(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	cfg, _ := a.pxe.Config()
	// 叠加表单字段（空值不覆盖当前配置，默认不跨重启持久化）。
	if v := strings.TrimSpace(c.Request.FormValue("bind")); v != "" {
		cfg.Bind = v
	}
	cfg.DHCPPort = formIntDefault(c.Request.FormValue("dhcp_port"), cfg.DHCPPort)
	cfg.TFTPPort = formIntDefault(c.Request.FormValue("tftp_port"), cfg.TFTPPort)
	cfg.HTTPPort = formIntDefault(c.Request.FormValue("http_port"), cfg.HTTPPort)
	if v := strings.TrimSpace(c.Request.FormValue("dhcp_mode")); v != "" {
		cfg.DHCPMode = v
	}
	if v := strings.TrimSpace(c.Request.FormValue("asset_dir")); v != "" {
		cfg.AssetDir = v
	}
	if v := strings.TrimSpace(c.Request.FormValue("next_server")); v != "" {
		cfg.NextServer = v
	}
	cfg.ISOMaxBytes = formInt64Default(c.Request.FormValue("iso_max_bytes"), cfg.ISOMaxBytes)
	if v := strings.TrimSpace(c.Request.FormValue("secure_boot_mode")); v != "" {
		cfg.SecureBootMode = v
	}
	if v := strings.TrimSpace(c.Request.FormValue("task_timeout")); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			cfg.TaskTimeout = d
		}
	}
	// 地址池两个字段必须区分「没提交该字段」与「提交了空值」：
	// 页面把「留空 = 同网段 .98–.127」当默认语义，空值就是要清空池（回默认）。
	// 旧实现用 FormValue 判空即忽略，导致池一旦设过就再也清不掉——换网卡时
	// 旧池与新 bind 必然不同 /24，保存恒定 T-85（被误读成「主 Web 监听地址不可修改」）。
	if err := c.Request.ParseForm(); err == nil {
		if vals, ok := c.Request.PostForm["pool_from"]; ok && len(vals) > 0 {
			cfg.PoolFrom = strings.TrimSpace(vals[0])
		}
		if vals, ok := c.Request.PostForm["pool_to"]; ok && len(vals) > 0 {
			cfg.PoolTo = strings.TrimSpace(vals[0])
		}
	}
	// 默认端口已是标准 67/69；兼容入口保留只为与一键装机 / 服务启用同口径，显式端口一律尊重。
	pxe.ApplyStandaloneDefaultPorts(&cfg)
	if err := a.pxe.SaveConfig(cfg); err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	saved, _ := a.pxe.Config()
	from, to, _ := saved.EffectivePool()
	nics := listNICViews()
	a.pxeFragmentWithToast(c, "#pxe-config", "pxe_config.html", PxeConfigData{
		Base:           a.base("pxe"),
		Bind:           saved.Bind,
		DHCPPort:       saved.DHCPPort,
		TFTPPort:       saved.TFTPPort,
		HTTPPort:       saved.HTTPPort,
		DHCPMode:       saved.DHCPMode,
		AssetDir:       saved.AssetDir,
		NextServer:     saved.NextServer,
		ISOMaxBytes:    saved.ISOMaxBytes,
		SecureBootMode: saved.SecureBootMode,
		TaskTimeout:    saved.TaskTimeout.String(),
		NICs:           listLocalIPv4(),
		BindMissing:    bindMissingFromNICs(saved.Bind, nics),
		PoolFrom:       saved.PoolFrom,
		PoolTo:         saved.PoolTo,
		PoolHint:       poolHintText(from, to),
		NICDetail:      nics,
		ConfigSourceNote: pxe.ConfigSourceNote(),
	}, Text("OK-PXE-10"))
}

// E-55 POST /pxe/resources —— 资源清单查看。
func (a *App) handlePxeResources(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	entries, err := a.pxe.Resources()
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	a.pxeFragment(c, "#pxe-resources", "pxe_resources.html", PxeResourcesData{
		Base:  a.base("pxe"),
		Items: pxeResourceItems(entries),
	})
}

// E-56 POST /pxe/resources/verify —— 触发防篡改清单校验。
func (a *App) handlePxeResourcesVerify(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	// Verify 即使返回 err 也会带出完整 res.Items（逐项状态）；因此失败时
	// 必须同时回 #pxe-resources 片段 + 错误 Toast，否则用户看不到是哪几项失败。
	res, err := a.pxe.Verify()
	body, ok := a.renderOr500(c, "pxe_resources.html", PxeResourcesData{
		Base:          a.base("pxe"),
		Items:         pxeResourceItems(res.Items),
		FailedItems:   pxeFailedResourceItems(res.Items),
		VerifySummary: res.Summary,
	})
	if !ok {
		return
	}
	a.retarget(c, "#pxe-resources", "outerHTML")
	level, msg := "success", Text("OK-PXE-03")
	if err != nil {
		level, msg = "error", Text(pxe.AsCode(err))
	}
	c.Header("HX-Trigger", ToastTrigger(level, msg))
	a.html(c, http.StatusOK, body)
}

// E-67 POST /pxe/resources/import —— 用户自备 GPL 引导镜像导入 + SHA256 回填。
// 显式上传动作：写盘到资产目录对应 boot/<name> 并自动计算 SHA256 回填
// manifest.json（防假绿）。不要求服务已启用，与 E-61 同口径（POST + CSRF
// 双通道 + 方法守卫由全局中间件统一负责）。
func (a *App) handlePxeResourceImport(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	name := strings.TrimSpace(c.Request.FormValue("asset_name"))
	// 先读上限 +1 字节，用于精确区分「恰好等于上限」与「超限被截断」。
	limit := pxe.MaxGPLBinaryBytes
	var data []byte
	if f, _, err := c.Request.FormFile("asset_file"); err == nil {
		defer f.Close()
		rd, rerr := io.ReadAll(io.LimitReader(f, limit+1))
		if rerr != nil {
			a.toastResponse(c, pxe.CodeISOBad)
			return
		}
		if int64(len(rd)) > limit {
			a.toastResponse(c, pxe.CodeISOBad)
			return
		}
		data = rd
	} else {
		a.toastResponse(c, pxe.CodeISOBad)
		return
	}
	res, err := a.pxe.ImportGPLAsset(name, data)
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	entries, _ := a.pxe.Resources()
	a.pxeFragmentWithToast(c, "#pxe-resources", "pxe_resources.html", PxeResourcesData{
		Base:          a.base("pxe"),
		Items:         pxeResourceItems(entries),
		ImportSummary: res.Summary,
	}, Text("OK-PXE-11"))
}

// POST /pxe/resources/reseed —— F-02 页面一键入口：按 exe 同目录随包 gpl-assets/
// 重新落盘引导二进制并回填真实 SHA256（幂等）。用于分发包带了目录、但 pxe-assets/
// 清单或落盘产物缺失/错位时，无需逐个手动上传即可恢复随包就位态。
func (a *App) handlePxeResourceReseed(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	seeded, skipped := a.pxe.ReseedBundledGPLAssets()
	entries, _ := a.pxe.Resources()
	summary := fmt.Sprintf("随包资源重新就位：新就位 %d 项，跳过 %d 项", seeded, skipped)
	a.pxeFragmentWithToast(c, "#pxe-resources", "pxe_resources.html", PxeResourcesData{
		Base:          a.base("pxe"),
		Items:         pxeResourceItems(entries),
		ImportSummary: summary,
	}, Text("OK-PXE-11"))
}

// handlePxeTemplateRaw —— GET /pxe/templates/:name/raw：把内置默认模板的**未渲染原文**
// 回给「加载 body 文本」按钮（保留 @@PLACEHOLDER@@ 与注释），供用户改后另存。
// 只接受四份内置名（kickstart / preseed / autoinstall / unattend），其余 404；
// 返回 JSON，不含任何用户输入、口令与凭据，也不回显库里的模板正文。
func (a *App) handlePxeTemplateRaw(c *gin.Context) {
	name := strings.TrimSpace(c.Param("name"))
	text, ok := pxe.TemplateText(name)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "template not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"name": name, "body": text})
}

// sanitizeISOBase 把上传文件名收敛为 [A-Za-z0-9._-] 白名单（去扩展名），
// 最长 40 字符，用于生成临时落盘文件名前缀，使最终清单/安装源名尽量贴近原始文件名。
func sanitizeISOBase(name string) string {
	stem := strings.TrimSuffix(name, filepath.Ext(name))
	var b strings.Builder
	for i := 0; i < len(stem); i++ {
		c := stem[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_' {
			if b.Len() < 40 {
				b.WriteByte(c)
			}
		}
	}
	if b.Len() == 0 {
		return "image"
	}
	return b.String()
}

// E-61 POST /pxe/iso/import —— ISO 导入 + ISO9660 内核提取。
func (a *App) handlePxeISOImport(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	cfg, _ := a.pxe.Config()
	max := cfg.ISOMaxBytes
	if max <= 0 {
		max = pxe.DefaultConfig().ISOMaxBytes
	}
	src := pxe.ISOInput{}
	if f, fh, err := c.Request.FormFile("iso_file"); err == nil {
		defer f.Close()
		// 流式落临时文件：避免 GB 级 ISO 整文件读入内存导致 OOM（原 io.ReadAll 路径）。
		// R-12：临时副本放在独立临时目录内、文件名取收敛后的源文件名（不带随机通配符），
		// 使最终落盘名 iso/<sha12>/<源文件名>.iso 只依赖稳定输入；同一 ISO 重复导入同名，
		// 不同 ISO 由 sha12 目录隔离。随机数字不再经临时文件名泄漏进最终产物名。
		base := sanitizeISOBase(fh.Filename)
		tmpDir, merr := os.MkdirTemp("", "oob-iso-")
		if merr != nil {
			a.toastResponse(c, pxe.CodeISOBad)
			return
		}
		defer os.RemoveAll(tmpDir)
		tmpName := filepath.Join(tmpDir, base+".iso")
		tmp, terr := os.OpenFile(tmpName, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if terr != nil {
			a.toastResponse(c, pxe.CodeISOBad)
			return
		}
		lr := io.LimitReader(f, max+1)
		written, werr := io.Copy(tmp, lr)
		if werr != nil {
			tmp.Close()
			a.toastResponse(c, pxe.CodeISOBad)
			return
		}
		if written > max {
			tmp.Close()
			a.toastText(c, fmt.Sprintf("ISO 文件超过上限（%d GB），请导入更小的介质或调整配置", max>>30))
			return
		}
		if cerr := tmp.Close(); cerr != nil {
			a.toastResponse(c, pxe.CodeISOBad)
			return
		}
		src.Path = tmpName
		src.Name = fh.Filename
	} else if p := strings.TrimSpace(c.Request.FormValue("iso_path")); p != "" {
		src.Path = p
	} else {
		// QA P2-11：空提交按 T-80 出口，但文案已改写为「未选择文件」优先，
		// 不再让用户误以为文件损坏。
		a.toastResponse(c, pxe.CodeISOBad)
		return
	}
	res, err := a.pxe.ImportISO(src)
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	// 三条路径（import/list/delete）统一以 ISOList 重算清单，口径一致：
	// 都含整盘 iso-image 且带 RelName；ImportResult.Artifacts 仍只含 kernel/initrd，
	// 不直接渲染，避免与持久化清单脱节。
	entries, _ := a.pxe.ISOList()
	items := pxeIsoItems(entries)
	a.fillISODetectedMeta(items)
	progress := fmt.Sprintf("已接收 %d 字节 → 校验完成（%d ms）→ 解包完成（%d ms）→ 完成，总耗时 %d ms",
		res.ReceivedBytes, res.VerifyMS, res.ExtractMS, res.TotalMS)
	a.pxeFragmentWithToast(c, "#pxe-iso", "pxe_iso.html", PxeIsoData{
		Base:           a.base("pxe"),
		Items:          items,
		ImportSummary:  res.Summary,
		ImportProgress: progress,
	}, Text("OK-PXE-06"))
}

// E-61b POST /pxe/iso/boot —— Debian 介质替换 netboot 引导件（linux + initrd.gz）。
// 只允许 Debian 介质；内核版本必须与安装树 pool 里的 *-modules-<ver>-di 匹配，
// 否则返回 T-129。其它 OS 的 ISO 导入/备料链路不受影响。
func (a *App) handlePxeISOBoot(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	sha := strings.TrimSpace(c.Request.FormValue("iso_sha12"))
	kernel, err := readMultipartFile(c, "kernel_file", 64<<20)
	if err != nil {
		a.toastResponse(c, pxe.CodeISOBad)
		return
	}
	initrd, err := readMultipartFile(c, "initrd_file", 512<<20)
	if err != nil {
		a.toastResponse(c, pxe.CodeISOBad)
		return
	}
	res, serr := a.pxe.ReplaceDebianBootArtifacts(pxe.DebianBootInput{
		ISOSha12: sha, Kernel: kernel, Initrd: initrd,
		KernelVersion: strings.TrimSpace(c.Request.FormValue("kernel_version")),
	})
	if serr != nil {
		// 配对失败时把两边版本直接讲出来（T-129 的固定文案看不出差在哪），
		// 审计仍记 T-129，口径不变。
		if d := pxe.AsBootPair(serr); d != nil {
			c.Set(ctxAuditFail, pxe.AsCode(serr))
			a.toastText(c, bootPairingFailureText(d))
			return
		}
		a.toastResponse(c, pxe.AsCode(serr))
		return
	}
	entries, _ := a.pxe.ISOList()
	items := pxeIsoItems(entries)
	a.fillISODetectedMeta(items)
	a.pxeFragmentWithToast(c, "#pxe-iso", "pxe_iso.html", PxeIsoData{
		Base:          a.base("pxe"),
		Items:         items,
		ImportSummary: res.Summary,
	}, Text("OK-PXE-06"))
}

// bootPairingFailureText 由版本事实拼出可执行提示：谁和谁不一致、会怎样、怎么办。
func bootPairingFailureText(d *pxe.BootPairDetail) string {
	switch d.Kind {
	case "initrd":
		return "引导件不配对：声明内核 " + d.NetbootVersion + "，但 initrd 内实际是 " + d.InitrdVersion +
			"，d-i 会报 No kernel modules were found；请换一对同版本的 linux + initrd.gz"
	case "tree":
		return "引导件不配对：netboot 内核 " + d.NetbootVersion + "，安装树里只有 " +
			strings.Join(d.TreeVersions, " / ") + " 的驱动模块；请换匹配版本的 netboot，或补齐安装树后再试"
	}
	return "引导件与安装树版本不配对，请改用同版本的内核/initrd"
}

// readMultipartFile 读取一个 multipart 文件域，超过 max 字节直接拒绝；
// 与服务层上限双保险，避免把异常大文件读进内存。
func readMultipartFile(c *gin.Context, field string, max int64) ([]byte, error) {
	f, _, err := c.Request.FormFile(field)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > max {
		return nil, fmt.Errorf("%s 超过上限", field)
	}
	if len(data) == 0 {
		return nil, fmt.Errorf("%s 为空", field)
	}
	return data, nil
}

func (a *App) handlePxeISOList(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	entries, err := a.pxe.ISOList()
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	items := pxeIsoItems(entries)
	a.fillISODetectedMeta(items)
	a.pxeFragment(c, "#pxe-iso", "pxe_iso.html", PxeIsoData{
		Base:  a.base("pxe"),
		Items: items,
	})
}

// POST /pxe/iso/delete —— 删除单个已导入 ISO 资源（清单条目 + 落盘文件）。
// name 为清单完整相对名（RelName），服务端一律经 DeleteISOResource 白名单校验，
// 绝不接受外部路径；失败用 pxe.AsCode 归一为固定 T-xx Toast（D-05：200 + Toast）。
func (a *App) handlePxeISODelete(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	name := strings.TrimSpace(c.Request.FormValue("name"))
	if name == "" {
		a.toastResponse(c, pxe.CodeManifest)
		return
	}
	if err := a.pxe.DeleteISOResource(name); err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	// 删除成功后用 ISOList 重算清单并整体替换 #pxe-iso（可立即重新导入）。
	entries, _ := a.pxe.ISOList()
	items := pxeIsoItems(entries)
	a.fillISODetectedMeta(items)
	a.pxeFragment(c, "#pxe-iso", "pxe_iso.html", PxeIsoData{
		Base:  a.base("pxe"),
		Items: items,
	})
}

// POST /pxe/iso/version —— 由介质列表「补版本」写入人工版本（必填兜底）。
// 参数：sha12 + version（Linux 版本记号）或 build（Windows build 号，如 17763 / 10.0.17763）。
// 只改 iso_meta 一行（source=manual）；非法输入走 T-104 / T-125，不改任何状态。
func (a *App) handlePxeISOVersion(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	sha12 := strings.TrimSpace(c.Request.FormValue("sha12"))
	if sha12 == "" {
		a.toastResponse(c, pxe.CodeManifest)
		return
	}
	// 只允许给真实存在的已导入介质补版本（不接受凭空 sha12）。
	entries, _ := a.pxe.ISOList()
	found := false
	for _, e := range entries {
		if e.Kind == "iso-image" && e.SHA12 == sha12 {
			found = true
			break
		}
	}
	if !found {
		a.toastResponse(c, pxe.CodeManifest)
		return
	}
	build := 0
	if raw := strings.TrimSpace(c.Request.FormValue("build")); raw != "" {
		b, ok := parseWinBuild(raw)
		if !ok || b <= 0 {
			a.toastResponse(c, pxe.CodeMediaVersionInvalid)
			return
		}
		build = b
	}
	row, err := a.pxe.SetManualISOMeta(sha12, build, c.Request.FormValue("version"))
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	items := pxeIsoItems(entries)
	a.fillISODetectedMeta(items)
	msg := "已补版本：" + row.Version
	if row.Display != "" && row.Build > 0 {
		msg = "已补版本：" + pxe.BuildLabel(int(row.Build))
	}
	a.pxeFragmentWithToast(c, "#pxe-iso", "pxe_iso.html", PxeIsoData{
		Base:  a.base("pxe"),
		Items: items,
	}, Text(msg))
}

// parseWinBuild 接受 build 号（17763）或完整版本（10.0.17763），非法返回 false。
func parseWinBuild(raw string) (int, bool) {
	raw = strings.TrimSpace(raw)
	if i := strings.LastIndex(raw, "."); i >= 0 {
		raw = raw[i+1:]
	}
	b, err := strconv.Atoi(raw)
	if err != nil || b <= 0 || b > 99999 {
		return 0, false
	}
	return b, true
}

// POST /pxe/iso/detect —— 对某份已导入介质重新做 OS 元数据检测（只读重算 + 覆盖一行）。
// sha12 只接受 12 位小写 hex；检测失败不改任何状态，整片刷新后按实际结果显示。
func (a *App) handlePxeISODetect(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	sha12 := strings.TrimSpace(c.Request.FormValue("sha12"))
	if sha12 == "" {
		a.toastResponse(c, pxe.CodeManifest)
		return
	}
	row, err := a.pxe.RedetectISOMeta(sha12)
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	entries, _ := a.pxe.ISOList()
	items := pxeIsoItems(entries)
	a.fillISODetectedMeta(items)
	msg := "检测完成：" + pxe.BuildLabel(int(row.Build))
	if row.Build > 0 {
		if row.Source == "filename-guess" {
			msg += "（来源：文件名推测，非 install.wim 实测）"
		}
	} else if row.Display != "" {
		// Linux：版本来自介质内的 treeinfo / os-release / .disk/info，没有 Windows build。
		msg = "检测完成：" + row.Display
		if row.Source == "filename-guess" {
			msg += "（来源：文件名推测，非介质内元数据实测）"
		}
	} else {
		msg = "未能检测到系统版本（Windows 介质内未找到 install.wim/boot.wim 的元数据，Linux 介质内未找到 .treeinfo / etc/os-release / .disk/info，也无法按文件名推断）"
	}
	a.pxeFragmentWithToast(c, "#pxe-iso", "pxe_iso.html", PxeIsoData{
		Base:  a.base("pxe"),
		Items: items,
	}, Text(msg))
}

// E-63 POST /assets/:id/pxe/boot-once —— 经 M2/M3 下发「下次 PXE 启动」（高危二次确认）。
func (a *App) handlePxeBootOnce(c *gin.Context) {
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
	// 前置校验：协议必须为 IPMI / Redfish；必须已配置凭据（web 层只读白名单视图）。
	if v.Protocol != "IPMI" && v.Protocol != "Redfish" {
		a.toastResponse(c, pxe.CodeBootLink)
		return
	}
	if !v.HasCredential {
		a.toastResponse(c, pxe.CodeBootLink)
		return
	}
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	if c.Request.FormValue("confirm") != "1" {
		a.pxeConfirm(c, id, "boot-once", "确认下发「下次 PXE 启动」",
			"该操作将改变目标服务器下次启动行为（一次性，不改持久启动顺序）。请确认目标资产的协议、凭据状态与 BMC 状态可用。",
			nil)
		return
	}
	br, err := a.pxe.SetBootPxeOnce(id, v.Protocol)
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	a.pxeBootSuccess(c, br)
}

// pxeBootSuccess 渲染 #pxe-tasks 片段 + OOB 清空对话框 + OK-PXE-07 / OK-PXE-08。
func (a *App) pxeBootSuccess(c *gin.Context, br pxe.BootResult) {
	tasks, _ := a.pxe.Tasks()
	data := PxeTasksData{
		Base:                 a.base("pxe"),
		Tasks:                pxeTaskItems(tasks),
		ProgressBoundaryHint: "本工具仅展示服务端可观测的引导阶段，不展示操作系统内部安装进度。",
	}
	body, ok := a.renderOr500(c, "pxe_tasks.html", data)
	if !ok {
		return
	}
	a.retarget(c, "#pxe-tasks", "outerHTML")
	body += dialogSlotClearHTML()
	// 双成功文案：下发指令 + 任务创建（脱敏，不回显 BMC 原文 / 资产名）。
	c.Header("HX-Trigger", ToastTriggerMulti([2]string{"success", Text("OK-PXE-07")}, [2]string{"success", Text("OK-PXE-08")}))
	a.html(c, http.StatusOK, body)
}

// E-64 POST /pxe/tasks —— 装机任务列表（轮询点查；空态返回片段而非 Toast）。
func (a *App) handlePxeTasks(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	tasks, err := a.pxe.Tasks()
	if err != nil {
		// 空态：返回片段而非 Toast，避免 5s 轮询弹窗（脱敏裁定）。
		a.pxeTasksFragment(c, nil)
		return
	}
	a.pxeTasksFragment(c, tasks)
}

// E-65 POST /pxe/tasks/status —— 装机任务状态/阶段进度（5s 轮询，空态返回片段而非 Toast）。
// 轮询返回完整列表刷新全部任务阶段；显式非法 task_id 不产生 Toast（脱敏裁定）。
func (a *App) handlePxeTaskStatus(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	tasks, err := a.pxe.Tasks()
	if err != nil {
		a.pxeTasksFragment(c, nil)
		return
	}
	a.pxeTasksFragment(c, tasks)
}

func (a *App) pxeTasksFragment(c *gin.Context, tasks []pxe.TaskView) {
	// 默认只显示活跃任务（单目标语义：列表里最多一条「还在推进」的任务）；
	// 已结束任务（完成/超时/取消/失败/被取代）默认隐藏，计数如实回显，
	// 「显示全部」由表单 show_all=1 切换，轮询时随隐藏域一起带回，状态不丢。
	showAll := strings.TrimSpace(c.Request.FormValue("show_all")) == "1"
	a.pxeFragment(c, "#pxe-tasks", "pxe_tasks.html", a.pxeTasksData(c, showAll))
}

// pxeTasksData 装出 ⑤ 任务与进度区的一份数据（轮询片段与首屏整页共用）。
func (a *App) pxeTasksData(c *gin.Context, showAll bool) PxeTasksData {
	tasks, err := a.pxe.Tasks()
	if err != nil {
		tasks = nil
	}
	shown, hidden := filterTaskItems(pxeTaskItems(tasks), showAll)
	return PxeTasksData{
		Base:                 a.base("pxe"),
		Tasks:                shown,
		ProgressBoundaryHint: "本工具仅展示服务端可观测的引导阶段，不展示操作系统内部安装进度。",
		ShowAll:              showAll,
		HiddenCount:          hidden,
	}
}

// filterTaskItems 按「显示全部」开关切分任务行：showAll=false 时只保留活跃任务，
// 返回的 hidden 是已结束（完成/超时/取消/失败/已取代）条数，供按钮文案如实回显。
// 只影响展示，不改变任何任务状态。
func filterTaskItems(items []PxeTaskItem, showAll bool) ([]PxeTaskItem, int) {
	shown := make([]PxeTaskItem, 0, len(items))
	hidden := 0
	for _, it := range items {
		if it.IsTerminal {
			hidden++
			if !showAll {
				continue
			}
		}
		shown = append(shown, it)
	}
	return shown, hidden
}

// E-66 POST /pxe/tasks/cancel —— 终止任务（手动提交，失败按 T-8x Toast）。
//
// 只有一个动作（与②准入清单解耦）：
//   - 终止任务 = 落「已取消」终态 + 删掉该台本次装机的产物（专用 chain / per-MAC
//     menu / answer）+ 归还地址租约；准入条目保留。
//   - 想把机器从准入里撤掉，走②准入清单的删除，不在这一页代做。
func (a *App) handlePxeTaskCancel(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	taskID := strings.TrimSpace(c.Request.FormValue("task_id"))
	if taskID == "" {
		a.toastResponse(c, pxe.CodeTaskNotFound)
		return
	}
	showAll := strings.TrimSpace(c.Request.FormValue("show_all")) == "1"
	if c.Request.FormValue("confirm") != "1" {
		fields := []ConfirmField{{Name: "task_id", Value: taskID}}
		if showAll {
			fields = append(fields, ConfirmField{Name: "show_all", Value: "1"})
		}
		a.pxeConfirm(c, 0, "task-settle", "确认终止这台机器的装机任务",
			"将把该任务标记为「已取消」，并删除这台机器本次装机的引导产物（专用引导链、菜单、应答文件）、归还它占用的地址。准入清单里的这一条会保留（要撤准入请到②准入清单删除）。如果它已经在安装中（已取走引导链/内核），本次安装不会被中止。",
			fields)
		return
	}
	if _, err := a.pxe.CancelTaskSettle(taskID); err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	tasks, _ := a.pxe.Tasks()
	// 取消结果沿用当前视图态（只看活跃 / 显示全部），避免取消后列表突然展开。
	shown, hidden := filterTaskItems(pxeTaskItems(tasks), showAll)
	a.pxeFragmentWithToast(c, "#pxe-tasks", "pxe_tasks.html", PxeTasksData{
		Base:                 a.base("pxe"),
		Tasks:                shown,
		ProgressBoundaryHint: "本工具仅展示服务端可观测的引导阶段，不展示操作系统内部安装进度。",
		ShowAll:              showAll,
		HiddenCount:          hidden,
	}, Text("OK-PXE-15"))
}

// POST /pxe/service/optin —— 运行期启用总闸（双闸之一，高危二次确认）。
// 模板自带 on 隐藏域，web 层不往 Fields 里塞 on；成功后复用 pxeActionSuccess
// 关闭确认框 + Toast(OK-PXE-12 / OK-PXE-13)。
func (a *App) handlePxeOptIn(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	on := strings.TrimSpace(c.Request.FormValue("on")) == "1"
	action := "optin-off"
	title := "确认关闭启用总闸"
	summary := "关闭启用总闸会立即停止 DHCP / TFTP / HTTP 监听，进行中的引导任务将中断。"
	if on {
		action = "optin-on"
		title = "确认开启启用总闸"
		summary = "开启启用总闸将允许装机服务监听 DHCP / TFTP / HTTP 等高危端口，请确认网络暴露面后再执行。"
	}
	if c.Request.FormValue("confirm") != "1" {
		a.pxeConfirm(c, 0, action, title, summary, nil)
		return
	}
	st, err := a.pxe.SetOptIn(on, pxe.ConfirmEnable)
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	code := "OK-PXE-13"
	if on {
		code = "OK-PXE-12"
	}
	a.pxeActionSuccess(c, "#pxe-service", "pxe_service.html", a.pxeServiceDataWithDiag(st, ""), Text(code))
}
