package pxe

// udf.go —— 精简 UDF 文件系统解析器（Windows 安装盘 ISO 导入修复）。
//
// 背景：真实 Windows Server 2012 R2 安装盘是 UDF Bridge（ISO9660 基础卷 +
// UDF 卷，无 Joliet）。Joliet sources/ 取不到 boot.wim → 退回 ExtractKernel
// 找 vmlinuz → T-81 → 整盘 ISO 不落盘，Windows ISO 在资源清单不可见。
//
// 本文件只做「读」：给定 io.ReaderAt + 总字节数，沿
// AVDP → VDS(PVD/LVD/PD) → FSD → root FE → sources FE → boot.wim/install.wim FE
// 定位 WIM 的物理 extent(LBA) 与 uint64 长度，供 ExtractWIMFromUDF 流式落盘。
//
// 硬约束：
//   - 全部 ReadAt 分段读，绝不整文件入内存；
//   - 所有 LBA/偏移/长度用 uint64 计算并做 bounds check，畸形输入不 panic；
//   - 只用标准库；文件名仍走 safeWIMName 白名单，不拼 ISO 内目录路径；
//   - informationLength 用 u64@56（本类 UDF 布局；@68 作为兜底候选）；
//   - AD 数组不写死偏移，扫描 short_ad(8B)/long_ad(16B) 序列并用
//     「长度和 == informationLength && 首 extent 是 MSWIM 真头」交叉验证。

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"strings"
)

const (
	udfSector      = 2048 // AVDP/VDS 描述符恒为 2048B（与逻辑块大小无关）
	udfAVDPMaxTry  = 4    // AVDP 候选：16 / 256 / N-256 / N-1
	udfVDSMaxScan  = 64   // VDS 描述符最多扫 64 块
	udfMaxFEADs    = 64   // 单 FE 的 AD 数组项数上限，防 DOS
	udfMaxDirBytes = 8 << 20
	udfFEMinBytes  = 76
	udfTagAVDP     = uint16(2)
	udfTagPVD      = uint16(1)
	udfTagLVD      = uint16(6)
	udfTagPD       = uint16(5)
	udfTagTerm     = uint16(8)
	udfTagFSD      = uint16(0x100)
	udfTagFID      = uint16(0x101)
	udfTagFE       = uint16(0x105)
	udfTagEFE      = uint16(0x10a)
)

var udfWIMMagic = []byte("MSWIM\x00\x00\x00")

// udfExtent 是一个物理数据片段：lba 已是绝对物理块号（partStart + 分区相对 extent），
// off 是对应字节偏移（lba*logicalBlockSize），length 是该片段的逻辑字节数。
type udfExtent struct {
	lba    uint64
	off    uint64
	length uint64
}

// udfFileInfo 是定位到的一个 WIM 文件（extents 按逻辑顺序拼接即完整文件）。
type udfFileInfo struct {
	name    string
	length  uint64 // informationLength，uint64（install.wim 实测 4,847,862,367 B）
	extents []udfExtent
}

// udfWIMSet 是一次 UDF 定位的结果。boot 必需，install 可选。
type udfWIMSet struct {
	boot           *udfFileInfo
	install        *udfFileInfo
	installSkipped bool // extractWIMFromUDF 置位：install.wim 太大 / 落盘失败
}

// udfVolume 是解析出的 UDF 卷几何视图，只持 ReaderAt，不缓存镜像。
type udfVolume struct {
	r         io.ReaderAt
	size      int64
	lbs       uint64 // 逻辑块大小（LVD@212）
	partStart uint64 // 分区起始物理 LBA（PD@188）
	partLen   uint64 // 分区长度（PD@192）
	totalLBAs uint64
}

// udfReadAt 安全读：off/len 全 uint64，越界返回 false，不 panic。
func (v *udfVolume) udfReadAt(off uint64, buf []byte) bool {
	if v == nil || v.r == nil || len(buf) == 0 || v.size <= 0 {
		return false
	}
	if off > uint64(v.size) || uint64(len(buf)) > uint64(v.size)-off {
		return false
	}
	_, err := v.r.ReadAt(buf, int64(off))
	return err == nil
}

// readBlock 读一个逻辑块（lbs 字节），返回副本；越界/读失败返回 nil。
func (v *udfVolume) readBlock(lba uint64) []byte {
	if v == nil || v.lbs == 0 || lba >= v.totalLBAs {
		return nil
	}
	buf := make([]byte, int(v.lbs))
	if !v.udfReadAt(lba*v.lbs, buf) {
		return nil
	}
	return buf
}

