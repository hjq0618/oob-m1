package redfish

// bootoverride_real.go —— realClient 的 BootOverrideSetter / BootTargetSetter 实现
// （纯标准库）。复用既有 do() 的超时 / 重试 / 状态码归一化，响应体绝不进日志/错误。

import "net/http"

var _ BootOverrideSetter = (*realClient)(nil)
var _ BootTargetSetter = (*realClient)(nil)

// 只允许 DMTF 标准的三个启动目标值。白名单在客户端侧再收一遍，
// 防止上游拼出 "Hdd;Admin" 之类的拼接值直接进 BMC PATCH 体。
var validBootTargets = map[string]bool{"Pxe": true, "Hdd": true, "None": true}

// SetBootPxeOnce PATCH 标准 System 资源，设置一次性 PXE 启动覆盖。
// systemPath 必须来自 DefaultProfile() 的 DMTF 路径（调用方传入），
// 本工具绝不拼接用户输入的 URL 片段。
func (c *realClient) SetBootPxeOnce(systemPath string) error {
	return c.SetBootTargetOnce("Pxe", systemPath)
}

// SetBootTargetOnce PATCH 标准 System 资源，设置一次性启动目标覆盖。
// 不设置 BootSourceOverrideMode：省略让 BMC 沿用当前启动模式（BIOS/UEFI），
// 避免硬编码 UEFI 把 BIOS 目标机强行切成不匹配模式导致覆盖失败。
func (c *realClient) SetBootTargetOnce(target, systemPath string) error {
	if systemPath == "" || !validBootTargets[target] {
		return NewErr(CodeUnsupported)
	}
	body := map[string]any{
		"Boot": map[string]any{
			"BootSourceOverrideEnabled": "Once",
			"BootSourceOverrideTarget":  target,
		},
	}
	if _, err := c.do(http.MethodPatch, systemPath, body); err != nil {
		return err
	}
	return nil
}
