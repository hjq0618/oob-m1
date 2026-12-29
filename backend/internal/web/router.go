package web

import (
	"errors"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"github.com/gin-gonic/gin"

	"oob-m1/internal/asset"
	"oob-m1/internal/audit"
	"oob-m1/internal/ipmi"
	"oob-m1/internal/pipeline"
	"oob-m1/internal/probe"
	"oob-m1/internal/profile"
	"oob-m1/internal/pxe"
	"oob-m1/internal/redfish"
	"oob-m1/internal/store"
)

var errFSUnavailable = errors.New("embedded static resources unavailable")

// App 是表现层装配体。web → asset / probe / ipmi / redfish，单向依赖；不直接接触 store 原始行。
type App struct {
	svc        *asset.Service
	runner     *probe.Runner
	ipmi       ipmiOps
	redfish    redfishOps
	pxe        pxeOps
	audit      *audit.Sink             // M5：审计写入唯一入口（DEC-M5-04）
	profileReg *profile.Registry       // M5：厂商 Profile 注册表（DEC-M5-03）
	driverReg  *profile.DriverRegistry // M5：厂商驱动下载入口资料库（同目录独立文件）
	pipeline   *pipeline.Service       // M5：批量编排进程内状态机（DEC-M5-02）
	templates  *store.TemplateRepo     // Wave1：装机配置模板仓库（003_add_templates）
	csrf       *CSRFToken
	renderer   *Renderer
	version    string
	auth       *Auth // nil = 未启用认证（仅测试 / 显式 OOB_AUTH=off）；main 是唯一注入点
}

