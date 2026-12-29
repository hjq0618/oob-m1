package pxe

// iso9660_test.go —— 协议级自测第 ⑤ 类：合成小型 ISO9660 镜像解析
// vmlinuz/initrd、非 ISO 输入、超大输入、目录穿越文件名、递归子目录、
// 白名单文件名、原子落盘失败不落半成品，以及 ImportISO/ISOList Service 层。
// 镜像由 buildSyntheticISO 纯内存构造，零真实版权介质、零真实光盘。

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestISO_SafeArtifactNameWhitelist(t *testing.T) {
	good := map[string]string{
		"VMLINUZ.;1":      "vmlinuz",
		"vmlinuz":         "vmlinuz",
		"VMLINUZ-5.15.;1": "vmlinuz-5.15",
		"INITRD.;1":       "initrd",
		"initrd.img;1":    "initrd.img",
		"vmlinuz.efi":     "vmlinuz.efi",
		"INITRD.GZ;1":     "initrd.gz",
		".TREEINFO;1":     ".treeinfo", // 麒麟 ISO 实际写法
		".treeinfo":       ".treeinfo",
		"TREEINFO;1":      ".treeinfo", // 别名归一，避免重复登记
		"INSTALL.IMG;1":   "install.img",
		"install.img":     "install.img",
	}
	for in, want := range good {
		got, ok := safeArtifactName(in)
		if !ok || got != want {
			t.Errorf("safeArtifactName(%q) = %q/%v, want %q/true", in, got, ok, want)
		}
	}
	bad := []string{
		"../vmlinuz", "vmlinuz/../evil", "/vmlinuz", "boot\\vmlinuz",
		"README.TXT;1", "config.cfg", "", ".", "..", "vmlinuz..",
		"install.img.exe", "TREEINFO.TXT;1", ".treeinfo.bak",
		"vmlinuz with space", "vmlinuz\t;1", "vmlinuz\n;1", "vmlinuz\x00;1",
		"vmlinuz;1/../evil", "vmlinuz;1\\evil", strings.Repeat("a", 129) + "vmlinuz",
	}
	for _, in := range bad {
		if got, ok := safeArtifactName(in); ok {
			t.Errorf("危险文件名未被拒绝: %q -> %q", in, got)
		}
	}
	// benign 归一化：;1 版本后缀被去掉，结果仍是安全单文件名（无 .. / 无路径片段）。
	got, ok := safeArtifactName("vmlinuz;1\t") // tab 随 ;1 后缀一并去掉
	if !ok || got != "vmlinuz" || strings.Contains(got, "..") || strings.ContainsAny(got, "/\\") {
		t.Errorf("benign 归一化不符或结果不安全: %q -> %q/%v", "vmlinuz;1\t", got, ok)
	}
	if artifactKind("vmlinuz-5.15") != "kernel" || artifactKind("initrd.img") != "initrd" ||
		artifactKind(".treeinfo") != "treeinfo" || artifactKind("install.img") != "stage2" {
		t.Fatal("artifactKind 判定不符")
	}
	// 仅长度上限内合法。
	long := "vmlinuz" + strings.Repeat("a", 120)
	if _, ok := safeArtifactName(long); !ok {
		t.Fatal("128 字符内的合法白名单名应通过")
	}
	if _, ok := safeArtifactName("vmlinuz" + strings.Repeat("a", 200)); ok {
		t.Fatal("超长文件名应被拒绝")
	}
}

func TestISO_ParseAndExtractSynthetic(t *testing.T) {
	kernel := fakeELF64Kernel("FAKE-VMLINUZ-PAYLOAD-0123456789")
	initrd := []byte("FAKE-INITRD-PAYLOAD-ABCDEFGHIJKLMNOP")
	files := map[string][]byte{
		"VMLINUZ.;1":   kernel,
		"INITRD.;1":    initrd,
		"README.TXT;1": []byte("not an artifact"),
		"../EVIL;1":    []byte("must never be extracted"),
	}
	img := buildSyntheticISO(t, files, false)

	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatalf("合成 ISO 解析失败: %v", err)
	}
	if len(vol.files) != 2 {
		t.Fatalf("应只收集 vmlinuz/initrd 两个白名单文件，得到 %d: %+v", len(vol.files), vol.files)
	}
	outDir := filepath.Join(t.TempDir(), "iso")
	arts, err := vol.ExtractKernel(outDir, defaultISOMaxBytes)
	if err != nil {
		t.Fatalf("提取失败: %v", err)
	}
	if len(arts) != 2 {
		t.Fatalf("应提取 2 个产物，得到 %d", len(arts))
	}
	byKind := map[string]Artifact{}
	for _, a := range arts {
		byKind[a.Kind] = a
	}
	if byKind["kernel"].Name != "vmlinuz" || byKind["initrd"].Name != "initrd" {
		t.Fatalf("产物名不符: %+v", arts)
	}
	if byKind["kernel"].SHA256 != sha256Bytes(kernel) ||
		byKind["initrd"].SHA256 != sha256Bytes(initrd) {
		t.Fatal("产物 SHA256 与源数据不一致")
	}
	for _, a := range arts {
		got, err := os.ReadFile(a.Path)
		if err != nil {
			t.Fatalf("产物未落盘 %s: %v", a.Path, err)
		}
		if !bytes.Equal(got, files[map[string]string{"kernel": "VMLINUZ.;1", "initrd": "INITRD.;1"}[a.Kind]]) {
			t.Fatalf("产物内容不符: %s", a.Path)
		}
		if strings.Contains(a.Path, "..") || strings.Contains(a.Path, "EVIL") {
			t.Fatalf("输出路径不得含 ISO 内目录片段: %s", a.Path)
		}
	}
	// 目录穿越文件名绝不产生任何落盘产物。
	_ = filepath.WalkDir(outDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.Contains(strings.ToUpper(d.Name()), "EVIL") || strings.Contains(d.Name(), "README") {
			t.Errorf("非白名单文件被落盘: %s", p)
		}
		return nil
	})
}

// TestISO_ExtractInstallTreeArtifacts 按麒麟 ISO 实测路径布局（/.TREEINFO;1、
// /IMAGES/INSTALL.IMG;1）构造合成镜像，验证 stage2/treeinfo 被识别并落盘。
// install.img 是 squashfs（hsqs 魔数），不得做 ELF 校验，也不得被误当 initrd
// （否则 collectKernelPair 会把 927MB 的 install.img 当成 initrd 发给 iPXE）。
func TestISO_ExtractInstallTreeArtifacts(t *testing.T) {
	treeinfo := []byte("[stage2]\nmainimage = images/install.img\n")
	stage2 := append([]byte("hsqs"), []byte("FAKE-SQUASHFS-STAGE2-PAYLOAD")...)
	kernel := fakeELF64Kernel("TREE-KERNEL")
	initrd := []byte("TREE-INITRD")
	img := buildISOWithPaths(t, map[string][]byte{
		".TREEINFO;1":                 treeinfo,
		"IMAGES/INSTALL.IMG;1":        stage2,
		"IMAGES/PXEBOOT/VMLINUZ.;1":   kernel,
		"IMAGES/PXEBOOT/INITRD.IMG;1": initrd,
	})
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatalf("安装树 ISO 解析失败: %v", err)
	}
	if len(vol.files) != 4 {
		t.Fatalf("应识别 4 个白名单文件，得到 %d: %+v", len(vol.files), vol.files)
	}
	arts, err := vol.ExtractKernel(filepath.Join(t.TempDir(), "iso"), defaultISOMaxBytes)
	if err != nil || len(arts) != 4 {
		t.Fatalf("应提取 kernel/initrd/stage2/treeinfo 四个产物: err=%v n=%d", err, len(arts))
	}
	byKind := make(map[string]Artifact, len(arts))
	for _, a := range arts {
		byKind[a.Kind] = a
	}
	// stage2 的规范名与落盘名带 images/ 层级，与 .treeinfo 的 mainimage 一致；
	// treeinfo / kernel / initrd 仍为扁平名。
	if byKind["treeinfo"].Name != ".treeinfo" || byKind["stage2"].Name != "images/install.img" ||
		byKind["kernel"].Name != "vmlinuz" || byKind["initrd"].Name != "initrd.img" {
		t.Fatalf("产物规范名不符: %+v", arts)
	}
	if !strings.HasSuffix(byKind["stage2"].Path, string(os.PathSeparator)+"images"+string(os.PathSeparator)+"install.img") {
		t.Fatalf("stage2 必须落在 images/install.img，实际 %q", byKind["stage2"].Path)
	}
	for _, kind := range []string{"treeinfo", "kernel", "initrd"} {
		if strings.Contains(byKind[kind].Path, string(os.PathSeparator)+"images"+string(os.PathSeparator)) {
			t.Errorf("%s 不应带 images/ 层级: %q", kind, byKind[kind].Path)
		}
	}
	want := map[string][]byte{
		"treeinfo": treeinfo, "stage2": stage2, "kernel": kernel, "initrd": initrd,
	}
	for kind, body := range want {
		a := byKind[kind]
		if a.SHA256 != sha256Bytes(body) {
			t.Errorf("%s SHA256 与源数据不符: %s", kind, a.SHA256)
		}
		got, rerr := os.ReadFile(a.Path)
		if rerr != nil || !bytes.Equal(got, body) {
			t.Errorf("%s 落盘内容不符: err=%v path=%s", kind, rerr, a.Path)
		}
		if strings.Contains(a.Path, "IMAGES") || strings.Contains(a.Path, "PXEBOOT") {
			t.Errorf("ISO 内目录片段混入输出路径: %s", a.Path)
		}
	}
}

