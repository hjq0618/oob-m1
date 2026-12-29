package ipmi

// fake_bootdev.go —— fakeClient 的 BootDevOnce 实现放在生产文件而非 _test.go：
// web 包的测试会通过 ipmi.NewFakeClient 注入，若实现只在 ipmi 包测试文件里，
// 跨包编译时 fakeClient 就没有该方法，能力断言必然失败（曾导致 web 层
// 「下次硬盘启动」用例误报 T-58）。

var _ BootDevOnce = (*fakeClient)(nil)

// scenario:
//
//	"bootfail"     —— 下发即被 BMC 拒绝（T-58）
//	"bootmismatch" —— 下发成功但读回不是 hdd（验证"不把已下发当已生效"）
//	其它           —— 下发成功且读回 hdd
func (f *fakeClient) SetBootDevOnce(device string) error {
	if device != "hdd" {
		return newErr(CodeCompletion)
	}
	if f.scenario == "bootfail" {
		return newErr(CodeCompletion)
	}
	return nil
}

func (f *fakeClient) BootDev() (string, error) {
	if f.scenario == "bootmismatch" {
		return "pxe", nil
	}
	return "hdd", nil
}
