package pxe

// profile_answer.go —— kind=answer 结构化 body 的多格式应答渲染器（OOB-M1）。
//
// 数据契约：body 为 JSON 且带 "__fmt":"profile" 时走本文件；其它 body 一律
// 沿用 templates.go 的纯文本渲染路径，零回归。零 schema 变更、零新增依赖、
// 不改 templates/ 下任何默认模板（继续服务老链路）。
// target_os 分派：kylin/centos-rhel/uos → kickstart；ubuntu → autoinstall
// （answer_format=preseed 时改走 preseed）；debian → preseed；suse → autoyast；
// windows → unattend.xml。
//
// 安全红线：
//   - 只接受白名单枚举/标量；所有 size 为 ^\d+$ 且 0<=n<=65536；
//   - custom_part 仅对「无新分区字段的旧 body」逐行白名单放行（零回归），
//     新 body 的分区一律由表单字段生成，绝不从手写字段取源；
//   - root_password 只以 Drepper SHA512-crypt（$6$，5000 轮，随机 16 字符 salt）
//     形式进入 Linux 产物；windows 分支完全忽略该字段，改用随机一次性口令；
//     明文绝不出现在返回值、错误、日志或落盘文件；
//   - 四种渲染器末尾统一 assertNoPlaceholder，无残留占位符。

import (
	"crypto/rand"
	"crypto/sha512"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/url"
	"strconv"
	"strings"
)

// profileFmtMarker 是结构化 body 的紧凑标记；宽松检测还接受 JSON 对象中的
// __fmt 字段（允许 JSON 序列化时带空格），二者都不影响老纯文本 body。
const profileFmtMarker = `"__fmt":"profile"`

// v4 C4：跨 OS 专属字段集合。windows 目标夹带 linuxOnlyFields 时忽略（不校验、
// 不进产物、记诊断日志）；非 windows 目标夹带 winOnlyFields 时同理。commonFields
// （hostname / 网络 / 时区 / NTP / target_os / answer_format）两向都消费，不在忽略清单。
var linuxOnlyProfileFields = []string{
	"install_mode", "partition", "custom_part", "desktop",
	"root_size", "boot_size", "swap_size", "home_size", "lvm", "root_password",
	"locale", "keyboard",
}

var winOnlyProfileFields = []string{
	"win_partition_mode", "win_partitions", "win_image_mode",
	"win_image_key", "win_source_path", "product_key", "win_admin_password",
}

// ignoredProfileFields 解析 body 顶层键，按目标 OS 归类被忽略的跨 OS 专属字段；
// body 不是合法 profile 时返回空列表（后续校验路径照常 fail-closed）。
func ignoredProfileFields(body []byte, targetOS string) []string {
	var raw map[string]json.RawMessage
	if json.Unmarshal(body, &raw) != nil {
		return nil
	}
	var ignored []string
	if targetOS == "windows" {
		for _, k := range linuxOnlyProfileFields {
			if _, present := raw[k]; present {
				ignored = append(ignored, k)
			}
		}
	} else {
		for _, k := range winOnlyProfileFields {
			if _, present := raw[k]; present {
				ignored = append(ignored, k)
			}
		}
	}
	return ignored
}

// winPartition 是 Windows 自定义分区的表单字段（零 schema 变更，存于 answer 模板 body JSON）。
// Type/FS 是表单侧小写枚举；渲染时映射为 Windows unattend 规定的首字母大写枚举。
// SizeGB 为十进制整数字符串（0=Extend 用满剩余），单位 GB，渲染时 *1024 转 MB。
type winPartition struct {
	Type   string `json:"type"`    // "primary" | "recovery"
	SizeGB string `json:"size_gb"` // 十进制整数字符串，单位 GB；"0"=用满剩余(Extend)
	FS     string `json:"fs"`      // "ntfs" | "fat32"；recovery 忽略
	Letter string `json:"letter"`  // 单个大写字母 A-Z；recovery 必须空
	Label  string `json:"label"`   // 卷标，可选，≤32 安全字符
}

// installProfile 是装机配置模板 body 的结构化字段集合；未知字段忽略，
// 空字段走保守默认值（与默认 kickstart 行一致）。
type installProfile struct {
	Fmt          string `json:"__fmt"`
	InstallMode  string `json:"install_mode"`
	Partition    string `json:"partition"`
	CustomPart   string `json:"custom_part"` // 仅兼容旧 body 解析；新分区来源恒为表单字段
	Hostname     string `json:"hostname"`
	IPMode       string `json:"ip_mode"`
	StaticIP     string `json:"static_ip"`
	Netmask      string `json:"netmask"`
	Gateway      string `json:"gateway"`
	DNS          string `json:"dns"`
	Timezone     string `json:"timezone"`
	NTP          string `json:"ntp"`
	Locale       string `json:"locale"`
	Keyboard     string `json:"keyboard"`
	Desktop      string `json:"desktop"`
	RootPassword string `json:"root_password"`
	// 结构化应答扩展字段（沿用 kind=answer 的 body JSON，无 schema 变更）。
	TargetOS     string `json:"target_os"`
	AnswerFormat string `json:"answer_format"`
	RootSize     string `json:"root_size"`
	BootSize     string `json:"boot_size"`
	SwapSize     string `json:"swap_size"`
	HomeSize     string `json:"home_size"`
	LVM          bool   `json:"lvm"`
	// PartitionMode 四模式显式来源；空则由旧 partition/lvm/custom_part 组合映射。
	PartitionMode string `json:"partition_mode,omitempty"`
	// CustomStorage 为 advanced 手写片段的新字段名；CustomPart 仅兼容旧 body。
	CustomStorage string `json:"custom_storage,omitempty"`

	// Windows 自定义磁盘分区：仅 target_os=windows 且 mode=custom 时消费。
	WinPartitionMode string         `json:"win_partition_mode,omitempty"` // "auto"(缺省) | "custom"
	WinPartitions    []winPartition `json:"win_partitions,omitempty"`

	// 分区 × 固件（P1）：firmware 缺省 auto（BIOS/UEFI 各出一份）；
	// disk_size_gb 是可选的容量声明，0=未声明；require_verified=true 时 U 格拦成 T-132。
	Firmware        string  `json:"firmware,omitempty"`
	DiskSizeGB      flexInt `json:"disk_size_gb,omitempty"`
	RequireVerified bool    `json:"require_verified,omitempty"`

	// Windows 镜像版本指定：仅 target_os=windows 消费，三字段全省略时产物零回归。
	// win_image_mode="index"(缺省) 由 install.bat 的 dism /apply-image /index:<N> 选卷；
	// "name" 由 install.bat 在 WinPE 内 get-wiminfo 按镜像名解析索引；选卷口径完全在
	// install.bat 侧，应答文件不再写 MetaData/InstallFrom。
	// win_source_path 是介质目录内的相对 WIM 路径（如 sources/custom.wim），决定
	// install.bat 的下载源 URL；空值回退 sources/install.wim。
	WinImageMode  string `json:"win_image_mode,omitempty"`
	WinImageKey   string `json:"win_image_key,omitempty"`
	WinSourcePath string `json:"win_source_path,omitempty"`

	// WinProductKey 是 Windows 安装密钥（决定 setup 选哪个 SKU，不是激活）。
	// 仅 target_os=windows 消费；空值时不写 ProductKey 节点（保持旧产物形状）。
	// 明文只在内存中参与一次渲染：不进日志、不进错误、不写任何持久化文件。
	WinProductKey string `json:"product_key,omitempty"`

	// WinAdminPassword 是 Windows 管理员（Administrator）装机口令，仅 target_os=windows 消费。
	// 空值保持旧行为（每次渲染随机一次性口令 + 首登轮换）；非空时原样写入
	// oobeSystem 的 AdministratorPassword，且不再做首登轮换，装机后可用它登录。
	// 与 root_password 不同，本字段以明文参与渲染（unattend 需要 PlainText），
	// 因此只落模板 body，不进日志、不进错误信息、不进诊断输出。
	WinAdminPassword string `json:"win_admin_password,omitempty"`
}

// flexInt 是“数字或数字字符串”两态的整数：网页表单序列化统一给字符串，
// 手写 body/接口调用常给数字，两者都必须收；空串与 null 视为 0（未声明）。
type flexInt int

func (f *flexInt) UnmarshalJSON(b []byte) error {
	s := strings.Trim(strings.TrimSpace(string(b)), `"`)
	if s == "" || s == "null" {
		*f = 0
		return nil
	}
	n, err := strconv.Atoi(s)
	if err != nil {
		return err
	}
	*f = flexInt(n)
	return nil
}

// profileConfig 是校验+归一化后的渲染输入；四个渲染器只消费本结构，
// 绝不再次读取原始 body，避免口径分叉。
type profileConfig struct {
	TargetOS      string
	AnswerFormat  string
	InstallMode   string
	Partition     string
	IPMode        string
	Desktop       string
	Hostname      string
	StaticIP      string
	Netmask       string
	NetmaskPrefix int // 由 Netmask 换算；autoinstall / Windows 使用 CIDR 前缀
	Gateway       string
	DNS           string
	Timezone      string
	NTP           string
	Locale        string
	Keyboard      string
	InstallURL    string
	// RepoSuite 是 Debian 本地 apt 源的 suite（如 bookworm），由 install.go 从
	// iso/<sha12>/dists/<suite>/Release 探测后注入；空值回退 bookworm（Debian 12）。
	RepoSuite        string
	RootCrypt        string // windows 分支恒为空：表单口令绝不参与渲染
	RootSize         int    // GB；0=用满剩余
	BootSize         int    // GB；0/空默认 1
	SwapSize         int    // GB；0=不创建
	HomeSize         int    // GB；0=不创建
	LVM              bool
	UseFormPartition bool   // true=按表单字段生成分区；false=走 autopart / 旧 custom_part
	LegacyPart       string // 仅旧 body 的 custom_part，且必须逐行白名单
	PartitionMode    string // auto_plain | auto_lvm | custom_plain | advanced
	CustomStorage    string // advanced 手写片段新字段（兼容旧 custom_part）
	ExplicitMode     bool   // partition_mode 是否由新 UI 显式给出（区分旧 body 归一化）
	FormSizesPresent bool   // 是否出现过任一尺寸字段（哪怕是 "0"=用满剩余）

	WinPartitionMode string         // windows 分区模式："auto"(缺省/空) | "custom"
	WinPartitions    []winPartition // custom 模式的用户分区；EFI/MSR 固定不进数组

	WinImageMode  string // windows 镜像选择方式："index"(缺省) | "name"，由 install.bat 消费
	WinImageKey   string // index 为十进制序号(空回退"1")；name 为镜像名
	WinSourcePath string // 介质目录内相对 WIM 路径，空回退 sources/install.wim；仅用于下载源 URL

	// WinProductKey 归一化为 25 位（去掉连字符）；非空时在 specialize 段的
	// Shell-Setup 下渲染 ProductKey 节点。密钥只参与本次内存渲染，不入库、不落日志。
	WinProductKey string

	// WinAdminPassword 非空时作为 Administrator 装机口令写入 oobeSystem，且取消首登轮换；
	// 空值走原有随机一次性口令链路（逐字节零回归）。
	WinAdminPassword string

	// 本次请求值覆盖模板 static_ip / hostname 的记录（F-04）：
	// 以本次 target_ip / hostname 为准，模板原值保存在 Template* 字段供告警透出，
	// 避免模板内静态网络值与本次请求值两套事实源无声同时生效。
	TemplateStaticIP   string
	TemplateHostname   string
	StaticIPOverridden bool
	HostnameOverridden bool

	// TargetMAC 是本次装机目标机网卡地址（12 位小写十六进制，来自 vars.target_mac）。
	// 只用于 kickstart %post 的「装机完成」回执；空则不写回执行。不为它新增错误码：
	// 脏值直接丢弃（normalizeMAC 返回空），因为回执是可选增强，不该让装机失败。
	TargetMAC string

	// 分区 × 固件的目标机声明（P1）：Firmware=auto|bios|uefi；DiskSizeGB=0 未声明；
	// RequireVerified 把 U 格从“放行+告警”改为 T-132。
	Firmware        string
	DiskSizeGB      int
	RequireVerified bool

	// IgnoredFields 是 v4 C4：与目标 OS 无关的专属字段（windows 目标夹带 Linux
	// 专属字段 / Linux 目标夹带 win_* 字段）。这些字段被忽略、不进产物、不报错，
	// 字段名汇总供诊断日志透出；渲染器恒不读取本列表对应输入。
	IgnoredFields []string

	// OSVersion 是安装源版本（来自 vars.os_version，如 "7.9" / "V10-SP3"）。
	// 只用于选对桌面组名：CentOS 7 的 GNOME 是 group "gnome-desktop"，
	// CentOS 8/RHEL 8 才是 environment "gnome-desktop-environment"。
	OSVersion string
}

// IsProfileAnswerBody 判断 answer body 是否结构化 profile（导出供 Web 层
// 二次确认脱敏复用，必须与 renderProfileAnswer 的校验口径同源，避免两套
// 检测不一致导致明文绕过）。纯文本 body（哪怕含花括号或普通 JSON 但不带
// __fmt=profile）恒返回 false。
func IsProfileAnswerBody(body []byte) bool {
	s := strings.TrimSpace(string(body))
	if strings.Contains(s, profileFmtMarker) {
		return true
	}
	var probe struct {
		Fmt string `json:"__fmt"`
	}
	// encoding/json 的字段匹配本身大小写不敏感，与 renderProfileAnswer 的
	// struct 解码口径一致（__FMT / __Fmt / \u005f\u005ffmt 均能识别）。
	return json.Unmarshal([]byte(s), &probe) == nil && probe.Fmt == "profile"
}

// isProfileAnswerBody 保留包内旧调用点（install.go / tests），口径与导出函数一致。
func isProfileAnswerBody(body []byte) bool { return IsProfileAnswerBody(body) }

// profileHostname 取结构化 profile 应答正文里的 hostname（已 TrimSpace）。
// 用作「表单未填主机名」时的默认值来源，避免默认值把方案配置覆盖掉。
func profileHostname(body []byte) string {
	var probe struct {
		Hostname string `json:"hostname"`
	}
	if json.Unmarshal(body, &probe) != nil {
		return ""
	}
	return strings.TrimSpace(probe.Hostname)
}

// profileEnum 对枚举字段做白名单校验，空值回退 def。
func profileEnum(v, def string, allowed ...string) (string, bool) {
	if strings.TrimSpace(v) == "" {
		return def, true
	}
	for _, a := range allowed {
		if v == a {
			return v, true
		}
	}
	return "", false
}

// strictDottedQuad 只接受规范点分十进制四段（1–3 位、无前导 0、0–255），
// 与前端 netmaskPrefix 校验同口径，避免 net.ParseIP 把 192.168.001.1 归一后放行。
func strictDottedQuad(s string) bool {
	parts := strings.Split(s, ".")
	if len(parts) != 4 {
		return false
	}
	for _, p := range parts {
		if len(p) == 0 || len(p) > 3 {
			return false
		}
		if len(p) > 1 && p[0] == '0' {
			return false
		}
		n := 0
		for i := 0; i < len(p); i++ {
			if p[i] < '0' || p[i] > '9' {
				return false
			}
			n = n*10 + int(p[i]-'0')
		}
		if n > 255 {
			return false
		}
	}
	return true
}

// normalizeProfileNetmask 校验点分十进制 IPv4 掩码，返回归一字符串与前缀长度。
// 只接受高位连续的掩码，前缀 1–31；/0 无实际网关意义，/32 没有可用网关。
func normalizeProfileNetmask(raw string) (string, int, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "255.255.255.0", 24, true
	}
	if !strictDottedQuad(s) {
		return "", 0, false
	}
	v4, ok := parseIPv4Mask(s)
	if !ok {
		return "", 0, false
	}
	ones, bits := net.IPMask(v4).Size()
	if bits != 32 || ones < 1 || ones > 31 {
		return "", 0, false
	}
	return net.IP(v4).String(), ones, true
}

