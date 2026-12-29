package pxe

import "strconv"

// form_storage.go —— custom_plain（表单尺寸）在 Ubuntu 两族的分区产物生成。
// 单位口径统一沿用 KS 表单：profileConfig 里的尺寸为 GB，0 表示「用满剩余」。
//
// 输出只拼装字符串，不做校验；结构合法性由 validatePartition 前置拦截。

func gbString(gb int) string { return strconv.Itoa(gb) + "G" }

// autoinstallStorageLines 生成 curtin storage v2 的 config 段（不含 "storage:" 头，
// 缩进以 4 空格为 config 的 key 缩进层级）。
//
// 直分区：disk → /boot(esp) → /(xfs) → swap → /home，分区号按出现顺序递增；
// LVM：disk → /boot → 余量作 pv → vg0 → root/swap/home 逻辑卷。
func autoinstallStorageLines(c profileConfig) []string {
	boot := c.BootSize
	if boot == 0 {
		boot = 1
	}

	lines := []string{"    config:"}
	add := func(s ...string) { lines = append(lines, s...) }

	add("      - type: disk")
	add("        id: disk0")
	add("        ptable: gpt")
	add("        wipe: superblock")
	if !c.LVM {
		add("        grub_device: true")
	}
	add("        preserve: false")
	add("        match:")
	add("          size: largest")

	// /boot：直分区与 LVM 都一样，独立于卷组外。
	add("      - type: partition")
	add("        id: part-boot")
	add("        number: 1")
	add("        device: disk0")
	add("        size: " + gbString(boot))
	add("        flag: boot")
	add("        preserve: false")
	add("      - type: format")
	add("        id: fmt-boot")
	add("        volume: part-boot")
	add("        fstype: xfs")
	add("        preserve: false")
	add("      - type: mount")
	add("        id: mount-boot")
	add("        device: fmt-boot")
	add("        path: /boot")

	rootSize := "-1"
	if c.RootSize > 0 {
		rootSize = gbString(c.RootSize)
	}
	if c.LVM {
		add("      - type: partition")
		add("        id: part-pv")
		add("        number: 2")
		add("        device: disk0")
		add("        size: -1")
		add("        preserve: false")
		// 同 profile_plan_render：volgroup 的 devices 必须是分区 id，
		// 挂 format（fstype: lvm）的 id 会让 subiquity 读 Filesystem.size 失败。
		add("      - type: lvm_volgroup")
		add("        id: vg0")
		add("        name: vg0")
		add("        devices: [part-pv]")

		add("      - type: lvm_partition")
		add("        id: lv-root")
		add("        name: root")
		add("        volgroup: vg0")
		add("        size: " + rootSize)
		add("      - type: format")
		add("        id: fmt-root")
		add("        volume: lv-root")
		add("        fstype: xfs")
		add("        preserve: false")
		add("      - type: mount")
		add("        id: mount-root")
		add("        device: fmt-root")
		add("        path: /")

		if c.SwapSize > 0 {
			add("      - type: lvm_partition")
			add("        id: lv-swap")
			add("        name: swap")
			add("        volgroup: vg0")
			add("        size: " + gbString(c.SwapSize))
			add("      - type: format")
			add("        id: fmt-swap")
			add("        volume: lv-swap")
			add("        fstype: swap")
			add("        preserve: false")
		}
		if c.HomeSize > 0 {
			add("      - type: lvm_partition")
			add("        id: lv-home")
			add("        name: home")
			add("        volgroup: vg0")
			add("        size: " + gbString(c.HomeSize))
			add("      - type: format")
			add("        id: fmt-home")
			add("        volume: lv-home")
			add("        fstype: xfs")
			add("        preserve: false")
			add("      - type: mount")
			add("        id: mount-home")
			add("        device: fmt-home")
			add("        path: /home")
		}
		return lines
	}

	add("      - type: partition")
	add("        id: part-root")
	add("        number: 2")
	add("        device: disk0")
	add("        size: " + rootSize)
	add("        preserve: false")
	add("      - type: format")
	add("        id: fmt-root")
	add("        volume: part-root")
	add("        fstype: xfs")
	add("        preserve: false")
	add("      - type: mount")
	add("        id: mount-root")
	add("        device: fmt-root")
	add("        path: /")

	number := 3
	if c.SwapSize > 0 {
		add("      - type: partition")
		add("        id: part-swap")
		add("        number: " + strconv.Itoa(number))
		add("        device: disk0")
		add("        size: " + gbString(c.SwapSize))
		add("        preserve: false")
		add("      - type: format")
		add("        id: fmt-swap")
		add("        volume: part-swap")
		add("        fstype: swap")
		add("        preserve: false")
		number++
	}
	if c.HomeSize > 0 {
		add("      - type: partition")
		add("        id: part-home")
		add("        number: " + strconv.Itoa(number))
		add("        device: disk0")
		add("        size: " + gbString(c.HomeSize))
		add("        preserve: false")
		add("      - type: format")
		add("        id: fmt-home")
		add("        volume: part-home")
		add("        fstype: xfs")
		add("        preserve: false")
		add("      - type: mount")
		add("        id: mount-home")
		add("        device: fmt-home")
		add("        path: /home")
	}
	return lines
}

