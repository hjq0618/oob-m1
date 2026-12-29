package ipmi

// bootflag.go —— DEC-M4-04 第 1 层：独立于 Client 的能力接口（零侵入扩展）。
//
// 绝不修改 Client 接口定义、绝不修改 client.go 原文件、绝不修改 web.New 签名。
// realClient 在 bootflag_real.go 实现；fakeClient 的可控实现在
// bootflag_fake_test.go（同包不同文件为同类型追加方法），老 fake 不实现也不崩
// （Service 用类型断言 → 能力未就绪 → T-82 兜底，不编造既有能力）。

// BootDevSetter 独立于 Client。标准做法：
// Chassis "Set System Boot Options"(NetFn 0x00, Cmd 0x08) 的
// Boot Flags Parameter #5：boot device selector = force PXE，persistent=0（once，
// 不改持久启动顺序）。兼容做法等价于
// `ipmitool chassis bootdev pxe options=efiboot` 或 raw
// `0x00 0x08 0x05 0x80 0x04 0x00 0x00 0x00`（以 IPMI 2.0 spec Boot Flags 为准）。
type BootDevSetter interface {
	SetBootDevPxeOnce() error
}

// BootDevOnce 是「一次性启动设备」的通用能力（含硬盘），与 BootDevSetter 并列。
// 单独成接口而不是往 BootDevSetter 加方法：老实现不必改动即可继续工作，
// Service 用类型断言区分"能设 PXE"与"能设任意设备"两种能力。
//
// device 取值："pxe" | "hdd"（未知值一律拒绝，不做猜测）。
// 对应 IPMI 2.0 Set System Boot Options（NetFn 0x00 / Cmd 0x08）Parameter #5：
// 第 3 字节的 bit2..bit5 是 Boot Device Selector（1=force PXE，2=force default
// Hard-Drive），persistent 位保持 0，只影响下一次启动。
type BootDevOnce interface {
	SetBootDevOnce(device string) error
	// BootDev 读回当前 Boot Flags（Get System Boot Options，Cmd 0x09 Param #5），
	// 返回 "pxe" / "hdd" / "none" / "other"。用于"下发后读回确认"。
	BootDev() (string, error)
}
