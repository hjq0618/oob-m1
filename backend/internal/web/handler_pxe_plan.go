package web

// handler_pxe_plan.go —— 阶段 3 ③ 装机计划：按台备料并建任务（唯一不碰 BMC 的装机动作）。
//
// 口径（用户拍板）：
//   - 方案来自装机模板里 kind=batch 的那批，② 里逐台选定，这里只读不写；
//   - 备料 = 按该台 MAC 生成 menu / answer / boot 三件套并登记任务，不调 BMC、不重启；
//   - 未选方案的机器不允许备料（计划里标红），已锁定的机器也不允许重复备料；
//   - 已存在旧任务的机器直接新建任务，旧任务由既有 D5 语义标记「已取代」，不做额外确认。

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/pxe"
)

// planPrepareInput 按 ③ 的方案与 ② 的准入事实装出 PrepareInstall 需要的输入。
// 返回非空错误码时调用方直接回文案，不落任何产物。
func (a *App) planPrepareInput(planID int64, t pxe.BootTarget) (pxe.InstallInput, string) {
	if planID <= 0 {
		return pxe.InstallInput{}, pxe.CodeConfig
	}
	if a.templates == nil {
		return pxe.InstallInput{}, pxe.CodeGeneric
	}
	row, err := a.templates.Get(planID)
	if err != nil || row.Kind != "batch" {
		return pxe.InstallInput{}, "T-12"
	}
	fields := map[string]string{}
	var winDrivers winDriverPlan
	body := strings.TrimSpace(row.Body)
	if body != "" {
		var refs map[string]json.RawMessage
		if json.Unmarshal([]byte(body), &refs) != nil {
			return pxe.InstallInput{}, pxe.CodeConfig
		}
		winDrivers = batchWinDrivers(refs)
		for _, f := range batchScalarFields {
			if v, ok := refs[f]; ok {
				var s string
				if json.Unmarshal(v, &s) != nil {
					s = strings.TrimSpace(string(v))
				}
				if f == "iso_sha12" && !validISOSha12(strings.TrimSpace(s)) {
					continue
				}
				fields[f] = strings.TrimSpace(s)
			}
		}
		for _, s := range installTemplateSpecs {
			v, ok := refs[s.field]
			if !ok {
				continue
			}
			var str string
			if json.Unmarshal(v, &str) != nil {
				str = strings.TrimSpace(string(v))
			}
			id, perr := strconv.ParseInt(strings.TrimSpace(str), 10, 64)
			if perr != nil || id < 1 {
				continue
			}
			tpl, gerr := a.templates.Get(id)
			if gerr != nil || tpl.Kind != s.kind {
				return pxe.InstallInput{}, "T-12"
			}
			switch s.kind {
			case "iso":
				if !parseISOTemplate(tpl.Body, fields) {
					return pxe.InstallInput{}, pxe.CodeConfig
				}
			case "answer":
				// 纯文本应答模板的 body 是 {__fmt:"raw", answer_format, text} 信封，
				// 格式（kickstart / preseed）随模板走，由这里解包后带进备料；
				// 结构化 body（__fmt:"profile"）与历史裸文本原样透传，零回归。
				fields["answer_body"], fields["answer_format"] = unwrapRawAnswerBody(tpl.Body)
			case "ipxe":
				ipxeBody, targetOS := parseIpxeTemplate(tpl.Body)
				fields["ipxe_body"], fields["ipxe_target_os"] = ipxeBody, targetOS
			}
		}
	}
	cfg, cerr := a.pxe.Config()
	if cerr != nil {
		return pxe.InstallInput{}, pxe.AsCode(cerr)
	}
	// 监听地址没配好时备料一定失败（应答/引导链里的 server 地址就是它）。
	// 提前拦成 T-112，比让下层报笼统的「配置非法」更能指路。
	if b := strings.TrimSpace(cfg.Bind); b == "" || b == "0.0.0.0" {
		return pxe.InstallInput{}, pxe.CodePoolUnset
	}
	ostype := fields["os_type"]
	targetOS := fields["target_os"]
	if targetOS == "" {
		targetOS = ostype
	}
	return pxe.InstallInput{
		OSType:        ostype,
		TargetOS:      targetOS,
		ISOSha12:      fields["iso_sha12"],
		MAC:           t.MAC,
		TargetIP:      t.IP,
		Gateway:       t.Gateway,
		Netmask:       t.Netmask,
		Hostname:      t.Hostname,
		AssetID:       t.AssetID,
		AssetProtocol: t.Protocol,
		AnswerBody:    fields["answer_body"],
		// 纯文本应答格式（kickstart / preseed）随模板一起进备料；结构化 profile
		// 的格式由 pxe 层按 body 自行判定，这里留空即可（空值在老链路口径下为 kickstart）。
		Template:       fields["answer_format"],
		IpxeBody:       fields["ipxe_body"],
		IpxeTargetOS:   fields["ipxe_target_os"],
		WinDrivers:     winDrivers.Names,
		WinDriversMode: winDrivers.Mode,
		DHCPMode:       cfg.DHCPMode,
	}, ""
}

