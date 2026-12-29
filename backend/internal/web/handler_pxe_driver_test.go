package web

// handler_pxe_driver_test.go —— 驱动库面板（第 3/5 项）的页面装配与三个写端点。

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
)

// TestPxeConfigPage_ShowsDriverLibrary 守护「驱动库面板挂在介质导入区」：
// 整页必须包含 #pxe-drivers 的根节点、上传表单与「重新校验全部」入口。
func TestPxeConfigPage_ShowsDriverLibrary(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-config 应 200，得到 %d", w.Code)
	}
	b := w.Body.String()
	for _, want := range []string{
		`id="pxe-drivers"`,
		`hx-post="/pxe/drivers/import"`,
		`hx-encoding="multipart/form-data"`,
		`hx-post="/pxe/drivers/verify"`,
		"Windows 驱动库",
		"drivers/win/x64",
	} {
		if !strings.Contains(b, want) {
			t.Fatalf("驱动库面板缺少 %q", want)
		}
	}
	// 模板里必须保留「整包删除 + 活跃引用拦截」说明与每行操作入口（对镜像源文件断言）。
	frag, err := FS.ReadFile("templates/pxe_drivers.html")
	if err != nil {
		t.Fatalf("读取镜像 pxe_drivers.html 失败: %v", err)
	}
	html := string(frag)
	for _, want := range []string{
		`hx-post="/pxe/drivers/delete"`,
		`hx-include="#pxe-drv-csrf, [data-wb-drv-filter]"`,
		`name="q"`,
		"SourceDisksFiles",
		"未判定",
		// 紧凑排版：表格带 compact 修饰类，副行用 .wb-sub 贴主值（不再用 <br> 撑行高）
		`wb-table--compact`,
		`wb-table-wrap--compact`,
		`wb-sub`,
		// 适用性：逐份列出适配的介质版本（MediaText 副行 + MediaFull title）
		`{{.MediaText}}`,
		`{{.MediaFull}}`,
		// 搜索：纯前端过滤（行上带 haystack），不再逐键 hx-post
		`data-wb-drv-filter`,
		`data-wb-drv-hay="{{.SearchHay}}"`,
		// 校验时间两层：日期（含年份）+ 时间
		`{{.VerifiedDate}}`,
		`{{.VerifiedClock}}`,
	} {
		if !strings.Contains(html, want) {
			t.Fatalf("pxe_drivers.html 缺少 %q", want)
		}
	}
	if strings.Contains(html, `hx-trigger="input changed delay:300ms, search"`) {
		t.Fatal("搜索框仍挂逐键 hx-trigger：会造成输入卡顿与焦点丢失")
	}
	if strings.Contains(html, "目标介质 {{.TargetLabel}}") {
		t.Fatal("页面仍显示「目标介质」徽标：口径已改为按全部已导入介质判定")
	}
	if strings.Contains(html, "{{.Files}} 个文件<br>") {
		t.Fatal("驱动库表格仍保留 <br> 两层排版，行高会被撑大")
	}
	// 六列结构：原「文件 / 大小」并入驱动包副行，避免横向溢出。
	if strings.Contains(html, "<th>文件 / 大小</th>") {
		t.Fatal("驱动库表格仍有独立的「文件 / 大小」列")
	}
}

// TestPxeDriverCompactTexts 守护「表格副行走短文本」的两个收敛函数：
// 段名 + 原因 + 括号里重复原因的长说明必须被压成只留原因。
func TestPxeDriverCompactTexts(t *testing.T) {
	cases := []struct{ tier, detail, want string }{
		{"precise", "Intel.NTamd64.10.0：版本与架构均匹配（版本与架构均匹配）", "版本与架构均匹配"},
		{"broad", "Intel.NTamd64：只声明架构，未写版本约束", "只声明架构，未写版本约束"},
		{"not-applicable", "所有 Models 段都不匹配目标 amd64（build 17763）", "所有 Models 段都不匹配目标 amd64"},
		{"undetermined", "目标系统版本未检出，无法判定适用性", "目标系统版本未检出，无法判定适用性"},
		{"", "", ""},
	}
	for _, c := range cases {
		if got := shortTierDetail(c.tier, c.detail); got != c.want {
			t.Errorf("shortTierDetail(%q,%q) = %q; want %q", c.tier, c.detail, got, c.want)
		}
	}
	if got := shortTierDetail("", ""); got != "" {
		t.Errorf("空明细 = %q", got)
	}
}

