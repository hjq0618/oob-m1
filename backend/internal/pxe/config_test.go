package pxe

// config_test.go —— DEC-M4-02 配置校验 / 错误码归一（V-PXE-02/03/04 → T-85）。
// 重点：OOB_PXE_BIND 直接拒绝通配 / 域名 / 组播 / 主 Web 8080 端口，不给逃逸口。

import (
	"encoding/base64"
	"errors"
	"os"
	"testing"
)

func TestErrors_NewErrAsCode(t *testing.T) {
	if got := AsCode(NewErr(CodeConfig)); got != CodeConfig {
		t.Fatalf("AsCode(NewErr(T-85)) = %q", got)
	}
	if got := AsCode(errors.New("raw")); got != CodeGeneric {
		t.Fatalf("非 PXEError 应归一 T-22，得到 %q", got)
	}
	if got := AsCode(nil); got != CodeGeneric {
		t.Fatalf("nil 应归一 T-22，得到 %q", got)
	}
	if AsCode(errMalformedDHCP) != CodeGeneric {
		t.Fatal("内部哨兵错误不得泄漏为具体业务码")
	}
	// 12 个结果模型不得携带凭据字段（结构性静态约束，见 viewmodel.go 注释）。
	_ = ConsoleView{}
	_ = ServiceStatus{}
	_ = ResourceEntry{}
	_ = VerifyResult{}
	_ = TemplateEntry{}
	_ = RenderResult{}
	_ = ISOInput{}
	_ = ImportResult{}
	_ = ISOEntry{}
	_ = BootResult{}
	_ = TaskView{}
	_ = BootEvent{}
}

func TestConfig_DefaultIsFailClosed(t *testing.T) {
	c := DefaultConfig()
	if c.OptIn || c.Bind != "" || c.DHCPMode != "off" || c.HMACKey != nil {
		t.Fatalf("默认值必须 fail-closed: %+v", c.Scrubbed())
	}
	if c.DHCPPort != 67 || c.TFTPPort != 69 || c.HTTPPort != 8081 {
		t.Fatalf("默认端口应为 67/69/8081: %d/%d/%d", c.DHCPPort, c.TFTPPort, c.HTTPPort)
	}
	if c.ISOMaxBytes != 32*1024*1024*1024 || c.TaskTimeout <= 0 {
		t.Fatal("默认 ISO 上限(32GiB) / 任务超时不符")
	}
	// 默认 Bind 空 → Validate 必须拒绝（不允许通配启用）。
	if AsCode(c.Validate()) != CodeConfig {
		t.Fatal("默认配置（空 Bind）不得通过 Validate")
	}
}

func TestConfig_ValidateRejectsWildcardAndBadPorts(t *testing.T) {
	valid := func() PXEConfig {
		c := DefaultConfig()
		c.Bind = "192.168.10.5"
		return c
	}
	if err := valid().Validate(); err != nil {
		t.Fatalf("合法单播配置应通过: %v", err)
	}

	bad := map[string]func(*PXEConfig){
		"empty bind":       func(c *PXEConfig) { c.Bind = "" },
		"wildcard 0.0.0.0": func(c *PXEConfig) { c.Bind = "0.0.0.0" },
		"wildcard ::":      func(c *PXEConfig) { c.Bind = "::" },
		"star":             func(c *PXEConfig) { c.Bind = "*" },
		"domain":           func(c *PXEConfig) { c.Bind = "localhost" },
		"domain2":          func(c *PXEConfig) { c.Bind = "pxe.example.com" },
		"multicast":        func(c *PXEConfig) { c.Bind = "224.0.0.1" },
		"host:port":        func(c *PXEConfig) { c.Bind = "127.0.0.1:8081" },
		"http=8080":        func(c *PXEConfig) { c.HTTPPort = 8080 },
		"dup port":         func(c *PXEConfig) { c.TFTPPort = c.DHCPPort },
		"port 0":           func(c *PXEConfig) { c.DHCPPort = 0 },
		"port 70000":       func(c *PXEConfig) { c.HTTPPort = 70000 },
		"bad dhcp mode":    func(c *PXEConfig) { c.DHCPMode = "auto" },
		"next server name": func(c *PXEConfig) { c.NextServer = "tftp.example.com" },
		"iso max 0":        func(c *PXEConfig) { c.ISOMaxBytes = 0 },
		"task timeout 0":   func(c *PXEConfig) { c.TaskTimeout = 0 },
		"bad secure boot":  func(c *PXEConfig) { c.SecureBootMode = "evil" },
		"empty asset dir":  func(c *PXEConfig) { c.AssetDir = "  " },
	}
	for name, mutate := range bad {
		c := valid()
		mutate(&c)
		if got := AsCode(c.Validate()); got != CodeConfig {
			t.Errorf("%s: 期望 T-85，得到 %q", name, got)
		}
	}
	// 127.0.0.1 仅协议自测允许；但 HTTP=8080 仍恒拒绝。
	loop := valid()
	loop.Bind = "127.0.0.1"
	if err := loop.Validate(); err != nil {
		t.Fatalf("回环单播应被允许（仅自测）: %v", err)
	}
}

