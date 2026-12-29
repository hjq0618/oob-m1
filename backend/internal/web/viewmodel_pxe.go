package web

import "html/template"

// M4 iPXE 装机服务 ViewModel。字段与 21_m4_api_contract.md §9.1 及
// frontend/templates/pxe_*.html 逐项对齐。
//
// 红线：一律不含任何凭据字段（无 password / password_enc / username 值 / 主密钥 /
// BMC 响应原文）。sha256 仅用于资源与产物清单展示，绝不进 Toast。
//
// 本文件刻意不 import internal/pxe：展示层只用基础类型结构，由 handler_pxe.go
// 负责把 pxe 包结果模型转换成这些 ViewModel，避免表现层与协议层类型耦合。

// PxeServiceView 是服务状态的展示子集（模板只取枚举与摘要）。
type PxeServiceView struct {
	Status          string
	DHCPMode        string
	ListenerSummary string
	OptInEnabled    bool
}

// PxeConfigView 是配置表单的展示子集。
type PxeConfigView struct {
	Bind           string
	DHCPPort       int
	TFTPPort       int
	HTTPPort       int
	DHCPMode       string
	AssetDir       string
	NextServer     string
	ISOMaxBytes    int64
	SecureBootMode string
	TaskTimeout    string
}

// PxeConsoleData 对应 pxe_console.html（E-50）。
// 模板按前端约定不访问 Service / Config 的子字段，二者仅保留以对齐契约 §9.1，
// 实际服务状态由 E-53 手动刷新后由 pxe_service.html 片段承载。
type PxeConsoleData struct {
	Base
	Service              PxeServiceView
	Config               PxeConfigView
	OptInEnabled         bool
	LoaderReady          bool
	KernelReady          bool
	Bind                 string
	NextServer           string
	DHCPPort             int      // 数据面高级配置回显：已存 DHCP 端口（与 pxe_config.html 片段一致）
	TFTPPort             int      // 数据面高级配置回显：已存 TFTP 端口
	HTTPPort             int      // 数据面高级配置回显：已存 HTTP 端口
	DHCPMode             string   // 数据面高级配置回显：已存 DHCP 模式
	NICs                 []string // 本机非回环 IPv4 单播地址，供 bind 下拉选择（零配置核心）
	ResourceCount        int
	TaskCount            int
	ExposedHint          string
	ProgressBoundaryHint string
	GPLDownloads         []PxeGPLLink // E-67：四个必需 GPL 引导镜像官方下载地址（纯参考，工具不分发）
	// ConsoleDataJSON 是随整页下发的方案详情 + 介质清单 JSON（F-02 方案联动预填），
	// 由 pxe_console.js 解析回填；只含方案声明标量与介质清单，不含凭据。
	// 类型用 template.JS：值已是一次编码好的 JSON 文本，模板在 <script> 上下文必须
	// 原样透传，不能再按普通字符串做 JS 字符串字面量包装/转义（否则二次编码，前端
	// 单次 JSON.parse 拿到的是字符串而非对象）。
	ConsoleDataJSON template.JS
	// OsFields 是 /pxe 一键装机页 OS 结构化字段组的投影（v4 C1 共享片段）：
	// 模板据此 {{template "pxeOsFields" .}} 渲染 Linux / Windows 组；IsWindows 决定分支。
	OsFields OsFields
	// Admission 是 ② 准入清单区（阶段 3）的服务端首屏投影；写操作成功后整页刷新。
	Admission PxeAdmissionView
	// ObservedCount 是 ① 观测区「仅本次运行内（N 条，重启清空）」的总条数。
	ObservedCount int
	// Plan 是 ③ 装机计划区（阶段 3）：每台的方案、状态与「可否备料」。
	Plan PxePlanView
	// Boot 是 ④ 启动目标机区（阶段 3）：BMC 可用性与最近一次响应状态。
	Boot PxeBootView
	// TasksData 是 ⑤ 任务与进度区首屏数据（与 5s 轮询片段同一份结构）。
	TasksData PxeTasksData
}

// PxeBootView 是 ④ 启动目标机区的页面数据。
type PxeBootView struct {
	Rows     []PxeBootRowView
	Disabled bool
}

// PxeBootRowView 是 ④ 表格一行。
type PxeBootRowView struct {
	MAC         string
	MACHex      string
	IP          string
	AssetID     int64
	Hostname    string
	PlanName    string
	HasBMC      bool   // 资产存在且有 BMC 凭据（决定「自动(BMC)」是否可点）
	ModeText    string // 自动(BMC) / 手动
	BootItem    string // 启动项：未设置 / 已设置
	PowerText   string // 上电：未上电 / 待手动 / 已上电
	Prepared    bool   // 已备料（有任务在跑）才允许下发
	CanBoot     bool
	Status      string // 尚未下发 / 已响应 / 未响应 / 手动
	StatusClass string
	Detail      string
	// Probe* 是「刷新真实状态」读回的 BMC 真实值（只读）。
	// 为空表示还没点过刷新，此时 启动项/上电 列显示的是派生值（标注"派生"）。
	ProbePower  string
	ProbeBoot   string
	ProbeDetail string
	ProbeAt     string
}

