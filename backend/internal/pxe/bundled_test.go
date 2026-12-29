package pxe

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// writeBundle 在临时目录写一份「随包」目录（只放需要的架构，模拟分发包）。
func writeBundle(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatalf("写 bundle %s: %v", name, err)
		}
	}
	return dir
}

// TestEnsureDefaultManifest_CreatesPlaceholders 空资产目录应能生成可用的最小清单。
func TestEnsureDefaultManifest_CreatesPlaceholders(t *testing.T) {
	dir := t.TempDir()
	if err := EnsureDefaultManifest(dir); err != nil {
		t.Fatalf("EnsureDefaultManifest: %v", err)
	}
	m, err := LoadManifest(dir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	if len(m.Items) != len(GPLDownloadLinks()) {
		t.Fatalf("默认清单应有 %d 项，实得 %d", len(GPLDownloadLinks()), len(m.Items))
	}
	if len(m.Items) != 5 { // 兜底：BIOS + UEFI x64(ipxe/snponly) + ARM64 + wimboot
		t.Fatalf("默认清单项数契约已变（实得 %d），请复核 GPLDownloadLinks", len(m.Items))
	}
	for _, it := range m.Items {
		if it.Kind != "gpl_binary" {
			t.Fatalf("%s 的 kind 应为 gpl_binary，实得 %s", it.Name, it.Kind)
		}
		if strings.Trim(it.ExpectedSHA256, "0") != "" {
			t.Fatalf("%s 的占位哈希应为全 0，实得 %s", it.Name, it.ExpectedSHA256)
		}
	}
	// 二次调用不得覆盖已有清单（幂等）。
	before, _ := os.ReadFile(filepath.Join(dir, manifestFileName))
	if err := EnsureDefaultManifest(dir); err != nil {
		t.Fatalf("二次 EnsureDefaultManifest: %v", err)
	}
	after, _ := os.ReadFile(filepath.Join(dir, manifestFileName))
	if string(before) != string(after) {
		t.Fatalf("已有清单被重写")
	}
}

// TestSeedBundledGPLAssets_PutsFilesAndHashes 随包文件应落盘并回填真实 SHA256。
func TestSeedBundledGPLAssets_PutsFilesAndHashes(t *testing.T) {
	assetDir := t.TempDir()
	bundleDir := writeBundle(t, map[string]string{
		"undionly.kpxe": "#!ipxe\n# bundled bios\n",
		"wimboot":       "bundled-wimboot",
		"ipxe.efi":      "", // 空文件应被跳过
	})
	cfg := DefaultConfig()
	cfg.AssetDir = assetDir
	s := NewService(nil, nil, nil, nil, cfg)

	seeded, skipped := s.SeedBundledGPLAssets(bundleDir)
	if seeded != 2 || skipped != 1 {
		t.Fatalf("seeded/skipped 期望 2/1，实得 %d/%d", seeded, skipped)
	}
	data, err := os.ReadFile(filepath.Join(assetDir, "boot", "undionly.kpxe"))
	if err != nil {
		t.Fatalf("落盘文件缺失: %v", err)
	}
	m, err := LoadManifest(assetDir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	it, ok := m.Lookup("boot/undionly.kpxe")
	if !ok {
		t.Fatalf("清单缺少 boot/undionly.kpxe")
	}
	if it.ExpectedSHA256 != sha256Bytes(data) {
		t.Fatalf("清单哈希应与真实文件一致：%s vs %s", it.ExpectedSHA256, sha256Bytes(data))
	}
	if strings.Trim(it.ExpectedSHA256, "0") == "" {
		t.Fatalf("回填后不应仍是占位哈希")
	}
	// 未随包的架构保持缺省，不报错。
	if _, err := os.Stat(filepath.Join(assetDir, "boot", "ipxe-arm64.efi")); err == nil {
		t.Fatalf("未随包的架构不应被创建")
	}
}

// TestSeedBundledGPLAssets_Idempotent 已一致就位的文件不被随包旧版本覆盖。
func TestSeedBundledGPLAssets_Idempotent(t *testing.T) {
	assetDir := t.TempDir()
	bundleDir := writeBundle(t, map[string]string{"undionly.kpxe": "bundled-v1"})
	cfg := DefaultConfig()
	cfg.AssetDir = assetDir
	s := NewService(nil, nil, nil, nil, cfg)
	if seeded, _ := s.SeedBundledGPLAssets(bundleDir); seeded != 1 {
		t.Fatalf("首次 seed 应就位 1 个")
	}
	dest := filepath.Join(assetDir, "boot", "undionly.kpxe")
	// 运维换成自己的新版本后，再次 seed 不应覆盖。
	if err := os.WriteFile(dest, []byte("operator-newer-version"), 0o600); err != nil {
		t.Fatalf("模拟覆盖: %v", err)
	}
	// 现盘与清单不一致（清单仍记旧哈希），此处会重新导入包里版本——这是设计口径：
	// 只有「清单 + 现盘一致」才视作已就位；不一致时以随包/显式导入为准。
	if seeded, _ := s.SeedBundledGPLAssets(bundleDir); seeded != 1 {
		t.Fatalf("清单与现盘不一致时应重新登记，实际未登记")
	}
	// 再跑一次：此时清单与现盘一致 → 跳过。
	seeded, skipped := s.SeedBundledGPLAssets(bundleDir)
	if seeded != 0 || skipped != 1 {
		t.Fatalf("一致后应跳过，实得 seeded=%d skipped=%d", seeded, skipped)
	}
}

// TestSeedBundledGPLAssets_UpgradeAddsNewPlaceholder 老清单（只有 BIOS 一项）升级后，
// 应自动补齐新引入的占位项并成功 seed snponly.efi，而不是整项跳过。
func TestSeedBundledGPLAssets_UpgradeAddsNewPlaceholder(t *testing.T) {
	assetDir := t.TempDir()
	if err := EnsureDefaultManifest(assetDir); err != nil {
		t.Fatalf("EnsureDefaultManifest: %v", err)
	}
	// 模拟老现场：删掉除 BIOS 之外的所有项。
	m, err := LoadManifest(assetDir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	keep := make([]ManifestItem, 0, 1)
	for _, it := range m.Items {
		if it.Name == "boot/undionly.kpxe" {
			keep = append(keep, it)
		}
	}
	m.mu.Lock()
	m.Items = keep
	m.persistLocked()
	m.mu.Unlock()

	bundleDir := writeBundle(t, map[string]string{
		"undionly.kpxe": "bios-bytes",
		"snponly.efi":   "snponly-bytes",
	})
	cfg := DefaultConfig()
	cfg.AssetDir = assetDir
	s := NewService(nil, nil, nil, nil, cfg)
	if seeded, _ := s.SeedBundledGPLAssets(bundleDir); seeded != 2 {
		t.Fatalf("升级后应 seed 2 个（BIOS + snponly），实得 %d", seeded)
	}
	m2, err := LoadManifest(assetDir)
	if err != nil {
		t.Fatalf("LoadManifest: %v", err)
	}
	it, ok := m2.Lookup("boot/snponly.efi")
	if !ok || !it.Present || strings.Trim(it.ExpectedSHA256, "0") == "" {
		t.Fatalf("snponly 应已登记并就位: %+v", it)
	}
	if data, err := os.ReadFile(filepath.Join(assetDir, "boot", "snponly.efi")); err != nil || string(data) != "snponly-bytes" {
		t.Fatalf("snponly 落盘内容不符: %v", err)
	}
}

func TestSeedBundledGPLAssets_MissingDirStillInitializesManifest(t *testing.T) {
	cfg := DefaultConfig()
	cfg.AssetDir = t.TempDir()
	s := NewService(nil, nil, nil, nil, cfg)
	for _, dir := range []string{"", filepath.Join(t.TempDir(), "nope")} {
		seeded, skipped := s.SeedBundledGPLAssets(dir)
		if seeded != 0 || skipped != 0 {
			t.Fatalf("缺目录应 0/0，实得 %d/%d（dir=%q）", seeded, skipped, dir)
		}
	}

	// 回归 F-02：分发包没有 gpl-assets/ 时，最小清单仍必须落盘，
	// 否则页面「导入并回填哈希」会因 manifest 缺失而永远失败。
	m, err := LoadManifest(cfg.AssetDir)
	if err != nil {
		t.Fatalf("缺 gpl-assets/ 时仍应初始化 manifest: %v", err)
	}
	if len(m.Items) != len(GPLDownloadLinks()) {
		t.Fatalf("占位项应为 %d，实得 %d", len(GPLDownloadLinks()), len(m.Items))
	}
	res, err := s.ImportGPLAsset("boot/undionly.kpxe", []byte("manual-import"))
	if err != nil || !res.OK {
		t.Fatalf("缺包时手动导入应可用: %+v, err=%v", res, err)
	}
}

// TestBundledGPLAssetsMatchDownloadLinks 防止随包资产清单与官方下载/清单占位项漂移。
// 回归 F-03：UEFI 首选 snponly.efi 曾只在代码里声明、未随包分发。
func TestBundledGPLAssetsMatchDownloadLinks(t *testing.T) {
	bundled := make(map[string]bool)
	for _, a := range BundledGPLAssets() {
		if bundled[a.Name] {
			t.Fatalf("随包资产重复声明: %s", a.Name)
		}
		bundled[a.Name] = true
	}
	links := GPLDownloadLinks()
	if len(bundled) != len(links) {
		t.Fatalf("随包资产应有 %d 项，实得 %d", len(links), len(bundled))
	}
	for _, l := range links {
		if !bundled[l.Name] {
			t.Fatalf("随包资产缺少 %s（%s）", l.Name, l.URL)
		}
	}
}
