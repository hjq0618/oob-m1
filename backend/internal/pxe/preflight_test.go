package pxe

// preflight_test.go —— T2 引导链预检自测：
//   - next_server 为空且 bind=0.0.0.0 → PrepareInstall 返回 T-87（清晰错误，非静默 T-85）；
//   - Preflight 汇总 GPL / next_server / dhcp_self_test，离线 DHCP 自检对 BIOS+UEFI 都通过；
//   - DHCP 自检合成请求含 Option 60=PXEClient / Option 93 架构。

import "testing"

func TestPrepareInstall_WildcardBindWithoutNextServer_ReturnsT87(t *testing.T) {
	s, _, m := newInstallService(t)
	// bind=0.0.0.0，未显式配置 next_server（in.NextServer 为空）。
	s.mu.Lock()
	s.cfg.Bind = "0.0.0.0"
	s.cfg.NextServer = ""
	s.mu.Unlock()
	in := defaultInstallInput()
	in.NextServer = "" // 触发回退到 bind=0.0.0.0
	_, err := s.PrepareInstall(in)
	if AsCode(err) != CodeNextServer {
		t.Fatalf("bind=0.0.0.0 且无 next_server 应返回 T-87，得到 %v（code=%s）", err, AsCode(err))
	}
	// 显式配置 next_server 时不应被 T-87 拦截。
	in.NextServer = "192.168.10.5"
	// 补齐最小产物，避免其它错误掩盖「T-87 已消除」的判定。
	putArtifact(t, s.cfg.AssetDir, m, "boot/undionly.kpxe", "gpl_binary", []byte("loader"), true)
	_, err2 := s.PrepareInstall(in)
	if AsCode(err2) == CodeNextServer {
		t.Fatalf("显式 next_server 仍返回 T-87，错误: %v", err2)
	}
}

func TestPreflight_AllReady(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("bios-loader"), true)
	putArtifact(t, dir, m, "boot/ipxe.efi", "gpl_binary", []byte("uefi-loader"), true)
	r := s.Preflight()
	if !r.GPL {
		t.Fatalf("GPL 两项就位应为 true，messages=%v", r.Messages)
	}
	if !r.NextServer {
		t.Fatalf("next_server=127.0.0.1 应为 true，messages=%v", r.Messages)
	}
	if !r.DHCPSelfTest {
		t.Fatalf("离线 DHCP 自检应通过，messages=%v", r.Messages)
	}
	if r.DHCPMode == "" {
		t.Fatal("dhcp_mode 不应为空")
	}
}

func TestPreflight_MissingGPLAndWildcardBind(t *testing.T) {
	s, _, _ := newInstallService(t)
	s.mu.Lock()
	s.cfg.Bind = "0.0.0.0"
	s.cfg.NextServer = ""
	s.mu.Unlock()
	r := s.Preflight()
	if r.GPL {
		t.Fatal("缺 GPL 时 gpl 应为 false")
	}
	if r.NextServer {
		t.Fatal("bind=0.0.0.0 且无 next_server 时 next_server 应为 false")
	}
	if len(r.Messages) == 0 {
		t.Fatal("失败态必须给出可读 messages")
	}
}

func TestDHCPSelfTest_SynthesizedRequestHasPXEOptions(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bind = "10.0.0.5"
	cfg.NextServer = "10.0.0.5"
	s := NewService(nil, nil, nil, nil, cfg)
	ok, msgs := s.dhcpSelfTest(cfg)
	if !ok {
		t.Fatalf("有效配置下 DHCP 自检应通过，msgs=%v", msgs)
	}
	// 非法 next_server 时自检必须失败。
	bad := cfg
	bad.NextServer = "0.0.0.0"
	bad.Bind = "0.0.0.0"
	ok2, _ := s.dhcpSelfTest(bad)
	if ok2 {
		t.Fatal("next_server=0.0.0.0 时 DHCP 自检不应通过")
	}
}
