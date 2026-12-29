package pxe

// install_media_classify_test.go —— 第二轮 N2/N3 回归：介质 OS 归类、存量回填、
// 自动匹配锁定介质目录、多命中版本择优、未归类显式选择告警、孤儿 chain 窄口回收。
//
// 回归口径（D 路现网 5 份真实介质，真机 ISO 不便入测试，以合成元数据覆盖同类判定）：
//
//	97f3d7ffb032  ubuntu 24.04.5        → ubuntu
//	4b257cb5418e  CentOS 7.9            → centos-rhel
//	6f0d388af9f8  Kylin V10 SP3         → kylin
//	625044388ee6  Oracle Linux 6.10     → centos-rhel
//	f651cf4972bc  Windows Server 2019    → windows

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestClassifyMediaOS_RealFiveMediaSignals(t *testing.T) {
	cases := []struct {
		name string
		sig  mediaSignals
		want string
	}{
		{
			name: "ubuntu-24.04.5",
			sig: mediaSignals{
				hasCasper: true,
				label:     "Ubuntu 24.04.5 LTS amd64",
				fileName:  "ubuntu-24.04.5-live-server-amd64.iso",
			},
			want: "ubuntu",
		},
		{
			name: "centos-7.9",
			sig: mediaSignals{
				hasTreeinfo:   true,
				hasStage2:     true,
				kernelPXEBoot: true,
				label:         "CentOS Linux 7 x86_64",
				fileName:      "centos-7.9.iso",
				treeInfo:      "name = CentOS Linux 7\nfamily = CentOS",
			},
			want: "centos-rhel",
		},
		{
			// 回归：CentOS 7 DVD 的 .treeinfo 会列出 LiveOS/squashfs.img。
			// 裸 squashfs 只是结构和 stage2 线索，不能据此判成 ubuntu。
			name: "centos-7.9-treeinfo-squashfs",
			sig: mediaSignals{
				hasTreeinfo:   true,
				hasStage2:     true,
				kernelPXEBoot: true,
				label:         "CentOS 7 x86_64",
				fileName:      "CentOS-7-x86_64-DVD-2207-02.iso",
				treeInfo:      "[images-x86_64]\nstage2 = LiveOS/squashfs.img\nname = CentOS Linux 7\nfamily = CentOS",
			},
			want: "centos-rhel",
		},
		{
			name: "openeuler-22.03-sp4",
			sig: mediaSignals{
				hasTreeinfo:   true,
				hasStage2:     true,
				kernelPXEBoot: true,
				label:         "openEuler 22.03 LTS SP4 x86_64",
				fileName:      "openEuler-22.03-LTS-SP4-everything-x86_64-dvd.iso",
				treeInfo:      "family = openEuler\nname = openEuler 22.03 LTS SP4\n",
			},
			// 显式分支：openEuler 不能继续伪装成 centos-rhel，否则桌面组/版本口径都错。
			want: "openeuler",
		},
		{
			name: "kylin-v10-sp3",
			sig: mediaSignals{
				label:    "Kylin V10 SP3 x86_64",
				fileName: "Kylin-Server-V10-SP3.iso",
			},
			want: "kylin",
		},
		{
			name: "oracle-linux-6.10",
			sig: mediaSignals{
				label:    "Oracle Linux Server 6.10",
				fileName: "OracleLinux-R6.10-x86_64.iso",
			},
			want: "centos-rhel",
		},
		{
			name: "debian-12-netinst",
			sig: mediaSignals{
				label:    "Debian GNU/Linux 12.5.0 amd64",
				fileName: "debian-12.5.0-amd64-netinst.iso",
				treeInfo: "Debian GNU/Linux 12.5.0 \"Bookworm\" - Official amd64 NETINST",
			},
			want: "debian",
		},
		{
			name: "sles-15-sp5",
			sig: mediaSignals{
				label:    "SLES 15 SP5 x86_64",
				fileName: "SLES-15-SP5-Full-x86_64-DVD1.iso",
				treeInfo: "SLES 15 SP5",
			},
			want: "suse",
		},
		{
			name: "opensuse-leap-15.5",
			sig: mediaSignals{
				label:    "openSUSE Leap 15.5 x86_64",
				fileName: "openSUSE-Leap-15.5-DVD-x86_64.iso",
			},
			want: "suse",
		},
		{
			name: "windows-server-2019",
			sig: mediaSignals{
				hasWIM:   true,
				label:    "Windows Server 2019 SERVERSTANDARD",
				fileName: "windows-server-2019.iso",
				treeInfo: "sources/install.wim",
			},
			want: "windows",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyMediaOS(tc.sig); got != tc.want {
				t.Fatalf("归类 = %q, want %q", got, tc.want)
			}
		})
	}
}

