// Package asset 承载资产领域模型、V-01~V-12 校验、业务编排与 CSV 闭环。
// 依赖方向：asset → store / cred，单向；绝不把 password_enc 放进任何 ViewModel。
package asset

import "oob-m1/internal/store"

// AssetView 是对外白名单模型的别名（定义在 store，asset 层不接触原始行）。
type AssetView = store.AssetView

// Input 是写请求白名单：仅 9 个可写业务字段。
// 只读字段（id / created_at / updated_at / probe_status / last_probe_at /
// password_enc / has_credential）根本不在结构体内，天然实现 V-12 静默忽略。
type Input struct {
	Name     string
	BMCIp    string
	Protocol string
	Vendor   string
	Username string
	Password string
	Group    string // 对外名 group ↔ 物理列 asset_group
	Port     string
	Tags     string
}

// Clean 是校验归一后的写入值。
type Clean struct {
	Name     string
	BMCIp    string
	Protocol string
	Vendor   string
	Username string
	Group    string
	Tags     string
	Port     *int
	Password string
}

// FieldErrors 是字段 → 对外错误码（T-01…T-10），不携带任何用户输入值。
type FieldErrors map[string]string

// 业务错误码常量。文案统一由 internal/web/texts.go 集中映射，不在此插值输入值。
const (
	CodeT01 = "T-01"
	CodeT02 = "T-02"
	CodeT03 = "T-03"
	CodeT04 = "T-04"
	CodeT05 = "T-05"
	CodeT06 = "T-06"
	CodeT07 = "T-07"
	CodeT08 = "T-08"
	CodeT09 = "T-09"
	CodeT10 = "T-10"
	CodeT11 = "T-11"
	CodeT12 = "T-12"
	CodeT22 = "T-22"
	CodeT40 = "T-40"
	CodeT41 = "T-41"
)
