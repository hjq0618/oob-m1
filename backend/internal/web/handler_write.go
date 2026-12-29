package web

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/asset"
)

// readInput 只读取写请求白名单的 9 个可写字段；
// id / 时间戳 / probe_status / last_probe_at / password_enc / has_credential
// 根本不进入模型，天然实现 V-12 静默忽略。
func readInput(c *gin.Context) asset.Input {
	_ = c.Request.ParseForm()
	f := c.Request.Form
	return asset.Input{
		Name:     f.Get("name"),
		BMCIp:    f.Get("bmc_ip"),
		Protocol: f.Get("protocol"),
		Vendor:   f.Get("vendor"),
		Username: f.Get("username"),
		Password: f.Get("password"),
		Group:    f.Get("group"),
		Port:     f.Get("port"),
		Tags:     f.Get("tags"),
	}
}

// tableFragment 渲染 E-05 表格片段（成功写的 target 片段）。
func (a *App) tableFragment(c *gin.Context, q asset.ListQuery) (string, bool) {
	td, err := a.tableData(q)
	if err != nil {
		a.systemError(c)
		return "", false
	}
	return a.renderOr500(c, "asset_table.html", td)
}

// writeFailure 是 D-05 铁律的统一落地：业务校验失败/唯一键/加密失败
// 一律 200 + 带错误的表单片段 + HX-Retarget: #form-slot，绝不返回 4xx。
func (a *App) writeFailure(c *gin.Context, in asset.Input, res asset.WriteResult, id int64, isEdit bool) {
	if res.Code == "T-12" {
		a.toastResponse(c, "T-12")
		return
	}
	c.Set(ctxAuditFail, res.Code)
	hasCred := false
	if isEdit {
		if v, found, err := a.svc.Get(id); err == nil && found {
			hasCred = v.HasCredential
		}
	}
	a.retarget(c, "#form-slot", "outerHTML")
	body, ok := a.renderOr500(c, "asset_form.html",
		a.formFromInput(in, res.FieldErrors, res.Code, id, isEdit, hasCred))
	if ok {
		a.html(c, http.StatusOK, body)
	}
}

// writeSuccess 返回 #asset-table 主片段 + OOB Toast / 统计 / 筛选项。
func (a *App) writeSuccess(c *gin.Context, message string, trigger string) {
	table, ok := a.tableFragment(c, asset.ListQuery{})
	if !ok {
		return
	}
	a.retarget(c, "#asset-table", "outerHTML")
	c.Header("HX-Push-Url", "/assets")
	c.Header("HX-Trigger", trigger)
	a.html(c, http.StatusOK, table+a.successExtras(message))
}

// E-09 POST /assets —— 创建资产。
func (a *App) handleCreate(c *gin.Context) {
	in := readInput(c)
	res := a.svc.Create(in)
	if !res.OK {
		a.writeFailure(c, in, res, 0, false)
		return
	}
	a.writeSuccess(c, Text("OK-SAVED"),
		ToastTriggerWithPrefix(`"assetSaved":true,`, "success", Text("OK-SAVED")))
}

// E-10 POST /assets/{id}/update —— 编辑资产（password 留空 = 保持原密文）。
func (a *App) handleUpdate(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	in := readInput(c)
	res := a.svc.Update(id, in)
	if !res.OK {
		a.writeFailure(c, in, res, id, true)
		return
	}
	a.writeSuccess(c, Text("OK-SAVED"),
		ToastTriggerWithPrefix(`"assetSaved":true,`, "success", Text("OK-SAVED")))
}

// E-12 POST /assets/{id}/delete —— 物理删除（不可恢复）。
func (a *App) handleDelete(c *gin.Context) {
	id, ok := parseID(c)
	if !ok {
		a.notFoundOrToast(c)
		return
	}
	deleted, err := a.svc.Delete(id)
	if err != nil {
		a.systemError(c)
		return
	}
	if !deleted {
		a.toastResponse(c, "T-12")
		return
	}
	table, ok := a.tableFragment(c, asset.ListQuery{})
	if !ok {
		return
	}
	a.retarget(c, "#asset-table", "outerHTML")
	c.Header("HX-Trigger", ToastTrigger("success", Text("OK-DELETED")))
	body := table + a.successExtras(Text("OK-DELETED"))
	body += dialogSlotClearHTML()
	a.html(c, http.StatusOK, body)
}
