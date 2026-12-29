package pxe

// iso9660_wim_test.go —— Windows ISO 自动提取 WIM 的回归用例：
// (a) 含 sources/boot.wim 的 Windows ISO 不再误判 T-81；
// (b) WIM 落盘路径与 manifest 登记正确（含删除清理）；
// (c) 麒麟 Linux ISO 的 ExtractKernel 链路零回归；
// (d) manifest 放行 kind="wim"，且 VerifyAll 完整性语义不被破坏；
// 另覆盖 install.wim 因长度不可信（>4GiB / Joliet 不可见）取不到时的非致命告警。

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const (
	wimFixBaseRoot  = uint32(20)
	wimFixJolietR   = uint32(21)
	wimFixSources   = uint32(22)
	wimFixDataStart = uint32(23)
)

// buildJolietISOWithWIM 构造同时含 type1 基础卷（无 Linux 内核）与 type2
// Joliet 卷的合成 Windows ISO：Joliet 根下 sources/ 目录放 boot.wim /
// install.wim。installLenOverride 非 0 时写入不可信长度（模拟 >4GiB 的 WIM
// 在 ISO9660 32 位长度字段里截断/越界），且不落真实数据。
func buildJolietISOWithWIM(t *testing.T, boot, install []byte, installLenOverride uint32) []byte {
	t.Helper()
	img := make([]byte, 28*isoSector)

	copy(img[isoPVDOffset:], jolietVolumeDescriptor(1, wimFixBaseRoot, isoSector))
	copy(img[17*isoSector:], jolietVolumeDescriptor(0, wimFixBaseRoot, isoSector))
	copy(img[18*isoSector:], jolietVolumeDescriptor(2, wimFixJolietR, isoSector))
	copy(img[19*isoSector:], jolietVolumeDescriptor(255, 0, 0))

	baseRoot := append([]byte(nil), isoDirRecord(wimFixBaseRoot, isoSector, true, "\x00")...)
	baseRoot = append(baseRoot, isoDirRecord(wimFixBaseRoot, isoSector, true, "\x01")...)
	jroot := append([]byte(nil), isoDirRecord(wimFixJolietR, isoSector, true, "\x00")...)
	jroot = append(jroot, isoDirRecord(wimFixJolietR, isoSector, true, "\x01")...)
	jroot = append(jroot, jolietDirRecord(wimFixSources, isoSector, true, "sources")...)

	srcBuf := append([]byte(nil), isoDirRecord(wimFixSources, isoSector, true, "\x00")...)
	srcBuf = append(srcBuf, isoDirRecord(wimFixSources, isoSector, true, "\x01")...)
	next := wimFixDataStart
	if boot != nil {
		srcBuf = append(srcBuf, jolietDirRecord(next, uint32(len(boot)), false, "boot.wim")...)
		copy(img[int(next)*isoSector:], boot)
		next++
	}
	if install != nil {
		length := uint32(len(install))
		recExtent := next
		if installLenOverride != 0 {
			length = installLenOverride // 不写数据：长度越界，读取路径必须跳过
		} else {
			copy(img[int(next)*isoSector:], install)
			next++
		}
		srcBuf = append(srcBuf, jolietDirRecord(recExtent, length, false, "install.wim")...)
	}
	copy(img[wimFixBaseRoot*isoSector:], baseRoot)
	copy(img[wimFixJolietR*isoSector:], jroot)
	copy(img[wimFixSources*isoSector:], srcBuf)
	return img
}

func wimTestService(t *testing.T) (*Service, *Manifest, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	m := &Manifest{Version: 1, dir: dir}
	s.SetManifestForTest(m)
	return s, m, dir
}