// TestISO_ImportISOInstallTreeRegistered 验证 ImportISO 把 treeinfo/stage2 登记进
// manifest，且与整盘 ISO 共用 iso/<sha12>/ 目录；该目录经 /iso/ 只读前缀 HTTP 可分发，
// 并能被 firstInstallTreeDir / resolveInstallURL 推导为安装树 URL。
func TestISO_ImportISOInstallTreeRegistered(t *testing.T) {
	const treeinfoBody = "[stage2]\nmainimage = images/install.img\n"
	stage2Body := append([]byte("hsqs"), []byte("FAKE-SQUASHFS-BODY")...)
	img := buildISOWithPaths(t, map[string][]byte{
		".TREEINFO;1":               []byte(treeinfoBody),
		"IMAGES/INSTALL.IMG;1":      stage2Body,
		"IMAGES/PXEBOOT/VMLINUZ.;1": fakeELF64Kernel("IMPORT-TREE-KERNEL"),
		"IMAGES/PXEBOOT/INITRD.;1":  []byte("IMPORT-TREE-INITRD"),
	})
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	m := &Manifest{Version: 1, dir: dir}
	s.SetManifestForTest(m)

	res, err := s.ImportISO(ISOInput{Data: img, Name: "installer.iso"})
	if err != nil || !res.OK || len(res.Artifacts) != 4 {
		t.Fatalf("ImportISO 应返回 4 个产物: err=%v res=%+v", err, res)
	}
	kinds := make(map[string]bool)
	for _, a := range res.Artifacts {
		kinds[a.Kind] = true
	}
	for _, k := range []string{"kernel", "initrd", "stage2", "treeinfo"} {
		if !kinds[k] {
			t.Errorf("ImportResult.Artifacts 缺 kind=%s: %+v", k, res.Artifacts)
		}
	}

	var isoRel string
	for _, it := range m.Items {
		if it.Kind == "iso-image" {
			isoRel = it.Name
			break
		}
	}
	if !strings.HasPrefix(isoRel, "iso/") {
		t.Fatalf("清单缺整盘 ISO 条目: %+v", m.Items)
	}
	sha12 := strings.Split(strings.TrimPrefix(isoRel, "iso/"), "/")[0]
	if len(sha12) != 12 {
		t.Fatalf("整盘 ISO 落盘目录不是 12 位 sha 前缀: %q", isoRel)
	}
	treeName, stageName := "iso/"+sha12+"/.treeinfo", "iso/"+sha12+"/images/install.img"
	for _, tc := range []struct{ name, kind, sha string }{
		{treeName, "treeinfo", sha256Bytes([]byte(treeinfoBody))},
		{stageName, "stage2", sha256Bytes(stage2Body)},
	} {
		it, ok := m.Lookup(tc.name)
		if !ok || it.Kind != tc.kind || !strings.EqualFold(it.ExpectedSHA256, tc.sha) {
			t.Fatalf("清单登记不符 %s: ok=%v item=%+v", tc.name, ok, it)
		}
		code, body := httpGetBody(t, s, "/"+tc.name)
		if code != http.StatusOK || body != string(mustReadFile(t, dir, tc.name)) {
			t.Errorf("/%s 应 HTTP 200 且正文与落盘一致: code=%d", tc.name, code)
		}
	}
	// .treeinfo 的 mainimage 相对路径必须与实际登记路径一致，否则 dracut 仍 404。
	const mainImageDecl = "mainimage = images/install.img"
	if !strings.Contains(treeinfoBody, mainImageDecl) {
		t.Fatalf("fixture .treeinfo 缺 %q", mainImageDecl)
	}
	if want := "iso/" + sha12 + "/" + strings.TrimPrefix(mainImageDecl, "mainimage = "); want != stageName {
		t.Fatalf("treeinfo mainimage 与 stage2 落盘路径不一致: want=%q got=%q", want, stageName)
	}
	if got := firstInstallTreeDir(m, dir); got != "iso/"+sha12 {
		t.Fatalf("firstInstallTreeDir=%q, want %q", got, "iso/"+sha12)
	}
	u, ready, warnings := resolveInstallURL(m, dir, "192.168.10.5", 8081)
	wantURL := "http://192.168.10.5:8081/iso/" + sha12 + "/"
	if !ready || len(warnings) != 0 || u != wantURL {
		t.Fatalf("安装树 URL 不符: url=%q ready=%v warnings=%v want=%q", u, ready, warnings, wantURL)
	}
}

// TestISO_ReimportSameISANoOrphans 守住覆盖导入顺序：必须先按 sha12 清理旧条目/
// 旧文件，再写新产物，否则 prune 会删掉本轮刚落盘的同名 install.img / .treeinfo。
func TestISO_ReimportSameISANoOrphans(t *testing.T) {
	img := buildISOWithPaths(t, map[string][]byte{
		".TREEINFO;1":               []byte("[stage2]\nmainimage = images/install.img\n"),
		"IMAGES/INSTALL.IMG;1":      []byte("hsqsFAKE-STAGE2"),
		"IMAGES/PXEBOOT/VMLINUZ.;1": fakeELF64Kernel("REIMPORT-KERNEL"),
		"IMAGES/PXEBOOT/INITRD.;1":  []byte("REIMPORT-INITRD"),
	})
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	m := &Manifest{Version: 1, dir: dir}
	s.SetManifestForTest(m)
	for i := 0; i < 2; i++ {
		res, err := s.ImportISO(ISOInput{Data: img, Name: "installer.iso"})
		if err != nil || !res.OK || len(res.Artifacts) != 4 {
			t.Fatalf("第 %d 次导入失败: err=%v res=%+v", i+1, err, res)
		}
	}
	list, err := s.ISOList()
	if err != nil || len(list) != 5 { // kernel / initrd / stage2 / treeinfo / iso-image
		t.Fatalf("重复导入后清单应为 5 项且无孤儿: err=%v n=%d items=%+v", err, len(list), m.Items)
	}
	for _, it := range m.Items {
		if _, serr := os.Lstat(filepath.Join(dir, filepath.FromSlash(it.Name))); serr != nil {
			t.Errorf("重复导入后条目 %q 落盘文件丢失: %v", it.Name, serr)
		}
	}
}

func mustReadFile(t *testing.T, dir, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(name)))
	if err != nil {
		t.Fatalf("读回 %s 失败: %v", name, err)
	}
	return b
}

