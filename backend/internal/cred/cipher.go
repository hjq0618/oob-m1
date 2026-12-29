package cred

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"io"
	"strings"

	"filippo.io/age"
	"golang.org/x/crypto/argon2"
)

// DEC-02：加密参数为编译期常量，绝不暴露为环境变量。
// 密文容器：OOBAGE1:<base64url(salt16)>:<base64url(age_ciphertext_binary)>
const (
	envelopeV1       = "OOBAGE1"
	saltLen          = 16
	argonTime        = uint32(1)
	argonMemory      = uint32(8 * 1024) // 8 MiB
	argonThreads     = uint8(1)
	argonKeyLen      = uint32(32)
	ageWorkFactor    = 1 // 必须显式下调，否则 age 默认 18 会造成导入灾难
	ageMaxWorkFactor = 2 // 解密侧上限，防恶意密文 DoS
	maxPlaintext     = 4096
)

// Cipher 绑定单个主密钥，提供 OOBAGE1 信封加解密。
type Cipher struct{ mk *MasterKey }

// NewCipher 用启动期加载的主密钥构造加解密器。
func NewCipher(mk *MasterKey) *Cipher { return &Cipher{mk: mk} }

// deriveKek 用主密钥 + 每凭据独立 salt 派生 32B KEK。
func (c *Cipher) deriveKek(salt []byte) []byte {
	return argon2.IDKey(c.mk.key[:], salt, argonTime, argonMemory, argonThreads, argonKeyLen)
}

// Encrypt 把明文口令封装成单行 ASCII 密文信封。
// 明文只在本函数栈上的临时 []byte 中存在，返回前清零；KEK 用完清零。
// 任何失败返回通用脱敏错误，绝不回显任何值。
func (c *Cipher) Encrypt(plaintext string) (string, error) {
	salt := make([]byte, saltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", ErrEncryptFailed
	}

	kek := c.deriveKek(salt)
	// age Scrypt recipient 的 API 接受 string passphrase；该字符串不可变，
	// 生命周期止于本次调用栈，不会写入任何持久化介质。
	passphrase := base64.StdEncoding.EncodeToString(kek)
	clear(kek)

	recipient, err := age.NewScryptRecipient(passphrase)
	if err != nil {
		return "", ErrEncryptFailed
	}
	recipient.SetWorkFactor(ageWorkFactor)

	var buf bytes.Buffer
	w, err := age.Encrypt(&buf, recipient)
	if err != nil {
		return "", ErrEncryptFailed
	}
	pt := []byte(plaintext)
	if _, err := w.Write(pt); err != nil {
		_ = w.Close()
		clear(pt)
		return "", ErrEncryptFailed
	}
	if err := w.Close(); err != nil {
		clear(pt)
		return "", ErrEncryptFailed
	}
	clear(pt)

	return envelopeV1 + ":" +
		base64.RawURLEncoding.EncodeToString(salt) + ":" +
		base64.RawURLEncoding.EncodeToString(buf.Bytes()), nil
}

// Decrypt 解出明文并返回 []byte（调用方负责在用完后 clear）。
// 未知版本头明确报错 ErrUnknownVersion；其余任何失败一律通用脱敏错误。
func (c *Cipher) Decrypt(envelope string) ([]byte, error) {
	parts := strings.Split(envelope, ":")
	if len(parts) != 3 {
		return nil, ErrDecryptFailed
	}
	if parts[0] != envelopeV1 {
		return nil, ErrUnknownVersion
	}
	salt, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(salt) != saltLen {
		return nil, ErrDecryptFailed
	}
	ct, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || len(ct) == 0 {
		return nil, ErrDecryptFailed
	}

	kek := c.deriveKek(salt)
	passphrase := base64.StdEncoding.EncodeToString(kek)
	clear(kek)

	identity, err := age.NewScryptIdentity(passphrase)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	identity.SetMaxWorkFactor(ageMaxWorkFactor)

	rd, err := age.Decrypt(bytes.NewReader(ct), identity)
	if err != nil {
		return nil, ErrDecryptFailed
	}
	plain, err := io.ReadAll(io.LimitReader(rd, maxPlaintext+1))
	if err != nil || len(plain) > maxPlaintext {
		clear(plain)
		return nil, ErrDecryptFailed
	}
	return plain, nil
}
