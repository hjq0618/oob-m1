package pxe

// dhcp_standalone_rereg_test.go —— F-03 回归：重新登记（换 MAC / 换 IP）时旧租约
// 必须让位；跳过必须留下可观测原因；准入（只应答已登记 MAC）不得放宽。
//
// 复用 dhcp_standalone_test.go 的 sa* 基建与 safety_fixes_test.go 的 dhcpReqForMAC，
// 全部为包内纯状态 / 内存路径，零真实 socket、零外部依赖。

import (
	"bytes"
	"errors"
	"fmt"
	"testing"
	"time"
)

// ① 同 IP 换 MAC 重新登记：新登记的 (MAC, IP) 必须立刻拿到租约；旧 MAC 被白名单拒绝。
// 对应 F-03 现场：登记 .222/...01:01 后不重启服务改登记 .222/...01:02，新 MAC 被
// 旧租约残留误判为地址占用而静默丢弃。
func TestStandalone_ReregisterSameIPNewMACGetsOffer(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	macA := "00:0c:29:17:01:01"
	macB := "00:0c:29:17:01:02"

	first := saTarget()
	first.MAC = macA
	if err := s.SetSingleTarget(first); err != nil {
		t.Fatal(err)
	}
	if _, err := s.buildStandaloneReply(dhcpReqForMAC(macA, false), cfg); err != nil {
		t.Fatalf("首轮登记 MAC A 应取到租约: %v", err)
	}

	// 不重启服务，同 IP 换 MAC 重新登记（F-03 复现步骤②）。
	second := saTarget()
	second.MAC = macB
	if err := s.SetSingleTarget(second); err != nil {
		t.Fatal(err)
	}

	reply, err := s.buildStandaloneReply(dhcpReqForMAC(macB, false), cfg)
	if err != nil {
		t.Fatalf("同 IP 换 MAC 重新登记后，新 MAC 应立刻拿到租约: %v", err)
	}
	if !bytes.Equal(reply[16:20], saWantIP()) {
		t.Fatalf("新 MAC yiaddr=%v，期望 %v", reply[16:20], saWantIP())
	}
	// 旧 MAC 已不在新登记的白名单内，不应再应答。
	if _, err := s.buildStandaloneReply(dhcpReqForMAC(macA, false), cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("旧 MAC 应被白名单拒绝，得到 err=%v", err)
	}
}

// ② 同 MAC 换 IP 重新登记：旧 IP 不得再被该 MAC 占用；新请求拿到新 IP。
func TestStandalone_ReregisterSameMACNewIPReleasesOldIP(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	macA := "00:0c:29:17:01:01"

	t1 := saTarget()
	t1.MAC = macA
	if err := s.SetSingleTarget(t1); err != nil {
		t.Fatal(err)
	}
	if _, err := s.buildStandaloneReply(dhcpReqForMAC(macA, false), cfg); err != nil {
		t.Fatal(err)
	}

	t2 := saTarget()
	t2.IP = "192.168.17.221"
	t2.MAC = macA
	if err := s.SetSingleTarget(t2); err != nil {
		t.Fatal(err)
	}

	// 表内不得再残留旧 IP .222 的绑定。
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	for k, e := range tbl.byMAC {
		if e.lease.IP == "192.168.17.222" {
			tbl.mu.Unlock()
			t.Fatalf("同 MAC 换 IP 后旧 IP .222 仍被绑定: %s", k)
		}
	}
	tbl.mu.Unlock()

	reply, err := s.buildStandaloneReply(dhcpReqForMAC(macA, false), cfg)
	if err != nil {
		t.Fatalf("重新登记后应拿到新 IP 租约: %v", err)
	}
	if !bytes.Equal(reply[16:20], []byte{192, 168, 17, 221}) {
		t.Fatalf("yiaddr=%v，期望 192.168.17.221", reply[16:20])
	}
}