// readSector 读一个 2048B 描述符（AVDP/VDS 用），越界/读失败返回 nil。
func readSector(r io.ReaderAt, size int64, lba uint64) []byte {
	if r == nil || size <= 0 || lba > uint64(size)/udfSector {
		return nil
	}
	buf := make([]byte, udfSector)
	off := lba * udfSector
	if off > uint64(size) || udfSector > uint64(size)-off {
		return nil
	}
	if _, err := r.ReadAt(buf, int64(off)); err != nil {
		return nil
	}
	return buf
}

func udfTag(b []byte) uint16 {
	if len(b) < 2 {
		return 0
	}
	return binary.LittleEndian.Uint16(b[:2])
}

func udfIsFE(b []byte) bool {
	t := udfTag(b)
	return t == udfTagFE || t == udfTagEFE
}

// parseUDFVolume 定位 AVDP → VDS(LVD/PD) → 构造卷几何。
// 任一环节畸形/越界 → (nil,false)，调用方退回 Joliet/ExtractKernel。
func parseUDFVolume(r io.ReaderAt, size int64) (*udfVolume, bool) {
	if r == nil || size < 512*512 {
		return nil, false
	}
	nSector := uint64(size) / udfSector
	if nSector < 512 {
		return nil, false
	}
	cands := []uint64{16, 256}
	if nSector > 256 {
		cands = append(cands, nSector-256, nSector-1)
	}

	var avdp []byte
	for _, lba := range cands {
		b := readSector(r, size, lba)
		if b == nil || udfTag(b) != udfTagAVDP {
			continue
		}
		avdp = b
		break
	}
	if avdp == nil {
		return nil, false
	}
	// 主 VDS extent：length(u32)@16 + location(u32)@20（length 在前，见原型）。
	vdsLBA := uint64(binary.LittleEndian.Uint32(avdp[20:24]))
	if vdsLBA == 0 || vdsLBA >= nSector {
		return nil, false
	}

	var lbs, partStart, partLen uint64
	var gotLVD, gotPD bool
	for i := uint64(0); i < udfVDSMaxScan && vdsLBA+i < nSector; i++ {
		b := readSector(r, size, vdsLBA+i)
		if b == nil {
			break
		}
		switch udfTag(b) {
		case udfTagLVD:
			if !gotLVD && len(b) >= 216 {
				x := uint64(binary.LittleEndian.Uint32(b[212:216]))
				if x >= 512 && x <= 65536 && x%512 == 0 {
					lbs, gotLVD = x, true
				}
			}
		case udfTagPD:
			if !gotPD && len(b) >= 196 {
				partStart = uint64(binary.LittleEndian.Uint32(b[188:192]))
				partLen = uint64(binary.LittleEndian.Uint32(b[192:196]))
				gotPD = true
			}
		case udfTagTerm:
			// 终止符：已拿到 LVD/PD 即可停，未拿到也提前结束。
			if gotLVD && gotPD {
				// fallthrough to break below
			} else {
				i = udfVDSMaxScan // break loop
			}
		case 0:
			// 空描述符：VDS 序列结束。
			i = udfVDSMaxScan // break loop
		}
		if gotLVD && gotPD {
			break
		}
	}
	if !gotLVD || !gotPD || lbs == 0 || partLen == 0 || partStart == 0 {
		return nil, false
	}
	total := uint64(size) / lbs
	if partStart >= total || partStart+partLen > total+16 {
		return nil, false
	}
	return &udfVolume{
		r: r, size: size, lbs: lbs,
		partStart: partStart, partLen: partLen, totalLBAs: total,
	}, true
}

// readFE 读分区相对 extent 指向的 File Entry / Extended File Entry 块。
func (v *udfVolume) readFE(relExtent uint64) []byte {
	if v == nil || relExtent == 0 || relExtent >= v.partLen {
		return nil
	}
	b := v.readBlock(v.partStart + relExtent)
	if !udfIsFE(b) {
		return nil
	}
	return b
}

