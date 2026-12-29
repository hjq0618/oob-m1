package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHostAllowed_ExactMatchOnly(t *testing.T) {
	valid := []string{"127.0.0.1:8080"}
	for _, h := range valid {
		if !HostAllowed(h) {
			t.Fatalf("合法 Host %q 应通过", h)
		}
	}
	invalid := []string{
		"", "localhost:8080", "127.0.0.1", "127.0.0.1:8081",
		"evil.com", "evil.127.0.0.1:8080", "127.0.0.1:8080.evil.com",
		"127.0.0.1:8080 ", " 127.0.0.1:8080", "127.0.0.1:8080:9",
	}
	for _, h := range invalid {
		if HostAllowed(h) {
			t.Fatalf("非法 Host %q 不应通过（精确匹配，禁通配/后缀/模糊）", h)
		}
	}
}

func TestLoad_FrozenAddrCannotBeOverridden(t *testing.T) {
	t.Setenv(EnvAddr, "0.0.0.0:9000")
	t.Setenv(EnvDBPath, t.TempDir()+"/custom.db")
	cfg, err := Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Addr != Addr {
		t.Fatalf("OOB_ADDR 不得覆盖冻结地址，得到 %q", cfg.Addr)
	}
	if len(cfg.Warnings) == 0 {
		t.Fatal("应记录冻结项告警")
	}
	for _, w := range cfg.Warnings {
		if strings.Contains(w, "0.0.0.0") {
			t.Fatal("告警不得回显环境配置值")
		}
	}
}

func TestLoad_DBPathOverrideAndDefault(t *testing.T) {
	t.Setenv(EnvAddr, "")
	want := t.TempDir() + "/override.db"
	t.Setenv(EnvDBPath, want)
	cfg, err := Load(false)
	if err != nil {
		t.Fatal(err)
	}
	abs, _ := filepath.Abs(want)
	if cfg.DBPath != abs {
		t.Fatalf("DB 路径覆盖失效: got %q want %q", cfg.DBPath, abs)
	}

	os.Unsetenv(EnvDBPath)
	cfg2, err := Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(cfg2.DBPath) != DefaultDBName {
		t.Fatalf("默认 DB 名应为 %q，得到 %q", DefaultDBName, cfg2.DBPath)
	}
	if !filepath.IsAbs(cfg2.DBPath) {
		t.Fatal("默认 DB 路径应为绝对路径")
	}
}

func TestLoad_EphemeralFlag(t *testing.T) {
	t.Setenv(EnvAllowEphemeral, "1")
	cfg, err := Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if !cfg.AllowEphemeral {
		t.Fatal("OOB_ALLOW_EPHEMERAL_KEY=1 应开启开发态开关")
	}
	t.Setenv(EnvAllowEphemeral, "0")
	cfg2, err := Load(false)
	if err != nil {
		t.Fatal(err)
	}
	if cfg2.AllowEphemeral {
		t.Fatal("仅精确值 1 才允许开启")
	}
}
