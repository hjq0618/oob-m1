// Package config 负责运行期配置解析与冻结项校验。
// 本包只依赖标准库，且绝不读取主密钥内容（主密钥由 internal/cred 独占）。
package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const (
	// Addr 是冻结的回环监听地址。M1 仅监听本机，禁止任何远程绑定。
	Addr = "127.0.0.1:8080"
	// DefaultDBName 是默认数据库文件名（与可执行文件同目录）。
	DefaultDBName = "oob-m1.db"
	// DefaultKeyFileName 是默认主密钥文件名（与可执行文件同目录，权限 0600）。
	// 首次运行自动生成，之后复用；仍加密存储凭据，无需手动配置环境变量。
	DefaultKeyFileName = "oob-m1.key"
)

// HostAllowlist 是 Host 头精确匹配白名单（含端口）。
// 如需放行 localhost:8080，须作为显式常量加入本数组；
// 严禁通配、后缀匹配、正则模糊匹配（防 DNS rebinding，AC-22）。
var HostAllowlist = []string{"127.0.0.1:8080"}

// 环境变量名常量。OOB_ADDR 属于冻结项：出现即忽略并告警，绝不接受覆盖。
const (
	EnvDBPath         = "OOB_DB_PATH"
	EnvMasterKey      = "OOB_MASTER_KEY"
	EnvKeyFile        = "OOB_KEY_FILE"
	EnvAllowEphemeral = "OOB_ALLOW_EPHEMERAL_KEY"
	EnvAddr           = "OOB_ADDR"
)

// Config 是解析后的运行期配置。Warnings 为脱敏的固定告警文案，不含任何环境值。
type Config struct {
	Addr           string
	DBPath         string
	KeyFilePath    string // 主密钥文件（自动生成或显式指定），空字符串表示未解析
	AllowEphemeral bool
	CheckOnly      bool
	Warnings       []string
}

// HostAllowed 对 Host 头做精确匹配（含端口）。空 Host 一律拒绝。
func HostAllowed(host string) bool {
	if host == "" {
		return false
	}
	for _, allow := range HostAllowlist {
		if host == allow {
			return true
		}
	}
	return false
}

// Load 解析配置并校验冻结项。
// DB 默认落在可执行文件同目录（os.Executable()），OOB_DB_PATH 可覆盖。
func Load(checkOnly bool) (Config, error) {
	cfg := Config{Addr: Addr, CheckOnly: checkOnly}

	// 冻结项：OOB_ADDR 不覆盖监听地址，仅记录一条不含输入值的告警。
	if v := strings.TrimSpace(os.Getenv(EnvAddr)); v != "" && v != Addr {
		cfg.Warnings = append(cfg.Warnings, "检测到 OOB_ADDR，但监听地址已冻结为 127.0.0.1:8080，已忽略该配置")
	}

	if os.Getenv(EnvAllowEphemeral) == "1" {
		cfg.AllowEphemeral = true
		cfg.Warnings = append(cfg.Warnings, "已启用开发态临时密钥：仅进程内存有效，重启即失效，禁止用于任何含真实凭据的库")
	}

	path := strings.TrimSpace(os.Getenv(EnvDBPath))
	if path == "" {
		exe, err := os.Executable()
		if err != nil {
			return cfg, fmt.Errorf("locate executable: %w", err)
		}
		path = filepath.Join(filepath.Dir(exe), DefaultDBName)
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return cfg, fmt.Errorf("resolve db path: %w", err)
	}
	cfg.DBPath = abs

	// 主密钥文件：OOB_KEY_FILE 可覆盖；默认 exe 同目录 oob-m1.key（首次运行自动生成）。
	kpath := strings.TrimSpace(os.Getenv(EnvKeyFile))
	if kpath == "" {
		exe, err := os.Executable()
		if err != nil {
			return cfg, fmt.Errorf("locate executable: %w", err)
		}
		kpath = filepath.Join(filepath.Dir(exe), DefaultKeyFileName)
	}
	kabs, err := filepath.Abs(kpath)
	if err != nil {
		return cfg, fmt.Errorf("resolve key file path: %w", err)
	}
	cfg.KeyFilePath = kabs
	return cfg, nil
}
