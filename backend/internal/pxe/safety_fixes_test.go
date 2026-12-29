package pxe

// safety_fixes_test.go —— 菜单安全默认 / 未知架构不兜底 / 静态网络参数 的回归测试。
//
// 对应现场事故面：
//   - 菜单默认项是安装且无 MAC 准入 → 网段内任意 PXE 启动机器自动格式化装盘；
//   - 未知架构兜底 BIOS 引导器 → UEFI/ARM 机器黑屏回 BIOS；
//   - 静态模式 ip=<ip> gw=<gw> 不是 dracut 语法 → 掉 emergency shell；
//   - 网关为空时回退成 TargetIP 自身 → kickstart 写进错误网关。

import (
	"errors"
	"net"
	"strconv"
	"strings"
	"testing"
)

func TestProxyBootfileUnknownArchNoFallback(t *testing.T) {
	for _, arch := range []uint16{0x0C, 0x0F, 0xFFFF} {
		if got := proxyBootfile(arch); got != "" {
			t.Fatalf("arch=0x%04x 未知架构绝不应兜底，实际返回 %q", arch, got)
		}
	}
}

func TestBuildProxyReplyUnknownArchIgnored(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bind = "10.0.0.2"
	cfg.NextServer = "10.0.0.2"
	req := &DHCPMessage{
		Op: opBootRequest, HType: 1, HLen: 6,
		Opt: []Option{
			{Code: optMsgType, Data: []byte{dhcpDiscover}},
			{Code: optClassID, Data: []byte("PXEClient")},
			{Code: optClientArch, Data: []byte{0x00, 0x0F}},
		},
	}
	if _, err := BuildProxyReply(req, cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("未知架构应静默不应答（errDHCPIgnored），实际 err=%v", err)
	}
}

func TestBuildProxyReplyKnownArchStillAnswers(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bind = "10.0.0.2"
	cfg.NextServer = "10.0.0.2"
	req := &DHCPMessage{
		Op: opBootRequest, HType: 1, HLen: 6,
		Opt: []Option{
			{Code: optMsgType, Data: []byte{dhcpDiscover}},
			{Code: optClassID, Data: []byte("PXEClient")},
			{Code: optClientArch, Data: []byte{0x00, 0x07}},
		},
	}
	reply, err := BuildProxyReply(req, cfg)
	if err != nil {
		t.Fatalf("UEFI x64 架构应正常应答: %v", err)
	}
	if len(reply) == 0 {
		t.Fatal("应答为空")
	}
}

// 三份内置菜单模板的静态结构断言：默认项必须是本地硬盘启动、必须显示 MAC、
// 必须有 5 秒中止窗口与 exit 结束（不依赖渲染，直接读 embed 源）。
func TestInstallMenuSafetyDefaultsInTemplates(t *testing.T) {
	for _, name := range []string{
		"install_menu.txt", "install_menu_ubuntu.txt", "install_menu_preseed.txt", "install_menu_windows.txt",
	} {
		text, ok := templateText(name)
		if !ok {
			t.Fatalf("内置菜单模板缺失: %s", name)
		}
		for _, want := range []string{
			"item local",
			// 模板层必须是本盘启动作为兜底；登记了目标 MAC 时才由 install.go
			// 在渲染后把这一行改成本模板的安装项（见 PrepareInstall）。
			"choose --default local",
			"${net0/mac}",
			"sanboot --drive 0x80",
			// 三份菜单（RHEL / Ubuntu / Windows）的本地引导都必须先判固件：
			// EFI 下 sanboot 只驱动 BIOS INT13（必然失败），要先 exit 交回固件
			// 启动顺序，否则 UEFI 目标机「装完重启」会卡在 iPXE 里。
			// 注意必须是 `|| goto` 而不是裸 `&& exit`：iPXE 里 iseq 比较失败
			// 会直接终止整段脚本（E2BIG / ipxe.org/46022001），BIOS 机器连
			// sanboot 都执行不到，现场就是 "Could not boot image: Result too large"。
			"iseq ${platform} efi || goto local_bios",
			":local_bios\nsanboot --drive 0x80",
			"@@INSTALL_SOURCE_NOTE@@",
			"sleep 5",
			":done\nexit",
		} {
			if !strings.Contains(text, want) {
				t.Errorf("%s 缺少安全默认要素 %q", name, want)
			}
		}
		if strings.Contains(text, "choose --default linux_install") ||
			strings.Contains(text, "choose --default win_install") {
			t.Errorf("%s 把安装项写死成模板默认：通用菜单会把任意 PXE 机器装盘", name)
		}
	}
}

