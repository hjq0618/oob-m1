package pxe

// partition_plan.go —— 分区 × 固件单一决策点（P1）。
//
// 设计目标：几何由产品拥有，安装器只负责序列化。BuildPartitionPlans 是唯一入口：
//   - firmware=auto：BIOS/UEFI 各生成一份；任一端 N/X/P 则整体报该端错误码；
//   - firmware=bios|uefi：只生成一份；
//   - advanced + auto：T-133（片段无法推断固件）。
//
// 能力查表 → 状态处理（V 放行 / U 放行+告警 / N=T-131 / X=T-130 / 站点仅已验证=T-132）
// → 几何构造 → ValidatePartitionPlan（固件一致性、编号、grow 唯一、容量）。

import (
	"fmt"
	"strings"
)

// orUnknown 把空代际显示为“未识别”，仅用于告警文案。
func orUnknown(gen string) string {
	if gen == "" || gen == genUnknown {
		return "未识别代际"
	}
	return gen
}

type Firmware string

const (
	FirmwareBIOS Firmware = "bios"
	FirmwareUEFI Firmware = "uefi"
	FirmwareAuto Firmware = "auto"
)

type PartRole string

const (
	RoleESP      PartRole = "esp"
	RoleBoot     PartRole = "boot"
	RoleRoot     PartRole = "root"
	RoleSwap     PartRole = "swap"
	RoleHome     PartRole = "home"
	RolePV       PartRole = "pv"
	RolePrimary  PartRole = "primary"
	RoleRecovery PartRole = "recovery"
	RoleMSR      PartRole = "msr"
)

type PartitionSpec struct {
	Role   PartRole
	Mount  string
	FS     string
	SizeMB int
	Flags  []string
	Number int
}

type LVSpec struct {
	Name   string
	Mount  string
	FS     string
	SizeMB int
}

type BootloaderPlan struct {
	Location string
	ESPMount string
}

type PartitionPlan struct {
	Family     string
	Mode       string
	Firmware   Firmware
	Disk       string
	Table      string
	Bootloader BootloaderPlan
	Partitions []PartitionSpec
	LVs        []LVSpec
	VG         string
	Warnings   []string
}

const (
	espSizeMB   = 512
	msrSizeMB   = 16
	ksBootMB    = 1024
	el6BootMB   = 1024
	suseBootMB  = 4096
	defaultSwap = 2048
	winESPMB    = 100
	winMSRMB    = 128
)

func planESPSizeMB(family string) int {
	if family == FamilyWindows {
		return winESPMB
	}
	return espSizeMB
}

func planMSRSizeMB(family string) int {
	if family == FamilyWindows {
		return winMSRMB
	}
	return msrSizeMB
}

var familyMinDiskGB = map[string]int{
	FamilySuseAutoYaST:  20,
	FamilyEl6:           10,
	FamilyEl7Plus:       10,
	FamilyDebianPreseed: 10,
	FamilyUbuntuPreseed: 10,
	FamilyUbuntuAuto:    10,
	FamilyWindows:       40,
}

// BuildPartitionPlans 按 c.Firmware（缺省 auto）返回 1 或 2 份计划。
func BuildPartitionPlans(c profileConfig, family string) ([]PartitionPlan, error) {
	if family == "" {
		family = answerFamily(c)
	}
	setting := Firmware(strings.ToLower(strings.TrimSpace(c.Firmware)))
	if setting == "" {
		setting = FirmwareAuto
	}
	mode := modeForCapability(c, family)
	if mode == PartitionAdvanced && setting == FirmwareAuto {
		return nil, NewErr(CodePartitionAdvancedAuto)
	}
	switch setting {
	case FirmwareBIOS, FirmwareUEFI:
		p, err := BuildPartitionPlan(c, family, setting)
		if err != nil {
			return nil, err
		}
		return []PartitionPlan{p}, nil
	case FirmwareAuto:
		bios, err := BuildPartitionPlan(c, family, FirmwareBIOS)
		if err != nil {
			return nil, err
		}
		uefi, err := BuildPartitionPlan(c, family, FirmwareUEFI)
		if err != nil {
			return nil, err
		}
		return []PartitionPlan{bios, uefi}, nil
	default:
		return nil, NewErr(CodePartitionUndefined)
	}
}