// 存量回填：清单里 os_key 为空的 5 组介质，按结构化信号重判后就地回写并持久化一次；
// 二次调用幂等、不再落盘。
func TestBackfillMediaOSKeys_PopulatesEmptyAndIdempotent(t *testing.T) {
	s, dir, m := newInstallService(t)

	putArtifact(t, dir, m, "iso/97f3d7ffb032/iso-image.iso", "iso-image", []byte("U"), true)
	putArtifact(t, dir, m, "iso/97f3d7ffb032/casper/vmlinuz", "kernel", []byte("KU"), true)
	putArtifact(t, dir, m, "iso/97f3d7ffb032/casper/initrd", "initrd", []byte("IU"), true)

	putArtifact(t, dir, m, "iso/4b257cb5418e/centos-7.9.iso", "iso-image", []byte("C"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/.treeinfo", "treeinfo", []byte("T"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/images/install.img", "stage2", []byte("S"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/images/pxeboot/vmlinuz", "kernel", []byte("KC"), true)

	putArtifact(t, dir, m, "iso/6f0d388af9f8/Kylin-Server-V10-SP3.iso", "iso-image", []byte("K"), true)

	putArtifact(t, dir, m, "iso/625044388ee6/OracleLinux-R6.10-x86_64.iso", "iso-image", []byte("O"), true)

	putArtifact(t, dir, m, "iso/f651cf4972bc/windows-server-2019.iso", "iso-image", []byte("W"), true)
	putArtifact(t, dir, m, "iso/f651cf4972bc/sources/boot.wim", "wim", []byte("WIM"), true)

	want := map[string]string{
		"97f3d7ffb032": "ubuntu",
		"4b257cb5418e": "centos-rhel",
		"6f0d388af9f8": "kylin",
		"625044388ee6": "centos-rhel",
		"f651cf4972bc": "windows",
	}
	s.backfillMediaOSKeys()
	for sha12, osKey := range want {
		for _, it := range m.Items {
			if strings.HasPrefix(it.Name, "iso/"+sha12+"/") && it.OSKey != osKey {
				t.Fatalf("介质 %s 条目 %q 归类 = %q, want %q", sha12, it.Name, it.OSKey, osKey)
			}
		}
	}

	// 幂等：二次回填不产生新的落盘次数，归类稳定不变。
	callsBefore := m.persistCalls
	s.backfillMediaOSKeys()
	if m.persistCalls != callsBefore {
		t.Fatalf("二次回填不应再次落盘，persistCalls %d → %d", callsBefore, m.persistCalls)
	}
}

// N2 真机回归：目标 centos-rhel + 自动介质，必须命中 CentOS 7.9（4b257cb5418e），
// 内核串前缀必须 iso/4b257cb5418e/；不得取自 Ubuntu 或 Oracle Linux。
func TestAutoMatch_CentOSRHLElectsCentOSMedia(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("LOADER"), true)

	// Ubuntu 介质
	putArtifact(t, dir, m, "iso/97f3d7ffb032/ubuntu-24.04.5.iso", "iso-image", []byte("U"), true)
	putArtifact(t, dir, m, "iso/97f3d7ffb032/vmlinuz", "kernel", []byte("KU"), true)
	putArtifact(t, dir, m, "iso/97f3d7ffb032/initrd", "initrd", []byte("IU"), true)
	markMediaOSKey(t, m, "iso/97f3d7ffb032/ubuntu-24.04.5.iso", "ubuntu")

	// CentOS 7.9 介质（必须命中）
	putArtifact(t, dir, m, "iso/4b257cb5418e/centos-7.9.iso", "iso-image", []byte("C"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/vmlinuz", "kernel", []byte("KC"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/initrd.img", "initrd", []byte("IC"), true)
	markMediaOSKey(t, m, "iso/4b257cb5418e/centos-7.9.iso", "centos-rhel")

	// Oracle Linux 6.10 介质（同大类但版本不符，不应压过 CentOS 7.9）
	putArtifact(t, dir, m, "iso/625044388ee6/OracleLinux-R6.10.iso", "iso-image", []byte("O"), true)
	putArtifact(t, dir, m, "iso/625044388ee6/vmlinuz", "kernel", []byte("KO"), true)
	putArtifact(t, dir, m, "iso/625044388ee6/initrd.img", "initrd", []byte("IO"), true)
	markMediaOSKey(t, m, "iso/625044388ee6/OracleLinux-R6.10.iso", "centos-rhel")

	sha, osKey, _, err := resolveInstallMedia(m, dir, "centos-rhel", "")
	if err != nil {
		t.Fatalf("自动匹配失败: %v", err)
	}
	if sha != "4b257cb5418e" {
		t.Fatalf("自动匹配命中 %q, want 4b257cb5418e", sha)
	}
	if osKey != "centos-rhel" {
		t.Fatalf("介质 os_key = %q, want centos-rhel", osKey)
	}

	// 全链路备料：内核名必须落在 CentOS 介质目录下。
	in := defaultInstallInput()
	in.TargetOS = "centos-rhel"
	in.OSType = "centos-rhel"
	in.OSVersion = "7.9"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("PrepareInstall 失败: %v", err)
	}
	if !strings.HasPrefix(plan.KernelName, "iso/4b257cb5418e/") {
		t.Fatalf("内核串 = %q, 必须前缀 iso/4b257cb5418e/", plan.KernelName)
	}
}

// 多命中不再按版本择优：版本是介质自身属性，方案不再登记 os_version。
// 自动匹配取首份，并给出「如需指定请手动选择」的告警（绝不静默取错配介质）。
func TestAutoMatch_MultiHitTakesFirstWithWarning(t *testing.T) {
	_, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/centos-7.8.iso", "iso-image", []byte("A"), true)
	putArtifact(t, dir, m, "iso/bbbbbbbbbbbb/centos-7.9.iso", "iso-image", []byte("B"), true)
	markMediaOSKey(t, m, "iso/aaaaaaaaaaaa/centos-7.8.iso", "centos-rhel")
	markMediaOSKey(t, m, "iso/bbbbbbbbbbbb/centos-7.9.iso", "centos-rhel")

	sha, _, warn, err := resolveInstallMedia(m, dir, "centos-rhel", "")
	if err != nil {
		t.Fatalf("自动匹配失败: %v", err)
	}
	if sha != "aaaaaaaaaaaa" {
		t.Fatalf("多命中应取首份 aaaaaaaaaaaa, want aaaaaaaaaaaa got %q", sha)
	}
	if !strings.Contains(warn, "2 份") || !strings.Contains(warn, "手动选择") {
		t.Fatalf("多命中必须告警并提示手动选择, warn=%q", warn)
	}
}

// 显式选中未归类介质：不拒绝，但计划告警必须说明无法校验系统一致性。
func TestExplicitUnclassifiedMedia_WarnsNotRejected(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("LOADER"), true)
	const legacyISO = "iso/dddddddddddd/legacy.iso"
	putArtifact(t, dir, m, legacyISO, "iso-image", []byte("L"), true)
	putArtifact(t, dir, m, "iso/dddddddddddd/vmlinuz", "kernel", []byte("KL"), true)
	putArtifact(t, dir, m, "iso/dddddddddddd/initrd.img", "initrd", []byte("IL"), true)

	in := defaultInstallInput()
	in.ISOSha12 = "dddddddddddd"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("显式未归类介质不得拒绝，得到 err=%v", err)
	}
	found := false
	for _, w := range plan.Warnings {
		if strings.Contains(w, "未归类") && strings.Contains(w, "一致性") {
			found = true
		}
	}
	if !found {
		t.Fatalf("未归类介质告警缺失，Warnings=%v", plan.Warnings)
	}
}

