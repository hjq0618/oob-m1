// Package redfish 实现 M3 的 Redfish 客户端与服务编排（见 docs/15_m3_architecture.md）。
//
// 设计（DEC-M3-01）：冻结环境无法解析外部 Redfish 库（gofish），故在包内自包含
// 实现最小纯 Go Redfish REST 客户端，仅依赖标准库（net/http、encoding/json 等），
// 零新增 Go 模块依赖。Redfish 是 REST/JSON，比 IPMI 简单。
//
// 安全核心（DEC-M3-03）：明文口令只在 Service 的 openConn 作用域内存在，构造完
// Basic Auth 头即 clear；日志仅记 asset_id / bmc_ip / action / result / duration_ms /
// code，绝不记 username / 口令 / 密文 / 密钥。
//
// 可测性（DEC-M3-02）：Client 接口解耦具体实现；fakeClient 覆盖解析与归一化、错误
// 映射（占约 90%）；realClient 为真实 HTTP+JSON 实现，Service.clientForTest 可注入。
package redfish

import "errors"

// ---- 结构化结果模型（与 15_m3_architecture.md §8 逐字一致）----
// 所有 Detail / Message / ImageURI 为模板化文案或厂商原文展示，绝不承载
// password / password_enc / username / 密钥。

// DiscoveryResult —— E-31 自动发现。
type DiscoveryResult struct {
	Status         string        // ok | fail
	Detail         string        // T-xx 或成功文案
	RedfishVersion string        // ServiceRoot 的 RedfishVersion
	Systems        []ResourceRef // 系统集合
	Chassis        []ResourceRef // 机箱集合
	Managers       []ResourceRef // 管理控制器集合
	Vendor         string        // 识别到的厂商内部标识（dell/hpe/huawei/inspur…），空=DMTF 标准
	VendorDisplay  string        // 厂商展示名（如“华为 iBMC”“浪潮”）
}

// ResourceRef —— 资源引用（@odata.id 全路径）。
type ResourceRef struct {
	ID      string // 资源标识（如 "System.Embedded.1"）
	Name    string // 展示名
	ODataID string // @odata.id 全路径（用于后续点查）
}

// PowerResult —— E-32 电源操作结果。
type PowerResult struct {
	Action            string // on|off|cycle|reset|forceoff|soft（系统枚举，非用户输入）
	Status            string // ok | fail
	Detail            string // T-xx 或成功模板化文案，不插值输入值
	CurrentPowerState string // 操作后读取的当前电源状态（On/Off），仅展示
}

// ThermalReading —— E-33 单条温度/健康。
type ThermalReading struct {
	Name           string // 归一化名称（如 "Inlet Temp"）
	ReadingCelsius string // 数值（字符串保留原始精度）
	Status         string // ok | warn | crit | na
}

// ThermalResult —— E-33 批量。
type ThermalResult struct {
	Status       string // ok | fail
	Detail       string
	PowerState   string // On | Off（来自 Systems）
	Health       string // OK | Warning | Critical（机箱/系统健康汇总）
	Temperatures []ThermalReading
}

// LogEntry —— E-34 单条事件日志。
type LogEntry struct {
	ID       string // 日志项 ID
	Severity string // OK | Warning | Critical（归一化）
	Created  string // 时间戳（RFC3339 或原始，展示用）
	Message  string // 事件描述（厂商原文，仅展示，不进日志）
}

// LogResult —— E-34 批量。
type LogResult struct {
	Status  string // ok | fail
	Detail  string
	Entries []LogEntry
}

// InventoryItem —— E-35 单条硬件库存。
type InventoryItem struct {
	Name   string // 展示名
	Type   string // Processor | Memory | Drive | NetworkAdapter | PCIeDevice ...
	Model  string // 型号（脱敏：不含口令）
	Serial string // 序列号（脱敏：不含口令）
	Status string // 状态（OK/Warning/Critical/na）
}

// InventoryResult —— E-35 批量。
type InventoryResult struct {
	Status string // ok | fail
	Detail string
	Items  []InventoryItem
}

// VirtualMediaEntry —— E-36/37/38 单条虚拟介质。
type VirtualMediaEntry struct {
	ID           string // 虚拟介质标识（如 "Cd", "Usb1"）
	Name         string // 展示名
	Inserted     bool   // 是否已插入镜像
	ImageURI     string // 当前挂载的镜像 URI（空表示未挂载；仅展示，不回显为本工具凭据）
	ConnectedVia string // 连接途径（URI / NativeDrive / VirtualMediaRedirect）
	MediaTypes   string // 支持介质类型（如 CD/DVD, USBStick）
	MediaType    string // 当前插入介质的类型（InsertedMediaType/MediaType/后缀推断，可能为空）
}