// pxeOps 是 web 层对 M4 iPXE 装机服务的依赖接口（便于测试注入 stub / fake）。
// 具体实现为 *pxe.Service（internal/pxe）。web 层不 import internal/cred，
// 不触碰凭据；pxe 包对凭据为零调用点（DEC-M4-04 / MTC-10）。
type pxeOps interface {
	Console() (pxe.ConsoleView, error)
	Enable(cfg pxe.PXEConfig, confirm string) (pxe.ServiceStatus, error)
	Disable(confirm string) (pxe.ServiceStatus, error)
	Status() (pxe.ServiceStatus, error)
	Config() (pxe.PXEConfig, error)
	SaveConfig(cfg pxe.PXEConfig) error
	Resources() ([]pxe.ResourceEntry, error)
	Verify() (pxe.VerifyResult, error)
	Templates() ([]pxe.TemplateEntry, error)
	RenderTemplate(name string, vars map[string]string) (pxe.RenderResult, error)
	ImportISO(src pxe.ISOInput) (pxe.ImportResult, error)
	ReplaceDebianBootArtifacts(in pxe.DebianBootInput) (pxe.ImportResult, error)
	ImportGPLAsset(name string, data []byte) (pxe.ImportResult, error)
	// ReseedBundledGPLAssets 按 exe 同目录 gpl-assets/ 重新随包就位引导二进制（F-02 页面入口）。
	ReseedBundledGPLAssets() (int, int)
	// ListBootTargets 返回当前准入登记表的只读快照（F-06 页面准入状态总览）。
	ListBootTargets() []pxe.BootTarget
	// ---- 阶段 3 ② 准入清单（只由这组接口增删；锁定 = 存在非终态任务）----
	UpsertAdmission(in pxe.AdmissionInput) (pxe.BootTarget, error)
	ModifyAdmission(in pxe.AdmissionInput) (pxe.BootTarget, error)
	// DeleteAdmission 是 ② 的删除：撤准入 + 清该台产物 + 归还地址 + 终止在跑任务。
	DeleteAdmission(mac string) error
	// AssignPlan 只把 ③ 选定的方案 id 记到该台准入上，不备料、不碰 BMC。
	AssignPlan(mac string, planID int64) (pxe.BootTarget, error)
	// ClearPlan 是 ③ 的「移除选中 / 清空计划」：只清 plan_id，准入、产物与任务都不动。
	ClearPlan(mac string) (pxe.BootTarget, error)
	AdmissionLocked(mac string) bool
	// AdmissionCount 返回准入已用条数与上限（页面容量提示与后端判定同源）。
	AdmissionCount() (used, limit int)
	// PoolUsage 返回地址池「已占用 / 总数」（② 表头的池可用提示用）。
	PoolUsage() (used, total int)
	ISOList() ([]pxe.ISOEntry, error)
	DeleteISOResource(name string) error
	// ISOMeta / RedetectISOMeta 是介质 OS 检测（install.wim XML → build）的读取与重算。
	ISOMeta(sha12 string) (store.ISOMetaRow, error)
	RedetectISOMeta(sha12 string) (store.ISOMetaRow, error)
	// SetManualISOMeta 是介质列表「补版本」：检测不到版本时由人工写明（source=manual）。
	SetManualISOMeta(sha12 string, build int, version string) (store.ISOMetaRow, error)
	// DebianBootPairing 只读查「netboot 引导件 ↔ 安装树」版本配对，供介质行徽标展示。
	DebianBootPairing(isoSha12 string) (pxe.DebianBootPairing, error)
	// DriverPackages / DriverPackagesForMedia / ImportDriverPackage / DeleteDriverPackage /
	// RevalidateDriversForMedia 是 Windows 驱动库（第 3/5 项）：扫描 + 适用性（单目标 / 全部介质）、
	// 上传落地、整包软删、只读重校验。
	DriverPackages(build int, arch, display string) ([]pxe.DriverPackage, error)
	DriverPackagesForMedia(targets []pxe.INFMediaTarget) ([]pxe.DriverPackage, error)
	ImportDriverPackage(fileName string, data []byte) (pxe.DriverPackage, error)
	DeleteDriverPackage(name string) error
	RevalidateDrivers(name string, build int, arch, display string) ([]pxe.DriverPackage, error)
	RevalidateDriversForMedia(name string, targets []pxe.INFMediaTarget) ([]pxe.DriverPackage, error)
	SetBootPxeOnce(assetID int64, protocol string) (pxe.BootResult, error)
	Tasks() ([]pxe.TaskView, error)
	TaskStatus(id string) (pxe.TaskView, error)
	CancelTask(id string) error
	// CancelTaskSettle 是「终止任务」：落已取消终态 + 删该台本次装机产物 + 归还地址，
	// 准入条目保留（准入只由准入清单增删）。
	CancelTaskSettle(id string) (pxe.TaskSettle, error)
	// RetryTask 把一条终态任务按原参数复制成新任务（重新下发启动项的准备工作），
	// 返回新任务 ID；不碰 BMC、不登记准入。
	RetryTask(id string) (string, error)
	// SupersedeOtherTasks 把「除 keepTaskID 之外」的非终态任务标记「已取代(新目标)」，
	// 返回被取代条数；单目标语义下重新下发时由一键装机链路调用（只标记、不删除）。
	SupersedeOtherTasks(keepTaskID string) int
	PrepareInstall(in pxe.InstallInput) (pxe.InstallPlan, error)
	// PreviewInstall 与 PrepareInstall 共用同一计划计算（dry-run，不落盘/不登记准入），
	// 供控制台预览，保证预览与下发的 kernel/initrd/安装源/应答键逐字段一致。
	PreviewInstall(in pxe.InstallInput) (pxe.InstallPlan, error)
	// RegisterInstallTask 为「一键装机但无 BMC 下发」的场景登记一条可见任务（QA P1-3）。
	RegisterInstallTask(assetID int64, protocol string) string
	// RegisterInstallTaskFor 带目标机 MAC / IP 登记任务，供数据面事件按机器反查推进阶段。
	RegisterInstallTaskFor(macHex, ip string, assetID int64, protocol string) string
	// RegisterInstallTaskWithContext 为未认领任务附带认领上下文，认领阶段补登 chain/准入。
	RegisterInstallTaskWithContext(macHex, ip string, assetID int64, protocol string, ctx pxe.ClaimContext) string
	SetOptIn(on bool, confirm string) (pxe.ServiceStatus, error)
	// ReleaseTarget 撤销单个 MAC 的准入（连带回收专用 chain 与租约），返回原本是否在册。
	ReleaseTarget(macHex string) bool
	// ClearAllTargets 清空全部准入（初始化/换批次历史路径；停用服务与关闭工具都不再走它）。
	ClearAllTargets()
	// AbortActiveTasks 把非终态任务落「已终止(服务停用)」，返回条数。
	AbortActiveTasks() int
	// standalone 单目标静态租约与启动失败可观测性（由 internal/pxe 按契约导出）。
	SetSingleTarget(t pxe.TargetLease) error
	ClearSingleTarget()
	LastStartError() string
	Preflight() pxe.PreflightResult
	// Diagnostics 返回进程内脱敏诊断计数快照（供状态页可见，不改变任何数据面行为）。
	Diagnostics() map[string]int
	// LastLeaseSkip 返回最近一次 standalone 租约跳过的脱敏快照；无记录时 Reason 为空。
	LastLeaseSkip() pxe.LeaseSkipInfo
	// DiagNotApplicable 返回当前模式下不适用的诊断码映射（code→true）；展示侧据此
	// 隐藏恒 0 计数（B3）。
	DiagNotApplicable() map[string]bool
	// ClaimByMAC 由 B 路 ClaimHook 回调：为实际 MAC 补登 per-MAC chain 与准入并把
	// 任务推进为已认领；幂等、fail-soft（失败保留监听中态）。
	ClaimByMAC(macRaw string) error
	// MenuTemplateTexts 返回三份内置 iPXE 菜单模板原文（键为模板文件名），
	// 供装机配置页做「正文预览 / 存为模板」；*pxe.Service 天然满足，无新端点。
	MenuTemplateTexts() map[string]string
}