// (a)+(b) Windows ISO 走 WIM 分流：无 T-81，两个 WIM 落到整盘 ISO 同目录，
// 并以 kind="wim" 登记清单 / 展示 / 可删除。
func TestISO_WIMImportAndManifestRegistration(t *testing.T) {
	boot := []byte("FAKE-WIM-BOOT-PAYLOAD")
	install := []byte("FAKE-WIM-INSTALL-PAYLOAD")
	img := buildJolietISOWithWIM(t, boot, install, 0)
	s, m, dir := wimTestService(t)

	res, err := s.ImportISO(ISOInput{Data: img, Name: "windows.iso"})
	if err != nil || !res.OK || res.Code != "" {
		t.Fatalf("Windows ISO 不应返回 T-81/T-80: err=%v res=%+v", err, res)
	}
	if res.Summary != "已导入" {
		t.Fatalf("两个 WIM 齐备时不应有告警: %q", res.Summary)
	}
	kinds := map[string]bool{}
	for _, a := range res.Artifacts {
		kinds[a.Kind] = true
	}
	if !kinds["wim"] || len(res.Artifacts) != 2 {
		t.Fatalf("应返回 2 个 wim 产物: %+v", res.Artifacts)
	}

	var sha12 string
	for _, it := range m.Items {
		if it.Kind == "iso-image" {
			sha12 = strings.Split(strings.TrimPrefix(it.Name, "iso/"), "/")[0]
			break
		}
	}
	if len(sha12) != 12 {
		t.Fatalf("未找到整盘 ISO 清单项: %+v", m.Items)
	}
	for _, tc := range []struct {
		name, body string
	}{
		{"boot.wim", string(boot)},
		{"install.wim", string(install)},
	} {
		rel := "iso/" + sha12 + "/sources/" + tc.name
		full := filepath.Join(dir, filepath.FromSlash(rel))
		got, rerr := os.ReadFile(full)
		if rerr != nil || string(got) != tc.body {
			t.Fatalf("WIM 落盘路径/内容不符 %s: err=%v body=%q", rel, rerr, got)
		}
		it, ok := m.Lookup(rel)
		if !ok || it.Kind != "wim" || it.ExpectedSHA256 != sha256Bytes([]byte(tc.body)) {
			t.Fatalf("manifest 登记不符 %s: ok=%v item=%+v", rel, ok, it)
		}
		found := false
		list, _ := s.ISOList()
		for _, e := range list {
			if e.RelName == rel && e.Kind == "wim" {
				found = true
			}
		}
		if !found {
			t.Errorf("ISOList 未展示 WIM 项 %s", rel)
		}
	}
	// 删除 WIM 必须走 isoDerivedKind 白名单：清单项与落盘文件一起消失。
	bootRel := "iso/" + sha12 + "/sources/boot.wim"
	if err := s.DeleteISOResource(bootRel); err != nil {
		t.Fatalf("删除 WIM 失败: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(bootRel))); !os.IsNotExist(err) {
		t.Fatalf("删除后 WIM 文件仍存在: %v", err)
	}
	if _, ok := m.Lookup(bootRel); ok {
		t.Fatal("删除后 manifest 仍有 WIM 条目")
	}
}

// (c) 无 Joliet WIM 的麒麟 Linux ISO 必须继续走 ExtractKernel 原链路。
func TestISO_LinuxKernelRouteUnchangedWithWIMSupport(t *testing.T) {
	img := buildISOWithPaths(t, map[string][]byte{
		"IMAGES/PXEBOOT/VMLINUZ.;1": fakeELF64Kernel("KYLIN-LINUX-KERNEL"),
		"IMAGES/PXEBOOT/INITRD.;1":  []byte("KYLIN-LINUX-INITRD"),
	})
	s, _, _ := wimTestService(t)
	res, err := s.ImportISO(ISOInput{Data: img, Name: "kylin.iso"})
	if err != nil || !res.OK {
		t.Fatalf("Linux ISO 导入失败: err=%v res=%+v", err, res)
	}
	if len(res.Artifacts) != 2 || res.Artifacts[0].Kind != "kernel" || res.Artifacts[1].Kind != "initrd" {
		t.Fatalf("Linux ISO 应只提取 kernel/initrd: %+v", res.Artifacts)
	}
	for _, a := range res.Artifacts {
		if a.Kind == "wim" {
			t.Fatalf("Linux ISO 不应产生 WIM 产物: %+v", res.Artifacts)
		}
	}
}

// install.wim 长度不可信（模拟 >4GiB）或 Joliet 不可见：boot.wim 仍落地，
// 导入保持成功，通过 Summary 给出明确的就地补放提示。
func TestISO_WIMImportDegradesWhenInstallWIMUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		install  []byte
		override uint32
	}{
		{name: "length over 4GiB", install: []byte("SHOULD-NOT-BE-READ"), override: 0x90000000},
		{name: "joliet invisible", install: nil, override: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			boot := []byte("FAKE-WIM-BOOT-PAYLOAD")
			img := buildJolietISOWithWIM(t, boot, tc.install, tc.override)
			s, m, dir := wimTestService(t)
			res, err := s.ImportISO(ISOInput{Data: img, Name: "windows.iso"})
			if err != nil || !res.OK || res.Code != "" {
				t.Fatalf("install.wim 不可得不应使导入失败: err=%v res=%+v", err, res)
			}
			if !strings.Contains(res.Summary, "install.wim 未自动提取") ||
				!strings.Contains(res.Summary, "请手工放入") ||
				!strings.Contains(res.Summary, "否则 WinPE 内 unattend 需自备安装源") {
				t.Fatalf("Summary 缺明确的 install.wim 告警: %q", res.Summary)
			}
			if len(res.Artifacts) != 1 || res.Artifacts[0].Name != "sources/boot.wim" {
				t.Fatalf("只应落 boot.wim: %+v", res.Artifacts)
			}
			for _, it := range m.Items {
				if strings.Contains(it.Name, "install.wim") {
					t.Fatalf("不可用的 install.wim 不应登记: %+v", it)
				}
			}
			var sha12 string
			for _, it := range m.Items {
				if it.Kind == "iso-image" {
					sha12 = strings.Split(strings.TrimPrefix(it.Name, "iso/"), "/")[0]
					break
				}
			}
			if len(sha12) != 12 || !strings.Contains(res.Summary, "iso/"+sha12+"/sources/") {
				t.Fatalf("告警应包含具体补放目录: sha12=%q summary=%q", sha12, res.Summary)
			}
			if _, err := os.Stat(filepath.Join(dir, "iso", sha12, "sources", "boot.wim")); err != nil {
				t.Fatalf("boot.wim 未落盘: %v", err)
			}
		})
	}
}

