package pxe

import (
	"encoding/xml"
	"io"
	"strings"
	"testing"
)

func TestSUSEKernelArtifactNames(t *testing.T) {
	if got := artifactKind("linux"); got != "kernel" {
		t.Fatalf("SUSE 内核 linux 应归 kernel，得到 %q", got)
	}
	if got := artifactKind("initrd"); got != "initrd" {
		t.Fatalf("SUSE initrd 应归 initrd，得到 %q", got)
	}
	if name, ok := safeArtifactName("linux"); !ok || name != "linux" {
		t.Fatalf("SUSE 内核文件名 linux 必须进入 ISO 白名单: %q %v", name, ok)
	}
}

// TestRenderSUSEAutoYaSTAnswer 固化 SUSE 的应答口径：AutoYaST XML、独立节点、
// SUSE pattern、SHA512-crypt 口令，绝不出现 kickstart/preseed 的关键字。
func TestRenderSUSEAutoYaSTAnswer(t *testing.T) {
	const body = `{"__fmt":"profile","target_os":"suse","answer_format":"autoyast",` +
		`"ip_mode":"static","static_ip":"192.168.10.20","netmask":"255.255.252.0",` +
		`"gateway":"192.168.10.1","dns":"192.168.10.1","hostname":"suse-node",` +
		`"partition_mode":"custom_plain","boot_size":"1","swap_size":"8","root_size":"40",` +
		`"locale":"zh_CN.UTF-8","keyboard":"cn","timezone":"Asia/Shanghai",` +
		`"desktop":"suse-desktop","root_password":"S!2345"}`
	vars := map[string]string{
		"install_url": "http://192.168.10.5:8081/iso/abcdef123456/",
		"hostname":    "suse-node",
		"target_ip":   "192.168.10.20",
		"netmask":     "255.255.252.0",
		"os_version":  "15",
	}
	out, err := renderProfileAnswer([]byte(body), vars)
	if err != nil {
		t.Fatalf("SUSE AutoYaST 渲染失败: %v", err)
	}
	got := string(out)
	for _, want := range []string{
		`<profile xmlns="http://www.suse.com/1.0/yast2ns"`,
		"<language>zh_CN</language>",
		"<keyboard>",
		"<keymap>cn</keymap>",
		"<timezone>Asia/Shanghai</timezone>",
		"<routing>",
		"<destination>default</destination>",
		"<ipaddr>192.168.10.20</ipaddr>",
		"<netmask>255.255.252.0</netmask>",
		"<gateway>192.168.10.1</gateway>",
		"<device>eth0</device>",
		"<filesystem config:type=\"symbol\">ext4</filesystem>",
		"<partition_nr config:type=\"integer\">",
		"<mount>/boot</mount>",
		"<mount>/</mount>",
		// AutoYaST <size> 裸数字按字节解析，必须带 MB 单位，否则 /boot 只有 1 MiB。
		"<size>1024 MB</size>",
		"<size>8192 MB</size>",
		"<drive>",
		"<device>/dev/sda</device>",
		"<use>all</use>",
		"<partitions config:type=\"list\">",
		"<confirm config:type=\"boolean\">false</confirm>",
		"<final_reboot config:type=\"boolean\">true</final_reboot>",
		"<pattern>enhanced_base</pattern>",
		"<pattern>gnome_desktop</pattern>",
		"<username>root</username>",
		"<encrypted config:type=\"boolean\">true</encrypted>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("AutoYaST 缺 %q:\n%s", want, got)
		}
	}
	for _, bad := range []string{"inst.ks", "inst.repo", "preseed/url", "ubuntu-desktop", "partman", "<part "} {
		if strings.Contains(got, bad) {
			t.Fatalf("AutoYaST 不得含 %q:\n%s", bad, got)
		}
	}
	if !strings.Contains(got, "<user_password>$6$") {
		t.Fatalf("root 口令必须是 SHA512-crypt 密文:\n%s", got)
	}
	// 结构校验：整份文档必须能被 encoding/xml 解析到 EOF，且无残留占位符。
	dec := xml.NewDecoder(strings.NewReader(got))
	for {
		_, derr := dec.Token()
		if derr == io.EOF {
			break
		}
		if derr != nil {
			t.Fatalf("AutoYaST 不是合法 XML: %v\n%s", derr, got)
		}
	}
	if err := assertNoPlaceholder(out); err != nil {
		t.Fatalf("AutoYaST 残留占位符: %v", err)
	}
}

// auto_lvm 的几何由 PartitionPlan 决定：/boot 物理分区 + PV 上 swap/root。
// 断言 PV 只声明 lvm_group（不带挂载点）、卷组 drive 用 /dev/vg0、root 用 max。
func TestRenderSUSEAutoYaSTAnswer_AutoLVM(t *testing.T) {
	const body = `{"__fmt":"profile","target_os":"suse","partition_mode":"auto_lvm","hostname":"suse-node","root_password":"S!2345"}`
	vars := map[string]string{"install_url": "http://192.168.10.5:8081/iso/abcdef123456/", "hostname": "suse-node"}
	out, err := renderProfileAnswer([]byte(body), vars)
	if err != nil {
		t.Fatalf("SUSE auto_lvm 应能渲染: %v", err)
	}
	got := string(out)
	dec := xml.NewDecoder(strings.NewReader(got))
	for {
		_, derr := dec.Token()
		if derr == io.EOF {
			break
		}
		if derr != nil {
			t.Fatalf("auto_lvm 产物不是合法 XML: %v\n%s", derr, got)
		}
	}
	if err := assertNoPlaceholder(out); err != nil {
		t.Fatalf("auto_lvm 残留占位符: %v", err)
	}
	for _, want := range []string{
		"<lvm_group>vg0</lvm_group>",
		"<device>/dev/vg0</device>",
		`<type config:type="symbol">CT_LVM</type>`,
		"<lv_name>root</lv_name>",
		"<lv_name>swap</lv_name>",
		"<mount>/boot</mount>",
		"<mount>/</mount>",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("auto_lvm 产物缺 %q:\n%s", want, got)
		}
	}
}