func TestISO_ParseNestedDirectory(t *testing.T) {
	kernel := fakeELF64Kernel("NESTED-KERNEL")
	initrd := []byte("NESTED-INITRD")
	img := buildSyntheticISO(t, map[string][]byte{
		"VMLINUZ.;1": kernel, "INITRD.;1": initrd,
	}, true)
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatalf("含子目录 ISO 解析失败: %v", err)
	}
	if len(vol.files) != 2 {
		t.Fatalf("应递归发现子目录内 2 个内核产物，得到 %d: %+v", len(vol.files), vol.files)
	}
	arts, err := vol.ExtractKernel(filepath.Join(t.TempDir(), "iso"), defaultISOMaxBytes)
	if err != nil || len(arts) != 2 {
		t.Fatalf("嵌套提取失败: err=%v n=%d", err, len(arts))
	}
}

func TestISO_RejectNonISOAndCorrupt(t *testing.T) {
	// 过短 / 全零 / 错 magic / 错版本 / 非法块大小 → errNotISO。
	short := make([]byte, 1024)
	zero := make([]byte, isoPVDOffset+isoSector)
	badMagic := make([]byte, isoPVDOffset+isoSector)
	copy(badMagic[isoPVDOffset+1:], "XXXXX")
	badVer := make([]byte, isoPVDOffset+isoSector)
	badVer[isoPVDOffset] = 1
	copy(badVer[isoPVDOffset+1:], "CD001")
	badVer[isoPVDOffset+6] = 2
	badBS := make([]byte, isoPVDOffset+isoSector)
	badBS[isoPVDOffset] = 1
	copy(badBS[isoPVDOffset+1:], "CD001")
	badBS[isoPVDOffset+6] = 1
	binary.LittleEndian.PutUint16(badBS[isoPVDOffset+128:], 999) // 非 512 倍数
	for name, b := range map[string][]byte{
		"short": short, "zero": zero, "bad magic": badMagic,
		"bad version": badVer, "bad block size": badBS,
	} {
		if _, err := ParseISO9660(bytes.NewReader(b), int64(len(b))); !errors.Is(err, errNotISO) {
			t.Errorf("%s 应归一 errNotISO，得到 %v", name, err)
		}
	}
	if _, err := ParseISO9660(nil, 0); !errors.Is(err, errNotISO) {
		t.Fatal("nil reader 应归一 errNotISO")
	}
}

func TestISO_KernelMissing(t *testing.T) {
	// 合法 ISO 但无白名单内核 → ExtractKernel 归一 T-81。
	img := buildSyntheticISO(t, map[string][]byte{"README.TXT;1": []byte("only readme")}, false)
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vol.ExtractKernel(filepath.Join(t.TempDir(), "iso"), defaultISOMaxBytes); AsCode(err) != CodeKernelMissing {
		t.Fatalf("无内核应归一 T-81，得到 %q", AsCode(err))
	}
	// Service 层同样归一 T-81。
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	res, err := s.ImportISO(ISOInput{Data: img})
	if AsCode(err) != CodeKernelMissing || res.Code != CodeKernelMissing {
		t.Fatalf("ImportISO 无内核应归一 T-81: code=%q err=%q", res.Code, AsCode(err))
	}
}

func TestISO_AtomicWriteNoHalfProduct(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "artifact.bin")
	// 读取中途出错 → 不得留下临时文件 / 半成品。
	failReader := io.MultiReader(bytes.NewReader([]byte("partial")), &errReader{})
	if _, err := atomicWrite(dest, failReader, 1024); err == nil {
		t.Fatal("读取失败应返回 error")
	}
	if _, err := os.Stat(dest); err == nil {
		t.Fatal("失败后不得存在目标产物")
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 0 {
		t.Fatalf("失败后不得留下临时文件: %v", entries)
	}
	// 正常写入返回 SHA256 且可原子落盘。
	data := []byte("complete-payload")
	sha, err := atomicWrite(dest, bytesReader(data), 1024)
	if err != nil || sha != sha256Bytes(data) {
		t.Fatalf("atomicWrite 正常路径失败: sha=%q err=%v", sha, err)
	}
	got, _ := os.ReadFile(dest)
	if !bytes.Equal(got, data) {
		t.Fatal("原子落盘内容不符")
	}
	// 超限时同样不落半成品。
	dest2 := filepath.Join(dir, "big.bin")
	if _, err := atomicWrite(dest2, bytesReader(bytes.Repeat([]byte{1}, 100)), 10); !errors.Is(err, errTooLarge) {
		t.Fatalf("超限应归一 errTooLarge，得到 %v", err)
	}
	if _, err := os.Stat(dest2); err == nil {
		t.Fatal("超限后不得存在目标产物")
	}
}

func TestISO_ServiceImportAndList(t *testing.T) {
	kernel := fakeELF64Kernel("SERVICE-KERNEL")
	initrd := []byte("SERVICE-INITRD")
	img := buildSyntheticISO(t, map[string][]byte{
		"VMLINUZ.;1": kernel, "INITRD.;1": initrd,
	}, false)
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	// 注入空清单使 ImportISO 能登记产物（进程内视图）。
	s.SetManifestForTest(&Manifest{Version: 1, dir: dir})

	res, err := s.ImportISO(ISOInput{Data: img, Name: "installer.iso"})
	if err != nil || !res.OK || len(res.Artifacts) != 2 {
		t.Fatalf("ImportISO 应成功提取 2 个产物: err=%v res=%+v", err, res)
	}
	for _, a := range res.Artifacts {
		if a.Kind != "kernel" && a.Kind != "initrd" {
			t.Fatalf("意外 kind: %+v", a)
		}
		if len(a.Sha256) != 64 || a.Size <= 0 {
			t.Fatalf("产物元数据不全: %+v", a)
		}
	}
	list, err := s.ISOList()
	// ISOList 放行 kernel/initrd/iso-image 三类：2 个提取产物 + 1 个整盘 ISO。
	if err != nil || len(list) != 3 {
		t.Fatalf("ISOList 应列出 2 个提取产物 + 1 个整盘 ISO: err=%v n=%d", err, len(list))
	}
	// ISO 输入名仅展示用，绝不拼进输出路径（不出现 installer.iso 文件）。
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Name() == "installer.iso" {
			t.Error("ISOInput.Name 不得成为落盘文件名")
		}
		return nil
	})
}

func TestISO_ServiceRejectsBadInputs(t *testing.T) {
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	cfg.ISOMaxBytes = 1 << 20 // 足够大，让「非 ISO / 损坏」真正走到解析器
	s := NewService(nil, nil, nil, nil, cfg)

	// 空输入 / 非 ISO / 损坏 / 路径不存在 → T-80。
	cases := map[string]ISOInput{
		"empty":     {},
		"non iso":   {Data: bytes.Repeat([]byte{0}, isoPVDOffset+isoSector)},
		"corrupt":   {Data: bytes.Repeat([]byte{0xAB}, isoPVDOffset+isoSector)},
		"not found": {Path: filepath.Join(dir, "missing.iso")},
	}
	for name, in := range cases {
		res, err := s.ImportISO(in)
		if AsCode(err) != CodeISOBad || res.Code != CodeISOBad {
			t.Errorf("%s 应归一 T-80: code=%q err=%q", name, res.Code, AsCode(err))
		}
		if res.OK || len(res.Artifacts) != 0 {
			t.Errorf("%s 不得返回任何产物", name)
		}
	}
	// 超限：单独用小上限 Service，确认 io.LimitReader 边界 → T-80。
	smallCfg := cfg
	smallCfg.ISOMaxBytes = 1024
	small := NewService(nil, nil, nil, nil, smallCfg)
	if res, err := small.ImportISO(ISOInput{Data: bytes.Repeat([]byte{1}, 2048)}); AsCode(err) != CodeISOBad || res.OK {
		t.Fatal("超限输入应归一 T-80 且无产物")
	}
	// Path 输入：合法 ISO 文件可导入。
	img := buildSyntheticISO(t, map[string][]byte{
		"VMLINUZ.;1": fakeELF64Kernel("K"), "INITRD.;1": []byte("I"),
	}, false)
	cfg2 := DefaultConfig()
	cfg2.AssetDir = dir
	s2 := NewService(nil, nil, nil, nil, cfg2)
	p := filepath.Join(dir, "installer.iso")
	if err := os.WriteFile(p, img, 0o600); err != nil {
		t.Fatal(err)
	}
	if res, err := s2.ImportISO(ISOInput{Path: p}); err != nil || !res.OK {
		t.Fatalf("Path 输入应可导入: err=%v res=%+v", err, res)
	}
	// 符号链接输入 → T-80（不得读取链接目标）。
	link := filepath.Join(dir, "link.iso")
	if err := os.Symlink(p, link); err != nil {
		t.Skipf("平台不支持符号链接: %v", err)
	}
	if res, err := s2.ImportISO(ISOInput{Path: link}); AsCode(err) != CodeISOBad || res.OK {
		t.Fatal("符号链接 ISO 输入必须归一 T-80")
	}
	// 清单不可用时 ISOList 返回空态而非系统错误。
	s3 := NewService(nil, nil, nil, nil, DefaultConfig())
	if list, err := s3.ISOList(); err != nil || len(list) != 0 {
		t.Fatalf("清单不可用时 ISOList 应为空态: err=%v n=%d", err, len(list))
	}
}

