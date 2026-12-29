package web

// handler_pxcetpl.go —— 装机方案（kind=batch）引用模板的单一事实源与解析 helper。
//
// 语义（用户拍板，GPL 类别下线后的口径）：
//   - 方案 body 只存 id 引用 + 少量标量，不复制任何模板正文；
//   - 引用分三类：iso（装什么介质）、answer（怎么装）、ipxe（可选：覆盖内置菜单）；
//   - GPL 引导镜像不再是模板类别：实际下发哪个引导二进制由 pxe 层按 DHCP 架构
//     从随包 gpl-assets 清单挑（BIOS undionly、UEFI snponly/ipxe、ARM64），
//     方案里不放「哪套引导镜像」这种管不了事的引用。
//
// 消费点只有一处：③ 装机计划备料（handler_pxe_plan.go 的 planPrepareInput）。
// 本文件不参与任何 HTTP 表单解析，只提供 id → kind 映射表与 body 解析函数。
//
// 安全口径：模板 id 非法 / kind 不符一律 fail-closed；解析只做白名单字段，
// 不把模板正文回显到错误文案（Toast 文案固定，见 texts.go）。

import (
	"encoding/json"
	"strconv"
	"strings"
)

// installTemplateSpecs 是方案 body 允许引用的 3 类模板 id → kind 映射，
// 与 templateKinds / 003 CHECK 的取值一致（gpl 已从白名单移出）。
var installTemplateSpecs = []struct{ field, kind string }{
	{"iso_id", "iso"},
	{"answer_id", "answer"},
	{"ipxe_id", "ipxe"},
}

// batchTemplateRefs 是「一键装机方案」(kind=batch) body 中允许引用的模板 id
// 字段名，与 installTemplateSpecs 的 field 逐字一致（顺序也一致）。
var batchTemplateRefs = []string{
	"iso_id", "answer_id", "ipxe_id",
}

// batchScalarFields 是 batch 方案 body 的顶层标量字段（非模板 id）。
// batchScalarFields 是方案 body 里需要归一透传的标量字段。
// os_version 已移除：系统版本只从介质取（iso_meta.version），方案不再登记。
var batchScalarFields = []string{"target_os", "iso_sha12"}

// validISOSha12 只接受 12 位小写 hex（iso/<sha12>/ 目录名白名单），
// 拒绝大写 / 路径分隔符 / 任意注入字符；非法值一律忽略，不伪造介质锁定。
func validISOSha12(s string) bool {
	if len(s) != 12 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

// safeBatchScalar 限制方案顶层标量必须是可见 ASCII、无空白/控制字符且长度有界，
// 避免方案 body 把换行/引号注入二次确认隐藏域或后续脚本上下文。
func safeBatchScalar(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c <= 0x20 || c >= 0x7f {
			return false
		}
	}
	return true
}

// validDriverPkgName 与 pxe 层 validDriverPackageName 同口径：单段目录名、
// 只许 a-z 0-9 . _ -、长度 ≤64、且不能是保留的 .trash。不做归一，只做白名单。
func validDriverPkgName(s string) bool {
	if s == "" || len(s) > 64 || s == ".trash" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '.' || c == '_' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// winDriverPlan 是 batch 方案的驱动注入选择：
//   - Mode ""/"all"：全量注入（历史口径，字段缺失也算这一类，老方案零回归）；
//   - Mode "custom"：只注入 Names 里列的包；Names 为空 = 一个都不注入；
//   - Mode "off"：显式关闭驱动注入（非 Windows 方案误开开关后可改回不生效）。
type winDriverPlan struct {
	Mode  string
	Names []string
}

// batchWinDrivers 解析 batch 方案 body 里的驱动选择。win_drivers_mode 优先；
// 老 body 只有 win_drivers 数组时按「空=全量、非空=自定义」兼容。脏包名直接丢弃。
func batchWinDrivers(refs map[string]json.RawMessage) winDriverPlan {
	mode := ""
	if raw, ok := refs["win_drivers_mode"]; ok {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			mode = strings.ToLower(strings.TrimSpace(s))
		}
	}
	switch mode {
	case "off", "all", "custom":
	default:
		mode = ""
	}

	var out []string
	if raw, ok := refs["win_drivers"]; ok {
		var arr []string
		if json.Unmarshal(raw, &arr) == nil {
			seen := map[string]bool{}
			for _, v := range arr {
				v = strings.TrimSpace(v)
				if !validDriverPkgName(v) || seen[v] {
					continue
				}
				seen[v] = true
				out = append(out, v)
			}
		}
	}

	if mode == "" {
		// 兼容历史 body：数组为空视为全量，非空视为自定义子集。
		if len(out) == 0 {
			return winDriverPlan{Mode: "all"}
		}
		return winDriverPlan{Mode: "custom", Names: out}
	}
	if mode == "off" {
		// 关闭时连带清空列表，避免「方案存了 off 却还留着旧勾选」的半截状态。
		return winDriverPlan{Mode: "off"}
	}
	if mode == "custom" && len(out) == 0 {
		return winDriverPlan{Mode: "custom"}
	}
	return winDriverPlan{Mode: mode, Names: out}
}

