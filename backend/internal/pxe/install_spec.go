package pxe

// install_spec.go —— F-06 备料计划的唯一事实源收敛。
//
// 口径：InstallInput（Web 层原始表单）先经 SpecFromInput 归一为 InstallSpec，
// 此后内核/initrd/安装源/应答产物/菜单全部由 PlanFromSpec(spec) 计算；计划计算
// 路径上不再散读 InstallInput 原始字段。预览（PreviewInstall，dry-run 不落盘、
// 不登记准入）与一键下发（PrepareInstall，commit=true）共用同一个 PlanFromSpec，
// 保证「看到的预览」与「实际下发」的 kernel/initrd/install 源/应答键逐字段一致。

import (
	"net"
	"strconv"
	"strings"
)

// validDHCPModes 是 DHCP 模式白名单：standalone/proxy 完全 DHCP，off 静态。
// web 层与 SpecFromInput 共用同一份判定，外层不得另造 T-85 通用拒绝。
var validDHCPModes = map[string]bool{"standalone": true, "proxy": true, "off": true}

// ValidDHCPMode 报告给定 DHCP 模式是否在白名单内（web 层预检同源判定用）。
func ValidDHCPMode(mode string) bool {
	_, ok := validDHCPModes[strings.TrimSpace(mode)]
	return ok
}

