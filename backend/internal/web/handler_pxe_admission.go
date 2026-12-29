package web

// handler_pxe_admission.go —— 阶段 3 ② 准入清单的表现层。
//
// 口径：
//   - 准入只由这四个端点增删改；③ 选方案只记 plan_id；④/⑤ 一律不动准入。
//   - 图标：锁（有在跑任务 → 不可改删）、已消费、产物是否就绪由页面按需展示。
//   - 校验 / 容量 / 锁定失败的文案走 texts.go 的 T-108~T-111 固定文案（200 + Toast）。
//   - 删除是高危动作：首次不带 confirm=1 只回确认对话框，确认后才结算。

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/pxe"
)

// AdmissionRow 是 ② 列表的一行（只读投影，无凭据）。
type AdmissionRow struct {
	MAC       string `json:"mac"`     // 冒号分隔展示形态
	MACHex    string `json:"mac_hex"` // 12 位 hex（写操作主键）
	IP        string `json:"ip"`      // 空表示尚未分配（正常不会出现）
	Netmask   string `json:"netmask"`
	Gateway   string `json:"gateway"`
	Hostname  string `json:"hostname"`
	AssetID   int64  `json:"asset_id"`
	Protocol  string `json:"protocol"`
	PlanID    int64  `json:"plan_id"`
	OSType    string `json:"os_type"`
	OSVersion string `json:"os_version"`
	Once      bool   `json:"once"`
	Consumed  bool   `json:"consumed"`
	Locked    bool   `json:"locked"` // 已下发（有在跑任务）：不可改 / 不可删
	ChainName string `json:"chain_name"`
}

func admissionRowOf(p pxeOps, t pxe.BootTarget) AdmissionRow {
	return AdmissionRow{
		MAC:       t.MAC,
		MACHex:    macHexOf(t.MAC),
		IP:        t.IP,
		Netmask:   t.Netmask,
		Gateway:   t.Gateway,
		Hostname:  t.Hostname,
		AssetID:   t.AssetID,
		Protocol:  t.Protocol,
		PlanID:    t.PlanID,
		OSType:    t.OSType,
		OSVersion: t.OSVersion,
		Once:      t.Once,
		Consumed:  t.Consumed,
		Locked:    p.AdmissionLocked(macHexOf(t.MAC)),
		ChainName: t.ChainName,
	}
}

// admissionInputFrom 读取 ② 表单字段（字段名与页面一致）。
func admissionInputFrom(c *gin.Context) pxe.AdmissionInput {
	assetID, _ := strconv.ParseInt(strings.TrimSpace(c.Request.FormValue("asset_id")), 10, 64)
	return pxe.AdmissionInput{
		MAC:         strings.TrimSpace(c.Request.FormValue("mac")),
		IP:          strings.TrimSpace(c.Request.FormValue("ip")),
		Hostname:    strings.TrimSpace(c.Request.FormValue("hostname")),
		AssetID:     assetID,
		Protocol:    strings.TrimSpace(c.Request.FormValue("protocol")),
		Netmask:     strings.TrimSpace(c.Request.FormValue("netmask")),
		Gateway:     strings.TrimSpace(c.Request.FormValue("gateway")),
		OSHint:      strings.TrimSpace(c.Request.FormValue("os_type")),
		VersionHint: strings.TrimSpace(c.Request.FormValue("os_version")),
	}
}

// pxeAdmissionView 装配 ② 准入清单区的首屏数据（服务端渲染，写后由前端整页刷新）。
func (a *App) pxeAdmissionView() PxeAdmissionView {
	v := PxeAdmissionView{}
	if a.pxe == nil {
		v.Limit = pxe.MaxAdmissionTargets()
		v.Disabled = true
		return v
	}
	used, limit := a.pxe.AdmissionCount()
	v.Used, v.Limit = used, limit
	if pu, pt := a.pxe.PoolUsage(); pt > 0 {
		v.PoolFree = pt - pu
	}
	if a.templates != nil {
		if rows, err := a.templates.List("batch"); err == nil {
			for _, r := range rows {
				v.Plans = append(v.Plans, PxePlanOption{ID: r.ID, Name: r.Name})
			}
		}
	}
	nameOf := make(map[int64]string, len(v.Plans))
	for _, p := range v.Plans {
		nameOf[p.ID] = p.Name
	}
	for _, t := range a.pxe.ListBootTargets() {
		row := admissionRowOf(a.pxe, t)
		v.Rows = append(v.Rows, PxeAdmissionRowView{
			MAC: row.MAC, MACHex: row.MACHex, IP: row.IP, Netmask: row.Netmask,
			Gateway: row.Gateway, Hostname: row.Hostname, AssetID: row.AssetID,
			PlanID: row.PlanID, PlanName: nameOf[row.PlanID], Protocol: row.Protocol,
			Consumed: row.Consumed, Locked: row.Locked, Joined: row.PlanID > 0,
		})
	}
	return v
}

// POST /pxe/admission/upsert —— ② 新增或覆盖一台准入（同 MAC 幂等）。
func (a *App) handlePxeAdmissionUpsert(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	in := admissionInputFrom(c)
	if in.MAC == "" {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	t, err := a.pxe.UpsertAdmission(in)
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "row": admissionRowOf(a.pxe, t), "text": Text("OK-PXE-16")})
}

