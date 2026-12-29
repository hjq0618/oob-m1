package web

import (
	"bytes"
	"encoding/csv"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/audit"
)

// normalizeAuditTime 把审计筛选时间归一化为与库内 occurred_at 逐字可比的
// RFC3339 UTC 字符串（库内存 "2006-01-02T15:04:05Z"，见 audit.go:237）。
//
// 兼容两类输入：
//   - RFC3339（含 Z / ±hh:mm 偏移，形如 2026-01-02T15:04:05Z 或 ...+08:00）；
//   - datetime-local（本地时区，到分钟，形如 2026-01-02T15:04）。
//
// endOfMinute=true（Until）时再推进 59s 到该分钟末尾，避免丢掉同一分钟内的末尾事件。
// 解析失败时原样返回去空白串（保持旧行为，不注入、不 panic；后续查询不会误匹配）。
func normalizeAuditTime(raw string, endOfMinute bool) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var t time.Time
	var err error
	// 优先 RFC3339（带明确时区），再尝试 datetime-local（到分钟 / 到秒）。
	// datetime-local 无时区信息，按 UTC 解释（与库内 occurred_at 的 UTC 墙上时间对齐），
	// 避免依赖服务端本地时区导致筛选偏移。
	if t, err = time.Parse(time.RFC3339, s); err != nil {
		if t, err = time.Parse("2006-01-02T15:04", s); err != nil {
			t, err = time.Parse("2006-01-02T15:04:05", s)
			if err != nil {
				return s
			}
		}
	}
	if endOfMinute {
		// 推到该分钟末尾（秒=59），避免丢掉同一分钟内的末尾事件。
		t = t.Truncate(time.Minute).Add(59 * time.Second)
	}
	return t.UTC().Format("2006-01-02T15:04:05Z")
}

// parseAuditFilter 从查询/表单参数构造审计只读过滤条件（全部可选）。
func parseAuditFilter(v url.Values) audit.Filter {
	f := audit.Filter{
		Since:      normalizeAuditTime(v.Get("since"), false),
		Until:      normalizeAuditTime(v.Get("until"), true),
		Op:         strings.TrimSpace(v.Get("op")),
		TargetKind: strings.TrimSpace(v.Get("target_kind")),
		RequestID:  strings.TrimSpace(v.Get("request_id")),
	}
	if tid := strings.TrimSpace(v.Get("target_id")); tid != "" {
		if n, err := strconv.ParseInt(tid, 10, 64); err == nil {
			f.TargetID = n
		}
	}
	return f
}

// parsePositiveInt 解析正整数参数，非法/缺省回落 def。
func parsePositiveInt(raw string, def int) int {
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if err != nil || n < 1 {
		return def
	}
	return n
}

// normalizeAuditPageSize 把每页条数收敛到白名单 20 / 50 / 100（其它值回落默认 20）。
func normalizeAuditPageSize(raw string) int {
	switch parsePositiveInt(raw, audit.AuditDefaultPageSize) {
	case 50:
		return 50
	case 100:
		return 100
	default:
		return audit.AuditDefaultPageSize
	}
}

// auditStatsFromRows 按给定（已筛选）行集合聚合总量 / 操作 / 结果计数。
// 与服务端 SQL 聚合（audit.Sink.Stats）同一口径，保留给单元测试与片段渲染复用。
// auditStatsFromRows 按操作 / 结果聚合；聚合键是入库代码，输出前再翻成中文。
func auditStatsFromRows(rows []audit.Row) audit.Stats {
	res := audit.Stats{ByOp: map[string]int{}, ByResult: map[string]int{}}
	for _, r := range rows {
		res.ByOp[r.Op]++
		res.ByResult[r.Result]++
	}
	res.Total = len(rows)
	return res
}

// auditCountViews 把「代码 → 条数」翻成中文项并按条数降序（同数按名称升序），
// 让统计行与表格列用同一套中文名。
func auditCountViews(m map[string]int, labels map[string]string) []AuditCountView {
	out := make([]AuditCountView, 0, len(m))
	for code, n := range m {
		out = append(out, AuditCountView{Label: auditLabel(labels, code), Count: n})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Label < out[j].Label
	})
	return out
}

