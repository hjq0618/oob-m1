package pxe

import (
	"os"
	"testing"
)

// TestISO_RealRHEL6Legacy 用真实 RHEL6 世代 ISO（Oracle Linux 6.10）校验：
//  1. 传统 bzImage（HdrS + 55AA，无 MZ/PE）能被识别为 kernel 且不是负分；
//  2. 根 repodata 无 repomd.xml 时按 .treeinfo variant repository 回退，
//     并能在回退目录里找到 repomd.xml。
//
// 默认跳过；设置 PXE_REAL_ISO=<OL6 ISO 路径> 启用。
func TestISO_RealRHEL6Legacy(t *testing.T) {
	p := os.Getenv("PXE_REAL_ISO")
	if p == "" {
		t.Skip("设置 PXE_REAL_ISO=<RHEL6 世代 ISO 路径> 后启用")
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
	for _, e := range vol.variantRepoPaths() {
		t.Logf("variant repository = %v", e)
	}
	entries, _ := vol.jolietRepoEntries()
	repomd := 0
	pkgs := 0
	for i := range entries {
		if entries[i].kind == "repodata" && entries[i].name == "repomd.xml" {
			repomd++
		}
		if entries[i].kind == "repo-package" {
			pkgs++
		}
	}
	t.Logf("joliet repo entries=%d repomd=%d packages=%d", len(entries), repomd, pkgs)
	if repomd == 0 {
		t.Fatal("repomd.xml 未定位（根 repodata 与 variant 回退都失败）")
	}
	aux := vol.auxRepoDirs()
	t.Logf("aux repos=%v", aux)
	found := false
	for _, d := range aux {
		if d == "UEK4" {
			found = true
		}
	}
	if !found {
		t.Error("UEK4 附加仓库未被识别（anaconda 会报 Cannot retrieve repomd.xml for anaconda-UEK4）")
	}
	if found {
		meta := vol.jolietEntriesUnder("UEK4", "repodata")
		hasRepomd := false
		for i := range meta {
			if meta[i].name == "repomd.xml" {
				hasRepomd = true
			}
		}
		if !hasRepomd {
			t.Error("UEK4/repodata 缺 repomd.xml")
		}
		if names := vol.repomdPrimaryHrefNames(meta); len(names) != 10 {
			t.Errorf("UEK4 primary href 应为 10 个，实得 %d", len(names))
		}
	}
	for _, fi := range vol.files {
		if fi.kind != "kernel" {
			continue
		}
		ok := isKernelImage(vol.r, int64(fi.extent)*vol.blockSize, int64(fi.length))
		t.Logf("kernel candidate dir=%q name=%q ok=%v rank=%d", fi.dir, fi.name, ok, kernelRank(fi.dir, fi.name, ok))
		if !ok {
			t.Errorf("%s/%s 未被识别为合法内核", fi.dir, fi.name)
		}
	}
	arts, err := vol.ExtractKernel(t.TempDir(), 0)
	if err != nil {
		t.Fatalf("ExtractKernel 失败: %v", err)
	}
	for _, a := range arts {
		t.Logf("artifact %s kind=%s size=%d", a.Name, a.Kind, a.Size)
	}
}
