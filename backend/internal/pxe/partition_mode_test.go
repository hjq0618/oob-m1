package pxe

import (
	"strings"
	"testing"
)

func varsWith(extra map[string]string) map[string]string {
	v := profileVars()
	for k, val := range extra {
		v[k] = val
	}
	return v
}

func TestAnswerFamily_Classify(t *testing.T) {
	cases := []struct {
		name string
		c    profileConfig
		want string
	}{
		{"windows", profileConfig{TargetOS: "windows"}, FamilyWindows},
		{"el6", profileConfig{TargetOS: "centos-rhel", OSVersion: "6.8"}, FamilyEl6},
		{"el7plus", profileConfig{TargetOS: "centos-rhel", OSVersion: "7.9"}, FamilyEl7Plus},
		{"centos 版本留空兜底 el7plus", profileConfig{TargetOS: "centos-rhel"}, FamilyEl7Plus},
		{"kylin", profileConfig{TargetOS: "kylin"}, FamilyEl7Plus},
		{"uos", profileConfig{TargetOS: "uos"}, FamilyEl7Plus},
		{"ubuntu preseed", profileConfig{TargetOS: "ubuntu", AnswerFormat: "preseed"}, FamilyUbuntuPreseed},
		{"ubuntu autoinstall", profileConfig{TargetOS: "ubuntu"}, FamilyUbuntuAuto},
		{"debian preseed", profileConfig{TargetOS: "debian", AnswerFormat: "preseed"}, FamilyDebianPreseed},
	}
	for _, tc := range cases {
		if got := answerFamily(tc.c); got != tc.want {
			t.Fatalf("%s: answerFamily=%s want %s", tc.name, got, tc.want)
		}
	}
}

func TestPartitionMode_LegacyMapping(t *testing.T) {
	// 旧 body：无 lvm → auto_plain；勾选 lvm → auto_lvm。
	plain := mustRenderProfile(t, []byte(`{"__fmt":"profile","target_os":"centos-rhel","root_password":"S3cret!Pass"}`))
	if strings.Contains(string(plain), "autopart") || !strings.Contains(string(plain), "part /boot") || !strings.Contains(string(plain), "part / --fstype=xfs") {
		t.Fatalf("旧 auto body 应映射为产品自算的标准分区:\n%s", plain)
	}

	// 旧 lvm 勾选按既有口径走表单分区分支（零回归）；显式 auto_lvm 见矩阵测试。

	// 旧 custom + custom_part → advanced，片段原样白名单放行。
	adv := mustRenderProfile(t, []byte(`{"__fmt":"profile","target_os":"centos-rhel","partition":"custom",`+
		`"custom_part":"part /boot --fstype=xfs --size=1024\nlogvol / --vgname=vg0 --size=51200 --name=root",`+
		`"root_password":"S3cret!Pass"}`))
	if !strings.Contains(string(adv), "logvol / --vgname=vg0 --size=51200 --name=root") {
		t.Fatalf("旧 custom_part 应映射 advanced:\n%s", adv)
	}
}

func TestKickstart_PartitionMatrix(t *testing.T) {
	// el7plus：plain / lvm 都由产品自算几何，不再调用安装器 autopart。
	plain7 := mustRenderProfile(t, []byte(`{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"auto_plain","root_password":"S3cret!Pass"}`))
	if strings.Contains(string(plain7), "autopart") || !strings.Contains(string(plain7), "part /boot --fstype=xfs --size=1024") {
		t.Fatalf("el7plus auto_plain:\n%s", plain7)
	}
	lvm7 := mustRenderProfile(t, []byte(`{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"auto_lvm","root_password":"S3cret!Pass"}`))
	if strings.Contains(string(lvm7), "autopart") || !strings.Contains(string(lvm7), "part pv.01 --size=1 --grow") || !strings.Contains(string(lvm7), "logvol / --vgname=vg0") {
		t.Fatalf("el7plus auto_lvm:\n%s", lvm7)
	}

	// el6（真机核实 OL6.10 / anaconda 13.21.263）：`autopart --nolvm` 不被识别，
	// 安装器解析 kickstart 直接报错停机；裸 autopart 又默认建 LVM。故 auto_plain
	// 必须显式渲染标准分区，不能再出现 autopart。
	plain6, err := renderProfileAnswer([]byte(`{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"auto_plain","root_password":"S3cret!Pass"}`),
		varsWith(map[string]string{"os_version": "6.8"}))
	if err != nil {
		t.Fatalf("el6 auto_plain 渲染失败: %v", err)
	}
	if strings.Contains(string(plain6), "autopart") {
		t.Fatalf("el6 auto_plain 不得使用 autopart（默认 LVM）:\n%s", plain6)
	}
	for _, want := range []string{
		"part /boot --fstype=ext4 --size=1024",
		"part swap --fstype=swap --size=2048",
		"part / --fstype=ext4 --size=1024 --grow",
	} {
		if !strings.Contains(string(plain6), want) {
			t.Fatalf("el6 auto_plain 缺少标准分区指令 %q:\n%s", want, plain6)
		}
	}
	lvm6, err := renderProfileAnswer([]byte(`{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"auto_lvm","root_password":"S3cret!Pass"}`),
		varsWith(map[string]string{"os_version": "6.8"}))
	if err != nil {
		t.Fatalf("el6 auto_lvm 渲染失败: %v", err)
	}
	if strings.Contains(string(lvm6), "autopart") || !strings.Contains(string(lvm6), "part pv.01 --size=1 --grow") {
		t.Fatalf("el6 auto_lvm 应输出产品自算 LVM 几何:\n%s", lvm6)
	}
}

