package pxe

// capability.go —— 分区 × 固件能力表（P1）。
//
// 四状态（设计 §4.0）：
//   verified      V：已实现且有整机证据，放行无告警
//   unverified    U：已实现、缺整机证据，放行但必带告警，计入验证欠账
//   unimplemented N：目标系统能做到、产品还没写，拒绝（T-131，可排期解除）
//   unsupported   X：目标 OS / 安装器 / 固件本身没有这个能力，永久拒绝（T-130）
//
// 另有三种非能力拒绝（P）：advanced + auto 不可推断（T-133）、容量不足（T-134）、
// UEFI + advanced 片段缺 ESP（T-138，存在性弱校验），由 BuildPartitionPlans /
// ValidatePartitionPlan / validatePartition 判定，不进本表。
//
// 口径红线：U 不是拒绝理由。任何把 U 报成 T-130/T-131 的实现都是缺陷；
// U 只允许“放行 + 告警”，或站点显式 require_verified=true 时改报 T-132。

import (
	"fmt"
	"strings"
)

type CapState string

const (
	CapVerified      CapState = "verified"
	CapUnverified    CapState = "unverified"
	CapUnimplemented CapState = "unimplemented"
	CapUnsupported   CapState = "unsupported"
)

// 代际记号：证据按代际 + 介质 SHA 生效，介质/安装器换代自动降 U（设计 §九）。
const (
	GenEl6       = "el6"
	GenEl7Plus   = "el7+"
	GenUbuntu    = "ubuntu24.04"
	GenDebian    = "debian12"
	GenLeap156   = "leap15.6"
	GenWindows   = "windows2019+"
	genUnknown   = "unknown"
	capTicketPre = "VER-P4-"
)

// Capability 是一格（族 × 代际 × 模式 × 固件）的能力登记。
// V 行必须 VerifiedAt/Evidence/MediaSHA 齐全；U 行必须 Ticket；
// N 行必须 Code=T-131；X 行必须 Code=T-130。
type Capability struct {
	Family     string
	Generation string
	Mode       string
	Firmware   Firmware
	State      CapState
	Code       string
	Reason     string
	Ticket     string
	VerifiedAt string
	Evidence   string
	MediaSHA   string
}

// partitionCapabilities 是当前真实能力（不是目标能力）。状态（V/U）由
// docs/capability-ledger.csv 生成的内嵌 JSON 覆盖，N/X 仍在此维护；
// 两边冲突在启动期直接 panic（同步测试也会在 go test 阶段挡住）。
var partitionCapabilities = mustBuildCapabilities()

func mustBuildCapabilities() []Capability {
	base := buildPartitionCapabilities()
	ledger, err := loadCapabilityLedger()
	if err != nil {
		panic("能力台账加载失败（请先跑 go run ./cmd/gencap）: " + err.Error())
	}
	out, err := applyCapabilityLedger(base, ledger)
	if err != nil {
		panic("能力表与台账冲突: " + err.Error())
	}
	return out
}

func capRow(family, gen, mode string, fw Firmware, st CapState) Capability {
	c := Capability{Family: family, Generation: gen, Mode: mode, Firmware: fw, State: st}
	switch st {
	case CapUnverified:
		c.Ticket = capTicketPre + strings.ToUpper(strings.NewReplacer("_", "-", "+", "P", ".", "-").Replace(family+"-"+mode+"-"+string(fw)))
	case CapUnimplemented:
		c.Code = CodePartitionUnimplemented
		c.Reason = "该组合产品尚未实现，可排期解除；不是目标系统不支持"
	case CapUnsupported:
		c.Code = CodePartitionUnsupported
		c.Reason = "目标系统/安装器/固件本身不支持该组合"
	}
	return c
}

