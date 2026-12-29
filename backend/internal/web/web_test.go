package web

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/asset"
	"oob-m1/internal/audit"
	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/ipmi"
	"oob-m1/internal/pipeline"
	"oob-m1/internal/probe"
	"oob-m1/internal/profile"
	"oob-m1/internal/pxe"
	"oob-m1/internal/redfish"
	"oob-m1/internal/store"
)

// stubIPMI 是 ipmiOps 的测试桩：返回固化成功样本，覆盖 web 层装配与契约断言，
// 不触达真实 BMC。M2 handler 级契约测试另行注入更精细的桩/loopback。
type stubIPMI struct{}

func (stubIPMI) Power(id int64, action string) (ipmi.PowerResult, error) {
	return ipmi.PowerResult{Action: action, Status: "ok", Detail: "ok"}, nil
}
func (stubIPMI) Sensors(id int64) (ipmi.SensorResult, error) {
	return ipmi.SensorResult{Status: "ok", Detail: "ok"}, nil
}
func (stubIPMI) FRU(id int64) (ipmi.FruResult, error) {
	return ipmi.FruResult{Status: "ok", Detail: "ok"}, nil
}
func (stubIPMI) SolStart(id int64) (ipmi.SolSession, error) {
	return ipmi.SolSession{AssetID: id, Status: "active"}, nil
}
func (stubIPMI) SolInput(id int64, key []byte) error                        { return nil }
func (stubIPMI) SolStop(id int64) error                                     { return nil }
func (stubIPMI) SolStream(id int64, w http.ResponseWriter, r *http.Request) {}
func (stubIPMI) GetSession(id int64) (ipmi.SolSession, bool) {
	return ipmi.SolSession{}, false
}
func (stubIPMI) SetBootHddOnce(id int64) (ipmi.BootResult, error) {
	return ipmi.BootResult{Status: "ok", Detail: "ok"}, nil
}

// stubRedfish 是 redfishOps 的测试桩：返回固化成功样本，覆盖 web 层装配，
// 不触达真实 BMC。M3 handler 级契约测试另行注入真实 *redfish.Service + fakeClient。
type stubRedfish struct{}

func (stubRedfish) Discover(id int64) (redfish.DiscoveryResult, error) {
	return redfish.DiscoveryResult{Status: "ok", Detail: "ok", RedfishVersion: "1.0.0"}, nil
}
func (stubRedfish) Power(id int64, action string) (redfish.PowerResult, error) {
	return redfish.PowerResult{Action: action, Status: "ok", Detail: "ok", CurrentPowerState: "On"}, nil
}
func (stubRedfish) Thermal(id int64) (redfish.ThermalResult, error) {
	return redfish.ThermalResult{Status: "ok", Detail: "ok", PowerState: "On", Health: "OK"}, nil
}
func (stubRedfish) Logs(id int64) (redfish.LogResult, error) {
	return redfish.LogResult{Status: "ok", Detail: "ok"}, nil
}
func (stubRedfish) Inventory(id int64) (redfish.InventoryResult, error) {
	return redfish.InventoryResult{Status: "ok", Detail: "ok"}, nil
}
func (stubRedfish) VMediaList(id int64) (redfish.VirtualMediaResult, error) {
	return redfish.VirtualMediaResult{Status: "ok", Detail: "ok"}, nil
}
func (stubRedfish) VMediaInsert(id int64, vmID, imageURI string) (redfish.VirtualMediaResult, error) {
	return redfish.VirtualMediaResult{Status: "ok", Detail: "ok"}, nil
}
func (stubRedfish) VMediaEject(id int64, vmID string) (redfish.VirtualMediaResult, error) {
	return redfish.VirtualMediaResult{Status: "ok", Detail: "ok"}, nil
}
func (stubRedfish) FirmwareInventory(id int64) (redfish.FirmwareResult, error) {
	return redfish.FirmwareResult{Status: "ok", Detail: "ok"}, nil
}
func (stubRedfish) FirmwareUpdate(id int64, imageURI string) (redfish.FirmwareResult, error) {
	return redfish.FirmwareResult{Status: "ok", Detail: "ok", UpdateStatus: "Accepted"}, nil
}
func (stubRedfish) BootState(id int64) (redfish.BootStateResult, error) {
	return redfish.BootStateResult{
		Status: "ok", Detail: "ok", PowerState: "On",
		BootEnabled: "Once", BootTarget: "Pxe", BootMode: "UEFI",
	}, nil
}

// stubPXE 是 pxeOps 的测试桩：返回固化成功样本，覆盖 web 层装配与 E-50~E-66
// handler 级契约测试，不触达真实 DHCP/TFTP/HTTP 监听、不解密任何凭据。
// 注入方式同 stubIPMI / stubRedfish：保持 New 五参不变，经 app.SetPXE 注入。
type stubPXE struct{ versionlessSha string }

func (stubPXE) Console() (pxe.ConsoleView, error) {
	return pxe.ConsoleView{
		Service:              pxe.ServiceStatus{State: "已停用", DHCPMode: "off"},
		Config:               pxe.DefaultConfig(),
		ResourceCount:        3,
		TaskCount:            0,
		OptInEnabled:         false,
		ExposedHint:          "装机服务未启用",
		ProgressBoundaryHint: "本工具仅展示服务端可观测的引导阶段。",
	}, nil
}
func (stubPXE) Enable(cfg pxe.PXEConfig, confirm string) (pxe.ServiceStatus, error) {
	return pxe.ServiceStatus{State: "运行中", DHCPMode: cfg.DHCPMode, ListenerSummary: "192.168.17.1:67(dhcp) 192.168.17.1:69(tftp) 192.168.17.1:8081(http)"}, nil
}
func (stubPXE) Disable(confirm string) (pxe.ServiceStatus, error) {
	return pxe.ServiceStatus{State: "已停用", DHCPMode: "off"}, nil
}
func (stubPXE) Status() (pxe.ServiceStatus, error) {
	return pxe.ServiceStatus{State: "运行中", DHCPMode: "off", ListenerSummary: "192.168.17.1:67(dhcp) 192.168.17.1:69(tftp) 192.168.17.1:8081(http)"}, nil
}
func (stubPXE) Config() (pxe.PXEConfig, error)     { return pxe.DefaultConfig(), nil }
func (stubPXE) SaveConfig(cfg pxe.PXEConfig) error { return nil }
func (stubPXE) Resources() ([]pxe.ResourceEntry, error) {
	return []pxe.ResourceEntry{
		{Name: "ipxe.efi", Arch: "x86_64", Version: "1.21.1", License: "GPL-2.0", Source: "self", Kind: "efi", Present: true, VerifyStatus: "已就位", ExpectedSHA256: "aabbcc", HMACSHA256: "ddeeff"},
		{Name: "boot/undionly.kpxe", Arch: "bios-x86", Version: "官方发布版", License: "GPLv2", Source: "https://ipxe.org/ (用户自备，工具不分发)", Kind: "gpl_binary", Present: true, VerifyStatus: "已就位", ExpectedSHA256: "aabbcc"},
	}, nil
}
func (stubPXE) Verify() (pxe.VerifyResult, error) {
	return pxe.VerifyResult{OK: true, Items: []pxe.ResourceEntry{{Name: "ipxe.efi", Present: true, VerifyStatus: "校验通过"}}, MissingGPL: false, Summary: "全部就位"}, nil
}
func (stubPXE) Templates() ([]pxe.TemplateEntry, error) {
	return []pxe.TemplateEntry{
		{Name: "kickstart.ks", Kind: "kickstart", Description: "CentOS/RHEL"},
		{Name: "preseed.cfg", Kind: "preseed", Description: "Debian/Ubuntu"},
	}, nil
}
func (stubPXE) RenderTemplate(name string, vars map[string]string) (pxe.RenderResult, error) {
	return pxe.RenderResult{Name: name, Sha256: "2233", Text: "rendered-answer-file"}, nil
}
func (stubPXE) ImportISO(src pxe.ISOInput) (pxe.ImportResult, error) {
	return pxe.ImportResult{
		OK:        true,
		Artifacts: []pxe.ISOEntry{{Name: "vmlinuz", Kind: "kernel", Size: 1024, Sha256: "4455"}},
		Summary:   "提取内核成功",
	}, nil
}
func (stubPXE) ReplaceDebianBootArtifacts(in pxe.DebianBootInput) (pxe.ImportResult, error) {
	return pxe.ImportResult{OK: true, Summary: "已替换 Debian 引导件"}, nil
}
func (stubPXE) ImportGPLAsset(name string, data []byte) (pxe.ImportResult, error) {
	return pxe.ImportResult{
		OK:        true,
		Artifacts: []pxe.ISOEntry{{Name: "undionly.kpxe", Kind: "gpl_binary", Size: 1024, Sha256: "6677"}},
		Summary:   "已导入并回填 SHA256",
	}, nil
}
func (stubPXE) ISOList() ([]pxe.ISOEntry, error) {
	return []pxe.ISOEntry{{RelName: "iso/aaaaaaaaaaaa/vmlinuz", Name: "vmlinuz", Kind: "kernel", Size: 1024, Sha256: "4455"}}, nil
}
func (stubPXE) DeleteISOResource(name string) error { return nil }
func (s stubPXE) ISOMeta(sha12 string) (store.ISOMetaRow, error) {
	if s.versionlessSha != "" && sha12 == s.versionlessSha {
		return store.ISOMetaRow{Sha12: sha12, Display: "Kylin Linux Advanced Server"}, nil
	}
	return store.ISOMetaRow{Sha12: sha12, Build: 17763, Version: "2019", Display: "Windows Server 2019", Source: store.ISOMetaSourceWIMXML}, nil
}
func (stubPXE) RedetectISOMeta(sha12 string) (store.ISOMetaRow, error) {
	return store.ISOMetaRow{Sha12: sha12, Build: 17763, Version: "2019", Display: "Windows Server 2019", Source: store.ISOMetaSourceWIMXML}, nil
}
func (stubPXE) SetManualISOMeta(sha12 string, build int, version string) (store.ISOMetaRow, error) {
	return store.ISOMetaRow{Sha12: sha12, Build: int64(build), Version: version, Display: "manual", Source: store.ISOMetaSourceManual}, nil
}
func (stubPXE) DebianBootPairing(isoSha12 string) (pxe.DebianBootPairing, error) {
	return pxe.DebianBootPairing{State: pxe.BootPairUnregistered}, nil
}
func (stubPXE) DriverPackages(build int, arch, display string) ([]pxe.DriverPackage, error) {
	return nil, nil
}
func (stubPXE) DriverPackagesForMedia(targets []pxe.INFMediaTarget) ([]pxe.DriverPackage, error) {
	return nil, nil
}
func (stubPXE) ImportDriverPackage(fileName string, data []byte) (pxe.DriverPackage, error) {
	return pxe.DriverPackage{Name: "stub-driver", Valid: true}, nil
}
func (stubPXE) DeleteDriverPackage(name string) error { return nil }
func (stubPXE) RevalidateDrivers(name string, build int, arch, display string) ([]pxe.DriverPackage, error) {
	return nil, nil
}
func (stubPXE) RevalidateDriversForMedia(name string, targets []pxe.INFMediaTarget) ([]pxe.DriverPackage, error) {
	return nil, nil
}
func (stubPXE) ReseedBundledGPLAssets() (int, int) { return 0, 0 }
func (stubPXE) ListBootTargets() []pxe.BootTarget  { return nil }

