package pxe

import (
	"testing"
)

// 纯文本应答模板的格式校验：模板本身与 OS 无关（同一模板可被多个方案的 OS 引用），
// 只在合成引导链时按「模板自带的显式格式」校验兼容性；绝不按 OS 反推格式。
//   - preseed 服务 Debian / Ubuntu 的 d-i → 其它 OS 一律 T-113
//   - autoinstall / unattend 的单文件正文接不上各自链路 → 一律 T-113
//   - kickstart 保持历史口径（老 ubuntu + 纯文本 ks 仍按原链路渲染，零回归）
func TestPrepareInstall_AnswerFormatOSGuard(t *testing.T) {
	cases := []struct {
		name     string
		osType   string
		template string
		body     string
		wantCode string
	}{
		{"preseed 配麒麟", "kylin", "preseed", "d-i debian-installer/locale string zh_CN\n", CodeAnswerFormatOSMismatch},
		{"preseed 配 Ubuntu", "ubuntu", "preseed", "d-i debian-installer/locale string zh_CN\n", ""},
		{"preseed 配 Debian", "debian", "preseed", "d-i debian-installer/locale string zh_CN\n", ""},
		{"纯文本 autoinstall", "ubuntu", "autoinstall", "autoinstall:\n  version: 1\n", CodeAnswerFormatOSMismatch},
		{"纯文本 unattend", "windows", "unattend", "<?xml version=\"1.0\"?><unattend/>\n", CodeAnswerFormatOSMismatch},
		{"kickstart 配麒麟", "kylin", "kickstart", "# legacy\ntext\n", ""},
		// 老口径：ubuntu + 纯文本 kickstart 历史模板不因新校验被判死
		{"kickstart 配 Ubuntu（历史口径）", "ubuntu", "kickstart", "install text\n", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir, m := newInstallService(t)
			putInstallBaseArtifacts(t, dir, m)
			in := defaultInstallInput()
			in.OSType, in.Template, in.AnswerBody = tc.osType, tc.template, tc.body
			_, err := s.PrepareInstall(in)
			if tc.wantCode == "" {
				if err != nil {
					t.Fatalf("应通过，得到错误: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("应被拒绝（%s），却成功备料", tc.wantCode)
			}
			if code := AsCode(err); code != tc.wantCode {
				t.Fatalf("错误码应为 %s，得到 %s（%v）", tc.wantCode, code, err)
			}
		})
	}
}

// 按名字预览骨架（AnswerBody 为空）不参与格式校验：模板渲染面板要能预览任意一份内置模板。
func TestPrepareInstall_EmptyAnswerBodySkipsFormatGuard(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.OSType, in.Template, in.AnswerBody = "kylin", "preseed", ""
	if _, err := s.PrepareInstall(in); err != nil {
		t.Fatalf("空正文模板不应被格式校验拦住: %v", err)
	}
}