// VirtualMediaResult —— E-36/37/38 批量。
type VirtualMediaResult struct {
	Status string // ok | fail
	Detail string
	Media  []VirtualMediaEntry
}

// FirmwareEntry —— E-39/40 单条固件。
type FirmwareEntry struct {
	ID      string // 固件标识
	Name    string // 组件名（如 "BIOS", "iDRAC"）
	Version string // 当前版本
	Status  string // 状态
}

// FirmwareResult —— E-39 读取 / E-40 触发。
type FirmwareResult struct {
	Status       string // ok | fail
	Detail       string
	Inventory    []FirmwareEntry
	UpdateStatus string // 仅 E-40：Accepted | Failed（SimpleUpdate 已接受/被拒）
}

// BootStateResult —— 只读探测：当前电源状态与「下一次性启动」设置。
// 一键装机 ④「刷新真实状态」用它把页面上的派生值换成 BMC 真实值；
// 只 GET ComputerSystem，不改任何设置，因此可安全地在页面按需触发。
type BootStateResult struct {
	Status      string // ok | fail
	Detail      string // T-xx 或 "ok"
	PowerState  string // On / Off / Offline / ""（BMC 未给出）
	BootEnabled string // Disabled / Once / Continuous
	BootTarget  string // None / Pxe / Hdd / Cd / Usb / BiosSetup …
	BootMode    string // UEFI / Legacy（BMC 回填时才显示）
}

// ---- Client 接口：BMC 操作的抽象；Service 仅依赖此接口，便于测试注入 fakeClient ----

type Client interface {
	Discover() (DiscoveryResult, error)
	Power(action string) (PowerResult, error)
	Thermal() (ThermalResult, error)
	Logs() (LogResult, error)
	Inventory() (InventoryResult, error)
	VMediaList() (VirtualMediaResult, error)
	VMediaInsert(vmID, imageURI string) (VirtualMediaResult, error)
	VMediaEject(vmID string) (VirtualMediaResult, error)
	FirmwareInventory() (FirmwareResult, error)
	FirmwareUpdate(imageURI string) (FirmwareResult, error)
	// BootState 只读：电源状态 + BootSourceOverride（不改设置）。
	BootState() (BootStateResult, error)
	Close() error
}

// ---- 错误码（T-60~T-69，映射为 web 层 Toast）----

const (
	CodeNotRedfish    = "T-60" // 资产协议不是 Redfish
	CodeNoCred        = "T-61" // 资产未配置完整凭据
	CodeConnect       = "T-62" // 无法连接到 BMC
	CodeAuth          = "T-63" // BMC 认证失败
	CodeTimeout       = "T-64" // Redfish 操作超时
	CodeParse         = "T-65" // 响应解析失败 / 字段缺失
	CodeUnsupported   = "T-66" // BMC 不支持所请求的资源或操作（404 / 非预期）
	CodeVMedia        = "T-67" // 虚拟介质操作失败
	CodeFirmware      = "T-68" // 固件升级触发失败
	CodeNoServiceRoot = "T-69" // 未发现 Redfish 服务根
	CodeGeneric       = "T-22" // 通用脱敏错误（缺省）
)

// RedfishError 携带 T-xx 业务错误码，供 web 层映射为 Toast（D-05：200 + Toast）。
type RedfishError struct{ Code string }

func (e *RedfishError) Error() string { return "redfish operation failed: " + e.Code }

// NewErr 返回 *RedfishError{Code: code}。
func NewErr(code string) error { return &RedfishError{Code: code} }

// AsCode 提取 RedfishError 的错误码，缺省回退通用脱敏文案 T-22。
func AsCode(err error) string {
	var re *RedfishError
	if errors.As(err, &re) {
		return re.Code
	}
	return CodeGeneric
}

// ---- fakeClient：Client 的内存实现，返回参数化样本，覆盖解析/归一化与错误映射 ----

// fakeClient 构造时传入 scenario 选择行为：
//
//	"ok"           —— 全部成功样本
//	"authfail"     —— 电源返回认证失败（T-63）
//	"timeout"      —— 电源返回超时（T-64）
//	"connect"      —— 电源返回连接失败（T-62）
//	"parsefail"    —— 温度/日志/库存返回解析失败（T-65）
//	"unsupported"  —— 温度/日志/库存/虚拟介质/固件返回不支持（T-66）
//	"vmediafail"   —— 虚拟介质* 返回操作失败（T-67）
//	"firmwarefail" —— 固件更新返回触发失败（T-68）
//	"noserviceroot"—— 发现返回未发现服务根（T-69）
type fakeClient struct {
	scenario string
}

