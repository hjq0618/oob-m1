package pxe

// integrity.go —— HMAC-SHA256 生成/校验、SHA256 摘要、密钥生命周期（DEC-M4-05）。
//
// 密钥来源：默认 crypto/rand 32B 进程内存；可选 OOB_PXE_HMAC_KEY=Base64(32B)。
// 绝不复用 OOB_MASTER_KEY 明文、绝不落库、绝不写日志、绝不进响应；
// Shutdown 时逐字节清零。verify 用 hmac.Equal 常量时间比对。

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
)

const hmacKeyLen = 32

// initHMACKey 在构造期（或密钥被清零后重新启用时）初始化密钥。
// cfg.HMACKey 仅作为 env 覆盖值的临时载体，读入后立即从 cfg 清空。
func (s *Service) initHMACKey() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.cfg.HMACKey) == hmacKeyLen {
		s.hmacKey = append([]byte(nil), s.cfg.HMACKey...)
		s.cfg.HMACKey = nil
		return nil
	}
	s.cfg.HMACKey = nil
	if len(s.hmacKey) == hmacKeyLen {
		return nil // 已存在（Disable 后再 Enable 不应换密钥）
	}
	key := make([]byte, hmacKeyLen)
	if _, err := rand.Read(key); err != nil {
		return NewErr(CodeDistIntegrity)
	}
	s.hmacKey = key
	return nil
}

// sign 返回 HMAC-SHA256(key, b)；无密钥时返回 nil（调用方据此拒绝生成）。
func (s *Service) sign(b []byte) []byte {
	s.mu.RLock()
	key := s.hmacKey
	s.mu.RUnlock()
	if len(key) != hmacKeyLen {
		return nil
	}
	m := hmac.New(sha256.New, key)
	_, _ = m.Write(b)
	return m.Sum(nil)
}

// verify 用 hmac.Equal 常量时间比对签名。
func (s *Service) verify(b, mac []byte) bool {
	s.mu.RLock()
	key := s.hmacKey
	s.mu.RUnlock()
	if len(key) != hmacKeyLen || len(mac) != sha256.Size {
		return false
	}
	m := hmac.New(sha256.New, key)
	_, _ = m.Write(b)
	return hmac.Equal(m.Sum(nil), mac)
}

// verifyHex 比对 hex 编码的签名（长度/字符集非法 → false）。
func (s *Service) verifyHex(b []byte, macHex string) bool {
	mac, err := hex.DecodeString(strings.TrimSpace(macHex))
	if err != nil || len(mac) != sha256.Size {
		return false
	}
	return s.verify(b, mac)
}

// signHex 返回签名的小写 hex（无密钥 → 空串）。
func (s *Service) signHex(b []byte) string {
	mac := s.sign(b)
	if len(mac) == 0 {
		return ""
	}
	return hex.EncodeToString(mac)
}

// wipeHMACKey 逐字节清零密钥（Shutdown 调用，幂等）。
func (s *Service) wipeHMACKey() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.hmacKey {
		s.hmacKey[i] = 0
	}
	s.hmacKey = nil
}

// sha256File 计算文件 SHA256（小写 hex）。文件不存在/读失败返回 error。
func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// sha256Bytes 计算内存字节 SHA256（小写 hex）。
func sha256Bytes(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// isHex64 判断是否为 64 位小写/大写 hex（sha256 期望值合法性）。
func isHex64(s string) bool {
	if len(s) != 64 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}
