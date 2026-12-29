//go:build !windows

package keychain

// platformProvider 在类 Unix 平台返回占位 Provider（不引 CGO / 外部命令）。
func platformProvider() Provider {
	return stubProvider{name: "os-keychain(stub)"}
}