// feInfoLengths 返回 FE 中 informationLength 的候选值（u64@56 优先，@68 兜底）。
// 只保留「非 0、不超过文件、不超过分区字节数」的合理值——畸形值直接淘汰。
func (v *udfVolume) feInfoLengths(fe []byte) []uint64 {
	if len(fe) < udfFEMinBytes {
		return nil
	}
	partitionBytes := v.partLen * v.lbs // u32*u16 上限 ~2.8e14，无 uint64 溢出
	out := make([]uint64, 0, 2)
	seen := make(map[uint64]bool, 2)
	for _, off := range []int{56, 68} {
		n := binary.LittleEndian.Uint64(fe[off : off+8])
		if n == 0 || n > uint64(v.size) || (partitionBytes > 0 && n > partitionBytes) {
			continue
		}
		if seen[n] {
			continue
		}
		seen[n] = true
		out = append(out, n)
	}
	return out
}

// tryADRun 从 fe[p:] 起按 stride(8=short_ad / 16=long_ad) 与字段顺序
// （order0=length,extent；order1=extent,length）尝试解析一串 AD，
// 要求长度累加恰好等于 infoLen、每个 extent 落在分区/文件内。
// wantWIM 时再用首 extent 的 MSWIM 真头做交叉验证（false positives 杀手）。
func (v *udfVolume) tryADRun(fe []byte, p, stride, order int, infoLen uint64, wantWIM bool) ([]udfExtent, bool) {
	var exts []udfExtent
	var sum uint64
	for i := 0; i < udfMaxFEADs; i++ {
		pos := p + i*stride
		if pos < 0 || pos+8 > len(fe) {
			return nil, false
		}
		a := uint64(binary.LittleEndian.Uint32(fe[pos : pos+4]))
		b := uint64(binary.LittleEndian.Uint32(fe[pos+4 : pos+8]))
		var length, rel uint64
		if order == 0 {
			length, rel = a, b
		} else {
			rel, length = a, b
		}
		if length == 0 || rel == 0 || rel >= v.partLen {
			return nil, false
		}
		phys := v.partStart + rel
		if phys >= v.totalLBAs {
			return nil, false
		}
		off := phys * v.lbs
		if off > uint64(v.size) || length > uint64(v.size)-off {
			return nil, false
		}
		if length > infoLen || sum > infoLen-length {
			return nil, false
		}
		exts = append(exts, udfExtent{lba: phys, off: off, length: length})
		sum += length
		if sum == infoLen {
			if wantWIM && !v.hasWIMMagic(exts[0]) {
				return nil, false
			}
			return exts, true
		}
	}
	return nil, false
}

// hasWIMMagic 校验 WIM 真头：MSWIM\0\0\0 + cbHeader=0xd0@8 + version 1.13。
// 全盘裸搜 MSWIM 有大量 x86 代码字面量误报，必须验证头后跟随字节。
func (v *udfVolume) hasWIMMagic(e udfExtent) bool {
	if e.length < 16 {
		return false
	}
	var head [16]byte
	if !v.udfReadAt(e.off, head[:]) {
		return false
	}
	if !bytes.Equal(head[:8], udfWIMMagic) {
		return false
	}
	if binary.LittleEndian.Uint32(head[8:12]) != 0xd0 {
		return false
	}
	if head[13] != 0x0d || head[14] != 0x01 {
		return false
	}
	return true
}

// findADArray 在 FE 块内扫描 AD 数组，返回 (infoLen, extents, true)。
// 不写死 AD 起始偏移：从 16 起每 4B 试 8/16 步长 × 两种字段顺序。
func (v *udfVolume) findADArray(fe []byte, wantWIM bool) (uint64, []udfExtent, bool) {
	cands := v.feInfoLengths(fe)
	if len(cands) == 0 || len(fe) < 24 {
		return 0, nil, false
	}
	for _, infoLen := range cands {
		for _, stride := range []int{8, 16} {
			for _, order := range []int{0, 1} {
				for off := 16; off+8 <= len(fe); off += 4 {
					if exts, ok := v.tryADRun(fe, off, stride, order, infoLen, wantWIM); ok {
						return infoLen, exts, true
					}
				}
			}
		}
	}
	return 0, nil, false
}

// readDirData 把目录 FE 的 AD 指向的 extent 依次拼接成字节流（有界）。
func (v *udfVolume) readDirData(fe []byte) ([]byte, bool) {
	infoLen, extents, ok := v.findADArray(fe, false)
	if !ok || infoLen == 0 || infoLen > udfMaxDirBytes {
		return nil, false
	}
	buf := make([]byte, int(infoLen))
	pos := 0
	for _, e := range extents {
		if e.length > infoLen-uint64(pos) {
			return nil, false
		}
		if !v.udfReadAt(e.off, buf[pos:pos+int(e.length)]) {
			return nil, false
		}
		pos += int(e.length)
	}
	if uint64(pos) != infoLen {
		return nil, false
	}
	return buf, true
}

