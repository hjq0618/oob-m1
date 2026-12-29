package pxe

// bundled.go —— 随安装包分发的 GPL 引导二进制「开箱就位」。
//
// 背景：原设计（DEC-M4-03）要求运维自行下载 4 个 GPL 二进制并逐个上传回填
// SHA256，实测这是现场最大阻力（4 次下载 + 4 次上传 + 4 次哈希核对）。
// 本文件把这件事改为：安装包旁放 gpl-assets/ 目录，服务启动时自动落盘并回填
// 真实 SHA256；仍保持「只有真实字节才回填哈希」的防假绿约束。
//
// 合规口径：iPXE 与 wimboot 均为 GPLv2。随包分发二进制时，必须同时提供
// 对应源码的获取方式（见分发包内 GPL-COMPLIANCE.txt）。本文件不内嵌任何
// 二进制字节；只负责把分发包里已有的文件搬进资产目录。

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// BundledAsset 描述「分发包内平铺文件名 → 清单内相对路径」的对应关系。
type BundledAsset struct {
	File string
	Name string
}

// BundledGPLAssets 返回随包附带的引导二进制（BIOS undionly、UEFI x64 snponly/ipxe、
// ARM64 ipxe、wimboot）。
// 命名与 gpl_assets.go 的 GPLDownloadLinks 保持一致，便于缺项时回退到官方下载。
func BundledGPLAssets() []BundledAsset {
	return []BundledAsset{
		{File: "undionly.kpxe", Name: "boot/undionly.kpxe"},
		{File: "ipxe.efi", Name: "boot/ipxe.efi"},
		// UEFI x64 首选 NBP：只封装固件 SNP 驱动（见 proxyBootfile 注释）。
		{File: "snponly.efi", Name: "boot/snponly.efi"},
		{File: "ipxe-arm64.efi", Name: "boot/ipxe-arm64.efi"},
		{File: "wimboot", Name: "boot/wimboot"},
	}
}

// EnsureDefaultManifest 在资产目录没有 manifest.json 时写入最小默认清单
// （仅四个 gpl_binary 占位项，ExpectedSHA256 全 0，即「未就位」）。
//
// 为什么需要：LoadManifest 对缺失的 manifest.json 一律 errManifestInvalid，
// 于是空目录首次启动连「随包就位」都无从登记，只能先去页面上传一次。写入
// 默认清单后，随包 seed 才有登记位置；占位哈希不会让校验变「假绿」。
func EnsureDefaultManifest(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errManifestInvalid
	}
	path := filepath.Join(dir, manifestFileName)
	if _, err := os.Stat(path); err == nil {
		return nil
	}
	links := GPLDownloadLinks()
	items := make([]ManifestItem, 0, len(links))
	for _, b := range links {
		items = append(items, ManifestItem{
			Name:           b.Name,
			Arch:           b.Arch,
			Version:        "bundled-or-official",
			License:        "GPLv2",
			Source:         "安装包附带 gpl-assets/，缺项可用 " + b.URL + " 替换",
			ExpectedSHA256: strings.Repeat("0", 64),
			Kind:           "gpl_binary",
		})
	}
	m := &Manifest{Version: 1, Items: items}
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return errManifestInvalid
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return errManifestInvalid
	}
	if err := atomicWriteBytes(path, b); err != nil {
		return errManifestInvalid
	}
	return nil
}

// ensureGPLPlaceholders 给已有清单补齐缺失的 GPL 二进制占位项（幂等、不覆盖已有）。
// 为什么需要：升级到新版本时现场已存在 manifest.json，新引入的随包二进制
// （如 UEFI 首选 NBP snponly.efi）若没有登记位置，SeedBundledGPLAssets 的
// ImportGPLAsset 会因「不在清单」而整项跳过，导致升级后永远缺这个文件。
func ensureGPLPlaceholders(m *Manifest) {
	if m == nil {
		return
	}
	for _, b := range GPLDownloadLinks() {
		if _, ok := m.Lookup(b.Name); ok {
			continue
		}
		_ = m.AddOrUpdate(ManifestItem{
			Name:           b.Name,
			Arch:           b.Arch,
			Version:        "bundled-or-official",
			License:        "GPLv2",
			Source:         "安装包附带 gpl-assets/，缺项可用 " + b.URL + " 替换",
			ExpectedSHA256: strings.Repeat("0", 64),
			Kind:           "gpl_binary",
		})
	}
}

