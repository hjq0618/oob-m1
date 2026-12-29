package web

// handler_pxe_driver.go —— Windows 驱动库面板（第 3/5 项）。
//
// 口径：
//   - 列表与三种写操作都只渲染 #pxe-drivers 片段（htmx outerHTML 整片替换），
//     与其他 M4 片段同形态：错误一律 200 + 固定 Toast，绝不 4xx；
//   - 「适用性」按全部已导入的 Windows 介质逐份判定，页面列出适配的每一份版本；
//     没有任何可检出 build 的 Windows 介质时整片显示「未判定」，绝不拿登记值冒充；
//   - 上传只接受 .zip / .cab，解包与结构校验在 pxe 层完成，本层只做体积上限与错误码归一；
//   - 删除只允许整包，软删到 .trash；「重新校验」只读重算，不动 boot/oobdrv/。

import (
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/pxe"
)

// driverUploadMaxBytes 与服务端结构校验同源：包解包后超过它就塞不进 WinPE 内存盘。
const driverUploadMaxBytes = 64 << 20

// driverMediaTargets 收集全部已导入且已检出 build 的 Windows 介质，作为适用性判定目标。
// 空返回表示没有可用目标：页面显示「未判定」。
func (a *App) driverMediaTargets() []pxe.INFMediaTarget {
	if a.pxe == nil {
		return nil
	}
	entries, err := a.pxe.ISOList()
	if err != nil {
		return nil
	}
	seen := map[int]bool{}
	out := make([]pxe.INFMediaTarget, 0, len(entries))
	for _, e := range entries {
		if e.OSKey != "windows" {
			continue
		}
		sha12 := isoSha12OfRelName(e.RelName)
		if sha12 == "" {
			continue
		}
		row, merr := a.pxe.ISOMeta(sha12)
		if merr != nil || row.Build <= 0 {
			continue
		}
		if seen[int(row.Build)] {
			continue
		}
		seen[int(row.Build)] = true
		label := pxe.BuildLabel(int(row.Build))
		out = append(out, pxe.INFMediaTarget{Build: int(row.Build), Display: row.Display, Label: label})
	}
	sortMediaTargets(out)
	return out
}

// sortMediaTargets 按 build 升序，保证列表顺序稳定（同一介质集的展示顺序不抖）。
func sortMediaTargets(t []pxe.INFMediaTarget) {
	for i := 1; i < len(t); i++ {
		for j := i; j > 0 && t[j].Build < t[j-1].Build; j-- {
			t[j], t[j-1] = t[j-1], t[j]
		}
	}
}

// driverLibraryData 装配驱动库片段数据（整页与片段共用同一份口径）。
// q 为搜索词：按驱动包名 / INF 名 / 段名 / 适用性结论 / 目标版本做「全部词都要命中」的
// 子串匹配（大小写不敏感）；空串=不过滤。
func (a *App) driverLibraryData(q string) PxeDriversData {
	d := PxeDriversData{Base: a.base("pxe-config")}
	if a.pxe == nil {
		d.Disabled = true
		return d
	}
	targets := a.driverMediaTargets()
	d.MediaCount = len(targets)
	for _, t := range targets {
		d.MediaLabels = append(d.MediaLabels, t.Label)
	}
	pkgs, err := a.pxe.DriverPackagesForMedia(targets)
	if err != nil {
		d.Disabled = true
		return d
	}
	all := driverItems(pkgs)
	d.Total = len(all)
	d.Query = q
	items := filterDriverItems(all, q)
	d.Filtered = len(items) != len(all)
	d.Items = items
	d.Summary = driverSummary(items, d.Total, d.Filtered, d.MediaCount > 0)
	return d
}

// filterDriverItems 按搜索词过滤驱动行。搜索范围刻意覆盖「驱动名」与「适用系统版本」：
// 包名、INF 名、段名（如 NTamd64.10.0）、适用结论与完整原因、目标版本标签。
func filterDriverItems(items []PxeDriverItem, q string) []PxeDriverItem {
	terms := strings.Fields(strings.ToLower(strings.TrimSpace(q)))
	if len(terms) == 0 {
		return items
	}
	out := make([]PxeDriverItem, 0, len(items))
	for _, it := range items {
		hay := strings.ToLower(strings.Join([]string{
			it.Name, it.INFs, strings.Join(it.Sections, " "),
			it.TierText, it.TierDetail, it.TierSummary, it.TargetLabel,
			it.MediaText, it.MediaFull,
		}, " \x00 "))
		hit := true
		for _, t := range terms {
			if !strings.Contains(hay, t) {
				hit = false
				break
			}
		}
		if hit {
			out = append(out, it)
		}
	}
	return out
}