// toAuditRowView 把审计行映射为对外 ViewModel（剔除 PrevHash/Hash 链字段，27 §5）。
func toAuditRowView(r audit.Row) AuditRowView {
	return AuditRowView{
		ID: r.ID, OccurredAt: r.OccurredAt, ActorType: r.ActorType, ActorID: r.ActorID,
		Op: r.Op, TargetKind: r.TargetKind, TargetID: r.TargetID, Result: r.Result,
		ErrorCode: r.ErrorCode, RequestID: r.RequestID, DetailMasked: r.DetailMasked,
		DurationMs: r.DurationMs,
		OpText:     auditLabel(auditOpLabelMap, r.Op),
		KindText:   auditLabel(auditKindLabelMap, r.TargetKind),
		ResultText: auditLabel(auditResultLabels, r.Result),
	}
}

// E-83 GET /audit —— 审计查询页（整页 / #main 片段）：筛选表单 + 统计 + 分页结果。
func (a *App) handleAuditPage(c *gin.Context) {
	if a.audit == nil {
		a.toastResponse(c, "T-96")
		return
	}
	f := parseAuditFilter(c.Request.URL.Query())
	// 时间区间自洽：起始不得晚于截止（前端已拦，这里兜底，防止手改 URL）。
	// 命中时忽略该区间并在页面上给出提示，其余筛选条件照常生效。
	rangeErr := ""
	if f.Since != "" && f.Until != "" && f.Since > f.Until {
		rangeErr = "起始时间不能晚于截止时间：本次已忽略时间段条件，请调整后重新筛选。"
		f.Since, f.Until = "", ""
	}
	// 分页：page 从 1 起；size 走白名单（20/50/100），非法值回落默认。
	page := parsePositiveInt(c.Query("page"), 1)
	pageSize := normalizeAuditPageSize(c.Query("size"))
	// F-11 口径统一：总量与操作/结果聚合都跟随当前筛选。改为服务端聚合（COUNT + GROUP BY），
	// 不再把整份筛选结果拉进内存求和（与导出同一 WHERE，数字仍与 CSV 行数一致）。
	stats, err := a.audit.StatsFiltered(f)
	if err != nil {
		a.systemError(c)
		return
	}
	pageCount := (stats.Total + pageSize - 1) / pageSize
	if pageCount < 1 {
		pageCount = 1
	}
	if page > pageCount {
		page = pageCount
	}
	rows, err := a.audit.QueryPage(f, page, pageSize)
	if err != nil {
		a.systemError(c)
		return
	}
	data := AuditQueryData{
		Base: a.base("audit"),
		Rows: make([]AuditRowView, 0, len(rows)),
		Stats: AuditStatsView{
			Total:        stats.Total,
			ByOpText:     auditCountViews(stats.ByOp, auditOpLabelMap),
			ByResultText: auditCountViews(stats.ByResult, auditResultLabels),
		},
		Filter:      AuditFilterView{Since: f.Since, Until: f.Until, Op: f.Op, TargetKind: f.TargetKind, TargetID: targetIDStr(f.TargetID), RequestID: f.RequestID},
		RangeError:  rangeErr,
		HasQuery:    true,
		OpOptions:   auditOpOptions,
		KindOptions: auditKindOptions,
		Page:        page,
		PageSize:    pageSize,
		PageCount:   pageCount,
		PrevPage:    page - 1,
		NextPage:    page + 1,
	}
	for _, r := range rows {
		data.Rows = append(data.Rows, toAuditRowView(r))
	}
	content, ok := a.renderOr500(c, "audit_logs.html", data)
	if !ok {
		return
	}
	if isHX(c) {
		// 顶部导航 hx-target="#main"：htmx 下发 HX-Target: main（目标元素的 id，
		// 不带 "#"，见 htmx.min.js xr() 的 "HX-Target": te(t,"id")）。此时当前 DOM
		// 中尚不存在 #audit-query（该 id 仅在进入审计页后才存在），若仍无条件
		// retarget 到它，htmx 找不到交换目标 → 请求 200 但页面无任何变化，表现为
		// 「点审计日志没反应」。故仅对「非 #main」来源保留 outerHTML 整体替换
		// （BUG-02 防片段根重复 id）：页内筛选 HX-Target: audit-query 与仅带
		// HX-Request 的程序化契约请求都保持原行为。
		hxTarget := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(c.GetHeader("HX-Target")), "#"))
		if hxTarget != "main" {
			a.retarget(c, "#audit-query", "outerHTML")
		}
		a.html(c, http.StatusOK, content)
		return
	}
	a.renderPage(c, "audit", content)
}

