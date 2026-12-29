package web

// handler_pxecfg_test.go —— Wave1 新增端点的独立验收（第二层 QA）。
// 目的：不是确认代码存在，而是证明模板 CRUD 闭环、批量装机、模板驱动配置、
// 以及 Bug3「HX-Trigger 响应头必须纯 ASCII」在真实 HTTP 链路里成立。
// 全部走 httptest + 临时 SQLite，零真实 BMC / 零网络 / 零凭据解密。

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"oob-m1/internal/store"
)

// newTemplateTestEnv 在标准 newTestEnv 之上装配真实模板仓库（独立临时库，
// 与 web 主库分离，避免污染其它用例）。
func newTemplateTestEnv(t *testing.T) (*testEnv, *store.TemplateRepo) {
	t.Helper()
	e := newTestEnv(t)
	db, err := store.Open(t.TempDir() + "/templates.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	repo := store.NewTemplateRepo(db)
	e.app.SetTemplates(repo)
	return e, repo
}

func postTpl(t *testing.T, e *testEnv, path string, v url.Values) *httptest.ResponseRecorder {
	t.Helper()
	v.Set("csrf_token", e.app.csrf.Token())
	return req(t, e.router, http.MethodPost, path, testHost, csrfHeader(e),
		formBody(v), "application/x-www-form-urlencoded")
}

// TestTemplateCreate_RejectsISOWithoutVersion 锁定「存为模板」的服务端必填：
// 锁定的介质在 iso_meta 里没有 version 时，create 与 update 都必须拒绝，
// 不能只靠前端禁用按钮（否则直接 POST 就能落一条无版本模板，一键装机时才炸）。
func TestTemplateCreate_RejectsISOWithoutVersion(t *testing.T) {
	e, _ := newTemplateTestEnv(t)
	e.app.SetPXE(stubPXE{versionlessSha: "625044388ee6"})
	body := `{"iso_sha12":"625044388ee6","os_key":"kylin"}`
	w := postTpl(t, e, "/templates", url.Values{
		"kind": {"iso"}, "name": {"无版本介质模板"}, "body": {body},
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("HX-Trigger"), `"level":"error"`) {
		t.Fatalf("无版本介质应被拒: code=%d trigger=%q", w.Code, w.Header().Get("HX-Trigger"))
	}
	assertASCIIToast(t, w.Header().Get("HX-Trigger"))
	w = req(t, e.router, http.MethodGet, "/ui/templates?kind=iso", testHost, nil, nil, "")
	var items []templateJSON
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 0 {
		t.Fatalf("被拒的模板不得落库, got %d 条", len(items))
	}

	// 有版本的介质仍可正常创建。
	e.app.SetPXE(stubPXE{})
	w = postTpl(t, e, "/templates", url.Values{
		"kind": {"iso"}, "name": {"有版本介质模板"}, "body": {body},
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("HX-Trigger"), `"level":"success"`) {
		t.Fatalf("有版本介质应放行: code=%d trigger=%q", w.Code, w.Header().Get("HX-Trigger"))
	}
}

// TestWave1_TemplateCRUD_HTTPRoundTrip 证明创建→列表→更新→删除整条链路，
// 且 body 原样往返、非法 kind / 空 name / 重复名均被拒绝。
func TestWave1_TemplateCRUD_HTTPRoundTrip(t *testing.T) {
	e, _ := newTemplateTestEnv(t)

	// 非法 kind 与空 name 必须被拒（不落库）。
	for _, bad := range []url.Values{
		{"kind": {"bogus"}, "name": {"x"}, "body": {"{}"}},
		{"kind": {"ipxe"}, "name": {""}, "body": {"{}"}},
	} {
		w := postTpl(t, e, "/templates", bad)
		if w.Code != http.StatusOK {
			t.Fatalf("非法表单应 200+错误Toast，得到 %d", w.Code)
		}
		if !strings.Contains(w.Header().Get("HX-Trigger"), `"level":"error"`) {
			t.Fatalf("非法表单必须返回 error Toast，得到 %q", w.Header().Get("HX-Trigger"))
		}
		// hx-swap="none" 会丢弃响应体，错误只能靠响应头传递；头必须纯 ASCII。
		if w.Body.Len() != 0 {
			t.Fatalf("错误出口不应依赖响应体，实际 body=%q", w.Body.String())
		}
		assertASCIIToast(t, w.Header().Get("HX-Trigger"))
	}

	body := `{"bind":"127.0.0.1","next_server":"127.0.0.1","dhcp_mode":"standalone","dhcp_port":67,"tftp_port":69,"http_port":8081,"pool":"192.0.2.100-192.0.2.200","lease":"1h"}`
	w := postTpl(t, e, "/templates", url.Values{
		"kind": {"ipxe"}, "name": {"默认数据面"}, "description": {"测试模板"}, "body": {body},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("创建模板应 200，得到 %d", w.Code)
	}
	assertASCIIToast(t, w.Header().Get("HX-Trigger"))

	// 列表：kind 过滤、字段白名单、body 原样。
	w = req(t, e.router, http.MethodGet, "/ui/templates?kind=ipxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("列表应 200，得到 %d", w.Code)
	}
	var items []templateJSON
	if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
		t.Fatalf("列表必须是 JSON 数组: %v; body=%q", err, w.Body.String())
	}
	if len(items) != 1 || items[0].Name != "默认数据面" || items[0].Body != body {
		t.Fatalf("列表内容不符: %+v", items)
	}
	if items[0].ID < 1 {
		t.Fatalf("列表 id 必须为正整数: %+v", items[0])
	}
	// 非法 / 空 kind 返回空数组而非 500。
	w = req(t, e.router, http.MethodGet, "/ui/templates?kind=bogus", testHost, nil, nil, "")
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("非法 kind 应返回 []，得到 %q", w.Body.String())
	}

	id := items[0].ID
	// 重复名必须被拒（UNIQUE 收敛为固定错误文案）。
	w = postTpl(t, e, "/templates", url.Values{"kind": {"iso"}, "name": {"默认数据面"}, "body": {"{}"}})
	if !strings.Contains(w.Header().Get("HX-Trigger"), `"level":"error"`) {
		t.Fatalf("重复名必须 error Toast，得到 %q", w.Header().Get("HX-Trigger"))
	}

	// 更新：body 与描述变更可被列表读回。
	w = postTpl(t, e, "/templates/"+itoa(id)+"/update", url.Values{
		"kind": {"ipxe"}, "name": {"改名后"}, "description": {"v2"}, "body": {`{"bind":"10.0.0.1"}`},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("更新应 200，得到 %d", w.Code)
	}
	assertASCIIToast(t, w.Header().Get("HX-Trigger"))
	w = req(t, e.router, http.MethodGet, "/ui/templates?kind=ipxe", testHost, nil, nil, "")
	_ = json.Unmarshal(w.Body.Bytes(), &items)
	if len(items) != 1 || items[0].Name != "改名后" || !strings.Contains(items[0].Body, "10.0.0.1") {
		t.Fatalf("更新未生效: %+v", items)
	}

	// 删除：返回 JSON ok，列表随之为空。
	w = postTpl(t, e, "/templates/"+itoa(id)+"/delete", url.Values{})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"ok":true`) {
		t.Fatalf("删除应 200 + ok:true，得到 %d %q", w.Code, w.Body.String())
	}
	w = req(t, e.router, http.MethodGet, "/ui/templates?kind=ipxe", testHost, nil, nil, "")
	if strings.TrimSpace(w.Body.String()) != "[]" {
		t.Fatalf("删除后列表应为空，得到 %q", w.Body.String())
	}
}

// TestTemplateEdit_UpdateDoesNotCreateDuplicate 证明编辑/重命名提交到 update 端点时
// 只改原记录（记录数不增），随后新增仍走 create 端点（记录数 +1）。
// 前端“htmx 缓存 hx-post 导致编辑仍提交 /templates”的回归见 tests/test_template_edit_endpoint.py。
func TestTemplateEdit_UpdateDoesNotCreateDuplicate(t *testing.T) {
	e, _ := newTemplateTestEnv(t)

	list := func() []templateJSON {
		t.Helper()
		w := req(t, e.router, http.MethodGet, "/ui/templates?kind=ipxe", testHost, nil, nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("列表应 200，得到 %d", w.Code)
		}
		var items []templateJSON
		if err := json.Unmarshal(w.Body.Bytes(), &items); err != nil {
			t.Fatalf("列表必须是 JSON 数组: %v; body=%q", err, w.Body.String())
		}
		return items
	}

	if w := postTpl(t, e, "/templates", url.Values{
		"kind": {"ipxe"}, "name": {"待改名"}, "body": {`{}`},
	}); w.Code != http.StatusOK {
		t.Fatalf("创建应 200，得到 %d", w.Code)
	}
	items := list()
	if len(items) != 1 {
		t.Fatalf("创建后应 1 条，得到 %d", len(items))
	}
	id := items[0].ID

	// 编辑/重命名：必须打到 /templates/:id/update，且原记录被就地改名。
	if w := postTpl(t, e, "/templates/"+itoa(id)+"/update", url.Values{
		"kind": {"ipxe"}, "name": {"改名后"}, "body": {`{}`},
	}); w.Code != http.StatusOK {
		t.Fatalf("更新应 200，得到 %d", w.Code)
	}
	items = list()
	if len(items) != 1 || items[0].ID != id || items[0].Name != "改名后" {
		t.Fatalf("更新应只改原记录且总数不增: %+v", items)
	}

	// 更新后再新增：仍走 /templates，记录数从 1 变 2。
	if w := postTpl(t, e, "/templates", url.Values{
		"kind": {"ipxe"}, "name": {"另一条"}, "body": {`{}`},
	}); w.Code != http.StatusOK {
		t.Fatalf("新增应 200，得到 %d", w.Code)
	}
	items = list()
	if len(items) != 2 {
		t.Fatalf("新增后应 2 条，得到 %d: %+v", len(items), items)
	}
}

// TestWave1_PxeConfigPage_RendersSixGroups 证明装机配置页渲染 6 个折叠项，
// 且 batch 组存在（否则批量装机下拉永远为空、功能断链）。
func TestWave1_PxeConfigPage_RendersFiveGroups(t *testing.T) {
	e := newTestEnv(t)
	for _, tc := range []struct {
		name string
		hx   bool
	}{{"整页", false}, {"片段", true}} {
		t.Run(tc.name, func(t *testing.T) {
			var w *httptest.ResponseRecorder
			if tc.hx {
				w = req(t, e.router, http.MethodGet, "/pxe-config", testHost,
					navHXHeaders(map[string]string{"HX-Target": "main"}), nil, "")
			} else {
				w = req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
			}
			if w.Code != http.StatusOK {
				t.Fatalf("/pxe-config 应 200，得到 %d", w.Code)
			}
			b := w.Body.String()
			if n := strings.Count(b, `<details class="wb-config-group"`); n != 5 {
				t.Fatalf("装机模板页应有 5 个折叠项（数据面配置不在此页），实际 %d", n)
			}
			for _, marker := range []string{
				`data-wb-template-list="batch"`, `data-wb-template-kind="batch"`,
				`id="page-pxe-config"`,
				// 原 PXE 操作片段必须仍在装机模板页内，且与模板 CRUD 共存；
				// 数据面配置（监听地址 / 端口 / 地址池）已归「装机服务」页，本页不得再出现。
				`id="page-pxe-config"`,
				`id="pxe-resources"`, `hx-post="/pxe/resources/import"`,
				`id="pxe-iso"`, `hx-post="/pxe/iso/import"`,
				// 应答模板的「渲染预览 + 将渲染结果存为模板」已下线：页面只保留结构化配置
				// 与纯文本表单（正文 + 应答格式），不再引用 #pxe-templates 渲染片段。
				`data-wb-answer-text-pane`, `data-wb-load-skeleton="kickstart"`, `data-wb-load-skeleton="preseed"`,
				// 一键另存：ipxe 不再有页内常驻按钮（改为「查看内置菜单」弹层里的「存为模板」）；
				// answer 入口已随渲染预览下线；gpl 入口随类别下线；iso 的全局另存也已删除。
				`data-wb-ipxe-preview-open`, `data-wb-quick-form`,
				// 介质导入区：模板管理置顶成卡片；整盘 ISO 单表，提取物改弹层查看。
				`wb-iso-list`, `data-wb-iso-extract-source`,
			} {
				if !strings.Contains(b, marker) {
					t.Fatalf("页面缺少 %q", marker)
				}
			}
			for _, rootID := range []string{
				`id="pxe-resources"`, `id="pxe-iso"`,
			} {
				if n := strings.Count(b, rootID); n != 1 {
					t.Fatalf("片段根 %s 应恰好出现 1 次，实际 %d", rootID, n)
				}
			}
			// 数据面配置表单只在「装机服务」页；装机模板页不得再重复一份。
			for _, gone := range []string{
				`id="pxe-config"`, `name="dhcp_port"`, `name="tftp_port"`,
				`data-wb-config-tab="0">数据面</button>`,
			} {
				if strings.Contains(b, gone) {
					t.Fatalf("装机模板页不应再含数据面配置 %q", gone)
				}
			}
			// 老式生成脚本入口已整体下线：页面不得再出现其片段根与两个 POST 路由。
			for _, gone := range []string{
				`id="pxe-script"`, `hx-post="/pxe/script/generate"`, `hx-post="/pxe/script/preview"`,
			} {
				if strings.Contains(b, gone) {
					t.Fatalf("页面仍含已下线的老脚本入口 %q", gone)
				}
			}
			if n := strings.Count(b, `data-wb-quick-form`); n != 2 {
				t.Fatalf("应有 2 个一键另存快速表单（answer 与 gpl 入口均已下线），实际 %d", n)
			}
			if tc.hx && strings.Contains(b, "<html") {
				t.Fatal("HX 请求必须返回片段而非整页")
			}
		})
	}
}

func TestWave1_MethodGuard_NewWriteEndpoints(t *testing.T) {
	e := newTestEnv(t)
	for _, p := range []string{
		"/templates", "/templates/1/update", "/templates/1/delete", "/pxe/tasks/reissue",
	} {
		w := req(t, e.router, http.MethodGet, p, testHost, nil, nil, "")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s 应 405，得到 %d", p, w.Code)
		}
	}
	for _, p := range []string{"/ui/templates?kind=ipxe", "/pxe-config"} {
		w := req(t, e.router, http.MethodGet, p, testHost, nil, nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s 应 200，得到 %d", p, w.Code)
		}
	}
}

// assertASCIIToast 是 Bug3 的核心验收：HX-Trigger 响应头必须纯 ASCII，
// 中文一律 \uXXXX 转义，否则 htmx 按 Latin-1 解码会乱码。
func assertASCIIToast(t *testing.T, header string) {
	t.Helper()
	if header == "" {
		t.Fatal("成功出口必须携带 HX-Trigger Toast")
	}
	for i := 0; i < len(header); i++ {
		if header[i] > 0x7E {
			t.Fatalf("HX-Trigger 含非 ASCII 字节 0x%02X（会乱码）: %q", header[i], header)
		}
	}
	if !strings.Contains(header, `\u`) {
		t.Fatalf("中文文案应转义为 \\uXXXX: %q", header)
	}
}

func itoa(v int64) string { return strconv.FormatInt(v, 10) }

// TestPxeConfig_ExclusivePanes 证明顶部 Tab 是「分区切换」而不是「五个块同时挂在页面上」：
// 首屏只把第 1 块（引导镜像）渲染为可见（open），其余 4 块直接带 hidden；
// 并且 app.js 用 hidden 属性互斥显隐（只翻 <details>.open 不足以让块从页面消失）。
func TestPxeConfig_ExclusivePanes(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-config", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-config 应 200，得到 %d", w.Code)
	}
	b := w.Body.String()
	if !strings.Contains(b, `<details class="wb-config-group" data-wb-config-pane="0" open>`) {
		t.Fatal("首屏第 1 块（引导镜像）必须默认可见（open）")
	}
	for _, idx := range []string{"1", "2", "3", "4"} {
		if !strings.Contains(b, `data-wb-config-pane="`+idx+`" hidden>`) {
			t.Fatalf("第 %s 块必须默认带 hidden，否则首屏会同时看到多块内容", idx)
		}
	}

	// app.js 是分区切换的唯一实现：必须置/摘 hidden，而非只改 open。
	js, err := FS.ReadFile("static/app.js")
	if err != nil {
		t.Fatalf("读取镜像 app.js 失败: %v", err)
	}
	for _, marker := range []string{
		"removeAttribute('hidden')",
		"setAttribute('hidden', 'hidden')",
	} {
		if !strings.Contains(string(js), marker) {
			t.Fatalf("app.js 缺少互斥显隐逻辑 %q", marker)
		}
	}
	// 样式侧要有兜底：details[hidden] 必须 display:none（防止后续给 .wb-config-group 加 display 后失效）。
	css, err := FS.ReadFile("static/app.css")
	if err != nil {
		t.Fatalf("读取镜像 app.css 失败: %v", err)
	}
	if !strings.Contains(string(css), "details.wb-config-group[hidden]") {
		t.Fatal("app.css 缺少 details.wb-config-group[hidden] 的显隐兜底规则")
	}
}

func TestPxeConfig_DhcpModeDescriptions(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe-service", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("/pxe-service → %d，期望 200", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{
		"off：", "不占 67 端口", "不提供 DHCP 应答", "TFTP/HTTP/NFS 文件服务仍运行",
		"proxy：", "不分配独立地址", "网段内需另有 DHCP",
		"standalone：", "每台目标各应答并分配它自己的保留地址", "多台可同时装机", "清单外的 MAC 一律忽略",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("/pxe-service 模式说明缺少 %q", want)
		}
	}
}
