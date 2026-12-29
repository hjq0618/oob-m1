package pxe

// dhcp_test.go —— 协议级自测第 ① 类：合成 DHCP 字节流（合法 DISCOVER、
// magic cookie、Option TLV、畸形/超短报文静默丢弃）、proxy reply 编解码。

import (
	"bytes"
	"context"
	"encoding/binary"
	"testing"
	"time"
)

func buildTestDHCP(mtype byte, arch uint16, withGUID bool) []byte {
	b := make([]byte, bootpFixedLen+4)
	b[0] = opBootRequest
	b[1] = 1 // ethernet
	b[2] = 6 // hlen
	binary.BigEndian.PutUint32(b[4:8], 0x11223344)
	copy(b[28:34], []byte{0x00, 0x11, 0x22, 0x33, 0x44, 0x55})
	binary.BigEndian.PutUint32(b[236:240], magicCookie)
	opts := []Option{
		{Code: optMsgType, Data: []byte{mtype}},
		{Code: optClassID, Data: []byte("PXEClient:Arch:00000:UNDI:002001")},
		{Code: optClientArch, Data: []byte{byte(arch >> 8), byte(arch & 0xFF)}},
	}
	if withGUID {
		opts = append(opts, Option{Code: optGUID, Data: []byte{
			0x01, 0xAA, 0xBB, 0xCC, 0xDD, 0xEE, 0xFF, 0x00, 0x11,
			0x22, 0x33, 0x44, 0x55, 0x66, 0x77, 0x88, 0x99,
		}})
	}
	return append(b, EncodeOptions(opts...)...)
}

func TestDHCP_ParseValidDiscover(t *testing.T) {
	raw := buildTestDHCP(dhcpDiscover, 0x0007, true)
	m, err := ParseDHCP(raw)
	if err != nil {
		t.Fatalf("合法 DISCOVER 解析失败: %v", err)
	}
	if m.XID != 0x11223344 || m.HType != 1 || m.HLen != 6 {
		t.Fatalf("固定头解析不符: %+v", m)
	}
	if m.MsgType() != dhcpDiscover || !m.IsPXEClient() || m.ClientArch() != 0x0007 {
		t.Fatalf("Option 53/60/93 解析不符: %+v", m.Opt)
	}
	if _, ok := m.Option(optGUID); !ok {
		t.Fatal("Option 97 GUID 应存在")
	}
	if v, ok := m.Option(optClassID); !ok || string(v) != "PXEClient:Arch:00000:UNDI:002001" {
		t.Fatalf("Option 60 不符: %q", v)
	}
}

func TestDHCP_MalformedSilentlyRejected(t *testing.T) {
	badCookie := make([]byte, 240)
	badCookie[0] = opBootRequest
	wrongOp := buildTestDHCP(dhcpDiscover, 0, false)
	wrongOp[0] = opBootReply

	// 「缺长度字节」/「选项数据截断」必须发生在选项区且在 optEnd 之前：
	// 若把悬空字节追加在 EncodeOptions 生成的 optEnd 之后，解析器按 RFC 2131
	// 遇到 end 即停止，属合法报文（不应误判为畸形）。这里手工拼固定头 + cookie + 原始选项区。
	rawOpts := func(tail ...byte) []byte {
		b := make([]byte, bootpFixedLen+4)
		b[0] = opBootRequest
		binary.BigEndian.PutUint32(b[236:240], magicCookie)
		b = append(b, optMsgType, 1, dhcpDiscover) // 一条完整合法选项
		return append(b, tail...)
	}

	cases := map[string][]byte{
		"empty":            {},
		"too short":        make([]byte, 100),
		"fixed only":       make([]byte, bootpFixedLen),
		"bad cookie":       badCookie,
		"wrong op":         wrongOp,
		"missing opt len":  rawOpts(optServerID),           // 只有 code，无 len 字节
		"truncated option": rawOpts(optServerID, 10, 1, 2), // 声明 len=10 但只给 2 字节数据
	}
	for name, b := range cases {
		if _, err := ParseDHCP(b); err == nil {
			t.Fatalf("%s 应被判为畸形报文，却解析成功", name)
		}
	}
	// 无 panic：喂任意畸形字节都不应崩溃
	for i := 0; i < 64; i++ {
		_, _ = ParseDHCP(make([]byte, i))
	}
	// 合法但非 PXE 的 DISCOVER 不属畸形：解析成功，由 serveDHCP 层按 IsPXEClient 过滤。
	noPXE := rawOpts(optEnd)
	m, err := ParseDHCP(noPXE)
	if err != nil {
		t.Fatalf("合法非 PXE 报文不应被解析层拒绝: %v", err)
	}
	if m.IsPXEClient() {
		t.Fatal("无 Option 60 时 IsPXEClient 应为 false")
	}
}

