package pxe

// dhcp_standalone_test.go —— standalone 全 DHCP 离线自测。
// 全部为包内纯函数 / 内存 PacketConn 测试：零真实 socket、零真实端口绑定、
// 零外部依赖；不复用 dhcp_test.go / helpers_test.go 的断言结论（仅复用其
// 内存 PacketConn 与 waitFor 基建来覆盖 serveDHCP 分支）。

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// ---- 独立测试基建（前缀 sa，避免与既有测试文件同名）----

func saConfig() PXEConfig {
	c := DefaultConfig()
	c.Bind = "192.168.17.1"
	c.NextServer = ""
	c.HTTPPort = 8081
	c.DHCPMode = "standalone"
	return c
}

// saAdmit 为 saRawRequest 的默认 MAC（52:54:00:17:01:01）登记一条准入。
// D2 fail-closed 之后，proxy / standalone 想拿到引导文件都必须先有准入凭证。
func saAdmit(t *testing.T, s *Service) {
	t.Helper()
	if err := s.SetBootTarget(BootTarget{
		MAC: "52:54:00:17:01:01", IP: "192.168.17.222", Netmask: "255.255.255.0",
		Gateway: "192.168.17.2", Hostname: "node1", MenuName: "menu/test.ipxe.cfg",
		OSType: "kylin", OSVersion: "v10",
	}); err != nil {
		t.Fatalf("SetBootTarget 失败: %v", err)
	}
}

func saTarget() TargetLease {
	return TargetLease{
		IP:       "192.168.17.222",
		Gateway:  "192.168.17.2",
		Netmask:  "255.255.255.0",
		DNS:      "",
		Hostname: "node1",
		LeaseSec: 7200,
	}
}

var saGUID = []byte{
	0x01, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x00,
	0x11, 0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99,
}

// saRequest 直接构造解析后的 DHCPMessage（纯函数路径，不经过 UDP）。
func saRequest(mt byte, arch uint16, extra ...Option) *DHCPMessage {
	m := &DHCPMessage{
		Op: opBootRequest, HType: 1, HLen: 6,
		XID: 0xA1B2C3D4, Secs: 7, Flags: 0x8000,
		Opt: []Option{
			{Code: optMsgType, Data: []byte{mt}},
			{Code: optClassID, Data: []byte("PXEClient:Arch:00007:UNDI:003000")},
			{Code: optClientArch, Data: []byte{byte(arch >> 8), byte(arch & 0xFF)}},
			{Code: optGUID, Data: append([]byte(nil), saGUID...)},
		},
	}
	copy(m.CHAddr[:6], []byte{0x52, 0x54, 0x00, 0x17, 0x01, 0x01})
	copy(m.GIAddr[:], []byte{10, 0, 0, 1})
	m.Opt = append(m.Opt, extra...)
	return m
}

// saRawRequest 把默认的 PXE 请求编码成真实字节流，供 serveDHCP 分支测试喂包。
func saRawRequest(mt byte, arch uint16, extra ...Option) []byte {
	return saRawRequestMsg(saRequest(mt, arch, extra...))
}

// saRawRequestMsg 把任意 DHCPMessage 编码成字节流（可改 Flags / 去掉 Option 60）。
func saRawRequestMsg(m *DHCPMessage) []byte {
	b := make([]byte, bootpFixedLen+4)
	b[0] = m.Op
	b[1] = m.HType
	b[2] = m.HLen
	b[3] = m.Hops
	binary.BigEndian.PutUint32(b[4:8], m.XID)
	binary.BigEndian.PutUint16(b[8:10], m.Secs)
	binary.BigEndian.PutUint16(b[10:12], m.Flags)
	copy(b[12:16], m.CIAddr[:])
	copy(b[16:20], m.YIAddr[:])
	copy(b[20:24], m.SIAddr[:])
	copy(b[24:28], m.GIAddr[:])
	copy(b[28:44], m.CHAddr[:])
	copy(b[44:108], m.SName[:])
	copy(b[108:236], m.File[:])
	binary.BigEndian.PutUint32(b[236:240], magicCookie)
	return append(b, EncodeOptions(m.Opt...)...)
}

// saOptions 独立解析 reply 选项区（跳过固定头 + cookie）。
func saOptions(t *testing.T, raw []byte) map[byte][]byte {
	t.Helper()
	out := make(map[byte][]byte)
	for i := 0; i < len(raw); {
		code := raw[i]
		i++
		if code == optEnd {
			break
		}
		if code == optPad {
			continue
		}
		if i >= len(raw) {
			t.Fatal("DHCP 选项缺长度字节")
		}
		n := int(raw[i])
		i++
		if i+n > len(raw) {
			t.Fatal("DHCP 选项数据截断")
		}
		out[code] = append([]byte(nil), raw[i:i+n]...)
		i += n
	}
	return out
}

func saU32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }

func saWantIP() []byte { return []byte{192, 168, 17, 222} }

// saNonPXERequest 构造「普通 DHCP」请求：不带 Option 60 PXEClient，模拟
// 麒麟 SP3 anaconda 安装阶段 network --bootproto=dhcp 发出的 DISCOVER。
func saNonPXERequest(mt byte, flags uint16) *DHCPMessage {
	m := &DHCPMessage{
		Op: opBootRequest, HType: 1, HLen: 6,
		XID: 0xB1C2D3E4, Secs: 3, Flags: flags,
		Opt: []Option{{Code: optMsgType, Data: []byte{mt}}},
	}
	copy(m.CHAddr[:6], []byte{0x52, 0x54, 0x00, 0x17, 0x01, 0x01})
	return m
}

func saIsBroadcastAddr(a net.Addr) bool {
	ua, ok := a.(*net.UDPAddr)
	return ok && ua != nil && ua.IP != nil && ua.IP.Equal(net.IPv4bcast)
}

// saPacketConn 是内存 PacketConn（含可注入写失败包装）的公共测试接口。
type saPacketConn interface {
	net.PacketConn
	feed([]byte)
	feedFrom([]byte, net.Addr)
	sent() []memPacket
}

// saWriteFailConn 注入 WriteTo 失败，用于验证「广播失败 → 降级原 addr」。
type saWriteFailConn struct {
	*memPacketConn
	failBroadcast bool
	failAll       bool
	mu            sync.Mutex
	attempts      []net.Addr
}

func (c *saWriteFailConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	c.mu.Lock()
	c.attempts = append(c.attempts, addr)
	failB, failA := c.failBroadcast, c.failAll
	c.mu.Unlock()
	if failA || (failB && saIsBroadcastAddr(addr)) {
		return 0, errors.New("injected write failure")
	}
	return c.memPacketConn.WriteTo(b, addr)
}

