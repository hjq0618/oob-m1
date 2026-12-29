package pxe

// config_persist.go —— 数据面配置落盘（pxe-config.json）与环境适配。
//
// 口径（P9 · GEN-PERSIST）：
//  1. 落盘位置与数据库同目录，文件名 pxe-config.json；原子写（tmp + rename），保留 .bak。
//  2. 优先级：env（部署方显式钉死） > 磁盘文件 > 内置默认。env 显式给出的字段一律不被盘值覆盖。
//  3. 盘值只是「建议值」：换机器 / 换网段 / 换目录后不合法的字段逐项丢弃并回默认，绝不因为
//     读盘把服务绑到不存在的地址上；被丢弃的字段写进启动日志与页面提示。
//  4. 只存配置，不存服务启停状态（OptIn / state）与密钥（HMACKey）——重启后仍需手工启用，
//     安全边界不变。
//  5. 逃生开关 OOB_PXE_CONFIG_PERSIST=0：完全不读不写，回到纯 env 行为。
//
// 因自举：文件不存在时立即把当前生效值写盘，避免「页面显示默认、盘上却没值」的歧义。

import (
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// EnvConfigPersist 是落盘总开关：显式 "0" 时既不读也不写配置文件。
	EnvConfigPersist = "OOB_PXE_CONFIG_PERSIST"
	// EnvPoolFrom / EnvPoolTo 是地址池的环境变量覆盖（与页面字段同义）。
	EnvPoolFrom = "OOB_PXE_POOL_FROM"
	EnvPoolTo   = "OOB_PXE_POOL_TO"

	pxeConfigFileName = "pxe-config.json"
	pxeConfigVersion  = 1
)

// pxeConfigFile 是落盘格式。字段名与页面表单同名，便于人工排查与手改。
type pxeConfigFile struct {
	Version        int    `json:"version"`
	Bind           string `json:"bind"`
	DHCPPort       int    `json:"dhcp_port"`
	TFTPPort       int    `json:"tftp_port"`
	HTTPPort       int    `json:"http_port"`
	NFSPort        int    `json:"nfs_port"`
	DHCPMode       string `json:"dhcp_mode"`
	AssetDir       string `json:"asset_dir"`
	NextServer     string `json:"next_server"`
	ISOMaxBytes    int64  `json:"iso_max_bytes"`
	TaskTimeout    string `json:"task_timeout"`
	SecureBootMode string `json:"secure_boot_mode"`
	PoolFrom       string `json:"pool_from"`
	PoolTo         string `json:"pool_to"`
}

func persistEnabled() bool {
	return strings.TrimSpace(os.Getenv(EnvConfigPersist)) != "0"
}

func envSet(name string) bool { return strings.TrimSpace(os.Getenv(name)) != "" }

// configFilePath 返回配置文件绝对路径（与主库同目录）。
// 内存库 / 取不到主库路径时不持久化（返回空串），保证单测与只读场景零副作用。
func configFilePath(db *sql.DB) string {
	if db == nil {
		return ""
	}
	var file string
	if err := db.QueryRow("select file from pragma_database_list where name='main'").Scan(&file); err != nil {
		return ""
	}
	file = strings.TrimSpace(file)
	if file == "" || file == ":memory:" || strings.HasPrefix(file, "file::memory:") {
		return ""
	}
	return filepath.Join(filepath.Dir(file), pxeConfigFileName)
}

// ---- 配置来源提示（进程级，页面与日志共用）----

var configSourceNote atomic.Value // string

// ConfigSourceNote 返回一行「配置来源 / 被忽略字段」提示（无内容时为空串）。
// 页面在数据面配置顶部展示，避免「重启后行为变了但没人知道为什么」。
func ConfigSourceNote() string {
	if v, ok := configSourceNote.Load().(string); ok {
		return v
	}
	return ""
}

func setConfigSourceNote(v string) { configSourceNote.Store(v) }

// ---- 本机地址探测（bind 合法性判定）----

var localIPCache struct {
	mu  sync.Mutex
	at  time.Time
	set map[string]bool
}