func TestRenderSUSEAutoYaSTAnswer_AdvancedXML(t *testing.T) {
	const body = `{"__fmt":"profile","target_os":"suse","partition_mode":"advanced",` +
		`"hostname":"suse-node",` +
		`"custom_part":"<partition><mount>/</mount><filesystem>ext4</filesystem><size>max</size></partition>",` +
		`"root_password":"S!2345"}`
	vars := map[string]string{"install_url": "http://192.168.10.5:8081/iso/abcdef123456/", "hostname": "suse-node"}
	out, err := renderProfileAnswer([]byte(body), vars)
	if err != nil {
		t.Fatalf("合法 AutoYaST 片段渲染失败: %v", err)
	}
	if !strings.Contains(string(out), "<partitioning config:type=\"list\">\n    <drive>") ||
		!strings.Contains(string(out), "<partitions config:type=\"list\">\n<partition>") {
		t.Fatalf("advanced 片段未包进 drive/partitions:\n%s", out)
	}

	bad := `{"__fmt":"profile","target_os":"suse","partition_mode":"advanced",` +
		`"hostname":"suse-node",` +
		`"custom_part":"<partition><mount>/</mount>", "root_password":"S!2345"}`
	varsBad := map[string]string{"install_url": "http://192.168.10.5:8081/iso/abcdef123456/", "hostname": "suse-node"}
	if _, err := renderProfileAnswer([]byte(bad), varsBad); err == nil {
		t.Fatal("未闭合 XML 片段必须被拒绝")
	}
}

func TestPrepareInstall_SUSEAutoYaSTMenu(t *testing.T) {
	const body = `{"__fmt":"profile","target_os":"suse","answer_format":"autoyast",` +
		`"ip_mode":"static","static_ip":"192.168.10.20","netmask":"255.255.252.0",` +
		`"gateway":"192.168.10.1","dns":"192.168.10.1","hostname":"suse-node",` +
		`"root_password":"S!2345"}`
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("SELF-AUTHORED-TEST-LOADER\n"), true)
	putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/linux", "kernel", []byte("FAKE-SUSE-LINUX\n"), true)
	putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/initrd", "initrd", []byte("FAKE-SUSE-INITRD\n"), true)
	putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/repodata/repomd.xml", "treeinfo", []byte("<repomd/>\n"), true)

	in := defaultInstallInput()
	in.OSType, in.TargetOS, in.OSVersion, in.ISOSha12 = "suse", "suse", "15", "aaaaaaaaaaaa"
	in.AnswerBody = body
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("SUSE AutoYaST 备料失败: %v", err)
	}
	if !strings.HasSuffix(plan.AnswerName, ".xml") {
		t.Fatalf("SUSE 答案应是 answer/<stem>.xml，得到 %q", plan.AnswerName)
	}
	if !strings.Contains(plan.Preview, "SUSE AutoYaST") || !strings.Contains(plan.Preview, "Install SUSE 15") {
		t.Fatalf("SUSE 菜单标题不对:\n%s", plan.Preview)
	}
	line := installKernelArgsLine(t, plan.Preview, "autoyast=")
	assertNoLegacyImgargs(t, plan.Preview, "linux")
	for _, want := range []string{
		"autoyast=" + plan.BaseURL + plan.AnswerName,
		"install=" + plan.BaseURL + "iso/aaaaaaaaaaaa/",
		"initrd=initrd",
		"self_update=0",
	} {
		if !strings.Contains(strings.Join(strings.Split(plan.Preview, "\n"), "\n"), want) {
			t.Fatalf("SUSE 菜单缺 %q:\n%s", want, plan.Preview)
		}
	}
	for _, bad := range []string{"inst.ks", "inst.repo", "preseed/url", "imgargs vmlinuz"} {
		if strings.Contains(line, bad) {
			t.Fatalf("SUSE kernel 参数不得含 %q: %s", bad, line)
		}
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	if !strings.Contains(answer, "<profile") || !strings.Contains(answer, "<pattern>enhanced_base</pattern>") {
		t.Fatalf("SUSE 答案不是 AutoYaST:\n%s", answer)
	}
	if !strings.Contains(answer, "<self_update config:type=\"boolean\">false</self_update>") {
		t.Fatalf("SUSE 答案必须关闭安装器自更新（PXE 树无 update 仓库）:\n%s", answer)
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestSusePartitionSizes 固化为 Leap 15.6 实测值：/boot 4 GiB、swap 8 GiB。
func TestSusePartitionSizes(t *testing.T) {
	bootMB, swapMB, rootMB, homeMB := susePartitionSizes(profileConfig{PartitionMode: PartitionAutoPlain})
	if bootMB != 4096 || swapMB != 8192 || rootMB != 0 || homeMB != 0 {
		t.Fatalf("自动分区尺寸不符: boot=%d swap=%d root=%d home=%d", bootMB, swapMB, rootMB, homeMB)
	}
}
