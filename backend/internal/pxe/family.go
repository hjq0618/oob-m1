package pxe

import "strings"

// family.go —— 应答族分类器。
//
// 把目标 OS + 应答格式归一到八条互不重叠的族，供分区渲染器 / 校验层按族分流：
//   - windows：unattend 链路，本轮分区改造不触碰；
//   - el6：CentOS/RHEL 6（centos-rhel 且 os_version 前缀 "6"），老 anaconda；
//   - el7plus：CentOS7+ / 麒麟 / UOS / openEuler，新 anaconda（openEuler 复用
//     el7plus 的 kickstart 骨架，但保留独立 target_os 与桌面策略）；
//   - ubuntu_autoinstall：Ubuntu cloud-init / Subiquity；
//   - ubuntu_preseed：Ubuntu Debian-installer preseed；
//   - debian_preseed：Debian Debian-installer preseed（与 Ubuntu 共用 d-i 语法，
//     但安装源、包组、分区配方、介质识别独立，不能混用 Ubuntu 分支）；
//   - suse_autoyast：SLES / openSUSE AutoYaST XML（schema 与 kickstart/preseed
//     完全不同，安装源、软件 pattern、分区、静态网络均独立渲染）。
//
// 族判定只依赖已归一化的 profileConfig，不读取原始 body，避免口径分叉。

const (
	FamilyWindows       = "windows"
	FamilyEl6           = "el6"
	FamilyEl7Plus       = "el7plus"
	FamilyUbuntuAuto    = "ubuntu_autoinstall"
	FamilyUbuntuPreseed = "ubuntu_preseed"
	FamilyDebianPreseed = "debian_preseed"
	FamilySuseAutoYaST  = "suse_autoyast"
)

// answerFamily 返回配置所属应答族。TargetOS 已在 parseProfileConfig 白名单内，
// 未识别值兜底 el7plus 不会静默放行——parse 层先做 OS 白名单校验。
func answerFamily(c profileConfig) string {
	switch c.TargetOS {
	case "windows":
		return FamilyWindows
	case "centos-rhel":
		if hasOSMajor(c.OSVersion, "6") {
			return FamilyEl6
		}
		return FamilyEl7Plus
	case "kylin", "uos":
		return FamilyEl7Plus
	case "openeuler":
		// openEuler 的 .treeinfo / stage2 / pxeboot 结构与 RHEL7+ 一致，
		// 复用 el7plus kickstart；但它是独立 OS 类型，不并入 centos-rhel。
		return FamilyEl7Plus
	case "ubuntu":
		if c.AnswerFormat == "preseed" {
			return FamilyUbuntuPreseed
		}
		return FamilyUbuntuAuto
	case "debian":
		return FamilyDebianPreseed
	case "suse":
		return FamilySuseAutoYaST
	}
	return FamilyEl7Plus
}

// hasOSMajor 判断版本号是否以指定主版本前缀开头（如 "6.8" → 6）。
// 版本留空返回 false，由调用方按兜底族处理。
func hasOSMajor(version, major string) bool {
	v := strings.TrimSpace(version)
	if v == "" {
		return false
	}
	return strings.HasPrefix(v, major)
}