func buildPartitionCapabilities() []Capability {
	var out []Capability
	add := func(family, gen string, modes []string, fw Firmware, st CapState) {
		for _, m := range modes {
			out = append(out, capRow(family, gen, m, fw, st))
		}
	}
	linuxModes := []string{PartitionAutoPlain, PartitionAutoLVM, PartitionCustomPlain, PartitionAdvanced}

	// kickstart el7+（麒麟 / UOS / CentOS·RHEL7+ / openEuler）：几何统一，全 U。
	add(FamilyEl7Plus, GenEl7Plus, linuxModes, FirmwareBIOS, CapUnverified)
	add(FamilyEl7Plus, GenEl7Plus, linuxModes, FirmwareUEFI, CapUnverified)

	// el6（Oracle Linux 6.10，anaconda 13）：BIOS 几何已有（结构化仍欠整机证据）；
	// UEFI 需要 part /boot/efi 与 bootloader 分支，产品还没写 → N。
	add(FamilyEl6, GenEl6, linuxModes, FirmwareBIOS, CapUnverified)
	add(FamilyEl6, GenEl6, linuxModes, FirmwareUEFI, CapUnimplemented)

	// preseed（Debian 12 / Ubuntu d-i）：全 U。
	add(FamilyDebianPreseed, GenDebian, linuxModes, FirmwareBIOS, CapUnverified)
	add(FamilyDebianPreseed, GenDebian, linuxModes, FirmwareUEFI, CapUnverified)
	add(FamilyUbuntuPreseed, GenUbuntu, linuxModes, FirmwareBIOS, CapUnverified)
	add(FamilyUbuntuPreseed, GenUbuntu, linuxModes, FirmwareUEFI, CapUnverified)

	// autoinstall（Ubuntu Subiquity）：全 U。
	add(FamilyUbuntuAuto, GenUbuntu, linuxModes, FirmwareBIOS, CapUnverified)
	add(FamilyUbuntuAuto, GenUbuntu, linuxModes, FirmwareUEFI, CapUnverified)

	// AutoYaST（openSUSE Leap 15.6）：四模式全 U——auto_lvm 的几何与 <lvm> 渲染已实现，
	// 待整机验收转 V。
	add(FamilySuseAutoYaST, GenLeap156, linuxModes, FirmwareBIOS, CapUnverified)
	add(FamilySuseAutoYaST, GenLeap156, linuxModes, FirmwareUEFI, CapUnverified)

	// Windows：auto/custom 两固件都已实现（U）；custom+BIOS 走 MBR 主分区 + active。
	// Windows 没有 LVM → auto_lvm 是真正的 X。
	add(FamilyWindows, GenWindows, []string{WinModeAuto}, FirmwareBIOS, CapUnverified)
	add(FamilyWindows, GenWindows, []string{WinModeAuto}, FirmwareUEFI, CapUnverified)
	add(FamilyWindows, GenWindows, []string{WinModeCustom}, FirmwareBIOS, CapUnverified)
	add(FamilyWindows, GenWindows, []string{WinModeCustom}, FirmwareUEFI, CapUnverified)
	add(FamilyWindows, GenWindows, []string{PartitionAutoLVM}, FirmwareBIOS, CapUnsupported)
	add(FamilyWindows, GenWindows, []string{PartitionAutoLVM}, FirmwareUEFI, CapUnsupported)
	return out
}

const (
	WinModeAuto   = "auto"
	WinModeCustom = "custom"
)

// LookupCapability 查一格。generation 为空表示不按代际过滤；非空必须精确匹配
// （或表中登记为 same-gen 的通配）。查不到返回 false，由调用方报 T-136。
func LookupCapability(family, generation, mode string, fw Firmware) (Capability, bool) {
	for _, c := range partitionCapabilities {
		if c.Family != family || c.Mode != mode || c.Firmware != fw {
			continue
		}
		if generation != "" && c.Generation != "" && !strings.EqualFold(c.Generation, generation) {
			continue
		}
		return c, true
	}
	return Capability{}, false
}

// generationForMedia 用当前介质自身的版本信号推导代际，而不是只看族。
// 证据按代际失效（设计 §九）：代际不同即视为证据过期，降 U 而非继续宣称 V。
// 空值/未知回退到该族当前代际，保持与历史调用兼容。
func generationForMedia(c profileConfig, family string) string {
	switch family {
	case FamilyDebianPreseed:
		switch strings.ToLower(strings.TrimSpace(c.RepoSuite)) {
		case "", "bookworm":
			return GenDebian
		case "bullseye":
			return "debian11"
		case "trixie":
			return "debian13"
		}
		return genUnknown
	case FamilyUbuntuPreseed, FamilyUbuntuAuto:
		switch {
		case c.OSVersion == "" || strings.HasPrefix(c.OSVersion, "24.04"):
			return GenUbuntu
		case strings.HasPrefix(c.OSVersion, "22.04"):
			return "ubuntu22.04"
		}
		return genUnknown
	case FamilyEl6:
		return GenEl6
	case FamilyEl7Plus:
		if strings.HasPrefix(c.OSVersion, "6") {
			return GenEl6
		}
		return GenEl7Plus
	case FamilySuseAutoYaST:
		switch {
		case c.OSVersion == "" || strings.HasPrefix(c.OSVersion, "15.6"):
			return GenLeap156
		case strings.HasPrefix(c.OSVersion, "16"):
			return "leap16"
		}
		return genUnknown
	case FamilyWindows:
		return GenWindows
	}
	return genUnknown
}

