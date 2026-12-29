package pxe

// profile_plan_render.go —— P2：把 PartitionPlan 序列化为五族安装器可消费的产物。
//
// 职责边界：
//   - 几何、表类型、引导器、容量校验全部来自 BuildPartitionPlan；
//   - 本文件只做格式映射（kickstart part/logvol、partman recipe、curtin storage、
//     AutoYaST partition、diskpart 命令），不再做任何尺寸/固件推断；
//   - advanced 片段是用户自写几何，产品只包壳与校验，不经由本文件生成。

import (
	"strconv"
	"strings"
)

// renderPlanFirmware 解析本次渲染使用的固件：显式 bios/uefi 优先，缺省用 def。
func renderPlanFirmware(c profileConfig, def Firmware) Firmware {
	switch strings.ToLower(strings.TrimSpace(c.Firmware)) {
	case string(FirmwareBIOS):
		return FirmwareBIOS
	case string(FirmwareUEFI):
		return FirmwareUEFI
	}
	return def
}

// firmwareSetting 返回配置声明的固件策略（auto/bios/uefi）；非法值按 auto 处理，
// 严格校验仍由 parseProfileConfig 负责。
func firmwareSetting(c profileConfig) Firmware {
	switch strings.ToLower(strings.TrimSpace(c.Firmware)) {
	case string(FirmwareBIOS):
		return FirmwareBIOS
	case string(FirmwareUEFI):
		return FirmwareUEFI
	default:
		return FirmwareAuto
	}
}

func planForRender(c profileConfig, family string, fw Firmware) (PartitionPlan, error) {
	return BuildPartitionPlan(c, family, fw)
}

func sizeOrGrowKickstart(sizeMB int) string {
	if sizeMB <= 0 {
		return " --grow"
	}
	return " --size=" + strconv.Itoa(sizeMB)
}

// kickstartPlanLines 输出 kickstart 的 part/volgroup/logvol 指令。
// ESP 用 anaconda 认识的 fstype=efi；其余按计划里的文件系统。
func kickstartPlanLines(plan PartitionPlan) []string {
	var out []string
	rootGrow := ""
	if plan.Family == FamilyEl6 {
		// anaconda 13 对裸 --grow 支持不稳；沿用真机核实过的 1GB 基线。
		rootGrow = " --size=1024 --grow"
	}
	hasHome := false
	for _, p := range plan.Partitions {
		if p.Role == RoleHome || (p.Role == RoleRoot && p.Mount == "/home") {
			hasHome = true
		}
	}
	for _, lv := range plan.LVs {
		if lv.Mount == "/home" {
			hasHome = true
		}
	}
	for _, p := range plan.Partitions {
		switch p.Role {
		case RoleESP:
			out = append(out, "part /boot/efi --fstype=efi"+sizeOrGrowKickstart(p.SizeMB))
		case RoleBoot:
			out = append(out, "part /boot --fstype="+p.FS+sizeOrGrowKickstart(p.SizeMB))
		case RoleSwap:
			out = append(out, "part swap --fstype=swap"+sizeOrGrowKickstart(p.SizeMB))
		case RoleHome:
			out = append(out, "part /home --fstype="+p.FS+sizeOrGrowKickstart(p.SizeMB))
		case RolePV:
			out = append(out, "part pv.01 --size=1 --grow")
			out = append(out, "volgroup "+plan.VG+" pv.01")
		case RoleRoot:
			if p.SizeMB <= 0 {
				if rootGrow != "" {
					out = append(out, "part / --fstype="+p.FS+rootGrow)
				} else {
					out = append(out, "part / --fstype="+p.FS+" --grow")
				}
			} else if !hasHome {
				// 旧口径：固定根且无 /home 时仍 --grow 吃剩余，避免留空盘。
				out = append(out, "part / --fstype="+p.FS+" --size="+strconv.Itoa(p.SizeMB)+" --grow")
			} else {
				out = append(out, "part / --fstype="+p.FS+" --size="+strconv.Itoa(p.SizeMB))
			}
		}
	}
	for _, lv := range plan.LVs {
		switch lv.Mount {
		case "swap":
			out = append(out, "logvol swap --vgname="+plan.VG+" --size="+strconv.Itoa(lv.SizeMB)+" --name=swap")
		case "/":
			if lv.SizeMB <= 0 {
				// 卷组内只有 root：用 --percent=100；另有固定 swap/home 时给 1GB 基线再 grow。
				if len(plan.LVs) == 1 {
					out = append(out, "logvol / --vgname="+plan.VG+" --percent=100 --grow --name=root")
				} else {
					out = append(out, "logvol / --vgname="+plan.VG+" --size=1024 --grow --name=root")
				}
			} else {
				out = append(out, "logvol / --vgname="+plan.VG+" --size="+strconv.Itoa(lv.SizeMB)+" --name=root")
			}
		case "/home":
			out = append(out, "logvol /home --vgname="+plan.VG+" --size="+strconv.Itoa(lv.SizeMB)+" --name=home")
		}
	}
	return out
}

