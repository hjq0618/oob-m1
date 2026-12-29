package pxe

// iso9660.go —— ISO9660 PVD / 目录记录解析、vmlinuz/initrd 与 WIM 提取（DEC-M4-06）。
//
// 纯标准库解析；文件名白名单 + 固定输出目录 + io.LimitReader 大小上限 +
// 拒绝符号链接 + 原子落盘 + 失败不落半成品。
// Windows ISO 从 Joliet 卷的 sources/ 提取 boot.wim / install.wim：boot.wim
// 交给 wimboot 引导 WinPE，install.wim 是安装源（由 unattend 指定），不在
// 本文件生成 BCD/bootmgr（wimboot 会自行从 WIM 提取）。

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"github.com/klauspost/compress/zstd"
)

const (
	isoSector        = 2048
	isoPVDSector     = 16
	isoPVDOffset     = isoSector * isoPVDSector
	isoMaxWalkDepth  = 8
	isoMaxDirBytes   = 1 << 20 // 单目录区上限，防 DOS
	isoMaxFiles      = 256
	isoMaxRecordSize = 4096

	// Joliet 补充卷描述符（type 2）紧跟 PVD（sector 16）之后，从 sector 17 起；
	// 遇到 type 255 终止描述符即停。卷描述符本身恒为 2048B（与逻辑块大小无关）。
	isoSVDStartSector  = 17
	isoMaxSVDScan      = 32
	isoRepoMaxEntries  = 65536   // repodata+Packages 目录项总数上限（openEuler everything 实测 18,699，防 DOS）
	isoRepoMaxDirBytes = 1 << 23 // 单仓库目录记录区上限 8MiB（实测 Packages 约 340KiB）
	isoJolietMaxDirs   = 64      // 按 Joliet 路径片段定位目录时的单层命中上限，防 DOS
)

var (
	errNotISO     = errors.New("pxe: not an iso9660 image")
	errISOTravers = errors.New("pxe: unsafe iso artifact name")
)

// Artifact 是一次提取的产物元数据（不含 ISO 内路径片段）。
type Artifact struct {
	Name   string // 白名单文件名（小写）；WIM 为 sources/boot.wim 形式的相对名
	Kind   string // kernel | initrd | stage2 | treeinfo | wim
	Size   int64
	SHA256 string
	Path   string // 固定输出目录下的安全路径（不外显）
}

type isoFile struct {
	name   string // 已白名单归一化
	dir    string // ISO 内所在目录（原始大小写，仅用于候选排序，绝不拼进输出路径）
	kind   string
	extent uint32
	length uint32
}

// ISOVolume 是解析后的卷视图（持有 ReaderAt，不缓存整个镜像）。
type ISOVolume struct {
	r         io.ReaderAt
	size      int64
	blockSize int64
	files     []isoFile
	// outSHA12 可选：由 ImportISO 注入的整盘 ISO SHA256 前 12 位。非空时所有
	// 提取产物（vmlinuz/initrd/stage2/treeinfo）共用 iso/<outSHA12>/ 目录，
	// 使 treeinfo 与 install.img 构成 HTTP 可直接分发的安装树；直接调用
	// ExtractKernel 的测试/调用方留空，沿用「按产物自身摘要分目录」的旧语义。
	outSHA12 string

	// Joliet 卷（type 2 SVD）视图。麒麟/RHEL 系 ISO 的 repodata/ 与 Packages/
	// 在 type1 基础卷里只有 8.3 大写截断名（如 BDCD1EA2.GZ;1），而 repomd.xml
	// 的 href 用的是 Joliet 长名（bdcd1ea2...-primary.xml.gz）。Anaconda 按 href
	// 请求，落盘名必须与 Joliet 长名逐字节一致，否则 404 → "Error checking
	// software source"。无 Joliet 卷的 ISO（Debian/Ubuntu）保持优雅降级。
	hasJoliet     bool
	jolietRoot    uint32 // Joliet 根目录 extent（LBA）
	jolietRootLen uint32

	// PVD（type 1 基础卷）根目录。walk 只按白名单收文件，按任意路径找单个
	// 文件（如 casper/filesystem.squashfs）需要从某个根逐段下降，这里记下
	// 基础卷根，供 lookupPath 在无 Joliet 卷时兜底。
	pvdRoot    uint32
	pvdRootLen uint32

	// volumeID 是 PVD 卷标（Volume Identifier，32 字节 ASCII，去尾部空格）。
	// 仅用于介质 OS 归类的辅助信号，不参与任何输出路径拼接。
	volumeID string

	// wimInstallSkipped 由 ExtractWIM 置位：Joliet 下看到 install.wim 但
	// extent/length 越界、长度为 0 或超过 max（>4GiB 的 WIM 在 ISO9660
	// 32 位长度字段里不可信）时跳过该项、不阻断导入；ImportISO 据此提示
	// 管理员手工补放 install.wim。
	wimInstallSkipped bool
}

// repoEntry 是 Joliet 卷内一个待解包的仓库文件（extent/length 指向 ISO 数据区）。
type repoEntry struct {
	name   string // Joliet 安全文件名（去 ;版本后缀、大小写原样保留）
	kind   string // repodata | repo-package
	extent uint32
	length uint32
}

// jolietDirEntry 是 Joliet 目录记录（目录名匹配用；文件名仍需过 safeRepoName）。
type jolietDirEntry struct {
	name   string
	isDir  bool
	extent uint32
	length uint32
}

// safeArtifactName 白名单：vmlinuz* / initrd* / .treeinfo / install.img，
// 去 ISO 的 ;1 版本后缀与尾点；拒绝 / \ .. 绝对路径、控制字符、
// 非 [A-Za-z0-9._-] 字符。绝不把 ISO 内目录路径拼进输出文件系统路径。
func safeArtifactName(name string) (string, bool) {
	// 先对「原始名」整体判穿越：路径分隔符 / ".." / 控制字符一律拒绝，
	// 绝不因 ;1 版本后缀截断而把尾部 "../evil" 静默丢弃（虽输出目录固定，
	// 但显式拒绝更符合「拒绝穿越文件名」的安全口径，也便于审计）。
	if name == "" || len(name) > 128 || strings.Contains(name, "..") ||
		strings.ContainsAny(name, "/\\") {
		return "", false
	}
	n := name
	if i := strings.IndexByte(n, ';'); i >= 0 {
		n = n[:i] // 去 ;1 版本号
	}
	n = strings.TrimSuffix(n, ".")
	if n == "" || len(n) > 128 {
		return "", false
	}
	if strings.ContainsAny(n, "/\\") || n == "." || n == ".." || strings.Contains(n, "..") {
		return "", false
	}
	for i := 0; i < len(n); i++ {
		c := n[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_') {
			return "", false
		}
	}
	lower := strings.ToLower(n)
	// 安装树标识唯一规范化：.TREEINFO;1 / TREEINFO;1 都归一为 .treeinfo，
	// 避免同一 ISO 内两种写法登记成两条 manifest 条目。
	// CentOS 7 的 type1 基础卷是 8.3 截断名：.treeinfo 记作 _TREEINF.;1（去 ;1 与
	// 尾点后为 _treeinf），CentOS 8/RHEL 8 才是完整名，两种都要认。
	if lower == "treeinfo" || lower == "_treeinf" {
		lower = ".treeinfo"
	}
	switch {
	case strings.HasPrefix(lower, "vmlinuz"), lower == "linux",
		strings.HasPrefix(lower, "initrd"),
		lower == ".treeinfo", lower == "install.img",
		// CentOS 7 的 stage2 是 LiveOS/squashfs.img（不是 RHEL8 的 images/install.img），
		// 8.3 基础卷里记作 SQUASHFS.IMG;1，归一后为 squashfs.img。
		lower == "squashfs.img":
		return lower, true
	default:
		return "", false
	}
}

// safeWIMName 是 WIM 提取的独立白名单：只接受 boot.wim / install.wim
// （大小写不敏感，去 ;1 版本后缀），返回的永远是小写安全文件名。
// 刻意不放宽 safeArtifactName，ExtractKernel 的 Linux 内核白名单逐字不变。
func safeWIMName(name string) (string, bool) {
	if name == "" || len(name) > 128 || strings.Contains(name, "..") ||
		strings.ContainsAny(name, "/\\") {
		return "", false
	}
	n := name
	if i := strings.IndexByte(n, ';'); i >= 0 {
		n = n[:i]
	}
	n = strings.TrimSuffix(n, ".")
	lower := strings.ToLower(n)
	if lower != "boot.wim" && lower != "install.wim" {
		return "", false
	}
	return lower, true
}

func artifactKind(name string) string {
	switch {
	case strings.HasPrefix(name, "vmlinuz"):
		return "kernel"
	case strings.EqualFold(name, "linux"):
		// SUSE 的内核文件名是 linux（通常在 boot/x86_64/loader/linux），不是 vmlinuz；
		// 否则会被默认分支当成 initrd，ExtractKernel 选不到内核直接 T-81。
		return "kernel"
	case name == ".treeinfo":
		return "treeinfo"
	case name == "install.img", name == "squashfs.img":
		return "stage2"
	default:
		return "initrd"
	}
}

// isELF64Kernel 判断 extent 处是否为裸 ELF64 内核映像（isKernelImage 的分支 A）。
// 只读前 20 字节：\x7fELF 魔数、ELFCLASS64、e_machine ∈
// {EM_X86_64(62), EM_AARCH64(183), EM_RISCV(243), EM_386(3)}。
// ELFCLASS32(1) 的 syslinux .c32 引导模块在这里被排除，但它不是内核的唯一形态
// ——带 CONFIG_EFI_STUB 的 bzImage 是 MZ+PE 包装，由 isKernelImage 分支 B 识别。
// 不做完整 ELF 解析（节表/程序头），避免对内核格式做超出必要的假设。
func isELF64Kernel(r io.ReaderAt, off, n int64) bool {
	if r == nil || off < 0 || n < 20 {
		return false
	}
	var hdr [20]byte
	if _, err := r.ReadAt(hdr[:], off); err != nil {
		return false
	}
	if hdr[0] != 0x7f || hdr[1] != 'E' || hdr[2] != 'L' || hdr[3] != 'F' {
		return false
	}
	if hdr[4] != 2 { // ELFCLASS64；ELFCLASS32(1) 的 .c32 不算内核
		return false
	}
	switch binary.LittleEndian.Uint16(hdr[18:20]) {
	case 62, 183, 243, 3:
		return true
	default:
		return false
	}
}

