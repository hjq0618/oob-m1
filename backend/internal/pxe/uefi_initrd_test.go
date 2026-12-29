package pxe

import (
	"strings"
	"testing"
)

// TestInstallMenuUEFIInitrdArg 锁死 UEFI 分支必须把 initrd 名字写进内核命令行。
//
// 背景：iPXE 的 UEFI linux loader 不通过 boot_params 交接 initrd，内核必须在
// 命令行上看到 initrd=<文件名> 才会去取内存里的 initramfs；缺失时内核直接
// panic "No filesystem could mount root, tried:"（麒麟 V10 SP3 UEFI 实测复现）。
// BIOS 走 boot_params，保持原样即可，因此这里同时要求 BIOS 那条 imgargs 不被污染。
func TestInstallMenuUEFIInitrdArg(t *testing.T) {
	menu, ok := templateText("install_menu.txt")
	if !ok {
		t.Fatal("缺 install_menu.txt")
	}

	var biosLine, efiLine, efiGuard string
	for _, line := range strings.Split(menu, "\n") {
		if !strings.HasPrefix(line, "imgargs vmlinuz ") {
			continue
		}
		// UEFI 分支现在由 `iseq ... || goto boot_now` 守卫，imgargs 行本身
		// 不带 iseq（否则 BIOS 下 iseq 失败会终止脚本，见 ipxe.org/46022001）。
		if strings.Contains(line, "initrd=initrd.img") {
			efiLine = line
		} else {
			biosLine = line
		}
	}
	for _, line := range strings.Split(menu, "\n") {
		if strings.HasPrefix(line, "iseq ${platform} efi || goto boot_now") {
			efiGuard = line
		}
	}
	if efiGuard == "" {
		t.Fatalf("install_menu.txt 缺 UEFI 分支守卫（BIOS 下 iseq 失败会终止脚本）:\n%s", menu)
	}
	if biosLine == "" {
		t.Fatalf("install_menu.txt 缺 BIOS 分支 imgargs 行:\n%s", menu)
	}
	if efiLine == "" {
		t.Fatalf("install_menu.txt 缺 UEFI 分支 imgargs 行（UEFI 下会 kernel panic）:\n%s", menu)
	}
	if !strings.Contains(efiLine, " initrd=initrd.img") {
		t.Fatalf("UEFI imgargs 缺 initrd=initrd.img:\n%s", efiLine)
	}
	for _, want := range []string{"ip=dhcp", "inst.repo=", "inst.stage2=", "inst.ks="} {
		if !strings.Contains(efiLine, want) && !strings.Contains(efiLine, "@@") {
			t.Fatalf("UEFI imgargs 缺 %q:\n%s", want, efiLine)
		}
	}
	if strings.Contains(biosLine, "initrd=") {
		t.Fatalf("BIOS imgargs 不应带 initrd=（避免双份 initramfs）:\n%s", biosLine)
	}
}

// TestKickstartProfileReboot 装机应答必须带 reboot，否则 anaconda 装完停在
// "Installation complete. Press ENTER to quit:" 等人工回车（实测：麒麟 V10 SP3
// BIOS/UEFI 两次都卡在这里）。
func TestKickstartProfileReboot(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"text",` +
		`"partition":"auto","hostname":"kylinbios","ip_mode":"dhcp",` +
		`"desktop":"none","root_password":"Auto!2345"}`)
	out, err := renderProfileAnswer(body, profileVars())
	if err != nil {
		t.Fatalf("渲染失败: %v", err)
	}
	ks := string(out)
	pk := strings.Index(ks, "%packages\n")
	rb := strings.Index(ks, "\nreboot\n")
	if rb < 0 {
		t.Fatalf("kickstart 缺 reboot 指令（装完会停在 Press ENTER）:\n%s", ks)
	}
	if pk >= 0 && rb > pk {
		t.Fatalf("reboot 必须在 packages 段之前（顶层指令位置）:\n%s", ks)
	}
}
