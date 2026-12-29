package web

// handler_pxe_plan_edit.go —— ② 计划的「加入 / 移除 / 清空」与「粘贴批量登记」的校验预览。
//
// 口径：
//   - 「加入装机计划」= 给选中的准入行写 plan_id（只记方案，不备料、不碰 BMC）；
//   - 「移除选中 / 清空计划」= 只清 plan_id，不动准入、产物与任务（删除准入仍在 ② 的删除里做）；
//   - 粘贴批量登记：先 POST /pxe/admission/preview 做只读校验（可登记 / 重复 / 错误 / 容量），
//     用户确认后才 POST /pxe/admission/paste 真正写入；两条都复用 CSV 解析与同一套 pxe 校验。

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/pxe"
)

// activeMACs 返回当前准入表里每个 MAC 的锁定态（用于预览时判断「已有 / 已锁定」）。
func (a *App) activeMACs() map[string]bool {
	locked := map[string]bool{}
	if a.pxe == nil {
		return locked
	}
	for _, t := range a.pxe.ListBootTargets() {
		mac := macHexOf(t.MAC)
		locked[mac] = a.pxe.AdmissionLocked(mac)
	}
	return locked
}

// POST /pxe/admission/plan —— 把选中的一台或多台挂到同一个装机方案（多台时 mac 为多值）。
func (a *App) handlePxeAdmissionPlan(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	_ = c.Request.ParseForm()
	planID, perr := strconv.ParseInt(strings.TrimSpace(c.Request.FormValue("plan_id")), 10, 64)
	if perr != nil || planID <= 0 {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	macs := c.Request.PostForm["mac"]
	if len(macs) == 0 {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	joined, locked, missing := 0, 0, 0
	for _, raw := range macs {
		mac := macHexOf(raw)
		if mac == "" {
			continue
		}
		if a.pxe.AdmissionLocked(mac) {
			locked++
			continue
		}
		if _, err := a.pxe.AssignPlan(mac, planID); err != nil {
			code := pxe.AsCode(err)
			if code == pxe.CodeAdmissionNotFound {
				missing++
				continue
			}
			c.JSON(http.StatusOK, gin.H{"ok": false, "text": Text(code)})
			return
		}
		joined++
	}
	text := fmt.Sprintf("已加入装机计划：%d 台", joined)
	if locked > 0 {
		text += fmt.Sprintf("；%d 台已下发（锁定）跳过", locked)
	}
	if missing > 0 {
		text += fmt.Sprintf("；%d 台不在准入清单", missing)
	}
	text += "。"
	c.JSON(http.StatusOK, gin.H{"ok": joined > 0, "joined": joined, "locked": locked, "missing": missing, "text": text})
}

// POST /pxe/admission/unplan —— ③ 的「移除选中 / 清空计划」：只清 plan_id。
func (a *App) handlePxeAdmissionUnplan(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	_ = c.Request.ParseForm()
	macs := c.Request.PostForm["mac"]
	all := c.Request.FormValue("all") == "1"
	if all {
		macs = macs[:0]
		for _, t := range a.pxe.ListBootTargets() {
			macs = append(macs, t.MAC)
		}
	}
	if len(macs) == 0 {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	cleared, locked, missing := 0, 0, 0
	for _, raw := range macs {
		mac := macHexOf(raw)
		if mac == "" {
			continue
		}
		if a.pxe.AdmissionLocked(mac) {
			locked++
			continue
		}
		if _, err := a.pxe.ClearPlan(mac); err != nil {
			if pxe.AsCode(err) == pxe.CodeAdmissionNotFound {
				missing++
				continue
			}
			c.JSON(http.StatusOK, gin.H{"ok": false, "text": Text(pxe.AsCode(err))})
			return
		}
		appBootProbe.del(mac) // 移出计划后，旧的真实状态读数不再代表本批次
		cleared++
	}
	text := fmt.Sprintf("已移出装机计划：%d 台（准入与产物都不动）", cleared)
	if locked > 0 {
		text += fmt.Sprintf("；%d 台已下发（锁定）跳过", locked)
	}
	if missing > 0 {
		text += fmt.Sprintf("；%d 台不在准入清单", missing)
	}
	text += "。"
	c.JSON(http.StatusOK, gin.H{"ok": cleared > 0, "cleared": cleared, "locked": locked, "missing": missing, "text": text})
}

// pasteRows 把粘贴文本按 CSV 解析成导入行（与表格导入同一解析器，列序一致）。
func pasteRows(text string) ([]admissionImportRow, error) {
	if strings.TrimSpace(text) == "" {
		return nil, errImportEmpty
	}
	return parseAdmissionTable("paste.csv", []byte(text))
}

// admissionPreviewCounts 是粘贴登记的只读校验结果（不写库、不占池）。
type admissionPreviewCounts struct {
	Total    int  `json:"total"`
	OK       int  `json:"ok"`
	Dup      int  `json:"dup"`
	Bad      int  `json:"bad"`
	Locked   int  `json:"locked"`
	Capacity int  `json:"capacity"`
	Free     int  `json:"free"`
	Fit      bool `json:"fit"`
}

// POST /pxe/admission/preview —— 粘贴/文件的只读校验预览：✅可登记 · ⚠重复 · ❌错误 · 容量。
func (a *App) handlePxeAdmissionPreview(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	rows, perr := pasteRows(c.Request.FormValue("text"))
	if perr != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "text": "没有可解析的行：每行按「MAC,期望IP,主机名,资产ID」粘贴"})
		return
	}
	existing := a.activeMACs()
	seen := map[string]bool{}
	cnt := admissionPreviewCounts{Total: len(rows), Free: pxe.MaxAdmissionTargets()}
	issues := make([]gin.H, 0, 8)
	// 地址池可用性：standalone 下「IP 留空」要靠池分配，池推不出来（监听地址空/非法）时
	// 预览阶段就要标出来，不能等到确认提交才逐行失败。
	_, poolTotal := a.pxe.PoolUsage()
	poolUsable := poolTotal > 0
	for _, r := range rows {
		mac := macHexOf(r.MAC)
		locked, exists := existing[mac]
		switch {
		case !validAdmissionMAC(r.MAC):
			cnt.Bad++
			issues = append(issues, gin.H{"line": r.Line, "level": "bad", "text": "MAC 形态非法"})
			continue
		case strings.TrimSpace(r.IP) == "" && !poolUsable:
			cnt.Bad++
			issues = append(issues, gin.H{"line": r.Line, "level": "bad",
				"text": "地址池不可用：请先到「装机服务」页配置监听地址，或在本行手填目标机 IP"})
			continue
		case seen[mac]:
			cnt.Dup++
			issues = append(issues, gin.H{"line": r.Line, "level": "dup", "text": "与本批前一行重复"})
			continue
		case exists && locked:
			cnt.Locked++
			issues = append(issues, gin.H{"line": r.Line, "level": "dup", "text": "已在清单且已下发（锁定），将跳过"})
			continue
		case exists:
			// 已存在但未锁定：覆盖更新，业务上算可登记。
			cnt.OK++
			seen[mac] = true
			continue
		}
		cnt.OK++
		seen[mac] = true
	}
	used, limit := a.pxe.AdmissionCount()
	cnt.Capacity, cnt.Free = limit, limit-used
	cnt.Fit = cnt.OK <= cnt.Free
	c.JSON(http.StatusOK, gin.H{
		"ok": true, "counts": cnt, "issues": issues,
		"text": fmt.Sprintf("校验：%d 行，可登记 %d · 重复/锁定 %d · 错误 %d · 容量 %d+%d ≤ %d",
			cnt.Total, cnt.OK, cnt.Dup+cnt.Locked, cnt.Bad, used, cnt.OK, limit),
	})
}