// preseedRecipeLines 生成 partman expert_recipe（custom_plain）。
// 每行以 " \\" 续行；尺寸三元组为 MB 的 min/target/max，0 表示用满剩余（-1）。
func preseedRecipeLines(c profileConfig) []string {
	boot := c.BootSize
	if boot == 0 {
		boot = 1
	}

	recipeName := "oob-custom"
	if c.LVM {
		recipeName = "oob-lvm"
	}

	lines := []string{
		"d-i partman-auto/disk string /dev/sda",
		"d-i partman-auto/choose_recipe select " + recipeName,
		"d-i partman-auto/expert_recipe string                         \\",
		"      " + recipeName + " ::                                           \\",
	}

	entry := func(sizeSpec, fstype string, extras ...string) {
		lines = append(lines,
			"              "+sizeSpec+" "+fstype+"                            \\")
		for _, e := range extras {
			lines = append(lines,
				"                      "+e+"             \\")
		}
		lines = append(lines, "              .                                               \\")
	}

	// /boot 固定在卷组外。
	entry(strconv.Itoa(boot*1024)+" "+strconv.Itoa(boot*1024)+" "+strconv.Itoa(boot*1024),
		"ext4",
		"method{ format } format{ }",
		"use_filesystem{ } filesystem{ ext4 }",
		"mountpoint{ /boot }")

	if c.LVM {
		// 余量作 PV，随后逻辑卷按尺寸分配。
		entry("2000 3000 -1", "lvm",
			"method{ lvm }",
			"vg_name{ vg0 }")

		root := "2000 3000 -1"
		if c.RootSize > 0 {
			m := strconv.Itoa(c.RootSize * 1024)
			root = m + " " + m + " " + m
		}
		entry(root, "ext4",
			"method{ format } format{ }",
			"use_filesystem{ } filesystem{ ext4 }",
			"mountpoint{ / }",
			"lv_name{ root }",
			"vg_name{ vg0 }")

		if c.SwapSize > 0 {
			m := strconv.Itoa(c.SwapSize * 1024)
			entry(m+" "+m+" "+m, "linux-swap",
				"method{ swap } format{ }",
				"lv_name{ swap }",
				"vg_name{ vg0 }")
		}
		if c.HomeSize > 0 {
			m := strconv.Itoa(c.HomeSize * 1024)
			entry(m+" "+m+" "+m, "ext4",
				"method{ format } format{ }",
				"use_filesystem{ } filesystem{ ext4 }",
				"mountpoint{ /home }",
				"lv_name{ home }",
				"vg_name{ vg0 }")
		}

		lines = append(lines,
			"d-i partman-lvm/device_remove_lvm boolean true",
			"d-i partman-lvm/confirm boolean true")
		return lines
	}

	rootSpec := "2000 3000 -1"
	if c.RootSize > 0 {
		m := strconv.Itoa(c.RootSize * 1024)
		if c.HomeSize > 0 || c.SwapSize > 0 {
			rootSpec = m + " " + m + " " + m
		} else {
			rootSpec = m + " " + m + " -1"
		}
	}
	entry(rootSpec, "ext4",
		"method{ format } format{ }",
		"use_filesystem{ } filesystem{ ext4 }",
		"mountpoint{ / }")

	if c.SwapSize > 0 {
		m := strconv.Itoa(c.SwapSize * 1024)
		entry(m+" "+m+" "+m, "linux-swap",
			"method{ swap } format{ }")
	}
	if c.HomeSize > 0 {
		m := strconv.Itoa(c.HomeSize * 1024)
		entry(m+" "+m+" -1", "ext4",
			"method{ format } format{ }",
			"use_filesystem{ } filesystem{ ext4 }",
			"mountpoint{ /home }")
	}
	return lines
}
