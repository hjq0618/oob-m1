package pxe

// preflight.go —— T2 引导链预检（纯进程内、离线）。
//
// 汇总三项可观测事实，供 UI 在「一键装机」前自查：
//   - GPL：清单中 undionly.kpxe（BIOS）与 ipxe.efi（UEFI）是否真实落盘且 SHA 匹配；
//   - next_server：是否已配置为可用 IPv4（且非 0.0.0.0 通配地址）；
//   - dhcp_mode：当前 DHCP 模式串；
//   - dhcp_self_test：合成 Option 60=PXEClient / Option 93=BIOS+UEFI 的 DISCOVER，
//     调用本工具共用的 BuildProxyReply 应答构造逻辑，验证会回 bootfile + next-server。
//
// 全部只读，不绑定端口、不发网络包、不解密凭据、不回显 BMC 原文。
// 应答里 bootfile / next-server 均来自已校验配置，非用户输入直接拼接。

import (
	"bytes"
	"net"
	"strings"
)

// PreflightResult 是预检 JSON 载荷（web 层直接序列化）。
type PreflightResult struct {
	GPL          bool     `json:"gpl"`
	NextServer   bool     `json:"next_server"`
	DHCPMode     string   `json:"dhcp_mode"`
	DHCPSelfTest bool     `json:"dhcp_self_test"`
	Messages     []string `json:"messages"`
}

// Preflight 执行离线引导链预检；任何单项失败只体现在字段/消息里，不返回 error。
func (s *Service) Preflight() PreflightResult {
	cfg := s.snapshotConfig()
	mode := cfg.DHCPMode
	if mode == "" {
		mode = "off"
	}
	r := PreflightResult{DHCPMode: mode, Messages: make([]string, 0, 6)}

	// 1) next_server：EffectiveNextServer 为 IPv4 且非 0.0.0.0。
	next := net.ParseIP(cfg.EffectiveNextServer())
	v4 := next.To4()
	if v4 == nil || v4.Equal(net.IPv4zero) {
		r.Messages = append(r.Messages, "next_server 未配置或为 0.0.0.0：请显式填写可用的 IPv4 地址（bind 为 0.0.0.0 时无法推断）")
	} else {
		r.NextServer = true
	}

	// 2) GPL 引导器：BIOS 与 UEFI 两项都需真实落盘且 SHA 匹配。
	// UEFI x64 首选 snponly.efi（只封装固件 SNP 驱动），现场只备完整驱动版
	// ipxe.efi 时按 bootfileFor 既有口径回退；两者任一可用即视为 UEFI 引导器就位。
	m, merr := s.ensureManifest()
	biosOK, uefiOK, snpOK, ipxeOK := false, false, false, false
	if merr == nil {
		if it, ok := m.Lookup("boot/undionly.kpxe"); ok {
			biosOK = artifactUsable(it, cfg.AssetDir)
		}
		if it, ok := m.Lookup("boot/snponly.efi"); ok {
			snpOK = artifactUsable(it, cfg.AssetDir)
		}
		if it, ok := m.Lookup("boot/ipxe.efi"); ok {
			ipxeOK = artifactUsable(it, cfg.AssetDir)
		}
	}
	uefiOK = snpOK || ipxeOK
	r.GPL = biosOK && uefiOK
	if !biosOK {
		r.Messages = append(r.Messages, "缺少 BIOS 引导器 boot/undionly.kpxe（请先导入 GPL 引导镜像）")
	}
	if !uefiOK {
		r.Messages = append(r.Messages, "缺少 UEFI 引导器 boot/snponly.efi 与回退 boot/ipxe.efi（请先导入 GPL 引导镜像）")
	}

	// 3) DHCP 自检：合成带 Option 60/93 的 PXE DISCOVER，走共用应答构造逻辑。
	r.DHCPSelfTest, _ = s.dhcpSelfTest(cfg)
	if !r.DHCPSelfTest {
		r.Messages = append(r.Messages, "DHCP 自检未通过：请确认 next_server 有效且引导器就位（proxy 与 standalone 共用 bootfile/next-server 下发逻辑）")
	}
	if len(r.Messages) == 0 {
		r.Messages = append(r.Messages, "引导链预检通过：GPL 引导器、next_server 与 DHCP 下发逻辑就绪")
	}
	return r
}

// dhcpSelfTest 合成 BIOS(arch=0) 与 UEFI(arch=7) 两种 PXE DISCOVER，
// 用共用的 BuildProxyReply 构造应答并核对：应答类型 OFFER、siaddr=next-server、
// File 字段含非空 bootfile。proxy 与 standalone 共用 proxyBootfile/下一跳逻辑，
// 故此检查对两种模式同样有效（standalone 的完整租约分配需真机请求，不在此离线自检内）。
func (s *Service) dhcpSelfTest(cfg PXEConfig) (bool, []string) {
	msgs := make([]string, 0, 2)
	ok := true
	for _, tc := range []struct {
		name string
		arch uint16
	}{
		{"BIOS", 0x00},
		{"UEFI", 0x07},
	} {
		req := &DHCPMessage{
			Op: opBootRequest, HType: 1, HLen: 6, XID: 0x0A0B0C0D,
			Opt: []Option{
				{Code: optMsgType, Data: []byte{dhcpDiscover}},
				{Code: optClassID, Data: []byte("PXEClient")},
				{Code: optClientArch, Data: []byte{byte(tc.arch >> 8), byte(tc.arch)}},
			},
		}
		copy(req.CHAddr[:6], []byte{0x02, 0x00, 0x00, 0x00, 0x00, 0x01})
		if !req.IsPXEClient() {
			ok = false
			msgs = append(msgs, tc.name+"：Option 60 PXEClient 识别失败")
			continue
		}
		reply, err := BuildProxyReply(req, cfg)
		if err != nil || len(reply) < bootpFixedLen+4 {
			ok = false
			msgs = append(msgs, tc.name+"：DHCP 应答构造失败")
			continue
		}
		bootfile := strings.TrimRight(string(reply[108:236]), "\x00")
		next := net.ParseIP(cfg.EffectiveNextServer())
		var wantV4 net.IP
		if next != nil {
			wantV4 = next.To4()
		}
		// 0.0.0.0 是通配地址，BuildProxyReply 也能解析，但不可作为下发的 next-server。
		badNext := wantV4 == nil || wantV4.Equal(net.IPv4zero)
		if reply[0] != opBootReply || bootfile == "" || badNext || !bytes.Equal(reply[20:24], wantV4) {
			ok = false
			msgs = append(msgs, tc.name+"：DHCP 未回 bootfile 或 next-server")
		}
	}
	return ok, msgs
}