// isKernelImage 判断 extent 处是否为合法 Linux 内核镜像，满足任一即为真：
//
//	(A) 裸 ELF64：\x7fELF + ELFCLASS64 + 受支持 e_machine（见 isELF64Kernel）；
//	(B) bzImage / EFI stub：MZ + PE\0\0 + 0x55AA 引导签名 + 现代 setup header。
//
// 分支 B 是麒麟 V10 SP3 / 统信 / RHEL8+ / CentOS8+ vmlinuz 的常见形态：
// 内核被包装成 MZ+PE 以便 UEFI 直接加载，不是 syslinux 引导器。仅 "MZ 开头"
// 不足以判定，必须同时具备 PE 头、引导签名与 setup_version，才能排除普通
// DOS/EFI 引导器。全程分段 ReadAt，绝不把整文件读入内存；越界/读失败均 false。
func isKernelImage(r io.ReaderAt, off, n int64) bool {
	if r == nil || off < 0 || n < 20 {
		return false
	}
	if isELF64Kernel(r, off, n) {
		return true // (A) 裸 ELF64
	}
	// (C) 传统 x86 bzImage（RHEL6/CentOS6 世代，如 Oracle Linux 6.10 的
	// images/pxeboot/vmlinuz）：以 `EB 05` 短跳开头，没有 MZ/PE 包装（EFI stub
	// 自 3.6 才有），因此分支 B 的 PE 判据必然失败。这类镜像的唯一可靠指纹是
	// setup header 的 "HdrS" 魔数（偏移 0x202）+ 0x55AA 引导签名；HdrS 只出现在
	// Linux setup header，普通 DOS/EFI 程序不会有，故与分支 B 口径同样严格。
	if n < 0x208 {
		return false
	}
	var hdrs [4]byte
	if _, err := r.ReadAt(hdrs[:], off+0x202); err != nil {
		return false
	}
	if string(hdrs[:]) == "HdrS" {
		var boot [2]byte
		if _, err := r.ReadAt(boot[:], off+0x1FE); err == nil && boot[0] == 0x55 && boot[1] == 0xAA {
			var ver [1]byte
			if _, err := r.ReadAt(ver[:], off+0x206); err == nil && ver[0] >= 10 {
				return true
			}
		}
		return false
	}
	// setup_version 位于 0x206；要求文件至少覆盖到 0x207（按约定取 0x208）。
	if n < 0x208 {
		return false
	}
	// (B1) MZ 魔数
	var mz [2]byte
	if _, err := r.ReadAt(mz[:], off); err != nil || mz[0] != 'M' || mz[1] != 'Z' {
		return false
	}
	// (B2) e_lfanew：合理范围 [0x40, min(0x1000, n-4)]，防乱跳越界
	var lfa [4]byte
	if _, err := r.ReadAt(lfa[:], off+0x3C); err != nil {
		return false
	}
	e := binary.LittleEndian.Uint32(lfa[:])
	if e < 0x40 || e > 0x1000 || int64(e) > n-4 {
		return false
	}
	// (B3) PE\0\0 签名
	var pe [4]byte
	if _, err := r.ReadAt(pe[:], off+int64(e)); err != nil || string(pe[:]) != "PE\x00\x00" {
		return false
	}
	// (B4) bzImage 引导签名 55 AA
	var boot [2]byte
	if _, err := r.ReadAt(boot[:], off+0x1FE); err != nil || boot[0] != 0x55 || boot[1] != 0xAA {
		return false
	}
	// (B5) setup_version >= 10：现代 setup header（2.10+，覆盖主流 4.x/5.x/6.x）。
	// 过低的版本通常是普通 DOS/PE 程序而非 Linux bzImage。
	var ver [1]byte
	if _, err := r.ReadAt(ver[:], off+0x206); err != nil || ver[0] < 10 {
		return false
	}
	return true
}

// kernelRank 给候选产物打分：目录优先（images/pxeboot > isolinux > 根目录），
// 文件名精确等于 vmlinuz 再加分；kernelOK（裸 ELF64 或 bzImage/EFI stub）是
// 硬门槛，非合法内核镜像直接大幅扣分为负。
// 仅用于挑选，绝不把 ISO 内目录路径带进输出文件名。
func kernelRank(dir, name string, kernelOK bool) int {
	score := 0
	d := strings.ToLower(dir)
	switch {
	case strings.Contains(d, "images/pxeboot"):
		score += 40
	case strings.Contains(d, "boot/x86_64/loader"):
		// SUSE 的 kernel/initrd 放在 boot/x86_64/loader，优先于任意根目录文件。
		score += 35
	case strings.Contains(d, "isolinux"):
		score += 30
	case d == "":
		score += 10
	}
	if strings.EqualFold(name, "vmlinuz") || strings.EqualFold(name, "linux") {
		score += 5
	}
	if kernelOK {
		score += 100
	} else {
		score -= 1000
	}
	return score
}

// ParseISO9660 校验 PVD（sector 16，type=1，CD001）并走根目录记录递归
// （有界深度 ≤8、有界文件数 ≤256、extent 去重防环），定位 vmlinuz / initrd。
// 非 ISO9660 / 损坏 / 截断 → errNotISO（由 ImportISO 归一 T-80）。
func ParseISO9660(r io.ReaderAt, size int64) (*ISOVolume, error) {
	if r == nil || size < isoPVDOffset+isoSector {
		return nil, errNotISO
	}
	pvd := make([]byte, isoSector)
	if _, err := r.ReadAt(pvd, isoPVDOffset); err != nil {
		return nil, errNotISO
	}
	if pvd[0] != 1 || string(pvd[1:6]) != "CD001" || pvd[6] != 1 {
		return nil, errNotISO
	}
	bs := int64(binary.LittleEndian.Uint16(pvd[128:130]))
	if bs < 512 || bs > 65536 || bs%512 != 0 {
		return nil, errNotISO
	}
	volSpace := int64(binary.LittleEndian.Uint32(pvd[80:84]))
	if volSpace > 0 && volSpace*bs > size+bs {
		// 卷声明大于实际输入：容忍（合成镜像常不填全），但不据此越界读取。
		_ = volSpace
	}
	root := pvd[156:190]
	rootExtent, rootLen, ok := parseDirHeader(root)
	if !ok {
		return nil, errNotISO
	}
	v := &ISOVolume{r: r, size: size, blockSize: bs, files: make([]isoFile, 0, 4)}
	v.pvdRoot, v.pvdRootLen = rootExtent, rootLen
	v.volumeID = strings.TrimSpace(string(pvd[40:72]))
	v.parseJolietVolume()
	visited := make(map[uint32]bool)
	v.walk(rootExtent, rootLen, "", 0, visited)
	return v, nil
}

// parseJolietVolume 扫描 PVD 之后的卷描述符序列，找 type=2（Joliet）SVD 并
// 记录其根目录 extent/length。只接受 magic=CD001/version=1/逻辑块大小与 PVD
// 一致的描述符；type=255 终止符立即结束扫描。找不到时静默降级（v.hasJoliet=false），
// 不影响 vmlinuz/initrd 的既有提取。
func (v *ISOVolume) parseJolietVolume() {
	for lba := isoSVDStartSector; lba < isoSVDStartSector+isoMaxSVDScan; lba++ {
		off := int64(lba) * v.blockSize
		if off < 0 || off+isoSector > v.size {
			return
		}
		// 卷描述符恒为 2048B，独立于逻辑块大小。
		vd := make([]byte, isoSector)
		if _, err := v.r.ReadAt(vd, off); err != nil {
			return
		}
		switch vd[0] {
		case 2: // Joliet SVD
			if string(vd[1:6]) != "CD001" || vd[6] != 1 {
				continue
			}
			if int64(binary.LittleEndian.Uint16(vd[128:130])) != v.blockSize {
				continue
			}
			if rootExtent, rootLen, ok := parseDirHeader(vd[156:190]); ok {
				v.hasJoliet, v.jolietRoot, v.jolietRootLen = true, rootExtent, rootLen
				return
			}
		case 255: // volume descriptor set terminator
			return
		}
	}
}

func parseDirHeader(rec []byte) (uint32, uint32, bool) {
	if len(rec) < 33 || int(rec[0]) < 33 {
		return 0, 0, false
	}
	extent := binary.LittleEndian.Uint32(rec[2:6])
	length := binary.LittleEndian.Uint32(rec[10:14])
	return extent, length, true
}

// walk 递归解析目录记录区，只收集白名单文件，遇到符号链接/异常一律跳过（不 panic）。
func (v *ISOVolume) walk(extent, length uint32, dir string, depth int, visited map[uint32]bool) {
	if depth > isoMaxWalkDepth || length == 0 || length > isoMaxDirBytes || len(v.files) >= isoMaxFiles {
		return
	}
	if visited[extent] {
		return
	}
	visited[extent] = true
	off := int64(extent) * v.blockSize
	if off < 0 || off+int64(length) > v.size {
		return
	}
	buf := make([]byte, length)
	if _, err := v.r.ReadAt(buf, off); err != nil {
		return
	}
	for i := 0; i+33 <= len(buf); {
		L := int(buf[i])
		if L == 0 {
			// 扇区填充：跳到下一个逻辑块边界
			step := int(v.blockSize)
			next := ((i / step) + 1) * step
			if next <= i || next > len(buf) {
				break
			}
			i = next
			continue
		}
		if L < 33 || L > isoMaxRecordSize || i+L > len(buf) {
			break
		}
		rec := buf[i : i+L]
		ext := binary.LittleEndian.Uint32(rec[2:6])
		dlen := binary.LittleEndian.Uint32(rec[10:14])
		flags := rec[25]
		idLen := int(rec[32])
		if 33+idLen > L {
			i += L
			continue
		}
		id := string(rec[33 : 33+idLen])
		isDir := flags&0x02 != 0
		isDot := idLen == 1 && (id[0] == 0x00 || id[0] == 0x01)
		switch {
		case isDir && !isDot && dlen > 0:
			// 保留 ISO 原始大小写与斜杠分层；仅作打分依据，不参与输出路径拼接。
			child := id
			if dir != "" {
				child = dir + "/" + id
			}
			v.walk(ext, dlen, child, depth+1, visited)
		case !isDir && !isDot:
			if safe, ok := safeArtifactName(id); ok {
				v.files = append(v.files, isoFile{
					name: safe, dir: dir, kind: artifactKind(safe), extent: ext, length: dlen,
				})
			}
		}
		i += L
	}
}

