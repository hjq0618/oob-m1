package pxe

// target_persist_test.go —— 准入清单落库与重启恢复的回归测试（阶段 1）。
//
// 覆盖：
//   1) SetBootTarget → 库里出现该 MAC；ReleaseTarget → 行被删；
//   2) 重启（新 Service 指向同一 DB）RestoreTargets 能恢复准入与保留地址，
//      standalone 侧 hasReservedTarget/reservedLeaseIP 立即可用；
//   3) 已消费（once 已取走 chain）状态跨重启保留，不会把装完的机器再引导安装；
//   4) 同 IP 换 MAC 重登时被驱逐的旧 MAC 库行同步清掉（否则重启后"复活"）。

import (
	"database/sql"
	"path/filepath"
	"testing"

	"oob-m1/internal/store"
)

// newPersistDB 建一个已迁到 v4 的临时库，返回 *sql.DB 供 pxe.Service 装配。
func newPersistDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "oob-m1-persist.db"))
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(db); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	return db
}

func listTargets(t *testing.T, db *sql.DB) []store.PxeTargetRow {
	t.Helper()
	rows, err := store.NewPxeTargetRepo(db).List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	return rows
}

func TestPersist_SetAndReleaseTarget(t *testing.T) {
	db := newPersistDB(t)
	s := NewService(db, nil, nil, nil, DefaultConfig())

	if err := s.SetBootTarget(BootTarget{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.101", Gateway: "192.168.17.1",
		Hostname: "node-101", OSType: "kylin", OSVersion: "V10", PlanID: 5, MenuName: "menu/x.ipxe.cfg", Once: true,
	}); err != nil {
		t.Fatalf("SetBootTarget: %v", err)
	}
	rows := listTargets(t, db)
	if len(rows) != 1 || rows[0].MAC != "000c2985df35" ||
		rows[0].IP != "192.168.17.101" || rows[0].PlanID != 5 {
		t.Fatalf("persisted row mismatch: %+v", rows)
	}

	if !s.ReleaseTarget("00:0c:29:85:df:35") {
		t.Fatalf("ReleaseTarget should report existed=true")
	}
	if rows = listTargets(t, db); len(rows) != 0 {
		t.Fatalf("release must delete row, got %+v", rows)
	}
	// 释放后保留地址也必须消失，否则 standalone 还会把这台机器的 IP 当已保留。
	if s.hasReservedTarget() {
		t.Fatalf("reserved lease must be released together")
	}
}

func TestPersist_RestoreAcrossRestart(t *testing.T) {
	db := newPersistDB(t)
	s1 := NewService(db, nil, nil, nil, DefaultConfig())

	if err := s1.SetBootTarget(BootTarget{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.101", Gateway: "192.168.17.1",
		Hostname: "node-101", OSType: "kylin", OSVersion: "V10", PlanID: 5,
		MenuName: "menu/x.ipxe.cfg", Once: true,
	}); err != nil {
		t.Fatalf("SetBootTarget: %v", err)
	}

	// 「重启」：全新 Service 指向同一个库，内存准入必须为空。
	s2 := NewService(db, nil, nil, nil, DefaultConfig())
	if s2.hasTarget("00:0c:29:85:df:35") {
		t.Fatalf("fresh service must start with empty targets")
	}
	restored, skipped, err := s2.RestoreTargets()
	if err != nil {
		t.Fatalf("RestoreTargets: %v", err)
	}
	if restored != 1 || skipped != 0 {
		t.Fatalf("restore want (1,0) got (%d,%d)", restored, skipped)
	}
	tgt, ok := s2.BootTargetFor("00:0c:29:85:df:35")
	if !ok {
		t.Fatalf("target not restored")
	}
	if tgt.IP != "192.168.17.101" || tgt.Hostname != "node-101" || tgt.PlanID != 5 {
		t.Fatalf("restored target mismatch: %+v", tgt)
	}
	// 恢复后必须立刻有保留地址可用（standalone 才能应答）。
	if !s2.hasReservedTarget() {
		t.Fatalf("reserved address not projected after restore")
	}
	reservedIPOf := func(svc *Service, mac string) string {
		tbl := standaloneTableFor(svc)
		tbl.mu.Lock()
		defer tbl.mu.Unlock()
		if lease, ok := tbl.reservedByMAC[macKey(mac)]; ok {
			return lease.IP
		}
		return ""
	}
	if ip := reservedIPOf(s2, "00:0c:29:85:df:35"); ip != "192.168.17.101" {
		t.Fatalf("reserved ip want .101 got %q", ip)
	}

	// 再恢复一次必须幂等（不重复、不报错）。
	if again, _, rerr := s2.RestoreTargets(); rerr != nil || again != 1 {
		t.Fatalf("second restore want (1,nil) got (%d,%v)", again, rerr)
	}
	if n := len(s2.ListBootTargets()); n != 1 {
		t.Fatalf("targets want 1 got %d", n)
	}
}