// 通用 Joliet 路径定位只放行 WIM 白名单；穿越/内核名不得借此进入输出目录。
func TestISO_WIMWhitelistAndJolietPath(t *testing.T) {
	for _, good := range []string{"boot.wim", "BOOT.WIM;1", "install.wim", "Install.WIM"} {
		if got, ok := safeWIMName(good); !ok || (got != "boot.wim" && got != "install.wim") {
			t.Errorf("合法 WIM 名被拒或未归一: %q -> %q/%v", good, got, ok)
		}
	}
	for _, bad := range []string{
		"", "vmlinuz", "boot.wim.exe", "../boot.wim", "sources/boot.wim",
		"boot.wim/evil", "boot.wim;../evil", "boot wim", "boot..wim",
	} {
		if got, ok := safeWIMName(bad); ok {
			t.Errorf("不安全 WIM 名被放行: %q -> %q", bad, got)
		}
	}
	img := buildJolietISOWithWIM(t, []byte("BOOT"), nil, 0)
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatalf("ParseISO9660: %v", err)
	}
	entries := vol.jolietEntriesUnder("sources")
	if len(entries) != 1 || entries[0].name != "boot.wim" || entries[0].kind != "wim" {
		t.Fatalf("通用 Joliet 路径定位 sources/ 不符: %+v", entries)
	}
	if got := vol.jolietEntriesUnder("repodata"); len(got) != 0 {
		t.Fatalf("无 repodata 的 Windows ISO 应优雅降级: %+v", got)
	}
	if got := vol.jolietEntriesUnder("sources", "missing"); got != nil {
		t.Fatalf("未命中的深层路径应返回 nil: %+v", got)
	}
}

// ExtractWIM 直调：outSHA12 注入时固定写入 <outDir>/<sha12>/sources/。
func TestISO_ExtractWIMDirect(t *testing.T) {
	boot := []byte("BOOT-WIM")
	install := []byte("INSTALL-WIM")
	img := buildJolietISOWithWIM(t, boot, install, 0)
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatalf("ParseISO9660: %v", err)
	}
	const sha12 = "abc123def456"
	vol.outSHA12 = sha12
	root := t.TempDir()
	arts, err := vol.ExtractWIM(filepath.Join(root, "iso"), defaultISOMaxBytes)
	if err != nil || len(arts) != 2 {
		t.Fatalf("ExtractWIM 失败: err=%v arts=%+v", err, arts)
	}
	if vol.wimInstallSkipped {
		t.Fatal("两个 WIM 齐备时不应置 install skipped")
	}
	for _, a := range arts {
		if a.Kind != "wim" || a.SHA256 != sha256Bytes(mustReadFile(t, root, "iso/"+sha12+"/sources/"+filepath.Base(a.Name))) {
			t.Errorf("产物 kind/摘要不符: %+v", a)
		}
	}
}

