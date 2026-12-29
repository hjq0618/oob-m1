package pxe

// install_test.go —— 一键装机全链路（DHCP → iPXE → 菜单 → 内核/initrd → 应答）
// 与运行期总闸的协议级自测。全部使用临时目录 + 自造纯文本，零真实 GPL 二进制、
// 零真实端口绑定（HTTP 用 httptest.NewRecorder 驱动 mux）。

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// overrideFreeWarnings 过滤掉 F-04「本次请求值覆盖模板值」的告知性告警，
// 只保留缺介质 / 门槛等故障类告警；覆盖告知不是故障（见 profileOverrideNote）。
func overrideFreeWarnings(ws []string) []string {
	out := []string{}
	for _, w := range ws {
		if strings.Contains(w, "已被本次") {
			continue
		}
		// P3 起 U 行必带验证欠账告警、未声明盘容量必带 grow 告警，二者属于
		// 方案级契约而非介质告警；本函数只用于过滤非介质类噪声。
		if strings.Contains(w, "尚未完成整机验收") || strings.Contains(w, "未声明盘容量") {
			continue
		}
		out = append(out, w)
	}
	return out
}

// newInstallService 构造带临时 AssetDir + 注入清单的 Service。
func newInstallService(t *testing.T) (*Service, string, *Manifest) {
	t.Helper()
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.Bind = "127.0.0.1"
	cfg.NextServer = "127.0.0.1"
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	m := &Manifest{Version: 1, dir: dir}
	s.SetManifestForTest(m)
	return s, dir, m
}

// putArtifact 真实落盘一个测试资源并以真实 SHA256 登记清单。
func putArtifact(t *testing.T, dir string, m *Manifest, name, kind string, data []byte, present bool) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(name))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := m.AddOrUpdate(ManifestItem{
		Name: name, Arch: "any", Version: "1", License: "self", Source: "test",
		ExpectedSHA256: sha256Bytes(data), Kind: kind, Present: present,
	}); err != nil {
		t.Fatal(err)
	}
}

func defaultInstallInput() InstallInput {
	return InstallInput{
		OSType: "ubuntu", OSVersion: "24.04", Template: "kickstart",
		TargetIP: "192.168.10.20", Gateway: "192.168.10.1",
		Hostname: "node-01", NextServer: "192.168.10.5",
		DHCPMode: "proxy",
	}
}

// 已登记目标 MAC 的一次性装机，菜单默认项必须是安装项：
// 否则现场上电后菜单 30 秒超时自动落到「本地硬盘」，空盘上 BIOS sanboot 必失败
// （真机现象：Boot from SAN device 0x80 failed → Operating System not found）。
// 未登记 MAC（菜单可能被任意机器取到）保持 --default local 的安全默认。
func TestPrepareInstall_TargetedMenuDefaultsToInstall(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.MAC = "00:11:22:33:44:55"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("带 MAC 备料失败: %v", err)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	if strings.Contains(menu, "choose --default local") {
		t.Fatalf("已登记 MAC 的菜单不应默认本地盘:\n%s", menu)
	}
	if !strings.Contains(menu, "choose --default linux_install") {
		t.Fatalf("已登记 MAC 的菜单应默认安装项:\n%s", menu)
	}

	// 反证：不带 MAC（老链路/通用菜单）必须保持安全默认 local。
	plan2, err := s.PrepareInstall(defaultInstallInput())
	if err != nil {
		t.Fatalf("无 MAC 备料失败: %v", err)
	}
	if menu2 := readInstallArtifact(t, dir, plan2.MenuName); !strings.Contains(menu2, "choose --default local") {
		t.Fatalf("无 MAC 菜单应保持默认本地盘:\n%s", menu2)
	}
}

// httpGetBody 经独立 resource mux 请求一个数据面路径，返回状态码与正文。
func httpGetBody(t *testing.T, s *Service, target string) (int, string) {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, target, nil)
	w := httptest.NewRecorder()
	s.newResourceMux().ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func TestPrepareInstall_RegistersRealSHA256(t *testing.T) {
	s, dir, m := newInstallService(t)
	// 自造纯文本伪 GPL 加载器（测试自造文本，绝不内嵌/分发任何真实 GPL 二进制）。
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("SELF-AUTHORED-TEST-LOADER\n"), true)
	// 伪造 kernel/initrd 并登记真实 SHA（模拟 ImportISO 已导入 iso/<sha12>/...）。
	putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/vmlinuz", "kernel", []byte("FAKE-VMLINUZ\n"), true)
	putArtifact(t, dir, m, "iso/bbbbbbbbbbbb/initrd.img", "initrd", []byte("FAKE-INITRD\n"), true)

	plan, err := s.PrepareInstall(defaultInstallInput())
	if err != nil {
		t.Fatalf("PrepareInstall 失败: %v", err)
	}

	// 至少登记 chain / menu / answer 三个产物。
	if len(plan.Registered) != 3 {
		t.Fatalf("应登记 3 个产物，得到 %v", plan.Registered)
	}
	wantNames := map[string]bool{
		plan.ChainName: true, plan.MenuName: true, plan.AnswerName: true,
	}
	for _, n := range plan.Registered {
		if !wantNames[n] {
			t.Fatalf("Registered 含意外产物 %q", n)
		}
	}

	// 三个产物文件存在、manifest 中 ExpectedSHA256 == sha256File 真实值。
	for _, name := range plan.Registered {
		full := filepath.Join(dir, filepath.FromSlash(name))
		if info, err := os.Stat(full); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("产物 %q 未落盘: %v", name, err)
		}
		sum, err := sha256File(full)
		if err != nil {
			t.Fatal(err)
		}
		it, ok := m.Lookup(name)
		if !ok || !strings.EqualFold(it.ExpectedSHA256, sum) {
			t.Fatalf("产物 %q 清单 SHA 不符: item=%+v real=%s", name, it, sum)
		}
		if plan.Sha256[name] != sum {
			t.Fatalf("InstallPlan.Sha256[%q]=%s 与真实 %s 不符", name, plan.Sha256[name], sum)
		}
	}

	// boot/boot.ipxe 内容指向 menu/<stem>.ipxe.cfg，且带端口。
	chain, err := os.ReadFile(filepath.Join(dir, "boot", "boot.ipxe"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(chain), plan.MenuName) || !strings.HasPrefix(string(chain), "#!ipxe\nchain ") {
		t.Fatalf("boot/boot.ipxe 未 chain 到菜单: %q", string(chain))
	}

	// BaseURL 必须带 :8081；菜单含真实 iso/... 路径、无残留占位符。
	if plan.BaseURL != "http://192.168.10.5:8081/" {
		t.Fatalf("BaseURL 必须带 HTTPPort: %q", plan.BaseURL)
	}
	if !strings.Contains(plan.Preview, ":8081") ||
		!strings.Contains(plan.Preview, plan.KernelName) ||
		!strings.Contains(plan.Preview, plan.InitrdName) ||
		strings.Contains(plan.Preview, "@@") {
		t.Fatalf("菜单正文不符:\n%s", plan.Preview)
	}
	if plan.KernelName != "iso/aaaaaaaaaaaa/vmlinuz" || plan.InitrdName != "iso/bbbbbbbbbbbb/initrd.img" {
		t.Fatalf("内核/initrd 应取真实 manifest 名: %q / %q", plan.KernelName, plan.InitrdName)
	}
	if plan.LoaderName != "boot/undionly.kpxe" {
		t.Fatalf("引导器应取真实落盘的 gpl_binary: %q", plan.LoaderName)
	}
	if !strings.Contains(plan.Summary, "已登记 3 个引导产物") {
		t.Fatalf("Summary 不符: %q", plan.Summary)
	}

	// 全链路 URL 全部经 HTTP 可达：chain/menu/answer + iso 内核/initrd + GPL 加载器。
	for _, name := range append(append([]string{}, plan.Registered...),
		plan.KernelName, plan.InitrdName, plan.LoaderName) {
		code, _ := httpGetBody(t, s, "/"+name)
		if code != http.StatusOK {
			t.Errorf("全链路资源 /%s 应 200，得到 %d", name, code)
		}
	}
}

func TestPrepareInstall_PreseedKSFlag(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("LOADER"), true)
	putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/vmlinuz", "kernel", []byte("K"), true)
	putArtifact(t, dir, m, "iso/bbbbbbbbbbbb/initrd.img", "initrd", []byte("I"), true)

	in := defaultInstallInput()
	in.Template = "preseed"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("preseed 备料失败: %v", err)
	}
	if !strings.HasSuffix(plan.AnswerName, ".seed") ||
		!strings.Contains(plan.Preview, "preseed/url="+plan.BaseURL) {
		t.Fatalf("preseed 应使用 preseed/url 与 .seed 应答: answer=%s\nmenu=%s",
			plan.AnswerName, plan.Preview)
	}
}