// ---- 阶段 3 ② 准入清单（测试桩：恒定成功样本，不触达监听 / 库）----
func (stubPXE) UpsertAdmission(in pxe.AdmissionInput) (pxe.BootTarget, error) {
	return pxe.BootTarget{MAC: "00:0c:29:85:df:35", IP: firstNonEmpty(in.IP, "192.168.17.98"), Hostname: in.Hostname, AssetID: in.AssetID, Once: true}, nil
}
func (stubPXE) ModifyAdmission(in pxe.AdmissionInput) (pxe.BootTarget, error) {
	return pxe.BootTarget{MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", Hostname: in.Hostname, Once: true}, nil
}
func (stubPXE) DeleteAdmission(mac string) error { return nil }
func (stubPXE) AssignPlan(mac string, planID int64) (pxe.BootTarget, error) {
	return pxe.BootTarget{MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", PlanID: planID, Once: true}, nil
}
func (stubPXE) AdmissionLocked(mac string) bool { return false }
func (stubPXE) AdmissionCount() (int, int)      { return 1, pxe.MaxAdmissionTargets() }
func (stubPXE) ClearPlan(mac string) (pxe.BootTarget, error) {
	return pxe.BootTarget{MAC: "00:0c:29:85:df:35", IP: "192.168.17.98", Once: true}, nil
}
func (stubPXE) PoolUsage() (int, int) { return 3, pxe.MaxAdmissionTargets() }

func firstNonEmpty(v, fallback string) string {
	if v != "" {
		return v
	}
	return fallback
}
func (stubPXE) SetBootPxeOnce(assetID int64, protocol string) (pxe.BootResult, error) {
	return pxe.BootResult{Status: "ok", Detail: "T-82", TaskID: "task-1", Stage: "已下发"}, nil
}
func (stubPXE) Preflight() pxe.PreflightResult {
	return pxe.PreflightResult{
		GPL: true, NextServer: true, DHCPMode: "proxy", DHCPSelfTest: true,
		Messages: []string{"引导链预检通过"},
	}
}
func (stubPXE) Tasks() ([]pxe.TaskView, error) {
	return []pxe.TaskView{
		{ID: "task-1", AssetID: 1, Protocol: "IPMI", Stage: "booting", StageLabel: "引导中", CreatedAt: "2026-01-01T00:00:00Z", UpdatedAt: "2026-01-01T00:00:05Z", HasTimeout: false},
	}, nil
}
func (stubPXE) TaskStatus(id string) (pxe.TaskView, error) {
	return pxe.TaskView{ID: id, AssetID: 1, Protocol: "IPMI", Stage: "booting", StageLabel: "引导中"}, nil
}
func (stubPXE) CancelTask(id string) error                { return nil }
func (stubPXE) SupersedeOtherTasks(keepTaskID string) int { return 0 }
func (stubPXE) PrepareInstall(in pxe.InstallInput) (pxe.InstallPlan, error) {
	return pxe.InstallPlan{
		ChainName:  "boot/boot.ipxe",
		MenuName:   "menu/test.ipxe.cfg",
		AnswerName: "answer/test.ks",
		KernelName: "iso/aaaa/vmlinuz",
		InitrdName: "iso/bbbb/initrd.img",
		LoaderName: "boot/undionly.kpxe",
		BaseURL:    "http://127.0.0.1:8081/",
		Registered: []string{"boot/boot.ipxe", "menu/test.ipxe.cfg", "answer/test.ks"},
		Summary:    "已生成引导链",
		RepoReady:  true,
	}, nil
}
func (stubPXE) RegisterInstallTask(assetID int64, protocol string) string { return "pxe-stub-task" }
func (stubPXE) RegisterInstallTaskFor(macHex, ip string, assetID int64, protocol string) string {
	return "pxe-stub-task"
}
func (stubPXE) RegisterInstallTaskWithContext(macHex, ip string, assetID int64, protocol string, ctx pxe.ClaimContext) string {
	return "pxe-stub-task"
}
func (stubPXE) DiagNotApplicable() map[string]bool { return map[string]bool{} }
func (stubPXE) ClaimByMAC(macRaw string) error     { return nil }
func (stubPXE) PreviewInstall(in pxe.InstallInput) (pxe.InstallPlan, error) {
	return stubPXE{}.PrepareInstall(in)
}
func (stubPXE) SetOptIn(on bool, confirm string) (pxe.ServiceStatus, error) {
	return pxe.ServiceStatus{State: "disabled", OptIn: on}, nil
}
func (stubPXE) ReleaseTarget(macHex string) bool { return true }
func (stubPXE) ClearAllTargets()                 {}
func (stubPXE) AbortActiveTasks() int            { return 0 }
func (stubPXE) CancelTaskSettle(id string) (pxe.TaskSettle, error) {
	return pxe.TaskSettle{MAC: "000c29aabbcc", Artifacts: 3, LeaseReleased: true, AdmissionKept: true}, nil
}
func (stubPXE) RetryTask(id string) (string, error) { return "pxe-retry-1", nil }

// standalone 单目标静态租约 / 启动诊断：web 层只按契约调用，桩恒成功、不触达监听。
func (stubPXE) SetSingleTarget(t pxe.TargetLease) error { return nil }
func (stubPXE) ClearSingleTarget()                      {}
func (stubPXE) LastStartError() string                  { return "" }
func (stubPXE) Diagnostics() map[string]int             { return map[string]int{} }
func (stubPXE) LastLeaseSkip() pxe.LeaseSkipInfo        { return pxe.LeaseSkipInfo{} }

// MenuTemplateTexts 返回三份示例正文，键与 *pxe.Service 的模板文件名一致。
func (stubPXE) MenuTemplateTexts() map[string]string {
	return map[string]string{
		"install_menu.txt":         "#!ipxe\n# stub",
		"install_menu_ubuntu.txt":  "#!ipxe\n# stub",
		"install_menu_windows.txt": "#!ipxe\n# stub",
	}
}

const testHost = "127.0.0.1:8080"

type testEnv struct {
	app    *App
	router http.Handler
	dbPath string
	sink   *audit.Sink
	pipe   *pipeline.Service
}

// fakeM5Runner 是 M5 批量编排的测试执行器：恒定成功、零网络、零凭据访问，
// 使契约测试只验证 web 层装配与守卫，不触达真实 BMC / 不解密任何口令。
type fakeM5Runner struct{}

func (fakeM5Runner) RunItem(_ context.Context, _ pipeline.ItemSpec) pipeline.RunResult {
	return pipeline.RunResult{OK: true, Stage: pipeline.ItemOK}
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = byte(i + 3)
	}
	t.Setenv(config.EnvMasterKey, base64.StdEncoding.EncodeToString(raw))
	mk, err := cred.LoadMasterKey(config.Config{})
	if err != nil {
		t.Fatal(err)
	}
	dbPath := t.TempDir() + "/web-contract.db"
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
		t.Fatalf("web.New 失败（embed/ParseFS 自检）: %v", err)
	}
	// M4 注入：保持 New 五参不变，经 SetPXE 注入测试桩（不触达真实监听 / 凭据）。
	app.SetPXE(stubPXE{})
	// M5 注入：audit / profile / pipeline 均经独立 setter 装配，New 五参签名保持不变。
	// 全部使用测试替身 / 临时目录，零真实 BMC、零网络、零凭据解密。
	sink := audit.New(db)
	app.SetAudit(sink)
	reg := profile.New(t.TempDir() + "/profiles")
	if err := reg.Load(); err != nil {
		t.Fatalf("profile registry Load 失败: %v", err)
	}
	app.SetProfileRegistry(reg)
	drvReg := profile.NewDriverRegistry(t.TempDir() + "/drivers")
	if err := drvReg.Load(); err != nil {
		t.Fatalf("driver registry Load 失败: %v", err)
	}
	app.SetDriverRegistry(drvReg)
	pipe := pipeline.NewService(db, svc, nil, nil, pipeline.PipelineConfig{
		MaxConcurrency:    4,
		Retry:             pipeline.RetryPolicy{},
		AuditOnTransition: true,
	}, sink)
	pipe.SetRunner(fakeM5Runner{}) // 必须在 CreateJob 之前注入，避开默认 runner 的真实协议派发。
	app.SetPipeline(pipe)
	// t.Cleanup 为 LIFO：先关 pipeline（可能触发终态审计），再排空 audit sink，
	// 最后才执行上方注册的 db.Close()，保证 flush 时连接仍可用。
	t.Cleanup(func() {
		pipe.Close()
		sink.Shutdown(context.Background())
	})
	return &testEnv{app: app, router: app.Router(), dbPath: dbPath, sink: sink, pipe: pipe}
}

func req(t *testing.T, h http.Handler, method, path string, host string,
	headers map[string]string, body io.Reader, contentType string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(method, path, body)
	r.Host = host
	if contentType != "" {
		r.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		r.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func formBody(v url.Values) io.Reader { return strings.NewReader(v.Encode()) }

// TestPxe_ISOResourceDelete 验证删除单个资源后返回刷新后的列表片段（可重新导入），
// 以及缺 name 时按 D-05 返回 200 + T 类 Toast（绝不 4xx）。
func TestPxe_ISOResourceDelete(t *testing.T) {
	e := newTestEnv(t)

	// 成功：带 CSRF + name → 200 + #pxe-iso 片段，行内继续提供删除按钮。
	w := req(t, e.router, http.MethodPost, "/pxe/iso/delete", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token(), "name", "iso/aaaaaaaaaaaa/vmlinuz")),
		"application/x-www-form-urlencoded")
	if w.Code != http.StatusOK || !contains(w.Body.String(), `id="pxe-iso"`) {
		t.Fatalf("删除应 200 + #pxe-iso，得到 %d", w.Code)
	}
	// 空目录下片段仍要渲染整盘 ISO 表容器（有 ISO 行时行内即带删除 / 存为模板 / 查看提取物）。
	if !contains(w.Body.String(), `class="wb-table-wrap wb-iso-list"`) {
		t.Fatal("删除后刷新的清单应继续渲染 ISO 表，便于再次删除 / 重新导入")
	}

	// 缺 name → 200 + T-76 Toast（清单项非法），绝不 4xx。
	w = req(t, e.router, http.MethodPost, "/pxe/iso/delete", testHost, csrfHeader(e),
		formBody(makeV("csrf_token", e.app.csrf.Token())), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("缺 name 必须 200（D-05），得到 %d", w.Code)
	}
	if !contains(w.Body.String(), Text("T-76")) {
		t.Fatal("缺 name 必须 T-76 Toast")
	}
}

// listenLocal 在回环上由内核分配空闲端口，供「可达」探活用例连接
// （TCP 三次握手由内核完成，无需 accept）；避免与冻结的 8080 冲突。
func listenLocal(t *testing.T) (net.Listener, error) {
	t.Helper()
	return net.Listen("tcp", "127.0.0.1:0")
}

// inlineScriptRe 按主理人口径裁定 A：禁的是「script 标签体内含脚本正文」，
// 不是「出现 <script 标签」。本地 src-only 引用（标签体为空）合法且必需。
var inlineScriptRe = regexp.MustCompile(`(?is)<script\b[^>]*>(.*?)</script\s*>`)

// isJSONDataIsland 判断 <script> 标签是否为 application/json 数据岛：只承载页面数据
// （如方案/介质清单预填），不含可执行脚本正文。裁定 A 只禁可执行内联脚本，数据岛豁免。
func isJSONDataIsland(tag string) bool {
	return strings.Contains(tag, `type="application/json"`)
}

func csrfHeader(e *testEnv) map[string]string {
	return map[string]string{"X-CSRF-Token": e.app.csrf.Token()}
}

func createAsset(t *testing.T, e *testEnv, name, ip, password string) *httptest.ResponseRecorder {
	v := url.Values{
		"name": {name}, "bmc_ip": {ip}, "protocol": {"IPMI"},
		"username": {"admin"}, "password": {password},
		"group": {"机房A"}, "port": {"623"}, "tags": {"prod;idrac"},
	}
	return req(t, e.router, http.MethodPost, "/assets", testHost, csrfHeader(e),
		formBody(v), "application/x-www-form-urlencoded")
}

func TestGuards_HostMethodAndSecurityHeaders(t *testing.T) {
	e := newTestEnv(t)

	// 安全边界失败也必须携带全部统一响应头（无例外）。
	for _, tc := range []struct {
		method, path, host string
		want               int
	}{
		{http.MethodGet, "/health", "evil.com", 400},
		{http.MethodGet, "/assets", "127.0.0.1:8080.evil.com", 400},
		{http.MethodGet, "/health", "localhost:8080", 400},
		{http.MethodGet, "/assets", testHost, 200},
		{http.MethodGet, "/assets/1/probe", testHost, 405}, // 写端点 GET → 405
		{http.MethodGet, "/assets/export", testHost, 405},
		{http.MethodGet, "/assets", "127.0.0.1", 400},
	} {
		w := req(t, e.router, tc.method, tc.path, tc.host, nil, nil, "")
		if w.Code != tc.want {
			t.Fatalf("%s %s Host=%s → %d，期望 %d", tc.method, tc.path, tc.host, w.Code, tc.want)
		}
		for k, want := range map[string]string{
			"X-Content-Type-Options": "nosniff",
			"Referrer-Policy":        "no-referrer",
			"Cache-Control":          "no-store",
			"X-Frame-Options":        "DENY",
		} {
			if got := w.Header().Get(k); got != want {
				t.Fatalf("%s %s 缺少响应头 %s=%q，得到 %q", tc.method, tc.path, k, want, got)
			}
		}
		if !strings.Contains(w.Header().Get("Content-Security-Policy"), "default-src 'self'") {
			t.Fatal("所有响应必须带 CSP")
		}
	}
	// 静态资源可访问（embed 生效）。
	w := req(t, e.router, http.MethodGet, "/static/htmx.min.js", testHost, nil, nil, "")
	if w.Code != 200 || w.Body.Len() == 0 {
		t.Fatalf("embed 静态资源不可达: %d", w.Code)
	}
}

