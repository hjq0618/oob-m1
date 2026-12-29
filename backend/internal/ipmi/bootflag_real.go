package ipmi

// bootflag_real.go —— realClient 的 BootDevSetter / BootDevOnce 实现（纯标准库 /
// 复用既有 command 会话通道，零新增依赖、零凭据外泄）。
//
// 明文明文口令在建会话后已 clear；本方法只发 chassis 命令，不接触凭据。

var (
	_ BootDevSetter = (*realClient)(nil)
	_ BootDevOnce   = (*realClient)(nil)
)

// bootFlagSelector 把设备名映射为 Boot Device Selector 在字节里的取值
// （已左移到 bit2 起始；IPMI 2.0 Table 28-14）。
func bootFlagSelector(device string) (byte, bool) {
	switch device {
	case "pxe":
		return 0x04, true // selector=1 force PXE
	case "hdd":
		return 0x08, true // selector=2 force default Hard-Drive
	default:
		return 0, false
	}
}

// SetBootDevPxeOnce 设置「下次 PXE 启动（一次性）」。
func (c *realClient) SetBootDevPxeOnce() error {
	return c.SetBootDevOnce("pxe")
}

// SetBootDevOnce 设置「下次从指定设备启动（一次性）」：
// NetFn 0x00 (Chassis), Cmd 0x08 (Set System Boot Options), Parameter #5，
// 第 2 字节 0x80 = Boot Flags Valid，第 3 字节 = selector（bit7..6 保持 0，
// persistent=0 → 只影响下一次启动，不改持久启动顺序）。
func (c *realClient) SetBootDevOnce(device string) error {
	sel, ok := bootFlagSelector(device)
	if !ok {
		return newErr(CodeCompletion)
	}
	data := []byte{0x05, 0x80, sel, 0x00, 0x00, 0x00}
	comp, _, err := c.command(0x00, 0x08, data)
	if err != nil {
		return err
	}
	if comp != 0x00 {
		if comp == 0xD4 || comp == 0xCC { // 鉴权类 completion code
			return newErr(CodeAuth)
		}
		return newErr(CodeCompletion)
	}
	return nil
}

// BootDev 读回 Boot Flags 里的设备选择位（Get System Boot Options，Cmd 0x09）。
// 响应布局：版本(1) 参数选择子(1) 有效标志(1) 启动标志字节1(1) ...
func (c *realClient) BootDev() (string, error) {
	comp, resp, err := c.command(0x00, 0x09, []byte{0x05, 0x00, 0x00})
	if err != nil {
		return "", err
	}
	if comp != 0x00 {
		if comp == 0xD4 || comp == 0xCC {
			return "", newErr(CodeAuth)
		}
		return "", newErr(CodeCompletion)
	}
	if len(resp) < 4 {
		return "", newErr(CodeParse)
	}
	return bootDevName(resp[3]), nil
}

// bootDevName 把 Boot Flags 字节 1 的 selector 位翻译成设备名（纯函数，便于单测）。
func bootDevName(flags byte) string {
	switch (flags >> 2) & 0x0F {
	case 0:
		return "none"
	case 1:
		return "pxe"
	case 2:
		return "hdd"
	default:
		return "other"
	}
}
