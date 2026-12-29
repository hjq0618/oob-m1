package web

import (
	"bytes"
	"io"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/asset"
)

const csvMaxBytes = 5 << 20 // 5 MB

// E-14 POST /assets/import —— multipart 字段名 file，内存解析不落临时文件。
// 成功 / 部分成功 / 整体失败一律 200 + 导入报告片段（D-05，绝不 4xx）。
func (a *App) handleImport(c *gin.Context) {
	a.retarget(c, "#import-report", "outerHTML")

	// 尽力施加请求体上限；ImportCSV 内部还会再做一次 5 MB 判定（覆盖 body 已被
	// CSRF 表单字段兜底通道预解析的情形）。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, csvMaxBytes+(1<<20))

	file, _, err := c.Request.FormFile("file")
	if err != nil {
		a.renderImportReport(c, asset.ImportReport{
			Status: "整体失败", FileError: "R-NOFILE",
			Details: []asset.ImportDetail{{Line: 0, ReasonCode: "R-NOFILE"}},
		})
		return
	}
	defer func() { _ = file.Close() }()

	data, err := io.ReadAll(io.LimitReader(file, csvMaxBytes+1))
	if err != nil || len(data) > csvMaxBytes {
		a.renderImportReport(c, asset.ImportReport{
			Status: "整体失败", FileError: "R-SIZE",
			Details: []asset.ImportDetail{{Line: 0, ReasonCode: "R-SIZE"}},
		})
		return
	}
	report, err := a.svc.ImportCSV(bytes.NewReader(data))
	if err != nil {
		a.systemError(c)
		return
	}
	a.renderImportReport(c, report)
}

func (a *App) renderImportReport(c *gin.Context, report asset.ImportReport) {
	summary := report.Summary
	if report.FileError != "" {
		summary = Text(reasonToCode(report.FileError))
	}
	issues := make([]ImportIssue, 0, len(report.Details))
	for _, d := range report.Details {
		issues = append(issues, ImportIssue{
			Line:       d.Line,
			ReasonCode: d.ReasonCode,
			ReasonText: importReasonText(d.ReasonCode),
			Field:      d.Field,
			RawValue:   d.RawValue,
		})
	}
	body, ok := a.renderOr500(c, "import_report.html", ImportReportData{
		Base:      a.base("import"),
		Summary:   summary,
		Total:     report.Total,
		Succeeded: report.Inserted,
		Skipped:   report.Skipped,
		Failed:    report.Failed,
		Issues:    issues,
	})
	if ok {
		a.html(c, http.StatusOK, body)
	}
}

// E-15 POST /assets/export —— 隐藏 <form method="post"> 原生提交，不走 htmx。
// CSRF 走「表单字段兜底」通道（DEC-03 双通道关键验证点）。
func (a *App) handleExport(c *gin.Context) {
	_ = c.Request.ParseForm()
	q := parseQuery(c.Request.PostForm)
	data, err := a.svc.ExportCSV(q)
	if err != nil {
		a.systemError(c)
		return
	}
	stamp := time.Now().UTC().Format("20060102T150405Z")
	c.Header("Content-Disposition", `attachment; filename="assets-`+stamp+`.csv"`)
	c.Data(http.StatusOK, "text/csv; charset=utf-8", data)
}
