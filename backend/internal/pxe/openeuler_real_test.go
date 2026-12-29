package pxe

// openeuler_real_test.go —— 真实 openEuler everything DVD 的只读仓库扫描回归。
// 默认跳过；设置 OOB_EULER_ISO 指向本机 ISO 后运行：
//
//	$env:OOB_EULER_ISO='E:\镜像\Linux\openEuler\...iso'
//	go test ./internal/pxe -run TestRealOpenEulerRepoScan -v
//
// 只读目录记录与 repomd/primary 元数据，不落盘、不复制 RPM，用于验证：
//   - 仓库条目数是否越过旧 8,192 上限（P0）；
//   - 24.03 的 primary.xml.zst 能否解出超过 Joliet 64 字符的真实 RPM 名（P1）。

import (
	"os"
	"strings"
	"testing"
)

func TestRealOpenEulerRepoScan(t *testing.T) {
	isoPath := strings.TrimSpace(os.Getenv("OOB_EULER_ISO"))
	if isoPath == "" {
		t.Skip("未设置 OOB_EULER_ISO，跳过真实 openEuler 介质扫描")
	}
	f, err := os.Open(isoPath)
	if err != nil {
		t.Fatalf("打开 ISO 失败: %v", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		t.Fatalf("读取 ISO 大小失败: %v", err)
	}
	vol, err := ParseISO9660(f, st.Size())
	if err != nil {
		t.Fatalf("解析 ISO9660 失败: %v", err)
	}
	if !vol.hasJoliet {
		t.Fatalf("openEuler DVD 应带 Joliet 卷: %s", isoPath)
	}
	entries, truncated := vol.jolietRepoEntries()
	if truncated {
		t.Fatalf("仓库条目被 %d 上限截断: entries=%d", isoRepoMaxEntries, len(entries))
	}
	pkgs, repodata := 0, 0
	for i := range entries {
		switch entries[i].kind {
		case "repo-package":
			pkgs++
		case "repodata":
			repodata++
		}
	}
	if pkgs < 15000 {
		t.Fatalf("RPM 条目数异常偏低: pkgs=%d repodata=%d（可能仍被旧上限截断）", pkgs, repodata)
	}
	reals := vol.repomdPrimaryRealNames(entries)
	over64 := 0
	for _, n := range reals {
		if len(n) > 64 {
			over64++
		}
	}
	t.Logf("真实介质扫描: %s | RPM=%d repodata=%d primary真实包名=%d 超64字符=%d",
		isoPath, pkgs, repodata, len(reals), over64)
	if strings.Contains(strings.ToLower(isoPath), "24.03") && over64 == 0 {
		t.Fatalf("openEuler 24.03 应能通过 zstd primary 解出超过 64 字符的 RPM 名，实际 0 个")
	}
}

// TestRealOpenEulerImport 走完整 Service.ImportISO 链路（会复制 ISO 并解包全部 RPM，
// 体积大、耗时长，默认跳过）。设置：
//
//	$env:OOB_EULER_IMPORT_ISO='...20.03...iso'
//	$env:OOB_EULER_IMPORT_ASSET='D:\test\e2e-openeuler\import20'
//
// 验证 os_key 全量为 openeuler、仓库未被截断、RPM 条目数与真实介质一致。
func TestRealOpenEulerImport(t *testing.T) {
	isoPath := strings.TrimSpace(os.Getenv("OOB_EULER_IMPORT_ISO"))
	assetDir := strings.TrimSpace(os.Getenv("OOB_EULER_IMPORT_ASSET"))
	if isoPath == "" || assetDir == "" {
		t.Skip("未设置 OOB_EULER_IMPORT_ISO / OOB_EULER_IMPORT_ASSET，跳过完整导入")
	}
	if err := os.MkdirAll(assetDir, 0o755); err != nil {
		t.Fatalf("创建资源目录失败: %v", err)
	}
	cfg := DefaultConfig()
	cfg.AssetDir = assetDir
	cfg.ISOMaxBytes = 64 << 30
	s := NewService(nil, nil, nil, nil, cfg)
	m := &Manifest{Version: 1, dir: assetDir}
	s.SetManifestForTest(m)

	res, err := s.ImportISO(ISOInput{Path: isoPath, Name: filepathBase(isoPath)})
	if err != nil || !res.OK {
		t.Fatalf("完整导入失败: err=%v res=%+v", err, res)
	}
	pkgs, osKeys := 0, map[string]int{}
	for _, it := range m.Items {
		if it.Kind == "repo-package" {
			pkgs++
		}
		osKeys[it.OSKey]++
	}
	if pkgs < 15000 {
		t.Fatalf("导入后 RPM 条目异常偏低: pkgs=%d（可能被仓库上限截断）", pkgs)
	}
	for k, n := range osKeys {
		if k != "openeuler" {
			t.Fatalf("导入产物 os_key=%q 出现 %d 项，应全为 openeuler", k, n)
		}
	}
	t.Logf("完整导入通过: RPM=%d os_key=%v summary=%s", pkgs, osKeys, res.Summary)
}

// filepathBase 只取展示名，避免把 Windows 盘符拼进资源路径。
func filepathBase(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	if i := strings.LastIndex(p, "/"); i >= 0 {
		return p[i+1:]
	}
	return p
}