// capabilityLookup 是“按当前介质”的查询结果。
// Expired=true 表示只找到别的代际的证据行：该格必须降级为 U（放行 + 告警），
// 绝不允许拿旧代际的证据宣称已验证。
type capabilityLookup struct {
	Cap      Capability
	Found    bool
	Expired  bool
	MediaGen string
}

// LookupCapabilityForMedia 先按介质代际精确查；查不到再取同族同模式同固件的
// 任意代际行，并标记为证据过期（由调用方降 U）。
func LookupCapabilityForMedia(c profileConfig, family, mode string, fw Firmware) capabilityLookup {
	gen := generationForMedia(c, family)
	if gen != genUnknown {
		if cap, ok := LookupCapability(family, gen, mode, fw); ok {
			return capabilityLookup{Cap: cap, Found: true, MediaGen: gen}
		}
	}
	if cap, ok := LookupCapability(family, "", mode, fw); ok {
		return capabilityLookup{Cap: cap, Found: true, Expired: true, MediaGen: gen}
	}
	return capabilityLookup{MediaGen: gen}
}

// ValidateCapabilityTable 是 CI 门禁：状态/码/证据/工单自洽，缺一即构建失败。
func ValidateCapabilityTable() error {
	seen := make(map[string]bool, len(partitionCapabilities))
	for _, c := range partitionCapabilities {
		key := c.Family + "|" + c.Generation + "|" + c.Mode + "|" + string(c.Firmware)
		if seen[key] {
			return fmt.Errorf("重复能力行: %s", key)
		}
		seen[key] = true
		switch c.State {
		case CapVerified:
			if c.Ticket != "" || c.VerifiedAt == "" || c.Evidence == "" || c.MediaSHA == "" || c.Code != "" {
				return fmt.Errorf("V 行证据不全: %s", key)
			}
		case CapUnverified:
			if c.Ticket == "" || c.Code != "" || c.VerifiedAt != "" || c.Evidence != "" || c.MediaSHA != "" {
				return fmt.Errorf("U 行缺 Ticket 或夹带拒绝码: %s", key)
			}
		case CapUnimplemented:
			if c.Code != CodePartitionUnimplemented {
				return fmt.Errorf("N 行码错误: %s", key)
			}
		case CapUnsupported:
			if c.Code != CodePartitionUnsupported {
				return fmt.Errorf("X 行码错误: %s", key)
			}
		default:
			return fmt.Errorf("未知能力状态: %s %s", key, c.State)
		}
	}
	return nil
}

// CapabilityDebt 返回 U 行欠账（族/代际/模式/固件/Ticket），构建期打印数量用。
func CapabilityDebt() []Capability {
	out := make([]Capability, 0, 32)
	for _, c := range partitionCapabilities {
		if c.State == CapUnverified {
			out = append(out, c)
		}
	}
	return out
}

// generationFor 把 profileConfig 映射到能力表的代际记号。
func generationFor(c profileConfig, family string) string {
	switch family {
	case FamilyEl6:
		return GenEl6
	case FamilyEl7Plus:
		return GenEl7Plus
	case FamilySuseAutoYaST:
		return GenLeap156
	case FamilyUbuntuAuto, FamilyUbuntuPreseed:
		return GenUbuntu
	case FamilyDebianPreseed:
		return GenDebian
	case FamilyWindows:
		return GenWindows
	default:
		return genUnknown
	}
}

// modeForCapability 把 profileConfig 的分区模式映射为能力表模式。
// Windows 不套四模式：auto/custom；但如果 body 明确给了 auto_lvm，仍按 X 处理。
func modeForCapability(c profileConfig, family string) string {
	if family == FamilyWindows {
		switch c.PartitionMode {
		case PartitionAutoLVM, PartitionAdvanced:
			return c.PartitionMode
		}
		if c.WinPartitionMode == WinModeCustom {
			return WinModeCustom
		}
		return WinModeAuto
	}
	return c.PartitionMode
}
