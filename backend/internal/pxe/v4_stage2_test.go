package pxe

// v4_stage2_test.go —— v4 第 2 阶段专项断言（A 路）：
//  ④ 认领链路补完：空 MAC 备料 → ClaimByMAC 回调 → per-MAC chain 落盘且与「带 MAC
//     直接登记」逐字节一致、任务变已认领、准入登记；重复回调幂等不重复生成；chain/准入
//     失败 fail-soft 保留监听中态。
//  ⑤ 计划网络字段：InstallPlan 透出 TargetIP/Netmask/Gateway 等归一网络事实源（D2 摘要数据源）。

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 空 MAC 备料后经认领回调补登：per-MAC chain 正文与带 MAC 直接登记的对照计划逐字节一致，
// 任务变已认领并登记准入；重复回调幂等，不重写 chain。
func TestV4_A4_ClaimBackfillChainMatchesDirectRegister(t *testing.T) {
	// 对照：带 MAC 直接登记的计划（既有 ClaimStateClaimed 路径）。
	direct, dirD, mD := newInstallService(t)
	putInstallBaseArtifacts(t, dirD, mD)
	inDirect := defaultInstallInput()
	inDirect.MAC = "00:11:22:33:44:55"
	planDirect, err := direct.PrepareInstall(inDirect)
	if err != nil {
		t.Fatalf("带 MAC 备料失败: %v", err)
	}
	if planDirect.TargetChainName != "boot/001122334455.ipxe" {
		t.Fatalf("对照计划应生成 per-MAC chain: %q", planDirect.TargetChainName)
	}
	directBytes, err := os.ReadFile(filepath.Join(dirD, filepath.FromSlash(planDirect.TargetChainName)))
	if err != nil {
		t.Fatalf("读取对照 per-MAC chain 失败: %v", err)
	}

	// 监听中备料（空 MAC）+ 任务挂认领上下文。
	listen, dirL, mL := newInstallService(t)
	putInstallBaseArtifacts(t, dirL, mL)
	inListen := defaultInstallInput()
	inListen.MAC = ""
	planListen, err := listen.PrepareInstall(inListen)
	if err != nil {
		t.Fatalf("空 MAC 备料失败: %v", err)
	}
	if planListen.ClaimState != ClaimStateUnclaimed || planListen.TargetChainName != "" {
		t.Fatalf("空 MAC 计划应为未认领且无 per-MAC chain: %+v", planListen)
	}
	ctx := ClaimContext{
		MenuName:  planListen.MenuName,
		ChainName: planListen.ChainName,
		BaseURL:   planListen.BaseURL,
		TargetIP:  planListen.TargetIP,
		Netmask:   planListen.Netmask,
		Gateway:   planListen.Gateway,
		Hostname:  planListen.Hostname,
		OSType:    planListen.OSType,
		OSVersion: planListen.OSVersion,
	}
	id := listen.RegisterInstallTaskWithContext("", inListen.TargetIP, 0, "IPMI", ctx)

	// 模拟 B 路认领回调。
	if err := listen.ClaimByMAC("00:11:22:33:44:55"); err != nil {
		t.Fatalf("认领回调失败: %v", err)
	}
	tv, err := listen.TaskStatus(id)
	if err != nil {
		t.Fatalf("任务状态查询失败: %v", err)
	}
	if tv.ClaimState != ClaimStateClaimed || tv.ActualMAC != "001122334455" {
		t.Errorf("认领后应为已认领 + 实际 MAC: %+v", tv)
	}

	gotChain := filepath.Join(dirL, "boot/001122334455.ipxe")
	gotBytes, err := os.ReadFile(gotChain)
	if err != nil {
		t.Fatalf("认领后应落盘 per-MAC chain: %v", err)
	}
	if !bytes.Equal(gotBytes, directBytes) {
		t.Errorf("认领补登的 chain 应与带 MAC 直接登记逐字节一致:\n--- direct ---\n%s\n--- claim ---\n%s", directBytes, gotBytes)
	}
	if _, ok := listen.BootTargetFor("001122334455"); !ok {
		t.Errorf("认领后应在准入登记表中查到该 MAC")
	}

	// 重复回调幂等：chain 字节不变、不重复报错。
	before, _ := os.ReadFile(gotChain)
	if err := listen.ClaimByMAC("00:11:22:33:44:55"); err != nil {
		t.Fatalf("重复认领回调应幂等成功: %v", err)
	}
	after, _ := os.ReadFile(gotChain)
	if !bytes.Equal(before, after) {
		t.Errorf("重复回调不得重写 per-MAC chain")
	}
}

// 认领补登记失败 fail-soft：准入校验不通过时任务保留「监听中」态，不把状态机推进到已认领。
func TestV4_A4_ClaimBackfillFailSoftKeepsListening(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.MAC = ""
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("空 MAC 备料失败: %v", err)
	}
	// 准入上下文里 Gateway 置为非法值，SetBootTarget 必然校验失败。
	ctx := ClaimContext{
		MenuName:  plan.MenuName,
		ChainName: plan.ChainName,
		BaseURL:   plan.BaseURL,
		TargetIP:  plan.TargetIP,
		Netmask:   plan.Netmask,
		Gateway:   "999.1.1.1",
		Hostname:  plan.Hostname,
		OSType:    plan.OSType,
		OSVersion: plan.OSVersion,
	}
	id := s.RegisterInstallTaskWithContext("", in.TargetIP, 0, "IPMI", ctx)

	if err := s.ClaimByMAC("aa:bb:cc:dd:ee:f1"); err == nil {
		t.Fatalf("非法准入上下文应返回失败（fail-soft 断言前置）")
	}
	tv, err := s.TaskStatus(id)
	if err != nil {
		t.Fatalf("任务状态查询失败: %v", err)
	}
	if tv.ClaimState != ClaimStateUnclaimed {
		t.Errorf("补登记失败应保留监听中态，得到 %q / ActualMAC=%q", tv.ClaimState, tv.ActualMAC)
	}
}