func TestPrepareInstall_RejectsMissingGPL(t *testing.T) {
	s, dir, m := newInstallService(t)
	// manifest 只有全 0 占位 gpl_binary（其它架构占位项不得误判为可用）。
	for _, name := range []string{"boot/undionly.kpxe", "boot/ipxe.efi", "boot/ipxe-arm64.efi"} {
		if err := m.AddOrUpdate(ManifestItem{
			Name: name, Arch: "any", Version: "1", License: "GPLv2", Source: "test",
			ExpectedSHA256: strings.Repeat("0", 64), Kind: "gpl_binary",
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 内核/initrd 齐备，确保走到 GPL 校验分支。
	putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/vmlinuz", "kernel", []byte("K"), true)
	putArtifact(t, dir, m, "iso/bbbbbbbbbbbb/initrd.img", "initrd", []byte("I"), true)

	_, err := s.PrepareInstall(defaultInstallInput())
	if AsCode(err) != CodeGPLMissing {
		t.Fatalf("无可用 GPL 加载器应归一 T-77，得到 %q (err=%v)", AsCode(err), err)
	}
}

func TestPrepareInstall_RejectsMissingKernel(t *testing.T) {
	s, dir, m := newInstallService(t)
	// 无任何 kernel/initrd；引导器齐备也不该绕过内核校验。
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("LOADER"), true)

	_, err := s.PrepareInstall(defaultInstallInput())
	if AsCode(err) != CodeKernelMissing {
		t.Fatalf("缺内核/initrd 应归一 T-81，得到 %q (err=%v)", AsCode(err), err)
	}
}

func TestDHCP_SecondRequestGetsChainURI(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Bind = "192.168.10.5"
	cfg.NextServer = ""
	wantChain := "http://192.168.10.5:8081/boot/boot.ipxe"

	// 二次 DHCP：Option 77 = "iPXE"。
	second := &DHCPMessage{
		Op: opBootRequest,
		Opt: []Option{
			{Code: optMsgType, Data: []byte{dhcpDiscover}},
			{Code: optClassID, Data: []byte("PXEClient")},
			{Code: optClientArch, Data: []byte{0x00, 0x00}},
			{Code: optUserClass, Data: []byte("iPXE")},
		},
	}
	if !second.IsIPXE() {
		t.Fatal("带 opt77=iPXE 应判定为 iPXE 二次请求")
	}
	reply, err := BuildProxyReply(second, cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts := decodeOptionMap(t, reply[240:])
	if string(opts[optBootfile]) != wantChain {
		t.Fatalf("二次请求 Option 67 应为 chain URI，得到 %q", string(opts[optBootfile]))
	}
	if got := strings.TrimRight(string(reply[108:236]), "\x00"); got != wantChain {
		t.Fatalf("二次请求 BOOTP file 应为 chain URI，得到 %q", got)
	}

	// 首次 DHCP：不带 opt 77，仍按架构映射（BIOS → boot/undionly.kpxe）。
	first := &DHCPMessage{
		Op: opBootRequest,
		Opt: []Option{
			{Code: optMsgType, Data: []byte{dhcpDiscover}},
			{Code: optClassID, Data: []byte("PXEClient")},
			{Code: optClientArch, Data: []byte{0x00, 0x00}},
		},
	}
	if first.IsIPXE() {
		t.Fatal("无 opt77 不应判定为 iPXE")
	}
	reply2, err := BuildProxyReply(first, cfg)
	if err != nil {
		t.Fatal(err)
	}
	opts2 := decodeOptionMap(t, reply2[240:])
	if string(opts2[optBootfile]) != "boot/undionly.kpxe" {
		t.Fatalf("首次请求 Option 67 应保持架构映射，得到 %q", string(opts2[optBootfile]))
	}
}

func TestHTTP_AliasPrefixesServable(t *testing.T) {
	s, dir, m := newInstallService(t)
	putArtifact(t, dir, m, "iso/cccccccccccc/vmlinuz", "kernel", []byte("ISO-KERNEL-BODY"), true)
	putArtifact(t, dir, m, "generated/answer/foo.ks", "answer", []byte("GENERATED-ANSWER"), true)

	for _, tc := range []struct{ path, want string }{
		{"/iso/cccccccccccc/vmlinuz", "ISO-KERNEL-BODY"},
		{"/generated/answer/foo.ks", "GENERATED-ANSWER"},
	} {
		code, body := httpGetBody(t, s, tc.path)
		if code != http.StatusOK || body != tc.want {
			t.Errorf("GET %q = (%d, %q)，期望 (200, %q)", tc.path, code, body, tc.want)
		}
	}
}

func TestSetOptIn_RequiresConfirmAndDoesNotStartListeners(t *testing.T) {
	t.Setenv(EnvOptIn, "") // env 总闸关闭，隔离运行期总闸行为
	k := newListenerKit()
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	installKit(s, k)

	// 缺二次确认：返回错误 + 当前状态，绝不改动状态、绝不创建监听。
	st, err := s.SetOptIn(true, "")
	if err == nil || AsCode(err) != CodeDisabled {
		t.Fatalf("缺 confirm 应归一 T-70，得到 err=%v", err)
	}
	if st.State == string(StateRunning) {
		t.Fatal("缺 confirm 不得进入运行中")
	}
	if calls, _, _, _ := k.snapshot(); len(calls) != 0 {
		t.Fatalf("缺 confirm 不得创建监听: %v", calls)
	}

	// 开启总闸：OptInEnabled 为真，但绝不自动起监听（仍须 Enable 二次确认）。
	st, err = s.SetOptIn(true, ConfirmEnable)
	if err != nil {
		t.Fatalf("带 confirm 开启应成功: %v", err)
	}
	if !s.OptInEnabled() {
		t.Fatal("开启后 OptInEnabled 应为真")
	}
	if st.State == string(StateRunning) {
		t.Fatal("开启总闸不得自动进入运行中")
	}
	if status, _ := s.Status(); status.State == string(StateRunning) {
		t.Fatal("开启总闸后 Status().State 仍须非运行中")
	}
	if calls, _, _, _ := k.snapshot(); len(calls) != 0 {
		t.Fatalf("开启总闸不得创建监听: %v", calls)
	}

	// 关闭总闸：立即停监听（幂等），env 未设时 OptInEnabled 回到 false。
	if _, err := s.SetOptIn(false, ConfirmEnable); err != nil {
		t.Fatalf("关闭总闸应成功: %v", err)
	}
	if s.OptInEnabled() {
		t.Fatal("关闭后 OptInEnabled 应为假")
	}
	if calls, _, _, _ := k.snapshot(); len(calls) != 0 {
		t.Fatalf("关闭总闸不得创建监听: %v", calls)
	}
}

// putInstallBaseArtifacts 造齐引导链所需的「自造纯文本」loader / kernel / initrd，
// 全部以真实 SHA256 登记 manifest，绝不内嵌任何真实 GPL 二进制。
func putInstallBaseArtifacts(t *testing.T, dir string, m *Manifest) {
	t.Helper()
	putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("SELF-AUTHORED-TEST-LOADER\n"), true)
	putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/vmlinuz", "kernel", []byte("FAKE-VMLINUZ\n"), true)
	putArtifact(t, dir, m, "iso/bbbbbbbbbbbb/initrd.img", "initrd", []byte("FAKE-INITRD\n"), true)
}

// readInstallArtifact 读回已落盘产物正文（真实文件，非 Preview 内存字符串）。
func readInstallArtifact(t *testing.T, dir, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("读回产物 %q 失败: %v", name, err)
	}
	return string(b)
}

// installImgargsLine 只取真正的 imgargs 命令行（忽略模板注释，避免注释里的
// 说明文字造成误判 / 假绿）。
func installImgargsLine(t *testing.T, menu string) string {
	t.Helper()
	for _, line := range strings.Split(menu, "\n") {
		if strings.HasPrefix(line, "imgargs vmlinuz ") {
			return line
		}
	}
	t.Fatalf("菜单缺 imgargs vmlinuz 行:\n%s", menu)
	return ""
}

// installKernelArgsLine 取带指定答案参数的 kernel 行。d-i/SUSE 的内核参数必须
// 直接挂在 kernel 行；imgargs 实测不会传给 Linux 内核。
func installKernelArgsLine(t *testing.T, menu, answerFlag string) string {
	t.Helper()
	for _, line := range strings.Split(menu, "\n") {
		if strings.HasPrefix(line, "kernel http") && strings.Contains(line, answerFlag) {
			return line
		}
	}
	t.Fatalf("菜单缺带 %q 的 kernel 行:\n%s", answerFlag, menu)
	return ""
}

// assertNoLegacyImgargs 防止 d-i/SUSE 菜单回退到实测不生效的 imgargs 写法。
func assertNoLegacyImgargs(t *testing.T, menu, imageName string) {
	t.Helper()
	if strings.Contains(menu, "imgargs "+imageName+" ") {
		t.Fatalf("菜单不得再用 imgargs %s 传内核参数:\n%s", imageName, menu)
	}
}

// assertInstallChainServable 回归 5 个 URL 全部 HTTP 200，且 3 个产物 SHA 与
// manifest 中登记的真实 SHA256 一致（chain/menu/answer + kernel/initrd + loader）。
func assertInstallChainServable(t *testing.T, s *Service, dir string, m *Manifest, plan InstallPlan) {
	t.Helper()
	for _, name := range append(append([]string{}, plan.Registered...),
		plan.KernelName, plan.InitrdName, plan.LoaderName) {
		if name == "" {
			continue // 无对应资源（如 Windows 链路无独立 initrd），跳过空名
		}
		code, _ := httpGetBody(t, s, "/"+name)
		if code != http.StatusOK {
			t.Errorf("全链路资源 /%s 应 200，得到 %d", name, code)
		}
	}
	for _, name := range plan.Registered {
		it, ok := m.Lookup(name)
		if !ok || !strings.EqualFold(it.ExpectedSHA256, plan.Sha256[name]) {
			t.Errorf("产物 %q SHA 与 manifest 不一致: item=%+v plan=%s", name, it, plan.Sha256[name])
		}
		sum, err := sha256File(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || !strings.EqualFold(sum, plan.Sha256[name]) {
			t.Errorf("产物 %q 落盘真实 SHA 与 plan 不一致: %v %s vs %s", name, err, sum, plan.Sha256[name])
		}
	}
}

// TestInstall_StandaloneFullyDHCPAndPortedRepoURL 复现现场（192.168.17.1 本机 /
// 麒麟 SP3 / node1）：完全 DHCP 时不得写死静态 IP，安装源 URL 必带端口，
// 绝不能再出现 /iso/SP3 这种不存在的假目录；渲染后无任何残留占位符。
func TestInstall_StandaloneFullyDHCPAndPortedRepoURL(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.DHCPMode = "standalone"
	in.OSVersion = "SP3"
	in.Hostname = "node1"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("standalone 备料失败: %v", err)
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	menu := readInstallArtifact(t, dir, plan.MenuName)

	if strings.Contains(answer, "--bootproto=static") {
		t.Fatalf("完全 DHCP 仍写死静态 IP:\n%s", answer)
	}
	if !strings.Contains(answer, "network --bootproto=dhcp --hostname=node1") {
		t.Fatalf("应答缺 bootproto=dhcp 整行:\n%s", answer)
	}
	imgargs := installImgargsLine(t, menu)
	if !strings.Contains(imgargs, "ip=dhcp") || strings.Contains(imgargs, "gw=") {
		t.Fatalf("菜单 imgargs 仍写死静态 IP:\n%s", imgargs)
	}
	// 无整盘 ISO 时不得注入 inst.repo/inst.stage2：/iso/ 目录不是有效安装源，
	// 让 dracut 去挂载只会把 emergency mode 从 wait for root 变成 mount failed。
	if strings.Contains(imgargs, "inst.repo=") || strings.Contains(imgargs, "inst.stage2=") ||
		strings.Contains(plan.Preview, "inst.repo=") || strings.Contains(plan.Preview, "inst.stage2=") {
		t.Fatalf("无 ISO 时菜单不应含 inst.repo/inst.stage2:\n%s", plan.Preview)
	}
	// 安装源 URL 必带真实 HTTPPort（8081），且不再拼 /iso/<OS_VERSION> 假目录。
	if !strings.Contains(answer, "url --url=http://192.168.10.5:8081/iso/") {
		t.Fatalf("应答安装源 URL 缺端口或格式不对:\n%s", answer)
	}
	if strings.Contains(answer, "/iso/SP3") || strings.Contains(answer, "url --url=http://192.168.10.5/iso") {
		t.Fatalf("应答仍含 /iso/SP3 假目录或缺端口 URL:\n%s", answer)
	}
	for _, tag := range []string{"answer", "menu"} {
		var body string
		if tag == "answer" {
			body = answer
		} else {
			body = menu
		}
		if strings.Contains(body, "@@") {
			t.Fatalf("%s 渲染后残留 @@ 占位符:\n%s", tag, body)
		}
	}
	// 无 ISO 资源 → RepoReady=false + Warnings 非空 + Summary 透出告警。
	if plan.RepoReady {
		t.Fatal("无 iso-image 资源时 RepoReady 应为 false")
	}
	if len(plan.Warnings) == 0 {
		t.Fatal("无 iso-image 资源时 Warnings 不应为空")
	}
	for _, w := range plan.Warnings {
		if !strings.Contains(plan.Summary, w) {
			t.Errorf("Summary 未透出告警 %q: %q", w, plan.Summary)
		}
	}
	if plan.BaseURL != "http://192.168.10.5:8081/" {
		t.Fatalf("BaseURL 必须仍带 HTTPPort: %q", plan.BaseURL)
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestInstall_ProxyAlsoFullyDHCP 覆盖 proxy 模式：与 standalone 同为完全 DHCP。
func TestInstall_ProxyAlsoFullyDHCP(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	plan, err := s.PrepareInstall(defaultInstallInput()) // DHCPMode="proxy"
	if err != nil {
		t.Fatalf("proxy 备料失败: %v", err)
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	menu := readInstallArtifact(t, dir, plan.MenuName)
	imgargs := installImgargsLine(t, menu)
	if strings.Contains(answer, "--bootproto=static") ||
		!strings.Contains(answer, "--bootproto=dhcp") ||
		!strings.Contains(imgargs, "ip=dhcp") {
		t.Fatalf("proxy 应为完全 DHCP:\nanswer=%s\nimgargs=%s", answer, imgargs)
	}
	if !strings.Contains(answer, ":8081/iso/") || strings.Contains(answer, "/iso/SP3") {
		t.Fatalf("proxy 安装源 URL 仍需带端口且无假目录:\n%s", answer)
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestInstall_StaticModeRegression 保证 off / 空 DHCPMode 的静态写法不回归。
func TestInstall_StaticModeRegression(t *testing.T) {
	for _, mode := range []string{"off", ""} {
		t.Run("mode="+mode, func(t *testing.T) {
			s, dir, m := newInstallService(t)
			putInstallBaseArtifacts(t, dir, m)
			in := defaultInstallInput()
			in.DHCPMode = mode
			plan, err := s.PrepareInstall(in)
			if err != nil {
				t.Fatalf("mode=%q 备料失败: %v", mode, err)
			}
			answer := readInstallArtifact(t, dir, plan.AnswerName)
			menu := readInstallArtifact(t, dir, plan.MenuName)
			wantLine := "network --bootproto=static --ip=192.168.10.20 --netmask=255.255.255.0 " +
				"--gateway=192.168.10.1 --nameserver=192.168.10.1 --hostname=node-01"
			if !strings.Contains(answer, wantLine) {
				t.Fatalf("mode=%q 静态行回归不符:\n%s", mode, answer)
			}
			imgargs := installImgargsLine(t, menu)
			// 静态模式必须是 dracut 认的冒号分段格式；旧的 ip=<ip> gw=<gw> 里
			// gw= 不是内核参数，现场会掉 emergency shell。
			if !strings.Contains(imgargs, "ip=192.168.10.20::192.168.10.1:255.255.255.0") ||
				strings.Contains(imgargs, "gw=") || strings.Contains(imgargs, "ip=dhcp") {
				t.Fatalf("mode=%q 菜单静态段回归不符:\n%s", mode, imgargs)
			}
			if strings.Contains(answer, "@@") || strings.Contains(menu, "@@") {
				t.Fatalf("mode=%q 渲染后残留占位符", mode)
			}
			if !strings.Contains(answer, ":8081/iso/") || strings.Contains(answer, "/iso/SP3") {
				t.Fatalf("mode=%q 安装源 URL 仍需带端口且无假目录:\n%s", mode, answer)
			}
			assertInstallChainServable(t, s, dir, m, plan)
		})
	}
}

// TestInstall_RepoReadyFromISOImage 按 W2 契约登记 kind="iso-image" 整盘安装源：
// RepoReady=true、Warnings 为空、INSTALL_URL 精确指向 manifest 里的真实文件名，
// 且该 URL 经 HTTP 可达（/iso/ 只读前缀 + 真实 SHA 校验）。
func TestInstall_RepoReadyFromISOImage(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	const isoName = "iso/cccccccccccc/Kylin-SP3.iso"
	putArtifact(t, dir, m, isoName, "iso-image", []byte("SELF-AUTHORED-FAKE-ISO-DISK\n"), true)

	in := defaultInstallInput()
	in.DHCPMode = "standalone"
	in.OSVersion = "SP3"
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("带安装源备料失败: %v", err)
	}
	if !plan.RepoReady {
		t.Fatal("manifest 有 iso-image 时 RepoReady 应为 true")
	}
	if len(plan.Warnings) != 0 {
		t.Fatalf("RepoReady=true 时不应有缺介质告警: %v", plan.Warnings)
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	menu := readInstallArtifact(t, dir, plan.MenuName)
	wantURL := "url --url=http://192.168.10.5:8081/" + isoName
	if !strings.Contains(answer, wantURL) {
		t.Fatalf("应答安装源 URL 未按 W2 契约指向整盘 ISO:\nwant=%q\n%s", wantURL, answer)
	}
	// dracut 靠 cmdline 的 inst.repo/inst.stage2 在 Anaconda 之前找到 stage2；
	// 两者必须与 kickstart 的 url --url= 指向同一份真实 ISO（同源同值）。
	instURL := "http://192.168.10.5:8081/" + isoName
	imgargs := installImgargsLine(t, menu)
	for _, arg := range []string{"inst.repo=" + instURL, "inst.stage2=" + instURL} {
		if !strings.Contains(imgargs, arg) {
			t.Fatalf("菜单 imgargs 缺 %q（否则 dracut 报 /dev/root does not exist）:\n%s", arg, imgargs)
		}
	}
	if !strings.Contains(answer, "url --url="+instURL) {
		t.Fatalf("应答 kickstart 未指向同一安装源 %q:\n%s", instURL, answer)
	}
	if strings.Contains(menu, "@@") {
		t.Fatalf("菜单渲染后残留 @@ 占位符:\n%s", menu)
	}
	if strings.Contains(answer, "/iso/SP3") || strings.Contains(answer, "@@") ||
		strings.Contains(answer, "--bootproto=static") {
		t.Fatalf("带安装源时仍含错误内容:\n%s", answer)
	}
	if code, _ := httpGetBody(t, s, "/"+isoName); code != http.StatusOK {
		t.Errorf("安装源 /%s 应 200，得到 %d", isoName, code)
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestResolveInstallURL_PrefersInstallTree 覆盖安装源 URL 的三级优先级：
// ① treeinfo 安装树目录（末尾必须有斜杠）② 整盘 ISO ③ /iso/ 兜底告警。
func TestResolveInstallURL_PrefersInstallTree(t *testing.T) {
	const isoName = "iso/cccccccccccc/Kylin-SP3.iso"
	treeBody := []byte("[stage2]\nmainimage = images/install.img\n")
	t.Run("treeinfo wins", func(t *testing.T) {
		dir := t.TempDir()
		m := &Manifest{Version: 1, dir: dir}
		putArtifact(t, dir, m, "iso/abc123def456/.treeinfo", "treeinfo", treeBody, true)
		putArtifact(t, dir, m, "iso/abc123def456/images/install.img", "stage2", []byte("hsqsFAKE"), true)
		putArtifact(t, dir, m, isoName, "iso-image", []byte("FAKE-ISO"), true)
		u, ready, warnings := resolveInstallURL(m, dir, "192.168.10.5", 8081, "")
		want := "http://192.168.10.5:8081/iso/abc123def456/"
		if u != want || !ready || len(warnings) != 0 {
			t.Fatalf("treeinfo 应优先: url=%q ready=%v warnings=%v want=%q", u, ready, warnings, want)
		}
		if !strings.HasSuffix(u, "/") || strings.Contains(u, ".iso") {
			t.Fatalf("安装树 URL 必须以 / 结尾且不得指向整盘 ISO: %q", u)
		}
	})
	t.Run("whole ISO fallback", func(t *testing.T) {
		dir := t.TempDir()
		m := &Manifest{Version: 1, dir: dir}
		putArtifact(t, dir, m, isoName, "iso-image", []byte("FAKE-ISO"), true)
		u, ready, warnings := resolveInstallURL(m, dir, "192.168.10.5", 8081, "")
		if u != "http://192.168.10.5:8081/"+isoName || !ready || len(warnings) != 0 {
			t.Fatalf("无 treeinfo 时应回退整盘 ISO: url=%q ready=%v warnings=%v", u, ready, warnings)
		}
	})
	t.Run("treeinfo entry without file falls back", func(t *testing.T) {
		dir := t.TempDir()
		m := &Manifest{Version: 1, dir: dir}
		// 仅登记不落盘：firstInstallTreeDir 必须 Lstat 后跳过，不能用假目录。
		if err := m.AddOrUpdate(ManifestItem{
			Name: "iso/abc123def456/.treeinfo", Kind: "treeinfo",
			ExpectedSHA256: sha256Bytes(treeBody), Arch: "any", Version: "1", License: "self",
		}); err != nil {
			t.Fatal(err)
		}
		putArtifact(t, dir, m, isoName, "iso-image", []byte("FAKE-ISO"), true)
		u, ready, _ := resolveInstallURL(m, dir, "192.168.10.5", 8081, "")
		if u != "http://192.168.10.5:8081/"+isoName || !ready {
			t.Fatalf("treeinfo 未落盘时应回退整盘 ISO: url=%q ready=%v", u, ready)
		}
	})
	t.Run("no repo", func(t *testing.T) {
		dir := t.TempDir()
		m := &Manifest{Version: 1, dir: dir}
		u, ready, warnings := resolveInstallURL(m, dir, "192.168.10.5", 8081, "")
		if u != "http://192.168.10.5:8081/iso/" || ready || len(warnings) == 0 {
			t.Fatalf("无安装源应兜底 /iso/: url=%q ready=%v warnings=%v", u, ready, warnings)
		}
	})
}

// TestInstall_InstallTreeURLInMenuAndAnswer 证明菜单 inst.repo/inst.stage2 与
// kickstart url --url= 三处同源，且都指向解开的安装树目录而非整盘 ISO 文件。
func TestInstall_InstallTreeURLInMenuAndAnswer(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	const treeDir = "iso/abc123def456"
	putArtifact(t, dir, m, treeDir+"/.treeinfo", "treeinfo",
		[]byte("[stage2]\nmainimage = images/install.img\n"), true)
	putArtifact(t, dir, m, treeDir+"/images/install.img", "stage2", []byte("hsqsFAKE-STAGE2"), true)
	putArtifact(t, dir, m, "iso/cccccccccccc/Kylin-SP3.iso", "iso-image", []byte("FAKE-ISO"), true)

	plan, err := s.PrepareInstall(defaultInstallInput())
	if err != nil {
		t.Fatalf("安装树备料失败: %v", err)
	}
	wantURL := "http://192.168.10.5:8081/" + treeDir + "/"
	if !plan.RepoReady || len(plan.Warnings) != 0 {
		t.Fatalf("有安装树时 RepoReady/Warnings 契约不符: ready=%v warnings=%v", plan.RepoReady, plan.Warnings)
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	menu := readInstallArtifact(t, dir, plan.MenuName)
	imgargs := installImgargsLine(t, menu)
	for _, want := range []string{"inst.repo=" + wantURL, "inst.stage2=" + wantURL} {
		if !strings.Contains(imgargs, want) {
			t.Fatalf("菜单 imgargs 缺 %q（否则 dracut 仍报 /dev/root does not exist）:\n%s", want, imgargs)
		}
	}
	if !strings.Contains(answer, "url --url="+wantURL) {
		t.Fatalf("kickstart 未与菜单同源指向安装树目录 %q:\n%s", wantURL, answer)
	}
	if strings.Contains(answer, ".iso") || strings.Contains(imgargs, ".iso") ||
		strings.Contains(menu, "@@") || strings.Contains(answer, "@@") {
		t.Fatalf("安装树 URL 不得残留整盘 ISO 或占位符:\nmenu=%s\nanswer=%s", menu, answer)
	}
	for _, name := range []string{treeDir + "/.treeinfo", treeDir + "/images/install.img"} {
		if code, _ := httpGetBody(t, s, "/"+name); code != http.StatusOK {
			t.Errorf("安装树资源 /%s 应 HTTP 200，得到 %d", name, code)
		}
	}
	// treeinfo 声明的 mainimage 必须落在安装树 URL 之下，否则 dracut 按该相对路径 404。
	it, ok := m.Lookup(treeDir + "/images/install.img")
	if !ok || it.Kind != "stage2" {
		t.Fatalf("stage2 未按 images/install.img 登记: ok=%v item=%+v", ok, it)
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestInstall_Stage2ArgsOmittedWithoutISO 守住反向分支：没有 iso-image 时备料
// 仍必须成功（assertNoPlaceholder 通过），且菜单整段 inst.repo/inst.stage2
// 必须消失，不能留下 @@INSTALL_URL@@ 或指向 /iso/ 目录的假安装源。
func TestInstall_Stage2ArgsOmittedWithoutISO(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m) // 只有 loader / kernel / initrd，无 iso-image

	plan, err := s.PrepareInstall(defaultInstallInput())
	if err != nil {
		t.Fatalf("无 ISO 时备料不应失败: %v", err)
	}
	if plan.RepoReady || len(plan.Warnings) == 0 {
		t.Fatalf("无 ISO 时 RepoReady/Warnings 契约不符: ready=%v warnings=%v", plan.RepoReady, plan.Warnings)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	imgargs := installImgargsLine(t, menu)
	for _, bad := range []string{"inst.repo=", "inst.stage2=", "@@"} {
		if strings.Contains(imgargs, bad) || strings.Contains(menu, bad) {
			t.Fatalf("无 ISO 时菜单不应含 %q:\n%s", bad, menu)
		}
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// ---- Ubuntu autoinstall 引导链（casper + cloud-init NoCloud/net） ----

// ubuntuProfileBody 是 Ubuntu autoinstall profile body 的统一测试夹具。
func ubuntuProfileBody(plain string) string {
	return `{"__fmt":"profile","target_os":"ubuntu","hostname":"ubuntu-node",` +
		`"ip_mode":"dhcp","timezone":"Asia/Shanghai","root_password":"` + plain + `"}`
}

func TestPrepareInstall_UbuntuAutoinstallBootChain(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	const isoName = "iso/dddddddddddd/ubuntu-24.04-live-server-amd64.iso"
	putArtifact(t, dir, m, isoName, "iso-image", []byte("SELF-AUTHORED-FAKE-UBUNTU-ISO\n"), true)

	const plain = "Auto!2345"
	in := defaultInstallInput()
	in.OSType = "ubuntu"
	in.OSVersion = "24.04"
	in.AnswerBody = ubuntuProfileBody(plain)
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("Ubuntu autoinstall 备料失败: %v", err)
	}
	if !plan.RepoReady || len(overrideFreeWarnings(plan.Warnings)) != 0 {
		t.Fatalf("有整盘 ISO 时 RepoReady/Warnings 契约不符: ready=%v warnings=%v", plan.RepoReady, plan.Warnings)
	}

	stem := shortHash("ubuntu|24.04|192.168.10.20")
	// P3 起 auto 按固件双份：Plan 主名取 UEFI 端。
	userDataName := "answer/" + stem + ".uefi/user-data"
	metaDataName := "answer/" + stem + ".uefi/meta-data"
	biosDataName := "answer/" + stem + ".bios/user-data"
	biosMetaName := "answer/" + stem + ".bios/meta-data"
	if plan.AnswerName != userDataName || plan.CloudInitDir != "answer/"+stem+".uefi" {
		t.Fatalf("cloud-init 落盘名不符: answer=%q dir=%q", plan.AnswerName, plan.CloudInitDir)
	}
	// 7 个产物：BIOS/UEFI 两套 user-data+meta-data、两份菜单、chain。
	if len(plan.Registered) != 7 {
		t.Fatalf("Ubuntu 分支应登记 7 个产物，得到 %v", plan.Registered)
	}
	for _, n := range []string{userDataName, metaDataName, biosDataName, biosMetaName, plan.MenuName, plan.ChainName} {
		if _, ok := plan.Sha256[n]; !ok {
			t.Fatalf("产物 %q 未登记 SHA: %v", n, plan.Registered)
		}
	}

	// 菜单 imgargs：整行精确等于 Ubuntu 标准引导参数（裸分号，不转义）。
	wantArgs := "imgargs vmlinuz ip=dhcp cloud-config-url=/dev/null url=http://192.168.10.5:8081/" +
		isoName + " autoinstall ds=nocloud-net;s=http://192.168.10.5:8081/" + plan.CloudInitDir + "/"
	if got := installImgargsLine(t, plan.Preview); got != wantArgs {
		t.Fatalf("Ubuntu imgargs 不符:\nwant=%s\ngot =%s", wantArgs, got)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	for _, bad := range []string{"inst.repo=", "inst.stage2=", "autoinstall=", "@@"} {
		if strings.Contains(menu, bad) {
			t.Fatalf("Ubuntu 菜单不应含 %q:\n%s", bad, menu)
		}
	}

	// user-data：#cloud-config 开头且无明文口令；SHA 与真实文件一致。
	userData := readInstallArtifact(t, dir, userDataName)
	if !strings.HasPrefix(userData, "#cloud-config\n") {
		t.Fatalf("user-data 应以 #cloud-config 开头:\n%s", userData)
	}
	for _, src := range []string{userData, plan.Preview, plan.Summary} {
		if strings.Contains(src, plain) {
			t.Fatalf("明文口令泄漏到产物/返回值: %q", src)
		}
	}
	for _, n := range []string{userDataName, metaDataName} {
		sum, err := sha256File(filepath.Join(dir, filepath.FromSlash(n)))
		if err != nil || !strings.EqualFold(sum, plan.Sha256[n]) {
			t.Fatalf("产物 %q SHA 不符: real=%s plan=%s err=%v", n, sum, plan.Sha256[n], err)
		}
		it, ok := m.Lookup(n)
		if !ok || !strings.EqualFold(it.ExpectedSHA256, sum) {
			t.Fatalf("产物 %q 清单 SHA 不符: item=%+v real=%s", n, it, sum)
		}
	}

	// meta-data 的 local-hostname 取 InstallInput.Hostname（与菜单/变量同源，
	// 已过 ipxeSafe），profile body 的 hostname 则由 autoinstall identity 负责。
	metaData := readInstallArtifact(t, dir, metaDataName)
	var meta struct {
		InstanceID    string `yaml:"instance-id"`
		LocalHostname string `yaml:"local-hostname"`
	}
	if err := yaml.Unmarshal([]byte(metaData), &meta); err != nil {
		t.Fatalf("meta-data 不是合法 YAML: %v\n%s", err, metaData)
	}
	if meta.InstanceID != "oob-m1-"+stem || meta.LocalHostname != "node-01" {
		t.Fatalf("meta-data 内容不符: %+v\n%s", meta, metaData)
	}

	// 数据面：user-data / meta-data 与整盘 ISO 全部 HTTP 200。
	for _, n := range []string{userDataName, metaDataName, isoName} {
		if code, _ := httpGetBody(t, s, "/"+n); code != http.StatusOK {
			t.Errorf("Ubuntu 资源 /%s 应 200，得到 %d", n, code)
		}
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// 桌面模式必须给出「需可达 apt 镜像」的告警：server ISO 的 pool 不含
// ubuntu-desktop 及其依赖树，离线环境下 curtin 的 apt 会失败，而现场通常只
// 看到「装完少了一批包」。最小 server 安装不得出现这条告警（零噪声）。
func TestPrepareInstall_UbuntuDesktopWarnsAptMirror(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.AnswerBody = `{"__fmt":"profile","target_os":"ubuntu","answer_format":"autoinstall",` +
		`"desktop":"ubuntu-desktop","hostname":"node-01","root_password":"Auto!2345"}`
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("桌面模式备料应成功: %v", err)
	}
	var found bool
	for _, w := range plan.Warnings {
		if strings.Contains(w, "ubuntu-desktop") && strings.Contains(w, "apt") {
			found = true
		}
	}
	if !found {
		t.Fatalf("桌面模式应告警 apt 镜像不可达风险，实际 Warnings=%v", plan.Warnings)
	}
	if !strings.Contains(plan.Summary, "apt") {
		t.Fatalf("告警应透出到 Summary: %s", plan.Summary)
	}

	minimal := defaultInstallInput()
	minimal.AnswerBody = ubuntuProfileBody("Auto!2345")
	plan2, err := s.PrepareInstall(minimal)
	if err != nil {
		t.Fatalf("最小 server 备料应成功: %v", err)
	}
	for _, w := range plan2.Warnings {
		if strings.Contains(w, "ubuntu-desktop") {
			t.Fatalf("desktop=none 不应出现桌面告警: %v", plan2.Warnings)
		}
	}
}

// 桌面版介质（variant: desktop）走 NFS 路线时必须给出「此介质无法完成 NFS 装机」：
// 允许选，但点击当次就要把话说死。桌面 24.04 是 fsimage-layered 层式清单，
// 判据读仓库根的 casper/install-sources.yaml。
func TestPrepareInstall_DesktopISOOnNFSWarns(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	const sha = "cccccccccccc"
	repoCas := filepath.Join(dir, "repo", sha, "casper")
	if err := os.MkdirAll(repoCas, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoCas, "minimal.squashfs"), []byte("hsqs-desktop"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repoCas, "install-sources.yaml"),
		[]byte("  id: ubuntu-desktop\n  type: fsimage-layered\n  variant: desktop\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	putArtifact(t, dir, m, "iso/"+sha+"/vmlinuz", "kernel", []byte("SELF-AUTHORED-FAKE-VMLINUZ\n"), true)
	putArtifact(t, dir, m, "iso/"+sha+"/initrd", "initrd", []byte("SELF-AUTHORED-FAKE-INITRD\n"), true)
	putArtifact(t, dir, m, "iso/"+sha+"/ubuntu-24.04.1-desktop-amd64.iso", "iso-image",
		[]byte("SELF-AUTHORED-FAKE-DESKTOP-ISO\n"), true)

	in := defaultInstallInput()
	in.AnswerBody = ubuntuProfileBody("Auto!2345")
	in.ISOSha12 = sha // 只有指定 sha12 才会走 NFS 仓库分支（CasperRepoReady 需要 sha12）
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("桌面介质仍应允许选（备料不应失败）: %v", err)
	}
	var found bool
	for _, w := range plan.Warnings {
		if strings.Contains(w, "此介质无法完成 NFS 装机") {
			found = true
		}
	}
	if !found {
		t.Fatalf("桌面介质走 NFS 必须告警，实际 Warnings=%v", plan.Warnings)
	}
	if !strings.Contains(plan.Summary, "此介质无法完成 NFS 装机") {
		t.Fatalf("告警应透出到 Summary: %s", plan.Summary)
	}
	// 允许选的含义是引导链照常生成，不能因为告警就少产物。
	if len(plan.Registered) != 7 {
		t.Fatalf("告警不应影响产物登记，得到 %v", plan.Registered)
	}

	// same ISO 但仓库是 server 清单 → 不得出现该告警
	if err := os.WriteFile(filepath.Join(repoCas, "install-sources.yaml"),
		[]byte("  id: ubuntu-server\n  type: fsimage-layered\n  variant: server\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	putArtifact(t, dir, m, "iso/"+sha+"/ubuntu-24.04.5-live-server-amd64.iso", "iso-image",
		[]byte("SELF-AUTHORED-FAKE-SERVER-ISO\n"), true)
	plan2, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("server 介质备料失败: %v", err)
	}
	for _, w := range plan2.Warnings {
		if strings.Contains(w, "此介质无法完成 NFS 装机") {
			t.Fatalf("server 介质不应出现桌面介质告警: %v", plan2.Warnings)
		}
	}
}

// desktopISOOnNFS 的判据优先级：有 install-sources.yaml 时以 variant 为准，
// 没有时按 ISO 文件名兜底（名字可能被用户改过，只作兜底）。
func TestDesktopISOOnNFS(t *testing.T) {
	dir := t.TempDir()
	const sha = "cccccccccccc"
	if !desktopISOOnNFS(dir, sha, "iso/"+sha+"/ubuntu-24.04.1-desktop-amd64.iso") {
		t.Error("无仓库清单时应按文件名识别桌面介质")
	}
	if desktopISOOnNFS(dir, sha, "iso/"+sha+"/ubuntu-24.04.5-live-server-amd64.iso") {
		t.Error("server 文件名不应判成桌面介质")
	}
	repoCas := filepath.Join(dir, "repo", sha, "casper")
	if err := os.MkdirAll(repoCas, 0o755); err != nil {
		t.Fatal(err)
	}
	// 清单说是 server，即便文件名带 desktop 也必须信清单
	if err := os.WriteFile(filepath.Join(repoCas, "install-sources.yaml"),
		[]byte("  variant: server\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if desktopISOOnNFS(dir, sha, "iso/"+sha+"/ubuntu-desktop-fake.iso") {
		t.Error("install-sources.yaml 的 variant 应优先于文件名")
	}
	// 非法 sha12 不读清单，只走文件名兜底
	if !desktopISOOnNFS(dir, "../etc", "iso/x/ubuntu-desktop.iso") {
		t.Error("非法 sha12 时应回退文件名判据")
	}
}

func TestPrepareInstall_UbuntuAutoinstallWithoutISOWarns(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m) // 无 iso-image：必须告警但备料成功

	in := defaultInstallInput()
	in.AnswerBody = ubuntuProfileBody("Auto!2345")
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("缺 ISO 时 Ubuntu 备料仍应成功: %v", err)
	}
	if plan.RepoReady {
		t.Fatal("缺 ISO 时 RepoReady 应为 false")
	}
	if len(plan.Warnings) == 0 || !strings.Contains(plan.Warnings[0], "Ubuntu") {
		t.Fatalf("缺 ISO 时应有清晰的 Ubuntu 告警: %v", plan.Warnings)
	}
	if !strings.Contains(plan.Summary, plan.Warnings[0]) {
		t.Fatalf("告警应透出到 Summary: %s", plan.Summary)
	}
	line := installImgargsLine(t, plan.Preview)
	// /iso/ 兜底仍带端口；整行渲染无残留占位符；inst.repo 绝不能被静默拼回。
	if !strings.Contains(line, "url=http://192.168.10.5:8081/iso/ autoinstall ") ||
		strings.Contains(line, "inst.repo=") || strings.Contains(line, "@@") {
		t.Fatalf("缺 ISO 时 Ubuntu 菜单不符:\n%s", line)
	}
	if len(plan.Registered) != 7 {
		t.Fatalf("缺 ISO 仍需落盘 user-data/meta-data/menu/chain，得到 %v", plan.Registered)
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestPrepareInstall_NonUbuntuChainsZeroRegression 守住麒麟 / 纯文本 /
// Ubuntu preseed 三条老链路：应答仍是单文件，绝不出现 cloud-init 目录 /
// NoCloud datasource 参数。麒麟 / 纯文本继续走 RHEL dracut 菜单（inst.repo/
// inst.stage2 + ks=）；Ubuntu preseed 已改走 d-i 独立菜单（auto=true
// priority=critical + preseed/url），不再携带 inst.repo/inst.stage2。
// Windows 已改走 wimboot 独立菜单，由 TestPrepareInstall_WindowsWimbootMenu 单独覆盖。
func TestPrepareInstall_NonUbuntuChainsZeroRegression(t *testing.T) {
	const isoName = "iso/cccccccccccc/Kylin-SP3.iso"
	cases := []struct {
		name, osType, template, answerBody, answerSuffix, wantFlag string
		dracut                                                     bool
		wantOut                                                    int
	}{
		{"kylin profile", "kylin", "kickstart",
			`{"__fmt":"profile","target_os":"kylin","root_password":"K!2345"}`, ".ks", "inst.ks=", true, 5},
		{"老纯文本 body", "ubuntu", "kickstart", "text install\n", ".ks", "inst.ks=", true, 3},
		{"ubuntu preseed", "ubuntu", "preseed",
			`{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed","root_password":"P!2345"}`,
			".seed", "preseed/url=", false, 5},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, dir, m := newInstallService(t)
			putInstallBaseArtifacts(t, dir, m)
			putArtifact(t, dir, m, isoName, "iso-image", []byte("FAKE-ISO"), true)
			in := defaultInstallInput()
			in.OSType, in.Template, in.AnswerBody = tc.osType, tc.template, tc.answerBody
			plan, err := s.PrepareInstall(in)
			if err != nil {
				t.Fatalf("PrepareInstall 失败: %v", err)
			}
			if !strings.HasSuffix(plan.AnswerName, tc.answerSuffix) || plan.CloudInitDir != "" {
				t.Fatalf("老链路应答名/目录不符: answer=%q dir=%q", plan.AnswerName, plan.CloudInitDir)
			}
			// P3 起结构化 profile 未声明 firmware 即 auto：应答/菜单按 BIOS+UEFI
			// 各出一份，再加 chain；纯文本 body 不走双份，仍是单套。
			if len(plan.Registered) != tc.wantOut {
				t.Fatalf("老链路产物数不符，want=%d 得到 %v", tc.wantOut, plan.Registered)
			}
			line := installImgargsLine(t, readInstallArtifact(t, dir, plan.MenuName))
			if !strings.Contains(line, tc.wantFlag) {
				t.Fatalf("老链路菜单缺 %q:\n%s", tc.wantFlag, line)
			}
			if tc.dracut {
				for _, want := range []string{
					"inst.repo=http://192.168.10.5:8081/" + isoName,
					"inst.stage2=http://192.168.10.5:8081/" + isoName,
				} {
					if !strings.Contains(line, want) {
						t.Fatalf("dracut 菜单缺 %q:\n%s", want, line)
					}
				}
			} else {
				// d-i 不认 inst.repo/inst.stage2，带了反而是死参数。
				for _, bad := range []string{"inst.repo=", "inst.stage2="} {
					if strings.Contains(line, bad) {
						t.Fatalf("preseed 菜单不应含 dracut 参数 %q:\n%s", bad, line)
					}
				}
				if !strings.Contains(line, "auto=true") || !strings.Contains(line, "priority=critical") {
					t.Fatalf("preseed 菜单缺 d-i 自动安装开关:\n%s", line)
				}
			}
			for _, bad := range []string{"ds=nocloud-net", "cloud-config-url=", " autoinstall "} {
				if strings.Contains(line, bad) {
					t.Fatalf("老链路菜单不应含 Ubuntu 参数 %q:\n%s", bad, line)
				}
			}
			assertInstallChainServable(t, s, dir, m, plan)
		})
	}
}

// TestCollectKernelPair_SHA12Isolation 证明 ISOSha12 能隔离两份 ISO 的
// kernel/initrd：锁定 A 只取 A、锁定 B 只取 B、不锁定时保持老「全局第一条」。
func TestCollectKernelPair_SHA12Isolation(t *testing.T) {
	const shaA, shaB = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
	dir := t.TempDir()
	m := &Manifest{Version: 1, dir: dir}
	putArtifact(t, dir, m, "iso/"+shaA+"/vmlinuz", "kernel", []byte("KERNEL-A"), true)
	putArtifact(t, dir, m, "iso/"+shaA+"/initrd.img", "initrd", []byte("INITRD-A"), true)
	putArtifact(t, dir, m, "iso/"+shaB+"/vmlinuz", "kernel", []byte("KERNEL-B"), true)
	putArtifact(t, dir, m, "iso/"+shaB+"/initrd.img", "initrd", []byte("INITRD-B"), true)

	for _, tc := range []struct {
		name, sha12, wantKernel, wantInitrd string
	}{
		{"lock A", shaA, "iso/" + shaA + "/vmlinuz", "iso/" + shaA + "/initrd.img"},
		{"lock B", shaB, "iso/" + shaB + "/vmlinuz", "iso/" + shaB + "/initrd.img"},
		{"empty keeps first", "", "iso/" + shaA + "/vmlinuz", "iso/" + shaA + "/initrd.img"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			kernel, initrd := collectKernelPair(m, dir, nil, tc.sha12)
			if kernel != tc.wantKernel || initrd != tc.wantInitrd {
				t.Fatalf("sha12=%q: kernel/initrd=(%q,%q)，期望 (%q,%q)",
					tc.sha12, kernel, initrd, tc.wantKernel, tc.wantInitrd)
			}
		})
	}
}

// TestResolveInstallURL_SHA12Isolation 证明 ISOSha12 能隔离两份 ISO 的
// treeinfo 安装树目录：锁定谁就返回谁的目录 URL，不锁定仍取第一条。
func TestResolveInstallURL_SHA12Isolation(t *testing.T) {
	const shaA, shaB = "111111111111", "222222222222"
	dir := t.TempDir()
	m := &Manifest{Version: 1, dir: dir}
	treeBody := []byte("[stage2]\nmainimage = images/install.img\n")
	putArtifact(t, dir, m, "iso/"+shaA+"/.treeinfo", "treeinfo", treeBody, true)
	putArtifact(t, dir, m, "iso/"+shaB+"/.treeinfo", "treeinfo", treeBody, true)

	for _, tc := range []struct{ name, sha12, want string }{
		{"lock A", shaA, "http://192.168.10.5:8081/iso/" + shaA + "/"},
		{"lock B", shaB, "http://192.168.10.5:8081/iso/" + shaB + "/"},
		{"empty keeps first", "", "http://192.168.10.5:8081/iso/" + shaA + "/"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u, ready, warnings := resolveInstallURL(m, dir, "192.168.10.5", 8081, tc.sha12)
			if u != tc.want || !ready || len(warnings) != 0 {
				t.Fatalf("sha12=%q: url=%q ready=%v warnings=%v，期望 %q",
					tc.sha12, u, ready, warnings, tc.want)
			}
		})
	}
}

// TestPrepareInstall_WindowsWimbootMenu 覆盖 Windows 分支：wimboot 菜单、
// kernel/initrd 缺失豁免、WinPE 驱动/安装源待现场验证的告警进入 Warnings 与
// Summary、effectiveOS 参与 stem / OS_TYPE 注入。
func TestPrepareInstall_WindowsWimbootMenu(t *testing.T) {
	const windowsProfile = `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C"}`
	const wantWarning = "Windows 装机：boot.wim 由 Windows ISO 自动提取到介质目录、BCD/bootmgr 由 wimboot 从 WIM 中提取；仍需现场验证 WinPE 网卡驱动与 install.wim 安装源交付，本工具不承诺一遍装成"

	t.Run("wimboot chain and warning", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput() // OSType=ubuntu，TargetOS=windows 必须覆盖
		in.TargetOS = "windows"
		in.AnswerBody = windowsProfile
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("Windows 备料失败: %v", err)
		}
		if !strings.HasSuffix(plan.AnswerName, ".xml") || plan.CloudInitDir != "" {
			t.Fatalf("Windows 应答名/目录不符: answer=%q dir=%q", plan.AnswerName, plan.CloudInitDir)
		}
		menu := readInstallArtifact(t, dir, plan.MenuName)
		// Windows worker 已把模板收敛为最小 wimboot 链：只 initrd boot.wim，
		// BCD/bootmgr 由 wimboot 从 WIM 中提取，不再作为独立 initrd。
		// 本用例未显式 ISOSha12，WIM_PATH 由 kernel 路径 iso/aaaaaaaaaaaa/ 推导。
		for _, want := range []string{
			"kernel " + plan.BaseURL + "boot/wimboot",
			"initrd " + plan.BaseURL + "iso/aaaaaaaaaaaa/sources/boot.wim boot.wim",
			"imgargs wimboot quiet",
			"windows", // OS_TYPE 由 effectiveOS 注入
		} {
			if !strings.Contains(menu, want) {
				t.Fatalf("wimboot 菜单缺 %q:\n%s", want, menu)
			}
		}
		for _, bad := range []string{
			"imgargs vmlinuz", "inst.repo=", "inst.stage2=", "@@",
			"boot/BCD BCD", "bootmgr bootmgr",
		} {
			if strings.Contains(menu, bad) {
				t.Fatalf("wimboot 菜单不应含 %q:\n%s", bad, menu)
			}
		}
		foundWarn := false
		for _, w := range plan.Warnings {
			if w == wantWarning {
				foundWarn = true
			}
		}
		if !foundWarn {
			t.Fatalf("Warnings 缺 Windows 现场验证提示: %v", plan.Warnings)
		}
		if !strings.Contains(plan.Summary, wantWarning) {
			t.Fatalf("Summary 未透出 Windows 告警: %s", plan.Summary)
		}
		// stem 必须用 effectiveOS=windows 计算，而非表单里的 ubuntu。
		if wantStem := shortHash("windows|24.04|192.168.10.20"); !strings.Contains(plan.MenuName, wantStem) {
			t.Fatalf("菜单名未按 effectiveOS 计算 stem: %q want=%q", plan.MenuName, wantStem)
		}
		assertInstallChainServable(t, s, dir, m, plan)
	})

	t.Run("kernel and initrd are optional", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		// 只造 loader，故意不造 kernel/initrd：Windows 必须豁免 T-81。
		putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("LOADER"), true)
		in := defaultInstallInput()
		in.OSType = "windows"
		in.AnswerBody = windowsProfile
		// 无 kernel 可推导，WIM_PATH 只能来自显式 ISOSha12；两者皆空会 fail-closed T-78，
		// 与「kernel/initrd 可缺」是两件事：Windows 仍需介质目录来定位 boot.wim。
		in.ISOSha12 = "cccccccccccc"
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("Windows 应豁免 kernel/initrd 缺失: %v", err)
		}
		if plan.KernelName != "" || plan.InitrdName != "" {
			t.Fatalf("Windows kernel/initrd 应为空: %q / %q", plan.KernelName, plan.InitrdName)
		}
		menu := readInstallArtifact(t, dir, plan.MenuName)
		if strings.Contains(menu, "@@") || !strings.Contains(menu, "imgargs wimboot quiet") {
			t.Fatalf("缺内核时 wimboot 菜单仍应完整渲染:\n%s", menu)
		}
		if !strings.Contains(menu, "initrd "+plan.BaseURL+"iso/cccccccccccc/sources/boot.wim boot.wim") {
			t.Fatalf("ISOSha12 应驱动 WIM_PATH（无 kernel 可推导）:\n%s", menu)
		}
	})
}

// TestPrepareInstall_WindowsMediaWarnings 覆盖 P8 查出的缺陷：Windows 链路的安装源
// 是介质目录里的 WIM，不能沿用 kickstart 族的 resolveInstallURL 结论——此前
// 即使 install.wim 就在盘上，备料也会带出「缺少安装介质 … 麒麟 SP3」这条按别家
// 口径写的提示。就绪判据改为 WIM 实 stat，告警只留 Windows 自己的那条。
func TestPrepareInstall_WindowsMediaWarnings(t *testing.T) {
	const windowsProfile = `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C"}`

	t.Run("WIM 缺失时只报 WIM 告警", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.AnswerBody = windowsProfile
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("Windows 备料失败: %v", err)
		}
		if plan.RepoReady {
			t.Fatalf("install.wim 不存在时 RepoReady 必须为 false")
		}
		for _, w := range plan.Warnings {
			if strings.Contains(w, "麒麟") || strings.Contains(w, "缺少安装介质") {
				t.Fatalf("Windows 不该出现 kickstart 口径的缺介质告警: %q", w)
			}
		}
		found := false
		for _, w := range plan.Warnings {
			if w == warningWinInstallWIMMissing {
				found = true
			}
		}
		if !found {
			t.Fatalf("缺 WIM 应报 warningWinInstallWIMMissing: %v", plan.Warnings)
		}
	})

	t.Run("WIM 落盘即就绪", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/sources/boot.wim", "iso-image", []byte("BOOTWIM"), true)
		putArtifact(t, dir, m, "iso/aaaaaaaaaaaa/sources/install.wim", "iso-image", []byte("INSTALLWIM"), true)
		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.AnswerBody = windowsProfile
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("Windows 备料失败: %v", err)
		}
		if !plan.RepoReady {
			t.Fatalf("install.wim 已落盘时 RepoReady 应为 true，warnings=%v", plan.Warnings)
		}
		for _, w := range plan.Warnings {
			if strings.Contains(w, "麒麟") || w == warningWinInstallWIMMissing {
				t.Fatalf("WIM 就绪时不该出现该告警: %q", w)
			}
		}
		if strings.Contains(plan.Summary, "缺少安装介质") {
			t.Fatalf("Summary 误报缺介质: %s", plan.Summary)
		}
	})
}

// TestPrepareInstall_WindowsUnattendAutoLaunchScripts 覆盖 Windows 无人值守第一步：
// wimboot 注入 unattend.xml + winpeshl.ini + install.bat，WinPE 启动后由 winpeshl.ini
// 自动执行 install.bat，从而显式调用 setup.exe /unattend: 加载应答文件，跳过手动点"下一步"。
func TestPrepareInstall_WindowsUnattendAutoLaunchScripts(t *testing.T) {
	const windowsProfile = `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C"}`
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m) // kernel=iso/aaaaaaaaaaaa/vmlinuz 供 WIM_PATH 推导

	in := defaultInstallInput()
	in.TargetOS = "windows"
	in.AnswerBody = windowsProfile
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("Windows 无人值守备料失败: %v", err)
	}

	// 1) Windows 侧产物：answer + 双固件应答 + 双固件分区脚本 + 三个启动/工具脚本
	//    （winpeshl.ini / install.bat / oob-fetch.exe），再加 menu + boot/boot.ipxe = 10 个。
	if len(plan.Registered) != 10 {
		t.Fatalf("Windows 分支应登记 10 个产物，得到 %v", plan.Registered)
	}
	for _, name := range []string{
		"boot/unattend-uefi.xml", "boot/unattend-bios.xml",
		"boot/diskpart-uefi.txt", "boot/diskpart-bios.txt",
		"boot/winpeshl.ini", "boot/install.bat", "boot/oob-fetch.exe",
	} {
		registered := false
		for _, r := range plan.Registered {
			if r == name {
				registered = true
				break
			}
		}
		if !registered {
			t.Fatalf("Registered 缺产物 %q: %v", name, plan.Registered)
		}
		it, ok := m.Lookup(name)
		if !ok || (it.Kind != "script" && it.Kind != "answer") {
			t.Fatalf("产物 %q 登记类型不符: item=%+v", name, it)
		}
		sum, err := sha256File(filepath.Join(dir, filepath.FromSlash(name)))
		if err != nil || !strings.EqualFold(sum, plan.Sha256[name]) {
			t.Fatalf("产物 %q SHA 不符: real=%s plan=%s err=%v", name, sum, plan.Sha256[name], err)
		}
	}

	// 2) Preview 菜单只注入计划固件那一套（本用例 profile 未声明固件 → bios）：
	//    boot.wim + unattend/diskpart 各一份 + winpeshl/install/oob-fetch，
	//    且无残留占位符、不再引用旧的 answer/<stem>.xml 注入。
	menu := plan.Preview
	for _, want := range []string{
		"initrd " + plan.BaseURL + "iso/aaaaaaaaaaaa/sources/boot.wim boot.wim",
		"initrd " + plan.BaseURL + "boot/unattend-bios.xml unattend-bios.xml",
		"initrd " + plan.BaseURL + "boot/diskpart-bios.txt diskpart-bios.txt",
		"initrd " + plan.BaseURL + "boot/winpeshl.ini winpeshl.ini",
		"initrd " + plan.BaseURL + "boot/install.bat install.bat",
		"initrd " + plan.BaseURL + "boot/oob-fetch.exe oob-fetch.exe",
	} {
		if !strings.Contains(menu, want) {
			t.Fatalf("菜单缺注入行 %q:\n%s", want, menu)
		}
	}
	// 固件改为计划即事实后，非计划固件那份不再进 initrd（文件仍落盘，供下次换固件复用）。
	for _, unwanted := range []string{
		"initrd " + plan.BaseURL + "boot/unattend-uefi.xml unattend-uefi.xml",
		"initrd " + plan.BaseURL + "boot/diskpart-uefi.txt diskpart-uefi.txt",
	} {
		if strings.Contains(menu, unwanted) {
			t.Fatalf("菜单不得再注入非计划固件的 %q:\n%s", unwanted, menu)
		}
	}
	if strings.Contains(menu, plan.AnswerName) {
		t.Fatalf("菜单不得再注入 answer/<stem>.xml（应答按固件拆成两份）:\n%s", menu)
	}
	if strings.Contains(menu, "@@") {
		t.Fatalf("菜单渲染后残留占位符:\n%s", menu)
	}

	// 3) 落盘脚本正文：winpeshl.ini 指向 install.bat；install.bat 按计划固件（此处未
	// 声明 → bios）选分区脚本，下载 install.wim 到本地盘并校验字节数，
	// 再用 DISM apply-image 落盘（缺省 index=1）。
	ini := readInstallArtifact(t, dir, "boot/winpeshl.ini")
	if !strings.Contains(ini, "[LaunchApps]") || !strings.Contains(ini, `"install.bat"`) {
		t.Fatalf("winpeshl.ini 内容不符: %q", ini)
	}
	bat := readInstallArtifact(t, dir, "boot/install.bat")
	for _, want := range []string{
		"wpeinit",
		"PEFirmwareType",
		`set "OOBFW=bios"`,
		`echo === OOB-M1 firmware=%OOBFW% (from plan) ===`,
		`copy /y X:\Windows\System32\unattend-%OOBFW%.xml X:\Windows\System32\unattend.xml`,
		`copy /y X:\Windows\System32\unattend-%OOBFW%.xml X:\autounattend.xml`,
		`copy /y X:\Windows\System32\unattend-%OOBFW%.xml C:\autounattend.xml`,
		`copy /y X:\Windows\System32\unattend-%OOBFW%.xml C:\Windows\Panther\unattend.xml`,
		`dism /image:C:\ /apply-unattend:C:\Windows\Panther\unattend.xml`,
		`diskpart /s X:\Windows\System32\diskpart-%OOBFW%.txt`,
		"=== OOB-M1 diskpart: no fixed disk visible (check storage driver) ===",
		"iso/aaaaaaaaaaaa/sources/install.wim",
		winLocalWIMPath,
		winFetchExeName + " fetch",
		"dism /apply-image /imagefile:" + winLocalWIMPath + " /index:1 /applydir:C:\\",
		"=== OOB-M1 image edition check ===",
		`dism /image:C:\ /get-currentedition`,
		`dism /image:C:\ /get-version`,
		"mode con lines=50",
		"timeout /t 30 /nobreak",
		"if errorlevel 1 ping -n 31 127.0.0.1 >nul",
		`bcdboot C:\Windows /s C: /f BIOS`,
		`bcdboot C:\Windows /s S: /f UEFI`,
		`:oobfw_boot_uefi`,
		`copy /y C:\Windows\Boot\EFI\bootmgfw.efi S:\EFI\Microsoft\Boot\bootmgfw.efi`,
		`bcdedit /store S:\EFI\Microsoft\Boot\BCD /createstore`,
		`path \Windows\system32\winload.efi`,
		`bcdedit /createstore C:\Boot\BCD`,
		`bcdedit /store C:\Boot\BCD /create {default}`,
		":oobfw_boot_done",
		"wpeutil reboot",
	} {
		if !strings.Contains(bat, want) {
			t.Fatalf("install.bat 缺 %q:\n%s", want, bat)
		}
	}
	// 离线伪造 generalize 的三步必须彻底消失：留下的 SysprepStatus
	// （GeneralizationState=7 / CleanupState=2）会让首启 OOBE 正常跑完却登录报
	// 「指定的域不存在，或无法联系」。UnattendCreatedUser 同理。
	for _, forbidden := range []string{"UnattendCreatedUser", "GeneralizationState", "CleanupState", "SystemSetupInProgress", "HKLM\\OOBSYS"} {
		if strings.Contains(bat, forbidden) {
			t.Fatalf("install.bat 不得再写 %q（会带歪账户登录态）:\n%s", forbidden, bat)
		}
	}
	// 双固件分区脚本内容：UEFI 建 EFI+MSR，BIOS 用 MBR + active。
	if got := readInstallArtifact(t, dir, "boot/diskpart-uefi.txt"); !strings.Contains(got, "convert gpt") || !strings.Contains(got, "create partition efi size=100") {
		t.Fatalf("diskpart-uefi.txt 内容不符: %q", got)
	}
	if got := readInstallArtifact(t, dir, "boot/diskpart-bios.txt"); !strings.Contains(got, "convert mbr") || !strings.Contains(got, "active") {
		t.Fatalf("diskpart-bios.txt 内容不符: %q", got)
	}
	// 双固件应答：DISM 路线无 InstallTo/InstallFrom/MetaData/windowsPE，只剩 specialize/oobeSystem。
	for _, name := range []string{"boot/unattend-uefi.xml", "boot/unattend-bios.xml"} {
		got := readInstallArtifact(t, dir, name)
		for _, forbidden := range []string{"InstallTo", "InstallFrom", "MetaData", "windowsPE", "ImageInstall", "AcceptEula"} {
			if strings.Contains(got, forbidden) {
				t.Fatalf("%s 不得含 %q:\n%s", name, forbidden, got)
			}
		}
		if !strings.Contains(got, `<settings pass="specialize">`) || !strings.Contains(got, `<settings pass="oobeSystem">`) {
			t.Fatalf("%s 必须只剩 specialize/oobeSystem:\n%s", name, got)
		}
	}

	// 4) 数据面：注入脚本 HTTP 可达（清单外路径会 404）。
	for _, name := range []string{
		"boot/unattend-uefi.xml", "boot/unattend-bios.xml",
		"boot/diskpart-uefi.txt", "boot/diskpart-bios.txt",
		"boot/winpeshl.ini", "boot/install.bat", "boot/oob-fetch.exe",
	} {
		if code, _ := httpGetBody(t, s, "/"+name); code != http.StatusOK {
			t.Errorf("注入产物 /%s 应 HTTP 200，得到 %d", name, code)
		}
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestPrepareInstall_WinProductKeyFromForm 钉死「一次性产品密钥」链路：
// InstallInput.WinProductKey 只在本次渲染中注入 profile body，最终只落
// install.bat 的 dism /Set-ProductKey（应答文件里一处都不许出现）；应答已无
// MetaData/windowsPE；非 windows 时该字段完全零影响。
func TestPrepareInstall_WinProductKeyFromForm(t *testing.T) {
	const key = "W3GGN-FT8W3-Y4M27-J84CP-Q3VJ9"
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.TargetOS = "windows"
	in.AnswerBody = `{"__fmt":"profile","target_os":"windows"}`
	in.WinProductKey = key
	if _, err := s.PrepareInstall(in); err != nil {
		t.Fatalf("带产品密钥的 Windows 备料失败: %v", err)
	}
	for _, name := range []string{"boot/unattend-uefi.xml", "boot/unattend-bios.xml"} {
		got := readInstallArtifact(t, dir, name)
		// 密钥**不得**写进应答：Shell-Setup\ProductKey 在 Server 2019 会被判无效
		// （0x80220006，整份 specialize 应答拒绝处理，2026-12-03 整机实测）。
		if strings.Contains(got, "ProductKey") || strings.Contains(got, key) {
			t.Fatalf("%s 不得出现 ProductKey（改由 dism 注入）:\n%s", name, got)
		}
		for _, forbidden := range []string{"<MetaData", "windowsPE", "InstallFrom", "ImageInstall"} {
			if strings.Contains(got, forbidden) {
				t.Fatalf("%s 有密钥时不得输出 %s:\n%s", name, forbidden, got)
			}
		}
	}
	// 密钥只走离线镜像：不带密钥时首启 OOBE 必停密钥页。
	if bat := readInstallArtifact(t, dir, "boot/install.bat"); !strings.Contains(bat, "dism /image:C:\\ /Set-ProductKey:"+key) {
		t.Fatalf("install.bat 缺 dism /Set-ProductKey:\n%s", bat)
	}

	// Linux 链路夹带该字段：不读、不进产物（零回归）。
	other := defaultInstallInput()
	other.WinProductKey = key
	plan, err := s.PrepareInstall(other)
	if err != nil {
		t.Fatalf("非 Windows 链路被密钥字段影响: %v", err)
	}
	if strings.Contains(readInstallArtifact(t, dir, plan.AnswerName), key) {
		t.Fatalf("非 Windows 应答不得出现产品密钥")
	}
}

// TestPrepareInstall_WinProductKeyRequiresProfile 钉死：没有结构化配置模板时
// 提供密钥必须报模板错误（静默丢弃会变成「填了 key 却按 INDEX 装」的假绿）。
func TestPrepareInstall_WinProductKeyRequiresProfile(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.TargetOS = "windows"
	in.WinProductKey = "W3GGN-FT8W3-Y4M27-J84CP-Q3VJ9"
	if _, err := s.PrepareInstall(in); err == nil || AsCode(err) != CodeTemplate {
		t.Fatalf("无 profile 正文时应返回 T-79，实际 err=%v", err)
	}
}

// TestPrepareInstall_WindowsProductKeyRequired 钉死 T-141：Windows 目标缺产品密钥
// 必须在备料阶段拒绝。发布版 install.wim 不带密钥时首启 OOBE 必停密钥页，硬跳过会
// 留在半 OOBE（2026-12-03 整机实测：能设口令但登不进桌面）；Linux 目标不受影响。
func TestPrepareInstall_WindowsProductKeyRequired(t *testing.T) {
	const noKeyProfile = `{"__fmt":"profile","target_os":"windows","root_password":"W!2345"}`

	t.Run("windows without key is rejected", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.AnswerBody = noKeyProfile
		if _, err := s.PrepareInstall(in); err == nil || AsCode(err) != CodeWinProductKeyMissing {
			t.Fatalf("无密钥的 Windows 备料应 T-141，实际 err=%v", err)
		}
	})

	t.Run("linux without key still prepares", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput()
		in.TargetOS, in.AnswerBody = "kylin", `{"__fmt":"profile","root_password":"K!2345"}`
		if _, err := s.PrepareInstall(in); err != nil {
			t.Fatalf("Linux 目标不受 T-141 影响，实际 %v", err)
		}
	})
}

// TestPrepareInstall_WindowsLocaleWarning 钉死「Windows 模板缺 locale 只告警不阻断」：
// 应答缺 International-Core 段时首启必弹 OOBE 语言页（2026-12-05 整机实测），
// 但老模板仍要能备料，因此只产出 warningWinLocaleMissing，不返回错误。
func TestPrepareInstall_WindowsLocaleWarning(t *testing.T) {
	const noLocale = `{"__fmt":"profile","target_os":"windows","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C"}`
	const withLocale = `{"__fmt":"profile","target_os":"windows","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C","locale":"zh_CN.UTF-8","keyboard":"cn"}`

	has := func(ws []string, want string) bool {
		for _, w := range ws {
			if w == want {
				return true
			}
		}
		return false
	}

	t.Run("missing locale warns", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.AnswerBody = noLocale
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("缺 locale 不该阻断备料，实际 %v", err)
		}
		if !has(plan.Warnings, warningWinLocaleMissing) {
			t.Fatalf("缺 locale 应报 warningWinLocaleMissing，实际 %v", plan.Warnings)
		}
	})

	t.Run("locale present does not warn", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.AnswerBody = withLocale
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("带 locale 的 Windows 备料失败: %v", err)
		}
		if has(plan.Warnings, warningWinLocaleMissing) {
			t.Fatalf("已给 locale 不该再报语言告警，实际 %v", plan.Warnings)
		}
	})
}