// Windows 菜单模板必须是最小 wimboot 链：不再 initrd BCD/bootmgr，
// boot.wim URL 由 BASE_URL + WIM_PATH（服务端注入的相对路径）拼成。
// 本用例只测模板契约，不依赖 install.go 的调用方改造进度。
func TestISO_WindowsMenuWIMPlaceholder(t *testing.T) {
	tpl, ok := templateText("install_menu_windows.txt")
	if !ok {
		t.Fatal("缺 install_menu_windows.txt")
	}
	for _, want := range []string{
		":start", ":shell", ":failed", ":done",
		"kernel @@BASE_URL@@boot/wimboot",
		"initrd @@BASE_URL@@@@WIM_PATH@@ boot.wim",
		"imgargs wimboot quiet",
		"boot || goto failed",
	} {
		if !strings.Contains(tpl, want) {
			t.Fatalf("模板缺 %q:\n%s", want, tpl)
		}
	}
	for _, bad := range []string{"@@INSTALL_URL@@", "boot/BCD", "boot/bootmgr", "BCD BCD", "bootmgr bootmgr"} {
		if strings.Contains(tpl, bad) {
			t.Fatalf("最小 wimboot 链不应含 %q:\n%s", bad, tpl)
		}
	}
	const path = "iso/abc123def456/sources/boot.wim"
	// 菜单新增 INSTALL_SOURCE_NOTE 复合占位符（含空格的整行 shell 片段），
	// 与 IMGARGS_NET 同样走 applyCompositePlaceholders 预替换；夹具须同步注入。
	tpl, err := applyCompositePlaceholders(tpl, map[string]string{
		"INSTALL_SOURCE_NOTE": "echo Install source ready",
	})
	if err != nil {
		t.Fatalf("复合占位符注入失败: %v", err)
	}
	rendered, err := substitute(tpl, map[string]string{
		"OS_TYPE": "windows", "OS_VERSION": "10",
		"BASE_URL": "http://192.168.10.5:8081/", "WIM_PATH": path,
		// 菜单标题新增目标 IP（多机同开时用于分辨），夹具同步提供。
		"TARGET_IP": "192.168.10.20",
		// 模板已新增 unattend.xml 注入行（@@ANSWER@@），夹具须同步提供合法值（过 ipxeSafe）。
		"ANSWER": "answer/abc123def456.xml",
		// 应答/分区脚本只按计划固件注入一份。
		"BOOT_FW": "uefi",
	})
	if err != nil {
		t.Fatalf("模板渲染失败（占位符值必须过 ipxeSafe）: %v", err)
	}
	if want := "initrd http://192.168.10.5:8081/" + path + " boot.wim"; !strings.Contains(rendered, want) {
		t.Fatalf("渲染结果缺正确 boot.wim URL %q:\n%s", want, rendered)
	}
}

// (d) kind="wim" 合法；启动自检跳过大文件哈希，但 VerifyAll 仍做完整校验。
func TestISO_WIMKindManifestVerification(t *testing.T) {
	if !validKinds["wim"] || !isoDerivedKind("wim") || !isISOKind("wim") {
		t.Fatal("wim 必须在清单 kind 白名单与 ISO 派生 kind 集合内")
	}
	if !skipLargeHashKind("wim") || !skipDistributionHashKind("wim") {
		t.Fatal("大 WIM 必须跳过启动轻量自检与每次分发哈希")
	}
	dir := t.TempDir()
	const rel = "iso/abc123def456/sources/boot.wim"
	full := filepath.Join(dir, filepath.FromSlash(rel))
	body := []byte("WIM-FOR-MANIFEST-CHECK")
	if err := atomicWriteBytes(full, body); err != nil {
		t.Fatalf("落盘 WIM: %v", err)
	}
	m := &Manifest{Version: 1, dir: dir}
	if err := m.AddOrUpdate(ManifestItem{
		Name: rel, Arch: "any", Version: "1", License: "self", Source: "iso-import",
		ExpectedSHA256: sha256Bytes(body), Kind: "wim", Present: true,
	}); err != nil {
		t.Fatalf("登记 wim 失败: %v", err)
	}
	m.persistBestEffort()
	m2, err := LoadManifest(dir)
	if err != nil || len(m2.Items) != 1 {
		t.Fatalf("含 wim 的 manifest 重启后必须可加载: err=%v items=%d", err, len(m2.Items))
	}
	fullRes, err := m2.VerifyAll(dir)
	if err != nil || !fullRes.OK {
		t.Fatalf("VerifyAll 应通过: err=%v res=%+v", err, fullRes)
	}
	// 篡改内容：VerifyAll 必须发现摘要不符；VerifyStartup 只查存在性，不改语义。
	if err := os.WriteFile(full, []byte("TAMPERED"), 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := m2.VerifyAll(dir); err == nil || res.OK {
		t.Fatalf("VerifyAll 必须发现 WIM 篡改: err=%v res=%+v", err, res)
	}
	if res, err := m2.VerifyStartup(dir); err != nil || !res.OK {
		t.Fatalf("VerifyStartup 对大 WIM 只查存在性: err=%v res=%+v", err, res)
	}
}