func TestCSRF_DualChannelAndZeroDataChange(t *testing.T) {
	e := newTestEnv(t)
	v := url.Values{
		"name": {"A"}, "bmc_ip": {"192.0.2.100"}, "protocol": {"IPMI"},
		"username": {"admin"}, "password": {"pw"},
	}

	// 1) 无 token → 403，零数据变更。
	w := req(t, e.router, http.MethodPost, "/assets", testHost, nil, formBody(v), "application/x-www-form-urlencoded")
	if w.Code != 403 || !strings.Contains(w.Body.String(), Text("T-11")) {
		t.Fatalf("CSRF 缺失应 403 + T-11，得到 %d", w.Code)
	}
	if w.Header().Get("HX-Retarget") != "#toast-stack" {
		t.Fatal("403 必须 HX-Retarget: #toast-stack")
	}
	assertCount(t, e, 0)

	// 2) 头通道优先 → 成功。
	w = req(t, e.router, http.MethodPost, "/assets", testHost, csrfHeader(e), formBody(v), "application/x-www-form-urlencoded")
	if w.Code != 200 {
		t.Fatalf("头通道应成功，得到 %d", w.Code)
	}
	assertCount(t, e, 1)

	// 3) 表单字段兜底通道（无 header，模拟 E-15 原生提交 / E-14 multipart）→ 成功。
	v2 := url.Values{}
	for k, vals := range v {
		v2[k] = vals
	}
	v2.Set("bmc_ip", "192.0.2.101")
	v2.Set("csrf_token", e.app.csrf.Token())
	w = req(t, e.router, http.MethodPost, "/assets", testHost, nil, formBody(v2), "application/x-www-form-urlencoded")
	if w.Code != 200 {
		t.Fatalf("CSRF 表单字段兜底通道必须生效，得到 %d（只校验 header 会让 E-15 必然 403）", w.Code)
	}
	assertCount(t, e, 2)

	// 4) 错误 token → 403 + 零数据变更。
	w = req(t, e.router, http.MethodPost, "/assets", testHost,
		map[string]string{"X-CSRF-Token": "wrong-token"}, formBody(v2), "application/x-www-form-urlencoded")
	if w.Code != 403 {
		t.Fatalf("错误 token 应 403，得到 %d", w.Code)
	}
	assertCount(t, e, 2)
}

func assertCount(t *testing.T, e *testEnv, want int) {
	t.Helper()
	w := req(t, e.router, http.MethodGet, "/ui/assets/table", testHost, nil, nil, "")
	if !strings.Contains(w.Body.String(), `id="asset-table"`) {
		t.Fatal("表格片段根缺失")
	}
	db, err := store.Open(e.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, total, err := store.List(db, store.ListQuery{})
	if err != nil {
		t.Fatal(err)
	}
	if total != want {
		t.Fatalf("资产数应为 %d，得到 %d", want, total)
	}
}

func TestD05_ValidationFailureIs200WithFormFragment(t *testing.T) {
	e := newTestEnv(t)
	v := url.Values{"name": {""}, "bmc_ip": {"192.0.2.110"}, "protocol": {"IPMI"}, "password": {""}}
	w := req(t, e.router, http.MethodPost, "/assets", testHost, csrfHeader(e), formBody(v), "application/x-www-form-urlencoded")
	if w.Code != 200 {
		t.Fatalf("D-05：V-01 失败必须 200（不是 4xx），得到 %d", w.Code)
	}
	if w.Header().Get("HX-Retarget") != "#form-slot" || w.Header().Get("HX-Reswap") != "outerHTML" {
		t.Fatal("D-05：必须 HX-Retarget: #form-slot + HX-Reswap: outerHTML（防片段根 id 嵌套重复）")
	}
	body := w.Body.String()
	if !strings.Contains(body, `id="asset-form"`) || !strings.Contains(body, Text("T-01")) {
		t.Fatal("必须返回带字段级错误的表格/表单片段")
	}
	if strings.Contains(body, `name="password" value="pw"`) {
		t.Fatal("口令框 value 必须恒空")
	}
	assertCount(t, e, 0)
}

func TestD05_DuplicateBMCIpIs200Not4xx(t *testing.T) {
	e := newTestEnv(t)
	if w := createAsset(t, e, "A", "192.0.2.120", "pw"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	v := url.Values{
		"name": {"B"}, "bmc_ip": {"192.0.2.120"}, "protocol": {"IPMI"},
		"username": {"admin"}, "password": {"pw"},
	}
	w := req(t, e.router, http.MethodPost, "/assets", testHost, csrfHeader(e), formBody(v), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-03")) {
		t.Fatalf("唯一键冲突必须 200 + T-03 表单片段，得到 %d", w.Code)
	}
	assertCount(t, e, 1)
}

func TestV12_ReadOnlyFieldsSilentlyIgnored(t *testing.T) {
	e := newTestEnv(t)
	v := url.Values{
		"name": {"=1+1"}, "bmc_ip": {"192.0.2.130"}, "protocol": {"redfish"},
		"username": {"admin"}, "password": {"pw"}, "group": {"G"}, "port": {"8443"},
		"tags": {"a;b"},
		// 只读字段尝试篡改，必须静默忽略
		"id": {"999"}, "created_at": {"2000-01-01T00:00:00Z"},
		"updated_at": {"2000-01-01T00:00:00Z"}, "probe_status": {"可达"},
		"last_probe_at": {"2000-01-01T00:00:00Z"}, "password_enc": {"RAW"},
		"has_credential": {"已设置"},
	}
	w := req(t, e.router, http.MethodPost, "/assets", testHost, csrfHeader(e), formBody(v), "application/x-www-form-urlencoded")
	if w.Code != 200 {
		t.Fatalf("只读字段应静默忽略且创建成功，得到 %d", w.Code)
	}
	db, _ := store.Open(e.dbPath)
	defer db.Close()
	rows, total, _ := store.List(db, store.ListQuery{})
	if total != 1 {
		t.Fatalf("应仅 1 行，得到 %d", total)
	}
	got := rows[0]
	if got.ID == 999 || got.ProbeStatus != "未探测" || got.Protocol != "Redfish" || got.Port != "8443" {
		t.Fatalf("只读字段被写入或归一错误: %+v", got)
	}
}

func TestEdit_EmptyPasswordKeepsCiphertextByteForByte(t *testing.T) {
	e := newTestEnv(t)
	createAsset(t, e, "A", "192.0.2.140", "SuperSecret123")
	db, _ := store.Open(e.dbPath)
	defer db.Close()
	before, err := store.GetPasswordEnc(db, 1)
	if err != nil || !strings.HasPrefix(before, "OOBAGE1:") {
		t.Fatalf("密文应为 OOBAGE1 信封，得到 err=%v", err)
	}
	v := url.Values{
		"name": {"改名后"}, "bmc_ip": {"192.0.2.140"}, "protocol": {"IPMI"},
		"username": {"admin"}, "password": {""}, "group": {"G2"},
	}
	w := req(t, e.router, http.MethodPost, "/assets/1/update", testHost, csrfHeader(e), formBody(v), "application/x-www-form-urlencoded")
	if w.Code != 200 {
		t.Fatalf("编辑应成功，得到 %d", w.Code)
	}
	after, _ := store.GetPasswordEnc(db, 1)
	if after != before {
		t.Fatal("编辑口令留空必须保持原 password_enc 逐字节不变（AC-11）")
	}
	raw, _ := os.ReadFile(e.dbPath)
	if bytes.Contains(raw, []byte("SuperSecret123")) {
		t.Fatal("数据库全文不得出现明文口令")
	}
}

func TestHealth_JSONWhitelistHasExactlyFiveKeys(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/health", testHost, nil, nil, "")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("/health 应返回 JSON 200，得到 %d", w.Code)
	}
	var m map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &m); err != nil {
		t.Fatal(err)
	}
	if len(m) != 5 {
		t.Fatalf("白名单键集合必须恰为 5 个，得到 %v", m)
	}
	for _, k := range []string{"status", "version", "db", "key", "time"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("缺少键 %s", k)
		}
	}
	blob := w.Body.String()
	for _, leak := range []string{"OOB_MASTER_KEY", "OOBAGE", "password_enc", "password", "csrf", "oob-m1.db", ".db"} {
		if strings.Contains(strings.ToLower(blob), strings.ToLower(leak)) {
			t.Fatalf("/health 泄露敏感信息 %q", leak)
		}
	}
}

func TestSortWhitelist_InjectionFallsBackWithoutError(t *testing.T) {
	e := newTestEnv(t)
	for _, ip := range []string{"192.0.2.150", "192.0.2.151", "192.0.2.152"} {
		createAsset(t, e, "A", ip, "pw")
	}
	for _, evil := range []string{"password_enc", "name;DROP TABLE assets", "username", "1"} {
		w := req(t, e.router, http.MethodGet,
			"/ui/assets/table?sort="+url.QueryEscape(evil), testHost, nil, nil, "")
		if w.Code != 200 || !strings.Contains(w.Body.String(), `id="asset-table"`) {
			t.Fatalf("sort=%q 应回退默认且正常渲染，得到 %d", evil, w.Code)
		}
	}
}