// EffectiveDHCPMode 返回本次装机实际采用的 DHCP 模式：表单显式值优先，
// 未透传时回读当前服务配置。表单空值不等于 off——服务当前是 standalone 时
// 必须按 standalone 校验，否则 DHCP 会按静态寻址下发，导致目标机拿不到地址。
func (s *Service) EffectiveDHCPMode(formMode string) string {
	if m := strings.TrimSpace(formMode); m != "" {
		return m
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return strings.TrimSpace(s.cfg.DHCPMode)
}

// InstallSpec 是归一后的备料事实源。原始 InstallInput 的可提交字段原样落位，
// 校验/归一后的派生值（EffectiveOS/NextStr/BaseURL/网络归一/模板判定）在此收敛，
// 计划计算只读本结构。
type InstallSpec struct {
	// —— 原样落位（与 InstallInput 同语义）——
	ISO           ISOInput
	OSType        string
	OSVersion     string
	Template      string
	TargetIP      string
	Gateway       string
	Netmask       string
	MAC           string
	AssetID       int64
	AssetProtocol string
	Hostname      string
	NextServer    string
	DHCPMode      string
	TemplateVars  map[string]string
	AnswerBody    string
	WinProductKey string
	TargetOS      string
	ISOSha12      string
	IpxeBody      string
	IpxeTargetOS  string
	WinDrivers    []string
	// WinDriversMode：all（缺省/全量）/ custom（只注入 WinDrivers）/ off（显式关闭）。
	WinDriversMode string

	// —— 归一/派生值（SpecFromInput 计算，计划计算只读）——
	EffectiveOS       string // TargetOS > 应答体 target_os > OSType
	TemplateName      string // 归一后的应答模板名（kickstart|preseed|autoinstall|unattend）
	NextStr           string // 校验后的有效 next-server（IPv4 字符串）
	BaseURL           string // http://<nextStr>:<httpPort>/
	MACColon          string
	MACHex            string
	ProfileBody       bool // AnswerBody 是结构化 profile JSON
	UbuntuAutoinstall bool
	// 掩码事实源：结构化模板显式 netmask > 准入目标 netmask > /24。
	AdmissionNetmask   string // 准入目标归一后的掩码，用于与模板冲突时告警
	NetmaskFromProfile bool   // 本次掩码来自结构化模板
}

// SpecFromInput 把 InstallInput 校验并归一成 InstallSpec。只做输入校验与默认值
// 归一，不触碰清单/介质/落盘；失败按既有错误码拒绝，零行为回归。
func (s *Service) SpecFromInput(in InstallInput) (InstallSpec, error) {
	spec := InstallSpec{
		ISO:            in.ISO,
		OSType:         in.OSType,
		OSVersion:      in.OSVersion,
		Template:       in.Template,
		TargetIP:       in.TargetIP,
		Gateway:        in.Gateway,
		Netmask:        in.Netmask,
		MAC:            in.MAC,
		AssetID:        in.AssetID,
		AssetProtocol:  in.AssetProtocol,
		Hostname:       in.Hostname,
		NextServer:     in.NextServer,
		DHCPMode:       in.DHCPMode,
		TemplateVars:   in.TemplateVars,
		AnswerBody:     in.AnswerBody,
		WinProductKey:  in.WinProductKey,
		TargetOS:       in.TargetOS,
		ISOSha12:       in.ISOSha12,
		IpxeBody:       in.IpxeBody,
		IpxeTargetOS:   in.IpxeTargetOS,
		WinDrivers:     in.WinDrivers,
		WinDriversMode: in.WinDriversMode,
	}

	tplName := in.Template
	if tplName == "" {
		tplName = "kickstart"
	}
	if !validTemplate(tplName) {
		return InstallSpec{}, NewErr(CodeConfig)
	}
	spec.TemplateName = tplName

	// 结构化 profile body 判定（与计划计算同源，避免两处口径分叉）。
	profileBody := in.AnswerBody != "" && isProfileAnswerBody([]byte(in.AnswerBody))
	profileTpl, _ := profileRenderKind([]byte(in.AnswerBody))
	ubuntuAutoinstall := false
	if profileBody {
		ubuntuAutoinstall = profileTargetOS([]byte(in.AnswerBody)) == "ubuntu" && profileTpl == "autoinstall"
	}
	spec.ProfileBody = profileBody
	spec.UbuntuAutoinstall = ubuntuAutoinstall

	// 统一 OS 事实源：方案 TargetOS > 应答体 target_os > 老表单 OSType。
	effectiveOS := in.OSType
	if in.TargetOS != "" {
		effectiveOS = in.TargetOS
	} else if profileBody {
		if t := profileTargetOS([]byte(in.AnswerBody)); t != "" {
			effectiveOS = t
		}
	}
	// 方案声明 OS 与应答体 target_os 不一致 → T-103 专属拒绝。
	if in.TargetOS != "" && profileBody {
		if t := profileTargetOS([]byte(in.AnswerBody)); t != "" && t != in.TargetOS {
			return InstallSpec{}, NewErr(CodePlanOSAnswerMismatch)
		}
	}
	spec.EffectiveOS = effectiveOS

	if effectiveOS == "" {
		return InstallSpec{}, NewErr(CodeOSMissing)
	}
	if !installOSTypes[effectiveOS] {
		return InstallSpec{}, NewErr(CodeOSUnsupported)
	}
	// 纯文本应答模板的格式与目标 OS 必须兼容（模板本身与 OS 无关，只在合成引导链时校验）：
	//   - preseed 只服务 Ubuntu 的 d-i，拿它喂麒麟/红帽一定装不起来 → 明确拒绝；
	//   - autoinstall / unattend 的单文件正文接不上各自链路（cloud-init 目录 / 双固件 XML），
	//     只能走结构化配置 → 明确拒绝。
	// kickstart 保持历史口径（老 ubuntu + 纯文本 ks 的模板仍按原链路渲染，零回归）。
	// 仅对「带正文的模板」生效：按名字预览骨架（AnswerBody 为空）不参与，不影响模板渲染面板；
	// 也绝不按 OS 反推格式。
	if !profileBody && in.AnswerBody != "" {
		switch tplName {
		case "preseed":
			if effectiveOS != "ubuntu" && effectiveOS != "debian" {
				return InstallSpec{}, NewErr(CodeAnswerFormatOSMismatch)
			}
		case "autoinstall", "unattend", "autoyast":
			return InstallSpec{}, NewErr(CodeAnswerFormatOSMismatch)
		}
	}
	// ISOSha12 介质目录锁定键必须 12 位小写 hex（防前缀注入）。
	if in.ISOSha12 != "" && !validISOSha12(in.ISOSha12) {
		return InstallSpec{}, NewErr(CodeConfig)
	}
	// 目标机 IP（可选）：非法 MAC 在备料阶段拒绝。
	macColon, macHex, macErr := normalizeMAC(in.MAC)
	if macErr != nil {
		return InstallSpec{}, macErr
	}
	spec.MACColon, spec.MACHex = macColon, macHex

	// 目标机 IP 门禁（v4 D3）：
	//   - 结构化 profile 且 static_ip 非空（静态诉求）→ TargetIP 必须是合法 IPv4（fail-closed，
	//     与既有静态口径一致）；
	//   - 结构化 profile 走 DHCP（static_ip 为空）→ TargetIP 可空；非空则仍须合法（DHCP 保留）；
	//   - 老纯文本模板（非 profile body）→ 保持既有「必须合法 IPv4」口径，零回归。
	switch {
	case !profileBody:
		if !validIPv4(in.TargetIP) {
			return InstallSpec{}, NewErr(CodeConfig)
		}
	case profileWantsStaticNetwork([]byte(in.AnswerBody)):
		if !validIPv4(in.TargetIP) {
			return InstallSpec{}, NewErr(CodeConfig)
		}
	case in.TargetIP != "" && !validIPv4(in.TargetIP):
		return InstallSpec{}, NewErr(CodeConfig)
	}

	// 系统版本的唯一来源是介质（见 PlanFromSpec installVersionForMedia）：
	// 这里只做内部兼容透传，不再提供默认值，也不再校验它（版本集合已由介质事实约束）。
	spec.OSVersion = strings.TrimSpace(in.OSVersion)

	// 主机名事实源优先级：本次表单填写 > 方案（profile 应答正文）里的 hostname
	// > 兜底默认。此前表单留空就直接取 "oob-node"，会把方案中配置的主机名（如
	// node1）在渲染时无声覆盖，装完机器名与方案不一致。
	hostname := strings.TrimSpace(in.Hostname)
	if hostname == "" && profileBody {
		hostname = profileHostname([]byte(in.AnswerBody))
	}
	if hostname == "" {
		hostname = "oob-node"
	}
	if !ipxeSafe(hostname) {
		return InstallSpec{}, NewErr(CodeConfig)
	}
	spec.Hostname = hostname

	cfg := s.snapshotConfig()
	next := in.NextServer
	if next == "" {
		if strings.TrimSpace(cfg.Bind) == "0.0.0.0" {
			return InstallSpec{}, NewErr(CodeNextServer)
		}
		next = cfg.EffectiveNextServer()
	}
	nextIP := net.ParseIP(next)
	if nextIP == nil || nextIP.To4() == nil {
		return InstallSpec{}, NewErr(CodeConfig)
	}
	nextStr := nextIP.To4().String()
	spec.NextStr = nextStr
	spec.BaseURL = "http://" + nextStr + ":" + strconv.Itoa(cfg.HTTPPort) + "/"

	// DHCPMode 归一：standalone/proxy → 完全 DHCP；off/空 → 静态；脏值 T-102。
	dhcpMode := s.EffectiveDHCPMode(in.DHCPMode)
	switch dhcpMode {
	case "standalone", "proxy":
	case "off", "":
		dhcpMode = "off"
	default:
		return InstallSpec{}, NewErr(CodeDHCPModeInvalid)
	}
	// F-05：standalone 不强制 target_mac。项目 v4 明确把「空 MAC = 监听模式」
	// 定为有意契约（见 v4_stage1_test.go / v4_stage2_test.go）：不填 MAC 时目标机
	// 走 DHCP 监听模式，由首个请求者认领保留地址。这里只做「监听模式下有历史
	// 准入项时仍可被认领」的顺序修正，不在表单层拒绝空 MAC。
	spec.DHCPMode = dhcpMode

	gateway := strings.TrimSpace(in.Gateway)
	if gateway != "" && !validIPv4(gateway) {
		return InstallSpec{}, NewErr(CodeConfig)
	}
	spec.Gateway = gateway
	netmask := strings.TrimSpace(in.Netmask)
	if netmask == "" {
		netmask = "255.255.255.0"
	}
	if _, ok := parseIPv4Mask(netmask); !ok {
		return InstallSpec{}, NewErr(CodeConfig)
	}
	spec.AdmissionNetmask = netmask
	// 结构化模板显式给了静态掩码时，它是本次安装的权威值，同时驱动内核
	// ip=<ip>::<gw>:<mask> 与应答文件；缺字段的老模板继续用准入目标值。
	if profileBody {
		if bodyMask := profileStaticNetmask([]byte(in.AnswerBody)); bodyMask != "" {
			normalized, _, ok := normalizeProfileNetmask(bodyMask)
			if !ok {
				return InstallSpec{}, NewErr(CodeTemplate)
			}
			netmask = normalized
			spec.NetmaskFromProfile = true
		}
	}
	spec.Netmask = netmask
	if dhcpMode == "off" && gateway == "" {
		return InstallSpec{}, NewErr(CodeConfig)
	}

	return spec, nil
}

// PreviewInstall 按与一键下发完全相同的计划计算出一份不落盘、不登记准入的
// 预览计划（dry-run）。用于控制台预览，保证预览/下发口径一致。
func (s *Service) PreviewInstall(in InstallInput) (InstallPlan, error) {
	spec, err := s.SpecFromInput(in)
	if err != nil {
		return InstallPlan{}, err
	}
	return s.PlanFromSpec(spec, false)
}