func targetIDStr(n int64) string {
	if n == 0 {
		return ""
	}
	return strconv.FormatInt(n, 10)
}

// E-85 GET /audit/:id —— 单条审计事件详情片段（剔除链字段）。
func (a *App) handleAuditEvent(c *gin.Context) {
	if a.audit == nil {
		a.toastResponse(c, "T-96")
		return
	}
	id, ok := parseID(c)
	if !ok {
		a.toastResponse(c, "T-96")
		return
	}
	row, found, err := a.audit.Event(id)
	if err != nil {
		a.systemError(c)
		return
	}
	if !found {
		a.toastResponse(c, "T-96")
		return
	}
	if body, ok := a.renderOr500(c, "audit_result.html", toAuditRowView(row)); ok {
		a.html(c, http.StatusOK, body)
	}
}

// E-84 POST /audit/export —— 审计日志 CSV 导出（200 + attachment；D-05 失败仅 200 + Toast）。
func (a *App) handleAuditExport(c *gin.Context) {
	if a.audit == nil {
		a.toastResponse(c, "T-96")
		return
	}
	f := parseAuditFilter(c.Request.Form)
	rows, err := a.audit.Export(f)
	if err != nil {
		a.toastResponse(c, "T-97")
		return
	}
	var buf bytes.Buffer
	buf.WriteString("\xef\xbb\xbf") // UTF-8 BOM
	w := csv.NewWriter(&buf)
	_ = w.Write([]string{
		"id", "occurred_at", "actor_type", "actor_id", "op", "target_kind",
		"target_id", "result", "error_code", "request_id", "detail_masked", "duration_ms",
	})
	for _, r := range rows {
		_ = w.Write([]string{
			strconv.FormatInt(r.ID, 10), r.OccurredAt, r.ActorType, r.ActorID, r.Op,
			r.TargetKind, strconv.FormatInt(r.TargetID, 10), r.Result, r.ErrorCode,
			r.RequestID, r.DetailMasked, strconv.FormatInt(r.DurationMs, 10),
		})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		a.toastResponse(c, "T-97")
		return
	}
	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", "attachment; filename=\"audit_export.csv\"")
	c.Data(http.StatusOK, "text/csv; charset=utf-8", buf.Bytes())
}

// E-87 POST /audit/purge —— 清空全部审计记录（运维出口，前端二次确认）。
// 清空动作本身仍由审计中间件留痕（op=delete / target_kind=audit），清空后按默认筛选
// 重新渲染 #audit-query（等价于点「重置」），列表立即变为空表。
func (a *App) handleAuditPurge(c *gin.Context) {
	if a.audit == nil {
		a.toastResponse(c, "T-96")
		return
	}
	if _, err := a.audit.ClearAll(); err != nil {
		a.toastResponse(c, "T-99")
		return
	}
	a.handleAuditPage(c)
}

// E-86 POST /audit/retention —— 落实审计保留/归档策略（append-only，绝不删除；参数非法转 T-99）。
func (a *App) handleAuditRetention(c *gin.Context) {
	if a.audit == nil {
		a.toastResponse(c, "T-96")
		return
	}
	days, err := strconv.Atoi(strings.TrimSpace(c.PostForm("days")))
	if err != nil {
		a.toastResponse(c, "T-99")
		return
	}
	if _, err := a.audit.ApplyRetention(days); err != nil {
		a.toastResponse(c, "T-99")
		return
	}
	a.toastResponse(c, "OK-M5-05")
}
