package pxe

import (
	"strconv"
	"strings"
)

// partition_mode.go —— 四分区模式归一化、互斥/缺参校验与高级手写模板常量。
//
// 四种模式（Linux 链路；Windows 分区逻辑不动）：
//   - auto_plain：自动分区（标准），整盘交给安装器直分区；
//   - auto_lvm：自动分区（LVM autopart），整盘交给安装器建 LVM；
//   - custom_plain：自定义标准分区（表单），按表单尺寸拼分区；
//   - advanced：高级手写分区指令，按族语法白名单放行片段。
//
// 旧 body（partition=auto|custom + lvm 布尔 + custom_part 文本）在解析阶段
// 自动映射到新模式，可直接回存，向下兼容。

const (
	PartitionAutoPlain   = "auto_plain"
	PartitionAutoLVM     = "auto_lvm"
	PartitionCustomPlain = "custom_plain"
	PartitionAdvanced    = "advanced"
)

var validPartitionModes = map[string]bool{
	PartitionAutoPlain:   true,
	PartitionAutoLVM:     true,
	PartitionCustomPlain: true,
	PartitionAdvanced:    true,
}

// normalizePartitionMode 把旧字段组合映射到四模式；显式 partition_mode 优先。
// 必须在 parseProfileConfig 算完 UseFormPartition / LegacyPart / LVM 之后调用。
func normalizePartitionMode(c *profileConfig) {
	if c.PartitionMode != "" {
		return // 显式模式已在 parse 层过枚举校验
	}
	switch {
	case c.FormSizesPresent:
		// 出现过任一尺寸字段（含 "0"=用满剩余）即按自定义表单处理。
		c.PartitionMode = PartitionCustomPlain
	case c.Partition == "custom" && strings.TrimSpace(rawFragment(*c)) != "":
		c.PartitionMode = PartitionAdvanced
	case c.Partition == "custom":
		c.PartitionMode = PartitionCustomPlain
	case c.LVM:
		c.PartitionMode = PartitionAutoLVM
	default:
		c.PartitionMode = PartitionAutoPlain
	}
}

// validatePartition 在渲染前做互斥 / 缺参 / 族语法校验。
// 校验只判结构与语法，不回显用户输入值（pxe 包口径）。
func validatePartition(c profileConfig) error {
	family := answerFamily(c)
	if family == FamilyWindows {
		return nil // Windows 分区链路本轮不动
	}

	// V1：模式枚举合法。
	if !validPartitionModes[c.PartitionMode] {
		return NewErr(CodeTemplate)
	}

	hasFormSizes := c.RootSize > 0 || c.BootSize > 0 || c.SwapSize > 0 || c.HomeSize > 0
	hasFragment := strings.TrimSpace(c.LegacyPart) != "" || strings.TrimSpace(c.CustomStorage) != ""

	// V2：自动档禁止携带表单尺寸 / 手写片段。
	if (c.PartitionMode == PartitionAutoPlain || c.PartitionMode == PartitionAutoLVM) &&
		(hasFormSizes || hasFragment) {
		return NewErr(CodeTemplate)
	}

	// V3：非 advanced 模式禁止携带手写片段。
	if c.PartitionMode != PartitionAdvanced && hasFragment {
		return NewErr(CodeTemplate)
	}

	// advanced 片段按族做语法一致性校验（V7）与逐行白名单 / 尺寸拦截（V4/V8）。
	if c.PartitionMode == PartitionAdvanced && hasFragment {
		if err := validateAdvancedFragment(c, family); err != nil {
			return err
		}
	}

	// V5：同一卷组内 logvol --percent 合计不得超过 100。
	if c.PartitionMode == PartitionAdvanced && hasFragment {
		if !vgPercentWithinLimit(rawFragment(c)) {
			return NewErr(CodeTemplate)
		}
	}

	// V6：显式选了自定义表单模式却一项尺寸字段都没给（且非 LVM）时拒绝；
	// 旧 body 由 partition=custom 归一化来的空尺寸仍按「根分区用满剩余」放行（零回归）。
	if c.PartitionMode == PartitionCustomPlain && c.ExplicitMode && !c.FormSizesPresent && !c.LVM {
		return NewErr(CodeTemplate)
	}
	return nil
}

