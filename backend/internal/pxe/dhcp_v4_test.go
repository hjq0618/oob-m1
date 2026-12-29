package pxe

// dhcp_v4_test.go —— v4 批次后端回归：B1 off 不绑 67 / B2 模式切换重建监听 /
// B3 不适用计数标记 / E1 启用清过期 / E2 停用不清内存 / A2 观测请求缓冲 /
// A1 首请求者认领钩子。全部走注入缝与内存状态，零真实端口绑定。

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

// ---- B1：off 模式不创建 DHCP 监听，摘要只列实际打开的协议 ----

func TestService_OffModeSkipsDHCPListener(t *testing.T) {
	s, k := enabledTestService(t)
	dir := t.TempDir()
	cfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
	cfg.DHCPMode = "off"

	st, err := s.Enable(cfg, ConfirmEnable)
	if err != nil {
		t.Fatalf("off 模式启用失败: %v", err)
	}
	calls, dhcp, _, _ := k.snapshot()
	for _, c := range calls {
		if c == "dhcp" {
			t.Fatalf("off 模式不得创建 DHCP 监听: %v", calls)
		}
	}
	if dhcp != nil {
		t.Fatal("off 模式 DHCP 句柄应为 nil")
	}
	if strings.Contains(st.ListenerSummary, "dhcp") {
		t.Fatalf("监听摘要不得出现 dhcp: %q", st.ListenerSummary)
	}
	for _, want := range []string{"tftp", "http", "nfs"} {
		if !strings.Contains(st.ListenerSummary, want) {
			t.Fatalf("监听摘要缺少 %q: %q", want, st.ListenerSummary)
		}
	}
	_ = s.Shutdown(context.Background())
}

// ---- B2：模式切换真正重建监听（off→standalone / standalone→off / off→proxy）----

func TestService_ModeSwitchRebuildsListeners(t *testing.T) {
	cases := []struct {
		name     string
		from, to string
		wantDHCP bool
	}{
		{"off_to_standalone", "off", "standalone", true},
		{"standalone_to_off", "standalone", "off", false},
		{"off_to_proxy", "off", "proxy", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, k := enabledTestService(t)
			dir := t.TempDir()
			fromCfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
			fromCfg.DHCPMode = tc.from
			if _, err := s.Enable(fromCfg, ConfirmEnable); err != nil {
				t.Fatalf("初始 %s 启用失败: %v", tc.from, err)
			}
			toCfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
			toCfg.DHCPMode = tc.to
			if err := s.SaveConfig(toCfg); err != nil {
				t.Fatalf("切换到 %s 重建监听失败: %v", tc.to, err)
			}
			_, dhcp, _, _ := k.snapshot()
			if tc.wantDHCP && dhcp == nil {
				t.Fatalf("%s 模式应创建 DHCP 监听", tc.to)
			}
			if !tc.wantDHCP && dhcp != nil && !dhcp.isClosed() {
				t.Fatalf("%s 模式应释放 DHCP 监听", tc.to)
			}
			st, _ := s.Status()
			if tc.wantDHCP && !strings.Contains(st.ListenerSummary, "dhcp") {
				t.Fatalf("%s 摘要应含 dhcp: %q", tc.to, st.ListenerSummary)
			}
			if !tc.wantDHCP && strings.Contains(st.ListenerSummary, "dhcp") {
				t.Fatalf("%s 摘要不得含 dhcp: %q", tc.to, st.ListenerSummary)
			}
			_ = s.Shutdown(context.Background())
		})
	}
}

// B2：DHCP 端口被占用时走既有失败路径报 T-71，LastStartError 带端口与原始错误。
func TestService_DHCPBindFailReportsPortAndCause(t *testing.T) {
	s, k := enabledTestService(t)
	k.fail["dhcp"] = true
	dir := t.TempDir()
	cfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
	cfg.DHCPMode = "standalone"

	if _, err := s.Enable(cfg, ConfirmEnable); AsCode(err) != CodeStartFail {
		t.Fatalf("DHCP 绑定失败应归一 T-71，得到 %q", AsCode(err))
	}
	msg := s.LastStartError()
	for _, want := range []string{"6767", "UDP", "原始错误", "injected"} {
		if !strings.Contains(msg, want) {
			t.Errorf("LastStartError 缺少 %q: %s", want, msg)
		}
	}
}

