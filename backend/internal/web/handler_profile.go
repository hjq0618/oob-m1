package web

import (
	"net/http"
	"net/url"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/profile"
)

// readProfileForm 只读取白名单字段构造 Profile（绝不读取任何凭据 / 密文字段）。
func readProfileForm(c *gin.Context, name string) profile.Profile {
	cmds := []string{}
	for _, line := range strings.Split(c.PostForm("oem_commands"), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			cmds = append(cmds, t)
		}
	}
	return profile.Profile{
		Name:            name,
		Vendor:          strings.TrimSpace(c.PostForm("vendor")),
		DefaultUsername: strings.TrimSpace(c.PostForm("default_username")),
		RedfishBasePath: strings.TrimSpace(c.PostForm("redfish_base_path")),
		OEMCommands:     cmds,
		Notes:           c.PostForm("notes"),
	}
}

// E-70 GET /profile —— 厂商 Profile 列表（整页 / #main 片段）。
func (a *App) handleProfileList(c *gin.Context) {
	if a.profileReg == nil {
		a.toastResponse(c, "T-100")
		return
	}
	data := ProfileListData{
		Base:     a.base("profile"),
		Profiles: a.profileReg.List(),
		Dir:      a.profileReg.Dir(),
	}
	content, ok := a.renderOr500(c, "profile_list.html", data)
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, content)
		return
	}
	a.renderPage(c, "profile", content)
}

// E-76 GET /profile/templates —— 新建 Profile 表单片段。
func (a *App) handleProfileForm(c *gin.Context) {
	if a.profileReg == nil {
		a.toastResponse(c, "T-100")
		return
	}
	data := ProfileFormData{
		Base:       a.base("profile"),
		Mode:       "new",
		FormAction: "/profile",
	}
	if body, ok := a.renderOr500(c, "profile_form.html", data); ok {
		a.html(c, http.StatusOK, body)
	}
}

// GET /profile/:name/edit —— 修改 Profile 表单片段（预填现有值；口令恒不进表单）。
func (a *App) handleProfileEdit(c *gin.Context) {
	if a.profileReg == nil {
		a.toastResponse(c, "T-100")
		return
	}
	name := c.Param("name")
	p, found := a.profileReg.Get(name)
	if !found {
		a.toastResponse(c, "T-100")
		return
	}
	data := ProfileFormData{
		Base:            a.base("profile"),
		Mode:            "edit",
		FormAction:      "/profile/" + url.PathEscape(name) + "/update",
		Name:            p.Name,
		Vendor:          p.Vendor,
		DefaultUsername: p.DefaultUsername,
		RedfishBasePath: p.RedfishBasePath,
		OEMCommandsRaw:  strings.Join(p.OEMCommands, "\n"),
		Notes:           p.Notes,
	}
	if body, ok := a.renderOr500(c, "profile_form.html", data); ok {
		a.html(c, http.StatusOK, body)
	}
}

// E-71 GET /profile/:name —— 单 Profile 视图片段。
func (a *App) handleProfileView(c *gin.Context) {
	if a.profileReg == nil {
		a.toastResponse(c, "T-100")
		return
	}
	name := c.Param("name")
	p, found := a.profileReg.Get(name)
	if !found {
		a.toastResponse(c, "T-100")
		return
	}
	if body, ok := a.renderOr500(c, "profile_view.html", ProfileViewData{Base: a.base("profile"), Profile: p}); ok {
		a.html(c, http.StatusOK, body)
	}
}

// E-72 POST /profile —— 创建 Profile（仅白名单字段；T-95 拦截凭据/密文/非法 OEM 命令）。
func (a *App) handleProfileCreate(c *gin.Context) {
	if a.profileReg == nil {
		a.toastResponse(c, "T-100")
		return
	}
	name := strings.TrimSpace(c.PostForm("name"))
	if name == "" {
		a.toastResponse(c, "T-95")
		return
	}
	p := readProfileForm(c, name)
	if err := a.profileReg.Update(name, p); err != nil {
		a.toastResponse(c, "T-95")
		return
	}
	a.profileSaved(c)
}

// E-73 POST /profile/:name/update —— 更新 Profile。
func (a *App) handleProfileUpdate(c *gin.Context) {
	if a.profileReg == nil {
		a.toastResponse(c, "T-100")
		return
	}
	name := c.Param("name")
	p := readProfileForm(c, name)
	if err := a.profileReg.Update(name, p); err != nil {
		a.toastResponse(c, "T-95")
		return
	}
	a.profileSaved(c)
}

// E-74 POST /profile/:name/delete —— 删除 Profile（高危写，仅 POST）。
func (a *App) handleProfileDelete(c *gin.Context) {
	if a.profileReg == nil {
		a.toastResponse(c, "T-100")
		return
	}
	name := c.Param("name")
	if err := a.profileReg.Delete(name); err != nil {
		a.toastResponse(c, "T-100")
		return
	}
	// 成功：刷新列表片段 + Toast(OK-M5-04)。
	if body, ok := a.renderOr500(c, "profile_list.html", ProfileListData{
		Base: a.base("profile"), Profiles: a.profileReg.List(),
		Dir: a.profileReg.Dir(),
	}); ok {
		a.retarget(c, "#profile-list", "outerHTML")
		c.Header("HX-Trigger", ToastTrigger("success", Text("OK-M5-04")))
		a.html(c, http.StatusOK, body)
	}
}

// E-77 POST /profile/:name/oem/preview —— OEM 命令预览（绝不执行；非法命令转 T-95）。
func (a *App) handleProfileOEMPreview(c *gin.Context) {
	if a.profileReg == nil {
		a.toastResponse(c, "T-100")
		return
	}
	cmd := strings.TrimSpace(c.PostForm("command"))
	if !profile.OEMCommandAllowed(cmd) {
		a.toastResponse(c, "T-95")
		return
	}
	// 仅回显命令名 + 固定说明，绝不执行、绝不承载凭据。
	data := struct {
		Base    Base
		Command string
	}{Base: a.base("profile"), Command: cmd}
	if body, ok := a.renderOr500(c, "profile_oem_preview.html", data); ok {
		a.html(c, http.StatusOK, body)
	}
}

// profileSaved 是创建/更新成功后的统一出口：刷新列表片段 + Toast(OK-M5-03)。
func (a *App) profileSaved(c *gin.Context) {
	if body, ok := a.renderOr500(c, "profile_list.html", ProfileListData{
		Base: a.base("profile"), Profiles: a.profileReg.List(),
		Dir: a.profileReg.Dir(),
	}); ok {
		a.retarget(c, "#profile-list", "outerHTML")
		c.Header("HX-Trigger", ToastTriggerWithPrefix(`"profileSaved":true,`, "success", Text("OK-M5-03")))
		a.html(c, http.StatusOK, body)
	}
}
