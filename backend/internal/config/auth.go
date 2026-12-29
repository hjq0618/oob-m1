// auth.go —— 主 Web 控制台的身份认证配置（OOB_AUTH / OOB_ADMIN_PASSWORD）。
//
// 口径：
//   - OOB_AUTH=off（或 0/false）显式关闭认证，用于受控的离线演示；默认开启。
//   - OOB_ADMIN_PASSWORD 非空时用它；为空则首次启动生成一次性随机口令，
//     写入 <DB 同目录>/admin-password.txt（0600），日志只打印路径、绝不打印口令。
//   - 单租户单用户：不做多账号、不做角色，认证的语义是「这台机器的管理员」。
package config

import (
	"crypto/rand"
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
)

// EnvAuth / EnvAdminPassword 是认证相关环境变量。
const (
	EnvAuth          = "OOB_AUTH"
	EnvAdminPassword = "OOB_ADMIN_PASSWORD"
)

// AuthConfig 是认证运行参数。
type AuthConfig struct {
	Enabled      bool
	Password     string
	PasswordFile string // 自动生成的口令文件路径；使用 env 口令时为空
	Generated    bool
}

// LoadAuth 解析认证配置并按需生成管理员口令。
// 生成失败返回 error（由 main 决定是否 fail-closed），绝不静默以空口令启动。
func LoadAuth(dbPath string) (AuthConfig, error) {
	out := AuthConfig{Enabled: true}
	switch strings.ToLower(strings.TrimSpace(os.Getenv(EnvAuth))) {
	case "off", "0", "false", "no":
		out.Enabled = false
		return out, nil
	}
	if pw := strings.TrimSpace(os.Getenv(EnvAdminPassword)); pw != "" {
		out.Password = pw
		return out, nil
	}
	dir := filepath.Dir(dbPath)
	if dir == "" {
		dir = "."
	}
	path := filepath.Join(dir, "admin-password.txt")
	// 已存在则复用：重启不能让管理员上次记下的口令失效。
	// 想换口令：删掉该文件重启，或直接用 OOB_ADMIN_PASSWORD 指定。
	if b, err := os.ReadFile(path); err == nil {
		if ex := strings.TrimSpace(string(b)); ex != "" {
			out.Password = ex
			out.PasswordFile = path
			return out, nil
		}
	}
	pw, err := randomPassword()
	if err != nil {
		return AuthConfig{}, err
	}
	// 0600：Unix 下仅属主可读；Windows 由用户 ACL 兜底（本地单用户目录）。
	if err := os.WriteFile(path, []byte(pw+"\n"), 0o600); err != nil {
		return AuthConfig{}, err
	}
	out.Password = pw
	out.PasswordFile = path
	out.Generated = true
	return out, nil
}

// randomPassword 生成 24 字节 base64url 口令（约 32 字符，足够抗暴力）。
func randomPassword() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}
