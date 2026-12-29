package pxe

// snponly_boot_test.go —— UEFI x64 首选 snponly.efi 与「现场未就位时回退 ipxe.efi」的
// 降级契约。实测依据：VMware UEFI + e1000e 下完整驱动版 ipxe.efi 能加载但接管不到
// 网卡，必须改用只封装固件 SNP 驱动的 snponly.efi。

import (
	"net"
	"testing"
)

func TestBootfile_UEFIPrefersSnponlyWhenPresent(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	cfg.Bind = "192.168.10.5"
	cfg.NextServer = "192.168.10.5"
	s := NewService(nil, nil, nil, nil, cfg)
	// 准入为空恒 fail-closed：「通用引导」已下线；本用例只验证「按架构选引导器」，
	// 故先登记该 MAC 作为准入。
	if err := s.SetBootTarget(BootTarget{
		MAC: "00:11:22:33:44:55", IP: "192.168.10.20",
		ChainName: "boot/001122334455.ipxe", OSType: "kylin", OSVersion: "v10",
	}); err != nil {
		t.Fatalf("SetBootTarget: %v", err)
	}
	if err := EnsureDefaultManifest(dir); err != nil {
		t.Fatalf("EnsureDefaultManifest: %v", err)
	}
	m, err := s.ensureManifest()
	if err != nil {
		t.Fatalf("ensureManifest: %v", err)
	}
	putArtifact(t, dir, m, "boot/snponly.efi", "gpl_binary", []byte("snponly-bytes"), true)

	next := net.ParseIP("192.168.10.5").To4()
	req := dhcpReqForMAC("00:11:22:33:44:55", false)
	bf, ok := s.bootfileFor(req, cfg, next)
	if !ok || bf != "boot/snponly.efi" {
		t.Fatalf("snponly 就位时 UEFI 应下发 snponly，得到 ok=%v bf=%q", ok, bf)
	}
}

func TestBootfile_UEFIFallsBackToIPXEWhenSnponlyMissing(t *testing.T) {
	// 空资产目录：清单里 snponly 未就位 → 回退完整驱动版 ipxe.efi，绝不发 404 名字。
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	cfg.Bind = "192.168.10.5"
	cfg.NextServer = "192.168.10.5"
	s := NewService(nil, nil, nil, nil, cfg)
	// 准入为空恒 fail-closed：「通用引导」已下线；本用例只验证「按架构选引导器」，
	// 故先登记该 MAC 作为准入。
	if err := s.SetBootTarget(BootTarget{
		MAC: "00:11:22:33:44:55", IP: "192.168.10.20",
		ChainName: "boot/001122334455.ipxe", OSType: "kylin", OSVersion: "v10",
	}); err != nil {
		t.Fatalf("SetBootTarget: %v", err)
	}
	if err := EnsureDefaultManifest(dir); err != nil {
		t.Fatalf("EnsureDefaultManifest: %v", err)
	}
	next := net.ParseIP("192.168.10.5").To4()
	req := dhcpReqForMAC("00:11:22:33:44:55", false)
	bf, ok := s.bootfileFor(req, cfg, next)
	if !ok || bf != "boot/ipxe.efi" {
		t.Fatalf("snponly 缺位应回退 ipxe.efi，得到 ok=%v bf=%q", ok, bf)
	}
	// BIOS 架构不受影响。
	bios := dhcpReqForMAC("00:11:22:33:44:55", false)
	bios.Opt = nil
	bios.Opt = []Option{{Code: optMsgType, Data: []byte{dhcpDiscover}}}
	if bf, ok := s.bootfileFor(bios, cfg, next); !ok || bf != "boot/undionly.kpxe" {
		t.Fatalf("BIOS 应仍下发 undionly.kpxe，得到 ok=%v bf=%q", ok, bf)
	}
}

// TestProxyBootfile_AllSelectionsCoveredByBundledAssets 回归 F-03：
// 代码按 Option 93 架构选择的引导文件，必须都在随包资产清单内；
// 否则代码指向一个未分发的 NBP，固件必然 404。
func TestProxyBootfile_AllSelectionsCoveredByBundledAssets(t *testing.T) {
	bundled := make(map[string]bool)
	for _, a := range BundledGPLAssets() {
		bundled[a.Name] = true
	}
	// 覆盖 proxyBootfile 全部分支：BIOS x86 / PC98、UEFI x64 两种编码、UEFI ARM64。
	for _, arch := range []uint16{0x00, 0x01, 0x07, 0x09, 0x10, 0x0A, 0x0B} {
		bf := proxyBootfile(arch)
		if bf == "" {
			t.Errorf("arch 0x%02x 未选择引导文件", arch)
			continue
		}
		if !bundled[bf] {
			t.Errorf("arch 0x%02x 选择的 %s 不在随包资产清单内", arch, bf)
		}
	}
	// 未知架构必须返回空串（静默不应答），不得兜底错架构引导器。
	if bf := proxyBootfile(0x99); bf != "" {
		t.Errorf("未知架构不应返回引导文件，得到 %q", bf)
	}
}
