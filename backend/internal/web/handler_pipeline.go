package web

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/pipeline"
)

// supportedBatchActions 是 E-78 允许创建的批量动作白名单（与 pipeline 默认 runner 对齐）。
var supportedBatchActions = map[string]bool{
	"power-on":  true,
	"power-off": true,
	"pxe-once":  true,
	"probe":     true,
}

// highRiskBatchActions 是需要服务端二次确认双闸的高危批量动作集合（与 M2/M3/M4 同口径）：
// power-off（批量断电）、pxe-once（下发一次性 PXE 启动覆盖）会中断在运业务；
// power-on / probe 属低危，无 confirm 时直接执行。
var highRiskBatchActions = map[string]bool{
	"power-off": true,
	"pxe-once":  true,
}

// 服务端二次确认的三种语义（BatchConfirmData.Op）。
const (
	batchOpCreate = "create"
	batchOpRetry  = "retry"
	batchOpSkip   = "skip"
)

// batchConfirmIDPreview 是确认片段中资产 ID 摘要的最大展示条数（超出以「等 N 台」收尾）。
const batchConfirmIDPreview = 10

// parseAssetIDs 从写表单解析资产 ID 集合：支持复选框重复字段与逗号/空格/换行分隔。
func parseAssetIDs(c *gin.Context) []int64 {
	seen := map[int64]bool{}
	out := []int64{}
	add := func(s string) {
		for _, tok := range strings.FieldsFunc(s, func(r rune) bool {
			return r == ',' || r == ' ' || r == '\n' || r == '\t' || r == ';'
		}) {
			tok = strings.TrimSpace(tok)
			if tok == "" {
				continue
			}
			n, err := strconv.ParseInt(tok, 10, 64)
			if err != nil || n < 1 {
				continue
			}
			if !seen[n] {
				seen[n] = true
				out = append(out, n)
			}
		}
	}
	for _, v := range c.PostFormArray("asset_ids") {
		add(v)
	}
	if len(out) == 0 {
		add(c.PostForm("asset_ids"))
	}
	return out
}

// joinAssetIDs 把资产 ID 拼成逗号分隔串（确认表单隐藏域透传；回读仍走 parseAssetIDs）。
func joinAssetIDs(ids []int64) string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	return strings.Join(parts, ",")
}

// summarizeAssetIDs 生成资产 ID 摘要：最多展示前 batchConfirmIDPreview 个，
// 超出时以「等 N 台」收尾（N 为本次目标总台数）。仅系统生成的数字，零输入值插值风险。
func summarizeAssetIDs(ids []int64) string {
	if len(ids) == 0 {
		return ""
	}
	head := ids
	if len(head) > batchConfirmIDPreview {
		head = head[:batchConfirmIDPreview]
	}
	parts := make([]string, 0, len(head))
	for _, id := range head {
		parts = append(parts, strconv.FormatInt(id, 10))
	}
	out := strings.Join(parts, ", ")
	if len(ids) > batchConfirmIDPreview {
		out += fmt.Sprintf(" 等 %d 台", len(ids))
	}
	return out
}

// renderBatchConfirm 把统一二次确认片段渲染进固定槽位 #dialog-slot（DEC-01 真源：
// batch_confirm.html）。本函数只渲染片段，绝不执行写操作、绝不写审计（D-05：仍 200）。
func (a *App) renderBatchConfirm(c *gin.Context, data BatchConfirmData) {
	data.Base = a.base("batch")
	a.retarget(c, "#dialog-slot", "outerHTML")
	body, ok := a.renderOr500(c, "batch_confirm.html", data)
	if ok {
		a.html(c, http.StatusOK, body)
	}
}

// batchCreateConfirmData 构造 E-78 创建任务的确认 ViewModel（文案固定、零插值）。
func batchCreateConfirmData(action string, ids []int64, note string) BatchConfirmData {
	return BatchConfirmData{
		Op:             batchOpCreate,
		OpLabel:        "创建批量任务",
		FormAction:     "/batch",
		ResultTarget:   "#batch-list",
		Title:          "确认执行高危批量动作？",
		Summary:        "该操作会对所选资产批量下发关机或一次性 PXE 启动覆盖，可能造成业务中断或数据丢失。请确认目标资产已安全关机，或已征得相关业务方同意后再执行。",
		Action:         action,
		TargetCount:    len(ids),
		AssetIDsRaw:    joinAssetIDs(ids),
		AssetIDSummary: summarizeAssetIDs(ids),
		Note:           note,
	}
}