// BuildPartitionPlan 生成单份计划。fw 必须是 bios/uefi（auto 由 Planns 展开）。
func BuildPartitionPlan(c profileConfig, family string, fw Firmware) (PartitionPlan, error) {
	var zero PartitionPlan
	if family == "" {
		family = answerFamily(c)
	}
	if fw != FirmwareBIOS && fw != FirmwareUEFI {
		return zero, NewErr(CodePartitionUndefined)
	}
	mode := modeForCapability(c, family)
	lk := LookupCapabilityForMedia(c, family, mode, fw)
	if !lk.Found {
		return zero, NewErr(CodePartitionUndefined)
	}
	cap := lk.Cap
	// 证据按代际生效：介质换代后旧证据不得继续宣称 V，按 U 降级处理。
	state := cap.State
	if lk.Expired && state == CapVerified {
		state = CapUnverified
	}
	switch state {
	case CapUnsupported:
		return zero, NewErr(CodePartitionUnsupported)
	case CapUnimplemented:
		return zero, NewErr(CodePartitionUnimplemented)
	case CapUnverified:
		if c.RequireVerified {
			return zero, NewErr(CodePartitionUnverified)
		}
	}

	plan := PartitionPlan{
		Family: family, Mode: mode, Firmware: fw, Disk: "/dev/sda",
		Table: "mbr", Bootloader: BootloaderPlan{Location: "mbr"}, VG: "vg0",
	}
	if fw == FirmwareUEFI {
		plan.Table = "gpt"
		plan.Bootloader = BootloaderPlan{Location: "esp", ESPMount: "/boot/efi"}
	}
	if state == CapUnverified {
		if lk.Expired {
			plan.Warnings = append(plan.Warnings, fmt.Sprintf(
				"该格证据来自 %s 代际，当前介质为 %s：证据失效，按 U 放行并计入验证欠账，请重新整机验收",
				cap.Generation, orUnknown(lk.MediaGen)))
		} else {
			plan.Warnings = append(plan.Warnings, "该组合（族/模式/固件）尚未完成整机验收：放行但计入验证欠账，请勿对外宣称已验证")
		}
	}

	var err error
	switch family {
	case FamilyEl6, FamilyEl7Plus:
		err = buildKickstartPlan(&plan, c, fw)
	case FamilyDebianPreseed, FamilyUbuntuPreseed:
		err = buildPreseedPlan(&plan, c, fw)
	case FamilyUbuntuAuto:
		err = buildAutoinstallPlan(&plan, c, fw)
	case FamilySuseAutoYaST:
		err = buildAutoYaSTPlan(&plan, c, fw)
	case FamilyWindows:
		err = buildWindowsPlan(&plan, c, fw)
	default:
		return zero, NewErr(CodePartitionUndefined)
	}
	if err != nil {
		return zero, err
	}
	if c.DiskSizeGB > 0 {
		if err := ValidatePartitionPlan(plan, c, c.DiskSizeGB); err != nil {
			return zero, err
		}
	} else {
		minGB := familyMinDiskGB[family]
		if minGB > 0 {
			// 未声明容量时无法在服务端做容量拒绝，但必须把几何的实际占用量摆到明面上：
			// 只提示“按 grow 生成”会让固定的 boot/swap/home/root 尺寸被忽略，
			// 用户以为放行即安全，实际到 curtin/d-i 阶段才失败且现场无合理解释。
			if need := declaredSizeMB(plan); need > 0 {
				plan.Warnings = append(plan.Warnings, fmt.Sprintf(
					"未声明盘容量（disk_size_gb）：本次几何固定占用 %dMiB（约 %.1fGB），实际盘容量不得小于该值；未声明时无法在下发前拦截，超容量将在安装阶段失败",
					need, float64(need)/1024))
			} else {
				plan.Warnings = append(plan.Warnings, "未声明盘容量，按 grow 策略生成；若实际盘小于最小要求将安装失败")
			}
		}
	}
	return plan, nil
}

// ---- 各族几何（尺寸单位 MB；0 = grow/max） ----

func nextPart(p *PartitionPlan, role PartRole, mount, fs string, sizeMB int, flags ...string) {
	p.Partitions = append(p.Partitions, PartitionSpec{
		Role: role, Mount: mount, FS: fs, SizeMB: sizeMB,
		Flags: flags, Number: len(p.Partitions) + 1,
	})
}