// TestPrepareInstall_WindowsWIMPathDerivation 覆盖 @@WIM_PATH@@ 的取值契约：
// ISOSha12 优先、无 ISOSha12 时从 kernel 路径推导、两者皆无则 fail-closed T-78；
// 值为相对路径（BASE_URL 提供 http 前缀），绝不静默写死 boot/ 自备路径。
func TestPrepareInstall_WindowsWIMPathDerivation(t *testing.T) {
	const sha = "eeeeeeeeeeee"
	const kernelSHA = "aaaaaaaaaaaa"
	const windowsProfile = `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C"}`

	t.Run("ISOSha12 wins over kernel path", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		// 内核放在 kernelSHA 目录，但显式锁定 sha 介质；WIM 路径必须取显式 sha。
		putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("LOADER"), true)
		putArtifact(t, dir, m, "iso/"+sha+"/vmlinuz", "kernel", []byte("K"), true)
		putArtifact(t, dir, m, "iso/"+sha+"/initrd.img", "initrd", []byte("I"), true)

		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.ISOSha12 = sha
		in.AnswerBody = windowsProfile
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("显式 ISOSha12 的 Windows 备料失败: %v", err)
		}
		menu := readInstallArtifact(t, dir, plan.MenuName)
		want := "initrd " + plan.BaseURL + "iso/" + sha + "/sources/boot.wim boot.wim"
		if !strings.Contains(menu, want) {
			t.Fatalf("WIM_PATH 应取显式 ISOSha12 %q:\n%s", want, menu)
		}
		assertInstallChainServable(t, s, dir, m, plan)
	})

	t.Run("derives from kernel when ISOSha12 empty", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m) // kernel = iso/aaaaaaaaaaaa/vmlinuz

		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.AnswerBody = windowsProfile
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("从 kernel 推导 WIM_PATH 失败: %v", err)
		}
		menu := readInstallArtifact(t, dir, plan.MenuName)
		want := "initrd " + plan.BaseURL + "iso/" + kernelSHA + "/sources/boot.wim boot.wim"
		if !strings.Contains(menu, want) {
			t.Fatalf("WIM_PATH 应从 kernel 的 iso/<sha12>/ 推导 %q:\n%s", want, menu)
		}
	})

	t.Run("no sha source fails closed", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		// 只有 loader，既无 ISOSha12 也无 kernel：WIM_PATH 为空，
		// substitute 必须 fail-closed（T-78），绝不回退写死的 boot/ 自备路径。
		putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("LOADER"), true)
		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.AnswerBody = windowsProfile
		plan, err := s.PrepareInstall(in)
		if AsCode(err) != CodeScript {
			t.Fatalf("无 sha 来源应归一 T-78，得到 %q (err=%v)", AsCode(err), err)
		}
		if plan.MenuName != "" || plan.Preview != "" {
			t.Fatalf("fail-closed 不得产出菜单: %+v", plan)
		}
	})
}