// ExtractKernel 把白名单产物写入固定输出目录 <outDir>/<sha256前12>/<name>，
// 原子落盘 + SHA256 校验；失败不落半成品。
//
// 两阶段：先在内存中从全部候选中各选 1 个最佳 kernel / initrd（kernel 必须是
// 合法内核镜像：裸 ELF64 或 bzImage/EFI stub，按 kernelRank 的目录+文件名优先级
// 挑唯一最佳），再只对选中的落盘。旧逻辑把所有 VMLINUZ 同名文件全部落盘，
// 可能让非内核的同名文件被当成内核交付 iPXE；现在非合法内核镜像一律判 T-81。
// initrd 不做魔数校验（现网 initrd 常见 xz/gzip 魔数），缺失不强求。
//
// RHEL8/CentOS8/麒麟 V10 系还需 stage2 安装树：额外挑选 1 个 install.img
// （stage2，squashfs，不做 ELF 魔数校验，优先 IMAGES 目录）与 1 个 .treeinfo
// （treeinfo，优先根目录）。二者缺失不强求（Debian/Ubuntu 等 ISO 没有这两项），
// 缺失时静默跳过，保证旧 ISO 仍可导入。
// 若 v.outSHA12 非空（ImportISO 注入整盘 ISO 摘要前缀），四类产物共用同一棵
// iso/<sha12>/ 安装树：.treeinfo 在根，install.img 在 images/ 子目录（与
// .treeinfo 的 mainimage 相对路径一致），可供 dracut 作为安装树 URL。
func (v *ISOVolume) ExtractKernel(outDir string, max int64) ([]Artifact, error) {
	if v == nil || len(v.files) == 0 {
		return nil, NewErr(CodeKernelMissing)
	}
	if max <= 0 {
		max = defaultISOMaxBytes
	}

	// 阶段1：只选不写。每个候选先做越界/超限校验（沿用旧语义），再按 kind 分流。
	var bestKernel, bestInitrd, bestStage2, bestTreeinfo *isoFile
	bestKernelRank, bestInitrdRank := 0, 0
	for i := range v.files {
		f := &v.files[i]
		off := int64(f.extent) * v.blockSize
		n := int64(f.length)
		if off < 0 || n < 0 || off+n > v.size || n > max {
			return nil, NewErr(CodeISOBad) // 越界 / 超限
		}
		switch f.kind {
		case "kernel":
			rank := kernelRank(f.dir, f.name, isKernelImage(v.r, off, n))
			if rank > bestKernelRank {
				bestKernelRank, bestKernel = rank, f
			}
		case "initrd":
			rank := kernelRank(f.dir, f.name, true) // initrd 不读魔数
			if rank > bestInitrdRank {
				bestInitrdRank, bestInitrd = rank, f
			}
		case "stage2":
			// install.img 是 squashfs：不做 ELF 魔数校验、不参与 kernelRank 打分。
			// 优先 IMAGES 目录（麒麟实测在 IMAGES/INSTALL.IMG;1），否则取首个。
			fd, bd := strings.ToLower(f.dir), ""
			if bestStage2 != nil {
				bd = strings.ToLower(bestStage2.dir)
			}
			if bestStage2 == nil ||
				(strings.Contains(fd, "images") && !strings.Contains(bd, "images")) {
				bestStage2 = f
			}
		case "treeinfo":
			// 根目录优先；任意目录的 .treeinfo 均可作为安装树标识。
			if bestTreeinfo == nil || (f.dir == "" && bestTreeinfo.dir != "") {
				bestTreeinfo = f
			}
		}
	}
	// 非合法内核镜像的 kernelRank 为负，不会入选；没有任何合法 kernel → T-81。
	if bestKernel == nil || bestKernelRank < 0 {
		return nil, NewErr(CodeKernelMissing)
	}
	selected := make([]*isoFile, 0, 4)
	selected = append(selected, bestKernel)
	if bestInitrd != nil {
		selected = append(selected, bestInitrd)
	}
	if bestStage2 != nil {
		selected = append(selected, bestStage2)
	}
	if bestTreeinfo != nil {
		selected = append(selected, bestTreeinfo)
	}

	// 阶段2：只对选中的产物落盘（1 kernel + 可选 1 initrd + 可选 stage2/treeinfo）。
	out := make([]Artifact, 0, len(selected))
	for _, f := range selected {
		off := int64(f.extent) * v.blockSize
		n := int64(f.length)
		sr := io.NewSectionReader(v.r, off, n)
		// 第一遍：流式计算 sha256（不落盘）
		h := sha256.New()
		if _, err := io.Copy(h, io.LimitReader(sr, max)); err != nil {
			return nil, NewErr(CodeISOBad)
		}
		sum := hex.EncodeToString(h.Sum(nil))
		prefix := sum[:12]
		if v.outSHA12 != "" {
			// 与整盘 ISO 共用 sha12 安装树：treeinfo 在根、install.img 在
			// images/ 子目录，resolveInstallURL 才能给出可 dracut 挂载的 URL。
			prefix = v.outSHA12
		}
		dir := filepath.Join(outDir, prefix)
		if err := ensureDir(dir); err != nil {
			return nil, NewErr(CodeISOBad)
		}
		// stage2 必须落在 images/install.img：麒麟/RHEL8 的 .treeinfo 里
		// [stage2] mainimage = images/install.img，dracut 会按该相对路径请求
		// <安装树URL>/images/install.img。若扁平落盘为 <sha>/install.img 必 404。
		// 其余产物（vmlinuz/initrd/.treeinfo）沿用 <sha>/<name> 不变。
		relName := f.name
		if f.kind == "stage2" {
			// 两种 stage2 布局必须与各自 .treeinfo 的 [stage2] mainimage 一致：
			//   - RHEL8/RHEL9/麒麟：images/install.img
			//   - CentOS 7：LiveOS/squashfs.img
			// dracut 按 mainimage 的相对路径请求 <安装树URL>/<mainimage>，落错目录必 404。
			sub := "images"
			if f.name == "squashfs.img" {
				sub = "LiveOS"
			}
			relName = sub + "/" + f.name
			if err := ensureDir(filepath.Join(dir, sub)); err != nil {
				return nil, NewErr(CodeISOBad)
			}
		}
		dest, err := safeJoin(dir, relName)
		if err != nil {
			return nil, errISOTravers
		}
		// 第二遍：原子落盘并复核摘要
		sr2 := io.NewSectionReader(v.r, off, n)
		got, err := atomicWrite(dest, sr2, max)
		if err != nil {
			return nil, NewErr(CodeISOBad)
		}
		if !strings.EqualFold(got, sum) {
			_ = os.Remove(dest)
			return nil, NewErr(CodeISOBad)
		}
		out = append(out, Artifact{
			Name: relName, Kind: f.kind, Size: n, SHA256: sum, Path: dest,
		})
	}
	return out, nil
}

// ---- Joliet 仓库解包（repodata / Packages）----
//
// 麒麟 V10 SP3 等 ISO 同时带 ISO9660 基础卷（type1，8.3 大写截断名）与 Joliet
// 卷（type2，UCS-2 BE 长名）。repomd.xml 的 <location href> 用的是 Joliet 长名，
// Anaconda/DNF 按 href 逐字节请求；用 8.3 名落盘必 404。故仓库文件必须从 Joliet
// 卷取名，extent/length 两卷指向同一数据，取哪个都一样。

// decodeJolietName 把目录记录文件标识（UCS-2 BE）解成字符串并去 ISO 版本后缀。
// idlen 为奇数时首字节是 ISO9660:1999 扩展标记（0x00/0x01），剥掉再解码；
// 偶数时首字节 0x00 是 ASCII 字符的高位字节，绝不能剥（否则 "repodata" 变乱码）。
func decodeJolietName(raw []byte) (string, bool) {
	if len(raw) == 0 || len(raw) > 255 {
		return "", false
	}
	b := raw
	if len(b)%2 != 0 {
		if b[0] != 0x00 && b[0] != 0x01 {
			return "", false
		}
		b = b[1:]
	}
	if len(b) == 0 || len(b)%2 != 0 {
		return "", false
	}
	b = stripJolietVersion(b)
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		u = append(u, binary.BigEndian.Uint16(b[i:i+2]))
	}
	name := string(utf16.Decode(u))
	name = strings.TrimSuffix(name, ".")
	return name, name != ""
}

// stripJolietVersion 去文件标识的 ;N 版本后缀。Joliet 实现里 ;N 既有跟在
// UCS-2 名后的 ASCII 单字节写法，也有整体 UCS-2 BE 写法；必须在解码前剥离，
// 否则 ASCII 的 ";1" 会和前一个 0x00 高位字节配成一个 CJK 字符而残留。
// RPM/repodata 文件名不含分号，按首个 ; 截断是安全的。
func stripJolietVersion(b []byte) []byte {
	for i := 0; i+1 < len(b); i++ {
		if b[i] == ';' && b[i+1] >= '0' && b[i+1] <= '9' {
			return b[:i]
		}
	}
	for i := 0; i+3 < len(b); i++ {
		if b[i] == 0x00 && b[i+1] == ';' && b[i+2] == 0x00 &&
			b[i+3] >= '0' && b[i+3] <= '9' {
			return b[:i]
		}
	}
	return b
}

// safeRepoName 只放行 RPM / repodata 常见的可打印 ASCII 单文件名。
// 关键：大小写必须原样保留——repomd.xml 的 href 与 primary.xml 里的 RPM 名
// 逐字节精确（实测存在 CUnit-2.1.3-...rpm 这类大写包名），任何 ToLower 必 404。
func safeRepoName(name string) (string, bool) {
	if name == "" || len(name) > 255 || name == "." || name == ".." ||
		strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		return "", false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if c < 0x21 || c > 0x7E { // 可打印 ASCII：排除控制字符与空格
			return "", false
		}
	}
	return name, true
}

// jolietListDir 列出一个 Joliet 目录的项。有界：单目录区 ≤8MiB、单记录 ≤4096；
// 扇区填充（L=0）跳到下一逻辑块边界；坏记录跳过而不是 panic。
func (v *ISOVolume) jolietListDir(extent, length uint32) []jolietDirEntry {
	if length == 0 || length > isoRepoMaxDirBytes {
		return nil
	}
	off := int64(extent) * v.blockSize
	if off < 0 || off+int64(length) > v.size {
		return nil
	}
	buf := make([]byte, length)
	if _, err := v.r.ReadAt(buf, off); err != nil {
		return nil
	}
	out := make([]jolietDirEntry, 0, 16)
	for i := 0; i+33 <= len(buf); {
		L := int(buf[i])
		if L == 0 { // 扇区填充
			step := int(v.blockSize)
			next := ((i / step) + 1) * step
			if next <= i || next > len(buf) {
				break
			}
			i = next
			continue
		}
		if L < 33 || L > isoMaxRecordSize || i+L > len(buf) {
			break
		}
		rec := buf[i : i+L]
		idLen := int(rec[32])
		if 33+idLen > L {
			i += L
			continue
		}
		if name, ok := decodeJolietName(rec[33 : 33+idLen]); ok {
			out = append(out, jolietDirEntry{
				name:   name,
				isDir:  rec[25]&0x02 != 0,
				extent: binary.LittleEndian.Uint32(rec[2:6]),
				length: binary.LittleEndian.Uint32(rec[10:14]),
			})
		}
		i += L
	}
	return out
}