// ---- B3：off 模式 DroppedOff 标记为不适用，且不再累计 ----

func TestDiag_OffModeDroppedOffNotApplicable(t *testing.T) {
	s := NewService(nil, nil, nil, nil, saConfig())
	s.mu.Lock()
	s.cfg.DHCPMode = "standalone"
	s.mu.Unlock()
	if na := s.DiagNotApplicable(); na[DiagDHCPDroppedOff] {
		t.Fatal("standalone 模式 DroppedOff 不应标记为不适用")
	}

	s.mu.Lock()
	s.cfg.DHCPMode = "off"
	s.mu.Unlock()
	na := s.DiagNotApplicable()
	if !na[DiagDHCPDroppedOff] {
		t.Fatal("off 模式 DroppedOff 应标记为不适用")
	}
	if got := s.Diagnostics()[DiagDHCPDroppedOff]; got != 0 {
		t.Fatalf("off 模式 DroppedOff 计数应为 0，得到 %d", got)
	}
}

// ---- E1：Enable 成功后清过期租约，未过期租约与任务登记保留 ----

func TestService_EnablePurgesExpiredKeepsValidAndTasks(t *testing.T) {
	s, _ := enabledTestService(t)
	dir := t.TempDir()
	cfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
	cfg.DHCPMode = "standalone"

	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	tbl := standaloneTableFor(s)
	now := time.Now()
	tbl.mu.Lock()
	tbl.byMAC["aaaaaaaaaaaa"] = standaloneLeaseEntry{
		lease:    TargetLease{IP: "192.168.17.222"},
		expire:   now.Add(-time.Second),
		lastUsed: now.Add(-time.Hour),
	}
	tbl.byMAC["bbbbbbbbbbbb"] = standaloneLeaseEntry{
		lease:    TargetLease{IP: "192.168.17.222"},
		expire:   now.Add(time.Hour),
		lastUsed: now,
	}
	tbl.mu.Unlock()

	s.RegisterInstallTaskFor("cccccccccccc", "192.168.17.222", 1, "ipxe")
	tasksBefore, _ := s.Tasks()

	if _, err := s.Enable(cfg, ConfirmEnable); err != nil {
		t.Fatalf("Enable 失败: %v", err)
	}

	tbl.mu.Lock()
	_, expiredOK := tbl.byMAC["aaaaaaaaaaaa"]
	_, validOK := tbl.byMAC["bbbbbbbbbbbb"]
	reserved := tbl.legacy
	tbl.mu.Unlock()
	if expiredOK {
		t.Fatal("过期租约应在 Enable 后被清扫")
	}
	if !validOK {
		t.Fatal("未过期租约应保留")
	}
	if reserved == nil || reserved.IP != "192.168.17.222" {
		t.Fatalf("reserved 条目不得被清扫: %+v", reserved)
	}
	tasksAfter, _ := s.Tasks()
	if len(tasksAfter) != len(tasksBefore) {
		t.Fatalf("Enable 不得清任务登记: before=%d after=%d", len(tasksBefore), len(tasksAfter))
	}
	_ = s.Shutdown(context.Background())
}

// E1 失败路径：Enable 监听器起监听失败（67 被占）时，PurgeExpired 不执行，
// 过期与未过期租约都保留；清扫只在成功起监听之后发生。
func TestService_EnableFailureKeepsAllLeases(t *testing.T) {
	s, k := enabledTestService(t)
	dir := t.TempDir()
	cfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
	cfg.DHCPMode = "standalone"
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	tbl := standaloneTableFor(s)
	now := time.Now()
	tbl.mu.Lock()
	tbl.byMAC["aaaaaaaaaaaa"] = standaloneLeaseEntry{
		lease:    TargetLease{IP: "192.168.17.222"},
		expire:   now.Add(-time.Second),
		lastUsed: now.Add(-time.Hour),
	}
	tbl.byMAC["bbbbbbbbbbbb"] = standaloneLeaseEntry{
		lease:    TargetLease{IP: "192.168.17.222"},
		expire:   now.Add(time.Hour),
		lastUsed: now,
	}
	tbl.mu.Unlock()

	k.fail["dhcp"] = true
	if _, err := s.Enable(cfg, ConfirmEnable); AsCode(err) != CodeStartFail {
		t.Fatalf("DHCP 绑定失败应归一 T-71，得到 %q", AsCode(err))
	}

	tbl.mu.Lock()
	_, expiredOK := tbl.byMAC["aaaaaaaaaaaa"]
	_, validOK := tbl.byMAC["bbbbbbbbbbbb"]
	tbl.mu.Unlock()
	if !expiredOK {
		t.Fatal("Enable 失败不得清扫过期租约（PurgeExpired 未执行）")
	}
	if !validOK {
		t.Fatal("Enable 失败不得清未过期租约")
	}
}