// POST /pxe/admission/paste —— 确认后的真正写入（逐行走 UpsertAdmission）。
func (a *App) handlePxeAdmissionPaste(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	if c.Request.FormValue("confirm") != "1" {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	rows, perr := pasteRows(c.Request.FormValue("text"))
	if perr != nil {
		c.JSON(http.StatusOK, gin.H{"ok": false, "text": "没有可解析的行：每行按「MAC,期望IP,主机名,资产ID」粘贴"})
		return
	}
	created, skipped, failed := 0, 0, 0
	issues := make([]gin.H, 0, 8)
	for _, r := range rows {
		if !validAdmissionMAC(r.MAC) {
			failed++
			issues = append(issues, gin.H{"line": r.Line, "level": "bad", "text": "MAC 形态非法"})
			continue
		}
		assetID, _ := strconv.ParseInt(strings.TrimSpace(r.AssetID), 10, 64)
		if _, err := a.pxe.UpsertAdmission(pxe.AdmissionInput{
			MAC: r.MAC, IP: r.IP, Hostname: r.Hostname, AssetID: assetID,
		}); err != nil {
			code := pxe.AsCode(err)
			if code == pxe.CodeAdmissionLocked {
				skipped++
			} else {
				failed++
			}
			issues = append(issues, gin.H{"line": r.Line, "level": "bad", "text": Text(code)})
			continue
		}
		created++
	}
	c.JSON(http.StatusOK, gin.H{
		"ok": created > 0, "created": created, "skipped": skipped, "failed": failed,
		"text":   fmt.Sprintf("批量登记完成：成功 %d 台，跳过 %d 台，失败 %d 台。", created, skipped, failed),
		"issues": issues,
	})
}

// POST /pxe/admission/mark-manual —— ④ 的「标记为已手动开机」：
// 不写 BMC，只把该台的响应状态记为「手动」，让排队的人知道这台已经人工上电。
func (a *App) handlePxeAdmissionMarkManual(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	mac := macHexOf(c.Request.FormValue("mac"))
	if mac == "" {
		a.toastResponse(c, pxe.CodeConfig)
		return
	}
	appBootResp.set(mac, "手动", "已标记为手动开机：请人工在固件里选择网络启动")
	c.JSON(http.StatusOK, gin.H{"ok": true, "mac": mac, "text": "已标记为手动开机。"})
}