// isLocalIPv4 判断 ip 是否是本机现存网卡上的 IPv4 单播地址（5 秒缓存）。
// 判据只用「本机真实地址」：换机器 / 网卡改名 / 网段变了时，旧 bind 自然判假，
// 由调用方丢弃该项并回默认，不会把服务绑到不存在的地址上。
func isLocalIPv4(ip string) bool {
	ip = strings.TrimSpace(ip)
	if ip == "" {
		return false
	}
	localIPCache.mu.Lock()
	defer localIPCache.mu.Unlock()
	if time.Since(localIPCache.at) > 5*time.Second || localIPCache.set == nil {
		set := make(map[string]bool)
		if addrs, err := net.InterfaceAddrs(); err == nil {
			for _, a := range addrs {
				if ipnet, ok := a.(*net.IPNet); ok {
					if v4 := ipnet.IP.To4(); v4 != nil {
						set[v4.String()] = true
					}
				}
			}
		}
		localIPCache.set = set
		localIPCache.at = time.Now()
	}
	return localIPCache.set[ip]
}

// ---- 加载 / 合并 / 落盘 ----

// applyPersistedConfig 在构造期把磁盘配置合并进 s.cfg（env 优先，逐字段适配）。
// 任何异常都不阻断启动：最差情况是回落到 env/默认值并留下提示。
func (s *Service) applyPersistedConfig() {
	if !persistEnabled() {
		setConfigSourceNote("")
		return
	}
	path := configFilePath(s.db)
	if path == "" {
		return
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		s.savePersistedConfig()
		setConfigSourceNote("配置来源：默认值（已固化到 " + filepath.Base(path) + "）")
		slog.Info("pxe config init", "source", "default", "file", path)
		return
	}
	if err != nil {
		slog.Warn("pxe config read failed", "file", path, "err", err)
		return
	}
	var f pxeConfigFile
	if err := json.Unmarshal(data, &f); err != nil {
		bad := path + ".bad"
		_ = os.Rename(path, bad)
		s.savePersistedConfig()
		setConfigSourceNote("配置来源：默认值（原文件损坏，已改名为 " + filepath.Base(bad) + "）")
		slog.Warn("pxe config corrupt", "file", path, "err", err)
		return
	}

	// env 是最高优先级：显式给出的字段先压回 cfg，盘值一律不得覆盖。
	base := s.applyEnvOverrides()

	ignored := s.mergePersistedConfig(f)
	ignored = append(ignored, s.fixPortConflicts(base)...)
	// 整体兜底：bind 已选定（期望能启用）时跑完整校验，失败逐级降级；
	// bind 为空属「未启用态」，默认配置本身就不完整，不做整体回退。
	//
	// 降级顺序：地址池 → bind → 整份回默认。env 显式给出的字段始终优先，不会被盘值拖累。
	validate := func() error {
		if s.cfg.Bind == "" {
			return nil
		}
		return s.cfg.Validate()
	}
	if err := validate(); err != nil {
		if s.cfg.PoolFrom != "" || s.cfg.PoolTo != "" {
			s.cfg.PoolFrom, s.cfg.PoolTo = "", ""
			ignored = append(ignored, "地址池（整体校验不通过）")
		}
	}
	if err := validate(); err != nil && !envSet(EnvBind) {
		s.cfg.Bind = ""
		ignored = append(ignored, "bind（整体校验不通过）")
	}
	if err := validate(); err != nil {
		base.OptIn = s.cfg.OptIn
		s.cfg = base
		ignored = append(ignored, "整份配置（校验不通过，已回退默认）")
	}

	note := "配置来源：磁盘 " + filepath.Base(path)
	if len(ignored) > 0 {
		note += "；已忽略 " + strings.Join(ignored, "、")
	}
	setConfigSourceNote(note)
	if len(ignored) > 0 {
		slog.Warn("pxe config adapted", "file", path, "ignored", strings.Join(ignored, ","), "bind", s.cfg.Bind, "dhcp_mode", s.cfg.DHCPMode)
	} else {
		slog.Info("pxe config loaded", "source", "disk", "bind", s.cfg.Bind, "dhcp_mode", s.cfg.DHCPMode)
	}
	// 回写规范化后的生效值：被丢弃的字段从文件里清掉（自愈），下次启动不再重复告警。
	s.savePersistedConfig()
}