// validProfileScalar 对 hostname / timezone / ntp 等标量做严格字符白名单：
// 仅 ASCII 字母数字 + extra 中的字符；天然拒绝空格、换行、@@、{{}}、;、\。
func validProfileScalar(v string, max int, extra string) bool {
	if v == "" || len(v) > max {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case strings.IndexByte(extra, c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validProfilePartLine 校验 custom_part 的每一行：
// 必须以 part / logvol / volgroup / raid 加空格开头（完整词，不是前缀），
// 且只含 kickstart part 指令需要的 ASCII 字符；拒绝 @ { } 引号 分号 $ \ 等
// 注入元字符与所有控制字符（换行在调用前已拆分）。
func validProfilePartLine(line string) bool {
	if line == "" {
		return false
	}
	if !validProfileScalar(line, 512, " /_.=:%-+") {
		return false
	}
	for _, kw := range []string{"part", "logvol", "volgroup", "raid"} {
		if strings.HasPrefix(line, kw+" ") {
			return true
		}
	}
	return false
}

// validLogvolSizeArg 校验手写 logvol 行必须显式声明空间规则：--size / --percent /
// --useexisting 三者其一；裸 --grow 会被 anaconda 判
// "No size given for logical volume"。非 logvol 行不在本函数管辖。
func validLogvolSizeArg(line string) bool {
	fields := strings.Fields(line)
	if len(fields) == 0 || fields[0] != "logvol" {
		return true
	}
	// 挂载点 token 必须独立：`logvol /--vgname=vg0 --percent=100 ...` 这种
	// 「挂载点和选项粘连」会被 anaconda 当成一个路径 token，直接报
	// "the following arguments are required: --vgname" 停机（Kylin V10 真机
	// anaconda 33.19 实测）。在备料阶段就拒绝，别把错误留到内核起来之后。
	if len(fields) >= 2 && strings.Contains(fields[1], "--") {
		return false
	}
	for _, f := range fields[1:] {
		if f == "--useexisting" || strings.HasPrefix(f, "--size=") || strings.HasPrefix(f, "--percent=") {
			return true
		}
	}
	return false
}

// validProfileSize 校验分区大小字符串：空=未设置(0)；否则严格 ^\d+$ 且 <=65536。
// 不接受符号、空格、小数、指数或前导 +，避免任何非数字进入产物。
func validProfileSize(v string) (int, bool) {
	if v == "" {
		return 0, true
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 65536 {
		return 0, false
	}
	return n, true
}

// winVolumeLabelValid 校验 Windows 卷标：可选（空串合法，渲染时不输出 Label 节点），
// 非空时 ≤32 字节且只含 ASCII 字母数字、空格、-_.；显式排除 XML 元字符 & < > " '
// 及换行/控制字符，杜绝属性值注入与 assertNoPlaceholder 误判。
func winVolumeLabelValid(v string) bool {
	if v == "" {
		return true
	}
	if len(v) > 32 {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == ' ' || c == '-' || c == '_' || c == '.':
		default:
			return false
		}
	}
	// 白名单已排除下列字符；再显式拒绝一次，防止将来放宽白名单时回归。
	return !strings.ContainsAny(v, "&<>\"'\n\r\t")
}

// winImageIndexValid 校验 /IMAGE/INDEX 序号：非空且全为十进制数字（^\d+$ 口径）。
// 空值由调用方回退 "1"，不进本函数。
func winImageIndexValid(v string) bool {
	if v == "" {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < '0' || v[i] > '9' {
			return false
		}
	}
	return true
}

// winImageNameValid 校验 /IMAGE/NAME 镜像名：非空、≤128 字节；镜像名可含空格
// （如 "Windows Server 2012 R2 SERVERSTANDARD"），但必须排除 XML 元字符
// & < > " ' 与全部控制字符，杜绝 XML 文本节点注入；同时排除批处理危险字符
// ! % ^ |：install.bat 以 enabledelayedexpansion 解析，! 会被延迟扩展吃掉、
// % 会被变量展开、^ 是转义符、| 是管道符，四者都会让名称比对失准或注入命令。
func winImageNameValid(v string) bool {
	if v == "" || len(v) > 128 {
		return false
	}
	if strings.ContainsAny(v, "&<>\"'!%^|\n\r\t") {
		return false
	}
	for i := 0; i < len(v); i++ {
		if v[i] < 0x20 || v[i] == 0x7f {
			return false
		}
	}
	return true
}

// normalizeWinProductKey 归一化并校验 Windows 安装密钥：25 位、5 组 5 位。
// 接受带或不带连字符、大小写混写（统一转大写）；只放行 A-Z0-9，杜绝 XML 注入。
// 返回 25 位裸值（渲染时按 5 组加连字符）与合法性；非法值一律 false，不返回任何片段。
func normalizeWinProductKey(v string) (string, bool) {
	v = strings.ToUpper(strings.TrimSpace(v))
	v = strings.ReplaceAll(v, "-", "")
	if len(v) != 25 {
		return "", false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if (c >= '0' && c <= '9') || (c >= 'A' && c <= 'Z') {
			continue
		}
		return "", false
	}
	return v, true
}

// winIntlSettings 把模板的语言/键盘枚举映射成 Windows 应答所需的三元组：
// 语言标记（zh-CN / en-US）与 InputLocale（0804:00000804 / 0409:00000409）。
// 语言为空时返回 ok=false，调用方据此整段不写 International-Core。
// 键盘为空时按语言取默认布局（中文→微软拼音，英文→美式键盘）。
func winIntlSettings(locale, keyboard string) (tag, input string, ok bool) {
	switch strings.TrimSuffix(locale, ".UTF-8") {
	case "zh_CN":
		tag = "zh-CN"
		if keyboard == "us" {
			return tag, "0409:00000409", true
		}
		return tag, "0804:00000804", true
	case "en_US":
		tag = "en-US"
		if keyboard == "cn" {
			return tag, "0804:00000804", true
		}
		return tag, "0409:00000409", true
	}
	return "", "", false
}

// formatWinProductKey 把 25 位裸值渲染成 XXXXX-XXXXX-XXXXX-XXXXX-XXXXX。
func formatWinProductKey(v string) string {
	if len(v) != 25 {
		return v
	}
	return v[0:5] + "-" + v[5:10] + "-" + v[10:15] + "-" + v[15:20] + "-" + v[20:25]
}

// winAdminPasswordValid 校验 Windows 管理员装机口令：
//   - 长度 8～64 字节（Windows 本地账户上限 127，这里取更紧的下界避免空弱口令）；
//   - 只收可打印 ASCII（0x20～0x7E）：非 ASCII 在 PlainText 应答里会因控制台代码页
//     失真，装完就登不进去；
//   - 不收 '@'：'@@' 是应答模板的占位符标记，随机口令历史缺陷（T-79）即由此而来；
//   - 首尾空格直接拒绝，避免「看着一样、输不进去」的现场纠纷。
func winAdminPasswordValid(v string) bool {
	if len(v) < 8 || len(v) > 64 {
		return false
	}
	if strings.TrimSpace(v) != v {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		if c < 0x20 || c > 0x7E || c == '@' {
			return false
		}
	}
	return true
}

// withWinProductKey 把「本次装机一次性提供」的产品密钥注入结构化 profile body 的
// 顶层 product_key 字段（与表单字段同名字、同校验）。
//
// 设计取舍：
//   - 密钥只承载在本次请求内存中：Web 层不写方案、不入库、不写日志，调用方只能
//     用返回值（新 body）继续渲染；
//   - body 里已存在 product_key（任意大小写）时返回 CodeTemplate，而不是覆盖：
//     两处口径同时存在会让「谁生效」不可判定，宁可报错也不静默择一；
//   - 非结构化 body（老纯文本/空正文）没有可注入的 JSON 位置，同样报错。
func withWinProductKey(body []byte, key string) ([]byte, error) {
	if !IsProfileAnswerBody(body) {
		return nil, NewErr(CodeTemplate)
	}
	normalized, ok := normalizeWinProductKey(key)
	if !ok {
		return nil, NewErr(CodeTemplate)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil {
		return nil, NewErr(CodeTemplate)
	}
	for k := range fields {
		if strings.EqualFold(k, "product_key") {
			return nil, NewErr(CodeTemplate)
		}
	}
	fv, err := json.Marshal(normalized)
	if err != nil {
		return nil, NewErr(CodeTemplate)
	}
	fields["product_key"] = fv
	out, err := json.Marshal(fields)
	if err != nil {
		return nil, NewErr(CodeTemplate)
	}
	return out, nil
}

// winSourcePathValid 校验介质目录内的相对 WIM 路径（决定 install.bat 的下载源
// iso/<sha12>/<win_source_path>）：
//   - 必须以 .wim 结尾；≤260 字节；
//   - 只放行 ASCII 字母数字、正斜杠、点、下划线、连字符；
//   - 禁 `..` 段、禁绝对路径（前导 / 或 \）、禁盘符/UNC（冒号）、禁反斜杠与
//     URL 元字符（? # & % @ ; 空格等），杜绝路径穿越与 URL 注入。
func winSourcePathValid(v string) bool {
	if v == "" || len(v) > 260 {
		return false
	}
	if !strings.HasSuffix(v, ".wim") {
		return false
	}
	if strings.Contains(v, "..") {
		return false
	}
	if strings.HasPrefix(v, "/") || strings.HasPrefix(v, "\\") {
		return false
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9':
		case c == '/' || c == '.' || c == '_' || c == '-':
		default:
			return false
		}
	}
	return true
}

// parseWinPartitions 校验并归一化 Windows 自定义分区数组（仅 windows+custom 调用）。
// EFI(100MB)/MSR(128MB) 固定不进数组；数组第 0 项为系统分区（primary + 盘符）；
// 第 i 项对应 diskpart 脚本里的分区创建顺序。任一项非法一律 NewErr(CodeTemplate)，
// 与既有 T-79 口径一致且不回显输入。
func parseWinPartitions(parts []winPartition) ([]winPartition, error) {
	// GPT 单盘最多 128 个分区，EFI+MSR 已占 2 个，故用户分区上限 126。
	if len(parts) == 0 || len(parts) > 126 {
		return nil, NewErr(CodeTemplate)
	}
	extendSeen := false
	for i, part := range parts {
		if part.Type != "primary" && part.Type != "recovery" {
			return nil, NewErr(CodeTemplate)
		}
		size, ok := validProfileSize(part.SizeGB)
		if !ok {
			return nil, NewErr(CodeTemplate)
		}
		if size == 0 {
			// Extend 用满剩余磁盘后不能再创建后续分区；且最多一个。
			if extendSeen || i != len(parts)-1 {
				return nil, NewErr(CodeTemplate)
			}
			extendSeen = true
		}
		if i == 0 && (part.Type != "primary" || part.Letter == "") {
			return nil, NewErr(CodeTemplate)
		}
		if part.Type == "primary" {
			if part.FS != "ntfs" && part.FS != "fat32" {
				return nil, NewErr(CodeTemplate)
			}
			if len(part.Letter) != 1 || part.Letter[0] < 'A' || part.Letter[0] > 'Z' {
				return nil, NewErr(CodeTemplate)
			}
		} else if part.Letter != "" {
			// recovery 分区不分配盘符、不格式化。
			return nil, NewErr(CodeTemplate)
		}
		if !winVolumeLabelValid(part.Label) {
			return nil, NewErr(CodeTemplate)
		}
	}
	return append([]winPartition(nil), parts...), nil
}

// desktopAllowedForOS 是「桌面 ↔ 目标 OS」联动白名单（fail-closed）。
// ukui 仅麒麟/UOS；gnome 仅 CentOS/RHEL（RHEL8/CentOS8 的 GNOME environment id）；
// ubuntu-desktop 仅 Ubuntu；debian-desktop 仅 Debian（task-desktop，不是 Ubuntu
// 的 ubuntu-desktop 包）；none 对所有 OS 合法。Windows 没有桌面概念，只接受 none。
// openEuler 同 Windows：默认最小系统命令行，只接受 none（其 comps 只有 gnome-desktop
// 组，没有 RHEL 的 gnome-desktop-environment 环境，选图形桌面必找不到组）。
// 前端联动若漏校验，本函数保证后端绝不生成装不上的桌面包。
func desktopAllowedForOS(desktop, targetOS string) bool {
	if targetOS == "openeuler" {
		return desktop == "none"
	}
	switch desktop {
	case "none":
		return true
	case "ukui":
		return targetOS == "kylin" || targetOS == "uos"
	case "gnome":
		return targetOS == "centos-rhel"
	case "ubuntu-desktop":
		return targetOS == "ubuntu"
	case "debian-desktop":
		return targetOS == "debian"
	case "suse-desktop":
		return targetOS == "suse"
	default:
		return false
	}
}

// parseProfileConfig 是四格式共享的唯一校验入口；任一非法字段一律 NewErr(CodeTemplate)，
// 错误不带输入值，绝不回显。vars 由 PrepareInstall 注入（install_url 为权威计算值），
// 不信任 body 内 URL。
func parseProfileConfig(body []byte, vars map[string]string) (profileConfig, error) {
	var c profileConfig
	var p installProfile
	if err := json.Unmarshal(body, &p); err != nil || p.Fmt != "profile" {
		return c, NewErr(CodeTemplate)
	}

	var ok bool
	// 空 target_os 默认 kylin，旧 profile body 零回归。
	c.TargetOS, ok = profileEnum(p.TargetOS, "kylin", "kylin", "centos-rhel", "uos", "ubuntu", "debian", "suse", "windows", "openeuler")
	if !ok {
		return c, NewErr(CodeTemplate)
	}
	// answer_format 只对 ubuntu / debian / suse 有意义；全局白名单，非法值一律拒绝。
	c.AnswerFormat, ok = profileEnum(p.AnswerFormat, "", "", "autoinstall", "preseed", "autoyast")
	if !ok {
		return c, NewErr(CodeTemplate)
	}
	// Debian 只有 preseed 一条应答格式；显式写 autoinstall / 其它值直接 T-79，
	// 不能靠 answerFamily 的默认分支蒙混成 preseed。
	if c.TargetOS == "debian" {
		if c.AnswerFormat == "" {
			c.AnswerFormat = "preseed"
		}
		if c.AnswerFormat != "preseed" {
			return c, NewErr(CodeTemplate)
		}
	}
	// SUSE 只有 AutoYaST 一条应答格式；空值归一为 autoyast，显式别的格式
	// （autoinstall / preseed）直接 T-79，绝不回落到 kickstart。
	if c.TargetOS == "suse" {
		if c.AnswerFormat == "" {
			c.AnswerFormat = "autoyast"
		}
		if c.AnswerFormat != "autoyast" {
			return c, NewErr(CodeTemplate)
		}
	}
	// autoyast 只服务 SUSE：其它 Linux 目标夹带该值会导致扩展名/菜单口径错配。
	if c.AnswerFormat == "autoyast" && c.TargetOS != "suse" {
		return c, NewErr(CodeTemplate)
	}
	// v4 C4：跨 OS 专属字段先归类（仅用于诊断透出；渲染器恒不读被忽略字段）。
	c.IgnoredFields = ignoredProfileFields(body, c.TargetOS)

	// 分区 × 固件声明（P1）：firmware 缺省 auto；disk_size_gb 可选，负数直接 T-79。
	c.Firmware, ok = profileEnum(strings.ToLower(strings.TrimSpace(p.Firmware)), string(FirmwareAuto), "auto", "bios", "uefi")
	if !ok {
		return c, NewErr(CodeTemplate)
	}
	if p.DiskSizeGB < 0 || p.DiskSizeGB > 4096 {
		return c, NewErr(CodeTemplate)
	}
	c.DiskSizeGB = int(p.DiskSizeGB)
	c.RequireVerified = p.RequireVerified

	if c.TargetOS == "windows" {
		// Windows 不消费 Linux 专属的安装方式 / 分区方式 / 桌面环境：字段忽略，
		// 不校验、不进产物（v4 C4）；渲染器走 unattend 分支，不读取这三项。
		c.InstallMode, c.Partition, c.Desktop = "text", "auto", "none"
	} else {
		// install_mode 表单控件已删除：字段保留在 JSON/结构体里兼容老 body，
		// 任意值都不报错、不参与渲染；安装界面由 desktop 推导（见 kickstart 渲染器）。
		c.InstallMode = strings.TrimSpace(p.InstallMode)
		c.Partition, ok = profileEnum(p.Partition, "auto", "auto", "custom")
		if !ok {
			return c, NewErr(CodeTemplate)
		}
		c.Desktop, ok = profileEnum(p.Desktop, "none", "none", "ukui", "gnome", "ubuntu-desktop", "debian-desktop", "suse-desktop")
		if !ok {
			return c, NewErr(CodeTemplate)
		}
		// 桌面与目标 OS 必须匹配：非法组合（如 kylin+gnome、centos-rhel+ukui、
		// windows+ukui）直接 T-79，绝不生成装不上或与系统不符的桌面包。
		if !desktopAllowedForOS(c.Desktop, c.TargetOS) {
			return c, NewErr(CodeTemplate)
		}
	}
	c.IPMode, ok = profileEnum(p.IPMode, "dhcp", "dhcp", "static")
	if !ok {
		return c, NewErr(CodeTemplate)
	}

	c.InstallURL = vars["install_url"]
	if !ipxeSafe(c.InstallURL) || !validInstallURL(c.InstallURL) {
		return c, NewErr(CodeTemplate)
	}
	c.RepoSuite = strings.TrimSpace(vars["repo_suite"])
	if c.RepoSuite == "" {
		c.RepoSuite = "bookworm" // Debian 12 netinst 默认；仅 Debian 渲染器消费
	}
	if !ipxeSafe(c.RepoSuite) {
		return c, NewErr(CodeTemplate)
	}
	// 目标机 MAC 只用于 %post 回执地址；脏值一律丢弃（回执是可选增强）。
	c.TargetMAC = macKey(vars["target_mac"])
	c.OSVersion = strings.TrimSpace(vars["os_version"])

	// 主机名 / 静态 IP：模板值先落位，本次请求值（target_ip/hostname）优先覆盖模板
	// 值（F-04）；覆盖与回退完成后再统一跑安全字符 / IP 校验，避免空值被提前拒绝。
	c.Hostname = strings.TrimSpace(p.Hostname)
	// 模板主机名即便会被本次请求值覆盖，脏值仍须先拒绝（避免覆盖掩盖注入）。
	if c.Hostname != "" && c.TargetOS != "windows" && !ipxeSafe(c.Hostname) {
		return c, NewErr(CodeTemplate)
	}
	if c.Hostname == "" {
		c.Hostname = vars["hostname"]
	}
	reqHost := strings.TrimSpace(vars["hostname"])
	if reqHost != "" {
		if strings.TrimSpace(p.Hostname) != "" && strings.TrimSpace(p.Hostname) != reqHost {
			c.TemplateHostname = strings.TrimSpace(p.Hostname)
			c.HostnameOverridden = true
		}
		c.Hostname = reqHost
	}
	if c.TargetOS != "windows" && !ipxeSafe(c.Hostname) {
		return c, NewErr(CodeTemplate)
	}

	templateStatic := strings.TrimSpace(p.StaticIP)
	c.StaticIP, c.Gateway, c.DNS = p.StaticIP, p.Gateway, p.DNS
	// 掩码事实源：模板显式 > 本次准入目标（vars.netmask）> 默认 /24。
	// 这样模板里的 /22 与 iPXE 内核 ip= 用的是同一个值，不会一大一小。
	maskRaw := strings.TrimSpace(p.Netmask)
	if maskRaw == "" {
		maskRaw = strings.TrimSpace(vars["netmask"])
	}
	c.Netmask, c.NetmaskPrefix, ok = normalizeProfileNetmask(maskRaw)
	if !ok {
		return c, NewErr(CodeTemplate)
	}
	reqIP := strings.TrimSpace(vars["target_ip"])
	if templateStatic == "" {
		// v4 D1：模板未显式给 static_ip → 走 DHCP。表单 target_ip 只用于 DHCP 保留，
		// 不进应答静态段；模板空值时不存在「模板值 vs 表单值」冲突语义，不产生覆盖告知。
		c.StaticIP = ""
		c.IPMode = "dhcp"
	} else {
		if reqIP != "" {
			if !validIPv4(reqIP) {
				return c, NewErr(CodeTemplate)
			}
			if templateStatic != reqIP {
				c.TemplateStaticIP = templateStatic
				c.StaticIPOverridden = true
			}
			c.StaticIP = reqIP
		}
		// 非空模板保持既有 fail-closed：static_ip / gateway / DNS 缺一即报错，不许放过。
		if !validIPv4(c.StaticIP) || !validIPv4(c.Gateway) || !validIPv4(c.DNS) {
			return c, NewErr(CodeTemplate)
		}
	}

	c.Timezone = strings.TrimSpace(p.Timezone)
	if c.Timezone == "" {
		c.Timezone = "UTC"
	}
	if !validProfileScalar(c.Timezone, 64, "_./+-") {
		return c, NewErr(CodeTemplate)
	}
	c.NTP = strings.TrimSpace(p.NTP)
	if c.NTP != "" && !validProfileScalar(c.NTP, 128, "_.:-,") {
		return c, NewErr(CodeTemplate)
	}

	// 语言 / 键盘：Linux 安装格式的必填枚举不变；Windows 上语义变为「OOBE 界面语言」
	// —— 只有显式给了值才写 International-Core（空值视为「沿用镜像语言」，不写组件，
	// 产物与改造前逐字节一致）。历史缺陷：曾硬编码 en-US，中文介质没有该语言包，
	// MUIUNATTEND.EXE 报 Error 2 且语言页照样弹；而少写这个组件又会把「区域/语言」
	// 页留在首启里，所以值必须来自模板、与镜像语言一致。
	if c.TargetOS == "windows" {
		c.Locale, ok = profileEnum(strings.TrimSpace(p.Locale), "", "zh_CN.UTF-8", "en_US.UTF-8")
		if !ok {
			return c, NewErr(CodeTemplate)
		}
		c.Keyboard, ok = profileEnum(strings.TrimSpace(p.Keyboard), "", "cn", "us")
		if !ok {
			return c, NewErr(CodeTemplate)
		}
	} else {
		c.Locale, ok = profileEnum(p.Locale, "en_US.UTF-8", "en_US.UTF-8", "zh_CN.UTF-8")
		if !ok {
			return c, NewErr(CodeTemplate)
		}
		c.Keyboard, ok = profileEnum(p.Keyboard, "us", "us", "cn")
		if !ok {
			return c, NewErr(CodeTemplate)
		}
	}

	// 分区大小 / LVM 是 Linux 专属字段：windows 目标按 v4 C4 忽略（不校验、不进产物）；
	// 非 windows 仍逐条 fail-closed 校验（脏值 T-79，口径不变）。
	if c.TargetOS == "windows" {
		c.RootSize, c.BootSize, c.SwapSize, c.HomeSize, c.LVM = 0, 0, 0, 0, false
	} else {
		if c.RootSize, ok = validProfileSize(p.RootSize); !ok {
			return c, NewErr(CodeTemplate)
		}
		if c.BootSize, ok = validProfileSize(p.BootSize); !ok {
			return c, NewErr(CodeTemplate)
		}
		if c.SwapSize, ok = validProfileSize(p.SwapSize); !ok {
			return c, NewErr(CodeTemplate)
		}
		if c.HomeSize, ok = validProfileSize(p.HomeSize); !ok {
			return c, NewErr(CodeTemplate)
		}
		c.LVM = p.LVM
	}

	// Windows 分区模式：仅 windows 消费（v4 C4：非 windows 夹带 win_partition_mode /
	// win_partitions 直接忽略，不校验、不进产物）；windows 下空值回退 auto，非法枚举 T-79。
	if c.TargetOS == "windows" {
		c.WinPartitionMode, ok = profileEnum(p.WinPartitionMode, "auto", "auto", "custom")
		if !ok {
			return c, NewErr(CodeTemplate)
		}
		// 仅 windows+custom 消费 win_partitions；auto 保持 nil。
		if c.WinPartitionMode == "custom" {
			parts, perr := parseWinPartitions(p.WinPartitions)
			if perr != nil {
				return c, perr
			}
			c.WinPartitions = parts
		}
	}

	// Windows 镜像版本指定：仅 windows 消费。非 windows 即使 body 夹带脏值
	// 也不读、不校验、不进产物（与 win_partitions 同一零回归口径）。
	if c.TargetOS == "windows" {
		c.WinImageMode, ok = profileEnum(p.WinImageMode, "index", "index", "name")
		if !ok {
			return c, NewErr(CodeTemplate)
		}
		key := strings.TrimSpace(p.WinImageKey)
		if c.WinImageMode == "name" {
			if !winImageNameValid(key) {
				return c, NewErr(CodeTemplate)
			}
			c.WinImageKey = key
		} else if key != "" {
			// index 模式空 key 回退 "1"；非空必须是纯十进制序号。
			if !winImageIndexValid(key) {
				return c, NewErr(CodeTemplate)
			}
			c.WinImageKey = key
		}
		// win_source_path 是介质目录内相对 WIM 路径（下载源 URL 的末段）：
		// 空值回退 sources/install.wim；非空必须过介质内相对路径白名单。
		// 路径按原始值校验、不 TrimSpace：控制字符出现在任何位置（含首尾）
		// 都必须 fail-closed，避免把 \n\r\t 悄悄归一化后放行。
		c.WinSourcePath = strings.TrimSpace(p.WinSourcePath)
		if c.WinSourcePath != "" && !winSourcePathValid(c.WinSourcePath) {
			return c, NewErr(CodeTemplate)
		}
		// 产品密钥：空值合法（不渲染 ProductKey 节点）；非空必须是合法 25 位。
		// 校验失败只返回 T-79，绝不回显输入片段（与 root_password 同一口径）。
		if strings.TrimSpace(p.WinProductKey) != "" {
			key, keyOK := normalizeWinProductKey(p.WinProductKey)
			if !keyOK {
				return c, NewErr(CodeTemplate)
			}
			c.WinProductKey = key
		}
		// 管理员口令：空值合法（保持随机一次性口令 + 首登轮换的旧行为）；
		// 非空原样渲染到 oobeSystem，非法值只返回 T-79，绝不回显输入片段。
		if strings.TrimSpace(p.WinAdminPassword) != "" {
			if !winAdminPasswordValid(p.WinAdminPassword) {
				return c, NewErr(CodeTemplate)
			}
			c.WinAdminPassword = p.WinAdminPassword
		}
	}

	// 只有旧 body（完全没有新分区字段）才允许 custom_part 作为分区来源；
	// 一旦出现任一表单字段，手写字段立刻失效，杜绝 T-79 粘错字段回归。
	c.UseFormPartition = p.RootSize != "" || p.BootSize != "" || p.SwapSize != "" ||
		p.HomeSize != "" || p.LVM || (c.Partition == "custom" && strings.TrimSpace(p.CustomPart) == "")
	c.LegacyPart = p.CustomPart
	c.FormSizesPresent = p.RootSize != "" || p.BootSize != "" || p.SwapSize != "" || p.HomeSize != ""
	if mode := strings.TrimSpace(p.PartitionMode); mode != "" {
		if !validPartitionModes[mode] {
			return c, NewErr(CodeTemplate)
		}
		c.PartitionMode = mode
		c.ExplicitMode = true
	}
	c.CustomStorage = strings.TrimSpace(p.CustomStorage)
	if c.CustomStorage == "" {
		c.CustomStorage = strings.TrimSpace(p.CustomPart)
	}
	normalizePartitionMode(&c)
	// 既有口径：一旦出现表单字段，旧 custom_part 片段立即失效（忽略，不报错）。
	if c.UseFormPartition {
		c.LegacyPart = ""
		c.CustomStorage = ""
	}
	if err := validatePartition(c); err != nil {
		return c, err
	}

	// windows 完全忽略 root_password：字段不参与哈希、不进产物、不进错误。
	// 其它 OS 接受规范 $6$ 值（幂等），否则纯 Go 生成 SHA512-crypt；
	// 明文只在内存中参与一次哈希，绝不写入任何返回内容。
	if c.TargetOS != "windows" {
		rootCrypt := strings.TrimSpace(p.RootPassword)
		if !validCryptHash(rootCrypt) {
			hashed, err := hashPasswordSHA512(rootCrypt)
			if err != nil {
				return c, NewErr(CodeTemplate)
			}
			rootCrypt = hashed
		}
		c.RootCrypt = rootCrypt
	}
	return c, nil
}

// profileWantsStaticNetwork 报告结构化 body 是否显式给了静态 IP（static_ip 非空）。
// 仅看 static_ip：ip_mode=static 但 static_ip 留空按 D1 口径回退 DHCP（不视为静态诉求）。
// 非 profile body / 非法 JSON 返回 false，调用方对老纯文本模板走既有门禁口径。
func profileWantsStaticNetwork(body []byte) bool {
	var probe struct {
		StaticIP string `json:"static_ip"`
	}
	if json.Unmarshal(body, &probe) != nil {
		return false
	}
	return strings.TrimSpace(probe.StaticIP) != ""
}

// profileStaticGateway 返回结构化 body 在静态网络下显式填写的网关。
// preseed 的 netcfg/get_gateway 取模板 body 的 gateway（不是表单里的网关），
// 因此内核 ip= 的网关段必须与它同值，否则两者互相打架。
// 未填 / 非静态 / 非法 JSON 返回空串。
func profileStaticGateway(body []byte) string {
	var probe struct {
		StaticIP string `json:"static_ip"`
		Gateway  string `json:"gateway"`
	}
	if json.Unmarshal(body, &probe) != nil || strings.TrimSpace(probe.StaticIP) == "" {
		return ""
	}
	return strings.TrimSpace(probe.Gateway)
}

// profileStaticNetmask 返回结构化 body 为静态网络时显式填写的掩码。
// 未填 / 非静态 / 非法 JSON 返回空串，调用方沿用既有准入目标掩码。
func profileStaticNetmask(body []byte) string {
	var probe struct {
		StaticIP string `json:"static_ip"`
		Netmask  string `json:"netmask"`
	}
	if json.Unmarshal(body, &probe) != nil || strings.TrimSpace(probe.StaticIP) == "" {
		return ""
	}
	return strings.TrimSpace(probe.Netmask)
}

// profileTargetOS 返回结构化 body 的 target_os，仅用于 PrepareInstall 选择
// 引导链（菜单模板 / 应答落盘布局 / 安装源口径）。空值与非法 JSON 返回空串，
// 绝不代替 renderProfileAnswer / parseProfileConfig 做校验，也不影响老链路。
func profileTargetOS(body []byte) string {
	var probe struct {
		TargetOS string `json:"target_os"`
	}
	if json.Unmarshal(body, &probe) != nil {
		return ""
	}
	return probe.TargetOS
}

// profileRenderKind 返回 profile body 的模板名与菜单 ksFlag，供 PrepareInstall
// 决定应答文件扩展名；非法 target_os 回退 kickstart（渲染器随后返回 T-79）。
func profileRenderKind(body []byte) (tplName, ksFlag string) {
	var probe struct {
		TargetOS     string `json:"target_os"`
		AnswerFormat string `json:"answer_format"`
	}
	if json.Unmarshal(body, &probe) != nil {
		return "kickstart", "inst.ks"
	}
	switch probe.TargetOS {
	case "windows":
		return "unattend", "unattend"
	case "ubuntu":
		if probe.AnswerFormat == "preseed" {
			return "preseed", "preseed/url"
		}
		return "autoinstall", "autoinstall"
	case "debian":
		// Debian 只有 d-i preseed 一条链路；非法 answer_format 由 parseProfileConfig
		// 在渲染阶段 T-79，此处仍返回 preseed 以便菜单/扩展名口径一致。
		return "preseed", "preseed/url"
	case "suse":
		// SUSE 只有 AutoYaST 一条链路；空值/非法值由 parseProfileConfig 归一/拒绝，
		// 此处返回 autoyast 以便扩展名（.xml）与菜单 autoyast= 口径一致。
		return "autoyast", "autoyast"
	case "openeuler":
		// openEuler 复用 el7plus kickstart；显式分支保证扩展名/菜单口径不随默认分支漂移。
		return "kickstart", "inst.ks"
	default:
		return "kickstart", "inst.ks"
	}
}

// profileOverrideNote 返回「本次请求值覆盖模板 static_ip / hostname」的可读告警；
// 无覆盖返回空串。纯解析不渲染，供 PrepareInstall 追加到 Warnings / Summary，
// 让现场明确看到以哪个为准，避免模板静态网络值与本次请求值无声同时生效。
func profileOverrideNote(body []byte, vars map[string]string) string {
	c, err := parseProfileConfig(body, vars)
	if err != nil {
		return ""
	}
	var notes []string
	if c.StaticIPOverridden {
		notes = append(notes, fmt.Sprintf("模板内 static_ip=%s 已被本次 %s 覆盖", c.TemplateStaticIP, c.StaticIP))
	}
	if c.HostnameOverridden {
		notes = append(notes, fmt.Sprintf("模板内 hostname=%s 已被本次 %s 覆盖", c.TemplateHostname, c.Hostname))
	}
	return strings.Join(notes, "；")
}

// profileIgnoredFields 返回被忽略的跨 OS 专属字段名清单（v4 C4）；解析失败返回 nil。
// 字段名是 schema 白名单键，不含用户输入值，可进诊断日志。
func profileIgnoredFields(body []byte, vars map[string]string) []string {
	c, err := parseProfileConfig(body, vars)
	if err != nil {
		return nil
	}
	return c.IgnoredFields
}

// renderProfileAnswer 解析结构化 answer body，按 target_os / answer_format 分派到
// 四种渲染器；所有分支末尾统一 assertNoPlaceholder。
// 默认按 UEFI 渲染 Windows 应答；需要按固件出两份时用 renderProfileAnswerForFirmware。
func renderProfileAnswer(body []byte, vars map[string]string) ([]byte, error) {
	c, err := parseProfileConfig(body, vars)
	if err != nil {
		return nil, err
	}
	fw := firmwareSetting(c)
	if fw == FirmwareAuto {
		// 直接渲染器（控制台预览/旧调用方）没有平台事实：Windows 沿用历史
		// UEFI 默认，其余族按 BIOS 渲染（与备料前历史产物一致；Linux 的 auto
		// 双份由 install.go 各渲染一次，不经过这里）。
		if c.TargetOS == "windows" {
			fw = FirmwareUEFI
		} else {
			fw = FirmwareBIOS
		}
	}
	return renderProfileAnswerForFirmware(body, vars, string(fw))
}

// renderProfileAnswerForFirmware 与 renderProfileAnswer 同口径，仅 Windows 分支按
// firmware（"uefi"|"bios"）出两份应答；DISM 路线下两份内容一致（分区由 diskpart
// 脚本按固件分流），保留双份是为了匹配 wimboot 注入名与 install.bat 的固件选择。
// 其它 OS 完全不看该参数。
func renderProfileAnswerForFirmware(body []byte, vars map[string]string, firmware string) ([]byte, error) {
	c, err := parseProfileConfig(body, vars)
	if err != nil {
		return nil, err
	}
	// 非 Windows 渲染器统一走 renderPlanFirmware(c, BIOS) 取固件；这里把本次要求的
	// 固件写回配置，显式 bios/uefi 才会真正影响几何（auto 由调用方各渲染一次）。
	if fw := strings.ToLower(strings.TrimSpace(firmware)); fw == string(FirmwareBIOS) || fw == string(FirmwareUEFI) {
		c.Firmware = fw
	}
	var out []byte
	switch {
	case c.TargetOS == "windows":
		out, err = renderUnattendAnswer(c, firmware)
	case c.TargetOS == "ubuntu" && c.AnswerFormat == "preseed":
		out, err = renderPreseedAnswer(c)
	case c.TargetOS == "debian":
		out, err = renderDebianPreseedAnswer(c)
	case c.TargetOS == "suse":
		out, err = renderSUSEAutoYaSTAnswer(c)
	case c.TargetOS == "ubuntu":
		out, err = renderAutoinstallAnswer(c)
	default:
		out, err = renderKickstartAnswer(c)
	}
	if err != nil {
		return nil, err
	}
	if err := assertNoPlaceholder(out); err != nil {
		return nil, NewErr(CodeTemplate)
	}
	return out, nil
}

// ---- 1) kickstart：kylin / centos-rhel / uos ----

func renderKickstartAnswer(c profileConfig) ([]byte, error) {
	// network 整行由已校验组件拼装（含空格/等号，不能交给 substitute）。
	var networkLine string
	switch c.IPMode {
	case "dhcp":
		networkLine = "network --bootproto=dhcp --hostname=" + c.Hostname
	case "static":
		networkLine = "network --bootproto=static --ip=" + c.StaticIP +
			" --gateway=" + c.Gateway + " --nameserver=" + c.DNS +
			" --netmask=" + c.Netmask + " --hostname=" + c.Hostname
	}
	if err := validateCompositeValue("NETWORK_LINE", networkLine); err != nil {
		return nil, err
	}

	var b strings.Builder
	b.WriteString("# OOB-M1 结构化装机配置模板生成的 kickstart；口令仅以 SHA512-crypt 形式出现。\n")
	b.WriteString("lang " + c.Locale + "\n")
	b.WriteString("keyboard " + c.Keyboard + "\n")
	b.WriteString(networkLine + "\n")
	b.WriteString("url --url=" + c.InstallURL + "\n")
	// RHEL6 世代（Oracle Linux 6 实测）：anaconda 13 把 kickstart 的 install/upgrade
	// 命令当作「本次是装机」的声明；只写 graphical 时会被当成交互式安装继续跑，
	// 现场表现为装机停在 "Storage Device Warning" 等人工点 Yes（无人值守失败）。
	// 显式写 install 再叠加 graphical（安装界面仍为图形）。
	if c.TargetOS == "centos-rhel" && strings.HasPrefix(c.OSVersion, "6") {
		b.WriteString("install\n")
	}
	// 安装方式控件已删除：安装界面由桌面选择内置推导，不再读取老 body 里的
	// install_mode（该字段仅保留兼容，不生效）。无桌面 → text + skipx；
	// 选了桌面（ukui/gnome/ubuntu-desktop）→ graphical，不输出 skipx。
	ksMode := "graphical"
	if c.Desktop == "none" {
		ksMode = "text"
	}
	b.WriteString(ksMode + "\n")
	if ksMode == "text" {
		b.WriteString("skipx\n")
	}
	b.WriteString("rootpw --iscrypted " + c.RootCrypt + "\n")
	// authconfig 在 openEuler 24.03（anaconda 36）中已被移除，继续下发会让安装
	// 在解析 kickstart 时直接终止。rootpw --iscrypted 已足以写入 SHA512-crypt 口令，
	// 不再需要 authconfig 的 enableshadow/passalgo 声明。
	b.WriteString("firewall --disabled\n")
	b.WriteString("selinux --disabled\n")
	b.WriteString("bootloader --location=mbr\n")
	if c.TargetOS == "centos-rhel" && strings.HasPrefix(c.OSVersion, "6") {
		// anaconda 13 的 "Storage Device Warning" 即使在 clearpart --all --initlabel
		// 下也可能弹出；zerombr 强制清空非法分区表，RHEL7+ 已把该命令并入
		// clearpart --initlabel，故只在 el6 输出。
		b.WriteString("zerombr\n")
	}
	b.WriteString("clearpart --all --initlabel\n")
	ksFamily := answerFamily(c)
	ksPlan, err := planForRender(c, ksFamily, renderPlanFirmware(c, FirmwareBIOS))
	if err != nil {
		return nil, err
	}
	switch ksPlan.Mode {
	case PartitionAdvanced:
		// 逐行白名单 / logvol 尺寸 / 族一致性已在 validatePartition 拦截。
		for _, raw := range strings.Split(c.CustomStorage, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" {
				continue
			}
			b.WriteString(line + "\n")
		}
	default:
		for _, line := range kickstartPlanLines(ksPlan) {
			b.WriteString(line + "\n")
		}
	}
	timezoneLine := "timezone " + c.Timezone + " --utc"
	if c.NTP != "" {
		timezoneLine += " --ntpservers=" + c.NTP
	}
	b.WriteString(timezoneLine + "\n")
	// reboot：anaconda 装完自动重启，否则文本/图形界面都会停在
	// "Installation complete. Press ENTER to quit:" 等人工回车，无人值守不成立。
	// 硬件上没有键盘的场景（BMC 控制台/纯串口）就卡死在这一步。
	b.WriteString("reboot\n")
	b.WriteString("%packages\n")
	switch {
	case c.Desktop == "ukui" && c.TargetOS == "kylin":
		// 只读核对 comps-v10-sp4-x86_64.xml：environment id=kylin-desktop-environment
		// 存在；centos-rhel 无该 environment，走自己的 gnome 分支，避免找不到组（T-79）。
		b.WriteString("@^kylin-desktop-environment\n")
	case c.Desktop == "ukui" && c.TargetOS == "uos":
		// UOS 20（UnionTechOS 20 / anaconda 33）的 comps 里既没有 ukui 组，也没有
		// kylin-desktop-environment 环境（实测全库 0 命中）。桌面由 environment
		// `workstation-product-environment`（Display name "Workstation"）承载，
		// 其 grouplist 含 dde（深度桌面环境）、base-x、fonts、multimedia、
		// networkmanager-submodules、print-client、internet-browser 等，是「桌面版」的正解。
		// 若沿用麒麟的环境 id，anaconda 会在包解析阶段报「找不到组」直接失败。
		b.WriteString("@^workstation-product-environment\n")
	case c.Desktop == "gnome" && c.TargetOS == "centos-rhel":
		// RHEL8/CentOS8 起用 environment id `gnome-desktop-environment`（@^ 前缀）；
		// CentOS 7 的 comps 里没有这个 environment，只有 group `gnome-desktop`，
		// 写成 @^gnome-desktop-environment 会被 anaconda 判「找不到组」。
		// 版本只用于在两者之间选组名，不影响其它渲染。
		if strings.HasPrefix(c.OSVersion, "7") {
			b.WriteString("@gnome-desktop\n")
			// CentOS 7 的 gnome-desktop group 不含 X 服务端：只装组的话装完 gdm 起不来，
			// journal 里是 "Failed to execute child process /usr/bin/X (No such file or
			// directory)"，用户只能看到文本控制台。这里显式补 X 服务端与驱动集
			// （xorg-x11-drivers 含 vmware/vesa/evdev 等，VMware 客户机需要 vmware 驱动）。
			b.WriteString("xorg-x11-server-Xorg\n")
			b.WriteString("xorg-x11-xinit\n")
			b.WriteString("xorg-x11-drivers\n")
		} else if strings.HasPrefix(c.OSVersion, "6") {
			// RHEL6 世代（Oracle Linux 6 Server comps 实测）：没有 gnome-desktop 组，
			// 也没有 environment；GNOME2 桌面由 group `basic-desktop`（Display name
			// "Desktop"：gdm/gnome-panel/metacity/nautilus/control-center）承载，
			// X 服务端与驱动在独立的 `x11` 组里。两者都必须显式列出，否则装完
			// 只有文本控制台，或 gdm 因找不到 /usr/bin/X 无法启动。
			b.WriteString("@basic-desktop\n")
			b.WriteString("@x11\n")
			b.WriteString("@fonts\n")
		} else {
			b.WriteString("@^gnome-desktop-environment\n")
		}
	default:
		b.WriteString("@core\n")
	}
	b.WriteString("%end\n")
	doneCmd := kickstartInstallDoneCommand(c)
	// openEuler 24.03 实测：普通 %post 跑在安装 chroot 内，回执没有到达服务端。
	// 追加一段 %post --nochroot，在 anaconda 安装环境里先回执一次；安装环境刚完成
	// HTTP 拉包，网络确定可用。普通 %post 的回执保留作为第二兜底，服务端处理幂等。
	if c.TargetOS == "openeuler" && doneCmd != "" {
		b.WriteString("%post --nochroot\n")
		b.WriteString(doneCmd)
		b.WriteString("%end\n")
	}
	b.WriteString("%post\n")
	b.WriteString("echo \"OOB-M1 structured profile kickstart; OS install progress is not observed by this tool.\"\n")
	// 桌面装机把运行级别落到 graphical；无桌面（none）落到 multi-user（命令行）。
	// kickstart 里的 `graphical` 只表示「安装过程用图形界面」，并不会改装后系统的
	// default.target。实测 CentOS 7.9 装完 GNOME 后 `systemctl get-default` 仍是
	// multi-user.target，重启只能看到文本登录提示，「桌面版」等于没交付；反过来
	// none 若继承 graphical 软链，最小系统开机仍进 gdm，与 text/skipx 语义冲突。
	// UOS/麒麟同样是 systemd 系统、同样不消费 kickstart 的 graphical 作为运行级，
	// 桌面装机必须显式落 default.target，否则装完只有文本登录。
	deskGraphical := c.Desktop != "" && c.Desktop != "none" &&
		(c.TargetOS == "centos-rhel" || c.TargetOS == "uos" || c.TargetOS == "kylin")
	if deskGraphical {
		if c.TargetOS == "centos-rhel" && strings.HasPrefix(c.OSVersion, "6") {
			// RHEL6 世代没有 systemd：默认运行级写在 /etc/inittab 的
			// `id:3:initdefault:`，必须改成 5（graphical）才能开机直接进 gdm；
			// 此时 systemctl 不存在，写 systemd default.target 软链是无意义的。
			b.WriteString("cp -f /etc/inittab /etc/inittab.oob-m1.bak >/dev/null 2>&1 || true\n")
			b.WriteString("sed -i 's/^id:3:initdefault:/id:5:initdefault:/' /etc/inittab >/dev/null 2>&1 || true\n")
			b.WriteString("(grep '^id:' /etc/inittab; ls -l /usr/bin/Xorg 2>/dev/null; command -v gdm-binary gdm 2>/dev/null) > /root/oob-m1-desktop.log 2>&1 || true\n")
		} else {
			// %post 跑在安装 chroot 里，此时 systemd 不是 PID 1，`systemctl set-default`
			// 在部分 anaconda 版本上会直接拒绝（"Running in chroot, ignoring request"），
			// 装完仍是 multi-user.target。所以先建立软链（离线可用），再用 systemctl 复核，
			// 结果写进 /root/oob-m1-desktop.log，现场可直接取证。
			b.WriteString("mkdir -p /etc/systemd/system\n")
			b.WriteString("ln -sfn /lib/systemd/system/graphical.target /etc/systemd/system/default.target\n")
			b.WriteString("systemctl set-default graphical.target >/dev/null 2>&1 || true\n")
			b.WriteString("(readlink -f /etc/systemd/system/default.target; systemctl get-default 2>/dev/null) > /root/oob-m1-desktop.log 2>&1 || true\n")
		}
	} else if c.TargetOS == "centos-rhel" && c.Desktop == "none" && !strings.HasPrefix(c.OSVersion, "6") {
		// 无桌面：显式落到 multi-user.target，不启用图形。el6 默认 id:3 即命令行，
		// 不动 inittab（既有 el6 分支保持原样）。
		b.WriteString("mkdir -p /etc/systemd/system\n")
		b.WriteString("ln -sfn /lib/systemd/system/multi-user.target /etc/systemd/system/default.target\n")
		b.WriteString("systemctl set-default multi-user.target >/dev/null 2>&1 || true\n")
		b.WriteString("(readlink -f /etc/systemd/system/default.target; systemctl get-default 2>/dev/null) > /root/oob-m1-desktop.log 2>&1 || true\n")
	}
	// UEFI 装机的兜底引导路径：anaconda 只会把 shim/grub 装到 EFI/centos（并写一条
	// NVRAM 启动项）。一旦目标机 NVRAM 丢失/未按该启动项排序（现场 VMware EFI 就是
	// 这种情况：上电后固件停在 Boot Manager 菜单等人工回车），固件按默认路径
	// \\EFI\\BOOT\\BOOTX64.EFI 找不到可执行文件，装机结果就无法自启动。
	// 这里把 shim/grub/mm 复制一份到 EFI/BOOT 标准回退位置；/boot/efi 不存在
	// （BIOS 装机）时整段自动跳过，不影响 BIOS 链路。
	b.WriteString("if [ -d /boot/efi/EFI ]; then\n")
	// %post 跑在安装 chroot 里，/boot/efi 在部分 anaconda 版本上并不处于已挂载状态，
	// 此时 cp 只会写进 rootfs 上的空目录，重启后自然看不到 BOOTX64.EFI。这里先确认
	// 挂载状态，能挂就挂、挂不上就按"未挂载"处理并记录，避免静默失败。
	b.WriteString("  uefi_log=/root/oob-m1-uefi-fallback.log\n")
	b.WriteString("  if ! mountpoint -q /boot/efi >/dev/null 2>&1; then\n")
	b.WriteString("    mount /boot/efi >/dev/null 2>&1 || echo \"mount /boot/efi failed\" >> \"$uefi_log\"\n")
	b.WriteString("  fi\n")
	b.WriteString("  mkdir -p /boot/efi/EFI/BOOT\n")
	b.WriteString("  for f in shimx64.efi grubx64.efi mmx64.efi; do\n")
	b.WriteString("    src=\"/boot/efi/EFI/centos/$f\"\n")
	b.WriteString("    [ -f \"$src\" ] || src=\"/boot/efi/EFI/redhat/$f\"\n")
	// 统信 UOS 的 shim/grub 落盘目录不是 centos/redhat（常见为 EFI/uniontech，
	// 本机实测由下面的通配兜底覆盖）；显式列一条已知品牌名，减少对通配的依赖。
	b.WriteString("    [ -f \"$src\" ] || src=\"/boot/efi/EFI/uniontech/$f\"\n")
	// 其余厂商目录名不在已知清单里时，按 ESP 下任意 EFI/<vendor>/<same name> 兜底一次：
	// 只取首个命中，绝不影响上面按品牌优先的顺序。
	b.WriteString("    [ -f \"$src\" ] || src=$(ls /boot/efi/EFI/*/\"$f\" 2>/dev/null | head -n 1)\n")
	b.WriteString("    [ -f \"$src\" ] || continue\n")
	b.WriteString("    case $f in\n")
	b.WriteString("      shimx64.efi) dst=BOOTX64.EFI ;;\n")
	b.WriteString("      grubx64.efi) dst=GRUBX64.EFI ;;\n")
	b.WriteString("      *) dst=MMX64.EFI ;;\n")
	b.WriteString("    esac\n")
	b.WriteString("    cp -f \"$src\" \"/boot/efi/EFI/BOOT/$dst\" >/dev/null 2>&1 && echo \"copied $f -> $dst\" >> \"$uefi_log\" || echo \"copy $f failed\" >> \"$uefi_log\"\n")
	b.WriteString("  done\n")
	// RHEL6 世代（Oracle Linux 6 / CentOS 6）的 UEFI 引导器不是 shim+grubx64，
	// 而是单个 grub.efi（grub 0.97-EFI，装在 EFI/redhat/）。上面的 shimx64/
	// grubx64 循环在 el6 上找不到任何源文件，这里补一条 grub.efi 回退，
	// 仍只在标准回退路径尚不存在时写，绝不覆盖已有的 BOOTX64.EFI。
	b.WriteString("  if [ ! -f /boot/efi/EFI/BOOT/BOOTX64.EFI ] && [ -f /boot/efi/EFI/redhat/grub.efi ]; then\n")
	b.WriteString("    cp -f /boot/efi/EFI/redhat/grub.efi /boot/efi/EFI/BOOT/BOOTX64.EFI >/dev/null 2>&1 && echo \"copied grub.efi -> BOOTX64.EFI\" >> \"$uefi_log\" || echo \"copy grub.efi failed\" >> \"$uefi_log\"\n")
	b.WriteString("  fi\n")
	// 关键：grub 0.97-EFI 是按「自己所在目录」找配置的。只把二进制复制到 EFI/BOOT
	// 而不带配置，实测固件会选中这条回退项却起不来（OL6UEFI 上 Boot0005 失败、
	// 靠 anaconda 的 Boot0004 才起来）。所以同目录补齐 grub.conf/menu.lst，
	// 并在 ESP 根补一份 efidefault（grub.efi 里内置了 (nd)/efidefault 这个查找路径）。
	b.WriteString("  if [ -f /boot/efi/EFI/redhat/grub.efi ]; then\n")
	b.WriteString("    for c in grub.conf menu.lst; do\n")
	b.WriteString("      if [ -f \"/boot/efi/EFI/redhat/$c\" ]; then\n")
	b.WriteString("        cp -f \"/boot/efi/EFI/redhat/$c\" \"/boot/efi/EFI/BOOT/$c\" >/dev/null 2>&1 && echo \"copied $c -> EFI/BOOT/$c\" >> \"$uefi_log\" || echo \"copy $c failed\" >> \"$uefi_log\"\n")
	b.WriteString("      fi\n")
	b.WriteString("    done\n")
	b.WriteString("    cp -f /boot/efi/EFI/redhat/grub.conf /boot/efi/efidefault >/dev/null 2>&1 && echo \"copied grub.conf -> /efidefault\" >> \"$uefi_log\" || echo \"copy efidefault failed\" >> \"$uefi_log\"\n")
	b.WriteString("  fi\n")
	b.WriteString("  ls -l /boot/efi/EFI/BOOT/BOOTX64.EFI >> \"$uefi_log\" 2>&1 || echo \"BOOTX64.EFI missing\" >> \"$uefi_log\"\n")
	b.WriteString("  sync\n")
	// 启动项标签用中性名：同一段代码服务 CentOS 与 Oracle Linux，写死品牌名会误导现场。
	// 路径必须是反斜杠（UEFI FilePathList 的分隔符）：efibootmgr 在 RHEL6 上不会把 '/' 转成 '\'，
	// 用正斜杠写进去固件解析不出来，会静默跳过该项。shell 侧用单引号包住、Go 侧写双反斜杠，
	// 落到 efibootmgr 手上的就是 '\EFI\redhat\grub.efi'。
	// 建新项前先删掉同名旧项，避免反复重装累积一串 'OOB-M1 Linux'。
	b.WriteString("  if command -v efibootmgr >/dev/null 2>&1; then\n")
	b.WriteString("    for n in $(efibootmgr 2>/dev/null | sed -n 's/^Boot\\([0-9A-Fa-f]\\{4\\}\\)\\*\\? OOB-M1 Linux.*/\\1/p'); do efibootmgr -b \"$n\" -B >/dev/null 2>&1 || true; done\n")
	// 指向 redhat/grub.efi 才算真能起：RHEL6 世代的 GRUB 0.97-EFI 只认「自己所在目录」里的
	// grub.conf，把它复制到 EFI/BOOT 后那边起 GRUB 会直接掉到 grub> 提示符（实测）。
	// EFI/BOOT 下没有 grub.efi 的机型才退回 BOOTX64.EFI。
	b.WriteString("    if [ -f /boot/efi/EFI/redhat/grub.efi ]; then efi_loader='\\EFI\\redhat\\grub.efi'; else efi_loader='\\EFI\\BOOT\\BOOTX64.EFI'; fi\n")
	b.WriteString("    efibootmgr -c -l \"$efi_loader\" -L 'OOB-M1 Linux' >/dev/null 2>&1 || true\n")
	b.WriteString("  fi\n")
	b.WriteString("fi\n")
	if doneCmd != "" {
		b.WriteString(doneCmd)
	}
	b.WriteString("%end\n")
	return []byte(b.String()), nil
}

// kickstartInstallDoneCommand 生成「装机完成」回执命令；没有 target_mac 或安装源
// 不是 http(s) 绝对地址时返回空串，绝不生成必然打不通的请求。
// 回执是尽力而为：所有失败都吞掉，不能影响装机；curl/wget 不在时退回 bash /dev/tcp。
func kickstartInstallDoneCommand(c profileConfig) string {
	return installDoneShellCommand(c.TargetMAC, c.InstallURL)
}

// writeKickstartFormPartitions 把表单 GB 字段转成 kickstart 分区指令（GB*1024=MB）。
// 所有数字已由 validProfileSize 校验，无注入面。
func writeKickstartFormPartitions(b *strings.Builder, c profileConfig) {
	boot := c.BootSize
	if boot == 0 {
		boot = 1
	}
	b.WriteString("part /boot --fstype=xfs --size=" + strconv.Itoa(boot*1024) + "\n")
	if c.LVM {
		b.WriteString("part pv.01 --size=1 --grow\n")
		b.WriteString("volgroup vg0 pv.01\n")
		switch {
		case c.RootSize > 0 && c.HomeSize > 0:
			// 另有固定 /home：根分区给固定大小，不再 --grow 抢占剩余空间。
			b.WriteString("logvol / --vgname=vg0 --size=" + strconv.Itoa(c.RootSize*1024) + " --name=root\n")
		case c.RootSize > 0:
			b.WriteString("logvol / --vgname=vg0 --size=" + strconv.Itoa(c.RootSize*1024) + " --grow --name=root\n")
		case c.SwapSize > 0 || c.HomeSize > 0:
			// 根分区未指定大小、但 VG 内已有固定 swap/home：给 1GB 基线后 --grow 吃剩余；
			// anaconda 不接受裸 --grow（logvol 必须带 --size/--percent/--useexisting）。
			b.WriteString("logvol / --vgname=vg0 --size=1024 --grow --name=root\n")
		default:
			// 根分区用满整个卷组：--percent=100 显式声明占比，避免裸 --grow 被 anaconda 拒绝。
			b.WriteString("logvol / --vgname=vg0 --percent=100 --grow --name=root\n")
		}
		if c.SwapSize > 0 {
			b.WriteString("logvol swap --vgname=vg0 --size=" + strconv.Itoa(c.SwapSize*1024) + " --name=swap\n")
		}
		if c.HomeSize > 0 {
			b.WriteString("logvol /home --vgname=vg0 --size=" + strconv.Itoa(c.HomeSize*1024) + " --name=home\n")
		}
		return
	}
	if c.SwapSize > 0 {
		b.WriteString("part swap --fstype=swap --size=" + strconv.Itoa(c.SwapSize*1024) + "\n")
	}
	if c.RootSize > 0 {
		if c.HomeSize > 0 {
			b.WriteString("part / --fstype=xfs --size=" + strconv.Itoa(c.RootSize*1024) + "\n")
		} else {
			b.WriteString("part / --fstype=xfs --size=" + strconv.Itoa(c.RootSize*1024) + " --grow\n")
		}
	} else {
		b.WriteString("part / --fstype=xfs --grow\n")
	}
	if c.HomeSize > 0 {
		b.WriteString("part /home --fstype=xfs --size=" + strconv.Itoa(c.HomeSize*1024) + "\n")
	}
}

// ---- 2) autoinstall：ubuntu（Ubuntu 20.04+ cloud-init / Subiquity） ----

// dedentYAMLBlock 去掉片段里所有非空、非注释行的公共最小缩进，保留相对层级。
// 空行与整行注释不参与缩进计算，也不在结果里输出——把片段贴进骨架时它们只会
// 干扰“缩进代表层级”的判读，且注释掉的分区行不应出现在产物里。
func dedentYAMLBlock(raw string) []string {
	rawLines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	minIndent := -1
	for _, l := range rawLines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		indent := len(l) - len(strings.TrimLeft(l, " \t"))
		if minIndent < 0 || indent < minIndent {
			minIndent = indent
		}
	}
	if minIndent < 0 {
		return nil
	}
	out := make([]string, 0, len(rawLines))
	for _, l := range rawLines {
		if strings.TrimSpace(l) == "" {
			continue
		}
		if len(l) >= minIndent {
			l = l[minIndent:]
		} else {
			l = strings.TrimLeft(l, " \t")
		}
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		out = append(out, strings.TrimRight(l, " \t"))
	}
	return out
}

func renderAutoinstallAnswer(c profileConfig) ([]byte, error) {
	var b strings.Builder
	b.WriteString("#cloud-config\n")
	b.WriteString("autoinstall:\n")
	b.WriteString("  version: 1\n")
	b.WriteString("  interactive-sections: []\n")
	// desktop↔OS 匹配已在 parseProfileConfig fail-closed 校验：只有 ubuntu 能选
	// ubuntu-desktop。选中时在顶层 autoinstall 映射内注入 packages 块式列表安装
	// Ubuntu Desktop；none 时不输出该段，逐字保持既有产物（零回归）。
	// 必须用块式列表，flow map（`{...}`）会产生 "}}" 触发 assertNoPlaceholder。
	if c.Desktop == "ubuntu-desktop" {
		b.WriteString("  packages:\n")
		b.WriteString("    - ubuntu-desktop\n")
	}
	b.WriteString("  locale: " + c.Locale + "\n")
	b.WriteString("  keyboard:\n")
	b.WriteString("    layout: " + c.Keyboard + "\n")
	b.WriteString("    variant: ''\n")
	b.WriteString("  timezone: " + c.Timezone + "\n")
	b.WriteString("  identity:\n")
	b.WriteString("    realname: OOB-M1 User\n")
	// hostname 已过 ipxeSafe（字母数字 . - _ / :），双引号包裹避免 YAML 标量歧义。
	b.WriteString("    hostname: \"" + c.Hostname + "\"\n")
	b.WriteString("    username: oob\n")
	// $6$ crypt 字母表为 ./0-9A-Za-z，YAML 双引号内无需转义。
	b.WriteString("    password: \"" + c.RootCrypt + "\"\n")
	b.WriteString("  ssh:\n")
	b.WriteString("    install-server: true\n")
	b.WriteString("    allow-pw: true\n")
	// apt 源策略（2026-11-21 实机定稿）：默认锁定安装介质本身
	//（file:/cdrom = live 环境的仓库挂载点）。不写这段时 subiquity 的 Mirror
	// 阶段会把源换成官方 geo mirror，curtin 随后的 apt 在无外网环境里反复
	// 解析/连接超时，安装流程整体停在这一步（实机：屏幕停在 Mirror/cmd-apt-config
	// 之后不再推进，NFS 侧零请求但连接仍 Established）。geoip: false 同时禁掉
	// 按地理位置选镜像。
	//
	// 但桌面模式不能锁本地：server ISO 的 pool 只含 server 包，ubuntu-desktop
	// 及其依赖树根本不在里面，锁到 file:/cdrom 会得到一个必然失败的安装。此时
	// 回退到默认官方源，由现场保证 apt 可达（install.go 会同步给出 Warnings）。
	b.WriteString("  apt:\n")
	b.WriteString("    geoip: false\n")
	// 桌面模式（c.Desktop == "ubuntu-desktop"）不写 primary：回退官方源。
	if c.Desktop != "ubuntu-desktop" {
		b.WriteString("    primary:\n")
		b.WriteString("      - arches:\n")
		b.WriteString("          - default\n")
		b.WriteString("        uri: \"file:/cdrom\"\n")
	}
	// 全部用块式 YAML：嵌套 flow map 会产生 "}}" 序列，触发 assertNoPlaceholder。
	b.WriteString("  network:\n")
	b.WriteString("    version: 2\n")
	b.WriteString("    ethernets:\n")
	b.WriteString("      net0:\n")
	b.WriteString("        match:\n")
	b.WriteString("          name: en*\n")
	// 不得写 set-name：subiquity 会把 autoinstall 的 network 段 apply 到
	// 正在运行的 live 系统。NFS 仓库装机时 root 就挂在这张网卡上，一旦
	// 改名（set-name）或重配，客户端内核的 NFS 会整体挂起——表现为服务端
	// 连接还 Established 但零流量，而 guest 里连 ps/pgrep 都跑不完（这两个
	// 二进制本身要从 NFS root 分页加载）。实机已复现此现象。
	if c.IPMode == "dhcp" {
		b.WriteString("        dhcp4: true\n")
	} else {
		b.WriteString("        addresses:\n")
		b.WriteString("          - " + c.StaticIP + "/" + strconv.Itoa(c.NetmaskPrefix) + "\n")
		b.WriteString("        routes:\n")
		b.WriteString("          - to: default\n")
		b.WriteString("            via: " + c.Gateway + "\n")
		b.WriteString("        nameservers:\n")
		b.WriteString("          addresses:\n")
		b.WriteString("            - " + c.DNS + "\n")
	}
	// 不写 late-commands 里的 umount：那是已证伪的修复。late-commands 在
	// /target 的 chroot 内执行，看不到安装器 live 环境的 cdrom.mount，改了也没用；
	// 「装完卡在 Failed unmounting cdrom.mount 不重启」改由 BMC 复位收尾
	// （见 installdone.go 的 schedulePowerCycle）。回执命令仍由 installdone_hook
	// 按需补一节 late-commands。
	b.WriteString("  storage:\n")
	switch c.PartitionMode {
	case PartitionAdvanced:
		// advanced：仅把片段合并进固定骨架的 storage 段，禁止整份 yaml 替换。
		// 片段是 YAML，层级由缩进表达：必须先 dedent 去掉公共最小缩进，再统一补
		// 4 空格。早期实现逐行 TrimSpace，把 config 列表项内的 id/match 全顶到
		// storage 同级，subiquity 读回 schema 不合法（AI-AD-B 整机前发现）。
		for _, line := range dedentYAMLBlock(c.CustomStorage) {
			// 片段里自带 ptable: mbr（kickstart 语义）时安装器必炸，直接拒绝。
			// yaml 列表项形如 "- ptable: mbr"，两种写法都拦。
			if strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- ")) == "ptable: mbr" {
				return nil, NewErr(CodePartitionCurtinStorage)
			}
			b.WriteString("    " + line + "\n")
		}
	default:
		plan, err := planForRender(c, FamilyUbuntuAuto, renderPlanFirmware(c, FirmwareBIOS))
		if err != nil {
			return nil, err
		}
		lines := autoinstallPlanStorageLines(plan)
		if err := validateAutoinstallStorage(plan, lines); err != nil {
			return nil, err
		}
		for _, line := range lines {
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("  shutdown: reboot\n")
	b.WriteString("# OOB-M1: 分区由 PartitionPlan 序列化，几何由产品拥有。\n")
	return []byte(b.String()), nil
}

// ---- 3) preseed：ubuntu + answer_format=preseed ----

func renderPreseedAnswer(c profileConfig) ([]byte, error) {
	var b strings.Builder
	b.WriteString("# OOB-M1 结构化装机配置模板生成的 Debian preseed；口令仅以 SHA512-crypt 形式出现。\n")
	b.WriteString("d-i debian-installer/locale string " + c.Locale + "\n")
	b.WriteString("d-i console-setup/ask_detect boolean false\n")
	b.WriteString("d-i keyboard-configuration/layoutcode string " + c.Keyboard + "\n")
	b.WriteString("d-i time/zone string " + c.Timezone + "\n")
	b.WriteString("d-i clock-setup/utc boolean true\n")
	b.WriteString("d-i clock-setup/ntp boolean false\n")
	b.WriteString("d-i netcfg/get_hostname string " + c.Hostname + "\n")
	b.WriteString("d-i netcfg/get_domain string localdomain\n")
	if c.IPMode == "dhcp" {
		b.WriteString("d-i netcfg/choose_interface select auto\n")
		b.WriteString("d-i netcfg/dhcp_timeout string 60\n")
	} else {
		b.WriteString("d-i netcfg/disable_autoconfig boolean true\n")
		b.WriteString("d-i netcfg/get_ipaddress string " + c.StaticIP + "\n")
		b.WriteString("d-i netcfg/get_netmask string " + c.Netmask + "\n")
		b.WriteString("d-i netcfg/get_gateway string " + c.Gateway + "\n")
		b.WriteString("d-i netcfg/get_nameservers string " + c.DNS + "\n")
		b.WriteString("d-i netcfg/confirm_static boolean true\n")
	}
	b.WriteString("d-i passwd/root-login boolean true\n")
	b.WriteString("d-i passwd/make-user boolean false\n")
	b.WriteString("d-i passwd/root-password-crypted password " + c.RootCrypt + "\n")
	if c.PartitionMode == PartitionAdvanced {
		// advanced：片段合并进固定骨架；确认类无人值守开关仍由骨架兜底。
		for _, raw := range strings.Split(c.CustomStorage, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			b.WriteString(line + "\n")
		}
	} else {
		plan, err := planForRender(c, FamilyUbuntuPreseed, renderPlanFirmware(c, FirmwareBIOS))
		if err != nil {
			return nil, err
		}
		method := "regular"
		if len(plan.LVs) > 0 {
			method = "lvm"
		}
		b.WriteString("d-i partman-auto/method string " + method + "\n")
		for _, line := range preseedPlanRecipeLines(plan) {
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("d-i partman/confirm_write_new_label boolean true\n")
	b.WriteString("d-i partman/choose_partition select finish\n")
	b.WriteString("d-i partman/confirm boolean true\n")
	b.WriteString("d-i partman/confirm_nooverwrite boolean true\n")
	b.WriteString("# OOB-M1: 分区由 PartitionPlan 序列化，几何由产品拥有。\n")
	b.WriteString("d-i finish-install/reboot_in_progress note\n")
	b.WriteString("d-i cdrom-detect/eject boolean true\n")
	return []byte(b.String()), nil
}

// debianXkbKeyboard 把表单键盘值映射为 d-i / xkb 可用布局名。
// 中文（cn）在 d-i 的 xkb 布局里没有对应项，物理键盘实际为 US 布局；
// 其他常见值原样小写下发，未知值回退 us，避免生成 d-i 无法识别的布局卡住安装。
func debianXkbKeyboard(k string) string {
	k = strings.ToLower(strings.TrimSpace(k))
	switch k {
	case "", "us":
		return "us"
	case "cn", "zh", "zh-cn", "zh_cn":
		return "us"
	case "uk":
		return "gb"
	}
	if !ipxeSafe(k) {
		return "us"
	}
	return k
}

// ---- 3b) Debian preseed：debian ----
//
// Debian 与 Ubuntu 都用 d-i，但安装源、包组、分区配方和介质识别不同。本渲染器
// 只生成 Debian 可消费的 d-i 行：mirror 指向 OOB-M1 的 HTTP 安装源目录，包组用
// Debian task（standard / desktop），桌面用 task-desktop，绝不出现 ubuntu-desktop
// / casper / subiquity 等 Ubuntu 专属内容。
func renderDebianPreseedAnswer(c profileConfig) ([]byte, error) {
	mirrorHost, mirrorDir, ok := preseedMirrorFromInstallURL(c.InstallURL)
	if !ok {
		return nil, NewErr(CodeTemplate)
	}
	var b strings.Builder
	b.WriteString("# OOB-M1 结构化装机配置模板生成的 Debian preseed；口令仅以 SHA512-crypt 形式出现。\n")
	// 引导层语言固定 en_US.UTF-8（缺陷 B7-d，决策 D）：本次引导用 netboot 的
	// initrd-netboot.gz，localechooser 只带 en 语言数据，本条写非 en 值会被判
	// "unsupported language" 丢弃并弹「Select a language」（BIOS 文本前端必现）；
	// 实测把 locale 抄进 kernel 行、补 initrd=initrd.img 均无效。目标系统语言
	// 由 late_command 写 /etc/default/locale + locale-gen 落地，两者解耦。
	b.WriteString("d-i debian-installer/locale string en_US.UTF-8\n")
	// 键盘：只写 layoutcode 不够——d-i 仍会进 “Configure the keyboard”。按
	// 官方示例同时写 debian-installer/keymap 与 xkeymap，并关掉自动探测；中文物理
	// 键盘按 US 布局（cn 不是 d-i 的 xkb 布局名）。
	xkb := debianXkbKeyboard(c.Keyboard)
	b.WriteString("d-i console-setup/ask_detect boolean false\n")
	b.WriteString("d-i debian-installer/keymap string " + xkb + "\n")
	b.WriteString("d-i keymap select " + xkb + "\n")
	b.WriteString("d-i keyboard-configuration/xkb-keymap select " + xkb + "\n")
	b.WriteString("d-i keyboard-configuration/layoutcode string " + xkb + "\n")
	b.WriteString("d-i console-setup/layoutcode string " + xkb + "\n")
	b.WriteString("d-i time/zone string " + c.Timezone + "\n")
	b.WriteString("d-i clock-setup/utc boolean true\n")
	b.WriteString("d-i clock-setup/ntp boolean false\n")
	// DHCP 下发的主机名会覆盖 get_hostname；netcfg/hostname 才是强制值，两者同写。
	b.WriteString("d-i netcfg/get_hostname string " + c.Hostname + "\n")
	b.WriteString("d-i netcfg/hostname string " + c.Hostname + "\n")
	b.WriteString("d-i netcfg/get_domain string localdomain\n")
	if c.IPMode == "dhcp" {
		b.WriteString("d-i netcfg/choose_interface select auto\n")
		b.WriteString("d-i netcfg/dhcp_timeout string 60\n")
	} else {
		// B7-c：preseed/url 网络预置下 netcfg 在预置文件加载前就跑完了，静态项
		// 只进 debconf 不生效（官方手册 B.4.3：网络预置在 preseed/url 场景通常
		// 不可用，给的办法是 preseed/run 里重跑 netcfg）。choose_interface 必须
		// 写，否则重跑时没有接口依据会退化探测。
		b.WriteString("d-i netcfg/choose_interface select auto\n")
		b.WriteString("d-i netcfg/disable_autoconfig boolean true\n")
		b.WriteString("d-i netcfg/get_ipaddress string " + c.StaticIP + "\n")
		b.WriteString("d-i netcfg/get_netmask string " + c.Netmask + "\n")
		b.WriteString("d-i netcfg/get_gateway string " + c.Gateway + "\n")
		b.WriteString("d-i netcfg/get_nameservers string " + c.DNS + "\n")
		b.WriteString("d-i netcfg/confirm_static boolean true\n")
		if root := preseedHTTPRoot(c.InstallURL); root != "" {
			b.WriteString("d-i preseed/run string " + root + "/" + preseedNetcfgRerunName + "\n")
		}
	}
	b.WriteString("d-i passwd/root-login boolean true\n")
	b.WriteString("d-i passwd/make-user boolean false\n")
	b.WriteString("d-i passwd/root-password-crypted password " + c.RootCrypt + "\n")

	// Debian 安装源：hostname 不带端口，directory 是 HTTP 根下的安装树目录。
	// c.InstallURL 由 install.go 的 Debian 分支归一为目录 URL，已通过 ipxeSafe /
	// validInstallURL 校验；这里只解析 host / path，不信任 body 内 URL。
	b.WriteString("d-i mirror/protocol string http\n")
	b.WriteString("d-i mirror/country string manual\n")
	b.WriteString("d-i mirror/http/hostname string " + mirrorHost + "\n")
	b.WriteString("d-i mirror/http/directory string " + mirrorDir + "\n")
	b.WriteString("d-i mirror/http/proxy string \n")
	keyURL := "http://" + mirrorHost + strings.TrimRight(mirrorDir, "/") + "/" + repoPublicKeyName
	keyBinURL := "http://" + mirrorHost + strings.TrimRight(mirrorDir, "/") + "/" + repoPublicKeyBinaryName
	// 两个信任库是两个消费者：
	//  - d-i 的 net-retriever 用 gpgv 读 /usr/share/keyrings/archive.gpg（二进制
	//    keyring），它只认 keyring 内的 key；所以把二进制公钥 append 进去，
	//    安装器组件下载才能在 allow_unauthenticated=false 下通过签名校验。
	//  - 装好的系统走 apt，trusted.gpg.d 里的 ASCII .asc 是 apt 的信任源。
	// 任一步 wget 失败都会让后续签名校验明确报错，而不是静默放过。
	b.WriteString("d-i preseed/early_command string sh -c 'wget -qO /tmp/oob-repo-key.gpg " + keyBinURL + "; cat /tmp/oob-repo-key.gpg >> /usr/share/keyrings/archive.gpg; mkdir -p /etc/apt/trusted.gpg.d; wget -qO /etc/apt/trusted.gpg.d/oob-repo.asc " + keyURL + "'\n")
	// netcfg/hostname 在 Debian 12 静态 IP 路径上会被安装器默认值（debian）覆盖，
	// 实测装出的 /etc/hostname 仍是 debian。late_command 在安装收尾强制回写，
	// 保证目标机主机名与准入登记一致；登录提示 / reboot 后仍生效。
	//
	// B7-c 兜底段：preseed/run 重跑 netcfg 属于「让 netcfg 自己写对」，一旦
	// netcfg 仍走 DHCP 分支（接口先被内核 ip= 配好、或重跑时机不巧），目标系统
	// 就又落成 dhcp stanza。late_command 是安装器最后一步，直接按预置值覆写
	// /etc/network/interfaces 与 /etc/resolv.conf，保证静态地址与 DNS 一定落盘。
	// 接口名从 netcfg 已写好的文件里取（默认 ens*/eth*），避免产品侧猜网卡名；
	// 取不到时回退 eth0，绝不写出没有接口名的坏文件。
	lateCmd := "echo " + c.Hostname + " > /etc/hostname; hostname " + c.Hostname
	// 目标系统语言（B7-d 决策 D）：引导层固定 en 以避开 netboot initrd 的语言数据
	// 缺口，模板声明的语言改由这里落地——写 /etc/default/locale 并生成 locale，
	// 保证装出的系统 LANG 与模板一致。en_US.UTF-8 是 d-i 默认，无需额外生成。
	if c.Locale != "" && c.Locale != "en_US.UTF-8" {
		lateCmd += "; echo LANG=" + c.Locale + " > /etc/default/locale" +
			"; grep -q ^" + c.Locale + " /etc/locale.gen || echo \"" + c.Locale + " UTF-8\" >> /etc/locale.gen" +
			"; locale-gen"
	}
	if c.IPMode != "dhcp" {
		// 接口名取 netcfg 已写好的第一个**非 loopback** iface 行：上一版只取
		// 第一个 ^iface 行，命中的是 `iface lo inet loopback`，装出来会变成
		// `iface lo inet static`（真机复验踩到），目标系统开机直接没网。
		lateCmd += "; n=$(grep ^iface /etc/network/interfaces | grep -v loopback | head -n1); set -- $n; n=$2; [ -z \"$n\" ] && n=eth0" +
			"; printf \"auto lo\\niface lo inet loopback\\n\\nauto %s\\niface %s inet static\\n    address " + c.StaticIP +
			"\\n    netmask " + c.Netmask + "\\n    gateway " + c.Gateway + "\\n\" \"$n\" \"$n\" > /etc/network/interfaces" +
			"; echo nameserver " + c.DNS + " > /etc/resolv.conf"
	}
	b.WriteString("d-i preseed/late_command string in-target sh -c '" + lateCmd + "'\n")
	b.WriteString("d-i debian-installer/allow_unauthenticated boolean false\n")
	// 不再把公网 Debian 镜像写进目标系统的 sources.list：用 apt-setup 的 local0
	// 直接登记签名过的本地仓库，服务端 URL + 公钥都由本次安装树提供。
	b.WriteString("d-i apt-setup/use_mirror boolean false\n")
	b.WriteString("d-i apt-setup/services-select multiselect\n")
	b.WriteString("d-i apt-setup/local0/repository string " + strings.TrimRight(c.InstallURL, "/") + "/ " + c.RepoSuite + " main\n")
	b.WriteString("d-i apt-setup/local0/key string " + keyURL + "\n")
	b.WriteString("d-i apt-setup/local0/comment string OOB-M1 local signed repository\n")
	b.WriteString("d-i apt-setup/local0/source boolean false\n")
	// 引导器阶段同样要免交互：否则 install 尾部会停在 “Configuring grub-pc”
	// 让操作员手选设备，整条 preseed 就不再是全自动。BIOS 与 UEFI 的 /dev/sda
	// 都是本机唯一磁盘；only_debian 避免它再去探测其它系统。
	b.WriteString("d-i grub-installer/only_debian boolean true\n")
	b.WriteString("d-i grub-installer/bootdev string /dev/sda\n")

	if c.PartitionMode == PartitionAdvanced {
		for _, raw := range strings.Split(c.CustomStorage, "\n") {
			line := strings.TrimSpace(raw)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			b.WriteString(line + "\n")
		}
	} else {
		plan, err := planForRender(c, FamilyDebianPreseed, renderPlanFirmware(c, FirmwareBIOS))
		if err != nil {
			return nil, err
		}
		method := "regular"
		if len(plan.LVs) > 0 {
			method = "lvm"
		}
		b.WriteString("d-i partman-auto/method string " + method + "\n")
		for _, line := range preseedPlanRecipeLines(plan) {
			b.WriteString(line + "\n")
		}
	}
	b.WriteString("d-i partman/confirm_write_new_label boolean true\n")
	b.WriteString("d-i partman/choose_partition select finish\n")
	b.WriteString("d-i partman/confirm boolean true\n")
	b.WriteString("d-i partman/confirm_nooverwrite boolean true\n")

	// 包组：Debian task 名与 Ubuntu 的 ubuntu-desktop 不同。
	if c.Desktop == "debian-desktop" {
		b.WriteString("tasksel tasksel/first multiselect standard, desktop\n")
	} else {
		b.WriteString("tasksel tasksel/first multiselect standard\n")
	}
	b.WriteString("d-i pkgsel/include string openssh-server\n")
	b.WriteString("d-i pkgsel/upgrade select none\n")
	b.WriteString("d-i finish-install/reboot_in_progress note\n")
	b.WriteString("d-i cdrom-detect/eject boolean true\n")
	b.WriteString("# OOB-M1: Debian 分区由 PartitionPlan 序列化，几何由产品拥有。\n")
	return []byte(b.String()), nil
}

// ---- 3c) SUSE AutoYaST：suse ----
//
// AutoYaST 是 SUSE 自己的 XML schema，既不是 kickstart 的 part/logvol，也不是
// d-i 的 partman 指令。本渲染器只生成 SUSE 安装器可消费的 AutoYaST 文档：
//   - <partitioning> 用 AutoYaST 的 <partition> 列表；
//   - <software><patterns> 用 SUSE pattern 名（enhanced_base / gnome_desktop）；
//   - 用户 / root 口令、时区、语言、键盘、静态网络都走 AutoYaST 节点；
//   - 口令只写 SHA512-crypt 密文，<encrypted>true</encrypted>。
//
// LVM 由计划层决定几何（/boot 物理分区 + PV 上 swap/root），这里只做序列化：
// 物理盘 drive 里出普通分区与带 <lvm_group> 的 PV 分区，卷组再出第二个 drive
// （device=/dev/<vg>）承载各 LV。advanced 片段由现场自写，不走本路径。
func renderSUSEAutoYaSTAnswer(c profileConfig) ([]byte, error) {
	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\"?>\n")
	b.WriteString("<!DOCTYPE profile>\n")
	b.WriteString("<profile xmlns=\"http://www.suse.com/1.0/yast2ns\" xmlns:config=\"http://www.suse.com/1.0/configns\">\n")
	b.WriteString("  <!-- OOB-M1 结构化装机配置模板生成的 SUSE AutoYaST；口令仅以 SHA512-crypt 形式出现。 -->\n")
	// AutoYaST 不是「有分区节点就能装」：必须显式关闭确认，否则安装器在
	// 解析完 profile 后会停在确认页；final_reboot 让全自动安装完直接重启。
	b.WriteString("  <general>\n")
	b.WriteString("    <mode>\n")
	b.WriteString("      <confirm config:type=\"boolean\">false</confirm>\n")
	b.WriteString("      <final_reboot config:type=\"boolean\">true</final_reboot>\n")
	b.WriteString("    </mode>\n")
	// PXE 安装树只含 DVD 内容，没有 update/ 仓库；安装器自更新默认开启，
	// 会去访问 download.opensuse.org，在封闭网段里长时间挂起后中止安装。
	// 显式关闭，和菜单的 self_update=0 形成双保险。
	b.WriteString("    <self_update config:type=\"boolean\">false</self_update>\n")
	// 自建 HTTP 安装树没有 openSUSE 官方 OBS 的 GPG 信任链，ZYpp 校验签名/校验和
	// 失败会直接把整个媒体判为不可访问（现场：repomd.xml 已 200 取到，随后报
	// "Cannot access installation media"，安装无法继续）。AutoYaST 里显式放行。
	b.WriteString("    <signature-handling>\n")
	b.WriteString("      <accept_unsigned_file config:type=\"boolean\">true</accept_unsigned_file>\n")
	b.WriteString("      <accept_file_without_checksum config:type=\"boolean\">true</accept_file_without_checksum>\n")
	b.WriteString("      <accept_verification_failed config:type=\"boolean\">true</accept_verification_failed>\n")
	b.WriteString("      <accept_unknown_gpg_key config:type=\"boolean\">true</accept_unknown_gpg_key>\n")
	b.WriteString("      <accept_non_trusted_gpg_key config:type=\"boolean\">true</accept_non_trusted_gpg_key>\n")
	b.WriteString("      <import_gpg_key config:type=\"boolean\">true</import_gpg_key>\n")
	b.WriteString("    </signature-handling>\n")
	b.WriteString("  </general>\n")

	locale := strings.TrimSuffix(c.Locale, ".UTF-8")
	// Leap 15.6 的 profile.rng 顶层是严格 sequence（元素必须按字母序出现），
	// keyboard 排在 language 之前；写反会被判 "profile failed to validate content"，
	// 安装器随即报 "profile could not be found or retrieved"。
	b.WriteString("  <keyboard>\n")
	b.WriteString("    <keymap>" + xmlEscape(c.Keyboard) + "</keymap>\n")
	b.WriteString("  </keyboard>\n")
	b.WriteString("  <language>\n")
	b.WriteString("    <language>" + xmlEscape(locale) + "</language>\n")
	b.WriteString("  </language>\n")

	b.WriteString("  <networking>\n")
	b.WriteString("    <interfaces config:type=\"list\">\n")
	b.WriteString("      <interface>\n")
	b.WriteString("        <name>eth0</name>\n")
	b.WriteString("        <device>eth0</device>\n")
	b.WriteString("        <startmode>auto</startmode>\n")
	if c.IPMode == "dhcp" {
		b.WriteString("        <bootproto>dhcp</bootproto>\n")
	} else {
		b.WriteString("        <bootproto>static</bootproto>\n")
		b.WriteString("        <ipaddr>" + xmlEscape(c.StaticIP) + "</ipaddr>\n")
		b.WriteString("        <netmask>" + xmlEscape(c.Netmask) + "</netmask>\n")
	}
	b.WriteString("      </interface>\n")
	b.WriteString("    </interfaces>\n")
	// interface 里没有 gateway 字段；默认路由必须写在 routing/routes 的 route 下，
	// 且 route 用 device（不是 interface）指定出口网卡。
	if c.IPMode != "dhcp" && c.Gateway != "" {
		b.WriteString("    <routing>\n")
		b.WriteString("      <routes config:type=\"list\">\n")
		b.WriteString("        <route>\n")
		b.WriteString("          <destination>default</destination>\n")
		b.WriteString("          <gateway>" + xmlEscape(c.Gateway) + "</gateway>\n")
		b.WriteString("          <netmask>" + xmlEscape(c.Netmask) + "</netmask>\n")
		b.WriteString("          <device>eth0</device>\n")
		b.WriteString("        </route>\n")
		b.WriteString("      </routes>\n")
		b.WriteString("    </routing>\n")
	}
	b.WriteString("    <dns>\n")
	b.WriteString("      <hostname>" + xmlEscape(c.Hostname) + "</hostname>\n")
	if c.IPMode != "dhcp" && c.DNS != "" {
		b.WriteString("      <nameservers config:type=\"list\">\n")
		for _, ns := range strings.Split(c.DNS, ",") {
			ns = strings.TrimSpace(ns)
			if ns == "" {
				continue
			}
			b.WriteString("        <nameserver>" + xmlEscape(ns) + "</nameserver>\n")
		}
		b.WriteString("      </nameservers>\n")
	}
	b.WriteString("    </dns>\n")
	b.WriteString("  </networking>\n")

	b.WriteString("  <partitioning config:type=\"list\">\n")
	if c.PartitionMode == PartitionAdvanced {
		// advanced 的用户片段仍以 <partition> 为单位书写；这里统一包进
		// AutoYaST 要求的 drive/partitions，避免把裸 partition 直接放进
		// partitioning（YaST 会判定 schema 不匹配并拒绝整份 profile）。
		// 若用户已经写了 <drive>，则按完整 drive 片段直接插入，保持兼容。
		storage := strings.TrimSpace(c.CustomStorage)
		if strings.Contains(strings.ToLower(storage), "<drive") {
			b.WriteString(storage)
			if !strings.HasSuffix(storage, "\n") {
				b.WriteString("\n")
			}
		} else {
			b.WriteString("    <drive>\n")
			b.WriteString("      <device>/dev/sda</device>\n")
			b.WriteString("      <use>all</use>\n")
			b.WriteString("      <partitions config:type=\"list\">\n")
			b.WriteString(storage)
			if !strings.HasSuffix(storage, "\n") {
				b.WriteString("\n")
			}
			b.WriteString("      </partitions>\n")
			b.WriteString("    </drive>\n")
		}
	} else {
		plan, err := planForRender(c, FamilySuseAutoYaST, renderPlanFirmware(c, FirmwareBIOS))
		if err != nil {
			return nil, err
		}
		b.WriteString("    <drive>\n")
		b.WriteString("      <device>/dev/sda</device>\n")
		b.WriteString("      <use>all</use>\n")
		b.WriteString("      <partitions config:type=\"list\">\n")
		for _, part := range autoyastPlanPartitions(plan) {
			b.WriteString(part)
		}
		// LVM：物理卷要声明 lvm_group，不能带挂载点。
		if autoyastPlanHasLVM(plan) {
			vg := plan.VG
			if vg == "" {
				vg = "vg0"
			}
			for _, p := range plan.Partitions {
				if p.Role == RolePV {
					b.WriteString(autoyastPlanPVPartition(p, vg))
				}
			}
		}
		b.WriteString("      </partitions>\n")
		b.WriteString("    </drive>\n")
		// 卷组是第二个 drive（device 为 /dev/<vg>），逻辑卷用 <lv_name> 标记。
		if autoyastPlanHasLVM(plan) {
			b.WriteString(autoyastPlanLVDrive(plan))
		}
	}
	b.WriteString("  </partitioning>\n")
	b.WriteString("\n")

	b.WriteString("  <software>\n")
	b.WriteString("    <patterns config:type=\"list\">\n")
	b.WriteString("      <pattern>enhanced_base</pattern>\n")
	if c.Desktop == "suse-desktop" {
		b.WriteString("      <pattern>gnome_desktop</pattern>\n")
	}
	b.WriteString("    </patterns>\n")
	b.WriteString("  </software>\n")

	// AutoYaST 的 profile.rng 是按字母顺序排列的 sequence；top-level 元素乱序
	// 会被判 "Extra element ... profile failed to validate content"。因此这里严格
	// 按 general/language/networking/partitioning/software/timezone/users 输出。
	b.WriteString("  <timezone>\n")
	b.WriteString("    <timezone>" + xmlEscape(c.Timezone) + "</timezone>\n")
	b.WriteString("    <hwclock>UTC</hwclock>\n")
	b.WriteString("  </timezone>\n")

	b.WriteString("  <users config:type=\"list\">\n")
	b.WriteString("    <user>\n")
	b.WriteString("      <username>root</username>\n")
	b.WriteString("      <user_password>" + xmlEscape(c.RootCrypt) + "</user_password>\n")
	b.WriteString("      <encrypted config:type=\"boolean\">true</encrypted>\n")
	b.WriteString("      <uid>0</uid>\n")
	b.WriteString("      <gid>0</gid>\n")
	b.WriteString("      <home>/root</home>\n")
	b.WriteString("      <shell>/bin/bash</shell>\n")
	b.WriteString("    </user>\n")
	b.WriteString("  </users>\n")
	b.WriteString("</profile>\n")
	return []byte(b.String()), nil
}

// susePartitionSizes 返回 AutoYaST <size> 的 MB 值；rootMB=0 表示 max（用满剩余）。
// 自动标准分区固定 /boot 1 GB + swap 8 GB + 根用满；自定义表单严格按用户 GB 值，
// 未给 /home 就不建 /home，swap 给 0 就不建 swap（与表单语义一致）。
func susePartitionSizes(c profileConfig) (bootMB, swapMB, rootMB, homeMB int) {
	// openSUSE Leap 15.6 的 enhanced_base 实际安装里 /boot 需求约 2.15 GiB：
	// 1 GiB 报还差约 1.05 GiB，2 GiB 报还差 105.59 MiB。固定给 4 GiB 留足
	// kernel/initrd/rescue 与后续内核更新空间，避免软件选择阶段被 YaST 拦下。
	bootMB = 4096
	if c.PartitionMode == PartitionCustomPlain {
		if c.BootSize > 0 {
			bootMB = c.BootSize * 1024
		}
		if c.SwapSize > 0 {
			swapMB = c.SwapSize * 1024
		}
		if c.RootSize > 0 {
			rootMB = c.RootSize * 1024
		} else if c.HomeSize > 0 {
			// /home 已占固定尺寸时根不能 max，否则根会把盘吃光；给 40 GB 兜底。
			rootMB = 40 * 1024
		}
		if c.HomeSize > 0 {
			homeMB = c.HomeSize * 1024
		}
	} else {
		swapMB = 8192
	}
	return bootMB, swapMB, rootMB, homeMB
}

func susePartitionXML(mount, fs string, sizeMB, nr int) string {
	// AutoYaST 的 <size> 是 STRING 且裸数字按字节解析（"4096" 只得到 4 KiB），
	// 必须带单位。实测 /boot 被建成 1 MiB，YaST 才报 needs 105.59 MiB。
	size := "max"
	if sizeMB > 0 {
		size = strconv.Itoa(sizeMB) + " MB"
	}
	return "      <partition>\n" +
		"        <mount>" + xmlEscape(mount) + "</mount>\n" +
		"        <filesystem config:type=\"symbol\">" + xmlEscape(fs) + "</filesystem>\n" +
		"        <size>" + size + "</size>\n" +
		"        <partition_nr config:type=\"integer\">" + strconv.Itoa(nr) + "</partition_nr>\n" +
		"        <partition_type>primary</partition_type>\n" +
		"      </partition>\n"
}

var xmlEscaper = strings.NewReplacer(
	"&", "&amp;",
	"<", "&lt;",
	">", "&gt;",
	"\"", "&quot;",
	"'", "&apos;",
)

func xmlEscape(s string) string { return xmlEscaper.Replace(s) }

// validateAutoYaSTFragment 校验 advanced 手写片段是一个结构完整的 XML 片段。
// 只允许 <partition> 等分区节点，不允许整份 profile / DOCTYPE / <?xml?> /
// <script> / 外层 <partitioning>：防止把脚本或整份配置塞进分区槽位。
// 用 encoding/xml 做平衡校验，不解析外部实体（Go 默认不展开外部实体）。
func validateAutoYaSTFragment(raw string) error {
	lower := strings.ToLower(raw)
	if strings.Contains(lower, "<!doctype") || strings.Contains(lower, "<?xml") ||
		strings.Contains(lower, "<script") || strings.Contains(lower, "<profile") ||
		strings.Contains(lower, "<partitioning") {
		return NewErr(CodeTemplate)
	}
	dec := xml.NewDecoder(strings.NewReader("<root>" + raw + "</root>"))
	depth, elems := 0, 0
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return NewErr(CodeTemplate)
		}
		switch tok.(type) {
		case xml.StartElement:
			depth++
			elems++
		case xml.EndElement:
			depth--
			if depth < 0 {
				return NewErr(CodeTemplate)
			}
		}
	}
	if depth != 0 || elems < 2 {
		return NewErr(CodeTemplate)
	}
	return nil
}

// preseedNetcfgRerunName 是随包下发的 d-i preseed/run 脚本产物名。纯文本自研
// 脚本，落在已注册的 /boot/ 只读前缀内，按 manifest 精确名分发。
const preseedNetcfgRerunName = "boot/preseed-netcfg-rerun.sh"

// preseedNetcfgRerunScript 是 B7-c 的官方解法最小实现：preseed/url 场景下
// netcfg 在预置文件加载前已经跑完，静态项不生效；在 preseed/run 里重跑
// kill-all-dhcp + netcfg，netcfg 才会读到 preseed 的静态值并写进目标系统。
var preseedNetcfgRerunScript = []byte("#!/bin/sh\n" +
	"# OOB-M1: 由 preseed/run 触发，用预置里的静态网络值重跑 netcfg。\n" +
	"kill-all-dhcp\n" +
	"netcfg\n")

// preseedHTTPRoot 从安装源目录 URL 取 scheme://host[:port]，用于拼 preseed/run
// 指向数据面固定路径的地址。解析不出 scheme/host 时返回空串，调用方跳过该行，
// 绝不写出半截 URL。
func preseedHTTPRoot(raw string) string {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// preseedMirrorFromInstallURL 把安装源 URL 拆成 d-i mirror 需要的 host / directory。
// 允许目录 URL（/iso/<sha12>/）与整盘 ISO URL（/iso/<sha12>/x.iso）：后者取所在目录。
// 只接受 http(s) 且 host / path 非空；调用方已通过 validInstallURL 校验原始 URL。
func preseedMirrorFromInstallURL(raw string) (host, dir string, ok bool) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "", "", false
	}
	p := u.Path
	if p == "" || p == "/" {
		return "", "", false
	}
	if strings.HasSuffix(strings.ToLower(p), ".iso") {
		if i := strings.LastIndex(p, "/"); i > 0 {
			p = p[:i]
		}
	}
	if p == "" {
		return "", "", false
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	// d-i 的 mirror/http/hostname 只接受一个 host 字段；OOB-M1 若不在 80 端口，
	// 把 host:port 一起写进该字段（apt-setup 会拼成 http://host:port/dir），
	// 不依赖未必存在的 mirror/http/port 问题项。
	return u.Host, p, true
}

// ---- 4) unattend：windows（最小 UEFI 三分区 + 随机一次性管理员口令） ----

// 随机口令只含 XML 文本/属性及 cmd.exe 均无需转义的字符（无 & < > " ' % ^ !）。
// 字母表**刻意不含 '@'**：'@@' 是 @@KEY@@ 占位符的标记，生成的口令若恰好出现
// 相邻两个 '@'，会被 renderProfileAnswer 末尾的 assertNoPlaceholder 误判为
// "未替换占位符" 并归一成 T-79（Windows 一键装机偶发失败根因）。
// 移除 '@' 不影响口令强度（仍有 5 个可选符号、16 位、四类字符各至少一个），
// 也不改变 PrepareInstall / renderProfileAnswer 的语义与错误码。
const (
	winPassLower  = "abcdefghijkmnopqrstuvwxyz"
	winPassUpper  = "ABCDEFGHJKLMNPQRSTUVWXYZ"
	winPassDigit  = "23456789"
	winPassSymbol = "#$*+="
	winPassAll    = winPassLower + winPassUpper + winPassDigit + winPassSymbol
)

// randomWindowsPassword 用 crypto/rand 生成 16 字符一次性口令，保证四类字符各至少一个，
// 并做无偏洗牌，避免可预测位置。仅存活于本次渲染内存。
func randomWindowsPassword() (string, error) {
	buf := make([]byte, 0, 16)
	for _, class := range []string{winPassLower, winPassUpper, winPassDigit, winPassSymbol} {
		idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(class))))
		if err != nil {
			return "", err
		}
		buf = append(buf, class[idx.Int64()])
	}
	for len(buf) < 16 {
		idx, err := rand.Int(rand.Reader, big.NewInt(int64(len(winPassAll))))
		if err != nil {
			return "", err
		}
		buf = append(buf, winPassAll[idx.Int64()])
	}
	for i := len(buf) - 1; i > 0; i-- {
		idx, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
		if err != nil {
			return "", err
		}
		j := idx.Int64()
		buf[i], buf[j] = buf[j], buf[i]
	}
	return string(buf), nil
}

