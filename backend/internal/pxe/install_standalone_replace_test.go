package pxe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestPrepareInstall_StandaloneReplacesAdmission 锁定「standalone 单目标」语义：
// 换一台机器重新提交时，上一台的准入（含专用 chain）必须被清掉，否则旧机器仍能
// 拿到 chain 再装一遍（现场：取消/换机后旧 MAC 还在装，新机器反而拿不到引导）。
//
// 同时锁定「新 chain 不能被自己回收」：PrepareInstall 是「先落盘 chain、再清旧准入」，
// 清旧准入时的孤儿回收若不放过本次 MAC，会把刚写好的 boot/<mac>.ipxe 删掉，
// 目标机 iPXE 取 bootfile 直接 404（真实现场：Not found → Operating System not found）。
func TestPrepareInstall_StandaloneReplacesAdmission(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("SELF-AUTHORED-TEST-LOADER\n"), true)
	putArtifact(t, dir, m, "boot/snponly.efi", "gpl_binary", []byte("SELF-AUTHORED-TEST-EFI\n"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/vmlinuz", "kernel", []byte("FAKE-KERNEL\n"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/initrd.img", "initrd", []byte("FAKE-INITRD\n"), true)
	// 系统版本只从介质取：补一份 .treeinfo 让这份介质有版本记号（V10），
	// 否则备料阶段会按新口径 fail-closed（T-124）。
	if err := os.WriteFile(filepath.Join(dir, "iso", "4b257cb5418e", ".treeinfo"),
		[]byte("[general]\nfamily = Kylin Linux Advanced Server\nversion = V10\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	in := InstallInput{
		OSType: "kylin", TargetOS: "kylin", Template: "kickstart",
		TargetIP: "192.168.17.222", Gateway: "192.168.17.2", Netmask: "255.255.255.0",
		Hostname: "node1", NextServer: "192.168.17.1", DHCPMode: "standalone",
		ISOSha12: "4b257cb5418e",
		MAC:      "00:0c:29:85:df:35",
	}
	if _, err := s.PrepareInstall(in); err != nil {
		t.Fatalf("第一次提交失败: %v", err)
	}
	if mac, ok := s.BootTargetFor("000c2985df35"); !ok || mac.MAC == "" {
		t.Fatalf("第一次提交后旧 MAC 应在准入表内")
	}
	oldChain := filepath.Join(dir, "boot", "000c2985df35.ipxe")
	if _, err := os.Stat(oldChain); err != nil {
		t.Fatalf("第一次提交后专用 chain 必须落盘: %v", err)
	}

	in.MAC = "00:0c:29:26:2a:b3"
	if _, err := s.PrepareInstall(in); err != nil {
		t.Fatalf("换机提交失败: %v", err)
	}
	if _, ok := s.BootTargetFor("000c2985df35"); ok {
		t.Fatalf("换机提交后旧 MAC 不得继续留在准入表内")
	}
	if bt, ok := s.BootTargetFor("000c29262ab3"); !ok || !strings.Contains(bt.ChainName, "000c29262ab3") {
		t.Fatalf("新 MAC 应登记并指向自己的专用 chain，实际 %+v ok=%v", bt, ok)
	}
	newChain := filepath.Join(dir, "boot", "000c29262ab3.ipxe")
	if _, err := os.Stat(newChain); err != nil {
		t.Fatalf("换机提交后新专用 chain 必须仍在磁盘上（不得被自己当孤儿回收）: %v", err)
	}
	if _, err := os.Stat(oldChain); !os.IsNotExist(err) {
		t.Fatalf("换机后旧专用 chain 应被回收，实际 err=%v", err)
	}
	if _, ok := m.Lookup("boot/000c29262ab3.ipxe"); !ok {
		t.Fatal("新专用 chain 必须仍登记在清单中，否则 HTTP 取不到")
	}
}

// TestPrepareInstall_StandaloneRegistersReservedLease 锁定「一键装机会同时登记唯一
// 保留地址」：standalone 下只有准入不够，没有保留地址就无地址可发 → 本服务静默、
// 现场其它 DHCP 应答但无 bootfile（PXE-E53）。
func TestPrepareInstall_StandaloneRegistersReservedLease(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("X\n"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/vmlinuz", "kernel", []byte("K\n"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/initrd.img", "initrd", []byte("I\n"), true)
	if err := os.WriteFile(filepath.Join(dir, "iso", "4b257cb5418e", ".treeinfo"),
		[]byte("[general]\nfamily = Kylin Linux Advanced Server\nversion = V10\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	in := InstallInput{
		OSType: "kylin", TargetOS: "kylin", Template: "kickstart",
		TargetIP: "192.168.17.233", Gateway: "192.168.17.2", Netmask: "255.255.255.0",
		Hostname: "nodetest", NextServer: "192.168.17.1", DHCPMode: "standalone",
		ISOSha12: "4b257cb5418e", MAC: "00:0c:29:85:df:35",
	}
	if _, err := s.PrepareInstall(in); err != nil {
		t.Fatalf("提交失败: %v", err)
	}
	if !s.hasReservedTarget() {
		t.Fatal("standalone 一键装机后必须登记唯一保留地址")
	}
	req := saRequest(dhcpDiscover, 0x0021)
	req.CHAddr = [16]byte{}
	copy(req.CHAddr[:], []byte{0x00, 0x0c, 0x29, 0x85, 0xdf, 0x35})
	lease, ok := s.acquireStandaloneLease(req)
	if !ok || lease.IP != "192.168.17.233" || lease.Netmask != "255.255.255.0" {
		t.Fatalf("保留地址应可直接分配，ok=%v lease=%+v", ok, lease)
	}
	if lease.MAC == "" {
		t.Fatal("保留地址必须带登记 MAC 白名单，否则第二台会抢走")
	}
}