func TestDHCP_EncodeOptionsTLV(t *testing.T) {
	got := EncodeOptions(
		Option{Code: optMsgType, Data: []byte{dhcpOffer}},
		Option{Code: optPad},
		Option{Code: optClassID, Data: []byte("PXEClient")},
	)
	want := []byte{53, 1, 2, 0, 60, 9}
	want = append(want, []byte("PXEClient")...)
	want = append(want, optEnd)
	if len(got) != len(want) {
		t.Fatalf("TLV 长度不符 got=%v want=%v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("TLV[%d] got=%d want=%d", i, got[i], want[i])
		}
	}
}

func TestDHCP_ProxyReplyNoIPAllocation(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bind = "192.168.10.5"
	cfg.NextServer = ""
	for _, tc := range []struct {
		mtype byte
		want  byte
	}{
		{dhcpDiscover, dhcpOffer},
		{dhcpRequest, dhcpAck},
	} {
		req, err := ParseDHCP(buildTestDHCP(tc.mtype, 0x0007, true))
		if err != nil {
			t.Fatal(err)
		}
		reply, err := BuildProxyReply(req, cfg)
		if err != nil {
			t.Fatalf("BuildProxyReply 失败: %v", err)
		}
		parsed, err := ParseDHCP(reply)
		if err != nil {
			// reply 的 op=2，ParseDHCP 只收 request；此处改校验固定头
			_ = parsed
		}
		if reply[0] != opBootReply {
			t.Fatal("reply op 应为 BOOTREPLY")
		}
		// yiaddr 必须全 0（proxy 不分配 IP）
		for i := 16; i < 20; i++ {
			if reply[i] != 0 {
				t.Fatalf("proxy reply 不得设置 yiaddr，reply[%d]=%d", i, reply[i])
			}
		}
		// siaddr = next-server
		if binary.BigEndian.Uint32(reply[20:24]) != 0xC0A80A05 {
			t.Fatalf("siaddr 应等于 192.168.10.5")
		}
		if binary.BigEndian.Uint32(reply[236:240]) != magicCookie {
			t.Fatal("magic cookie 不符")
		}
		// 直接解析选项区（跳过固定头 + cookie）
		opts := decodeOptionMap(t, reply[240:])
		if opts[optMsgType][0] != tc.want {
			t.Fatalf("msgType 应为 %d，得到 %d", tc.want, opts[optMsgType][0])
		}
		if _, ok := opts[optServerID]; !ok {
			t.Fatal("缺 Option 54")
		}
		if string(opts[optClassID]) != "PXEClient" {
			t.Fatal("缺 Option 60 PXEClient")
		}
		if string(opts[optTFTPServer]) != "192.168.10.5" {
			t.Fatalf("Option 66 不符: %q", opts[optTFTPServer])
		}
		if string(opts[optBootfile]) != "boot/snponly.efi" {
			t.Fatalf("Option 67 应匹配 UEFI 架构（snponly），得到 %q", opts[optBootfile])
		}
		// Option 43 discovery control 必须为 0x08（直接用 bootfile），
		// 不能回到 0x03（禁用广播/多播发现却无 subopt 8 列表 → PXE-E77）。
		if !bytes.Equal(opts[optVendorPXE], []byte{6, 1, 8, 255}) {
			t.Fatalf("proxy Option 43 = %v，期望 [6 1 8 255]", opts[optVendorPXE])
		}
		if _, ok := opts[optGUID]; !ok {
			t.Fatal("缺 Option 97 GUID 回显")
		}
		if _, leaked := opts[51]; leaked {
			t.Fatal("proxy reply 不得含 Option 51 lease")
		}
		if _, leaked := opts[optSubnetMask]; leaked {
			t.Fatal("proxy reply 不得含 Option 1 subnet mask")
		}
	}
}

