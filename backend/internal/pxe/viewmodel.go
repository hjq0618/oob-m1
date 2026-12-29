package pxe

// viewmodel.go —— 结果模型（供 pxeOps 与 web 渲染，无任何凭据字段）。
//
// 红线（21_m4_api_contract.md §9.2）：一律不含 password / password_enc /
// username 值 / 明文口令 / 主密钥 / KEK / 产品密钥 / 域凭据 / BMC 响应原文 /
// ISO 完整磁盘路径 / 请求体 / 堆栈。sha256 / hmac_sha256 是校验和，非凭据，
// 允许在清单/结果区展示，但绝不插值进任何 Toast。

import (
	"sync"
	"time"
)

// State 是装机服务状态机枚举（PRD §4.5）：进程启动恒 StateDisabled。
type State string

const (
	StateDisabled  State = "已停用"
	StateEnabling  State = "启用中"
	StateRunning   State = "运行中"
	StateDisabling State = "停用中"
	StateStartFail State = "启动失败"
)

// ServiceStatus —— 服务状态 / DHCP 模式 / 监听摘要（E-51/E-52/E-53）。
// ListenerSummary 仅用于状态区展示，绝不进 Toast。
type ServiceStatus struct {
	State           string
	DHCPMode        string
	OptIn           bool
	ListenerSummary string
}

// ConsoleView —— E-50 控制台聚合（只读，恒可打开）。
type ConsoleView struct {
	Service              ServiceStatus
	Config               PXEConfig
	ResourceCount        int
	TaskCount            int
	OptInEnabled         bool   // env 总闸是否允许出现启用入口
	ExposedHint          string // 暴露面提示（固定文案）
	ProgressBoundaryHint string // BR-PXE-12 常驻说明（固定文案）
}

// ResourceEntry —— E-55/E-56 资源清单行。
type ResourceEntry struct {
	Name           string
	Arch           string
	Version        string
	License        string
	Source         string
	Kind           string
	Present        bool
	VerifyStatus   string // 未校验 / 缺失 / 已就位 / 校验通过 / 校验失败
	ExpectedSHA256 string
	HMACSHA256     string
}

// VerifyResult —— E-56 全量校验结果。
type VerifyResult struct {
	OK         bool
	Items      []ResourceEntry
	MissingGPL bool // 缺 GPL 引导镜像（T-77 告警，不阻断启用）
	Summary    string
	Code       string // "" 全通过；否则最先命中的 T-xx
}

// TemplateEntry —— E-59 模板清单行（自研纯文本，自有许可证）。
type TemplateEntry struct {
	Name        string
	Kind        string
	Description string
}

// RenderResult —— E-60 渲染结果。
type RenderResult struct {
	Name       string
	Sha256     string
	HMACSHA256 string
	Text       string
}

// ISOInput —— E-61 导入输入。Path 指向本地已落盘的 ISO；Data 供离线自测
// （合成镜像）直接以字节注入，避免落盘。二者至少其一；Name 仅为展示标注，
// 绝不拼进输出文件系统路径。
type ISOInput struct {
	Path string
	Data []byte
	Name string
}

// ImportResult —— E-61 导入结果。
type ImportResult struct {
	OK        bool
	Artifacts []ISOEntry
	Summary   string
	Code      string
	// R-12 导入进度（一次性结果口径）：已接收字节数与校验/解包/总耗时（毫秒），
	// 供结果片段在浏览器内可读展示；进程内统计，不落库、不持久化。
	ReceivedBytes int64
	VerifyMS      int64
	ExtractMS     int64
	TotalMS       int64
}

// ISOEntry —— E-61/E-62 产物清单行（vmlinuz / initrd / 整盘 iso-image）。
type ISOEntry struct {
	RelName string // 完整清单名（如 iso/d8b2af057a37/vmlinuz），供删除精确定位；仅含安全字符
	Name    string // 白名单文件名（小写），仅供展示
	Kind    string // kernel | initrd | iso-image
	Size    int64
	Sha256  string
	SHA12   string // 介质目录前缀（iso/<sha12>/），介质显式选择时作为锁定键
	OSKey   string // 导入时归类的目标 OS；空串表示未归类
}

