// debian_boot.go —— Debian 可选 netboot 引导件替换。
//
// 背景：Debian netinst ISO 的 initrd 不是给网络装机设计的，通常只带 lo 网卡
// 与极少存储驱动；用 ISO 里的 vmlinuz/initrd 走 PXE 会在 “Detect and mount
// installation media” 或 “No kernel modules were found” 处失败。官方 netboot
// 引导件才带 netcfg 与基础网卡驱动，但 netboot 内核必须与本地安装树
// （dists/ + pool/）严格同版本，否则 d-i 按内核版本加载 *-modules-<ver>-di
// 时必然失败。
//
// 本文件只做一件事：允许管理员把一对匹配版本的 netboot linux / initrd.gz
// 替换到一份已导入的 Debian 介质目录，并在入口处用内核镜像里的版本串与安装树
// 里的驱动模块 udeb 做硬配对。其它 OS 的介质一律拒绝，不改变 ISO 导入语义。
package pxe

import (
	"bytes"
	"compress/gzip"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const (
	debianBootKernelName = "linux"
	// 不与 ISO 自带的 initrd.gz 同名，避免注册失败时把旧清单项的文件内容覆盖掉。
	debianBootInitrdName  = "initrd-netboot.gz"
	debianBootKernelMax   = 64 << 20
	debianBootInitrdMax   = int64(1) << 30
	debianBootSourceLabel = "debian-netboot"
)

// DebianBootInput 是 Debian 介质引导件替换的输入；Kernel/Initrd 为上传内容。
type DebianBootInput struct {
	ISOSha12 string
	Kernel   []byte
	Initrd   []byte
	// KernelVersion 是管理员声明的 Debian 内核版本（如 6.1.0-35-amd64）。
	// 压缩内核镜像里读不到 “Linux version” 串，故以显式声明为准；为空时尝试从
	// 未压缩内核中提取，仍拿不到则 T-81，绝不猜版本。
	KernelVersion string
}

// ReplaceDebianBootArtifacts 把 netboot linux/initrd 写入已导入的 Debian 介质目录，
// 登记为 kernel/initrd，并移除该介质原有的 kernel/initrd 条目。
//
// 硬校验：
//   - 介质必须是已导入且 os_key=debian 的 iso-image；
//   - 内核必须是合法 bzImage/ELF64，且镜像内含可识别的 Debian 内核版本串；
//   - 安装树 pool 下必须存在与该版本匹配的 *-modules-<ver>-di udeb。
//
// 失败时不覆盖既有清单/产物：新文件先以独立名落盘，登记成功后才剪旧条目。
func (s *Service) ReplaceDebianBootArtifacts(in DebianBootInput) (ImportResult, error) {
	if s == nil {
		return ImportResult{}, NewErr(CodeDisabled)
	}
	if !validISOSha12(in.ISOSha12) {
		return ImportResult{}, NewErr(CodeISOBad)
	}
	if len(in.Kernel) == 0 || len(in.Kernel) > debianBootKernelMax ||
		len(in.Initrd) == 0 || int64(len(in.Initrd)) > debianBootInitrdMax {
		return ImportResult{}, NewErr(CodeISOBad)
	}
	if !isKernelImage(bytes.NewReader(in.Kernel), 0, int64(len(in.Kernel))) {
		return ImportResult{}, NewErr(CodeKernelMissing)
	}
	kernelVer := strings.TrimSpace(in.KernelVersion)
	if kernelVer == "" {
		var ok bool
		kernelVer, ok = debianKernelVersion(in.Kernel)
		if !ok {
			return ImportResult{}, NewErr(CodeKernelMissing)
		}
	}
	if v, ok := parseDebianKernelVersion(kernelVer); !ok {
		return ImportResult{}, NewErr(CodeKernelMissing)
	} else {
		kernelVer = v
	}
	// 压缩内核里读不到 “Linux version” 串，管理员声明就成了唯一来源；但 netboot
	// initrd 里带 lib/modules/<ver>-amd64，能反推真实内核版本。两者不一致时
	// d-i 一定在 “No kernel modules were found” 处停住，所以入口处就拦掉。
	if detected, ok := initrdKernelVersion(in.Initrd); ok && detected != kernelVer {
		return ImportResult{}, newBootErr(BootPairDetail{
			Kind: "initrd", NetbootVersion: kernelVer, InitrdVersion: detected,
			TreeVersions: nil,
		})
	}

	s.isoImportMu.Lock()
	defer s.isoImportMu.Unlock()

	s.mu.RLock()
	dir := s.cfg.AssetDir
	s.mu.RUnlock()
	if strings.TrimSpace(dir) == "" {
		return ImportResult{}, NewErr(CodeConfig)
	}

	m, err := s.ensureManifest()
	if err != nil {
		return ImportResult{}, NewErr(CodeManifest)
	}

	// 介质必须已登记为 Debian 整盘介质：防止把 Ubuntu/SUSE 的引导件写进错误目录。
	mediaFound := false
	for _, it := range m.Items {
		if it.Kind == "iso-image" && strings.HasPrefix(it.Name, "iso/"+in.ISOSha12+"/") {
			mediaFound = true
			if it.OSKey != "debian" {
				return ImportResult{}, NewErr(CodeOSMediaMismatch)
			}
			break
		}
	}
	if !mediaFound {
		return ImportResult{}, NewErr(CodeMediaNoMatch)
	}

	if !debianTreeHasKernelModules(dir, in.ISOSha12, kernelVer) {
		return ImportResult{}, newBootErr(BootPairDetail{
			Kind: "tree", NetbootVersion: kernelVer,
			TreeVersions: debianTreeKernelVersions(filepath.Join(dir, "iso", in.ISOSha12)),
		})
	}

	kernelRel := "iso/" + in.ISOSha12 + "/" + debianBootKernelName
	initrdRel := "iso/" + in.ISOSha12 + "/" + debianBootInitrdName
	max := int64(debianBootKernelMax)
	if int64(len(in.Kernel)) > max {
		max = int64(len(in.Kernel))
	}
	if int64(len(in.Initrd)) > max {
		max = int64(len(in.Initrd))
	}
	kernelSum, err := atomicWrite(filepath.Join(dir, filepath.FromSlash(kernelRel)), bytes.NewReader(in.Kernel), max)
	if err != nil {
		return ImportResult{}, NewErr(CodeISOBad)
	}
	initrdSum, err := atomicWrite(filepath.Join(dir, filepath.FromSlash(initrdRel)), bytes.NewReader(in.Initrd), max)
	if err != nil {
		_ = os.Remove(filepath.Join(dir, filepath.FromSlash(kernelRel)))
		return ImportResult{}, NewErr(CodeISOBad)
	}

	batch := []ManifestItem{
		{
			// Version 记内核版本：页面据此展示“引导件 ↔ 安装树”配对状态。
			Name: kernelRel, Arch: "amd64", Version: kernelVer, License: "self",
			Source: debianBootSourceLabel, ExpectedSHA256: kernelSum, Kind: "kernel",
			Present: true, VerifyStatus: "校验通过", Size: int64(len(in.Kernel)), OSKey: "debian",
		},
		{
			Name: initrdRel, Arch: "amd64", Version: kernelVer, License: "self",
			Source: debianBootSourceLabel, ExpectedSHA256: initrdSum, Kind: "initrd",
			Present: true, VerifyStatus: "校验通过", Size: int64(len(in.Initrd)), OSKey: "debian",
		},
	}
	if err := m.AddOrUpdateBatch(batch); err != nil {
		_ = os.Remove(filepath.Join(dir, filepath.FromSlash(kernelRel)))
		_ = os.Remove(filepath.Join(dir, filepath.FromSlash(initrdRel)))
		return ImportResult{}, NewErr(CodeManifest)
	}

	// 登记成功后再剪该介质原有的 kernel/initrd（ISO 自带 vmlinuz / initrd.gz）：
	// 只剪同目录、非本次新条目，避免残留旧条目让 collectKernelPair 先选中 ISO 内核。
	var stale []string
	for _, it := range m.Items {
		if (it.Kind == "kernel" || it.Kind == "initrd") &&
			strings.HasPrefix(it.Name, "iso/"+in.ISOSha12+"/") &&
			it.Name != kernelRel && it.Name != initrdRel {
			stale = append(stale, it.Name)
		}
	}
	for _, name := range stale {
		_ = m.Remove(name)
		_ = os.Remove(filepath.Join(dir, filepath.FromSlash(name)))
	}

	return ImportResult{
		OK: true,
		Artifacts: []ISOEntry{
			{Name: debianBootKernelName, Kind: "kernel", Size: int64(len(in.Kernel)), Sha256: kernelSum, SHA12: in.ISOSha12, OSKey: "debian"},
			{Name: debianBootInitrdName, Kind: "initrd", Size: int64(len(in.Initrd)), Sha256: initrdSum, SHA12: in.ISOSha12, OSKey: "debian"},
		},
		Summary: "已替换 Debian 引导件：内核 " + kernelVer + "，与安装树驱动模块版本匹配",
	}, nil
}

// DebianBootPairing 是“这份介质的引导件 ↔ 安装树”配对事实，供页面展示。
// 只读：不改清单、不落盘。
type DebianBootPairing struct {
	// State: matched 配对 / mismatch 不配对 / unregistered 未换 netboot / unknown 读不到。
	State         string
	KernelVersion string
	TreeVersions  []string
}

const (
	BootPairMatched      = "matched"
	BootPairMismatch     = "mismatch"
	BootPairUnregistered = "unregistered"
	BootPairUnknown      = "unknown"
)

// DebianBootPairing 查这份介质当前登记的 netboot 内核版本，并与安装树实际版本比对。
func (s *Service) DebianBootPairing(isoSha12 string) (DebianBootPairing, error) {
	if s == nil {
		return DebianBootPairing{}, NewErr(CodeDisabled)
	}
	if !validISOSha12(isoSha12) {
		return DebianBootPairing{}, NewErr(CodeISOBad)
	}
	s.mu.RLock()
	dir := s.cfg.AssetDir
	s.mu.RUnlock()
	if strings.TrimSpace(dir) == "" {
		return DebianBootPairing{}, NewErr(CodeConfig)
	}
	m, err := s.ensureManifest()
	if err != nil {
		return DebianBootPairing{}, NewErr(CodeManifest)
	}
	tree := filepath.Join(dir, "iso", isoSha12)
	versions := debianTreeKernelVersions(tree)
	out := DebianBootPairing{TreeVersions: versions, State: BootPairUnregistered}
	for _, it := range m.Items {
		if it.Kind != "kernel" || it.Source != debianBootSourceLabel ||
			!strings.HasPrefix(it.Name, "iso/"+isoSha12+"/") {
			continue
		}
		out.KernelVersion = strings.TrimSpace(it.Version)
	}
	if out.KernelVersion == "" {
		return out, nil
	}
	if _, ok := parseDebianKernelVersion(out.KernelVersion); !ok {
		// 历史条目 Version 存的是 "1"：只读地从 netboot initrd 反推真实版本，不改清单。
		if raw, err := os.ReadFile(filepath.Join(dir, "iso", isoSha12, debianBootInitrdName)); err == nil {
			if v, ok := initrdKernelVersion(raw); ok {
				out.KernelVersion = v
			} else {
				out.State = BootPairUnknown
				return out, nil
			}
		} else {
			out.State = BootPairUnknown
			return out, nil
		}
	}
	if len(versions) == 0 {
		out.State = BootPairUnknown
		return out, nil
	}
	for _, v := range versions {
		// 树里记的是 6.1.0-35，内核声明是 6.1.0-35-amd64：按去掉 -amd64 后比对。
		if bootPairNormalize(v) == bootPairNormalize(out.KernelVersion) {
			out.State = BootPairMatched
			return out, nil
		}
	}
	out.State = BootPairMismatch
	return out, nil
}

func bootPairNormalize(v string) string {
	return strings.TrimSuffix(strings.TrimSpace(v), "-amd64")
}

// debianTreeKernelVersions 列出安装树 pool 里所有驱动模块版本（按名升序、去重）。
// 与 debianTreeKernelVersion 同源，但用于“报出全部候选”而非只取第一个。
func debianTreeKernelVersions(tree string) []string {
	poolDir := filepath.Join(tree, "pool", "main", "l", "linux-signed-amd64")
	entries, err := os.ReadDir(poolDir)
	if err != nil {
		return nil
	}
	seen := make(map[string]bool, 4)
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		var ver string
		if m := debianKernelUdebRe.FindStringSubmatch(e.Name()); len(m) == 2 {
			ver = m[1]
		} else if m := debianKernelDebRe.FindStringSubmatch(e.Name()); len(m) == 2 {
			ver = m[1]
		}
		if ver == "" || seen[ver] {
			continue
		}
		seen[ver] = true
		out = append(out, ver)
	}
	sort.Strings(out)
	return out
}