func TestCSV_ExportDualChannelAndClosedLoopReimport(t *testing.T) {
	e := newTestEnv(t)
	createAsset(t, e, "=1+1", "192.0.2.160", "SuperSecret123")
	createAsset(t, e, "B", "192.0.2.161", "")

	// E-15：仅带 csrf_token 表单字段、无 X-CSRF-Token 头的原生提交。
	form := url.Values{"csrf_token": {e.app.csrf.Token()}, "sort": {"updated_at_desc"}}
	w := req(t, e.router, http.MethodPost, "/assets/export", testHost, nil,
		formBody(form), "application/x-www-form-urlencoded")
	if w.Code != 200 {
		t.Fatalf("E-15 双通道兜底必须 200，得到 %d（只校验 header 会 403）", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal("导出必须 Content-Disposition: attachment")
	}
	if !bytes.HasPrefix(w.Body.Bytes(), []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("导出必须带 UTF-8 BOM")
	}
	records, err := csv.NewReader(bytes.NewReader(w.Body.Bytes()[3:])).ReadAll()
	if err != nil || len(records) != 3 || len(records[0]) != len(assetExportColumnsForTest()) {
		t.Fatalf("导出列数/行数错误: rows=%d err=%v", len(records), err)
	}
	exported := w.Body.Bytes()
	for _, leak := range []string{"SuperSecret123", "OOBAGE", "password_enc", "has_credential"} {
		if bytes.Contains(exported, []byte(leak)) {
			t.Fatalf("导出泄露 %q", leak)
		}
	}
	if !bytes.Contains(exported, []byte("'=1+1")) {
		t.Fatal("公式注入值必须前置单引号")
	}

	// E-14：把 14 列导出文件原样再导入 → 只读列忽略、全部 skip、记录数不变、无重复。
	for round := 1; round <= 2; round++ {
		var buf bytes.Buffer
		mw := multipart.NewWriter(&buf)
		_ = mw.WriteField("csrf_token", e.app.csrf.Token())
		part, err := mw.CreateFormFile("file", "assets.csv")
		if err != nil {
			t.Fatal(err)
		}
		_, _ = part.Write(exported)
		_ = mw.Close()
		w = req(t, e.router, http.MethodPost, "/assets/import", testHost, nil,
			&buf, mw.FormDataContentType())
		if w.Code != 200 {
			t.Fatalf("第 %d 轮导入必须 200（D-05），得到 %d", round, w.Code)
		}
		if w.Header().Get("HX-Retarget") != "#import-report" {
			t.Fatal("导入报告必须 HX-Retarget: #import-report")
		}
		body := w.Body.String()
		if !strings.Contains(body, `id="import-report"`) || !strings.Contains(body, "R-DUP") {
			t.Fatalf("第 %d 轮应全部 R-DUP skip: %s", round, body)
		}
		if strings.Contains(body, "整体失败") {
			t.Fatalf("第 %d 轮不得整体失败（闭环断裂）", round)
		}
		assertCount(t, e, 2)
	}
}

// assetExportColumnsForTest 返回契约 §8.2 的逐字列名清单（上游称 14 列，实为 13 个列名）。
func assetExportColumnsForTest() []string {
	return []string{"id", "name", "bmc_ip", "protocol", "vendor", "username", "group", "port", "tags",
		"probe_status", "last_probe_at", "created_at", "updated_at"}
}

func TestCSV_FileLevelFailureIs200ReportAndNoFieldValues(t *testing.T) {
	e := newTestEnv(t)
	bad := []byte("name,bmc_ip\nA,192.0.2.170\n")
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("csrf_token", e.app.csrf.Token())
	part, _ := mw.CreateFormFile("file", "bad.csv")
	_, _ = part.Write(bad)
	_ = mw.Close()
	w := req(t, e.router, http.MethodPost, "/assets/import", testHost, nil, &buf, mw.FormDataContentType())
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-31")) {
		t.Fatalf("表头缺列必须 200 + 报告整体失败，得到 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "R-HEADER") {
		t.Fatal("报告应含 R-HEADER 原因编码")
	}

	// 新契约（R-14）：校验失败行回显出错列的列名 + 原值以便定位；
	// 但口令列 password 原值必须脱敏，不得出现在报告片段中。
	pwdSecret := "PwdSecret_DoNotLeak"
	badIP := "not-an-ip-192-0-2-99"
	rows := [][]string{
		{"name", "bmc_ip", "protocol", "vendor", "username", "password", "group", "port", "tags"},
		{"A", badIP, "IPMI", "", "admin", pwdSecret, "G", "", "t"},
	}
	var csvBuf bytes.Buffer
	cw := csv.NewWriter(&csvBuf)
	_ = cw.WriteAll(rows)
	cw.Flush()
	var buf2 bytes.Buffer
	mw2 := multipart.NewWriter(&buf2)
	_ = mw2.WriteField("csrf_token", e.app.csrf.Token())
	part2, _ := mw2.CreateFormFile("file", "row.csv")
	_, _ = part2.Write(csvBuf.Bytes())
	_ = mw2.Close()
	w = req(t, e.router, http.MethodPost, "/assets/import", testHost, nil, &buf2, mw2.FormDataContentType())
	body := w.Body.String()
	if !strings.Contains(body, badIP) {
		t.Fatal("校验失败行应回显出错列（bmc_ip）原值以便定位")
	}
	if !strings.Contains(body, "bmc_ip") {
		t.Fatal("报告应回显出错列名 bmc_ip")
	}
	if strings.Contains(body, pwdSecret) {
		t.Fatal("导入报告不得含口令列原值")
	}
}

func TestFragments_UniqueRootsAndNoInlineScript(t *testing.T) {
	e := newTestEnv(t)
	createAsset(t, e, "A", "192.0.2.180", "pw")
	cases := []struct {
		path string
		root string
	}{
		{"/", "warning-banner"},
		{"/dashboard", "page-dashboard"},
		{"/ui/dashboard/stats", "dashboard-stats"},
		{"/assets", "page-assets"},
		{"/ui/assets/table", "asset-table"},
		{"/ui/assets/new", "asset-form"},
		{"/ui/assets/1/edit", "asset-form"},
		{"/ui/assets/1/delete-confirm", "dialog-slot"},
		{"/import", "page-import"},
	}
	for _, tc := range cases {
		w := req(t, e.router, http.MethodGet, tc.path, testHost, nil, nil, "")
		if w.Code != 200 {
			t.Fatalf("%s → %d", tc.path, w.Code)
		}
		body := w.Body.String()
		if !strings.Contains(body, `id="`+tc.root+`"`) {
			t.Fatalf("%s 缺少稳定根 id=%q", tc.path, tc.root)
		}
		// 口径裁定 A：标签体 trim 非空才判失败；src 必须落在 /static/ 白名单。
		// 禁止用「出现 <script 就失败」的粗放判定，否则 AppShell 的 src-only 引用会被误杀。
		for _, m := range inlineScriptRe.FindAllStringSubmatch(body, -1) {
			if isJSONDataIsland(m[0]) {
				continue
			}
			if strings.TrimSpace(m[1]) != "" {
				t.Fatalf("%s 片段存在 script 标签体脚本正文（裁定 A）", tc.path)
			}
			if !strings.Contains(m[0], `src="/static/`) {
				t.Fatalf("%s script src 不在 /static/ 白名单（裁定 A）: %s", tc.path, m[0])
			}
		}
	}
	// AppShell 4 个固定挂载点在 #main 之外（片段态不重复定义）。
	w := req(t, e.router, http.MethodGet, "/", testHost, nil, nil, "")
	for _, slot := range []string{"form-slot", "dialog-slot", "import-report", "toast-stack"} {
		if !strings.Contains(w.Body.String(), `id="`+slot+`"`) {
			t.Fatalf("整页缺少固定挂载点 %s", slot)
		}
	}
}

// TestFragments_MainTargetsSwapOuterHTML 是 BUG-02 回归：写成功 / 统计 / 导入 /
// 探活四类主挂载点都必须在片段响应中下发 HX-Reswap: outerHTML，使根 id 与挂载点
// id 同名的片段整体替换，不产生嵌套重复 id（innerHTML 会嵌套片段根）。
func TestFragments_MainTargetsSwapOuterHTML(t *testing.T) {
	e := newTestEnv(t)

	// 1) 创建成功 → 主表格片段 #asset-table
	w := createAsset(t, e, "A", "192.0.2.1", "pw")
	if w.Code != http.StatusOK {
		t.Fatalf("创建应 200，得到 %d", w.Code)
	}
	if got := w.Header().Get("HX-Reswap"); got != "outerHTML" {
		t.Fatalf("创建成功片段 HX-Reswap 须为 outerHTML，得到 %q", got)
	}
	if got := w.Header().Get("HX-Retarget"); got != "#asset-table" {
		t.Fatalf("创建成功片段 HX-Retarget 须为 #asset-table，得到 %q", got)
	}

	// 2) 单资产探活 → 徽章片段 #probe-2（创建可达端口资产并探活，避免 2s 不可达超时）
	ln, err := listenLocal(t)
	if err != nil {
		t.Fatal(err)
	}
	probePort := ln.Addr().(*net.TCPAddr).Port
	_ = req(t, e.router, http.MethodPost, "/assets", testHost, csrfHeader(e),
		formBody(url.Values{
			"name": {"C"}, "bmc_ip": {"127.0.0.1"}, "protocol": {"IPMI"},
			"username": {"admin"}, "password": {""}, "port": {strconv.Itoa(probePort)},
		}), "application/x-www-form-urlencoded")
	w = req(t, e.router, http.MethodPost, "/assets/2/probe", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	_ = ln.Close()
	if w.Code != http.StatusOK {
		t.Fatalf("单资产探活应 200，得到 %d", w.Code)
	}
	if got := w.Header().Get("HX-Reswap"); got != "outerHTML" {
		t.Fatalf("探活徽章 HX-Reswap 须为 outerHTML，得到 %q", got)
	}
	if got := w.Header().Get("HX-Retarget"); got != "#probe-2" {
		t.Fatalf("探活徽章 HX-Retarget 须为 #probe-2，得到 %q", got)
	}

	// 3) 统计片段 #dashboard-stats（客户端默认 innerHTML，服务端覆盖为 outerHTML）
	w = req(t, e.router, http.MethodGet, "/ui/dashboard/stats", testHost, nil, nil, "")
	if w.Code != http.StatusOK {
		t.Fatalf("统计片段应 200，得到 %d", w.Code)
	}
	if got := w.Header().Get("HX-Reswap"); got != "outerHTML" {
		t.Fatalf("统计片段 HX-Reswap 须为 outerHTML，得到 %q", got)
	}
	if got := w.Header().Get("HX-Retarget"); got != "#dashboard-stats" {
		t.Fatalf("统计片段 HX-Retarget 须为 #dashboard-stats，得到 %q", got)
	}

	// 4) CSV 导入 → 报告片段 #import-report（192.0.2.1 为已有资产，整体 skip 仍 200）
	csvBuf := &bytes.Buffer{}
	cw := csv.NewWriter(csvBuf)
	_ = cw.Write([]string{"id", "name", "bmc_ip", "protocol", "vendor", "username",
		"group", "port", "tags", "probe_status", "last_probe_at", "created_at", "updated_at"})
	_ = cw.Write([]string{"1", "=1+1", "192.0.2.1", "IPMI", "", "admin",
		"机房A", "623", "prod", "未探测", "", "", ""})
	cw.Flush()
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	fw, _ := mw.CreateFormFile("file", "assets.csv")
	_, _ = fw.Write(csvBuf.Bytes())
	_ = mw.Close()
	w = req(t, e.router, http.MethodPost, "/assets/import", testHost, csrfHeader(e),
		bytes.NewReader(mp.Bytes()), mw.FormDataContentType())
	if w.Code != http.StatusOK {
		t.Fatalf("导入应 200，得到 %d", w.Code)
	}
	if got := w.Header().Get("HX-Reswap"); got != "outerHTML" {
		t.Fatalf("导入报告 HX-Reswap 须为 outerHTML，得到 %q", got)
	}
	if got := w.Header().Get("HX-Retarget"); got != "#import-report" {
		t.Fatalf("导入报告 HX-Retarget 须为 #import-report，得到 %q", got)
	}
}

func TestProbe_SingleThreeStatesAndInvalidTarget(t *testing.T) {
	e := newTestEnv(t)
	ln, err := listenLocal(t)
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := ln.Addr().(*net.TCPAddr).Port

	// 三态之一「未探测」：新建资产尚未探活。
	createAsset(t, e, "A", "192.0.2.199", "pw")
	// 可达资产：目标与本地监听同址，显式端口覆盖协议推导值（推导端口仅用于连接、不回写）。
	v := url.Values{
		"name": {"B"}, "bmc_ip": {"127.0.0.1"}, "protocol": {"Redfish"},
		"username": {"admin"}, "password": {""}, "port": {strconv.Itoa(port)},
	}
	w := req(t, e.router, http.MethodPost, "/assets", testHost, csrfHeader(e), formBody(v), "application/x-www-form-urlencoded")
	if w.Code != 200 {
		t.Fatalf("准备可达资产失败: %d", w.Code)
	}
	db, _ := store.Open(e.dbPath)
	defer db.Close()
	before, _, _ := store.Get(db, 2)
	if before.ProbeStatus != "未探测" || before.LastProbeAt != "" {
		t.Fatalf("新建资产三态应为「未探测」，得到 %q", before.ProbeStatus)
	}
	if before.Port != strconv.Itoa(port) {
		t.Fatalf("显式端口应仅作为连接参数落库（可见值），得到 %q", before.Port)
	}

	w = req(t, e.router, http.MethodPost, "/assets/2/probe", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="probe-2"`) {
		t.Fatalf("单资产探活应返回状态徽章片段，得到 %d", w.Code)
	}
	after, _, _ := store.Get(db, 2)
	if after.UpdatedAt != before.UpdatedAt {
		t.Fatal("探活不得刷新 updated_at")
	}
	if after.ProbeStatus != "可达" {
		t.Fatalf("本地监听端口应为「可达」，得到 %q", after.ProbeStatus)
	}
	if after.LastProbeAt == "" {
		t.Fatal("探活必须写入 last_probe_at（UTC RFC3339）")
	}

	// 非法目标（V-02 前置）→ 200 + T-40，不发起连接、不写回。
	if _, err := store.Insert(db, store.AssetWrite{
		Name: "非法目标", BMCIp: "bmc.example.com", Protocol: "IPMI",
	}); err != nil {
		t.Fatal(err)
	}
	w = req(t, e.router, http.MethodPost, "/assets/3/probe", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-40")) {
		t.Fatalf("非法目标必须 200 + T-40，得到 %d", w.Code)
	}
	invalid, _, _ := store.Get(db, 3)
	if invalid.ProbeStatus != "未探测" || invalid.LastProbeAt != "" {
		t.Fatal("非法目标不得发起连接、不得写回探活状态")
	}
}

func TestProbe_BatchDuplicateTriggerT41(t *testing.T) {
	e := newTestEnv(t)
	createAsset(t, e, "A", "192.0.2.190", "pw")
	w := req(t, e.router, http.MethodPost, "/assets/probe", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != 200 || !strings.Contains(w.Body.String(), `id="asset-table"`) {
		t.Fatalf("批量探活应返回表格片段，得到 %d", w.Code)
	}
	// 进行中标志置位后重复触发 → T-41。
	e.app.runner.SetRunningForTest(true)
	w = req(t, e.router, http.MethodPost, "/assets/probe", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	e.app.runner.SetRunningForTest(false)
	if w.Code != 200 || !strings.Contains(w.Body.String(), Text("T-41")) {
		t.Fatalf("重复触发必须 200 + T-41，得到 %d", w.Code)
	}
}

func TestRecoveryPage_IsSelfContained(t *testing.T) {
	for _, forbidden := range []string{"http://", "https://", "<script", "htmx", "/static/"} {
		if strings.Contains(StartupErrorHTML, forbidden) {
			t.Fatalf("C-19 脱敏页不得引用 %q", forbidden)
		}
	}
	if !strings.Contains(StartupErrorHTML, Text("T-22")) {
		t.Fatal("C-19 应承载 T-22 通用脱敏文案")
	}
}

// ==================== M5 契约门禁（E-70~E-86） ====================
// 约束：零真实 BMC、零网络、零凭据解密。所有 M5 服务经独立 setter 注入测试替身，
// 保持 web.New 五参签名不变；错误分支一律 200 + Toast（D-05），不返回 4xx。

// TestProfileBind_Removed —— 厂商绑定映射整条链路下线：写端点 404、列表页不再展示绑定行，
// 且旧 vendorprofiles.json 里遗留的 bindings 键不会让加载失败（字段已从 Document 移除）。
func TestProfileBind_Removed(t *testing.T) {
	e := newTestEnv(t)

	w := req(t, e.router, http.MethodPost, "/profile/bind", testHost, csrfHeader(e),
		formBody(url.Values{"vendor": {"Dell"}, "name": {"x"}}), "application/x-www-form-urlencoded")
	if w.Code != http.StatusNotFound {
		t.Fatalf("POST /profile/bind 已下线，应 404，得到 %d", w.Code)
	}

	page := req(t, e.router, http.MethodGet, "/profile", testHost, nil, nil, "")
	if page.Code != http.StatusOK {
		t.Fatalf("GET /profile 应 200，得到 %d", page.Code)
	}
	if strings.Contains(page.Body.String(), "厂商绑定") {
		t.Fatal("厂商 Profile 列表不应再展示「厂商绑定」映射行")
	}
	for _, gone := range []string{`/profile/bind`, `name="vendor"`} {
		if strings.Contains(page.Body.String(), gone) {
			t.Fatalf("页面不应再出现绑定入口片段 %q", gone)
		}
	}
}

// TestM5_MethodGuard405 —— 纯写端点 GET → 405；/batch /profile 双语义 GET 必须放行。
func TestM5_MethodGuard405(t *testing.T) {
	e := newTestEnv(t)
	for _, p := range []string{
		"/audit/export", "/audit/retention", "/audit/purge",
		"/batch/1/cancel", "/batch/1/retry", "/batch/1/skip", // R-P1-02 新增的两个纯写端点
		"/profile/foo/update", "/profile/foo/delete",
		"/profile/foo/oem/preview",
	} {
		w := req(t, e.router, http.MethodGet, p, testHost, nil, nil, "")
		if w.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s → %d，期望 405（M5 纯写端点方法守卫）", p, w.Code)
		}
	}
	for _, p := range []string{"/batch", "/profile"} {
		w := req(t, e.router, http.MethodGet, p, testHost, nil, nil, "")
		if w.Code != http.StatusOK {
			t.Fatalf("GET %s → %d，双语义列表页必须放行 200", p, w.Code)
		}
	}
}

// TestM5_CSRF_WriteEndpoints —— 所有 M5 POST 端点缺失 token → 403 + T-11 + 零数据变更；
// 头通道带正确 token → 200。
func TestM5_CSRF_WriteEndpoints(t *testing.T) {
	e := newTestEnv(t)
	cases := []struct {
		path string
		v    url.Values
	}{
		{"/profile", url.Values{"name": {"X"}, "vendor": {"V"}}},
		{"/batch", url.Values{"action": {"power-off"}, "asset_ids": {"1,2"}}},
		{"/audit/export", url.Values{}},
		{"/audit/retention", url.Values{"days": {"365"}}},
		{"/audit/purge", url.Values{}},
	}
	const ct = "application/x-www-form-urlencoded"
	for _, tc := range cases {
		w := req(t, e.router, http.MethodPost, tc.path, testHost, nil, formBody(tc.v), ct)
		if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), Text("T-11")) {
			t.Fatalf("POST %s 无 CSRF → %d / %q，期望 403 + T-11", tc.path, w.Code, w.Body.String())
		}
		if w.Header().Get("HX-Retarget") != "#toast-stack" {
			t.Fatalf("POST %s 403 必须 HX-Retarget: #toast-stack", tc.path)
		}
		w = req(t, e.router, http.MethodPost, tc.path, testHost, csrfHeader(e), formBody(tc.v), ct)
		if w.Code != http.StatusOK {
			t.Fatalf("POST %s 头通道 CSRF → %d，期望 200 / %q", tc.path, w.Code, w.Body.String())
		}
	}
}

// TestM5_Audit_NoCredentialLeakAndNoChainFields —— 审计页/详情/导出绝不暴露
// 防篡改链字段（prev_hash/hash）与任何口令/密文；导出列集合逐字冻结为 12 列。
func TestM5_Audit_NoCredentialLeakAndNoChainFields(t *testing.T) {
	e := newTestEnv(t)
	e.sink.Log(audit.Event{
		Op: "pipeline_create", TargetKind: "batch", TargetID: 1,
		ActorType: "unauthenticated-local", ActorID: "local-single-tenant",
		Result: "ok", DetailMasked: "m5 self-test",
	})
	e.sink.Shutdown(context.Background()) // 排空审计队列后再断言落库内容

	const ct = "application/x-www-form-urlencoded"
	w := req(t, e.router, http.MethodGet, "/audit", testHost, nil, nil, "")
	body := w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `id="audit-query"`) {
		t.Fatalf("GET /audit → %d，期望 200 + #audit-query 根", w.Code)
	}
	if !strings.Contains(body, "pipeline_create") {
		t.Fatal("审计页应渲染已落库事件（数据未贯通）")
	}
	for _, leak := range []string{"prev_hash", "password_enc", "OOBAGE", "SuperSecret123"} {
		if strings.Contains(body, leak) {
			t.Fatalf("审计页泄露内部字段名/凭据 %q", leak)
		}
	}

	// 单条详情同样剔除链字段。
	w = req(t, e.router, http.MethodGet, "/audit/1", testHost, nil, nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="audit-result"`) {
		t.Fatalf("GET /audit/1 → %d，期望 200 + #audit-result 根", w.Code)
	}
	for _, leak := range []string{"prev_hash", "password_enc", "OOBAGE"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Fatalf("审计详情泄露 %q", leak)
		}
	}

	w = req(t, e.router, http.MethodPost, "/audit/export", testHost, csrfHeader(e),
		formBody(url.Values{}), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("POST /audit/export → %d，期望 200", w.Code)
	}
	if !strings.Contains(w.Header().Get("Content-Disposition"), "attachment") {
		t.Fatal("审计导出必须 Content-Disposition: attachment")
	}
	if !bytes.HasPrefix(w.Body.Bytes(), []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatal("审计导出必须带 UTF-8 BOM")
	}
	header, err := csv.NewReader(bytes.NewReader(w.Body.Bytes()[3:])).Read()
	want := []string{"id", "occurred_at", "actor_type", "actor_id", "op", "target_kind",
		"target_id", "result", "error_code", "request_id", "detail_masked", "duration_ms"}
	if err != nil || len(header) != len(want) {
		t.Fatalf("审计导出表头应为 12 列，得到 %v err=%v", header, err)
	}
	for i := range want {
		if header[i] != want[i] {
			t.Fatalf("审计导出第 %d 列应为 %q，得到 %q", i, want[i], header[i])
		}
	}
	for _, leak := range []string{"prev_hash", "hash", "password", "OOBAGE", "password_enc"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Fatalf("审计导出泄露 %q", leak)
		}
	}
}

