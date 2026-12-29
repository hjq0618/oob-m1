// Package ipmi 实现 M2 的 IPMI 2.0 RMCP+ 客户端与服务编排。
//
// 设计（见 docs/11_m2_architecture.md §2.0 主理人裁定）：冻结环境无法解析外部
// IPMI 库（metal-stack/goipmi 等），故在包内自包含实现最小纯 Go IPMI 2.0 RMCP+
// 客户端，仅依赖标准库 + 已有的 golang.org/x/crypto（HMAC-SHA1 / SHA1 / AES-CBC）。
//
// 安全核心（§4）：明文口令只在 Service 的 Open 作用域内存在，连接建立后即 clear；
// 日志仅记 asset_id / bmc_ip / action / result / duration_ms / code，绝不记
// username / 口令 / 密文 / 密钥。
//
// 可测性（DEC-M2-07）：Client 接口解耦具体实现；fakeClient 覆盖电源/传感器/FRU/SOL
// 的解析与归一化、错误映射与 SOL 生命周期（占 85%）；realClient 为真实 RMCP+
// 实现，transport 可注入，供 loopback transport 做帧级往返单测。真实硬件交互
// （完整 RMCP 帧 / SOL 全双工）由 ipmi_sim（OpenIPMI）集成验证补齐。
package ipmi

import "errors"

// 结构化结果模型（与 11_m2_architecture.md §8 逐字一致）。
// 所有 Detail / Raw 为模板化文案或厂商原文展示，绝不承载口令 / 密文 / username / 密钥。

// PowerResult —— E-21 电源操作结果。
type PowerResult struct {
	Action     string // on|off|cycle|reset|soft|status（系统枚举，非用户输入）
	Status     string // ok | fail
	Detail     string // T-xx 或成功模板化文案，不插值输入值
	PowerState string // 仅 action=status 时填充：on | off
}

// SensorReading —— E-22 传感器归一化单行。
type SensorReading struct {
	Name   string // 归一化名称
	Value  string // 数值（字符串，保留原始精度）
	Unit   string // 归一化单位（°C / V / RPM / % / A / W …）
	Status string // ok | warn | crit | na
	Raw    string // 原始厂商文本（仅展示/排错，不进日志/错误）
}

// SensorResult —— E-22 批量。
type SensorResult struct {
	Status   string          // ok | fail
	Detail   string          // T-xx 或成功文案
	Readings []SensorReading // 归一化后的传感器列表
}

// SolSession —— E-23/24/26 会话状态。
type SolSession struct {
	ID           string // 内存生成，非用户输入
	AssetID      int64
	Status       string // active | closed
	CreatedAt    string // UTC RFC3339
	LastActivity string // UTC RFC3339
}

// FruResult —— E-27（可选）。
type FruResult struct {
	Status string
	Detail string
	Fields map[string]string // 厂商/型号/序列号/部件号 等（脱敏：不含口令）
}

// Client 是 BMC 操作的抽象；Service 仅依赖此接口，便于测试注入 fakeClient。
type Client interface {
	Power(action string) error
	PowerStatus() (string, error) // 当前电源状态：on | off（Get Chassis Status）
	Sensors() ([]SensorReading, error)
	FRU() (map[string]string, error)
	SolRead(ch chan<- []byte) error // 把 BMC SOL 输出泵入 ch，结束/出错后关闭 ch
	SolWrite(b []byte) error        // 把按键字节写入 BMC SOL 输入
	Close() error
}

// IPMIError 携带 T-xx 业务错误码，供 web 层映射为 Toast（D-05：200 + Toast）。
type IPMIError struct{ Code string }

func (e *IPMIError) Error() string { return "ipmi operation failed: " + e.Code }

func newErr(code string) error { return &IPMIError{Code: code} }

