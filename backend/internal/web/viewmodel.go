package web

import (
	"html/template"

	"oob-m1/internal/ipmi"
	"oob-m1/internal/pipeline"
	"oob-m1/internal/profile"
	"oob-m1/internal/redfish"
)

// ViewModel 字段契约与 project/frontend/README.md §7 逐项对齐。
// 所有片段字段都不含 password / password_enc / 主密钥 / CSRF token 之外的敏感值。

// Base 是所有 ViewModel 的公共基类（整页与含表单/写按钮的片段必带 CSRFToken）。
type Base struct {
	CSRFToken string
	Title     string
	Version   string
	ActiveNav string
	// AuthEnabled 决定整页顶部横幅文案：false 保留 B-01「未启用认证」冻结原文，
	// true 改为「已启用口令认证」，避免出现与事实相反的提示。
	AuthEnabled bool
}

// PageData 对应 layout.html / appshell.html 整页。
type PageData struct {
	Base
	Content template.HTML // 已渲染片段，避免 html/template 二次转义
}

// FilterState 对应筛选栏 / 表头的 .Filter。
type FilterState struct {
	Group    string
	Tag      string
	Protocol string
	Q        string
	Sort     string
	Size     int
}

// OptionsState 对应 .Options{Groups,Tags}；可为 nil。
type OptionsState struct {
	Groups []string
	Tags   []string
}

type FilterBarData struct {
	Base
	Filter  FilterState
	Options *OptionsState
}

// TableRow 是 asset_table.html 的行模型（不含 username / 密文 / 口令）。
type TableRow struct {
	ID            int64
	Name          string
	BmcIP         string
	Protocol      string
	Vendor        string
	Group         string
	TagsList      []string
	HasCredential bool
	ProbeStatus   string
	IsIPMI        bool
	IsRedfish     bool
}

type TableData struct {
	Base
	Rows         []TableRow
	Total        int
	HasFilter    bool
	ErrorMessage string
	EmptyTitle   string
	EmptyHint    string
	Filter       FilterState
	Page         int
	PageCount    int
	From         int
	To           int
	PrevPage     int
	NextPage     int
	PageAdjusted bool // F-12：请求页码越界（>last）已回钳到第 1 页，分页区据此给出可读提示
}

type AssetsPageData struct {
	Base
	Total         int
	FilterBarHTML template.HTML
	TableHTML     template.HTML
	StatsHTML     template.HTML // Wave1：assets.html 分区一「概览统计」（dashboard_stats 片段内部）
	PanelHTML     template.HTML // Wave1：assets.html 分区三「CSV 批量导入」（import_panel 片段）
}

type StatsData struct {
	Total            int
	GroupCount       int
	IPMICount        int
	RedfishCount     int
	IPMIPct10        int
	RedfishPct10     int
	ReachableCount   int
	UnreachableCount int
	UnknownCount     int
}

type DashboardPageData struct {
	Base
	Total     int
	StatsHTML template.HTML
	EmptyHTML template.HTML
}

type ImportPageData struct {
	Base
	PanelHTML template.HTML
}

type ImportPanelData struct{ Base }

// FormData 对应 asset_form.html。Password 永远不进 ViewModel（口令框 value 恒空）。
type FormData struct {
	Base
	Mode          string // new / edit
	FormAction    string
	Name          string
	BmcIP         string
	Protocol      string
	Vendor        string
	Username      string
	Group         string
	Port          string
	Tags          string
	ID            int64
	HasCredential bool
	ProbeStatus   string
	LastProbeAt   string
	CreatedAt     string
	UpdatedAt     string
	Errors        map[string]string
	ErrorSummary  string
	Options       *OptionsState
}

type ConfirmData struct {
	Base
	ID         int64
	TargetName string
	TargetIP   string
}

type ImportIssue struct {
	Line       int
	ReasonCode string
	ReasonText string
	Field      string // 出错列名（文件级 / 列数不符 / 重复时为空）
	RawValue   string // 出错列原值；凭据列恒为脱敏占位
}

// ImportReportData 含计数 + 明细；明细仅回显出错那一列的原值，凭据列脱敏。
type ImportReportData struct {
	Base
	Summary   string
	Total     int
	Succeeded int
	Skipped   int
	Failed    int
	Issues    []ImportIssue
}

