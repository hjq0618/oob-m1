package pxe

// v4_stage1_test.go —— v4 第 1 阶段专项断言（A 路）：
//  ① D1：模板 static_ip 可空（空 = 走 DHCP）；非空保持 fail-closed；覆盖告知仅在
//     模板显式给值时产生。
//  ② A1：target_mac 可空；空 MAC 不生成 per-MAC chain/准入，任务登记为「监听中(未认领)」；
//     带 MAC 逐字段零回归。
//  ③ A4：任务/计划结构表达「未认领 / 已认领 + 实际 MAC」。
//  ④ C4：windows 目标夹带 Linux 专属字段、Linux 目标夹带 win_* 字段，一律忽略 +
//     诊断，不报错、不进产物；忽略后产物与不带脏字段一致。

import (
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ---- ① D1：模板 static_ip 空值走 DHCP ----

func TestV4_D1_EmptyStaticIPRendersDHCPNoOverrideNote(t *testing.T) {
	vars := profileVars()
	vars["target_ip"] = "192.168.17.99" // 表单值只用于 DHCP 保留，不进应答静态段

	body := []byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"text","partition":"auto",` +
		`"ip_mode":"dhcp","desktop":"none","root_password":"Pw!234567"}`)
	got, err := renderProfileAnswer(body, vars)
	if err != nil {
		t.Fatalf("空 static_ip 渲染失败: %v", err)
	}
	text := string(got)
	if !strings.Contains(text, "network --bootproto=dhcp --hostname=oob-node") {
		t.Errorf("空 static_ip 应生成 DHCP 网络段:\n%s", text)
	}
	if strings.Contains(text, "--bootproto=static") {
		t.Errorf("空 static_ip 不得生成静态网络段:\n%s", text)
	}
	if strings.Contains(text, "192.168.17.99") {
		t.Errorf("表单 target_ip 不得进应答静态段:\n%s", text)
	}
	// 模板 static_ip/hostname 均为空时不存在「模板值 vs 表单值」冲突语义，不产生覆盖告知。
	if note := profileOverrideNote(body, vars); note != "" {
		t.Errorf("模板空值时不应有覆盖告知，得到 %q", note)
	}
}

// 模板 ip_mode 标 static 但 static_ip 留空：D1 口径仍按 DHCP 渲染（空值路径新增）。
func TestV4_D1_StaticModeWithEmptyStaticIPFallsBackToDHCP(t *testing.T) {
	vars := profileVars()
	body := []byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"text","partition":"auto",` +
		`"hostname":"n1","ip_mode":"static","desktop":"none","root_password":"Pw!234567"}`)
	got, err := renderProfileAnswer(body, vars)
	if err != nil {
		t.Fatalf("static 模式但 static_ip 为空不应报错（走 DHCP）: %v", err)
	}
	text := string(got)
	if !strings.Contains(text, "network --bootproto=dhcp") {
		t.Errorf("static_ip 为空应回退 DHCP 段:\n%s", text)
	}
}

// 非空模板保持既有 fail-closed：static_ip/gateway/DNS 缺一即 T-79。
func TestV4_D1_StaticTemplateMissingGatewayRejected(t *testing.T) {
	vars := profileVars()
	body := []byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"text","partition":"auto",` +
		`"hostname":"n1","ip_mode":"static","static_ip":"192.168.17.222",` +
		`"dns":"192.168.17.2","desktop":"none","root_password":"Pw!234567"}`)
	if _, err := renderProfileAnswer(body, vars); err == nil || AsCode(err) != CodeTemplate {
		t.Fatalf("非空 static_ip 缺 gateway 应 fail-closed T-79，实际 err=%v", err)
	}
}

// 非空模板 + 本次请求值不同：静态段存在，覆盖告知照旧（F-04 保留）。
func TestV4_D1_NonEmptyStaticKeepsStaticSectionAndOverrideNote(t *testing.T) {
	vars := profileVars()
	vars["target_ip"] = "192.168.17.222"
	body := []byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"text","partition":"auto",` +
		`"hostname":"template-host","ip_mode":"static","static_ip":"10.1.2.3",` +
		`"gateway":"192.168.17.2","dns":"192.168.17.2","desktop":"none",` +
		`"root_password":"Pw!234567"}`)
	got, err := renderProfileAnswer(body, vars)
	if err != nil {
		t.Fatalf("非空静态模板渲染失败: %v", err)
	}
	text := string(got)
	if !strings.Contains(text, "--bootproto=static --ip=192.168.17.222") {
		t.Errorf("非空静态模板应渲染静态段（本次请求值优先）:\n%s", text)
	}
	note := profileOverrideNote(body, vars)
	if !strings.Contains(note, "模板内 static_ip=10.1.2.3 已被本次 192.168.17.222 覆盖") {
		t.Errorf("模板显式给值被覆盖时应保留覆盖告知，得到 %q", note)
	}
}

// ---- ②③ A1/A4：空 MAC 未认领态 / 有 MAC 已认领态 ----

