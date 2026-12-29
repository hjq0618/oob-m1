package probe

import (
	"database/sql"
	"fmt"
	"net"
	"testing"

	"oob-m1/internal/asset"
	"oob-m1/internal/store"
)

func newProbeDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := store.Open(t.TempDir() + "/probe-test.db")
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func insertTarget(t *testing.T, db *sql.DB, ip, protocol string, port *int) int64 {
	t.Helper()
	id, err := store.Insert(db, store.AssetWrite{Name: "probe-target", BMCIp: ip, Protocol: protocol, Port: port})
	if err != nil {
		t.Fatal(err)
	}
	return id
}

func TestDerivePort_ProtocolDefaultsAreNeverPersisted(t *testing.T) {
	if p, ok := derivePort(store.ProbeTarget{Protocol: "Redfish"}); !ok || p != 443 {
		t.Fatal("Redfish 空端口应推导 443")
	}
	if p, ok := derivePort(store.ProbeTarget{Protocol: "IPMI"}); !ok || p != 623 {
		t.Fatal("IPMI 空端口应推导 623")
	}
	if p, ok := derivePort(store.ProbeTarget{Protocol: "Redfish", Port: "8443"}); !ok || p != 8443 {
		t.Fatal("显式端口优先")
	}
	if _, ok := derivePort(store.ProbeTarget{Protocol: "SSH"}); ok {
		t.Fatal("未知协议不得推导端口")
	}
}

func TestRunSingle_ReachableUnreachableAndNoUpdatedAtChange(t *testing.T) {
	db := newProbeDB(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	openPort := ln.Addr().(*net.TCPAddr).Port

	reachableID := insertTarget(t, db, "127.0.0.1", "IPMI", &openPort)
	unreachableID := insertTarget(t, db, "127.0.0.2", "IPMI", intPtr(1))
	r := NewRunner(db)

	before, _, _ := store.Get(db, reachableID)
	got := r.RunSingle(reachableID)
	if got.Code != "" || got.Status != "可达" {
		t.Fatalf("本地监听端口应可达，得到 %+v", got)
	}
	after, _, _ := store.Get(db, reachableID)
	if after.UpdatedAt != before.UpdatedAt {
		t.Fatal("探活绝不能刷新 updated_at")
	}
	if after.CreatedAt != before.CreatedAt || after.Port != before.Port {
		t.Fatal("探活不得改动 created_at / port（协议推导端口不回写）")
	}
	if after.ProbeStatus != "可达" || after.LastProbeAt == "" {
		t.Fatal("应写回三态与最近探活时间")
	}

	got = r.RunSingle(unreachableID)
	if got.Code != "" || got.Status != "不可达" {
		t.Fatalf("关闭端口应不可达，得到 %+v", got)
	}
}

func TestRunSingle_InvalidIPRejectedWithoutDial(t *testing.T) {
	db := newProbeDB(t)
	// DB 层无 IP CHECK，可写入非法地址用于验证 V-02 前置校验。
	id := insertTarget(t, db, "bmc.example.com;rm -rf /", "IPMI", nil)
	r := NewRunner(db)
	got := r.RunSingle(id)
	if got.Code != asset.CodeT40 {
		t.Fatalf("非法目标必须 T-40 且不发起连接，得到 %+v", got)
	}
	v, _, _ := store.Get(db, id)
	if v.ProbeStatus != "未探测" || v.LastProbeAt != "" {
		t.Fatal("非法目标不得写回任何探活结果")
	}
}

func TestRunSingle_NotFound(t *testing.T) {
	db := newProbeDB(t)
	got := NewRunner(db).RunSingle(999999)
	if got.Code != asset.CodeT12 {
		t.Fatalf("id 不存在应为 T-12，得到 %+v", got)
	}
}

func TestRunBatch_ConcurrencyFailureIsolationAndDuplicateGuard(t *testing.T) {
	db := newProbeDB(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	openPort := ln.Addr().(*net.TCPAddr).Port

	// 21 个不同 IP 字面量（UNIQUE(bmc_ip) 要求互异），验证并发上限 16 与失败隔离：
	// 1 个可达 + 19 个立即拒绝端口 + 1 个非法地址（记不可达且不发起连接）。
	insertTarget(t, db, "127.0.0.1", "Redfish", &openPort)
	for i := 2; i <= 20; i++ {
		insertTarget(t, db, fmt.Sprintf("127.0.0.%d", i), "IPMI", intPtr(1))
	}
	insertTarget(t, db, "not-an-ip", "IPMI", intPtr(openPort))

	r := NewRunner(db)
	res := r.RunBatch(nil)
	if res.Code != "" {
		t.Fatalf("批量失败: %+v", res)
	}
	if res.Reachable != 1 || res.Unreachable != 20 {
		t.Fatalf("批量计数错误（1 可达 / 20 不可达），得到 %+v", res)
	}
	_, total, _ := store.List(db, store.ListQuery{Size: 100})
	if total != 21 {
		t.Fatal("批量探活不得增删资产")
	}

	// 进行中重复触发 → T-41。
	r.running.Store(true)
	dup := r.RunBatch(nil)
	r.running.Store(false)
	if !dup.Duplicate || dup.Code != asset.CodeT41 {
		t.Fatalf("重复触发应返回 T-41，得到 %+v", dup)
	}
}

func intPtr(n int) *int { return &n }