func decodeOptionMap(t *testing.T, b []byte) map[byte][]byte {
	t.Helper()
	out := make(map[byte][]byte)
	for i := 0; i < len(b); {
		code := b[i]
		i++
		if code == optEnd {
			break
		}
		if code == optPad {
			continue
		}
		if i >= len(b) {
			t.Fatal("选项缺长度字节")
		}
		n := int(b[i])
		i++
		if i+n > len(b) {
			t.Fatal("选项数据截断")
		}
		out[code] = append([]byte(nil), b[i:i+n]...)
		i += n
	}
	return out
}

func TestDHCP_ProxyBootfileByArch(t *testing.T) {
	cases := map[uint16]string{
		0x0000: "boot/undionly.kpxe",
		0x0007: "boot/snponly.efi",
		0x0009: "boot/snponly.efi",
		0x0010: "boot/snponly.efi",
		0x000B: "boot/ipxe-arm64.efi",
	}
	for arch, want := range cases {
		if got := proxyBootfile(arch); got != want {
			t.Fatalf("arch=%d 期望 %s 得到 %s", arch, want, got)
		}
	}
}

func TestDHCP_ServeMalformedSilentAndOffMode(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bind = "127.0.0.1"
	cfg.NextServer = "127.0.0.1"
	cfg.DHCPMode = "proxy"
	s := NewService(nil, nil, nil, nil, cfg)
	// fail-closed：本用例验证「合法报文能否产生 reply」，故先登记一条准入
	// （通用引导开关已下线，准入为空时一律不应答）。
	if err := s.SetBootTarget(BootTarget{
		MAC: "00:11:22:33:44:55", IP: "192.168.17.98",
		ChainName: "boot/001122334455.ipxe", OSType: "kylin", OSVersion: "v10",
	}); err != nil {
		t.Fatalf("SetBootTarget: %v", err)
	}
	pc := newMemPacketConn()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = s.serveDHCP(ctx, pc); close(done) }()

	// 畸形/超短报文静默丢弃 + 脱敏计数
	pc.feed([]byte{1, 2, 3})
	pc.feed(make([]byte, 10))
	pc.feed(buildTestDHCP(dhcpDiscover, 0, false)[:100])
	if !waitFor(2*time.Second, func() bool {
		return s.Diagnostics()[DiagDHCPMalformed] >= 3
	}) {
		t.Fatalf("畸形报文应累计脱敏计数，得到 %+v", s.Diagnostics())
	}
	if got := len(pc.sent()); got != 0 {
		t.Fatalf("畸形报文不得产生任何响应，实际 %d 条", got)
	}

	// 合法 PXE DISCOVER → 一条 proxy reply
	pc.feed(buildTestDHCP(dhcpDiscover, 0x0000, false))
	if !waitFor(2*time.Second, func() bool { return len(pc.sent()) == 1 }) {
		t.Fatalf("合法 DISCOVER 应产生 1 条 reply，实际 %d", len(pc.sent()))
	}
	if got := pc.sent()[0].data; len(got) < 240 || got[0] != opBootReply {
		t.Fatalf("reply 形态不符: %v", got)
	}

	cancel()
	_ = pc.Close()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("serveDHCP 未在 cancel 后退出")
	}

	// off 模式：不响应任何报文
	offCfg := cfg
	offCfg.DHCPMode = "off"
	s2 := NewService(nil, nil, nil, nil, offCfg)
	pc2 := newMemPacketConn()
	ctx2, cancel2 := context.WithCancel(context.Background())
	done2 := make(chan struct{})
	go func() { _ = s2.serveDHCP(ctx2, pc2); close(done2) }()
	// off 模式：不响应任何报文；B1/B3 下 off 不创建 DHCP 监听，此分支生产不可达，
	// 且不再累计 DiagDHCPDroppedOff（该计数在 off 下恒 0，由 DiagNotApplicable 标记）。
	pc2.feed(buildTestDHCP(dhcpDiscover, 0, false))
	if got := s2.Diagnostics()[DiagDHCPDroppedOff]; got != 0 {
		t.Fatalf("off 模式不得累计 DroppedOff 计数，得到 %d", got)
	}
	if len(pc2.sent()) != 0 {
		t.Fatal("off 模式不得响应任何 DHCP 报文")
	}
	cancel2()
	_ = pc2.Close()
	select {
	case <-done2:
	case <-time.After(2 * time.Second):
		t.Fatal("serveDHCP(off) 未退出")
	}
}