// prepareOne 为一个准入目标备料并登记任务；返回 (任务ID, 错误码, 计划告警)。
// 告警是「注入摘要 / 介质提示」这类只告知不改行为的信息，由调用方决定怎么透出。
func (a *App) prepareOne(t pxe.BootTarget) (string, string, []string) {
	in, code := a.planPrepareInput(t.PlanID, t)
	if code != "" {
		return "", code, nil
	}
	plan, perr := a.pxe.PrepareInstall(in)
	if perr != nil {
		return "", pxe.AsCode(perr), nil
	}
	return a.pxe.RegisterInstallTaskFor(macHexOf(t.MAC), t.IP, t.AssetID, t.Protocol), "", plan.Warnings
}

// handlePxePlanPrepare 是 POST /pxe/admission/prepare：
// 表单带一个或多个 mac，逐台备料（只生成产物 + 建任务，不碰 BMC）。
func (a *App) handlePxePlanPrepare(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	// 控制器里直接读 PostForm 而不经 FormValue 时必须先解析，否则表单字段恒为空。
	_ = c.Request.ParseForm()
	macs := c.Request.PostForm["mac"]
	if len(macs) == 0 {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	targets := map[string]pxe.BootTarget{}
	for _, t := range a.pxe.ListBootTargets() {
		targets[macHexOf(t.MAC)] = t
	}

	type failure struct {
		MAC  string `json:"mac"`
		Code string `json:"code"`
		Text string `json:"text"`
	}
	prepared := 0
	skipped := 0
	// warnings 汇总本次备料的计划告警（含驱动注入摘要），供页面在结果里展示。
	var planWarnings []string
	failures := make([]failure, 0, 4)
	for _, raw := range macs {
		mac := macHexOf(raw)
		t, ok := targets[mac]
		if !ok {
			failures = append(failures, failure{MAC: mac, Code: pxe.CodeAdmissionNotFound, Text: Text(pxe.CodeAdmissionNotFound)})
			continue
		}
		if t.PlanID <= 0 {
			failures = append(failures, failure{MAC: mac, Code: pxe.CodeConfig, Text: "这台还没选装机方案：请先在 ② 里为它选一个方案再备料"})
			continue
		}
		if a.pxe.AdmissionLocked(mac) {
			skipped++
			continue
		}
		if _, code, warns := a.prepareOne(t); code != "" {
			failures = append(failures, failure{MAC: mac, Code: code, Text: Text(code)})
			continue
		} else {
			planWarnings = append(planWarnings, warns...)
		}
		prepared++
	}

	text := "备料完成：已为 " + strconv.Itoa(prepared) + " 台生成引导产物并登记任务（未触碰 BMC）。"
	if skipped > 0 {
		text += " " + strconv.Itoa(skipped) + " 台已下发过计划（已锁定），已跳过。"
	}
	if len(failures) > 0 {
		text += " " + strconv.Itoa(len(failures)) + " 台失败，原因见下。"
	}
	c.JSON(http.StatusOK, gin.H{
		"ok": prepared > 0, "prepared": prepared, "skipped": skipped,
		"failures": failures, "text": text,
		// warnings 是本次备料的计划告警（驱动注入摘要、介质提示等），只读展示不改行为。
		"warnings": planWarnings,
	})
}

// planPreflight 只读检查方案的模板引用是否齐备，给 ③ 的「预检」列用：
// 不生成产物、不碰 BMC，只看引用的 ISO / 应答模板是否还在库里（iPXE 菜单可选）。
// 返回 (标签, 样式类)：✅可装 / ⚠缺ISO / ⚠缺应答 / ⚠方案不存在。
func (a *App) planPreflight(planID int64) (string, string) {
	if planID <= 0 {
		return "未选方案", "warn"
	}
	if a.templates == nil {
		return "⚠无法预检", "warn"
	}
	row, err := a.templates.Get(planID)
	if err != nil || row.Kind != "batch" {
		return "⚠方案不存在", "warn"
	}
	refs := map[string]int64{}
	var body map[string]json.RawMessage
	if strings.TrimSpace(row.Body) != "" && json.Unmarshal([]byte(row.Body), &body) == nil {
		for _, s := range installTemplateSpecs {
			v, ok := body[s.field]
			if !ok {
				continue
			}
			if id, perr := strconv.ParseInt(normalizePlanRefID(v), 10, 64); perr == nil && id > 0 {
				refs[s.field] = id
			}
		}
	}
	// 硬性引用只剩「装什么介质」与「怎么装」；引导镜像与菜单都有内置默认：
	// 引导二进制由 pxe 层按架构从随包 gpl-assets 挑，菜单由内置 ipxe 模板生成，
	// 二者缺省即走内置，因此不再有「⚠缺引导镜像」这类误报。
	need := []struct{ field, kind, miss string }{
		{"iso_id", "iso", "⚠缺ISO"},
		{"answer_id", "answer", "⚠缺应答"},
	}
	for _, n := range need {
		id := refs[n.field]
		if id <= 0 {
			return n.miss, "warn"
		}
		tpl, gerr := a.templates.Get(id)
		if gerr != nil || tpl.Kind != n.kind {
			return n.miss, "warn"
		}
	}
	return "✅可装", "ok"
}

// pxePlanView 装配 ③ 装机计划区：每台带方案名、状态与可备料判断。
func (a *App) pxePlanView() PxePlanView {
	v := PxePlanView{}
	if a.pxe == nil {
		v.Disabled = true
		return v
	}
	nameOf := map[int64]string{}
	if a.templates != nil {
		if rows, err := a.templates.List("batch"); err == nil {
			for _, r := range rows {
				nameOf[r.ID] = r.Name
			}
		}
	}
	for _, t := range a.pxe.ListBootTargets() {
		// ③ 只列「已加入装机计划」（plan_id>0）的机器 —— 与线框图"待装 N 台（来自②已加入）"一致。
		// 不这么做的话，② 里还没选方案的准入行也会出现在 ③，"移除选中/清空计划"看起来就像没生效。
		if t.PlanID == 0 {
			continue
		}
		mac := macHexOf(t.MAC)
		row := PxePlanRowView{
			MAC: t.MAC, MACHex: mac, IP: t.IP, Hostname: t.Hostname,
			AssetID: t.AssetID, PlanID: t.PlanID, PlanName: nameOf[t.PlanID],
			Locked: a.pxe.AdmissionLocked(mac), Consumed: t.Consumed,
		}
		switch {
		case row.PlanID <= 0:
			row.State, row.StateClass = "未选方案", "warn"
		case row.Locked:
			row.State, row.StateClass = "已下发（任务在跑）", "ok"
		case row.Consumed:
			row.State, row.StateClass = "已消费（装过一次）", "muted"
		default:
			row.State, row.StateClass = "可备料", "ready"
		}
		row.CanPrepare = row.PlanID > 0 && !row.Locked
		row.Preflight, row.PreflightClass = a.planPreflight(row.PlanID)
		v.Rows = append(v.Rows, row)
		if row.CanPrepare {
			v.Ready++
		}
		if row.PlanID > 0 && !row.Locked {
			v.Pending++
		}
	}
	return v
}