// windowsComputerName 按 Windows 计算机名约束校验：<=15 字节、仅字母数字/连字符/下划线；
// 空格与 {}[]|~\\^':;?!@"#$%`()+,.*& 等非法字符一律回退 OOB-WIN。
func windowsComputerName(v string) string {
	if v == "" || len(v) > 15 {
		return "OOB-WIN"
	}
	for i := 0; i < len(v); i++ {
		c := v[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return "OOB-WIN"
		}
	}
	return v
}

// windowsTimeZone 只白名单映射 Asia/Shanghai；其他时区降级并在产物中留注释。
func windowsTimeZone(tz string) (string, bool) {
	if tz == "Asia/Shanghai" {
		return "China Standard Time", true
	}
	return "China Standard Time", false
}

const winCompNS = " processorArchitecture=\"amd64\" publicKeyToken=\"31bf3856ad364e35\" language=\"neutral\" versionScope=\"nonSxS\" xmlns:wcm=\"http://schemas.microsoft.com/WMIConfig/2002/State\" xmlns:xsi=\"http://www.w3.org/2001/XMLSchema-instance\""

// writeWinCreatePartitions 输出 custom 模式的 CreatePartitions：EFI(Order1/100MB)
// 与 MSR(Order2/128MB) 固定原样；用户分区 Order=i+3，size_gb=0 → Extend，
// 否则 Size=size_gb*1024（GB→MB）。Type 映射为 Windows 的 Primary/Recovery。
func writeWinCreatePartitions(b *strings.Builder, parts []winPartition) {
	b.WriteString("            <CreatePartition wcm:action=\"add\">\n")
	b.WriteString("              <Order>1</Order>\n")
	b.WriteString("              <Type>EFI</Type>\n")
	b.WriteString("              <Size>100</Size>\n")
	b.WriteString("            </CreatePartition>\n")
	b.WriteString("            <CreatePartition wcm:action=\"add\">\n")
	b.WriteString("              <Order>2</Order>\n")
	b.WriteString("              <Type>MSR</Type>\n")
	b.WriteString("              <Size>128</Size>\n")
	b.WriteString("            </CreatePartition>\n")
	for i, part := range parts {
		sizeGB, _ := validProfileSize(part.SizeGB) // parseProfileConfig 已校验
		b.WriteString("            <CreatePartition wcm:action=\"add\">\n")
		b.WriteString("              <Order>" + strconv.Itoa(i+3) + "</Order>\n")
		if part.Type == "recovery" {
			b.WriteString("              <Type>Recovery</Type>\n")
		} else {
			b.WriteString("              <Type>Primary</Type>\n")
		}
		if sizeGB == 0 {
			b.WriteString("              <Extend>true</Extend>\n")
		} else {
			b.WriteString("              <Size>" + strconv.Itoa(sizeGB*1024) + "</Size>\n")
		}
		b.WriteString("            </CreatePartition>\n")
	}
}