// ---- 测试用小工具 ----

// errReader 在读取时返回注入错误，用于验证「失败不落半成品」。
type errReader struct{}

func (e *errReader) Read([]byte) (int, error) { return 0, errors.New("injected read failure") }

// fakeELF64Kernel 构造最小 ELF64 头 + 伪 payload（仅测试用，不是可执行内核）。
// 前 20 字节满足 isELF64Kernel：\x7fELF / ELFCLASS64 / EM_X86_64(62)。
func fakeELF64Kernel(payload string) []byte {
	b := []byte{0x7f, 'E', 'L', 'F', 2, 1, 1, 0}
	b = append(b, make([]byte, 10)...)
	b = append(b, 62, 0) // e_machine = EM_X86_64
	return append(b, []byte(payload)...)
}

// fakeBzImageKernel 构造带 CONFIG_EFI_STUB 的 bzImage 形态伪内核（仅测试用）：
// MZ 魔数 + e_lfanew@0x3C 指向 PE\0\0 + 0x1FE 的 55 AA 引导签名 +
// 0x206 的现代 setup_version。麒麟 V10 SP3 / 统信 / RHEL8+ 的 vmlinuz 即此形态。
func fakeBzImageKernel(version byte) []byte {
	b := make([]byte, 0x208+64)
	b[0], b[1] = 'M', 'Z'
	binary.LittleEndian.PutUint32(b[0x3C:0x40], 0x40) // e_lfanew → PE 头在 0x40
	copy(b[0x40:0x44], []byte{'P', 'E', 0, 0})
	b[0x1FE], b[0x1FF] = 0x55, 0xAA
	b[0x206] = version
	copy(b[0x208:], []byte("4.19.0-fake-kernel"))
	return b
}

// fakeMZKernel 构造「只是 MZ 开头」的普通 DOS/EFI 引导器：缺 PE 头、缺 55 AA、
// setup_version=0。它是 isKernelImage 分支 B 的负向夹具，不代表真内核。
func fakeMZKernel(payload string) []byte {
	b := make([]byte, 0x208+len(payload))
	b[0], b[1] = 'M', 'Z'
	// e_lfanew 保持全 0（<0x40）→ 分支 B 直接拒绝。
	copy(b[0x208:], []byte(payload))
	return b
}

// buildISOWithPaths 按 ISO 内路径构造合成 ISO（键如 "IMAGES/PXEBOOT/VMLINUZ.;1"），
// 目录层级真实写入目录记录，使 walk 能记录 isoFile.dir。零真实介质。
func buildISOWithPaths(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	parentOf := func(p string) string {
		if i := strings.LastIndex(p, "/"); i >= 0 {
			return p[:i]
		}
		return ""
	}
	baseOf := func(p string) string { return p[strings.LastIndex(p, "/")+1:] }

	// 目录扇区：root=18，子目录从 19 起；文件数据扇区紧随其后。
	dirSet := map[string]bool{}
	for p := range files {
		for d := parentOf(p); d != ""; d = parentOf(d) {
			dirSet[d] = true
		}
	}
	dirs := make([]string, 0, len(dirSet))
	for d := range dirSet {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	dirSec := map[string]uint32{"": 18}
	next := uint32(19)
	for _, d := range dirs {
		dirSec[d] = next
		next++
	}
	paths := make([]string, 0, len(files))
	for p := range files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	fileSec := map[string]uint32{}
	for _, p := range paths {
		fileSec[p] = next
		next++
	}

	img := make([]byte, int(next+1)*isoSector)
	pvd := img[isoPVDOffset : isoPVDOffset+isoSector]
	pvd[0] = 1
	copy(pvd[1:6], "CD001")
	pvd[6] = 1
	binary.LittleEndian.PutUint32(pvd[80:84], next)
	binary.LittleEndian.PutUint16(pvd[128:130], isoSector)
	copy(pvd[156:190], isoDirRecord(18, isoSector, true, "\x00"))

	for _, d := range append([]string{""}, dirs...) {
		sec := dirSec[d]
		buf := append([]byte(nil), isoDirRecord(sec, isoSector, true, "\x00")...)
		buf = append(buf, isoDirRecord(dirSec[parentOf(d)], isoSector, true, "\x01")...)
		for _, sub := range dirs {
			if parentOf(sub) == d {
				buf = append(buf, isoDirRecord(dirSec[sub], isoSector, true, baseOf(sub))...)
			}
		}
		for _, p := range paths {
			if parentOf(p) != d {
				continue
			}
			buf = append(buf, isoDirRecord(fileSec[p], uint32(len(files[p])), false, baseOf(p))...)
		}
		copy(img[int(sec)*isoSector:], buf)
	}
	for _, p := range paths {
		copy(img[int(fileSec[p])*isoSector:], files[p])
	}
	return img
}

// ① 魔数门禁：只认 ELF64 + 受支持 e_machine；MZ/PE 与 ELF32 .c32 一律拒绝。
func TestISO_IsELF64Kernel(t *testing.T) {
	elf32c32 := append([]byte(nil), fakeELF64Kernel("elf32")...)
	elf32c32[4] = 1 // ELFCLASS32
	unsupported := append([]byte(nil), fakeELF64Kernel("other")...)
	unsupported[18], unsupported[19] = 0, 0 // e_machine 不在白名单
	cases := []struct {
		name string
		data []byte
		off  int64
		n    int64
		want bool
	}{
		{"ELF64 x86_64", fakeELF64Kernel("real"), 0, int64(len(fakeELF64Kernel("real"))), true},
		{"MZ PE bootloader", fakeMZKernel("bad"), 0, int64(len(fakeMZKernel("bad"))), false},
		{"ELF32 syslinux c32", elf32c32, 0, int64(len(elf32c32)), false},
		{"非白名单 e_machine", unsupported, 0, int64(len(unsupported)), false},
		{"短于 20 字节", []byte{0x7f, 'E', 'L', 'F'}, 0, 4, false},
		{"nil reader", nil, 0, 100, false},
		{"负偏移", fakeELF64Kernel("real"), -1, 100, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var r io.ReaderAt
			if tc.data != nil {
				r = bytes.NewReader(tc.data)
			}
			if got := isELF64Kernel(r, tc.off, tc.n); got != tc.want {
				t.Fatalf("isELF64Kernel = %v，期望 %v", got, tc.want)
			}
		})
	}
	// kernelRank 目录优先级 + 合法内核硬门槛。
	if !(kernelRank("IMAGES/PXEBOOT", "vmlinuz", true) >
		kernelRank("ISOLINUX", "vmlinuz", true) &&
		kernelRank("ISOLINUX", "vmlinuz", true) > kernelRank("", "vmlinuz", true)) {
		t.Fatal("kernelRank 目录优先级应为 images/pxeboot > isolinux > 根")
	}
	if kernelRank("", "vmlinuz", false) >= 0 {
		t.Fatal("非合法内核镜像的 rank 必须为负（淘汰）")
	}
}

