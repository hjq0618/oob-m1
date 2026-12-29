// Package keychain 提供本机密钥链 Provider 抽象。
// M1 以环境变量 OOB_MASTER_KEY 为主；平台密钥链为可选扩展点。
// 红线：本包不引入 CGO、不调用任何外部命令、不落盘密钥。
package keychain

import "errors"

// ErrNotConfigured 表示本机密钥链中没有配置主密钥。
var ErrNotConfigured = errors.New("keychain: master key not configured")

// Provider 是平台密钥链的最小接口。
// LoadMasterKey 返回 Base64 编码的 32 字节主密钥文本。
type Provider interface {
	Name() string
	LoadMasterKey() (string, error)
}

// Default 返回当前平台的 Provider。
func Default() Provider { return platformProvider() }