// PxePlanView 是 ③ 装机计划区的页面数据。
type PxePlanView struct {
	Rows     []PxePlanRowView
	Pending  int  // 待装台数（已加入计划且未锁定的）
	Ready    int  // 可备料的台数（有方案且未锁定）
	Disabled bool // 服务未装配
}

// PxePlanRowView 是 ③ 表格一行。
type PxePlanRowView struct {
	MAC        string
	MACHex     string
	IP         string
	Hostname   string
	AssetID    int64
	PlanID     int64
	PlanName   string
	State      string // 未选方案 / 可备料 / 已下发（任务在跑）/ 已消费（装过一次）
	StateClass string // warn / ready / ok / muted
	Locked     bool
	Consumed   bool
	CanPrepare bool
	// Preflight / PreflightClass 是 ③ 的「预检」列：按方案引用的模板是否齐备给出
	// ✅可装 / ⚠缺ISO / ⚠缺应答 等判定（只读检查，不生成产物）。
	Preflight      string
	PreflightClass string
}

// PxeAdmissionView 是 ② 准入清单区的页面数据。
// Used/Limit 是容量口径（maxAdmissionTargets=30，池 .98–.127）；
// Plans 是 ③/② 每台可选方案（来自装机模板里 kind=batch 的那批）。
type PxeAdmissionView struct {
	Rows      []PxeAdmissionRowView
	Plans     []PxePlanOption
	Used      int
	Limit     int
	PoolFree  int // standalone 池剩余可用地址数（PoolUsage 的 total-used）
	CSRFToken string
	PoolHint  string
	Disabled  bool // 服务未装配 / 准入不可用时置灰新增
}

// PxeAdmissionRowView 是 ② 表格一行（全字段自动转义，无凭据）。
type PxeAdmissionRowView struct {
	MAC      string
	MACHex   string
	IP       string
	Netmask  string
	Gateway  string
	Hostname string
	AssetID  int64
	PlanID   int64
	PlanName string
	Protocol string
	Consumed bool
	Locked   bool
	Joined   bool // 已加入装机计划（plan_id>0）；③ 的待装清单就是这些行
}

// PxePlanOption 是方案下拉的一项。
type PxePlanOption struct {
	ID   int64
	Name string
}

// PxeGPLLink 是需用户自备的 GPLv2 引导镜像下载信息（仅展示，不托管二进制）。
type PxeGPLLink struct {
	Name string
	Arch string
	URL  string
}

// PxeServiceData 对应 pxe_service.html（E-51 / E-52 / E-53）。
// LastStartError 仅由一键装机成功出口的 OOB 状态区刷新填充（非空时展示），
// 属系统级启动诊断串、模板自动转义，绝不插值用户输入 / 凭据。
type PxeServiceData struct {
	Base
	Status          string
	DHCPMode        string
	ListenerSummary string
	OptInEnabled    bool
	LastStartError  string
	Diagnostics     []PxeDiagItem
	// LastSkip* 是最近一次 standalone 租约跳过的脱敏快照（B 路可观测性接线）；
	// HasLastSkip=false 表示尚无跳过记录，页面显示「无」。MAC 仅尾号、不含完整地址。
	HasLastSkip         bool
	LastSkipReason      string
	LastSkipReqMAC      string
	LastSkipOccupantMAC string
	LastSkipReservedIP  string
	LastSkipAt          string
	// Retained 是「关总闸急停」时保留的状态摘要（准入条数 / 活跃任务条数）：
	// 急停不释放任何状态，页面必须如实显示，否则「留着的状态」永远只有排障时才发现。
	RetainedAdmission int
	RetainedTasks     int
}

// PxeDiagItem 是状态页展示的脱敏诊断计数项（仅稳定 code + 计数，绝无请求体/用户输入）。
type PxeDiagItem struct {
	Code  string
	Count int
	// NotApplicable 为 true 表示当前 DHCP 模式下该项不适用（B3）：展示侧隐藏或标注
	// 「本模式不适用」，不再展示恒 0 计数。
	NotApplicable bool
}