// TestPrepareInstall_WinImageSelectionInBAT 钉死 DISM 选卷口径在 install.bat 内：
// index 模式直接 /index:<N>（空回退 1）；name 模式在 WinPE 内 get-wiminfo 解析
// 索引/名称配对，找不到或重名歧义都不 apply，打印可用卷清单后 goto fail。
func TestPrepareInstall_WinImageSelectionInBAT(t *testing.T) {
	const sha = "aaaaaaaaaaaa"
	windowsIn := func(body string) InstallInput {
		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.ISOSha12 = sha
		in.AnswerBody = body
		return in
	}

	t.Run("index 模式按序号 apply", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		body := `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C",` +
			`"win_image_mode":"index","win_image_key":"2"}`
		plan, err := s.PrepareInstall(windowsIn(body))
		if err != nil {
			t.Fatalf("index 模式备料失败: %v", err)
		}
		bat := readInstallArtifact(t, dir, "boot/install.bat")
		if !strings.Contains(bat, "/index:2 /applydir:C:\\") {
			t.Fatalf("index=2 应生成 /index:2 apply 行:\n%s", bat)
		}
		if strings.Contains(bat, "get-wiminfo") {
			t.Fatalf("index 模式不应走 get-wiminfo 名称解析:\n%s", bat)
		}
		assertInstallChainServable(t, s, dir, m, plan)
	})

	t.Run("index 空键回退 1", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		body := `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C",` +
			`"win_image_mode":"index"}`
		if _, err := s.PrepareInstall(windowsIn(body)); err != nil {
			t.Fatalf("index 空键备料失败: %v", err)
		}
		bat := readInstallArtifact(t, dir, "boot/install.bat")
		if !strings.Contains(bat, "/index:1 /applydir:C:\\") {
			t.Fatalf("index 空键应回退 /index:1:\n%s", bat)
		}
	})

	t.Run("name 模式 get-wiminfo 解析与失败清单", func(t *testing.T) {
		const imgName = "Windows Server 2012 R2 SERVERSTANDARD"
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		body := `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C",` +
			`"win_image_mode":"name","win_image_key":"` + imgName + `"}`
		plan, err := s.PrepareInstall(windowsIn(body))
		if err != nil {
			t.Fatalf("name 模式备料失败: %v", err)
		}
		bat := readInstallArtifact(t, dir, "boot/install.bat")
		for _, want := range []string{
			// 必须带 /English：中文 WinPE 的 dism 输出为「索引 / 名称」，按英文字段解析会 0 命中。
			`dism /English /get-wiminfo /wimfile:` + winLocalWIMPath,
			`set "OOBNAME=` + imgName + `"`,
			// 解析按冒号切键值：delims 只留冒号，值内部空格保留；兼容 Index:/Index : 两种写法。
			`for /f "tokens=1,* delims=:" %%M in ("%%L") do (`,
			`set "OOBKEY=%%M"`,
			`set "OOBVAL=%%N"`,
			`if /i "!OOBKEY!"=="Index"`,
			`if /i "!OOBKEY!"=="Name" if /i "!OOBVAL!"=="!OOBNAME!"`,
			"set /a OOBMATCH+=1",
			`if "!OOBMATCH!"=="1" goto oob_name_picked`,
			"not found or ambiguous; available volumes:",
			":oob_name_picked",
			"dism /apply-image /imagefile:" + winLocalWIMPath + " /index:!OOBPICK! /applydir:C:\\",
		} {
			if !strings.Contains(bat, want) {
				t.Fatalf("name 模式 bat 缺 %q:\n%s", want, bat)
			}
		}
		// name 模式不得写死固定序号 apply。
		if strings.Contains(bat, "/index:1 /applydir:") || strings.Contains(bat, "/index:2 /applydir:") {
			t.Fatalf("name 模式不得写死 /index 序号:\n%s", bat)
		}
		// 解析与失败清单两处都必须带 /English，否则中文 PE 下恒 0 命中。
		if got := strings.Count(bat, `dism /English /get-wiminfo`); got != 2 {
			t.Fatalf("/English get-wiminfo 应出现 2 次（解析 + 失败清单），实际 %d 次:\n%s", got, bat)
		}
		assertInstallChainServable(t, s, dir, m, plan)
	})
}