// rawFragment 取 advanced 片段正文（新字段优先，旧 custom_part 兜底）。
func rawFragment(c profileConfig) string {
	if strings.TrimSpace(c.CustomStorage) != "" {
		return c.CustomStorage
	}
	return c.LegacyPart
}

// vgPercentWithinLimit 按卷组统计 KS logvol 的 --percent 合计：
// 同一 VG 内合计 >100 视为布局溢出，直接拒绝（不试图自动缩减）。
func vgPercentWithinLimit(text string) bool {
	perVG := map[string]int{}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(raw)
		if !strings.HasPrefix(line, "logvol ") {
			continue
		}
		vg := "vg0"
		percent := -1
		for _, f := range strings.Split(line, " ") {
			if strings.HasPrefix(f, "--vgname=") {
				vg = strings.TrimPrefix(f, "--vgname=")
			}
			if strings.HasPrefix(f, "--percent=") {
				n, err := strconv.Atoi(strings.TrimPrefix(f, "--percent="))
				if err != nil || n < 0 {
					return false
				}
				percent = n
			}
		}
		if percent > 0 {
			perVG[vg] += percent
		}
	}
	for _, sum := range perVG {
		if sum > 100 {
			return false
		}
	}
	return true
}

// validateAdvancedFragment 校验 advanced 手写片段：族↔语法一致、KS 白名单、
// logvol 必须带尺寸参数、autopart 与 LVM 结构命令不得并存。
func validateAdvancedFragment(c profileConfig, family string) error {
	raw := rawFragment(c)
	// SUSE AutoYaST 的分区片段是 XML，不是逐行 KS/preseed 指令：先拒绝
	// KS/yaml 语法，再做整段 XML 结构校验，避免把错误语法的片段拼进 XML。
	if family == FamilySuseAutoYaST {
		lower := strings.ToLower(raw)
		if strings.Contains(lower, "storage:") || strings.Contains(lower, "layout:") ||
			strings.HasPrefix(strings.TrimSpace(lower), "part ") ||
			strings.HasPrefix(strings.TrimSpace(lower), "logvol ") ||
			strings.HasPrefix(strings.TrimSpace(lower), "volgroup ") ||
			strings.HasPrefix(strings.TrimSpace(lower), "d-i ") {
			return NewErr(CodeTemplate)
		}
		if err := validateAdvancedESP(c, family, raw); err != nil {
			return err
		}
		return validateAutoYaSTFragment(raw)
	}
	lines := strings.Split(raw, "\n")

	var ksLines []string
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}

		switch family {
		case FamilyEl6, FamilyEl7Plus:
			// V7：KS 族不收 yaml / preseed 片段。
			if strings.Contains(line, "storage:") || strings.Contains(line, "layout:") ||
				strings.HasPrefix(line, "d-i ") {
				return NewErr(CodeTemplate)
			}
			// V8：KS 白名单前缀。
			if !validProfilePartLine(line) {
				return NewErr(CodeTemplate)
			}
			// V4：logvol 必须带 --size / --percent / --useexisting。
			if !validLogvolSizeArg(line) {
				return NewErr(CodeTemplate)
			}
			ksLines = append(ksLines, line)
		case FamilyUbuntuAuto:
			// V7：autoinstall 不收 KS / preseed 命令。
			if strings.HasPrefix(line, "logvol") || strings.HasPrefix(line, "volgroup") ||
				strings.HasPrefix(line, "part ") || strings.HasPrefix(line, "d-i ") {
				return NewErr(CodeTemplate)
			}
		case FamilyUbuntuPreseed, FamilyDebianPreseed:
			// V7：preseed 不收 KS 命令 / yaml 存储段。
			if strings.HasPrefix(line, "logvol") || strings.HasPrefix(line, "volgroup") ||
				strings.HasPrefix(line, "part ") || strings.Contains(line, "storage:") {
				return NewErr(CodeTemplate)
			}
		}
	}

	// V3b：KS 手写片段里 autopart 与 volgroup/logvol 不得并存。
	hasAutopart := false
	hasLVMStruct := false
	for _, line := range ksLines {
		if strings.HasPrefix(line, "autopart") {
			hasAutopart = true
		}
		if strings.HasPrefix(line, "volgroup") || strings.HasPrefix(line, "logvol") {
			hasLVMStruct = true
		}
	}
	if hasAutopart && hasLVMStruct {
		return NewErr(CodeTemplate)
	}
	return validateAdvancedESP(c, family, raw)
}