// ---- D6：Disable = 收工（释放准入/租约，任务落「已终止(服务停用)」，不删历史） ----

func TestService_DisableIsSettlement(t *testing.T) {
	s, _ := enabledTestService(t)
	dir := t.TempDir()
	cfg := validTestConfig([3]int{6767, 6969, 8081}, dir)
	cfg.DHCPMode = "standalone"
	if _, err := s.Enable(cfg, ConfirmEnable); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}

	s.RegisterInstallTaskFor("000c29170101", "192.168.17.222", 1, "ipxe")
	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:01:01", false), cfg); err != nil {
		t.Fatalf("登记目标取约失败: %v", err)
	}
	tasksBefore, _ := s.Tasks()
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	nLeasesBefore := len(tbl.byMAC)
	tbl.mu.Unlock()
	if nLeasesBefore == 0 {
		t.Fatal("测试前提失败：应已分配租约")
	}

	if _, err := s.Disable(ConfirmEnable); err != nil {
		t.Fatalf("Disable 失败: %v", err)
	}
	tasksAfter, _ := s.Tasks()
	tbl.mu.Lock()
	nLeasesAfter := len(tbl.byMAC)
	reservedAfter := tbl.legacy
	tbl.mu.Unlock()

	// 任务只落终态、不删除：排障事实保留，列表默认隐藏。
	if len(tasksAfter) != len(tasksBefore) {
		t.Fatalf("Disable 不得删任务: before=%d after=%d", len(tasksBefore), len(tasksAfter))
	}
	for _, tv := range tasksAfter {
		if !tv.IsTerminal || tv.Stage != string(StageAborted) {
			t.Fatalf("Disable 后任务应为「已终止(服务停用)」，得到 %q", tv.Stage)
		}
	}
	// 收工：租约与保留地址必须清空（否则重新启用会接着装上次那台）。
	if nLeasesAfter != 0 {
		t.Fatalf("Disable 应清空租约: 剩余 %d", nLeasesAfter)
	}
	if reservedAfter != nil {
		t.Fatalf("Disable 应清空 reserved，实际 %+v", reservedAfter)
	}
	if len(s.ListBootTargets()) != 0 {
		t.Fatal("Disable 应清空准入登记")
	}
}

// ---- A2：观测请求缓冲：聚合计数 / 倒序 / 上限淘汰 / 完整 MAC ----

func TestObservedRequests_AggregateOrderCapAndMAC(t *testing.T) {
	resetObservedRequestsForTest()
	old := maxObservedRequests
	maxObservedRequests = 3
	defer func() { maxObservedRequests = old }()

	t1 := time.Now().Add(-2 * time.Second)
	recordObservedRequest("000c291701aa", "boot/undionly.kpxe", t1)
	recordObservedRequest("000c291701aa", "boot/undionly.kpxe", t1.Add(time.Second))
	t2 := time.Now()
	recordObservedRequest("000c291701bb", "", t2)

	reqs := ObservedRequests()
	if len(reqs) != 2 {
		t.Fatalf("应聚合为 2 条，得到 %d", len(reqs))
	}
	// 倒序：LastAt 较新的 bb 在前。
	if reqs[0].MAC != "00:0c:29:17:01:bb" || reqs[0].Count != 1 {
		t.Fatalf("首条不符: %+v", reqs[0])
	}
	aa := reqs[1]
	if aa.MAC != "00:0c:29:17:01:aa" || aa.Count != 2 || aa.BootFile != "boot/undionly.kpxe" {
		t.Fatalf("aa 条目不符: %+v", aa)
	}
	if !aa.FirstAt.Equal(t1) || !aa.LastAt.Equal(t1.Add(time.Second)) {
		t.Fatalf("FirstAt/LastAt 不符: %+v", aa)
	}

	// 上限 3：再入两条，最旧（aa）被淘汰。
	recordObservedRequest("000c291701cc", "", t2.Add(time.Second))
	recordObservedRequest("000c291701dd", "", t2.Add(2*time.Second))
	reqs = ObservedRequests()
	if len(reqs) != 3 {
		t.Fatalf("上限应为 3 条，得到 %d", len(reqs))
	}
	for _, r := range reqs {
		if strings.HasSuffix(r.MAC, "aa") {
			t.Fatal("最旧条目 aa 应被淘汰")
		}
	}
	// 倒序校验：dd 最新应在首位。
	if reqs[0].MAC != "00:0c:29:17:01:dd" {
		t.Fatalf("倒序首位应为 dd: %+v", reqs[0])
	}
}