// TestPrepareInstall_WinSourcePathDownloadSource 钉死 win_source_path 接到下载源：
// 空值回退 sources/install.wim；自定义介质内相对路径决定下载 URL，字节校验取
// 服务端 stat 的真实文件大小；非法值 fail-closed 归一既有模板错误码。
func TestPrepareInstall_WinSourcePathDownloadSource(t *testing.T) {
	const sha = "aaaaaaaaaaaa"
	windowsIn := func(body string) InstallInput {
		in := defaultInstallInput()
		in.TargetOS = "windows"
		in.ISOSha12 = sha
		in.AnswerBody = body
		return in
	}

	t.Run("空值回退缺省 install.wim", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		body := `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C"}`
		if _, err := s.PrepareInstall(windowsIn(body)); err != nil {
			t.Fatalf("缺省源备料失败: %v", err)
		}
		bat := readInstallArtifact(t, dir, "boot/install.bat")
		if !strings.Contains(bat, "iso/"+sha+"/sources/install.wim") {
			t.Fatalf("空 win_source_path 应回退 sources/install.wim:\n%s", bat)
		}
	})

	t.Run("自定义相对路径跟随下载源与真实字节大小", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		wimData := []byte("FAKE-CUSTOM-WIM-BYTES")
		putArtifact(t, dir, m, "iso/"+sha+"/sources/custom.wim", "kernel", wimData, true)
		body := `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C",` +
			`"win_source_path":"sources/custom.wim"}`
		plan, err := s.PrepareInstall(windowsIn(body))
		if err != nil {
			t.Fatalf("自定义源备料失败: %v", err)
		}
		bat := readInstallArtifact(t, dir, "boot/install.bat")
		wantURL := "iso/" + sha + "/sources/custom.wim"
		if !strings.Contains(bat, wantURL) {
			t.Fatalf("下载 URL 应跟随 win_source_path %q:\n%s", wantURL, bat)
		}
		// 字节校验值必须是服务端 stat 的真实文件大小，不再用 ISO 目录头长度。
		wantSize := strconv.Itoa(len(wimData))
		if !strings.Contains(bat, wantSize) {
			t.Fatalf("字节校验应取真实文件大小 %s:\n%s", wantSize, bat)
		}
		if strings.Contains(bat, "iso/"+sha+"/sources/install.wim") {
			t.Fatalf("自定义源不得再引用缺省 install.wim:\n%s", bat)
		}
		assertInstallChainServable(t, s, dir, m, plan)
	})

	t.Run("非法路径 fail-closed", func(t *testing.T) {
		// 切片值是 JSON 串内的字面量；反斜杠在 JSON 里写成 \\，解码后为单反斜杠。
		for _, bad := range []string{`../x.wim`, `C:\\x.wim`, "x.iso", `sources\\a.wim`, `sources/a&b.wim`, `/abs/x.wim`} {
			s, dir, m := newInstallService(t)
			putInstallBaseArtifacts(t, dir, m)
			body := `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C",` +
				`"win_source_path":"` + bad + `"}`
			_, err := s.PrepareInstall(windowsIn(body))
			if AsCode(err) != CodeTemplate {
				t.Errorf("win_source_path=%q 应归一 T-79，得到 %q (err=%v)", bad, AsCode(err), err)
			}
			_ = dir
			_ = m
		}
	})
}

