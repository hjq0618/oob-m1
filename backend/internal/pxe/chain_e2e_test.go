package pxe

// chain_e2e_test.go —— 独立验收端到端证明（全新视角，不复用既有测试的任何结论/helper）。
//
// 从零搭临时 AssetDir：只写「自造纯文本伪 GPL 加载器 / 内核 / initrd」+ 真实 SHA256
// 的 manifest.json，绝不引入任何真实 GPL 二进制；随后依次证明
//   首次 DHCP → iPXE 二次 DHCP → chain 脚本 → 菜单 → 内核/initrd/应答 全链分发，
// 以及「篡改即拒绝」「占位不假绿」「总闸双闸」三类 fail-closed 行为。
// HTTP 一律经同包可访问的 newResourceMux() + httptest.NewRecorder，零真实端口。

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func ce2eSum(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func ce2ePut(t *testing.T, dir, rel string, data []byte) string {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return ce2eSum(data)
}

func ce2eItem(name, kind, sha string, present bool) ManifestItem {
	return ManifestItem{
		Name: name, Arch: "any", Version: "1",
		License: "self-authored-plain-text", Source: "independent-e2e",
		ExpectedSHA256: sha, Kind: kind, Present: present,
	}
}

// ce2eWriteManifest 把清单写成真实磁盘 manifest.json，供 Service 走 LoadManifest 读取
// （不注入 manifestForTest，验证的是真实「文件 → 清单 → 分发」路径）。
func ce2eWriteManifest(t *testing.T, dir string, items []ManifestItem) {
	t.Helper()
	doc := struct {
		Version int            `json:"version"`
		Items   []ManifestItem `json:"items"`
	}{Version: 1, Items: items}
	b, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, manifestFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
}

func ce2eConfig(dir string) PXEConfig {
	cfg := DefaultConfig()
	cfg.Bind = "192.0.2.10"
	cfg.NextServer = "" // EffectiveNextServer() 取 Bind
	cfg.AssetDir = dir
	cfg.DHCPMode = "proxy"
	cfg.HTTPPort = 18081 // 刻意非默认：用于证明下发的 URL 必带真实端口
	return cfg
}

// ce2eOptions 独立解析 DHCP TLV（不复用既有 decodeOptionMap，避免同义反复）。
func ce2eOptions(t *testing.T, raw []byte) map[byte][]byte {
	t.Helper()
	out := map[byte][]byte{}
	for i := 0; i < len(raw); {
		code := raw[i]
		i++
		if code == optEnd {
			break
		}
		if code == optPad {
			continue
		}
		if i >= len(raw) {
			t.Fatal("DHCP 选项缺长度字节")
		}
		n := int(raw[i])
		i++
		if i+n > len(raw) {
			t.Fatal("DHCP 选项数据截断")
		}
		out[code] = append([]byte(nil), raw[i:i+n]...)
		i += n
	}
	return out
}

func ce2eBootFile(reply []byte) string {
	return strings.TrimRight(string(reply[108:236]), "\x00")
}

func ce2eGET(t *testing.T, mux *http.ServeMux, path string) (int, []byte) {
	t.Helper()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest(http.MethodGet, path, nil))
	return w.Code, w.Body.Bytes()
}

func ce2eInstallInput() InstallInput {
	return InstallInput{
		OSType: "ubuntu", OSVersion: "24.04", Template: "kickstart",
		TargetIP: "192.0.2.50", Gateway: "192.0.2.1",
		Hostname: "node-e2e", DHCPMode: "proxy",
	}
}