func (c *saWriteFailConn) attemptsSnapshot() []net.Addr {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]net.Addr(nil), c.attempts...)
}

// saSelectiveFailConn 按目标 IP 注入 WriteTo 失败，并记录全部尝试顺序，
// 用于验证「定向广播 → 单播 yiaddr → 受限广播 → 原 addr」四级降级链。
type saSelectiveFailConn struct {
	*memPacketConn
	mu       sync.Mutex
	failIPs  map[string]bool
	attempts []net.Addr
}

func (c *saSelectiveFailConn) WriteTo(b []byte, addr net.Addr) (int, error) {
	c.mu.Lock()
	c.attempts = append(c.attempts, addr)
	var fail bool
	if ua, ok := addr.(*net.UDPAddr); ok && ua.IP != nil {
		fail = c.failIPs[ua.IP.String()]
	}
	c.mu.Unlock()
	if fail {
		return 0, errors.New("injected write failure")
	}
	return c.memPacketConn.WriteTo(b, addr)
}

func (c *saSelectiveFailConn) attemptsSnapshot() []net.Addr {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]net.Addr(nil), c.attempts...)
}

// saServeOnce 启一个内存 serveDHCP，喂一个包，等条件满足后关闭并回收 goroutine。
func saServeOnce(t *testing.T, s *Service, pc saPacketConn, raw []byte, src net.Addr, wait func() bool) ([]memPacket, map[string]int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.serveDHCP(ctx, pc); close(done) }()
	if src == nil {
		pc.feed(raw)
	} else {
		pc.feedFrom(raw, src)
	}
	if !waitFor(2*time.Second, wait) {
		t.Fatal("等待 serveDHCP 处理超时")
	}
	cancel()
	_ = pc.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serveDHCP 未在 cancel 后退出")
	}
	return pc.sent(), s.Diagnostics()
}

// ---- 用例 ----

// TestStandalone_TargetIPBecomesReserved：多目标语义下，准入里登记的 IP 直接成为
// 该台的保留地址（不再需要单目标采纳），且只服务这一台。
func TestStandalone_TargetIPBecomesReserved(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetBootTarget(BootTarget{
		MAC: "52:54:00:17:01:01", IP: "192.168.17.222", Netmask: "255.255.255.0",
		Gateway: "192.168.17.2", Hostname: "node1", MenuName: "menu/test.ipxe.cfg",
		OSType: "kylin", OSVersion: "v10",
	}); err != nil {
		t.Fatalf("SetBootTarget 失败: %v", err)
	}
	if !s.hasReservedTarget() {
		t.Fatal("登记带 IP 的目标后应视为已有保留地址")
	}
	lease, ok := s.acquireStandaloneLease(saRequest(dhcpDiscover, 0x0011))
	if !ok || lease.IP != "192.168.17.222" {
		t.Fatalf("应拿到登记 IP .222，ok=%v lease=%+v", ok, lease)
	}
	// 未登记 MAC 不得分到别人那条保留地址。
	other := saRequest(dhcpDiscover, 0x0012)
	other.CHAddr = [16]byte{}
	copy(other.CHAddr[:], []byte{0x52, 0x54, 0x00, 0x17, 0x02, 0x02})
	if _, ok := s.acquireStandaloneLease(other); ok {
		t.Fatal("非登记 MAC 不应拿到保留地址")
	}
}

// TestStandalone_MultiTargetDistinctIPs：两台登记目标各拿自己的地址，互不串用。
func TestStandalone_MultiTargetDistinctIPs(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	pairs := [][2]string{
		{"52:54:00:17:01:01", "192.168.17.101"},
		{"52:54:00:17:01:02", "192.168.17.102"},
	}
	for _, p := range pairs {
		if err := s.SetBootTarget(BootTarget{
			MAC: p[0], IP: p[1], Netmask: "255.255.255.0", Gateway: "192.168.17.2",
			Hostname: "node", MenuName: "menu/test.ipxe.cfg", OSType: "kylin", OSVersion: "v10",
		}); err != nil {
			t.Fatalf("登记 %s 失败: %v", p[1], err)
		}
	}
	for i, p := range pairs {
		req := saRequest(dhcpDiscover, uint16(0x0100+i))
		req.CHAddr = [16]byte{}
		mac, _ := net.ParseMAC(p[0])
		copy(req.CHAddr[:], mac)
		lease, ok := s.acquireStandaloneLease(req)
		if !ok || lease.IP != p[1] {
			t.Fatalf("%s 应拿到 %s，得到 ok=%v ip=%s", p[0], p[1], ok, lease.IP)
		}
	}
}

