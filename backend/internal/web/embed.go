// Package web 是表现层 / 唯一对外边界：路由、守卫、CSFR、模板渲染、片段/OOB/Toast、C-19。
package web

import "embed"

// DEC-01 / DEC-06：只收集镜像 static/** 与 templates/**（由 sync_static.sh 生成）。
// 不收集 cmd/、project/frontend/、.env、*.db、*.key、任何 .. 路径。
// all: 前缀确保以 . / _ 开头的文件（如 LICENSES）也被纳入。
//
//go:embed all:static all:templates
var FS embed.FS