// SetPXE 注入 M4 装机服务（保持 New 五参签名不变；M4 通过独立 setter 装配，
// 与 ipmi/redfish 注入形态一致）。同时挂接 B 路认领钩子：standalone 唯一保留地址
// 被首个被接受请求者认领时回调 ClaimByMAC；钩子只登记不触发，失败 fail-soft 由
// pxe 内部收口，不影响 DHCP 应答路径。
func (a *App) SetPXE(p pxeOps) {
	a.pxe = p
	pxe.SetClaimHook(func(macHex string) {
		if a.pxe == nil {
			return
		}
		if err := a.pxe.ClaimByMAC(macHex); err != nil {
			slog.Warn("pxe claim hook backfill failed", "mac_tail", macTailHex(macHex), "err", err)
		}
	})
}

// macTailHex 取 12 位 hex 尾号两位进日志（脱敏，不输出完整 MAC）。
func macTailHex(macHex string) string {
	if len(macHex) >= 2 {
		return macHex[len(macHex)-2:]
	}
	return macHex
}

// SetAudit 注入 M5 审计 sink（保持 web.New 五参签名不变；M5 通过独立 setter 装配）。
func (a *App) SetAudit(s *audit.Sink) { a.audit = s }

// SetProfileRegistry 注入 M5 厂商 Profile 注册表（同上，独立 setter 装配）。
func (a *App) SetProfileRegistry(r *profile.Registry) { a.profileReg = r }

// SetDriverRegistry 注入供应商驱动下载入口资料库。
func (a *App) SetDriverRegistry(r *profile.DriverRegistry) { a.driverReg = r }

// SetPipeline 注入 M5 批量编排服务（保持 web.New 五参签名不变；M5 通过独立 setter 装配）。
func (a *App) SetPipeline(p *pipeline.Service) { a.pipeline = p }

// SetTemplates 注入 Wave1 装机配置模板仓库（同上，独立 setter 装配；nil 时列表返回空）。
func (a *App) SetTemplates(r *store.TemplateRepo) { a.templates = r }

// SetAuth 注入控制台认证内核。未注入时全站不校验身份（测试与 OOB_AUTH=off 路径），
// 注入后 Router() 会在方法校验之后、CSRF 之前挂上准入守卫。
func (a *App) SetAuth(x *Auth) { a.auth = x }

// ipmiOps 是 web 层对 IPMI 服务的依赖接口（便于测试注入 stub）。
// 具体实现为 *ipmi.Service（internal/ipmi）。
type ipmiOps interface {
	Power(id int64, action string) (ipmi.PowerResult, error)
	Sensors(id int64) (ipmi.SensorResult, error)
	FRU(id int64) (ipmi.FruResult, error)
	SolStart(id int64) (ipmi.SolSession, error)
	SolInput(id int64, key []byte) error
	SolStop(id int64) error
	SolStream(id int64, w http.ResponseWriter, r *http.Request)
	GetSession(id int64) (ipmi.SolSession, bool)
	SetBootHddOnce(id int64) (ipmi.BootResult, error)
}

// redfishOps 是 web 层对 Redfish 服务的依赖接口（便于测试注入 stub / fakeClient）。
// 具体实现为 *redfish.Service（internal/redfish）。web 层绝不触碰凭据。
type redfishOps interface {
	Discover(id int64) (redfish.DiscoveryResult, error)
	Power(id int64, action string) (redfish.PowerResult, error)
	Thermal(id int64) (redfish.ThermalResult, error)
	Logs(id int64) (redfish.LogResult, error)
	Inventory(id int64) (redfish.InventoryResult, error)
	VMediaList(id int64) (redfish.VirtualMediaResult, error)
	VMediaInsert(id int64, vmID, imageURI string) (redfish.VirtualMediaResult, error)
	VMediaEject(id int64, vmID string) (redfish.VirtualMediaResult, error)
	FirmwareInventory(id int64) (redfish.FirmwareResult, error)
	FirmwareUpdate(id int64, imageURI string) (redfish.FirmwareResult, error)
	// BootState 只读：电源状态 + 启动项（④「刷新真实状态」用它，不改设置）。
	BootState(id int64) (redfish.BootStateResult, error)
}

