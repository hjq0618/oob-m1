package pxe

// templates.go —— 四份自研纯文本应答模板（DEC-M4-03：//go:embed 仅用于自研纯文本）。
//
// 绝不在此放任何 GPL 二进制；模板内口令/产品密钥/域凭据恒为占位符；
// 变量白名单 + 转义 + 渲染后无未替换占位符（V-PXE-09），否则 T-79。
//
// 「整行/整段」复合占位符（NETWORK_LINE / IMGARGS_NET / INSTALL_URL）含空格与
// 等号，属 kickstart / iPXE 语法必需的模板字面量；substitute 的 ipxeSafe 值校验
// 只允许 字母数字 . - _ / : ，因此这些整行片段不能作为 substitute 的值。
// 本文件在 substitute 之前用「已校验组件拼装的字面量」预替换它们：
//   - 组件分别走既有 ipxeSafe / validIPv4，端口来自整数，server 来自已校验 IPv4；
//   - 整行值禁止出现 @@ / 换行 / 引号 / ; / $ / 反斜杠等注入元字符；
//   - 不含这三个占位符的模板（preseed / autoinstall / unattend / menu / ipxe_script）
//     预替换严格为 no-op。
// 两条渲染路径（控制台「模板预览/生成应答」RenderTemplate 与一键装机 PrepareInstall）
// 共用本文件同一套口径，避免只修数据面、预览面仍是错的（假绿）。

import (
	"embed"
	"strconv"
	"strings"
)

//go:embed templates/*.txt
var templateFS embed.FS

// templateDefs 是 E-59 的四份默认应答模板清单（自有许可证纯文本）。
var templateDefs = []TemplateEntry{
	{Name: "kickstart", Kind: "answer", Description: "RHEL / CentOS / Kylin / UOS 系 kickstart"},
	{Name: "preseed", Kind: "answer", Description: "Debian / Ubuntu 传统 preseed"},
	{Name: "autoinstall", Kind: "answer", Description: "Ubuntu 22.04+ Subiquity autoinstall"},
	{Name: "unattend", Kind: "answer", Description: "Windows / WinPE unattend 骨架（WIM 提取不做）"},
}

var templateExt = map[string]string{
	"kickstart": "ks", "preseed": "seed", "autoinstall": "autoinstall", "unattend": "xml",
	"autoyast": "xml",
}

// 允许渲染的非敏感变量键（口令/产品密钥/域凭据一律不接受用户输入）。
// 新增标量键 http_port / dhcp_mode / install_url：都是纯标量值，仍走
// ipxeSafe + 必要时的 validIPv4 / 整数端口校验；绝不把「整行」值
// （NETWORK_LINE / IMGARGS_NET）塞进白名单交给 substitute。
var templateVarWhitelist = map[string]string{
	"os_version":  "OS_VERSION",
	"target_ip":   "TARGET_IP",
	"gateway":     "GATEWAY",
	"hostname":    "HOSTNAME",
	"next_server": "NEXT_SERVER",
	"http_port":   "HTTP_PORT",
	"dhcp_mode":   "DHCP_MODE",
	"install_url": "INSTALL_URL",
	// install_dir 是 install_url 的目录部分（如 /iso/<sha12>/），供 preseed 的
	// d-i mirror/http/directory 使用：绝不拿「版本号」拼 /iso/<版本> 的假目录。
	"install_dir": "INSTALL_DIR",
	// repo_suite 是 Debian 本地 apt 源 suite（如 bookworm），由 install.go 从
	// iso/<sha12>/dists/<suite>/Release 探测；只允许单段安全字符，供 preseed 使用。
	"repo_suite": "REPO_SUITE",
	"netmask":    "NETMASK",
	// target_mac 只用于 kickstart %post 的「装机完成」回执地址（12 位小写十六进制），
	// 在 resolveTemplateVars 里按 macKey 严格校验，绝不接受任意字符串。
	"target_mac": "TARGET_MAC",
}

func templateText(name string) (string, bool) {
	b, err := templateFS.ReadFile("templates/" + name)
	if err != nil {
		return "", false
	}
	return string(b), true
}

// TemplateText 返回内置默认模板的**未渲染原文**（保留 @@PLACEHOLDER@@ 与注释），
// 供「加载 body 文本」把骨架填进编辑框由人修改。只接受四份内置名，其余一律拒绝，
// 不读文件系统、不回显任何用户输入。
func TemplateText(name string) (string, bool) {
	if _, ok := templateExt[name]; !ok {
		return "", false
	}
	return templateText(name + ".txt")
}

