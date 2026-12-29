package web

// handler_pxe_boot.go —— 阶段 3 ④ 启动目标机（整条装机链里唯一调 BMC 的地方）。
//
// 口径（用户拍板）：
//   - 只有「已备料（任务已建）」的机器才允许下发，避免对着还没产物的机器乱重启；
//   - 有 BMC 且凭据可用：SetBootPxeOnce 设下次 PXE 启动 + 电源 cycle，判据是本次请求的
//     返回，不看历史 —— 结果为「已响应」/「未响应」；
//   - 无 BMC / 无凭据（如虚拟机）：不调任何 BMC，状态落「手动」，提示人工设网络启动；
//   - 响应状态只保留本次及之后的请求，按 MAC 记录在进程内（重启即清空），
//     绝不用历史请求冒充「已响应」。

import (
	"net/http"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/pxe"
)

// bootRespEntry 是每台目标机最近一次「启动目标机」的请求结果。
type bootRespEntry struct {
	Status string
	Detail string
	At     time.Time
}

// bootRespStore 是进程内的响应状态表（key = 12 位 hex MAC）。
type bootRespStore struct {
	mu sync.Mutex
	m  map[string]bootRespEntry
}

var appBootResp = &bootRespStore{}

func (s *bootRespStore) set(mac, status, detail string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]bootRespEntry{}
	}
	s.m[mac] = bootRespEntry{Status: status, Detail: detail, At: time.Now()}
}

func (s *bootRespStore) get(mac string) (bootRespEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[mac]
	return e, ok
}

func (s *bootRespStore) del(mac string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, mac)
}

// ---- 真实状态探测（④「刷新真实状态」）----

// bootProbeEntry 是某台目标机最近一次「读 BMC 真实状态」的结果。
// 与 bootRespEntry 的区别：那是"我们发的请求结果"，这是"BMC 现在是什么样"。
type bootProbeEntry struct {
	Power  string // 开(On) / 关(Off) / 未读取
	Boot   string // PXE(Once) / 硬盘(None) / 未读取
	Detail string // 读不到时的原因（脱敏）
	At     time.Time
}

type bootProbeStore struct {
	mu sync.Mutex
	m  map[string]bootProbeEntry
}

var appBootProbe = &bootProbeStore{}

func (s *bootProbeStore) set(mac string, e bootProbeEntry) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.m == nil {
		s.m = map[string]bootProbeEntry{}
	}
	if e.At.IsZero() {
		e.At = time.Now()
	}
	s.m[mac] = e
}

func (s *bootProbeStore) get(mac string) (bootProbeEntry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	e, ok := s.m[mac]
	return e, ok
}

func (s *bootProbeStore) del(mac string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.m, mac)
}

func powerTextOf(v string) string {
	switch v {
	case "On":
		return "开(On)"
	case "Off":
		return "关(Off)"
	case "PoweringOn", "PoweringOff":
		return "过渡中"
	}
	return "未读取"
}

func bootTextOf(enabled, target, mode string) string {
	tgt := target
	switch target {
	case "Pxe":
		tgt = "PXE"
	case "Hdd", "None":
		tgt = "硬盘"
	case "Cd":
		tgt = "光驱"
	case "Usb":
		tgt = "USB"
	case "":
		tgt = "未读取"
	}
	if enabled == "" && target == "" {
		return "未读取"
	}
	txt := tgt
	if enabled != "" {
		txt += "(" + enabled + ")"
	}
	if mode != "" {
		txt += " " + mode
	}
	return txt
}

// probeTarget 读一台的 BMC 真实状态（只读，不发任何设置类请求）。
func (a *App) probeTarget(assetID int64, protocolHint string) bootProbeEntry {
	if assetID <= 0 {
		return bootProbeEntry{Power: "未读取", Boot: "未读取", Detail: "该台没有关联资产，无法读取 BMC 状态"}
	}
	protocol := protocolHint
	if a.svc != nil {
		if v, found, err := a.svc.Get(assetID); err == nil && found {
			if !v.HasCredential {
				return bootProbeEntry{Power: "未读取", Boot: "未读取", Detail: "该资产未配置 BMC 凭据，读不回状态"}
			}
			protocol = v.Protocol
		}
	}
	if protocol != "Redfish" {
		// IPMI 协议标准里能查机箱电源状态，但当前 IPMI 客户端只实现了控制类命令，
		// 没有查询命令；这里如实说"读不回"，不拿控制结果充当状态。
		return bootProbeEntry{Power: "未读取", Boot: "未读取", Detail: "IPMI 资产暂不支持读回电源/启动项（请到 BMC 页面确认）"}
	}
	if a.redfish == nil {
		return bootProbeEntry{Power: "未读取", Boot: "未读取", Detail: "Redfish 客户端未装配"}
	}
	res, err := a.redfish.BootState(assetID)
	if err != nil || res.Status != "ok" {
		detail := res.Detail
		if detail == "" {
			detail = Text(pxe.AsCode(err))
		}
		return bootProbeEntry{Power: "未读取", Boot: "未读取", Detail: detail}
	}
	return bootProbeEntry{
		Power: powerTextOf(res.PowerState),
		Boot:  bootTextOf(res.BootEnabled, res.BootTarget, res.BootMode),
	}
}