// failedAssetIDsFromView 从任务视图收集阶段为「失败」的资产 ID（保持视图顺序）。
func failedAssetIDsFromView(job pipeline.PipelineView) []int64 {
	out := make([]int64, 0, len(job.Items))
	for _, it := range job.Items {
		if it.Stage == pipeline.ItemFailed {
			out = append(out, it.AssetID)
		}
	}
	return out
}

// batchResumeConfirmData 构造 E-87 / E-88 的确认 ViewModel（复用同一确认片段，
// 仅文案区分「重试」与「跳过」；目标集合为失败项）。
func batchResumeConfirmData(op string, job pipeline.PipelineView, failedIDs []int64) BatchConfirmData {
	data := BatchConfirmData{
		Op:             op,
		OpLabel:        "重试失败项",
		FormAction:     "/batch/" + job.ID + "/retry",
		ResultTarget:   "#batch-detail",
		Title:          "确认重试失败项？",
		Summary:        "将只对失败项重新下发执行指令；成功项、已跳过项与进行中的项一律不动。重复提交由服务端幂等闸拦截，不会二次入队。",
		Action:         job.Action,
		JobID:          job.ID,
		TargetCount:    len(failedIDs),
		AssetIDsRaw:    joinAssetIDs(failedIDs),
		AssetIDSummary: summarizeAssetIDs(failedIDs),
	}
	if op == batchOpSkip {
		data.OpLabel = "跳过失败项"
		data.FormAction = "/batch/" + job.ID + "/skip"
		data.Title = "确认跳过失败项？"
		data.Summary = "将把失败项标记为「跳过」并结束该批次收尾；跳过后不再对该项执行任何指令，且不可撤销。"
	}
	return data
}

// pipelineErrorCode 把 pipeline 的任务级错误边界映射为冻结文案码
// （D-05：业务失败一律 200 + Toast，绝不返回 4xx）。
func pipelineErrorCode(err error) string {
	switch {
	case errors.Is(err, pipeline.ErrJobTerminal):
		return "T-94"
	case errors.Is(err, pipeline.ErrJobFinished):
		return "T-106"
	case errors.Is(err, pipeline.ErrNoFailedItems):
		return "T-98"
	default:
		return "T-93"
	}
}

// E-78 POST /batch —— 创建批量任务（表单：action + asset_ids + note）。
// 高危动作（power-off / pxe-once）走服务端二次确认双闸：未带 confirm=1 时只下发
// 确认片段到 #dialog-slot，绝不创建任务、绝不写审计。
func (a *App) handleBatchCreate(c *gin.Context) {
	if a.pipeline == nil {
		a.toastResponse(c, "T-90")
		return
	}
	action := strings.TrimSpace(c.PostForm("action"))
	ids := parseAssetIDs(c)
	note := c.PostForm("note")

	if len(ids) == 0 {
		a.toastResponse(c, "T-91")
		return
	}
	if !supportedBatchActions[action] {
		a.toastResponse(c, "T-92")
		return
	}
	// 服务端二次确认双闸：校验通过后再判 confirm，避免把非法请求渲染成确认框。
	if highRiskBatchActions[action] && c.PostForm("confirm") != "1" {
		a.renderBatchConfirm(c, batchCreateConfirmData(action, ids, note))
		return
	}

	job, err := a.pipeline.CreateJob(pipeline.PipelineSpec{
		Action:   action,
		AssetIDs: ids,
		Note:     note,
	})
	if err != nil {
		a.toastResponse(c, "T-91")
		return
	}
	// 成功：刷新任务列表片段 + Toast(OK-M5-01)。
	if body, ok := a.renderOr500(c, "batch_list.html", BatchListData{
		Base: a.base("batch"), Jobs: a.pipeline.ListJobs(),
	}); ok {
		a.retarget(c, "#batch-list", "outerHTML")
		c.Header("HX-Trigger", ToastTrigger("success", Text("OK-M5-01")))
		body += dialogSlotClearHTML()
		a.html(c, http.StatusOK, body)
	}
	_ = job
}

// E-79 GET /batch —— 批量任务列表（整页 / #main 片段）。
func (a *App) handleBatchList(c *gin.Context) {
	if a.pipeline == nil {
		a.toastResponse(c, "T-90")
		return
	}
	var jobs []pipeline.PipelineView
	if a.pipeline != nil {
		jobs = a.pipeline.ListJobs()
	}
	content, ok := a.renderOr500(c, "batch_list.html", BatchListData{Base: a.base("batch"), Jobs: jobs})
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, content)
		return
	}
	a.renderPage(c, "batch", content)
}

