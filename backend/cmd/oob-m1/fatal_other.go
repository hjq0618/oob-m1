//go:build !windows

// fatal_other.go 编译进非 Windows 目标（Linux / macOS）。
// 这些平台通常经终端或 systemd 运行，stdout 可见；失败只需落盘日志，
// 不弹窗、不打开浏览器（避免无桌面环境下的意外行为）。
package main

// showFatalPopup 仅落盘记录失败原因（stdout 已由 printFatal 打印）。
func showFatalPopup(msg string) {
	writeStartupLog(msg)
}

// maybeOpenBrowser 非 Windows 平台无操作（保持行为最小、可预期）。
func maybeOpenBrowser(_ string) {}
