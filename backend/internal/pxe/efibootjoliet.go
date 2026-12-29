package pxe

import (
	"encoding/binary"
	"fmt"
	"sort"
	"strings"
)

// 本文件是「ISO9660 + Joliet + El Torito(EFI)」的引导光盘构造器。
//
// 为什么必须带 Joliet：GRUB 0.97-EFI（RHEL6 DVD 自带）按小写路径读
// `/images/pxeboot/vmlinuz` 和 `/EFI/BOOT/grub.conf`，而基础 ISO9660 卷只能存
// 8.3 大写名（`grub.conf` 会被截成 `GRUB.CON`），名字对不上就读不到配置/内核。
// 故同时写一个 Joliet 卷（UTF-16 名，保留原始大小写与长度）。

type isoJNode struct {
	name    string
	isDir   bool
	data    []byte
	kids    []*isoJNode
	parent  *isoJNode
	level   int
	seq     int
	jExtent uint32
	jLen    uint32
	bExtent uint32
	bLen    uint32
}

func isoJBuildTree(files []efiFile) (*isoJNode, error) {
	root := &isoJNode{isDir: true}
	for _, f := range files {
		segs := strings.Split(strings.TrimPrefix(f.Path, "/"), "/")
		cur := root
		for i, seg := range segs {
			last := i == len(segs)-1
			var found *isoJNode
			for _, k := range cur.kids {
				if strings.EqualFold(k.name, seg) {
					found = k
					break
				}
			}
			if found == nil {
				node := &isoJNode{name: seg, isDir: !last, parent: cur}
				cur.kids = append(cur.kids, node)
				found = node
			}
			if last {
				found.data = f.Data
			}
			cur = found
		}
	}
	return root, nil
}

func isoJBaseDirName(n string) string {
	u := strings.ToUpper(n)
	if len(u) > 8 {
		u = u[:8]
	}
	return u
}

func isoJBaseFileName(n string) string { return isoFileIdent(n) }

func isoJJolietName(n string, isDir bool) []byte {
	// Joliet 文件标识是 UCS-2BE；文件保留扩展名，不带 ";1"。
	out := make([]byte, 0, len(n)*2)
	for _, r := range n {
		if r > 0xFFFF {
			r = 0xFFFD
		}
		out = append(out, byte(r>>8), byte(r&0xFF))
	}
	return out
}

func isoJRecLen(nameLen int) int {
	n := 33 + nameLen
	if n%2 == 1 {
		n++
	}
	return n
}

// ---------- Rock Ridge（基础卷的 POSIX 名扩展） ----------
//
// GRUB 0.97-EFI（RHEL6 DVD 自带）在光盘上按小写原名查找配置/内核，它靠
// Rock Ridge 的 NM 块拿到原始大小写名（实测其镜像里有 "RockRidge chunk" 字符串）。
// 只写 Joliet 不够：GRUB 仍按基础卷 8.3 大写名（GRUB.CON;1 之类）找不到文件，
// 于是停在 `grub>` 提示符。故所有基础卷目录项都要带 RR/NM（根 "." 另带 SP/ER）。

// rrChunk 按 SUSP 规定的字节序打包一个 System Use 块：签名(2) + 长度(1) + 版本(1) + 数据。
// 顺序写反（长度在前）会让 GRUB 0.97 读到非法长度后死循环（表现为纯黑屏）。
func rrChunk(kind string, data []byte) []byte {
	n := 4 + len(data)
	b := make([]byte, n)
	b[0], b[1] = kind[0], kind[1]
	b[2] = byte(n)
	b[3] = 1
	copy(b[4:], data)
	return b
}

// rrPX 生成 PX（POSIX attributes）块：mode/nlink/uid/gid/serial，各 8 字节双端序。
func rrPX(isDir bool) []byte {
	mode := uint32(0o100444) // 普通文件 r--r--r--
	if isDir {
		mode = 0o40555 // 目录 r-xr-xr-x
	}
	data := make([]byte, 32)
	put := func(off int, v uint32) {
		binary.LittleEndian.PutUint32(data[off:], v)
		binary.BigEndian.PutUint32(data[off+4:], v)
	}
	put(0, mode) // st_mode
	put(8, 1)    // st_nlink
	put(16, 0)   // st_uid（root，与 mkisofs 一致写 0）
	put(24, 0)   // st_gid（root，与 mkisofs 一致写 0）

	return rrChunk("PX", data)
}