// New 完成 CSRF token 生成、embed 自检、模板 ParseFS 自检。
// 任一失败返回 error，由 main.go fail-closed 处理（不监听端口）。
func New(svc *asset.Service, runner *probe.Runner, ipmiSvc ipmiOps, redfishSvc redfishOps, version string) (*App, error) {
	csrf, err := NewCSRFToken()
	if err != nil {
		return nil, err
	}
	// embed 自检：本地 htmx 资源必须非空（断网可用的前提）。
	b, err := FS.ReadFile("static/htmx.min.js")
	if err != nil || len(b) == 0 {
		return nil, errFSUnavailable
	}
	renderer, err := NewRenderer()
	if err != nil {
		return nil, err
	}
	// 页脚统一渲染成 "v<版本>"，故剥掉注入值里可能自带的 v 前缀，
	// 避免出现 "vv1.0.0"（QA P2-24）。
	version = strings.TrimPrefix(strings.TrimSpace(version), "v")
	// 预热网卡快照：Windows 上首次枚举网卡要 100~180ms，放到启动期后台做，
	// 免得用户第一次点「装机配置 / 装机服务 / 一键装机」时被这段枚举拖住。
	go func() { _ = nicSnapshotNow() }()
	return &App{
		svc: svc, runner: runner, ipmi: ipmiSvc, redfish: redfishSvc,
		csrf: csrf, renderer: renderer, version: version,
	}, nil
}

