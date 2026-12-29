package main

// 版本变量仅由 -ldflags "-X main.Version=..." 注入。
// 严禁注入任何密钥 / 口令（AC-27）。
var (
	Version   = "dev"
	BuildTime = ""
	Commit    = ""
)