// debianKernelVersion 从内核镜像中提取 Debian 版本串（如 6.1.0-35-amd64）。
// 只认 “Linux version ” 后第一个 token，且必须满足 Debian 的 <upstream>-<abi>-...-amd64
// 形态；识别不到就 fail-closed，绝不猜版本。
func debianKernelVersion(data []byte) (string, bool) {
	const marker = "Linux version "
	for off := 0; ; {
		i := bytes.Index(data[off:], []byte(marker))
		if i < 0 {
			return "", false
		}
		start := off + i + len(marker)
		end := start
		for end < len(data) {
			c := data[end]
			if c == ' ' || c == '(' || c == '\n' || c == '\r' || c == 0 {
				break
			}
			end++
		}
		if v, ok := parseDebianKernelVersion(string(data[start:end])); ok {
			return v, true
		}
		off = start
	}
}

// initrdKernelPathRe 匹配 cpio 归档里 lib/modules/<ver>-amd64 目录名。
var initrdKernelPathRe = regexp.MustCompile(`lib/modules/([0-9]+\.[0-9]+\.[0-9]+-[0-9]+)-amd64`)

// initrdKernelVersion 从 netboot initrd 反推 `uname -r` 形态的内核版本；
// 非 gzip / 无 lib/modules 目录时返回 ok=false（不据此判错）。
func initrdKernelVersion(data []byte) (string, bool) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return "", false
	}
	defer zr.Close()
	// initrd 解压后可达数百 MB，这里只扫前 256 MiB：cpio 目录项在最前面。
	const scanLimit = 256 << 20
	plain, err := io.ReadAll(io.LimitReader(zr, scanLimit))
	if err != nil && len(plain) == 0 {
		return "", false
	}
	if m := initrdKernelPathRe.FindSubmatch(plain); len(m) == 2 {
		return string(m[1]) + "-amd64", true
	}
	return "", false
}

