package pxe

// debian_di_supplement.go —— Debian 安装树存储驱动闭包补齐（T-137）。
//
// 文本版 netboot 的 initrd 只带极少数块设备驱动，d-i 需要从安装树
// dists/<suite>/main/debian-installer/ 的 udeb 里补 ahci / mptspi / virtio_blk。
// 上游 netinst ISO 的 debian-installer 索引可能没有这些包（本项目基线 259 条
// 就缺 kernel-image / sata / scsi 等），安装器因此看不到 VMware SCSI 盘。
//
// 本文件在 ISO 导入解包后，按树内内核版本从随包的
// <asset>/debian-di-supplement/<kernel-version>/ 补齐固定闭包，并把 stanza
// 追加进 Packages.gz、同步 Release 的四段哈希；随后由 SignDebianRepo 重签。
// 补不齐则 fail-closed（T-137），不留下“能引导但装不上”的假绿。

import (
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

const (
	debianDISupplementDir  = "debian-di-supplement"
	debianDIManifestName   = "manifest.json"
	debianDIIndexRel       = "main/debian-installer/binary-amd64/Packages.gz"
	debianDIManifestSchema = 1
	debianDIArch           = "amd64"
)

// debianDISupplementManifest 是随包多版本登记表。运行期只认登记过的内核版本，
// 且逐文件校验 sha256；未登记或摘要不符一律 T-137 停住，不做“猜版本”。
type debianDISupplementManifest struct {
	Schema   int                                         `json:"schema"`
	Arch     string                                      `json:"arch"`
	Versions map[string]debianDISupplementVersionEntries `json:"versions"`
}

type debianDISupplementVersionEntries struct {
	Date           string            `json:"date"`
	PackagesSHA256 string            `json:"packages_sha256"`
	Files          map[string]string `json:"files"`
}

// Debian d-i 里“能看见盘”所需的最小闭包；缺一个都会让 partman 枚举不到设备，
// 或在加载 ahci/mptspi 时报依赖不满足。
var debianDIStorageClosure = []string{
	"kernel-image",
	"scsi-core-modules",
	"cdrom-core-modules",
	"ata-modules",
	"sata-modules",
	"scsi-modules",
	"crc-modules",
}

// 安装树里可能没有 kernel-image 这个 udeb（基线索引就缺），但总有别的
// *-modules-<ver>-amd64-di 或 linux-image-<ver>-amd64，用它反推内核版本。
var debianKernelUdebRe = regexp.MustCompile(`^(?:kernel-image|[a-z0-9+.-]+-modules)-([0-9]+\.[0-9]+\.[0-9]+-[0-9]+)-amd64-di_`)
var debianKernelDebRe = regexp.MustCompile(`^linux-image-([0-9]+\.[0-9]+\.[0-9]+-[0-9]+)-amd64_`)

// EnsureDebianStorageClosure 检查 Debian 安装树是否需要补驱动闭包，需要则从
// 随包补充目录复制 udeb、追加索引 stanza、并更新 Release 哈希。
func EnsureDebianStorageClosure(assetDir, sha12 string) error {
	tree := filepath.Join(assetDir, "iso", sha12)
	ver, ok := debianTreeKernelVersion(tree)
	if !ok {
		return NewErr(CodeDebianDIStorageMissing)
	}
	entry, ok := loadDebianDISupplementEntry(assetDir, ver)
	if !ok {
		return NewErr(CodeDebianDIStorageMissing)
	}
	indexPath := filepath.Join(tree, "dists", "bookworm", filepath.FromSlash(debianDIIndexRel))
	raw, err := os.ReadFile(indexPath)
	if err != nil {
		return NewErr(CodeDebianDIStorageMissing)
	}
	plain, err := gunzipBytes(raw)
	if err != nil {
		return NewErr(CodeDebianDIStorageMissing)
	}
	existing := map[string]bool{}
	for _, line := range strings.Split(string(plain), "\n") {
		if strings.HasPrefix(line, "Package: ") {
			existing[strings.TrimSpace(strings.TrimPrefix(line, "Package: "))] = true
		}
	}
	supDir := filepath.Join(assetDir, debianDISupplementDir, ver)
	supPkg := filepath.Join(supDir, "Packages")
	pkgSum, err := sha256File(supPkg)
	if err != nil || !strings.EqualFold(pkgSum, entry.PackagesSHA256) {
		return NewErr(CodeDebianDIStorageMissing)
	}
	supStanzas, err := readSupplementStanzas(supPkg)
	if err != nil {
		return NewErr(CodeDebianDIStorageMissing)
	}
	poolDir := filepath.Join(tree, "pool", "main", "l", "linux-signed-amd64")
	appended := ""
	for _, base := range debianDIStorageClosure {
		full := base + "-" + ver + "-amd64-di"
		srcName, wantSum, ok := supplementFileFor(entry, full)
		if !ok {
			return NewErr(CodeDebianDIStorageMissing)
		}
		srcPath := filepath.Join(supDir, srcName)
		// 随包文件必须与 manifest 登记摘要一致，防止半截/被替换的包混进安装树。
		if sum, err := sha256File(srcPath); err != nil || !strings.EqualFold(sum, wantSum) {
			return NewErr(CodeDebianDIStorageMissing)
		}
		dstPath := filepath.Join(poolDir, srcName)
		// 索引里有不代表树里真有文件（历史基线就是索引缺、pool 也缺），
		// 两类都要查：缺文件必补；文件在但摘要不符（半截/异源）则以 manifest
		// 登记的随包件覆盖，随后再校验落盘结果。
		needCopy := true
		if info, err := os.Stat(dstPath); err == nil && info.Mode().IsRegular() {
			if sum, err := sha256File(dstPath); err == nil && strings.EqualFold(sum, wantSum) {
				needCopy = false
			}
		}
		if needCopy {
			if err := replaceFile(srcPath, dstPath); err != nil {
				return NewErr(CodeDebianDIStorageMissing)
			}
			if sum, err := sha256File(dstPath); err != nil || !strings.EqualFold(sum, wantSum) {
				return NewErr(CodeDebianDIStorageMissing)
			}
		}
		if existing[full] {
			continue
		}
		stanza, ok := supStanzas[full]
		if !ok {
			return NewErr(CodeDebianDIStorageMissing)
		}
		appended += "\n\n" + stanza
	}
	if appended == "" {
		return nil
	}
	newPlain := strings.TrimRight(string(plain), "\n") + appended + "\n"
	newGz, err := gzipBytes([]byte(newPlain))
	if err != nil {
		return NewErr(CodeDebianDIStorageMissing)
	}
	if err := writeFileAtomic(indexPath, newGz); err != nil {
		return NewErr(CodeDebianDIStorageMissing)
	}
	releasePath := filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(indexPath)))), "Release")
	rel, err := os.ReadFile(releasePath)
	if err != nil {
		return NewErr(CodeDebianDIStorageMissing)
	}
	sums := map[string]string{
		"MD5Sum": hexString(md5Sum(newGz)),
		"SHA1":   hexString(sha1Sum(newGz)),
		"SHA256": hexString(sha256Sum(newGz)),
		"SHA512": hexString(sha512Sum(newGz)),
	}
	updated := updateReleaseHashes(rel, debianDIIndexRel, int64(len(newGz)), sums)
	if err := writeFileAtomic(releasePath, updated); err != nil {
		return NewErr(CodeDebianDIStorageMissing)
	}
	return nil
}