// writeWinModifyPartitions 输出 custom 模式的 ModifyPartitions：EFI/MSR 原样；
// 用户分区 Order/PartitionID=i+3；primary 输出 Format/可选 Label/Letter，
// recovery 不输出 Format/Label/Letter（仅 Order 与 PartitionID）。
func writeWinModifyPartitions(b *strings.Builder, parts []winPartition) {
	b.WriteString("            <ModifyPartition wcm:action=\"add\">\n")
	b.WriteString("              <Order>1</Order>\n")
	b.WriteString("              <PartitionID>1</PartitionID>\n")
	b.WriteString("              <Format>FAT32</Format>\n")
	b.WriteString("              <Label>System</Label>\n")
	b.WriteString("            </ModifyPartition>\n")
	b.WriteString("            <ModifyPartition wcm:action=\"add\">\n")
	b.WriteString("              <Order>2</Order>\n")
	b.WriteString("              <PartitionID>2</PartitionID>\n")
	b.WriteString("            </ModifyPartition>\n")
	for i, part := range parts {
		b.WriteString("            <ModifyPartition wcm:action=\"add\">\n")
		b.WriteString("              <Order>" + strconv.Itoa(i+3) + "</Order>\n")
		b.WriteString("              <PartitionID>" + strconv.Itoa(i+3) + "</PartitionID>\n")
		if part.Type == "primary" {
			format := "NTFS"
			if part.FS == "fat32" {
				format = "FAT32"
			}
			b.WriteString("              <Format>" + format + "</Format>\n")
			if part.Label != "" {
				b.WriteString("              <Label>" + part.Label + "</Label>\n")
			}
			b.WriteString("              <Letter>" + part.Letter + "</Letter>\n")
		}
		b.WriteString("            </ModifyPartition>\n")
	}
}