func addESP(p *PartitionPlan) {
	if p.Firmware == FirmwareUEFI {
		nextPart(p, RoleESP, "/boot/efi", "vfat", planESPSizeMB(p.Family), "esp")
	}
}

func bootSizeMB(c profileConfig, defMB int) int {
	if c.BootSize > 0 {
		return c.BootSize * 1024
	}
	return defMB
}

func swapSizeMB(c profileConfig) int {
	if c.SwapSize > 0 {
		return c.SwapSize * 1024
	}
	// 未给 swap 时自动档仍给默认交换；自定义档 0 表示不建 swap。
	if c.PartitionMode == PartitionCustomPlain {
		return 0
	}
	return defaultSwap
}

func rootSizeMB(c profileConfig) int {
	if c.RootSize > 0 {
		return c.RootSize * 1024
	}
	return 0
}

func buildKickstartPlan(p *PartitionPlan, c profileConfig, fw Firmware) error {
	fs, bootMB := "xfs", ksBootMB
	if p.Family == FamilyEl6 {
		fs, bootMB = "ext4", el6BootMB
	}
	bootMB = bootSizeMB(c, bootMB)
	if p.Mode == PartitionAdvanced {
		p.Warnings = append(p.Warnings, "advanced 模式几何由用户片段决定，产品仅校验固件一致性与容量")
		return nil
	}
	addESP(p)
	nextPart(p, RoleBoot, "/boot", fs, bootMB)
	if p.Mode == PartitionAutoLVM || (p.Mode == PartitionCustomPlain && c.LVM) {
		nextPart(p, RolePV, "", "lvm", 0, "lvm")
		if sw := swapSizeMB(c); sw > 0 {
			p.LVs = append(p.LVs, LVSpec{Name: "swap", Mount: "swap", FS: "swap", SizeMB: sw})
		}
		p.LVs = append(p.LVs, LVSpec{Name: "root", Mount: "/", FS: fs, SizeMB: rootSizeMB(c)})
		if p.Mode == PartitionCustomPlain && c.HomeSize > 0 {
			p.LVs = append(p.LVs, LVSpec{Name: "home", Mount: "/home", FS: fs, SizeMB: c.HomeSize * 1024})
		}
		return nil
	}
	if sw := swapSizeMB(c); sw > 0 {
		nextPart(p, RoleSwap, "swap", "swap", sw)
	}
	if p.Mode == PartitionCustomPlain && c.HomeSize > 0 {
		nextPart(p, RoleHome, "/home", fs, c.HomeSize*1024)
	}
	nextPart(p, RoleRoot, "/", fs, rootSizeMB(c))
	return nil
}

func buildPreseedPlan(p *PartitionPlan, c profileConfig, fw Firmware) error {
	if p.Mode == PartitionAdvanced {
		p.Warnings = append(p.Warnings, "advanced 模式几何由用户片段决定，产品仅校验固件一致性与容量")
		return nil
	}
	addESP(p)
	nextPart(p, RoleBoot, "/boot", "ext4", bootSizeMB(c, ksBootMB))
	if p.Mode == PartitionAutoLVM || (p.Mode == PartitionCustomPlain && c.LVM) {
		nextPart(p, RolePV, "", "lvm", 0, "lvm")
		if sw := swapSizeMB(c); sw > 0 {
			p.LVs = append(p.LVs, LVSpec{Name: "swap", Mount: "swap", FS: "swap", SizeMB: sw})
		}
		p.LVs = append(p.LVs, LVSpec{Name: "root", Mount: "/", FS: "ext4", SizeMB: rootSizeMB(c)})
		if p.Mode == PartitionCustomPlain && c.HomeSize > 0 {
			p.LVs = append(p.LVs, LVSpec{Name: "home", Mount: "/home", FS: "ext4", SizeMB: c.HomeSize * 1024})
		}
		return nil
	}
	if sw := swapSizeMB(c); sw > 0 {
		nextPart(p, RoleSwap, "swap", "swap", sw)
	}
	if p.Mode == PartitionCustomPlain && c.HomeSize > 0 {
		nextPart(p, RoleHome, "/home", "ext4", c.HomeSize*1024)
	}
	nextPart(p, RoleRoot, "/", "ext4", rootSizeMB(c))
	return nil
}