func TestV4_A1_EmptyMACPlanIsUnclaimedNoPerMacChain(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.MAC = "" // 未认领：监听中，推迟到认领阶段补 per-MAC chain/准入
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("空 MAC 提交应成功: %v", err)
	}
	if plan.ClaimState != ClaimStateUnclaimed || plan.ActualMAC != "" {
		t.Errorf("空 MAC 计划应为未认领态: %+v", plan)
	}
	if plan.TargetChainName != "" {
		t.Errorf("空 MAC 不得生成 per-MAC chain，得到 %q", plan.TargetChainName)
	}
	for _, name := range plan.Registered {
		if strings.HasPrefix(name, "boot/") && strings.HasSuffix(name, ".ipxe") &&
			name != "boot/boot.ipxe" && name != localBootChainName {
			t.Errorf("空 MAC 不得登记 boot/<mac>.ipxe，得到 %q", name)
		}
	}

	// 任务登记为「监听中(未认领)」，阶段前进语义不受影响。
	id := s.RegisterInstallTaskFor("", in.TargetIP, 0, "IPMI")
	tv, err := s.TaskStatus(id)
	if err != nil {
		t.Fatalf("任务状态查询失败: %v", err)
	}
	if tv.ClaimState != ClaimStateUnclaimed || tv.ActualMAC != "" {
		t.Errorf("空 MAC 任务应为未认领: %+v", tv)
	}
	if tv.ClaimLabel != "监听中(未认领)" {
		t.Errorf("未认领展示文案应为「监听中(未认领)」，得到 %q", tv.ClaimLabel)
	}
}

func TestV4_A1_ClaimedMACPlanKeepsPerMacChainZeroRegression(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.MAC = "00:11:22:33:44:55"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("带 MAC 提交失败: %v", err)
	}
	if plan.ClaimState != ClaimStateClaimed || plan.ActualMAC != "001122334455" {
		t.Errorf("带 MAC 计划应为已认领 + 实际 MAC: %+v", plan)
	}
	if plan.TargetChainName != "boot/001122334455.ipxe" {
		t.Errorf("带 MAC 应生成 per-MAC chain: %q", plan.TargetChainName)
	}
	found := false
	for _, name := range plan.Registered {
		if name == "boot/001122334455.ipxe" {
			found = true
		}
	}
	if !found {
		t.Errorf("per-MAC chain 必须登记进产物清单: %v", plan.Registered)
	}

	id := s.RegisterInstallTaskFor("00:11:22:33:44:55", in.TargetIP, 0, "IPMI")
	tv, err := s.TaskStatus(id)
	if err != nil {
		t.Fatalf("任务状态查询失败: %v", err)
	}
	if tv.ClaimState != ClaimStateClaimed || tv.ActualMAC != "001122334455" {
		t.Errorf("带 MAC 任务应为已认领 + 实际 MAC: %+v", tv)
	}
	if tv.ClaimLabel != "已认领" {
		t.Errorf("已认领展示文案应为「已认领」，得到 %q", tv.ClaimLabel)
	}
}

// claimTarget 第 2 阶段钩子占位：未认领任务可被标记为已认领并记录实际 MAC。
func TestV4_A1_ClaimTargetStubMarksUnclaimedTask(t *testing.T) {
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	id := s.RegisterInstallTaskFor("", "192.168.10.20", 0, "IPMI")
	if err := s.claimTarget("aa:bb:cc:dd:ee:f1"); err != nil {
		t.Fatalf("claimTarget 占位钩子失败: %v", err)
	}
	tv, err := s.TaskStatus(id)
	if err != nil {
		t.Fatalf("任务状态查询失败: %v", err)
	}
	if tv.ClaimState != ClaimStateClaimed || tv.ActualMAC != "aabbccddeef1" {
		t.Errorf("认领后应为已认领 + 实际 MAC: %+v", tv)
	}
}

// ---- ④ C4：跨 OS 专属字段忽略 + 诊断 ----

// Windows 目标夹带 Linux 专属字段：忽略、不报错；被忽略字段名进清单；产物（口令归一后）
// 与不带脏字段的干净 Windows 应答完全一致。
func TestV4_C4_WindowsIgnoresLinuxOnlyFields(t *testing.T) {
	// locale/keyboard 现在是 Windows 也消费的字段（渲染 International-Core），
	// 因此干净与脏两份都带上同一组，脏字段只留真正 Linux 专属的。
	clean := []byte(`{"__fmt":"profile","target_os":"windows","hostname":"WIN-NODE01",` +
		`"timezone":"Asia/Shanghai","root_password":"Win!Plain123",` +
		`"locale":"zh_CN.UTF-8","keyboard":"cn"}`)
	dirty := []byte(`{"__fmt":"profile","target_os":"windows","hostname":"WIN-NODE01",` +
		`"timezone":"Asia/Shanghai","root_password":"Win!Plain123",` +
		`"locale":"zh_CN.UTF-8","keyboard":"cn",` +
		`"install_mode":"graphical","partition":"custom","desktop":"ukui",` +
		`"root_size":"1e3","boot_size":"2","swap_size":"1","home_size":"20","lvm":true}`)

	cleanOut := mustRenderProfile(t, clean)
	dirtyOut, err := renderProfileAnswer(dirty, profileVars())
	if err != nil {
		t.Fatalf("Windows 夹带 Linux 专属字段不得报错: %v", err)
	}
	ignored := profileIgnoredFields(dirty, profileVars())
	wantIgnored := []string{"install_mode", "partition", "desktop", "root_size", "boot_size", "swap_size", "home_size", "lvm", "root_password"}
	for _, want := range wantIgnored {
		if !containsString(ignored, want) {
			t.Errorf("被忽略字段清单应含 %q，得到 %v", want, ignored)
		}
	}
	// Linux 专属标记不得出现在 Windows 产物里。
	for _, marker := range []string{"logvol", "/home", "ubuntu-desktop", "lvm"} {
		if strings.Contains(string(dirtyOut), marker) {
			t.Errorf("Windows 产物不得夹带 Linux 专属标记 %q:\n%s", marker, dirtyOut)
		}
	}
	if !windowsAnswerNormalizedEqual(cleanOut, dirtyOut) {
		t.Errorf("忽略脏字段后 Windows 应答应与干净应答一致（口令归一后）")
	}
}