func driverItems(pkgs []pxe.DriverPackage) []PxeDriverItem {
	out := make([]PxeDriverItem, 0, len(pkgs))
	for _, p := range pkgs {
		it := PxeDriverItem{
			Name:            p.Name,
			Files:           p.Files,
			SizeText:        p.SizeText,
			INFs:            strings.Join(p.INFNames, ", "),
			HardwareIDCount: p.HardwareIDCount,
			Sections:        p.Sections,
			Problems:        p.Problems,
			Warnings:        p.Warnings,
			Valid:           p.Valid,
			VerifiedDate:    formatDriverDate(p.VerifiedAt),
			VerifiedClock:   formatDriverClock(p.VerifiedAt),
			VerifiedFull:    formatDriverTime(p.VerifiedAt),
			TierText:        p.TierText,
			TierClass:       p.TierClass,
			TierDetail:      p.TierDetail,
			TierSummary:     shortTierDetail(p.Tier, p.TierDetail),
			Match:           p.MatchSummary,
			TargetLabel:     p.TargetLabel,
			HasTarget:       p.TargetBuild > 0,
			Media:           mediaMatchesOf(p.Media),
			MediaLabels:     p.MediaLabels,
			MediaText:       p.MediaText,
			MediaFull:       p.MediaFull,
		}
		it.SearchHay = strings.ToLower(strings.Join([]string{
			it.Name, it.INFs, strings.Join(it.Sections, " "),
			it.TierText, it.TierDetail, it.TierSummary,
			it.MediaText, it.MediaFull,
			it.SizeText, fmt.Sprintf("%d", it.Files), fmt.Sprintf("%d", it.HardwareIDCount),
		}, " "))
		out = append(out, it)
	}
	return out
}

// mediaMatchesOf 把 pxe 层结论转成展示结构（表现层不引 pxe 类型）。
func mediaMatchesOf(in []pxe.MediaMatch) []PxeMediaMatch {
	if len(in) == 0 {
		return nil
	}
	out := make([]PxeMediaMatch, 0, len(in))
	for _, m := range in {
		out = append(out, PxeMediaMatch{Label: m.Label, TierText: m.TierText, TierClass: m.TierClass, Detail: m.Detail})
	}
	return out
}

// shortTierDetail 把「段名：原因（原因）」压成只留原因的短句，放进表格副行；
// 完整原文仍留在 title 里，鼠标悬停可看。
func shortTierDetail(tier, detail string) string {
	d := strings.TrimSpace(detail)
	if tier != "" {
		if i := strings.Index(d, "："); i >= 0 {
			d = strings.TrimSpace(d[i+len("："):])
		}
		if i := strings.Index(d, "（"); i > 0 {
			d = strings.TrimSpace(d[:i])
		}
	}
	return d
}

// formatDriverTime 只做展示收敛：空串保持空（页面显示「未校验」），
// 有值则截到「YYYY-MM-DD HH:MM:SS UTC」形态，避免把毫秒/时区原样糊在表格里。
func formatDriverTime(ts string) string {
	ts = strings.TrimSpace(ts)
	if ts == "" {
		return ""
	}
	if len(ts) >= 19 {
		return strings.Replace(ts[:19], "T", " ", 1) + " UTC"
	}
	return ts
}

// formatDriverDate / formatDriverClock 把 UTC 时间戳拆成两层：
// 第一行 YYYY-MM-DD（含年份），第二行 HH:MM；完整值仍走 title。
func formatDriverDate(ts string) string {
	ts = strings.TrimSpace(ts)
	if len(ts) >= 10 {
		return ts[:10]
	}
	return ts
}

func formatDriverClock(ts string) string {
	ts = strings.TrimSpace(ts)
	if len(ts) >= 16 {
		return ts[11:16] + " UTC"
	}
	return ""
}