// BootResult —— E-63 联动下发结果（脱敏，绝不含 BMC 原文 / 资产名 / 凭据）。
type BootResult struct {
	Status string // ok | fail
	Detail string // T-xx 或固定文案
	TaskID string
	Stage  string
}

// TaskView —— E-64/E-65/E-66 装机任务行（进程内瞬时，不承诺 OS 安装百分比）。
type TaskView struct {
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
	ClaimState string
	ActualMAC  string
	ClaimLabel string
	// IsTerminal 标记任务是否已结束（已完成/超时/取消/失败/被取代）；展示层据此
	// 默认隐藏已结束任务，只保留活跃的那一条（单目标语义）。
	IsTerminal bool
	// EndReason 是终态的固定展示文案；活跃任务为空串。
	EndReason string
	// SupersededBy 是「被哪条新任务顶替」（仅已取代有值），空串表示不适用。
	SupersededBy string
}

// BootEvent —— 由服务端可观测的引导事件驱动任务阶段（BR-PXE-12）。
type BootEvent struct {
	TaskID string
	Stage  string
	Code   string // 内部诊断码（E-PXE-*），脱敏
	At     time.Time
}

// Diag —— 数据面独立脱敏诊断计数。只记 code / result / count，
// 绝不含请求体 / 完整路径 / 文件名 / 用户输入值 / BMC 原文 / 明文口令。
type Diag struct {
	mu     sync.Mutex
	counts map[string]int
}

func NewDiag() *Diag { return &Diag{counts: make(map[string]int)} }

// Inc 累加一个稳定内部码（如 E-PXE-DHCP-MALFORMED）。
func (d *Diag) Inc(code string) {
	if d == nil {
		return
	}
	d.mu.Lock()
	if d.counts == nil {
		d.counts = make(map[string]int)
	}
	d.counts[code]++
	d.mu.Unlock()
}

// Snapshot 返回计数快照（供诊断展示 / 单测断言）。
func (d *Diag) Snapshot() map[string]int {
	if d == nil {
		return map[string]int{}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	out := make(map[string]int, len(d.counts))
	for k, v := range d.counts {
		out[k] = v
	}
	return out
}

// 稳定内部诊断码（仅进日志与计数，绝不外显为 Toast 文案）。
const (
	DiagDHCPMalformed  = "E-PXE-DHCP-MALFORMED"
	DiagDHCPDroppedOff = "E-PXE-DHCP-OFF-DROP"
	// DiagDHCPDiscoverRecv 统计解析通过的 DISCOVER（任何模式，proxy/standalone 都计）。
	DiagDHCPDiscoverRecv = "E-PXE-DHCP-DISCOVER-RECV"
	// DiagDHCPLeaseSkip 统计 standalone 下因非 DISCOVER/REQUEST、租约未登记、
	// 地址被占而静默跳过的报文。
	DiagDHCPLeaseSkip = "E-PXE-DHCP-LEASE-SKIP"
	// DiagDHCPWriteFail 统计 standalone 广播四级发送全部失败的脱敏诊断码。
	DiagDHCPWriteFail    = "E-PXE-DHCP-WRITE-FAIL"
	DiagTFTPReject       = "E-PXE-TFTP-REJECT"
	DiagTFTPTimeout      = "E-PXE-TFTP-TIMEOUT"
	DiagHTTPReject       = "E-PXE-HTTP-REJECT"
	DiagDistIntegrity    = "E-PXE-DIST-INTEGRITY"
	DiagBootDispatch     = "E-PXE-BOOT-DISPATCH"
	DiagISOReject        = "E-PXE-ISO-REJECT"
	DiagListenerRollback = "E-PXE-LISTENER-ROLLBACK"
	// DiagProfileFieldIgnored 统计 v4 C4：跨 OS 专属字段被忽略（windows 夹带 Linux
	// 专属字段 / Linux 夹带 win_*）；字段名进日志，不进计数明细。
	DiagProfileFieldIgnored = "E-PXE-PROFILE-FIELD-IGNORED"
)