func TestValidatePartition_RejectsConflicts(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{"自动档携带表单尺寸", `{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"auto_plain","root_size":"20","root_password":"pw"}`},
		{"KS 族夹带 yaml 片段", `{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"advanced","custom_storage":"storage:\n  disks: []","root_password":"pw"}`},
		{"autopart 与 volgroup 并存", `{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"advanced","custom_storage":"autopart\nvolgroup vg0 pv.01","root_password":"pw"}`},
		{"autoinstall 夹带 logvol", `{"__fmt":"profile","target_os":"ubuntu","partition_mode":"advanced","custom_storage":"logvol / --vgname=vg0 --size=1024 --name=root","root_password":"pw"}`},
		{"非法模式枚举", `{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"bogus","root_password":"pw"}`},
	}
	for _, tc := range cases {
		_, err := renderProfileAnswer([]byte(tc.body), profileVars())
		if err == nil || AsCode(err) != CodeTemplate {
			t.Fatalf("%s 应返回 T-79，实际 err=%v", tc.name, err)
		}
	}
}

func TestAutoinstall_CustomPlainStorage(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"ubuntu","partition_mode":"custom_plain",` +
		`"boot_size":"2","root_size":"20","swap_size":"4","home_size":"8",` +
		`"hostname":"u-node","root_password":"Strg!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"  storage:",
		"    config:",
		"      - type: disk",
		"        size: 2048M",
		"        path: /boot",
		"        size: 20480M",
		"        path: /",
		"        fstype: swap",
		"        size: 8192M",
		"        path: /home",
	}, "Strg!2345")
	if strings.Contains(text, "      name: direct") {
		t.Fatalf("custom_plain 不应再输出 layout 段:\n%s", text)
	}
}

func TestAutoinstall_CustomPlainLVM(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"ubuntu","partition_mode":"custom_plain",` +
		`"lvm":true,"root_size":"30","hostname":"u-node","root_password":"Strg!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"      - type: lvm_volgroup",
		"        name: vg0",
		"      - type: lvm_partition",
		"        name: root",
		"        size: 30720M",
		"        volume: lv-root",
	}, "Strg!2345")
	if strings.Contains(text, "      name: lvm\n") {
		t.Fatalf("custom_plain+lvm 应输出逻辑卷结构而非 layout 段:\n%s", text)
	}
	// subiquity 的 lvm_volgroup.devices 必须挂分区 id；挂 format 的 id 会让
	// 它去读 Filesystem.size 并崩在 'Filesystem' object has no attribute 'size'。
	if !strings.Contains(text, "        devices: [part-pv]") {
		t.Fatalf("volgroup 的 devices 应为分区 id:\n%s", text)
	}
	if strings.Contains(text, "fstype: lvm") {
		t.Fatalf("autoinstall 不得再输出 fstype: lvm 的 format（PV 由 curtin 处理）:\n%s", text)
	}
}

func TestPreseed_CustomPlainRecipe(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed",` +
		`"partition_mode":"custom_plain","root_size":"20","home_size":"8",` +
		`"hostname":"p-node","root_password":"Strg!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"d-i partman-auto/method string regular",
		"d-i partman-auto/choose_recipe select oob-plan",
		"oob-plan ::",
		"20480 20480 20480 ext4",
		"mountpoint{ / }",
		"mountpoint{ /home }",
	}, "Strg!2345")
	if !strings.Contains(text, "partman-auto/expert_recipe string") {
		t.Fatalf("custom_plain 应输出 expert_recipe:\n%s", text)
	}
}

func TestPreseed_CustomPlainLVM(t *testing.T) {
	body := []byte(`{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed",` +
		`"partition_mode":"custom_plain","lvm":true,"root_size":"20","swap_size":"4",` +
		`"hostname":"p-node","root_password":"Strg!2345"}`)
	text := assertRenderedLines(t, mustRenderProfile(t, body), []string{
		"d-i partman-auto/method string lvm",
		"oob-plan-lvm ::",
		"method{ lvm }",
		"in_vg{ vg0 }",
		"lvmok{ }",
		"lv_name{ root }",
		"lv_name{ swap }",
		"d-i partman-lvm/device_remove_lvm boolean true",
		"d-i partman-lvm/confirm boolean true",
		"d-i partman-lvm/confirm_nooverwrite boolean true",
	}, "Strg!2345")
	if strings.Contains(text, "oob-plan ::") {
		t.Fatalf("LVM 应使用 oob-lvm 配方:\n%s", text)
	}
}