// N3：只回收 boot/ 下 MAC 形态且 MAC 已不在准入表的 chain；在册 chain 与非 MAC
// 形态引导文件（boot.ipxe / local.ipxe）一律保留。
func TestReclaimOrphanBootChains_NarrowScope(t *testing.T) {
	s, dir, m := newInstallService(t)

	// 在册目标：001122334455。
	if err := s.SetBootTarget(BootTarget{
		MAC: "00:11:22:33:44:55", IP: "192.168.10.20",
		Hostname: "node-01", OSType: "centos-rhel", OSVersion: "7.9",
		MenuName: "menu/m.cfg", Once: true,
	}); err != nil {
		t.Fatalf("登记目标失败: %v", err)
	}
	putArtifact(t, dir, m, "boot/001122334455.ipxe", "script", []byte("#!ipxe\nchain menu/m.cfg\n"), true)
	// 孤儿：66778899aabb 已不在表内。
	putArtifact(t, dir, m, "boot/66778899aabb.ipxe", "script", []byte("#!ipxe\n"), true)
	// 非 MAC 形态：必须保留。
	putArtifact(t, dir, m, "boot/boot.ipxe", "script", []byte("#!ipxe\n"), true)
	putArtifact(t, dir, m, localBootChainName, "script", []byte(localBootChainBody), true)

	removed := s.reclaimOrphanBootChains()
	if removed != 1 {
		t.Fatalf("回收孤儿 chain 数 = %d, want 1", removed)
	}
	if _, ok := m.Lookup("boot/66778899aabb.ipxe"); ok {
		t.Fatal("孤儿 chain 清单条目未移除")
	}
	orphanFull := filepath.Join(dir, "boot/66778899aabb.ipxe")
	if _, err := os.Stat(orphanFull); !os.IsNotExist(err) {
		t.Fatal("孤儿 chain 磁盘文件未删除")
	}
	for _, kept := range []string{"boot/001122334455.ipxe", "boot/boot.ipxe", localBootChainName} {
		if _, ok := m.Lookup(kept); !ok {
			t.Fatalf("在册/非 MAC 文件 %q 被误删", kept)
		}
	}

	// 清空登记表后，在册 chain 也成为孤儿并被回收；非 MAC 文件仍保留。
	s.ClearBootTargets()
	if _, ok := m.Lookup("boot/001122334455.ipxe"); ok {
		t.Fatal("清空登记表后在册 chain 应被回收")
	}
	for _, kept := range []string{"boot/boot.ipxe", localBootChainName} {
		if _, ok := m.Lookup(kept); !ok {
			t.Fatalf("清空后非 MAC 文件 %q 被误删", kept)
		}
	}
}

// F-06 回归：准入表是进程内存态，重启后为空；上一轮残留的 per-MAC chain 必须在
// 启动自检时按窄口回收，不能留在清单/磁盘上成为孤儿 chain。
func TestStartupSelfCheck_ReclaimsStaleChainsOnFreshService(t *testing.T) {
	s, dir, m := newInstallService(t)

	putArtifact(t, dir, m, "boot/66778899aabb.ipxe", "script", []byte("#!ipxe\n"), true)
	putArtifact(t, dir, m, "boot/boot.ipxe", "script", []byte("#!ipxe\n"), true)

	s.startupSelfCheck()

	if _, ok := m.Lookup("boot/66778899aabb.ipxe"); ok {
		t.Fatal("启动自检未回收残留 per-MAC chain")
	}
	if _, ok := m.Lookup("boot/boot.ipxe"); !ok {
		t.Fatal("非 MAC 形态 chain 被误删")
	}
	if _, err := os.Stat(filepath.Join(dir, "boot/66778899aabb.ipxe")); !os.IsNotExist(err) {
		t.Fatal("残留 chain 磁盘文件未删除")
	}
}
