package web

// handler_pxe_test.go —— M4 iPXE 装机服务表现层契约测试（E-50~E-66）。
//
// 关注点（与 21_m4_api_contract.md / 20_m4_architecture.md 对齐）：
//   - E-50 唯一 GET（Host 守卫）；E-51~E-66 全 POST + CSRF 双通道 + 方法守卫。
//   - D-05 铁律：业务/操作失败一律 200 + Toast，绝不 4xx。
//   - 高危写二次确认（E-51/E-52/E-63）：首次 POST 返回 #dialog-slot 确认片段，
//     confirm=1 才执行；成功后 OOB 清空 #dialog-slot + HX-Trigger 成功 Toast。
//   - E-63 前置协议/凭据校验（凭据零接触：只读白名单视图）。
//   - E-64/E-65 轮询空态返回 #pxe-tasks 片段而非 Toast（5s 轮询不弹窗）。
//   - 脱敏：成功 Toast / 任务片段绝不出现资产名 / BMC IP / 用户输入原文。
//
// 注入形态：复用 web_test.go 的 newTestEnv（已 SetPXE(stubPXE{})）；
// 另提供 newTestEnvNoPXE 验证 a.pxe==nil 的 T-70 兜底。

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"oob-m1/internal/asset"
	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/probe"
	"oob-m1/internal/pxe"
	"oob-m1/internal/store"
)

// newTestEnvNoPXE 构造未注入 pxe 服务的测试环境，用于验证 a.pxe==nil 的 T-70 兜底。
func newTestEnvNoPXE(t *testing.T) *testEnv {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 7)
	}
	t.Setenv(config.EnvMasterKey, base64.StdEncoding.EncodeToString(raw))
	mk, err := cred.LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	dbPath := t.TempDir() + "/web-pxe-nopxe.db"
	db, err := store.Open(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	svc := asset.NewService(db, cred.NewCipher(mk))
	app, err := New(svc, probe.NewRunner(db), stubIPMI{}, stubRedfish{}, "v1.0.0-test")
	if err != nil {
		t.Fatalf("web.New 失败: %v", err)
	}
	return &testEnv{app: app, router: app.Router(), dbPath: dbPath}
}

// pxeMultipart 构造带 csrf_token 与可选 iso_file 的 multipart 请求体。
func pxeMultipart(t *testing.T, fields map[string]string, fileName, content string) (*bytes.Buffer, string) {
	t.Helper()
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	for k, v := range fields {
		_ = mw.WriteField(k, v)
	}
	if fileName != "" {
		part, err := mw.CreateFormFile("iso_file", fileName)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte(content))
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	return &buf, mw.FormDataContentType()
}

// TestPxe_E50_ConsoleAndUniqueRoot 验证 E-50 GET /pxe 恒可打开、根稳定、无内联脚本。
func TestPxe_E50_ConsoleAndUniqueRoot(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("E-50 GET /pxe 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	if !contains(body, `id="pxe-console"`) {
		t.Fatal("E-50 缺少稳定根 id=pxe-console")
	}
	for _, m := range inlineScriptRe.FindAllStringSubmatch(body, -1) {
		if isJSONDataIsland(m[0]) {
			continue
		}
		if trimSpace(m[1]) != "" {
			t.Fatal("E-50 片段存在 script 标签体脚本正文（裁定 A）")
		}
		if !contains(m[0], `src="/static/`) {
			t.Fatal("E-50 script src 不在 /static/ 白名单")
		}
	}
}

// TestPxe_E50_DisabledStateWhenNotAssembled 验证 a.pxe==nil 时仍渲染「未装配」态（200）。
func TestPxe_E50_DisabledStateWhenNotAssembled(t *testing.T) {
	e := newTestEnvNoPXE(t)
	w := req(t, e.router, http.MethodGet, "/pxe", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("a.pxe==nil 时 E-50 仍应 200，得到 %d", w.Code)
	}
	if !contains(w.Body.String(), "装机服务未装配") {
		t.Fatal("a.pxe==nil 必须展示「装机服务未装配」提示")
	}
}