// rawAnswerEnvelope 是纯文本应答模板的 body 信封（与 ipxe 信封同构）：
//
//	{"__fmt":"raw","answer_format":"kickstart|preseed","text":"...正文..."}
//
// 格式随模板走，与 OS 无关；模板可被多个不同 OS 的方案引用，兼容性在备料合成时校验。
type rawAnswerEnvelope struct {
	Fmt  string `json:"__fmt"`
	Kind string `json:"answer_format"`
	Text string `json:"text"`
}

// unwrapRawAnswerBody 把纯文本信封拆成（正文, 格式）。历史裸文本 / 结构化 profile
// 原样返回（格式为空），保证老模板零回归：空格式在 pxe 层等价于 kickstart。
func unwrapRawAnswerBody(body string) (string, string) {
	trimmed := strings.TrimSpace(body)
	if trimmed == "" || !strings.HasPrefix(trimmed, "{") {
		return body, ""
	}
	var env rawAnswerEnvelope
	if json.Unmarshal([]byte(trimmed), &env) != nil || env.Fmt != "raw" {
		return body, ""
	}
	switch strings.TrimSpace(env.Kind) {
	case "kickstart", "preseed", "autoinstall", "unattend":
		// 四种都原样返回：不认识的组合（如纯文本 autoinstall）交给 pxe 层按 T-113
		// 明确拒绝，绝不在这里悄悄降级成 kickstart。
		return env.Text, strings.TrimSpace(env.Kind)
	}
	return env.Text, ""
}

// parseISOTemplate 解析 ISO 模板 JSON：os_key 作 os_type + target_os 兜底。
// iso_sha256 仅用于介质完整性核对描述符，不映射本地 iso_path（模板不持有路径）。
// iso_sha12（12 位小写 hex）用于锁定介质目录 iso/<sha12>/；非法值忽略，不报错、
// 不回显，保持老模板零回归。
func parseISOTemplate(body string, out map[string]string) bool {
	var v struct {
		OSKey     string `json:"os_key"`
		ISOSHA256 string `json:"iso_sha256"`
		ISOSha12  string `json:"iso_sha12"`
	}
	if json.Unmarshal([]byte(strings.TrimSpace(body)), &v) != nil {
		return false
	}
	if s := strings.TrimSpace(v.OSKey); s != "" {
		out["os_type"] = s
		out["target_os"] = s // P0：权威 OS 事实源，非空即覆盖旧 OSType
		// P0 补强：单独留一份「介质声明的 OS」，供一键装机在表单显式 OS 与介质
		// 不一致时先报 T-90，而不是带着错配去渲染菜单（历史表现为 T-78 残留占位符）。
		out["iso_os_key"] = s
	}
	if s := strings.TrimSpace(v.ISOSha12); validISOSha12(s) {
		out["iso_sha12"] = s
	}
	return true
}

// parseIpxeTemplate 解析 ipxe 模板正文，返回（菜单正文, 声明的目标 OS）。
// 两种存储形态都接受：
//   - 合法 JSON 且含 "__raw__" 键：取 __raw__ 字符串值作正文、target_os 作目标 OS，
//     前端「存为模板」保存的结构化对象不会破坏 iPXE 原文；
//   - 其它情况（纯文本正文 / 合法 JSON 但无 __raw__ / __raw__ 非字符串）：
//     整段 body 原样当正文，target_os 返回空串（此时不做 OS 语义绑定，老链路零回归）。
//
// 只解析、不校验正文内容：占位符合法性 / OS 错配由 pxe.PrepareInstall 统一 fail-closed，
// 避免 web 层与数据面出现两套口径。
func parseIpxeTemplate(body string) (string, string) {
	trimmed := strings.TrimSpace(body)
	var obj map[string]json.RawMessage
	if json.Unmarshal([]byte(trimmed), &obj) != nil {
		return body, ""
	}
	raw, ok := obj["__raw__"]
	if !ok {
		return body, ""
	}
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return body, ""
	}
	var targetOS string
	if v, present := obj["target_os"]; present {
		_ = json.Unmarshal(v, &targetOS) // 非字符串 / 非法值 → 空串，交由数据面保守处理
	}
	return text, targetOS
}

// normalizePlanRefID 把方案 body 里的 id 字面量（JSON 字符串或数字）归一成十进制串。
// 非法 / 非正数返回空串，调用方按「未引用」处理。
func normalizePlanRefID(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		s = strings.TrimSpace(string(raw)) // 数字字面量
	}
	if id, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64); err == nil && id > 0 {
		return strconv.FormatInt(id, 10)
	}
	return ""
}
