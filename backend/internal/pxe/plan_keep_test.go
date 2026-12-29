package pxe

// plan_keep_test.go —— 回归：③ 备料（PrepareInstall 的准入重登记）不得抹掉该台已选的 PlanID。
//
// 背景（阶段 4 真机成功路径暴露）：PrepareInstall 在产物落盘后会重登记 BootTarget 补
// menu/chain 名，原实现没带 PlanID → 内存与 pxe_targets 里的 plan_id 都被抹成 0，
// 于是 ③ 立刻退回「未选方案」、可备料变 0，⑤ 的「重新下发启动项」也拿不到方案。

import (
	"strings"
	"testing"
)

func TestPrepare_KeepsPlanID(t *testing.T) {
	dir := t.TempDir()
	mac := "00:0c:29:85:df:35"
	loaderSHA := ce2ePut(t, dir, "boot/undionly.kpxe", []byte("#!ipxe\n# SELF-AUTHORED FAKE LOADER\n"))
	kernelName := "iso/" + strings.Repeat("a", 12) + "/vmlinuz"
	initrdName := "iso/" + strings.Repeat("b", 12) + "/initrd.img"
	ce2eWriteManifest(t, dir, []ManifestItem{
		ce2eItem("boot/undionly.kpxe", "gpl_binary", loaderSHA, true),
		ce2eItem(kernelName, "kernel", ce2ePut(t, dir, kernelName, []byte("FAKE VMLINUZ TEXT\n")), true),
		ce2eItem(initrdName, "initrd", ce2ePut(t, dir, initrdName, []byte("FAKE INITRD TEXT\n")), true),
	})

	db := newPersistDB(t)
	s := NewService(db, nil, nil, nil, ce2eConfig(dir))

	// ② 登记 + 选方案（plan_id=5），IP 由地址池分配。
	if err := s.SetBootTarget(BootTarget{
		MAC: mac, IP: "192.168.17.98", Netmask: "255.255.255.0",
		Hostname: "node-e2e", OSType: "ubuntu", OSVersion: "24.04",
		PlanID: 5, Once: true,
	}); err != nil {
		t.Fatalf("SetBootTarget: %v", err)
	}

	in := ce2eInstallInput()
	in.MAC = mac
	in.TargetIP = "192.168.17.98"
	if _, err := s.PrepareInstall(in); err != nil {
		t.Fatalf("PrepareInstall 失败: %v (code=%s)", err, AsCode(err))
	}

	tgt, ok := s.BootTargetFor(mac)
	if !ok {
		t.Fatal("备料后准入条目不应消失")
	}
	if tgt.PlanID != 5 {
		t.Fatalf("备料后 PlanID 应保持 5，实际 %d（③ 会退回「未选方案」）", tgt.PlanID)
	}
	if tgt.MenuName == "" || tgt.ChainName == "" {
		t.Fatalf("备料后应补上产物名，实际 menu=%q chain=%q", tgt.MenuName, tgt.ChainName)
	}

	rows := listTargets(t, db)
	if len(rows) != 1 {
		t.Fatalf("pxe_targets 应恰 1 行，实际 %d 行", len(rows))
	}
	if rows[0].PlanID != 5 {
		t.Fatalf("落库的 plan_id 应保持 5，实际 %d（重启后会丢方案）", rows[0].PlanID)
	}
}
