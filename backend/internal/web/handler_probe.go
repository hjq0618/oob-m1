package web

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"
)

// toastText 是 200 + Toast 的自定义文案出口（文案只含系统生成计数或固定 T-xx）。
func (a *App) toastText(c *gin.Context, message string) {
	a.retarget(c, "#toast-stack", "beforeend")
	body, _ := a.renderer.Render("min_toast", MinimalMessage{Message: message})
	a.html(c, http.StatusOK, body)
}

func parseProbeIDs(values []string) []int64 {
	out := make([]int64, 0)
	for _, raw := range values {
		for _, part := range strings.Split(raw, ",") {
			n, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
			if err == nil && n > 0 {
				out = append(out, n)
			}
		}
	}
	return out
}

// E-16 POST /assets/{id}/probe —— 单资产探活（仅手动，无定时器）。
func (a *App) handleProbeSingle(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.toastResponse(c, "T-12")
		return
	}
	res := a.runner.RunSingle(id)
	if res.Code != "" {
		a.toastResponse(c, res.Code) // T-40 地址非法 / T-12 id 不存在 / T-22 系统失败
		return
	}
	v, found, err := a.svc.Get(id)
	if err != nil || !found {
		a.toastResponse(c, "T-12")
		return
	}
	body, ok := a.renderOr500(c, "probe_badge.html", ProbeBadgeData{
		AssetID: id, Status: res.Status, IsIPMI: v.Protocol == "IPMI",
	})
	if !ok {
		return
	}
	a.retarget(c, "#probe-"+strconv.FormatInt(id, 10), "outerHTML")
	// 单资产探活也给出完成反馈（QA P2-15）：徽标刷新 + 成功 Toast。
	c.Header("HX-Trigger", ToastTrigger("success", "探活完成："+res.Status))
	a.html(c, http.StatusOK, body)
}

// E-17 POST /assets/probe —— 批量探活（并发 16 / 2s / 失败隔离 / 进行中拒绝重复触发）。
func (a *App) handleProbeBatch(c *gin.Context) {
	_ = c.Request.ParseForm()
	ids := parseProbeIDs(c.Request.PostForm["ids"])
	res := a.runner.RunBatch(ids)
	if res.Code == "T-41" {
		a.toastResponse(c, "T-41")
		return
	}
	if res.Code != "" {
		a.systemError(c)
		return
	}
	table, ok := a.tableFragment(c, parseQuery(c.Request.PostForm))
	if !ok {
		return
	}
	message := fmt.Sprintf("探活完成：可达 %d，不可达 %d", res.Reachable, res.Unreachable)
	a.retarget(c, "#asset-table", "outerHTML")
	c.Header("HX-Trigger", ToastTrigger("success", "探活完成"))
	a.html(c, http.StatusOK, table+a.successExtras(message))
}
