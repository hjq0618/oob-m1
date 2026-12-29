package redfish

// bootoverride.go —— DEC-M4-04 第 1 层：独立于 Client 的能力接口（零侵入扩展）。
//
// 绝不修改 Client 接口定义、绝不修改 client.go 原文件、绝不修改 web.New 签名。
// realClient 在 bootoverride_real.go 实现；fakeClient 可控实现在
// bootoverride_fake_test.go。厂商 Profile 的路径/字段差异（Dell iDRAC / HPE iLO /
// 华为 iBMC …）留 M5；M4 仅用 DefaultProfile() 的 DMTF 标准 System 路径，
// 差异 → 能力未就绪 → T-82 兜底。

// BootOverrideSetter 独立于 Client。标准做法：
// PATCH {SystemPath} body
// {"Boot":{"BootSourceOverrideEnabled":"Once",
//
//	"BootSourceOverrideTarget":"Pxe",
//	"BootSourceOverrideMode":"UEFI"|"Legacy"}}
//
// once 覆盖、不改持久启动顺序。
type BootOverrideSetter interface {
	SetBootPxeOnce(systemPath string) error
}

// BootTargetSetter 是可指定启动目标的扩展能力（DMTF 标准枚举）。
//
// 用途：麒麟/Windows 装完之后，目标机会自己重启一次。若资产是「网络启动优先」
// 的固件顺序，这次重启又会被 PXE 抓走、UEFI 固件还会停在 Boot Manager；
// 此时把「下一次性启动」指到硬盘（Hdd），目标重启就直接进已装系统。
//
// target 只接受 DMTF 标准三值：Pxe / Hdd / None。None 表示清掉覆盖、
// 回到持久启动顺序（用于装完收尾，避免 Once 覆盖残留）。
type BootTargetSetter interface {
	SetBootTargetOnce(target, systemPath string) error
}