// validateAdvancedESP 是 UEFI + advanced 的存在性弱校验（T-138）：片段里必须出现
// EFI 系统分区的关键行（/boot/efi、efi、esp）。只判“有没有”，不校验尺寸、位置、
// 与 /boot 的先后顺序——片段几何仍由用户自负，此处只把“装机 grub 阶段才炸”
// 提前到备料/保存阶段。BIOS 片段不需要 ESP，直接放行；注释行不算数。
func validateAdvancedESP(c profileConfig, family, raw string) error {
	if c.Firmware != string(FirmwareUEFI) {
		return nil
	}
	if advancedFragmentHasESP(raw, family) {
		return nil
	}
	return NewErr(CodePartitionAdvancedNoESP)
}

// advancedFragmentHasESP 报告片段正文里是否声明了 EFI 系统分区。
// 注释（# 行、XML 注释）不参与判断，避免“注释里写了 ESP 就算有”。
func advancedFragmentHasESP(raw, family string) bool {
	if family == FamilySuseAutoYaST {
		lower := strings.ToLower(stripXMLComments(raw))
		return strings.Contains(lower, "/boot/efi") ||
			strings.Contains(lower, "<filesystem>efi") ||
			strings.Contains(lower, "<filesystem>vfat") ||
			strings.Contains(lower, "<mount>/boot/efi</mount>")
	}
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.ToLower(strings.TrimSpace(rawLine))
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// KS：part /boot/efi --fstype=efi --size=512（也接受 efi.01 这类型号召法）。
		if strings.Contains(line, "/boot/efi") || strings.Contains(line, "--fstype=efi") {
			return true
		}
		// preseed expert_recipe / autoinstall storage：fstype 是独立字段
		// （如 "512 512 512 efi /boot/efi"、"- id: esp"），按整词匹配。
		switch family {
		case FamilyDebianPreseed, FamilyUbuntuPreseed, FamilyUbuntuAuto:
			for _, f := range strings.Fields(line) {
				f = strings.Trim(f, "-,:[]\"'")
				if f == "efi" || f == "esp" {
					return true
				}
			}
		}
	}
	return false
}

// stripXMLComments 去掉 XML 注释块（含跨行），用于 SUSE 片段的关键行判断。
func stripXMLComments(s string) string {
	for {
		i := strings.Index(s, "<!--")
		if i < 0 {
			return s
		}
		j := strings.Index(s[i:], "-->")
		if j < 0 {
			return s[:i]
		}
		s = s[:i] + s[i+j+3:]
	}
}

// ---- 高级手写默认模板（只读下发，供前端高级编辑预填；注释行不参与校验） ----

// AdvancedTemplateEl7PlusLVM 为 el7+/麒麟/UOS 的 LVM 双注释模板：
// 启用「根分区 --percent=100 占满卷组」方案；固定 50G + /home 方案整段注释备选。
const AdvancedTemplateEl7PlusLVM = `# el7+/麒麟/UOS LVM 手写分区模板（advanced）
# UEFI 固件：另需 EFI 系统分区，例如 part /boot/efi --fstype=efi --size=512（缺了备料报 T-138）
# 方案一：根分区占满整个卷组（当前启用）
part /boot --fstype=xfs --size=1024
part pv.01 --size=1 --grow
volgroup vg0 pv.01
logvol / --vgname=vg0 --percent=100 --grow --name=root
logvol swap --vgname=vg0 --size=8192 --name=swap

# 方案二：根分区固定 50G，剩余空间留给 /home（取消注释即可使用）
# part /boot --fstype=xfs --size=1024
# part pv.01 --size=1 --grow
# volgroup vg0 pv.01
# logvol / --vgname=vg0 --size=51200 --name=root
# logvol swap --vgname=vg0 --size=8192 --name=swap
# logvol /home --vgname=vg0 --percent=100 --grow --name=home
`