// PxeConfigData 对应 pxe_config.html（E-54）。
type PxeConfigData struct {
	Base
	Bind           string
	DHCPPort       int
	TFTPPort       int
	HTTPPort       int
	DHCPMode       string
	AssetDir       string
	NextServer     string
	ISOMaxBytes    int64
	SecureBootMode string
	TaskTimeout    string
	NICs           []string // 本机非回环 IPv4 单播地址，供 bind 下拉选择
	// BindMissing 表示已保存的 Bind 不在当前网卡快照中（换了网卡 / VMnet 改名 /
	// 网卡禁用）。模板据此补一个 selected 的「当前配置」option，不能静默回落到
	// 「请选择本机网卡 IP」，否则用户以为监听地址丢了。
	BindMissing bool
	// PoolFrom / PoolTo 是 standalone 多目标装机的地址池边界（含端点）。
	// 留空表示"按 bind 网段推导 .98–.127"，模板里用 EffectivePool 的结果做占位提示。
	PoolFrom string
	PoolTo   string
	PoolHint string // 生效池的可读摘要，如「192.168.17.98–192.168.17.127（共 30 个）」
	// NICDetail 是同一批网卡的详细视图（掩码 / 网关候选 / 推荐池），
	// 供配置文件里的「选网卡自动带出」联动（data-wb-nic-link）。
	NICDetail []NICView
	// ConfigSourceNote 是配置来源与「被忽略字段」的一行提示（磁盘 / 默认 / 页面保存），
	// 让「重启后行为变了」有据可查；空串表示无需展示。
	ConfigSourceNote string
}

// NICView 是本机一块可装机网卡的候选参数（只读展示，不落库）。
// 网关候选取同网段 .1：现场装机网段几乎都是 x.x.x.1，用户可再改。
type NICView struct {
	Name     string `json:"name"`
	IP       string `json:"ip"`
	Mask     string `json:"mask"`
	Prefix   int    `json:"prefix"`
	Gateway  string `json:"gateway"`
	PoolFrom string `json:"pool_from"`
	PoolTo   string `json:"pool_to"`
	PoolSize int    `json:"pool_size"`
}

// PxeServicePageData 对应 pxe_service_page.html（GET /pxe-service）。
// 只承载评审定稿的三块：状态行、数据面配置、三开关（开关在 pxe_service.html 片段内）。
type PxeServicePageData struct {
	Base
	Service PxeServiceData
	Config  PxeConfigData
}

// PxeResourceItem 是资源清单行（ExpectedSHA256 只在展示表格出现）。
type PxeResourceItem struct {
	Name           string
	Arch           string
	Version        string
	License        string
	Source         string
	Kind           string
	Present        bool
	VerifyStatus   string
	ExpectedSHA256 string
}

// PxeResourcesData 对应 pxe_resources.html（E-55 / E-56 / E-67）。
type PxeResourcesData struct {
	Base
	Items         []PxeResourceItem
	FailedItems   []PxeResourceItem // E-56 校验失败/缺失项明细（模板按 .FailedItems 渲染）
	VerifySummary string
	ImportSummary string // E-67：最近一次 GPL 二进制导入回填结果（系统固定文案）
}

// PxeIsoItem 是 ISO 与提取产物清单行。
type PxeIsoItem struct {
	RelName string // 完整清单名（iso/<sha12>/<name>），仅用于删除定位，绝不进 Toast
	Name    string // basename，仅供展示
	Kind    string
	Size    int64
	Sha256  string
	OSKey   string // 介质解析出的系统类型；空表示未归类（行上标出，存模板时在弹层里指定）
	// Sha12 是该介质目录名（iso/<sha12>/…），「重新检测」按它定位。
	Sha12 string
	// 以下各项是介质 OS 检测结果（仅 iso-image 行有值；其它 Kind 恒空）：
	// BuildLabel 是 Windows 的机制化版本标签（如 "2019 (10.0.17763)"）；DetectSource 是
	// 来源白名单（wim-xml / treeinfo / os-release / disk-info / filename-guess / manual），
	// 空表示未检出；Display 是介质内的展示名（WIM DISPLAYNAME 或 Linux 发行版名）。
	// VersionLabel 是「介质版本（检测）」列的主文案：Windows 取 BuildLabel，Linux 取
	// treeinfo / os-release / .disk/info 读出的「发行版 + 版本」。
	BuildLabel   string
	VersionLabel string
	// VersionToken 是可直接进菜单/应答的版本记号；空表示该介质「待补版本」，
	// 页面显示补版本入口，且不能存为模板 / 用于一键装机（后端 T-124 兜底）。
	VersionToken  string
	NeedsVersion  bool
	DetectSource  string
	Display       string
	DetectedAt    string
	// BootPairText 是 Debian 介质的「引导件 ↔ 安装树」配对提示，仅 iso-image 行有值；
	// BootPairTone 取 success / danger / warning / neutral，供徽标配色。
	// 只展示版本串与结论，不阻断操作（阻断在替换引导件入口，错误码 T-129）。
	BootPairText string
	BootPairTone string
}