// SeedBundledGPLAssets 把安装包自带的 GPL 二进制纳入资产目录并回填真实 SHA256。
//
// 返回 seeded（本次新就位数量）与 skipped（跳过数量），不返回致命错误：
// 分发包缺某个架构、或现场已自行导入更新版本，都不该阻断服务启动。
//
// 跳过规则：清单项已有非占位哈希、且现盘文件哈希与之匹配 → 不动现场文件
// （避免随包旧版本覆盖运维自己换上的新版本）。
func (s *Service) SeedBundledGPLAssets(bundleDir string) (seeded int, skipped int) {
	s.mu.RLock()
	assetDir := s.cfg.AssetDir
	s.mu.RUnlock()

	// 先初始化最小清单，再判断随包目录是否存在。
	// 否则「只拷了 exe、没有 gpl-assets/」的现场会在九十九码处返回，
	// manifest.json 永远不生成，页面手动导入 GPL 二进制也跟着失败（T-76）。
	// 这条降级路径必须一直可用：缺包只是「不自动 seed」，不能堵死手动导入。
	if err := EnsureDefaultManifest(assetDir); err != nil {
		return 0, 0
	}
	m, err := s.ensureManifest()
	if err != nil {
		return 0, 0
	}
	// 升级场景：老清单缺新引入的占位项时先补齐，否则下面整项会被跳过。
	ensureGPLPlaceholders(m)

	if strings.TrimSpace(bundleDir) == "" {
		return 0, 0
	}
	st, err := os.Stat(bundleDir)
	if err != nil || !st.IsDir() {
		return 0, 0
	}
	for _, a := range BundledGPLAssets() {
		src := filepath.Join(bundleDir, a.File)
		data, err := os.ReadFile(src)
		if err != nil {
			continue // 该架构未随包，属正常
		}
		if len(data) == 0 || int64(len(data)) > MaxGPLBinaryBytes {
			skipped++
			continue
		}
		if alreadyBundledOK(m, assetDir, a.Name) {
			skipped++
			continue
		}
		if _, err := s.ImportGPLAsset(a.Name, data); err != nil {
			skipped++
			continue
		}
		seeded++
	}
	return seeded, skipped
}

// ReseedBundledGPLAssets 供页面「随包资源重新就位」入口调用：按当前可执行文件
// 同目录的 gpl-assets/ 重新落盘随包引导二进制并回填真实 SHA256（幂等，口径同启动
// 期自动 seed）。exe 路径不可解析时回退空目录，行为与缺包启动一致（不阻断）。
// 返回 seeded / skipped；失败不抛致命错误，只通过清单与资源页状态体现。
func (s *Service) ReseedBundledGPLAssets() (seeded int, skipped int) {
	dir := ""
	if exe, err := os.Executable(); err == nil {
		dir = filepath.Join(filepath.Dir(exe), "gpl-assets")
	}
	return s.SeedBundledGPLAssets(dir)
}

// alreadyBundledOK 判断清单项与现盘文件是否已一致就位（占位哈希视为未就位）。
func alreadyBundledOK(m *Manifest, assetDir, name string) bool {
	it, ok := m.Lookup(name)
	if !ok || !it.Present {
		return false
	}
	exp := strings.ToLower(strings.TrimSpace(it.ExpectedSHA256))
	if exp == "" || strings.Trim(exp, "0") == "" {
		return false
	}
	safe, ok := safeManifestName(name)
	if !ok {
		return false
	}
	data, err := os.ReadFile(filepath.Join(assetDir, filepath.FromSlash(safe)))
	if err != nil {
		return false
	}
	return sha256Bytes(data) == exp
}
