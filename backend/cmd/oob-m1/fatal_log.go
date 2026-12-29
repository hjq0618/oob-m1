// fatal_log.go 提供跨平台的启动失败落盘记录（不依赖任何 build tag）。
// 目的：双击 exe 时控制台随 os.Exit 瞬间关闭，用户看不到失败原因；
// 把失败文案写入 exe 同目录的 oob-m1.startup.log，便于事后排查。
// 绝不写入密钥 / DB 路径 / 堆栈 / 请求体（与 printFatal 同口径，脱敏）。
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// writeStartupLog 将一条启动失败记录追加到 exe 同目录的 oob-m1.startup.log。
// 任何错误都静默忽略（日志本身不可影响启动决策）。
func writeStartupLog(msg string) {
	exe, err := os.Executable()
	if err != nil {
		return
	}
	logPath := filepath.Join(filepath.Dir(exe), "oob-m1.startup.log")
	ts := time.Now().Format("2006-01-02 15:04:05")
	line := fmt.Sprintf("[%s] %s\n", ts, msg)
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}