func TestPersist_ConsumedStateSurvivesRestart(t *testing.T) {
	db := newPersistDB(t)
	s1 := NewService(db, nil, nil, nil, DefaultConfig())
	if err := s1.SetBootTarget(BootTarget{
		MAC: "00:0c:29:85:df:35", IP: "192.168.17.101", Gateway: "192.168.17.1",
		OSType: "kylin", OSVersion: "V10", MenuName: "menu/x.ipxe.cfg", Once: true,
	}); err != nil {
		t.Fatalf("SetBootTarget: %v", err)
	}
	if !s1.ConsumeBootTargetChain("boot/000c2985df35.ipxe") {
		t.Fatalf("consume should flip once target")
	}
	rows := listTargets(t, db)
	if len(rows) != 1 || !rows[0].Consumed || rows[0].ConsumedAt == "" {
		t.Fatalf("consumed state must be persisted: %+v", rows)
	}

	s2 := NewService(db, nil, nil, nil, DefaultConfig())
	if _, _, err := s2.RestoreTargets(); err != nil {
		t.Fatalf("RestoreTargets: %v", err)
	}
	tgt, ok := s2.BootTargetFor("00:0c:29:85:df:35")
	if !ok {
		t.Fatalf("target not restored")
	}
	if !tgt.Consumed || tgt.ConsumedAt.IsZero() {
		t.Fatalf("restored target must stay consumed: %+v", tgt)
	}
	// 恢复不能把库里的消费状态冲掉：否则进程再重启一次就退回「未消费」，已装好的
	// 机器会被重新引导安装（restoreConsumed 必须写回库）。
	rows2 := listTargets(t, db)
	if len(rows2) != 1 || !rows2[0].Consumed || rows2[0].ConsumedAt == "" {
		t.Fatalf("restore must keep consumed persisted: %+v", rows2)
	}
	// 已消费的 once 项再被取 chain 不应再次切换（幂等）。
	if s2.ConsumeBootTargetChain("boot/000c2985df35.ipxe") {
		t.Fatalf("second consume must be no-op")
	}
}

func TestPersist_EvictedMACRowIsRemoved(t *testing.T) {
	db := newPersistDB(t)
	s := NewService(db, nil, nil, nil, DefaultConfig())
	// 同一 IP 连登两次：后一条持有该 IP，前一条必须被驱逐并同步删库。
	for _, mac := range []string{"00:0c:29:00:00:0a", "00:0c:29:00:00:0b"} {
		if err := s.SetBootTarget(BootTarget{MAC: mac, IP: "192.168.17.101", OSType: "kylin", OSVersion: "V10", MenuName: "menu/x.ipxe.cfg", Once: true}); err != nil {
			t.Fatalf("SetBootTarget %s: %v", mac, err)
		}
	}
	rows := listTargets(t, db)
	if len(rows) != 1 || rows[0].MAC != "000c2900000b" {
		t.Fatalf("evicted mac row must be deleted, got %+v", rows)
	}
}

func TestPersist_DirtyRowSkippedNotFatal(t *testing.T) {
	db := newPersistDB(t)
	// 手工塞一条非法 MAC 行：恢复必须跳过它，并把合法那条恢复出来。
	if _, err := db.Exec(`INSERT INTO pxe_targets (mac, ip, created_at, updated_at)
		VALUES ('zzzz','192.168.17.150','2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`); err != nil {
		t.Fatalf("insert dirty row: %v", err)
	}
	s := NewService(db, nil, nil, nil, DefaultConfig())
	if err := s.SetBootTarget(BootTarget{MAC: "00:0c:29:85:df:35", IP: "192.168.17.101", OSType: "kylin", OSVersion: "V10", MenuName: "menu/x.ipxe.cfg", Once: true}); err != nil {
		t.Fatalf("SetBootTarget: %v", err)
	}
	s2 := NewService(db, nil, nil, nil, DefaultConfig())
	restored, skipped, err := s2.RestoreTargets()
	if err != nil {
		t.Fatalf("dirty row must not fail restore: %v", err)
	}
	if restored != 1 || skipped != 1 {
		t.Fatalf("restore want (1,1) got (%d,%d)", restored, skipped)
	}
}
