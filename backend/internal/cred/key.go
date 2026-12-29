// Package cred 是唯一持有主密钥与明文口令的包。
// 红线：主密钥 / KEK / passphrase / 明文 / 密文绝不写入 DB、日志、CSV、API、
// 错误提示、/health、堆栈。错误一律用不含值的 sentinel 表达。
package cred

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"os"
	"strings"

	"oob-m1/internal/config"
	"oob-m1/internal/keychain"
)

var (
	// ErrMasterKeyMissing：未检测到主密钥（对应启动文案 T-20）。
	ErrMasterKeyMissing = errors.New("master key missing")
	// ErrMasterKeyInvalid：主密钥格式/长度非法（同样按 T-20 处理）。
	ErrMasterKeyInvalid = errors.New("master key invalid")
	// ErrMasterKeyMismatch：已有加密凭据与当前主密钥不匹配（对应 T-21）。
	ErrMasterKeyMismatch = errors.New("master key mismatch")
	// ErrUnknownVersion：未知密文版本头，必须明确报错而非当作 v1 处理。
	ErrUnknownVersion = errors.New("unknown credential envelope version")
	// ErrDecryptFailed：解密失败的通用脱敏错误。
	ErrDecryptFailed = errors.New("credential decrypt failed")
	// ErrEncryptFailed：加密失败的通用脱敏错误（日志 code=E-CRYPTO）。
	ErrEncryptFailed = errors.New("credential encrypt failed")
)

// Source 表示主密钥来源，仅用于进程内部状态判定（/health 只输出 ready 枚举）。
type Source string

const (
	SourceEnv       Source = "env"
	SourceKeychain  Source = "keychain"
	SourceEphemeral Source = "ephemeral"
	SourceKeyFile   Source = "keyfile"
)

// MasterKey 持有 32 字节主密钥。key 为私有字段，禁止任何包外访问。
type MasterKey struct {
	key       [32]byte
	Source    Source
	Ephemeral bool // 开发态临时密钥：仅内存、重启失效
}

// LoadMasterKey 按优先级加载主密钥：
//  1. OOB_MASTER_KEY（Base64 32B）
//  2. 本机密钥链 Provider
//  3. OOB_ALLOW_EPHEMERAL_KEY=1 → 仅内存临时密钥
//  4. 以上皆无 → fail-closed（ErrMasterKeyMissing，拒绝启动）
func LoadMasterKey(cfg config.Config) (*MasterKey, error) {
	if raw := strings.TrimSpace(os.Getenv(config.EnvMasterKey)); raw != "" {
		b, err := base64.StdEncoding.DecodeString(raw)
		if err != nil || len(b) != 32 {
			return nil, ErrMasterKeyInvalid
		}
		mk := &MasterKey{Source: SourceEnv}
		copy(mk.key[:], b)
		clear(b)
		return mk, nil
	}

	if raw, err := keychain.Default().LoadMasterKey(); err == nil && strings.TrimSpace(raw) != "" {
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(raw))
		if err != nil || len(b) != 32 {
			return nil, ErrMasterKeyInvalid
		}
		mk := &MasterKey{Source: SourceKeychain}
		copy(mk.key[:], b)
		clear(b)
		return mk, nil
	}

	if cfg.AllowEphemeral {
		return ephemeralKey()
	}

	// 自动密钥文件：存在则加载；不存在则首次运行自动生成（0600）并复用。
	// 这是「双击即用」的默认兜底——无需手动配置环境变量，凭据仍加密存储。
	if mk, err := loadOrCreateKeyFile(cfg.KeyFilePath); err == nil {
		return mk, nil
	}
	return nil, ErrMasterKeyMissing
}

// ephemeralKey 生成仅进程内存有效的随机临时密钥（重启即失效）。
func ephemeralKey() (*MasterKey, error) {
	mk := &MasterKey{Source: SourceEphemeral, Ephemeral: true}
	if _, err := rand.Read(mk.key[:]); err != nil {
		return nil, ErrMasterKeyInvalid
	}
	return mk, nil
}

// loadOrCreateKeyFile 加载或首次自动生成主密钥文件（Base64(32B)，权限 0600）。
//   - 文件已存在：读取并校验解码后恰为 32 字节；
//   - 文件不存在：生成随机密钥落盘后返回；
//   - 其他读写错误（权限不足 / 只读文件系统）：视为不可恢复，返回 ErrMasterKeyMissing（fail-closed）。
//
// 红线：密钥文件内容（明文 32 字节）绝不回显、不写日志；仅落盘供本机复用。
func loadOrCreateKeyFile(path string) (*MasterKey, error) {
	if data, err := os.ReadFile(path); err == nil {
		b, derr := base64.StdEncoding.DecodeString(strings.TrimSpace(string(data)))
		if derr != nil || len(b) != 32 {
			return nil, ErrMasterKeyInvalid
		}
		mk := &MasterKey{Source: SourceKeyFile}
		copy(mk.key[:], b)
		clear(b)
		return mk, nil
	} else if !os.IsNotExist(err) {
		return nil, ErrMasterKeyMissing
	}

	// 首次运行：生成随机密钥并落盘（0600）。Windows 忽略 Unix 权限位，仅最佳努力。
	mk := &MasterKey{Source: SourceKeyFile}
	if _, err := rand.Read(mk.key[:]); err != nil {
		return nil, ErrMasterKeyMissing
	}
	if err := os.WriteFile(path, []byte(base64.StdEncoding.EncodeToString(mk.key[:])+"\n"), 0o600); err != nil {
		return nil, ErrMasterKeyMissing
	}
	return mk, nil
}

// Wipe 清零主密钥内存缓冲（进程退出前调用）。
func (m *MasterKey) Wipe() { clear(m.key[:]) }