// helper：断言 POST 高危二次确认首次返回 #dialog-slot 确认片段。
func assertConfirmDialog(t *testing.T, e *testEnv, path string) {
	t.Helper()
	w := req(t, e.router, http.MethodPost, path, testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("%s 首次 POST（无 confirm）应 200 返回确认片段，得到 %d", path, w.Code)
	}
	if !contains(w.Body.String(), `id="dialog-slot"`) {
		t.Fatalf("%s 二次确认必须返回 #dialog-slot 根", path)
	}
}

// TestPxe_E51_EnableConfirmThenExecute 验证 E-51 高危二次确认全流程。
func TestPxe_E51_EnableConfirmThenExecute(t *testing.T) {
	e := newTestEnv(t)
	assertConfirmDialog(t, e, "/pxe/service/enable")

	// confirm=1 执行启用 → #pxe-service 片段 + OK-PXE-01 成功 Toast + OOB 清空对话框。
	w := req(t, e.router, http.MethodPost, "/pxe/service/enable", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "confirm", "1")), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("E-51 confirm=1 应 200，得到 %d", w.Code)
	}
	if !contains(w.Body.String(), `id="pxe-service"`) {
		t.Fatal("E-51 成功必须渲染 #pxe-service 片段")
	}
	if !contains(w.Body.String(), `id="dialog-slot"`) {
		t.Fatal("E-51 成功必须 OOB 清空 #dialog-slot")
	}
	if !contains(w.Header().Get("HX-Trigger"), "success") {
		t.Fatal("E-51 成功必须 HX-Trigger showToast(success)")
	}
}

// TestPxe_E52_DisableConfirmThenExecute 验证 E-52 停用二次确认全流程。
func TestPxe_E52_DisableConfirmThenExecute(t *testing.T) {
	e := newTestEnv(t)
	assertConfirmDialog(t, e, "/pxe/service/disable")

	w := req(t, e.router, http.MethodPost, "/pxe/service/disable", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "confirm", "1")), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("E-52 confirm=1 应 200，得到 %d", w.Code)
	}
	if !contains(w.Body.String(), `id="pxe-service"`) {
		t.Fatal("E-52 成功必须渲染 #pxe-service 片段")
	}
	if !contains(w.Header().Get("HX-Trigger"), "success") {
		t.Fatal("E-52 成功必须 HX-Trigger showToast(success)")
	}
}

// TestPxe_E53_StatusPoll 验证 E-53 状态查看（轮询点查，无 Toast、无二次确认）。
func TestPxe_E53_StatusPoll(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodPost, "/pxe/service/status", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("E-53 应 200，得到 %d", w.Code)
	}
	if !contains(w.Body.String(), `id="pxe-service"`) {
		t.Fatal("E-53 必须渲染 #pxe-service 片段")
	}
	if w.Header().Get("HX-Trigger") != "" {
		t.Fatal("E-53 点查不得带 HX-Trigger（非成功写动作）")
	}
}

// skipDiagPXE 覆盖状态为 standalone 并注入最近一次租约跳过快照（仅展示用）。
type skipDiagPXE struct {
	stubPXE
	skip pxe.LeaseSkipInfo
}

func (f skipDiagPXE) Status() (pxe.ServiceStatus, error) {
	return pxe.ServiceStatus{State: "运行中", DHCPMode: "standalone"}, nil
}
func (f skipDiagPXE) LastLeaseSkip() pxe.LeaseSkipInfo { return f.skip }