type ProbeBadgeData struct {
	AssetID int64
	Status  string
	IsIPMI  bool
}

type ToastData struct {
	Kind    string
	Message string
}

type FilterOptionsData struct{ Options *OptionsState }

type EmptyStateData struct {
	Kind        string
	Title       string
	Hint        string
	ActionLabel string
}

type MinimalMessage struct{ Message string }

// ---- M5 厂商 Profile / 批量编排 / 审计 ViewModel（25_m5_architecture.md §8 / 27_m5_api_contract.md）----
// 所有字段均不含 password / password_enc / 主密钥 / 口令 / 密文；OEM 命令为固定白名单字符串。

// ProfileListData —— E-70 厂商 Profile 列表（根 #profile-list）。
type ProfileListData struct {
	Base
	Profiles []profile.Profile
	Dir      string // Profile 文件目录（运维可见，不含密文）
}

// DriverListData —— 厂商驱动资料库列表（根 #profile-drivers）。
type DriverListData struct {
	Base
	Links []profile.DriverLink
	Dir   string
}

// DriverFormData —— 厂商驱动新增/修改表单（根 #driver-form）。
type DriverFormData struct {
	Base
	Mode       string // new / edit
	FormAction string
	Link       profile.DriverLink
	Category   string
}

// ProfileViewData —— E-71 单 Profile 视图（根 #profile-view）。
type ProfileViewData struct {
	Base
	Profile profile.Profile
}

// ProfileFormData —— E-72/73/76 Profile 创建/编辑表单（根 #profile-form）。
// 口令恒不进 ViewModel；OEM 命令以换行分隔的纯文本编辑。
type ProfileFormData struct {
	Base
	Mode            string // new / edit
	FormAction      string
	Name            string
	Vendor          string
	DefaultUsername string
	RedfishBasePath string
	OEMCommandsRaw  string // 换行分隔
	Notes           string
	Errors          map[string]string
	ErrorSummary    string
}

// BatchListData —— E-79 批量任务列表（根 #batch-list）。
type BatchListData struct {
	Base
	Jobs []pipeline.PipelineView
}

// BatchDetailData —— E-80 批量任务详情（根 #batch-detail，含轮询片段）。
type BatchDetailData struct {
	Base
	Job pipeline.PipelineView
}

// BatchItemsData —— E-82 批量任务明细轮询片段（根 #batch-items，hx-trigger 每 5s）。
type BatchItemsData struct {
	Base
	Job pipeline.PipelineView
}

// BatchConfirmData —— E-78 / E-87 / E-88 服务端二次确认（根 #dialog-slot）。
// 只承载固定文案、系统枚举、资产 ID 与计数；绝不含凭据 / 口令 / 密文 / BMC 地址。
// Op 区分三种确认语义（create|retry|skip），模板据此决定标题文案与透传隐藏域。
type BatchConfirmData struct {
	Base
	Op             string // create|retry|skip
	OpLabel        string // 操作名固定文案（创建批量任务 / 重试失败项 / 跳过失败项）
	FormAction     string // 确认提交路径（/batch 或 /batch/{id}/retry|skip）
	ResultTarget   string // 执行成功后的刷新目标（#batch-list / #batch-detail）
	Title          string // 对话框标题（固定文案，零插值）
	Summary        string // 风险说明（固定文案，零插值）
	Action         string // 批量动作枚举（power-on|power-off|pxe-once|probe）
	JobID          string // retry / skip 的任务 ID（create 为空）
	TargetCount    int    // 目标节点数（create 为所选资产数，retry/skip 为失败项数）
	AssetIDsRaw    string // 逗号拼接的资产 ID（隐藏域透传，由模板自动转义）
	AssetIDSummary string // 资产 ID 摘要（>10 个时截断为「前 10 + 等 N 台」）
	Note           string // 备注（仅 create 透传）
}