func driverSummary(items []PxeDriverItem, total int, filtered, hasMedia bool) string {
	if total == 0 {
		return "驱动库为空：上传 .zip 或 .cab 驱动包后，备料会自动把它们注入 WinPE 与目标系统。"
	}
	if filtered && len(items) == 0 {
		return fmt.Sprintf("共 %d 个包，没有匹配搜索条件的包（可清空搜索框或换关键词）。", total)
	}
	injectable, notApplicable := 0, 0
	for _, it := range items {
		if it.Valid {
			injectable++
		}
		if hasMedia && it.TierClass == "bad" {
			notApplicable++
		}
	}
	summary := fmt.Sprintf("共 %d 个包，其中 %d 个结构完整可注入", len(items), injectable)
	if filtered {
		summary = fmt.Sprintf("筛出 %d / 共 %d 个包，其中 %d 个结构完整可注入", len(items), total, injectable)
	}
	if notApplicable > 0 {
		summary += fmt.Sprintf("，%d 个与已导入介质均不适用", notApplicable)
	}
	return summary + "。"
}

// POST /pxe/drivers/list —— 只读刷新驱动库列表。
func (a *App) handlePxeDriversList(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	a.pxeFragment(c, "#pxe-drivers", "pxe_drivers.html", a.driverLibraryData(strings.TrimSpace(c.Request.FormValue("q"))))
}

// POST /pxe/drivers/import —— multipart 上传驱动包（字段名 file），解包 + 结构校验后落地。
func (a *App) handlePxeDriversImport(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, driverUploadMaxBytes+(1<<20))

	f, fh, err := c.Request.FormFile("file")
	if err != nil {
		a.toastResponse(c, pxe.CodeDriverNoFile)
		return
	}
	defer func() { _ = f.Close() }()

	data, rerr := io.ReadAll(io.LimitReader(f, driverUploadMaxBytes+1))
	if rerr != nil || len(data) == 0 {
		a.toastResponse(c, pxe.CodeDriverNoFile)
		return
	}
	if len(data) > driverUploadMaxBytes {
		a.toastResponse(c, pxe.CodeDriverTooLarge)
		return
	}
	if _, ierr := a.pxe.ImportDriverPackage(fh.Filename, data); ierr != nil {
		a.toastResponse(c, pxe.AsCode(ierr))
		return
	}
	d := a.driverLibraryData(strings.TrimSpace(c.Request.FormValue("q")))
	a.pxeFragmentWithToast(c, "#pxe-drivers", "pxe_drivers.html", d, Text("OK-DRV-01"))
}

// POST /pxe/drivers/delete —— 整包软删（.trash），有活跃引用时拦截。
func (a *App) handlePxeDriversDelete(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	name := strings.TrimSpace(c.Request.FormValue("name"))
	if name == "" {
		a.toastResponse(c, pxe.CodeDriverName)
		return
	}
	if err := a.pxe.DeleteDriverPackage(name); err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	a.pxeFragmentWithToast(c, "#pxe-drivers", "pxe_drivers.html", a.driverLibraryData(strings.TrimSpace(c.Request.FormValue("q"))), Text("OK-DRV-02"))
}

// POST /pxe/drivers/verify —— 重新校验（name 为空=全部），只读重算 + 刷新校验时间。
// 除刷新 #pxe-drivers 片段外，还带出一份 OOB 的驱动目录（data-wb-driver-catalog）：
// 方案页的自定义注入弹框就是读这份目录，校验后版本清单/适用性必须同步更新。
func (a *App) handlePxeDriversVerify(c *gin.Context) {
	if a.pxe == nil {
		a.toastResponse(c, pxe.CodeDisabled)
		return
	}
	name := strings.TrimSpace(c.Request.FormValue("name"))
	targets := a.driverMediaTargets()
	if _, err := a.pxe.RevalidateDriversForMedia(name, targets); err != nil {
		a.toastResponse(c, pxe.AsCode(err))
		return
	}
	d := a.driverLibraryData(strings.TrimSpace(c.Request.FormValue("q")))
	body, ok := a.renderOr500(c, "pxe_drivers.html", d)
	if !ok {
		return
	}
	oob, ok := a.renderOr500(c, "pxe_driver_catalog.html", d)
	if !ok {
		return
	}
	a.retarget(c, "#pxe-drivers", "outerHTML")
	c.Header("HX-Trigger", ToastTrigger("success", Text("OK-DRV-03")))
	a.html(c, http.StatusOK, body+oob)
}