func buildAutoinstallPlan(p *PartitionPlan, c profileConfig, fw Firmware) error {
	if p.Mode == PartitionAdvanced {
		p.Warnings = append(p.Warnings, "advanced 模式几何由用户片段决定，产品仅校验固件一致性与容量")
		return nil
	}
	addESP(p)
	nextPart(p, RoleBoot, "/boot", "ext4", bootSizeMB(c, ksBootMB))
	if p.Mode == PartitionAutoLVM || (p.Mode == PartitionCustomPlain && c.LVM) {
		nextPart(p, RolePV, "", "lvm", 0, "lvm")
		if sw := swapSizeMB(c); sw > 0 {
			p.LVs = append(p.LVs, LVSpec{Name: "swap", Mount: "swap", FS: "swap", SizeMB: sw})
		}
		p.LVs = append(p.LVs, LVSpec{Name: "root", Mount: "/", FS: "ext4", SizeMB: rootSizeMB(c)})
		return nil
	}
	if sw := swapSizeMB(c); sw > 0 {
		nextPart(p, RoleSwap, "swap", "swap", sw)
	}
	if p.Mode == PartitionCustomPlain && c.HomeSize > 0 {
		nextPart(p, RoleHome, "/home", "ext4", c.HomeSize*1024)
	}
	nextPart(p, RoleRoot, "/", "ext4", rootSizeMB(c))
	return nil
}

func buildAutoYaSTPlan(p *PartitionPlan, c profileConfig, fw Firmware) error {
	if p.Mode == PartitionAdvanced {
		p.Warnings = append(p.Warnings, "advanced 模式几何由用户片段决定，产品仅校验固件一致性与容量")
		return nil
	}
	addESP(p)
	nextPart(p, RoleBoot, "/boot", "ext4", bootSizeMB(c, suseBootMB))
	// auto_lvm / custom_plain+LVM：/boot 留在物理盘，其余进 LVM（与 kickstart 同范式）。
	// YaST 支持该布局，产品此前只缺这块几何与 AutoYaST 的 <lvm> 渲染。
	if p.Mode == PartitionAutoLVM || (p.Mode == PartitionCustomPlain && c.LVM) {
		nextPart(p, RolePV, "", "lvm", 0, "lvm")
		if sw := swapSizeMB(c); sw > 0 {
			p.LVs = append(p.LVs, LVSpec{Name: "swap", Mount: "swap", FS: "swap", SizeMB: sw})
		}
		p.LVs = append(p.LVs, LVSpec{Name: "root", Mount: "/", FS: "ext4", SizeMB: rootSizeMB(c)})
		if p.Mode == PartitionCustomPlain && c.HomeSize > 0 {
			p.LVs = append(p.LVs, LVSpec{Name: "home", Mount: "/home", FS: "ext4", SizeMB: c.HomeSize * 1024})
		}
		return nil
	}
	if sw := swapSizeMB(c); sw > 0 {
		nextPart(p, RoleSwap, "swap", "swap", sw)
	}
	if p.Mode == PartitionCustomPlain && c.HomeSize > 0 {
		nextPart(p, RoleHome, "/home", "ext4", c.HomeSize*1024)
	}
	nextPart(p, RoleRoot, "/", "ext4", rootSizeMB(c))
	return nil
}