// TestPxe_E53_LeaseSkipSnapshot 验证 B 路 DHCP 跳过快照接线：有记录展示原因 /
// 双方 MAC 尾号 / 保留 IP；无记录显示「无」。不改变任何装配语义。
func TestPxe_E53_LeaseSkipSnapshot(t *testing.T) {
	// 有跳过记录：地址被另一 MAC 占用。
	e := newTestEnv(t)
	e.app.SetPXE(skipDiagPXE{skip: pxe.LeaseSkipInfo{
		Reason:          "address-occupied",
		ReqMACTail:      "a1b2",
		OccupantMACTail: "c3d4",
		ReservedIP:      "192.168.30.50",
		At:              time.Date(2026, 11, 23, 16, 30, 0, 0, time.UTC),
	}})
	w := req(t, e.router, http.MethodPost, "/pxe/service/status", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("E-53 应 200，得到 %d", w.Code)
	}
	body := w.Body.String()
	for _, want := range []string{"保留地址已被另一 MAC 占用", "a1b2", "c3d4", "192.168.30.50", "2026-11-23 16:30:00"} {
		if !strings.Contains(body, want) {
			t.Fatalf("状态片段应包含 %q，body=%s", want, body)
		}
	}

	// 无跳过记录：最近一次跳过显示「无」。
	e2 := newTestEnv(t)
	e2.app.SetPXE(skipDiagPXE{skip: pxe.LeaseSkipInfo{}})
	w2 := req(t, e2.router, http.MethodPost, "/pxe/service/status", testHost, csrfHeader(e2),
		formBody(makeV("csrf_token", e2.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w2.Code != http.StatusOK {
		t.Fatalf("E-53 应 200，得到 %d", w2.Code)
	}
	if !strings.Contains(w2.Body.String(), "最近一次跳过：无") {
		t.Fatalf("无跳过记录时应显示「无」，body=%s", w2.Body.String())
	}
}

// TestPxe_E54_ConfigSave 验证 E-54 配置保存 → #pxe-config 片段 + OK-PXE-10。
func TestPxe_E54_ConfigSave(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodPost, "/pxe/config", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "http_port", "8081", "dhcp_mode", "off")),
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("E-54 应 200，得到 %d", w.Code)
	}
	if !contains(w.Body.String(), `id="pxe-config"`) {
		t.Fatal("E-54 必须渲染 #pxe-config 片段")
	}
	if !contains(w.Header().Get("HX-Trigger"), "success") {
		t.Fatal("E-54 成功必须 HX-Trigger showToast(success)")
	}
}

// TestPxe_E55_E56_ResourcesAndVerify 验证 E-55 清单 / E-56 校验（校验带 OK-PXE-03）。
func TestPxe_E55_E56_ResourcesAndVerify(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodPost, "/pxe/resources", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="pxe-resources"`) {
		t.Fatalf("E-55 应 200 + #pxe-resources，得到 %d", w.Code)
	}
	if !contains(w.Body.String(), "boot/undionly.kpxe") || !contains(w.Body.String(), "gpl_binary") {
		t.Fatal("E-55 资源清单应保留 gpl_binary 行（Name + Kind 列）")
	}
	if contains(w.Body.String(), "ipxe.efi") {
		t.Fatal("E-55 资源清单不应包含非 gpl_binary 资源行（ipxe.efi）")
	}

	w = req(t, e.router, http.MethodPost, "/pxe/resources/verify", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="pxe-resources"`) {
		t.Fatalf("E-56 应 200 + #pxe-resources，得到 %d", w.Code)
	}
	if !contains(w.Header().Get("HX-Trigger"), "success") {
		t.Fatal("E-56 成功必须 HX-Trigger showToast(success)")
	}
}

// E-57/E-58 老式生成/预览脚本链路已删除：无路由、无 handler、无对应测试。
// E-59 模板清单 / E-60 渲染预览同样已下线（随 UI 一起删除）：应答模板只剩
// GET /pxe/templates/:name/raw 一个只读入口，由 answer_text_pane_test.go 覆盖。