// ListTemplates 返回四份默认应答模板（不触碰文件系统、无凭据字段）。
func ListTemplates() []TemplateEntry {
	out := make([]TemplateEntry, len(templateDefs))
	copy(out, templateDefs)
	return out
}

// renderCompositeKeys 是允许由 renderTemplate 预替换的「整行/整段」占位符键。
// 它们只作为模板字面量注入，绝不进 templateVarWhitelist、绝不作为 substitute 的值。
// renderCompositeKeys 是「整行/整段字面量」占位符白名单：这些值含空格、等号、
// 分号等 iPXE 语法必需的字符，必须在 substitute 之前由 applyCompositePlaceholders
// 注入，绝不当作单值经 ipxeSafe 校验。
// INSTALL_RAM_NOTE 是 Ubuntu casper「内存门槛」整行提示（echo 语句，含数字与空格）。
var renderCompositeKeys = []string{"NETWORK_LINE", "IMGARGS_NET", "INSTALL_URL", "INSTALL_SOURCE_ARGS", "INSTALL_SOURCE_NOTE", "INSTALL_RAM_NOTE"}

// validateCompositeValue 校验整行字面量：占位符、换行、引号、分号、$、
// 反斜杠、花括号、管道等注入元字符一律拒绝，防止绕过 substitute 的 ipxeSafe
// 值校验。空格 / 等号是 NETWORK_LINE / IMGARGS_NET 语法必需的模板字面量（允许）；
// 但 INSTALL_URL 是纯 URL，必须额外满足 ipxeSafe + 带端口 IPv4（空格/等号拒绝）。
func validateCompositeValue(key, v string) error {
	if v == "" || strings.Contains(v, "@@") ||
		strings.ContainsAny(v, "\r\n\"'`;$\\{}|<>%&") {
		return NewErr(CodeTemplate)
	}
	if key == "INSTALL_URL" && (!ipxeSafe(v) || !validInstallURL(v)) {
		return NewErr(CodeTemplate)
	}
	return nil
}

// applyCompositePlaceholders 在 substitute 之前把复合整行占位符替换为模板字面量。
// 签名：func applyCompositePlaceholders(tpl string, values map[string]string) (string, error)
// 只处理 renderCompositeKeys 中的键；values 里没有的键跳过；模板中不存在该占位符
// 时 strings.ReplaceAll 为 no-op（其余 5 份模板逐字不变）。
func applyCompositePlaceholders(tpl string, values map[string]string) (string, error) {
	for _, key := range renderCompositeKeys {
		v, ok := values[key]
		if !ok {
			continue
		}
		if err := validateCompositeValue(key, v); err != nil {
			return "", err
		}
		tpl = strings.ReplaceAll(tpl, "@@"+key+"@@", v)
	}
	return tpl, nil
}

// defaultNetmask 取调用方显式传入的掩码（变参，保持旧调用签名可用），
// 未传或非法时回退 /24 —— 预览路径与控制台「生成应答」不需要用户填掩码。
func defaultNetmask(opt []string) string {
	if len(opt) > 0 {
		if m := strings.TrimSpace(opt[0]); m != "" {
			if _, ok := parseIPv4Mask(m); ok {
				return m
			}
		}
	}
	return "255.255.255.0"
}

// compositeNetworkLine 由已校验组件拼装 kickstart 的 network 整行。
// standalone / proxy（完全 DHCP）：不写死静态 IP，由工具/现网 DHCP 分配；
// off（或一键装机 DHCPMode 为空时的显式退化）：保留改造前的静态写法。
// 静态分支必须带 --netmask：anaconda 缺省按 /24 推断，现场 /22、/16 网段会被
// 配成错误掩码而丢网关连通性（kickstart 之后再无机会纠正）。
func compositeNetworkLine(mode, targetIP, gateway, hostname string, netmask ...string) (string, error) {
	if !validIPv4(targetIP) || !ipxeSafe(hostname) {
		return "", NewErr(CodeTemplate)
	}
	mask := defaultNetmask(netmask)
	var line string
	switch mode {
	case "off":
		// 静态模式必须有真实网关：缺了就把目标机 IP 当网关写进 kickstart，
		// 装完系统直接没有默认路由。
		if !validIPv4(gateway) {
			return "", NewErr(CodeTemplate)
		}
		line = "network --bootproto=static --ip=" + targetIP +
			" --netmask=" + mask +
			" --gateway=" + gateway + " --nameserver=" + gateway +
			" --hostname=" + hostname
	case "standalone", "proxy":
		line = "network --bootproto=dhcp --hostname=" + hostname
	default:
		return "", NewErr(CodeTemplate)
	}
	if err := validateCompositeValue("NETWORK_LINE", line); err != nil {
		return "", err
	}
	return line, nil
}