func renderUnattendAnswer(c profileConfig, firmware string) ([]byte, error) {
	// 模板给了管理员口令就用它：装完即可用该口令登录，首登也不再轮换
	// （轮换依赖首登成功，登不进去就成死锁，且轮换值无人可知）。
	// 未给口令时保持旧行为：随机一次性口令 + 首登轮换，逐字节零回归。
	initialPass := c.WinAdminPassword
	rotatePass := ""
	if initialPass == "" {
		var err error
		initialPass, err = randomWindowsPassword()
		if err != nil {
			return nil, NewErr(CodeTemplate)
		}
		rotatePass, err = randomWindowsPassword()
		if err != nil {
			return nil, NewErr(CodeTemplate)
		}
	}
	name := windowsComputerName(c.Hostname)
	tz, tzMapped := windowsTimeZone(c.Timezone)
	// auto（含缺省字段 / 空数组）走既有三分区渲染，逐字节零回归；
	// 只有 windows+custom 且校验通过的非空数组才走用户分区渲染。
	customWinParts := c.WinPartitionMode == "custom" && len(c.WinPartitions) > 0

	var b strings.Builder
	b.WriteString("<?xml version=\"1.0\" encoding=\"utf-8\"?>\n")
	b.WriteString("<unattend xmlns=\"urn:schemas-microsoft-com:unattend\" xmlns:wcm=\"http://schemas.microsoft.com/WMIConfig/2002/State\" xmlns:xsi=\"http://www.w3.org/2001/XMLSchema-instance\">\n")
	// 本文件是「首次启动应答」：DISM 路线下 setup.exe 不消费安装前初始化阶段（WinPE
	// 专用 pass），该段在本路线不生效；镜像由 install.bat 用 dism /apply-image 落盘，
	// 本应答只在目标机首次启动时被 C:\Windows\Panther\unattend.xml 读取，
	// 应用 specialize（计算机名/时区/网络/产品密钥）与 oobeSystem（OOBE/管理员口令）。
	// 安全取舍：表单 root_password 是明文，绝不写入应答文件（HTTP 分发 + 缓存）；
	// Windows 专用 win_admin_password 是显式选择的口令，写入后用后即删本文件。
	b.WriteString("  <!-- First-boot answer file: applied at specialize/oobeSystem after DISM apply-image; the WinPE-only setup pass is intentionally omitted on this route. -->\n")
	if c.WinAdminPassword != "" {
		b.WriteString("  <!-- Administrator password comes from the template field win_admin_password; it is NOT rotated at first logon, and this file is deleted after first logon. -->\n")
	} else {
		b.WriteString("  <!-- Windows admin password is NOT preset from the form; the form value is ignored. -->\n")
		b.WriteString("  <!-- A random one-time password is rotated at first logon and this file is deleted; set a permanent password manually or by domain policy. -->\n")
	}
	// Disk layout 注释分两态：auto=固定三分区；custom=EFI+MSR 固定加用户分区。
	// 分区由 install.bat 的 diskpart 脚本完成，本应答不再声明 DiskConfiguration/InstallTo。
	if customWinParts {
		b.WriteString("  <!-- Disk layout is custom: fixed EFI and MSR plus user partitions from the form (created by diskpart in install.bat). -->\n")
	} else {
		b.WriteString("  <!-- Disk layout is the minimal UEFI three-partition GPT scheme; form root_size is not used because the primary partition extends. -->\n")
	}
	if !tzMapped {
		b.WriteString("  <!-- Timezone is outside the whitelist and fell back to China Standard Time. -->\n")
	}

	b.WriteString("  <settings pass=\"specialize\">\n")
	b.WriteString("    <component name=\"Microsoft-Windows-Shell-Setup\"" + winCompNS + ">\n")
	b.WriteString("      <ComputerName>" + name + "</ComputerName>\n")
	b.WriteString("      <TimeZone>" + tz + "</TimeZone>\n")
	// 产品密钥**不**写进应答文件：Microsoft-Windows-Shell-Setup\ProductKey 在
	// Server 2019 上不被接受，首启 setup 会把整份 specialize 应答判为无效
	// （2026-12-03 整机实测 setuperr.log：SMI results dump … /settings/ProductKey
	// 后接 hrResult=0x80220006「provided unattend file is not valid」，安装直接中止）。
	// 密钥只走一条路：install.bat 里 dism /image:C:\ /Set-ProductKey 离线写入 WIM。
	b.WriteString("    </component>\n")
	// DHCP 模式不再输出 TCPIP 组件：Windows 装完默认就是 DHCP，而写死
	// <Identifier>Ethernet</Identifier> 与镜像里的网卡别名对不上时，specialize 的
	// NETIOUGC.EXE 会报「Unable to transition to subkey 'Ethernet' …: 0x57」
	// （2026-12-03 首启 UnattendGC 实测），网络设置整段不生效且留下噪声错误。
	// 静态 IP 仍必须显式下发，保持既有行为不变。
	if c.IPMode == "static" {
		b.WriteString("    <component name=\"Microsoft-Windows-TCPIP\"" + winCompNS + ">\n")
		b.WriteString("      <Interfaces><Interface wcm:action=\"add\">\n")
		// 静态地址依赖网卡别名与 "Ethernet" 一致；不一致时该段不生效（见上）。
		b.WriteString("        <Identifier>Ethernet</Identifier>\n")
		b.WriteString("        <Ipv4Settings>\n")
		b.WriteString("          <DhcpEnabled>false</DhcpEnabled>\n")
		b.WriteString("        </Ipv4Settings>\n")
		b.WriteString("        <UnicastIpAddresses>\n")
		b.WriteString("          <IpAddress Address=\"" + c.StaticIP + "/" + strconv.Itoa(c.NetmaskPrefix) + "\"/>\n")
		b.WriteString("        </UnicastIpAddresses>\n")
		b.WriteString("        <Routes>\n")
		b.WriteString("          <Route wcm:action=\"add\">\n")
		b.WriteString("            <Identifier>0</Identifier>\n")
		b.WriteString("            <Prefix>0</Prefix>\n")
		b.WriteString("            <NextHopAddress>" + c.Gateway + "</NextHopAddress>\n")
		b.WriteString("          </Route>\n")
		b.WriteString("        </Routes>\n")
		b.WriteString("      </Interface></Interfaces>\n")
		b.WriteString("    </component>\n")
	}
	if c.IPMode == "static" {
		b.WriteString("    <component name=\"Microsoft-Windows-DNS-Client\"" + winCompNS + ">\n")
		b.WriteString("      <Interfaces><Interface wcm:action=\"add\">\n")
		b.WriteString("        <Identifier>Ethernet</Identifier>\n")
		b.WriteString("        <DNSServerSearchOrder>\n")
		b.WriteString("          <IpAddress wcm:action=\"add\" wcm:keyValue=\"1\">" + c.DNS + "</IpAddress>\n")
		b.WriteString("        </DNSServerSearchOrder>\n")
		b.WriteString("      </Interface></Interfaces>\n")
		b.WriteString("    </component>\n")
	}
	b.WriteString("  </settings>\n")

	b.WriteString("  <settings pass=\"oobeSystem\">\n")
	b.WriteString("    <component name=\"Microsoft-Windows-Shell-Setup\"" + winCompNS + ">\n")
	b.WriteString("      <OOBE>\n")
	b.WriteString("        <HideEULAPage>true</HideEULAPage>\n")
	b.WriteString("        <HideOnlineAccountScreens>true</HideOnlineAccountScreens>\n")
	b.WriteString("        <HideLocalAccountScreen>true</HideLocalAccountScreen>\n")
	b.WriteString("        <ProtectYourPC>3</ProtectYourPC>\n")
	b.WriteString("        <NetworkLocation>Work</NetworkLocation>\n")
	b.WriteString("      </OOBE>\n")
	b.WriteString("      <UserAccounts><AdministratorPassword>\n")
	b.WriteString("        <Value>" + initialPass + "</Value>\n")
	b.WriteString("        <PlainText>true</PlainText>\n")
	b.WriteString("      </AdministratorPassword></UserAccounts>\n")
	b.WriteString("      <FirstLogonCommands>\n")
	order := 1
	if rotatePass != "" {
		b.WriteString("        <SynchronousCommand wcm:action=\"add\">\n")
		b.WriteString("          <Order>1</Order>\n")
		b.WriteString("          <CommandLine>cmd.exe /c net user Administrator " + rotatePass + "</CommandLine>\n")
		b.WriteString("          <Description>Rotate one-time administrator password</Description>\n")
		b.WriteString("        </SynchronousCommand>\n")
		order = 2
	}
	b.WriteString("        <SynchronousCommand wcm:action=\"add\">\n")
	b.WriteString("          <Order>" + strconv.Itoa(order) + "</Order>\n")
	b.WriteString("          <CommandLine>cmd.exe /c del /f /q C:\\Windows\\Panther\\Unattend.xml</CommandLine>\n")
	b.WriteString("          <Description>Remove unattend answer file</Description>\n")
	b.WriteString("        </SynchronousCommand>\n")
	b.WriteString("      </FirstLogonCommands>\n")
	b.WriteString("    </component>\n")
	// 语言组件只在模板显式给了 locale 时写：UILanguage/SystemLocale/UserLocale 取镜像
	// 自带的那套（zh_CN.UTF-8 → zh-CN），InputLocale 取键盘枚举。三者齐了首启才不会
	// 停在「你好 / 区域语言」页；空值时一个字符都不写，产物与改造前一致。
	// 反例（2026-12-03 实测）：硬编码 en-US 打在中文介质上 → MUIUNATTEND.EXE
	// 「Failed to set UILanguage value to en-US. Error 2」，语言页照样弹。
	if tag, input, okIntl := winIntlSettings(c.Locale, c.Keyboard); okIntl {
		b.WriteString("    <component name=\"Microsoft-Windows-International-Core\"" + winCompNS + ">\n")
		b.WriteString("      <InputLocale>" + input + "</InputLocale>\n")
		b.WriteString("      <SystemLocale>" + tag + "</SystemLocale>\n")
		b.WriteString("      <UILanguage>" + tag + "</UILanguage>\n")
		b.WriteString("      <UserLocale>" + tag + "</UserLocale>\n")
		b.WriteString("    </component>\n")
	}
	b.WriteString("  </settings>\n")
	b.WriteString("</unattend>\n")
	return []byte(b.String()), nil
}