// ① DISCOVER → OFFER：yiaddr 与全部地址类 option 均正确。
func TestStandalone_DiscoverOffer(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatalf("SetSingleTarget 失败: %v", err)
	}
	req := saRequest(dhcpDiscover, 0x0007)
	reply, err := s.buildStandaloneReply(req, cfg)
	if err != nil {
		t.Fatalf("buildStandaloneReply(DISCOVER) 失败: %v", err)
	}
	if len(reply) < bootpFixedLen+4 {
		t.Fatalf("reply 过短: %d", len(reply))
	}
	if reply[0] != opBootReply {
		t.Fatal("reply op 应为 BOOTREPLY")
	}
	// 固定头回显
	if binary.BigEndian.Uint32(reply[4:8]) != req.XID {
		t.Fatal("xid 未回显")
	}
	if binary.BigEndian.Uint16(reply[8:10]) != req.Secs ||
		binary.BigEndian.Uint16(reply[10:12]) != req.Flags {
		t.Fatal("secs/flags 未回显")
	}
	if !bytes.Equal(reply[24:28], req.GIAddr[:]) {
		t.Fatal("giaddr 未回显")
	}
	if !bytes.Equal(reply[28:44], req.CHAddr[:]) {
		t.Fatal("chaddr 未回显")
	}
	if binary.BigEndian.Uint32(reply[236:240]) != magicCookie {
		t.Fatal("magic cookie 不符")
	}
	// standalone 核心：yiaddr = 保留 IP；siaddr = cfg.Bind
	if !bytes.Equal(reply[16:20], saWantIP()) {
		t.Fatalf("yiaddr = %v，期望 %v", reply[16:20], saWantIP())
	}
	if !bytes.Equal(reply[20:24], []byte{192, 168, 17, 1}) {
		t.Fatalf("siaddr = %v，期望 cfg.Bind", reply[20:24])
	}

	opts := saOptions(t, reply[240:])
	if len(opts[optMsgType]) != 1 || opts[optMsgType][0] != dhcpOffer {
		t.Fatalf("Option 53 应为 OFFER(2)，得到 %v", opts[optMsgType])
	}
	if !bytes.Equal(opts[optSubnetMask], []byte{255, 255, 255, 0}) {
		t.Fatalf("Option 1 掩码不符: %v", opts[optSubnetMask])
	}
	if !bytes.Equal(opts[optRouter], []byte{192, 168, 17, 2}) {
		t.Fatalf("Option 3 网关不符: %v", opts[optRouter])
	}
	// 契约：DNS 为空回退 Gateway
	if !bytes.Equal(opts[optDNS], []byte{192, 168, 17, 2}) {
		t.Fatalf("Option 6 应回退 Gateway，得到 %v", opts[optDNS])
	}
	if len(opts[optLeaseTime]) != 4 || saU32(opts[optLeaseTime]) != 7200 {
		t.Fatalf("Option 51 租约应为 7200s，得到 %v", opts[optLeaseTime])
	}
	if !bytes.Equal(opts[optServerID], []byte{192, 168, 17, 1}) {
		t.Fatalf("Option 54 应为 cfg.Bind，得到 %v", opts[optServerID])
	}
	if string(opts[optTFTPServer]) != "192.168.17.1" {
		t.Fatalf("Option 66 不符: %q", opts[optTFTPServer])
	}
	if string(opts[optBootfile]) != "boot/ipxe.efi" {
		t.Fatalf("Option 67 应匹配 UEFI 架构，得到 %q", opts[optBootfile])
	}
	if string(opts[optClassID]) != "PXEClient" {
		t.Fatalf("Option 60 不符: %q", opts[optClassID])
	}
	// Option 43 discovery control 必须为 0x08（直接用 bootfile），
	// 不能回到 0x03（禁用广播/多播发现却无 subopt 8 列表 → PXE-E77）。
	if !bytes.Equal(opts[optVendorPXE], []byte{6, 1, 8, 255}) {
		t.Fatalf("standalone Option 43 = %v，期望 [6 1 8 255]", opts[optVendorPXE])
	}
	if !bytes.Equal(opts[optGUID], saGUID) {
		t.Fatalf("Option 97 GUID 未回显: %v", opts[optGUID])
	}
	if len(opts[optT1]) != 4 || saU32(opts[optT1]) != 3600 {
		t.Fatalf("Option 58 T1 应为 3600，得到 %v", opts[optT1])
	}
	if len(opts[optT2]) != 4 || saU32(opts[optT2]) != 6300 {
		t.Fatalf("Option 59 T2 应为 6300，得到 %v", opts[optT2])
	}
	if got := strings.TrimRight(string(reply[108:236]), "\x00"); got != "boot/ipxe.efi" {
		t.Fatalf("BOOTP file 字段不符: %q", got)
	}
}

// ② REQUEST → ACK，且 yiaddr 与 OFFER 完全一致。
func TestStandalone_RequestAck(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	offer, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0x0000), cfg)
	if err != nil {
		t.Fatalf("OFFER 失败: %v", err)
	}
	ack, err := s.buildStandaloneReply(saRequest(dhcpRequest, 0x0000), cfg)
	if err != nil {
		t.Fatalf("ACK 失败: %v", err)
	}
	opts := saOptions(t, ack[240:])
	if len(opts[optMsgType]) != 1 || opts[optMsgType][0] != dhcpAck {
		t.Fatalf("Option 53 应为 ACK(5)，得到 %v", opts[optMsgType])
	}
	if !bytes.Equal(ack[16:20], offer[16:20]) || !bytes.Equal(ack[16:20], saWantIP()) {
		t.Fatalf("ACK yiaddr=%v 应与 OFFER yiaddr=%v 一致且为 %v",
			ack[16:20], offer[16:20], saWantIP())
	}
	// ACK 仍须携带完整地址选项，不能退化为 proxy 应答。
	for _, code := range []byte{optSubnetMask, optRouter, optDNS, optLeaseTime,
		optServerID, optTFTPServer, optBootfile, optClassID} {
		if _, ok := opts[code]; !ok {
			t.Fatalf("ACK 缺 Option %d", code)
		}
	}
}

// ③ iPXE 二次请求：Option 67 / BOOTP file 均为 HTTP chain URI（带真实端口）。
func TestStandalone_IPXESecondBootHTTPChain(t *testing.T) {
	for _, tc := range []struct {
		name     string
		next     string
		wantHost string
	}{
		{"EffectiveNextServer 回退 Bind", "", "192.168.17.1"},
		{"显式 NextServer", "192.168.17.9", "192.168.17.9"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saConfig()
			cfg.NextServer = tc.next
			s := NewService(nil, nil, nil, nil, cfg)
			if err := s.SetSingleTarget(saTarget()); err != nil {
				t.Fatal(err)
			}
			req := saRequest(dhcpDiscover, 0x0007,
				Option{Code: optUserClass, Data: []byte("iPXE")})
			if !req.IsIPXE() {
				t.Fatal("测试前提失败：该请求应被判为 iPXE 二次请求")
			}
			reply, err := s.buildStandaloneReply(req, cfg)
			if err != nil {
				t.Fatalf("iPXE 请求应答失败: %v", err)
			}
			want := "http://" + tc.wantHost + ":8081/boot/boot.ipxe"
			opts := saOptions(t, reply[240:])
			if got := string(opts[optBootfile]); got != want {
				t.Fatalf("Option 67 = %q，期望 %q", got, want)
			}
			if got := strings.TrimRight(string(reply[108:236]), "\x00"); got != want {
				t.Fatalf("BOOTP file = %q，期望 %q", got, want)
			}
			if got := string(opts[optTFTPServer]); got != tc.wantHost {
				t.Fatalf("Option 66 = %q，期望 %q", got, tc.wantHost)
			}
			// 二次请求同样必须拿到地址（不能退化成 proxy）。
			if !bytes.Equal(reply[16:20], saWantIP()) {
				t.Fatalf("iPXE 二次请求 yiaddr=%v，期望 %v", reply[16:20], saWantIP())
			}
		})
	}
}