// compositeImgargsNet 由已校验组件拼装 iPXE 菜单 imgargs 的网络段。
// 静态（off）分支必须用 dracut 认的冒号分段格式
// ip=<client>::<gateway>:<netmask>；旧的 "ip=<ip> gw=<gw>" 里 gw= 不是内核
// 参数，dracut 会忽略它并因缺少默认路由/地址配置进入 emergency shell ——
// 这是「静态模式下装不上」的直接原因。
// compositeImgargsNetPreseedStatic 拼 preseed 族静态引导用的内核 ip= 段。
//
// 与 dracut 的 ip= 不同，Debian d-i 的 initrd 用 ipconfig 解析该参数，而
// ipconfig 的第 7 段 <autoconf> 缺省值是 on —— 只写到 "<ip>::<gw>:<mask>" 时
// ipconfig 仍会起 DHCP，随后 netcfg 见到接口已配置就直接把 DHCP 写法抄进
// /etc/network/interfaces（syslog 原文：Writing DHCP stanza for ens192），
// preseed 里的 get_ipaddress / get_nameservers 全部被跳过。
// 因此必须显式给出第 5/6 段为空、第 7 段 off，才能让安装器按静态地址落盘。
func compositeImgargsNetPreseedStatic(targetIP, gateway string, netmask ...string) (string, error) {
	mask := defaultNetmask(netmask)
	if !validIPv4(targetIP) || !validIPv4(gateway) {
		return "", NewErr(CodeTemplate)
	}
	seg := "ip=" + targetIP + "::" + gateway + ":" + mask + ":::off"
	if err := validateCompositeValue("IMGARGS_NET", seg); err != nil {
		return "", err
	}
	return seg, nil
}

func compositeImgargsNet(mode, targetIP, gateway string, netmask ...string) (string, error) {
	mask := defaultNetmask(netmask)
	var seg string
	switch mode {
	case "off":
		// 静态（off）模式：目标 IP 与网关必须合法 IPv4（fail-closed）。
		if !validIPv4(targetIP) || !validIPv4(gateway) {
			return "", NewErr(CodeTemplate)
		}
		seg = "ip=" + targetIP + "::" + gateway + ":" + mask
	case "standalone", "proxy":
		// DHCP 模式：内核参数固定 ip=dhcp，目标 IP 可空（监听/DHCP 保留场景）。
		seg = "ip=dhcp"
	default:
		return "", NewErr(CodeTemplate)
	}
	if err := validateCompositeValue("IMGARGS_NET", seg); err != nil {
		return "", err
	}
	return seg, nil
}

// compositeInstallURL 由「已校验 IPv4 + 整数端口 + 清单相对名」拼装安装源 URL。
// 端口来自整数（strconv.Itoa），server 来自 validIPv4，绝不回落 80；
// isoName 为空时退化为 http://<next>:<port>/iso/（带端口、不伪造具体文件名），
// 绝不拼 /iso/<OS_VERSION> 这种不存在的假目录。
func compositeInstallURL(next string, port int, isoName string) (string, error) {
	if !validIPv4(next) || port <= 0 || port > 65535 {
		return "", NewErr(CodeTemplate)
	}
	if isoName != "" && !ipxeSafe(isoName) {
		return "", NewErr(CodeTemplate)
	}
	base := "http://" + next + ":" + strconv.Itoa(port) + "/"
	u := base + "iso/"
	if isoName != "" {
		u = base + isoName
	}
	if err := validateCompositeValue("INSTALL_URL", u); err != nil {
		return "", err
	}
	return u, nil
}

