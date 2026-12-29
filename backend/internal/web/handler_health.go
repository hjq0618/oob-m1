package web

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
)

// E-19 GET /health —— JSON 白名单，键集合恰为 5 个（additionalProperties: false）。
// 禁止出现：主密钥 / 指纹 / 临时密钥 / 口令 / 密文 / 账号值 / DB 路径 /
// 资产数量 / 环境变量 / 请求体 / 堆栈 / CSRF token。
func (a *App) handleHealth(c *gin.Context) {
	c.JSON(http.StatusOK, gin.H{
		"status":  "ok",
		"version": a.version,
		"db":      "ready",
		"key":     "ready",
		"time":    time.Now().UTC().Format(time.RFC3339),
	})
}