// A2：standalone 下被拒（白名单不符）的请求也进观测缓冲；MAC 为完整形态。
func TestObservedRequests_RejectedStandaloneStillRecorded(t *testing.T) {
	resetObservedRequestsForTest()
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	tgt := saTarget()
	tgt.MAC = "00:0c:29:17:01:01"
	if err := s.SetSingleTarget(tgt); err != nil {
		t.Fatal(err)
	}

	pc := newMemPacketConn()
	ctx, cancel := context.WithCancel(context.Background())
	go func() { _ = s.serveDHCP(ctx, pc) }()
	pc.feed(buildTestDHCP(dhcpDiscover, 0x0007, false)) // MAC 00:11:22:33:44:55，未登记
	if !waitFor(2*time.Second, func() bool { return len(ObservedRequests()) == 1 }) {
		t.Fatalf("被拒请求也应进缓冲，得到 %+v", ObservedRequests())
	}
	cancel()
	_ = pc.Close()

	reqs := ObservedRequests()
	if reqs[0].MAC != "00:11:22:33:44:55" {
		t.Fatalf("MAC 应为完整冒号形态，得到 %q", reqs[0].MAC)
	}
	if reqs[0].Count != 1 {
		t.Fatalf("计数应为 1，得到 %d", reqs[0].Count)
	}
}

// ---- A1：空 target_mac 首个被接受请求者认领，只回调一次 ----

func TestClaimHook_FirstAcceptedClaimsOnce(t *testing.T) {
	var calls []string
	SetClaimHook(func(macHex string) { calls = append(calls, macHex) })
	defer SetClaimHook(nil)

	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil { // MAC 留空
		t.Fatal(err)
	}

	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:01:aa", false), cfg); err != nil {
		t.Fatalf("首个请求者应拿到保留地址: %v", err)
	}
	if len(calls) != 1 || calls[0] != "000c291701aa" {
		t.Fatalf("钩子应只回调一次且为认领者 hex，得到 %v", calls)
	}

	// 第二个 MAC 被白名单拒绝，钩子不再触发。
	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:01:bb", false), cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("第二个 MAC 不应拿到地址，得到 err=%v", err)
	}
	if len(calls) != 1 {
		t.Fatalf("钩子只应回调一次，得到 %d 次", len(calls))
	}

	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	got := tbl.legacy.MAC
	tbl.mu.Unlock()
	if normalizeMACKey(got) != "000c291701aa" {
		t.Fatalf("reserved.MAC 应写为认领者，得到 %q", got)
	}
}

// A1：登记已带 MAC 时不触发认领钩子；proxy 路径不触发。
func TestClaimHook_RegisteredMacAndProxyDoNotTrigger(t *testing.T) {
	var calls []string
	SetClaimHook(func(macHex string) { calls = append(calls, macHex) })
	defer SetClaimHook(nil)

	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	tgt := saTarget()
	tgt.MAC = "00:0c:29:17:01:01"
	if err := s.SetSingleTarget(tgt); err != nil {
		t.Fatal(err)
	}
	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:01:01", false), cfg); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 0 {
		t.Fatalf("已登记 MAC 不应触发认领钩子，得到 %v", calls)
	}

	// proxy 应答路径不经 standalone 认领逻辑。
	if _, err := BuildProxyReply(dhcpReqForMAC("00:0c:29:17:01:02", false), cfg); err != nil {
		t.Fatalf("proxy reply 失败: %v", err)
	}
	if len(calls) != 0 {
		t.Fatalf("proxy 路径不应触发认领钩子，得到 %v", calls)
	}
}
