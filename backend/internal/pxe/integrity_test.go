package pxe

// integrity_test.go —— DEC-M4-05：HMAC-SHA256 生成/常量时间校验/密钥清零，
// 以及配置文件存在性 + SHA256 + HMAC 三校验（含清单结构合法性）。
// 全部离线：t.TempDir + 进程内存密钥，绝不落库、绝不复用主密钥。

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestIntegrity_SignVerifyConstantTime(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	s.mu.RLock()
	keyLen := len(s.hmacKey)
	s.mu.RUnlock()
	if keyLen != hmacKeyLen {
		t.Fatalf("构造期应生成 32B 随机密钥，得到 %d", keyLen)
	}
	msg := []byte("#!ipxe\nchain http://127.0.0.1/menu/x.ipxe.cfg\n")
	mac := s.sign(msg)
	if len(mac) != sha256.Size {
		t.Fatalf("HMAC 长度应为 32，得到 %d", len(mac))
	}
	if !s.verify(msg, mac) {
		t.Fatal("正确签名应通过 verify")
	}
	if !s.verifyHex(msg, hex.EncodeToString(mac)) {
		t.Fatal("verifyHex 应通过")
	}
	// 篡改消息 / 篡改签名 / 空签名 / 非法 hex 一律 false。
	tampered := append([]byte(nil), mac...)
	tampered[0] ^= 0x01
	if s.verify(msg, tampered) {
		t.Fatal("篡改签名不得通过")
	}
	if s.verify(append(msg, 'x'), mac) {
		t.Fatal("篡改消息不得通过")
	}
	if s.verify(msg, nil) || s.verifyHex(msg, "zz") || s.verifyHex(msg, "") {
		t.Fatal("空 / 非法签名不得通过")
	}
	if s.signHex(msg) != hex.EncodeToString(mac) {
		t.Fatal("signHex 与 sign 不一致")
	}
	// 与独立标准库 hmac 结果一致（密钥取自 Service 内部，进程内存）。
	s.mu.RLock()
	key := append([]byte(nil), s.hmacKey...)
	s.mu.RUnlock()
	if !verifyWithKey(key, msg, mac) {
		t.Fatal("verifyWithKey 应与 Service.verify 一致")
	}
}

func TestIntegrity_WipeKeyIsBytewiseAndIdempotent(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	s.mu.RLock()
	// 关键：持有「同一底层数组」的切片引用（而非副本），才能观察到逐字节清零。
	orig := s.hmacKey
	s.mu.RUnlock()
	msg := []byte("secret-artifact")
	mac := s.sign(msg)
	if !s.verify(msg, mac) {
		t.Fatal("清零前签名应有效")
	}
	s.wipeHMACKey()
	// ① 逐字节清零：原底层数组必须全 0（不是仅把切片置 nil）。
	if !bytes.Equal(orig, make([]byte, hmacKeyLen)) {
		t.Fatalf("Shutdown 后密钥未逐字节清零: %x", orig)
	}
	// ② 清零后不再能签名/验签。
	if len(s.sign(msg)) != 0 || s.signHex(msg) != "" || s.verify(msg, mac) {
		t.Fatal("密钥清零后 sign/verify 必须全部失效")
	}
	// ③ 幂等：重复清零不 panic。
	s.wipeHMACKey()
	s.wipeHMACKey()
	// ④ 重新启用（initHMACKey）会生成新密钥，且旧签名失效。
	if err := s.initHMACKey(); err != nil {
		t.Fatalf("重新初始化密钥失败: %v", err)
	}
	if len(s.sign(msg)) != sha256.Size {
		t.Fatal("重新初始化后应能签名")
	}
	if s.verify(msg, mac) {
		t.Fatal("新密钥不得使旧签名继续有效")
	}
}

func TestIntegrity_EnvKeyScrubbedFromConfig(t *testing.T) {
	t.Setenv(EnvOptIn, "")
	key := bytes.Repeat([]byte{0x5A}, 32)
	cfg := DefaultConfig()
	cfg.HMACKey = append([]byte(nil), key...)
	s := NewService(nil, nil, nil, nil, cfg)
	// cfg.HMACKey 是临时载体，构造后必须从 cfg 清空。
	s.mu.RLock()
	if len(s.cfg.HMACKey) != 0 {
		t.Fatal("构造后 cfg.HMACKey 必须清空")
	}
	stored := append([]byte(nil), s.hmacKey...)
	s.mu.RUnlock()
	if !bytes.Equal(stored, key) {
		t.Fatal("env 覆盖密钥应进入 Service.hmacKey")
	}
	// Config()/Console() 对外恒为 nil。
	c, err := s.Config()
	if err != nil || len(c.HMACKey) != 0 {
		t.Fatalf("Config() 泄漏密钥: len=%d err=%v", len(c.HMACKey), err)
	}
	cv, err := s.Console()
	if err != nil || len(cv.Config.HMACKey) != 0 {
		t.Fatalf("Console() 泄漏密钥: len=%d err=%v", len(cv.Config.HMACKey), err)
	}
	// 用该密钥对消息签名，验证确为同一密钥。
	msg := []byte("payload")
	m := hmac.New(sha256.New, key)
	_, _ = m.Write(msg)
	if !s.verify(msg, m.Sum(nil)) {
		t.Fatal("env 密钥签名不一致")
	}
}

func TestIntegrity_Sha256HelpersAndHexGuard(t *testing.T) {
	b := []byte("abc")
	if got := sha256Bytes(b); got != "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad" {
		t.Fatalf("sha256Bytes 不符: %s", got)
	}
	dir := t.TempDir()
	p := filepath.Join(dir, "f.bin")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := sha256File(p); err != nil || got != sha256Bytes(b) {
		t.Fatalf("sha256File 不符: %s %v", got, err)
	}
	if _, err := sha256File(filepath.Join(dir, "missing")); err == nil {
		t.Fatal("不存在文件应返回 error")
	}
	for _, s := range []string{"", "abc", strings.Repeat("0", 63), strings.Repeat("0", 65), strings.Repeat("g", 64)} {
		if isHex64(s) {
			t.Errorf("isHex64 误判 %q", s)
		}
	}
	if !isHex64(strings.Repeat("a", 64)) || !isHex64(strings.Repeat("F", 64)) {
		t.Fatal("合法 64hex 应通过")
	}
}