// TestPxe_E61_ISOImportAndEmpty 验证 E-61 导入(+OK-PXE-06) 与空输入(T-80 兜底)。
func TestPxe_E61_ISOImportAndEmpty(t *testing.T) {
	e := newTestEnv(t)

	// 正常 multipart 导入（小文件）。
	buf, ct := pxeMultipart(t, map[string]string{"csrf_token": e.app.csrf.Token()}, "test.iso", "FAKEISO")
	w := req(t, e.router, http.MethodPost, "/pxe/iso/import", testHost, nil, buf, ct)
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="pxe-iso"`) {
		t.Fatalf("E-61 导入应 200 + #pxe-iso，得到 %d", w.Code)
	}
	if !contains(w.Header().Get("HX-Trigger"), "success") {
		t.Fatal("E-61 成功必须 HX-Trigger showToast(success)")
	}

	// 空输入（无文件且无路径）→ D-05：200 + T-80 Toast，绝不 4xx。
	w = req(t, e.router, http.MethodPost, "/pxe/iso/import", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("E-61 空输入必须 200（D-05），得到 %d", w.Code)
	}
	if !contains(w.Body.String(), Text("T-80")) {
		t.Fatal("E-61 空输入必须 T-80 Toast")
	}
}

// TestPxe_E61b_DebianBootReplace 验证 Debian 引导件替换入口：multipart 双文件成功，
// 缺文件按 D-05 返回 200 + T-80。
func TestPxe_E61b_DebianBootReplace(t *testing.T) {
	e := newTestEnv(t)
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("csrf_token", e.app.csrf.Token())
	_ = mw.WriteField("iso_sha12", "0123456789ab")
	_ = mw.WriteField("kernel_version", "6.1.0-35-amd64")
	for _, f := range []struct{ field, name, body string }{
		{"kernel_file", "linux", "FAKE-KERNEL"},
		{"initrd_file", "initrd.gz", "FAKE-INITRD"},
	} {
		part, err := mw.CreateFormFile(f.field, f.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write([]byte(f.body))
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	w := req(t, e.router, http.MethodPost, "/pxe/iso/boot", testHost, nil, &buf, mw.FormDataContentType())
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="pxe-iso"`) {
		t.Fatalf("E-61b 应 200 + #pxe-iso，得到 %d", w.Code)
	}
	if !contains(w.Header().Get("HX-Trigger"), "success") {
		t.Fatal("E-61b 成功必须 HX-Trigger showToast(success)")
	}

	w = req(t, e.router, http.MethodPost, "/pxe/iso/boot", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "iso_sha12", "0123456789ab")), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !contains(w.Body.String(), Text("T-80")) {
		t.Fatalf("E-61b 缺文件必须 200 + T-80，得到 %d", w.Code)
	}
}

// TestPxe_E62_ISOList 验证 E-62 导入产物清单。
func TestPxe_E62_ISOList(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodPost, "/pxe/iso/list", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="pxe-iso"`) {
		t.Fatalf("E-62 应 200 + #pxe-iso，得到 %d", w.Code)
	}
}

// TestPxe_E63_BootOnceConfirmThenExecute 验证 E-63 联动下发二次确认 + 双成功 Toast + 脱敏。
func TestPxe_E63_BootOnceConfirmThenExecute(t *testing.T) {
	e := newTestEnv(t)
	createAsset(t, e, "PXE-NodeA", "192.0.2.200", "SuperSecret123") // id=1，IPMI + 有凭据

	// 首次 POST（无 confirm）→ #dialog-slot 确认片段。
	w := req(t, e.router, http.MethodPost, "/assets/1/pxe/boot-once", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="dialog-slot"`) {
		t.Fatalf("E-63 首次 POST 必须 200 + #dialog-slot，得到 %d", w.Code)
	}

	// confirm=1 → #pxe-tasks 片段 + OK-PXE-07 / OK-PXE-08 双成功 Toast。
	w = req(t, e.router, http.MethodPost, "/assets/1/pxe/boot-once", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "confirm", "1")), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("E-63 confirm=1 应 200，得到 %d", w.Code)
	}
	if !contains(w.Body.String(), `id="pxe-tasks"`) {
		t.Fatal("E-63 成功必须渲染 #pxe-tasks 片段")
	}
	trig := w.Header().Get("HX-Trigger")
	// 双成功 Toast（脱敏文案，固定枚举）：以 "success" 出现两次判定两者俱在。
	if strings.Count(trig, "success") < 2 {
		t.Fatalf("E-63 成功必须同时携带 OK-PXE-07 与 OK-PXE-08 两个 success Toast，得到 %q", trig)
	}
	if !contains(w.Body.String(), `id="dialog-slot"`) {
		t.Fatal("E-63 成功必须 OOB 清空 #dialog-slot")
	}
	// 脱敏：成功响应（含 Toast 与任务片段）绝不出现资产名 / BMC IP / 口令原文。
	body := w.Body.String() + trig
	for _, leak := range []string{"PXE-NodeA", "192.0.2.200", "SuperSecret123"} {
		if contains(body, leak) {
			t.Fatalf("E-63 成功响应泄露敏感信息 %q", leak)
		}
	}
}

