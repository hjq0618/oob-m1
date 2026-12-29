package web

// handler_pxe_reissue.go —— 阶段 3 ⑤ 的「重新下发启动项 + 重启」。
//
// 口径（用户拍板）：
//   - 只对**已结束**的任务开放：活跃任务要先「终止任务」或等它自己结束，同一台机器
//     绝不允许同时存在两条引导链；
//   - 动作 = 按该台当前的方案重新备料（重建 menu / answer / boot 三件套，新建任务，
//     旧任务保持终态作为历史）+ 走 ④ 同一条 BMC 下发路径；不碰准入清单；
//   - 没方案 / 资产已不在准入 / 配置不完整时如实拒绝，不偷建任务、不假称已响应。

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/pxe"
)

func (a *App) handlePxeTaskReissue(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	_ = c.Request.ParseForm()
	taskID := strings.TrimSpace(c.Request.FormValue("task_id"))
	if taskID == "" {
		a.toastResponse(c, pxe.CodeTaskNotFound)
		return
	}

	// 1) 找任务：只允许终态任务重发。
	var found *pxe.TaskView
	tasks, terr := a.pxe.Tasks()
	if terr != nil {
		a.toastResponse(c, pxe.AsCode(terr))
		return
	}
	for i := range tasks {
		if tasks[i].ID == taskID {
			found = &tasks[i]
			break
		}
	}
	if found == nil {
		a.toastResponse(c, pxe.CodeTaskNotFound)
		return
	}
	if !found.IsTerminal {
		c.JSON(http.StatusOK, gin.H{
			"ok":   false,
			"text": "这条任务还在跑：请先「终止任务」或等它结束，再重新下发（同一台机器不能同时存在两条引导链）。",
		})
		return
	}

	// 2) 按 MAC 找回准入事实（任务只存 12 位 hex，准入才是方案与地址的事实源）。
	//    未认领的任务没有目标机 MAC，没有可重发的对象。
	mac := macHexOf(found.ActualMAC)
	if mac == "" {
		c.JSON(http.StatusOK, gin.H{
			"ok":   false,
			"text": "这条任务没有绑定目标机 MAC（当年未认领），无法重发：请从 ② 登记后走 ③→④。",
		})
		return
	}
	var target pxe.BootTarget
	ok := false
	for _, t := range a.pxe.ListBootTargets() {
		if macHexOf(t.MAC) == mac {
			target, ok = t, true
			break
		}
	}
	if !ok {
		c.JSON(http.StatusOK, gin.H{
			"ok":   false,
			"text": "这台机器已不在准入清单里：请先在 ② 重新登记并选方案，再走 ③ 备料。",
		})
		return
	}
	if target.PlanID <= 0 {
		c.JSON(http.StatusOK, gin.H{
			"ok":   false,
			"text": "这台还没选装机方案：请先在 ② 为它选一个方案，再重新下发。",
		})
		return
	}
	if a.pxe.AdmissionLocked(mac) {
		c.JSON(http.StatusOK, gin.H{
			"ok":   false,
			"text": "这台已有任务在跑：先等它结束或「终止任务」，再重新下发。",
		})
		return
	}

	// 3) 重新备料 + 新建任务（复用 ③ 的同一条路径，产物与任务口径一致）。
	newTask, code, _ := a.prepareOne(target)
	if code != "" {
		c.JSON(http.StatusOK, gin.H{"ok": false, "code": code, "text": Text(code)})
		return
	}

	// 4) 下发启动项 + 重启（与 ④ 同一条路径，无 BMC 只记「手动」）。
	status, detail := a.bootTarget(mac, target)
	var text string
	switch status {
	case "已响应":
		text = "已按当前方案重新备料并下发：目标机正在重启进入 PXE（新任务 " + newTask + "）。"
	case "手动":
		text = "已按当前方案重新备料（新任务 " + newTask + "），但该资产无 BMC 或凭据不可用：" + detail
	default:
		text = "已按当前方案重新备料（新任务 " + newTask + "），但下发未完成：" + detail
	}
	c.JSON(http.StatusOK, gin.H{
		"ok": status != "未响应", "status": status, "task_id": newTask, "text": text,
	})
}