// rrDisabled 为调试开关：true 时不写任何 Rock Ridge 记录。
const rrDisabled = false

func rrSP() []byte { return rrChunk("SP", []byte{0xBE, 0xEF, 0x00}) }

// rrER 生成 ER（扩展引用）块。mkisofs 的写法是把这块内容放在续接区（CE 指向），
// 这里保持一致：ER 不内联在目录项里，而是由 rrCE 通过 CE 块引用。
func rrER() []byte {
	id := "RRIP_1991A"
	const desc = "THE ROCK RIDGE INTERCHANGE PROTOCOL PROVIDES SUPPORT FOR POSIX FILE SYSTEM SEMANTICS"
	const src = "PLEASE CONTACT DISC PUBLISHER FOR SPECIFICATION SOURCE.  SEE INTERNET RFC 2735 FOR INFORMATION ON SUPPORT FOR POSIX FILE SYSTEM SEMANTICS."
	data := make([]byte, 0, 4+len(id)+len(desc)+len(src)+1)
	data = append(data, byte(len(id)), byte(len(desc)), byte(len(src)), 1)
	data = append(data, id...)
	data = append(data, desc...)
	data = append(data, src...)
	data = append(data, 0)
	return rrChunk("ER", data)
}

// rrCE 生成 CE（续接区）块，block/off/length 为续接数据在卷内的位置与长度。
func rrCE(block, off, length uint32) []byte {
	data := make([]byte, 24)
	binary.LittleEndian.PutUint32(data[0:], block)
	binary.BigEndian.PutUint32(data[4:], block)
	binary.LittleEndian.PutUint32(data[8:], off)
	binary.BigEndian.PutUint32(data[12:], off)
	binary.LittleEndian.PutUint32(data[16:], length)
	binary.BigEndian.PutUint32(data[20:], length)
	return rrChunk("CE", data)
}

// rrCEPatch 就地改写一个已有 CE 块的数据字段（buf[at:] 为该块起点）。
func rrCEPatch(buf []byte, at int, block, off, length uint32) {
	data := buf[at+4 : at+28]
	binary.LittleEndian.PutUint32(data[0:], block)
	binary.BigEndian.PutUint32(data[4:], block)
	binary.LittleEndian.PutUint32(data[8:], off)
	binary.BigEndian.PutUint32(data[12:], off)
	binary.LittleEndian.PutUint32(data[16:], length)
	binary.BigEndian.PutUint32(data[20:], length)
}

// rrTF 生成 TF（时间戳）块：修改/访问/属性三个 7 字节时间。
func rrTF() []byte {
	data := make([]byte, 0, 22)
	data = append(data, 0x0E) // 三位时间戳均存在
	data = append(data, isoDate7()...)
	data = append(data, isoDate7()...)
	data = append(data, isoDate7()...)
	return rrChunk("TF", data)
}

// rrSUFor 返回某个基础卷目录项应带的 System Use 区。
// name 为空表示 "." / ".." 记录（不带 NM）。块顺序与 mkisofs 产物一致：
// [SP] RR NM PX TF，末尾补 0x00 对齐；RR 的 flags 位与实际块严格对应
// （0x01=PX / 0x08=NM / 0x80=TF），否则 GRUB 0.97 会按 flags 跳过后续块而读不到名字。
func rrSUFor(name string, isDir, rootDot bool) []byte {
	if rrDisabled {
		return nil
	}

	var su []byte
	if rootDot {
		su = append(su, rrSP()...)
	}
	flags := byte(0x01 | 0x80) // PX + TF
	if name != "" {
		flags |= 0x08 // NM
	}
	su = append(su, rrChunk("RR", []byte{flags})...)
	if name != "" {
		// NM 块数据首字节是 flags（0=名字未变更、无 CONTINUE）。
		su = append(su, rrChunk("NM", append([]byte{0}, []byte(name)...))...)
	}
	su = append(su, rrPX(isDir)...)
	su = append(su, rrTF()...)
	if len(su)%2 == 1 { // 与 mkisofs 一致：整个 SU 区按偶数补齐
		su = append(su, 0x00)
	}
	return su
}