// POST /pxe/admission/update —— ② 修改一台准入（MAC 不可改；IP 留空沿用原值）。
func (a *App) handlePxeAdmissionUpdate(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	in := admissionInputFrom(c)
	if in.MAC == "" {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	t, err := a.pxe.ModifyAdmission(in)
	if err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "row": admissionRowOf(a.pxe, t), "text": Text("OK-PXE-16")})
}

// POST /pxe/admission/delete —— ② 删除（撤准入 + 清产物 + 还地址 + 终止任务）。
// 二次确认由页面侧（pxe_admission.js 的 #dialog-slot 面板）负责，这里做服务端兜底：
// 不带 confirm=1 一律拒绝，避免任何只发裸 POST 的路径绕过确认。
func (a *App) handlePxeAdmissionDelete(c *gin.Context) {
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
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	if err := a.pxe.DeleteAdmission(mac); err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	c.JSON(http.StatusOK, gin.H{"ok": true, "mac_hex": mac, "text": Text("OK-PXE-17")})
}

// POST /pxe/admission/import —— ② 批量导入（CSV / xlsx，multipart 字段名 file）。
// 逐行走与单台登记同一条 pxe 校验路径；每行的失败原因按错误码文案回给页面，
// 整体结果一律 200 + JSON（created/skipped/failed + 明细），绝不 4xx。
func (a *App) handlePxeAdmissionImport(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, admissionImportMaxBytes+(1<<20))
	f, fh, err := c.Request.FormFile("file")
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "text": "没有收到文件：请选择 CSV 或 xlsx 文件后重试"})
		return
	}
	defer func() { _ = f.Close() }()
	if fh != nil && fh.Size > admissionImportMaxBytes {
		c.JSON(http.StatusOK, gin.H{"ok": false, "text": "文件超过 2 MB：准入清单最多 30 台，请拆分后再导入"})
		return
	}
	data, rerr := io.ReadAll(io.LimitReader(f, admissionImportMaxBytes+1))
	if rerr != nil || len(data) > admissionImportMaxBytes {
		c.JSON(http.StatusOK, gin.H{"ok": false, "text": "文件读取失败或超过 2 MB，请重试"})
		return
	}

	name := ""
	if fh != nil {
		name = fh.Filename
	}
	rows, perr := parseAdmissionTable(name, data)
	if perr != nil {
		text := "表格解析失败：请确认文件是标准 CSV 或 xlsx，且第一列为 MAC 地址"
		c.JSON(http.StatusOK, gin.H{"ok": false, "text": text})
		return
	}

	type importIssue struct {
		Line int    `json:"line"`
		Code string `json:"code"`
		Text string `json:"text"`
	}
	created, skipped, failed := 0, 0, 0
	issues := make([]importIssue, 0, 8)
	for _, r := range rows {
		if !validAdmissionMAC(r.MAC) {
			failed++
			issues = append(issues, importIssue{Line: r.Line, Code: pxe.CodeConfig, Text: Text(pxe.CodeConfig)})
			continue
		}
		assetID, _ := strconv.ParseInt(strings.TrimSpace(r.AssetID), 10, 64)
		_, uerr := a.pxe.UpsertAdmission(pxe.AdmissionInput{
			MAC: r.MAC, IP: r.IP, Hostname: r.Hostname, AssetID: assetID,
		})
		if uerr != nil {
			code := pxe.AsCode(uerr)
			// 已存在同 MAC：业务上是「覆盖更新」，不算失败也不算跳过。
			if code == pxe.CodeAdmissionLocked {
				skipped++
			} else {
				failed++
			}
			issues = append(issues, importIssue{Line: r.Line, Code: code, Text: Text(code)})
			continue
		}
		created++
	}

	if created == 0 && failed == 0 && skipped > 0 {
		c.JSON(http.StatusOK, gin.H{"ok": false, "text": "全部目标机已下发装机计划（已锁定），没有可导入的行", "issues": issues})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"ok": created > 0, "created": created, "skipped": skipped, "failed": failed,
		"text": admissionImportReportText(created, skipped, failed), "issues": issues,
	})
}

// POST /pxe/admission/bulk-delete —— ② 批量删除：只删「未锁定」的（有在跑任务的一律跳过），
// 逐台走 DeleteAdmission（撤准入 + 清产物 + 还地址 + 终止任务）。
func (a *App) handlePxeAdmissionBulkDelete(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	if c.Request.FormValue("confirm") != "1" {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	_ = c.Request.ParseForm()
	macs := c.Request.PostForm["mac"]
	deleted, locked, missing := 0, 0, 0
	for _, raw := range macs {
		mac := macHexOf(raw)
		if mac == "" {
			continue
		}
		if a.pxe.AdmissionLocked(mac) {
			locked++
			continue
		}
		if err := a.pxe.DeleteAdmission(mac); err != nil {
			if pxe.AsCode(err) == pxe.CodeAdmissionNotFound {
				missing++
				continue
			}
			c.JSON(http.StatusOK, gin.H{"ok": false, "text": Text(pxe.AsCode(err))})
			return
		}
		deleted++
	}
	text := fmt.Sprintf("批量删除完成：已删 %d 台", deleted)
	if locked > 0 {
		text += fmt.Sprintf("；%d 台已下发装机计划（已锁定）已跳过，请先在 ⑤ 终止任务", locked)
	}
	if missing > 0 {
		text += fmt.Sprintf("；%d 台本已不在清单中", missing)
	}
	text += "。"
	c.JSON(http.StatusOK, gin.H{
		"ok":      deleted > 0 || (locked > 0 && deleted == 0 && missing == 0),
		"deleted": deleted, "locked": locked, "missing": missing, "text": text,
	})
}
