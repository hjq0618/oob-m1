//go:build windows

package keychain

// platformProvider 在 Windows 上返回占位 Provider。
// M1 不引 CGO、不调用 powershell/cmd 等外部命令；
// 真实 DPAPI / Credential Manager 接入留待 M2+。
func platformProvider() Provider {
	return stubProvider{name: "windows-credential-manager(stub)"}
}