// TestM5_Audit_HXRetarget —— HX 筛选请求整块替换 #audit-query（outerHTML）。
func TestM5_Audit_HXRetarget(t *testing.T) {
	e := newTestEnv(t)
	w := req(t, e.router, http.MethodGet, "/audit?op=pipeline_create", testHost,
		map[string]string{"HX-Request": "true"}, nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="audit-query"`) {
		t.Fatalf("HX GET /audit → %d，期望 200 片段", w.Code)
	}
	if w.Header().Get("HX-Retarget") != "#audit-query" || w.Header().Get("HX-Reswap") != "outerHTML" {
		t.Fatal("HX 筛选必须 HX-Retarget: #audit-query + HX-Reswap: outerHTML")
	}
}

// TestM5_Profile_T95Interception —— 白名单字段 + T-95 双重拦截（非法 OEM 命令 /
// 凭据字段）；详情视图零凭据；OEM 预览仅回显不执行。
func TestM5_Profile_T95Interception(t *testing.T) {
	e := newTestEnv(t)
	const ct = "application/x-www-form-urlencoded"
	postProfile := func(v url.Values) *httptest.ResponseRecorder {
		return req(t, e.router, http.MethodPost, "/profile", testHost, csrfHeader(e), formBody(v), ct)
	}

	// 1) 合法 Profile：创建成功 + 列表片段根 + Toast(OK-M5-03)。
	w := postProfile(url.Values{
		"name": {"Dell"}, "vendor": {"Dell"}, "default_username": {"admin"},
		"oem_commands": {"DellRacReset"},
	})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="profile-list"`) {
		t.Fatalf("合法 Profile 创建 → %d %q", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-03"))) {
		t.Fatal("创建成功必须 Toast(OK-M5-03)")
	}

	// 2) 详情视图绝不承载口令/密文/链字段。
	w = req(t, e.router, http.MethodGet, "/profile/Dell", testHost, nil, nil, "")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="profile-view"`) {
		t.Fatalf("GET /profile/Dell → %d", w.Code)
	}
	for _, leak := range []string{"password", "password_enc", "OOBAGE", "SuperSecret123"} {
		if strings.Contains(w.Body.String(), leak) {
			t.Fatalf("Profile 详情泄露 %q", leak)
		}
	}

	// 3) 非法 OEM 命令（含空格，超出 ^[A-Za-z0-9_-]{1,64}$）→ T-95，且不落盘。
	w = postProfile(url.Values{"name": {"Bad"}, "vendor": {"Bad"}, "oem_commands": {"bad cmd with space"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-95")) {
		t.Fatalf("非法 OEM 命令必须 200 + T-95，得到 %d %q", w.Code, w.Body.String())
	}
	if _, found := e.app.profileReg.Get("Bad"); found {
		t.Fatal("被 T-95 拦截的 Profile 绝不能落盘")
	}

	// 4) 只读字段尝试夹带凭据：readProfileForm 白名单静默忽略，不写入文件。
	w = postProfile(url.Values{
		"name": {"Safe"}, "vendor": {"Dell"},
		"password": {"SuperSecret123"}, "password_enc": {"OOBAGE1:AAAA:BBBB"},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("夹带凭据字段应被白名单忽略且创建成功，得到 %d", w.Code)
	}
	if strings.Contains(w.Body.String(), "SuperSecret123") || strings.Contains(w.Body.String(), "OOBAGE") {
		t.Fatal("Profile 响应不得回显任何口令/密文值")
	}
	raw, err := os.ReadFile(e.app.profileReg.Dir() + "/vendorprofiles.json")
	if err != nil {
		t.Fatalf("读取 Profile 文件失败: %v", err)
	}
	for _, leak := range []string{"SuperSecret123", "OOBAGE", "password_enc"} {
		if bytes.Contains(raw, []byte(leak)) {
			t.Fatalf("Profile 文件泄露 %q", leak)
		}
	}

	// 5) OEM 预览：非法命令 T-95；合法命令仅回显，绝不执行。
	preview := func(cmd string) *httptest.ResponseRecorder {
		return req(t, e.router, http.MethodPost, "/profile/Dell/oem/preview", testHost,
			csrfHeader(e), formBody(url.Values{"command": {cmd}}), ct)
	}
	w = preview("rm -rf")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-95")) {
		t.Fatalf("非法预览命令必须 200 + T-95，得到 %d %q", w.Code, w.Body.String())
	}
	w = preview("SafeCmd")
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "SafeCmd") {
		t.Fatalf("合法预览命令应 200 且回显命令名，得到 %d %q", w.Code, w.Body.String())
	}
}

// TestM5_Batch_ActionWhitelistAndLifecycle —— E-78 动作白名单 / 空选择拦截 /
// 创建 / 列表 / 详情 / 明细轮询 / 取消全链路。
func TestM5_Batch_ActionWhitelistAndLifecycle(t *testing.T) {
	e := newTestEnv(t)
	const ct = "application/x-www-form-urlencoded"
	// 让任务保持运行中再取消：否则 fake runner 秒完 → completed，
	// 按 F-13 契约终态任务取消返回 T-106（非成功 Toast），不会再回 #batch-detail 成功片段。
	runner := newCountingRunner(nil)
	gate := make(chan struct{})
	defer close(gate)
	for _, aid := range []int64{1, 2, 3} {
		runner.blockAt(aid, 1, gate)
	}
	e.pipe.SetRunner(runner)
	create := func(v url.Values) *httptest.ResponseRecorder {
		return req(t, e.router, http.MethodPost, "/batch", testHost, csrfHeader(e), formBody(v), ct)
	}

	w := create(url.Values{"action": {"power-off"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-91")) {
		t.Fatalf("空资产选择必须 200 + T-91，得到 %d %q", w.Code, w.Body.String())
	}
	w = create(url.Values{"action": {"frobnicate"}, "asset_ids": {"1,2"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-92")) {
		t.Fatalf("非法动作必须 200 + T-92，得到 %d %q", w.Code, w.Body.String())
	}
	if len(e.pipe.ListJobs()) != 0 {
		t.Fatal("被拒绝的创建不得产生任何任务")
	}

	// R-P1-01 起 power-off 属高危动作，服务端要求 confirm=1 才执行：
	// 无 confirm 时只下发 #dialog-slot 确认片段、不建单（见 TestM5_BatchConfirm_ServerGate）。
	// 本用例验证的是「确认后」的正确路径（ID 去重 / 分隔符解析 / 慢路径建单），故带 confirm=1。
	w = create(url.Values{"action": {"power-off"}, "asset_ids": {"1, 2;3"}, "confirm": {"1"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="batch-list"`) {
		t.Fatalf("合法创建 → %d %q", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-01"))) {
		t.Fatal("创建成功必须 Toast(OK-M5-01)")
	}
	jobs := e.pipe.ListJobs()
	if len(jobs) != 1 || len(jobs[0].Items) != 3 {
		t.Fatalf("资产 ID 去重/分隔解析异常: jobs=%d items=%d", len(jobs), len(jobs[0].Items))
	}

	for _, tc := range []struct {
		path, root string
	}{
		{"/batch", "batch-list"},
		{"/batch/1", "batch-detail"},
		{"/batch/1/items", "batch-items"},
	} {
		w = req(t, e.router, http.MethodGet, tc.path, testHost, nil, nil, "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="`+tc.root+`"`) {
			t.Fatalf("GET %s → %d，缺少稳定根 #%s", tc.path, w.Code, tc.root)
		}
	}

	w = req(t, e.router, http.MethodPost, "/batch/1/cancel", testHost, csrfHeader(e),
		formBody(url.Values{}), ct)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="batch-detail"`) {
		t.Fatalf("POST /batch/1/cancel → %d %q", w.Code, w.Body.String())
	}
}

// TestM5_BatchCancelTerminalJob_RejectsSuccessToast —— F-13：已完成（终态）任务
// 再次取消必须返回非成功 Toast（T-106），不得再回 OK-M5-02 成功片段。
func TestM5_BatchCancelTerminalJob_RejectsSuccessToast(t *testing.T) {
	e := newTestEnv(t) // 默认 fakeM5Runner 恒定成功，任务很快进入 completed
	w := postBatch(t, e, "/batch", url.Values{
		"action": {"probe"}, "asset_ids": {"1"}, "confirm": {"1"},
	})
	if w.Code != http.StatusOK {
		t.Fatalf("前置建单 → %d", w.Code)
	}
	jobID := e.pipe.ListJobs()[0].ID
	waitJobStatus(t, e.pipe, jobID, pipeline.StatusCompleted)

	w = postBatch(t, e, "/batch/"+jobID+"/cancel", url.Values{})
	if w.Code != http.StatusOK {
		t.Fatalf("终态取消 → %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, Text("T-106")) {
		t.Fatalf("终态任务取消必须 200 + T-106，得到 %q", body)
	}
	if strings.Contains(body, Text("OK-M5-02")) || strings.Contains(body, `id="batch-detail"`) {
		t.Fatalf("终态取消不得返回成功片段 / 成功 Toast，得到 %q", body)
	}
}

// TestM5_Audit_RetentionRange —— 保留天数范围 [30,1825]，越界转 T-99 且绝不删除审计行。
func TestM5_Audit_RetentionRange(t *testing.T) {
	e := newTestEnv(t)
	const ct = "application/x-www-form-urlencoded"
	e.sink.Log(audit.Event{Op: "pipeline_create", TargetKind: "batch", TargetID: 9,
		ActorType: "unauthenticated-local", ActorID: "local-single-tenant", Result: "ok"})
	e.sink.Shutdown(context.Background())
	before, err := e.sink.Count()
	if err != nil || before < 1 {
		t.Fatalf("保留策略前应已有审计行，得到 count=%d err=%v", before, err)
	}
	for _, days := range []string{"5", "2000", "abc"} {
		w := req(t, e.router, http.MethodPost, "/audit/retention", testHost, csrfHeader(e),
			formBody(url.Values{"days": {days}}), ct)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-99")) {
			t.Fatalf("days=%s 必须 200 + T-99，得到 %d %q", days, w.Code, w.Body.String())
		}
	}
	w := req(t, e.router, http.MethodPost, "/audit/retention", testHost, csrfHeader(e),
		formBody(url.Values{"days": {"365"}}), ct)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("OK-M5-05")) {
		t.Fatalf("合法 days 必须 200 + OK-M5-05，得到 %d %q", w.Code, w.Body.String())
	}
	after, _ := e.sink.Count()
	if after != before {
		t.Fatalf("审计表 append-only：保留策略绝不能删行，before=%d after=%d", before, after)
	}
}

// TestM5_ServiceUnavailable_FailClosed —— 服务未装配时各端点返回「未就绪」文案，绝不 panic。
func TestM5_ServiceUnavailable_FailClosed(t *testing.T) {
	e := newTestEnv(t)
	e.app.SetAudit(nil)
	e.app.SetProfileRegistry(nil)
	e.app.SetPipeline(nil)
	for _, tc := range []struct {
		path, code string
	}{
		{"/profile", "T-100"},
		{"/batch", "T-90"},
		{"/audit", "T-96"},
	} {
		w := req(t, e.router, http.MethodGet, tc.path, testHost, nil, nil, "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text(tc.code)) {
			t.Fatalf("GET %s 未装配 → %d %q，期望 200 + %s", tc.path, w.Code, w.Body.String(), tc.code)
		}
	}
}

// TestM5_PagesRenderUniqueRoots —— M5 模板去掉 {{define}} 包裹后仍按文件名注册，
// 所有整页/片段根 id 唯一且渲染不 500（ParseFS 重复定义回归）。
func TestM5_PagesRenderUniqueRoots(t *testing.T) {
	e := newTestEnv(t)
	for _, tc := range []struct {
		path, root string
	}{
		{"/profile", "profile-list"},
		{"/profile/templates", "profile-form"},
		{"/batch", "batch-list"},
		{"/audit", "audit-query"},
	} {
		w := req(t, e.router, http.MethodGet, tc.path, testHost, nil, nil, "")
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="`+tc.root+`"`) {
			t.Fatalf("GET %s → %d，缺少稳定根 #%s（模板注册/渲染异常）", tc.path, w.Code, tc.root)
		}
		for _, m := range inlineScriptRe.FindAllStringSubmatch(w.Body.String(), -1) {
			if isJSONDataIsland(m[0]) {
				continue
			}
			if strings.TrimSpace(m[1]) != "" {
				t.Fatalf("GET %s 存在 script 标签体脚本正文（裁定 A）", tc.path)
			}
		}
	}
}