// E-80 GET /batch/:id —— 批量任务详情（整页 / #batch-detail 片段，含轮询挂载点）。
func (a *App) handleBatchDetail(c *gin.Context) {
	if a.pipeline == nil {
		a.toastResponse(c, "T-90")
		return
	}
	id := c.Param("id")
	job, found := a.pipeline.JobDetail(id)
	if !found {
		a.toastResponse(c, "T-93")
		return
	}
	content, ok := a.renderOr500(c, "batch_detail.html", BatchDetailData{Base: a.base("batch"), Job: job})
	if !ok {
		return
	}
	if isHX(c) {
		a.html(c, http.StatusOK, content)
		return
	}
	a.renderPage(c, "batch", content)
}

// E-82 GET /batch/:id/items —— 批量任务明细轮询片段（hx-trigger 每 5s）。
func (a *App) handleBatchItems(c *gin.Context) {
	if a.pipeline == nil {
		a.toastResponse(c, "T-90")
		return
	}
	id := c.Param("id")
	job, found := a.pipeline.JobDetail(id)
	if !found {
		a.toastResponse(c, "T-93")
		return
	}
	if body, ok := a.renderOr500(c, "batch_items.html", BatchItemsData{Base: a.base("batch"), Job: job}); ok {
		a.html(c, http.StatusOK, body)
	}
}

// E-81 POST /batch/:id/cancel —— 取消批量任务（高危写，仅 POST）。
func (a *App) handleBatchCancel(c *gin.Context) {
	if a.pipeline == nil {
		a.toastResponse(c, "T-90")
		return
	}
	id := c.Param("id")
	if err := a.pipeline.CancelJob(id); err != nil {
		a.toastResponse(c, pipelineErrorCode(err))
		return
	}
	job, found := a.pipeline.JobDetail(id)
	if !found {
		a.toastResponse(c, "T-93")
		return
	}
	// 取消成功：重渲染详情（含明细）+ Toast(OK-M5-02)。
	if body, ok := a.renderOr500(c, "batch_detail.html", BatchDetailData{Base: a.base("batch"), Job: job}); ok {
		a.retarget(c, "#batch-detail", "outerHTML")
		c.Header("HX-Trigger", ToastTrigger("success", Text("OK-M5-02")))
		body += dialogSlotClearHTML()
		a.html(c, http.StatusOK, body)
	}
}

// E-87 POST /batch/:id/retry —— 任务级重试（仅失败项；服务端二次确认双闸）。
func (a *App) handleBatchRetry(c *gin.Context) { a.handleBatchResume(c, batchOpRetry) }

// E-88 POST /batch/:id/skip —— 任务级跳过（仅失败项；服务端二次确认双闸）。
func (a *App) handleBatchSkip(c *gin.Context) { a.handleBatchResume(c, batchOpSkip) }

// handleBatchResume 是 retry / skip 的共用实现：
// 确认闸（confirm != "1" 只下发确认片段）→ 调 service → 刷新 #batch-detail + Toast。
// 业务失败（T-93/T-94/T-98）一律 200 + Toast，绝不返回 4xx（D-05）。
func (a *App) handleBatchResume(c *gin.Context, op string) {
	if a.pipeline == nil {
		a.toastResponse(c, "T-90")
		return
	}
	id := c.Param("id")
	job, found := a.pipeline.JobDetail(id)
	if !found {
		a.toastResponse(c, "T-93")
		return
	}
	if c.PostForm("confirm") != "1" {
		a.renderBatchConfirm(c, batchResumeConfirmData(op, job, failedAssetIDsFromView(job)))
		return
	}

	var err error
	if op == batchOpSkip {
		err = a.pipeline.SkipFailed(id)
	} else {
		err = a.pipeline.RetryFailed(id)
	}
	if err != nil {
		a.toastResponse(c, pipelineErrorCode(err))
		return
	}
	okCode := "OK-M5-06"
	if op == batchOpSkip {
		okCode = "OK-M5-07"
	}
	job, found = a.pipeline.JobDetail(id)
	if !found {
		a.toastResponse(c, "T-93")
		return
	}
	if body, ok := a.renderOr500(c, "batch_detail.html", BatchDetailData{Base: a.base("batch"), Job: job}); ok {
		a.retarget(c, "#batch-detail", "outerHTML")
		c.Header("HX-Trigger", ToastTrigger("success", Text(okCode)))
		body += dialogSlotClearHTML()
		a.html(c, http.StatusOK, body)
	}
}