// mergePersistedConfig 逐字段把盘值合并进 s.cfg，返回被忽略项（人话）。
// 规则：env 显式给出的字段一律不动；盘值在当前环境下不合法就丢弃并记录。
func (s *Service) mergePersistedConfig(f pxeConfigFile) []string {
	var ignored []string

	if !envSet(EnvBind) {
		if b := strings.TrimSpace(f.Bind); b != "" {
			if isLocalIPv4(b) {
				s.cfg.Bind = b
			} else {
				ignored = append(ignored, "bind（不在本机网卡）")
			}
		}
	}
	// 地址池挂在 bind 的 /24 上：bind 不可用（env 未给且盘值被丢/为空）时池一并作废。
	if !envSet(EnvPoolFrom) && !envSet(EnvPoolTo) && s.cfg.Bind != "" {
		from := strings.TrimSpace(f.PoolFrom)
		to := strings.TrimSpace(f.PoolTo)
		if from != "" || to != "" {
			if sameSlash24(from, to) && sameSlash24(from, s.cfg.Bind) && poolExcludesSelf(from, to, s.cfg.Bind) {
				s.cfg.PoolFrom, s.cfg.PoolTo = from, to
			} else {
				ignored = append(ignored, "地址池（与 bind 不同网段或区间非法）")
			}
		}
	}

	if !envSet(EnvDHCPMode) {
		switch m := strings.TrimSpace(f.DHCPMode); m {
		case "off", "proxy", "standalone":
			s.cfg.DHCPMode = m
		case "":
		default:
			ignored = append(ignored, "dhcp_mode（取值非法）")
		}
	}
	if !envSet(EnvDHCPPort) && f.DHCPPort > 0 {
		s.cfg.DHCPPort = f.DHCPPort
	}
	if !envSet(EnvTFTPPort) && f.TFTPPort > 0 {
		s.cfg.TFTPPort = f.TFTPPort
	}
	if !envSet(EnvHTTPPort) && f.HTTPPort > 0 {
		s.cfg.HTTPPort = f.HTTPPort
	}
	if !envSet(EnvNFSPort) && f.NFSPort > 0 {
		s.cfg.NFSPort = f.NFSPort
	}
	if !envSet(EnvNextServer) {
		if v := strings.TrimSpace(f.NextServer); v != "" {
			if net.ParseIP(v) != nil {
				s.cfg.NextServer = v
			} else {
				ignored = append(ignored, "next_server（非法 IP）")
			}
		}
	}
	if !envSet(EnvISOMaxBytes) && f.ISOMaxBytes > 0 {
		s.cfg.ISOMaxBytes = f.ISOMaxBytes
	}
	if !envSet(EnvTaskTimeout) {
		if v := strings.TrimSpace(f.TaskTimeout); v != "" {
			if d, err := time.ParseDuration(v); err == nil && d > 0 {
				s.cfg.TaskTimeout = d
			} else {
				ignored = append(ignored, "task_timeout（无法解析）")
			}
		}
	}
	if !envSet(EnvSecureBootMode) {
		switch m := strings.TrimSpace(f.SecureBootMode); m {
		case "disable_sb", "signed_shim", "":
			if m != "" {
				s.cfg.SecureBootMode = m
			}
		default:
			ignored = append(ignored, "secure_boot_mode（取值非法）")
		}
	}
	if !envSet(EnvAssetDir) {
		if v := strings.TrimSpace(f.AssetDir); v != "" {
			if info, err := os.Stat(v); err == nil && info.IsDir() {
				s.cfg.AssetDir = v
			} else {
				ignored = append(ignored, "asset_dir（目录不存在）")
			}
		}
	}
	return ignored
}

// savePersistedConfig 把当前生效值写盘（尽力而为：失败只告警，不影响本进程已生效的配置）。
func (s *Service) savePersistedConfig() {
	if !persistEnabled() {
		return
	}
	path := configFilePath(s.db)
	if path == "" {
		return
	}
	s.mu.RLock()
	cfg := s.cfg
	s.mu.RUnlock()
	if err := writePXEConfigFile(path, cfg); err != nil {
		slog.Warn("pxe config save failed", "file", path, "err", err)
	}
}

