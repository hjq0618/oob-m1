package pxe

// f05_standalone_claim_test.go —— F-05 回归：standalone 监听模式（空 MAC）
// 在存在历史准入登记项时仍可被认领。
//
// 现场复现（对应 bios-clean-01/02.png 的 PXE-E67 → PXE-E39）：
//  1) 之前完成过一轮带 MAC 的装机 → s.targets 留下历史登记项（hasBootTargets() 为真）；
//  2) 随后做一轮「空 MAC」装机（v4 契约的监听模式：任务登记为「监听中(未认领)」）；
//  3) 目标机 PXE 启动发 DISCOVER，请求方 MAC 不在历史登记表里；
//  4) 修复前：准入检查排在认领逻辑之前 → 直接 leaseSkipNotRegistered 应答丢弃
//     → 客户端拿不到 DHCP 应答（PXE-E67）→ 再拿不到引导文件（PXE-E39），
//     认领钩子永远走不到；
//  5) 修复后：监听模式 + 存在未认领任务 → 准入检查放行 → 走认领路径 →
//     ClaimByMAC 补登记准入与 per-MAC chain → 目标机拿到地址与专用 chain。
//
// 本文件全部为包内纯状态 / 内存路径（临时目录 + 内存清单），零真实 socket、
// 零真实端口绑定、零外部依赖。

import (
	"bytes"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// f05StandaloneService 造一个「standalone + 唯一保留地址未绑定 MAC」的服务，
// 并预置一次历史带 MAC 装机的准入登记项（模拟残留）。
//
// 认领钩子按生产接线方式挂载（web 层 SetPXE → pxe.SetClaimHook → ClaimByMAC），
// 否则认领链路在本包内无法闭环，测试就测不到真实故障点。
func f05StandaloneService(t *testing.T) (*Service, string, *Manifest) {
	t.Helper()
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	// 只改数据面相关字段，AssetDir 等资源根必须保留（newInstallService 已设好）。
	s.cfg.Bind = "192.168.17.1"
	s.cfg.NextServer = "192.168.17.1"
	s.cfg.HTTPPort = 8080
	s.cfg.DHCPMode = "standalone"
	// 历史残留：上一轮带 MAC 的装机登记项留在准入表里 → hasBootTargets() 为真。
	if err := s.SetBootTarget(BootTarget{
		MAC: "00:0c:29:17:01:01", IP: "192.168.17.221", Netmask: "255.255.255.0",
		Gateway: "192.168.17.2", Hostname: "old-node", OSType: "centos-rhel",
		OSVersion: "7.9", MenuName: "menu/old.ipxe.cfg",
	}); err != nil {
		t.Fatalf("登记历史准入项失败: %v", err)
	}
	// 本轮走监听模式：唯一保留地址不绑定 MAC（reserved.MAC 为空）。
	if err := s.SetSingleTarget(TargetLease{
		IP: "192.168.17.222", Gateway: "192.168.17.2", Netmask: "255.255.255.0",
		LeaseSec: 7200,
	}); err != nil {
		t.Fatalf("登记唯一保留地址失败: %v", err)
	}
	if !s.hasBootTargets() {
		t.Fatal("前置条件失败：历史准入项应使 hasBootTargets() 为真")
	}
	if !standaloneClaimOpen(s) {
		t.Fatal("前置条件失败：保留地址未绑定 MAC 时应处于监听模式")
	}
	// 认领钩子按生产接线方式挂载：DHCP 认领 → ClaimByMAC 补登记准入与 chain。
	SetClaimHook(func(macHex string) {
		if err := s.ClaimByMAC(macHex); err != nil {
			t.Logf("认领回调失败（fail-soft）: %v", err)
		}
	})
	t.Cleanup(func() { SetClaimHook(nil) })
	return s, dir, m
}

// f05ListenInstall 走一次真实的空 MAC 装机（PrepareInstall 空 MAC → 任务未认领），
// 返回装机计划与任务 ID（认领上下文齐全，与生产链路一致）。
func f05ListenInstall(t *testing.T, s *Service) (InstallPlan, string) {
	t.Helper()
	in := defaultInstallInput()
	in.DHCPMode = "standalone"
	in.MAC = "" // 监听模式：不填 target_mac
	in.TargetIP = "192.168.17.222"
	in.Gateway = "192.168.17.2"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("空 MAC 备料失败: %v", err)
	}
	if plan.ClaimState != ClaimStateUnclaimed {
		t.Fatalf("空 MAC 计划应为未认领，得到 %q", plan.ClaimState)
	}
	ctx := ClaimContext{
		MenuName:  plan.MenuName,
		ChainName: plan.ChainName,
		BaseURL:   plan.BaseURL,
		TargetIP:  plan.TargetIP,
		Netmask:   plan.Netmask,
		Gateway:   plan.Gateway,
		Hostname:  plan.Hostname,
		OSType:    plan.OSType,
		OSVersion: plan.OSVersion,
	}
	id := s.RegisterInstallTaskWithContext("", plan.TargetIP, 0, "IPMI", ctx)
	if !s.hasUnclaimedInstallTask() {
		t.Fatal("前置条件失败：应存在一条未认领任务")
	}
	return plan, id
}