// jolietDirKind 把 Joliet 末段目录名映射到产物 kind：
// repodata/Packages 沿用仓库解包既有口径，sources/ 下只收 WIM 白名单文件。
func jolietDirKind(seg string) string {
	switch strings.ToLower(seg) {
	case "repodata":
		return "repodata"
	case "packages":
		return "repo-package"
	case "sources":
		return "wim"
	default:
		return ""
	}
}

// jolietEntriesUnder 是仓库解包原语的通用版：沿 Joliet 卷按 paths 逐段匹配
// 目录名（忽略大小写），递归列出最终目录下的全部文件，单目录 ≤8MiB、
// 总数 ≤8192、深度 ≤8、路径命中数 ≤64、extent 去重防环。
// 复用 jolietListDir / decodeJolietName / safeRepoName 与既有 repoEntry 结构，
// 未命中/越界/不安全名一律跳过（不 panic、不阻断整个导入）。
//
// jolietRepoEntries 与 WIM 提取共用本函数：前者传 "repodata"/"Packages"，
// 后者传 "sources"；kind 由末段目录决定，sources 下的文件名还必须过
// safeWIMName（大小写归一为小写）。无 Joliet 卷的 ISO 优雅降级返回 nil。
func (v *ISOVolume) jolietEntriesUnder(paths ...string) []repoEntry {
	entries, _ := v.jolietEntriesUnderLimited(paths...)
	return entries
}

// jolietEntriesUnderLimited 与 jolietEntriesUnder 同口径，额外返回是否撞上
// isoRepoMaxEntries 总上限。命中上限时导入仍按旧语义截断，但调用方必须把
// 截断事实写进导入 Summary，避免 8,192 项时代「包被静默丢掉、装机 404」重演。
func (v *ISOVolume) jolietEntriesUnderLimited(paths ...string) ([]repoEntry, bool) {
	return v.jolietEntriesUnderLimit(isoRepoMaxEntries, paths...)
}

// jolietEntriesUnderLimit 是带可注入上限的内部实现：生产路径恒传 isoRepoMaxEntries，
// 单测用较小上限验证「撞上限时返回 truncated=true」且不丢已有项。
func (v *ISOVolume) jolietEntriesUnderLimit(limit int, paths ...string) ([]repoEntry, bool) {
	if v == nil || !v.hasJoliet || len(paths) == 0 || limit <= 0 {
		return nil, false
	}
	dirs := []jolietDirEntry{{isDir: true, extent: v.jolietRoot, length: v.jolietRootLen}}
	visitedDir := make(map[uint32]bool)
	for _, seg := range paths {
		if seg == "" {
			return nil, false
		}
		next := make([]jolietDirEntry, 0, 4)
		for _, d := range dirs {
			for _, e := range v.jolietListDir(d.extent, d.length) {
				if !e.isDir || !strings.EqualFold(e.name, seg) || visitedDir[e.extent] {
					continue
				}
				visitedDir[e.extent] = true
				next = append(next, e)
				if len(next) >= isoJolietMaxDirs {
					break
				}
			}
			if len(next) >= isoJolietMaxDirs {
				break
			}
		}
		if len(next) == 0 {
			return nil, false
		}
		dirs = next
	}
	kind := jolietDirKind(paths[len(paths)-1])
	entries := make([]repoEntry, 0, 512)
	visited := make(map[uint32]bool)
	truncated := false
	var walk func(e jolietDirEntry, depth int)
	walk = func(e jolietDirEntry, depth int) {
		if depth > isoMaxWalkDepth || visited[e.extent] {
			return
		}
		visited[e.extent] = true
		for _, child := range v.jolietListDir(e.extent, e.length) {
			if len(entries) >= limit {
				truncated = true
				return
			}
			if child.isDir {
				walk(child, depth+1)
				continue
			}
			off := int64(child.extent) * v.blockSize
			if off < 0 || child.length == 0 || off+int64(child.length) > v.size {
				continue
			}
			name, ok := safeRepoName(child.name)
			if !ok {
				continue // 不安全文件名：跳过该项，不阻断整个导入
			}
			if kind == "wim" {
				wname, wok := safeWIMName(name)
				if !wok {
					continue // sources/ 下非 WIM 文件不参与提取
				}
				name = wname
			}
			entries = append(entries, repoEntry{
				name: name, kind: kind, extent: child.extent, length: child.length,
			})
		}
	}
	for _, d := range dirs {
		walk(d, 0)
	}
	return entries, truncated
}

// jolietRepoEntries 从 Joliet 根目录定位 repodata / Packages，复用通用路径
// 遍历原语；两目录合计仍受 isoRepoMaxEntries 总上限约束（保持旧语义）。
//
// RHEL6 世代（Oracle Linux 6 / CentOS 6 / RHEL6 DVD）的仓库布局与 RHEL7/8 不同：
// 根目录 repodata 只有空目录、没有 repomd.xml，真实元数据在 variant 子目录里
// （`.treeinfo` 的 `[variant-Server] repository = Server/repodata`），而 RPM 仍在
// 根 Packages/（.treeinfo 的 `packagedir = Packages`）。若只扫根 repodata，
// 导入后完全没有仓库元数据，anaconda 必报 "Error setting up base repository"。
// 因此：根 repodata 无 repomd.xml 时，按 .treeinfo 登记的 variant 仓库路径回退，
// 且仍落盘为安装树根 repodata/（与根 Packages/ 平级），符合 primary.xml 里
// `<location href="Packages/...">` 的相对基准。
func (v *ISOVolume) jolietRepoEntries() ([]repoEntry, bool) {
	if v == nil || !v.hasJoliet {
		return nil, false
	}
	out := make([]repoEntry, 0, 512)
	rootRepo, truncated := v.jolietEntriesUnderLimited("repodata")
	hasRepomd := false
	for i := range rootRepo {
		if strings.EqualFold(rootRepo[i].name, "repomd.xml") {
			hasRepomd = true
			break
		}
	}
	if !hasRepomd {
		for _, segs := range v.variantRepoPaths() {
			entries, entriesTruncated := v.jolietEntriesUnderLimited(segs...)
			ok := false
			for i := range entries {
				if strings.EqualFold(entries[i].name, "repomd.xml") {
					ok = true
					break
				}
			}
			if ok {
				rootRepo = entries
				truncated = truncated || entriesTruncated
				break
			}
		}
	}
	out = append(out, rootRepo...)
	if len(out) >= isoRepoMaxEntries {
		return out[:isoRepoMaxEntries], true
	}
	packages, packagesTruncated := v.jolietEntriesUnderLimited("Packages")
	truncated = truncated || packagesTruncated
	if remain := isoRepoMaxEntries - len(out); len(packages) > remain {
		packages = packages[:remain]
		truncated = true
	}
	out = append(out, packages...)
	return out, truncated
}

// variantRepoPaths 读 Joliet 根 `.treeinfo`，取出所有
// `repository = <a>/<b>` 的目录段（RHEL6 variant 仓库，如 Server/repodata）。
// 只接受 1~2 段、每段过 safeRepoName 的相对路径；解析失败/无该行返回 nil，
// 调用方按「根 repodata」既有行为处理（RHEL7/8/麒麟 的 .treeinfo 无此键，零影响）。
func (v *ISOVolume) variantRepoPaths() [][]string {
	ti := v.jolietRootFile(".treeinfo")
	if ti == nil || ti.length == 0 || int64(ti.length) > 1<<20 {
		return nil
	}
	sr := io.NewSectionReader(v.r, int64(ti.extent)*v.blockSize, int64(ti.length))
	data, err := io.ReadAll(io.LimitReader(sr, 1<<20))
	if err != nil {
		return nil
	}
	return parseTreeInfoRepositories(data)
}

// parseTreeInfoRepositories 从 .treeinfo 文本里取出 variant 仓库目录段。
// 只接受 `repository = a/b`（1~3 段、每段过 safeRepoName 的相对路径）。
func parseTreeInfoRepositories(data []byte) [][]string {
	var out [][]string
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if i := strings.IndexByte(line, '='); i > 0 {
			k := strings.TrimSpace(line[:i])
			if k != "repository" {
				continue
			}
		} else {
			continue
		}
		val := strings.TrimSpace(line[strings.IndexByte(line, '=')+1:])
		// 绝对路径（/x/y）与穿越段一律拒绝：这里只接受安装树内的相对目录。
		if strings.HasPrefix(val, "/") || strings.Contains(val, "..") || strings.Contains(val, "//") {
			continue
		}
		var segs []string
		for _, seg := range strings.Split(val, "/") {
			seg = strings.TrimSpace(seg)
			if seg == "" || seg == "." {
				continue
			}
			if _, ok := safeRepoName(seg); !ok {
				segs = nil
				break
			}
			segs = append(segs, seg)
		}
		if len(segs) < 2 || len(segs) > 3 {
			continue
		}
		out = append(out, segs)
	}
	return out
}

// ---- EL8 世代「平级多仓」布局（UOS 20 / 未来同类介质）----
//
// UOS 20 的安装树根既没有 repodata/ 也没有 Packages/，仓库被拆成平级目录：
//   BaseOS/{repodata,Packages}、AppStream/{repodata,Packages}，
//   以及 kernel510/、kernel419/ 这类「包直接放在变体目录根」的内核仓。
// 旧逻辑只认根仓库（或 RHEL6 的 variant 仓库回退），对这类介质解不出任何包，
// 现场表现为 anaconda 报 "Error setting up base repository"、软件选择空。
//
// 落盘路径必须与 anaconda 按 .treeinfo 推导出的 repo baseurl 一致：
//   <安装树>/BaseOS/repodata/repomd.xml、<安装树>/BaseOS/Packages/xxx.rpm
// 因此这里保持一层目录，不做扁平化（扁平化会让两个仓的 RPM 混在一个 Packages）。

// treeVariantRepo 描述 .treeinfo 里一个 variant 的仓库布局。
type treeVariantRepo struct {
	Dir    string // 仓库目录（安装树根下一级，如 BaseOS / AppStream / kernel510）
	PkgDir string // 包目录（相对 Dir；空表示包直接放在 Dir 根，如 kernel510）
}