// TestPxe_E63_NoCredentialRejected 验证 E-63 前置：无凭据资产拒绝下发（T-82）。
func TestPxe_E63_NoCredentialRejected(t *testing.T) {
	e := newTestEnv(t)
	// 创建无口令资产（HasCredential=false）→ id=1。
	w := req(t, e.router, http.MethodPost, "/assets", testHost, csrfHeader(e),
		formBody(url.Values{
			"name": {"NoCred"}, "bmc_ip": {"192.0.2.201"}, "protocol": {"IPMI"},
			"username": {"admin"}, "password": {""}, "group": {"G"}, "port": {"623"},
		}), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("创建无凭据资产应 200，得到 %d", w.Code)
	}
	w = req(t, e.router, http.MethodPost, "/assets/1/pxe/boot-once", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "confirm", "1")), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("E-63 无凭据拒绝必须 200（D-05），得到 %d", w.Code)
	}
	if !contains(w.Body.String(), Text("T-82")) {
		t.Fatal("E-63 无凭据必须 T-82 Toast")
	}
}

// TestPxe_E63_InvalidID 验证 E-63 非法资产 id → 404（非 htmx 直连口径）。
func TestPxe_E63_InvalidID(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodPost, "/assets/0/pxe/boot-once", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "confirm", "1")), "application/x-www-form-urlencoded")
	if w.Code != http.StatusNotFound {
		t.Fatalf("E-63 非法 id 应 404，得到 %d", w.Code)
	}
}