// preseedPlanRecipeLines 由计划生成 partman expert_recipe（含 UEFI ESP）。
// 固定尺寸写成 min=target=max；用满剩余写成 2000 3000 -1。
func preseedPlanRecipeLines(plan PartitionPlan) []string {
	recipeName := "oob-plan"
	if len(plan.LVs) > 0 {
		recipeName = "oob-plan-lvm"
	}
	lines := []string{
		"d-i partman-auto/disk string /dev/sda",
		"d-i partman-auto/choose_recipe select " + recipeName,
	}
	// recipeStart 之后的若干行才属于 expert_recipe 字符串。disk/choose_recipe
	// 是独立配置项，绝不能带续行符：否则后面的 choose_recipe 与整段配方会被
	// 并进 disk 的值，partman 拿不到配方名，静默回落到默认分区（症状：没有
	// 独立 /boot、swap 尺寸与计划不符）。
	recipeStart := len(lines)
	lines = append(lines,
		"d-i partman-auto/expert_recipe string                         \\",
		"      "+recipeName+" ::                                           \\",
	)
	entry := func(sizeSpec, fstype string, extras ...string) {
		lines = append(lines,
			"              "+sizeSpec+" "+fstype+"                            \\")
		for _, e := range extras {
			lines = append(lines,
				"                      "+e+"             \\")
		}
		lines = append(lines, "              .                                               \\")
	}
	spec := func(sizeMB int) string {
		if sizeMB > 0 {
			m := strconv.Itoa(sizeMB)
			return m + " " + m + " " + m
		}
		return "2000 3000 -1"
	}
	// Debian partman-auto 只有看到 $primary{ } 才会把该条目当作磁盘上的主分区；
	// 缺这个标志时整体配方被判无效，安装器直接报 "No root file system is defined"。
	// $bootable{ } 只挂到第一个物理分区（BIOS 的 /boot 或 UEFI 的 ESP），与 Debian
	// 官方示例一致；其余分区只标 $primary{ }。
	physIndex := 0
	for _, p := range plan.Partitions {
		flags := []string{"$primary{ }"}
		if physIndex == 0 {
			flags = append(flags, "$bootable{ }")
		}
		physIndex++
		withFlags := func(rest ...string) []string {
			return append(append([]string{}, flags...), rest...)
		}
		switch p.Role {
		case RoleESP:
			entry(spec(p.SizeMB), "efi", withFlags(
				"method{ efi } format{ }",
				"mountpoint{ /boot/efi }")...)
		case RoleBoot:
			entry(spec(p.SizeMB), p.FS, withFlags(
				"method{ format } format{ }",
				"use_filesystem{ } filesystem{ "+p.FS+" }",
				"mountpoint{ /boot }")...)
		case RolePV:
			entry("2000 3000 -1", "lvm", withFlags(
				"method{ lvm }",
				"vg_name{ "+plan.VG+" }")...)
		case RoleSwap:
			entry(spec(p.SizeMB), "linux-swap", withFlags(
				"method{ swap } format{ }")...)
		case RoleHome:
			entry(spec(p.SizeMB), p.FS, withFlags(
				"method{ format } format{ }",
				"use_filesystem{ } filesystem{ "+p.FS+" }",
				"mountpoint{ /home }")...)
		case RoleRoot:
			entry(spec(p.SizeMB), p.FS, withFlags(
				"method{ format } format{ }",
				"use_filesystem{ } filesystem{ "+p.FS+" }",
				"mountpoint{ / }")...)
		}
	}
	for _, lv := range plan.LVs {
		size := spec(lv.SizeMB)
		switch lv.Mount {
		case "swap":
			entry(size, "linux-swap",
				"method{ swap } format{ }",
				"lv_name{ swap }",
				"lvmok{ }",
				"in_vg{ "+plan.VG+" }")
		case "/":
			entry(size, lv.FS,
				"method{ format } format{ }",
				"use_filesystem{ } filesystem{ "+lv.FS+" }",
				"mountpoint{ / }",
				"lv_name{ root }",
				"lvmok{ }",
				"in_vg{ "+plan.VG+" }")
		case "/home":
			entry(size, lv.FS,
				"method{ format } format{ }",
				"use_filesystem{ } filesystem{ "+lv.FS+" }",
				"mountpoint{ /home }",
				"lv_name{ home }",
				"lvmok{ }",
				"in_vg{ "+plan.VG+" }")
		}
	}
	recipeEnd := len(lines)
	if len(plan.LVs) > 0 {
		// Debian 12 的 LVM 写入确认框由 confirm_nooverwrite 驱动（屏幕文案就是
		// 「这些改动无法被撤销」）。只写 partman-lvm/confirm 时安装器仍会停下来要人
		// 点「是」，auto_lvm 就不算无人值守——2026-12-04 的整机复跑因此卡在确认框。
		lines = append(lines,
			"d-i partman-lvm/device_remove_lvm boolean true",
			"d-i partman-lvm/confirm boolean true",
			"d-i partman-lvm/confirm_nooverwrite boolean true")
	}
	// 续行符只在 expert_recipe 段内补：段外（disk/choose_recipe/partman-lvm）
	// 都是独立 d-i 问题，带续行符会把下一行并进自己的值。
	for i := recipeStart; i < recipeEnd; i++ {
		lines[i] = strings.TrimRight(lines[i], " \\")
		if i < recipeEnd-1 {
			lines[i] += " \\"
		}
	}
	return lines
}