// AdvancedTemplateEl6LVM 为 el6 的 LVM 模板：老 anaconda 对 --percent 支持不稳，
// 根分区给固定 --size，不用 percent / grow。
const AdvancedTemplateEl6LVM = `# el6 LVM 手写分区模板（advanced，固定 size）
# UEFI 固件：另需 EFI 系统分区，例如 part /boot/efi --fstype=efi --size=512（缺了备料报 T-138）
part /boot --fstype=ext4 --size=512
part pv.01 --size=1 --grow
volgroup vg0 pv.01
logvol / --vgname=vg0 --size=51200 --name=root
logvol swap --vgname=vg0 --size=8192 --name=swap
`

// AdvancedTemplateAutoinstallStorage 为 Ubuntu autoinstall 的 storage 片段示例；
// 仅允许 merge 进固定骨架的 storage 段，禁止整份 yaml 替换。
const AdvancedTemplateAutoinstallStorage = `# Ubuntu autoinstall storage 片段（advanced，仅合并进骨架 storage 段）
# UEFI 固件：storage 里必须有 path: /boot/efi 的 ESP 分区（缺了备料报 T-138）
# 示例：一块直分区磁盘
# storage:
#   disks:
#     - id: disk0
#       type: disk
#       match:
#         ssd: true
#   layout:
#     name: direct
`

// AdvancedTemplatePreseedPartman 为 Ubuntu preseed 的 partman 片段示例。
const AdvancedTemplatePreseedPartman = `# Ubuntu preseed 分区片段（advanced，合并进固定骨架）
# UEFI 固件：expert_recipe 必须含 efi /boot/efi（如 512 512 512 efi /boot/efi .），缺了备料报 T-138
# d-i partman-auto/method string lvm
# d-i partman-auto/disk string /dev/sda
# d-i partman-auto/choose_recipe select atomic
`

// AdvancedTemplateAutoYaSTPartition 为 SUSE AutoYaST 的分区片段示例；
// 片段整体插入 <partitioning config:type="list">，不能自带外层节点。
const AdvancedTemplateAutoYaSTPartition = `<!-- SUSE AutoYaST 分区片段（advanced）：整体插入 partitioning 列表 -->
<!-- UEFI 固件：另需 <mount>/boot/efi</mount> 的 ESP 分区，缺了备料报 T-138 -->
<partition>
  <mount>/</mount>
  <filesystem>ext4</filesystem>
  <size>max</size>
</partition>
<partition>
  <mount>swap</mount>
  <filesystem>swap</filesystem>
  <size>8192</size>
</partition>
`

// AdvancedTemplate 按目标 OS / 版本 / 应答格式返回该族的高级手写分区预填模板。
// 只读下发，不参与校验；前端「载入默认模板」按钮调用。
func AdvancedTemplate(targetOS, osVersion, answerFormat string) string {
	family := answerFamily(profileConfig{
		TargetOS:     targetOS,
		OSVersion:    osVersion,
		AnswerFormat: answerFormat,
	})
	return advancedTemplateByFamily(family)
}

// advancedTemplateByFamily 按族返回预填模板。
func advancedTemplateByFamily(family string) string {
	switch family {
	case FamilyEl6:
		return AdvancedTemplateEl6LVM
	case FamilyUbuntuAuto:
		return AdvancedTemplateAutoinstallStorage
	case FamilyUbuntuPreseed, FamilyDebianPreseed:
		return AdvancedTemplatePreseedPartman
	case FamilySuseAutoYaST:
		return AdvancedTemplateAutoYaSTPartition
	default:
		return AdvancedTemplateEl7PlusLVM
	}
}