// ①b isKernelImage 双标准：裸 ELF64 与 bzImage/EFI stub 都必须接受；
// 仅 MZ 开头但缺 PE / 缺 55AA / setup_version 过低的一律拒绝。
func TestISO_IsKernelImage(t *testing.T) {
	valid := fakeBzImageKernel(13) // 现场实测 setup_version=0x0D
	noPE := append([]byte(nil), valid...)
	copy(noPE[0x40:0x44], []byte{0, 0, 0, 0}) // 抹掉 PE\0\0
	noSig := append([]byte(nil), valid...)
	noSig[0x1FE], noSig[0x1FF] = 0, 0 // 抹掉 55 AA
	oldSetup := append([]byte(nil), valid...)
	oldSetup[0x206] = 0 // setup_version 过低
	badLFA := append([]byte(nil), valid...)
	binary.LittleEndian.PutUint32(badLFA[0x3C:0x40], 0x2000) // 超出 0x1000 合理范围

	cases := []struct {
		name string
		data []byte
		want bool
	}{
		{"裸 ELF64 内核", fakeELF64Kernel("real"), true},
		{"bzImage EFI stub", valid, true},
		{"bzImage setup_version=2", fakeBzImageKernel(2), false}, // 低于门槛 10
		{"MZ 缺 PE 头", noPE, false},
		{"MZ 缺 55AA 引导签名", noSig, false},
		{"MZ setup_version=0", oldSetup, false},
		{"MZ e_lfanew 超范围", badLFA, false},
		{"普通 MZ 引导器", fakeMZKernel("bootloader"), false},
		{"短报文", []byte{0x4d, 0x5a}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := isKernelImage(bytes.NewReader(tc.data), 0, int64(len(tc.data))); got != tc.want {
				t.Fatalf("isKernelImage = %v，期望 %v", got, tc.want)
			}
		})
	}
}

// ② 多候选：IMAGES/PXEBOOT 下是不合法的同名文件，ISOLINUX 下是真内核，
// 必须只落盘后者（即使前者所在目录优先级更高）。
func TestISO_PrefersELF64KernelByDirectory(t *testing.T) {
	mz := fakeMZKernel("IMAGES-PXEBOOT-BAD")
	elf := fakeELF64Kernel("ISOLINUX-REAL-KERNEL")
	xz := []byte{0xfd, '7', 'z', 'X', 'Z', 0x00, 0x00, 0x04} // initrd xz 魔数
	img := buildISOWithPaths(t, map[string][]byte{
		"IMAGES/PXEBOOT/VMLINUZ.;1": mz,
		"ISOLINUX/VMLINUZ.;1":       elf,
		"INITRD.;1":                 xz,
	})
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatal(err)
	}
	if len(vol.files) != 3 {
		t.Fatalf("应收集 3 个候选，得到 %d: %+v", len(vol.files), vol.files)
	}
	for _, f := range vol.files {
		if f.kind == "kernel" && f.dir == "" {
			t.Fatal("dir 未被记录，无法按目录优先级选择")
		}
	}
	arts, err := vol.ExtractKernel(filepath.Join(t.TempDir(), "iso"), defaultISOMaxBytes)
	if err != nil {
		t.Fatalf("存在 ELF64 内核时应提取成功: %v", err)
	}
	if len(arts) != 2 {
		t.Fatalf("两阶段应只落 1 kernel + 1 initrd，得到 %d: %+v", len(arts), arts)
	}
	var kernel Artifact
	for _, a := range arts {
		if a.Kind == "kernel" {
			kernel = a
		}
	}
	if kernel.SHA256 != sha256Bytes(elf) {
		t.Fatal("选中的内核应为 ISOLINUX 下的 ELF64，而不是 IMAGES/PXEBOOT 下的非内核文件")
	}
	got, err := os.ReadFile(kernel.Path)
	if err != nil || !bytes.Equal(got, elf) || bytes.Contains(got, []byte("IMAGES-PXEBOOT-BAD")) {
		t.Fatalf("落盘内核内容不符/仍为非内核候选: err=%v", err)
	}
}

// ②b 麒麟 V10 SP3 形态：IMAGES/PXEBOOT/VMLINUZ 是 bzImage/EFI stub（MZ+PE），
// 必须被识别为合法内核并成功落盘，绝不因「不是裸 ELF」而误杀为 T-81。
func TestISO_BzImageKernelAccepted(t *testing.T) {
	bz := fakeBzImageKernel(13) // 现场实测 setup_version=13
	xz := []byte{0xfd, '7', 'z', 'X', 'Z', 0x00, 0x00, 0x04}
	img := buildISOWithPaths(t, map[string][]byte{
		"IMAGES/PXEBOOT/VMLINUZ.;1": bz,
		"INITRD.;1":                 xz,
	})
	if !isKernelImage(bytes.NewReader(bz), 0, int64(len(bz))) {
		t.Fatal("测试前提失败：该 bzImage 应被识别为合法内核")
	}
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatal(err)
	}
	arts, err := vol.ExtractKernel(filepath.Join(t.TempDir(), "iso"), defaultISOMaxBytes)
	if err != nil {
		t.Fatalf("bzImage vmlinuz 不得误杀为 T-81: %v", err)
	}
	if len(arts) != 2 {
		t.Fatalf("应落 1 kernel + 1 initrd，得到 %d: %+v", len(arts), arts)
	}
	for _, a := range arts {
		if a.Kind != "kernel" {
			continue
		}
		if a.Name != "vmlinuz" || a.SHA256 != sha256Bytes(bz) || a.Size != int64(len(bz)) {
			t.Fatalf("bzImage 内核产物元数据不符: %+v", a)
		}
		got, err := os.ReadFile(a.Path)
		if err != nil || !bytes.Equal(got, bz) {
			t.Fatalf("bzImage 内核落盘内容不符: err=%v", err)
		}
		return
	}
	t.Fatal("未落盘 kernel")
}

// ③ 全部候选都不是合法内核镜像（仅普通 MZ 引导器）→ T-81，且不得落半成品。
func TestISO_AllMZKernelsRejectedAsKernelMissing(t *testing.T) {
	mz := fakeMZKernel("bad-media")
	img := buildISOWithPaths(t, map[string][]byte{
		"IMAGES/PXEBOOT/VMLINUZ.;1": mz,
		"ISOLINUX/VMLINUZ.;1":       append([]byte(nil), mz...), // 字节相同，现场实测
		"INITRD.;1":                 []byte{0xfd, '7', 'z', 'X', 'Z', 0x00},
	})
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatal(err)
	}
	outDir := filepath.Join(t.TempDir(), "iso")
	if _, err := vol.ExtractKernel(outDir, defaultISOMaxBytes); AsCode(err) != CodeKernelMissing {
		t.Fatalf("全 MZ vmlinuz 应归一 T-81，得到 %q (%v)", AsCode(err), err)
	}
	if entries, _ := os.ReadDir(outDir); len(entries) != 0 {
		t.Fatalf("T-81 不得落任何半成品: %v", entries)
	}
	// Service 层同样归一 T-81。
	s := NewService(nil, nil, nil, nil, DefaultConfig())
	res, err := s.ImportISO(ISOInput{Data: img})
	if AsCode(err) != CodeKernelMissing || res.OK || len(res.Artifacts) != 0 {
		t.Fatalf("ImportISO 全 MZ 应 T-81 且无产物: code=%q ok=%v n=%d", AsCode(err), res.OK, len(res.Artifacts))
	}
}