// TestPxeDriversList_Ok 守护只读刷新端点：200 + 回给 #pxe-drivers 片段。
func TestPxeDriversList_Ok(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodPost, "/pxe/drivers/list", testHost, csrfHeader(e), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe/drivers/list 应 200，得到 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `id="pxe-drivers"`) {
		t.Fatal("刷新后应整体替换 #pxe-drivers 片段")
	}
	// 桩服务没有驱动包：空态文案必须如实出现，而不是一个空白表。
	if !strings.Contains(w.Body.String(), "驱动库为空") {
		t.Fatal("空列表应显示空态文案")
	}
}

// TestPxeDriversDelete_Toast 守护整包删除端点：成功走 OK-DRV-02，空包名走 T-121（都不 4xx）。
func TestPxeDriversDelete_Toast(t *testing.T) {
	e := newTestEnv(t)
	form := url.Values{"name": {"intel-i40e"}}
	w := req(t, e.router, http.MethodPost, "/pxe/drivers/delete", testHost, csrfHeader(e), strings.NewReader(form.Encode()), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe/drivers/delete 应 200，得到 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `id="pxe-drivers"`) {
		t.Fatal("删除后应整体替换 #pxe-drivers 片段")
	}
	if trig := w.Header().Get("HX-Trigger"); !strings.Contains(trig, "OK-DRV-02") && !strings.Contains(trig, `\u9a71\u52a8`) {
		t.Fatalf("删除成功应带 OK-DRV-02 Toast，实得 %q", trig)
	}

	w = req(t, e.router, http.MethodPost, "/pxe/drivers/delete", testHost, csrfHeader(e), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("空包名应 200 + Toast，得到 %d", w.Code)
	}
}

// TestPxeDriversVerify_Ok 守护重新校验端点：200 + #pxe-drivers 片段 + OK-DRV-03。
func TestPxeDriversVerify_Ok(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodPost, "/pxe/drivers/verify", testHost, csrfHeader(e), nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe/drivers/verify 应 200，得到 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), `id="pxe-drivers"`) {
		t.Fatal("重新校验后应整体替换 #pxe-drivers 片段")
	}
	if trig := w.Header().Get("HX-Trigger"); !strings.Contains(trig, "OK-DRV-03") && !strings.Contains(trig, `\u91cd\u65b0`) {
		t.Fatalf("重新校验应带 OK-DRV-03 Toast，实得 %q", trig)
	}
	// 校验结果要同步到方案页的自定义注入弹框：响应必须带一份 OOB 的驱动目录。
	if !strings.Contains(w.Body.String(), `id="wb-driver-catalog"`) || !strings.Contains(w.Body.String(), `hx-swap-oob="outerHTML"`) {
		t.Fatal("重新校验后应 OOB 刷新驱动目录（data-wb-driver-catalog）")
	}
	// 目录模板属性契约：弹框要读 media（适用版本清单）与 media-full（完整结论）。
	frag, err := FS.ReadFile("templates/pxe_driver_catalog.html")
	if err != nil {
		t.Fatalf("读取镜像 pxe_driver_catalog.html 失败: %v", err)
	}
	for _, want := range []string{`data-drv-media="{{.MediaText}}"`, `data-drv-media-full="{{.MediaFull}}"`, `hx-swap-oob="outerHTML"`} {
		if !strings.Contains(string(frag), want) {
			t.Fatalf("pxe_driver_catalog.html 缺少 %q", want)
		}
	}
}
