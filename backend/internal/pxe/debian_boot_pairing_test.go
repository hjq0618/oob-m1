package pxe

// debian_boot_pairing_test.go —— P8-MED-NETBOOT：引导件 ↔ 安装树版本配对的产品提示。
//
// 口径：配对结论必须是“可展示的事实”（谁是什么版本），而不是只抛一个 T-129；
// 只读查询不得改清单。

import (
	"strings"
	"testing"
)

func TestDebianBootPairingMatched(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "debian")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-35-amd64")
	if _, err := s.ReplaceDebianBootArtifacts(DebianBootInput{
		ISOSha12: sha, Kernel: debianBootKernel("6.1.0-35-amd64"),
		Initrd: []byte("netboot-initrd"), KernelVersion: "6.1.0-35-amd64",
	}); err != nil {
		t.Fatal(err)
	}
	p, err := s.DebianBootPairing(sha)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != BootPairMatched || p.KernelVersion != "6.1.0-35-amd64" {
		t.Fatalf("应为 matched，实得 %+v", p)
	}
	if len(p.TreeVersions) != 1 || p.TreeVersions[0] != "6.1.0-35" {
		t.Fatalf("安装树版本列表不符: %+v", p.TreeVersions)
	}
}

// 未换 netboot 时必须明确说“用的是 ISO 自带 initrd”，不能静默当作配好。
func TestDebianBootPairingUnregistered(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "debian")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-35-amd64")
	p, err := s.DebianBootPairing(sha)
	if err != nil {
		t.Fatal(err)
	}
	if p.State != BootPairUnregistered || p.KernelVersion != "" {
		t.Fatalf("应为 unregistered，实得 %+v", p)
	}
}

// 声明内核与 initrd 内部版本不一致：错误里必须带出两个版本，页面才能讲清差在哪。
func TestDebianBootMismatchCarriesVersions(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "debian")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-35-amd64")
	initrd := gzipBody(t, "cpio: lib/modules/6.1.0-39-amd64/kernel")

	_, err := s.ReplaceDebianBootArtifacts(DebianBootInput{
		ISOSha12: sha, Kernel: debianBootKernel("6.1.0-35-amd64"),
		Initrd: initrd, KernelVersion: "6.1.0-35-amd64",
	})
	if AsCode(err) != CodeDebianBootVersionMismatch {
		t.Fatalf("应 T-129，实得 %v", err)
	}
	d := AsBootPair(err)
	if d == nil || d.Kind != "initrd" || d.NetbootVersion != "6.1.0-35-amd64" || d.InitrdVersion != "6.1.0-39-amd64" {
		t.Fatalf("错误未携带两边版本: %+v", d)
	}
}

// 安装树里没有该内核的驱动模块：错误里必须列出树里真实存在的版本。
func TestDebianBootTreeMismatchListsTreeVersions(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "debian")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-35-amd64")

	_, err := s.ReplaceDebianBootArtifacts(DebianBootInput{
		ISOSha12: sha, Kernel: debianBootKernel("6.1.0-50-amd64"),
		Initrd: []byte("netboot-initrd"), KernelVersion: "6.1.0-50-amd64",
	})
	if AsCode(err) != CodeDebianBootVersionMismatch {
		t.Fatalf("应 T-129，实得 %v", err)
	}
	d := AsBootPair(err)
	if d == nil || d.Kind != "tree" || d.NetbootVersion != "6.1.0-50-amd64" {
		t.Fatalf("错误未携带声明版本: %+v", d)
	}
	if len(d.TreeVersions) != 1 || !strings.Contains(d.TreeVersions[0], "6.1.0-35") {
		t.Fatalf("未列出安装树真实版本: %+v", d.TreeVersions)
	}
}
