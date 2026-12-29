package pxe

// install_codes_test.go —— F-10 拆码后的专属错误码回归（T-101 / T-102 / T-104 / T-105）。
// 断言口径：只断言「错误码 + 触发维度」，不把期望值迁就当前实现；T-103（方案 OS ≠ 应答 OS）
// 由 TestPrepareInstall_EffectiveOSAndISOSha12/TargetOS_conflicts_with_answer_body_is_rejected 覆盖。

import (
	"testing"
)

// markMediaOSKey 把清单中指定 iso-image 条目的归类 os_key 改写为给定值。
func markMediaOSKey(t *testing.T, m *Manifest, name, osKey string) {
	t.Helper()
	for i := range m.Items {
		if m.Items[i].Name == name {
			m.Items[i].OSKey = osKey
			return
		}
	}
	t.Fatalf("清单中未找到介质条目 %q", name)
}

// T-102：显式给出的非法 DHCP 模式必须专属拒绝，不再归一 T-85。
func TestPrepareInstall_CodeDHCPModeIllegal(t *testing.T) {
	s, _, _ := newInstallService(t)
	in := defaultInstallInput()
	in.DHCPMode = "auto" // 不在 standalone / proxy / off 白名单
	if _, err := s.PrepareInstall(in); AsCode(err) != CodeDHCPModeInvalid {
		t.Fatalf("非法 DHCP 模式应归一 CodeDHCPModeInvalid(T-102)，得到 %q (err=%v)", AsCode(err), err)
	}
}

// T-104：人工补的版本含空白必须专属拒绝（版本现在只从介质取，校验点已从
// PrepareInstall 迁到介质列表「补版本」入口），并提示可照抄的连字符写法。
func TestSetManualISOMeta_CodeOSVersionSpace(t *testing.T) {
	s, _, _ := newInstallService(t)
	if _, err := s.SetManualISOMeta("625044388ee6", 0, "V10 SP3"); AsCode(err) != CodeOSVersionSpace {
		t.Fatalf("版本号含空格应归一 CodeOSVersionSpace(T-104)，得到 %q (err=%v)", AsCode(err), err)
	}
}

// T-125：人工版本为空或含非法字符（斜杠以外不可能出现的符号）必须专属拒绝。
func TestSetManualISOMeta_CodeMediaVersionInvalid(t *testing.T) {
	s, _, _ := newInstallService(t)
	for _, v := range []string{"", "  ", "V10*SP3"} {
		if _, err := s.SetManualISOMeta("625044388ee6", 0, v); AsCode(err) != CodeMediaVersionInvalid {
			t.Fatalf("非法版本 %q 应归一 CodeMediaVersionInvalid(T-125)，得到 %q", v, AsCode(err))
		}
	}
}

// T-105：清单已有已归类介质、但都与目标 OS 不匹配时，自动模式必须拒绝，
// 绝不静默取清单第一条（F-01 新契约）。
func TestPrepareInstall_CodeMediaNoMatch(t *testing.T) {
	s, dir, m := newInstallService(t)
	const winISO = "iso/cccccccccccc/windows.iso"
	putArtifact(t, dir, m, winISO, "iso-image", []byte("FAKE-WIN-ISO\n"), true)
	markMediaOSKey(t, m, winISO, "windows")

	in := defaultInstallInput() // OSType=ubuntu，未显式选介质（自动匹配）
	if _, err := s.PrepareInstall(in); AsCode(err) != CodeMediaNoMatch {
		t.Fatalf("无匹配介质应归一 CodeMediaNoMatch(T-105)，得到 %q (err=%v)", AsCode(err), err)
	}
}

// T-101：显式锁定的介质已归类 os_key 与目标 OS 不一致时必须拒绝。
func TestPrepareInstall_CodeOSMediaMismatch(t *testing.T) {
	s, dir, m := newInstallService(t)
	const winISO = "iso/cccccccccccc/windows.iso"
	putArtifact(t, dir, m, winISO, "iso-image", []byte("FAKE-WIN-ISO\n"), true)
	markMediaOSKey(t, m, winISO, "windows")

	in := defaultInstallInput() // OSType=ubuntu
	in.ISOSha12 = "cccccccccccc"
	if _, err := s.PrepareInstall(in); AsCode(err) != CodeOSMediaMismatch {
		t.Fatalf("介质 os_key 错配应归一 CodeOSMediaMismatch(T-101)，得到 %q (err=%v)", AsCode(err), err)
	}
}

// 收紧自查：清单为空（无任何 iso-image）时走老链路，不得误报 T-105；
// 未归类老介质（osKey=""）同样回退老链路，不被当作「无匹配」拒绝。
func TestResolveInstallMedia_EmptyAndLegacyNotRejected(t *testing.T) {
	_, dir, m := newInstallService(t)

	// 空清单：返回空 sha12、无错误。
	sha, _, warn, err := resolveInstallMedia(m, dir, "ubuntu", "")
	if err != nil || sha != "" || warn != "" {
		t.Fatalf("空清单应走老链路，得到 sha=%q warn=%q err=%v", sha, warn, err)
	}

	// 一条未归类老介质：回退空 sha12、不告警、不拒绝。
	const legacyISO = "iso/dddddddddddd/legacy.iso"
	putArtifact(t, dir, m, legacyISO, "iso-image", []byte("FAKE-LEGACY\n"), true)
	sha, _, warn, err = resolveInstallMedia(m, dir, "ubuntu", "")
	if err != nil || sha != "" || warn != "" {
		t.Fatalf("未归类老介质应回退老链路，得到 sha=%q warn=%q err=%v", sha, warn, err)
	}
}