// validInstallURL 校验调用方传入的 install_url 标量：必须是
// http://<IPv4>:<整数端口>/<path> 形式的纯 URL（ipxeSafe 已在调用前校验），
// 必须显式带端口、server 必须是 IPv4，且不含占位符。
func validInstallURL(v string) bool {
	if !strings.HasPrefix(v, "http://") || strings.Contains(v, "@@") {
		return false
	}
	rest := strings.TrimPrefix(v, "http://")
	hostport := rest
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		hostport = rest[:i]
	}
	i := strings.LastIndexByte(hostport, ':')
	if i <= 0 {
		return false // 必须显式带端口，绝不回落 80
	}
	if !validIPv4(hostport[:i]) {
		return false
	}
	port, err := strconv.Atoi(hostport[i+1:])
	return err == nil && port > 0 && port <= 65535
}

// resolveTemplateVars 按既有白名单口径校验 vars，返回
// baseTemplateVars + 新版标量默认值 + 白名单覆盖。
// script.go 的 baseTemplateVars / substitute / ipxeSafe / escapeIPXE 全部不动。
func resolveTemplateVars(vars map[string]string) (map[string]string, error) {
	full := baseTemplateVars()
	// 预览（vars=nil 或不含 dhcp_mode）默认「完全 DHCP」+ 默认 HTTP 端口，
	// 保证控制台模板预览也输出语义正确的新版内容，而不是旧版静态行。
	full["HTTP_PORT"] = strconv.Itoa(defaultHTTPPort)
	full["DHCP_MODE"] = "standalone"
	full["INSTALL_URL"] = ""
	for k, v := range vars {
		placeholder, allowed := templateVarWhitelist[k]
		if !allowed {
			return nil, NewErr(CodeTemplate) // 未知键（含敏感键）一律拒绝
		}
		if !ipxeSafe(v) {
			return nil, NewErr(CodeTemplate)
		}
		if (k == "target_ip" || k == "gateway" || k == "next_server") && !validIPv4(v) {
			return nil, NewErr(CodeTemplate)
		}
		switch k {
		case "http_port":
			n, e := strconv.Atoi(v)
			if e != nil || n <= 0 || n > 65535 {
				return nil, NewErr(CodeTemplate)
			}
		case "dhcp_mode":
			if v != "off" && v != "standalone" && v != "proxy" {
				return nil, NewErr(CodeTemplate)
			}
		case "install_url":
			if !validInstallURL(v) {
				return nil, NewErr(CodeTemplate)
			}
		case "netmask":
			if _, ok := parseIPv4Mask(v); !ok {
				return nil, NewErr(CodeTemplate)
			}
		case "target_mac":
			// 只允许 6 字节单播 MAC（归一化后 12 位小写十六进制）。
			if macKey(v) == "" {
				return nil, NewErr(CodeTemplate)
			}
		}
		full[placeholder] = escapeIPXE(v)
	}
	// 调用方未给 install_url（控制台预览路径）：按组件拼装带端口默认 URL。
	if _, given := vars["install_url"]; !given {
		next := full["NEXT_SERVER"]
		if !validIPv4(next) {
			return nil, NewErr(CodeTemplate)
		}
		full["INSTALL_URL"] = "http://" + next + ":" + full["HTTP_PORT"] + "/iso/"
	}
	return full, nil
}

// compositeForRender 从已通过白名单/转义校验的标量值拼装三个复合整行片段。
// 供 renderTemplate 使用；install.go 的菜单只取其中的 IMGARGS_NET，共用同一套逻辑。
func compositeForRender(full map[string]string) (map[string]string, error) {
	port, err := strconv.Atoi(full["HTTP_PORT"])
	if err != nil || port <= 0 || port > 65535 {
		return nil, NewErr(CodeTemplate)
	}
	networkLine, err := compositeNetworkLine(
		full["DHCP_MODE"], full["TARGET_IP"], full["GATEWAY"], full["HOSTNAME"], full["NETMASK"])
	if err != nil {
		return nil, err
	}
	imgargsNet, err := compositeImgargsNet(
		full["DHCP_MODE"], full["TARGET_IP"], full["GATEWAY"], full["NETMASK"])
	if err != nil {
		return nil, err
	}
	installURL := full["INSTALL_URL"]
	if installURL == "" {
		installURL, err = compositeInstallURL(full["NEXT_SERVER"], port, "")
		if err != nil {
			return nil, err
		}
	} else {
		if err := validateCompositeValue("INSTALL_URL", installURL); err != nil {
			return nil, err
		}
	}
	return map[string]string{
		"NETWORK_LINE": networkLine,
		"IMGARGS_NET":  imgargsNet,
		"INSTALL_URL":  installURL,
	}, nil
}