func TestChainE2E_FullChain(t *testing.T) {
	dir := t.TempDir()

	// ① 自造纯文本「伪 GPL 加载器」—— 只有自己写的文本，绝不引入真实 GPL 二进制。
	loaderBody := []byte("#!ipxe\n# SELF-AUTHORED PLAIN-TEXT FAKE LOADER (independent e2e; NOT a real GPL binary)\n")
	loaderSHA := ce2ePut(t, dir, "boot/undionly.kpxe", loaderBody)
	// 伪造 kernel / initrd（同样是自造文本），命名 iso/<sha12 风格>/...
	kernelName := "iso/" + strings.Repeat("a", 12) + "/vmlinuz"
	initrdName := "iso/" + strings.Repeat("b", 12) + "/initrd.img"
	kernelSHA := ce2ePut(t, dir, kernelName, []byte("SELF-AUTHORED FAKE VMLINUZ PLAIN TEXT\n"))
	initrdSHA := ce2ePut(t, dir, initrdName, []byte("SELF-AUTHORED FAKE INITRD PLAIN TEXT\n"))
	ce2eWriteManifest(t, dir, []ManifestItem{
		ce2eItem("boot/undionly.kpxe", "gpl_binary", loaderSHA, true),
		ce2eItem(kernelName, "kernel", kernelSHA, true),
		ce2eItem(initrdName, "initrd", initrdSHA, true),
	})

	cfg := ce2eConfig(dir)
	s := NewService(nil, nil, nil, nil, cfg)
	mux := s.newResourceMux()
	port := strconv.Itoa(cfg.HTTPPort)

	// ── 1) 首次 DHCP：不带 opt77 → BOOTP file / Option 67 = boot/undionly.kpxe ──
	first := &DHCPMessage{
		Op: opBootRequest,
		Opt: []Option{
			{Code: optMsgType, Data: []byte{dhcpDiscover}},
			{Code: optClassID, Data: []byte("PXEClient")},
			{Code: optClientArch, Data: []byte{0x00, 0x00}},
		},
	}
	if first.IsIPXE() || !first.IsPXEClient() {
		t.Fatal("首次 DHCP 必须是 PXEClient 且非 iPXE")
	}
	reply1, err := BuildProxyReply(first, cfg)
	if err != nil {
		t.Fatal(err)
	}
	o1 := ce2eOptions(t, reply1[240:])
	if got := string(o1[optBootfile]); got != "boot/undionly.kpxe" {
		t.Fatalf("首次 DHCP Option 67 = %q，期望 boot/undionly.kpxe", got)
	}
	if got := ce2eBootFile(reply1); got != "boot/undionly.kpxe" {
		t.Fatalf("首次 DHCP BOOTP file = %q，期望 boot/undionly.kpxe", got)
	}
	// TFTP 侧（与 HTTP 共用的分发前校验入口）能取到该加载器且 SHA 匹配。
	rc, _, _, rerr := s.resolveArtifact("boot/undionly.kpxe")
	if rerr != nil {
		t.Fatalf("TFTP resolveArtifact 取 boot/undionly.kpxe 失败: %v", rerr)
	}
	gotBytes, rerr := io.ReadAll(rc)
	_ = rc.Close()
	if rerr != nil {
		t.Fatal(rerr)
	}
	if ce2eSum(gotBytes) != loaderSHA {
		t.Fatalf("TFTP 取到的加载器 SHA=%s 与 manifest 中 %s 不符", ce2eSum(gotBytes), loaderSHA)
	}

	// ── 2) 二次 DHCP：opt77=iPXE + 保留 opt60 PXEClient → HTTP chain URI（带端口）──
	second := &DHCPMessage{
		Op: opBootRequest,
		Opt: []Option{
			{Code: optMsgType, Data: []byte{dhcpDiscover}},
			{Code: optClassID, Data: []byte("PXEClient")},
			{Code: optClientArch, Data: []byte{0x00, 0x00}},
			{Code: optUserClass, Data: []byte("iPXE")},
		},
	}
	if !second.IsIPXE() || !second.IsPXEClient() {
		t.Fatal("二次 DHCP 必须同时是 PXEClient 且带 iPXE user-class")
	}
	wantChain := "http://" + cfg.EffectiveNextServer() + ":" + port + "/boot/boot.ipxe"
	reply2, err := BuildProxyReply(second, cfg)
	if err != nil {
		t.Fatal(err)
	}
	o2 := ce2eOptions(t, reply2[240:])
	if got := string(o2[optBootfile]); got != wantChain {
		t.Fatalf("二次 DHCP Option 67 = %q，期望 %q", got, wantChain)
	}
	if got := ce2eBootFile(reply2); got != wantChain {
		t.Fatalf("二次 DHCP BOOTP file = %q，期望 %q", got, wantChain)
	}
	if !strings.Contains(wantChain, ":"+port+"/") {
		t.Fatalf("chain URI 未带端口: %q", wantChain)
	}

	// ── 3) PrepareInstall 生成全部产物；GET /boot/boot.ipxe 200 且 chain 到真实菜单名 ──
	plan, err := s.PrepareInstall(ce2eInstallInput())
	if err != nil {
		t.Fatalf("PrepareInstall 失败: %v (code=%s)", err, AsCode(err))
	}
	if plan.KernelName != kernelName || plan.InitrdName != initrdName {
		t.Fatalf("内核/initrd 应取 manifest 真实名，得到 %q / %q", plan.KernelName, plan.InitrdName)
	}
	if plan.LoaderName != "boot/undionly.kpxe" {
		t.Fatalf("引导器应取真实落盘的 gpl_binary，得到 %q", plan.LoaderName)
	}
	if plan.BaseURL != "http://"+cfg.EffectiveNextServer()+":"+port+"/" {
		t.Fatalf("BaseURL 必须带 HTTPPort，得到 %q", plan.BaseURL)
	}
	if len(plan.Registered) != 3 {
		t.Fatalf("应登记 chain/menu/answer 3 个产物，得到 %v", plan.Registered)
	}
	code, chainBody := ce2eGET(t, mux, "/"+plan.ChainName)
	if code != http.StatusOK {
		t.Fatalf("GET /%s = %d，期望 200", plan.ChainName, code)
	}
	if !strings.Contains(string(chainBody), "chain "+plan.BaseURL+plan.MenuName) {
		t.Fatalf("chain 脚本未 chain 到真实菜单名 %q: %q", plan.MenuName, string(chainBody))
	}

	// ── 4) 菜单：200 + 带端口真实 iso/...、answer/... 路径 + 无 @@ / 写死占位路径 ──
	code, menu := ce2eGET(t, mux, "/"+plan.MenuName)
	if code != http.StatusOK {
		t.Fatalf("GET /%s = %d，期望 200", plan.MenuName, code)
	}
	ms := string(menu)
	for _, want := range []string{
		plan.BaseURL + plan.KernelName,
		plan.BaseURL + plan.InitrdName,
		plan.BaseURL + plan.AnswerName,
	} {
		if !strings.Contains(ms, want) {
			t.Fatalf("菜单正文缺少带端口的真实路径 %q\n菜单=%s", want, ms)
		}
	}
	if strings.Contains(ms, "@@") {
		t.Fatalf("菜单正文残留 @@ 占位符:\n%s", ms)
	}
	for _, bad := range []string{"kernel/default/vmlinuz", "initrd/default/initrd"} {
		if strings.Contains(ms, bad) {
			t.Fatalf("菜单正文含写死占位路径 %q:\n%s", bad, ms)
		}
	}

	// ── 5) 内核 / initrd / 应答：3 个 URL 全 200，body SHA == manifest ExpectedSHA256 ──
	// 重新从磁盘 manifest.json 读取（PrepareInstall 已把 3 个产物登记并持久化）。
	m2, err := LoadManifest(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{plan.KernelName, plan.InitrdName, plan.AnswerName} {
		code, b := ce2eGET(t, mux, "/"+name)
		if code != http.StatusOK {
			t.Fatalf("GET /%s = %d，期望 200", name, code)
		}
		it, ok := m2.Lookup(name)
		if !ok {
			t.Fatalf("manifest 缺登记项 %q", name)
		}
		if !strings.EqualFold(ce2eSum(b), it.ExpectedSHA256) {
			t.Fatalf("/%s body SHA=%s ≠ manifest ExpectedSHA256=%s", name, ce2eSum(b), it.ExpectedSHA256)
		}
	}
	// 内核/initrd 登记的 SHA 必须就是我自造文件的真实 SHA（防「登记假值」）。
	for _, x := range []struct{ name, sha string }{{kernelName, kernelSHA}, {initrdName, initrdSHA}} {
		it, _ := m2.Lookup(x.name)
		if !strings.EqualFold(it.ExpectedSHA256, x.sha) {
			t.Fatalf("%s 登记 SHA=%s ≠ 真实 %s", x.name, it.ExpectedSHA256, x.sha)
		}
	}

	// ── 6) 防假绿：篡改一个生成物后再次 HTTP GET 必须失败 ──
	if err := os.WriteFile(filepath.Join(dir, filepath.FromSlash(plan.MenuName)),
		[]byte("TAMPERED-BY-INDEPENDENT-E2E\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _ = ce2eGET(t, mux, "/"+plan.MenuName)
	if code == http.StatusOK {
		t.Fatal("篡改生成物后仍返回 200 —— 分发前完整性校验未生效（假绿）")
	}
	t.Logf("篡改后 GET /%s = %d（非 200，完整性校验生效）", plan.MenuName, code)
}

func TestChainE2E_PlaceholderNeverGreen(t *testing.T) {
	dir := t.TempDir()
	zeros := strings.Repeat("0", 64)
	kernelName := "iso/" + strings.Repeat("c", 12) + "/vmlinuz"
	initrdName := "iso/" + strings.Repeat("d", 12) + "/initrd.img"
	kSHA := ce2ePut(t, dir, kernelName, []byte("FAKE-KERNEL-PLACEHOLDER-CASE\n"))
	iSHA := ce2ePut(t, dir, initrdName, []byte("FAKE-INITRD-PLACEHOLDER-CASE\n"))
	// 只登记全 0 占位的 gpl_binary（不落盘任何 GPL 加载器）；内核/initrd 齐备。
	ce2eWriteManifest(t, dir, []ManifestItem{
		ce2eItem("boot/undionly.kpxe", "gpl_binary", zeros, true),
		ce2eItem("boot/ipxe.efi", "gpl_binary", zeros, true),
		ce2eItem("boot/ipxe-arm64.efi", "gpl_binary", zeros, true),
		ce2eItem(kernelName, "kernel", kSHA, true),
		ce2eItem(initrdName, "initrd", iSHA, true),
	})

	cfg := ce2eConfig(dir)
	s := NewService(nil, nil, nil, nil, cfg)
	m, err := s.ensureManifest()
	if err != nil {
		t.Fatal(err)
	}
	res, _ := m.VerifyAll(dir)
	for _, name := range []string{"boot/undionly.kpxe", "boot/ipxe.efi", "boot/ipxe-arm64.efi"} {
		found := false
		for _, it := range res.Items {
			if it.Name != name {
				continue
			}
			found = true
			if it.VerifyStatus == "校验通过" {
				t.Fatalf("64 个 0 的占位 gpl_binary %q 被 VerifyAll 标成「校验通过」（假绿）", name)
			}
		}
		if !found {
			t.Fatalf("VerifyAll 未返回占位项 %q", name)
		}
	}
	if res.OK {
		t.Fatal("存在全 0 占位 gpl_binary 时 VerifyAll.OK 不得为 true")
	}
	if !res.MissingGPL {
		t.Fatal("全 0 占位且无真实 GPL 文件时应标记 MissingGPL")
	}

	// PrepareInstall 在任何 GPL 加载器都只有占位时应返回 CodeGPLMissing。
	_, err = s.PrepareInstall(ce2eInstallInput())
	if AsCode(err) != CodeGPLMissing {
		t.Fatalf("只有占位 GPL 加载器应归一 T-77，得到 code=%q (err=%v)", AsCode(err), err)
	}
}

func TestChainE2E_OptInGate(t *testing.T) {
	t.Setenv(EnvOptIn, "") // 隔离进程级 env 总闸，只验运行期总闸
	dir := t.TempDir()
	ce2eWriteManifest(t, dir, []ManifestItem{
		ce2eItem("boot/undionly.kpxe", "gpl_binary", strings.Repeat("0", 64), false),
	})
	s := NewService(nil, nil, nil, nil, ce2eConfig(dir))

	// SetOptIn(true, "") 必须失败，且不改动任何状态。
	if _, err := s.SetOptIn(true, ""); err == nil || AsCode(err) != CodeDisabled {
		t.Fatalf("缺二次确认应归一 T-70，得到 err=%v", err)
	}
	if s.OptInEnabled() {
		t.Fatal("缺二次确认不得开启总闸")
	}

	// SetOptIn(true, ConfirmEnable) 后放行，但绝不自动起监听。
	if _, err := s.SetOptIn(true, ConfirmEnable); err != nil {
		t.Fatalf("带确认开启总闸应成功: %v", err)
	}
	if !s.OptInEnabled() {
		t.Fatal("开启后 OptInEnabled 应为 true")
	}
	st, _ := s.Status()
	if st.State == string(StateRunning) {
		t.Fatal("开启总闸不得自动进入运行中（不自动起监听）")
	}
	if st.ListenerSummary != "未监听" {
		t.Fatalf("开启总闸不得出现监听摘要，得到 %q", st.ListenerSummary)
	}

	// SetOptIn(false, ConfirmEnable) 后关闭。
	if _, err := s.SetOptIn(false, ConfirmEnable); err != nil {
		t.Fatalf("带确认关闭总闸应成功: %v", err)
	}
	if s.OptInEnabled() {
		t.Fatal("关闭后 OptInEnabled 应为 false")
	}
}

// TestChainE2E_LoaderWithoutPresentFlag 回归：运维手工放置引导器、或冷启动时
// manifest.json 未写 present 字段（LoadManifest 不主动刷新 ManifestItem.Present），
// collectLoader 必须以「文件存在 + SHA256 真实匹配」判定可用，不得误报 T-77
// 把本来可用的引导链无谓挡住。
func TestChainE2E_LoaderWithoutPresentFlag(t *testing.T) {
	dir := t.TempDir()
	loaderSHA := ce2ePut(t, dir, "boot/undionly.kpxe", []byte("SELF-AUTHORED FAKE LOADER WITHOUT present FLAG\n"))
	kernelName := "iso/" + strings.Repeat("c", 12) + "/vmlinuz"
	initrdName := "iso/" + strings.Repeat("d", 12) + "/initrd.img"
	kernelSHA := ce2ePut(t, dir, kernelName, []byte("SELF-AUTHORED FAKE VMLINUZ\n"))
	initrdSHA := ce2ePut(t, dir, initrdName, []byte("SELF-AUTHORED FAKE INITRD\n"))

	// present=false → json omitempty 会让 manifest.json 完全不带该字段。
	ce2eWriteManifest(t, dir, []ManifestItem{
		ce2eItem("boot/undionly.kpxe", "gpl_binary", loaderSHA, false),
		ce2eItem("boot/ipxe.efi", "gpl_binary", strings.Repeat("0", 64), false),
		ce2eItem(kernelName, "kernel", kernelSHA, false),
		ce2eItem(initrdName, "initrd", initrdSHA, false),
	})
	raw, err := os.ReadFile(filepath.Join(dir, manifestFileName))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"present"`) {
		t.Fatal("测试前提失败：manifest.json 不应含 present 字段")
	}

	cfg := ce2eConfig(dir)
	s := NewService(nil, nil, nil, nil, cfg)
	plan, err := s.PrepareInstall(ce2eInstallInput())
	if err != nil {
		t.Fatalf("引导器真实落盘但 manifest 无 present 标记时不得误报失败: %v", err)
	}
	if plan.LoaderName != "boot/undionly.kpxe" {
		t.Fatalf("LoaderName=%q，期望 boot/undionly.kpxe", plan.LoaderName)
	}
	if code, _ := ce2eGET(t, s.newResourceMux(), "/boot/boot.ipxe"); code != 200 {
		t.Fatalf("chain 脚本应可 HTTP 服务，得到 %d", code)
	}
}