// Linux 目标夹带 win_* 字段：忽略、不报错；产物与干净 Linux 应答逐字节一致。
func TestV4_C4_LinuxIgnoresWindowsOnlyFields(t *testing.T) {
	clean := []byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"text","partition":"auto",` +
		`"hostname":"node1","ip_mode":"dhcp","desktop":"none","root_password":"Pw!234567"}`)
	dirty := []byte(`{"__fmt":"profile","target_os":"kylin","install_mode":"text","partition":"auto",` +
		`"hostname":"node1","ip_mode":"dhcp","desktop":"none","root_password":"Pw!234567",` +
		`"win_partition_mode":"custom","win_image_mode":"name","win_image_key":"install-image",` +
		`"win_source_path":"C:\\images\\install.wim","product_key":"XXXXX-XXXXX-XXXXX-XXXXX-XXXXX",` +
		`"win_admin_password":"Linux!2345",` +
		`"win_partitions":[{"type":"primary","size_gb":"60","fs":"ntfs","letter":"C"}]}`)

	cleanOut := mustRenderProfile(t, clean)
	dirtyOut, err := renderProfileAnswer(dirty, profileVars())
	if err != nil {
		t.Fatalf("Linux 夹带 win_* 字段不得报错: %v", err)
	}
	ignored := profileIgnoredFields(dirty, profileVars())
	for _, want := range []string{"win_partition_mode", "win_partitions", "win_image_mode",
		"win_image_key", "win_source_path", "product_key", "win_admin_password"} {
		if !containsString(ignored, want) {
			t.Errorf("被忽略字段清单应含 %q，得到 %v", want, ignored)
		}
	}
	if !linuxAnswerNormalizedEqual(cleanOut, dirtyOut) {
		t.Errorf("忽略 win_* 字段后 Linux 应答必须与干净应答一致（口令哈希归一后）:\n--- clean ---\n%s\n--- dirty ---\n%s", cleanOut, dirtyOut)
	}
}

// cryptHashRe 匹配 kickstart/autoinstall/preseed 里的 SHA512-crypt 口令哈希；
// 每次渲染用随机盐，哈希值与脏字段无关，比较产物一致性时先归一为占位符。
var cryptHashRe = regexp.MustCompile(`\$6\$[^\s"]+`)

func linuxAnswerNormalizedEqual(a, b []byte) bool {
	na := cryptHashRe.ReplaceAllString(string(a), "<CRYPT>")
	nb := cryptHashRe.ReplaceAllString(string(b), "<CRYPT>")
	return na == nb
}

func containsString(list []string, want string) bool {
	for _, v := range list {
		if v == want {
			return true
		}
	}
	return false
}

// windowsAnswerNormalizedEqual 把两份 unattend 里随机生成的一次性口令归一为占位符后比较：
// 随机口令与脏字段无关，不能作为产物差异证据。
var winPassRe = regexp.MustCompile(`(<Value>|net user Administrator )\S+`)

func windowsAnswerNormalizedEqual(a, b []byte) bool {
	na := winPassRe.ReplaceAllString(string(a), "${1}<PASS>")
	nb := winPassRe.ReplaceAllString(string(b), "${1}<PASS>")
	return na == nb
}

// 兜底：空 MAC 时 boot/ 目录不得残留 per-MAC chain（temp dir 由 testing 清理）。
func TestV4_NoLeftoverPerMacChainOnDisk(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.MAC = ""
	if _, err := s.PrepareInstall(in); err != nil {
		t.Fatalf("PrepareInstall 失败: %v", err)
	}
	matches, _ := filepath.Glob(filepath.Join(dir, "boot", "*.ipxe"))
	for _, f := range matches {
		name := filepath.Base(f)
		if name != "boot.ipxe" && name != "local.ipxe" {
			t.Errorf("空 MAC 不得在 boot/ 下落盘 per-MAC chain: %s", f)
		}
	}
}