// PxeIsoData 对应 pxe_iso.html（E-61 / E-62）。
type PxeIsoData struct {
	Base
	Items         []PxeIsoItem
	ImportSummary string
	// ImportProgress 是 R-12 一次性导入进度串（已接收 → 校验 → 解包 → 完成，含字节数/耗时）。
	ImportProgress string
}

// PxeMediaMatch 是一份已导入介质上的适用性结论（展示用，不引 pxe 类型）。
type PxeMediaMatch struct {
	Label     string
	TierText  string
	TierClass string // ok / warn / bad / muted
	Detail    string
}

// PxeDriverItem 是驱动库列表的一行（Windows 驱动包）。
type PxeDriverItem struct {
	Name            string
	Files           int
	SizeText        string
	INFs            string   // 逗号连接的 .inf 名（仅展示）
	HardwareIDCount int      // 硬件 ID 条数
	Sections        []string // 有硬件 ID 的段名
	Problems        []string // 结构阻断项（非空即不可注入）
	Warnings        []string
	Valid           bool
	VerifiedDate    string // 上次校验日期 YYYY-MM-DD（第一层）；空=未校验
	VerifiedClock   string // 上次校验时间 HH:MM（第二层，UTC）
	VerifiedFull    string // 完整 UTC 时间，进 title
	// 适用性（按全部已导入 Windows 介质逐份判定）：
	TierText    string
	TierClass   string // ok / warn / bad / muted
	TierDetail  string
	TierSummary string // 表格副行用的短结论（原因），完整说明留在 title
	Match       []string
	TargetLabel string
	HasTarget   bool
	// Media 是每份介质的结论；MediaLabels 为适配的版本清单（带 ✓ / △ 前缀）；
	// MediaText 用于表格副行，MediaFull 全量结论进 title。
	Media       []PxeMediaMatch
	MediaLabels []string
	MediaText   string
	MediaFull   string
	// SearchHay 是服务端拼好的小写搜索串（包名 / INF / 段名 / 结论 / 适用版本 / 体积），
	// 前端搜索直接用它过滤，不再逐键发请求。
	SearchHay string
}

// PxeDriversData 对应 pxe_drivers.html（驱动库面板，挂在 /pxe-config 介质导入区）。
type PxeDriversData struct {
	Base
	Items []PxeDriverItem
	// MediaCount / MediaLabels 是已导入且检出 build 的 Windows 介质数量与版本清单；
	// 0 份时适用性一律「未判定」。
	MediaCount  int
	MediaLabels []string
	Disabled    bool // 服务未装配
	// Query 是本次搜索词（驱动名 / 适用系统版本），回填到搜索框；
	// Filtered / Total 用于「筛出 N / 共 M 个包」的一行提示。
	Query    string
	Filtered bool
	Total    int
	// Summary 是「N 个包 / M 个可注入 / K 个与已导入介质不适用」的一行摘要。
	Summary string
}

// PxeTaskItem 是装机任务行。Stage 为进程内瞬时状态，不承诺 OS 安装百分比。
type PxeTaskItem struct {
	ID         string
	AssetID    int64
	Protocol   string
	Stage      string
	StageLabel string
	CreatedAt  string
	UpdatedAt  string
	HasTimeout bool
	// ClaimState / ActualMAC / ClaimLabel 是 v4 A1/A4 认领态投影：
	// unclaimed=监听中(未认领)，ActualMAC 恒空；claimed=已认领，ActualMAC 为实际 MAC。
	// ActualMACColon 是冒号形态完整 MAC（展示用），ActualMAC 保留 12 位 hex 契约。
	ClaimState     string
	ActualMAC      string
	ActualMACColon string
	ClaimLabel     string
	// IsTerminal 标记任务已结束；EndReason 是终态的固定文案（活跃任务为空串）。
	IsTerminal bool
	EndReason  string
	// SupersededBy 是「被哪条新任务顶替」（仅已取代有值）。
	SupersededBy string
}

// PxeTasksData 对应 pxe_tasks.html（E-63 / E-64 / E-65 / E-66）。
// ShowAll / HiddenCount 支撑「默认只看活跃任务」的开关：已结束任务默认隐藏，
// 但计数如实回显，避免用户以为任务凭空消失。
type PxeTasksData struct {
	Base
	Tasks                []PxeTaskItem
	ProgressBoundaryHint string
	ShowAll              bool
	HiddenCount          int
}

// PxeConfirmData 对应 pxe_confirm.html（E-51 / E-52 / E-63 二次确认）。
// ConfirmField 复用 M3 在 viewmodel.go 中的既有定义；Title / Summary 恒为固定文案，
// 不插值任何用户输入；Fields 只承载动作意图，绝不含凭据值。
type PxeConfirmData struct {
	Base
	AssetID int64
	Action  string
	Title   string
	Summary string
	Fields  []ConfirmField
}