// POST /pxe/admission/probe —— ④「刷新真实状态」：只读 BMC，把电源与启动项的真实值记进进程内。
// 不传 mac 时对 ④ 当前全部行（即已加入计划的机器）逐个读。
func (a *App) handlePxeAdmissionProbe(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	_ = c.Request.ParseForm()
	macs := c.Request.PostForm["mac"]
	if len(macs) == 0 {
		for _, t := range a.pxe.ListBootTargets() {
			if t.PlanID > 0 {
				macs = append(macs, t.MAC)
			}
		}
	}
	if len(macs) == 0 {
		c.JSON(http.StatusOK, gin.H{"ok": false, "text": "④ 当前没有可读取的目标机（先在 ③ 选好方案）。"})
		return
	}
	targets := map[string]pxe.BootTarget{}
	for _, t := range a.pxe.ListBootTargets() {
		targets[macHexOf(t.MAC)] = t
	}
	// 并发上限 4：BMC 普遍慢，串行会让页面等太久，全并发又容易把老 BMC 打挂。
	limit := make(chan struct{}, 4)
	var wg sync.WaitGroup
	var mu sync.Mutex
	read, unread := 0, 0
	items := make([]gin.H, 0, len(macs))
	for _, raw := range macs {
		mac := macHexOf(raw)
		t, ok := targets[mac]
		if !ok {
			unread++
			items = append(items, gin.H{"mac": mac, "power": "未读取", "boot": "未读取", "detail": "不在准入清单"})
			continue
		}
		wg.Add(1)
		go func(mac string, t pxe.BootTarget) {
			defer wg.Done()
			limit <- struct{}{}
			defer func() { <-limit }()
			e := a.probeTarget(t.AssetID, t.Protocol)
			appBootProbe.set(mac, e)
			mu.Lock()
			defer mu.Unlock()
			if e.Power == "未读取" && e.Boot == "未读取" {
				unread++
			} else {
				read++
			}
			items = append(items, gin.H{"mac": mac, "power": e.Power, "boot": e.Boot, "detail": e.Detail})
		}(mac, t)
	}
	wg.Wait()
	text := "真实状态已刷新：读回 " + itoaSmall(read) + " 台"
	if unread > 0 {
		text += "，" + itoaSmall(unread) + " 台读不回（无 BMC / 非 Redfish / 读取失败）"
	}
	text += "。只读操作，未改动任何设置。"
	c.JSON(http.StatusOK, gin.H{"ok": true, "read": read, "unread": unread, "items": items, "text": text})
}

// bootTargetNow 对一台已备料的目标执行「下发下次 PXE 启动 + 重启」，
// 返回响应状态（已响应 / 未响应 / 手动）与说明；不写响应状态表，由调用方决定。
func (a *App) bootTargetNow(t pxe.BootTarget) (string, string) {
	const manualHint = "该资产无 BMC 或无可用凭据：请于固件设为网络启动后手动重启，工具不会替它放电"
	if t.AssetID <= 0 {
		return "手动", manualHint
	}
	v, found, gerr := a.svc.Get(t.AssetID)
	if gerr != nil || !found || !v.HasCredential ||
		(v.Protocol != "IPMI" && v.Protocol != "Redfish") {
		return "手动", manualHint
	}
	br, berr := a.pxe.SetBootPxeOnce(t.AssetID, v.Protocol)
	if berr != nil || br.Status != "ok" {
		code := pxe.AsCode(berr)
		return "未响应", Text(code)
	}
	// 启动覆盖已生效才重启；这一步失败也按「未响应」如实记，不宣称已进入 PXE。
	switch v.Protocol {
	case "Redfish":
		if a.redfish != nil {
			if pr, perr := a.redfish.Power(t.AssetID, "cycle"); perr == nil && pr.Status == "ok" {
				return "已响应", "已下发下次 PXE 启动并触发重启"
			}
		}
	case "IPMI":
		if a.ipmi != nil {
			if pr, perr := a.ipmi.Power(t.AssetID, "cycle"); perr == nil && pr.Status == "ok" {
				return "已响应", "已下发下次 PXE 启动并触发重启"
			}
		}
	}
	return "未响应", "启动项已写入，但电源重启失败：请到 BMC 手动重启"
}

