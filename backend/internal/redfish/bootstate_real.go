package redfish

import (
	"net/http"
	"strings"
)

// bootstate_real.go —— 只读探测：GET ComputerSystem，读出 PowerState 与 Boot.BootSourceOverride*。
//
// 口径（一键装机 ④「刷新真实状态」）：
//   - 只读，不发任何 POST/PATCH，因此不会改变目标机电源或启动项；
//   - 字段缺失不报错：BMC 支持程度不同，读到多少给多少（页面按空值显示「未读取」）；
//   - 错误统一归一化为 T-6x，只回只读失败，不冒充成功。

func (c *realClient) BootState() (BootStateResult, error) {
	sys, err := c.do(http.MethodGet, c.profile.System(c.systemIDOr()), nil)
	if err != nil {
		code := AsCode(err)
		return BootStateResult{Status: "fail", Detail: code}, err
	}
	out := BootStateResult{Status: "ok", Detail: "ok"}
	out.PowerState = strings.TrimSpace(c.profile.ExtractPowerState(sys))
	// Boot 是 ComputerSystem 下的嵌套对象：键名大小写按 DMTF 标准，个别厂商会缺对应字段。
	if boot, ok := sys["Boot"].(map[string]any); ok {
		out.BootEnabled = strField(boot, "BootSourceOverrideEnabled")
		out.BootTarget = strField(boot, "BootSourceOverrideTarget")
		out.BootMode = strField(boot, "BootSourceOverrideMode")
	}
	return out, nil
}

// ---- fakeClient（跨包测试用）----

func (f *fakeClient) BootState() (BootStateResult, error) {
	switch f.scenario {
	case "authfail":
		return BootStateResult{Status: "fail", Detail: CodeAuth}, NewErr(CodeAuth)
	case "timeout":
		return BootStateResult{Status: "fail", Detail: CodeTimeout}, NewErr(CodeTimeout)
	case "connect":
		return BootStateResult{Status: "fail", Detail: CodeConnect}, NewErr(CodeConnect)
	case "parsefail":
		return BootStateResult{Status: "fail", Detail: CodeParse}, NewErr(CodeParse)
	case "unsupported":
		return BootStateResult{Status: "fail", Detail: CodeUnsupported}, NewErr(CodeUnsupported)
	case "poweroff":
		return BootStateResult{Status: "ok", Detail: "ok", PowerState: "Off", BootEnabled: "Disabled", BootTarget: "None"}, nil
	default:
		return BootStateResult{Status: "ok", Detail: "ok", PowerState: "On", BootEnabled: "Once", BootTarget: "Pxe", BootMode: "UEFI"}, nil
	}
}
