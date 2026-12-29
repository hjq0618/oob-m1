package pxe

// config_persist_test.go —— 数据面配置落盘与环境适配的回归测试（P9 · GEN-PERSIST）。
//
// 覆盖：
//  1) 保存后重启（新 Service 指向同一库）配置仍在；
//  2) env 显式给出的字段优先于盘值；
//  3) 换机器/网段后 bind 不在本机 → bind 与地址池一并丢弃并留痕；
//  4) 文件损坏 → 改名为 .bad、回落默认；
//  5) OOB_PXE_CONFIG_PERSIST=0 时完全不落盘；
//  6) asset_dir 指向不存在的目录 → 丢弃该字段。

import (
	"database/sql"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"oob-m1/internal/store"
)

// newPersistDBAt 在指定路径建库（配置文件与库同目录，便于断言落盘结果）。
func newPersistDBAt(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := store.Open(path)
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if err := store.Migrate(db); err != nil {
		t.Fatalf("store.Migrate: %v", err)
	}
	return db
}

// localTestIP 取本机第一个非回环 IPv4，用于「bind 合法」用例；没有则跳过。
func localTestIP(t *testing.T) string {
	t.Helper()
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Skipf("InterfaceAddrs: %v", err)
	}
	for _, a := range addrs {
		if ipnet, ok := a.(*net.IPNet); ok {
			if v4 := ipnet.IP.To4(); v4 != nil && !v4.IsLoopback() && !v4.IsLinkLocalUnicast() {
				return v4.String()
			}
		}
	}
	t.Skip("no local IPv4 available")
	return ""
}

// writeRawConfig 手写一份配置文件到与库同目录（模拟另一台机器留下的盘值）。
func writeRawConfig(t *testing.T, dbPath string, f pxeConfigFile) {
	t.Helper()
	data, err := json.Marshal(f)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(dbPath), pxeConfigFileName), data, 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
}

func TestConfigPersist_SurvivesRestart(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "oob-m1.db")
	db := newPersistDBAt(t, dbPath)
	ip := localTestIP(t)

	base := DefaultConfig()
	base.Bind = ip
	base.DHCPMode = "standalone"
	base.PoolFrom = "192.168.17.96"
	base.PoolTo = "192.168.17.122"
	s1 := NewService(db, nil, nil, nil, base)
	if err := s1.SaveConfig(PXEConfig{
		Bind: ip, DHCPPort: 67, TFTPPort: 69, HTTPPort: 8081, NFSPort: 2049,
		DHCPMode: "standalone", AssetDir: base.AssetDir, NextServer: ip,
		ISOMaxBytes: defaultISOMaxBytes, TaskTimeout: 22 * time.Minute,
		SecureBootMode: "signed_shim", PoolFrom: base.PoolFrom, PoolTo: base.PoolTo,
	}); err != nil {
		t.Fatalf("SaveConfig: %v", err)
	}

	s2 := NewService(db, nil, nil, nil, DefaultConfig())
	got, _ := s2.Config()
	if got.DHCPMode != "standalone" {
		t.Fatalf("dhcp_mode should survive restart, got %q (note %q)", got.DHCPMode, ConfigSourceNote())
	}
	if got.PoolFrom != base.PoolFrom || got.PoolTo != base.PoolTo {
		t.Fatalf("pool should survive restart, got %q-%q", got.PoolFrom, got.PoolTo)
	}
	if got.TaskTimeout != 22*time.Minute {
		t.Fatalf("task_timeout should survive restart, got %v", got.TaskTimeout)
	}
	if got.SecureBootMode != "signed_shim" {
		t.Fatalf("secure_boot_mode should survive restart, got %q", got.SecureBootMode)
	}
}

func TestConfigPersist_EnvWins(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "oob-m1.db")
	db := newPersistDBAt(t, dbPath)
	ip := localTestIP(t)
	writeRawConfig(t, dbPath, pxeConfigFile{
		Version: pxeConfigVersion, Bind: ip, DHCPMode: "standalone",
		DHCPPort: 67, TFTPPort: 69, HTTPPort: 8081, NFSPort: 2049,
		TaskTimeout: "30m0s", SecureBootMode: "disable_sb",
	})

	c := DefaultConfig()
	c.Bind = ip
	c.TaskTimeout = 30 * time.Minute
	t.Setenv(EnvDHCPMode, "proxy")
	s := NewService(db, nil, nil, nil, c)
	got, _ := s.Config()
	if got.DHCPMode != "proxy" {
		t.Fatalf("env dhcp_mode must win over disk, got %q", got.DHCPMode)
	}
}