// ④ 防回归：BuildProxyReply 在 proxy / off 配置下 yiaddr 恒 0、不含 1/3/6/51。
func TestStandalone_ProxyModeNoIPAllocation(t *testing.T) {
	for _, mode := range []string{"proxy", "off"} {
		cfg := saConfig()
		cfg.DHCPMode = mode
		req := saRequest(dhcpDiscover, 0x0007)
		reply, err := BuildProxyReply(req, cfg)
		if err != nil {
			t.Fatalf("mode=%s BuildProxyReply 失败: %v", mode, err)
		}
		for i := 16; i < 20; i++ {
			if reply[i] != 0 {
				t.Fatalf("mode=%s proxy 分支不得设置 yiaddr，reply[%d]=%d", mode, i, reply[i])
			}
		}
		opts := saOptions(t, reply[240:])
		for _, code := range []byte{optSubnetMask, optRouter, optDNS, optLeaseTime} {
			if leaked, ok := opts[code]; ok {
				t.Fatalf("mode=%s proxy 分支泄漏 Option %d: %v", mode, code, leaked)
			}
		}
		if len(opts[optMsgType]) != 1 || opts[optMsgType][0] != dhcpOffer {
			t.Fatalf("mode=%s proxy 分支 Option 53 应仍为 OFFER", mode)
		}
	}
}

// ⑤ 同一 MAC 复用 lease；唯一保留地址不误分配第二台。
func TestStandalone_SameMACReusesLease(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	first, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0x0000), cfg)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.buildStandaloneReply(saRequest(dhcpRequest, 0x0000), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first[16:20], second[16:20]) {
		t.Fatalf("同一 MAC 复用地址不一致: %v vs %v", first[16:20], second[16:20])
	}
	// 换一个 MAC：唯一保留地址已被占用，不得误分配第二台。
	other := saRequest(dhcpDiscover, 0x0000)
	other.CHAddr[5] = 0x02
	if _, err := s.buildStandaloneReply(other, cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("第二台 MAC 不应拿到唯一保留地址，得到 err=%v", err)
	}
	// 原 MAC 依旧可复用。
	third, err := s.buildStandaloneReply(saRequest(dhcpRequest, 0x0000), cfg)
	if err != nil {
		t.Fatalf("原 MAC 复用失败: %v", err)
	}
	if !bytes.Equal(third[16:20], saWantIP()) {
		t.Fatalf("原 MAC 复用 yiaddr=%v，期望 %v", third[16:20], saWantIP())
	}
}

// ⑥ ClearSingleTarget 清空表后再请求不得误分配；重新登记可恢复。
func TestStandalone_ClearSingleTarget(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	if _, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0x0000), cfg); err != nil {
		t.Fatal(err)
	}
	s.ClearSingleTarget()
	if _, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0x0000), cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("Clear 后不得误分配，得到 err=%v", err)
	}
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatalf("重新登记失败: %v", err)
	}
	reply, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0x0000), cfg)
	if err != nil {
		t.Fatalf("重新登记后应恢复分配: %v", err)
	}
	if !bytes.Equal(reply[16:20], saWantIP()) {
		t.Fatalf("重新登记后 yiaddr=%v，期望 %v", reply[16:20], saWantIP())
	}
}

// ⑦ SetSingleTarget 参数校验（非法一律 T-85）+ LeaseSec<=0 归一 3600。
func TestStandalone_SetSingleTargetValidation(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*TargetLease)
	}{
		{"空 IP", func(l *TargetLease) { l.IP = "" }},
		{"域名 IP", func(l *TargetLease) { l.IP = "node1.lan" }},
		{"unspecified", func(l *TargetLease) { l.IP = "0.0.0.0" }},
		{"组播", func(l *TargetLease) { l.IP = "224.0.0.1" }},
		{"IPv6", func(l *TargetLease) { l.IP = "2001:db8::1" }},
		{"空掩码", func(l *TargetLease) { l.Netmask = "" }},
		{"非连续掩码", func(l *TargetLease) { l.Netmask = "255.0.255.0" }},
		{"CIDR 前缀不支持", func(l *TargetLease) { l.Netmask = "24" }},
		{"非法网关", func(l *TargetLease) { l.Gateway = "gateway.lan" }},
		{"非法 DNS", func(l *TargetLease) { l.DNS = "dns.lan" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			l := saTarget()
			tc.mutate(&l)
			s := NewService(nil, nil, nil, nil, saConfig())
			err := s.SetSingleTarget(l)
			if err == nil || AsCode(err) != CodeConfig {
				t.Fatalf("应归一 T-85，得到 err=%v", err)
			}
			// 校验失败不得留下可分配的保留地址。
			if _, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0), saConfig()); !errors.Is(err, errDHCPIgnored) {
				t.Fatalf("校验失败后不得可分配，得到 err=%v", err)
			}
		})
	}

	// LeaseSec<=0 → 3600；超大值收敛到上界。
	for _, tc := range []struct {
		in   int
		want uint32
	}{
		{0, 3600},
		{-1, 3600},
		{maxStandaloneLeaseSec + 1024, uint32(maxStandaloneLeaseSec)},
	} {
		l := saTarget()
		l.LeaseSec = tc.in
		s := NewService(nil, nil, nil, nil, saConfig())
		if err := s.SetSingleTarget(l); err != nil {
			t.Fatalf("LeaseSec=%d 应被接受: %v", tc.in, err)
		}
		reply, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0), saConfig())
		if err != nil {
			t.Fatal(err)
		}
		opts := saOptions(t, reply[240:])
		if len(opts[optLeaseTime]) != 4 || saU32(opts[optLeaseTime]) != tc.want {
			t.Fatalf("LeaseSec=%d → Option 51=%v，期望 %d", tc.in, opts[optLeaseTime], tc.want)
		}
	}
}

// ⑧ lease 过期回收：不 sleep，直接把过期时间拨到过去（确定性纯状态操作）。
func TestStandalone_LeaseExpiryReclaimed(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	first, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0x0000), cfg)
	if err != nil {
		t.Fatal(err)
	}
	tbl := standaloneTableFor(s)
	tbl.mu.Lock()
	for k, e := range tbl.byMAC {
		e.expire = time.Now().Add(-time.Second)
		tbl.byMAC[k] = e
	}
	tbl.mu.Unlock()

	// 过期后同一 MAC 重新取约（过期条目被回收后重新入账）。A1 认领后白名单锁定
	// 首个请求者，另一台 MAC 即便在过期后也按 mac-mismatch 拒绝，不再跨 MAC 接手。
	second, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0x0000), cfg)
	if err != nil {
		t.Fatalf("过期回收后同一 MAC 应可重新分配: %v", err)
	}
	if !bytes.Equal(second[16:20], first[16:20]) || !bytes.Equal(second[16:20], saWantIP()) {
		t.Fatalf("回收后 yiaddr=%v，期望 %v", second[16:20], saWantIP())
	}
	other := saRequest(dhcpDiscover, 0x0000)
	other.CHAddr[5] = 0x03
	if _, err := s.buildStandaloneReply(other, cfg); !errors.Is(err, errDHCPIgnored) {
		t.Fatalf("认领锁定后其它 MAC 应被白名单拒绝，得到 err=%v", err)
	}
}