// parseTreeInfoVariantRepos 解析 .treeinfo 的 [variant-*] 段，取出 repository /
// packages。只有声明了 repository 的变体才会被 anaconda 当仓库加载，故以它为键。
func parseTreeInfoVariantRepos(data []byte) []treeVariantRepo {
	var out []treeVariantRepo
	inVariant := false
	repo, pkgs := "", ""
	flush := func() {
		if !inVariant {
			return
		}
		if dir := normalizeVariantRepoDir(repo); dir != "" {
			out = append(out, treeVariantRepo{Dir: dir, PkgDir: normalizeVariantPkgDir(dir, pkgs)})
		}
		repo, pkgs = "", ""
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			flush()
			sec := strings.ToLower(strings.TrimSpace(line[1 : len(line)-1]))
			inVariant = strings.HasPrefix(sec, "variant-")
			continue
		}
		if !inVariant {
			continue
		}
		i := strings.IndexByte(line, '=')
		if i <= 0 {
			continue
		}
		switch strings.TrimSpace(line[:i]) {
		case "repository":
			repo = strings.TrimSpace(line[i+1:])
		case "packages":
			pkgs = strings.TrimSpace(line[i+1:])
		}
	}
	flush()
	return out
}

// normalizeVariantRepoDir 把 repository 值规整成安装树根下的一级目录名。
// 只接受一层目录（允许末尾 /repodata，如 RHEL6 的 Server/repodata）；
// 更深的嵌套一律拒绝——落盘路径必须是可控的一级目录，绝不拼出树外路径。
func normalizeVariantRepoDir(v string) string {
	v = strings.TrimSpace(strings.ReplaceAll(v, "\\", "/"))
	v = strings.TrimSuffix(strings.TrimSuffix(v, "/"), "/repodata")
	if v == "" || strings.Contains(v, "/") || v == "." || v == ".." {
		return ""
	}
	if _, ok := safeRepoName(v); !ok {
		return ""
	}
	return v
}

// normalizeVariantPkgDir 把 packages 值规整成相对仓库目录的包目录。
// packages 等于仓库目录本身（kernel510）时返回空串，表示包就在目录根。
func normalizeVariantPkgDir(dir, packages string) string {
	p := strings.TrimSpace(strings.ReplaceAll(packages, "\\", "/"))
	p = strings.TrimSuffix(p, "/")
	if p == "" || strings.EqualFold(p, dir) {
		return ""
	}
	if strings.HasPrefix(p, dir+"/") {
		p = p[len(dir)+1:]
	}
	if p == "" || strings.Contains(p, "/") || strings.Contains(p, "..") {
		return ""
	}
	if _, ok := safeRepoName(p); !ok {
		return ""
	}
	return p
}

// layeredRepos 返回需要按「平级多仓」布局单独落盘的仓库清单。
//
// 只在「根安装树本身没有任何可用仓库」时启用（根无 Packages 项、根 repodata 无
// repomd.xml）：RHEL6/7/8、麒麟 V10 的根 Packages/ 或根 repodata/ 有内容，
// 继续走既有单仓语义，落盘路径与产物逐字不变。
func (v *ISOVolume) layeredRepos() []treeVariantRepo {
	if v == nil || !v.hasJoliet {
		return nil
	}
	if len(v.jolietEntriesUnder("Packages")) > 0 {
		return nil
	}
	for _, e := range v.jolietEntriesUnder("repodata") {
		if strings.EqualFold(e.name, "repomd.xml") {
			return nil
		}
	}
	ti := v.jolietRootFile(".treeinfo")
	if ti == nil || ti.length == 0 || int64(ti.length) > 1<<20 {
		return nil
	}
	sr := io.NewSectionReader(v.r, int64(ti.extent)*v.blockSize, int64(ti.length))
	data, err := io.ReadAll(io.LimitReader(sr, 1<<20))
	if err != nil {
		return nil
	}
	specs := parseTreeInfoVariantRepos(data)
	out := make([]treeVariantRepo, 0, len(specs))
	seen := make(map[string]bool, len(specs))
	for _, sp := range specs {
		key := strings.ToLower(sp.Dir)
		if seen[key] {
			continue
		}
		// 必须真有 repodata/repomd.xml，否则该仓对 anaconda 不可用，解开也没意义。
		meta := v.jolietEntriesUnder(sp.Dir, "repodata")
		hasRepomd := false
		for i := range meta {
			if strings.EqualFold(meta[i].name, "repomd.xml") {
				hasRepomd = true
				break
			}
		}
		if !hasRepomd {
			continue
		}
		seen[key] = true
		out = append(out, sp)
	}
	return out
}

// jolietRootDirByName 按名（忽略大小写）取 Joliet 根目录下的一级子目录项。
func (v *ISOVolume) jolietRootDirByName(name string) *jolietDirEntry {
	if v == nil || !v.hasJoliet || name == "" {
		return nil
	}
	for _, d := range v.jolietRootDirs() {
		if strings.EqualFold(d.name, name) {
			dd := d
			return &dd
		}
	}
	return nil
}

// jolietDirectRPMs 列出一级目录下「直接存放」的 RPM（不分层，packages 指向目录
// 自身的变体仓，如 UOS 的 kernel510/kernel419）。只收 .rpm 与安全名。
func (v *ISOVolume) jolietDirectRPMs(dir string) []repoEntry {
	d := v.jolietRootDirByName(dir)
	if d == nil {
		return nil
	}
	out := make([]repoEntry, 0, 64)
	for _, e := range v.jolietListDir(d.extent, d.length) {
		if e.isDir {
			continue
		}
		name, ok := safeRepoName(e.name)
		if !ok || !strings.HasSuffix(strings.ToLower(name), ".rpm") {
			continue
		}
		off := int64(e.extent) * v.blockSize
		if off < 0 || e.length == 0 || off+int64(e.length) > v.size {
			continue
		}
		out = append(out, repoEntry{name: name, kind: "repo-package", extent: e.extent, length: e.length})
		if len(out) >= isoRepoMaxEntries {
			break
		}
	}
	return out
}