// AuditRowView —— E-83/85 审计行（不含 PrevHash/Hash 链字段，27 §5 明确不外暴露链）。
type AuditRowView struct {
	ID           int64
	OccurredAt   string
	ActorType    string
	ActorID      string
	Op           string
	TargetKind   string
	TargetID     int64
	Result       string
	ErrorCode    string
	RequestID    string
	DetailMasked string
	DurationMs   int64
	// 界面显示用中文名；Op/TargetKind/Result 保留入库代码值，便于排查与导出对照。
	OpText     string
	KindText   string
	ResultText string
}

// AuditStatsView —— 审计统计（根 #audit-stats）。
type AuditStatsView struct {
	Total        int
	ByOpText     []AuditCountView
	ByResultText []AuditCountView
}

// AuditCountView —— 统计里的一项：中文名 + 条数（按条数降序、同名再按名称排序）。
type AuditCountView struct {
	Label string
	Count int
}

// AuditQueryData —— E-83 审计查询页（根 #audit-query）。
type AuditQueryData struct {
	Base
	Rows     []AuditRowView
	Stats    AuditStatsView
	Filter   AuditFilterView
	HasQuery bool
	// RangeError 非空表示起始晚于截止：已忽略时间段条件，需在筛选区上方提示。
	RangeError string
	// QA UI#6：操作 / 目标类型改为后端枚举下拉，避免用户手输错值查不到记录。
	// Value 为落库代码值（与 002 迁移 CHECK 一致，用于查询），Label 为界面中文名。
	OpOptions   []AuditOption
	KindOptions []AuditOption
	// 分页（结果不再固定「最近 100 行」）：Page 从 1 起，PageSize ∈ {20,50,100}。
	Page      int
	PageSize  int
	PageCount int
	PrevPage  int
	NextPage  int
}

// AuditOption —— 审计筛选下拉项：value 是入库代码值，label 是中文显示名。
type AuditOption struct {
	Value string
	Label string
}

// auditOpOptions / auditKindOptions 与迁移 002（ck_audit_op）及 web 层
// auditPlanFor 的映射保持一致；新增写操作时两处必须同步。
// 注：target_kind 在 002 表结构中无 CHECK 约束（自由 TEXT），下拉白名单仅约束
// 界面可选项，新增 kind 无需结构迁移。
var auditOpOptions = []AuditOption{
	{"create", "新增"},
	{"update", "修改"},
	{"delete", "删除"},
	{"import", "导入"},
	{"export", "导出"},
	{"probe", "探活"},
	{"login", "登录"},
	{"key_rotate", "密钥轮换"},
	{"pipeline_create", "批次创建"},
	{"pipeline_update", "批次更新"},
	{"pipeline_retry", "批次重试"},
	{"pipeline_skip", "批次跳过"},
	{"pipeline_cancel", "批次取消"},
}

var auditKindOptions = []AuditOption{
	{"asset", "资产"},
	{"template", "装机模板"},
	{"pxe_config", "数据面配置"},
	{"pxe_service", "装机服务"},
	{"install", "装机任务"},
	{"iso", "ISO 镜像"},
	{"pxe_resource", "PXE 资源"},
	{"profile", "配置档"},
	{"profile_driver", "厂商驱动"},
	{"audit_config", "审计配置"},
	{"audit", "审计记录"},
	{"batch", "批量任务"},
	{"session", "会话"},
}

// AuditFilterView —— 审计查询表单字段（不含 prev_hash/hash）。
type AuditFilterView struct {
	Since      string
	Until      string
	Op         string
	TargetKind string
	TargetID   string
	RequestID  string
}

// 审计结果代码 → 中文。库里只有 ok / fail 两个值（002 迁移 CHECK），
// 未知值原样回显，避免新增状态时界面变空。
var auditResultLabels = map[string]string{"ok": "成功", "fail": "失败"}

// auditOptionLabelMap 由下拉列表反推 value→label 映射，保证下拉与表格用同一套中文名。
func auditOptionLabelMap(opts []AuditOption) map[string]string {
	m := make(map[string]string, len(opts))
	for _, o := range opts {
		m[o.Value] = o.Label
	}
	return m
}

var auditOpLabelMap = auditOptionLabelMap(auditOpOptions)
var auditKindLabelMap = auditOptionLabelMap(auditKindOptions)

