package cred

import (
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
)

func testMasterKey(t *testing.T) *MasterKey {
	t.Helper()
	mk := &MasterKey{Source: SourceEnv}
	if _, err := rand.Read(mk.key[:]); err != nil {
		t.Fatal(err)
	}
	return mk
}

func TestCipher_RoundTrip(t *testing.T) {
	c := NewCipher(testMasterKey(t))
	for _, plain := range []string{"p@ssw0rd", "中文口令🙂", strings.Repeat("x", 256)} {
		env, err := c.Encrypt(plain)
		if err != nil {
			t.Fatalf("加密失败: %v", err)
		}
		got, err := c.Decrypt(env)
		if err != nil {
			t.Fatalf("解密失败: %v", err)
		}
		if string(got) != plain {
			t.Fatal("往返明文不一致")
		}
		clear(got)
	}
}

func TestCipher_EnvelopeFormatAndRandomness(t *testing.T) {
	c := NewCipher(testMasterKey(t))
	envA, _ := c.Encrypt("same-password")
	envB, _ := c.Encrypt("same-password")
	if envA == envB {
		t.Fatal("同明文两次加密必须不同（每凭据独立 salt + age 随机 fileKey/nonce）")
	}
	parts := strings.Split(envA, ":")
	if len(parts) != 3 {
		t.Fatalf("信封必须按 ':' 切为 3 段，得到 %d 段", len(parts))
	}
	if parts[0] != "OOBAGE1" {
		t.Fatalf("版本头应为 OOBAGE1，得到 %q", parts[0])
	}
	salt, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(salt) != 16 {
		t.Fatal("salt 段必须是 16 字节 base64url")
	}
	ct, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(ct) == 0 {
		t.Fatal("密文段必须是合法 base64url 且非空")
	}
	if strings.ContainsAny(envA, "\r\n\t ") {
		t.Fatal("密文信封必须单行 ASCII，不含空白/换行")
	}
	if strings.Contains(envA, "same-password") {
		t.Fatal("密文不得包含明文")
	}
}

func TestCipher_UnknownVersionRejected(t *testing.T) {
	c := NewCipher(testMasterKey(t))
	env, _ := c.Encrypt("secret")
	parts := strings.Split(env, ":")
	for _, magic := range []string{"OOBAGE2", "OOBAGE", "RAW", "oobage1"} {
		bad := magic + ":" + parts[1] + ":" + parts[2]
		if _, err := c.Decrypt(bad); err != ErrUnknownVersion {
			t.Fatalf("未知版本 %q 必须明确报错，得到 %v", magic, err)
		}
	}
	for _, malformed := range []string{"", "a:b", "a:b:c:d", "OOBAGE1:!!:!!", "OOBAGE1::"} {
		if _, err := c.Decrypt(malformed); err == nil {
			t.Fatalf("畸形信封 %q 不应解出明文", malformed)
		}
	}
}

func TestCipher_TamperAndWrongKey(t *testing.T) {
	c1 := NewCipher(testMasterKey(t))
	c2 := NewCipher(testMasterKey(t))
	env, _ := c1.Encrypt("topsecret")

	if _, err := c2.Decrypt(env); err == nil {
		t.Fatal("错误主密钥必须解密失败")
	}
	parts := strings.Split(env, ":")
	ct, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(ct) < 16 {
		t.Fatalf("密文解码失败或过短: %v (len=%d)", err, len(ct))
	}
	// 篡改密文中段的真实负载字节：RawURLEncoding 非 Strict，在 n%4 ∈ {2,3} 时
	// 会忽略末字符低 2/4 bit，仅翻转末字符可能产生「解码字节未变」的假阴性
	// （约 24% 概率）；改为翻转中段字节后重新编码，确保解码字节确实变化，
	// 从而稳定触发 AEAD 认证失败（消除 flaky）。
	pos := len(ct) / 2
	ct[pos] ^= 0xFF
	tampered := parts[0] + ":" + parts[1] + ":" + base64.RawURLEncoding.EncodeToString(ct)
	if _, err := c1.Decrypt(tampered); err == nil {
		t.Fatal("篡改密文必须解密失败（AEAD 认证标签）")
	}
}

func TestVerifyEnvelope_StartupSelfCheck(t *testing.T) {
	mk := testMasterKey(t)
	good := NewCipher(mk)
	other := NewCipher(testMasterKey(t))
	env, _ := good.Encrypt("historical-secret")

	if err := good.VerifyEnvelope(env); err != nil {
		t.Fatalf("匹配密钥自检应通过，得到 %v", err)
	}
	if err := other.VerifyEnvelope(env); err != ErrMasterKeyMismatch {
		t.Fatalf("不匹配密钥必须返回 ErrMasterKeyMismatch，得到 %v", err)
	}
	if err := good.VerifyEnvelope("OOBAGE9:x:y"); err != ErrMasterKeyMismatch {
		t.Fatal("未知版本在启动自检中必须归并为 T-21 拒绝启动")
	}
	// 自检是只读的：原密文仍可正常解密。
	got, err := good.Decrypt(env)
	if err != nil || string(got) != "historical-secret" {
		t.Fatal("自检不得删改任何密文")
	}
	clear(got)
}
