package pxe

import (
	"os"
	"strings"
	"testing"
)

// TestInstallTreeFilesRealISO 用真实 openSUSE Leap 15.6 DVD 校验整树枚举与
// repodata 长名还原。默认跳过（需 4.6GB 介质），显式设 PXE_SUSE_ISO 才跑：
//
//	PXE_SUSE_ISO=E:\镜像\openSUSE-Leap-15.6-DVD-x86_64-Build710.3-Media.iso go test -run TestInstallTreeFilesRealISO
func TestExtractInstallTreeRealISO(t *testing.T) {
	isoPath := os.Getenv("PXE_SUSE_EXTRACT_ISO")
	if isoPath == "" {
		t.Skip("set PXE_SUSE_EXTRACT_ISO to run real extraction")
	}
	f, err := os.Open(isoPath)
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
		t.Fatalf("parse: %v", err)
	}
	vol.outSHA12 = "susextract01"
	out := t.TempDir()
	arts, err := vol.extractInstallTree(out, defaultISOMaxBytes)
	if err != nil {
		t.Fatalf("extract: %v", err)
	}
	if len(arts) < 2000 {
		t.Fatalf("落盘产物过少: %d", len(arts))
	}
	// repodata 长名必须按 repomd 还原：落盘的 primary 应是 143 字符真实名。
	var primary string
	for _, a := range arts {
		if a.Kind == "repodata" && strings.HasSuffix(a.Name, "-primary.xml.gz") {
			primary = a.Name
		}
	}
	if primary == "" || !strings.Contains(primary, "/") {
		t.Fatalf("repodata primary 未落盘或未还原: %q", primary)
	}
	if len(strings.TrimPrefix(primary, "repodata/")) != 143 {
		t.Fatalf("primary 名长度异常（应为 143 真实名）: %d %q", len(primary), primary)
	}
	if st, err := os.Stat(arts[0].Path); err != nil || st.Size() == 0 {
		t.Fatalf("首项落盘校验失败: %v", err)
	}
	for _, want := range []string{"media.1/products", "boot/x86_64/loader/linux", "repodata/repomd.xml"} {
		found := false
		for _, a := range arts {
			if strings.EqualFold(a.Name, want) {
				if _, err := os.Stat(a.Path); err != nil {
					t.Fatalf("%s 清单有但盘上没有: %v", want, err)
				}
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("安装树缺 %s", want)
		}
	}
}

func TestInstallTreeFilesRealISO(t *testing.T) {
	isoPath := os.Getenv("PXE_SUSE_ISO")
	if isoPath == "" {
		t.Skip("set PXE_SUSE_ISO to run real-media check")
	}
	f, err := os.Open(isoPath)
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
		t.Fatalf("parse: %v", err)
	}
	if !vol.hasInstallTree() {
		t.Fatal("openSUSE 介质未被识别为安装树（x86_64 + media.1 缺失）")
	}
	files := vol.installTreeFiles()
	if len(files) < 2000 {
		t.Fatalf("安装树文件过少: %d", len(files))
	}
	has := func(rel string) bool {
		for _, x := range files {
			if strings.EqualFold(x.rel, rel) {
				return true
			}
		}
		return false
	}
	for _, want := range []string{
		"media.1/products",
		"repodata/repomd.xml",
		"boot/x86_64/loader/linux",
		"boot/x86_64/loader/initrd",
	} {
		if !has(want) {
			t.Fatalf("安装树缺少 %s（共 %d 文件）", want, len(files))
		}
	}
	entries := make([]repoEntry, 0, len(files))
	for _, x := range files {
		entries = append(entries, repoEntry{name: path_Base(x.rel), kind: treeEntryKind(x.rel), extent: x.extent, length: x.length})
	}
	realRepodata := vol.repomdRepodataRealNames(entries)
	if len(realRepodata) == 0 {
		t.Fatal("repomd 未解出真实文件名")
	}
	shortRepodata := repoShortNames(entries, "repodata")
	fixed := matchTruncatedPackageNames(shortRepodata, realRepodata)
	// repomd 只声明部分元数据（SUSE 的 susedata.* 不列在内），所以不能要求
	// 全量命中；但凡是撞上 Joliet 上限、被截断的名字（长度 ≥100），必须还原。
	for _, s := range shortRepodata {
		if len(s) >= 100 && fixed[strings.ToLower(s)] == "" {
			t.Fatalf("repodata 截断名未还原: len=%d %q", len(s), s)
		}
	}
	pkgShort := repoShortNames(entries, "repo-package")
	if len(pkgShort) < 2000 {
		t.Fatalf("安装树包数量过少: %d", len(pkgShort))
	}
	pkgReal := vol.repomdPrimaryRealNames(entries)
	if len(pkgReal) == 0 {
		t.Fatal("primary 未解出包清单")
	}
	pkgFixed := matchTruncatedPackageNames(pkgShort, pkgReal)
	exactSet := make(map[string]bool, len(pkgReal))
	for _, r := range pkgReal {
		exactSet[strings.ToLower(r)] = true
	}
	for _, s := range pkgShort {
		if exactSet[strings.ToLower(s)] {
			continue
		}
		// 只对 RPM 要求还原；x86_64/ 下还有 SLSA provenance 等长名附属文件，
		// repomd/primary 不声明它们，截断不影响安装（YaST 不按名请求）。
		if !strings.HasSuffix(strings.ToLower(s), ".rpm") {
			continue
		}
		if pkgFixed[strings.ToLower(s)] == "" {
			t.Fatalf("包名截断但未还原: %q", s)
		}
	}
}
