package pxe

// install_once_test.go —— 两条产品级缺陷的回归测试：
//  1) 一次性装机（Once）：目标机取到专用 chain 后，后续 PXE 请求必须改下发
//     boot/local.ipxe（sanboot 本地盘），避免「装完重启又被 PXE 二次擦盘」；
//  2) 原子发布：产物覆写采用「先更新清单、再 rename」，窗口期内旧内容仍在
//     清单的接受集合里（PrevSHA256），分发不会因摘要不匹配而 404。

import (
	"net"
	"os"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func onceTestService(t *testing.T) *Service {
	t.Helper()
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	if err := s.SetBootTarget(BootTarget{
		MAC:       "00:11:22:33:44:55",
		IP:        "192.168.10.20",
		Netmask:   "255.255.255.0",
		Gateway:   "192.168.10.1",
		Hostname:  "node",
		OSType:    "windows",
		OSVersion: "2012R2",
		MenuName:  "menu/abc123.ipxe.cfg",
		Once:      true,
	}); err != nil {
		t.Fatalf("登记一次性目标失败: %v", err)
	}
	return s
}

func TestBootTargetOnce_ConsumedSwitchesToLocalChain(t *testing.T) {
	s := onceTestService(t)
	cfg := DefaultConfig()
	cfg.Bind = "192.168.10.5"
	cfg.NextServer = "192.168.10.5"
	next := parseIPv4ForTest(t, "192.168.10.5")
	req := dhcpReqForMAC("00:11:22:33:44:55", true)
	// 这条用例锁的是 BIOS 路径（sanboot）：helper 默认带 UEFI 架构，这里改成 BIOS x86，
	// 否则消费后走的是「UEFI 不应答」分支（另一条用例覆盖）。
	biosArch(req)

	wantChain := "http://192.168.10.5:" + strconv.Itoa(cfg.HTTPPort) + "/boot/001122334455.ipxe"
	bf, ok := s.bootfileFor(req, cfg, next)
	if !ok || bf != wantChain {
		t.Fatalf("消费前应下发专用 chain，得到 ok=%v bf=%q", ok, bf)
	}
	if !s.ConsumeBootTargetChain("boot/001122334455.ipxe") {
		t.Fatal("专用 chain 首次分发应把登记项标记为已消费")
	}
	wantLocal := "http://192.168.10.5:" + strconv.Itoa(cfg.HTTPPort) + "/" + localBootChainName
	// 宽限期内（chain 刚被取走）必须继续下发专用 chain：iPXE 网络重试/误重启
	// 时不能立刻掉到 local.ipxe（BIOS 空盘 sanboot 必败，真机表现为 OS not found）。
	bf, ok = s.bootfileFor(req, cfg, next)
	if !ok || bf != wantChain {
		t.Fatalf("消费后宽限期内应继续下发专用 chain，得到 ok=%v bf=%q", ok, bf)
	}
	// 宽限期过后才改下发本地盘 chain。
	s.targetsMu.Lock()
	tgt := s.targets[chaddrHex(req)]
	tgt.ConsumedAt = time.Now().Add(-2 * onceLocalGrace)
	s.targets[chaddrHex(req)] = tgt
	s.targetsMu.Unlock()
	bf, ok = s.bootfileFor(req, cfg, next)
	if !ok || bf != wantLocal {
		t.Fatalf("消费且宽限期过后应改下发本地盘 chain，得到 ok=%v bf=%q", ok, bf)
	}
	// 幂等：重复消费不再切换状态。
	if s.ConsumeBootTargetChain("boot/001122334455.ipxe") {
		t.Fatal("重复消费不应再次切换状态")
	}
	// 重新登记 = 新的一轮，必须把已消费状态清掉。
	if err := s.SetBootTarget(BootTarget{
		MAC: "00:11:22:33:44:55", IP: "192.168.10.20",
		Netmask: "255.255.255.0", Gateway: "192.168.10.1",
		Hostname: "node", OSType: "windows", OSVersion: "2012R2",
		MenuName: "menu/abc123.ipxe.cfg", Once: true,
	}); err != nil {
		t.Fatalf("重新登记失败: %v", err)
	}
	if bf, ok := s.bootfileFor(req, cfg, next); !ok || bf != wantChain {
		t.Fatalf("重新登记后应回到专用 chain，得到 ok=%v bf=%q", ok, bf)
	}
}

func TestConsumeBootTargetChain_OnlyMatchesPerTargetChain(t *testing.T) {
	s := onceTestService(t)
	for _, name := range []string{
		"boot/boot.ipxe", "boot/local.ipxe",
		"boot/00112233445.ipxe", // 11 位
		"boot/001122334455.ipxe.bak",
		"menu/abc123.ipxe.cfg",
		"script/fake.ipxe",
	} {
		if s.ConsumeBootTargetChain(name) {
			t.Fatalf("%q 不是本机专用 chain，不应触发消费", name)
		}
	}
	// 非 Once 项即使 chain 被取走也不切换（老行为零回归）。
	s2 := NewService(nil, nil, nil, nil, DefaultConfig())
	if err := s2.SetBootTarget(BootTarget{
		MAC: "00:11:22:33:44:55", IP: "192.168.10.20",
		Netmask: "255.255.255.0", Gateway: "192.168.10.1",
		Hostname: "node", OSType: "windows", OSVersion: "2012R2",
		MenuName: "menu/abc123.ipxe.cfg",
	}); err != nil {
		t.Fatalf("登记失败: %v", err)
	}
	if s2.ConsumeBootTargetChain("boot/001122334455.ipxe") {
		t.Fatal("非一次性登记不应被消费")
	}
}

func TestWriteRegistered_AtomicPublishKeepsPreviousSHA(t *testing.T) {
	dir := t.TempDir()
	m := NewFakeManifest(dir)
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	s.cfg.AssetDir = dir
	s.SetManifestForTest(m)

	sha1, err := s.writeRegistered("boot/local.ipxe", []byte("#!ipxe\nv1\n"), "script")
	if err != nil {
		t.Fatalf("首次发布失败: %v", err)
	}
	sha2, err := s.writeRegistered("boot/local.ipxe", []byte("#!ipxe\nv2\n"), "script")
	if err != nil {
		t.Fatalf("二次发布失败: %v", err)
	}
	if sha1 == sha2 {
		t.Fatal("两次内容不同，摘要必须不同")
	}
	it, ok := m.Lookup("boot/local.ipxe")
	if !ok || it.ExpectedSHA256 != sha2 {
		t.Fatalf("清单应指向新摘要，得到 %+v", it)
	}
	// 窗口期白名单：新旧摘要都接受，其它值一律拒绝。
	if it.PrevSHA256 != sha1 {
		t.Fatalf("PrevSHA256 应保留上一版摘要 %q，实际 %q", sha1, it.PrevSHA256)
	}
	if !artifactSHA256Matches(it, sha2) || !artifactSHA256Matches(it, sha1) {
		t.Fatalf("新旧摘要都应通过校验: it=%+v", it)
	}
	if artifactSHA256Matches(it, "0000000000000000000000000000000000000000000000000000000000000000") {
		t.Fatal("无关摘要不应通过校验")
	}
	body, rerr := os.ReadFile(filepath.Join(dir, "boot", "local.ipxe"))
	if rerr != nil {
		t.Fatalf("读取产物失败: %v", rerr)
	}
	if string(body) != "#!ipxe\nv2\n" {
		t.Fatalf("目标名下应为最新内容，实际 %q", string(body))
	}
	// 分发前校验走的是同一套白名单（resolveArtifact 会读盘算哈希）。
	rc, _, _, aerr := s.resolveArtifact("boot/local.ipxe")
	if aerr != nil {
		t.Fatalf("最新内容必须能正常分发: %v", aerr)
	}
	_ = rc.Close()
}

// UEFI 消费完成后不能下发 IPv4 iPXE chain：iPXE 的 EFI 版本没有 INT13 钩子，
// `exit` 回到固件后 VMware/多数固件会停在 Boot Manager 菜单等人工回车（实测
// 15 分钟无超时），无人值守装完等于起不来。正确做法是不应答 DHCP，让固件的
// PXE 尝试自然失败、落到下一个启动项（本地硬盘）。
func TestBootTargetOnce_ConsumedEFIDoesNotAnswer(t *testing.T) {
	s := onceTestService(t)
	cfg := DefaultConfig()
	cfg.Bind = "192.168.10.5"
	cfg.NextServer = "192.168.10.5"
	next := parseIPv4ForTest(t, "192.168.10.5")
	req := dhcpReqForMAC("00:11:22:33:44:55", true) // helper 默认 arch=0x0007 (UEFI x64)

	if !s.ConsumeBootTargetChain("boot/001122334455.ipxe") {
		t.Fatal("应能把登记项标记为已消费")
	}
	// 宽限期过后（真机场景 = 安装已跑完 3 分钟以上）才进入「UEFI 不应答」。
	s.targetsMu.Lock()
	tgt := s.targets[chaddrHex(req)]
	tgt.ConsumedAt = time.Now().Add(-2 * onceLocalGrace)
	s.targets[chaddrHex(req)] = tgt
	s.targetsMu.Unlock()
	if bf, ok := s.bootfileFor(req, cfg, next); ok || bf != "" {
		t.Fatalf("UEFI 消费后必须不应答（交回固件启动顺序），得到 ok=%v bf=%q", ok, bf)
	}
	// 反证：同一台机器的 BIOS 请求仍应拿到 sanboot chain。
	bios := dhcpReqForMAC("00:11:22:33:44:55", true)
	biosArch(bios)
	wantLocal := "http://192.168.10.5:" + strconv.Itoa(cfg.HTTPPort) + "/" + localBootChainName
	if bf, ok := s.bootfileFor(bios, cfg, next); !ok || bf != wantLocal {
		t.Fatalf("BIOS 消费后应下发本地盘 chain，得到 ok=%v bf=%q", ok, bf)
	}
}

// biosArch 把 DHCP 请求的架构选项改成 BIOS x86（Option 93 = 0x0000）。
func biosArch(m *DHCPMessage) {
	for i := range m.Opt {
		if m.Opt[i].Code == optClientArch {
			m.Opt[i].Data = []byte{0x00, 0x00}
			return
		}
	}
}

// parseIPv4ForTest 把已校验的 IPv4 转成 To4 形式，避免每个用例重复写 nil 检查。
func parseIPv4ForTest(t *testing.T, s string) net.IP {
	t.Helper()
	ip := net.ParseIP(s)
	if ip == nil || ip.To4() == nil {
		t.Fatalf("非法测试 IP: %q", s)
	}
	return ip.To4()
}