// autoinstallPlanStorageLines 由计划生成 curtin storage v2 config 段。
func autoinstallPlanStorageLines(plan PartitionPlan) []string {
	lines := []string{"    config:"}
	add := func(s ...string) { lines = append(lines, s...) }
	size := func(sizeMB int) string {
		if sizeMB <= 0 {
			return "-1"
		}
		return strconv.Itoa(sizeMB) + "M"
	}

	add("      - type: disk")
	add("        id: disk0")
	add("        ptable: " + curtinPtable(plan.Table))
	add("        wipe: superblock")
	if plan.Bootloader.Location == "mbr" {
		add("        grub_device: true")
	}
	add("        preserve: false")
	add("        match:")
	add("          size: largest")

	for _, p := range plan.Partitions {
		partID := "part-" + string(p.Role)
		add("      - type: partition")
		add("        id: " + partID)
		add("        number: " + strconv.Itoa(p.Number))
		add("        device: disk0")
		add("        size: " + size(p.SizeMB))
		switch p.Role {
		case RoleESP:
			add("        flag: boot")
			// subiquity 的 needs_bootloader_partition() 在 UEFI 下要求存在
			// grub_device=true 且已格式化、挂到 /boot/efi 的分区；只打 flag
			// 会被判成“没有引导分区”。
			if plan.Firmware == FirmwareUEFI {
				add("        grub_device: true")
			}
		case RoleBoot:
			if plan.Table == "mbr" {
				add("        flag: boot")
			}
		}
		add("        preserve: false")
		fsID := "fmt-" + string(p.Role)
		switch p.Role {
		case RoleESP:
			add("      - type: format")
			add("        id: " + fsID)
			add("        volume: " + partID)
			add("        fstype: fat32")
			add("        preserve: false")
			add("      - type: mount")
			add("        id: mount-" + string(p.Role))
			add("        device: " + fsID)
			add("        path: /boot/efi")
		case RoleBoot, RoleHome, RoleRoot:
			add("      - type: format")
			add("        id: " + fsID)
			add("        volume: " + partID)
			add("        fstype: " + p.FS)
			add("        preserve: false")
			add("      - type: mount")
			add("        id: mount-" + string(p.Role))
			add("        device: " + fsID)
			add("        path: " + p.Mount)
		case RoleSwap:
			add("      - type: format")
			add("        id: " + fsID)
			add("        volume: " + partID)
			add("        fstype: swap")
			add("        preserve: false")
			// curtin 只有看到 path: swap 的 mount 才把 swap 写进 fstab；
			// 只 format 不 mount 时系统会退回 /swap.img，声明的 swap 分区形同虚设。
			add("      - type: mount")
			add("        id: mount-swap")
			add("        device: " + fsID)
			add("        path: swap")
		case RolePV:
			// subiquity 处理 lvm_volgroup.devices 时会按 id 取设备对象再读 size；
			// 若这里挂的是 format（fstype: lvm）的 id，取回的是 Filesystem 对象，
			// 没有 size 属性，会直接报 'Filesystem' object has no attribute 'size'。
			// 官方写法是把分区 id 直接交给 volgroup，PV 由 curtin 自己 pvcreate。
			add("      - type: lvm_volgroup")
			add("        id: " + plan.VG)
			add("        name: " + plan.VG)
			add("        devices: [" + partID + "]")
		}
	}
	for _, lv := range plan.LVs {
		id := "lv-" + strings.TrimPrefix(lv.Mount, "/")
		switch lv.Mount {
		case "swap":
			id = "lv-swap"
		case "/":
			id = "lv-root"
		case "/home":
			id = "lv-home"
		}
		add("      - type: lvm_partition")
		add("        id: " + id)
		add("        name: " + lv.Name)
		add("        volgroup: " + plan.VG)
		add("        size: " + size(lv.SizeMB))
		fsID := "fmt-" + id
		add("      - type: format")
		add("        id: " + fsID)
		add("        volume: " + id)
		add("        fstype: " + lv.FS)
		add("        preserve: false")
		if lv.Mount == "swap" {
			// 同 RoleSwap：必须落 path: swap 才会进 fstab。
			add("      - type: mount")
			add("        id: mount-" + id)
			add("        device: " + fsID)
			add("        path: swap")
		} else {
			add("      - type: mount")
			add("        id: mount-" + id)
			add("        device: " + fsID)
			add("        path: " + lv.Mount)
		}
	}
	return lines
}

