package pxe

// install.go —— 打通 DHCP → iPXE → 菜单 → 内核/initrd → 应答 的一键备料编排。
//
// 与 GenerateScript / RenderTemplate 的关系：那两个走 generated/ 前缀 + HMAC 签名，
// 属于「控制台可预览/可签名」路径；本文件是真正下发给 iPXE 的数据面链路，
// 产物落在已注册前缀内（boot/ menu/ answer/），由 HTTP 直接服务。
// 应答渲染统一复用 templates.go 的 renderTemplate（含复合整行预替换），
// 控制台预览与一键装机两条路径口径一致，不另建第二套渲染器。
//
// 红线：
//   - 每个新产物都用 atomicWrite 返回的真实 SHA256 登记 manifest（无 HMAC：
//     密钥是进程内的，重启即失效，一键产物需重启稳定；resolveArtifact 只在
//     HMACSHA256 非空时才校验）；
//   - GPL 引导镜像绝不内嵌/伪造，只从 manifest 中已真实落盘且 sha 匹配项挑选；
//   - 注入值只含 ipxeSafe 白名单字符，=、;、空格、% 只能是模板字面量。

import (
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Windows 无人值守启动脚本（自研纯文本，非 GPL 二进制）。
// wimboot 通过额外 initrd 把它们注入 WinPE 的 X:\Windows\System32\：
// winpeshl.ini 被 WinPE 自动读取并执行 install.bat，后者按固件选应答与分区脚本、
// 下载 install.wim 到本地盘，再显式调用 setup.exe /unattend:，跳过手动点"下一步"。
// 文件名固定（不含 stem）：wimboot 注入目标名与 winpeshl.ini 的查找都依赖固定名。
// install.bat 的内容随本次下发变化（下载地址/字节数），由 windows_install.go 渲染。
const (
	winpeshlINIContent = "[LaunchApps]\r\n\"install.bat\"\r\n"
)

// InstallInput 是一键备料输入（Web 层直接构造）。
type InstallInput struct {
	ISO       ISOInput
	OSType    string
	OSVersion string
	Template  string // kickstart|preseed|autoinstall|unattend；空则 kickstart
	TargetIP  string
	Gateway   string
	Netmask   string // 空则 /24；静态（off）模式参与内核与 kickstart 网络参数
	// MAC 是目标机 MAC（可空）。非空时：生成该机专用的 boot/<mac12>.ipxe，
	// 并把「该 MAC → 该菜单」写进准入登记表，此后 DHCP 只应答这台机器。
	// 空值保持老行为（只写 boot/boot.ipxe、不做准入），零回归。
	MAC string
	// AssetID / AssetProtocol 是本次装机的带外资产（可空，0 表示无 BMC 的目标机）。
	// 只用于装完后的「下一次性启动 → 硬盘」收尾：记进 MAC 登记表，等 %post
	// 回执时下发 Redfish Hdd 覆盖。不参与任何应答渲染，也不落库。
	AssetID       int64
	AssetProtocol string
	Hostname      string
	NextServer    string // 空则 cfg.EffectiveNextServer()
	DHCPMode      string // 仅供回显，不改 cfg
	TemplateVars  map[string]string
	// AnswerBody 是装机配置模板正文（kind=answer）。空值=原默认模板渲染；
	// 带 "__fmt":"profile" 的结构化 JSON 走独立渲染器；其它正文按老纯文本渲染。
	// 零值保持旧行为，绝不改变既有 14 字段表单链路。
	AnswerBody string
	// WinProductKey 是本次装机一次性提供的 Windows 安装密钥（可空）。
	// 绝不写入方案/数据库/日志：仅在此请求内注入 profile body 的 product_key
	// 字段参与一次渲染。非 windows 或空值零影响。
	WinProductKey string
	// TargetOS 是装机方案的权威 OS 事实源（kylin/centos-rhel/uos/ubuntu/windows）。
	// 非空时覆盖 OSType，统一用于校验、菜单分派、应答渲染、安装源口径与摘要。
	TargetOS string
	// ISOSha12 锁定介质目录 iso/<sha12>/。非空且为 12 位小写 hex 时，
	// kernel/initrd/install_url 只从该目录取；为空时回退现有全局第一条行为（老链路零回归）。
	ISOSha12 string
	// IpxeBody 是方案引用的 ipxe 模板正文（kind=ipxe）。非空时覆盖内置菜单模板，
	// 但仍走同一套复合占位符注入 + 无残留断言（fail-closed），无特权旁路。
	IpxeBody string
	// IpxeTargetOS 是该正文声明的目标 OS。非空时与 effectiveOS 归一比较，不一致
	// 直接 T-78：占位符合法不等于语义正确，RHEL 菜单拿去装 Ubuntu 必失败，拒绝好过静默回退。
	IpxeTargetOS string
	// WinDrivers 是方案级勾选的驱动包名（drivers/win/x64/<包名>）。
	// 空 = 全量注入（历史口径，零回归）；非空 = 只注入勾中的包，64 MB 上限按
	// 本次选中集合计算。勾了但库里没有的包只告警，不阻断备料。仅 Windows 生效。
	WinDrivers []string
	// WinDriversMode 是方案级驱动注入模式：空或 all = 全量注入；custom = 只注入
	// WinDrivers 列出的包（列表为空 = 一个都不注入）；off = 显式关闭注入
	// （非 Windows 方案误把开关打开后，可以改回 off 让这条方案真正不带驱动）。
	WinDriversMode string
}

// InstallPlan 是一键备料结果（只含清单名与校验和，绝不含绝对路径 / 凭据）。
type InstallPlan struct {
	ChainName string // "boot/boot.ipxe"
	// TargetChainName 是该目标机专用 chain（"boot/<mac12>.ipxe"）；未填 MAC 时为空。
	TargetChainName string
	MenuName        string // "menu/<stem>.ipxe.cfg"
	AnswerName      string // "answer/<stem>.<ext>"
	// EFIBootISOName 是本次为 RHEL6 世代（OL6/CentOS6）UEFI 装机生成的引导光盘
	// （"answer/<stem>-efi.iso"）；其它 OS 或生成失败时为空。仅供 BMC 虚拟媒体挂载，
	// BIOS 链路完全不受影响。
	EFIBootISOName string
	KernelName     string
	InitrdName     string
	LoaderName     string
	BaseURL        string
	// InstallURL 是本次计划解析出的安装源 URL（treeinfo 安装树目录或整盘 ISO URL）。
	// 供预览/下发一致性比对；既有消费方不依赖此字段，新增不破坏既有契约。
	InstallURL string
	Registered []string
	Sha256     map[string]string
	Preview    string
	Summary    string

	// CloudInitDir 仅 Ubuntu autoinstall 分支填写（answer/<stem>，内含 user-data
	// 与 meta-data）；其余链路恒为空。Web 层可不透出，不影响既有结果片段。
	CloudInitDir string

	// RepoReady / Warnings 是 W4（web 层）消费的契约字段，严禁改名。
	// RepoReady：manifest 中存在真实可用的安装源（优先 treeinfo 安装树目录，
	// 回退整盘 iso-image）。
	// Warnings：非致命的可读告警（逐条），同时追加到 Summary 末尾供结果片段透出。
	RepoReady bool
	Warnings  []string

	// ISOBytes / RequiredRAMBytes 是 Ubuntu casper 内存门槛的展示值
	// （非 Ubuntu 或介质缺失时恒为 0）。刻意不写进 Warnings：既有的 W4 契约是
	// 「有整盘 ISO 时 Warnings 为空」，把门槛塞进 warnings 会打破该判据；
	// 门槛只通过菜单 echo 与 Summary/字段透出，语义是「告知」而非「故障」。
	ISOBytes         int64
	RequiredRAMBytes int64

	// ClaimState / ActualMAC 是 v4 A1/A4：目标机认领态。
	//   "claimed"   —— 提交时已带目标 MAC：生成 per-MAC chain + 准入，ActualMAC 为该机 12 位 hex。
	//   "unclaimed" —— 未带 MAC：任务处于「监听中(未认领)」，不生成 per-MAC chain/准入，
	//                  等待第 2 阶段认领链路（接 B 路 ClaimHook）补登记。
	ClaimState string
	ActualMAC  string

	// TargetIP / Netmask / Gateway / Hostname / OSType / OSVersion 是本次计划归一后的
	// 网络与系统事实源（非凭据）：供预览网络摘要展示，以及认领阶段为实际 MAC 补登记
	// 准入时复用同一口径，不在 web 层二次拼参数。
	TargetIP  string
	Netmask   string
	Gateway   string
	Hostname  string
	OSType    string
	OSVersion string
	// WinBuild 是本次 Windows 介质检测出的目标系统 build（0=未检出）。
	// 供驱动适用性判定与页面展示；非 Windows 或未检出时恒为 0。
	WinBuild int
}

// PrepareInstall 编排一键装机备料：归一 InstallInput 为 InstallSpec 后落盘产物、
// 登记准入。不要求 requireEnabled()，允许停用态先备料；Web 层会在 Enable 之后调用。
// 每一步失败都不落半成品（writeRegistered 自清理）。
func (s *Service) PrepareInstall(in InstallInput) (InstallPlan, error) {
	spec, err := s.SpecFromInput(in)
	if err != nil {
		return InstallPlan{}, err
	}
	return s.PlanFromSpec(spec, true)
}

// PlanFromSpec 由归一后的 InstallSpec 计算备料计划。commit=true 落盘产物并登记
// 准入（一键下发）；commit=false 只计算计划、不落盘/不登记（控制台预览 dry-run）。
// 计划计算路径只读 spec，不再散读原始 InstallInput。
func (s *Service) PlanFromSpec(spec InstallSpec, commit bool) (InstallPlan, error) {
	cfg := s.snapshotConfig()

	tplName := spec.TemplateName
	// 菜单内核参数：默认 kickstart；结构化 profile body 会按 target_os/answer_format
	// 在下面改写（windows→unattend，ubuntu→autoinstall / preseed/url）。
	ksFlag := "inst.ks"
	profileBody := spec.ProfileBody
	ubuntuAutoinstall := spec.UbuntuAutoinstall
	debianPreseed := spec.EffectiveOS == "debian"
	repoSuite := "" // Debian 本地 apt 源 suite，下面从解包后的 dists/<suite>/Release 探测
	suseAuto := spec.EffectiveOS == "suse"
	effectiveOS := spec.EffectiveOS
	hostname := spec.Hostname
	nextStr := spec.NextStr
	baseURL := spec.BaseURL
	dhcpMode := spec.DHCPMode
	gateway := spec.Gateway
	netmask := spec.Netmask
	macColon := spec.MACColon
	macHex := spec.MACHex
	answerBody := spec.AnswerBody
	sha12 := spec.ISOSha12
	// SUSE 只有结构化 AutoYaST 一条链路；没有 profile body 时不能回落到默认
	// kickstart 模板（那会把 .ks 塞进 autoyast=，装机器必然解析失败），直接 T-79。
	if suseAuto && !profileBody {
		return InstallPlan{}, NewErr(CodeTemplate)
	}

	// 2) 内核 / initrd：带 ISO 先导入（真实 SHA 已登记 iso/<sha12>/...），
	//    再按「本次导入产物」优先配对；未带 ISO 则扫已导入清单。
	// 预览（dry-run）不触发本次上传 ISO 的导入落盘，只复用已登记清单做计划计算。
	var prefer []ISOEntry
	if commit && (spec.ISO.Path != "" || len(spec.ISO.Data) > 0) {
		res, err := s.ImportISO(spec.ISO)
		if err != nil {
			return InstallPlan{}, err
		}
		prefer = res.Artifacts
	}
	m, err := s.ensureManifest()
	if err != nil {
		return InstallPlan{}, NewErr(CodeManifest)
	}

	// 介质统一解析（显式选择 / 自动匹配两条路径共用同一函数）。
	resolvedSHA12, resolvedOSKey, mediaWarning, merr := resolveInstallMedia(m, cfg.AssetDir, effectiveOS, sha12)
	if merr != nil {
		return InstallPlan{}, merr
	}
	sha12 = resolvedSHA12

	// 系统版本的唯一来源是介质（方案不再登记 os_version）：
	// 介质必须已有版本记号（检出或人工补），否则 fail-closed，绝不回落默认值。
	// spec.OSVersion 只为内部兼容保留（Web 层已不再传值），不作任何默认填充。
	osVersion, verr := s.installVersionForMedia(sha12)
	if verr != nil {
		if legacy := strings.TrimSpace(spec.OSVersion); legacy != "" {
			osVersion = legacy
		} else {
			return InstallPlan{}, verr
		}
	}

	// Windows：目标系统 build 的唯一事实源是介质里 install.wim 的 XML 元数据。
	// 菜单标题的 OS_VERSION 优先用检测值（2019/2022）；检不出 build 时沿用介质版本记号。
	osVersionMenu := osVersion
	detectedBuild := 0
	detectedDisplay := ""
	if effectiveOS == "windows" && sha12 != "" {
		if mrow, err := s.ISOMeta(sha12); err == nil && mrow.Build > 0 {
			detectedBuild = int(mrow.Build)
			detectedDisplay = mrow.Display
			if fam := osVersionName(detectedBuild); fam != "" {
				osVersionMenu = fam
			}
		}
	}

	var warnings []string
	var winDrivers winPEDriverSet
	if mediaWarning != "" {
		warnings = append(warnings, mediaWarning)
	}
	if spec.NetmaskFromProfile && spec.AdmissionNetmask != "" && spec.AdmissionNetmask != spec.Netmask {
		warnings = append(warnings, "结构化应答模板的 netmask="+spec.Netmask+" 已用于本次静态网络与内核 ip=，准入目标掩码 "+spec.AdmissionNetmask+" 未采用")
	}
	if effectiveOS == "windows" && sha12 != "" && detectedBuild == 0 {
		warnings = append(warnings, "Windows 介质未检出系统 build（未找到 install.wim 的 XML 元数据，也未能按文件名推断）；菜单标题沿用介质版本，驱动适用性将显示“未判定”")
	}
	// 显式选中未归类介质：不拒（用户显式选择有效），但必须告知无法校验系统一致性。
	if resolvedSHA12 != "" && resolvedOSKey == "" {
		warnings = append(warnings, "所选安装介质未归类（缺少可判定的系统特征），无法校验与目标操作系统的一致性；请人工核对介质版本")
	}
	if dhcpMode != "off" && gateway == "" {
		warnings = append(warnings, "未填网关：当前 DHCP 模式由网络中的 DHCP 服务器下发网关，静态安装请改用 off 模式并显式填写")
	}
	// standalone 的唯一保留地址若近两小时内还租给过另一台 MAC，那台机器可能仍开机
	// 持有该地址：目标机 dracut 会报 Duplicate address 并反复重试，现场表现为
	// 「认领成功但一直装不下去」。这里只告警不拦，把判断依据交给用户。
	if dhcpMode == "standalone" {
		if w := targetIPRecentOccupantWarning(spec.TargetIP, spec.MAC, s.RecentOccupantMACTail); w != "" {
			warnings = append(warnings, w)
		}
	}
	// B7-c：preseed 族在 standalone/proxy 下内核参数固定 ip=dhcp。d-i 的 initrd
	// 会先用 DHCP 把网卡配好，netcfg 见到接口已有配置就整段沿用写进目标系统，
	// preseed 里的 disable_autoconfig / get_ipaddress / get_nameservers 全被短路，
	// 现场表现为「模板明明配了静态 IP，装完还是 DHCP + DHCP 下发的 DNS」。
	// 结构化模板显式声明 static_ip 时改用静态格式，让内核与 preseed 同值。
	imgargsMode := dhcpMode
	imgargsGateway := gateway
	preseedStatic := false
	// 判据用 debianPreseed（EffectiveOS 决定实际渲染 preseed），而不是只看
	// spec.TemplateName：prepare 链路里方案未必带 template 名，但 EffectiveOS=debian
	// 一定走 preseed；Ubuntu 的老 d-i preseed 由 TemplateName 兜住。
	if (debianPreseed || spec.TemplateName == "preseed") && profileBody &&
		(dhcpMode == "standalone" || dhcpMode == "proxy") {
		if pGateway := profileStaticGateway([]byte(answerBody)); pGateway != "" {
			if validIPv4(spec.TargetIP) && validIPv4(pGateway) {
				imgargsMode = "off"
				imgargsGateway = pGateway
				preseedStatic = true
			} else {
				warnings = append(warnings, "模板声明了静态网络，但目标 IP 或网关不是合法 IPv4，内核仍按 DHCP 引导；目标系统会沿用 DHCP 配置而不是模板的静态地址")
			}
		}
	}
	var imgargsNet string
	if preseedStatic {
		// d-i 的 ipconfig 必须显式 :off，否则静态 ip= 之后还会起 DHCP，
		// netcfg 依旧写 DHSP stanza 到目标系统。
		imgargsNet, err = compositeImgargsNetPreseedStatic(spec.TargetIP, imgargsGateway, netmask)
	} else {
		imgargsNet, err = compositeImgargsNet(imgargsMode, spec.TargetIP, imgargsGateway, netmask)
	}
	if err != nil {
		return InstallPlan{}, NewErr(CodeScript)
	}

	// 4'') 安装源 URL：优先 manifest 中 kind=="treeinfo" 的真实落盘项，取其所在
	//     目录作为解开的安装树 URL（http://<next>:<port>/iso/<sha12>/，根下有
	//     .treeinfo 与 install.img），dracut 才能靠 inst.repo/inst.stage2 找到 stage2；
	//     无 treeinfo 时回退整盘 ISO URL（兼容旧 ISO）；两者皆无则 /iso/ 兜底告警。
	installURL, repoReady, srcWarnings := resolveInstallURL(m, cfg.AssetDir, nextStr, cfg.HTTPPort, sha12)
	if ubuntuAutoinstall {
		// Ubuntu casper 只挂整盘 ISO（内核参数 url=），treeinfo 安装树目录是 dracut
		// 的概念，对它无效；不能沿用 resolveInstallURL 的 treeinfo 结果。
		// 缺失整盘 ISO 时给清晰告警并回退 /iso/，绝不静默拼 RHEL 的 inst.repo。
		// 这里必须整体覆盖而非追加：Ubuntu 链路的介质口径只有「整盘 ISO」一种，
		// 沿用 RHEL 的缺介质告警会把「导入麒麟 SP3 ISO」的提示排到最前面。
		installURL, repoReady, srcWarnings = resolveUbuntuInstallURL(m, cfg.AssetDir, nextStr, cfg.HTTPPort, sha12)
	}
	if debianPreseed {
		// Debian d-i 需要的是 apt 安装树目录（dists/ + pool/），不是整盘 ISO 文件。
		// 与 Ubuntu casper 的「整盘 ISO + url=」是两条不同链路，不能复用。
		installURL, repoReady, srcWarnings = resolveDebianInstallURL(m, cfg.AssetDir, nextStr, cfg.HTTPPort, sha12)
		// apt-setup/local0/repository 必须带真实 suite；从解包后的 dists/<suite>/Release
		// 探测，不能用版本号硬拼。缺 suite 仅告警，渲染器按 bookworm 兜底。
		repoSuite = DebianRepoSuite(cfg.AssetDir, sha12)
		if repoReady && repoSuite == "" {
			warnings = append(warnings, "Debian 安装树缺少 dists/<suite>/Release，本地 apt 源无法确定 suite；请重新导入 ISO 或检查签名产物")
		}
	}
	if suseAuto {
		// SUSE 安装器同样需要目录形式的安装源（install=），且目录下必须有 repodata。
		// 整盘 ISO 文件 URL 不能作为 install= 源；缺 repodata 只告警，不伪造仓库。
		installURL, repoReady, srcWarnings = resolveSUSEInstallURL(m, cfg.AssetDir, nextStr, cfg.HTTPPort, sha12)
	}
	if effectiveOS == "windows" {
		// Windows 的安装源是 iso/<sha12>/<win_source_path> 的 WIM，既不是 RHEL 的
		// treeinfo 安装树，也不是整盘 ISO。resolveInstallURL 的结论与告警对本链路
		// 无效：沿用会把「缺少安装介质」这条按麒麟口径写的提示带进 Windows 备料，
		// 于是有介质也报缺介质。这里清空后，就绪判据完全交给下方 WIM 实 stat
		// （repoReady 在 winRel 落盘检查处赋值，缺 WIM 时只报 warningWinInstallWIMMissing）。
		srcWarnings = nil
		repoReady = false
	}
	warnings = append(warnings, srcWarnings...)

	// Ubuntu casper 内存门槛（P0-B 修订，2026-11-21 实测驱动）：
	// Ubuntu 24.04 的 casper（1.498）只接受「整盘 ISO + url=」，下载目标固定在
	// initramfs 的 tmpfs（默认仅占物理内存 50%），故目标机物理内存需 ≥ 2×ISO，
	// 否则会在下载中途报 No space left on device（4 GB 机器装 5.78 GB Desktop ISO
	// 实测在 1770 MB 处失败）。这里只「算清楚 + 明确告知」，不伪造能省内存的路径：
	// squashfs（netboot=url url=…squashfs）与 netboot=http 在 24.04 已被 casper
	// 弃用（manpage 1.498 与上游实测均如此），写成那样只会把失败点前移到 wget。
	installRAMNote := ""
	nfsRepoReady := false
	var ubuntuISOBytesVal, ubuntuRAMReqBytes int64
	if ubuntuAutoinstall {
		installRAMNote = "echo WARNING target RAM requirement unknown - install media not ready"
		if isoBytes, ok := ubuntuISOBytes(m, cfg.AssetDir, sha12); ok {
			const gb = int64(1) << 30
			needGB := (isoBytes*2 + gb - 1) / gb
			ubuntuISOBytesVal, ubuntuRAMReqBytes = isoBytes, needGB*gb
			// 注意：这里的整行会过 validateCompositeValue，`>`、`;`、`$`、引号均被拒，
			// 故用 at least 而不是 ">="。
			installRAMNote = fmt.Sprintf(
				"echo Target RAM must be at least %d GB - casper downloads the ISO into RAM (2x ISO size)",
				needGB)
		}
	}

	kernel, initrd := collectKernelPair(m, cfg.AssetDir, prefer, sha12)
	// Windows 走 wimboot 引导链，不依赖 kernel/initrd 配对（Windows 菜单模板也不引用
	// 这两个变量），因此对 Windows 豁免 T-81 缺失检查；其它 OS 逐字保持原门禁。
	if effectiveOS != "windows" && (kernel == "" || initrd == "") {
		return InstallPlan{}, NewErr(CodeKernelMissing) // T-81
	}
	if effectiveOS == "windows" {
		// 配合 Windows ISO 自动提取链路：boot.wim 由 ISO 提取、BCD/bootmgr 由
		// wimboot 从 WIM 中提取；install.wim >4GiB 取不到时告警走 ImportISO 的
		// Summary，不在这里重复。剩余不确定性在 WinPE 网卡驱动与安装源交付，
		// 如实提示现场验证，不承诺一遍装成。
		warnings = append(warnings, "Windows 装机：boot.wim 由 Windows ISO 自动提取到介质目录、BCD/bootmgr 由 wimboot 从 WIM 中提取；仍需现场验证 WinPE 网卡驱动与 install.wim 安装源交付，本工具不承诺一遍装成")
	}

	// 3) 引导器：至少一个真实落盘且 sha 匹配的 gpl_binary 即可；
	//    其它架构的全 0 占位项不参与、也不因此拒绝。
	loader := collectLoader(m, cfg.AssetDir)
	if loader == "" {
		return InstallPlan{}, NewErr(CodeGPLMissing) // T-77
	}

	// 4) 渲染应答：正文优先（配置模板），空正文才走默认模板 renderTemplate。
	//    新增标量键 http_port / dhcp_mode / install_url 已登记进 templateVarWhitelist；
	//    NETWORK_LINE / INSTALL_URL 两个复合整行占位符由 renderTemplate 内部在
	//    substitute 之前预替换（值由已校验组件拼装），两条路径口径完全一致。
	vars := map[string]string{
		"os_version":  osVersion,
		"target_ip":   spec.TargetIP,
		"hostname":    hostname,
		"next_server": nextStr,
		"netmask":     netmask,
	}
	// 网关留空（仅 DHCP 模式允许）时不写进模板变量：baseTemplateVars 的默认值
	// 会被当成真实网关渲染进静态应答，比缺字段更危险。DHCP 模式下 kickstart 走
	// network --bootproto=dhcp，本就不消费网关。
	if gateway != "" {
		vars["gateway"] = gateway
	}
	for k, v := range spec.TemplateVars {
		if _, allowed := templateVarWhitelist[k]; allowed {
			vars[k] = v
		}
	}
	// 计算值由本文件权威注入，不被 TemplateVars 覆盖。
	vars["http_port"] = strconv.Itoa(cfg.HTTPPort)
	vars["dhcp_mode"] = dhcpMode
	vars["install_url"] = installURL
	// install_dir 是安装源 URL 的目录部分（/iso/<sha12>/ 或 /iso/ 兜底），
	// preseed 的 mirror/http/directory 用它，绝不拿版本号拼假目录。
	vars["install_dir"] = installURLPath(installURL)
	if repoSuite != "" {
		vars["repo_suite"] = repoSuite
	}
	// 目标机 MAC 交给应答渲染器写 %post 回执地址（空值不写回执行）。
	if m := macKey(spec.MAC); m != "" {
		vars["target_mac"] = m
	}
	// Windows 产品密钥：只承载在本次请求（Web 层不写方案、不入库），这里直接注入
	// profile body 的 product_key 字段再渲染。空值或非 windows 完全零影响。
	if spec.WinProductKey != "" && effectiveOS == "windows" {
		if !profileBody {
			// 没有结构化配置模板就没有可注入的 JSON，静默丢弃密钥会造成
			// 「填了 key 却按 INDEX 装」的假绿，直接报模板错误。
			return InstallPlan{}, NewErr(CodeTemplate)
		}
		injected, ierr := withWinProductKey([]byte(answerBody), spec.WinProductKey)
		if ierr != nil {
			return InstallPlan{}, ierr
		}
		answerBody = string(injected)
	}
	var answer, answerUEFI, answerBIOS []byte
	var partCfg profileConfig
	var fwSetting Firmware = FirmwareAuto
	if answerBody != "" {
		// 配置模板正文优先：结构化 profile 走独立渲染器（不动默认模板），
		// 老纯文本 body 走与 renderTemplate 同口径的 substitute(full)。
		body := []byte(answerBody)
		if profileBody { // 与开头的 isProfileAnswerBody 判定同源，避免两处口径分叉
			// 结构化 body 的产物类型由 target_os / answer_format 决定，
			// 与正文渲染共用 profile_answer.go 的同一套解析口径。
			// 默认模板链路（AnswerBody 为空）完全不受影响。
			tplName, ksFlag = profileRenderKind(body)
			if effectiveOS == "windows" {
				// Windows 要按固件出两份应答；DISM 路线下两份内容一致（分区由
				// diskpart 脚本按固件分流），保留双份是为匹配 wimboot 注入名与
				// install.bat 的固件选择。两份都由同一 body 渲染，避免逻辑漂移。
				answerUEFI, err = renderProfileAnswerForFirmware(body, vars, "uefi")
				if err == nil {
					answerBIOS, err = renderProfileAnswerForFirmware(body, vars, "bios")
				}
				answer = answerUEFI
			} else {
				pc, perr := parseProfileConfig(body, vars)
				if perr != nil {
					return InstallPlan{}, perr
				}
				partCfg = pc
				fwSetting = firmwareSetting(pc)
				if fwSetting == FirmwareAuto {
					// P3：auto 必须两端都成功才出双份；任一端 N/X 由该端错误码整体拒绝，
					// 绝不允许“出一份、另一份赌”。
					answerUEFI, err = renderProfileAnswerForFirmware(body, vars, string(FirmwareUEFI))
					if err == nil {
						answerBIOS, err = renderProfileAnswerForFirmware(body, vars, string(FirmwareBIOS))
					}
					answer = answerUEFI
				} else {
					answer, err = renderProfileAnswerForFirmware(body, vars, string(fwSetting))
				}
			}
		} else {
			answer, err = renderAnswerBody(body, vars)
		}
	} else {
		// Windows 路线没有「纯文本默认应答」这条路：默认模板是 Linux kickstart，
		// 塞进 C:\Windows\Panther\unattend.xml 会让 setup 直接报
		// 「无法分析或处理无人参与应答文件」。宁可备料期 fail-closed（报模板错误），
		// 也不要在目标机屏幕上留下一个装不成的半成品。
		if effectiveOS == "windows" {
			return InstallPlan{}, NewErr(CodeTemplate)
		}
		answer, err = renderTemplate(tplName, vars)
	}
	if err != nil {
		return InstallPlan{}, err
	}
	if profileBody && effectiveOS != "windows" {
		warnings = append(warnings, profilePlanWarnings(partCfg)...)
	}
	// 装机完成回执：内置 kickstart 渲染器会自带，但用户自建的纯文本模板与 preseed
	// 链路都没有（回执缺失 → 任务到不了完成态、有资产的机器也不会自动改下次启动）。
	// 这里在落盘前按应答族统一补一次，幂等：产物里已有回执就原样保留。
	if hookKind := installDoneHookKind(effectiveOS, ubuntuAutoinstall, debianPreseed, suseAuto); hookKind != "" {
		answer = ensureInstallDoneHook(answer, hookKind, spec.MAC, installURL)
		if answerUEFI != nil {
			answerUEFI = ensureInstallDoneHook(answerUEFI, hookKind, spec.MAC, installURL)
		}
		if answerBIOS != nil {
			answerBIOS = ensureInstallDoneHook(answerBIOS, hookKind, spec.MAC, installURL)
		}
	}
	// 说明：Windows 的完成点在 WinPE 的 install.bat 尾部（不在应答里），已由
	// renderWindowsInstallBATDrivers 在 wpeutil 之前打回执；其余族（kickstart /
	// preseed / AutoYaST / cloud-init autoinstall）都在上面统一补过。
	// 不写进 plan.Warnings：W4 的既有契约是「有整盘 ISO 时 Warnings 为空」，
	// 这两族本来就恒有 ISO，塞告警会打破契约。
	if effectiveOS == "windows" {
		// 非结构化正文（老纯文本/默认模板）没有固件差异，两份共用同一内容。
		if answerUEFI == nil {
			answerUEFI = answer
		}
		if answerBIOS == nil {
			answerBIOS = answer
		}
		if err := assertNoPlaceholder(answerBIOS); err != nil {
			return InstallPlan{}, NewErr(CodeScript)
		}
	}
	if err := assertNoPlaceholder(answer); err != nil {
		return InstallPlan{}, NewErr(CodeScript)
	}
	if answerUEFI != nil {
		if err := assertNoPlaceholder(answerUEFI); err != nil {
			return InstallPlan{}, NewErr(CodeScript)
		}
	}
	if answerBIOS != nil {
		if err := assertNoPlaceholder(answerBIOS); err != nil {
			return InstallPlan{}, NewErr(CodeScript)
		}
	}
	// 桌面模式的依赖提示必须在这里给：判据直接看产物里的 packages 段，
	// 比再解析一遍 profile body 更贴近实际下发内容。
	// 背景：server ISO 的 pool 只含 server 包，ubuntu-desktop 及其依赖树不在
	// 其中，桌面安装必须能访问 apt 镜像；离线环境（如 host-only 实验网）会在
	// curtin 的 apt 阶段失败，而现场看到的只是「装完少了一批包」。
	if strings.Contains(string(answer), "    - ubuntu-desktop\n") {
		warnings = append(warnings, "桌面模式：ubuntu-desktop 及其依赖不在安装介质的本地 pool 内，目标机需可达 apt 镜像；离线环境请改用 desktop=none 并在装完后自行补装")
	}
	if strings.Contains(string(answer), "tasksel/first multiselect standard, desktop") {
		warnings = append(warnings, "Debian 桌面模式：task-desktop 及其依赖不在 netinst 的本地 pool 内，目标机需可达 apt 镜像；离线环境请改用 desktop=none 并在装完后自行补装")
	}
	// F-04：本次 target_ip/hostname 覆盖模板 static_ip/hostname 时，显式写出覆盖关系。
	if profileBody {
		if note := profileOverrideNote([]byte(answerBody), vars); note != "" {
			warnings = append(warnings, note)
		}
		// v4 C4：跨 OS 专属字段被忽略（windows 夹带 Linux 专属字段 / Linux 夹带 win_*）：
		// 不报错、不进产物；记一条可查诊断日志（含被忽略字段名），并累加脱敏诊断计数。
		if ignored := profileIgnoredFields([]byte(answerBody), vars); len(ignored) > 0 {
			if s.diag != nil {
				s.diag.Inc(DiagProfileFieldIgnored)
			}
			slog.Info("profile cross-os field ignored",
				"action", "profile_field_ignored",
				"target_os", effectiveOS,
				"fields", strings.Join(ignored, ","))
		}
	}
	ext := templateExt[tplName]

	// 自定义 ipxe 正文的语义防错配（fail-closed）：占位符全部合法不代表菜单适用于
	// 本次要装的 OS。RHEL dracut 菜单拿去装 Ubuntu、Windows wimboot 菜单装麒麟，
	// 都会在 PXE 启动后才暴露；在落盘前按归一后的目标 OS 比对，不一致即 T-78。
	// 只在「正文 + 目标 OS」同时非空时启用：老表单 / 未声明目标 OS 的纯文本正文
	// 保持既有行为零回归；别名（windows/kylin/ubuntu/centos-rhel/uos）原样比较。
	if spec.IpxeBody != "" && spec.IpxeTargetOS != "" {
		normOS := func(v string) string {
			return strings.ToLower(strings.ReplaceAll(v, " ", ""))
		}
		if normOS(spec.IpxeTargetOS) != normOS(effectiveOS) {
			return InstallPlan{}, NewErr(CodeScript)
		}
	}

	// 6) 菜单正文：substitute 注入白名单值，再断言无残留占位符。
	// 产物按 MAC 命名（per-MAC）：多台并发装机时每台各有自己的 menu/answer/chain，
	// 谁也不会覆写谁；取消/删除某一台时也能按 MAC 精确回收产物。无 MAC 的预览
	///演练降级为按「OS+IP」哈希命名。
	stem := shortHash(effectiveOS + "|" + osVersion + "|" + spec.TargetIP)
	if macHex != "" {
		stem = macHex
	}
	// P3：只有结构化 body 的非 Windows 族需要按固件分两份答案/菜单；
	// Windows 沿用 boot/unattend-*.xml + install.bat 现场探测，文件名不变。
	dualFirmware := profileBody && effectiveOS != "windows" && fwSetting == FirmwareAuto
	answerName := "answer/" + stem + "." + ext
	menuName := "menu/" + stem + ".ipxe.cfg"
	answerBIOSName, answerUEFIName := answerName, answerName
	menuBIOSName, menuUEFIName := menuName, menuName
	if dualFirmware {
		answerBIOSName = "answer/" + stem + ".bios." + ext
		answerUEFIName = "answer/" + stem + ".uefi." + ext
		menuBIOSName = "menu/" + stem + ".bios.ipxe.cfg"
		menuUEFIName = "menu/" + stem + ".uefi.ipxe.cfg"
		// Plan 的主名字取 UEFI 端（历史默认），BIOS 端由 chain 的 ${platform} 分支取用。
		answerName = answerUEFIName
		menuName = menuUEFIName
	}
	chainName := "boot/boot.ipxe"
	// 非 profile 的 preseed 模板沿用原 ksFlag；profile 分支已在上方按 body 设置。
	if tplName == "preseed" {
		ksFlag = "preseed/url"
	}

	// Ubuntu casper/cloud-init 引导与 RHEL dracut 不同，故独立菜单模板：
	// casper 不认 inst.repo/inst.stage2，cloud-init NoCloud(net) 只按固定文件名
	// user-data / meta-data 读取；应答从单文件改为 answer/<stem>/ 目录，
	// 整盘 ISO URL 交给内核的 url=。非 Ubuntu 分支逐字保持 RHEL 原链路。
	menuTplName := "install_menu.txt"
	// RHEL6 世代（Oracle Linux 6 / CentOS 6 / RHEL 6）的 anaconda 13 只认
	// repo=/stage2=/ks=，不认 RHEL7+ 的 inst.repo/inst.stage2/inst.ks；
	// 用同一份菜单会得到「内核参数全被忽略、loader 找不到 stage2」的死局。
	noSourceStrip := " inst.repo=@@INSTALL_URL@@ inst.stage2=@@INSTALL_URL@@"
	rhel6 := effectiveOS == "centos-rhel" && strings.HasPrefix(osVersion, "6")
	// Ubuntu preseed 是 d-i 链路，与 casper/cloud-init 的 autoinstall 互不兼容：
	// 内核参数（auto=true priority=critical preseed/url=）与安装源定位方式都不同，
	// 套用 RHEL dracut 菜单只能得到「参数被忽略、装到一半退回交互」的结果。
	ubuntuPreseed := effectiveOS == "ubuntu" && tplName == "preseed"
	if rhel6 {
		menuTplName = "install_menu_rhel6.txt"
		noSourceStrip = " repo=@@INSTALL_URL@@ stage2=@@INSTALL_URL@@images/install.img"
		// anaconda 13 只认 `ks=`（`inst.ks=` 是 RHEL7 起才加的别名）。
		if ksFlag == "inst.ks" {
			ksFlag = "ks"
		}
		// 真机核实：anaconda 13.21.263 不识别 `autopart --nolvm`（解析 kickstart 时
		// 直接报错停机）。el6 的 auto_plain 已在渲染层改为显式标准分区，
		// 不再使用 autopart，也不再需要 LVM 降级告警。
	}
	metaDataName := ""
	var metaData []byte
	metaDataNameBIOS := ""
	var metaDataBIOS []byte
	cloudInitDir := ""
	cloudInitDirBIOS := ""
	wimPath := ""
	// Windows 专有产物：install.bat 里的下载地址/字节数、双固件分区脚本。
	var (
		wimRel                     string
		wimBytes                   int64
		diskpartUEFI, diskpartBIOS []byte
		installBAT                 []byte
	)
	if effectiveOS == "windows" {
		// Windows 装机走 wimboot，内核/安装源语义与 RHEL dracut、Ubuntu casper 均不同，
		// 独立菜单模板；该模板不引用 KERNEL/INITRD/INSTALL_URL/ANSWER/KS_FLAG，
		// 只从 @@WIM_PATH@@ 取 boot.wim 的相对路径（与 BASE_URL 拼成完整 URL）。
		menuTplName = "install_menu_windows.txt"
		// @@WIM_PATH@@ 是相对 HTTP 根的路径 iso/<sha12>/sources/boot.wim，
		// 不含 http:// 前缀与端口（BASE_URL 已提供前缀），只含 [a-z0-9/.-]，
		// 经 substitute 的 ipxeSafe 校验；与 INSTALL_URL（复合整行通道）互不相干。
		// 两者都拿不到时留空，由 substitute 自然 fail-closed（T-78），绝不静默写死。
		wimPath = deriveWIMPath(sha12, kernel)
		// 先解析 profile：下载源相对路径、选卷方式/序号都来自表单字段。
		partCfg = profileConfig{TargetOS: "windows"}
		if profileBody {
			pc, perr := parseProfileConfig([]byte(answerBody), vars)
			if perr != nil {
				return InstallPlan{}, perr
			}
			partCfg = pc
			fwSetting = firmwareSetting(pc)
			warnings = append(warnings, profilePlanWarnings(pc)...)
			// 语言/键盘未显式给出时，应答里不会有 International-Core 段，首启必弹
			// OOBE 语言页（2026-12-05 整机实测），下发前先说清楚。
			if strings.TrimSpace(pc.Locale) == "" {
				warnings = append(warnings, warningWinLocaleMissing)
			}
		}
		// Windows 装机必须带产品密钥（T-141）：发布版 install.wim 不带密钥时首启
		// OOBE 必定停在「现在该输入产品密钥了」，而硬跳过该页会把系统留在半 OOBE
		// （2026-12-03 整机实测：能设口令但登不进桌面）；应答文件里写 ProductKey 又会被
		// Server 2019 判为应答无效（0x80220006）。唯一可用通道是 install.bat 的
		// dism /Set-ProductKey，故密钥缺失必须在备料阶段拒绝，不能流到现场。
		if strings.TrimSpace(partCfg.WinProductKey) == "" {
			return InstallPlan{}, NewErr(CodeWinProductKeyMissing)
		}
		// 安装源：介质目录内相对 WIM 路径（win_source_path），空回退 sources/install.wim；
		// WinPE 侧走 HTTP 下载到目标盘（不进内存盘，避免 8 GB 目标机 OOM）。这里必须
		// stat 到真实文件并拿到字节数：拿不到就是安装源没就绪，现场只会停在下载步骤。
		wimRel = windowsInstallWIMRel(sha12, partCfg.WinSourcePath)
		// sha 非法（未显式声明）时从 boot.wim 的已解析路径反推同一 sha 目录，
		// 与 WIM_PATH 严格同源（kernel 推导路径由 deriveWIMPath 负责）；
		// 两者皆空则留空，菜单 substitute 自然 fail-closed（T-78）。
		if wimRel == "" {
			if prefix, ok := strings.CutSuffix(wimPath, "/sources/boot.wim"); ok && prefix != "" {
				rel := partCfg.WinSourcePath
				if rel == "" {
					rel = winDefaultSourceRel
				}
				wimRel = prefix + "/" + rel
			}
		}
		if wimRel != "" {
			// 安装源未落盘不阻断备料（否则无法在无 ISO 的环境做菜单演练），
			// 但要明确告警：现场一定卡在 install.bat 的下载步骤，且保留 WinPE。
			if fi, statErr := os.Stat(filepath.Join(cfg.AssetDir, filepath.FromSlash(wimRel))); statErr == nil && fi.Size() > 0 {
				wimBytes = fi.Size()
				// Windows 的「安装源就绪」就是这份 WIM 真实落盘且非空；上面已清掉
				// RHEL 口径的 repoReady，这里重新给出本链路的权威结论。
				repoReady = true
			} else {
				warnings = append(warnings, warningWinInstallWIMMissing)
			}
		}
		// index 模式索引范围校验：清单可用且越界 → T-107；拿不到卷清单（未提取/
		// 未解析）返回 nil，降级由 WinPE 兜底。name 模式不在此校验（按名称匹配）。
		if partCfg.WinImageMode != "name" {
			if ierr := ValidateWIMIndex(sha12, partCfg.WinImageKey); ierr != nil {
				return InstallPlan{}, ierr
			}
		}
		// 分区脚本与应答一样按固件出两套。install.bat 只按「计划固件」选一套
		// （见 windows_install.go：WinPE 里没有可靠的运行期固件判据），所以只有计划
		// 那一侧的几何必须可构建；另一侧照样落盘（换固件重下时可直接复用），若该组合
		// 在能力表里未实现（如 Windows custom+BIOS 是 N / T-131），就写一个空脚本占位，
		// 它既不进菜单 initrd 也不会被执行。
		fwPlan := planFirmware(partCfg)
		if _, err := BuildPartitionPlan(partCfg, FamilyWindows, fwPlan); err != nil {
			return InstallPlan{}, err
		}
		diskpartUEFI = renderWindowsDiskpart(partCfg, "uefi")
		diskpartBIOS = renderWindowsDiskpart(partCfg, "bios")
		if len(diskpartUEFI) == 0 || len(diskpartBIOS) == 0 {
			other := "bios"
			if fwPlan == FirmwareBIOS {
				other = "uefi"
			}
			warnings = append(warnings, fmt.Sprintf(
				"Windows 装机：%s 固件的分区脚本在当前组合下未实现（能力表 N），已铺空脚本占位；install.bat 按计划固件 %s 执行", other, fwPlan))
			if len(diskpartUEFI) == 0 {
				diskpartUEFI = windowsDiskpartStub
			}
			if len(diskpartBIOS) == 0 {
				diskpartBIOS = windowsDiskpartStub
			}
		}
	} else if ubuntuAutoinstall {
		menuTplName = "install_menu_ubuntu.txt"
		cloudInitDir = "answer/" + stem
		if dualFirmware {
			cloudInitDir = "answer/" + stem + ".uefi"
			cloudInitDirBIOS = "answer/" + stem + ".bios"
		}
		answerName = cloudInitDir + "/user-data" // 兼容：Web 层仍从 AnswerName 显示/取 URL
		metaDataName = cloudInitDir + "/meta-data"
		// hostname 已过 ipxeSafe（无空格/换行/引号），stem 是确定性 hex，
		// 这两行均为合法 YAML 标量，cloud-init meta-data 必需。
		metaData = []byte("instance-id: oob-m1-" + stem + "\nlocal-hostname: " + hostname + "\n")
		if dualFirmware {
			answerBIOSName = cloudInitDirBIOS + "/user-data"
			answerUEFIName = cloudInitDir + "/user-data"
			metaDataNameBIOS = cloudInitDirBIOS + "/meta-data"
			metaDataBIOS = metaData
		}
	} else if ubuntuPreseed {
		// d-i 单文件答案，路径固定 answer/<stem>.cfg；不需要 meta-data 目录。
		menuTplName = "install_menu_preseed.txt"
	} else if debianPreseed {
		// Debian 与 Ubuntu 的 d-i 内核参数一致（auto=true priority=critical +
		// preseed/url=），但菜单标题与安装源说明按 Debian 单独出，避免现场误认为
		// 在装 Ubuntu。两者应答文件扩展名同为 .seed。
		menuTplName = "install_menu_debian.txt"
	} else if suseAuto {
		// SUSE 的 AutoYaST 链路只认 autoyast= + install=，不认 inst.ks / inst.repo /
		// preseed/url；内核文件名通常是 linux / initrd，菜单单独写死这两个名字。
		menuTplName = "install_menu_suse.txt"
	}
	// 自定义 ipxe 正文优先：非空时直接用方案正文替换内置菜单；否则（含所有老链路）
	// 仍按 effectiveOS 选内置模板。上方的 windows/ubuntu 副作用（cloudInitDir /
	// answerName / metaData）已按 effectiveOS 执行完毕，不因自定义正文而跳过。
	// 两条路径共用下方 applyCompositePlaceholders → substitute → assertNoPlaceholder
	// 同一套 fail-closed 注入与校验，自定义正文绝不拥有旁路特权。
	menuTpl := spec.IpxeBody
	if menuTpl == "" {
		var ok bool
		menuTpl, ok = templateText(menuTplName)
		if !ok {
			return InstallPlan{}, NewErr(CodeScript)
		}
	}
	// IMGARGS_NET 是「整段」（含空格/等号，模板字面量语法），复用 templates.go 的
	// applyCompositePlaceholders 在 substitute 之前由已校验组件拼装注入；
	// standalone/proxy → ip=dhcp，off/空 → ip=<ip> gw=<gw>。
	// dracut 阶段必须靠内核命令行的 inst.repo/inst.stage2 定位 ISO 内 stage2，
	// 否则报 /dev/root does not exist 进 emergency mode。仅当 manifest 登记了
	// 真实安装源（treeinfo 安装树目录或整盘 ISO，repoReady=true）才注入；
	// 值与 kickstart 的 url --url= 同源。无安装源时整段移除，避免 inst.repo
	// 指向 /iso/ 目录反而使 dracut 挂载失败。
	// Ubuntu 模板没有 IMGARGS_NET 占位符（固定字面量 ip=dhcp），此键为 no-op。
	compositeVals := map[string]string{"IMGARGS_NET": imgargsNet}
	// Ubuntu 模板的「内存门槛」整行提示（仅 ubuntuAutoinstall 时非空；其余模板
	// 不含该占位符，不设置即 no-op）。值只含字母数字/空格/等号/连字符，必过
	// validateCompositeValue。
	if installRAMNote != "" {
		compositeVals["INSTALL_RAM_NOTE"] = installRAMNote
	}
	// 菜单里进入安装分支前先打印「安装源是否就绪」，避免缺介质时用户点下去
	// 才发现内核 404。两段文案都是固定字面量（不含 ; ' " $ 等注入元字符）。
	if repoReady || ubuntuAutoinstall {
		compositeVals["INSTALL_SOURCE_NOTE"] = "echo Install source ready - this will erase the target disk"
	} else {
		compositeVals["INSTALL_SOURCE_NOTE"] = "echo WARNING install media not ready - installation will fail"
	}
	// casper 的安装源参数整段（Ubuntu 模板用 @@INSTALL_SOURCE_ARGS@@）：
	// 仓库已就绪 → netboot=nfs（只读 NFS 挂载 squashfs，不再下载整盘 ISO，
	// 内存需求从 2×ISO 降到 ~2 GB）；仓库未就绪 → 回退 netboot=url 整盘下载。
	if ubuntuAutoinstall {
		srcArgs := "url=" + installURL
		if repo, ok := CasperRepoReady(cfg.AssetDir, sha12); ok {
			srcArgs = CasperNFSArgs(nextStr, repo.SHA12, cfg.NFSPort)
			// 默认内核参数随菜单一起下发（原先只能靠 OOB_PXE_EXTRA_CMDLINE 手工
			// 追加，运维很容易漏掉而装不完，见 nfsrepo.go 的 casperNFSMaskArgs）。
			srcArgs += " " + casperNFSMaskArgs
			nfsRepoReady = true
			// 桌面版介质走 NFS 必然装不完（图形安装器在 NFS rootfs 上停住）。
			// 允许选，但点击当次就把话说死，避免用户盯半小时屏幕才发现。
			if desktopISOOnNFS(cfg.AssetDir, repo.SHA12, firstISOImageName(m, cfg.AssetDir, sha12)) {
				warnings = append(warnings, warningDesktopISOOnNFS)
			}
			// 介质根的 autoinstall.yaml 必须与本次下发内容同步：它的优先级高于
			// ds=nocloud-net，历史残留会静默盖掉动态答案。写失败不阻断计划，
			// HTTP 的 user-data 通道仍然可用。
			if err := writeRepoAutoinstall(cfg.AssetDir, repo.SHA12, answer); err != nil {
				fmt.Fprintf(os.Stderr, "repo autoinstall sync failed sha12=%s err=%v\n", repo.SHA12, err)
			}
			compositeVals["INSTALL_SOURCE_NOTE"] = "echo Install source served over NFS - this will erase the target disk"
			compositeVals["INSTALL_RAM_NOTE"] = "echo Install source streamed over NFS - no full ISO download, 2 GB RAM is enough"
		}
		compositeVals["INSTALL_SOURCE_ARGS"] = srcArgs
	}
	if os.Getenv("OOB_PXE_KERNEL_DEBUG") == "1" {
		// 排障开关：把内核 printk 全量打到 console，initramfs 阶段才能看到
		// NFS 客户端自己的报错（默认 loglevel 会把它们压住）。
		compositeVals["INSTALL_SOURCE_ARGS"] += " ignore_loglevel"
	}
	if extra := strings.TrimSpace(os.Getenv("OOB_PXE_EXTRA_CMDLINE")); extra != "" {
		// 运维注入口：真实机房里常需要追加 iommu=、console=、systemd.mask= 等
		// 内核参数。只允许单行、不含引号和换行的纯参数串，避免注入 iPXE 语法。
		if !strings.ContainsAny(extra, "\r\n\"'`;$\\{}|<>%&") {
			compositeVals["INSTALL_SOURCE_ARGS"] += " " + extra
		}
	}
	if repoReady || ubuntuAutoinstall || suseAuto {
		// Ubuntu 即使缺 ISO（/iso/ 兜底）也必须注入 INSTALL_URL，
		// 否则模板残留占位符；SUSE 同样必须注入 install= 的目录 URL（缺仓库时
		// 只告警，不留下未替换占位符）。validInstallURL 仍要求带端口，绝不注入非法值。
		compositeVals["INSTALL_URL"] = installURL
	} else {
		// 仅 RHEL 菜单：无安装源时整段移除 inst.repo/inst.stage2（RHEL6 模板为
		// repo=/stage2=）；Ubuntu 模板没有该串（且其分支不进 else），零影响。
		menuTpl = strings.ReplaceAll(menuTpl, noSourceStrip, "")
	}
	menuTpl, err = applyCompositePlaceholders(menuTpl, compositeVals)
	if err != nil {
		return InstallPlan{}, NewErr(CodeScript)
	}
	// 菜单默认项：模板统一写 choose --default local（本盘启动，避免通用菜单误装），
	// 但本次一键装机已经登记了目标 MAC（等于用户在下发时确认了「擦本机盘」），
	// 就把默认项切到本模板自己的安装项，现场上电即无人值守进入安装，不必掐 30 秒
	// 窗口手选。两条值都是模板里已存在的 item 名，不会指向不存在的项。
	if macColon != "" {
		installItem := "linux_install"
		if effectiveOS == "windows" {
			installItem = "win_install"
		}
		menuTpl = strings.Replace(menuTpl,
			"choose --default local", "choose --default "+installItem, 1)
	}
	// DHCP 场景（TargetIP 为空）菜单标签不写静态地址：占位符回退展示 "dhcp"，
	// 避免 substitute 对空值 fail-closed（T-78）；off/静态模式下二者必为合法 IPv4，
	// 走既有 fail-closed 口径不变。
	targetIPVal := spec.TargetIP
	if targetIPVal == "" {
		targetIPVal = "dhcp"
	}
	gatewayVal := gateway
	if gatewayVal == "" {
		gatewayVal = "dhcp"
	}
	substVals := map[string]string{
		"OS_TYPE":    effectiveOS,
		"OS_VERSION": osVersionMenu,
		"BASE_URL":   baseURL,
		"KERNEL":     kernel,
		"INITRD":     initrd,
		"ANSWER":     answerName,
		"TARGET_IP":  targetIPVal, // 保留登记（模板内已无该占位符；值仍经 substitute 校验）
		"GATEWAY":    gatewayVal,  // 保留登记（同上）
		"KS_FLAG":    ksFlag,      // Ubuntu 模板无该占位符，保留键仅为兼容 substitute 调用
	}
	// Debian d-i 菜单的内核行固定 locale=en_US.UTF-8（决策 D，缺陷 B7-d）：
	// 本次引导用 netboot 的 initrd-netboot.gz，localechooser 只带 en 语言数据，
	// 非 en 的 locale（含 preseed 的 debian-installer/locale）一律被判
	// unsupported 丢弃并弹「Select a language」，BIOS 文本前端必现。实测把
	// profile 的 locale 抄进 kernel 行（并补 initrd=initrd.img）无效：syslog 仍是
	// "Preseeded locale ignored: unsupported language"。故引导层固定 en 保证零交互，
	// 目标系统语言仍由 preseed 按模板写入 /etc/default/locale，两者解耦。
	if debianPreseed {
		substVals["LOCALE"] = "en_US.UTF-8"
	}
	if effectiveOS == "windows" {
		// Windows 最小 wimboot 菜单的 boot.wim 相对路径（见 deriveWIMPath）。
		// 空串也照常登记：substitute 遇空值直接 fail-closed（T-78），
		// 绝不静默回退到写死的 boot/ 自备路径。
		substVals["WIM_PATH"] = wimPath
		// 菜单只注入计划固件那一份应答/分区脚本（@@BOOT_FW@@）：固件不再现场探测，
		// 两份都列进 initrd 会让 WinPE 多抓一份永不使用的文件。
		substVals["BOOT_FW"] = string(planFirmware(partCfg))
		// WinPE 驱动包：<assetDir>/drivers/win/x64 下存在含 .inf 的包就注入，
		// 不存在时 winDrivers 为空，install.bat 与菜单与现状逐字节一致（零回归）。
		// 方案级勾选非空时只收勾中的包（64 MB 上限按选中集合算）；空 = 全量。
		if skip, why := winDriverInjectSkip(spec.WinDriversMode, spec.WinDrivers); skip {
			if why != "" {
				warnings = append(warnings, why)
			}
		} else if set, derr := collectWinPEDriversSelected(cfg.AssetDir, spec.WinDrivers); derr != nil {
			warnings = append(warnings, "读取 WinPE 驱动目录失败，本次不注入驱动")
		} else {
			winDrivers = set
			if len(set.Unknown) > 0 {
				warnings = append(warnings, "方案勾选的驱动包在驱动库中不存在，已忽略："+strings.Join(set.Unknown, ", "))
			}
			warnings = append(warnings, set.Warnings...)
			if !set.Empty() {
				warnings = append(warnings, fmt.Sprintf(
					"Windows 装机：已注入 %d 个 WinPE 驱动文件（源 %s），install.bat 先 drvload 再装机，装后同时注入目标系统",
					len(set.Files), winPEDriverRelDir))
				// 注入摘要：每个包对本次目标 build 的适用判定（✓ 精确 / △ 泛段 / ✗ 不适用 / 灰 未判定），
				// 只用于告知，不改变注入行为（全量注入仍由 PnP 按硬件 ID 匹配）。
				if parts, serr := s.winDriverInjectSummary(detectedBuild, detectedDisplay, spec.WinDrivers); serr == nil && parts != "" {
					warnings = append(warnings, parts)
				}
			}
		}
		// install.bat 内的下载地址写到菜单同一前缀下，WinPE 侧不必再拼端口。
		// 地址不含用户输入，只含 nextStr（已校验 IP）+ 端口 + sha12 + 固定文件名。
		// name 模式先尝试在服务端换成确定的镜像索引（见 winImageIndexByName）：
		// 卷清单来自 WIM XML 的 <NAME>，WinPE 内 dism 的 Name 行是本地化
		// DISPLAYNAME，两者字符串不同源，现场按名字匹配必然 0 命中。
		winImageMode, winImageKey := partCfg.WinImageMode, partCfg.WinImageKey
		if winImageMode == "name" && winImageKey != "" {
			idx, found, resolved := winImageIndexByName(sha12, winImageKey)
			if found {
				winImageMode, winImageKey = "index", strconv.Itoa(idx)
			} else if resolved {
				warnings = append(warnings, "Windows 装机：所选镜像名未在介质卷清单中唯一命中，回退到 WinPE 内按名字解析；dism 显示的 Name 与清单口径不同，可能装机失败，请核对模板的镜像版本")
			}
		}
		installBAT = renderWindowsInstallBATDrivers(baseURL+wimRel, wimBytes,
			winImageMode, winImageKey, winDrivers.Files, spec.MAC, baseURL,
			partCfg.WinProductKey, partCfg.Firmware)
	}
	if ubuntuAutoinstall {
		// stem = shortHash，纯 12 位 hex，必过 ipxeSafe。
		substVals["STEM"] = stem
	}
	var menu, menuBIOS, menuUEFI string
	if dualFirmware {
		buildMenu := func(answer, cloudStem string) (string, error) {
			vals := make(map[string]string, len(substVals))
			for k, v := range substVals {
				vals[k] = v
			}
			vals["ANSWER"] = answer
			if ubuntuAutoinstall {
				vals["STEM"] = cloudStem
			}
			out, serr := substitute(menuTpl, vals)
			if serr != nil {
				return "", NewErr(CodeScript)
			}
			if perr := assertNoPlaceholder([]byte(out)); perr != nil {
				return "", NewErr(CodeScript)
			}
			return out, nil
		}
		menuUEFI, err = buildMenu(answerUEFIName, stem+".uefi")
		if err == nil {
			menuBIOS, err = buildMenu(answerBIOSName, stem+".bios")
		}
		menu = menuUEFI
	} else {
		menu, err = substitute(menuTpl, substVals)
	}
	if err != nil {
		return InstallPlan{}, NewErr(CodeScript)
	}
	if effectiveOS == "windows" && !winDrivers.Empty() {
		// wimboot 的额外 initrd 是「URL + WinPE 内的扁平目标名」，只能静态列在菜单里，
		// 所以驱动注入不靠模板占位符（多行值过不了 ipxeSafe 校验），而是在替换完成的
		// 菜单文本里插入 initrd 行：位置固定在 imgargs 之前。
		var drvLines strings.Builder
		for _, f := range winDrivers.Files {
			// 文件名在收包阶段只允许白名单扩展名，但仍守住 ipxe 安全字符集。
			if !ipxeSafe(f.Name) {
				return InstallPlan{}, NewErr(CodeScript)
			}
			drvLines.WriteString("initrd " + baseURL + "boot/oobdrv/" + f.Name + " " + f.Name + "\n")
		}
		menu = strings.Replace(menu, "imgargs wimboot quiet",
			drvLines.String()+"imgargs wimboot quiet", 1)
	}
	if err := assertNoPlaceholder([]byte(menu)); err != nil {
		return InstallPlan{}, NewErr(CodeScript)
	}

	// RHEL6 世代（OL6/CentOS6）UEFI：内核无 EFI stub，iPXE 无法直接 boot，DVD 自身
	// 也没有 EFI 引导项。唯一实测可行的路线是「自造 El Torito EFI 引导光盘」：
	// 固件从 CD 取 DVD 自带的 grub.efi，grub 再从光盘读 conf 与内核，之后全走 HTTP。
	// 这里按目标机口令/端口现场生成（强制 ks、repo、stage2 都指向本服务端），
	// 供 BMC 虚拟媒体挂载。生成失败不阻断 BIOS 链路，只记告警。
	efiISOName := ""
	var efiISO []byte
	if rhel6 && repoReady && sha12 != "" {
		kernelArgs := fmt.Sprintf("repo=%s stage2=%simages/install.img ks=%s%s %s",
			installURL, installURL, baseURL, answerName, imgargsNet)
		if data, berr := s.buildRHEL6EFIBootISOFor(cfg.AssetDir, kernel, initrd,
			firstISOImageName(m, cfg.AssetDir, sha12),
			"Oracle Linux 6", kernelArgs); berr == nil {
			efiISO = data
			efiISOName = "answer/" + stem + "-efi.iso"
		} else {
			warnings = append(warnings, "未能生成 RHEL6 UEFI 引导光盘（该固件下需改用 BIOS 或手工介质）")
			fmt.Fprintf(os.Stderr, "rhel6 efi boot iso skipped: %v\n", berr)
		}
	}

	// 6) 依次写产物并登记真实 SHA256（顺序即 Registered 顺序）。
	// 自研纯文本脚本（不是 GPL 二进制）：落在已有 /boot/ 前缀，HTTP 直接可服务。
	fwMismatchName := ""
	if profileBody && fwSetting != FirmwareAuto {
		// 通用名：认领补登会用同一份 chain 正文重建，文件名不能嵌 MAC，
		// 否则「空 MAC 备料 → 认领回调」的 chain 与直接登记不逐字节一致。
		fwMismatchName = "boot/fw-mismatch.ipxe"
	}
	chain := buildInstallChain(baseURL, menuName, menuBIOSName, menuUEFIName,
		dualFirmware, fwSetting, fwMismatchName)
	type installArtifact struct {
		name string
		data []byte
		kind string
	}
	var writes []installArtifact
	if dualFirmware {
		writes = append(writes,
			installArtifact{answerUEFIName, answerUEFI, "answer"},
			installArtifact{answerBIOSName, answerBIOS, "answer"},
		)
	} else {
		writes = append(writes, installArtifact{answerName, answer, "answer"})
	}
	if ubuntuAutoinstall {
		// cloud-init datasource 需要同目录下两个固定文件名，缺一不可。
		writes = append(writes, installArtifact{metaDataName, metaData, "answer"})
		if dualFirmware {
			writes = append(writes, installArtifact{metaDataNameBIOS, metaDataBIOS, "answer"})
		}
	}
	if effectiveOS == "windows" {
		// wimboot 把 boot/ 下这几个自研脚本注入 WinPE，winpeshl.ini 触发
		// install.bat：探测固件 → 选对应应答/分区脚本 → 下载 install.wim →
		// diskpart 分区 → setup。文件名固定（winpeshl.ini 的查找与 BAT 内部
		// 引用都依赖固定名），内容是本次下发的确定性渲染结果，覆写幂等安全。
		writes = append(writes,
			installArtifact{"boot/unattend-uefi.xml", answerUEFI, "answer"},
			installArtifact{"boot/unattend-bios.xml", answerBIOS, "answer"},
			installArtifact{"boot/diskpart-uefi.txt", diskpartUEFI, "script"},
			installArtifact{"boot/diskpart-bios.txt", diskpartBIOS, "script"},
			installArtifact{"boot/winpeshl.ini", []byte(winpeshlINIContent), "script"},
			installArtifact{"boot/install.bat", installBAT, "script"},
		)
		// WinPE 驱动包：扁平落到 boot/oobdrv/，菜单的额外 initrd 与 install.bat 的
		// drvload/dism 都按同一组文件名引用。包重名整包已在收集阶段剔除。
		for _, f := range winDrivers.Files {
			writes = append(writes, installArtifact{"boot/oobdrv/" + f.Name, f.Data, "script"})
		}
		// WinPE 2012 R2 无 PowerShell、无 certutil：把产品自身二进制作为下载器
		// 注入 WinPE（纯 Go 静态单二进制，无外部依赖），用 fetch 子命令拉
		// install.wim 到目标本地盘。内容来自当前进程可执行文件，随版本一起更新。
		selfExe, exeErr := os.Executable()
		if exeErr != nil {
			return InstallPlan{}, NewErr(CodeScript)
		}
		fetchBin, readErr := os.ReadFile(selfExe)
		if readErr != nil || len(fetchBin) == 0 {
			return InstallPlan{}, NewErr(CodeScript)
		}
		writes = append(writes, installArtifact{"boot/" + winFetchExeName, fetchBin, "script"})
	}
	if dualFirmware {
		writes = append(writes,
			installArtifact{menuUEFIName, []byte(menuUEFI), "menu"},
			installArtifact{menuBIOSName, []byte(menuBIOS), "menu"},
		)
	} else {
		writes = append(writes, installArtifact{menuName, []byte(menu), "menu"})
	}
	if fwMismatchName != "" {
		writes = append(writes, installArtifact{fwMismatchName, []byte(firmwareMismatchScriptContent), "script"})
	}
	writes = append(writes,
		installArtifact{chainName, []byte(chain), "script"},
	)
	if len(efiISO) > 0 {
		writes = append(writes, installArtifact{efiISOName, efiISO, "efi-boot-iso"})
	}
	if preseedStatic {
		// B7-c：答案里的 d-i preseed/run 指向这个固定名脚本，内容与本次方案无关
		// （只做 kill-all-dhcp + netcfg），但必须随本次发布登记，否则数据面按
		// manifest 精确名分发时 404 —— 安装器会卡在取不到 preseed/run 的那一步。
		writes = append(writes, installArtifact{preseedNetcfgRerunName, preseedNetcfgRerunScript, "script"})
	}
	// 该机专用 chain：内容与 boot/boot.ipxe 相同，但文件名带 MAC，DHCP 二阶段据此
	// 把每台机器指向自己的菜单 —— 两台机器先后备料不再互相覆写（旧行为是全局唯一
	// boot/boot.ipxe，后一次备料必然顶掉前一次）。
	macChainName := ""
	if macHex != "" {
		macChainName = "boot/" + macHex + ".ipxe"
		// 同一次发布里带上 local chain：专用 chain 被取走（Consumed）后，
		// DHCP 改下发它，把已装完的机器引回硬盘而不是二次擦盘。
		// 必须随本次发布一起登记，否则消费后 DHCP 指向的 URL 会 404。
		writes = append(writes,
			installArtifact{macChainName, []byte(chain), "script"},
			installArtifact{localBootChainName, []byte(localBootChainBody), "script"},
		)
	}

	plan := InstallPlan{
		ChainName:  chainName,
		MenuName:   menuName,
		AnswerName: answerName,
		KernelName: kernel,
		InitrdName: initrd,
		LoaderName: loader,
		BaseURL:    baseURL,
		InstallURL: installURL,
		Registered: make([]string, 0, len(writes)),
		Sha256:     make(map[string]string, len(writes)),
		Preview:    menu,
		RepoReady:  repoReady,
		Warnings:   warnings,

		CloudInitDir:     cloudInitDir,
		TargetChainName:  macChainName,
		EFIBootISOName:   efiISOName,
		ISOBytes:         ubuntuISOBytesVal,
		RequiredRAMBytes: ubuntuRAMReqBytes,

		TargetIP:  spec.TargetIP,
		Netmask:   netmask,
		Gateway:   gateway,
		Hostname:  hostname,
		OSType:    effectiveOS,
		OSVersion: osVersion,
		WinBuild:  detectedBuild,
	}
	// v4 A1/A4：按是否带 MAC 标注认领态；空 MAC 推迟到认领阶段再补 per-MAC chain/准入。
	if macHex != "" {
		plan.ClaimState = ClaimStateClaimed
		plan.ActualMAC = macHex
	} else {
		plan.ClaimState = ClaimStateUnclaimed
		plan.ActualMAC = ""
	}
	if commit {
		for _, w := range writes {
			sha, werr := s.writeRegistered(w.name, w.data, w.kind)
			if werr != nil {
				return InstallPlan{}, werr
			}
			plan.Registered = append(plan.Registered, w.name)
			plan.Sha256[w.name] = sha
		}
	}
	// 产物落盘成功后再登记准入，避免「清单写失败但表里已经有台机器」的半成品状态。
	// 预览（dry-run）不登记准入。
	if commit && macHex != "" {
		// 多目标语义：这里只登记「这一台」的准入，绝不清其它机器的条目——
		// 两台并发装机时清别家准入会直接把对方踢出引导链。
		// 产物文件名带本次 MAC，其它机器的 menu/answer/chain 互不覆写。
		//
		// PlanID 必须沿用该台在 ③ 里已选定的方案：这里是「补产物名」的重登记，
		// 抹成 0 会让 ③ 立刻退回「未选方案」，⑤ 的「重新下发启动项」也拿不到方案。
		// AssetID / Protocol 同理必须继承：备料只是「补产物名」的重登记，
		// 抹成 0/空会让 ④ 判定「该台没有关联资产」，BMC 自动下发/状态读取
		// 永远降级为「手动」，一键装机的带外收尾链路直接断掉。
		planID := int64(0)
		assetID := int64(0)
		protocol := ""
		if cur, ok := s.BootTargetFor(macHex); ok {
			planID, assetID, protocol = cur.PlanID, cur.AssetID, cur.Protocol
		}
		if err := s.SetBootTarget(BootTarget{
			MAC:       macColon,
			IP:        spec.TargetIP,
			Netmask:   netmask,
			Gateway:   gateway,
			Hostname:  hostname,
			OSType:    effectiveOS,
			OSVersion: osVersion,
			MenuName:  menuName,
			ChainName: macChainName,
			PlanID:    planID,
			AssetID:   assetID,
			Protocol:  protocol,
			// 一键装机是一次性动作：装完必须让机器落回本地硬盘，
			// 绝不因为 MAC 还挂在准入名单上而反复重装。
			Once: true,
		}); err != nil {
			return InstallPlan{}, err
		}
		// 收尾策略按「本次实际渲染的应答族」定：只有 Ubuntu autoinstall
		// （netboot=nfs）装完会卡在 Failed unmounting cdrom.mount，需要 BMC 硬复位；
		// 其它族（kickstart/preseed/autoyast/Windows）自己会重启，只设下次启动为硬盘。
		s.SetInstallPowerCycle(macHex, ubuntuAutoinstall)
		// 保留地址不再由这里单独登记：standalone 会从准入表投影出「MAC → IP」，
		// 多台各占自己那条，登记准入即完成地址保留（见 syncReservedFromTargets）。
	}

	plan.Summary = fmt.Sprintf(
		"已登记 %d 个引导产物；%s %s 无人值守安装；目标 %s；网关 %s；内核 %s；引导器 %s",
		len(plan.Registered), effectiveOS, osVersion, spec.TargetIP, summaryGateway(gateway), kernel, loader)
	if spec.DHCPMode != "" {
		plan.Summary += "；模式 " + spec.DHCPMode
	}
	if spec.DHCPMode == "proxy" {
		// proxy 不分配地址：目标 IP 只是登记用的「期望静态地址」，实际由现场 DHCP
		// 服务器下发，两者不同属正常；跟踪/准入以 MAC 为键，不以此 IP 匹配。
		plan.Summary += "；地址由现场 DHCP 下发（目标 IP 仅登记期望值，跟踪按 MAC）"
	}
	if macColon != "" {
		plan.Summary += "；准入 MAC " + macColon + "（DHCP 之后只应答此 MAC）"
	}
	// Ubuntu 内存门槛写进 Summary（不进 Warnings，见 Plan 字段注释）：现场最容易
	// 出错的就是「4 GB 机器装 6 GB ISO」，必须在结果片段里就看到数字。
	if plan.RequiredRAMBytes > 0 {
		const gb = int64(1) << 30
		if nfsRepoReady {
			// 走 NFS 只读仓库：casper 直接挂载 squashfs，不再把整盘 ISO 下载进
			// tmpfs，所以门槛不再是 2×ISO，切勿再打「需 ≥ 12 GB」误导现场。
			repoMB := int64(0)
			if repo, ok := CasperRepoReady(cfg.AssetDir, sha12); ok {
				repoMB = repo.Bytes / (1 << 20)
			}
			plan.Summary += fmt.Sprintf(
				"；安装源已就绪为 NFS 只读仓库（约 %d MB），casper 直接挂载，目标机 2 GB 内存即可",
				repoMB)
		} else {
			plan.Summary += fmt.Sprintf(
				"；Ubuntu 整盘 ISO %.2f GB 需先下载进目标机内存（casper 的 tmpfs 默认只占物理内存 50%%），目标机内存需 ≥ %d GB",
				float64(plan.ISOBytes)/float64(gb), plan.RequiredRAMBytes/gb)
		}
	}
	// Warnings 逐条追加到 Summary 末尾，让 web 层结果片段在无字段透出能力时也能看到告警。
	for _, w := range warnings {
		plan.Summary += "；" + w
	}
	return plan, nil
}

// firmwareMismatchScriptContent 是显式固件与目标机实际平台不一致时的停机脚本。
// 由 chain 按 ${platform} 跳入，屏幕上给出 T-135，任务侧由 HTTP 记录器置失败。
const firmwareMismatchScriptContent = "#!ipxe\n" +
	"echo T-135 firmware mismatch: declared firmware does not match this machine.\n" +
	"echo Installation aborted. Recreate the plan with firmware=auto or the matching firmware.\n" +
	"exit\n"

// buildInstallChain 生成 per-MAC chain：
//   - auto 非 Windows：按 ${platform} 选 answer/menu 的 .bios / .uefi 两份；
//   - 显式 bios/uefi：平台不一致时跳到 T-135 停机脚本，绝不进入错误几何；
//   - Windows/纯文本 auto：单一菜单（Windows 由 install.bat 自己探测）。
//
// 菜单 URL 带 ?fw=${platform}，HTTP 侧据此回写 firmware_seen（只审计，不做决策）。
func buildInstallChain(baseURL, menuName, menuBIOSName, menuUEFIName string,
	dual bool, fw Firmware, mismatchName string) string {
	var b strings.Builder
	b.WriteString("#!ipxe\n")
	if dual {
		b.WriteString("iseq ${platform} efi || goto bios\n")
		b.WriteString("chain " + baseURL + menuUEFIName + "?fw=${platform} || shell\n")
		b.WriteString("goto done\n")
		b.WriteString(":bios\n")
		b.WriteString("chain " + baseURL + menuBIOSName + "?fw=${platform} || shell\n")
		b.WriteString("goto done\n")
		b.WriteString(":done\n")
		return b.String()
	}
	if fw == FirmwareBIOS || fw == FirmwareUEFI {
		wantEFI := fw == FirmwareUEFI
		b.WriteString("iseq ${platform} efi || goto bios\n")
		if wantEFI {
			b.WriteString("chain " + baseURL + menuName + "?fw=${platform} || shell\n")
			b.WriteString("goto done\n")
			b.WriteString(":bios\n")
			b.WriteString("chain " + baseURL + mismatchName + "?fw=${platform}\n")
			b.WriteString("goto done\n")
		} else {
			b.WriteString("chain " + baseURL + mismatchName + "?fw=${platform}\n")
			b.WriteString("goto done\n")
			b.WriteString(":bios\n")
			b.WriteString("chain " + baseURL + menuName + "?fw=${platform} || shell\n")
			b.WriteString("goto done\n")
		}
		b.WriteString(":done\n")
		return b.String()
	}
	b.WriteString("chain " + baseURL + menuName + "?fw=${platform} || shell\n")
	return b.String()
}

// profilePlanWarnings 把单一决策点给出的告警（U 未验证放行、未声明容量、
// advanced 片段自负）带进备料结果；渲染器不做尺寸推断，告警也不应在渲染层丢。
func profilePlanWarnings(c profileConfig) []string {
	plans, err := BuildPartitionPlans(c, answerFamily(c))
	if err != nil {
		// 真正的不支持/未实现组合由渲染或备料阶段返回对应码，这里不重复造码。
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, p := range plans {
		for _, w := range p.Warnings {
			if !seen[w] {
				seen[w] = true
				out = append(out, w)
			}
		}
	}
	return out
}

// mediaDir 是一份已导入整盘介质的归类快照。
type mediaDir struct {
	sha12   string
	osKey   string
	isoName string
}

// listMediaDirs 按 iso/<sha12>/ 目录分组整盘安装源（iso-image），保留归类 os_key。
func listMediaDirs(m *Manifest, dir string) []mediaDir {
	if m == nil {
		return nil
	}
	by := map[string]*mediaDir{}
	var order []string
	for _, it := range m.Items {
		if it.Kind != "iso-image" {
			continue
		}
		sha12 := isoSHA12FromRelName(it.Name)
		if sha12 == "" {
			continue
		}
		d, ok := by[sha12]
		if !ok {
			d = &mediaDir{sha12: sha12, osKey: it.OSKey, isoName: it.Name}
			by[sha12] = d
			order = append(order, sha12)
		}
		if d.osKey == "" && it.OSKey != "" {
			d.osKey = it.OSKey
		}
	}
	out := make([]mediaDir, 0, len(order))
	for _, k := range order {
		out = append(out, *by[k])
	}
	return out
}

// installVersionForMedia 取某介质的版本记号（系统版本唯一来源）。
// 介质未解析（sha12 空）、无版本、或版本含非法字符 → T-124（提示去介质页补版本）。
func (s *Service) installVersionForMedia(sha12 string) (string, error) {
	if strings.TrimSpace(sha12) == "" {
		return "", NewErr(CodeMediaVersionMissing)
	}
	row, err := s.ISOMeta(sha12)
	if err != nil {
		return "", NewErr(CodeMediaVersionMissing)
	}
	v := strings.TrimSpace(row.Version)
	if v == "" || !ipxeSafe(v) {
		return "", NewErr(CodeMediaVersionMissing)
	}
	return v, nil
}

// installURLPath 取安装源 URL 的路径部分（含前导 /，以 / 结尾）；解析失败回落 /iso/。
// 只做字符串切分，不引入 url 包（值已在 compositeInstallURL 里校验过）。
func installURLPath(u string) string {
	i := strings.Index(u, "://")
	if i < 0 {
		return "/iso/"
	}
	j := strings.Index(u[i+3:], "/")
	if j < 0 {
		return "/iso/"
	}
	p := u[i+3+j:]
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// resolveInstallMedia 统一解析显式选择 / 自动匹配两条介质路径（与 PrepareInstall
// 共用同一函数，杜绝「只有显式给 sha12 才校验、否则取清单第一条」的分叉）。
//
// 显式锁定：目录必须真实存在；已归类 os_key 与 effectiveOS 不一致 → T-101；
// 未归类（老介质）不拒，只由调用方追加「未归类，无法校验系统一致性」告警。
// 自动：优先取 os_key == effectiveOS 的介质；多条命中取首份并告警（版本不再参与
// 择优——版本是介质自身的属性，方案不再登记）；无已归类匹配时回退未归类老介质
// （保持老链路零回归）并告警；两类都没有 → T-105 拒绝。
//
// 返回值：选中介质 sha12、该介质 os_key、告警串、错误。
func resolveInstallMedia(m *Manifest, dir, effectiveOS, requestedSHA12 string) (string, string, string, error) {
	dirs := listMediaDirs(m, dir)
	if requestedSHA12 != "" {
		if !validISOSha12(requestedSHA12) {
			return "", "", "", NewErr(CodeConfig)
		}
		for _, d := range dirs {
			if d.sha12 != requestedSHA12 {
				continue
			}
			if d.osKey != "" && d.osKey != effectiveOS {
				return "", "", "", NewErr(CodeOSMediaMismatch)
			}
			return requestedSHA12, d.osKey, "", nil
		}
		// 清单中暂无该介质目录：放行锁定键（老行为），由下游内核/WIM 门禁判定，
		// 不在介质解析阶段伪造「无匹配」。
		return requestedSHA12, "", "", nil
	}
	var matches, legacy []mediaDir
	for _, d := range dirs {
		switch d.osKey {
		case effectiveOS:
			matches = append(matches, d)
		case "":
			legacy = append(legacy, d)
		}
	}
	switch {
	case len(matches) > 0:
		// 多命中取首份并告警（版本择优已删除：版本是介质自身属性，方案不再登记）。
		pick := matches[0]
		warn := ""
		if len(matches) > 1 {
			warn = fmt.Sprintf("检测到 %d 份与 %s 匹配的安装介质，已使用 %s；如需指定请在「安装介质」下拉中手动选择",
				len(matches), effectiveOS, pick.sha12)
		}
		return pick.sha12, pick.osKey, warn, nil
	case len(dirs) == 0:
		// 无任何整盘介质：沿用老链路（内核/initrd 由资源清单直接配对），不锁介质目录。
		return "", "", "", nil
	case len(legacy) > 0:
		// 未归类老介质：不锁定目录前缀、不告警（沿用老链路整目录配对内核/initrd）；
		// 锁定前缀会把内核配对收窄到介质目录而误判缺内核。
		return "", "", "", nil
	default:
		// 已有介质但全部归类、且都与目标 OS 不匹配：拒绝，不静默取错配介质。
		return "", "", "", NewErr(CodeMediaNoMatch)
	}
}

// summaryGateway 让结果摘要对「DHCP 模式未填网关」给出可读值，而不是空串。
func summaryGateway(gateway string) string {
	if strings.TrimSpace(gateway) == "" {
		return "由 DHCP 下发"
	}
	return gateway
}

// validTemplate 判断 tplName 是否属于 templateDefs（不改动该表）。
func validTemplate(name string) bool {
	for _, d := range templateDefs {
		if d.Name == name {
			return true
		}
	}
	return false
}

// artifactUsable 校验清单项「文件存在、普通文件、非符号链接、真实 SHA 匹配、
// 名字 ipxeSafe」，与 resolveArtifact 的分发前口径一致。
func artifactUsable(it ManifestItem, dir string) bool {
	if it.ExpectedSHA256 == "" || !ipxeSafe(it.Name) {
		return false
	}
	full := filepath.Join(dir, filepath.FromSlash(it.Name))
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	sum, err := sha256File(full)
	return err == nil && strings.EqualFold(sum, it.ExpectedSHA256)
}

// installOSTypes 是备料链路接受的装机 OS 白名单（与老生成链路 osTypes 同值）。
// 自带而非跨文件复用：script.go 的老式生成链路正在下线，备料链路必须自洽，
// 不因其它文件的重构漂移而编译失败；非法 TargetOS 仍统一归一 CodeConfig。
var installOSTypes = map[string]bool{
	"ubuntu": true, "centos-rhel": true, "kylin": true, "uos": true, "windows": true, "debian": true, "suse": true, "openeuler": true,
}

// validISOSha12 校验介质锁定键：必须恰好 12 位小写 hex。
// 手写检查而非引入 regexp：零新增依赖，且从源头杜绝 ../、通配符等前缀注入。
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

// isoSha12Prefix 把可选的 12 位 hex 归一为清单名前缀 iso/<sha12>/。
// 采用变参（而非必填 string）是为了让本次授权改动范围之外的既有调用点
// （如 iso9660_test.go）零改动继续编译；不传或传空串都表示「不锁定」，
// 语义与老链路的全局第一条逐字一致。PrepareInstall 只传已校验的 sha12。
func isoSha12Prefix(sha12 []string) string {
	if len(sha12) == 0 || sha12[0] == "" {
		return ""
	}
	return "iso/" + sha12[0] + "/"
}

// inLockedISO 判断清单名是否属于本次锁定的介质目录；prefix 为空时恒真（老行为）。
func inLockedISO(prefix, name string) bool {
	return prefix == "" || strings.HasPrefix(name, prefix)
}

// collectKernelPair 返回可用 kernel / initrd 的清单名。
// prefer 非空（本次 ImportISO 产物）时按 (Kind, SHA256) 精确配对，保证二者
// 来自同一份 ISO 而非历史残留项；否则扫描清单中任意可用项。
// sha12 非空时（归一为 iso/<sha12>/ 前缀），prefer 配对与全局扫描两条分支
// 都只认该介质目录下的产物，杜绝多 ISO 场景内核 / initrd 串用。
func collectKernelPair(m *Manifest, dir string, prefer []ISOEntry, sha12 ...string) (string, string) {
	prefix := isoSha12Prefix(sha12)
	var kernel, initrd string
	for _, a := range prefer {
		for _, it := range m.Items {
			if it.Kind != a.Kind || !strings.EqualFold(it.ExpectedSHA256, a.Sha256) || !artifactUsable(it, dir) || !inLockedISO(prefix, it.Name) {
				continue
			}
			if a.Kind == "kernel" && kernel == "" {
				kernel = it.Name
			}
			if a.Kind == "initrd" && initrd == "" {
				initrd = it.Name
			}
		}
	}
	if kernel == "" || initrd == "" {
		for _, it := range m.Items {
			if (it.Kind != "kernel" && it.Kind != "initrd") || !artifactUsable(it, dir) || !inLockedISO(prefix, it.Name) {
				continue
			}
			if it.Kind == "kernel" && kernel == "" {
				kernel = it.Name
			}
			if it.Kind == "initrd" && initrd == "" {
				initrd = it.Name
			}
		}
	}
	return kernel, initrd
}

// collectLoader 返回至少一个真实落盘、非全 0 占位的 gpl_binary 清单名。
// 只要求「至少一个」，绝不因为其它架构的 3 个占位项而拒绝。
//
// 判定以「文件存在 + 非符号链接 + SHA256 与清单真实匹配」为准，不依赖
// ManifestItem.Present：LoadManifest 不会主动刷新该标记，冷启动且 manifest.json
// 未写 present 字段时（例如运维手工放置引导器），仅凭 Present 会误报 T-77，
// 把本来可用的引导链无谓挡住。artifactUsable 已覆盖全部真实性校验。
func collectLoader(m *Manifest, dir string) string {
	for _, it := range m.Items {
		if it.Kind != "gpl_binary" {
			continue
		}
		if it.ExpectedSHA256 == "" || strings.Trim(it.ExpectedSHA256, "0") == "" {
			continue // 全 0 占位项
		}
		if artifactUsable(it, dir) {
			return it.Name
		}
	}
	return ""
}

// deriveWIMPath 生成 Windows 最小 wimboot 菜单的 @@WIM_PATH@@ 值：
// `iso/<sha12>/sources/boot.wim`（相对 HTTP 根，不含前缀/端口，只含 [a-z0-9/.-]）。
// sha12 优先取已校验的 sha12；为空则从 collectKernelPair 返回的 kernel
// 名 iso/<sha12>/... 推导前 12 位（同样要求合法 hex）；两者都拿不到返回空串，
// 由 substitute 对空值自然 fail-closed（T-78），绝不静默写死 boot/ 自备路径。
// 不读盘、不算 SHA：完整性与安装源交付由 ImportISO 落盘摘要 / 分发前校验负责。
func deriveWIMPath(declaredSHA12, kernelName string) string {
	sha12 := declaredSHA12
	if sha12 == "" && strings.HasPrefix(kernelName, "iso/") {
		rest := strings.TrimPrefix(kernelName, "iso/")
		if i := strings.IndexByte(rest, '/'); i >= 12 && validISOSha12(rest[:12]) {
			sha12 = rest[:12]
		}
	}
	if !validISOSha12(sha12) {
		return ""
	}
	return "iso/" + sha12 + "/sources/boot.wim"
}

// writeRegistered 把生成产物原子落盘并纳入清单（取落盘内容的真实 SHA256）。
// 不加 generated/ 前缀：产物要落在 boot/ menu/ answer/ 这些已注册前缀内，
// 由 HTTP 直接服务。不写 HMAC（密钥进程内，重启即失效；一键产物需重启稳定）。
//
// 发布顺序（消除「重下发瞬间产物 404」的窗口）：
//  1. 先把新内容写进同目录临时文件（目标名下仍是完整的旧版）；
//  2. 更新清单：ExpectedSHA256=新值，PrevSHA256=旧值；
//  3. 再把临时文件 rename 到目标名。
//
// 任意时刻目标名下的文件内容只会是旧版或新版，两者都在清单的接受集合内
// （见 artifactSHA256Matches），所以并发分发的 iPXE/WinPE 不会读到 404。
// 任何一步失败都清理临时文件并返回对应错误码。
func (s *Service) writeRegistered(relName string, data []byte, kind string) (string, error) {
	clean, ok := safeManifestName(relName)
	if !ok {
		return "", NewErr(CodeScript)
	}
	s.mu.RLock()
	dir := s.cfg.AssetDir
	max := s.cfg.ISOMaxBytes
	s.mu.RUnlock()
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	// 体积上限对生成产物同样生效（最大的是 25 MB 的 oob-fetch.exe），
	// 防止异常输入把资产目录写爆。
	if int64(len(data)) > max {
		return "", NewErr(CodeScript)
	}
	full := filepath.Join(dir, filepath.FromSlash(clean))
	tmpPath, sha, err := stageWrite(full, data)
	if err != nil {
		return "", NewErr(CodeScript)
	}
	// rename 成功后临时文件已不存在，这里只是失败路径的兜底清理。
	defer func() { _ = os.Remove(tmpPath) }()
	m, merr := s.ensureManifest()
	if merr != nil {
		return "", NewErr(CodeManifest)
	}
	prev := ""
	if old, found := m.Lookup(clean); found {
		prev = old.ExpectedSHA256
		if strings.EqualFold(prev, sha) {
			// 内容未变：保留更早的上一版摘要，避免把白名单丢成空。
			prev = old.PrevSHA256
		}
	}
	if err := m.AddOrUpdate(ManifestItem{
		Name: clean, Arch: "any", Version: "1", License: "self",
		Source: "generated", ExpectedSHA256: sha, PrevSHA256: prev, Kind: kind,
		Present: true, VerifyStatus: "校验通过",
	}); err != nil {
		return "", NewErr(CodeManifest)
	}
	if rerr := os.Rename(tmpPath, full); rerr != nil {
		return "", NewErr(CodeScript)
	}
	return sha, nil
}

// ---- 一键备料的 DHCP 感知渲染与安装源解析（本文件自洽，不改 templates.go / script.go） ----

// warningMissingISO 是「整盘安装源缺失」的中文可读告警（RepoReady=false 时透出）。
// 文案不点名具体发行版：这条告警由 kickstart 族（RHEL/CentOS/麒麟/openEuler 等）
// 共用，写死某一家的 ISO 会让现场照着找错介质。
const warningMissingISO = "缺少安装介质：请先在资源清单导入该方案所用操作系统的 ISO，否则内核启动后 OS 内部安装会因找不到安装源而失败"

// firstISOImageName 返回 manifest 中第一条真实可用的整盘安装源清单名。
// W2 的 ImportISO 以 kind=="iso-image"、name=iso/<sha12>/<basename>.iso 登记。
// 这里只做「kind + 名字 ipxeSafe + 文件真实落盘且为普通文件」的廉价校验：
// 不重算 GB 级 ISO 的 SHA256（分发前 resolveArtifact 会做完整校验），既不
// 每次备料重复读整盘，也绝不伪造文件名或哈希。
func firstISOImageName(m *Manifest, dir string, sha12 ...string) string {
	prefix := isoSha12Prefix(sha12)
	for _, it := range m.Items {
		if it.Kind != "iso-image" || it.Name == "" || !ipxeSafe(it.Name) || !inLockedISO(prefix, it.Name) {
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(it.Name))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		return it.Name
	}
	return ""
}

// firstInstallTreeDir 返回 manifest 中第一条真实可用的安装树目录（相对 AssetDir，
// 正斜杠形式，不带末尾斜杠）。ImportISO 以 kind=="treeinfo"、
// name=iso/<sha12>/.treeinfo 登记；取其名字的目录部分即 iso/<sha12>，
// 该目录的 images/ 子目录下有 install.img（与 treeinfo 的 mainimage 一致），
// 正是 dracut 需要的「解开的安装树」。
// 校验口径与 firstISOImageName 一致：kind + 名字 ipxeSafe + 真实普通文件非符号链接；
// 不重算哈希（分发前 resolveArtifact 会做完整校验）。
func firstInstallTreeDir(m *Manifest, dir string, sha12 ...string) string {
	if m == nil {
		return ""
	}
	prefix := isoSha12Prefix(sha12)
	for _, it := range m.Items {
		if it.Kind != "treeinfo" || it.Name == "" || !ipxeSafe(it.Name) || !inLockedISO(prefix, it.Name) {
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(it.Name))
		info, err := os.Lstat(full)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			continue
		}
		treeDir := path.Dir(it.Name)
		if treeDir == "." || treeDir == "" || treeDir == "/" {
			continue
		}
		return treeDir
	}
	return ""
}

// warningUbuntuMissingISO 是 Ubuntu autoinstall 分支「整盘 ISO 缺失」的中文告警。
// 与 RHEL 的 warningMissingISO 分开：casper 需要的是 Live Server 整盘 ISO，
// 不是解开的安装树目录，报错口径必须让现场能直接定位到该导入哪类资源。
const warningUbuntuMissingISO = "缺少 Ubuntu 整盘 ISO：请先在资源清单导入 Ubuntu Live Server ISO，否则 casper 找不到 filesystem.squashfs，autoinstall 无法继续"

// warningDesktopISOOnNFS 是「选了桌面版 ISO 走 NFS 路线」的告警。
// 不做硬性拦截（允许选），但必须让用户在点击当次就看到：这条路装不完。
// 实测依据：desktop ISO 能引导进 GNOME 桌面，其图形安装器
// ubuntu-desktop-bootstrap 却永久停在「Preparing Ubuntu…」，8 GB 内存复测
// 同一位置；而 server ISO 的 subiquity 在同样环境可装通。
const warningDesktopISOOnNFS = "此介质无法完成 NFS 装机：Ubuntu 桌面版 ISO 的图形安装器（ubuntu-desktop-bootstrap）在 NFS rootfs 上会停在 Preparing Ubuntu 无法完成安装，请改用 Ubuntu Server ISO（装完服务器版后可再补装桌面）"

// Windows 的安装源由 ISO 导入时提取（或表单 win_source_path 指定的介质内相对 WIM
// 路径），WinPE 侧再用 HTTP 下载到目标盘 C:\sources\。这里拿不到文件时仍照常备料
// （便于菜单演练），但现场必然停在 install.bat 的下载步骤，所以下发时就明确告警。
const warningWinInstallWIMMissing = "安装源 WIM 未就绪：iso/<sha12>/<win_source_path>（缺省 sources/install.wim）不存在或为空，目标机将停在 WinPE 的下载步骤，请确认 ISO 已完整导入或 win_source_path 指向的介质内 WIM 已落盘（UDF 介质需能提取 install.wim）"

// warningWinLocaleMissing 是「Windows 模板未显式给 locale」的告警。
// 依据：应答里的 Microsoft-Windows-International-Core 只在模板声明 locale 时才写，
// 缺这段时首启 OOBE 会停在「你好 / 选择区域语言键盘」页（2026-12-05 整机实测）。
// 只告警不阻断：历史模板仍要能备料，但必须让人在点下去之前就看见后果。
const warningWinLocaleMissing = "Windows 模板未填写语言（locale）：应答不会带 International-Core 段，系统首次开机会停在 OOBE「你好 / 选择区域语言键盘」页，需要人工选择后才能继续（非零交互）。请把语言填成 zh_CN.UTF-8 或 en_US.UTF-8"

// targetIPRecentOccupantWarning 生成「目标 IP 近期被别的 MAC 占用」的提交前告警。
// 依据是 standalone 租约历史（RecentOccupantMACTail）：窗口内该 IP 曾租给另一台
// MAC，那台机器很可能仍开机持有该地址。只告警不拒绝——是否停掉那台机器由人决定。
// targetMAC 与历史 MAC 同尾号时视为同一台，不告警；MAC 未填（监听模式）时也告警。
func targetIPRecentOccupantWarning(targetIP, targetMAC string, lookup func(string) (string, bool)) string {
	if targetIP == "" || lookup == nil {
		return ""
	}
	tail, ok := lookup(targetIP)
	if !ok || tail == "" {
		return ""
	}
	if want := macTail(normalizeMACKey(targetMAC)); want != "" && want == tail {
		return ""
	}
	return fmt.Sprintf("目标 IP %s 近 2 小时内曾租给 MAC 尾号 %s：若该机仍开机并占用此地址，目标机的 dracut 会报 Duplicate address 并反复重试，表现为「已认领但装不下去」；请先关机或断开那台机器，或改用其它目标 IP", targetIP, tail)
}

// warningDebianRepoMissing 是 Debian preseed 分支「安装树目录缺少 dists/pool」的告警。
// 与 Ubuntu 的整盘 ISO 缺失不同：d-i 的 apt 只认 HTTP 上的安装树目录，整盘 ISO
// 文件不能直接作为 apt 源；没有 dists 时现场会停在「选择软件包」阶段。
const warningDebianRepoMissing = "Debian 安装源未解包为可用的 apt 安装树：/iso/<sha12>/ 下缺 dists/ 与 pool/，preseed 的 mirror 会取不到仓库；请先准备 Debian 安装树目录，或改用可访问的 Debian 镜像"

// resolveDebianInstallURL 给 Debian d-i 的 preseed mirror 用：必须返回目录 URL
// （/iso/<sha12>/），而不是整盘 ISO 文件 URL。只有目录下真实存在 dists/ 才把
// repoReady 置 true；否则明确告警，绝不把整盘 ISO 当成 apt 源。
func resolveDebianInstallURL(m *Manifest, dir, next string, port int, sha12 ...string) (string, bool, []string) {
	id := ""
	if len(sha12) > 0 {
		id = strings.TrimSpace(sha12[0])
	}
	base := "http://" + next + ":" + strconv.Itoa(port) + "/iso/"
	if id == "" {
		return base, false, []string{warningDebianRepoMissing}
	}
	if !validISOSha12(id) {
		return base, false, []string{warningDebianRepoMissing}
	}
	u := base + id + "/"
	dists := filepath.Join(dir, "iso", id, "dists")
	if fi, err := os.Stat(dists); err == nil && fi.IsDir() {
		return u, true, nil
	}
	return u, false, []string{warningDebianRepoMissing}
}

// warningSUSERepoMissing 是 SUSE 分支「安装目录缺少 repodata」的告警。
// AutoYaST 的 install= 只认安装树目录（repodata 在其根下），整盘 ISO 文件
// 不能直接当仓库；缺 repodata 时现场会停在软件选择阶段。
const warningSUSERepoMissing = "SUSE 安装源未解包为可用安装树：/iso/<sha12>/ 下缺 repodata/，install= 会取不到仓库；请先准备 SUSE 安装树目录，或改用可访问的 SUSE 镜像"

// resolveSUSEInstallURL 给 SUSE AutoYaST 的 install= 用：返回目录 URL
// （/iso/<sha12>/），只有目录下真实存在 repodata/ 才把 repoReady 置 true；
// 否则明确告警，绝不把整盘 ISO 当 install= 源。
func resolveSUSEInstallURL(m *Manifest, dir, next string, port int, sha12 ...string) (string, bool, []string) {
	id := ""
	if len(sha12) > 0 {
		id = strings.TrimSpace(sha12[0])
	}
	base := "http://" + next + ":" + strconv.Itoa(port) + "/iso/"
	if id == "" || !validISOSha12(id) {
		return base, false, []string{warningSUSERepoMissing}
	}
	u := base + id + "/"
	repo := filepath.Join(dir, "iso", id, "repodata")
	if fi, err := os.Stat(repo); err == nil && fi.IsDir() {
		return u, true, nil
	}
	return u, false, []string{warningSUSERepoMissing}
}

// resolveUbuntuInstallURL 给 Ubuntu casper 的内核参数 url= 用：只认 manifest 中
// 真实落盘的整盘 ISO，不采用 treeinfo 安装树目录。拿不到时返回带端口的 /iso/
// 兜底 + 清晰告警（RepoReady=false），绝不静默拼 RHEL 的 inst.repo/inst.stage2。
func resolveUbuntuInstallURL(m *Manifest, dir, next string, port int, sha12 ...string) (string, bool, []string) {
	isoName := firstISOImageName(m, dir, sha12...)
	if isoName == "" {
		return "http://" + next + ":" + strconv.Itoa(port) + "/iso/",
			false, []string{warningUbuntuMissingISO}
	}
	u, err := compositeInstallURL(next, port, isoName)
	if err != nil {
		// 文件名含非法字符（空格/分号等）时绝不注入，按缺失处理。
		return "http://" + next + ":" + strconv.Itoa(port) + "/iso/",
			false, []string{warningUbuntuMissingISO}
	}
	return u, true, nil
}

// ubuntuISOBytes 取 Ubuntu 分支实际下发的整盘 ISO 字节数：先按落盘路径 os.Stat
// （ImportISO 是原子落盘，文件大小即真实大小），再回退 manifest 的运行时 Size。
// 名字为空 / 文件不存在 / 大小为 0 一律 ok=false —— 宁可标「未知」，绝不猜数字。
func ubuntuISOBytes(m *Manifest, dir string, sha12 ...string) (int64, bool) {
	name := firstISOImageName(m, dir, sha12...)
	if name == "" {
		return 0, false
	}
	if st, err := os.Stat(filepath.Join(dir, filepath.FromSlash(name))); err == nil && !st.IsDir() && st.Size() > 0 {
		return st.Size(), true
	}
	if it, ok := m.Lookup(name); ok && it.Size > 0 {
		return it.Size, true
	}
	return 0, false
}

// resolveInstallURL 生成 kickstart 的 url --url 与 iPXE 菜单 inst.repo/inst.stage2
// 共用的安装源 URL（两处复用同一 INSTALL_URL，天然同源）：
//
//	(a) 有 treeinfo → http://<next>:<port>/iso/<sha12>/ （解开的安装树目录，优先）；
//	(b) 无 treeinfo 但有整盘 ISO → http://<next>:<port>/iso/<sha12>/<basename>.iso
//	    （兼容旧 ISO，RepoReady 仍为 true）；
//	(c) 两者皆无 → http://<next>:<port>/iso/ 兜底，RepoReady=false + 中文告警。
//
// 端口来自整数、server 来自已校验 IPv4，绝不拼 /iso/<OS_VERSION> 假目录、绝不回落 80。
func resolveInstallURL(m *Manifest, dir, next string, port int, sha12 ...string) (string, bool, []string) {
	if treeDir := firstInstallTreeDir(m, dir, sha12...); treeDir != "" {
		if u, err := compositeInstallURL(next, port, treeDir+"/"); err == nil {
			return u, true, nil
		}
		// ipxeSafe / validInstallURL 不接受该目录名时，按旧口径回退，绝不注入非法值。
	}
	name := firstISOImageName(m, dir, sha12...)
	u, err := compositeInstallURL(next, port, name)
	if err != nil {
		// 兜底：仍给带端口的 /iso/，绝不回落 80、绝不伪造文件名。
		return "http://" + next + ":" + strconv.Itoa(port) + "/iso/",
			false, []string{warningMissingISO}
	}
	if name == "" {
		return u, false, []string{warningMissingISO}
	}
	return u, true, nil
}