// rrSULen 返回某目录项 SU 区长度；根目录 "." 还要加上 CE（指向续接区的 ER）。
func rrSULen(name string, isDir, rootDot bool) int {
	n := len(rrSUFor(name, isDir, rootDot))
	if rootDot {
		n += 28 // CE 块
	}
	return n
}

// isoJRecLenSU 是带 System Use 区记录的长度（名字区后按偶数对齐再接 SU）。
func isoJRecLenSU(nameLen, suLen int) int {
	n := isoJRecLen(nameLen) + suLen
	if n%2 == 1 {
		n++
	}
	return n
}

func isoJDirLen(d *isoJNode, joliet bool) uint32 {
	if joliet {
		total := 34 + 34
		for _, k := range d.kids {
			var l int
			if k.isDir {
				l = len(isoJJolietName(k.name, true))
			} else {
				l = len(isoJJolietName(k.name, false))
			}
			total += isoJRecLen(l)
		}
		return uint32(total)
	}
	rootDot := d.parent == nil
	dotSU := rrSULen("", true, rootDot)
	total := isoJRecLenSU(1, dotSU) * 2
	for _, k := range d.kids {
		var l int
		if k.isDir {
			l = len(isoJBaseDirName(k.name))
		} else {
			l = len(isoJBaseFileName(k.name))
		}
		total += isoJRecLenSU(l, len(rrSUFor(k.name, k.isDir, false)))
	}
	return uint32(total)
}

func isoJRec(extent, length uint32, isDir bool, name []byte) []byte {
	return isoJRecSU(extent, length, isDir, name, nil)
}

// isoJRecSU 生成带 System Use 区（Rock Ridge）的目录项；su 为 nil 时即纯 ISO 记录。
func isoJRecSU(extent, length uint32, isDir bool, name []byte, su []byte) []byte {
	n := isoJRecLenSU(len(name), len(su))
	b := make([]byte, n)
	b[0] = byte(n)
	isoWriteBoth32(b[2:], extent)
	isoWriteBoth32(b[10:], length)
	copy(b[18:], isoDate7())
	if isDir {
		b[25] = 0x02
	}
	isoWriteBoth16(b[28:], 1)
	b[32] = byte(len(name))
	copy(b[33:], name)
	if len(su) > 0 {
		off := isoJRecLen(len(name))
		copy(b[off:], su)
	}
	return b
}