// Router 装配中间件链与 E-01~E-19 路由。
// 守卫顺序：Recovery → 安全头 → Host → 方法 → 认证 → CSRF → 结构化日志 → 业务。
// 认证必须在 CSRF 之前：登录页由未认证用户访问，其 CSRF token 仍需先拿到。
func (a *App) Router() *gin.Engine {
	gin.SetMode(gin.ReleaseMode)
	r := gin.New()
	r.Use(gin.CustomRecovery(a.recovery))
	r.Use(a.securityHeaders)
	r.Use(a.hostGuard)
	r.Use(a.methodGuard)
	r.Use(a.authGuard)
	r.Use(a.csrfGuard)
	r.Use(a.structuredLog)
	// QA D-02：写操作统一审计。挂在认证之后，actor 可区分会话内操作与未认证本地操作。
	r.Use(a.auditTrail)

	sub, err := fs.Sub(FS, "static")
	if err != nil {
		slog.Error("embed static sub failed", "code", "E-INTERNAL", "result", "fail")
	}
	if sub != nil {
		r.StaticFS("/static", http.FS(sub))
	}
	// 禁用 LoadHTMLGlob：embed 下磁盘路径失效。
	r.SetHTMLTemplate(a.renderer.Template())

	// 认证入口（未注入 Auth 时这些路由只是无操作的重定向）。
	r.GET("/login", a.handleLoginPage)
	r.POST("/login", a.handleLoginSubmit)
	r.POST("/logout", a.handleLogout)

	// 组 A：整页 / 片段 GET
	r.GET("/", a.handleRoot)
	r.GET("/dashboard", a.handleDashboard)
	r.GET("/ui/dashboard/stats", a.handleStats)
	r.GET("/assets", a.handleAssetsPage)
	r.GET("/ui/assets/table", a.handleTable)
	r.GET("/ui/assets/new", a.handleNewForm)
	r.GET("/ui/assets/:id/edit", a.handleEditForm)
	r.GET("/ui/assets/:id/delete-confirm", a.handleDeleteConfirm)
	r.GET("/import", a.handleImportPage)
	// T2：引导链预检（只读 JSON，离线自检）。
	r.GET("/ui/pxe/preflight", a.handlePxePreflight)
	// A2：监听到的 DHCP 请求只读 JSON，供控制台面板 XHR 实时刷新。
	r.GET("/ui/pxe/observed", a.handlePxeObserved)
	// 本机可装机网卡候选（掩码 / 网关候选 / 推荐地址池），供「装机服务」页选网卡联动。
	r.GET("/ui/pxe/nics", a.handlePxeNICs)
	// 高级手写分区的按族预填模板（只读 text/plain），四模式「载入默认模板」按钮用。
	r.GET("/ui/pxe/advanced-template", a.handleAdvancedTemplate)
	// 组 G2：Wave1 装机配置页与可复用模板（E-81~E-85）。
	// /ui/templates 为同源 XHR 只读列表；/templates* 为纯写，走方法守卫 + CSRF 双通道。
	r.GET("/pxe-config", a.handlePxeConfigPage)
	r.GET("/ui/templates", a.handleTemplatesList)
	r.POST("/templates", a.handleTemplateCreate)
	r.POST("/templates/:id/update", a.handleTemplateUpdate)
	r.POST("/templates/:id/delete", a.handleTemplateDelete)

	// 组 B：写 POST
	r.POST("/assets", a.handleCreate)
	r.POST("/assets/:id/update", a.handleUpdate)
	r.POST("/assets/:id/delete", a.handleDelete)

	// 组 C：CSV
	r.POST("/assets/import", a.handleImport)
	r.POST("/assets/export", a.handleExport)

	// 组 D：探活
	r.POST("/assets/probe", a.handleProbeBatch)
	r.POST("/assets/:id/probe", a.handleProbeSingle)

	// 组 F：IPMI 控制台（E-20~E-27，集中于 /assets/:id/ipmi 子树）
	r.GET("/assets/:id/ipmi", a.handleIpmiConsole)
	r.POST("/assets/:id/ipmi/power", a.handleIpmiPower)
	r.POST("/assets/:id/ipmi/sensors", a.handleIpmiSensors)
	r.POST("/assets/:id/ipmi/sol/start", a.handleIpmiSolStart)
	r.GET("/assets/:id/ipmi/sol/stream", a.handleIpmiSolStream)
	r.POST("/assets/:id/ipmi/sol/input", a.handleIpmiSolInput)
	r.POST("/assets/:id/ipmi/sol/stop", a.handleIpmiSolStop)
	r.POST("/assets/:id/ipmi/fru", a.handleIpmiFru)
	r.POST("/assets/:id/ipmi/boot/hdd", a.handleIpmiBootHdd)

	// 组 G：Redfish 控制台（E-30~E-40，集中于 /assets/:id/redfish 子树）
	r.GET("/assets/:id/redfish", a.handleRedfishConsole)
	r.POST("/assets/:id/redfish/discover", a.handleRedfishDiscover)
	r.POST("/assets/:id/redfish/power", a.handleRedfishPower)
	r.POST("/assets/:id/redfish/thermal", a.handleRedfishThermal)
	r.POST("/assets/:id/redfish/logs", a.handleRedfishLogs)
	r.POST("/assets/:id/redfish/inventory", a.handleRedfishInventory)
	r.POST("/assets/:id/redfish/vmedia/mount", a.handleRedfishVMediaMount)
	r.POST("/assets/:id/redfish/vmedia/unmount", a.handleRedfishVMediaUnmount)
	r.POST("/assets/:id/redfish/vmedia/status", a.handleRedfishVMediaStatus)
	r.POST("/assets/:id/redfish/firmware", a.handleRedfishFirmware)
	r.POST("/assets/:id/redfish/firmware/update", a.handleRedfishFirmwareUpdate)

	// 组 H：M4 iPXE 装机服务控制台（E-50~E-66，集中于 /pxe 子树）
	// E-50 唯一 GET（仅 Host 保护）；E-51~E-66 全 POST + CSRF 双通道 + 方法守卫。
	r.GET("/pxe", a.handlePxeConsole)
	// 阶段 2：装机服务页（状态行 + 数据面配置 + 三开关），与一键装机页分离。
	r.GET("/pxe-service", a.handlePxeServicePage)
	r.POST("/pxe/service/enable", a.handlePxeEnable)
	r.POST("/pxe/service/disable", a.handlePxeDisable)
	r.POST("/pxe/service/status", a.handlePxeStatus)
	r.POST("/pxe/service/optin", a.handlePxeOptIn)
	r.POST("/pxe/admission/release", a.handlePxeAdmissionRelease)
	// 阶段 3 ② 准入清单：列表（只读 JSON）+ 增 / 改 / 删（二次确认）/ 选方案。
	r.POST("/pxe/admission/upsert", a.handlePxeAdmissionUpsert)
	r.POST("/pxe/admission/update", a.handlePxeAdmissionUpdate)
	r.POST("/pxe/admission/delete", a.handlePxeAdmissionDelete)
	r.POST("/pxe/admission/plan", a.handlePxeAdmissionPlan)
	// ② 批量导入（CSV / xlsx）与批量删除（只删未锁定）；粘贴登记先预览再写入。
	r.POST("/pxe/admission/import", a.handlePxeAdmissionImport)
	r.POST("/pxe/admission/bulk-delete", a.handlePxeAdmissionBulkDelete)
	r.POST("/pxe/admission/preview", a.handlePxeAdmissionPreview)
	r.POST("/pxe/admission/paste", a.handlePxeAdmissionPaste)
	// ② 计划归属：加入（写 plan_id）/ 移出（清 plan_id，不动准入与产物）。
	r.POST("/pxe/admission/unplan", a.handlePxeAdmissionUnplan)
	// ③ 装机计划：按台备料并建任务（只生成产物，不碰 BMC）。
	r.POST("/pxe/admission/prepare", a.handlePxePlanPrepare)
	// ④ 启动目标机：唯一碰 BMC 的动作（无 BMC 落「手动」）；手动开机只记状态。
	r.POST("/pxe/admission/boot", a.handlePxeBootTargets)
	r.POST("/pxe/admission/power", a.handlePxeAdmissionPower)
	r.POST("/pxe/admission/probe", a.handlePxeAdmissionProbe)
	r.POST("/pxe/admission/mark-manual", a.handlePxeAdmissionMarkManual)
	// ⑤ 重新下发启动项 + 重启：只对已结束任务开放（重新备料 + 新建任务 + 走 ④）。
	r.POST("/pxe/tasks/reissue", a.handlePxeTaskReissue)
	r.POST("/pxe/config", a.handlePxeConfig)
	r.POST("/pxe/resources", a.handlePxeResources)
	r.POST("/pxe/resources/verify", a.handlePxeResourcesVerify)
	r.POST("/pxe/resources/import", a.handlePxeResourceImport)
	r.POST("/pxe/resources/reseed", a.handlePxeResourceReseed)
	// 应答模板只剩「加载内置骨架」这一个只读入口（GET raw）；老 E-59 清单 /
	// E-60 渲染预览端点随 UI 下线一并删除，模板正文改由纯文本表单直接填写保存。
	r.GET("/pxe/templates/:name/raw", a.handlePxeTemplateRaw)
	r.POST("/pxe/iso/import", a.handlePxeISOImport)
	r.POST("/pxe/iso/boot", a.handlePxeISOBoot)
	r.POST("/pxe/iso/list", a.handlePxeISOList)
	r.POST("/pxe/iso/delete", a.handlePxeISODelete)
	// 介质 OS 元数据：按 sha12 重新检测（只读重算 + 覆盖 iso_meta 一行）。
	r.POST("/pxe/iso/detect", a.handlePxeISODetect)
	r.POST("/pxe/iso/version", a.handlePxeISOVersion)
	// Windows 驱动库（第 3/5 项）：列表 / 上传 / 整包软删 / 重新校验（均 200 + 固定 Toast）。
	r.POST("/pxe/drivers/list", a.handlePxeDriversList)
	r.POST("/pxe/drivers/import", a.handlePxeDriversImport)
	r.POST("/pxe/drivers/delete", a.handlePxeDriversDelete)
	r.POST("/pxe/drivers/verify", a.handlePxeDriversVerify)
	r.POST("/pxe/tasks", a.handlePxeTasks)
	r.POST("/pxe/tasks/status", a.handlePxeTaskStatus)
	r.POST("/pxe/tasks/cancel", a.handlePxeTaskCancel)
	// E-63：资产维度联动（/assets/:id/pxe/boot-once），高危写、仅 POST。
	r.POST("/assets/:id/pxe/boot-once", a.handlePxeBootOnce)

	// 组 E：health
	r.GET("/health", a.handleHealth)

	// 组 I：M5 厂商 Profile（E-70~E-77，/profile 子树；GET 读 / POST 写双通道 + 方法守卫）。
	// 注意：/profile 与 /batch 是 GET(列表) / POST(创建) 双语义路径，不整体判写；
	// 纯写端点（/profile/:name/{update,delete,oem/preview}）由 isWritePath 精确判定。
	r.GET("/profile", a.handleProfileList)
	r.GET("/profile/templates", a.handleProfileForm)
	// 厂商驱动子页（静态段先注册，避免被 /profile/:name 吞掉）。
	r.GET("/profile/drivers", a.handleDriverList)
	r.GET("/profile/drivers/form", a.handleDriverForm)
	r.GET("/profile/drivers/:id/edit", a.handleDriverEdit)
	r.POST("/profile/drivers", a.handleDriverCreate)
	r.POST("/profile/drivers/restore", a.handleDriverRestore)
	r.POST("/profile/drivers/:id/update", a.handleDriverUpdate)
	r.POST("/profile/drivers/:id/delete", a.handleDriverDelete)
	r.GET("/profile/:name", a.handleProfileView)
	r.GET("/profile/:name/edit", a.handleProfileEdit)
	r.POST("/profile", a.handleProfileCreate)
	r.POST("/profile/:name/update", a.handleProfileUpdate)
	r.POST("/profile/:name/delete", a.handleProfileDelete)
	r.POST("/profile/:name/oem/preview", a.handleProfileOEMPreview)

	// 组 J：M5 批量编排（E-78~E-88，/batch 子树；双语义路径 + 纯写
	// /batch/:id/cancel、/batch/:id/retry、/batch/:id/skip）。
	r.GET("/batch", a.handleBatchList)
	r.GET("/batch/:id", a.handleBatchDetail)
	r.GET("/batch/:id/items", a.handleBatchItems)
	r.POST("/batch", a.handleBatchCreate)
	r.POST("/batch/:id/cancel", a.handleBatchCancel)
	r.POST("/batch/:id/retry", a.handleBatchRetry)
	r.POST("/batch/:id/skip", a.handleBatchSkip)

	// 组 K：M5 完整审计（E-83~E-87，/audit 子树；GET 读 / 纯写 export、retention、purge）。
	r.GET("/audit", a.handleAuditPage)
	r.GET("/audit/:id", a.handleAuditEvent)
	r.POST("/audit/export", a.handleAuditExport)
	r.POST("/audit/retention", a.handleAuditRetention)
	r.POST("/audit/purge", a.handleAuditPurge)

	return r
}