func TestValidatePartition_GluedLogvolMountpoint(t *testing.T) {
	// 真机缺陷：`logvol /--vgname=vg0`（挂载点与选项粘在一起）会让 anaconda 33.19
	// 报 "the following arguments are required: --vgname" 直接停机，必须在备料阶段拒绝。
	glued := `{"__fmt":"profile","target_os":"kylin","partition_mode":"advanced",` +
		`"custom_storage":"part pv.01 --size=1 --grow\nvolgroup vg0 pv.01\n` +
		`logvol /--vgname=vg0 --percent=100 --grow --name=root",` +
		`"root_password":"pw"}`
	if _, err := renderProfileAnswer([]byte(glued), profileVars()); err == nil || AsCode(err) != CodeTemplate {
		t.Fatalf("挂载点粘连应拒绝，实际 err=%v", err)
	}
}

func TestValidatePartition_PercentOverflow(t *testing.T) {
	// 同 VG 内 60%+60% > 100% → V5 拒绝。
	over := `{"__fmt":"profile","target_os":"kylin","partition_mode":"advanced",` +
		`"custom_storage":"part pv.01 --size=1 --grow\nvolgroup vg0 pv.01\n` +
		`logvol / --vgname=vg0 --percent=60 --name=root\n` +
		`logvol /home --vgname=vg0 --percent=60 --name=home",` +
		`"root_password":"pw"}`
	_, err := renderProfileAnswer([]byte(over), profileVars())
	if err == nil || AsCode(err) != CodeTemplate {
		t.Fatalf("percent 合计 120 应拒绝，实际 err=%v", err)
	}

	// 60%+30% = 90% 合法。
	ok := `{"__fmt":"profile","target_os":"kylin","partition_mode":"advanced",` +
		`"custom_storage":"part pv.01 --size=1 --grow\nvolgroup vg0 pv.01\n` +
		`logvol / --vgname=vg0 --percent=60 --name=root\n` +
		`logvol /home --vgname=vg0 --percent=30 --name=home",` +
		`"root_password":"pw"}`
	if _, err := renderProfileAnswer([]byte(ok), profileVars()); err != nil {
		t.Fatalf("percent 合计 90 应放行，实际 err=%v", err)
	}
}

func TestValidatePartition_ExplicitCustomWithoutSizes(t *testing.T) {
	// 显式选 custom_plain 但一项尺寸都没给 → V6 拒绝。
	body := []byte(`{"__fmt":"profile","target_os":"kylin","partition_mode":"custom_plain",` +
		`"root_password":"pw"}`)
	if _, err := renderProfileAnswer(body, profileVars()); err == nil || AsCode(err) != CodeTemplate {
		t.Fatalf("显式 custom_plain 无尺寸应拒绝，实际 err=%v", err)
	}

	// 旧 body partition=custom 且无尺寸：按「根分区用满剩余」放行（零回归）。
	legacy := []byte(`{"__fmt":"profile","target_os":"kylin","partition":"custom",` +
		`"root_password":"pw"}`)
	if _, err := renderProfileAnswer(legacy, profileVars()); err != nil {
		t.Fatalf("旧 custom 空尺寸应放行，实际 err=%v", err)
	}
}

func TestAdvancedTemplates_DualCommentEl7Plus(t *testing.T) {
	if !strings.Contains(AdvancedTemplateEl7PlusLVM, "--percent=100 --grow") {
		t.Fatal("el7plus 模板应启用百分比占满方案")
	}
	if !strings.Contains(AdvancedTemplateEl7PlusLVM, "# logvol / --vgname=vg0 --size=51200") {
		t.Fatal("el7plus 模板应注释保留固定 50G 备选方案")
	}
	if !strings.Contains(AdvancedTemplateEl6LVM, "--size=51200") {
		t.Fatal("el6 模板应使用固定 size")
	}
	if strings.Contains(AdvancedTemplateEl6LVM, "--percent") {
		t.Fatal("el6 模板不应使用 --percent")
	}
}