// powerAction 是 ④ 的三个分步动作（不合并成一个大按钮，便于现场判断卡在哪一步）：
//   - boot-item：只写「下次 PXE 启动」，不重启（适合机器已经开着、只等下次重启进 PXE）；
//   - on     ：只上电（适合已确认启动项写好的机器）；
//   - cycle  ：写启动项 + 重启（与一键下发等价）。
//
// 三者都遵守「无 BMC / 无凭据只提示手动、不放电」的口径。
func (a *App) powerAction(t pxe.BootTarget, op string) (string, string) {
	const manualHint = "该资产无 BMC 或无可用凭据：请在固件里选网络启动后手动开机，工具不会替它放电"
	if t.AssetID <= 0 {
		return "手动", manualHint
	}
	v, found, gerr := a.svc.Get(t.AssetID)
	if gerr != nil || !found || !v.HasCredential ||
		(v.Protocol != "IPMI" && v.Protocol != "Redfish") {
		return "手动", manualHint
	}
	if op == "on" {
		switch v.Protocol {
		case "Redfish":
			if a.redfish != nil {
				if pr, perr := a.redfish.Power(t.AssetID, "on"); perr == nil && pr.Status == "ok" {
					return "已响应", "已上电（未改启动项）"
				}
			}
		case "IPMI":
			if a.ipmi != nil {
				if pr, perr := a.ipmi.Power(t.AssetID, "on"); perr == nil && pr.Status == "ok" {
					return "已响应", "已上电（未改启动项）"
				}
			}
		}
		return "未响应", "上电失败：请到 BMC 手动开机"
	}
	br, berr := a.pxe.SetBootPxeOnce(t.AssetID, v.Protocol)
	if berr != nil || br.Status != "ok" {
		return "未响应", Text(pxe.AsCode(berr))
	}
	if op == "boot-item" {
		return "已响应", "已设为下次 PXE 启动（未重启）"
	}
	return a.bootTargetNow(t)
}

