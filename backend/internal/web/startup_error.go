package web

// C-19 StartupErrorPage：Go 硬编码常量 HTML。
// 约束：内联最小 CSS；不依赖 embed.FS / htmx / app.js / CSS 文件 / 字体 / CDN；
// 不执行 JS；不含任何输入值 / 密钥 / 堆栈。
// 用途：服务已监听后的运行期 500 兜底；--check 预检文案复用同一来源。
const StartupErrorHTML = `<!DOCTYPE html>
<html lang="zh-CN"><head><meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>服务暂时不可用</title>
<style>
html,body{margin:0;padding:0;background:#f5f6f8;color:#1f2329;font:15px/1.7 -apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif}
.wrap{max-width:560px;margin:12vh auto;padding:28px;background:#fff;border:1px solid #e5e7eb;border-radius:8px}
h1{font-size:19px;margin:0 0 12px}p{margin:0 0 10px;color:#4b5563}
code{font-family:ui-monospace,monospace;background:#f3f4f6;padding:1px 5px;border-radius:3px}
</style></head><body><div class="wrap">
<h1>服务暂时不可用</h1>
<p>请求处理失败，请稍后重试。若持续出现，请检查服务日志后重新启动程序。</p>
<p>本工具未启用认证，仅限本机可信环境使用；请勿部署到共享或生产网络。</p>
<p>错误代码：<code>E-INTERNAL</code></p>
</div></body></html>`

// StartupFatalText 返回启动致命失败的 stdout 指引（T-20/21/23/24/42/43）。
// 仅含固定文案与操作指引，绝不含密钥、DB 路径、堆栈。
func StartupFatalText(tCode string) string {
	return "启动失败 [" + tCode + "]：" + Text(tCode)
}