func TestConfigPersist_BindNotLocalDropped(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "oob-m1.db")
	db := newPersistDBAt(t, dbPath)
	writeRawConfig(t, dbPath, pxeConfigFile{
		Version: pxeConfigVersion, Bind: "192.0.2.77", // TEST-NET-1，绝不可能是本机地址
		DHCPMode: "standalone", PoolFrom: "192.0.2.98", PoolTo: "192.0.2.127",
		DHCPPort: 67, TFTPPort: 69, HTTPPort: 8081, NFSPort: 2049,
		TaskTimeout: "22m0s", SecureBootMode: "disable_sb",
	})
	s := NewService(db, nil, nil, nil, DefaultConfig())
	got, _ := s.Config()
	if got.Bind != "" {
		t.Fatalf("non-local bind must be dropped, got %q", got.Bind)
	}
	if got.PoolFrom != "" || got.PoolTo != "" {
		t.Fatalf("pool must be dropped together with bind, got %q-%q", got.PoolFrom, got.PoolTo)
	}
	if !strings.Contains(ConfigSourceNote(), "bind") {
		t.Fatalf("note should mention dropped bind, got %q", ConfigSourceNote())
	}
	// 其余与网卡无关的字段仍应生效。
	if got.DHCPMode != "standalone" || got.TaskTimeout != 22*time.Minute {
		t.Fatalf("unrelated fields should still apply, got mode=%q timeout=%v", got.DHCPMode, got.TaskTimeout)
	}
}

func TestConfigPersist_CorruptFileFallsBack(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "oob-m1.db")
	db := newPersistDBAt(t, dbPath)
	cfgPath := filepath.Join(filepath.Dir(dbPath), pxeConfigFileName)
	if err := os.WriteFile(cfgPath, []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt: %v", err)
	}
	s := NewService(db, nil, nil, nil, DefaultConfig())
	got, _ := s.Config()
	if got.DHCPMode != "off" || got.TaskTimeout != defaultTaskTimeout {
		t.Fatalf("corrupt file must fall back to defaults, got %+v", got)
	}
	if _, err := os.Stat(cfgPath + ".bad"); err != nil {
		t.Fatalf("corrupt file should be renamed to .bad: %v", err)
	}
	if !strings.Contains(ConfigSourceNote(), "损坏") {
		t.Fatalf("note should mention corruption, got %q", ConfigSourceNote())
	}
}

func TestConfigPersist_DisabledByEnv(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "oob-m1.db")
	db := newPersistDBAt(t, dbPath)
	t.Setenv(EnvConfigPersist, "0")
	s := NewService(db, nil, nil, nil, DefaultConfig())
	_ = s.SaveConfig(DefaultConfig())
	if _, err := os.Stat(filepath.Join(filepath.Dir(dbPath), pxeConfigFileName)); !os.IsNotExist(err) {
		t.Fatalf("persist=0 must not create config file, err=%v", err)
	}
}

func TestConfigPersist_AssetDirMissingDropped(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "oob-m1.db")
	db := newPersistDBAt(t, dbPath)
	ip := localTestIP(t)
	writeRawConfig(t, dbPath, pxeConfigFile{
		Version: pxeConfigVersion, Bind: ip, DHCPMode: "proxy",
		DHCPPort: 67, TFTPPort: 69, HTTPPort: 8081, NFSPort: 2049,
		TaskTimeout: "15m0s", SecureBootMode: "disable_sb",
		AssetDir: filepath.Join(t.TempDir(), "gone-assets"),
	})
	base := DefaultConfig()
	base.Bind = ip
	s := NewService(db, nil, nil, nil, base)
	got, _ := s.Config()
	if got.AssetDir == "" || strings.Contains(got.AssetDir, "gone-assets") {
		t.Fatalf("missing asset_dir must fall back, got %q", got.AssetDir)
	}
	if !strings.Contains(ConfigSourceNote(), "asset_dir") {
		t.Fatalf("note should mention dropped asset_dir, got %q", ConfigSourceNote())
	}
}
