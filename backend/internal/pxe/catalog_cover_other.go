//go:build !windows

package pxe

// 非 Windows 构建没有 CryptCAT，无法读取 cat 成员表：返回 ok=false 让调用方降级为
// 「只看有没有 .cat 文件」，避免在跨平台编译/测试时误判驱动包不可用。
func catalogCoversFile(catPath, targetPath string) (covered bool, ok bool) {
	return false, false
}