// ③ 准入不放宽：登记表非空时，未登记 MAC 仍被拒绝；已登记 MAC 正常应答。
func TestStandalone_UnregisteredMACStillRejected(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	macA := "00:0c:29:17:01:01"
	macB := "00:0c:29:17:01:02"

	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBootTarget(BootTarget{
		MAC:       macA,
		IP:        "192.168.17.222",
		Netmask:   "255.255.255.0",
		Gateway:   "192.168.17.2",
		Hostname:  "node-01",
		OSType:    "centos-rhel",
		OSVersion: "7.9",
		MenuName:  "menu/abc123.ipxe.cfg",
	}); err != nil {
		t.Fatal(err)
	}

	// 未登记 MAC B：准入拒绝，且不消耗唯一保留地址。
	if _, err := s.buildStandaloneReply(dhcpReqForMAC(macB, false), cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("未登记 MAC 不应答，得到 err=%v", err)
	}
	info := s.LastLeaseSkip()
	if info.Reason != leaseSkipNotRegistered {
		t.Fatalf("跳过原因=%q，期望 %q", info.Reason, leaseSkipNotRegistered)
	}
	if s.Diagnostics()[DiagDHCPLeaseSkipNotRegistered] < 1 {
		t.Fatalf("应计未登记准入跳过计数，得到 %v", s.Diagnostics())
	}

	// 已登记 MAC A 正常应答（准入语义保持）。
	reply, err := s.buildStandaloneReply(dhcpReqForMAC(macA, false), cfg)
	if err != nil {
		t.Fatalf("已登记 MAC 应正常应答: %v", err)
	}
	if !bytes.Equal(reply[16:20], saWantIP()) {
		t.Fatalf("yiaddr=%v，期望 %v", reply[16:20], saWantIP())
	}
}

// ④ 跳过可观测：未登记保留目标 / 地址被占两种跳过时，原因、请求方（及占用方）
// MAC 尾号、按原因计数至少一处可断言；不再是静默丢弃。
func TestStandalone_SkipRecordsObservableReason(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)

	// 未登记保留目标 → no-reserved-target。
	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:01:01", false), cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("未登记保留地址应静默跳过，得到 err=%v", err)
	}
	info := s.LastLeaseSkip()
	if info.Reason != leaseSkipNoReserved {
		t.Fatalf("reason=%q，期望 %q", info.Reason, leaseSkipNoReserved)
	}
	if info.ReqMACTail == "" {
		t.Fatal("应记录请求方 MAC 尾号用于定位")
	}
	if s.Diagnostics()[DiagDHCPLeaseSkipNoReserved] < 1 {
		t.Fatalf("应计 no-reserved 跳过计数，得到 %v", s.Diagnostics())
	}

	// 场景二：登记时显式指定 MAC A；另一 MAC B 被白名单拒绝（mac-mismatch）。
	t2 := saTarget()
	t2.MAC = "00:0c:29:17:01:01"
	if err := s.SetSingleTarget(t2); err != nil {
		t.Fatal(err)
	}
	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:01:01", false), cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:01:02", false), cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("白名单之外的 MAC 不应拿到唯一地址，得到 err=%v", err)
	}
	info2 := s.LastLeaseSkip()
	if info2.Reason != leaseSkipMACMismatch {
		t.Fatalf("reason=%q，期望 %q", info2.Reason, leaseSkipMACMismatch)
	}

	// 场景三：表内已有占用条目（reserved.MAC 为空、本轮尚未认领），另一 MAC 请求
	// 扫描到占用 → address-occupied，并能定位占用方尾号。
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	tbl.legacy.MAC = ""
	tbl.claimed = false
	tbl.byMAC = map[string]standaloneLeaseEntry{
		normalizeMACKey("00:0c:29:17:01:03"): {
			lease:    TargetLease{IP: "192.168.17.222"},
			expire:   time.Now().Add(time.Hour),
			lastUsed: time.Now(),
		},
	}
	tbl.mu.Unlock()
	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:01:02", false), cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("占用方之外的 MAC 不应拿到唯一地址，得到 err=%v", err)
	}
	info3 := s.LastLeaseSkip()
	if info3.Reason != leaseSkipAddrOccupied {
		t.Fatalf("reason=%q，期望 %q", info3.Reason, leaseSkipAddrOccupied)
	}
	if info3.OccupantMACTail == "" {
		t.Fatal("应能定位占用方 MAC 尾号")
	}
	if s.Diagnostics()[DiagDHCPLeaseSkipAddrOccupied] < 1 {
		t.Fatalf("应计地址占用跳过计数，得到 %v", s.Diagnostics())
	}
}