// NFS 端口必须纳入 Validate：NFSPort 既是 NFS/MOUNT 共用监听端口，又要与
// TCP+UDP 111 的 portmap 错开，撞上任何一个都会监听失败，而现场只看到
// 「NFS 起不来」。
func TestConfigValidateNFSPort(t *testing.T) {
	valid := func() PXEConfig {
		c := DefaultConfig()
		c.Bind = "192.168.10.5" // 默认 next_server 未定，必须补单播地址才合法
		return c
	}
	base := valid()
	if err := base.Validate(); err != nil {
		t.Fatalf("合法单播配置应通过: %v", err)
	}
	cases := []struct {
		name string
		port int
	}{
		{"撞 portmap 111", 111},
		{"撞 HTTP 端口", base.HTTPPort},
		{"撞 DHCP 端口", base.DHCPPort},
		{"撞 TFTP 端口", base.TFTPPort},
		{"0 端口", 0},
		{"越界", 70000},
	}
	for _, tc := range cases {
		c := valid()
		c.NFSPort = tc.port
		if err := c.Validate(); err == nil {
			t.Errorf("%s: NFSPort=%d 应被拒绝", tc.name, tc.port)
		}
	}
	// 默认 2049 不与任何端口冲突，必须放行（否则所有现场配置都起不来）
	if base.NFSPort != defaultNFSPort {
		t.Fatalf("默认 NFSPort 应为 %d，实际 %d", defaultNFSPort, base.NFSPort)
	}
}

func TestConfig_EffectiveNextServerAndScrubbed(t *testing.T) {
	c := DefaultConfig()
	c.Bind = "10.0.0.9"
	if got := c.EffectiveNextServer(); got != "10.0.0.9" {
		t.Fatalf("未配置 NextServer 应取 Bind，得到 %q", got)
	}
	c.NextServer = "10.0.0.10"
	if got := c.EffectiveNextServer(); got != "10.0.0.10" {
		t.Fatalf("显式 NextServer 应优先，得到 %q", got)
	}
	c.HMACKey = []byte("super-secret-key-material")
	if len(c.Scrubbed().HMACKey) != 0 {
		t.Fatal("Scrubbed() 必须清空 HMACKey")
	}
	if len(c.HMACKey) == 0 {
		t.Fatal("Scrubbed() 不得修改原配置（应返回副本）")
	}
}

func TestConfig_LoadPXEConfig(t *testing.T) {
	// 清空全部 OOB_PXE_* 环境变量，避免宿主环境污染。
	for _, k := range []string{
		EnvOptIn, EnvBind, EnvDHCPPort, EnvTFTPPort, EnvHTTPPort, EnvDHCPMode,
		EnvAssetDir, EnvNextServer, EnvISOMaxBytes, EnvHMACKey, EnvTaskTimeout,
		"OOB_PXE_SECURE_BOOT_MODE",
	} {
		t.Setenv(k, "")
	}
	t.Setenv(EnvOptIn, "1")
	t.Setenv(EnvBind, "10.1.2.3")
	t.Setenv(EnvDHCPPort, "6768")
	t.Setenv(EnvHTTPPort, "8082")
	t.Setenv(EnvDHCPMode, "proxy")
	t.Setenv(EnvNextServer, "10.1.2.4")
	t.Setenv(EnvTaskTimeout, "3m")
	if !OptInFromEnv() {
		t.Fatal("OOB_PXE_OPTIN=1 应使总闸为真")
	}
	c, err := LoadPXEConfig()
	if err != nil {
		t.Fatalf("LoadPXEConfig 失败: %v", err)
	}
	if c.Bind != "10.1.2.3" || c.DHCPPort != 6768 || c.HTTPPort != 8082 ||
		c.DHCPMode != "proxy" || c.NextServer != "10.1.2.4" || c.TaskTimeout.Minutes() != 3 {
		t.Fatalf("env 解析不符: %+v", c.Scrubbed())
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("解析出的配置应合法: %v", err)
	}

	// 显式提供非法 HMAC 密钥 → T-86，但仍返回完整可用配置。
	t.Setenv(EnvHMACKey, "!!!not-base64!!!")
	c2, err2 := LoadPXEConfig()
	if AsCode(err2) != CodeDistIntegrity {
		t.Fatalf("非法 HMAC 密钥应归一 T-86，得到 %q", AsCode(err2))
	}
	if c2.Bind == "" || c2.HTTPPort == 0 {
		t.Fatal("非法密钥时仍须返回完整配置，不能给零值")
	}
	// 合法 Base64(32B) → 无错，密钥作为临时载体进入 cfg。
	t.Setenv(EnvHMACKey, base64.StdEncoding.EncodeToString(make([]byte, 32)))
	c3, err3 := LoadPXEConfig()
	if err3 != nil || len(c3.HMACKey) != 32 {
		t.Fatalf("合法 32B 密钥应被接受: err=%v len=%d", err3, len(c3.HMACKey))
	}
}