// 业务错误码（对外文案由 web.Texts 提供，见 texts.go T-50~T-58）。
const (
	CodeNotIPMI     = "T-50"
	CodeNoCred      = "T-51"
	CodeConnect     = "T-52"
	CodeAuth        = "T-53"
	CodeTimeout     = "T-54"
	CodeParse       = "T-55"
	CodeSolNotFound = "T-56"
	CodeSolLimit    = "T-57"
	CodeCompletion  = "T-58"
	CodeGeneric     = "T-22"
)

// AsCode 提取 IPMIError 的错误码，缺省回退通用脱敏文案 T-22。
func AsCode(err error) string {
	var ie *IPMIError
	if errors.As(err, &ie) {
		return ie.Code
	}
	return CodeGeneric
}

// fakeClient 是 Client 的内存实现，返回参数化/固化样本，覆盖解析与归一化、错误
// 映射与 SOL 生命周期。构造时传入 scenario 选择行为：
//
//	"ok"         —— 电源成功、传感器/FRU 正常样本
//	"authfail"   —— 电源返回认证失败（T-53）
//	"timeout"    —— 电源返回超时（T-54）
//	"connect"    —— 电源返回连接失败（T-52）
//	"parsefail"  —— 传感器/FRU 返回解析失败（T-55）
//	"sol"        —— SolRead 推送若干示例串口行
type fakeClient struct {
	scenario string
}

func newFakeClient(scenario string) *fakeClient { return &fakeClient{scenario: scenario} }

// NewFakeClient 暴露给跨包集成测试（web 层 E-20~E-27 端到端）构造可控的
// 内存 Client；生产路径永不调用。DEC-M2-07 可测性。
func NewFakeClient(scenario string) Client { return newFakeClient(scenario) }

func (f *fakeClient) Power(action string) error {
	switch f.scenario {
	case "authfail":
		return newErr(CodeAuth)
	case "timeout":
		return newErr(CodeTimeout)
	case "connect":
		return newErr(CodeConnect)
	default:
		return nil
	}
}

func (f *fakeClient) PowerStatus() (string, error) {
	switch f.scenario {
	case "authfail":
		return "", newErr(CodeAuth)
	case "timeout":
		return "", newErr(CodeTimeout)
	case "connect":
		return "", newErr(CodeConnect)
	case "parsefail":
		return "", newErr(CodeParse)
	default:
		return "on", nil
	}
}

func (f *fakeClient) Sensors() ([]SensorReading, error) {
	if f.scenario == "parsefail" {
		return nil, newErr(CodeParse)
	}
	// 多厂商归一化样本：Dell/HPE/Supermicro 风格的名称/值/单位/状态齐全。
	return []SensorReading{
		{Name: "System Temp", Value: "22", Unit: "°C", Status: "ok", Raw: "System Temp | 22 degrees C"},
		{Name: "Fan 1", Value: "4500", Unit: "RPM", Status: "ok", Raw: "Fan 1 | 4500 RPM"},
		{Name: "Vcore", Value: "1.05", Unit: "V", Status: "warn", Raw: "Vcore | 1.05 V"},
		{Name: "PS Status", Value: "", Unit: "", Status: "na", Raw: ""},
	}, nil
}

func (f *fakeClient) FRU() (map[string]string, error) {
	if f.scenario == "parsefail" {
		return nil, newErr(CodeParse)
	}
	return map[string]string{
		"厂商":  "Dell",
		"型号":  "iDRAC9",
		"序列号": "CN123456",
		"部件号": "0ABC1",
	}, nil
}

func (f *fakeClient) SolRead(ch chan<- []byte) error {
	if f.scenario != "sol" {
		close(ch)
		return nil
	}
	go func() {
		defer close(ch)
		ch <- []byte("\r\niDRAC6 Login: ")
		ch <- []byte("admin\r\n")
		ch <- []byte("Password: \r\n")
		ch <- []byte("$ ")
	}()
	return nil
}

func (f *fakeClient) SolWrite(_ []byte) error { return nil }

func (f *fakeClient) Close() error { return nil }
