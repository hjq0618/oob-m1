package main

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"

	"oob-m1/internal/config"
	"oob-m1/internal/cred"
	"oob-m1/internal/store"
)

// TestMain 把「自动密钥文件」兜底隔离到不可创建的路径。
// cred.loadOrCreateKeyFile 是"双击即用"的运行期兜底：若不在单测里隔离，
// 「无主密钥必须 fail-closed(T-20)」会被自动生成 oob-m1.key 兜底成启动成功，
// 从而把真实的 T-20 行为掩盖掉。
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "oob-m1-keyfile-isolation-")
	if err == nil {
		_ = os.Setenv(config.EnvKeyFile, filepath.Join(dir, "no-such-dir", "oob-m1.key"))
	}
	code := m.Run()
	if err == nil {
		_ = os.RemoveAll(dir)
	}
	os.Exit(code)
}

func fixedKey(t *testing.T, seed byte) string {
	t.Helper()
	raw := make([]byte, 32)
	for i := range raw {
		raw[i] = seed + byte(i)
	}
	return base64.StdEncoding.EncodeToString(raw)
}

func TestStartup_FailClosedWithoutMasterKey(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/no-key.db"
	t.Setenv(config.EnvDBPath, path)
	t.Setenv(config.EnvMasterKey, "")
	t.Setenv(config.EnvAllowEphemeral, "")
	cfg, err := config.Load(true)
	if err != nil {
		t.Fatal(err)
	}
	_, tcode, err := startup(cfg)
	if err == nil || tcode != "T-20" {
		t.Fatalf("无主密钥必须 fail-closed 并返回 T-20，得到 tcode=%q err=%v", tcode, err)
	}
	if _, statErr := os.Stat(path); statErr == nil {
		t.Fatal("fail-closed 时不应创建/打开数据库，更不应监听端口")
	}
}

// TestStartup_AutoKeyFileCreatedAndReused 正向锁定「双击即用」：
// 无 OOB_MASTER_KEY、无临时密钥时，首次启动自动生成 32B 密钥文件，
// 第二次启动复用同一文件（否则历史凭据会永久不可解密）。
func TestStartup_AutoKeyFileCreatedAndReused(t *testing.T) {
	dir := t.TempDir()
	keyPath := filepath.Join(dir, "oob-m1.key")
	t.Setenv(config.EnvMasterKey, "")
	t.Setenv(config.EnvAllowEphemeral, "")
	t.Setenv(config.EnvKeyFile, keyPath)

	for _, name := range []string{"first.db", "second.db"} {
		t.Setenv(config.EnvDBPath, filepath.Join(dir, name))
		cfg, err := config.Load(true)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.KeyFilePath != keyPath {
			t.Fatalf("OOB_KEY_FILE 应生效，得到 %q", cfg.KeyFilePath)
		}
		b, tcode, err := startup(cfg)
		if err != nil || tcode != "" || b == nil {
			t.Fatalf("自动密钥文件应让空库启动成功，得到 tcode=%q err=%v", tcode, err)
		}
		_ = b.db.Close()
	}

	raw, err := os.ReadFile(keyPath)
	if err != nil {
		t.Fatalf("首次运行应生成 oob-m1.key: %v", err)
	}
	decoded, derr := base64.StdEncoding.DecodeString(string(raw))
	if derr != nil || len(decoded) != 32 {
		t.Fatalf("密钥文件应是可解码的 32B Base64，derr=%v len=%d", derr, len(decoded))
	}
}

func TestStartup_RejectsMalformedMasterKey(t *testing.T) {
	t.Setenv(config.EnvDBPath, t.TempDir()+"/bad-key.db")
	t.Setenv(config.EnvAllowEphemeral, "")
	t.Setenv(config.EnvMasterKey, "not-valid-base64!!")
	cfg, _ := config.Load(true)
	_, tcode, err := startup(cfg)
	if err == nil || tcode != "T-20" {
		t.Fatalf("非法主密钥必须按 T-20 拒绝，得到 tcode=%q err=%v", tcode, err)
	}
}

func TestStartup_ValidKeyAndEphemeralOnEmptyDB(t *testing.T) {
	for _, tc := range []struct {
		name      string
		key       string
		ephemeral string
	}{
		{"固定主密钥", fixedKey(t, 1), ""},
		{"空库开发态临时密钥", "", "1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(config.EnvDBPath, t.TempDir()+"/ok.db")
			t.Setenv(config.EnvMasterKey, tc.key)
			t.Setenv(config.EnvAllowEphemeral, tc.ephemeral)
			cfg, err := config.Load(true)
			if err != nil {
				t.Fatal(err)
			}
			b, tcode, err := startup(cfg)
			if err != nil || tcode != "" || b == nil {
				t.Fatalf("空库应启动成功，得到 tcode=%q err=%v", tcode, err)
			}
			_ = b.db.Close()
		})
	}
}

func TestStartup_RejectsMismatchAndEphemeralWithHistoricalCiphertext(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/history.db"
	t.Setenv(config.EnvDBPath, path)
	t.Setenv(config.EnvMasterKey, fixedKey(t, 7))
	t.Setenv(config.EnvAllowEphemeral, "")

	// 构造一个含历史密文的库（只存密文，不存明文）。
	db, err := store.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Migrate(db); err != nil {
		t.Fatal(err)
	}
	cfg, _ := config.Load(true)
	mk, err := cred.LoadMasterKey(cfg)
	if err != nil {
		t.Fatal(err)
	}
	enc, err := cred.NewCipher(mk).Encrypt("historical-secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Insert(db, store.AssetWrite{
		Name: "历史资产", BMCIp: "192.0.2.9", Protocol: "IPMI",
		PasswordEnc: enc, SetPassword: true,
	}); err != nil {
		t.Fatal(err)
	}
	_ = db.Close()

	// ① 换成另一把主密钥 → 解密自检失败 → T-21。
	t.Setenv(config.EnvMasterKey, fixedKey(t, 99))
	t.Setenv(config.EnvAllowEphemeral, "")
	cfgA, _ := config.Load(true)
	_, tcode, err := startup(cfgA)
	if err == nil || tcode != "T-21" {
		t.Fatalf("主密钥不匹配必须 T-21 拒绝启动，得到 tcode=%q err=%v", tcode, err)
	}

	// ② 开发态临时密钥 + 历史密文 → 同样 T-21（否则历史密文永久不可解）。
	t.Setenv(config.EnvMasterKey, "")
	t.Setenv(config.EnvAllowEphemeral, "1")
	cfgB, _ := config.Load(true)
	_, tcode, err = startup(cfgB)
	if err == nil || tcode != "T-21" {
		t.Fatalf("临时密钥 + 历史密文必须 T-21 拒绝启动，得到 tcode=%q err=%v", tcode, err)
	}

	// ③ 自检绝不能删改任何密文：原主密钥仍能启动并解密。
	t.Setenv(config.EnvMasterKey, fixedKey(t, 7))
	t.Setenv(config.EnvAllowEphemeral, "")
	cfgC, _ := config.Load(true)
	b, tcode, err := startup(cfgC)
	if err != nil || tcode != "" {
		t.Fatalf("原主密钥应仍能启动（密文未被改动），得到 tcode=%q err=%v", tcode, err)
	}
	_ = b.db.Close()
}