func buildWindowsPlan(p *PartitionPlan, c profileConfig, fw Firmware) error {
	if p.Mode == WinModeCustom {
		if fw == FirmwareUEFI {
			addESP(p)
			nextPart(p, RoleMSR, "", "", planMSRSizeMB(p.Family), "msr")
			for _, wp := range c.WinPartitions {
				size := 0
				if gb, ok := parseDecimalInt(wp.SizeGB); ok && gb > 0 {
					size = gb * 1024
				}
				role := RolePrimary
				if wp.Type == "recovery" {
					role = RoleRecovery
				}
				fs := strings.ToLower(strings.TrimSpace(wp.FS))
				if fs == "" {
					fs = "ntfs"
				}
				nextPart(p, role, "", fs, size)
			}
			return nil
		}
		// custom + BIOS：MBR 下没有 ESP/MSR，全部是主分区，首个（系统的 C:）打 active。
		// MBR 最多 4 个主分区，超了必须 fail-closed（否则 diskpart 建到第 5 个才报错，
		// 那时盘已经被 clean 过了）。
		if len(c.WinPartitions) > 4 {
			return NewErr(CodePartitionGeometry)
		}
		for i, wp := range c.WinPartitions {
			size := 0
			if gb, ok := parseDecimalInt(wp.SizeGB); ok && gb > 0 {
				size = gb * 1024
			}
			role := RolePrimary
			if wp.Type == "recovery" {
				role = RoleRecovery
			}
			fs := strings.ToLower(strings.TrimSpace(wp.FS))
			if fs == "" {
				fs = "ntfs"
			}
			if i == 0 {
				nextPart(p, role, "", fs, size, "active")
			} else {
				nextPart(p, role, "", fs, size)
			}
		}
		return nil
	}
	if fw == FirmwareUEFI {
		addESP(p)
		nextPart(p, RoleMSR, "", "", planMSRSizeMB(p.Family), "msr")
		nextPart(p, RolePrimary, "", "ntfs", 0)
		return nil
	}
	nextPart(p, RolePrimary, "", "ntfs", 0, "active")
	return nil
}

func parseDecimalInt(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	n := 0
	for _, r := range s {
		if r < '0' || r > '9' {
			return 0, false
		}
		n = n*10 + int(r-'0')
		if n > 1<<20 {
			return 0, false
		}
	}
	return n, true
}

// declaredSizeMB 返回几何里“固定尺寸”的合计（物理分区 + 逻辑卷），grow(0) 不计。
// LVM 场景下物理 PV 是 grow，真正吃容量的是各 LV，必须一起算，否则
// custom_plain + LVM 的 root=200GB 会静默通过容量校验。
func declaredSizeMB(plan PartitionPlan) int {
	total := 0
	for _, p := range plan.Partitions {
		if p.SizeMB > 0 {
			total += p.SizeMB
		}
	}
	for _, lv := range plan.LVs {
		if lv.SizeMB > 0 {
			total += lv.SizeMB
		}
	}
	return total
}

// ValidatePartitionPlan 校验固件一致性、分区编号、grow 唯一与容量。
// capacityGB=0 表示未声明，不做容量拒绝。
func ValidatePartitionPlan(plan PartitionPlan, c profileConfig, capacityGB int) error {
	if plan.Mode != PartitionAdvanced {
		if plan.Firmware == FirmwareUEFI {
			if plan.Table != "gpt" || plan.Bootloader.Location != "esp" || plan.Bootloader.ESPMount != "/boot/efi" {
				return NewErr(CodePartitionUndefined)
			}
			hasESP := false
			for _, p := range plan.Partitions {
				if p.Role == RoleESP && strings.EqualFold(p.FS, "vfat") && p.Mount == "/boot/efi" {
					hasESP = true
				}
			}
			if !hasESP {
				return NewErr(CodePartitionUndefined)
			}
		} else {
			if plan.Table != "mbr" || plan.Bootloader.Location != "mbr" {
				return NewErr(CodePartitionUndefined)
			}
			for _, p := range plan.Partitions {
				if p.Role == RoleESP {
					return NewErr(CodePartitionUndefined)
				}
			}
		}
	}
	// 编号必须由构造函数连续给：1..N。
	for i, p := range plan.Partitions {
		if p.Number != i+1 {
			return NewErr(CodePartitionUndefined)
		}
	}
	// 物理分区只允许一个 grow；LV 各自可 grow（root）。
	grow := 0
	for _, p := range plan.Partitions {
		if p.SizeMB == 0 {
			grow++
		}
	}
	if grow > 1 {
		return NewErr(CodePartitionUndefined)
	}
	if capacityGB > 0 {
		minGB := familyMinDiskGB[plan.Family]
		if minGB > 0 && capacityGB < minGB {
			return NewErr(CodePartitionCapacity)
		}
		// 固定分区 + 固定 LV 的合计必须落在盘容量内（grow 部分由安装器填充剩余）。
		if needMB := declaredSizeMB(plan); needMB > capacityGB*1024 {
			return NewErr(CodePartitionCapacity)
		}
	}
	return nil
}