// ⑤ 连续两次登记同一目标幂等：第二次登记不清掉可复用状态，请求仍正常取约，
// 且不留下任何跳过记录。
func TestStandalone_IdempotentReregisterSameTarget(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	macA := "00:0c:29:17:01:01"

	t1 := saTarget()
	t1.MAC = macA
	if err := s.SetSingleTarget(t1); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSingleTarget(t1); err != nil { // 连续两次登记同一目标
		t.Fatal(err)
	}

	reply, err := s.buildStandaloneReply(dhcpReqForMAC(macA, false), cfg)
	if err != nil {
		t.Fatalf("幂等重登后应正常取约: %v", err)
	}
	if !bytes.Equal(reply[16:20], saWantIP()) {
		t.Fatalf("yiaddr=%v，期望 %v", reply[16:20], saWantIP())
	}
	if info := s.LastLeaseSkip(); info.Reason != "" {
		t.Fatalf("幂等重登不应留下跳过记录，得到 %q", info.Reason)
	}
}

// ⑥ 同 IP 换 MAC 重新登记：旧 MAC 准入/引导记录被驱逐，新 MAC 在准入表；
// 不同 IP 的并行批次目标保留（F-03 关联的准入残留）。
func TestBootTarget_ReregisterSameIPEvictsOldMAC(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	macA := "00:0c:29:17:01:01"
	macB := "00:0c:29:17:01:02"
	macC := "00:0c:29:17:01:03"

	btA := BootTarget{
		MAC:       macA,
		IP:        "192.168.17.222",
		Netmask:   "255.255.255.0",
		Gateway:   "192.168.17.2",
		Hostname:  "node-a",
		OSType:    "centos-rhel",
		OSVersion: "7.9",
		MenuName:  "menu/abc123.ipxe.cfg",
		Once:      true,
	}
	if err := s.SetBootTarget(btA); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.BootTargetFor(normalizeMACKey(macA)); !ok {
		t.Fatal("旧 MAC 登记后应在准入表")
	}

	btB := btA
	btB.MAC = macB
	if err := s.SetBootTarget(btB); err != nil {
		t.Fatal(err)
	}

	if _, ok := s.BootTargetFor(normalizeMACKey(macA)); ok {
		t.Fatal("同 IP 换 MAC 重登后旧 MAC 不应再留在准入表")
	}
	if _, ok := s.BootTargetFor(normalizeMACKey(macB)); !ok {
		t.Fatal("新 MAC 应在准入表")
	}

	// 不同 IP 的并行批次目标不受让位逻辑影响。
	btC := BootTarget{
		MAC:       macC,
		IP:        "192.168.17.221",
		Netmask:   "255.255.255.0",
		Gateway:   "192.168.17.2",
		Hostname:  "node-c",
		OSType:    "ubuntu",
		OSVersion: "24.04",
		MenuName:  "menu/def456.ipxe.cfg",
	}
	if err := s.SetBootTarget(btC); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.BootTargetFor(normalizeMACKey(macC)); !ok {
		t.Fatal("不同 IP 的并行目标应保留在准入表")
	}
	if _, ok := s.BootTargetFor(normalizeMACKey(macB)); !ok {
		t.Fatal("新 MAC 不应被并行批次登记挤掉")
	}
}

// ⑦ 过期条目在下次读点被清，且不再参与「地址占用」判定。
func TestStandalone_PurgeExpiredRemovesStaleLease(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	// 手工塞入一条已过期条目：旧 MAC 占着保留 IP。
	tbl.byMAC["000c29170101"] = standaloneLeaseEntry{
		lease:    TargetLease{IP: "192.168.17.222", Netmask: "255.255.255.0"},
		expire:   time.Now().Add(-time.Second),
		lastUsed: time.Now().Add(-time.Hour),
	}
	tbl.mu.Unlock()

	s.PurgeExpired(time.Now())

	tbl.mu.Lock()
	if _, ok := tbl.byMAC["000c29170101"]; ok {
		tbl.mu.Unlock()
		t.Fatal("过期条目应在清扫后移除")
	}
	tbl.mu.Unlock()

	// 过期残留清掉后，另一 MAC 取租约不应再被判 address-occupied。
	reply, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:01:02", false), cfg)
	if err != nil {
		t.Fatalf("过期残留清掉后应能取到租约: %v", err)
	}
	if !bytes.Equal(reply[16:20], saWantIP()) {
		t.Fatalf("yiaddr=%v，期望 %v", reply[16:20], saWantIP())
	}
}