// TestDHCP_VendorPXEDiscoveryControl 防回归：proxy 与 standalone 两条应答路径
// 发出的 Option 43 必须逐字节一致为 {6,1,8,255}（PXE_DISCOVERY_CONTROL bit3 =
// 直接用已有 bootfile 下载），且绝不能回到 {6,1,3,255}（该值禁用广播/多播
// 发现却不提供 subopt 8 服务器列表，导致 Intel PXE ROM 报 PXE-E77）。
func TestDHCP_VendorPXEDiscoveryControl(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bind = "192.168.17.1"
	cfg.NextServer = ""
	cfg.DHCPMode = "standalone"
	cfg.HTTPPort = 8081
	req, err := ParseDHCP(buildTestDHCP(dhcpDiscover, 0x0007, false))
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{6, 1, 8, 255}
	legacy := []byte{6, 1, 3, 255}

	proxyReply, err := BuildProxyReply(req, cfg)
	if err != nil {
		t.Fatalf("BuildProxyReply 失败: %v", err)
	}
	proxyOpts := decodeOptionMap(t, proxyReply[240:])
	if !bytes.Equal(proxyOpts[optVendorPXE], want) {
		t.Fatalf("proxy Option 43 = %v，期望 %v", proxyOpts[optVendorPXE], want)
	}
	if bytes.Equal(proxyOpts[optVendorPXE], legacy) {
		t.Fatal("proxy Option 43 回到了会导致 PXE-E77 的 0x03")
	}

	s := NewService(nil, nil, nil, nil, cfg)
	if err := s.SetSingleTarget(TargetLease{IP: "192.168.17.10", Netmask: "255.255.255.0"}); err != nil {
		t.Fatal(err)
	}
	standaloneReply, err := s.buildStandaloneReply(req, cfg)
	if err != nil {
		t.Fatalf("buildStandaloneReply 失败: %v", err)
	}
	standaloneOpts := decodeOptionMap(t, standaloneReply[240:])
	if !bytes.Equal(standaloneOpts[optVendorPXE], want) {
		t.Fatalf("standalone Option 43 = %v，期望 %v", standaloneOpts[optVendorPXE], want)
	}
	if bytes.Equal(standaloneOpts[optVendorPXE], legacy) {
		t.Fatal("standalone Option 43 回到了会导致 PXE-E77 的 0x03")
	}
	if !bytes.Equal(proxyOpts[optVendorPXE], standaloneOpts[optVendorPXE]) {
		t.Fatalf("两处 Option 43 不一致: proxy=%v standalone=%v",
			proxyOpts[optVendorPXE], standaloneOpts[optVendorPXE])
	}
}