// ④ initrd 不做 ELF 校验：xz 魔数仍正常落盘（与 kernel 门禁解耦）。
func TestISO_InitrdXZMagicStillExtracted(t *testing.T) {
	elf := fakeELF64Kernel("REAL-KERNEL")
	xz := []byte{0xfd, '7', 'z', 'X', 'Z', 0x00, 0x00, 0x04, 0x01, 0x02, 0x03, 0x04}
	img := buildISOWithPaths(t, map[string][]byte{
		"IMAGES/PXEBOOT/VMLINUZ.;1": elf,
		"INITRD.;1":                 xz,
	})
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatal(err)
	}
	arts, err := vol.ExtractKernel(filepath.Join(t.TempDir(), "iso"), defaultISOMaxBytes)
	if err != nil || len(arts) != 2 {
		t.Fatalf("xz initrd 应正常提取: err=%v n=%d", err, len(arts))
	}
	for _, a := range arts {
		if a.Kind != "initrd" {
			continue
		}
		if a.SHA256 != sha256Bytes(xz) || a.Size != int64(len(xz)) {
			t.Fatalf("initrd 元数据不符: %+v", a)
		}
		got, err := os.ReadFile(a.Path)
		if err != nil || !bytes.Equal(got, xz) {
			t.Fatalf("initrd 落盘内容不符: err=%v", err)
		}
		return
	}
	t.Fatal("未提取 initrd")
}

// ---- Joliet 仓库解包：麒麟 V10 SP3「落盘名必须等于 repomd.xml href」命门 ----

// jolietDirRecord 构造 Joliet 目录记录：文件标识为 UCS-2 BE（type2 卷）。
func jolietDirRecord(extent, length uint32, isDir bool, name string) []byte {
	id := make([]byte, 0, len(name)*2)
	for _, r := range name {
		id = append(id, byte(r>>8), byte(r&0xFF))
	}
	L := 33 + len(id)
	if L%2 == 1 {
		L++
	}
	rec := make([]byte, L)
	rec[0] = byte(L)
	binary.LittleEndian.PutUint32(rec[2:6], extent)
	binary.BigEndian.PutUint32(rec[6:10], extent)
	binary.LittleEndian.PutUint32(rec[10:14], length)
	binary.BigEndian.PutUint32(rec[14:18], length)
	if isDir {
		rec[25] = 0x02
	}
	binary.LittleEndian.PutUint16(rec[28:30], 1)
	binary.LittleEndian.PutUint16(rec[30:32], 1)
	rec[32] = byte(len(id))
	copy(rec[33:], id)
	return rec
}

// jolietVolumeDescriptor 构造 type=typ 的卷描述符；root 是 ISO 目录记录格式。
func jolietVolumeDescriptor(typ byte, rootExtent, rootLen uint32) []byte {
	vd := make([]byte, isoSector)
	vd[0] = typ
	copy(vd[1:6], "CD001")
	vd[6] = 1
	binary.LittleEndian.PutUint32(vd[80:84], 64)
	binary.LittleEndian.PutUint16(vd[128:130], isoSector)
	binary.BigEndian.PutUint16(vd[130:132], isoSector)
	copy(vd[156:190], isoDirRecord(rootExtent, rootLen, true, "\x00"))
	return vd
}

