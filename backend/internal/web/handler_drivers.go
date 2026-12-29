package web

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/profile"
)

// readDriverForm 只读取白名单字段，构造驱动链接（绝不接受 id/source/seed_key）。
func readDriverForm(c *gin.Context) profile.DriverLink {
	return profile.DriverLink{
		Vendor:      strings.TrimSpace(c.PostForm("vendor")),
		Category:    strings.TrimSpace(c.PostForm("category")),
		Product:     strings.TrimSpace(c.PostForm("product")),
		OSScope:     strings.TrimSpace(c.PostForm("os_scope")),
		VersionNote: strings.TrimSpace(c.PostForm("version_note")),
		URL:         strings.TrimSpace(c.PostForm("url")),
		DocURL:      strings.TrimSpace(c.PostForm("doc_url")),
		Note:        strings.TrimSpace(c.PostForm("note")),
	}
}

// driverListData 组装驱动列表视图。
func (a *App) driverListData() DriverListData {
	return DriverListData{
		Base:  a.base("profile"),
		Links: a.driverReg.List(),
		Dir:   a.driverReg.Dir(),
	}
}

// E-78 GET /profile/drivers —— 厂商驱动资料库页（整页 / #main 片段）。
func (a *App) handleDriverList(c *gin.Context) {
	if a.driverReg == nil {
		a.toastResponse(c, "T-128")
		return
	}
	content, ok := a.renderOr500(c, "profile_drivers.html", a.driverListData())
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, content)
		return
	}
	a.renderPage(c, "profile", content)
}

// GET /profile/drivers/form —— 新建驱动链接表单片段。
func (a *App) handleDriverForm(c *gin.Context) {
	if a.driverReg == nil {
		a.toastResponse(c, "T-128")
		return
	}
	data := DriverFormData{
		Base:       a.base("profile"),
		Mode:       "new",
		FormAction: "/profile/drivers",
		Category:   profile.DriverCategoryMixed,
	}
	if body, ok := a.renderOr500(c, "profile_driver_form.html", data); ok {
		a.html(c, http.StatusOK, body)
	}
}

// GET /profile/drivers/:id/edit —— 修改驱动链接表单片段。
func (a *App) handleDriverEdit(c *gin.Context) {
	if a.driverReg == nil {
		a.toastResponse(c, "T-128")
		return
	}
	id := c.Param("id")
	link, found := a.driverReg.Get(id)
	if !found {
		a.toastResponse(c, profile.CodeDriverNotFound)
		return
	}
	data := DriverFormData{
		Base:       a.base("profile"),
		Mode:       "edit",
		FormAction: "/profile/drivers/" + id + "/update",
		Link:       link,
		Category:   link.Category,
	}
	if body, ok := a.renderOr500(c, "profile_driver_form.html", data); ok {
		a.html(c, http.StatusOK, body)
	}
}

// POST /profile/drivers —— 新增驱动链接。
func (a *App) handleDriverCreate(c *gin.Context) {
	if a.driverReg == nil {
		a.toastResponse(c, "T-128")
		return
	}
	if _, err := a.driverReg.Create(readDriverForm(c)); err != nil {
		a.driverError(c, err)
		return
	}
	a.driverSaved(c, "OK-M5-09")
}

// POST /profile/drivers/:id/update —— 修改驱动链接。
func (a *App) handleDriverUpdate(c *gin.Context) {
	if a.driverReg == nil {
		a.toastResponse(c, "T-128")
		return
	}
	if err := a.driverReg.Update(c.Param("id"), readDriverForm(c)); err != nil {
		a.driverError(c, err)
		return
	}
	a.driverSaved(c, "OK-M5-10")
}

// POST /profile/drivers/:id/delete —— 删除驱动链接（内置条目也允许删）。
func (a *App) handleDriverDelete(c *gin.Context) {
	if a.driverReg == nil {
		a.toastResponse(c, "T-128")
		return
	}
	if err := a.driverReg.Delete(c.Param("id")); err != nil {
		a.driverError(c, err)
		return
	}
	a.driverSaved(c, "OK-M5-11")
}

// POST /profile/drivers/restore —— 恢复全部缺失的内置条目（已有条目不动）。
func (a *App) handleDriverRestore(c *gin.Context) {
	if a.driverReg == nil {
		a.toastResponse(c, "T-128")
		return
	}
	if _, err := a.driverReg.RestoreBuiltin(); err != nil {
		a.driverError(c, err)
		return
	}
	a.driverSaved(c, "OK-M5-12")
}

// driverSaved 刷新列表片段 + Toast + 关闭表单槽。
func (a *App) driverSaved(c *gin.Context, code string) {
	if body, ok := a.renderOr500(c, "profile_driver_list.html", a.driverListData()); ok {
		a.retarget(c, "#driver-list", "outerHTML")
		c.Header("HX-Trigger", ToastTriggerWithPrefix(`"driverSaved":true,`, "success", Text(code)))
		a.html(c, http.StatusOK, body)
	}
}

// driverError 将资料库业务码映射为固定文案；未知错误保守回 T-128。
func (a *App) driverError(c *gin.Context, err error) {
	code := profile.DriverErrorCode(err)
	switch code {
	case profile.CodeDriverInvalid, profile.CodeDriverNotFound:
		a.toastResponse(c, code)
	default:
		a.toastResponse(c, "T-128")
	}
}