// ==================== R-P1-05：二次确认双闸 / 重试跳过 / 路由覆盖回归 ====================
// 约束同 M5 契约门禁：零真实 BMC、零网络、零凭据解密；业务失败一律 200 + Toast（D-05）。

// countingRunner 是可按资产统计调用次数、指定失败次数与阻塞点的 M5 runner 替身。
//   - failTimes[asset]=N：该资产前 N 次调用失败、之后成功（N>=99 视为恒定失败）；
//   - blockFrom[asset]=N 且 gate 非 nil：该资产第 N 次及以后调用阻塞，直到 gate 关闭
//     或 ctx 取消（ctx 随任务取消 / 服务关闭而结束，故阻塞永不导致 goroutine 泄漏）。
//
// 两个维度都必要：failTimes 用于「只重跑失败项、成功项调用次数与阶段不变」；
// blockFrom 用于「重试在飞时的重复提交必须被幂等闸拦下」与「任务需保持运行中才能被取消」。
type countingRunner struct {
	mu        sync.Mutex
	calls     map[int64]int
	failTimes map[int64]int
	blockFrom map[int64]int
	gate      chan struct{}
}

func newCountingRunner(failTimes map[int64]int) *countingRunner {
	return &countingRunner{calls: map[int64]int{}, failTimes: failTimes, blockFrom: map[int64]int{}}
}

// blockAt 让指定资产自第 n 次调用起阻塞（n<=0 表示取消阻塞）。
func (r *countingRunner) blockAt(assetID int64, n int, gate chan struct{}) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.gate = gate
	if n <= 0 {
		delete(r.blockFrom, assetID)
		return
	}
	r.blockFrom[assetID] = n
}

func (r *countingRunner) RunItem(ctx context.Context, spec pipeline.ItemSpec) pipeline.RunResult {
	r.mu.Lock()
	r.calls[spec.AssetID]++
	n := r.calls[spec.AssetID]
	failTimes, blockFrom, gate := r.failTimes[spec.AssetID], r.blockFrom[spec.AssetID], r.gate
	r.mu.Unlock()

	if gate != nil && blockFrom > 0 && n >= blockFrom {
		select {
		case <-gate:
		case <-ctx.Done(): // 任务取消或服务关闭：必须能退出，绝不泄漏 goroutine
			return pipeline.RunResult{OK: false, ErrorCode: "T-FAKE-CANCELED", Detail: "fake runner canceled"}
		}
	}
	if n <= failTimes {
		return pipeline.RunResult{OK: false, ErrorCode: "T-FAKE-FAIL", Detail: "fake runner failure"}
	}
	return pipeline.RunResult{OK: true, Stage: pipeline.ItemOK}
}

func (r *countingRunner) count(assetID int64) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.calls[assetID]
}

func (r *countingRunner) countsCopy() map[int64]int {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make(map[int64]int, len(r.calls))
	for k, v := range r.calls {
		out[k] = v
	}
	return out
}

// assertCallCounts 断言各资产累计调用次数恰好等于 want（want 未列出的资产必须为 0 次）。
func assertCallCounts(t *testing.T, r *countingRunner, want map[int64]int, stage string) {
	t.Helper()
	got := r.countsCopy()
	for id, n := range got {
		if want[id] != n {
			t.Fatalf("%s：资产 %d 累计调用 %d 次，期望 %d 次（全部实际: %v）", stage, id, n, want[id], got)
		}
	}
	for id, n := range want {
		if _, seen := got[id]; !seen && n != 0 {
			t.Fatalf("%s：资产 %d 从未被调用，期望 %d 次（全部实际: %v）", stage, id, n, got)
		}
	}
}

// postBatch 走头通道 CSRF 提交 /batch 子树表单。
func postBatch(t *testing.T, e *testEnv, path string, v url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return req(t, e.router, http.MethodPost, path, testHost, csrfHeader(e),
		formBody(v), "application/x-www-form-urlencoded")
}

// itemOf 在任务视图中按资产 id 取单项。
func itemOf(v pipeline.PipelineView, assetID int64) (pipeline.PipelineItem, bool) {
	for _, it := range v.Items {
		if it.AssetID == assetID {
			return it, true
		}
	}
	return pipeline.PipelineItem{}, false
}

