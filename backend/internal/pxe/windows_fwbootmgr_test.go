package pxe

// windows_fwbootmgr_test.go —— Windows 装完必须把 Boot Manager 置为固件启动顺序首位。
//
// 缺陷现场（2026-12-04，Win2019 UEFI 整机）：bcdboot 只注册 NVRAM 项、不改 BootOrder，
// 固件顺序里网络排在 Windows 之前，装完重启仍会先撞一次 PXE。
// 修法：UEFI 分支里 bcdedit /set {fwbootmgr} displayorder {bootmgr} /addfirst。

import (
	"strings"
	"testing"
)

func TestWindowsInstallBAT_FirmwareBootOrderFirst(t *testing.T) {
	url := "http://192.168.17.1:8081/iso/6f0d388af9f8/sources/install.wim"
	bat := string(renderWindowsInstallBATDrivers(url, 0, "index", "1", nil, "00:0c:29:aa:bb:03", "http://192.168.17.1:8081", "", ""))

	const cmd = "bcdedit /set {fwbootmgr} displayorder {bootmgr} /addfirst"
	idx := strings.Index(bat, cmd)
	if idx < 0 {
		t.Fatalf("install.bat 缺固件启动顺序收尾命令:\n%s", bat)
	}
	// 必须是 UEFI 分支且失败只告警：BIOS 没有 {fwbootmgr}，直接执行会让脚本报错。
	lineStart := strings.LastIndex(bat[:idx], "\n") + 1
	line := bat[lineStart:strings.Index(bat[idx:], "\n")+idx]
	if !strings.Contains(line, `if /i "%OOBFW%"=="uefi"`) {
		t.Fatalf("固件启动顺序命令必须限定在 UEFI 分支: %q", line)
	}
	if warn := strings.Index(bat, "WARN fwbootmgr addfirst failed"); warn < 0 {
		t.Fatal("缺失败告警分支（老固件可能拒绝写入）")
	}
	// 必须在 bcd 收尾之后、回执之前执行：bcdboot 才创建 {bootmgr}。
	bcd := strings.Index(bat, ":oobfw_boot_done")
	rcpt := strings.Index(bat, installDonePath)
	if bcd < 0 || rcpt < 0 || !(bcd < idx && idx < rcpt) {
		t.Fatalf("执行顺序错误：boot_done=%d fwbootmgr=%d receipt=%d", bcd, idx, rcpt)
	}
}
