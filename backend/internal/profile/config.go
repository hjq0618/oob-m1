package profile

// config.go —— 厂商 Profile 专属配置（OOB_PROFILE_DIR），与 internal/config（主 Web）
// 完全隔离。绝不 import internal/config / internal/cred。
//
// DEC-M5-03：Profile 文件目录独立于主 Web 配置；默认 ./data/profiles，与凭据库物理隔离。

import (
	"os"
	"strings"
)

// EnvProfileDir 是 Profile 目录的环境变量名（前缀 OOB_ 与 M1 OOB_* 同族但语义隔离）。
const EnvProfileDir = "OOB_PROFILE_DIR"

// DefaultProfileDir 是未设置环境变量时的回退目录。
const DefaultProfileDir = "./data/profiles"

// LoadProfileConfig 读取 OOB_PROFILE_DIR；空则回退默认目录。
func LoadProfileConfig() (string, error) {
	dir := strings.TrimSpace(os.Getenv(EnvProfileDir))
	// 允许空；不强制要求环境变量存在（缺失即使用默认，fail-open 到默认目录）。
	if dir == "" {
		dir = DefaultProfileDir
	}
	return dir, nil
}
