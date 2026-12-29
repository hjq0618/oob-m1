package pxe

// install_spec_test.go —— F-06 预览/下发等价性回归。
// 口径：同一组输入，PrepareInstall（commit=true，落盘+登记准入）与 PreviewInstall
// （commit=false，dry-run）必须由同一个 PlanFromSpec 计算出逐字段相等的计划：
// kernel/initrd/loader/BaseURL/InstallURL/AnswerName/MenuName/ChainName 全部一致，
// 不允许「预览看到的内核/源/应答键」与实际下发分叉。

import (
	"strings"
	"testing"
)

// previewEquivalentFields 逐字段比对预览计划与下发计划的可复用产物键/URL。
func previewEquivalentFields(t *testing.T, committed, preview InstallPlan) {
	t.Helper()
	fields := map[string]struct {
		committed string
		preview   string
	}{
		"KernelName":  {committed.KernelName, preview.KernelName},
		"InitrdName":  {committed.InitrdName, preview.InitrdName},
		"LoaderName":  {committed.LoaderName, preview.LoaderName},
		"BaseURL":     {committed.BaseURL, preview.BaseURL},
		"InstallURL":  {committed.InstallURL, preview.InstallURL},
		"AnswerName":  {committed.AnswerName, preview.AnswerName},
		"MenuName":    {committed.MenuName, preview.MenuName},
		"ChainName":   {committed.ChainName, preview.ChainName},
		"TargetChain": {committed.TargetChainName, preview.TargetChainName},
	}
	for name, v := range fields {
		if v.committed != v.preview {
			t.Errorf("字段 %s 预览/下发不一致：下发=%q 预览=%q", name, v.committed, v.preview)
		}
	}
}

// 显式介质锁定：预览与下发必须选中同一 sha12 介质，kernel/initrd/install 源/应答键逐字段相等。
func TestPreviewInstall_EquivalentToPrepareInstall_ExplicitMedia(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("SELF-AUTHORED-TEST-LOADER\n"), true)

	const isoCentos = "iso/4b257cb5418e/centos.iso"
	putArtifact(t, dir, m, isoCentos, "iso-image", []byte("FAKE-CENTOS-ISO\n"), true)
	markMediaOSKey(t, m, isoCentos, "centos-rhel")
	putArtifact(t, dir, m, "iso/4b257cb5418e/vmlinuz", "kernel", []byte("FAKE-CENTOS-KERNEL\n"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/initrd.img", "initrd", []byte("FAKE-CENTOS-INITRD\n"), true)

	in := InstallInput{
		TargetOS:   "centos-rhel",
		OSVersion:  "7.9",
		Template:   "kickstart",
		TargetIP:   "192.168.17.222",
		Gateway:    "192.168.17.1",
		Netmask:    "255.255.255.0",
		Hostname:   "qa-m03",
		NextServer: "192.168.17.5",
		DHCPMode:   "proxy",
		ISOSha12:   "4b257cb5418e",
	}

	committed, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("PrepareInstall 失败: %v", err)
	}
	preview, err := s.PreviewInstall(in)
	if err != nil {
		t.Fatalf("PreviewInstall 失败: %v", err)
	}
	previewEquivalentFields(t, committed, preview)

	// 显式锁定键必须落在选中的内核目录前缀上。
	if !strings.HasPrefix(committed.KernelName, "iso/4b257cb5418e/") {
		t.Errorf("下发内核未锁定显式介质目录: %q", committed.KernelName)
	}
	if !strings.HasPrefix(preview.KernelName, "iso/4b257cb5418e/") {
		t.Errorf("预览内核未锁定显式介质目录: %q", preview.KernelName)
	}
}

// 多介质自动匹配：两份同 os_key 介质时，预览与下发必须命中同一份（与 F-01 自动匹配
// 共用 resolveInstallMedia 同一段逻辑），且都给出多命中告警。
func TestPreviewInstall_EquivalentToPrepareInstall_MultiMediaAutoMatch(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("SELF-AUTHORED-TEST-LOADER\n"), true)

	const isoA = "iso/4b257cb5418e/centos.iso"
	const isoB = "iso/625044388ee6/ol.iso"
	putArtifact(t, dir, m, isoA, "iso-image", []byte("FAKE-CENTOS-A\n"), true)
	markMediaOSKey(t, m, isoA, "centos-rhel")
	putArtifact(t, dir, m, "iso/4b257cb5418e/vmlinuz", "kernel", []byte("FAKE-KERNEL-A\n"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/initrd.img", "initrd", []byte("FAKE-INITRD-A\n"), true)

	putArtifact(t, dir, m, isoB, "iso-image", []byte("FAKE-OL-B\n"), true)
	markMediaOSKey(t, m, isoB, "centos-rhel")
	putArtifact(t, dir, m, "iso/625044388ee6/vmlinuz", "kernel", []byte("FAKE-KERNEL-B\n"), true)
	putArtifact(t, dir, m, "iso/625044388ee6/initrd.img", "initrd", []byte("FAKE-INITRD-B\n"), true)

	in := InstallInput{
		TargetOS:   "centos-rhel",
		OSVersion:  "7.9",
		Template:   "kickstart",
		TargetIP:   "192.168.17.222",
		Gateway:    "192.168.17.1",
		Netmask:    "255.255.255.0",
		Hostname:   "qa-m03",
		NextServer: "192.168.17.5",
		DHCPMode:   "proxy",
		// 不带 ISOSha12：走自动匹配。
	}

	committed, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("PrepareInstall 失败: %v", err)
	}
	preview, err := s.PreviewInstall(in)
	if err != nil {
		t.Fatalf("PreviewInstall 失败: %v", err)
	}
	previewEquivalentFields(t, committed, preview)

	// 两份同 OS 介质命中：预览与下发都必须给出多命中告警，且选中同一份介质目录。
	if !containsWarning(committed.Warnings, "份与") {
		t.Errorf("下发缺少多介质命中告警: %v", committed.Warnings)
	}
	if !containsWarning(preview.Warnings, "份与") {
		t.Errorf("预览缺少多介质命中告警: %v", preview.Warnings)
	}
	if committed.KernelName != preview.KernelName {
		t.Errorf("多介质自动匹配预览/下发选中了不同介质: 下发=%q 预览=%q", committed.KernelName, preview.KernelName)
	}
}