// renderAnswerBody 是老纯文本 answer body 的渲染路径：与 renderTemplate 完全
// 同一套白名单/复合占位符/substitute/断言口径，只是模板正文来自 body。
func renderAnswerBody(body []byte, vars map[string]string) ([]byte, error) {
	full, err := resolveTemplateVars(vars)
	if err != nil {
		return nil, err
	}
	composites, err := compositeForRender(full)
	if err != nil {
		return nil, err
	}
	text, err := applyCompositePlaceholders(string(body), composites)
	if err != nil {
		return nil, err
	}
	out, err := substitute(text, full)
	if err != nil {
		return nil, NewErr(CodeTemplate)
	}
	if err := assertNoPlaceholder([]byte(out)); err != nil {
		return nil, NewErr(CodeTemplate)
	}
	return []byte(out), nil
}

// ---- 纯 Go Drepper SHA512-crypt（零新增依赖，openssl passwd -6 兼容） ----

const (
	cryptB64    = "./0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	cryptRounds = 5000
)

// cryptOrder 是 SHA-512 的 22 组三字节索引（最后一组只用前 2 个字符）。
var cryptOrder = [22][3]int{
	{0, 21, 42}, {22, 43, 1}, {44, 2, 23}, {3, 24, 45}, {25, 46, 4},
	{47, 5, 26}, {6, 27, 48}, {28, 49, 7}, {50, 8, 29}, {9, 30, 51},
	{31, 52, 10}, {53, 11, 32}, {12, 33, 54}, {34, 55, 13}, {56, 14, 35},
	{15, 36, 57}, {37, 58, 16}, {59, 17, 38}, {18, 39, 60}, {40, 61, 19},
	{62, 20, 41}, {-1, -1, 63},
}