// parseDebianKernelVersion 校验 Debian amd64 内核版本形态。
// 允许 6.1.0-35-amd64 与 6.1.0-35-cloud-amd64 这类带 flavour 的版本；
// 要求最后一段为 amd64，第二段为数字 ABI。
func parseDebianKernelVersion(v string) (string, bool) {
	v = strings.TrimSpace(v)
	if !strings.HasSuffix(v, "-amd64") {
		return "", false
	}
	parts := strings.Split(strings.TrimSuffix(v, "-amd64"), "-")
	if len(parts) < 2 {
		return "", false
	}
	if !allDigits(parts[1]) {
		return "", false
	}
	up := strings.Split(parts[0], ".")
	if len(up) != 3 {
		return "", false
	}
	for _, p := range up {
		if !allDigits(p) {
			return "", false
		}
	}
	return v, true
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// debianTreeHasKernelModules 在 iso/<sha12>/pool 下查找与内核版本匹配的
// *-modules-<ver>-di udeb。只读扫描，不跟随符号链接；找不到即认为安装树版本不匹配。
func debianTreeHasKernelModules(dir, sha12, kernelVer string) bool {
	root := filepath.Join(dir, "iso", sha12, "pool")
	want := "modules-" + strings.ToLower(kernelVer) + "-di"
	found := false
	_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if strings.Contains(strings.ToLower(d.Name()), want) {
			found = true
			return fs.SkipAll
		}
		return nil
	})
	return found
}