// curtinPtable 把计划的 kickstart 语义分区表名翻译成 curtin/subiquity 认的名字。
// curtin 的对齐表（_m_partition_alignment_datatable）只有 msdos / gpt，
// 直接下发 "mbr" 会在 apply_autoinstall_config 里 KeyError: 'mbr'。
// 注意：计划里的 "mbr" 仍用于判断 /boot 的 flag: boot（kickstart 语义不变）。
func curtinPtable(table string) string {
	if table == "mbr" {
		return "msdos"
	}
	return table
}

// validateAutoinstallStorage 对渲染出的 curtin 存储段做下发前自检（T-139）：
//   - ptable 只能是 msdos / gpt（否则安装器对齐阶段必炸）；
//   - UEFI 必须存在挂到 /boot/efi 的 ESP，且该分区带 grub_device: true
//     （subiquity 的 needs_bootloader_partition 判定条件）；
//   - 声明了 swap 文件系统就必须有 path: swap 的 mount，否则 curtin 不写
//     fstab swap 行，声明的 swap 分区不会被启用。
//
// 只判这些硬性结构要求，几何/尺寸/顺序仍由 PartitionPlan 负责。
func validateAutoinstallStorage(plan PartitionPlan, lines []string) error {
	inESP := false
	espGrub := false
	efiMount := false
	swapFS := false
	swapMount := false
	for _, raw := range lines {
		line := strings.TrimSpace(raw)
		switch {
		case strings.HasPrefix(line, "ptable:"):
			t := strings.TrimSpace(strings.TrimPrefix(line, "ptable:"))
			if t != "msdos" && t != "gpt" {
				return NewErr(CodePartitionCurtinStorage)
			}
		case line == "id: part-esp":
			inESP = true
		case strings.HasPrefix(line, "id: "):
			inESP = false
		case inESP && line == "grub_device: true":
			espGrub = true
		case line == "path: /boot/efi":
			efiMount = true
		case line == "fstype: swap":
			swapFS = true
		case line == "path: swap":
			swapMount = true
		}
	}
	if plan.Firmware == FirmwareUEFI && (!espGrub || !efiMount) {
		return NewErr(CodePartitionCurtinStorage)
	}
	if swapFS && !swapMount {
		return NewErr(CodePartitionCurtinStorage)
	}
	return nil
}