// TestPrepareInstall_EffectiveOSAndISOSha12 覆盖一致性防错配、非法 sha12 拒绝，
// 以及端到端按 ISOSha12 锁定内核/安装源（多 ISO 不再串用）。
func TestPrepareInstall_EffectiveOSAndISOSha12(t *testing.T) {
	const kylinProfile = `{"__fmt":"profile","target_os":"kylin","root_password":"K!2345"}`
	t.Run("TargetOS overrides form OSType", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput() // OSType=ubuntu
		in.TargetOS = "kylin"
		in.AnswerBody = kylinProfile
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("备料失败: %v", err)
		}
		if !strings.Contains(plan.Summary, "kylin") {
			t.Fatalf("Summary 应用 effectiveOS: %s", plan.Summary)
		}
		if wantStem := shortHash("kylin|24.04|192.168.10.20"); !strings.Contains(plan.MenuName, wantStem) {
			t.Fatalf("stem 应用 effectiveOS: %q want=%q", plan.MenuName, wantStem)
		}
		assertInstallChainServable(t, s, dir, m, plan)
	})
	t.Run("TargetOS conflicts with answer body is rejected", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput()
		in.TargetOS = "ubuntu" // 方案说 Ubuntu，应答体却是麒麟 → 必须拒绝
		in.AnswerBody = kylinProfile
		_, err := s.PrepareInstall(in)
		if AsCode(err) != CodePlanOSAnswerMismatch {
			t.Fatalf("OS 错配应归一 CodePlanOSAnswerMismatch(T-103)，得到 %q (err=%v)", AsCode(err), err)
		}
	})
	t.Run("invalid ISOSha12 is rejected", func(t *testing.T) {
		for _, bad := range []string{"abc", "AAAAAAAAAAAA", "aaaaaaaaaaag", "../aaaaaaaa", "aaaaaaaaaaaa/"} {
			s, dir, m := newInstallService(t)
			putInstallBaseArtifacts(t, dir, m)
			in := defaultInstallInput()
			in.ISOSha12 = bad
			_, err := s.PrepareInstall(in)
			if AsCode(err) != CodeConfig {
				t.Errorf("ISOSha12=%q 应归一 CodeConfig，得到 %q (err=%v)", bad, AsCode(err), err)
			}
		}
	})
	t.Run("ISOSha12 locks kernel and install source end to end", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		const shaKylin, shaUbuntu = "aaaaaaaaaaaa", "bbbbbbbbbbbb"
		putArtifact(t, dir, m, "boot/undionly.kpxe", "gpl_binary", []byte("LOADER"), true)
		putArtifact(t, dir, m, "iso/"+shaKylin+"/vmlinuz", "kernel", []byte("K-KYLIN"), true)
		putArtifact(t, dir, m, "iso/"+shaKylin+"/initrd.img", "initrd", []byte("I-KYLIN"), true)
		putArtifact(t, dir, m, "iso/"+shaKylin+"/Kylin-SP3.iso", "iso-image", []byte("ISO-K"), true)
		putArtifact(t, dir, m, "iso/"+shaUbuntu+"/vmlinuz", "kernel", []byte("K-UBUNTU"), true)
		putArtifact(t, dir, m, "iso/"+shaUbuntu+"/initrd.img", "initrd", []byte("I-UBUNTU"), true)
		putArtifact(t, dir, m, "iso/"+shaUbuntu+"/ubuntu-24.04.iso", "iso-image", []byte("ISO-U"), true)

		in := defaultInstallInput()
		in.TargetOS = "kylin"
		in.ISOSha12 = shaUbuntu // 锁定 Ubuntu 介质，绝不能串用麒麟内核
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("锁定介质备料失败: %v", err)
		}
		if plan.KernelName != "iso/"+shaUbuntu+"/vmlinuz" ||
			plan.InitrdName != "iso/"+shaUbuntu+"/initrd.img" {
			t.Fatalf("内核/initrd 未锁定到 %s: %q / %q", shaUbuntu, plan.KernelName, plan.InitrdName)
		}
		answer := readInstallArtifact(t, dir, plan.AnswerName)
		wantURL := "url --url=http://192.168.10.5:8081/iso/" + shaUbuntu + "/ubuntu-24.04.iso"
		if !strings.Contains(answer, wantURL) {
			t.Fatalf("安装源未锁定到 %s: %s", shaUbuntu, answer)
		}
		if strings.Contains(answer, shaKylin) || strings.Contains(plan.Preview, shaKylin) {
			t.Fatalf("锁定 Ubuntu 介质后仍出现麒麟 sha12:\nanswer=%s\nmenu=%s", answer, plan.Preview)
		}
		assertInstallChainServable(t, s, dir, m, plan)
	})
}