// ⑨ 其它 MsgType 忽略，且忽略态不得消耗唯一保留地址。
func TestStandalone_IgnoreOtherMsgTypes(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	for _, mt := range []byte{0, 4, 7, 8, 9} { // 缺失 / DECLINE / RELEASE / INFORM / NAK
		if _, err := s.buildStandaloneReply(saRequest(mt, 0), cfg); !errors.Is(err, errDHCPIgnored) {
			t.Fatalf("MsgType=%d 应被忽略，得到 err=%v", mt, err)
		}
	}
	if _, err := s.buildStandaloneReply(nil, cfg); !errors.Is(err, errMalformedDHCP) {
		t.Fatalf("nil 请求应判畸形，得到 err=%v", err)
	}
	// 忽略态不占用地址：正常 DISCOVER 仍能拿到保留 IP。
	reply, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0), cfg)
	if err != nil {
		t.Fatalf("正常 DISCOVER 应仍可分配: %v", err)
	}
	if !bytes.Equal(reply[16:20], saWantIP()) {
		t.Fatalf("yiaddr=%v，期望 %v", reply[16:20], saWantIP())
	}
}

// ⑩ 覆盖 dhcp.go 的 serveDHCP 分支：proxy 仍走 BuildProxyReply（yiaddr=0），
// standalone 才走 buildStandaloneReply（yiaddr=保留 IP + Option 51）。
// 用内存 PacketConn，零真实 socket。
func TestStandalone_ServeDHCPModeBranch(t *testing.T) {
	run := func(t *testing.T, mode string, setup func(*Service)) []byte {
		t.Helper()
		cfg := saConfig()
		cfg.DHCPMode = mode
		s := NewService(nil, nil, nil, nil, cfg)
		if setup != nil {
			setup(s)
		}
		pc := newMemPacketConn()
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { _ = s.serveDHCP(ctx, pc); close(done) }()
		pc.feed(saRawRequest(dhcpDiscover, 0x0007))
		if !waitFor(2*time.Second, func() bool { return len(pc.sent()) >= 1 }) {
			t.Fatalf("mode=%s 未产生任何响应", mode)
		}
		cancel()
		_ = pc.Close()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Fatalf("mode=%s serveDHCP 未在 cancel 后退出", mode)
		}
		return pc.sent()[0].data
	}

	proxyReply := run(t, "proxy", func(s *Service) { saAdmit(t, s) })
	for i := 16; i < 20; i++ {
		if proxyReply[i] != 0 {
			t.Fatalf("proxy 分支 yiaddr 必须全 0，reply[%d]=%d", i, proxyReply[i])
		}
	}
	pOpts := saOptions(t, proxyReply[240:])
	if _, leaked := pOpts[optLeaseTime]; leaked {
		t.Fatal("proxy 分支不得含 Option 51")
	}

	standaloneReply := run(t, "standalone", func(s *Service) {
		if err := s.SetSingleTarget(saTarget()); err != nil {
			t.Fatalf("SetSingleTarget 失败: %v", err)
		}
	})
	if !bytes.Equal(standaloneReply[16:20], saWantIP()) {
		t.Fatalf("standalone 分支 yiaddr=%v，期望 %v", standaloneReply[16:20], saWantIP())
	}
	sOpts := saOptions(t, standaloneReply[240:])
	if len(sOpts[optMsgType]) != 1 || sOpts[optMsgType][0] != dhcpOffer {
		t.Fatalf("standalone 分支 Option 53 应为 OFFER，得到 %v", sOpts[optMsgType])
	}
	for _, code := range []byte{optSubnetMask, optRouter, optDNS, optLeaseTime} {
		if _, ok := sOpts[code]; !ok {
			t.Fatalf("standalone 分支缺 Option %d", code)
		}
	}
}

// ⑪ standalone 下放宽 IsPXEClient 过滤：不带 Option 60 的普通 DISCOVER
// （麒麟 SP3 anaconda network --bootproto=dhcp）也能得到完整 OFFER。
func TestStandalone_NonPXEClientGetsOffer(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	req := saNonPXERequest(dhcpDiscover, 0) // 不带 Option 60、broadcast flag 未置位
	if req.IsPXEClient() {
		t.Fatal("测试前提失败：该请求不应带 PXEClient")
	}
	pc := newMemPacketConn()
	sent, diag := saServeOnce(t, s, pc, saRawRequestMsg(req), nil,
		func() bool { return len(pc.sent()) >= 1 })
	if len(sent) != 1 {
		t.Fatalf("普通 DISCOVER 应产生 1 条 OFFER，实际 %d", len(sent))
	}
	reply := sent[0].data
	if len(reply) < bootpFixedLen+4 || reply[0] != opBootReply {
		t.Fatalf("reply 形态不符: len=%d", len(reply))
	}
	if !bytes.Equal(reply[16:20], saWantIP()) {
		t.Fatalf("yiaddr=%v，期望 %v", reply[16:20], saWantIP())
	}
	opts := saOptions(t, reply[240:])
	if len(opts[optMsgType]) != 1 || opts[optMsgType][0] != dhcpOffer {
		t.Fatalf("Option 53 应为 OFFER，得到 %v", opts[optMsgType])
	}
	for _, code := range []byte{optSubnetMask, optRouter, optDNS, optLeaseTime} {
		if _, ok := opts[code]; !ok {
			t.Fatalf("普通 DISCOVER 的 OFFER 缺 Option %d", code)
		}
	}
	if diag[DiagDHCPMalformed] != 0 {
		t.Fatalf("放宽过滤后不应误计畸形报文，得到 %v", diag)
	}
}

// ⑪b 诊断可见性：standalone 收到合法 DISCOVER 但未登记租约时，
// DISCOVER 收包计数与静默跳过计数都应增长，且不产生应答。
func TestStandalone_DiagnosticsCountDiscoverAndLeaseSkip(t *testing.T) {
	cfg := saConfig() // DHCPMode = "standalone"
	s := NewService(nil, nil, nil, nil, cfg)
	// 刻意不调用 SetSingleTarget：buildStandaloneReply 返回 errDHCPIgnored。
	pc := newMemPacketConn()
	sent, diag := saServeOnce(t, s, pc, saRawRequest(dhcpDiscover, 0), nil,
		func() bool {
			d := s.Diagnostics()
			return d[DiagDHCPDiscoverRecv] >= 1 && d[DiagDHCPLeaseSkip] >= 1
		})
	if len(sent) != 0 {
		t.Fatalf("未登记租约的 DISCOVER 不应产生 OFFER，实际 %d 条", len(sent))
	}
	if diag[DiagDHCPDiscoverRecv] < 1 {
		t.Fatalf("应计 DiagDHCPDiscoverRecv，得到 %v", diag)
	}
	if diag[DiagDHCPLeaseSkip] < 1 {
		t.Fatalf("应计 DiagDHCPLeaseSkip，得到 %v", diag)
	}
}

