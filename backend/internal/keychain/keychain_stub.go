package keychain

// stubProvider 是 M1 的平台实现占位：
// 只提供接口与明确的「未配置」语义，不引 CGO、不调用外部命令、不落盘。
// 未来接入 Windows DPAPI / Credential Manager / libsecret 时替换本实现即可，
// 不影响 internal/cred 的优先级逻辑。
type stubProvider struct{ name string }

func (s stubProvider) Name() string { return s.name }

func (s stubProvider) LoadMasterKey() (string, error) {
	return "", ErrNotConfigured
}
