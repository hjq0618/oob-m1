package pxe

import (
	"path/filepath"
	"strings"
	"testing"
)

// withFakeCatalog 替换 catalogCoversFileFn，按「cat 文件名 → 覆盖的 INF 名集合」构造判定结果。
// known=false 模拟平台不支持 / cat 无法解析。
func withFakeCatalog(t *testing.T, cover map[string][]string, known bool) {
	t.Helper()
	old := catalogCoversFileFn
	catalogCoversFileFn = func(catPath, targetPath string) (bool, bool) {
		if !known {
			return false, false
		}
		cat := filepath.Base(catPath)
		inf := filepath.Base(targetPath)
		for _, name := range cover[cat] {
			if strings.EqualFold(name, inf) {
				return true, true
			}
		}
		return false, true
	}
	t.Cleanup(func() { catalogCoversFileFn = old })
}

// TestCatalogCoverage_Cases 覆盖 catalogCoverage 的四种组合。
func TestCatalogCoverage_Cases(t *testing.T) {
	dir := t.TempDir()
	cats := []string{"a.cat", "b.cat"}
	infs := []string{"x.inf", "y.inf"}

	cases := []struct {
		name        string
		cover       map[string][]string
		known       bool
		wantUncover []string
		wantDet     bool
	}{
		{"全部覆盖", map[string][]string{"a.cat": {"x.inf", "y.inf"}}, true, nil, true},
		{"分散覆盖", map[string][]string{"a.cat": {"x.inf"}, "b.cat": {"y.inf"}}, true, nil, true},
		{"部分未覆盖", map[string][]string{"a.cat": {"x.inf"}}, true, []string{"y.inf"}, true},
		{"全不覆盖", map[string][]string{"a.cat": {"z.inf"}}, true, []string{"x.inf", "y.inf"}, true},
		{"无法判定则降级", nil, false, nil, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			withFakeCatalog(t, c.cover, c.known)
			got, det := catalogCoverage(dir, cats, infs)
			if det != c.wantDet {
				t.Fatalf("determined=%v 期望 %v", det, c.wantDet)
			}
			if len(got) != len(c.wantUncover) {
				t.Fatalf("uncovered=%v 期望 %v", got, c.wantUncover)
			}
			for i := range got {
				if got[i] != c.wantUncover[i] {
					t.Fatalf("uncovered=%v 期望 %v", got, c.wantUncover)
				}
			}
		})
	}
}

// TestDriverPackages_CatNotCoveringINFIsBlocked 守护「有 .cat 但不覆盖本包 INF」的阻断口径。
func TestDriverPackages_CatNotCoveringINFIsBlocked(t *testing.T) {
	withFakeCatalog(t, map[string][]string{"i40eb68.cat": {"other.inf"}}, true)

	s, assetDir := newDriverTestService(t)
	writeDriverPkg(t, assetDir, "intel-i40e-wrongcat", sampleDriverFiles(testINFIntel))

	pkgs, err := s.DriverPackages(17763, "amd64", "Windows Server 2019 SERVERSTANDARDCORE")
	if err != nil {
		t.Fatalf("扫描驱动库失败：%v", err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("应有 1 个包，实得 %d", len(pkgs))
	}
	p := pkgs[0]
	if p.Valid {
		t.Fatalf(".cat 未覆盖 INF 时不该判 Valid，problems=%v", p.Problems)
	}
	detail := strings.Join(p.Problems, "；")
	if !strings.Contains(detail, "未覆盖") || !strings.Contains(detail, "0xE000022F") {
		t.Fatalf("problems 应点名未覆盖与 0xE000022F，实得 %q", detail)
	}
}

// TestCollectWinPEDrivers_SkipsCatNotCoveringINF 守护注入侧同口径。
func TestCollectWinPEDrivers_SkipsCatNotCoveringINF(t *testing.T) {
	withFakeCatalog(t, map[string][]string{"i40eb68.cat": {"other.inf"}}, true)

	asset := t.TempDir()
	pkg := filepath.Join(asset, winPEDriverRelDir, "intel-i40e")
	inf := "[Version]\r\n[SourceDisksFiles]\r\ni40eb68.sys = 1\r\n[Strings]\r\n"
	writeFile(t, filepath.Join(pkg, "i40eb68.inf"), []byte(inf))
	writeFile(t, filepath.Join(pkg, "i40eb68.sys"), []byte("sys"))
	writeFile(t, filepath.Join(pkg, "i40eb68.cat"), []byte("cat"))

	set, err := collectWinPEDrivers(asset)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if len(set.Files) != 0 || len(set.INFs) != 0 {
		t.Fatalf(".cat 未覆盖时不该注入，files=%v infs=%v", set.Files, set.INFs)
	}
	if len(set.Warnings) != 1 || !strings.Contains(set.Warnings[0], "未覆盖") {
		t.Fatalf("应有一条点名未覆盖的告警，得到 %v", set.Warnings)
	}
}