// extractLayeredRepos 把平级多仓逐个落盘到 <base>/<Dir>/{repodata,<Packages>}，
// 落盘名与 Joliet 长名 / repomd.xml / primary.xml 里的真实名逐字节一致。
// 单个仓库解包失败直接报错退出（装到一半 404 比导入失败更难排查）。
func (v *ISOVolume) extractLayeredRepos(base string, max int64, specs []treeVariantRepo) ([]Artifact, error) {
	out := make([]Artifact, 0, 512)
	for _, sp := range specs {
		meta := v.jolietEntriesUnder(sp.Dir, "repodata")
		if len(meta) == 0 {
			continue
		}
		realNames := v.repomdRepodataNames(meta)
		written := make(map[string]bool, len(meta))
		for _, e := range meta {
			name := e.name
			if fixed, ok := realNames[strings.ToLower(name)]; ok {
				name = fixed
			}
			rel := sp.Dir + "/repodata/" + name
			if written[rel] || int64(e.length) > max {
				continue
			}
			written[rel] = true
			if err := v.writeEntry(filepath.Join(base, sp.Dir, "repodata"), name, e, "repodata", max, &out, rel); err != nil {
				return nil, err
			}
		}
		var pkgs []repoEntry
		if sp.PkgDir != "" {
			pkgs = v.jolietEntriesUnder(sp.Dir, sp.PkgDir)
		} else {
			pkgs = v.jolietDirectRPMs(sp.Dir)
		}
		if len(pkgs) == 0 {
			continue
		}
		// Joliet 名上限 64 字符：把被截断的 RPM 名还原成 primary.xml 里的真实名。
		short := make([]string, 0, len(pkgs))
		for i := range pkgs {
			short = append(short, pkgs[i].name)
		}
		fixed := matchTruncatedPackageNames(short, v.repomdPrimaryRealNames(meta))
		for _, p := range pkgs {
			name := p.name
			if f, ok := fixed[strings.ToLower(name)]; ok {
				name = f
			}
			rel := sp.Dir + "/" + name
			dir := filepath.Join(base, sp.Dir)
			if sp.PkgDir != "" {
				rel = sp.Dir + "/" + sp.PkgDir + "/" + name
				dir = filepath.Join(dir, sp.PkgDir)
			}
			if err := v.writeEntry(dir, name, p, "repo-package", max, &out, rel); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// volVolumeID 暴露 PVD 卷标（归类辅助信号，不参与输出路径拼接）。
func volVolumeID(v *ISOVolume) string {
	if v == nil {
		return ""
	}
	return v.volumeID
}

// volRootFileText 读 Joliet 根目录下指定小文件正文（.treeinfo / .discinfo），
// 供介质 OS 归类读取 product / variant / family 字段；读不到返回空串。
func volRootFileText(v *ISOVolume, name string) string {
	if v == nil {
		return ""
	}
	e := v.jolietRootFile(name)
	if e == nil || e.length == 0 || int64(e.length) > 1<<20 {
		return ""
	}
	sr := io.NewSectionReader(v.r, int64(e.extent)*v.blockSize, int64(e.length))
	b, err := io.ReadAll(io.LimitReader(sr, 1<<20))
	if err != nil {
		return ""
	}
	return string(b)
}

// volDiskInfo 读 Debian 系 ISO 根下 .disk/info 的小文本（卷标旁的可读版本信息）。
// volRootFileText 只能读根目录一级文件，.disk/info 是子目录，故单独按 Joliet
// 目录项查找。读不到 / 无 Joliet 时返回空串，不影响既有介质归类。
func volDiskInfo(v *ISOVolume) string {
	if v == nil || !v.hasJoliet {
		return ""
	}
	for _, e := range v.jolietEntriesUnder(".disk") {
		if !strings.EqualFold(e.name, "info") || e.length == 0 || int64(e.length) > 1<<20 {
			continue
		}
		sr := io.NewSectionReader(v.r, int64(e.extent)*v.blockSize, int64(e.length))
		b, err := io.ReadAll(io.LimitReader(sr, 1<<20))
		if err != nil {
			return ""
		}
		return string(b)
	}
	return ""
}

// volKernelPXEBoot 判断内核候选是否位于 RHEL 系引导目录（images/pxeboot 或 isolinux）。
func volKernelPXEBoot(v *ISOVolume) bool {
	if v == nil {
		return false
	}
	for i := range v.files {
		f := &v.files[i]
		if f.kind != "kernel" {
			continue
		}
		d := strings.ToLower(f.dir)
		if strings.Contains(d, "pxeboot") || strings.Contains(d, "isolinux") {
			return true
		}
	}
	return false
}

// jolietRootFile 在 Joliet 根目录按名（忽略大小写）取一个普通文件项。
// 只用于读 .treeinfo 这类小文件；不递归。
func (v *ISOVolume) jolietRootFile(name string) *repoEntry {
	if v == nil || !v.hasJoliet || name == "" {
		return nil
	}
	for _, e := range v.jolietListDir(v.jolietRoot, v.jolietRootLen) {
		if e.isDir || !strings.EqualFold(e.name, name) || e.length == 0 {
			continue
		}
		n, ok := safeRepoName(e.name)
		if !ok {
			continue
		}
		return &repoEntry{name: n, kind: "treeinfo", extent: e.extent, length: e.length}
	}
	return nil
}

// wimEntryUsable 判断 Joliet 目录项能否安全流式读取：
// 长度非 0 且 ≤max，extent 起止必须落在真实镜像范围内。
// install.wim 超过 4GiB 时 ISO9660 32 位长度字段可能截断/溢出/不可见，
// 这里一律判不可用，交给上层告警而不是让整个导入失败。
func wimEntryUsable(v *ISOVolume, e repoEntry, max int64) bool {
	if v == nil || e.kind != "wim" || e.length == 0 || int64(e.length) > max {
		return false
	}
	off := int64(e.extent) * v.blockSize
	return off >= 0 && off+int64(e.length) <= v.size
}

// hasBootWIM 是 ImportISO 的分流判据：Joliet sources/ 下存在可用的 boot.wim。
// 识别到 Windows ISO 才跳过 ExtractKernel 的 T-81 门禁，Linux ISO 路径逐字不变。
func (v *ISOVolume) hasBootWIM(max int64) bool {
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	for _, e := range v.jolietEntriesUnder("sources") {
		if e.name == "boot.wim" && wimEntryUsable(v, e, max) {
			return true
		}
	}
	return false
}

// extractInstallRepo 把 Joliet 卷的 repodata/ 与 Packages/ 全量解包到
// <outDir>/<outSHA12>/ 下，落盘名与 Joliet 长名逐字节一致（Anaconda 的命门）。
// 沿用 atomicWrite（临时文件 → 校验 → rename），每个文件登记真实 SHA256。
// 单文件 >max 或不安全名跳过；无 Joliet 卷 / outSHA12 为空（直接调用
// ExtractKernel 的测试）返回空集合，不影响内核提取与其它 ISO 导入。
func (v *ISOVolume) extractInstallRepo(outDir string, max int64) ([]Artifact, bool, error) {
	if v == nil || !v.hasJoliet || v.outSHA12 == "" {
		return []Artifact{}, false, nil
	}
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	entries, truncated := v.jolietRepoEntries()
	// EL8 世代平级多仓（UOS 20）：根仓库为空时按 .treeinfo 的 variant 仓库逐目录解包。
	layered := v.layeredRepos()
	if len(entries) == 0 && len(layered) == 0 {
		return []Artifact{}, truncated, nil
	}
	// Joliet 文件名上限 64 字符：CentOS 7 的 repodata 长名
	// "<sha256>-primary.xml.gz"（共 79 字符）在 Joliet 卷里被截成裸 sha256，
	// anaconda 按 repomd.xml 的 <location href> 请求原名 → 404，装机直接报
	// "Error setting up base repository"。用 repomd.xml 里的 checksum→href
	// 映射把落盘名还原成真实长名（checksum 与截断名逐字节相同，可安全配对）。
	realNames := v.repomdRepodataNames(entries)
	// SUSE 的 repodata 长名是「SHA512(128hex)-primary.xml.gz」（143 字符），
	// Joliet 截断后既不是 checksum 也不是完整名，checksum 映射对它无效。
	// 这里再按 repomd 声明的真实文件名做唯一前缀匹配（与 Packages 同一算法）。
	repodataFixed := matchTruncatedPackageNames(repoShortNames(entries, "repodata"), v.repomdRepodataRealNames(entries))
	// 同一个 64 字符上限也会截断 Packages/ 下的长名 RPM（CentOS 7 DVD 有 22 个，
	// 如 texlive-*、libvirt-daemon-driver-storage-*、subscription-manager-rhsm-*
	// 被截成不带 .rpm 尾缀的名字）。anaconda 按 primary.xml 的 <location href>
	// 取全名 → 404，yum 反复重试后报 "Error populating transaction"。
	// 用 primary.xml 的包名清单把截断名还原成真实长名。
	pkgNames := v.repomdPrimaryPackageNames(entries)
	base := filepath.Join(outDir, v.outSHA12)
	out := make([]Artifact, 0, len(entries))
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		sub := "repodata"
		if e.kind == "repo-package" {
			sub = "Packages"
		}
		name := e.name
		if sub == "repodata" {
			if fixed, ok := repodataFixed[strings.ToLower(name)]; ok {
				name = fixed
			} else if fixed, ok := realNames[strings.ToLower(name)]; ok {
				name = fixed
			}
		} else if fixed, ok := pkgNames[strings.ToLower(name)]; ok {
			name = fixed
		}
		rel := sub + "/" + name
		if seen[rel] {
			continue
		}
		seen[rel] = true
		if int64(e.length) > max {
			continue // 单文件超限：跳过，不阻断整盘导入
		}
		dir := filepath.Join(base, sub)
		if err := ensureDir(dir); err != nil {
			return nil, truncated, NewErr(CodeISOBad)
		}
		dest, err := safeJoin(dir, name)
		if err != nil {
			continue
		}
		sr := io.NewSectionReader(v.r, int64(e.extent)*v.blockSize, int64(e.length))
		sum, err := atomicWrite(dest, sr, max)
		if err != nil {
			return nil, truncated, NewErr(CodeISOBad)
		}
		out = append(out, Artifact{
			Name: rel, Kind: e.kind, Size: int64(e.length), SHA256: sum, Path: dest,
		})
	}
	// 附加仓库（RHEL6 addon / Oracle UEK4）：落盘路径与 anaconda 的
	// <安装树>/<addon>/repodata 约定一致；失败直接报错，避免装到一半 404。
	aux, auxErr := v.extractAuxRepos(base, max)
	if auxErr != nil {
		return nil, truncated, auxErr
	}
	out = append(out, aux...)
	// 平级多仓（UOS 20 的 BaseOS/AppStream/kernel*）：保持一级目录，不扁平化。
	if len(layered) > 0 {
		parts, err := v.extractLayeredRepos(base, max, layered)
		if err != nil {
			return nil, truncated, err
		}
		out = append(out, parts...)
	}
	return out, truncated, nil
}

// extractAuxRepos 把安装树根下的「附加仓库」目录（RHEL6 世代 addon repo）落盘到
// <base>/<dir>/repodata 与 <base>/<dir>/Packages，与 anaconda 访问的
// <repo>/<dir>/repodata/repomd.xml 路径一致。
//
// 现场证据（Oracle Linux 6.10）：anaconda 13 会自动追加一个 id 为
// `anaconda-UEK4` 的仓库，baseurl 为 <安装树>/UEK4/，即使 .treeinfo 的
// [addon-*] 段并没有列出 UEK4；该目录在 DVD 上是实体的（repodata 齐全，
// Packages 目录为空、RPM 实际放在根 Packages/，primary.xml 里的 href 却是
// Packages/xxx.rpm）。只落盘根 repodata 时，装机会停在
// "Cannot retrieve repository metadata (repomd.xml) for repository: anaconda-UEK4"。
// 因此这里按 .treeinfo 的 [addon-*] repository 与 UEK4 这类已知自动仓库，
// 把 repodata 原样落盘，并按 primary.xml 的 href 从根 Packages/ 复制对应 RPM。
func (v *ISOVolume) extractAuxRepos(base string, max int64) ([]Artifact, error) {
	dirs := v.auxRepoDirs()
	if len(dirs) == 0 {
		return nil, nil
	}
	rootPkgs := v.jolietEntriesUnder("Packages")
	pkgIndex := make(map[string]*repoEntry, len(rootPkgs))
	for i := range rootPkgs {
		if rootPkgs[i].kind == "repo-package" {
			pkgIndex[strings.ToLower(rootPkgs[i].name)] = &rootPkgs[i]
		}
	}
	out := make([]Artifact, 0, 64)
	for _, dir := range dirs {
		meta := v.jolietEntriesUnder(dir, "repodata")
		hasRepomd := false
		for i := range meta {
			if strings.EqualFold(meta[i].name, "repomd.xml") {
				hasRepomd = true
				break
			}
		}
		if !hasRepomd {
			continue
		}
		realNames := v.repomdRepodataNames(meta)
		written := make(map[string]bool)
		for _, e := range meta {
			name := e.name
			if fixed, ok := realNames[strings.ToLower(name)]; ok {
				name = fixed
			}
			rel := dir + "/repodata/" + name
			if written[rel] || int64(e.length) > max {
				continue
			}
			written[rel] = true
			if err := v.writeEntry(filepath.Join(base, dir, "repodata"), name, e, "repodata", max, &out, rel); err != nil {
				return nil, err
			}
		}
		// 按该仓库 primary.xml 的 href 复制 RPM（真实名字在 href 里，
		// Joliet 截断名不参与）。
		for _, name := range v.repomdPrimaryHrefNames(meta) {
			pkg, ok := pkgIndex[strings.ToLower(name)]
			if !ok {
				continue // 根 Packages 里没有：不阻断导入，交给现场按需补
			}
			rel := dir + "/Packages/" + name
			if written[rel] || int64(pkg.length) > max {
				continue
			}
			written[rel] = true
			if err := v.writeEntry(filepath.Join(base, dir, "Packages"), name, *pkg, "repo-package", max, &out, rel); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// writeEntry 把单个 Joliet 目录项落到 dir/name，并按 kind 登记产物。
// kind 由调用方给定：repodata 与 repo-package 在分发时都跳过哈希校验，
// 但种类必须如实登记（清单与页面都按 kind 分类展示）。
func (v *ISOVolume) writeEntry(dir, name string, e repoEntry, kind string, max int64, out *[]Artifact, rel string) error {
	if err := ensureDir(dir); err != nil {
		return NewErr(CodeISOBad)
	}
	dest, err := safeJoin(dir, name)
	if err != nil {
		return nil // 不安全名：跳过，不阻断
	}
	sr := io.NewSectionReader(v.r, int64(e.extent)*v.blockSize, int64(e.length))
	sum, err := atomicWrite(dest, sr, max)
	if err != nil {
		return NewErr(CodeISOBad)
	}
	*out = append(*out, Artifact{Name: rel, Kind: kind, Size: int64(e.length), SHA256: sum, Path: dest})
	return nil
}

// auxRepoDirs 选出安装树根下需要额外落盘的附加仓库目录：
//   - .treeinfo 的 [addon-*] repository 指名的目录；
//   - UEK4（Oracle Linux 6 anaconda 自动追加的仓库，.treeinfo 不声明）。
//
// 只接受根级目录名（safeRepoName），且该目录下必须真有 repodata/repomd.xml。
func (v *ISOVolume) auxRepoDirs() []string {
	declared := v.treeInfoAddonRepos()
	var dirs []string
	seen := make(map[string]bool)
	for _, d := range v.jolietRootDirs() {
		name := d.name
		if name == "" || seen[strings.ToLower(name)] {
			continue
		}
		switch strings.ToLower(name) {
		case "packages", "images", "isolinux", "efi", "repodata":
			continue
		}
		if !declared[strings.ToLower(name)] && !strings.EqualFold(name, "UEK4") {
			continue
		}
		if _, ok := safeRepoName(name); !ok {
			continue
		}
		seen[strings.ToLower(name)] = true
		dirs = append(dirs, name)
	}
	return dirs
}

// treeInfoAddonRepos 读 .treeinfo，返回所有 `[addon-*]` 段的 repository 目录名。
func (v *ISOVolume) treeInfoAddonRepos() map[string]bool {
	out := make(map[string]bool)
	ti := v.jolietRootFile(".treeinfo")
	if ti == nil || ti.length == 0 || int64(ti.length) > 1<<20 {
		return out
	}
	sr := io.NewSectionReader(v.r, int64(ti.extent)*v.blockSize, int64(ti.length))
	data, err := io.ReadAll(io.LimitReader(sr, 1<<20))
	if err != nil {
		return out
	}
	inAddon := false
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			inAddon = strings.HasPrefix(strings.ToLower(line), "[addon-")
			continue
		}
		if !inAddon {
			continue
		}
		i := strings.IndexByte(line, '=')
		if i <= 0 || strings.TrimSpace(line[:i]) != "repository" {
			continue
		}
		val := strings.TrimSpace(line[i+1:])
		if _, ok := safeRepoName(val); ok {
			out[strings.ToLower(val)] = true
		}
	}
	return out
}

// jolietRootDirs 列出 Joliet 根目录下的子目录项。
func (v *ISOVolume) jolietRootDirs() []jolietDirEntry {
	if v == nil || !v.hasJoliet {
		return nil
	}
	var out []jolietDirEntry
	for _, e := range v.jolietListDir(v.jolietRoot, v.jolietRootLen) {
		if e.isDir && e.extent != v.jolietRoot {
			out = append(out, e)
		}
	}
	return out
}

// repomdPrimaryHrefNames 从 repodata/repomd.xml 找到 primary.xml.gz，取出其
// `<location href="Packages/xxx.rpm">` 的文件名（去目录、过 safeRepoName）。
func (v *ISOVolume) repomdPrimaryHrefNames(entries []repoEntry) []string {
	var rmd *repoEntry
	for i := range entries {
		if entries[i].kind == "repodata" && strings.EqualFold(entries[i].name, "repomd.xml") {
			rmd = &entries[i]
			break
		}
	}
	if rmd == nil || rmd.length == 0 || int64(rmd.length) > 1<<20 {
		return nil
	}
	sr := io.NewSectionReader(v.r, int64(rmd.extent)*v.blockSize, int64(rmd.length))
	data, err := io.ReadAll(io.LimitReader(sr, 1<<20))
	if err != nil {
		return nil
	}
	var doc struct {
		Data []struct {
			Type     string `xml:"type,attr"`
			Checksum string `xml:"checksum"`
			Location struct {
				Href string `xml:"href,attr"`
			} `xml:"location"`
		} `xml:"data"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil
	}
	primary, primarySum := "", ""
	for _, d := range doc.Data {
		if d.Type == "primary" {
			primary = filepath.Base(strings.ReplaceAll(strings.TrimSpace(d.Location.Href), "\\", "/"))
			primarySum = strings.ToLower(strings.TrimSpace(d.Checksum))
			break
		}
	}
	if primary == "" {
		return nil
	}
	var ent *repoEntry
	for i := range entries {
		if entries[i].kind != "repodata" {
			continue
		}
		n := strings.ToLower(entries[i].name)
		// Joliet 把 "<sha256>-primary.xml.gz" 截成裸 sha256，故同时按
		// checksum 与「真实名的前缀」匹配。
		if n == strings.ToLower(primary) || (primarySum != "" && n == primarySum) ||
			(primarySum != "" && strings.HasPrefix(strings.ToLower(primary), n) && len(n) >= 32) {
			ent = &entries[i]
			break
		}
	}
	if ent == nil || ent.length == 0 || int64(ent.length) > 64<<20 {
		return nil
	}
	psr := io.NewSectionReader(v.r, int64(ent.extent)*v.blockSize, int64(ent.length))
	gz, err := gzip.NewReader(io.LimitReader(psr, 64<<20))
	if err != nil {
		return nil
	}
	defer gz.Close()
	text, err := io.ReadAll(io.LimitReader(gz, 128<<20))
	if err != nil {
		return nil
	}
	body := string(text)
	var names []string
	seen := make(map[string]bool)
	for {
		i := strings.Index(body, `href="Packages/`)
		if i < 0 {
			break
		}
		rest := body[i+len(`href="Packages/`):]
		j := strings.IndexByte(rest, '"')
		if j <= 0 {
			body = rest
			continue
		}
		if name, ok := safeRepoName(rest[:j]); ok && !seen[strings.ToLower(name)] {
			seen[strings.ToLower(name)] = true
			names = append(names, name)
		}
		body = rest[j:]
	}
	return names
}

// repomdRepodataNames 从 repodata/repomd.xml 取出 checksum → 真实文件名 的映射。
// 用途：Joliet 目录项名上限 64 字符，CentOS 7 的 repodata 长名（
// "<sha256>-primary.xml.gz" 等 79 字符）被截断成裸 sha256；落盘必须还原成
// repomd.xml 里 <location href> 的文件名，否则 anaconda 按 href 请求 404。
// 只读 repomd.xml 一个文件（<1MiB），无 IO 放大；解析失败返回 nil，退化为原名。
// repoShortNames 取出指定 kind 的落盘名，供前缀匹配还原截断长名。
func repoShortNames(entries []repoEntry, kind string) []string {
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.kind == kind {
			out = append(out, e.name)
		}
	}
	return out
}

// repomdRepodataRealNames 返回 repomd.xml 声明的真实文件名（basename）。
// 与 checksum 映射不同，它不假设截断名等于 checksum：SUSE 用 SHA512 长名
// （128hex + 后缀，共 143 字符），Joliet 只能截到上限，checksum 对不上，
// 必须靠「截断名是真实名的唯一前缀」还原。
func (v *ISOVolume) repomdRepodataRealNames(entries []repoEntry) []string {
	var rmd *repoEntry
	for i := range entries {
		if entries[i].kind == "repodata" && strings.EqualFold(entries[i].name, "repomd.xml") {
			rmd = &entries[i]
			break
		}
	}
	if rmd == nil || rmd.length == 0 || int64(rmd.length) > 1<<20 {
		return nil
	}
	sr := io.NewSectionReader(v.r, int64(rmd.extent)*v.blockSize, int64(rmd.length))
	data, err := io.ReadAll(io.LimitReader(sr, 1<<20))
	if err != nil {
		return nil
	}
	var doc struct {
		Data []struct {
			Location struct {
				Href string `xml:"href,attr"`
			} `xml:"location"`
		} `xml:"data"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil
	}
	out := make([]string, 0, len(doc.Data))
	for _, d := range doc.Data {
		href := strings.ReplaceAll(strings.TrimSpace(d.Location.Href), "\\", "/")
		if href == "" {
			continue
		}
		name := filepath.Base(href)
		if _, ok := safeRepoName(name); !ok {
			continue
		}
		out = append(out, name)
	}
	return out
}

func (v *ISOVolume) repomdRepodataNames(entries []repoEntry) map[string]string {
	var rmd *repoEntry
	for i := range entries {
		if entries[i].kind == "repodata" && strings.EqualFold(entries[i].name, "repomd.xml") {
			rmd = &entries[i]
			break
		}
	}
	if rmd == nil || rmd.length == 0 || int64(rmd.length) > 1<<20 {
		return nil
	}
	sr := io.NewSectionReader(v.r, int64(rmd.extent)*v.blockSize, int64(rmd.length))
	data, err := io.ReadAll(io.LimitReader(sr, 1<<20))
	if err != nil {
		return nil
	}
	var doc struct {
		Data []struct {
			Checksum string `xml:"checksum"`
			Location struct {
				Href string `xml:"href,attr"`
			} `xml:"location"`
		} `xml:"data"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil
	}
	out := make(map[string]string, len(doc.Data))
	for _, d := range doc.Data {
		sum := strings.ToLower(strings.TrimSpace(d.Checksum))
		href := strings.TrimSpace(d.Location.Href)
		if sum == "" || href == "" {
			continue
		}
		href = strings.ReplaceAll(href, "\\", "/")
		name := filepath.Base(href)
		if _, ok := safeRepoName(name); !ok {
			continue
		}
		out[sum] = name
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// repomdPrimaryPackageNames 用 primary.xml 的 <location href> 清单，把 Joliet
// 截断的 Packages 长名还原成真实文件名（截断名必为真实名的前缀）。
// repomd.xml → type="primary" 的 checksum/href 定位 primary.xml.gz（其 Joliet 名
// 同样是裸 sha256），解压后只扫描 Packages/ 的 href，不做 XML 全量反序列化
// （单文件 ~7MB 文本、4000+ 包，扫字符串足够且更省内存）。
// 任何一步失败都返回 nil，退化为原名（不阻断导入）。
func (v *ISOVolume) repomdPrimaryPackageNames(entries []repoEntry) map[string]string {
	reals := v.repomdPrimaryRealNames(entries)
	if len(reals) == 0 {
		return nil
	}
	shortNames := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.kind == "repo-package" {
			shortNames = append(shortNames, e.name)
		}
	}
	return matchTruncatedPackageNames(shortNames, reals)
}

// decompressRepoXML 解压 repomd.xml 里 primary/group 的元数据正文。
// openEuler 24.03 起 primary.xml 使用 .xml.zst（zstd），CentOS/麒麟/UOS 等
// 仍用 .xml.gz；按文件后缀分流，gz 路径保持原行为，zst 是新增分支。
// 上限 64MiB 输入 / 128MiB 解压后正文，防止压缩炸弹撑爆内存。
func decompressRepoXML(r io.Reader, name string) ([]byte, error) {
	lr := io.LimitReader(r, 64<<20)
	// 后缀不可靠：SUSE 的 primary 名被 Joliet 截断后可能连 .gz 尾巴都没了。
	// 先嗅探魔数（gzip / zstd），再按内容分流；都不匹配才按明文读。
	head := make([]byte, 4)
	n, _ := io.ReadFull(lr, head)
	head = head[:n]
	body := io.MultiReader(bytes.NewReader(head), lr)
	switch {
	case len(head) >= 2 && head[0] == 0x1f && head[1] == 0x8b:
		gz, err := gzip.NewReader(body)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		return io.ReadAll(io.LimitReader(gz, 128<<20))
	case len(head) == 4 && head[0] == 0x28 && head[1] == 0xb5 && head[2] == 0x2f && head[3] == 0xfd:
		dec, err := zstd.NewReader(body, zstd.WithDecoderConcurrency(1))
		if err != nil {
			return nil, err
		}
		defer dec.Close()
		return io.ReadAll(io.LimitReader(dec, 128<<20))
	default:
		return io.ReadAll(io.LimitReader(body, 128<<20))
	}
}

// repomdPrimaryRealNames 从给定仓库的 repomd.xml 解出 primary.xml，返回其中
// `<location href="Packages/xxx.rpm">` 的真实文件名清单。
// 平级多仓场景下调用方传的是「该仓库自己的 repodata 项」，与包项分开取，
// 因此这里只依赖 entries 里的 repomd.xml，不要求 entries 同时含 RPM。
func (v *ISOVolume) repomdPrimaryRealNames(entries []repoEntry) []string {
	var rmd *repoEntry
	for i := range entries {
		if entries[i].kind == "repodata" && strings.EqualFold(entries[i].name, "repomd.xml") {
			rmd = &entries[i]
			break
		}
	}
	if rmd == nil || rmd.length == 0 || int64(rmd.length) > 1<<20 {
		return nil
	}
	sr := io.NewSectionReader(v.r, int64(rmd.extent)*v.blockSize, int64(rmd.length))
	data, err := io.ReadAll(io.LimitReader(sr, 1<<20))
	if err != nil {
		return nil
	}
	var doc struct {
		Data []struct {
			Type     string `xml:"type,attr"`
			Checksum string `xml:"checksum"`
			Location struct {
				Href string `xml:"href,attr"`
			} `xml:"location"`
		} `xml:"data"`
	}
	if err := xml.Unmarshal(data, &doc); err != nil {
		return nil
	}
	var primaryReal, primarySum string
	for _, d := range doc.Data {
		if d.Type != "primary" {
			continue
		}
		primaryReal = filepath.Base(strings.ReplaceAll(strings.TrimSpace(d.Location.Href), "\\", "/"))
		primarySum = strings.ToLower(strings.TrimSpace(d.Checksum))
		break
	}
	if primaryReal == "" {
		return nil
	}
	var primary *repoEntry
	for i := range entries {
		if entries[i].kind != "repodata" {
			continue
		}
		n := strings.ToLower(entries[i].name)
		if n == strings.ToLower(primaryReal) || (primarySum != "" && n == primarySum) {
			primary = &entries[i]
			break
		}
	}
	// SUSE 的 primary 名是 SHA512(128hex)+"-primary.xml.gz"，Joliet 截断到上限后
	// 既不是完整名也不是 checksum，只能按「截断名是真实名的前缀」且唯一来定位。
	if primary == nil {
		realLower := strings.ToLower(primaryReal)
		cand := -1
		for i := range entries {
			if entries[i].kind != "repodata" {
				continue
			}
			n := strings.ToLower(entries[i].name)
			if len(n) < 16 || !strings.HasPrefix(realLower, n) {
				continue
			}
			if cand >= 0 {
				cand = -2
				break
			}
			cand = i
		}
		if cand >= 0 {
			primary = &entries[cand]
		}
	}
	if primary == nil || primary.length == 0 || int64(primary.length) > 64<<20 {
		return nil
	}
	psr := io.NewSectionReader(v.r, int64(primary.extent)*v.blockSize, int64(primary.length))
	text, err := decompressRepoXML(psr, primary.name)
	if err != nil {
		return nil
	}
	body := string(text)
	reals := make([]string, 0, 4096)
	// primary.xml 的 <location href> 不一定是 Packages/ 前缀：SUSE 用 x86_64/、
	// noarch/。这里扫全部 href，只收 .rpm 的安全 basename（与仓库结构无关）。
	for {
		i := strings.Index(body, `href="`)
		if i < 0 {
			break
		}
		rest := body[i+len(`href="`):]
		j := strings.IndexByte(rest, '"')
		if j <= 0 {
			body = rest
			continue
		}
		href := strings.ReplaceAll(rest[:j], "\\", "/")
		body = rest[j:]
		if !strings.HasSuffix(strings.ToLower(href), ".rpm") {
			continue
		}
		if name, ok := safeRepoName(filepath.Base(href)); ok {
			reals = append(reals, name)
		}
	}
	if len(reals) == 0 {
		return nil
	}
	return reals
}

// matchTruncatedPackageNames 把 Joliet 截断名还原成 primary.xml 里的真实包名。
// 截断名一定是真实名的前缀，且必须唯一命中（避免同前缀的不同版本误配）；
// 已能精确命中的名字原样跳过。纯函数，便于单测。
func matchTruncatedPackageNames(shortNames, reals []string) map[string]string {
	exact := make(map[string]string, len(reals))
	for _, r := range reals {
		exact[strings.ToLower(r)] = r
	}
	lowered := make([]string, len(reals))
	for i, r := range reals {
		lowered[i] = strings.ToLower(r)
	}
	out := make(map[string]string, 32)
	for _, name := range shortNames {
		short := strings.ToLower(name)
		if _, ok := exact[short]; ok {
			continue
		}
		match := ""
		for i, r := range lowered {
			if strings.HasPrefix(r, short) {
				if match != "" {
					match = ""
					break
				}
				match = reals[i]
			}
		}
		if match != "" {
			out[short] = match
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// ExtractWIM 把 Windows ISO 的 Joliet sources/boot.wim（必需）与
// sources/install.wim（可选）流式写入 <outDir>/<sha12>/sources/，与整盘 ISO
// 同目录，返回 kind="wim" 的 Artifact 列表。iPXE 可直接按
// <BASE_URL>iso/<sha12>/sources/boot.wim 加载 wimboot 的引导 WIM。
//
// 安全边界：只走 Joliet 目录树 + safeWIMName 独立白名单，不把 ISO 内目录名
// 拼进输出路径；io.NewSectionReader + atomicWrite 流式落盘，绝不整文件入内存；
// extent/length 越界、长度为 0、超过 max 的项跳过。install.wim 常 >4GiB，
// ISO9660 32 位长度字段不可信，取不到时只置 wimInstallSkipped 并返回成功，
// 由 ImportISO 在 Summary 里明确提示手工补放，不让整个 ISO 导入失败。
// boot.wim 提取失败（读错/落盘失败/符号链接）仍按 CodeISOBad/T-81 失败。
func (v *ISOVolume) ExtractWIM(outDir string, max int64) ([]Artifact, error) {
	if v == nil || v.r == nil || !v.hasJoliet {
		return nil, NewErr(CodeKernelMissing)
	}
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	entries := v.jolietEntriesUnder("sources")
	var boot, install *repoEntry
	for i := range entries {
		e := &entries[i]
		if e.kind != "wim" {
			continue
		}
		switch e.name {
		case "boot.wim":
			if boot == nil || e.length > boot.length {
				boot = e
			}
		case "install.wim":
			if install == nil || e.length > install.length {
				install = e
			}
		}
	}
	if boot == nil || !wimEntryUsable(v, *boot, max) {
		return nil, NewErr(CodeKernelMissing)
	}
	v.wimInstallSkipped = install == nil || !wimEntryUsable(v, *install, max)

	selected := []*repoEntry{boot}
	if !v.wimInstallSkipped {
		selected = append(selected, install)
	}
	out := make([]Artifact, 0, len(selected))
	for _, e := range selected {
		isInstall := e.name == "install.wim"
		sr := io.NewSectionReader(v.r, int64(e.extent)*v.blockSize, int64(e.length))
		prefix := v.outSHA12
		if prefix == "" {
			// 直接调用方未注入整盘摘要时，与 ExtractKernel 旧语义一致：
			// 按 WIM 自身摘要前 12 位分目录。流式 hash，不整文件入内存。
			h := sha256.New()
			if _, err := io.Copy(h, io.LimitReader(sr, max)); err != nil {
				if isInstall {
					v.wimInstallSkipped = true
					continue
				}
				return nil, NewErr(CodeISOBad)
			}
			prefix = hex.EncodeToString(h.Sum(nil))[:12]
		}
		dir := filepath.Join(outDir, prefix, "sources")
		if err := ensureDir(dir); err != nil {
			if isInstall {
				v.wimInstallSkipped = true
				continue
			}
			return nil, NewErr(CodeISOBad)
		}
		dest, err := safeJoin(dir, e.name)
		if err != nil {
			if isInstall {
				v.wimInstallSkipped = true
				continue
			}
			return nil, errISOTravers
		}
		sr2 := io.NewSectionReader(v.r, int64(e.extent)*v.blockSize, int64(e.length))
		sum, err := atomicWrite(dest, sr2, max)
		if err != nil {
			if isInstall {
				v.wimInstallSkipped = true
				continue
			}
			return nil, NewErr(CodeISOBad)
		}
		out = append(out, Artifact{
			Name: "sources/" + e.name, Kind: "wim", Size: int64(e.length),
			SHA256: sum, Path: dest,
		})
	}
	return out, nil
}

// atomicWrite 写临时文件 → 校验大小上限 → os.Rename 原子落；
// 失败删除临时文件，绝不落半成品。返回落盘内容的 SHA256（小写 hex）。
func atomicWrite(path string, r io.Reader, max int64) (string, error) {
	dir := filepath.Dir(path)
	if err := ensureDir(dir); err != nil {
		return "", err
	}
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", errArtifactSymlink
	}
	tmp, err := os.CreateTemp(dir, ".oob-pxe-*")
	if err != nil {
		return "", err
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	h := sha256.New()
	var n int64
	if max > 0 {
		n, err = io.Copy(io.MultiWriter(tmp, h), io.LimitReader(r, max+1))
	} else {
		n, err = io.Copy(io.MultiWriter(tmp, h), r)
	}
	if err != nil {
		_ = tmp.Close()
		return "", err
	}
	if max > 0 && n > max {
		_ = tmp.Close()
		return "", errTooLarge
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(tmpName, path); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
