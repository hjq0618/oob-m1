package pxe

// config.go —— pxe 专属配置（OOB_PXE_*），与 internal/config（主 Web）完全隔离。
//
// DEC-M4-02：主 Web 的 config.Addr / HostAllowlist / config.Load 零改动；
// 本文件独立解析 OOB_PXE_*，绝不 import internal/config，绝不触碰主监听。
// 进程级总闸 OOB_PXE_OPTIN 是「能否启用」，不是「自动启用」。

import (
	"encoding/base64"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// 环境变量名（前缀 OOB_PXE_* 与 M1 OOB_* 隔离）。
const (
	EnvOptIn       = "OOB_PXE_OPTIN"
	EnvBind        = "OOB_PXE_BIND"
	EnvDHCPPort    = "OOB_PXE_DHCP_PORT"
	EnvTFTPPort    = "OOB_PXE_TFTP_PORT"
	EnvHTTPPort    = "OOB_PXE_HTTP_PORT"
	EnvNFSPort     = "OOB_PXE_NFS_PORT"
	EnvDHCPMode    = "OOB_PXE_DHCP_MODE"
	EnvAssetDir    = "OOB_PXE_ASSET_DIR"
	EnvNextServer  = "OOB_PXE_NEXT_SERVER"
	EnvISOMaxBytes = "OOB_PXE_ISO_MAX_BYTES"
	EnvHMACKey     = "OOB_PXE_HMAC_KEY"
	EnvTaskTimeout = "OOB_PXE_TASK_TIMEOUT"
	// EnvSecureBootMode 是 Secure Boot 模式覆盖（历史上是硬编码字符串，此处收敛为常量）。
	EnvSecureBootMode = "OOB_PXE_SECURE_BOOT_MODE"
)

// ConfirmEnable 是 E-51 二次确认 POST 的固定值（== "1" 才执行 Enable）。
// standalone 模式的「额外高危冲突警示」由 web 层在同一确认片段中追加展示
// （BR-PXE-16），后端仍以本值作为唯一执行闸门，不新增可绕过入口。
const ConfirmEnable = "1"

const (
	// DHCP/TFTP 默认端口就是 PXE 固件唯一会用的标准 67/69：固件与多数 relay 不做端口协商，
	// 停在非标准端口的表现是「目标机像没通电、一直 Time out」，因此默认值直接取标准端口。
	defaultDHCPPort    = 67
	defaultTFTPPort    = 69
	defaultHTTPPort    = 8081
	defaultNFSPort     = 2049
	defaultAssetDir    = "./pxe-assets"
	defaultISOMaxBytes = int64(34359738368) // 32 GiB（openEuler 24.03 everything 实测 21.61 GiB）
	defaultTaskTimeout = 15 * time.Minute
	mainWebPort        = 8080
	defaultSecureBoot  = "disable_sb"
)

// PXEConfig 字段与 20_m4_architecture.md §8.1 config.go 行逐字一致。
// HMACKey 只作为「env 覆盖值」的临时载体：NewService 会把它移入 Service.hmacKey
// 并把本字段清空，随后 Config()/Console() 返回的副本恒为 nil（绝不外泄密钥）。
type PXEConfig struct {
	OptIn          bool
	Bind           string
	DHCPPort       int
	TFTPPort       int
	HTTPPort       int
	NFSPort        int
	DHCPMode       string
	AssetDir       string
	NextServer     string
	ISOMaxBytes    int64
	HMACKey        []byte
	TaskTimeout    time.Duration
	SecureBootMode string
	// PoolFrom / PoolTo 是 standalone 多目标装机的地址池边界（含端点）。
	// 留空时按 Bind 推导为同网段 .98–.127（见 EffectivePool），保证旧配置零回归。
	PoolFrom string
	PoolTo   string
}

// DefaultConfig 返回 fail-closed 默认值：OptIn=false、Bind 空、DHCP off、
// DHCP/TFTP 取标准 67/69、HTTP 8081、HMACKey nil（进程内随机）、TaskTimeout 15m。
func DefaultConfig() PXEConfig {
	return PXEConfig{
		OptIn:          false,
		Bind:           "",
		DHCPPort:       defaultDHCPPort,
		TFTPPort:       defaultTFTPPort,
		HTTPPort:       defaultHTTPPort,
		NFSPort:        defaultNFSPort,
		DHCPMode:       "off",
		AssetDir:       defaultAssetDir,
		NextServer:     "",
		ISOMaxBytes:    defaultISOMaxBytes,
		HMACKey:        nil,
		TaskTimeout:    defaultTaskTimeout,
		SecureBootMode: defaultSecureBoot,
	}
}

// OptInFromEnv 读取进程级 env 总闸（启用时的权威判据，独立于可能被改写的 cfg）。
func OptInFromEnv() bool { return strings.TrimSpace(os.Getenv(EnvOptIn)) == "1" }

// LoadPXEConfig 独立解析 OOB_PXE_*。畸形可选值一律回退默认（宽松解析，
// 严格校验交给 Validate）；仅当显式提供了非法的 HMAC 密钥时返回 T-86。
// 返回的 cfg 始终是可用的完整配置（main.go 可忽略 err 而不产生零值配置）。
func LoadPXEConfig() (PXEConfig, error) {
	c := DefaultConfig()
	c.OptIn = OptInFromEnv()
	if v := strings.TrimSpace(os.Getenv(EnvBind)); v != "" {
		c.Bind = v
	}
	c.DHCPPort = envInt(EnvDHCPPort, c.DHCPPort)
	c.TFTPPort = envInt(EnvTFTPPort, c.TFTPPort)
	c.HTTPPort = envInt(EnvHTTPPort, c.HTTPPort)
	c.NFSPort = envInt(EnvNFSPort, c.NFSPort)
	if v := strings.TrimSpace(os.Getenv(EnvDHCPMode)); v != "" {
		c.DHCPMode = v
	}
	if v := strings.TrimSpace(os.Getenv(EnvAssetDir)); v != "" {
		c.AssetDir = v
	} else {
		c.AssetDir = resolveDefaultAssetDir()
	}
	if v := strings.TrimSpace(os.Getenv(EnvNextServer)); v != "" {
		c.NextServer = v
	}
	c.ISOMaxBytes = envInt64(EnvISOMaxBytes, c.ISOMaxBytes)
	// 地址池 env 覆盖（与页面字段同义；两端必须同时给，交由 Validate 判定）。
	if v := strings.TrimSpace(os.Getenv(EnvPoolFrom)); v != "" {
		c.PoolFrom = v
	}
	if v := strings.TrimSpace(os.Getenv(EnvPoolTo)); v != "" {
		c.PoolTo = v
	}
	if v := strings.TrimSpace(os.Getenv(EnvTaskTimeout)); v != "" {
		if d, err := time.ParseDuration(v); err == nil && d > 0 {
			c.TaskTimeout = d
		}
	}
	if v := strings.TrimSpace(os.Getenv(EnvSecureBootMode)); v != "" {
		c.SecureBootMode = v
	}

	var retErr error
	if v := strings.TrimSpace(os.Getenv(EnvHMACKey)); v != "" {
		key, err := base64.StdEncoding.DecodeString(v)
		if err != nil || len(key) != 32 {
			// 显式提供但非法：不回退随机密钥掩盖配置错误，返回 T-86。
			retErr = NewErr(CodeDistIntegrity)
		} else {
			c.HMACKey = key
		}
	}
	return c, retErr
}

// resolveDefaultAssetDir 在 OOB_PXE_ASSET_DIR 未设置时，基于可执行文件所在目录
// 自动探测 pxe-assets 资源根，免去手动配置。候选顺序（均相对 exe 目录）为
// ./pxe-assets、../pxe-assets、../../pxe-assets，覆盖「exe 在 backend/ 或 dist/、
// 资源在 project/pxe-assets」与「便携部署 exe 与 pxe-assets 同目录」两种常见布局。
// 全部不存在时落到 exe 同目录 ./pxe-assets（而不是 cwd 相对路径），避免双击运行时
// 资产被建到「文档」等无关目录。
func resolveDefaultAssetDir() string {
	if exe, err := os.Executable(); err == nil {
		exeDir := filepath.Dir(exe)
		for _, rel := range []string{
			"pxe-assets",
			filepath.Join("..", "pxe-assets"),
			filepath.Join("..", "..", "pxe-assets"),
		} {
			cand := filepath.Join(exeDir, rel)
			if info, e := os.Stat(cand); e == nil && info.IsDir() {
				return cand
			}
		}
		return filepath.Join(exeDir, "pxe-assets")
	}
	return defaultAssetDir
}

func envInt(name string, def int) int {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}

func envInt64(name string, def int64) int64 {
	v := strings.TrimSpace(os.Getenv(name))
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil {
		return def
	}
	return n
}

// Validate 执行 V-PXE-02/03/04 校验（失败 → T-85；端口占用/权限由 Start 判 T-71）。
// 关键：OOB_PXE_BIND 必须是 net.ParseIP 通过的单播 IP 字面量，直接拒绝
// 0.0.0.0 / :: / * / 空 / 域名 / localhost / 组播 / 主 Web 组合，不给通配逃逸口。
func (c PXEConfig) Validate() error {
	ip := net.ParseIP(c.Bind)
	if ip == nil {
		// 空 / 域名 / localhost / "*" / 含端口串 一律在此拒绝
		return NewErr(CodeConfig)
	}
	if ip.IsUnspecified() || ip.IsMulticast() {
		return NewErr(CodeConfig)
	}
	// 拒绝等于主 Web 绑定 127.0.0.1:8080 的组合，且 HTTP 端口恒不得为 8080。
	if c.HTTPPort == mainWebPort {
		return NewErr(CodeConfig)
	}
	if c.Bind == "127.0.0.1" && c.HTTPPort == mainWebPort {
		return NewErr(CodeConfig)
	}
	// portmapFixedPort 是 rpcbind/portmap 的固定端口：服务端在 TCP+UDP 111 上
	// 应答 GETPORT，而 NFS/MOUNT 共用 NFSPort，两者必须错开，否则监听直接失败。
	const portmapFixedPort = 111
	seen := map[int]bool{mainWebPort: true, portmapFixedPort: true}
	for _, p := range []int{c.DHCPPort, c.TFTPPort, c.HTTPPort, c.NFSPort} {
		if p < 1 || p > 65535 || seen[p] {
			return NewErr(CodeConfig)
		}
		seen[p] = true
	}
	switch c.DHCPMode {
	case "off", "proxy", "standalone":
	default:
		return NewErr(CodeConfig)
	}
	if c.NextServer != "" && net.ParseIP(c.NextServer) == nil {
		return NewErr(CodeConfig)
	}
	if c.ISOMaxBytes <= 0 || c.TaskTimeout <= 0 {
		return NewErr(CodeConfig)
	}
	switch c.SecureBootMode {
	case "disable_sb", "signed_shim", "":
	default:
		return NewErr(CodeConfig)
	}
	if strings.TrimSpace(c.AssetDir) == "" {
		return NewErr(CodeConfig)
	}
	// 地址池：两端必须同时给或同时留空；给了就必须是同 /24 内的合法区间，
	// 且不得包含服务机自身地址（否则 standalone 会和自己抢同一个 IP）。
	from := strings.TrimSpace(c.PoolFrom)
	to := strings.TrimSpace(c.PoolTo)
	if (from == "") != (to == "") {
		return NewErr(CodeConfig)
	}
	if from != "" {
		f, okF := ipv4ToU32(from)
		t, okT := ipv4ToU32(to)
		if !okF || !okT || f > t {
			return NewErr(CodeConfig)
		}
		if t-f+1 > maxPoolSize {
			return NewErr(CodeConfig)
		}
		if f>>8 != t>>8 || f>>8 != ipv4U24(c.Bind) {
			return NewErr(CodeConfig) // 必须同 /24
		}
		if b, ok := ipv4ToU32(c.Bind); ok && b >= f && b <= t {
			return NewErr(CodeConfig)
		}
	}
	return nil
}

// ApplyDefaultLowPorts 保留为兼容入口，不再改写任何端口。
//
// 历史背景：默认端口原为内置高位 6767/6969，而 PXE 固件只往 67/69 发且无端口协商，
// 于是曾在这里把「仍是内置高位的默认值」下移到 67/69。默认值改为标准 67/69 后，
// 「页面显示 67/69、实际监听 6767/6969」的分叉从根上消失；显式自定义端口一律尊重，
// 因此本函数现在只作为既有调用方（配置保存 / 服务启用 / ③ 备料）的稳定入口存在。
func ApplyDefaultLowPorts(cfg *PXEConfig) {
	_ = cfg
}

// ApplyStandaloneDefaultPorts 保留旧名（既有调用方与单测按此名断言），语义同
// ApplyDefaultLowPorts：默认端口已是 67/69，不再需要下移。
func ApplyStandaloneDefaultPorts(cfg *PXEConfig) { ApplyDefaultLowPorts(cfg) }

// EffectiveNextServer 返回实际下发的 Option 66 地址（未配置时取 Bind）。
func (c PXEConfig) EffectiveNextServer() string {
	if c.NextServer != "" {
		return c.NextServer
	}
	return c.Bind
}

// Scrubbed 返回可安全外显的副本：HMACKey 恒置 nil（密钥只存 Service.hmacKey）。
func (c PXEConfig) Scrubbed() PXEConfig {
	out := c
	out.HMACKey = nil
	return out
}