// buildJolietISOWithRepo 构造同时含 type1 基础卷与 type2 Joliet 卷的合成镜像：
// sector16=PVD，17=启动记录(type0，验证扫描会跳过)，18=Joliet SVD，19=终止符；
// 基础卷根=20（只有点记录），Joliet 根=21，repodata=22，Packages=23，数据从24起。
func buildJolietISOWithRepo(t *testing.T, repodata, packages map[string][]byte, rootFiles ...map[string][]byte) []byte {
	t.Helper()
	var roots map[string][]byte
	if len(rootFiles) > 0 {
		roots = rootFiles[0]
	}
	sortedKeys := func(m map[string][]byte) []string {
		out := make([]string, 0, len(m))
		for k := range m {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	rd, pk := sortedKeys(repodata), sortedKeys(packages)
	rf := sortedKeys(roots)
	total := 24 + len(rd) + len(pk) + len(rf) + 2
	img := make([]byte, total*isoSector)

	copy(img[isoPVDOffset:], jolietVolumeDescriptor(1, 20, isoSector))
	copy(img[17*isoSector:], jolietVolumeDescriptor(0, 20, isoSector))
	copy(img[18*isoSector:], jolietVolumeDescriptor(2, 21, isoSector))
	copy(img[19*isoSector:], jolietVolumeDescriptor(255, 0, 0))

	baseRoot := append([]byte(nil), isoDirRecord(20, isoSector, true, "\x00")...)
	baseRoot = append(baseRoot, isoDirRecord(20, isoSector, true, "\x01")...)

	jroot := append([]byte(nil), isoDirRecord(21, isoSector, true, "\x00")...)
	jroot = append(jroot, isoDirRecord(21, isoSector, true, "\x01")...)
	jroot = append(jroot, jolietDirRecord(22, isoSector, true, "repodata")...)
	jroot = append(jroot, jolietDirRecord(23, isoSector, true, "Packages")...)

	dataSector := uint32(24)
	rdBuf := append([]byte(nil), isoDirRecord(22, isoSector, true, "\x00")...)
	rdBuf = append(rdBuf, isoDirRecord(22, isoSector, true, "\x01")...)
	for _, name := range rd {
		data := repodata[name]
		rdBuf = append(rdBuf, jolietDirRecord(dataSector, uint32(len(data)), false, name)...)
		copy(img[int(dataSector)*isoSector:], data)
		dataSector++
	}
	copy(img[22*isoSector:], rdBuf)

	pkBuf := append([]byte(nil), isoDirRecord(23, isoSector, true, "\x00")...)
	pkBuf = append(pkBuf, isoDirRecord(23, isoSector, true, "\x01")...)
	for _, name := range pk {
		data := packages[name]
		pkBuf = append(pkBuf, jolietDirRecord(dataSector, uint32(len(data)), false, name)...)
		copy(img[int(dataSector)*isoSector:], data)
		dataSector++
	}
	copy(img[23*isoSector:], pkBuf)

	// 根目录文件：基础卷用 8.3 ASCII 名（ExtractKernel 走 type1），Joliet 卷同名长名。
	for _, name := range rf {
		data := roots[name]
		baseRoot = append(baseRoot, isoDirRecord(dataSector, uint32(len(data)), false, name)...)
		jroot = append(jroot, jolietDirRecord(dataSector, uint32(len(data)), false, name)...)
		copy(img[int(dataSector)*isoSector:], data)
		dataSector++
	}
	copy(img[20*isoSector:], baseRoot)
	copy(img[21*isoSector:], jroot)
	return img
}

func TestISO_DecodeJolietName(t *testing.T) {
	// 偶数长度：UCS-2 BE 直接解；首字节 0x00 是 ASCII 高字节，绝不能当标记剥掉。
	raw := []byte{0x00, 'r', 0x00, 'e', 0x00, 'p', 0x00, 'o', 0x00, 'd', 0x00, 'a', 0x00, 't', 0x00, 'a'}
	if got, ok := decodeJolietName(raw); !ok || got != "repodata" {
		t.Fatalf("偶数长度 Joliet 名解码错误: %q/%v", got, ok)
	}
	// 奇数长度：首字节 0x00/0x01 是 ISO9660:1999 扩展标记，剥掉后再去 ASCII ;1。
	prefixed := append([]byte{0x01}, []byte{0x00, 'a', 0x00, 'b', 0x00, 'c'}...)
	prefixed = append(prefixed, []byte(";1")...) // 版本后缀是 ASCII 单字节
	if got, ok := decodeJolietName(prefixed); !ok || got != "abc" {
		t.Fatalf("奇数长前缀+ASCII 版本后缀解码错误: %q/%v", got, ok)
	}
	// ;1 也可能是整体 UCS-2 BE 写法。
	ucs2Ver := []byte{0x00, 'a', 0x00, ';', 0x00, '1'}
	if got, ok := decodeJolietName(ucs2Ver); !ok || got != "a" {
		t.Fatalf("UCS-2 版本后缀解码错误: %q/%v", got, ok)
	}
	// 点记录（单字节 0x00/0x01）与非法前缀必须拒绝。
	for _, bad := range [][]byte{{0x00}, {0x01}, {0x02, 0x00, 'a'}, {}} {
		if got, ok := decodeJolietName(bad); ok {
			t.Errorf("非法 Joliet 标识未被拒绝: %v -> %q", bad, got)
		}
	}
	// 安全文件名：大小写必须原样保留，拒绝 / \ .. 控制字符与空格。
	for _, good := range []string{"repomd.xml", "CUnit-2.1.3-23.ky10.x86_64.rpm", "abrt-2.13.0-11.ky10.x86_64.rpm"} {
		if got, ok := safeRepoName(good); !ok || got != good {
			t.Errorf("合法仓库名被拒或被改写: %q -> %q/%v", good, got, ok)
		}
	}
	for _, bad := range []string{"", ".", "..", "../evil", "a/b", "a\\b", "a..b", "a b", "a\x01b", "café"} {
		if got, ok := safeRepoName(bad); ok {
			t.Errorf("不安全仓库名未被拒绝: %q -> %q", bad, got)
		}
	}
}

// TestISO_JolietExtractRepoLongNames 是本次修复的核心回归：落盘名必须与
// repomd.xml 的 href 逐字节一致（含大写包名），不是 type1 的 8.3 大写截断名。
func TestISO_JolietExtractRepoLongNames(t *testing.T) {
	const primary = "bdcd1ea23e89ed843c9e0e820d2ab1b81898c5c99f29b1ee4ffe47a2f863f112-primary.xml.gz"
	repomd := []byte("<repomd>\n  <location href=\"repodata/" + primary + "\"/>\n</repomd>\n")
	primaryBody := []byte("FAKE-PRIMARY-XML-GZ")
	rpmUpper := []byte("FAKE-CUNIT-RPM")
	rpmLower := []byte("FAKE-ABRT-RPM")
	img := buildJolietISOWithRepo(t,
		map[string][]byte{
			"repomd.xml": repomd, primary: primaryBody,
			"../evil.xml": []byte("MUST-NEVER-LAND"), "bad\x01name.xml": []byte("BAD"),
		},
		map[string][]byte{
			"CUnit-2.1.3-23.ky10.x86_64.rpm": rpmUpper,
			"abrt-2.13.0-11.ky10.x86_64.rpm": rpmLower,
		},
	)
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatal(err)
	}
	if !vol.hasJoliet {
		t.Fatal("合成镜像应检出 Joliet(type2) 卷")
	}
	vol.outSHA12 = "a1b2c3d4e5f6"
	outDir := filepath.Join(t.TempDir(), "iso")
	arts, _, err := vol.extractInstallRepo(outDir, defaultISOMaxBytes)
	if err != nil {
		t.Fatalf("仓库解包失败: %v", err)
	}
	// 2 个 repodata + 2 个 RPM；../evil 与含控制字符的项被跳过。
	if len(arts) != 4 {
		t.Fatalf("应解包 4 个文件，得到 %d: %+v", len(arts), arts)
	}
	want := map[string]struct {
		body []byte
		kind string
	}{
		"repodata/repomd.xml":                     {repomd, "repodata"},
		"repodata/" + primary:                     {primaryBody, "repodata"},
		"Packages/CUnit-2.1.3-23.ky10.x86_64.rpm": {rpmUpper, "repo-package"},
		"Packages/abrt-2.13.0-11.ky10.x86_64.rpm": {rpmLower, "repo-package"},
	}
	for _, a := range arts {
		wc, ok := want[a.Name]
		if !ok {
			t.Errorf("解包出意外文件（可能混入 8.3 名/穿越名）: %q", a.Name)
			continue
		}
		if a.Kind != wc.kind || a.SHA256 != sha256Bytes(wc.body) || a.Size != int64(len(wc.body)) {
			t.Errorf("产物元数据不符 %q: %+v", a.Name, a)
		}
		got, rerr := os.ReadFile(a.Path)
		if rerr != nil || !bytes.Equal(got, wc.body) {
			t.Errorf("落盘内容不符 %q: err=%v", a.Path, rerr)
		}
		delete(want, a.Name)
	}
	if len(want) != 0 {
		t.Errorf("缺解包产物: %v", want)
	}
	// 命门断言：repomd.xml 的 href 名字必须与落盘文件名逐字节一致。
	href := "repodata/" + primary
	if !strings.Contains(string(repomd), "href=\""+href+"\"") {
		t.Fatal("fixture repomd.xml 缺预期 href")
	}
	if _, err := os.Stat(filepath.Join(outDir, "a1b2c3d4e5f6", href)); err != nil {
		t.Fatalf("repomd href %q 对应的落盘文件不存在（Anaconda 必 404）: %v", href, err)
	}
	// 不安全名绝不落盘。
	_ = filepath.WalkDir(outDir, func(p string, d os.DirEntry, err error) error {
		if err == nil && (strings.Contains(d.Name(), "evil") || strings.Contains(d.Name(), "bad")) {
			t.Errorf("不安全 Joliet 名被落盘: %s", p)
		}
		return nil
	})
}

// TestISO_JolietEntryLimitReportsTruncation 用可注入小上限验证截断信号：
// 生产上限提高后不再依赖「静默截断」，但撞上限时必须把 truncated=true 交给导入 Summary。
func TestISO_JolietEntryLimitReportsTruncation(t *testing.T) {
	packages := map[string][]byte{}
	for i := 0; i < 5; i++ {
		packages["pkg-"+string(rune('a'+i))+".rpm"] = []byte("x")
	}
	img := buildJolietISOWithRepo(t,
		map[string][]byte{"repomd.xml": []byte("<repomd/>")}, packages)
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatal(err)
	}
	entries, truncated := vol.jolietEntriesUnderLimit(3, "Packages")
	if len(entries) != 3 || !truncated {
		t.Fatalf("上限 3 时应返回 3 项且 truncated=true，实际 len=%d truncated=%v", len(entries), truncated)
	}
	entries, truncated = vol.jolietEntriesUnderLimit(5, "Packages")
	if len(entries) != 5 || truncated {
		t.Fatalf("上限 5 时应返回全部 5 项且不告截断，实际 len=%d truncated=%v", len(entries), truncated)
	}
}

// TestISO_RepoMaxEntriesCoversOpenEulerEverything 防止上限被悄悄改回 8192：
// 本机 openEuler everything DVD 有 15,710 / 17,052 / 18,688 个 RPM，加 repodata 已超 18k。
func TestISO_RepoMaxEntriesCoversOpenEulerEverything(t *testing.T) {
	if isoRepoMaxEntries < 20000 {
		t.Fatalf("isoRepoMaxEntries=%d 不足以覆盖 openEuler everything（实测 18,699 项），会被静默截断", isoRepoMaxEntries)
	}
}

// TestISO_DecompressRepoXMLZstd 覆盖 openEuler 24.03 的 primary.xml.zst：
// 旧实现只认 gzip，zstd 会直接解压失败，超 Joliet 64 字符的 RPM 名无法还原。
func TestISO_DecompressRepoXMLZstd(t *testing.T) {
	var buf bytes.Buffer
	zw, err := zstd.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := zw.Write([]byte(`<metadata><location href="Packages/openEuler-long-name.rpm"/></metadata>`)); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := decompressRepoXML(bytes.NewReader(buf.Bytes()), "abc123-primary.xml.zst")
	if err != nil || !strings.Contains(string(got), "openEuler-long-name.rpm") {
		t.Fatalf("zstd primary 解压失败: err=%v body=%q", err, got)
	}

	// gzip 路径不能被 zstd 分支破坏：同一 helper 继续解 .gz。
	var gzBuf bytes.Buffer
	gw := gzip.NewWriter(&gzBuf)
	if _, err := gw.Write([]byte("<metadata>gzip-ok</metadata>")); err != nil {
		t.Fatal(err)
	}
	if err := gw.Close(); err != nil {
		t.Fatal(err)
	}
	got, err = decompressRepoXML(bytes.NewReader(gzBuf.Bytes()), "abc123-primary.xml.gz")
	if err != nil || !strings.Contains(string(got), "gzip-ok") {
		t.Fatalf("gzip primary 解压回归失败: err=%v body=%q", err, got)
	}
}