// 渲染后的 RHEL 菜单：占位符全部替换、安装项不再被选为默认。
func TestPrepareInstall_MenuDefaultsToLocalBoot(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	plan, err := s.PrepareInstall(defaultInstallInput())
	if err != nil {
		t.Fatalf("备料失败: %v", err)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	for _, want := range []string{"item local", "choose --default local", ":linux_install", "sanboot --drive 0x80"} {
		if !strings.Contains(menu, want) {
			t.Fatalf("菜单缺少 %q:\n%s", want, menu)
		}
	}
	if strings.Contains(menu, "@@") {
		t.Fatalf("菜单残留占位符:\n%s", menu)
	}
}

// 渲染后的 RHEL 菜单：登记了目标 MAC 时默认项切到安装项（一键装机上电即装）。
func TestPrepareInstall_MenuDefaultsToInstallWhenMACRegistered(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.MAC = "00:11:22:33:44:55"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("备料失败: %v", err)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	if !strings.Contains(menu, "choose --default linux_install") {
		t.Fatalf("已登记 MAC 时默认项应为安装项:\n%s", menu)
	}
	if strings.Contains(menu, "@@") {
		t.Fatalf("菜单残留占位符:\n%s", menu)
	}
}

// 静态模式（off）缺网关必须直接拒绝，绝不把 TargetIP 当网关。
func TestPrepareInstall_OffModeRequiresGateway(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.DHCPMode = "off"
	in.Gateway = ""
	if _, err := s.PrepareInstall(in); err == nil || AsCode(err) != CodeConfig {
		t.Fatalf("off 模式缺网关应返回 T-85，实际 err=%v code=%v", err, AsCode(err))
	}
	// 同一输入在 DHCP 模式下允许留空（网关由 DHCP 服务器下发）。
	in.DHCPMode = "proxy"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("proxy 模式缺网关应允许（由 DHCP 下发），实际 err=%v", err)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	if !strings.Contains(installImgargsLine(t, menu), "ip=dhcp") {
		t.Fatalf("proxy 模式应走 ip=dhcp:\n%s", menu)
	}
}

// 静态掩码必须是合法点分十进制，并原样进入内核参数与 kickstart。
func TestPrepareInstall_StaticNetmaskFlowsIntoMenuAndAnswer(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.DHCPMode = "off"
	in.Netmask = "255.255.252.0" // /22 现场
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("备料失败: %v", err)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	if got := installImgargsLine(t, menu); !strings.Contains(got, "ip=192.168.10.20::192.168.10.1:255.255.252.0") {
		t.Fatalf("/22 静态内核参数不符: %q", got)
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	if !strings.Contains(answer, "--netmask=255.255.252.0") {
		t.Fatalf("kickstart 未带正确掩码:\n%s", answer)
	}

	in.Netmask = "255.255.0.999"
	if _, err := s.PrepareInstall(in); err == nil || AsCode(err) != CodeConfig {
		t.Fatalf("非法掩码应返回 T-85，实际 err=%v", err)
	}
}

// ---- MAC 准入 + 每台机独立 chain ----

func TestNormalizeMAC(t *testing.T) {
	ok := map[string]string{
		"00:11:22:33:44:55": "001122334455",
		"00-11-22-33-44-55": "001122334455",
		"001122334455":      "001122334455",
		"AA:BB:CC:DD:EE:FF": "aabbccddeeff",
	}
	for in, wantHex := range ok {
		colon, hexKey, err := normalizeMAC(in)
		if err != nil {
			t.Fatalf("%q 规范化失败: %v", in, err)
		}
		if hexKey != wantHex {
			t.Fatalf("%q hex 键不符: got %q want %q", in, hexKey, wantHex)
		}
		if !strings.Contains(colon, ":") || len(colon) != 17 {
			t.Fatalf("%q 冒号形式不符: %q", in, colon)
		}
	}
	// 空值合法（表示不登记准入）。
	if _, _, err := normalizeMAC(""); err != nil {
		t.Fatalf("空 MAC 应允许: %v", err)
	}
	bad := []string{"01:00:5e:00:00:01", "00:00:00:00:00:00", "00:11:22:33:44", "zz:11:22:33:44:55",
		"00:11:22:33:44:55:66:77"}
	for _, in := range bad {
		if _, _, err := normalizeMAC(in); err == nil {
			t.Fatalf("%q 应被拒绝（组播/全零/长度或字符非法）", in)
		}
	}
}

func TestPrepareInstall_PerMACChainAndAdmission(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.MAC = "00:11:22:33:44:55"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("备料失败: %v", err)
	}
	if plan.TargetChainName != "boot/001122334455.ipxe" {
		t.Fatalf("专用 chain 名不符: %q", plan.TargetChainName)
	}
	perMAC := readInstallArtifact(t, dir, plan.TargetChainName)
	global := readInstallArtifact(t, dir, plan.ChainName)
	if perMAC != global {
		t.Fatalf("专用 chain 应指向同一菜单:\nperMAC=%s\nglobal=%s", perMAC, global)
	}
	if !strings.Contains(perMAC, plan.MenuName) {
		t.Fatalf("专用 chain 未 chain 到菜单: %s", perMAC)
	}
	if len(s.ListBootTargets()) != 1 {
		t.Fatalf("登记表应有 1 项，实际 %d", len(s.ListBootTargets()))
	}
	// 非法 MAC 必须在备料阶段拒绝，不能带着坏键进准入表。
	in.MAC = "zz:11:22:33:44:55"
	if _, err := s.PrepareInstall(in); err == nil || AsCode(err) != CodeConfig {
		t.Fatalf("非法 MAC 应返回 T-85，实际 err=%v", err)
	}
	// 不填 MAC 保持老行为：不生成专用 chain、不登记。
	s2, dir2, m2 := newInstallService(t)
	putInstallBaseArtifacts(t, dir2, m2)
	plan2, err := s2.PrepareInstall(defaultInstallInput())
	if err != nil {
		t.Fatalf("无 MAC 备料失败: %v", err)
	}
	if plan2.TargetChainName != "" || len(s2.ListBootTargets()) != 0 {
		t.Fatalf("无 MAC 时不应生成专用 chain / 登记，实际 chain=%q targets=%d",
			plan2.TargetChainName, len(s2.ListBootTargets()))
	}
}

// 登记后：未登记 MAC 静默不应答；登记 MAC 二阶段拿到自己的 chain。
func TestProxy_MACAdmissionOnlyRegisteredMAC(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	if err := s.SetBootTarget(BootTarget{
		MAC: "00:11:22:33:44:55", IP: "192.168.10.20", Netmask: "255.255.255.0",
		Gateway: "192.168.10.1", Hostname: "node-01", OSType: "ubuntu", OSVersion: "24.04",
		MenuName: "menu/abc123.ipxe.cfg",
	}); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	cfg := DefaultConfig()
	cfg.Bind = "192.168.10.5"
	cfg.NextServer = "192.168.10.5"
	next := net.ParseIP("192.168.10.5").To4()

	other := dhcpReqForMAC("00:11:22:33:44:66", true)
	if _, ok := s.bootfileFor(other, cfg, next); ok {
		t.Fatal("未登记 MAC 不应拿到引导文件")
	}

	ipxeReq := dhcpReqForMAC("00:11:22:33:44:55", true)
	bf, ok := s.bootfileFor(ipxeReq, cfg, next)
	if !ok || bf != "http://192.168.10.5:"+strconv.Itoa(cfg.HTTPPort)+"/boot/001122334455.ipxe" {
		t.Fatalf("登记 MAC 二阶段应下发专用 chain，得到 ok=%v bf=%q", ok, bf)
	}
	first := dhcpReqForMAC("00:11:22:33:44:55", false)
	if bf, ok := s.bootfileFor(first, cfg, next); !ok || bf != "boot/ipxe.efi" {
		t.Fatalf("登记 MAC 首包应按架构给引导器，得到 ok=%v bf=%q", ok, bf)
	}

	// 清空登记后 fail-closed：未登记的 MAC 拿不到任何引导文件（D2）。
	s.ClearBootTargets()
	if _, ok := s.bootfileFor(other, cfg, next); ok {
		t.Fatal("清空登记后应 fail-closed（默认不应答）")
	}
	// 「通用引导」开关已下线：不存在放开全网的分支，再问也还是不应答。
	if _, ok := s.bootfileFor(other, cfg, next); ok {
		t.Fatal("准入为空时必须恒 fail-closed（通用引导已下线）")
	}
}

// standalone：唯一保留地址锁到登记 MAC，别的机器抢不走。
func TestStandalone_MACWhitelistOnReservedLease(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	if err := s.SetSingleTarget(TargetLease{
		IP: "192.168.10.20", Gateway: "192.168.10.1", Netmask: "255.255.255.0",
		MAC: "00:11:22:33:44:55",
	}); err != nil {
		t.Fatalf("登记保留地址失败: %v", err)
	}
	if _, ok := s.acquireStandaloneLease(dhcpReqForMAC("00:11:22:33:44:66", false)); ok {
		t.Fatal("非登记 MAC 不应拿到保留地址")
	}
	if lease, ok := s.acquireStandaloneLease(dhcpReqForMAC("00:11:22:33:44:55", false)); !ok || lease.IP != "192.168.10.20" {
		t.Fatalf("登记 MAC 应拿到保留地址，得到 ok=%v lease=%+v", ok, lease)
	}
}

// dhcpReqForMAC 构造最小 DISCOVER；ipxe=true 时带 Option 77 user-class=iPXE。
func dhcpReqForMAC(mac string, ipxe bool) *DHCPMessage {
	hw, err := net.ParseMAC(mac)
	if err != nil {
		panic(err)
	}
	m := &DHCPMessage{Op: opBootRequest, HType: 1, HLen: 6}
	copy(m.CHAddr[:], hw)
	m.Opt = []Option{
		{Code: optMsgType, Data: []byte{dhcpDiscover}},
		{Code: optClassID, Data: []byte("PXEClient")},
		{Code: optClientArch, Data: []byte{0x00, 0x07}},
	}
	if ipxe {
		m.Opt = append(m.Opt, Option{Code: optUserClass, Data: []byte("iPXE")})
	}
	return m
}