func sha512Parts(parts ...[]byte) []byte {
	h := sha512.New()
	for _, p := range parts {
		_, _ = h.Write(p)
	}
	return h.Sum(nil)
}

func repeatToLength(src []byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = src[i%len(src)]
	}
	return out
}

// sha512Crypt 实现 Drepper SHA-crypt $6$：salt 截断 16 字符、5000 轮、自定义
// base64 字母表。与 `openssl passwd -6 -salt <salt> <password>` 逐字一致。
func sha512Crypt(password, salt string) (string, error) {
	if password == "" || len(password) > 128 || salt == "" {
		return "", NewErr(CodeTemplate)
	}
	if len(salt) > 16 {
		salt = salt[:16]
	}
	for i := 0; i < len(salt); i++ {
		if strings.IndexByte(cryptB64, salt[i]) < 0 {
			return "", NewErr(CodeTemplate)
		}
	}
	pb, sb := []byte(password), []byte(salt)

	// digest A：password + salt，随后追加 digest B 的重复块与长度位序列。
	digestB := sha512Parts(pb, sb, pb)
	h := sha512.New()
	_, _ = h.Write(pb)
	_, _ = h.Write(sb)
	for i := 0; i < len(pb); i += 64 {
		n := len(pb) - i
		if n > 64 {
			n = 64
		}
		_, _ = h.Write(digestB[:n])
	}
	for cnt := len(pb); cnt > 0; cnt >>= 1 {
		if cnt&1 != 0 {
			_, _ = h.Write(digestB)
		} else {
			_, _ = h.Write(pb)
		}
	}
	digestA := h.Sum(nil)

	// P：password 重复 len(password) 次后取摘要，再按长度循环展开。
	h = sha512.New()
	for i := 0; i < len(pb); i++ {
		_, _ = h.Write(pb)
	}
	pBytes := repeatToLength(h.Sum(nil), len(pb))

	// S：salt 重复 16 + A[0] 次后取摘要，再按 salt 长度循环展开。
	h = sha512.New()
	for i := 0; i < 16+int(digestA[0]); i++ {
		_, _ = h.Write(sb)
	}
	sBytes := repeatToLength(h.Sum(nil), len(sb))

	c := append([]byte(nil), digestA...)
	for round := 0; round < cryptRounds; round++ {
		h = sha512.New()
		if round&1 != 0 {
			_, _ = h.Write(pBytes)
		} else {
			_, _ = h.Write(c)
		}
		if round%3 != 0 {
			_, _ = h.Write(sBytes)
		}
		if round%7 != 0 {
			_, _ = h.Write(pBytes)
		}
		if round&1 != 0 {
			_, _ = h.Write(c)
		} else {
			_, _ = h.Write(pBytes)
		}
		c = h.Sum(nil)
	}

	var out strings.Builder
	out.Grow(86)
	for _, g := range cryptOrder {
		var b2, b1 byte
		if g[0] >= 0 {
			b2 = c[g[0]]
		}
		if g[1] >= 0 {
			b1 = c[g[1]]
		}
		w := uint32(b2)<<16 | uint32(b1)<<8 | uint32(c[g[2]])
		for i := 0; i < 4; i++ {
			out.WriteByte(cryptB64[w&0x3f])
			w >>= 6
		}
	}
	return "$6$" + salt + "$" + out.String()[:86], nil
}

