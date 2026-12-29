package pxe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeFile 建目录 + 写文件，供驱动收集器用例使用。
func writeFile(t *testing.T, p string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func TestCollectWinPEDrivers_NoDirIsSilent(t *testing.T) {
	set, err := collectWinPEDrivers(t.TempDir())
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if !set.Empty() || len(set.Files) != 0 || len(set.Warnings) != 0 {
		t.Fatalf("空目录应为空集合且无告警，得到 %+v", set)
	}
}

func TestCollectWinPEDrivers_PicksPackageAndSkipsInvalid(t *testing.T) {
	asset := t.TempDir()
	root := filepath.Join(asset, winPEDriverRelDir)
	// 正常包
	writeFile(t, filepath.Join(root, "a-vendor", "i40e", "i40eb.inf"), []byte(";inf\n"))
	writeFile(t, filepath.Join(root, "a-vendor", "i40e", "i40eb.sys"), []byte("sysdata"))
	writeFile(t, filepath.Join(root, "a-vendor", "i40e", "i40eb.cat"), []byte("catdata"))
	writeFile(t, filepath.Join(root, "a-vendor", "i40e", "i40ebmsg.dll"), []byte("dll"))
	// 非白名单扩展名不应被收
	writeFile(t, filepath.Join(root, "a-vendor", "i40e", "readme.txt"), []byte("txt"))
	// 只有 inf 没有 sys：无效包
	writeFile(t, filepath.Join(root, "b-bad", "onlyinf", "bad.inf"), []byte(";inf\n"))
	// 重名包：与正常包同名 .sys，整个包应跳过
	writeFile(t, filepath.Join(root, "c-dup", "dup.inf"), []byte(";inf\n"))
	writeFile(t, filepath.Join(root, "c-dup", "i40eb.sys"), []byte("other"))

	set, err := collectWinPEDrivers(asset)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(set.INFs) != 1 || set.INFs[0] != "i40eb.inf" {
		t.Fatalf("应只收一个 inf，得到 %v", set.INFs)
	}
	got := map[string]bool{}
	for _, f := range set.Files {
		got[f.Name] = true
	}
	for _, want := range []string{"i40eb.cat", "i40ebmsg.dll", "i40eb.inf", "i40eb.sys"} {
		if !got[want] {
			t.Fatalf("缺少 %s，实际 %v", want, got)
		}
	}
	if got["readme.txt"] {
		t.Fatalf("非白名单文件被收进来了")
	}
	if len(set.Warnings) != 2 {
		t.Fatalf("应有 2 条告警（缺 sys、重名），得到 %v", set.Warnings)
	}
}

func TestCollectWinPEDrivers_DeterministicOrder(t *testing.T) {
	asset := t.TempDir()
	root := filepath.Join(asset, winPEDriverRelDir)
	writeFile(t, filepath.Join(root, "z", "a.inf"), []byte(";inf\n"))
	writeFile(t, filepath.Join(root, "z", "a.sys"), []byte("sys"))
	writeFile(t, filepath.Join(root, "z", "a.cat"), []byte("cat"))
	writeFile(t, filepath.Join(root, "a", "b.inf"), []byte(";inf\n"))
	writeFile(t, filepath.Join(root, "a", "b.sys"), []byte("sys"))
	writeFile(t, filepath.Join(root, "a", "b.cat"), []byte("cat"))
	a, _ := collectWinPEDrivers(asset)
	b, _ := collectWinPEDrivers(asset)
	if len(a.INFs) != 2 || a.INFs[0] != "a.inf" || a.INFs[1] != "b.inf" {
		t.Fatalf("INFs 未按名排序: %v", a.INFs)
	}
	if len(a.Files) != len(b.Files) {
		t.Fatalf("两次结果长度不一致")
	}
	for i := range a.Files {
		if a.Files[i].Name != b.Files[i].Name {
			t.Fatalf("两次结果顺序不一致: %s vs %s", a.Files[i].Name, b.Files[i].Name)
		}
	}
}

func TestRenderWindowsInstallBAT_EmptyDriversMatchesLegacy(t *testing.T) {
	legacy := renderWindowsInstallBAT("http://h/wim", 1234, "index", "1")
	withEmpty := renderWindowsInstallBATDrivers("http://h/wim", 1234, "index", "1", nil, "", "", "", "")
	if string(legacy) != string(withEmpty) {
		t.Fatalf("空驱动时应与旧渲染逐字节一致")
	}
	if strings.Contains(string(legacy), "drvload") || strings.Contains(string(legacy), "/Add-Driver") {
		t.Fatalf("空驱动时不应出现驱动注入命令")
	}
}

func TestRenderWindowsInstallBAT_DriverInjectionOrder(t *testing.T) {
	drivers := []winPEDriverFile{
		{Name: "i40eb.cat", Data: []byte("c")},
		{Name: "i40eb.inf", Data: []byte("i")},
		{Name: "i40eb.sys", Data: []byte("s")},
	}
	bat := string(renderWindowsInstallBATDrivers("http://h/wim", 0, "index", "1", drivers, "", "", "", ""))
	di := strings.Index(bat, "drvload X:\\Windows\\System32\\i40eb.inf")
	wi := strings.Index(bat, "wpeinit")
	if di < 0 || wi < 0 || di > wi {
		t.Fatalf("drvload 必须在 wpeinit 之前（drvload=%d wpeinit=%d）", di, wi)
	}
	if strings.Count(bat, "drvload X:\\Windows\\System32\\i40eb.inf") != 1 {
		t.Fatalf("非 .inf 文件不应 drvload")
	}
	for _, want := range []string{
		"=== OOB-M1 NIC UNAVAILABLE",
		"NIC probe:",
		"X:\\Windows\\System32\\oob-fetch.exe fetch ",
		"copy /y X:\\Windows\\System32\\i40eb.sys X:\\oobdrv\\i40eb.sys",
		"dism /image:C:\\ /Add-Driver /Driver:X:\\oobdrv /Recurse",
	} {
		if !strings.Contains(bat, want) {
			t.Fatalf("install.bat 缺少片段: %s", want)
		}
	}
	// WinPE 内的自研产物都在 X:\Windows\System32\（wimboot 把额外 initrd 铺到这里，
	// 实测 X:\ 根下没有这些文件）。除自建的 X:\oobdrv 和 X:\autounattend.xml 外，
	// 不允许出现根目录下的裸文件名引用。
	for _, bad := range []string{"X:\\i40eb", "X:\\install.bat", "X:\\oob-fetch", "X:\\unattend-", "X:\\diskpart-"} {
		if strings.Contains(bat, bad) {
			t.Fatalf("install.bat 出现 X:\\ 根下的裸引用 %q", bad)
		}
	}
	// 不能依赖 WinPE 里不存在的 findstr。
	if strings.Contains(bat, "findstr") {
		t.Fatalf("install.bat 不应使用 findstr（WinPE 无此命令）")
	}
	// 目标系统注入必须在 apply-image 之后
	ai := strings.Index(bat, "/applydir:C:\\")
	ti := strings.Index(bat, "/Add-Driver")
	if ai < 0 || ti < ai {
		t.Fatalf("Add-Driver 必须在 apply-image 之后（apply=%d add=%d）", ai, ti)
	}
}

func TestCollectWinPEDrivers_IncludesINFSourceFiles(t *testing.T) {
	asset := t.TempDir()
	pkg := filepath.Join(asset, winPEDriverRelDir, "intel-i40e")
	inf := "[Version]\r\nSignature=\"$Windows NT$\"\r\n\r\n[SourceDisksNames]\r\n1 = %DiskName%,,,\r\n\r\n" +
		"[SourceDisksFiles]\r\ni40eb68.sys  = 1\r\ni40eb68.din  = 1\r\ni40ebmsg.dll = 1\r\n\r\n[Strings]\r\n"
	writeFile(t, filepath.Join(pkg, "i40eb68.inf"), []byte(inf))
	writeFile(t, filepath.Join(pkg, "i40eb68.sys"), []byte("sys"))
	writeFile(t, filepath.Join(pkg, "i40eb68.cat"), []byte("cat"))
	writeFile(t, filepath.Join(pkg, "i40eb68.din"), []byte("din-file"))
	writeFile(t, filepath.Join(pkg, "i40ebmsg.dll"), []byte("dll"))
	writeFile(t, filepath.Join(pkg, "unrelated.txt"), []byte("x"))

	set, err := collectWinPEDrivers(asset)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	got := map[string]bool{}
	for _, f := range set.Files {
		got[f.Name] = true
	}
	// .din 不在扩展名白名单，但被 INF 的 SourceDisksFiles 引用，必须一并注入，
	// 否则 SetupAPI/drvload 会因源文件缺失报 0x80070002。
	if !got["i40eb68.din"] {
		t.Fatalf("INF 声明的 .din 未被收进注入集合：%v", set.Files)
	}
	if got["unrelated.txt"] {
		t.Fatalf("未声明的文件不应被收：%v", set.Files)
	}
	if len(set.Warnings) != 0 {
		t.Fatalf("源文件齐全时不应有告警：%v", set.Warnings)
	}
}

func TestCollectWinPEDrivers_WarnsOnMissingINFSourceFile(t *testing.T) {
	asset := t.TempDir()
	pkg := filepath.Join(asset, winPEDriverRelDir, "intel-i40e")
	inf := "[Version]\r\n[SourceDisksFiles]\r\ni40eb68.sys = 1\r\ni40eb68.din = 1\r\n[Strings]\r\n"
	writeFile(t, filepath.Join(pkg, "i40eb68.inf"), []byte(inf))
	writeFile(t, filepath.Join(pkg, "i40eb68.sys"), []byte("sys"))
	writeFile(t, filepath.Join(pkg, "i40eb68.cat"), []byte("cat"))

	set, err := collectWinPEDrivers(asset)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	warned := false
	for _, w := range set.Warnings {
		if strings.Contains(w, "i40eb68.din") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("缺 INF 声明的源文件时应告警，得到 %v", set.Warnings)
	}
}

// TestCollectWinPEDrivers_SkipsPackageWithoutCat 守护 2026-12-04 B4 的结论：
// 缺 .cat 的包在 PE 里 drvload 必然报 0xE000022F，注入侧应整包跳过并说清原因。
func TestCollectWinPEDrivers_SkipsPackageWithoutCat(t *testing.T) {
	asset := t.TempDir()
	pkg := filepath.Join(asset, winPEDriverRelDir, "vmware-vmxnet3")
	writeFile(t, filepath.Join(pkg, "vmxnet3.inf"), []byte("[Version]\r\n[Strings]\r\n"))
	writeFile(t, filepath.Join(pkg, "vmxnet3.sys"), []byte("sys"))

	set, err := collectWinPEDrivers(asset)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(set.Files) != 0 || len(set.INFs) != 0 {
		t.Fatalf("缺 .cat 的包不该被注入，得到 files=%v infs=%v", set.Files, set.INFs)
	}
	if len(set.Warnings) != 1 || !strings.Contains(set.Warnings[0], ".cat") {
		t.Fatalf("应有一条点名缺 .cat 的告警，得到 %v", set.Warnings)
	}
}

// TestWinDriverInjectSkip 守护方案级三态：off / custom 空列表必须真正不注入。
func TestWinDriverInjectSkip(t *testing.T) {
	cases := []struct {
		mode  string
		names []string
		skip  bool
	}{
		{"", nil, false},    // 历史口径：空模式 = 全量
		{"all", nil, false}, // 全量
		{"custom", []string{"a"}, false},
		{"custom", nil, true}, // 自定义但一个没勾
		{"off", []string{"a"}, true},
	}
	for _, c := range cases {
		got, why := winDriverInjectSkip(c.mode, c.names)
		if got != c.skip {
			t.Fatalf("mode=%q names=%v skip=%v，期望 %v", c.mode, c.names, got, c.skip)
		}
		if got && why == "" {
			t.Fatalf("mode=%q 不注入时必须带告警文案", c.mode)
		}
	}
}