// matchUTF16LEAscii 在 dirData[at:] 处以 ASCII 大小写不敏感方式匹配 UTF-16LE 名字。
func matchUTF16LEAscii(dirData []byte, at int, lowerName string) bool {
	for i := 0; i < len(lowerName); i++ {
		p := at + 2*i
		if p+1 >= len(dirData) || dirData[p+1] != 0 {
			return false
		}
		c := dirData[p]
		if c >= 'A' && c <= 'Z' {
			c += 32
		}
		if c != lowerName[i] {
			return false
		}
	}
	return true
}

// findEntryFE 在目录数据里找名字对应的 FE。
// 本类 UDF 的 FID 把 ICB long_ad 放在 UTF-16LE 名字前 16B；为稳健，
// 先试 i-16，再在名字前后 ±48B 内扫指向合法 FE 的 u32（wantWIM 时还验 MSWIM）。
func (v *udfVolume) findEntryFE(dirData []byte, lowerName string, wantWIM bool) (*udfFileInfo, []byte, bool) {
	if len(dirData) < 2*len(lowerName)+16 {
		return nil, nil, false
	}
	limit := len(dirData) - 2*len(lowerName)
	for i := 0; i <= limit; i++ {
		if !matchUTF16LEAscii(dirData, i, lowerName) {
			continue
		}
		// 候选偏移顺序：i-16（实测布局）优先，然后前后 ±48B 扫描。
		cands := make([]int, 0, 32)
		if i >= 16 {
			cands = append(cands, i-16)
		}
		lo, hi := i-48, i+2*len(lowerName)+48
		if lo < 0 {
			lo = 0
		}
		if hi > len(dirData)-4 {
			hi = len(dirData) - 4
		}
		for p := lo; p <= hi; p += 4 {
			if p >= 0 && p+4 <= len(dirData) && !(i >= 16 && p == i-16) {
				cands = append(cands, p)
			}
		}
		for _, p := range cands {
			if p < 0 || p+4 > len(dirData) {
				continue
			}
			rel := uint64(binary.LittleEndian.Uint32(dirData[p : p+4]))
			fe := v.readFE(rel)
			if fe == nil {
				continue
			}
			if !wantWIM {
				return nil, fe, true // 目录 FE：调用方只需 fe 再解它的目录数据
			}
			infoLen, extents, ok := v.findADArray(fe, true)
			if !ok {
				continue
			}
			return &udfFileInfo{name: lowerName, length: infoLen, extents: extents}, fe, true
		}
	}
	return nil, nil, false
}

// rootDirFE 找 FSD（tag 0x100）并解析 rootDirectoryICB → 根目录 FE。
// root ICB 本例在 FSD@404（非标准@496：前面少了 copyright/abstract 两个 dchars）；
// 依次试 404/400/496 三个偏移，再退化扫描 FSD 内指向合法目录 FE 的 u32。
func (v *udfVolume) rootDirFE() ([]byte, bool) {
	for delta := uint64(0); delta < 8 && v.partStart+delta < v.totalLBAs; delta++ {
		fsd := v.readBlock(v.partStart + delta)
		if udfTag(fsd) != udfTagFSD {
			continue
		}
		for _, o := range []int{404, 400, 496} {
			if o+4 > len(fsd) {
				continue
			}
			rel := uint64(binary.LittleEndian.Uint32(fsd[o : o+4]))
			if fe := v.readFE(rel); fe != nil {
				return fe, true
			}
		}
		// 兜底：扫 FSD 内每个 u32，找指向合法 FE 的 extent。
		for p := 16; p+4 <= len(fsd); p += 4 {
			rel := uint64(binary.LittleEndian.Uint32(fsd[p : p+4]))
			if fe := v.readFE(rel); fe != nil {
				return fe, true
			}
		}
	}
	return nil, false
}