// writePXEConfigFile 原子写配置文件并保留一份 .bak。
func writePXEConfigFile(path string, cfg PXEConfig) error {
	f := pxeConfigFile{
		Version:        pxeConfigVersion,
		Bind:           cfg.Bind,
		DHCPPort:       cfg.DHCPPort,
		TFTPPort:       cfg.TFTPPort,
		HTTPPort:       cfg.HTTPPort,
		NFSPort:        cfg.NFSPort,
		DHCPMode:       cfg.DHCPMode,
		AssetDir:       cfg.AssetDir,
		NextServer:     cfg.NextServer,
		ISOMaxBytes:    cfg.ISOMaxBytes,
		TaskTimeout:    cfg.TaskTimeout.String(),
		SecureBootMode: cfg.SecureBootMode,
		PoolFrom:       cfg.PoolFrom,
		PoolTo:         cfg.PoolTo,
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o600); err != nil {
		return err
	}
	if _, err := os.Stat(path); err == nil {
		_ = os.WriteFile(path+".bak", data, 0o600)
	}
	return os.Rename(tmp, path)
}

// applyEnvOverrides 把「env 显式给出的字段」压回 s.cfg，并返回 env 基线。
// 这是「env 优先」的唯一实现点：盘值只能填 env 没管的字段，永远覆盖不掉 env。
func (s *Service) applyEnvOverrides() PXEConfig {
	base, err := LoadPXEConfig()
	if err != nil {
		base = DefaultConfig()
	}
	base.HMACKey = nil
	if envSet(EnvBind) {
		s.cfg.Bind = base.Bind
	}
	if envSet(EnvDHCPPort) {
		s.cfg.DHCPPort = base.DHCPPort
	}
	if envSet(EnvTFTPPort) {
		s.cfg.TFTPPort = base.TFTPPort
	}
	if envSet(EnvHTTPPort) {
		s.cfg.HTTPPort = base.HTTPPort
	}
	if envSet(EnvNFSPort) {
		s.cfg.NFSPort = base.NFSPort
	}
	if envSet(EnvDHCPMode) {
		s.cfg.DHCPMode = base.DHCPMode
	}
	if envSet(EnvAssetDir) {
		s.cfg.AssetDir = base.AssetDir
	}
	if envSet(EnvNextServer) {
		s.cfg.NextServer = base.NextServer
	}
	if envSet(EnvISOMaxBytes) {
		s.cfg.ISOMaxBytes = base.ISOMaxBytes
	}
	if envSet(EnvTaskTimeout) {
		s.cfg.TaskTimeout = base.TaskTimeout
	}
	if envSet(EnvSecureBootMode) {
		s.cfg.SecureBootMode = base.SecureBootMode
	}
	if envSet(EnvPoolFrom) {
		s.cfg.PoolFrom = base.PoolFrom
	}
	if envSet(EnvPoolTo) {
		s.cfg.PoolTo = base.PoolTo
	}
	return base
}

// fixPortConflicts 保证四个监听端口合法且互不相同（8080 属主 Web，禁止占用）。
// 冲突的字段回退成基线值（env/默认），返回被回退的字段名。
func (s *Service) fixPortConflicts(base PXEConfig) []string {
	fields := []struct {
		name string
		cur  *int
		def  int
	}{
		{"dhcp_port", &s.cfg.DHCPPort, base.DHCPPort},
		{"tftp_port", &s.cfg.TFTPPort, base.TFTPPort},
		{"http_port", &s.cfg.HTTPPort, base.HTTPPort},
		{"nfs_port", &s.cfg.NFSPort, base.NFSPort},
	}
	var ignored []string
	seen := map[int]string{mainWebPort: "主 Web"}
	for _, f := range fields {
		v := *f.cur
		ok := v >= 1 && v <= 65535 && v != mainWebPort
		if ok {
			if _, dup := seen[v]; dup {
				ok = false
			}
		}
		if !ok {
			*f.cur = f.def
			ignored = append(ignored, f.name+"（端口非法或冲突）")
			v = f.def
		}
		seen[v] = f.name
	}
	return ignored
}

// ---- 地址池小工具 ----

// sameSlash24 判断两个 IPv4 是否同 /24（任一非法返回 false）。
func sameSlash24(a, b string) bool {
	x, okA := ipv4ToU32(a)
	y, okB := ipv4ToU32(b)
	return okA && okB && x>>8 == y>>8
}

// poolExcludesSelf 判断 bind 是否落在池区间内（落在里面会与目标机抢同一地址）。
func poolExcludesSelf(from, to, self string) bool {
	f, okF := ipv4ToU32(from)
	t, okT := ipv4ToU32(to)
	b, okB := ipv4ToU32(self)
	if !okF || !okT || !okB {
		return false
	}
	return !(b >= f && b <= t)
}