// POST /pxe/admission/power —— ④ 的分步动作：op=boot-item / on / cycle，mac 可为多值。
func (a *App) handlePxeAdmissionPower(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	op := c.Request.FormValue("op")
	switch op {
	case "boot-item", "on", "cycle":
	default:
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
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
	done, manual, failed := 0, 0, 0
	failures := make([]gin.H, 0, 4)
	for _, raw := range macs {
		mac := macHexOf(raw)
		t, ok := targets[mac]
		if !ok {
			failed++
			failures = append(failures, gin.H{"mac": mac, "text": Text(pxe.CodeAdmissionNotFound)})
			continue
		}
		if !a.pxe.AdmissionLocked(mac) {
			failed++
			failures = append(failures, gin.H{"mac": mac, "text": "这台还没备料：请先在 ③ 为它备料并建任务"})
			continue
		}
		status, detail := a.powerAction(t, op)
		appBootResp.set(mac, status, detail)
		if status == "手动" {
			manual++
			continue
		}
		if status == "已响应" {
			done++
			continue
		}
		failed++
		failures = append(failures, gin.H{"mac": mac, "text": detail})
	}
	text := "已执行：" + itoaSmall(done) + " 台成功"
	if manual > 0 {
		text += "，" + itoaSmall(manual) + " 台需手动"
	}
	if failed > 0 {
		text += "，" + itoaSmall(failed) + " 台失败"
	}
	text += "。"
	c.JSON(http.StatusOK, gin.H{"ok": done > 0 || manual > 0, "done": done, "manual": manual, "failed": failed, "failures": failures, "text": text})
}

// bootTarget 执行下发并把结果记进 ④ 的响应状态表。
func (a *App) bootTarget(mac string, t pxe.BootTarget) (string, string) {
	status, detail := a.bootTargetNow(t)
	appBootResp.set(mac, status, detail)
	return status, detail
}

// handlePxeBootTargets 是 POST /pxe/admission/boot：
// 表单带一个或多个 mac，逐台下发「下次 PXE 启动」并按结果记录响应状态。
func (a *App) handlePxeBootTargets(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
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
	responded, unresponded, manual := 0, 0, 0
	failures := make([]failure, 0, 4)

	for _, raw := range macs {
		mac := macHexOf(raw)
		t, ok := targets[mac]
		if !ok {
			failures = append(failures, failure{MAC: mac, Code: pxe.CodeAdmissionNotFound, Text: Text(pxe.CodeAdmissionNotFound)})
			continue
		}
		// ④ 的前置条件是 ③ 已建任务；没任务就下发等于让机器空转一圈。
		if !a.pxe.AdmissionLocked(mac) {
			failures = append(failures, failure{MAC: mac, Code: pxe.CodeConfig, Text: "这台还没备料：请先在 ③ 为它备料并建任务，再下发启动项"})
			continue
		}

		status, detail := a.bootTarget(mac, t)
		switch status {
		case "已响应":
			responded++
		case "手动":
			manual++
		default:
			unresponded++
			failures = append(failures, failure{MAC: mac, Code: pxe.CodeGeneric, Text: detail})
		}
	}

	text := "启动项下发完成：已响应 " + itoaSmall(responded) + " 台"
	if unresponded > 0 {
		text += "，未响应 " + itoaSmall(unresponded) + " 台"
	}
	if manual > 0 {
		text += "，" + itoaSmall(manual) + " 台需手动启动"
	}
	if len(failures) > 0 {
		text += "，" + itoaSmall(len(failures)) + " 台被拒"
	}
	text += "。"
	c.JSON(http.StatusOK, gin.H{
		"ok": responded > 0 || manual > 0, "responded": responded,
		"unresponded": unresponded, "manual": manual,
		"failures": failures, "text": text,
	})
}

// pxeBootView 装配 ④ 启动目标机区：每台的 BMC 可用性与最近一次响应状态。
func (a *App) pxeBootView() PxeBootView {
	v := PxeBootView{}
	if a.pxe == nil {
		v.Disabled = true
		return v
	}
	planName := map[int64]string{}
	if a.templates != nil {
		if rows, err := a.templates.List("batch"); err == nil {
			for _, r := range rows {
				planName[r.ID] = r.Name
			}
		}
	}
	for _, t := range a.pxe.ListBootTargets() {
		// ④ 只列「已进入装机计划」的机器：② 里没加入计划（plan_id=0）的准入行不在这里出现，
		// 所以在 ③ 移除选中 / 清空计划后，④ 会一起消失（关闭工具时两者同时被清空）。
		if t.PlanID == 0 {
			continue
		}
		mac := macHexOf(t.MAC)
		row := PxeBootRowView{
			MAC: t.MAC, MACHex: mac, IP: t.IP, AssetID: t.AssetID,
			Hostname: t.Hostname, PlanName: planName[t.PlanID],
			Prepared: a.pxe.AdmissionLocked(mac),
		}
		// BMC 可用性只看资产与凭据是否存在，不在这里拨号（真正的调用只发生在「下发」时）。
		row.HasBMC = a.assetHasBMC(t.AssetID)
		row.ModeText = "手动"
		if row.HasBMC {
			row.ModeText = "自动(BMC)"
		}
		row.BootItem = "未设置"
		row.PowerText = "未上电"
		if row.Prepared {
			row.BootItem = "已就绪"
			row.PowerText = "待手动"
			if row.HasBMC {
				row.PowerText = "待下发"
			}
		}
		row.CanBoot = row.Prepared
		row.Status, row.StatusClass = "尚未下发", "muted"
		if e, ok := appBootResp.get(mac); ok {
			row.Status = e.Status
			switch e.Status {
			case "已响应":
				row.StatusClass = "ok"
				row.PowerText = "已上电"
			case "未响应":
				row.StatusClass = "warn"
				row.PowerText = "未上电"
			default:
				row.StatusClass = "muted"
				row.PowerText = "待手动"
			}
			row.Detail = e.Detail
		}
		// 真实状态（若已点过「刷新真实状态」）：覆盖派生值展示，并把时间一起带上。
		if e, ok := appBootProbe.get(mac); ok {
			row.ProbePower = e.Power
			row.ProbeBoot = e.Boot
			row.ProbeDetail = e.Detail
			row.ProbeAt = e.At.Format("15:04:05")
		}
		v.Rows = append(v.Rows, row)
	}
	return v
}

// assetHasBMC 报告该资产是否存在且有 BMC 凭据（决定 ④ 的「自动(BMC)」是否可用）。
func (a *App) assetHasBMC(assetID int64) bool {
	if assetID <= 0 || a.svc == nil {
		return false
	}
	v, found, err := a.svc.Get(assetID)
	if err != nil || !found || !v.HasCredential {
		return false
	}
	return v.Protocol == "IPMI" || v.Protocol == "Redfish"
}

func itoaSmall(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [8]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