func (a *App) base(active string) Base {
	return Base{
		CSRFToken:   a.csrf.Token(),
		Title:       "带外服务器管理工具",
		Version:     a.version,
		ActiveNav:   active,
		AuthEnabled: a.auth != nil,
	}
}

func (a *App) html(c *gin.Context, status int, body string) {
	c.Data(status, "text/html; charset=utf-8", []byte(body))
}

// renderOr500 渲染命名模板；失败按系统级失败处理（500 + C-19 脱敏页）。
func (a *App) renderOr500(c *gin.Context, name string, data any) (string, bool) {
	body, err := a.renderer.Render(name, data)
	if err != nil {
		slog.Error("template render failed", "code", "E-INTERNAL", "action", "render", "result", "fail", "tmpl", name, "err", err.Error())
		c.Header("HX-Retarget", "#toast-stack")
		a.html(c, http.StatusInternalServerError, StartupErrorHTML)
		return "", false
	}
	return body, true
}

func (a *App) retarget(c *gin.Context, target, reswap string) {
	c.Header("HX-Retarget", target)
	c.Header("HX-Reswap", reswap)
}

// normalizeListQuery 与 store.NormalizeQuery 同口径，防止 tableData 被
// writeSuccess(asset.ListQuery{}) 调用时 q.Size=0 导致 pageCount 除零 panic。
// 这是表现层自己的防御：任何来源（query / form / 内部空值）都必须先归一。
func normalizeListQuery(q asset.ListQuery) asset.ListQuery {
	if q.Page < 1 {
		q.Page = 1
	}
	if q.Size < 1 || q.Size > 100 {
		q.Size = 20
	}
	if q.Protocol != "IPMI" && q.Protocol != "Redfish" {
		q.Protocol = ""
	}
	return q
}