func TestConfig_OptInEnvIsNotAutoEnable(t *testing.T) {
	// 类 §3.3：总闸只决定「能否启用」，NewService 构造后状态恒为「已停用」。
	t.Setenv(EnvOptIn, "1")
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	st, err := s.Status()
	if err != nil {
		t.Fatal(err)
	}
	if st.State != string(StateDisabled) || st.ListenerSummary != "未监听" {
		t.Fatalf("即使 opt-in=1，构造后仍须零监听 / 已停用: %+v", st)
	}
	if !st.OptIn {
		t.Fatal("Status 应如实回显 opt-in 总闸为真")
	}
	_ = os.Getenv(EnvOptIn) // 显式引用，确保 t.Setenv 语义清晰
}

// TestConfig_ApplyStandaloneDefaultPorts：默认端口已是标准 67/69，兼容入口不再改写端口；
// 显式自定义端口一律保留。三条 web 链路（配置保存 / 服务启用 / ③ 备料）共用此口径。
func TestConfig_ApplyStandaloneDefaultPorts(t *testing.T) {
	// ① standalone 默认端口即 67/69。
	c := DefaultConfig()
	c.DHCPMode = "standalone"
	ApplyStandaloneDefaultPorts(&c)
	if c.DHCPPort != 67 || c.TFTPPort != 69 {
		t.Fatalf("standalone 默认端口应保持 67/69，实际 %d/%d", c.DHCPPort, c.TFTPPort)
	}

	// ② proxy 默认端口同样 67/69（D3：PXE 固件只往 67/69 发，无端口协商）。
	p := DefaultConfig()
	p.DHCPMode = "proxy"
	ApplyStandaloneDefaultPorts(&p)
	if p.DHCPPort != 67 || p.TFTPPort != 69 {
		t.Fatalf("proxy 默认端口应保持 67/69，实际 %d/%d", p.DHCPPort, p.TFTPPort)
	}

	// ②b proxy 显式自定义端口不得被覆盖。
	px := DefaultConfig()
	px.DHCPMode = "proxy"
	px.DHCPPort = 6768
	ApplyStandaloneDefaultPorts(&px)
	if px.DHCPPort != 6768 {
		t.Fatalf("proxy 显式端口不得被覆盖，实际 %d", px.DHCPPort)
	}

	// ③ off 模式不动。
	o := DefaultConfig()
	ApplyStandaloneDefaultPorts(&o)
	if o.DHCPPort != defaultDHCPPort || o.TFTPPort != defaultTFTPPort {
		t.Fatalf("off 不得改动默认端口，实际 %d/%d", o.DHCPPort, o.TFTPPort)
	}

	// ④ standalone 显式自定义端口不得被覆盖。
	x := DefaultConfig()
	x.DHCPMode = "standalone"
	x.DHCPPort = 6768
	x.TFTPPort = 6970
	ApplyStandaloneDefaultPorts(&x)
	if x.DHCPPort != 6768 || x.TFTPPort != 6970 {
		t.Fatalf("显式自定义端口不得被覆盖，实际 %d/%d", x.DHCPPort, x.TFTPPort)
	}

	// ⑤ 混合：DHCP 保持默认 67、TFTP 已自定义 → 两者都按显式口径保留。
	m := DefaultConfig()
	m.DHCPMode = "standalone"
	m.TFTPPort = 6970
	ApplyStandaloneDefaultPorts(&m)
	if m.DHCPPort != 67 || m.TFTPPort != 6970 {
		t.Fatalf("混合自定义端口口径不符，实际 %d/%d", m.DHCPPort, m.TFTPPort)
	}

	// ⑥ nil 安全。
	ApplyStandaloneDefaultPorts(nil)
}