// waitItemStage 轮询等待某资产项到达指定阶段（替代固定 sleep，避免 flaky）。
func waitItemStage(t *testing.T, pipe *pipeline.Service, jobID string, assetID int64, want string) pipeline.PipelineView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last pipeline.PipelineView
	for time.Now().Before(deadline) {
		if v, ok := pipe.JobDetail(jobID); ok {
			last = v
			if it, found := itemOf(v, assetID); found && it.Stage == want {
				return v
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待 job=%s asset=%d 进入阶段 %q 超时，最终视图: %+v", jobID, assetID, want, last)
	return last
}

// waitJobStatus 轮询等待任务到达指定状态。
func waitJobStatus(t *testing.T, pipe *pipeline.Service, jobID, want string) pipeline.PipelineView {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	var last pipeline.PipelineView
	for time.Now().Before(deadline) {
		if v, ok := pipe.JobDetail(jobID); ok {
			last = v
			if v.Status == want {
				return v
			}
		}
		time.Sleep(2 * time.Millisecond)
	}
	t.Fatalf("等待 job=%s 进入状态 %q 超时，最终视图: %+v", jobID, want, last)
	return last
}

// waitRunnerCalls 轮询等待某资产累计调用次数达到至少 n（用于同步「已派发」这一时刻）。
func waitRunnerCalls(t *testing.T, r *countingRunner, assetID int64, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if r.count(assetID) >= n {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("等待资产 %d 累计调用达到 %d 次超时，实际 %d 次（全部: %v）", assetID, n, r.count(assetID), r.countsCopy())
}

// pathUnder 判断真实注册的路由模式串是否落在某前缀子树内：
// /profile 命中 /profile 与 /profile/...，但**不命中** /profiles（这正是文档漂移的典型形态）。
func pathUnder(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// engineOf 取出 *gin.Engine（路由枚举需要 Routes()），失败即视为环境构造问题。
func engineOf(t *testing.T, e *testEnv) *gin.Engine {
	t.Helper()
	engine, ok := e.router.(*gin.Engine)
	if !ok {
		t.Fatalf("testEnv.router 不是 *gin.Engine，无法枚举路由：%T", e.router)
	}
	return engine
}

// TestM5_BatchConfirm_ServerGate —— R-P1-01 验收：高危批量动作（power-off / pxe-once）
// 的服务端二次确认双闸。无 confirm=1 时**只下发确认片段、零建单、零执行**；
// 低危动作（probe）不得被闸住；确认片段对超出 10 个的资产 ID 以「等 N 台」收尾。
func TestM5_BatchConfirm_ServerGate(t *testing.T) {
	e := newTestEnv(t)
	jobCount := func() int { return len(e.pipe.ListJobs()) }

	// 1) power-off 无 confirm → 确认片段，零建单。
	before := jobCount()
	w := postBatch(t, e, "/batch", url.Values{"action": {"power-off"}, "asset_ids": {"1,2"}})
	if w.Code != http.StatusOK {
		t.Fatalf("高危动作无 confirm 必须 200（D-05，绝不 4xx），得到 %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, `id="dialog-slot"`) {
		t.Fatalf("高危动作无 confirm 必须渲染 #dialog-slot 确认片段，实际: %q", body)
	}
	if !strings.Contains(body, `hx-post="/batch"`) || !strings.Contains(body, `name="confirm" value="1"`) {
		t.Fatal("确认片段必须 hx-post 同一端点并携带 confirm=1 隐藏域")
	}
	if !strings.Contains(body, `name="action" value="power-off"`) {
		t.Fatal("确认片段必须透传 action（否则确认后无法还原请求）")
	}
	if w.Header().Get("HX-Retarget") != "#dialog-slot" || w.Header().Get("HX-Reswap") != "outerHTML" {
		t.Fatalf("确认片段必须 HX-Retarget: #dialog-slot + HX-Reswap: outerHTML，得到 %q / %q",
			w.Header().Get("HX-Retarget"), w.Header().Get("HX-Reswap"))
	}
	if strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-01"))) {
		t.Fatal("未确认的请求绝不能返回成功 Toast(OK-M5-01)")
	}
	if got := jobCount(); got != before {
		t.Fatalf("power-off 无 confirm 必须零建单：before=%d after=%d", before, got)
	}

	// 2) pxe-once 无 confirm → 同样被闸住，零建单。
	w = postBatch(t, e, "/batch", url.Values{"action": {"pxe-once"}, "asset_ids": {"3"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="dialog-slot"`) {
		t.Fatalf("pxe-once 无 confirm 必须 200 + #dialog-slot，得到 %d", w.Code)
	}
	if got := jobCount(); got != before {
		t.Fatalf("pxe-once 无 confirm 必须零建单：before=%d after=%d", before, got)
	}

	// 3) power-off + confirm=1 → 真正建单。
	w = postBatch(t, e, "/batch", url.Values{"action": {"power-off"}, "asset_ids": {"1,2"}, "confirm": {"1"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="batch-list"`) {
		t.Fatalf("带 confirm=1 应建单并返回 #batch-list，得到 %d %q", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-01"))) {
		t.Fatalf("建单成功必须 Toast(OK-M5-01)，得到 %q", w.Header().Get("HX-Trigger"))
	}
	if got := jobCount(); got != before+1 {
		t.Fatalf("带 confirm=1 必须建单 1 个：before=%d after=%d", before, got)
	}

	// 4) 低危动作 probe 无 confirm → 直接建单，不得被闸住。
	w = postBatch(t, e, "/batch", url.Values{"action": {"probe"}, "asset_ids": {"4,5"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="batch-list"`) {
		t.Fatalf("低危动作 probe 必须直接建单（200 + #batch-list），得到 %d %q", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-01"))) {
		t.Fatal("低危动作直接建单必须 Toast(OK-M5-01)")
	}
	if got := jobCount(); got != before+2 {
		t.Fatalf("probe 必须直接建单：before=%d after=%d（期望 %d）", before, got, before+2)
	}

	// 5) 12 个资产 ID 无 confirm → 摘要截断为「等 12 台」，且仍零建单。
	jobs := jobCount()
	w = postBatch(t, e, "/batch", url.Values{
		"action":    {"power-off"},
		"asset_ids": {"1,2,3,4,5,6,7,8,9,10,11,12"},
	})
	body = w.Body.String()
	if w.Code != http.StatusOK || !strings.Contains(body, `id="dialog-slot"`) {
		t.Fatalf("12 台无 confirm 必须仍返回确认片段，得到 %d", w.Code)
	}
	if !strings.Contains(body, "等 12 台") {
		t.Fatalf("确认片段必须对超出 10 个的资产 ID 以「等 12 台」收尾，实际: %q", body)
	}
	if !strings.Contains(body, "目标节点数：<span class=\"wb-readonly__value\">12</span>") {
		t.Fatalf("确认片段必须显示目标节点数 12，实际: %q", body)
	}
	if got := jobCount(); got != jobs {
		t.Fatalf("12 台无 confirm 必须零建单：before=%d after=%d", jobs, got)
	}
}

// TestM5_RetrySkip_ConfirmGate —— E-87 / E-88 新端点的服务端二次确认双闸：
// 无 confirm=1 时只下发确认片段（hx-post 指向同一端点）、**零执行**（runner 调用次数不变、
// 失败项阶段不被重置）；带 confirm=1 才真正执行。
func TestM5_RetrySkip_ConfirmGate(t *testing.T) {
	// setupPartialFailJob 建一个「资产 2 恒定失败、其余成功」的已完成任务，返回 jobID 与 runner。
	setupPartialFailJob := func(t *testing.T) (*testEnv, string, *countingRunner) {
		t.Helper()
		e := newTestEnv(t)
		runner := newCountingRunner(map[int64]int{2: 99})
		e.pipe.SetRunner(runner) // 必须在 CreateJob 之前注入
		w := postBatch(t, e, "/batch", url.Values{
			"action": {"power-off"}, "asset_ids": {"1,2,3"}, "confirm": {"1"},
		})
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-01"))) {
			t.Fatalf("前置建单失败：%d %q", w.Code, w.Body.String())
		}
		jobs := e.pipe.ListJobs()
		if len(jobs) != 1 {
			t.Fatalf("前置建单应产生 1 个任务，实际 %d", len(jobs))
		}
		jobID := jobs[0].ID
		waitItemStage(t, e.pipe, jobID, 2, pipeline.ItemFailed)
		waitJobStatus(t, e.pipe, jobID, pipeline.StatusCompleted)
		assertCallCounts(t, runner, map[int64]int{1: 1, 2: 1, 3: 1}, "前置任务执行")
		return e, jobID, runner
	}

	t.Run("retry", func(t *testing.T) {
		e, jobID, runner := setupPartialFailJob(t)

		// 无 confirm → 确认片段，零执行。
		w := postBatch(t, e, "/batch/"+jobID+"/retry", url.Values{})
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, `id="dialog-slot"`) {
			t.Fatalf("retry 无 confirm 必须 200 + #dialog-slot，得到 %d %q", w.Code, body)
		}
		if !strings.Contains(body, `hx-post="/batch/`+jobID+`/retry"`) {
			t.Fatalf("retry 确认片段必须 hx-post 指向 /batch/%s/retry，实际: %q", jobID, body)
		}
		if !strings.Contains(body, `name="confirm" value="1"`) {
			t.Fatal("retry 确认片段必须携带 confirm=1 隐藏域")
		}
		if w.Header().Get("HX-Retarget") != "#dialog-slot" {
			t.Fatalf("确认片段必须 HX-Retarget: #dialog-slot，得到 %q", w.Header().Get("HX-Retarget"))
		}
		if strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-06"))) {
			t.Fatal("未确认的 retry 绝不能返回成功 Toast(OK-M5-06)")
		}
		// 零执行：runner 调用次数不变，失败项阶段未被重置为「待处理」。
		assertCallCounts(t, runner, map[int64]int{1: 1, 2: 1, 3: 1}, "retry 无 confirm 之后")
		v, found := e.pipe.JobDetail(jobID)
		if !found {
			t.Fatalf("job=%s 应仍存在", jobID)
		}
		if it, _ := itemOf(v, 2); it.Stage != pipeline.ItemFailed {
			t.Fatalf("未确认的 retry 不得改动失败项阶段，实际 %q", it.Stage)
		}

		// 带 confirm=1 → 真正执行（失败项被重新派发一次）。
		w = postBatch(t, e, "/batch/"+jobID+"/retry", url.Values{"confirm": {"1"}})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="batch-detail"`) {
			t.Fatalf("retry confirm=1 → %d %q", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-06"))) {
			t.Fatalf("retry 成功必须 Toast(OK-M5-06)，得到 %q", w.Header().Get("HX-Trigger"))
		}
		waitRunnerCalls(t, runner, 2, 2)
		assertCallCounts(t, runner, map[int64]int{1: 1, 2: 2, 3: 1}, "retry confirm=1 之后")
	})

	t.Run("skip", func(t *testing.T) {
		e, jobID, runner := setupPartialFailJob(t)

		w := postBatch(t, e, "/batch/"+jobID+"/skip", url.Values{})
		body := w.Body.String()
		if w.Code != http.StatusOK || !strings.Contains(body, `id="dialog-slot"`) {
			t.Fatalf("skip 无 confirm 必须 200 + #dialog-slot，得到 %d %q", w.Code, body)
		}
		if !strings.Contains(body, `hx-post="/batch/`+jobID+`/skip"`) {
			t.Fatalf("skip 确认片段必须 hx-post 指向 /batch/%s/skip，实际: %q", jobID, body)
		}
		assertCallCounts(t, runner, map[int64]int{1: 1, 2: 1, 3: 1}, "skip 无 confirm 之后")
		v, _ := e.pipe.JobDetail(jobID)
		if it, _ := itemOf(v, 2); it.Stage != pipeline.ItemFailed {
			t.Fatalf("未确认的 skip 不得把失败项改为跳过，实际 %q", it.Stage)
		}

		// 带 confirm=1 → 失败项转「跳过」，绝不重新执行。
		w = postBatch(t, e, "/batch/"+jobID+"/skip", url.Values{"confirm": {"1"}})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `id="batch-detail"`) {
			t.Fatalf("skip confirm=1 → %d %q", w.Code, w.Body.String())
		}
		if !strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-07"))) {
			t.Fatalf("skip 成功必须 Toast(OK-M5-07)，得到 %q", w.Header().Get("HX-Trigger"))
		}
		v = waitItemStage(t, e.pipe, jobID, 2, pipeline.ItemSkipped)
		assertCallCounts(t, runner, map[int64]int{1: 1, 2: 1, 3: 1}, "skip confirm=1 之后（跳过绝不重新执行）")
		if v.Status != pipeline.StatusCompleted {
			t.Fatalf("失败项全部跳过后任务应归并为 completed，实际 %q", v.Status)
		}
	})
}

// TestM5_RetrySkip_Idempotent —— E-87 / E-88 的幂等与「只重跑失败项」语义：
// 成功项的 runner 调用次数与阶段必须逐字不变；重试在飞时的重复提交必须被幂等闸拦下
// （T-98 且调用总数不增加，绝不二次入队）；错误边界 T-93 / T-94 / T-98 全部 200 + Toast。
func TestM5_RetrySkip_Idempotent(t *testing.T) {
	t.Run("只重跑失败项-成功项不动-重复提交不双入队", func(t *testing.T) {
		e := newTestEnv(t)
		// 资产 2 首次失败、重试成功后成功（failTimes=1），用于验证「失败项重跑后转成功」。
		runner := newCountingRunner(map[int64]int{2: 1})
		e.pipe.SetRunner(runner)
		w := postBatch(t, e, "/batch", url.Values{
			"action": {"power-off"}, "asset_ids": {"1,2,3"}, "confirm": {"1"},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("前置建单 → %d", w.Code)
		}
		jobID := e.pipe.ListJobs()[0].ID
		v := waitItemStage(t, e.pipe, jobID, 2, pipeline.ItemFailed)
		waitJobStatus(t, e.pipe, jobID, pipeline.StatusCompleted)
		assertCallCounts(t, runner, map[int64]int{1: 1, 2: 1, 3: 1}, "初始执行")
		v, _ = e.pipe.JobDetail(jobID)
		if it, _ := itemOf(v, 1); it.Stage != pipeline.ItemOK {
			t.Fatalf("资产 1 应成功，实际 %q", it.Stage)
		}
		if it, _ := itemOf(v, 3); it.Stage != pipeline.ItemOK {
			t.Fatalf("资产 3 应成功，实际 %q", it.Stage)
		}

		// retry confirm=1 → 仅失败项被重跑。
		w = postBatch(t, e, "/batch/"+jobID+"/retry", url.Values{"confirm": {"1"}})
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-06"))) {
			t.Fatalf("retry confirm=1 → %d %q", w.Code, w.Header().Get("HX-Trigger"))
		}
		// 关键断言：成功项绝不能被重跑。重试是异步派发的，故此处只断言「成功项调用次数
		// 未变」（它们根本不在重试集合里，任何时刻都必须为 1 次），失败项的第二次调用
		// 由 waitItemStage 同步后再精确断言，避免依赖调度时机。
		if got := runner.count(1); got != 1 {
			t.Fatalf("成功资产 1 被重跑：调用 %d 次，期望 1 次（重试只应针对失败项）", got)
		}
		if got := runner.count(3); got != 1 {
			t.Fatalf("成功资产 3 被重跑：调用 %d 次，期望 1 次（重试只应针对失败项）", got)
		}
		v = waitItemStage(t, e.pipe, jobID, 2, pipeline.ItemOK)
		assertCallCounts(t, runner, map[int64]int{1: 1, 2: 2, 3: 1}, "retry 收尾后")
		for id, want := range map[int64]string{1: pipeline.ItemOK, 2: pipeline.ItemOK, 3: pipeline.ItemOK} {
			if it, _ := itemOf(v, id); it.Stage != want {
				t.Fatalf("retry 后资产 %d 阶段应为 %q，实际 %q", id, want, it.Stage)
			}
		}

		// 无失败项时再次 retry / skip → T-98，且调用总数不增加（绝不二次入队）。
		before := runner.countsCopy()
		w = postBatch(t, e, "/batch/"+jobID+"/retry", url.Values{"confirm": {"1"}})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-98")) {
			t.Fatalf("无失败项再次 retry 必须 200 + T-98，得到 %d %q", w.Code, w.Body.String())
		}
		time.Sleep(20 * time.Millisecond) // 给潜在的错误派发留观察窗口
		after := runner.countsCopy()
		for id, n := range after {
			if before[id] != n {
				t.Fatalf("重复 retry 被拒后绝不能再派发：资产 %d 由 %d 次增至 %d 次（before=%v after=%v）",
					id, before[id], n, before, after)
			}
		}
		w = postBatch(t, e, "/batch/"+jobID+"/skip", url.Values{"confirm": {"1"}})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-98")) {
			t.Fatalf("无失败项 skip 必须 200 + T-98，得到 %d %q", w.Code, w.Body.String())
		}
	})

	t.Run("重试在飞时重复提交不双入队", func(t *testing.T) {
		e := newTestEnv(t)
		runner := newCountingRunner(map[int64]int{2: 99}) // 资产 2 恒定失败
		gate := make(chan struct{})
		defer close(gate)          // 兜底放行，避免阻塞 goroutine 残留
		runner.blockAt(2, 2, gate) // 资产 2 的第 2 次调用（=重试派发）阻塞，模拟「重试在飞」
		e.pipe.SetRunner(runner)

		w := postBatch(t, e, "/batch", url.Values{
			"action": {"power-off"}, "asset_ids": {"1,2"}, "confirm": {"1"},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("前置建单 → %d", w.Code)
		}
		jobID := e.pipe.ListJobs()[0].ID
		waitItemStage(t, e.pipe, jobID, 2, pipeline.ItemFailed)
		waitJobStatus(t, e.pipe, jobID, pipeline.StatusCompleted)
		assertCallCounts(t, runner, map[int64]int{1: 1, 2: 1}, "初始执行")

		// 第一次重试：服务端已派发，runner 卡在第 2 次调用（in-flight）。
		w = postBatch(t, e, "/batch/"+jobID+"/retry", url.Values{"confirm": {"1"}})
		if w.Code != http.StatusOK || !strings.Contains(w.Header().Get("HX-Trigger"), asciiJSONEscape(Text("OK-M5-06"))) {
			t.Fatalf("首次 retry confirm=1 → %d %q", w.Code, w.Header().Get("HX-Trigger"))
		}
		waitRunnerCalls(t, runner, 2, 2) // 等重试确实进入执行

		// 第二次重试：此时失败项已被重置为「运行中」且 job.active 已置位，两条闸
		// （active 幂等闸 / 无失败项）都映射为 T-98；本用例断言的是可观测结果——
		// 返回 T-98 且调用次数零增长，即**绝不二次入队**。
		before := runner.countsCopy()
		w = postBatch(t, e, "/batch/"+jobID+"/retry", url.Values{"confirm": {"1"}})
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-98")) {
			t.Fatalf("重试在飞时重复提交必须 200 + T-98，得到 %d %q", w.Code, w.Body.String())
		}
		time.Sleep(20 * time.Millisecond)
		after := runner.countsCopy()
		for id, n := range after {
			if before[id] != n {
				t.Fatalf("幂等闸失效：资产 %d 调用次数由 %d 增至 %d（before=%v after=%v）",
					id, before[id], n, before, after)
			}
		}
	})

	t.Run("错误边界T93T94T98", func(t *testing.T) {
		e := newTestEnv(t)
		// 全项阻塞：任务保持运行中，才能被确定地取消（否则 fake runner 秒完 → completed）。
		runner := newCountingRunner(nil)
		gate := make(chan struct{})
		defer close(gate)
		runner.blockAt(1, 1, gate)
		runner.blockAt(2, 1, gate)
		e.pipe.SetRunner(runner)

		w := postBatch(t, e, "/batch", url.Values{
			"action": {"power-off"}, "asset_ids": {"1,2"}, "confirm": {"1"},
		})
		if w.Code != http.StatusOK {
			t.Fatalf("前置建单 → %d", w.Code)
		}
		jobID := e.pipe.ListJobs()[0].ID

		// 任务不存在 → T-93。
		for _, action := range []string{"retry", "skip"} {
			w = postBatch(t, e, "/batch/999/"+action, url.Values{"confirm": {"1"}})
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-93")) {
				t.Fatalf("%s 不存在的任务必须 200 + T-93，得到 %d %q", action, w.Code, w.Body.String())
			}
		}

		// 取消后用 retry / skip → T-94（取消后不可复活）。
		if w = postBatch(t, e, "/batch/"+jobID+"/cancel", url.Values{}); w.Code != http.StatusOK {
			t.Fatalf("取消任务 → %d", w.Code)
		}
		if v, ok := e.pipe.JobDetail(jobID); !ok || v.Status != pipeline.StatusCanceled {
			t.Fatalf("取消后任务状态应为 canceled，实际 %q（found=%v）", v.Status, ok)
		}
		for _, action := range []string{"retry", "skip"} {
			w = postBatch(t, e, "/batch/"+jobID+"/"+action, url.Values{"confirm": {"1"}})
			if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), Text("T-94")) {
				t.Fatalf("已取消任务的 %s 必须 200 + T-94，得到 %d %q", action, w.Code, w.Body.String())
			}
		}
	})
}

// TestRouteCoverage_M5Endpoints —— 防文档-路由漂移的架构级断言（P0 阶段 docs/27 曾出现
// 10 处「文档写了虚构端点、代码里根本不存在」的漂移，根因正是缺少路由覆盖断言）。
// 断言 /profile、/batch、/audit 三个 M5 前缀子树恰好 20 条路由（含 Wave1 E-86 /batch/install），
// 必含两条新端点，且不含任何已废弃的虚构路径。
func TestRouteCoverage_M5Endpoints(t *testing.T) {
	e := newTestEnv(t)
	all := engineOf(t, e).Routes()

	// 失败信息必须打印完整清单，便于下次漂移时一眼看出差异。
	allLines := make([]string, 0, len(all))
	for _, r := range all {
		allLines = append(allLines, r.Method+" "+r.Path)
	}
	t.Logf("实际注册路由共 %d 条:\n%s", len(all), strings.Join(allLines, "\n"))

	var m5 []string
	for _, r := range all {
		if pathUnder(r.Path, "/profile") || pathUnder(r.Path, "/batch") || pathUnder(r.Path, "/audit") {
			m5 = append(m5, r.Method+" "+r.Path)
		}
	}
	m5List := strings.Join(m5, "\n")

	// 20 → 19：POST /profile/bind（厂商绑定映射）随「厂商 Profile 纯资料库语义」收敛删除，
	// 见 TestProfileBind_Removed。
	// 19 → 20：新增 E-87 POST /audit/purge（审计页「日志清空」运维出口）。
	// 20 → 27：新增厂商驱动子页 7 条（列表/新建表单/编辑表单/新增/改/删/恢复内置）。
	const wantCount = 27
	if len(m5) != wantCount {
		t.Fatalf("/profile + /batch + /audit 应恰好 %d 条路由（router.go 的 /profile+/batch+/audit 段），实际 %d 条:\n%s\n\n全部路由:\n%s",
			wantCount, len(m5), m5List, strings.Join(allLines, "\n"))
	}

	// 必含：R-P1-02 新增的任务级 retry / skip 端点（Routes() 返回模式串，含 :id 参数）。
	has := func(want string) bool {
		for _, got := range m5 {
			if got == want {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		"POST /batch/:id/retry", "POST /batch/:id/skip", "GET /profile/:name/edit",
		"GET /profile/drivers", "POST /profile/drivers", "POST /profile/drivers/:id/update",
		"POST /profile/drivers/:id/delete", "POST /profile/drivers/restore",
	} {
		if !has(want) {
			t.Fatalf("缺少端点 %q（E-87 / E-88 未注册）:\n%s", want, m5List)
		}
	}

	// 不得含：已废弃的虚构路径（docs/27 P0 漂移清单）。
	for _, bad := range []string{"/batch/pipelines", "/profiles", "/audit/logs"} {
		for _, got := range m5 {
			fields := strings.SplitN(got, " ", 2)
			if len(fields) != 2 {
				continue
			}
			if pathUnder(fields[1], bad) {
				t.Fatalf("存在已废弃的虚构路径 %q（实注册 %q），文档-代码又漂移了:\n%s",
					bad, got, m5List)
			}
		}
	}
}

// TestAudit_NoMutationRoutes —— BR-M5-08 / TC-M5-13 的架构级断言：审计表 append-only，
// /audit 子树只允许 GET（读）与 POST（写），绝不存在 DELETE / PUT / PATCH 方法。
// 写端点白名单固定为三条：export（导出）、retention（保留策略归档语义，不删行）、
// purge（E-87 日志清空，是 append-only 的显式例外，前端二次确认后才提交）。
// 这条约束过去只写在文档里、靠自觉，此处用路由枚举钉死。
func TestAudit_NoMutationRoutes(t *testing.T) {
	e := newTestEnv(t)
	all := engineOf(t, e).Routes()

	var auditRoutes []string
	methods := map[string]int{}
	for _, r := range all {
		if !pathUnder(r.Path, "/audit") {
			continue
		}
		auditRoutes = append(auditRoutes, r.Method+" "+r.Path)
		methods[r.Method]++
	}
	list := strings.Join(auditRoutes, "\n")

	// 防空转：前缀改名会让下面的循环静默通过，必须先断言确实枚举到了审计路由。
	if len(auditRoutes) == 0 {
		t.Fatalf("/audit 子树未枚举到任何路由，断言将形同虚设（路由改名或前缀漂移？）。全部路由数 %d", len(all))
	}

	for _, r := range all {
		if !pathUnder(r.Path, "/audit") {
			continue
		}
		switch r.Method {
		case http.MethodDelete, http.MethodPut, http.MethodPatch:
			t.Fatalf("审计表为 append-only（BR-M5-08），不得存在 %s %s；/audit 子树全部路由:\n%s",
				r.Method, r.Path, list)
		}
	}
	// 正向断言：只允许 GET / POST 两种方法。
	for method := range methods {
		if method != http.MethodGet && method != http.MethodPost {
			t.Fatalf("/audit 子树只允许 GET / POST，实际存在 %s；全部路由:\n%s", method, list)
		}
	}
	if methods[http.MethodGet] == 0 {
		t.Fatalf("/audit 子树必须至少有 GET 读端点，实际路由:\n%s", list)
	}
	// 写端点白名单：只允许 export / retention / purge 三条 POST；多出任何一条都要先过评审。
	for _, want := range []string{"POST /audit/export", "POST /audit/retention", "POST /audit/purge"} {
		hit := false
		for _, got := range auditRoutes {
			if got == want {
				hit = true
				break
			}
		}
		if !hit {
			t.Fatalf("/audit 子树缺少写端点 %q；实际路由:\n%s", want, list)
		}
	}
}

// TestAuditPurge_ClearsRowsAndReturnsFreshFragment（E-87）：POST /audit/purge 必须真的清空
// 审计行，并把刷新后的 #audit-query 片段回给前端（列表显示空表，而不是留着旧行）。
// 清空动作本身会由审计中间件留一条 delete/audit 记录，故清空后表里最多 1 行。
func TestAuditPurge_ClearsRowsAndReturnsFreshFragment(t *testing.T) {
	e := newTestEnv(t)
	// 先造几条审计行（走 sink 直接写入，避免依赖其他业务路径）。
	for i := 0; i < 5; i++ {
		e.sink.Log(audit.Event{
			OccurredAt: time.Now(), ActorType: "session", ActorID: "session",
			Op: "update", TargetKind: "asset", Result: "ok", DetailMasked: "{}",
		})
	}
	waitRows(t, e.sink, 5)

	w := req(t, e.router, http.MethodPost, "/audit/purge", testHost, csrfHeader(e),
		formBody(url.Values{}), "application/x-www-form-urlencoded")
	if w.Code != http.StatusOK {
		t.Fatalf("POST /audit/purge → %d，期望 200 / %q", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `id="audit-query"`) {
		t.Fatalf("清空响应必须是刷新后的 #audit-query 片段，实际 %q", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "暂无审计记录") {
		t.Fatalf("清空后页面应显示空表占位，实际 %q", w.Body.String())
	}
	// 等待中间件异步落库后校验：只剩清空动作这一条（delete/audit）。
	deadline := time.Now().Add(3 * time.Second)
	for {
		n, err := e.sink.Count()
		if err != nil {
			t.Fatalf("Count: %v", err)
		}
		if n <= 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("清空后仍剩 %d 条审计行（期望 ≤1，仅留清空动作本身）", n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func waitRows(t *testing.T, s *audit.Sink, want int) {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for {
		n, err := s.Count()
		if err != nil {
			t.Fatalf("Count: %v", err)
		}
		if n >= want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("审计行数 want ≥%d, got %d (timeout)", want, n)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// TestQA_AuditTrail_WriteOpsAreAudited（QA D-02）：web 层写操作必须自动落审计，// 且失败分支要带 error_code。用 /audit/retention 这条最轻的写路由验证通路。
func TestQA_AuditTrail_WriteOpsAreAudited(t *testing.T) {
	e := newTestEnv(t)
	const ct = "application/x-www-form-urlencoded"

	// 失败：越界天数 → T-99，应记 fail + error_code。
	w := req(t, e.router, http.MethodPost, "/audit/retention", testHost, csrfHeader(e),
		formBody(url.Values{"days": {"5"}}), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("days=5 期望 200，得到 %d", w.Code)
	}
	// 成功：合法天数。
	w = req(t, e.router, http.MethodPost, "/audit/retention", testHost, csrfHeader(e),
		formBody(url.Values{"days": {"365"}}), ct)
	if w.Code != http.StatusOK {
		t.Fatalf("days=365 期望 200，得到 %d", w.Code)
	}

	e.sink.Shutdown(context.Background())
	rows, err := e.sink.Query(audit.Filter{})
	if err != nil {
		t.Fatalf("查询审计行失败: %v", err)
	}
	var ok, fail int
	for _, r := range rows {
		if r.Op != "update" || r.TargetKind != "audit_config" {
			continue
		}
		switch r.Result {
		case "ok":
			ok++
		case "fail":
			fail++
			if r.ErrorCode != "T-99" {
				t.Fatalf("失败事件 error_code 应为 T-99，得到 %q", r.ErrorCode)
			}
		}
	}
	if ok < 1 || fail < 1 {
		t.Fatalf("写操作未自动审计：ok=%d fail=%d（期望各 >=1 条 update/audit_config 事件）", ok, fail)
	}
}