// TestISO_NoJolietSkipsRepoGracefully：Debian/Ubuntu 等无 Joliet 卷的 ISO
// 跳过仓库解包、返回空集合，不影响内核提取与导入。
func TestISO_NoJolietSkipsRepoGracefully(t *testing.T) {
	img := buildSyntheticISO(t, map[string][]byte{
		"VMLINUZ.;1": fakeELF64Kernel("K"), "INITRD.;1": []byte("I"),
	}, false)
	vol, err := ParseISO9660(bytes.NewReader(img), int64(len(img)))
	if err != nil {
		t.Fatal(err)
	}
	if vol.hasJoliet {
		t.Fatal("基础卷合成镜像不应检出 Joliet 卷")
	}
	vol.outSHA12 = "a1b2c3d4e5f6"
	arts, _, err := vol.extractInstallRepo(filepath.Join(t.TempDir(), "iso"), defaultISOMaxBytes)
	if err != nil || len(arts) != 0 {
		t.Fatalf("无 Joliet 应优雅降级为空集合: err=%v arts=%+v", err, arts)
	}
}

// TestISO_RealKylinJolietRepoNames 是有真实介质时的高价回归（默认跳过）。
// 设置 PXE_REAL_ISO=<麒麟 ISO 路径> 后运行：只读卷描述符/目录记录与 repomd.xml，
// 不写盘、不落 3.6GB，验证每个 repomd href 名字都能在 Joliet repodata 中找到。
func TestISO_RealKylinJolietRepoNames(t *testing.T) {
	p := os.Getenv("PXE_REAL_ISO")
	if p == "" {
		t.Skip("设置 PXE_REAL_ISO=<麒麟 ISO 路径> 后启用真实介质校验")
	}
	f, err := os.Open(p)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	vol, err := ParseISO9660(f, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	if !vol.hasJoliet {
		t.Fatal("真实麒麟 ISO 应检出 Joliet 卷")
	}
	entries, _ := vol.jolietRepoEntries()
	repodata := make(map[string]*repoEntry)
	var repomd *repoEntry
	upperPkg := 0
	for i := range entries {
		e := &entries[i]
		if e.kind == "repodata" {
			repodata[e.name] = e
			if e.name == "repomd.xml" {
				repomd = e
			}
		}
		if e.kind == "repo-package" && e.name[0] >= 'A' && e.name[0] <= 'Z' {
			upperPkg++
		}
	}
	if repomd == nil || len(repodata) == 0 {
		t.Fatalf("Joliet repodata 解析失败: n=%d", len(repodata))
	}
	buf := make([]byte, repomd.length)
	if _, err := io.ReadFull(io.NewSectionReader(vol.r, int64(repomd.extent)*vol.blockSize, int64(repomd.length)), buf); err != nil {
		t.Fatal(err)
	}
	const marker = `href="repodata/`
	rest := string(buf)
	checked := 0
	for {
		i := strings.Index(rest, marker)
		if i < 0 {
			break
		}
		rest = rest[i+len(marker):]
		j := strings.IndexByte(rest, '"')
		if j < 0 {
			break
		}
		name := rest[:j]
		checked++
		if _, ok := repodata[name]; !ok {
			t.Errorf("repomd href %q 无对应 Joliet 落盘名（Anaconda 必 404）", name)
		}
		rest = rest[j+1:]
	}
	if checked == 0 {
		t.Fatal("repomd.xml 未解析出任何 href")
	}
	if upperPkg == 0 {
		t.Fatal("Packages 应存在大写开头包名（证明不能 ToLower）")
	}
	t.Logf("真实 ISO 校验通过: repodata=%d href=%d 大写包名=%d", len(repodata), checked, upperPkg)
}

// TestISO_ImportISOJolietRepoEndToEnd 覆盖 Service 全链路：ImportISO 提取内核 +
// 解包 Joliet 仓库 → 批量登记清单 → ISOList 隐藏仓库项 → HTTP 可分发 →
// 删除整盘 ISO 时按 iso/<sha12>/ 前缀清理仓库文件与清单项。
func TestISO_ImportISOJolietRepoEndToEnd(t *testing.T) {
	const primary = "bdcd1ea23e89ed843c9e0e820d2ab1b81898c5c99f29b1ee4ffe47a2f863f112-primary.xml.gz"
	repomd := []byte("<repomd>\n  <location href=\"repodata/" + primary + "\"/>\n</repomd>\n")
	const rpmName = "CUnit-2.1.3-23.ky10.x86_64.rpm"
	img := buildJolietISOWithRepo(t,
		map[string][]byte{"repomd.xml": repomd, primary: []byte("PRIMARY-BODY")},
		map[string][]byte{rpmName: []byte("CUNIT-RPM-BODY")},
		map[string][]byte{
			"VMLINUZ.;1": fakeELF64Kernel("JOLIET-IMPORT-KERNEL"),
			"INITRD.;1":  []byte("JOLIET-IMPORT-INITRD"),
		},
	)
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	m := &Manifest{Version: 1, dir: dir}
	s.SetManifestForTest(m)

	res, err := s.ImportISO(ISOInput{Data: img, Name: "kylin.iso"})
	if err != nil || !res.OK {
		t.Fatalf("ImportISO 失败: err=%v res=%+v", err, res)
	}
	// ImportResult.Artifacts 只含内核提取产物，不把 2921 个 RPM 塞进 UI。
	if len(res.Artifacts) != 2 {
		t.Fatalf("ImportResult 应只含 kernel/initrd: %+v", res.Artifacts)
	}
	var isoRel, sha12 string
	for _, it := range m.Items {
		if it.Kind == "iso-image" {
			isoRel = it.Name
			sha12, _ = isoSHA12FromName(it.Name)
			break
		}
	}
	if sha12 == "" {
		t.Fatalf("清单缺 iso-image: %+v", m.Items)
	}
	// 清单：iso-image + kernel + initrd + 2 repodata + 1 RPM = 6。
	if len(m.Items) != 6 {
		t.Fatalf("清单应有 6 项，得到 %d: %+v", len(m.Items), m.Items)
	}
	for _, tc := range []struct{ name, kind string }{
		{"iso/" + sha12 + "/repodata/repomd.xml", "repodata"},
		{"iso/" + sha12 + "/repodata/" + primary, "repodata"},
		{"iso/" + sha12 + "/Packages/" + rpmName, "repo-package"},
	} {
		it, ok := m.Lookup(tc.name)
		if !ok || it.Kind != tc.kind || len(it.ExpectedSHA256) != 64 {
			t.Errorf("仓库项未按 Joliet 长名登记 %q: ok=%v item=%+v", tc.name, ok, it)
			continue
		}
		if code, body := httpGetBody(t, s, "/"+tc.name); code != http.StatusOK ||
			body != string(mustReadFile(t, dir, tc.name)) {
			t.Errorf("/%s 应 HTTP 200 且正文与落盘一致: code=%d", tc.name, code)
		}
	}
	// ISOList 仍只展示 5 类，仓库项不进 UI。
	list, err := s.ISOList()
	if err != nil || len(list) != 3 {
		t.Fatalf("ISOList 应只显示 kernel/initrd/iso-image: err=%v n=%d items=%+v", err, len(list), list)
	}
	for _, e := range list {
		if e.Kind == "repodata" || e.Kind == "repo-package" {
			t.Errorf("仓库项不应出现在 ISOList: %+v", e)
		}
	}
	// 删除整盘 ISO → 仓库文件 / 清单项按前缀一并清理。
	if err := s.DeleteISOResource(isoRel); err != nil {
		t.Fatalf("删除 iso-image 失败: %v", err)
	}
	if len(m.Items) != 0 {
		t.Fatalf("删除后清单应为空，残留: %+v", m.Items)
	}
	repoDir := filepath.Join(dir, sha12, "repodata")
	if entries, rerr := os.ReadDir(repoDir); rerr == nil && len(entries) != 0 {
		t.Fatalf("删除后 repodata 应被清理: %v", entries)
	}
}
