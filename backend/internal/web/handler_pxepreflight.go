package web

// handler_pxepreflight.go —— T2 引导链预检端点 GET /ui/pxe/preflight。
// 纯只读 JSON：GPL 引导器 / next_server / DHCP 模式 / 离线 DHCP 自检 / 可读消息。
// 不触碰凭据、不发网络包、不回显用户输入；任何单项失败只体现在字段里。

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

func (a *App) handlePxePreflight(c *gin.Context) {
	if a.pxe == nil {
		c.JSON(http.StatusOK, gin.H{
			"gpl": false, "next_server": false, "dhcp_mode": "off",
			"dhcp_self_test": false, "messages": []string{"装机服务未就绪"},
		})
		return
	}
	c.JSON(http.StatusOK, a.pxe.Preflight())
}