// ⑫ 防回归：proxy 下不带 Option 60 的普通 DISCOVER 仍被丢弃。
func TestStandalone_ProxyStillDropsNonPXE(t *testing.T) {
	cfg := saConfig()
	cfg.DHCPMode = "proxy"
	s := NewService(nil, nil, nil, nil, cfg)
	pc := newMemPacketConn()
	sent, diag := saServeOnce(t, s, pc,
		saRawRequestMsg(saNonPXERequest(dhcpDiscover, 0)), nil,
		func() bool { return s.Diagnostics()[DiagDHCPMalformed] >= 1 })
	if len(sent) != 0 {
		t.Fatalf("proxy 下普通 DISCOVER 不得响应，实际 %d 条", len(sent))
	}
	if diag[DiagDHCPMalformed] < 1 {
		t.Fatalf("proxy 下普通 DISCOVER 应计入畸形丢弃，得到 %v", diag)
	}
}

// ⑬ standalone 广播目标选择：源 IP 未指定 / broadcast flag 置位 → 子网定向广播
// 「yiaddr | ^netmask」（saTarget 192.168.17.222/24 → 192.168.17.255:68），
// 不再用受限广播 255.255.255.255:68；源 IP 正常单播 → 沿用原 addr；
// proxy 分支恒沿用原 addr（不受广播逻辑影响）。
func TestStandalone_BroadcastTargetSelection(t *testing.T) {
	unspecified := &net.UDPAddr{IP: net.IPv4zero, Port: 68}
	unicast := &net.UDPAddr{IP: net.IPv4(192, 168, 17, 222), Port: 68}
	cases := []struct {
		name   string
		mode   string
		src    *net.UDPAddr
		flags  uint16
		wantIP string // 非空：期望的广播目标 IP（:68）；空：沿用 src
	}{
		{"standalone 源 IP 未指定→定向广播", "standalone", unspecified, 0, "192.168.17.255"},
		{"standalone broadcast flag 置位→定向广播", "standalone", unicast, 0x8000, "192.168.17.255"},
		{"standalone 正常单播无 flag→原 addr", "standalone", unicast, 0, ""},
		{"proxy 源 IP 未指定不受影响", "proxy", unspecified, 0x8000, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saConfig()
			cfg.DHCPMode = tc.mode
			s := NewService(nil, nil, nil, nil, cfg)
			if err := s.SetSingleTarget(saTarget()); err != nil {
				t.Fatal(err)
			}
			req := saNonPXERequest(dhcpDiscover, tc.flags)
			if tc.mode == "proxy" {
				// proxy 仍要求 Option 60，补上以免被过滤（本用例验的是发送目标）。
				req.Opt = append(req.Opt, Option{Code: optClassID, Data: []byte("PXEClient")})
			}
			pc := newMemPacketConn()
			sent, _ := saServeOnce(t, s, pc, saRawRequestMsg(req), tc.src,
				func() bool { return len(pc.sent()) >= 1 })
			if len(sent) != 1 {
				t.Fatalf("应产生 1 条响应，实际 %d", len(sent))
			}
			got := sent[0].addr
			ua, ok := got.(*net.UDPAddr)
			if !ok || ua == nil {
				t.Fatalf("目标应为 *net.UDPAddr，得到 %T %v", got, got)
			}
			if tc.wantIP != "" {
				if ua.IP.String() != tc.wantIP || ua.Port != 68 {
					t.Fatalf("目标应为 %s:68，得到 %v", tc.wantIP, ua)
				}
				if ua.IP.Equal(net.IPv4bcast) {
					t.Fatal("不应退回受限广播 255.255.255.255")
				}
			} else if !ua.IP.Equal(tc.src.IP) || ua.Port != tc.src.Port {
				t.Fatalf("目标应沿用原 addr %v，得到 %v", tc.src, ua)
			}
		})
	}
}

// ⑭ 广播发送四级降级：定向广播 → 单播 yiaddr → 受限广播 → 原 addr；
// 任一成功即止，仅四级全失败才计诊断（saTarget 192.168.17.222/24）。
func TestStandalone_BroadcastWriteFallback(t *testing.T) {
	src := &net.UDPAddr{IP: net.IPv4zero, Port: 68}
	raw := saRawRequestMsg(saNonPXERequest(dhcpDiscover, 0))
	const (
		directed = "192.168.17.255"
		yiaddr   = "192.168.17.222"
		limited  = "255.255.255.255"
		original = "0.0.0.0"
	)
	for _, tc := range []struct {
		name         string
		failIPs      map[string]bool
		wantAttempts []string
		wantSent     int
		wantDiag     bool
	}{
		{"定向广播成功即止", nil, []string{directed}, 1, false},
		{"定向失败→单播 yiaddr 成功", map[string]bool{directed: true}, []string{directed, yiaddr}, 1, false},
		{"定向+单播失败→受限广播成功", map[string]bool{directed: true, yiaddr: true}, []string{directed, yiaddr, limited}, 1, false},
		{"前三级失败→原 addr 成功", map[string]bool{directed: true, yiaddr: true, limited: true}, []string{directed, yiaddr, limited, original}, 1, false},
		{"四级全失败→计诊断", map[string]bool{directed: true, yiaddr: true, limited: true, original: true}, []string{directed, yiaddr, limited, original}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saConfig()
			s := NewService(nil, nil, nil, nil, cfg)
			if err := s.SetSingleTarget(saTarget()); err != nil {
				t.Fatal(err)
			}
			pc := &saSelectiveFailConn{memPacketConn: newMemPacketConn(), failIPs: tc.failIPs}
			wait := func() bool { return len(pc.attemptsSnapshot()) >= len(tc.wantAttempts) }
			if tc.wantDiag {
				wait = func() bool { return s.Diagnostics()[DiagDHCPWriteFail] >= 1 }
			}
			sent, diag := saServeOnce(t, s, pc, raw, src, wait)
			var gotIPs []string
			for _, a := range pc.attemptsSnapshot() {
				ua, ok := a.(*net.UDPAddr)
				if !ok {
					t.Fatalf("目标应为 *net.UDPAddr，得到 %T", a)
				}
				if ua.Port != 68 {
					t.Fatalf("目标端口应为 68，得到 %d", ua.Port)
				}
				gotIPs = append(gotIPs, ua.IP.String())
			}
			if strings.Join(gotIPs, ",") != strings.Join(tc.wantAttempts, ",") {
				t.Fatalf("尝试序列 = %v，want %v", gotIPs, tc.wantAttempts)
			}
			if got := diag[DiagDHCPWriteFail]; tc.wantDiag && got < 1 {
				t.Fatalf("四级全失败应计诊断，得到 %v", diag)
			} else if !tc.wantDiag && got != 0 {
				t.Fatalf("有成功不应计诊断，得到 %v", diag)
			}
			if len(sent) != tc.wantSent {
				t.Fatalf("写出条数 = %d，want %d", len(sent), tc.wantSent)
			}
		})
	}
}