// TestValidatePartition_AdvancedUEFIRequiresESP 锁定 T-138 弱校验：
// UEFI + advanced 片段没有 ESP 关键行时提前拒绝，BIOS 不受影响，注释不算数。
func TestValidatePartition_AdvancedUEFIRequiresESP(t *testing.T) {
	render := func(body string) error {
		_, err := renderProfileAnswer([]byte(body), profileVars())
		return err
	}

	// 1) KS + UEFI + 有 ESP：放行。
	ksESP := `{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"advanced","firmware":"uefi",` +
		`"custom_storage":"part /boot/efi --fstype=efi --size=512\npart / --fstype=xfs --size=1024 --grow",` +
		`"root_password":"pw"}`
	if err := render(ksESP); err != nil {
		t.Fatalf("KS UEFI 带 ESP 片段应放行，实际 err=%v", err)
	}

	// 2) KS + UEFI + 漏写 ESP：T-138。
	ksNoESP := `{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"advanced","firmware":"uefi",` +
		`"custom_storage":"part /boot --fstype=xfs --size=1024\npart / --fstype=xfs --size=1024 --grow",` +
		`"root_password":"pw"}`
	if err := render(ksNoESP); AsCode(err) != CodePartitionAdvancedNoESP {
		t.Fatalf("KS UEFI 漏写 ESP 应 T-138，实际 err=%v", err)
	}

	// 3) KS + UEFI，ESP 只在注释里：T-138（注释不算数）。
	ksCommentESP := `{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"advanced","firmware":"uefi",` +
		`"custom_storage":"# part /boot/efi --fstype=efi --size=512\npart / --fstype=xfs --size=1024 --grow",` +
		`"root_password":"pw"}`
	if err := render(ksCommentESP); AsCode(err) != CodePartitionAdvancedNoESP {
		t.Fatalf("ESP 只在注释里应 T-138，实际 err=%v", err)
	}

	// 4) 同一片段改 BIOS：放行（BIOS 不需要 ESP，零回归）。
	ksBIOS := `{"__fmt":"profile","target_os":"centos-rhel","partition_mode":"advanced","firmware":"bios",` +
		`"custom_storage":"part /boot --fstype=xfs --size=1024\npart / --fstype=xfs --size=1024 --grow",` +
		`"root_password":"pw"}`
	if err := render(ksBIOS); err != nil {
		t.Fatalf("BIOS advanced 无 ESP 应放行，实际 err=%v", err)
	}

	// 5) Debian preseed + UEFI：expert_recipe 里 efi /boot/efi 放行，缺 efi 报 T-138。
	psESP := `{"__fmt":"profile","target_os":"debian","answer_format":"preseed","partition_mode":"advanced","firmware":"uefi",` +
		`"custom_storage":"d-i partman-auto/method string regular\nd-i partman-auto/expert_recipe string oob-adv :: 512 512 512 efi /boot/efi . 1024 1024 1024 ext4 /boot . 2048 2048 2048 swap . 2000 3000 -1 ext4 / .",` +
		`"root_password":"pw"}`
	if err := render(psESP); err != nil {
		t.Fatalf("preseed UEFI 带 efi 配方应放行，实际 err=%v", err)
	}
	psNoESP := `{"__fmt":"profile","target_os":"debian","answer_format":"preseed","partition_mode":"advanced","firmware":"uefi",` +
		`"custom_storage":"d-i partman-auto/method string regular\nd-i partman-auto/expert_recipe string oob-adv :: 1024 1024 1024 ext4 /boot . 2048 2048 2048 swap . 2000 3000 -1 ext4 / .",` +
		`"root_password":"pw"}`
	if err := render(psNoESP); AsCode(err) != CodePartitionAdvancedNoESP {
		t.Fatalf("preseed UEFI 缺 efi 应 T-138，实际 err=%v", err)
	}

	// 6) SUSE AutoYaST + UEFI：XML 里有 /boot/efi 挂载放行；XML 注释里的不算数。
	suseESP := `{"__fmt":"profile","target_os":"suse","partition_mode":"advanced","firmware":"uefi",` +
		`"custom_storage":"<partition><mount>/boot/efi</mount><filesystem>vfat</filesystem><size>512</size></partition><partition><mount>/</mount><filesystem>ext4</filesystem><size>max</size></partition>",` +
		`"root_password":"pw"}`
	if err := render(suseESP); err != nil {
		t.Fatalf("SUSE UEFI 带 /boot/efi 应放行，实际 err=%v", err)
	}
	suseCommentESP := `{"__fmt":"profile","target_os":"suse","partition_mode":"advanced","firmware":"uefi",` +
		`"custom_storage":"<!-- <partition><mount>/boot/efi</mount></partition> --><partition><mount>/</mount><filesystem>ext4</filesystem><size>max</size></partition><partition><mount>swap</mount><filesystem>swap</filesystem><size>2048</size></partition>",` +
		`"root_password":"pw"}`
	if err := render(suseCommentESP); AsCode(err) != CodePartitionAdvancedNoESP {
		t.Fatalf("SUSE ESP 只在 XML 注释里应 T-138，实际 err=%v", err)
	}
}