// NewFakeClient 暴露给跨包集成测试（web 层 E-30~E-40 端到端）构造可控的
// 内存 Client；生产路径永不调用。DEC-M3-02 可测性。
func NewFakeClient(scenario string) Client { return &fakeClient{scenario: scenario} }

func (f *fakeClient) Discover() (DiscoveryResult, error) {
	// 发现阶段同样需要覆盖 HTTP 状态归一化（T-62/T-63/T-64/T-65/T-66/T-69），
	// 使 web 层 E-31 的错误码映射无需真机即可端到端验证。
	switch f.scenario {
	case "noserviceroot":
		return DiscoveryResult{Status: "fail", Detail: CodeNoServiceRoot}, NewErr(CodeNoServiceRoot)
	case "authfail":
		return DiscoveryResult{Status: "fail", Detail: CodeAuth}, NewErr(CodeAuth)
	case "timeout":
		return DiscoveryResult{Status: "fail", Detail: CodeTimeout}, NewErr(CodeTimeout)
	case "connect":
		return DiscoveryResult{Status: "fail", Detail: CodeConnect}, NewErr(CodeConnect)
	case "parsefail":
		return DiscoveryResult{Status: "fail", Detail: CodeParse}, NewErr(CodeParse)
	case "unsupported":
		return DiscoveryResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	return DiscoveryResult{
		Status:         "ok",
		Detail:         "ok",
		RedfishVersion: "1.0.0",
		Systems: []ResourceRef{
			{ID: "System.Embedded.1", Name: "System", ODataID: "/redfish/v1/Systems/System.Embedded.1"},
		},
		Chassis: []ResourceRef{
			{ID: "Chassis-1", Name: "Chassis", ODataID: "/redfish/v1/Chassis/Chassis-1"},
		},
		Managers: []ResourceRef{
			{ID: "iDRAC.Embedded.1", Name: "iDRAC", ODataID: "/redfish/v1/Managers/iDRAC.Embedded.1"},
		},
	}, nil
}

func (f *fakeClient) Power(action string) (PowerResult, error) {
	switch f.scenario {
	case "authfail":
		return PowerResult{Action: action, Status: "fail", Detail: CodeAuth}, NewErr(CodeAuth)
	case "timeout":
		return PowerResult{Action: action, Status: "fail", Detail: CodeTimeout}, NewErr(CodeTimeout)
	case "connect":
		return PowerResult{Action: action, Status: "fail", Detail: CodeConnect}, NewErr(CodeConnect)
	default:
		return PowerResult{Action: action, Status: "ok", Detail: "ok", CurrentPowerState: "On"}, nil
	}
}

func (f *fakeClient) Thermal() (ThermalResult, error) {
	if f.scenario == "parsefail" {
		return ThermalResult{Status: "fail", Detail: CodeParse}, NewErr(CodeParse)
	}
	if f.scenario == "unsupported" {
		return ThermalResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	return ThermalResult{
		Status:     "ok",
		Detail:     "ok",
		PowerState: "On",
		Health:     "OK",
		Temperatures: []ThermalReading{
			{Name: "Inlet Temp", ReadingCelsius: "22", Status: "ok"},
			{Name: "CPU1 Temp", ReadingCelsius: "45", Status: "warn"},
		},
	}, nil
}

func (f *fakeClient) Logs() (LogResult, error) {
	if f.scenario == "parsefail" {
		return LogResult{Status: "fail", Detail: CodeParse}, NewErr(CodeParse)
	}
	if f.scenario == "unsupported" {
		return LogResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	return LogResult{
		Status: "ok",
		Detail: "ok",
		Entries: []LogEntry{
			{ID: "1", Severity: "OK", Created: "2026-01-01T00:00:00Z", Message: "System powered on"},
			{ID: "2", Severity: "Warning", Created: "2026-01-02T00:00:00Z", Message: "Fan degraded"},
		},
	}, nil
}

func (f *fakeClient) Inventory() (InventoryResult, error) {
	if f.scenario == "parsefail" {
		return InventoryResult{Status: "fail", Detail: CodeParse}, NewErr(CodeParse)
	}
	if f.scenario == "unsupported" {
		return InventoryResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	return InventoryResult{
		Status: "ok",
		Detail: "ok",
		Items: []InventoryItem{
			{Name: "Intel Xeon", Type: "Processor", Model: "Xeon", Serial: "SN1", Status: "OK"},
			{Name: "SSD", Type: "Drive", Model: "SAMSUNG", Serial: "SD1", Status: "OK"},
		},
	}, nil
}

func (f *fakeClient) VMediaList() (VirtualMediaResult, error) {
	if f.scenario == "vmediafail" {
		return VirtualMediaResult{Status: "fail", Detail: CodeVMedia}, NewErr(CodeVMedia)
	}
	if f.scenario == "unsupported" {
		return VirtualMediaResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	if f.scenario == "vmediaempty" {
		// BMC 支持虚拟介质但一个成员都没枚举到（如只有 USB 且未接）。
		return VirtualMediaResult{Status: "ok", Detail: "ok"}, nil
	}
	if f.scenario == "vmediaminimal" {
		// 国内 BMC 常见形态：成员只回 ID/Image/Inserted，Name 与 MediaTypes 为空，
		// Image 带查询串。走真实抽取路径（vmediaFrom），否则假数据无法暴露展示缺陷。
		return VirtualMediaResult{
			Status: "ok",
			Detail: "ok",
			Media: []VirtualMediaEntry{
				vmediaFrom(map[string]any{
					"Id": "Cd", "Inserted": true,
					"Image": "https://192.168.17.1:8081/iso/6f0d388af9f8/Kylin-Server-V10-SP3-x86_64.iso?token=abc",
				}),
				vmediaFrom(map[string]any{"Id": "Usb1", "Inserted": false}),
			},
		}, nil
	}
	return VirtualMediaResult{
		Status: "ok",
		Detail: "ok",
		Media: []VirtualMediaEntry{
			{ID: "Cd", Name: "CD/DVD", Inserted: false, ImageURI: "", ConnectedVia: "URI", MediaTypes: "CD,DVD"},
		},
	}, nil
}

func (f *fakeClient) VMediaInsert(vmID, imageURI string) (VirtualMediaResult, error) {
	if f.scenario == "vmediafail" {
		return VirtualMediaResult{Status: "fail", Detail: CodeVMedia}, NewErr(CodeVMedia)
	}
	if f.scenario == "unsupported" {
		return VirtualMediaResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	if f.scenario == "vmediaminimal" {
		// 与真实最小 payload 一致：回执里也只有 Id/Image，靠规范化兜底。
		return VirtualMediaResult{Status: "ok", Detail: "ok",
			Media: []VirtualMediaEntry{vmediaFrom(map[string]any{
				"Id": vmID, "Inserted": true, "Image": imageURI, "ConnectedVia": "URI",
			})}}, nil
	}
	return VirtualMediaResult{
		Status: "ok",
		Detail: "ok",
		Media: []VirtualMediaEntry{
			{ID: vmID, Name: "CD/DVD", Inserted: true, ImageURI: imageURI, ConnectedVia: "URI", MediaTypes: "CD,DVD"},
		},
	}, nil
}

func (f *fakeClient) VMediaEject(vmID string) (VirtualMediaResult, error) {
	if f.scenario == "vmediafail" {
		return VirtualMediaResult{Status: "fail", Detail: CodeVMedia}, NewErr(CodeVMedia)
	}
	if f.scenario == "unsupported" {
		return VirtualMediaResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	return VirtualMediaResult{
		Status: "ok",
		Detail: "ok",
		Media: []VirtualMediaEntry{
			{ID: vmID, Name: "CD/DVD", Inserted: false, ImageURI: "", ConnectedVia: "URI", MediaTypes: "CD,DVD"},
		},
	}, nil
}

func (f *fakeClient) FirmwareInventory() (FirmwareResult, error) {
	if f.scenario == "unsupported" {
		return FirmwareResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	return FirmwareResult{
		Status: "ok",
		Detail: "ok",
		Inventory: []FirmwareEntry{
			{ID: "BIOS", Name: "BIOS", Version: "2.1.0", Status: "OK"},
			{ID: "iDRAC", Name: "iDRAC", Version: "4.0.0", Status: "OK"},
		},
	}, nil
}

func (f *fakeClient) FirmwareUpdate(imageURI string) (FirmwareResult, error) {
	if f.scenario == "firmwarefail" {
		return FirmwareResult{Status: "fail", Detail: CodeFirmware}, NewErr(CodeFirmware)
	}
	if f.scenario == "unsupported" {
		return FirmwareResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	}
	return FirmwareResult{
		Status:       "ok",
		Detail:       "ok",
		Inventory:    []FirmwareEntry{},
		UpdateStatus: "Accepted",
	}, nil
}

func (f *fakeClient) Close() error { return nil }