// ⑮ 内存 PacketConn / nil 下 SO_BROADCAST 设置安全跳过，绝不 panic。
func TestStandalone_EnableBroadcastSkipsMemoryConn(t *testing.T) {
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("内存 PacketConn 不应 panic: %v", r)
		}
	}()
	enableBroadcast(newMemPacketConn())
	enableBroadcast(nil)
	enableBroadcast(&saWriteFailConn{memPacketConn: newMemPacketConn()})
}

// ⑯ 放宽过滤不等于放行畸形包 / 非 DISCOVER/REQUEST 报文（errDHCPIgnored 逻辑不变）。
func TestStandalone_RelaxedFilterStillRejectsMalformed(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	pc := newMemPacketConn()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.serveDHCP(ctx, pc); close(done) }()
	pc.feed([]byte{1, 2, 3})                                   // 畸形：计 malformed
	pc.feed(saRawRequestMsg(saNonPXERequest(8, 0)))            // INFORM：静默忽略
	pc.feed(saRawRequestMsg(saNonPXERequest(4, 0)))            // DECLINE：静默忽略
	pc.feed(saRawRequestMsg(saNonPXERequest(dhcpDiscover, 0))) // 合法：1 条 OFFER
	if !waitFor(2*time.Second, func() bool { return len(pc.sent()) >= 1 }) {
		t.Fatal("合法 DISCOVER 未产生响应")
	}
	cancel()
	_ = pc.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serveDHCP 未在 cancel 后退出")
	}
	sent := pc.sent()
	if len(sent) != 1 {
		t.Fatalf("畸形包与 INFORM/DECLINE 不得产生响应，实际 %d 条", len(sent))
	}
	if !bytes.Equal(sent[0].data[16:20], saWantIP()) {
		t.Fatalf("唯一响应应为完整 OFFER，yiaddr=%v", sent[0].data[16:20])
	}
	diag := s.Diagnostics()
	if diag[DiagDHCPMalformed] != 1 {
		t.Fatalf("仅畸形包应计入 DiagDHCPMalformed，得到 %v", diag)
	}
	if diag[DiagDHCPWriteFail] != 0 {
		t.Fatalf("本用例不应有写失败，得到 %v", diag)
	}
}

// ⑰ 定向广播地址计算：yiaddr | ^netmask。覆盖 /24 现场场景与非 /24 掩码。
func TestStandalone_DirectedBroadcastCalculation(t *testing.T) {
	cases := []struct {
		name string
		ip   string
		mask string
		want string
	}{
		{"/24 现场场景", "192.168.17.10", "255.255.255.0", "192.168.17.255"},
		{"/25 下半段", "192.168.17.10", "255.255.255.128", "192.168.17.127"},
		{"/25 上半段", "192.168.17.130", "255.255.255.128", "192.168.17.255"},
		{"/16", "10.20.30.40", "255.255.0.0", "10.20.255.255"},
		{"/32 主机", "192.168.17.10", "255.255.255.255", "192.168.17.10"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := saConfig()
			s := NewService(nil, nil, nil, nil, cfg)
			l := saTarget()
			l.IP = tc.ip
			l.Netmask = tc.mask
			if err := s.SetSingleTarget(l); err != nil {
				t.Fatal(err)
			}
			req := saRequest(dhcpDiscover, 0)
			// buildStandaloneReply 产出的 reply 已携带 yiaddr 与 Option 1。
			reply, err := s.buildStandaloneReply(req, cfg)
			if err != nil {
				t.Fatal(err)
			}
			got, ok := directedBroadcastFromReply(reply)
			if !ok || got == nil {
				t.Fatal("directedBroadcastFromReply 返回 false/nil")
			}
			if got.String() != tc.want {
				t.Fatalf("定向广播 = %s，期望 %s", got, tc.want)
			}
		})
	}
}