// ⑧ 超上限驱逐最旧条目；当前 reserved 目标受保护不被驱逐。
func TestStandalone_CapEvictsOldestReservedProtected(t *testing.T) {
	oldCap := maxStandaloneLeaseEntries
	maxStandaloneLeaseEntries = 5
	defer func() { maxStandaloneLeaseEntries = oldCap }()

	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	reservedMAC := "00:0c:29:17:01:01"
	t1 := saTarget()
	t1.MAC = reservedMAC
	if err := s.SetSingleTarget(t1); err != nil {
		t.Fatal(err)
	}

	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	base := time.Now().Add(-time.Hour)
	// reserved 自己的条目（受保护，即使最旧也不驱逐）。
	tbl.byMAC[normalizeMACKey(reservedMAC)] = standaloneLeaseEntry{
		lease:    TargetLease{IP: "192.168.17.222", Netmask: "255.255.255.0"},
		expire:   time.Now().Add(time.Hour),
		lastUsed: base,
	}
	// 6 个候选旧条目，lastUsed 依次递增。
	for i := 0; i < 6; i++ {
		mac := fmt.Sprintf("00:0c:29:17:02:%02x", i)
		tbl.byMAC[normalizeMACKey(mac)] = standaloneLeaseEntry{
			lease:    TargetLease{IP: fmt.Sprintf("192.168.17.%d", 230+i), Netmask: "255.255.255.0"},
			expire:   time.Now().Add(time.Hour),
			lastUsed: base.Add(time.Duration(i) * time.Minute),
		}
	}
	tbl.mu.Unlock()

	s.PurgeExpired(time.Now())

	tbl.mu.Lock()
	defer tbl.mu.Unlock()
	if _, ok := tbl.byMAC[normalizeMACKey(reservedMAC)]; !ok {
		t.Fatal("reserved 当前目标条目受保护，不应被驱逐")
	}
	if len(tbl.byMAC) > maxStandaloneLeaseEntries {
		t.Fatalf("表项应在上限内，实际 %d", len(tbl.byMAC))
	}
	oldest := normalizeMACKey("00:0c:29:17:02:00")
	if _, ok := tbl.byMAC[oldest]; ok {
		t.Fatal("最久未使用的候选条目应被驱逐")
	}
}

// ⑨ 驱逐记录含原因与 MAC 尾号（可观测断言，不落完整 MAC）。
func TestStandalone_EvictionRecordHasReasonAndTail(t *testing.T) {
	oldCap := maxStandaloneLeaseEntries
	maxStandaloneLeaseEntries = 3
	defer func() { maxStandaloneLeaseEntries = oldCap }()

	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	base := time.Now().Add(-time.Hour)
	for i := 0; i < 5; i++ {
		mac := fmt.Sprintf("00:0c:29:17:03:%02x", i)
		tbl.byMAC[normalizeMACKey(mac)] = standaloneLeaseEntry{
			lease:    TargetLease{IP: fmt.Sprintf("192.168.17.%d", 240+i), Netmask: "255.255.255.0"},
			expire:   time.Now().Add(time.Hour),
			lastUsed: base.Add(time.Duration(i) * time.Minute),
		}
	}
	tbl.mu.Unlock()

	s.PurgeExpired(time.Now())

	evs := s.LastLeaseEvictions()
	if len(evs) == 0 {
		t.Fatal("应产生驱逐记录")
	}
	for _, e := range evs {
		if e.Reason != "capacity" {
			t.Fatalf("reason=%q，期望 capacity", e.Reason)
		}
		if e.MACTail == "" {
			t.Fatal("应记录 MAC 尾号")
		}
	}
}

// ⑩ 清扫幂等：重复调用无副作用，不新增驱逐记录、不删在租约条目。
func TestStandalone_PurgeExpiredIdempotent(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	tbl.byMAC["000c29170101"] = standaloneLeaseEntry{
		lease:    TargetLease{IP: "192.168.17.222", Netmask: "255.255.255.0"},
		expire:   time.Now().Add(time.Hour),
		lastUsed: time.Now(),
	}
	tbl.mu.Unlock()

	s.PurgeExpired(time.Now())
	n1 := len(s.LastLeaseEvictions())
	s.PurgeExpired(time.Now())
	s.PurgeExpired(time.Now())
	n2 := len(s.LastLeaseEvictions())
	if n1 != n2 {
		t.Fatalf("重复清扫不应新增驱逐记录: %d → %d", n1, n2)
	}
	tbl.mu.Lock()
	if len(tbl.byMAC) != 1 {
		t.Fatalf("幂等清扫不应删在租约条目，实际 %d", len(tbl.byMAC))
	}
	tbl.mu.Unlock()
}