// TestPxe_E64_E65_TasksPollEmptyState 验证 E-64/E-65 轮询空态返回片段而非 Toast。
func TestPxe_E64_E65_TasksPollEmptyState(t *testing.T) {
	e := newTestEnv(t)
	for _, path := range []string{"/pxe/tasks", "/pxe/tasks/status"} {
		w := req(t, e.router, http.MethodPost, path, testHost, csrfHeader(e),
			formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
		if w.Code != http.StatusOK {
			t.Fatalf("%s 应 200，得到 %d", path, w.Code)
		}
		if !contains(w.Body.String(), `id="pxe-tasks"`) {
			t.Fatalf("%s 空态必须返回 #pxe-tasks 片段", path)
		}
		// 轮询空态/点查绝不得产生 Toast（避免 5s 轮询弹窗）。
		if w.Header().Get("HX-Trigger") != "" {
			t.Fatalf("%s 轮询不得带 HX-Trigger", path)
		}
	}
}

// TestPxe_E66_CancelEmptyAndValid 验证 E-66 空 task_id(T-83)、未确认返确认页、
// 确认后「终止任务」→ #pxe-tasks + 成功 Toast。
func TestPxe_E66_CancelEmptyAndValid(t *testing.T) {
	e := newTestEnv(t)
	// 空 task_id → T-83 Toast（200）。
	w := req(t, e.router, http.MethodPost, "/pxe/tasks/cancel", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !contains(w.Body.String(), Text("T-83")) {
		t.Fatalf("E-66 空 task_id 必须 200 + T-83，得到 %d", w.Code)
	}
	// 有 task_id、无 confirm → 返回二次确认片段（不动任务）。
	w = req(t, e.router, http.MethodPost, "/pxe/tasks/cancel", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "task_id", "task-1")), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !contains(w.Body.String(), "task-settle") {
		t.Fatalf("E-66 未确认时应 200 + task-settle 确认页，得到 %d", w.Code)
	}
	// 确认后的终止任务 → #pxe-tasks + 成功 Toast。
	w = req(t, e.router, http.MethodPost, "/pxe/tasks/cancel", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "task_id", "task-1", "confirm", "1")),
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="pxe-tasks"`) {
		t.Fatalf("E-66 确认终止任务应 200 + #pxe-tasks，得到 %d", w.Code)
	}
	if !contains(w.Header().Get("HX-Trigger"), "success") {
		t.Fatal("E-66 成功必须 HX-Trigger showToast(success)")
	}
}

// TestPxe_Guards_MethodCSRFAndHost 验证 M4 路由守卫：方法 / CSRF / Host。
func TestPxe_Guards_MethodCSRFAndHost(t *testing.T) {
	e := newTestEnv(t)
	cases := []struct {
		method, path, host string
		headers            map[string]string
		want               int
	}{
		// GET 打 POST-only 端点 → 405（方法守卫）。
		{http.MethodGet, "/pxe/service/enable", testHost, nil, 405},
		{http.MethodGet, "/pxe/tasks", testHost, nil, 405},
		{http.MethodGet, "/pxe/service/optin", testHost, nil, 405},
		{http.MethodGet, "/pxe/install/once", testHost, nil, 405},
		// 缺 CSRF → 403（POST 写端点）。
		{http.MethodPost, "/pxe/service/status", testHost, nil, 403},
		{http.MethodPost, "/pxe/config", testHost, nil, 403},
		{http.MethodPost, "/pxe/service/optin", testHost, nil, 403},
		{http.MethodPost, "/pxe/install/once", testHost, nil, 403},
		// 非法 Host → 400（含 E-50 GET）。
		{http.MethodGet, "/pxe", "evil.com", nil, 400},
		{http.MethodPost, "/pxe/service/status", "evil.com", csrfHeader(e), 400},
		// 合法 → 200。
		{http.MethodGet, "/pxe", testHost, nil, 200},
	}
	for _, tc := range cases {
		w := req(t, e.router, tc.method, tc.path, tc.host, tc.headers, nil, "")
		if w.Code != tc.want {
			t.Fatalf("%s %s Host=%s → %d，期望 %d", tc.method, tc.path, tc.host, w.Code, tc.want)
		}
	}
}

// TestPxe_NilPXE_T70Fallback 验证 a.pxe==nil 时业务端点一律 T-70 Toast（200）。
func TestPxe_NilPXE_T70Fallback(t *testing.T) {
	e := newTestEnvNoPXE(t)
	for _, path := range []string{
		"/pxe/service/status", "/pxe/config", "/pxe/resources",
		"/pxe/tasks", "/pxe/iso/list",
	} {
		w := req(t, e.router, http.MethodPost, path, testHost, csrfHeader(e),
			formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
		if w.Code != http.StatusOK {
			t.Fatalf("%s (a.pxe==nil) 必须 200，得到 %d", path, w.Code)
		}
		if !contains(w.Body.String(), Text("T-70")) {
			t.Fatalf("%s (a.pxe==nil) 必须 T-70 Toast", path)
		}
	}
}

func TestPxe_LegacyInstallEntrypointsRemoved(t *testing.T) {
	e := newTestEnv(t)
	// 老脚本端点 + 单台一键装机 + 批量装机都在阶段 4 下线：POST 一律 404。
	for _, path := range []string{
		"/pxe/script/generate", "/pxe/script/preview",
		"/pxe/install/once", "/batch/install",
	} {
		w := req(t, e.router, http.MethodPost, path, testHost, csrfHeader(e),
			formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
		if w.Code != http.StatusNotFound {
			t.Fatalf("老入口 %s 应已下线（404），得到 %d", path, w.Code)
		}
	}
	// 新链路四个入口必须仍在（不该 404）；具体业务失败由各自契约用例覆盖。
	for _, path := range []string{
		"/pxe/admission/upsert", "/pxe/admission/prepare",
		"/pxe/admission/boot", "/pxe/tasks/reissue",
	} {
		w := req(t, e.router, http.MethodPost, path, testHost, csrfHeader(e),
			formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
		if w.Code == http.StatusNotFound {
			t.Fatalf("新链路端点 %s 不应下线", path)
		}
	}
}

// failingVerifyPXE 模拟 E-56 校验失败但完整返回逐项结果（pxe.Verify 的真实语义）。
type failingVerifyPXE struct{ stubPXE }

func (failingVerifyPXE) Verify() (pxe.VerifyResult, error) {
	return pxe.VerifyResult{
		OK: false, Code: pxe.CodeManifest, Summary: "校验未通过",
		Items: []pxe.ResourceEntry{
			{Name: "boot/undionly.kpxe", Kind: "gpl_binary", VerifyStatus: "校验失败", Present: true},
			{Name: "iso/aaaaaaaaaaaa/kylin.iso", Kind: "iso", VerifyStatus: "缺失", Present: false},
			{Name: "answer/ok.ks", Kind: "answer", VerifyStatus: "校验通过", Present: true},
		},
	}, pxe.NewErr(pxe.CodeManifest)
}

func TestPxe_VerifyFailureReturnsFragmentAndFailedItems(t *testing.T) {
	// Go 侧明细过滤：所有「校验失败 / 缺失」项都要透出，不限于 gpl_binary。
	failed := pxeFailedResourceItems([]pxe.ResourceEntry{
		{Name: "boot/undionly.kpxe", Kind: "gpl_binary", VerifyStatus: "校验失败", Present: true},
		{Name: "iso/aaaaaaaaaaaa/kylin.iso", Kind: "iso", VerifyStatus: "缺失", Present: false},
		{Name: "answer/ok.ks", Kind: "answer", VerifyStatus: "校验通过", Present: true},
		{Name: "answer/unchecked.ks", Kind: "answer", VerifyStatus: "未校验", Present: true},
	})
	if len(failed) != 2 || failed[0].Name != "boot/undionly.kpxe" ||
		failed[1].Name != "iso/aaaaaaaaaaaa/kylin.iso" {
		t.Fatalf("失败明细过滤不符: %+v", failed)
	}

	e := newTestEnv(t)
	e.app.SetPXE(failingVerifyPXE{})
	w := req(t, e.router, http.MethodPost, "/pxe/resources/verify", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("E-56 失败也必须 200（D-05），得到 %d", w.Code)
	}
	// 失败时片段必须随错误 Toast 一起回，用户才看得到失败项明细。
	if !contains(w.Body.String(), `id="pxe-resources"`) {
		t.Fatal("E-56 失败必须返回 #pxe-resources 片段")
	}
	if !contains(w.Header().Get("HX-Trigger"), `"level":"error"`) {
		t.Fatal("E-56 失败必须 HX-Trigger error Toast")
	}
	if !contains(w.Body.String(), "校验未通过") {
		t.Fatal("Verify 返回的 Summary 必须透出到片段")
	}
}

func TestPxe_ISOTemplateParsesISOSha12(t *testing.T) {
	out := map[string]string{}
	if !parseISOTemplate(`{"os_key":"kylin","iso_sha256":"abcd","iso_sha12":"0123456789ab"}`, out) {
		t.Fatal("合法 ISO 模板应解析成功")
	}
	if out["os_type"] != "kylin" || out["target_os"] != "kylin" ||
		out["iso_sha12"] != "0123456789ab" {
		t.Fatalf("ISO 模板字段未贯通: %+v", out)
	}
	for _, bad := range []string{
		"", "0123456789ABCDEF", "0123456789a", "0123456789abc",
		"0123456789a_", "../../etc/passwd", "0123456789a\n",
	} {
		out := map[string]string{}
		body, _ := json.Marshal(map[string]string{"os_key": "kylin", "iso_sha12": bad})
		if !parseISOTemplate(string(body), out) {
			t.Fatalf("非法 iso_sha12 %q 不应导致模板整体失败", bad)
		}
		if _, ok := out["iso_sha12"]; ok {
			t.Fatalf("非法 iso_sha12 %q 不应写入 out", bad)
		}
	}
}

// --- 小工具 ---

func contains(s, sub string) bool { return strings.Contains(s, sub) }
func trimSpace(s string) string   { return strings.TrimSpace(s) }

// makeV 构造 url.Values（含 csrf_token 等），供 POST 表单复用。
func makeV(pairs ...string) url.Values {
	v := url.Values{}
	for i := 0; i+1 < len(pairs); i += 2 {
		v.Set(pairs[i], pairs[i+1])
	}
	return v
}