// ⑱ 纯函数负向用例：yiaddr 非法 / 缺 Option 1 / 掩码非法时一律 (nil,false)，
// 由发送链安全退化为原受限广播路径（模拟「读不到租约」等异常）。
func TestStandalone_DirectedBroadcastFromReplyInvalid(t *testing.T) {
	// 合法 reply 作为基线（有 yiaddr + Option 1）。
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(saTarget()); err != nil {
		t.Fatal(err)
	}
	base, err := s.buildStandaloneReply(saRequest(dhcpDiscover, 0), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := directedBroadcastFromReply(base); !ok || got.String() != "192.168.17.255" {
		t.Fatalf("基线定向广播解析失败: got=%v ok=%v", got, ok)
	}

	for _, tc := range []struct {
		name   string
		mutate func([]byte)
	}{
		{"过短报文", func(b []byte) {}}, // 下面单独用短切片覆盖
		{"yiaddr=0.0.0.0", func(b []byte) { copy(b[16:20], []byte{0, 0, 0, 0}) }},
		{"yiaddr=255.255.255.255", func(b []byte) { copy(b[16:20], []byte{255, 255, 255, 255}) }},
		{"yiaddr=组播", func(b []byte) { copy(b[16:20], []byte{224, 0, 0, 1}) }},
		{"缺 Option 1", func(b []byte) {
			// 把 Option 1 的 code 改成 Pad(0)，TLV 结构保持不变。
			for i := bootpFixedLen + 4; i < len(b)-1; {
				if b[i] == optEnd {
					break
				}
				if b[i] == optPad {
					i++
					continue
				}
				if b[i] == optSubnetMask {
					b[i] = optPad
					break
				}
				i += 2 + int(b[i+1])
			}
		}},
		{"非连续掩码", func(b []byte) {
			// 把 Option 1 的 4 字节掩码改成 255.0.255.0。
			for i := bootpFixedLen + 4; i < len(b)-1; {
				if b[i] == optEnd {
					break
				}
				if b[i] == optPad {
					i++
					continue
				}
				if b[i] == optSubnetMask {
					copy(b[i+2:i+6], []byte{255, 0, 255, 0})
					break
				}
				i += 2 + int(b[i+1])
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "过短报文" {
				if got, ok := directedBroadcastFromReply([]byte{1, 2, 3}); ok || got != nil {
					t.Fatalf("过短报文应返回 false/nil，得到 %v/%v", got, ok)
				}
				return
			}
			b := append([]byte(nil), base...)
			tc.mutate(b)
			if got, ok := directedBroadcastFromReply(b); ok || got != nil {
				t.Fatalf("%s 应返回 false/nil，得到 %v/%v", tc.name, got, ok)
			}
		})
	}
}

// ⑲ 定向解析失败（reply 无 Option 1）时发送链安全退化：
// 单播 yiaddr → 受限广播 → 原 addr；四级全失败仍计诊断。
func TestStandalone_DirectedBroadcastNoLeaseFallback(t *testing.T) {
	cfg := saConfig()
	s := NewService(nil, nil, nil, nil, cfg)
	src := &net.UDPAddr{IP: net.IPv4zero, Port: 68}
	// 无 Option 1 的 reply：定向广播解析失败，yiaddr 仍可读。
	reply := make([]byte, bootpFixedLen+4)
	copy(reply[16:20], []byte{192, 168, 17, 10})
	reply = append(reply, EncodeOptions(Option{Code: optMsgType, Data: []byte{dhcpOffer}})...)
	if got, ok := directedBroadcastFromReply(reply); ok || got != nil {
		t.Fatalf("测试前提失败：应无法解析定向广播，得到 %v/%v", got, ok)
	}

	// 单播成功即止：只应有 1 次尝试。
	pc := &saSelectiveFailConn{memPacketConn: newMemPacketConn()}
	s.sendStandaloneBroadcast(pc, reply, src)
	var gotIPs []string
	for _, a := range pc.attemptsSnapshot() {
		gotIPs = append(gotIPs, a.(*net.UDPAddr).IP.String())
	}
	if strings.Join(gotIPs, ",") != "192.168.17.10" {
		t.Fatalf("单播应成功即止，尝试序列 = %v", gotIPs)
	}
	if got := s.Diagnostics()[DiagDHCPWriteFail]; got != 0 {
		t.Fatalf("单播成功不应计诊断，得到 %v", got)
	}

	// 单播失败 → 受限广播成功；再失败 → 原 addr 成功；全失败才计诊断。
	s2 := NewService(nil, nil, nil, nil, cfg)
	pc2 := &saSelectiveFailConn{
		memPacketConn: newMemPacketConn(),
		failIPs:       map[string]bool{"192.168.17.10": true},
	}
	s2.sendStandaloneBroadcast(pc2, reply, src)
	var gotIPs2 []string
	for _, a := range pc2.attemptsSnapshot() {
		gotIPs2 = append(gotIPs2, a.(*net.UDPAddr).IP.String())
	}
	if strings.Join(gotIPs2, ",") != "192.168.17.10,255.255.255.255" {
		t.Fatalf("应降级受限广播，尝试序列 = %v", gotIPs2)
	}
	if got := s2.Diagnostics()[DiagDHCPWriteFail]; got != 0 {
		t.Fatalf("受限广播成功不应计诊断，得到 %v", got)
	}

	s3 := NewService(nil, nil, nil, nil, cfg)
	pc3 := &saSelectiveFailConn{
		memPacketConn: newMemPacketConn(),
		failIPs:       map[string]bool{"192.168.17.10": true, "255.255.255.255": true},
	}
	s3.sendStandaloneBroadcast(pc3, reply, src)
	var gotIPs3 []string
	for _, a := range pc3.attemptsSnapshot() {
		gotIPs3 = append(gotIPs3, a.(*net.UDPAddr).IP.String())
	}
	if strings.Join(gotIPs3, ",") != "192.168.17.10,255.255.255.255,0.0.0.0" {
		t.Fatalf("应降级原 addr，尝试序列 = %v", gotIPs3)
	}
	if got := s3.Diagnostics()[DiagDHCPWriteFail]; got != 0 {
		t.Fatalf("原 addr 成功不应计诊断，得到 %v", got)
	}

	s4 := NewService(nil, nil, nil, nil, cfg)
	pc4 := &saSelectiveFailConn{
		memPacketConn: newMemPacketConn(),
		failIPs:       map[string]bool{"192.168.17.10": true, "255.255.255.255": true, "0.0.0.0": true},
	}
	s4.sendStandaloneBroadcast(pc4, reply, src)
	if got := s4.Diagnostics()[DiagDHCPWriteFail]; got < 1 {
		t.Fatalf("四级全失败应计诊断，得到 %v", s4.Diagnostics())
	}
}

// ⑳ proxy 分支发送路径零回归：broadcast flag 置位 + 源 IP 未指定，
// 仍回投原 addr，既不走定向广播也不走受限广播，且不触碰诊断计数。
func TestStandalone_ProxyBroadcastPathUnchanged(t *testing.T) {
	cfg := saConfig()
	cfg.DHCPMode = "proxy"
	s := NewService(nil, nil, nil, nil, cfg)
	saAdmit(t, s) // D2 fail-closed：先有准入才能观察回包路径
	src := &net.UDPAddr{IP: net.IPv4zero, Port: 68}
	req := saRequest(dhcpDiscover, 0x0007) // saRequest 默认 Flags=0x8000
	if req.Flags&dhcpBroadcastFlag == 0 {
		t.Fatal("测试前提失败：应置位 broadcast flag")
	}
	pc := newMemPacketConn()
	sent, diag := saServeOnce(t, s, pc, saRawRequestMsg(req), src,
		func() bool { return len(pc.sent()) >= 1 })
	if len(sent) != 1 {
		t.Fatalf("proxy 应产生 1 条响应，实际 %d", len(sent))
	}
	ua, ok := sent[0].addr.(*net.UDPAddr)
	if !ok {
		t.Fatalf("目标应为 *net.UDPAddr，得到 %T", sent[0].addr)
	}
	if !ua.IP.Equal(src.IP) || ua.Port != src.Port {
		t.Fatalf("proxy 应回投原 addr %v，得到 %v", src, ua)
	}
	if ua.IP.String() == "192.168.17.255" || ua.IP.Equal(net.IPv4bcast) {
		t.Fatalf("proxy 不应走广播目标，得到 %v", ua)
	}
	if diag[DiagDHCPWriteFail] != 0 {
		t.Fatalf("proxy 不应触碰写失败诊断，得到 %v", diag)
	}
}