func debianTreeKernelVersion(tree string) (string, bool) {
	poolDir := filepath.Join(tree, "pool", "main", "l", "linux-signed-amd64")
	entries, err := os.ReadDir(poolDir)
	if err != nil {
		return "", false
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if m := debianKernelUdebRe.FindStringSubmatch(e.Name()); len(m) == 2 {
			return m[1], true
		}
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if m := debianKernelDebRe.FindStringSubmatch(e.Name()); len(m) == 2 {
			return m[1], true
		}
	}
	return "", false
}

func loadDebianDISupplementEntry(assetDir, ver string) (debianDISupplementVersionEntries, bool) {
	raw, err := os.ReadFile(filepath.Join(assetDir, debianDISupplementDir, debianDIManifestName))
	if err != nil {
		return debianDISupplementVersionEntries{}, false
	}
	var m debianDISupplementManifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return debianDISupplementVersionEntries{}, false
	}
	if m.Schema != debianDIManifestSchema || m.Arch != debianDIArch {
		return debianDISupplementVersionEntries{}, false
	}
	entry, ok := m.Versions[ver]
	if !ok || entry.PackagesSHA256 == "" || len(entry.Files) == 0 {
		return debianDISupplementVersionEntries{}, false
	}
	return entry, true
}

// supplementFileFor 在 manifest 的文件表里找某个 udeb 的落盘名与期望摘要；
// 前缀必须精确匹配 "<全名>_"，避免把 6.1.0-39 误命中 6.1.0-3。
func supplementFileFor(entry debianDISupplementVersionEntries, fullName string) (string, string, bool) {
	for name, sum := range entry.Files {
		if strings.HasPrefix(name, fullName+"_") && strings.HasSuffix(name, ".udeb") {
			return name, sum, true
		}
	}
	return "", "", false
}

