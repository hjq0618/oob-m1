package main

// gen-capabilities —— 由台账生成能力表内嵌 JSON。
//
// 用法（在 backend 目录执行）：
//   go run ./cmd/gencap -ledger ../docs/capability-ledger.csv -out internal/pxe/capabilities_ledger.json
//
// 忘记跑它：internal/pxe 的同步测试会失败，构建脚本先跑测试，因此构建会被挡住。

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

	"oob-m1/internal/pxe"
)

func main() {
	ledger := flag.String("ledger", filepath.Join("..", "docs", "capability-ledger.csv"), "台账 CSV 路径")
	out := flag.String("out", filepath.Join("internal", "pxe", "capabilities_ledger.json"), "输出 JSON 路径")
	flag.Parse()

	data, err := pxe.BuildCapabilityLedger(*ledger)
	if err != nil {
		fmt.Fprintln(os.Stderr, "生成失败:", err)
		os.Exit(1)
	}
	if err := os.MkdirAll(filepath.Dir(*out), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, "创建目录失败:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, data, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "写文件失败:", err)
		os.Exit(1)
	}
	fmt.Printf("已生成 %s（%d 字节）\n", *out, len(data))
}