// ---- ③自定义 ipxe 模板真正生效：覆盖优先 / fail-closed / 零回归 ----

// customIpxeMenuBody 是含合法占位符的测试菜单正文（自带唯一标记，便于与内置菜单区分）。
const customIpxeMenuBody = "#!ipxe\n# CUSTOM-MENU-MARKER\n" +
	"kernel @@BASE_URL@@@@KERNEL@@\n" +
	"initrd @@BASE_URL@@@@INITRD@@\n" +
	"imgargs vmlinuz @@IMGARGS_NET@@ @@KS_FLAG@@=@@BASE_URL@@@@ANSWER@@\n" +
	"boot || goto failed\n"

// TestPrepareInstall_CustomIpxeBodyTakesEffect 证明方案引用的 ipxe 正文真正成为
// 下发菜单：自定义标记进入产物，@@BASE_URL@@/@@KERNEL@@ 等标量与 @@IMGARGS_NET@@
// 复合段仍走同一套注入与无残留断言；Preview 与落盘正文一致。
func TestPrepareInstall_CustomIpxeBodyTakesEffect(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.IpxeBody = customIpxeMenuBody
	in.IpxeTargetOS = " ubuntu " // 归一（去空格 + 小写）后应与 effectiveOS=ubuntu 一致

	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("自定义 ipxe 正文备料失败: %v", err)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	for _, want := range []string{
		"CUSTOM-MENU-MARKER",
		"kernel http://192.168.10.5:8081/iso/aaaaaaaaaaaa/vmlinuz",
		"initrd http://192.168.10.5:8081/iso/bbbbbbbbbbbb/initrd.img",
		"ip=dhcp", // @@IMGARGS_NET@@ 由复合注入按 proxy 模式写入
		"inst.ks=http://192.168.10.5:8081/",
	} {
		if !strings.Contains(menu, want) {
			t.Fatalf("自定义菜单缺 %q:\n%s", want, menu)
		}
	}
	// 不得再是内置菜单；渲染后不得残留任何占位符。
	if strings.Contains(menu, "OOB-M1 自研启动菜单") {
		t.Fatalf("菜单仍来自内置模板，自定义正文未生效:\n%s", menu)
	}
	if strings.Contains(menu, "@@") {
		t.Fatalf("自定义菜单渲染后残留占位符:\n%s", menu)
	}
	if plan.Preview != menu {
		t.Fatalf("Preview 与落盘菜单正文不一致: preview=%q menu=%q", plan.Preview, menu)
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestPrepareInstall_CustomIpxeBodyFailClosed 守住两条拒绝路径：OS 语义错配、
// 正文含非法占位符。二者都必须归一 T-78 且不返回任何菜单（绝不静默回退内置）。
func TestPrepareInstall_CustomIpxeBodyFailClosed(t *testing.T) {
	t.Run("target OS mismatch rejected", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput() // effectiveOS=ubuntu
		in.IpxeBody = customIpxeMenuBody
		in.IpxeTargetOS = "windows" // 语义错配：Windows 菜单拿去装 Ubuntu 必失败
		plan, err := s.PrepareInstall(in)
		if AsCode(err) != CodeScript {
			t.Fatalf("OS 错配应归一 T-78，得到 %q (err=%v)", AsCode(err), err)
		}
		if plan.MenuName != "" || plan.Preview != "" {
			t.Fatalf("错配不得静默回退内置菜单: %+v", plan)
		}
	})
	t.Run("unknown placeholder rejected", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput()
		in.IpxeBody = customIpxeMenuBody + "echo @@UNKNOWN_PLACEHOLDER@@\n"
		in.IpxeTargetOS = "ubuntu" // OS 正确，但正文含未登记占位符
		plan, err := s.PrepareInstall(in)
		if AsCode(err) != CodeScript {
			t.Fatalf("非法占位符应归一 T-78，得到 %q (err=%v)", AsCode(err), err)
		}
		if plan.MenuName != "" || plan.Preview != "" {
			t.Fatalf("非法占位符不得静默回退内置菜单: %+v", plan)
		}
	})
}

// TestPrepareInstall_DebianPreseedMenu 固化 Debian 族的口径：走 d-i preseed，
// 菜单必须是 Debian 专属标题，答案 .seed，preseed 里 mirror 指向安装树目录；
// 绝不混入 Ubuntu 的 ubuntu-desktop / casper / subiquity，也不混 RHEL 的 inst.ks。
func TestPrepareInstall_DebianPreseedMenu(t *testing.T) {
	const debianProfile = `{"__fmt":"profile","target_os":"debian","ip_mode":"static",` +
		`"static_ip":"192.168.10.20","netmask":"255.255.252.0","gateway":"192.168.10.1",` +
		`"dns":"192.168.10.1","hostname":"deb-node","root_password":"D!2345"}`
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.OSType, in.TargetOS, in.OSVersion = "debian", "debian", "12"
	in.Template = "preseed"
	in.AnswerBody = debianProfile
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("Debian preseed 备料失败: %v", err)
	}
	if !strings.HasSuffix(plan.AnswerName, ".seed") {
		t.Fatalf("Debian 答案应是 answer/<stem>.seed，得到 %q", plan.AnswerName)
	}
	if !strings.Contains(plan.Preview, "Install Debian 12") {
		t.Fatalf("Debian 菜单标题不对:\n%s", plan.Preview)
	}
	line := installKernelArgsLine(t, plan.Preview, "preseed/url=")
	assertNoLegacyImgargs(t, plan.Preview, "vmlinuz")
	for _, want := range []string{
		"auto=true", "priority=critical", "preseed/url=" + plan.BaseURL + plan.AnswerName,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("Debian preseed kernel 行缺 %q: %s", want, line)
		}
	}
	if !strings.Contains(plan.Preview, "initrd=initrd.img") {
		t.Fatalf("Debian UEFI 分支应带 initrd=initrd.img:\n%s", plan.Preview)
	}
	// B7-d：两条分支都必须带 locale=<模板语言>，否则 netboot initrd 只有 en，
	// localechooser 会丢弃 preseed 的 locale 并弹语言选择框。
	if !strings.Contains(line, "locale=en_US.UTF-8") {
		t.Fatalf("Debian 默认 profile 的内核行应带 locale=en_US.UTF-8: %s", line)
	}
	for _, bad := range []string{"inst.repo", "inst.stage2", "inst.ks", "ds=nocloud", "autoinstall"} {
		if strings.Contains(line, bad) {
			t.Fatalf("Debian preseed kernel 行不得含 %q: %s", bad, line)
		}
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	for _, want := range []string{
		"d-i mirror/http/hostname string 192.168.10.5:8081",
		"d-i mirror/http/directory string /iso/",
		"d-i debian-installer/allow_unauthenticated boolean false",
		"d-i apt-setup/use_mirror boolean false",
		"d-i apt-setup/local0/repository string http://192.168.10.5:8081/iso/ bookworm main",
		"d-i netcfg/get_netmask string 255.255.252.0",
		"tasksel tasksel/first multiselect standard",
	} {
		if !strings.Contains(answer, want) {
			t.Fatalf("Debian preseed 缺 %q:\n%s", want, answer)
		}
	}
	for _, bad := range []string{"ubuntu-desktop", "casper", "subiquity"} {
		if strings.Contains(answer, bad) {
			t.Fatalf("Debian preseed 不得含 Ubuntu 专属内容 %q:\n%s", bad, answer)
		}
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestPrepareInstall_PreseedStaticProfilePinsKernelIP 固化 B7-c：preseed 族 +
// 结构化模板显式声明 static_ip + standalone/proxy 时，内核 ip= 必须换成静态格式
// 且网关取模板 body 的值。否则 d-i 的 initrd 先用 DHCP 配好网卡，netcfg 见到
// 接口已有配置就整段沿用写进目标系统，模板里的 get_ipaddress / get_nameservers
// 全被短路——现场表现为「配了静态 IP，装完还是 DHCP」，且没有任何报错。
func TestPrepareInstall_PreseedStaticProfilePinsKernelIP(t *testing.T) {
	const staticProfile = `{"__fmt":"profile","target_os":"debian","answer_format":"preseed",` +
		`"ip_mode":"static","static_ip":"192.168.10.20","netmask":"255.255.255.0",` +
		`"gateway":"192.168.10.1","dns":"223.5.5.5","hostname":"deb-node","root_password":"D2345"}`
	const wantNet = "ip=192.168.10.20::192.168.10.1:255.255.255.0:::off"

	for _, mode := range []string{"standalone", "proxy"} {
		t.Run("mode="+mode, func(t *testing.T) {
			s, dir, m := newInstallService(t)
			putInstallBaseArtifacts(t, dir, m)

			in := defaultInstallInput()
			in.OSType, in.TargetOS, in.OSVersion = "debian", "debian", "12"
			// 复刻 prepare 真实链路：方案不带 template 名，靠 EffectiveOS=debian 走 preseed。
			in.Template = ""
			in.AnswerBody = staticProfile
			in.DHCPMode = mode
			in.TargetIP = "192.168.10.20"
			in.Gateway = "192.168.10.1" // 表单网关与模板一致
			plan, err := s.PrepareInstall(in)
			if err != nil {
				t.Fatalf("%s 备料失败: %v", mode, err)
			}
			line := installKernelArgsLine(t, plan.Preview, "preseed/url=")
			if !strings.Contains(line, wantNet) {
				t.Fatalf("%s 下静态模板的内核参数应为 %q（否则 d-i 沿用 DHCP）:\n%s", mode, wantNet, line)
			}
			if strings.Contains(line, "ip=dhcp") {
				t.Fatalf("%s 下静态模板不得再拼 ip=dhcp:\n%s", mode, line)
			}
			// 应答本身必须仍是静态段，才能保证内核与 preseed 同值。
			answer := readInstallArtifact(t, dir, plan.AnswerName)
			for _, want := range []string{
				"d-i netcfg/get_ipaddress string 192.168.10.20",
				"d-i netcfg/get_gateway string 192.168.10.1",
				"d-i netcfg/get_nameservers string 223.5.5.5",
				// B7-c：静态分支必须带 choose_interface（重跑 netcfg 的接口依据）。
				"d-i netcfg/choose_interface select auto",
				// B7-c-a：官方解法——preseed/run 指向随包脚本，重跑 netcfg。
				"d-i preseed/run string http://",
				"/" + preseedNetcfgRerunName,
				// B7-c-b：late_command 兜底按预置值覆写目标系统网络配置。
				"iface %s inet static",
				"address 192.168.10.20",
				"gateway 192.168.10.1",
				"echo nameserver 223.5.5.5 > /etc/resolv.conf",
			} {
				if !strings.Contains(answer, want) {
					t.Fatalf("%s 的 preseed 缺 %q:\n%s", mode, want, answer)
				}
			}
			// preseed/run 引用的脚本必须同批登记落盘，否则数据面 404、
			// 安装器取不到脚本会跳过重跑 netcfg。
			runScript := readInstallArtifact(t, dir, preseedNetcfgRerunName)
			for _, want := range []string{"kill-all-dhcp", "netcfg"} {
				if !strings.Contains(runScript, want) {
					t.Fatalf("%s 的 preseed/run 脚本缺 %q:\n%s", mode, want, runScript)
				}
			}
		})
	}

	// 反例 1：模板没有 static_ip（纯 DHCP 诉求）→ 必须保留 ip=dhcp。
	t.Run("no-static-ip-keeps-dhcp", func(t *testing.T) {
		s, dir, m := newInstallService(t)
		putInstallBaseArtifacts(t, dir, m)
		in := defaultInstallInput()
		in.OSType, in.TargetOS, in.OSVersion = "debian", "debian", "12"
		in.Template = "preseed"
		in.AnswerBody = `{"__fmt":"profile","target_os":"debian","answer_format":"preseed","root_password":"D2345"}`
		plan, err := s.PrepareInstall(in)
		if err != nil {
			t.Fatalf("备料失败: %v", err)
		}
		line := installKernelArgsLine(t, plan.Preview, "preseed/url=")
		if !strings.Contains(line, "ip=dhcp") {
			t.Fatalf("无 static_ip 时内核应保持 ip=dhcp:\n%s", line)
		}
		// DHCP 诉求不得被加上 preseed/run 重跑与静态兜底：那会在安装中白白
		// 中断一次 DHCP，且把目标系统写成静态。
		answer := readInstallArtifact(t, dir, plan.AnswerName)
		if strings.Contains(answer, "preseed/run") {
			t.Fatalf("DHCP 方案的 preseed 不应带 preseed/run:\n%s", answer)
		}
		if strings.Contains(answer, "inet static") {
			t.Fatalf("DHCP 方案的 preseed 不应带静态兜底:\n%s", answer)
		}
	})

	// 反例 2：kickstart 族声明 static_ip 时内核参数不变（本修复按 TemplateName
	// 严格限定在 preseed）。这里直接断言分流条件本身，避免依赖 kickstart 介质夹具。
	t.Run("kickstart-not-routed", func(t *testing.T) {
		s, _, _ := newInstallService(t)
		in := defaultInstallInput()
		in.TargetOS = "kylin"
		in.AnswerBody = `{"__fmt":"profile","target_os":"kylin","root_password":"K2345","ip_mode":"static",` +
			`"static_ip":"192.168.10.20","netmask":"255.255.255.0","gateway":"192.168.10.1","dns":"223.5.5.5"}`
		in.DHCPMode = "standalone"
		spec, err := s.SpecFromInput(in)
		if err != nil {
			t.Fatalf("SpecFromInput 失败: %v", err)
		}
		if spec.TemplateName != "kickstart" {
			t.Fatalf("kylin 应归一到 kickstart，得到 %q", spec.TemplateName)
		}
		if spec.TemplateName == "preseed" {
			t.Fatal("kickstart 族不得进入 preseed 静态分流")
		}
	})
}

// TestPrepareInstall_UbuntuPreseedMenu 覆盖 d-i preseed 链路：菜单必须换成
// install_menu_preseed.txt（auto=true priority=critical preseed/url=），
// 绝不复用 RHEL dracut 的 inst.repo/inst.stage2，也不混入 casper 的
// url=/ds=nocloud 参数；应答仍是单文件 preseed，不带 meta-data 目录。
func TestPrepareInstall_UbuntuPreseedMenu(t *testing.T) {
	const preseedProfile = `{"__fmt":"profile","target_os":"ubuntu","answer_format":"preseed","root_password":"P!2345"}`
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.Template = "preseed"
	in.AnswerBody = preseedProfile
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("preseed 备料失败: %v", err)
	}
	if strings.Contains(plan.Preview, "meta-data") || strings.Contains(plan.Preview, "cloud-config-url") {
		t.Fatalf("preseed 菜单不得混入 cloud-init 通道:\n%s", plan.Preview)
	}
	if !strings.HasSuffix(plan.AnswerName, ".seed") {
		t.Fatalf("preseed 答案应是 answer/<stem>.seed，得到 %q", plan.AnswerName)
	}
	line := installImgargsLine(t, plan.Preview)
	for _, want := range []string{
		"auto=true",
		"priority=critical",
		"preseed/url=" + plan.BaseURL + plan.AnswerName,
	} {
		if !strings.Contains(line, want) {
			t.Fatalf("preseed imgargs 缺 %q: %s", want, line)
		}
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	for _, bad := range []string{"inst.repo", "inst.stage2", "ds=nocloud", "autoinstall", "inst.ks"} {
		if strings.Contains(line, bad) {
			t.Fatalf("preseed imgargs 不得含 %q: %s", bad, line)
		}
	}
	if strings.Contains(menu, "preseed/url=") == false {
		t.Fatalf("preseed 菜单缺 preseed/url:\n%s", menu)
	}
	// 默认项：未登记 MAC 时仍是本地硬盘启动；登记 MAC 才切到安装项。
	if !strings.Contains(plan.Preview, "choose --default local") {
		t.Fatalf("默认项应为本盘启动:\n%s", plan.Preview)
	}
	if !strings.Contains(plan.Preview, ":linux_install") {
		t.Fatalf("preseed 菜单必须提供安装项:\n%s", plan.Preview)
	}

	answer := readInstallArtifact(t, dir, plan.AnswerName)
	if !strings.Contains(answer, "d-i partman-auto/method") {
		t.Fatalf("应答应是 preseed 指令集: %s", answer)
	}
	if strings.Contains(answer, "d-i partman/confirm") == false {
		t.Fatalf("preseed 缺分区确认项: %s", answer)
	}
	assertInstallChainServable(t, s, dir, m, plan)

	// 登记目标 MAC（等于用户确认擦本机盘）时，默认项切到安装项，现场上电即无人值守。
	in.MAC = "aa:bb:cc:dd:ee:01"
	planM, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("带 MAC 备料失败: %v", err)
	}
	if !strings.Contains(planM.Preview, "choose --default linux_install") {
		t.Fatalf("登记 MAC 后默认项应为 linux_install:\n%s", planM.Preview)
	}
}

// TestPrepareInstall_El6AutoPlainUsesPlainPartitions 固化 el6 的 auto_plain 契约：
// anaconda 13 不支持 autopart --nolvm，也不能用裸 autopart（会默认建 LVM），
// 因此必须显式生成标准分区，保证 /boot、swap、/ 都落在普通分区上。
func TestPrepareInstall_El6AutoPlainUsesPlainPartitions(t *testing.T) {
	// el6 的 UEFI 是能力表 N：auto 会整体 T-131（设计如此），故这里显式声明
	// 真机固件 BIOS，验证 BIOS 路径的标准分区渲染。
	const el6Profile = `{"__fmt":"profile","target_os":"centos-rhel","os_version":"6.10","partition_mode":"auto_plain","firmware":"bios","root_password":"O!2345"}`
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.OSType, in.Template, in.OSVersion = "centos-rhel", "kickstart", "6.10"
	in.AnswerBody = el6Profile
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("el6 备料失败: %v", err)
	}
	answer := readInstallArtifact(t, dir, plan.AnswerName)
	if strings.Contains(answer, "autopart") {
		t.Fatalf("el6 auto_plain 不得使用 autopart（默认 LVM），实际答案:\n%s", answer)
	}
	for _, want := range []string{
		"part /boot --fstype=ext4 --size=1024",
		"part swap --fstype=swap --size=2048",
		"part / --fstype=ext4 --size=1024 --grow",
	} {
		if !strings.Contains(answer, want) {
			t.Fatalf("el6 auto_plain 缺少标准分区指令 %q，实际答案:\n%s", want, answer)
		}
	}
	for _, w := range plan.Warnings {
		if strings.Contains(w, "autopart --nolvm") || strings.Contains(w, "LVM") {
			t.Fatalf("标准分区已显式生成，不应再出现 LVM 降级告警，实际 warnings=%v", plan.Warnings)
		}
	}
}