// autoyastPlanPartitions 由计划生成 AutoYaST <partition> 节点（物理盘）。
// LVM 方案里 PV 用单独的形式（<lvm_group>，没有挂载点），由
// autoyastPlanPVPartition 生成，这里跳过 RolePV。
func autoyastPlanPartitions(plan PartitionPlan) []string {
	var out []string
	for _, p := range plan.Partitions {
		if p.Role == RolePV {
			continue
		}
		mount := p.Mount
		if p.Role == RoleSwap {
			mount = "swap"
		}
		out = append(out, susePartitionXML(mount, p.FS, p.SizeMB, p.Number))
	}
	return out
}

// autoyastPlanHasLVM 判断计划里是否有 LVM 物理卷。
func autoyastPlanHasLVM(plan PartitionPlan) bool {
	for _, p := range plan.Partitions {
		if p.Role == RolePV {
			return true
		}
	}
	return false
}

// autoyastPlanPVPartition 生成 LVM 物理卷的 <partition>：只声明 lvm_group 与尺寸，
// 不能带 <mount>（PV 没有文件系统挂载点，带上会被 profile.rng 判成非法组合）。
func autoyastPlanPVPartition(p PartitionSpec, vg string) string {
	size := "max"
	if p.SizeMB > 0 {
		size = strconv.Itoa(p.SizeMB) + " MB"
	}
	return "      <partition>\n" +
		"        <lvm_group>" + xmlEscape(vg) + "</lvm_group>\n" +
		"        <size>" + size + "</size>\n" +
		"        <partition_nr config:type=\"integer\">" + strconv.Itoa(p.Number) + "</partition_nr>\n" +
		"        <partition_type>primary</partition_type>\n" +
		"      </partition>\n"
}

// autoyastPlanLVDrive 生成卷组那一层的 <drive>：AutoYaST 用第二个 drive 表示 VG，
// <device> 是 VG 路径（/dev/<vg>），其中每个 <partition> 用 <lv_name> 标记逻辑卷。
func autoyastPlanLVDrive(plan PartitionPlan) string {
	vg := plan.VG
	if vg == "" {
		vg = "vg0"
	}
	var b strings.Builder
	b.WriteString("    <drive>\n")
	b.WriteString("      <device>/dev/" + xmlEscape(vg) + "</device>\n")
	// 卷组这一层必须用 CT_LVM 类型声明：Leap 15 的 storage-ng 已废弃 is_lvm_vg/lvm2，
	// 不声明时 YaST 把 /dev/<vg> 当物理盘去找，报 "Disk '/dev/vg0' was not found"。
	b.WriteString("      <type config:type=\"symbol\">CT_LVM</type>\n")
	b.WriteString("      <partitions config:type=\"list\">\n")
	for _, lv := range plan.LVs {
		mount := lv.Mount
		if mount == "" && lv.Name == "swap" {
			mount = "swap"
		}
		size := "max"
		if lv.SizeMB > 0 {
			size = strconv.Itoa(lv.SizeMB) + " MB"
		}
		b.WriteString("      <partition>\n")
		b.WriteString("        <lv_name>" + xmlEscape(lv.Name) + "</lv_name>\n")
		if mount != "" {
			b.WriteString("        <mount>" + xmlEscape(mount) + "</mount>\n")
		}
		b.WriteString("        <filesystem config:type=\"symbol\">" + xmlEscape(lv.FS) + "</filesystem>\n")
		b.WriteString("        <size>" + size + "</size>\n")
		b.WriteString("      </partition>\n")
	}
	b.WriteString("      </partitions>\n")
	b.WriteString("    </drive>\n")
	return b.String()
}