// F-05 主回归：历史准入项存在时，监听模式（空 MAC）的首个请求者仍能被应答，
// 并被认领补出 per-MAC chain 与准入登记。
func TestF05_StandaloneListeningModeClaimableDespiteStaleTargets(t *testing.T) {
	s, dir, _ := f05StandaloneService(t)
	f05ListenInstall(t, s)

	// 目标机（MAC 不在历史登记表里）发 DISCOVER → 必须被应答，且拿到保留地址。
	newMAC := "00:0c:29:17:02:02"
	reply, err := s.buildStandaloneReply(dhcpReqForMAC(newMAC, false), s.cfg)
	if err != nil {
		t.Fatalf("监听模式下未登记 MAC 应能进入认领路径并被应答，得到 err=%v", err)
	}
	if !bytes.Equal(reply[16:20], []byte{192, 168, 17, 222}) {
		t.Fatalf("yiaddr=%v，期望 192.168.17.222", reply[16:20])
	}

	// 认领已生效：保留地址的 MAC 白名单被写成首个请求者。
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	claimedMAC := tbl.legacy.MAC
	tbl.mu.Unlock()
	if claimedMAC != normalizeMACKey(newMAC) {
		t.Fatalf("认领未生效：reserved.MAC=%q，期望 %q", claimedMAC, normalizeMACKey(newMAC))
	}

	// 认领补登记了准入项：目标机在准入表里，且拿到自己的 per-MAC chain。
	if _, ok := s.BootTargetFor(normalizeMACKey(newMAC)); !ok {
		t.Fatal("认领后应把目标机登记进准入表")
	}
	wantChain := "boot/" + normalizeMACKey(newMAC) + ".ipxe"
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(wantChain))); err != nil {
		t.Fatalf("认领后应落盘 per-MAC chain %q: %v", wantChain, err)
	}

	// 认领后 iPXE 二次请求应下发该机专用 chain（不再是 generic boot/boot.ipxe）。
	bf, ok := s.bootfileFor(dhcpReqForMAC(newMAC, true), s.cfg, net.ParseIP("192.168.17.1").To4())
	if !ok {
		t.Fatal("认领后 iPXE 二次请求应拿到引导文件")
	}
	if bf != "http://192.168.17.1:"+strconv.Itoa(s.cfg.HTTPPort)+"/"+wantChain {
		t.Fatalf("认领后应下发本机专用 chain，得到 %q", bf)
	}
}

// F-05 回归：没有未认领任务时，准入不得放宽（保留地址不得白送出网段任意机器）。
func TestF05_StandaloneAdmissionNotLoosenedWithoutUnclaimedTask(t *testing.T) {
	s, _, _ := f05StandaloneService(t)
	// 无未认领任务 → 没有认领对象 → 未登记 MAC 必须仍被拒绝。
	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:02:02", false), s.cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("无未认领任务时未登记 MAC 不应被应答，得到 err=%v", err)
	}
	if info := s.LastLeaseSkip(); info.Reason != leaseSkipNotRegistered {
		t.Fatalf("跳过原因=%q，期望 %q", info.Reason, leaseSkipNotRegistered)
	}
}

// F-05 回归：登记表为空时行为不变（历史部署不因本次修复被放宽或收紧）。
func TestF05_StandaloneNoTargetsKeepsLegacyBehaviour(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	cfg := DefaultConfig()
	cfg.Bind = "192.168.17.1"
	cfg.NextServer = "192.168.17.1"
	cfg.DHCPMode = "standalone"
	if err := s.SetSingleTarget(TargetLease{
		IP: "192.168.17.222", Gateway: "192.168.17.2", Netmask: "255.255.255.0",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.buildStandaloneReply(dhcpReqForMAC("00:0c:29:17:03:03", false), cfg); err != nil {
		t.Fatalf("登记表为空时应维持老行为（直接应答），得到 err=%v", err)
	}
}