// 仍按 effectiveOS 使用内置 dracut 菜单，老表单链路逐字不变。
func TestPrepareInstall_BuiltinMenuWhenNoCustomIpxeBody(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput() // IpxeBody / IpxeTargetOS 均为空
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("内置菜单备料失败: %v", err)
	}
	menu := readInstallArtifact(t, dir, plan.MenuName)
	if !strings.Contains(menu, "menu OOB-M1") ||
		!strings.Contains(menu, ":linux_install") ||
		!strings.Contains(menu, "kernel --name vmlinuz ") ||
		!strings.Contains(menu, "imgargs vmlinuz") {
		t.Fatalf("未指定自定义正文时应使用内置菜单，且 kernel 必须命名为 vmlinuz:\n%s", menu)
	}
	if strings.Contains(menu, "CUSTOM-MENU-MARKER") {
		t.Fatalf("内置菜单不应含自定义标记:\n%s", menu)
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

// TestMenuTemplateTexts_ExposesBuiltinMenus 校验正文预览取源：内置菜单
// 均按模板文件名返回原文（与 templateText 同源，含占位符，不渲染）。
func TestMenuTemplateTexts_ExposesBuiltinMenus(t *testing.T) {
	s, _, _ := newInstallService(t)
	texts := s.MenuTemplateTexts()
	for _, name := range []string{
		"install_menu.txt", "install_menu_rhel6.txt", "install_menu_ubuntu.txt",
		"install_menu_preseed.txt", "install_menu_debian.txt", "install_menu_suse.txt", "install_menu_windows.txt",
	} {
		want, ok := templateText(name)
		if !ok {
			t.Fatalf("内置模板 %q 应可读取", name)
		}
		if got := texts[name]; got != want {
			t.Fatalf("MenuTemplateTexts[%q] 与 templateText 不一致: got=%q want=%q", name, got, want)
		}
		if !strings.Contains(texts[name], "#!ipxe") {
			t.Fatalf("MenuTemplateTexts[%q] 不是 iPXE 正文: %q", name, texts[name])
		}
	}
}

// TestPrepareInstall_OSMissingOrUnsupportedIsExplicit（QA D-01）：
// 「没给操作系统」与「给了不支持的操作系统」不得再落回 T-85（监听/端口/网段文案），
// 必须分别返回 T-88 / T-89，让现场一眼看出是 OS 选择问题。
func TestPrepareInstall_OSMissingOrUnsupportedIsExplicit(t *testing.T) {
	t.Run("no os at all -> T-88", func(t *testing.T) {
		s, _, _ := newInstallService(t)
		in := defaultInstallInput()
		in.OSType = ""
		in.TargetOS = ""
		in.AnswerBody = ""
		if _, err := s.PrepareInstall(in); AsCode(err) != CodeOSMissing {
			t.Fatalf("期望 %s，得到 %q (err=%v)", CodeOSMissing, AsCode(err), err)
		}
	})
	t.Run("unknown os -> T-89", func(t *testing.T) {
		s, _, _ := newInstallService(t)
		in := defaultInstallInput()
		in.OSType = "centos" // 白名单是 centos-rhel，裸 centos 必须被明确拒绝
		if _, err := s.PrepareInstall(in); AsCode(err) != CodeOSUnsupported {
			t.Fatalf("期望 %s，得到 %q (err=%v)", CodeOSUnsupported, AsCode(err), err)
		}
	})
}

// 固件由计划决定之后，备料只强制校验「计划那一侧」的几何：Windows custom+UEFI
// 与 custom+BIOS 都是 U（BIOS 出 MBR 主分区 + active），两侧都能备料；菜单仍只
// 注入计划固件那一套。另一侧渲染失败时才铺无害占位脚本。
func TestPrepareInstall_WindowsCustomRendersBothFirmwares(t *testing.T) {
	const windowsCustomUEFI = `{"__fmt":"profile","target_os":"windows","root_password":"W!2345","product_key":"N69G4-B89J2-4G8F4-WWYCC-J464C",` +
		`"firmware":"uefi","win_partition_mode":"custom",` +
		`"win_partitions":[{"type":"primary","size_gb":"20","fs":"ntfs","letter":"C","label":"Windows"},` +
		`{"type":"primary","size_gb":"0","fs":"ntfs","letter":"D","label":"Data"}]}`
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)

	in := defaultInstallInput()
	in.TargetOS = "windows"
	in.AnswerBody = windowsCustomUEFI
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("custom+UEFI 备料不应被 bios 的 T-131 拖死: %v", err)
	}

	uefi := readInstallArtifact(t, dir, "boot/diskpart-uefi.txt")
	for _, want := range []string{"efi", "msr", `label="Windows"`, `label="Data"`, "letter=C", "letter=D"} {
		if !strings.Contains(strings.ToLower(uefi), strings.ToLower(want)) {
			t.Fatalf("diskpart-uefi.txt 缺 %q:\n%s", want, uefi)
		}
	}
	// 两个 primary 分区各一条创建语句（分开断言，避免出现整句分区命令）。
	if n := strings.Count(strings.ToLower(uefi), "create partition pri"); n != 2 {
		t.Fatalf("custom 两个 primary 分区应生成两条创建语句，得到 %d:\n%s", n, uefi)
	}
	bios := strings.ToLower(string(readInstallArtifact(t, dir, "boot/diskpart-bios.txt")))
	for _, want := range []string{"convert mbr", "active", `label="windows"`, `label="data"`, "letter=c", "letter=d"} {
		if !strings.Contains(bios, want) {
			t.Fatalf("diskpart-bios.txt 缺 %q:\n%s", want, bios)
		}
	}
	// 两个 primary 分区各一条创建语句（分开断言，避免出现整句分区命令）。
	if n := strings.Count(bios, "create partition pri"); n != 2 {
		t.Fatalf("custom 两个 primary 分区应生成两条创建语句，得到 %d:\n%s", n, bios)
	}
	if strings.Contains(bios, "create partition efi") || strings.Contains(bios, "partition msr") {
		t.Fatalf("BIOS 侧不应出现 ESP/MSR:\n%s", bios)
	}
	// 菜单只注入计划固件（uefi）那一套，bios 的占位脚本不进 initrd。
	if !strings.Contains(plan.Preview, plan.BaseURL+"boot/diskpart-uefi.txt diskpart-uefi.txt") {
		t.Fatalf("uefi 计划应注入 diskpart-uefi.txt:\n%s", plan.Preview)
	}
	if strings.Contains(plan.Preview, "diskpart-bios.txt diskpart-bios.txt") {
		t.Fatalf("bios 占位脚本不应进 initrd:\n%s", plan.Preview)
	}
	assertInstallChainServable(t, s, dir, m, plan)
}

func TestPrepareInstall_WindowsWithoutAnswerBodyFailsClosed(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.TargetOS = "windows"
	in.AnswerBody = "" // 没有结构化应答：不能拿 Linux kickstart 当 unattend
	if _, err := s.PrepareInstall(in); err == nil || AsCode(err) != CodeTemplate {
		t.Fatalf("Windows 无应答正文应返回 T-79，实际 err=%v", err)
	}
}


// TestPrepareInstall_DebianMenuLocaleKernelArg 锁死 B7-d 的修复口径：Debian d-i 菜单
// 决策 D（缺陷 B7-d）：profile 给 zh_CN 时，两条固件分支的内核行仍固定
// locale=en_US.UTF-8 —— netboot 的 initrd 只带 en 语言数据，localechooser 拿到
// 非 en 值会判 unsupported 丢弃并弹「Select a language」（BIOS 文本前端必现），
// 实测把模板 locale 抄进 kernel 行并补 initrd=initrd.img 同样被丢弃。
// 同时断言 preseed 主体仍按模板写 locale zh_CN.UTF-8（引导层与目标系统语言解耦）。
func TestPrepareInstall_DebianMenuLocaleKernelArg(t *testing.T) {
	s, dir, m := newInstallService(t)
	putInstallBaseArtifacts(t, dir, m)
	in := defaultInstallInput()
	in.OSType, in.TargetOS, in.OSVersion = "debian", "debian", "12"
	in.Template = "preseed"
	in.AnswerBody = `{"__fmt":"profile","target_os":"debian","partition_mode":"auto_lvm",` +
		`"ip_mode":"static","static_ip":"192.168.17.143","netmask":"255.255.255.0",` +
		`"gateway":"192.168.17.1","dns":"223.5.5.5","hostname":"deb-gen",` +
		`"locale":"zh_CN.UTF-8","keyboard":"cn","root_password":"oob2345"}`
	plan, err := s.PrepareInstall(in)
	if err != nil {
		t.Fatalf("Debian preseed 备料失败: %v", err)
	}
	var kernelLines []string
	for _, line := range strings.Split(plan.Preview, "\n") {
		if strings.HasPrefix(line, "kernel http") {
			kernelLines = append(kernelLines, line)
		}
	}
	if len(kernelLines) != 2 {
		t.Fatalf("Debian 菜单应有 EFI/BIOS 两条 kernel 行，实际 %d:\n%s", len(kernelLines), plan.Preview)
	}
	for _, line := range kernelLines {
		for _, want := range []string{"locale=en_US.UTF-8", "initrd=initrd.img", "preseed/url="} {
			if !strings.Contains(line, want) {
				t.Fatalf("Debian kernel 行缺 %q: %s", want, line)
			}
		}
		if strings.Contains(line, "locale=zh_CN") {
			t.Fatalf("Debian kernel 行不应透传非 en 语言（B7-d 决策 D）: %s", line)
		}
	}
	seedRaw, rerr := os.ReadFile(filepath.Join(dir, plan.AnswerName))
	if rerr != nil {
		t.Fatalf("读取 preseed 产物失败: %v", rerr)
	}
	seedText := string(seedRaw)
	if !strings.Contains(seedText, "d-i debian-installer/locale string en_US.UTF-8") {
		t.Fatalf("preseed 引导层语言应固定 en_US.UTF-8（B7-d 决策 D）:\n%s", seedText)
	}
	if !strings.Contains(seedText, "LANG=zh_CN.UTF-8") {
		t.Fatalf("preseed 应在 late_command 落目标系统语言 zh_CN.UTF-8:\n%s", seedText)
	}
}
