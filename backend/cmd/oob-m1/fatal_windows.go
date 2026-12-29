//go:build windows

// fatal_windows.go 仅编译进 Windows 目标。
// 在启动失败时：① 始终写 oob-m1.startup.log（落盘，事后可查）；
// ② 仅当进程确实拥有可见控制台窗口（双击 / 终端启动）时弹 MessageBox，
//
//	让用户在窗口关闭前看到原因；无桌面（服务 / 计划任务 / CI）则跳过，
//	避免弹窗卡住无交互环境。
//
// 成功且为演示态（OOB_ALLOW_EPHEMERAL_KEY=1）时，自动打开本机浏览器到 127.0.0.1:8080，
// 让「双击即用」的演示体验成立（真实主密钥部署不会触发）。
package main

import (
	"os/exec"
	"syscall"
	"unsafe"
)

// hasConsole 报告进程是否拥有可见控制台窗口。
// 双击 .exe 时 Windows 会为其分配控制台 → 非 0；
// 服务 / schtasks / CI 无控制台 → 0。
func hasConsole() bool {
	kernel32 := syscall.NewLazyDLL("kernel32.dll")
	proc := kernel32.NewProc("GetConsoleWindow")
	r, _, _ := proc.Call()
	return r != 0
}

// showFatalPopup 先落盘，再（若有控制台）弹窗显示失败原因。
func showFatalPopup(msg string) {
	writeStartupLog(msg)
	if !hasConsole() {
		return
	}
	user32 := syscall.NewLazyDLL("user32.dll")
	proc := user32.NewProc("MessageBoxW")
	title := "oob-m1 启动失败"
	text := msg + "\n\n（本提示已同时写入 exe 同目录的 oob-m1.startup.log）"
	utf16Text, _ := syscall.UTF16PtrFromString(text)
	utf16Title, _ := syscall.UTF16PtrFromString(title)
	// MB_OK = 0；仅展示，不阻断安全语义。
	_, _, _ = proc.Call(0, uintptr(unsafe.Pointer(utf16Text)), uintptr(unsafe.Pointer(utf16Title)), 0)
}

// maybeOpenBrowser 仅在拥有控制台的 Windows 上用默认浏览器打开 url。
// 无控制台（服务 / CI）时静默跳过，绝不阻断启动。
func maybeOpenBrowser(url string) {
	if !hasConsole() {
		return
	}
	_ = exec.Command("rundll32", "url.dll,FileProtocolHandler", url).Start()
}