// renderTemplate 是纯函数（黄金快照单测直接调用）。
// 注意：嵌入的模板源文件恒为 templates/<name>.txt（见 //go:embed templates/*.txt）；
// templateExt 只用于「生成产物」的扩展名（Service.RenderTemplate），绝非源文件名，
// 否则会去找 kickstart.ks / unattend.xml 等不存在的文件而恒归一 T-79。
//
// 顺序：读模板 → 标量白名单/转义校验 → 拼装并预替换三个复合整行占位符 →
// 既有 substitute 处理剩余标量 → assertNoPlaceholder。
func renderTemplate(name string, vars map[string]string) ([]byte, error) {
	if _, ok := templateExt[name]; !ok {
		return nil, NewErr(CodeTemplate)
	}
	// install_dir 是 preseed 的 mirror 目录（/iso/<sha12>/）：预览/直渲染可能没有
	// install_url，这里给 /iso/ 兜底，一键备料路径会覆盖为真实目录。
	if vars == nil {
		vars = map[string]string{}
	}
	if _, ok := vars["install_dir"]; !ok {
		vars["install_dir"] = "/iso/"
	}
	tpl, ok := templateText(name + ".txt")
	if !ok {
		return nil, NewErr(CodeTemplate)
	}
	full, err := resolveTemplateVars(vars)
	if err != nil {
		return nil, err
	}
	composites, err := compositeForRender(full)
	if err != nil {
		return nil, err
	}
	tpl, err = applyCompositePlaceholders(tpl, composites)
	if err != nil {
		return nil, err
	}
	out, err := substitute(tpl, full)
	if err != nil {
		return nil, NewErr(CodeTemplate)
	}
	if err := assertNoPlaceholder([]byte(out)); err != nil {
		return nil, NewErr(CodeTemplate)
	}
	return []byte(out), nil
}

// Templates 是 pxeOps E-59：四份模板只读清单（控制台恒可打开，不要求已启用）。
func (s *Service) Templates() ([]TemplateEntry, error) {
	return ListTemplates(), nil
}

// RenderTemplate 是 pxeOps E-60：渲染指定应答模板，产物记 SHA256 + HMAC 签名。
// 控制台「模板预览 / 生成应答」端点走的正是 renderTemplate，因此修复后
// generated/answer/kickstart-*.ks 同样是 bootproto=dhcp + 带端口安装源 URL。
func (s *Service) RenderTemplate(name string, vars map[string]string) (RenderResult, error) {
	// QA P1-4：控制台预览必须与实际下发口径一致——next_server 取实际生效值
	// （EffectiveNextServer，未配置时回落 Bind），HTTP 端口取当前配置，
	// 安装源指向真实的 iso/<sha12>/ 目录（有整盘 ISO 时），而不是固定 127.0.0.1:8081。
	eff := map[string]string{}
	for k, v := range vars {
		eff[k] = v
	}
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()
	if _, ok := eff["next_server"]; !ok {
		if next := cfg.EffectiveNextServer(); validIPv4(next) {
			eff["next_server"] = next
		}
	}
	if _, ok := eff["http_port"]; !ok && cfg.HTTPPort > 0 {
		eff["http_port"] = strconv.Itoa(cfg.HTTPPort)
	}
	if _, ok := eff["install_url"]; !ok && eff["next_server"] != "" && eff["http_port"] != "" {
		if entries, err := s.ISOList(); err == nil {
			for _, e := range entries {
				if e.Kind != "iso-image" || len(e.Sha256) < 12 {
					continue
				}
				rel := "iso/" + strings.ToLower(e.Sha256[:12]) + "/"
				if u, uerr := compositeInstallURL(eff["next_server"], cfg.HTTPPort, rel); uerr == nil {
					eff["install_url"] = u
				}
				break
			}
		}
	}
	b, err := renderTemplate(name, eff)
	if err != nil {
		return RenderResult{}, err
	}
	ext := templateExt[name]
	rel := "answer/" + name + "-" + shortHash(string(b)) + "." + ext
	sha, mac, err := s.writeGenerated(rel, b, "answer")
	if err != nil {
		return RenderResult{}, err
	}
	return RenderResult{
		Name:       "generated/" + rel,
		Sha256:     sha,
		HMACSHA256: mac,
		Text:       string(b),
	}, nil
}