// randomCryptSalt 用 crypto/rand 生成 16 个 crypt base64 字符（每字节取低 6 位，
// 无偏），绝不复用固定 salt。
func randomCryptSalt() (string, error) {
	buf := make([]byte, 16)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	for i := range buf {
		buf[i] = cryptB64[buf[i]&0x3f]
	}
	return string(buf), nil
}

// hashPasswordSHA512 生成带随机 salt 的 $6$ 密文。
func hashPasswordSHA512(password string) (string, error) {
	salt, err := randomCryptSalt()
	if err != nil {
		return "", err
	}
	return sha512Crypt(password, salt)
}

// HashAnswerRootPassword 供 Web 层二次确认片段使用：把结构化 body 中的明文
// 口令预先转成 $6$ 密文，避免明文进入 HTML 隐藏域 / HTTP 响应。
// renderProfileAnswer 对合法 $6$ 值幂等，不会二次哈希。
func HashAnswerRootPassword(password string) (string, error) {
	return hashPasswordSHA512(password)
}

// validCryptHash 判断字符串是否已是规范 $6$<salt>$<86 字符密文>，用于幂等
// （同一份已加密口令重新渲染不会二次哈希，也不产生任何明文副本）。
// Web 层二次确认脱敏必须复用本口径：仅 HasPrefix("$6$") 太弱，会把
// "$6$MyPlaintext" 这类「以 $6$ 开头的明文」误判为已加密。
func validCryptHash(v string) bool {
	return IsValidCryptHash(v)
}

// IsValidCryptHash 是 validCryptHash 的导出别名（单一实现，杜绝两套口径）。
func IsValidCryptHash(v string) bool {
	if !strings.HasPrefix(v, "$6$") {
		return false
	}
	rest := strings.TrimPrefix(v, "$6$")
	i := strings.IndexByte(rest, '$')
	if i < 1 || i > 16 {
		return false
	}
	hash := rest[i+1:]
	if len(hash) != 86 {
		return false
	}
	for j := 0; j < i; j++ {
		if strings.IndexByte(cryptB64, rest[j]) < 0 {
			return false
		}
	}
	for j := 0; j < len(hash); j++ {
		if strings.IndexByte(cryptB64, hash[j]) < 0 {
			return false
		}
	}
	return true
}