// InstallPlan 透出归一后的网络事实源（D2 预览摘要数据源）。
func TestV4_D2_PlanExposesNetworkFields(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("备料失败: %v", err)
	}
	if plan.TargetIP != in.TargetIP {
		t.Errorf("plan.TargetIP 应为 %q，得到 %q", in.TargetIP, plan.TargetIP)
	}
	if plan.Netmask == "" || plan.Gateway != in.Gateway {
		t.Errorf("plan 网络字段缺失: netmask=%q gateway=%q", plan.Netmask, plan.Gateway)
	}
	if plan.OSType == "" || plan.OSVersion == "" {
		t.Errorf("plan 系统字段缺失: os=%q version=%q", plan.OSType, plan.OSVersion)
	}
}

// D3：真实预览入口（SpecFromInput → PlanFromSpec → 结构化应答渲染）。
// 结构化 profile 走 DHCP（static_ip 为空）时，TargetIP 可空，不得被「必须合法 IPv4」
// 门禁挡回；应答正文含 --bootproto=dhcp、不含静态 --ip=。
func TestV4_D3_PreviewDHCPProfileEmptyTargetIP(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("SELF-AUTHORED-TEST-LOADER\n"), true)
	const iso = "iso/4b257cb5418e/centos.iso"
	putArtifact(t, dir, m, iso, "iso-image", []byte("FAKE-CENTOS-ISO\n"), true)
	markMediaOSKey(t, m, iso, "centos-rhel")
	putArtifact(t, dir, m, "iso/4b257cb5418e/vmlinuz", "kernel", []byte("FAKE-KERNEL\n"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/initrd.img", "initrd", []byte("FAKE-INITRD\n"), true)

	body := `{"__fmt":"profile","target_os":"centos-rhel","install_mode":"text","partition":"auto",` +
		`"ip_mode":"dhcp","desktop":"none","root_password":"Pw!234567"}`
	in := InstallInput{
		TargetOS:   "centos-rhel",
		OSVersion:  "7.9",
		Template:   "kickstart",
		TargetIP:   "",
		Gateway:    "",
		Netmask:    "",
		Hostname:   "qa-d3",
		NextServer: "192.168.17.5",
		DHCPMode:   "proxy",
		ISOSha12:   "4b257cb5418e",
		AnswerBody: body,
	}
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("DHCP 空 TargetIP 备料不应被门禁拒绝: %v", err)
	}
	if plan.AnswerName == "" {
		t.Fatal("应产出应答产物")
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	if !strings.Contains(answer, "--bootproto=dhcp") {
		t.Errorf("DHCP 应答应含 --bootproto=dhcp:\n%s", answer)
	}
	if strings.Contains(answer, "--ip=") {
		t.Errorf("DHCP 应答不得含静态 --ip=:\n%s", answer)
	}
	if plan.TargetIP != "" {
		t.Errorf("DHCP 计划 TargetIP 应为空，得到 %q", plan.TargetIP)
	}
}

// D3 静态回归：结构化 profile static_ip 非空时保持 fail-closed——TargetIP 缺失被拒；
// 补齐后应答含静态 --ip=。
func TestV4_D3_PreviewStaticProfileFailClosed(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("SELF-AUTHORED-TEST-LOADER\n"), true)
	const iso = "iso/4b257cb5418e/centos.iso"
	putArtifact(t, dir, m, iso, "iso-image", []byte("FAKE-CENTOS-ISO\n"), true)
	markMediaOSKey(t, m, iso, "centos-rhel")
	putArtifact(t, dir, m, "iso/4b257cb5418e/vmlinuz", "kernel", []byte("FAKE-KERNEL\n"), true)
	putArtifact(t, dir, m, "iso/4b257cb5418e/initrd.img", "initrd", []byte("FAKE-INITRD\n"), true)

	body := `{"__fmt":"profile","target_os":"centos-rhel","install_mode":"text","partition":"auto",` +
		`"ip_mode":"static","static_ip":"192.168.17.222","gateway":"192.168.17.1","dns":"192.168.17.1",` +
		`"desktop":"none","root_password":"Pw!234567"}`

	// 静态诉求但表单 TargetIP 缺失 → 拒绝（fail-closed 不放宽）。
	missing := InstallInput{
		TargetOS: "centos-rhel", OSVersion: "7.9", Template: "kickstart",
		TargetIP: "", Gateway: "192.168.17.1", Hostname: "qa-d3",
		NextServer: "192.168.17.5", DHCPMode: "proxy", ISOSha12: "4b257cb5418e", AnswerBody: body,
	}
	if _, err := s.PreviewInstall(missing); err == nil {
		t.Fatal("静态 profile 缺 TargetIP 应被拒绝（fail-closed）")
	}

	in := missing
	in.TargetIP = "192.168.17.222"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("静态补齐后备料不应失败: %v", err)
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	if !strings.Contains(answer, "--ip=192.168.17.222") {
		t.Errorf("静态应答应含 --ip=192.168.17.222:\n%s", answer)
	}
}