// auditLabel 取中文名；未收录的代码值原样返回（排查时仍能看出是什么）。
func auditLabel(m map[string]string, code string) string {
	if s, ok := m[code]; ok {
		return s
	}
	return code
}

// ---- M2 IPMI 模块 ViewModel（11_m2_architecture.md §8 / 12_m2_api_contract.md §7）----
// 所有字段均不含 password / password_enc / 主密钥 / 口令 / 密文；Raw 仅前端展示。

// IpmiConsoleData —— E-20 IPMI 控制台。
type IpmiConsoleData struct {
	Base
	AssetID       int64
	Name          string
	BmcIP         string
	Protocol      string
	HasCredential bool
}

// PowerData —— E-21 电源操作结果（#ipmi-result）。
type PowerData struct {
	Base
	Action     string // on|off|cycle|reset|soft|status
	Status     string // ok | fail
	Detail     string // T-xx 或成功模板化文案
	PowerState string // 仅 action=status：on | off
}

// SensorTableData —— E-22 传感器表（#sensor-table）。
type SensorTableData struct {
	Base
	Readings []ipmi.SensorReading
}

// SolTerminalData —— E-23/24/26 SOL 终端（#sol-terminal）。
type SolTerminalData struct {
	Base
	AssetID   int64
	StreamURL string // SSE 目标：/assets/{id}/ipmi/sol/stream（Closed 态为空）
	SessionID string // 会话 ID（仅展示/排错，不承载凭据）
	Closed    bool   // true = 已关闭态（仅展示「已关闭」+ 重新开启入口）
}

// FruTableData —— E-27 FRU 表（#fru-table）。
type FruTableData struct {
	Base
	Fields map[string]string
}

// IpmiConfirmData —— E-21 高危电源二次确认（#dialog-slot）。
type IpmiConfirmData struct {
	Base
	AssetID    int64
	Action     string // off|cycle|reset
	TargetName string
	TargetIP   string
}

// ---- M3 Redfish 模块 ViewModel（15_m3_architecture.md §8 / 16_m3_api_contract.md §4.1）----
// 字段均不含 password / password_enc / 主密钥 / 口令 / 密文；BMC 原文由 html/template 自动转义。

// RedfishConsoleData —— E-30 Redfish 控制台（根 #redfish-console）。
type RedfishConsoleData struct {
	Base
	AssetID       int64
	Name          string
	BmcIP         string
	Protocol      string
	HasCredential bool
}

// ConfirmField —— 二次确认表单需透传的隐藏字段（绝不承载凭据）。
type ConfirmField struct {
	Name  string
	Value string
}

// RedfishConfirmData —— E-32/36/37/40 高危二次确认（根 #dialog-slot）。
// Action 为不含用户输入的系统枚举（如 "power" / "vmedia/mount"）。
type RedfishConfirmData struct {
	Base
	AssetID int64
	Action  string // power | vmedia/mount | vmedia/unmount | firmware/update
	Title   string
	Summary string
	Fields  []ConfirmField
}

// RedfishTreeData —— E-31 发现树（根 #redfish-tree）。
type RedfishTreeData struct {
	Base
	Result redfish.DiscoveryResult
}

// RedfishPowerData —— E-32 电源结果（根 #redfish-power）。
type RedfishPowerData struct {
	Base
	Action            string
	Status            string
	Detail            string
	CurrentPowerState string
}

// RedfishThermalData —— E-33 温度/健康（根 #redfish-thermal）。
type RedfishThermalData struct {
	Base
	Result redfish.ThermalResult
}

// RedfishLogsData —— E-34 事件日志（根 #redfish-logs）。
type RedfishLogsData struct {
	Base
	Result redfish.LogResult
}

// RedfishInventoryData —— E-35 硬件库存（根 #redfish-inventory）。
type RedfishInventoryData struct {
	Base
	Result redfish.InventoryResult
}

// RedfishVMediaData —— E-36/37/38 虚拟介质（根 #redfish-vmedia）。
type RedfishVMediaData struct {
	Base
	AssetID int64
	Result  redfish.VirtualMediaResult
}

// RedfishFirmwareData —— E-39/40 固件（根 #redfish-firmware）。
type RedfishFirmwareData struct {
	Base
	AssetID int64
	Result  redfish.FirmwareResult
}