// parseQuery 读取 E-05 / E-15 的筛选参数并归一（与 store.NormalizeQuery 同口径）。
func parseQuery(values interface{ Get(string) string }) asset.ListQuery {
	page, _ := strconv.Atoi(values.Get("page"))
	size, _ := strconv.Atoi(values.Get("size"))
	return normalizeListQuery(asset.ListQuery{
		Group:    values.Get("group"),
		Tag:      values.Get("tag"),
		Protocol: values.Get("protocol"),
		Q:        values.Get("q"),
		Sort:     values.Get("sort"),
		Page:     page,
		Size:     size,
	})
}

func filterState(q asset.ListQuery) FilterState {
	return FilterState{
		Group: q.Group, Tag: q.Tag, Protocol: q.Protocol,
		Q: q.Q, Sort: q.Sort, Size: q.Size,
	}
}

func splitTags(s string) []string {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	out := make([]string, 0, 10)
	for _, t := range strings.Split(s, ";") {
		if t = strings.TrimSpace(t); t != "" {
			out = append(out, t)
		}
	}
	return out
}

// tableData 构造 asset_table.html 的 ViewModel（唯一数据源 E-05）。
func (a *App) tableData(q asset.ListQuery) (TableData, error) {
	q = normalizeListQuery(q) // 防御内部空 ListQuery{}：Size 必须 > 0 才能算 pageCount
	rows, total, err := a.svc.List(q)
	if err != nil {
		return TableData{}, err
	}
	data := TableData{
		Base:       a.base("assets"),
		Rows:       make([]TableRow, 0, len(rows)),
		Total:      total,
		Filter:     filterState(q),
		Page:       q.Page,
		EmptyTitle: "暂无资产",
		EmptyHint:  "点击「新增资产」开始录入，或使用 CSV 批量导入。",
	}
	if q.Group != "" || q.Tag != "" || q.Protocol != "" || q.Q != "" {
		data.HasFilter = true
		data.EmptyTitle = "没有匹配的资产"
		data.EmptyHint = "请调整筛选条件后重试。"
	}
	for _, v := range rows {
		data.Rows = append(data.Rows, TableRow{
			ID: v.ID, Name: v.Name, BmcIP: v.BMCIp, Protocol: v.Protocol,
			Vendor: v.Vendor, Group: v.Group, TagsList: splitTags(v.Tags),
			HasCredential: v.HasCredential, ProbeStatus: v.ProbeStatus,
			IsIPMI: v.Protocol == "IPMI", IsRedfish: v.Protocol == "Redfish",
		})
	}
	pageCount := (total + q.Size - 1) / q.Size
	if pageCount < 1 {
		pageCount = 1
	}
	data.PageCount = pageCount
	data.From = (q.Page-1)*q.Size + 1
	if total == 0 {
		data.From = 0
	}
	data.To = q.Page * q.Size
	if data.To > total {
		data.To = total
	}
	data.PrevPage = q.Page - 1
	if data.PrevPage < 1 {
		data.PrevPage = 1
	}
	data.NextPage = q.Page + 1
	if data.NextPage > pageCount {
		data.NextPage = pageCount
	}
	return data, nil
}