// detectUDFWIM 是 UDF 路线的探测入口：定位 sources/boot.wim（必需）与
// sources/install.wim（可选）。任何环节失败返回 nil（静默退回 Joliet/内核路线）。
// max<=0 用默认上限；install.wim 超过 max 时标 installSkipped 但仍返回 boot。
func detectUDFWIM(r io.ReaderAt, size int64, max int64) *udfWIMSet {
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	v, ok := parseUDFVolume(r, size)
	if !ok {
		return nil
	}
	rootFE, ok := v.rootDirFE()
	if !ok {
		return nil
	}
	rootData, ok := v.readDirData(rootFE)
	if !ok {
		return nil
	}
	_, sourcesFE, ok := v.findEntryFE(rootData, "sources", false)
	if !ok {
		return nil
	}
	srcData, ok := v.readDirData(sourcesFE)
	if !ok {
		return nil
	}
	boot, _, ok := v.findEntryFE(srcData, "boot.wim", true)
	if !ok || boot == nil || boot.length == 0 || boot.length > uint64(max) {
		return nil // UDF 路线必须有可用 boot.wim
	}
	install, _, _ := v.findEntryFE(srcData, "install.wim", true)
	set := &udfWIMSet{boot: boot, install: install}
	if install == nil || install.length == 0 || install.length > uint64(max) {
		set.install = nil
		set.installSkipped = true
	}
	return set
}

// udfExtReader 把多个 extent 串成一个 io.Reader（流式，不拼接大 buffer）。
// install.wim 实测被切成 5 个 short_ad（>4GiB），必须按序拼接才能流式复制。
type udfExtReader struct {
	r    io.ReaderAt
	exts []udfExtent
	idx  int
	cur  *io.SectionReader
}

func newUDFExtReader(r io.ReaderAt, exts []udfExtent) *udfExtReader {
	return &udfExtReader{r: r, exts: exts}
}

func (u *udfExtReader) Read(p []byte) (int, error) {
	for {
		if u.cur == nil {
			if u.idx >= len(u.exts) {
				return 0, io.EOF
			}
			e := u.exts[u.idx]
			u.idx++
			u.cur = io.NewSectionReader(u.r, int64(e.off), int64(e.length))
		}
		n, err := u.cur.Read(p)
		if err == io.EOF {
			u.cur = nil
			continue
		}
		return n, err
	}
}

// ExtractWIMFromUDF 把 UDF 定位到的 boot.wim（必需）与 install.wim（可选）
// 流式写入 <outDir>/<sha12>/sources/，登记 kind="wim" 的 Artifact。
// 与 Joliet ExtractWIM 同目录同白名单；atomicWrite 原子落盘 + 摘要复核；
// install.wim 失败/超限只置 installSkipped 不阻断整盘导入。
func ExtractWIMFromUDF(r io.ReaderAt, set *udfWIMSet, outDir, sha12 string, max int64) ([]Artifact, error) {
	if r == nil || set == nil || set.boot == nil || strings.TrimSpace(sha12) == "" {
		return nil, NewErr(CodeKernelMissing)
	}
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	dir := filepath.Join(outDir, sha12, "sources")
	if err := ensureDir(dir); err != nil {
		return nil, NewErr(CodeISOBad)
	}
	out := make([]Artifact, 0, 2)
	for _, f := range []*udfFileInfo{set.boot, set.install} {
		if f == nil {
			continue
		}
		isInstall := f == set.install
		if f.length == 0 || f.length > uint64(max) {
			if isInstall {
				set.installSkipped = true
				continue
			}
			return nil, NewErr(CodeKernelMissing)
		}
		name, ok := safeWIMName(f.name)
		if !ok {
			if isInstall {
				set.installSkipped = true
				continue
			}
			return nil, errISOTravers
		}
		dest, err := safeJoin(dir, name)
		if err != nil {
			if isInstall {
				set.installSkipped = true
				continue
			}
			return nil, errISOTravers
		}
		// 第一遍：流式算摘要（不落盘），并核对实际可读字节数 == informationLength。
		h := sha256.New()
		n, err := io.Copy(h, io.LimitReader(newUDFExtReader(r, f.extents), int64(f.length)+1))
		if err != nil || uint64(n) != f.length {
			if isInstall {
				set.installSkipped = true
				continue
			}
			return nil, NewErr(CodeISOBad)
		}
		sum := hex.EncodeToString(h.Sum(nil))
		// 第二遍：原子落盘并复核摘要。
		got, err := atomicWrite(dest, newUDFExtReader(r, f.extents), max)
		if err != nil || !strings.EqualFold(got, sum) {
			_ = os.Remove(dest)
			if isInstall {
				set.installSkipped = true
				continue
			}
			return nil, NewErr(CodeISOBad)
		}
		out = append(out, Artifact{
			Name: "sources/" + name, Kind: "wim", Size: int64(f.length),
			SHA256: sum, Path: dest,
		})
	}
	return out, nil
}