func containsWarning(ws []string, frag string) bool {
	for _, w := range ws {
		if strings.Contains(w, frag) {
			return true
		}
	}
	return false
}

// TestSpecHostnameFromProfileAnswer 锁定主机名事实源优先级：本次表单填写 >
// 方案 profile 正文里的 hostname > 兜底 oob-node。回归背景是表单留空时默认值
// 把方案里的 node1 覆盖掉，装完机器名与方案不一致。
func TestSpecHostnameFromProfileAnswer(t *testing.T) {
	s, _, _ := newInstallService(t)

	body := `{"__fmt":"profile","target_os":"kylin","hostname":"node1","ip_mode":"static"}`
	cases := []struct {
		name  string
		in    InstallInput
		wwant string
	}{
		{"方案值作默认", InstallInput{TargetOS: "kylin", Template: "kickstart", AnswerBody: body, TargetIP: "192.168.17.222", Gateway: "192.168.17.2", DHCPMode: "off"}, "node1"},
		{"表单值优先", InstallInput{TargetOS: "kylin", Template: "kickstart", AnswerBody: body, Hostname: "qa-m03", TargetIP: "192.168.17.222", Gateway: "192.168.17.2", DHCPMode: "off"}, "qa-m03"},
		{"纯文本无方案值", InstallInput{TargetOS: "kylin", Template: "kickstart", AnswerBody: "network --bootproto=dhcp --hostname=@HOSTNAME@", TargetIP: "192.168.17.222", Gateway: "192.168.17.2", DHCPMode: "off"}, "oob-node"},
		{"方案未配主机名", InstallInput{TargetOS: "kylin", Template: "kickstart", AnswerBody: `{"__fmt":"profile","target_os":"kylin"}`, TargetIP: "192.168.17.222", Gateway: "192.168.17.2", DHCPMode: "off"}, "oob-node"},
	}
	for _, c := range cases {
		c := c
		t.Run(c.name, func(t *testing.T) {
			spec, err := s.SpecFromInput(c.in)
			if err != nil {
				t.Fatalf("SpecFromInput: %v", err)
			}
			if spec.Hostname != c.wwant {
				t.Fatalf("主机名应为 %q，实际 %q", c.wwant, spec.Hostname)
			}
		})
	}
}

// 结构化模板的 netmask 必须同时进入应答与内核 ip=，不能出现一边 /22、一边 /24。
func TestSpecNetmaskFromProfileDrivesKernel(t *testing.T) {
	s, _, _ := newInstallService(t)
	body := `{"__fmt":"profile","target_os":"kylin","hostname":"n1","ip_mode":"static",` +
		`"static_ip":"192.168.16.5","netmask":"255.255.252.0","gateway":"192.168.16.1",` +
		`"dns":"192.168.16.1","root_password":"Net!2345"}`
	in := defaultInstallInput()
	in.TargetOS = "kylin"
	in.TargetIP = "192.168.16.5"
	in.Gateway = "192.168.16.1"
	in.Netmask = "255.255.255.0" // 准入侧旧默认值，必须被模板 /22 覆盖
	in.Hostname = "n1"
	in.AnswerBody = body
	in.DHCPMode = "off"

	spec, err := s.SpecFromInput(in)
	if err != nil {
		t.Fatalf("SpecFromInput: %v", err)
	}
	if spec.Netmask != "255.255.252.0" || !spec.NetmaskFromProfile {
		t.Fatalf("模板掩码未生效: netmask=%q fromProfile=%v", spec.Netmask, spec.NetmaskFromProfile)
	}
	got, err := compositeImgargsNet(spec.DHCPMode, spec.TargetIP, spec.Gateway, spec.Netmask)
	if err != nil {
		t.Fatalf("compositeImgargsNet: %v", err)
	}
	if !strings.Contains(got, ":255.255.252.0") {
		t.Fatalf("内核 ip= 未使用模板 /22 掩码: %q", got)
	}

	// 老模板没有 netmask：继续采用准入目标值，行为不变。
	legacy := `{"__fmt":"profile","target_os":"kylin","hostname":"n1","ip_mode":"static",` +
		`"static_ip":"192.168.16.5","gateway":"192.168.16.1","dns":"192.168.16.1",` +
		`"root_password":"Net!2345"}`
	in.AnswerBody = legacy
	in.Netmask = "255.255.252.0"
	spec, err = s.SpecFromInput(in)
	if err != nil {
		t.Fatalf("SpecFromInput legacy: %v", err)
	}
	if spec.Netmask != "255.255.252.0" || spec.NetmaskFromProfile {
		t.Fatalf("无模板掩码时应沿用准入掩码: netmask=%q fromProfile=%v", spec.Netmask, spec.NetmaskFromProfile)
	}
}