func (a *App) statsData() StatsData {
	s, err := a.svc.Stats()
	if err != nil {
		return StatsData{}
	}
	pct := func(part, total int) int {
		if total <= 0 {
			return 0
		}
		return part * 10 / total
	}
	return StatsData{
		Total: s.Total, GroupCount: s.Groups,
		IPMICount: s.ProtocolIPMI, RedfishCount: s.ProtocolRedfish,
		IPMIPct10: pct(s.ProtocolIPMI, s.Total), RedfishPct10: pct(s.ProtocolRedfish, s.Total),
		ReachableCount: s.ProbeReachable, UnreachableCount: s.ProbeUnreachable,
		UnknownCount: s.ProbeUnknown,
	}
}

func (a *App) options() *OptionsState {
	groups, tags, err := a.svc.FilterOptions()
	if err != nil {
		return &OptionsState{}
	}
	return &OptionsState{Groups: groups, Tags: tags}
}

// successExtras 拼接成功写的一次请求连带刷新的 OOB 片段（禁止承载主内容）。
// totalLineOOB 渲染资产页头「共 N 台资产」计数行的 OOB 片段（QA P2-17）。
func (a *App) totalLineOOB(q asset.ListQuery) string {
	td, err := a.tableData(q)
	if err != nil {
		return ""
	}
	s, err := a.renderer.Render("assets_total.html", td)
	if err != nil {
		return ""
	}
	return s
}

func (a *App) successExtras(message string) string {
	var b strings.Builder
	if s, err := a.renderer.Render("toast.html", ToastData{Kind: "success", Message: message}); err == nil {
		b.WriteString(s)
	}
	if s, err := a.renderer.Render("dashboard_stats.html", a.statsData()); err == nil {
		b.WriteString(strings.Replace(s, `aria-live="polite">`,
			`aria-live="polite" hx-swap-oob="true">`, 1))
	}
	if s, err := a.renderer.Render("filter_options.html", FilterOptionsData{Options: a.options()}); err == nil {
		b.WriteString(s)
	}
	// 计数行同属「写后不一致」的高频项，随成功片段一起 OOB 刷新。
	b.WriteString(a.totalLineOOB(asset.ListQuery{}))
	return b.String()
}

// pageContent 把页面片段作为 template.HTML 注入整页。
func (a *App) renderPage(c *gin.Context, active string, content string) {
	body, ok := a.renderOr500(c, "layout.html", PageData{
		Base: a.base(active), Content: template.HTML(content),
	})
	if ok {
		a.html(c, http.StatusOK, body)
	}
}