func readSupplementStanzas(path string) (map[string]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	out := map[string]string{}
	for _, block := range strings.Split(string(b), "\n\n") {
		block = strings.Trim(block, "\n")
		if block == "" {
			continue
		}
		name := ""
		for _, line := range strings.Split(block, "\n") {
			if strings.HasPrefix(line, "Package: ") {
				name = strings.TrimSpace(strings.TrimPrefix(line, "Package: "))
				break
			}
		}
		if name != "" {
			out[name] = block
		}
	}
	return out, nil
}

func copyFileIfMissing(src, dst string) error {
	if info, err := os.Stat(dst); err == nil && info.Mode().IsRegular() {
		return nil
	}
	return replaceFile(src, dst)
}

// replaceFile 以临时文件 + rename 覆盖目标，失败不会留下半截文件。
func replaceFile(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp := dst + ".tmp"
	out, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(tmp)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Rename(tmp, dst)
}

func gunzipBytes(b []byte) ([]byte, error) {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	defer r.Close()
	return io.ReadAll(r)
}

func gzipBytes(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	// 固定 mtime，保证同输入产生同摘要，便于复现与比对。
	w.Header.ModTime = time.Unix(0, 0).UTC()
	if _, err := w.Write(b); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func writeFileAtomic(path string, data []byte) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func md5Sum(b []byte) []byte  { h := md5.Sum(b); return h[:] }
func sha1Sum(b []byte) []byte { h := sha1.Sum(b); return h[:] }
func sha256Sum(b []byte) []byte {
	h := sha256.Sum256(b)
	return h[:]
}
func sha512Sum(b []byte) []byte {
	h := sha512.Sum512(b)
	return h[:]
}
func hexString(b []byte) string { return hex.EncodeToString(b) }

// updateReleaseHashes 只改 relPath 对应行的摘要与大小，其余行逐字保留。
func updateReleaseHashes(release []byte, relPath string, size int64, sums map[string]string) []byte {
	lines := strings.Split(string(release), "\n")
	section := ""
	for i, line := range lines {
		if strings.HasSuffix(line, ":") && !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			section = strings.TrimSuffix(line, ":")
			continue
		}
		if section == "" || !strings.HasPrefix(line, " ") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 || fields[len(fields)-1] != relPath {
			continue
		}
		hash, ok := sums[section]
		if !ok {
			continue
		}
		lines[i] = fmt.Sprintf(" %s %7d %s", hash, size, relPath)
	}
	return []byte(strings.Join(lines, "\n"))
}