// buildEFIBootISOJoliet 生成带 Joliet 卷与 El Torito(0xEF) 平台的引导光盘。
func buildEFIBootISOJoliet(files []efiFile, bootImage []byte, volumeID string) ([]byte, error) {
	root, err := isoJBuildTree(files)
	if err != nil {
		return nil, err
	}
	var dirs []*isoJNode
	var walk func(d *isoJNode, level int)
	walk = func(d *isoJNode, level int) {
		d.level = level
		d.seq = len(dirs)
		dirs = append(dirs, d)
		kids := append([]*isoJNode(nil), d.kids...)
		sort.Slice(kids, func(i, j int) bool { return strings.ToUpper(kids[i].name) < strings.ToUpper(kids[j].name) })
		for _, k := range kids {
			if k.isDir {
				walk(k, level+1)
			}
		}
	}
	walk(root, 1)

	// path table 长度（基础卷 / Joliet 各一份）
	bptLen, jptLen := 0, 0
	for i, d := range dirs {
		bname, jname := 1, 1
		if i > 0 {
			bname = len(isoJBaseDirName(d.name))
			jname = len(isoJJolietName(d.name, true))
		}
		n := 8 + bname
		if n%2 == 1 {
			n++
		}
		bptLen += n
		n = 8 + jname
		if n%2 == 1 {
			n++
		}
		jptLen += n
	}
	if bptLen > isoBlockSize || jptLen > isoBlockSize {
		return nil, fmt.Errorf("iso: path table 超扇区")
	}

	// 扇区布局：16 PVD / 17 BRVD / 18 SVD / 19 TS / 20-23 path tables / 24 引导目录
	// （与实测可用的 mkisofs 产物一致：El Torito 引导记录在 SVD 之前）
	next := uint32(25)
	round := func(n uint32) uint32 {
		if n%isoBlockSize != 0 {
			n += isoBlockSize - n%isoBlockSize
		}
		if n == 0 {
			n = isoBlockSize
		}
		return n
	}
	for _, d := range dirs {
		d.bLen = round(isoJDirLen(d, false))
		d.bExtent = next
		nsec := (d.bLen + isoBlockSize - 1) / isoBlockSize
		if nsec == 0 {
			nsec = 1
		}
		next += nsec
	}
	for _, d := range dirs {
		d.jLen = round(isoJDirLen(d, true))
		d.jExtent = next
		nsec := (d.jLen + isoBlockSize - 1) / isoBlockSize
		if nsec == 0 {
			nsec = 1
		}
		next += nsec
	}
	bootLBA := next
	next += uint32((len(bootImage) + isoBlockSize - 1) / isoBlockSize)

	type fileRec struct {
		node *isoJNode
	}
	var fileNodes []*isoJNode
	for _, d := range dirs {
		kids := append([]*isoJNode(nil), d.kids...)
		sort.Slice(kids, func(i, j int) bool { return strings.ToUpper(kids[i].name) < strings.ToUpper(kids[j].name) })
		for _, k := range kids {
			if k.isDir {
				continue
			}
			k.jExtent = next
			k.jLen = uint32(len(k.data))
			next += uint32((len(k.data) + isoBlockSize - 1) / isoBlockSize)
			fileNodes = append(fileNodes, k)
		}
	}
	total := next
	img := make([]byte, int(total)*isoBlockSize)

	volID := strings.ToUpper(volumeID)
	if len(volID) > 32 {
		volID = volID[:32]
	}
	spaces := func(n int) []byte {
		b := make([]byte, n)
		for i := range b {
			b[i] = ' '
		}
		return b
	}
	pad := func(b []byte, at int, s string, n int) {
		copy(b[at:at+n], spaces(n))
		copy(b[at:at+n], s)
	}

	// ---------- PVD（基础卷） ----------
	pvd := img[16*isoBlockSize:]
	pvd[0], pvd[1], pvd[2], pvd[3], pvd[4], pvd[5], pvd[6] = 1, 'C', 'D', '0', '0', '1', 1
	pad(pvd, 8, "OOB-M1", 32)
	pad(pvd, 40, volID, 32)
	isoWriteBoth32(pvd[80:], total)
	isoWriteBoth16(pvd[120:], 1)
	isoWriteBoth16(pvd[124:], 1)
	isoWriteBoth16(pvd[128:], isoBlockSize)
	isoWriteBoth32(pvd[132:], uint32(bptLen))
	binary.LittleEndian.PutUint32(pvd[140:], 20)
	binary.BigEndian.PutUint32(pvd[148:], 21)
	pad(pvd, 318, "OOB-M1", 128)
	pad(pvd, 446, "OOB-M1", 128)
	pad(pvd, 574, "OOB-M1", 128)
	pad(pvd, 702, "OOB-M1", 128)
	pad(pvd, 814, "OOB-M1", 128)
	copy(pvd[813:], isoDate7())
	copy(pvd[830:], isoDate7())
	copy(pvd[847:], isoDate7())
	pvd[881] = 1
	// PVD 里的根目录记录是固定 34 字节的字段，不能再带 System Use 区
	// （带 SU 会越界覆盖后面的卷集/出版者字段，GRUB 0.97 会读坏而卡死）。
	r := isoJRec(root.bExtent, root.bLen, true, []byte{0})
	copy(pvd[156:], r)
	// ---------- 引导记录卷描述符（El Torito），放在 17（与 mkisofs 一致） ----------
	brvd := img[17*isoBlockSize:]
	brvd[0], brvd[1], brvd[2], brvd[3], brvd[4], brvd[5], brvd[6] = 0, 'C', 'D', '0', '0', '1', 1
	copy(brvd[7:39], "EL TORITO SPECIFICATION")
	binary.LittleEndian.PutUint32(brvd[0x47:], 24)

	// ---------- Joliet 补充卷描述符（SVD），放在 18 ----------
	svd := img[18*isoBlockSize:]
	svd[0], svd[1], svd[2], svd[3], svd[4], svd[5], svd[6] = 2, 'C', 'D', '0', '0', '1', 1
	pad(svd, 8, "OOB-M1", 32)
	pad(svd, 40, volID, 32)
	isoWriteBoth32(svd[80:], total)
	isoWriteBoth16(svd[120:], 1)
	isoWriteBoth16(svd[124:], 1)
	isoWriteBoth16(svd[128:], isoBlockSize)
	isoWriteBoth32(svd[132:], uint32(jptLen))
	binary.LittleEndian.PutUint32(svd[140:], 22)
	binary.BigEndian.PutUint32(svd[148:], 23)
	copy(svd[88:91], []byte{'%', '/', 'E'}) // Joliet 转义序列：UCS-2 level 3
	pad(svd, 190, "OOB-M1", 128)
	pad(svd, 318, "OOB-M1", 128)
	pad(svd, 446, "OOB-M1", 128)
	pad(svd, 574, "OOB-M1", 128)
	pad(svd, 702, "OOB-M1", 128)
	pad(svd, 814, "OOB-M1", 128)
	copy(svd[813:], isoDate7())
	copy(svd[830:], isoDate7())
	copy(svd[847:], isoDate7())
	svd[881] = 1
	copy(svd[156:], isoJRec(root.jExtent, root.jLen, true, []byte{0}))

	ts := img[19*isoBlockSize:]
	ts[0], ts[1], ts[2], ts[3], ts[4], ts[5], ts[6] = 255, 'C', 'D', '0', '0', '1', 1

	// ---------- path table ----------
	bptL, bptM := img[20*isoBlockSize:], img[21*isoBlockSize:]
	jptL, jptM := img[22*isoBlockSize:], img[23*isoBlockSize:]
	bOff, jOff := 0, 0
	for i, d := range dirs {
		parent := 1
		if i > 0 {
			parent = d.parent.seq + 1
		}
		bname := []byte{0}
		jname := []byte{0}
		if i > 0 {
			bname = []byte(isoJBaseDirName(d.name))
			jname = isoJJolietName(d.name, true)
		}
		n := 8 + len(bname)
		if n%2 == 1 {
			n++
		}
		binary.LittleEndian.PutUint32(bptL[bOff:], d.bExtent)
		binary.LittleEndian.PutUint16(bptL[bOff+4:], uint16(parent))
		bptL[bOff+6] = byte(len(bname))
		copy(bptL[bOff+8:], bname)
		binary.BigEndian.PutUint32(bptM[bOff:], d.bExtent)
		binary.BigEndian.PutUint16(bptM[bOff+4:], uint16(parent))
		bptM[bOff+6] = byte(len(bname))
		copy(bptM[bOff+8:], bname)
		bOff += n

		n = 8 + len(jname)
		if n%2 == 1 {
			n++
		}
		binary.LittleEndian.PutUint32(jptL[jOff:], d.jExtent)
		binary.LittleEndian.PutUint16(jptL[jOff+4:], uint16(parent))
		jptL[jOff+6] = byte(len(jname))
		copy(jptL[jOff+8:], jname)
		binary.BigEndian.PutUint32(jptM[jOff:], d.jExtent)
		binary.BigEndian.PutUint16(jptM[jOff+4:], uint16(parent))
		jptM[jOff+6] = byte(len(jname))
		copy(jptM[jOff+8:], jname)
		jOff += n
	}

	// ---------- El Torito 引导目录（platform 0xEF） ----------
	cat := img[24*isoBlockSize:]
	cat[0] = 0x01
	cat[1] = 0xEF
	cat[30], cat[31] = 0x55, 0xAA // 校验块签名（参与校验和计算）
	var sum uint16
	for i := 0; i < 32; i += 2 {
		sum += binary.LittleEndian.Uint16(cat[i:])
	}
	var cks uint16
	if sum != 0 {
		cks = uint16(0x10000 - uint32(sum))
	}
	binary.LittleEndian.PutUint16(cat[28:], cks)
	ent := cat[32:]
	ent[0] = 0x88
	ent[1] = 0x00
	cnt := len(bootImage) / efiSectorSize
	if cnt > 0xFFFF {
		cnt = 0xFFFF
	}
	binary.LittleEndian.PutUint16(ent[6:], uint16(cnt))
	binary.LittleEndian.PutUint32(ent[8:], bootLBA)

	// ---------- 目录内容（基础卷 + Joliet 各一套） ----------
	for _, d := range dirs {
		// 基础卷（带 Rock Ridge）
		buf := make([]byte, 0, d.bLen)
		rootDot := d.parent == nil
		dotSU := rrSUFor("", true, rootDot)
		var ceAt int
		if rootDot {
			// 根 "." 的 ER 走 CE 续接区（与 mkisofs 一致）：先占位，稍后用真实偏移回填。
			ceAt = isoJRecLen(1) + len(dotSU) // CE 块在 "." 记录内部的偏移（SU 起点 + 前面各块长度）
			dotSU = append(dotSU, rrCE(d.bExtent, 0, uint32(len(rrER())))...)
		}
		buf = append(buf, isoJRecSU(d.bExtent, d.bLen, true, []byte{0}, dotSU)...)
		pe, pl := d.bExtent, d.bLen
		if d.parent != nil {
			pe, pl = d.parent.bExtent, d.parent.bLen
		}
		buf = append(buf, isoJRecSU(pe, pl, true, []byte{1}, rrSUFor("", true, false))...)
		kids := append([]*isoJNode(nil), d.kids...)
		sort.Slice(kids, func(i, j int) bool { return strings.ToUpper(kids[i].name) < strings.ToUpper(kids[j].name) })
		for _, k := range kids {
			su := rrSUFor(k.name, k.isDir, false)
			if k.isDir {
				buf = append(buf, isoJRecSU(k.bExtent, k.bLen, true, []byte(isoJBaseDirName(k.name)), su)...)
			} else {
				buf = append(buf, isoJRecSU(k.jExtent, k.jLen, false, []byte(isoJBaseFileName(k.name)), su)...)
			}
		}
		if rootDot {
			// 续接区数据（ER）紧跟在目录记录之后，仍在同一 extent 内。
			erOff := len(buf)
			if erOff%2 == 1 {
				buf = append(buf, 0x00)
				erOff++
			}
			rrCEPatch(buf, ceAt, d.bExtent, uint32(erOff), uint32(len(rrER())))
			buf = append(buf, rrER()...)
		}
		copy(img[int(d.bExtent)*isoBlockSize:], buf)

		// Joliet
		buf = make([]byte, 0, d.jLen)
		buf = append(buf, isoJRec(d.jExtent, d.jLen, true, []byte{0})...)
		pe, pl = d.jExtent, d.jLen
		if d.parent != nil {
			pe, pl = d.parent.jExtent, d.parent.jLen
		}
		buf = append(buf, isoJRec(pe, pl, true, []byte{1})...)
		for _, k := range kids {
			if k.isDir {
				buf = append(buf, isoJRec(k.jExtent, k.jLen, true, isoJJolietName(k.name, true))...)
			} else {
				buf = append(buf, isoJRec(k.jExtent, k.jLen, false, isoJJolietName(k.name, false))...)
			}
		}
		copy(img[int(d.jExtent)*isoBlockSize:], buf)
	}
	copy(img[int(bootLBA)*isoBlockSize:], bootImage)
	for _, f := range fileNodes {
		copy(img[int(f.jExtent)*isoBlockSize:], f.data)
	}
	return img, nil
}
