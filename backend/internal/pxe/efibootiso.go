package pxe

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// 本文件实现「RHEL6 世代（Oracle Linux 6 / CentOS 6）UEFI 引导镜像」的纯 Go 构造。
//
// 背景：RHEL6 的 vmlinuz 是传统 bzImage（无 EFI stub/PE 头），iPXE 的 EFI linux
// loader 需要 EFI handover 协议，直接 `kernel` 必然 `Exec format error (2e008081)`；
// 而 OL6 DVD 只有 BIOS 的 El Torito 项，EFI 固件从光盘启动报 `No Media`。
// 可行路线是「DVD 自带 grub.efi（GRUB 0.97-EFI，能加载传统 bzImage）+ 自造
// El Torito EFI 平台引导镜像」：固件从 CD 的 EFI 引导映像里取 grub.efi，grub 再从
// 光盘 ISO9660 读 grub.conf 与 /images/pxeboot/{vmlinuz,initrd.img}，内核起来后
// 仓库、stage2、ks 全走 OOB-M1 的 HTTP 数据面。
//
// 该路线已在 OL6UEFI 实测跑通（见 OOB-M1_OracleLinux6 报告）。这里把它产品化：
// 由服务端按目标机生成一张 ~47 MB 的引导 ISO，挂到 BMC 虚拟媒体即可。

const (
	efiSectorSize = 512
	efiSPC        = 8
	efiNFATs      = 2
	efiRootEnts   = 512
	efiReserved   = 1

	isoBlockSize = 2048
)

// efiFile 是待写入镜像的一个文件，Path 用 / 分隔且不带前导斜杠。
type efiFile struct {
	Path string
	Data []byte
}

// ---------- FAT16（EFI 引导映像） ----------

type fatNode struct {
	name    string // 8.3 大写，不含点
	ext     string
	isDir   bool
	first   uint16
	size    uint32
	kids    []*fatNode
	parent  *fatNode
	content []byte
}

func fatSplit83(name string) (string, string, bool) {
	u := strings.ToUpper(name)
	base, ext := u, ""
	if i := strings.LastIndexByte(u, '.'); i > 0 {
		base, ext = u[:i], u[i+1:]
	}
	if len(base) == 0 || len(base) > 8 || len(ext) > 3 {
		return "", "", false
	}
	return base, ext, true
}

func fatBuildTree(files []efiFile) (*fatNode, error) {
	root := &fatNode{isDir: true}
	for _, f := range files {
		segs := strings.Split(strings.TrimPrefix(f.Path, "/"), "/")
		cur := root
		for i, seg := range segs {
			last := i == len(segs)-1
			var found *fatNode
			for _, k := range cur.kids {
				if strings.EqualFold(k.name, seg) {
					found = k
					break
				}
			}
			if found == nil {
				base, ext, ok := fatSplit83(seg)
				if !ok {
					return nil, fmt.Errorf("fat: 非 8.3 名 %q", seg)
				}
				node := &fatNode{name: base, ext: ext, isDir: !last, parent: cur}
				cur.kids = append(cur.kids, node)
				found = node
			}
			if last {
				if found.isDir {
					return nil, fmt.Errorf("fat: %q 已是目录", f.Path)
				}
				found.content = f.Data
				found.size = uint32(len(f.Data))
			} else if !found.isDir {
				return nil, fmt.Errorf("fat: %q 已是文件", f.Path)
			}
			cur = found
		}
	}
	return root, nil
}

// buildEFIBootFAT 生成 FAT16 引导映像（512B 扇区、8 扇区/簇、2 份 FAT、512 根条目）。
// 卷大小取「所需簇数 + 余量」且不低于 16 MB（FAT16 至少 4085 簇）。
func buildEFIBootFAT(files []efiFile, volumeLabel string) ([]byte, error) {
	root, err := fatBuildTree(files)
	if err != nil {
		return nil, err
	}
	var needClusters uint32
	var walk func(d *fatNode)
	walk = func(d *fatNode) {
		if d != root {
			needClusters++ // 目录自身占一簇
		}
		for _, k := range d.kids {
			if k.isDir {
				walk(k)
				continue
			}
			n := uint32(len(k.content))
			c := (n + efiSectorSize*uint32(efiSPC) - 1) / (efiSectorSize * uint32(efiSPC))
			if c == 0 {
				c = 1
			}
			needClusters += c
		}
	}
	walk(root)

	rootSecs := uint32(efiRootEnts * 32 / efiSectorSize)
	total := uint32(40960) // 20 MB
	if need := needClusters + 2 + 1024; need > 4085 {
		total = 2 + ((need*efiSPC + efiReserved + efiNFATs + rootSecs + 64 + 7) / 8 * 8)
	}
	var fatsz, clusters uint32
	for {
		dataSecs := total - efiReserved - efiNFATs*fatsz - rootSecs
		clusters = dataSecs / efiSPC
		need := ((clusters+2)*2 + efiSectorSize - 1) / efiSectorSize
		if need <= fatsz {
			break
		}
		fatsz = need
		total = efiReserved + efiNFATs*fatsz + rootSecs + clusters*efiSPC
		if clusters < 4085 || clusters >= 65525 {
			return nil, fmt.Errorf("fat: 簇数 %d 超出 FAT16 范围", clusters)
		}
	}
	img := make([]byte, int(total)*efiSectorSize)
	bs := img[:efiSectorSize]
	copy(bs[0:3], []byte{0xEB, 0x3C, 0x90})
	copy(bs[3:11], "MSDOS5.0")
	binary.LittleEndian.PutUint16(bs[11:], efiSectorSize)
	bs[13] = efiSPC
	binary.LittleEndian.PutUint16(bs[14:], efiReserved)
	bs[16] = efiNFATs
	binary.LittleEndian.PutUint16(bs[17:], efiRootEnts)
	binary.LittleEndian.PutUint16(bs[19:], 0)
	bs[21] = 0xF8
	binary.LittleEndian.PutUint16(bs[22:], uint16(fatsz))
	binary.LittleEndian.PutUint16(bs[24:], 32)
	binary.LittleEndian.PutUint16(bs[26:], 64)
	binary.LittleEndian.PutUint32(bs[28:], 0)
	binary.LittleEndian.PutUint32(bs[32:], total)
	bs[36] = 0x80
	bs[38] = 0x29
	binary.LittleEndian.PutUint32(bs[39:], 0x20261122)
	label := strings.ToUpper(volumeLabel)
	if len(label) > 11 {
		label = label[:11]
	}
	lab := make([]byte, 11)
	for i := range lab {
		lab[i] = ' '
	}
	copy(lab, label)
	copy(bs[43:54], lab)
	copy(bs[54:62], "FAT16   ")
	bs[510], bs[511] = 0x55, 0xAA

	fat := img[efiReserved*efiSectorSize:]
	binary.LittleEndian.PutUint16(fat[0:], 0xFFF8)
	binary.LittleEndian.PutUint16(fat[2:], 0xFFFF)
	next := uint32(2)
	alloc := func(nsec uint32) uint16 {
		start := next
		for i := uint32(0); i < nsec; i++ {
			c := start + i
			nxt := c + 1
			if i == nsec-1 {
				nxt = 0xFFFF
			}
			binary.LittleEndian.PutUint16(fat[int(c)*2:], uint16(nxt))
		}
		next += nsec
		if next >= clusters+2 {
			panic("fat: 映像容量不足")
		}
		return uint16(start)
	}
	clOff := func(c uint16) int {
		return int((uint32(efiReserved) + efiNFATs*fatsz + rootSecs + (uint32(c)-2)*efiSPC)) * efiSectorSize
	}
	clustersOf := func(n uint32) uint32 {
		c := (n + efiSectorSize*uint32(efiSPC) - 1) / (efiSectorSize * uint32(efiSPC))
		if c == 0 {
			c = 1
		}
		return c
	}

	var writeDir func(d *fatNode, parentFirst uint16)
	writeDir = func(d *fatNode, parentFirst uint16) {
		if d != root {
			d.first = alloc(1)
		}
		var body []byte
		appendEntry := func(name, ext string, attr byte, first uint16, size uint32) {
			var b [32]byte
			copy(b[0:8], name)
			copy(b[8:11], ext)
			b[11] = attr
			binary.LittleEndian.PutUint16(b[26:], first) // FAT16：首簇在 offset 26
			binary.LittleEndian.PutUint32(b[28:], size)
			body = append(body, b[:]...)
		}
		if d != root {
			appendEntry(".", "", 0x10, d.first, 0)
			appendEntry("..", "", 0x10, parentFirst, 0)
		}
		kids := append([]*fatNode(nil), d.kids...)
		sort.Slice(kids, func(i, j int) bool { return kids[i].name < kids[j].name })
		for _, k := range kids {
			if k.isDir {
				writeDir(k, d.first)
				appendEntry(k.name, k.ext, 0x10, k.first, 0)
				continue
			}
			k.first = alloc(clustersOf(uint32(len(k.content))))
			copy(img[clOff(k.first):], k.content)
			appendEntry(k.name, k.ext, 0x00, k.first, uint32(len(k.content)))
		}
		copy(img[clOff(d.first):], body)
	}
	// 根目录是固定区域，不是簇链。簇 2 留给根目录内容（. / .. 不写），
	// 这样目录项与子目录的「.. 」都有一个合法首簇。
	// 根目录内容也落在一个簇里，再把固定根目录区指向它。
	root.first = alloc(1)
	writeDir(root, 0)
	// 根目录内容实际写在 root 簇里，再把根条目搬到固定根目录区。
	rootData := img[clOff(root.first) : clOff(root.first)+int(rootSecs)*efiSectorSize]
	rootOff := int(efiReserved+efiNFATs*fatsz) * efiSectorSize
	copy(img[rootOff:], rootData)
	copy(img[int(efiReserved+fatsz)*efiSectorSize:], fat[:fatsz*efiSectorSize])
	return img, nil
}

// ---------- ISO9660 + El Torito（EFI 平台） ----------

type isoNode struct {
	name    string // 普通卷 8.3 大写；目录用大写名
	isDir   bool
	data    []byte
	kids    []*isoNode
	parent  *isoNode
	extent  uint32
	bytelen uint32
	level   int
	seq     int
}

func isoBuildTree(files []efiFile) (*isoNode, error) {
	root := &isoNode{isDir: true, name: ""}
	for _, f := range files {
		segs := strings.Split(strings.TrimPrefix(f.Path, "/"), "/")
		cur := root
		for i, seg := range segs {
			last := i == len(segs)-1
			var found *isoNode
			for _, k := range cur.kids {
				if strings.EqualFold(k.name, seg) {
					found = k
					break
				}
			}
			if found == nil {
				name := strings.ToUpper(seg)
				if !last && name == "" {
					return nil, fmt.Errorf("iso: 空目录名")
				}
				node := &isoNode{name: name, isDir: !last, parent: cur}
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

func isoDirRecordLen(name string) int {
	n := 33 + len(name)
	if n%2 == 1 {
		n++
	}
	return n
}

func isoDirDataLen(d *isoNode) uint32 {
	if !d.isDir {
		return 0
	}
	total := 68 // . 与 ..（名字都是 1 字节，记录 34 字节）
	for _, k := range d.kids {
		n := k.name
		if !k.isDir {
			n = isoFileIdent(k.name)
		}
		total += isoDirRecordLen(n)
	}
	return uint32(total)
}

// isoFileIdent 生成 8.3 文件标识（含 ;1）。超出 8.3 时按 ISO Level 1 规则丢弃。
func isoFileIdent(name string) string {
	u := strings.ToUpper(name)
	base, ext := u, ""
	if i := strings.LastIndexByte(u, '.'); i > 0 {
		base, ext = u[:i], u[i+1:]
	}
	if len(base) > 8 {
		base = base[:8]
	}
	if len(ext) > 3 {
		ext = ext[:3]
	}
	if ext == "" {
		return base + ".;1"
	}
	return base + "." + ext + ";1"
}

func isoWriteBoth32(b []byte, v uint32) {
	binary.LittleEndian.PutUint32(b[0:], v)
	binary.BigEndian.PutUint32(b[4:], v)
}

func isoWriteBoth16(b []byte, v uint16) {
	binary.LittleEndian.PutUint16(b[0:], v)
	binary.BigEndian.PutUint16(b[2:], v)
}

func isoDate7() []byte {
	// 2026-11-22 20:00:00 +00（ISO 9660 7 字节时间戳）
	return []byte{126, 11, 22, 20, 0, 0, 0}
}

func isoBuildRecord(extent, length uint32, isDir bool, name string) []byte {
	n := isoDirRecordLen(name)
	b := make([]byte, n)
	b[0] = byte(n)
	isoWriteBoth32(b[2:], extent)
	isoWriteBoth32(b[10:], length)
	copy(b[18:], isoDate7())
	if isDir {
		b[25] = 0x02
	} else {
		b[25] = 0x00
	}
	isoWriteBoth16(b[28:], 1)
	b[32] = byte(len(name))
	copy(b[33:], name)
	return b
}

// buildEFIBootISO 组装一张最小 ISO9660 + El Torito（platform 0xEF）引导光盘。
// bootImage 作为无仿真 EFI 引导映像（FAT），files 同时写进 ISO 文件系统，
// 供 GRUB 从光盘读 grub.conf 与内核/initrd。
func buildEFIBootISO(files []efiFile, bootImage []byte, volumeID string) ([]byte, error) {
	root, err := isoBuildTree(files)
	if err != nil {
		return nil, err
	}
	// 目录顺序：按层级排序（先根、再一级、再二级），path table 的顺序以此为准。
	var dirs []*isoNode
	var walk func(d *isoNode, level int)
	walk = func(d *isoNode, level int) {
		d.level = level
		d.seq = len(dirs)
		dirs = append(dirs, d)
		kids := append([]*isoNode(nil), d.kids...)
		sort.Slice(kids, func(i, j int) bool { return kids[i].name < kids[j].name })
		for _, k := range kids {
			if k.isDir {
				walk(k, level+1)
			}
		}
	}
	walk(root, 1)

	// path table（L 小端 / M 大端），根用 1 字节 0x00。
	lptLen, mptLen := 0, 0
	ptNames := make([]string, len(dirs))
	for i, d := range dirs {
		if i == 0 {
			ptNames[i] = "\x00"
		} else {
			ptNames[i] = d.name
		}
		n := 8 + len(ptNames[i])
		if n%2 == 1 {
			n++
		}
		lptLen += n
		mptLen += n
	}
	if lptLen > isoBlockSize || mptLen > isoBlockSize {
		return nil, fmt.Errorf("iso: path table 超过一个扇区")
	}

	// 分配目录 extent（按 dirs 顺序，连续排布）。
	next := uint32(22)
	for _, d := range dirs {
		d.bytelen = isoDirDataLen(d)
		d.extent = next
		nsec := (d.bytelen + isoBlockSize - 1) / isoBlockSize
		if nsec == 0 {
			nsec = 1
		}
		next += nsec
	}
	// 引导映像 next，其后各文件。
	bootLBA := next
	bootSectors := (len(bootImage) + isoBlockSize - 1) / isoBlockSize
	next += uint32(bootSectors)
	var fileNodes []*isoNode
	for _, d := range dirs {
		kids := append([]*isoNode(nil), d.kids...)
		sort.Slice(kids, func(i, j int) bool { return kids[i].name < kids[j].name })
		for _, k := range kids {
			if !k.isDir {
				k.extent = next
				k.bytelen = uint32(len(k.data))
				fileNodes = append(fileNodes, k)
				nsec := (len(k.data) + isoBlockSize - 1) / isoBlockSize
				next += uint32(nsec)
			}
		}
	}
	totalSectors := next
	img := make([]byte, int(totalSectors)*isoBlockSize)

	volID := strings.ToUpper(volumeID)
	if len(volID) > 32 {
		volID = volID[:32]
	}
	pad := func(b []byte, s string, at, n int) {
		sp := make([]byte, n)
		for i := range sp {
			sp[i] = ' '
		}
		copy(sp, s)
		copy(b[at:at+n], sp)
	}

	// PVD
	pvd := img[16*isoBlockSize:]
	pvd[0], pvd[1], pvd[2], pvd[3], pvd[4] = 1, 'C', 'D', '0', '0'
	pvd[5] = 1
	pad(pvd, "OOB-M1", 8, 32)
	pad(pvd, volID, 40, 32)
	isoWriteBoth32(pvd[80:], totalSectors)
	isoWriteBoth16(pvd[120:], 1)
	isoWriteBoth16(pvd[124:], 1)
	isoWriteBoth16(pvd[128:], isoBlockSize)
	isoWriteBoth32(pvd[132:], uint32(lptLen))
	binary.LittleEndian.PutUint32(pvd[140:], 19)
	binary.BigEndian.PutUint32(pvd[148:], 20)
	pad(pvd, "OOB-M1", 318, 128)
	pad(pvd, "OOB-M1", 446, 128)
	pad(pvd, "OOB-M1", 574, 128)
	pad(pvd, "OOB-M1", 702, 128)
	pad(pvd, "OOB-M1 EFI BOOT", 814, 128)
	// 卷创建/修改时间
	copy(pvd[813:], isoDate7())
	copy(pvd[830:], isoDate7())
	copy(pvd[847:], isoDate7())
	copy(pvd[864:], []byte{0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
	pvd[881] = 1
	rootRec := isoBuildRecord(root.extent, root.bytelen, true, "\x00")
	copy(pvd[156:156+len(rootRec)], rootRec)

	// Boot Record Volume Descriptor（El Torito）
	brvd := img[17*isoBlockSize:]
	brvd[0], brvd[1], brvd[2], brvd[3], brvd[4] = 0, 'C', 'D', '0', '0'
	brvd[5] = 1
	copy(brvd[7:39], "EL TORITO SPECIFICATION")
	binary.LittleEndian.PutUint32(brvd[0x47:], 21)

	// 卷描述符集结束符
	ts := img[18*isoBlockSize:]
	ts[0], ts[1], ts[2], ts[3], ts[4] = 255, 'C', 'D', '0', '0'
	ts[5] = 1

	// path table L / M
	lpt := img[19*isoBlockSize:]
	mpt := img[20*isoBlockSize:]
	offL, offM := 0, 0
	for i, d := range dirs {
		name := ptNames[i]
		parent := 1
		if i > 0 {
			parent = d.parent.seq + 1
		}
		n := 8 + len(name)
		if n%2 == 1 {
			n++
		}
		binary.LittleEndian.PutUint32(lpt[offL:], d.extent)
		binary.LittleEndian.PutUint16(lpt[offL+4:], uint16(parent))
		lpt[offL+6] = byte(len(name))
		copy(lpt[offL+8:], name)
		binary.BigEndian.PutUint32(mpt[offM:], d.extent)
		binary.BigEndian.PutUint16(mpt[offM+4:], uint16(parent))
		mpt[offM+6] = byte(len(name))
		copy(mpt[offM+8:], name)
		offL += n
		offM += n
	}

	// El Torito 引导目录（platform 0xEF）
	cat := img[21*isoBlockSize:]
	cat[0] = 0x01
	cat[1] = 0xEF // EFI System Partition 平台
	// ID 24 字节留空；校验和 = -(前 8 个 16 位字之和)
	var sum uint16
	for i := 0; i < 16; i += 2 {
		sum += binary.LittleEndian.Uint16(cat[i:])
	}
	cks := uint16(0)
	if sum != 0 {
		cks = uint16(0x10000 - uint32(sum))
	}
	binary.LittleEndian.PutUint16(cat[28:], cks)
	cat[30], cat[31] = 0x55, 0xAA
	ent := cat[32:]
	ent[0] = 0x88
	ent[1] = 0x00 // 无仿真
	binary.LittleEndian.PutUint16(ent[2:], 0)
	ent[4] = 0
	cnt := len(bootImage) / efiSectorSize
	if cnt > 0xFFFF {
		cnt = 0xFFFF
	}
	binary.LittleEndian.PutUint16(ent[6:], uint16(cnt))
	binary.LittleEndian.PutUint32(ent[8:], bootLBA)

	// 目录内容
	for _, d := range dirs {
		buf := make([]byte, 0, d.bytelen)
		buf = append(buf, isoBuildRecord(d.extent, d.bytelen, true, "\x00")...)
		parentExtent := d.extent
		parentLen := d.bytelen
		if d.parent != nil {
			parentExtent = d.parent.extent
			parentLen = d.parent.bytelen
		}
		buf = append(buf, isoBuildRecord(parentExtent, parentLen, true, "\x01")...)
		kids := append([]*isoNode(nil), d.kids...)
		sort.Slice(kids, func(i, j int) bool { return kids[i].name < kids[j].name })
		for _, k := range kids {
			if k.isDir {
				buf = append(buf, isoBuildRecord(k.extent, k.bytelen, true, k.name)...)
			} else {
				buf = append(buf, isoBuildRecord(k.extent, k.bytelen, false, isoFileIdent(k.name))...)
			}
		}
		copy(img[int(d.extent)*isoBlockSize:], buf)
	}
	copy(img[int(bootLBA)*isoBlockSize:], bootImage)
	for _, f := range fileNodes {
		copy(img[int(f.extent)*isoBlockSize:], f.data)
	}
	return img, nil
}

// RHEL6EFIBootISO 生成一张「给 RHEL6 世代系统做 UEFI 装机」的引导光盘镜像。
// grubEFI 为 DVD 里 EFI/BOOT/BOOTX64.efi（GRUB 0.97-EFI）；kernel/initrd 从资产目录读。
// kernelArgs 为该系统的 repo=/stage2=/ks= 参数串。
func RHEL6EFIBootISO(grubEFI, kernel, initrd []byte, volumeID, kernelArgs string) ([]byte, error) {
	if len(grubEFI) == 0 || len(kernel) == 0 || len(initrd) == 0 {
		return nil, fmt.Errorf("efi boot iso: 缺少 grub.efi / kernel / initrd")
	}
	conf := volumeID + "\n" +
		"default=0\ntimeout 5\nhiddenmenu\n" +
		"title Oracle Linux 6.10 unattended via OOB-M1\n" +
		"\tkernel /images/pxeboot/vmlinuz " + kernelArgs + "\n" +
		"\tinitrd /images/pxeboot/initrd.img\n"
	// FAT 引导映像只放固件必须看到的那个可执行文件：FAT 的 8.3 限制存不下
	// "grub.conf"（扩展名 4 字符），实测也证明 GRUB 读的是光盘卷而不是这块内存盘，
	// 所以配置一律放在 ISO 卷（Joliet 保留小写长名）。
	fatFiles := []efiFile{
		{Path: "EFI/BOOT/BOOTX64.efi", Data: grubEFI},
	}
	fat, err := buildEFIBootFAT(fatFiles, "OL6EFIBOOT")
	if err != nil {
		return nil, err
	}
	files := []efiFile{
		{Path: "grub.conf", Data: []byte(conf)},
		{Path: "efidefault", Data: []byte(conf)},
		{Path: "EFI/BOOT/BOOTX64.efi", Data: grubEFI},
		{Path: "EFI/BOOT/grub.conf", Data: []byte(conf)},
		{Path: "EFI/BOOT/BOOTX64.conf", Data: []byte(conf)},
		{Path: "boot/grub/grub.conf", Data: []byte(conf)},
		{Path: "boot/grub/menu.lst", Data: []byte(conf)},
		{Path: "images/pxeboot/vmlinuz", Data: kernel},
		{Path: "images/pxeboot/initrd.img", Data: initrd},
		{Path: "ol6efi.img", Data: fat},
	}
	return buildEFIBootISOJoliet(files, fat, volumeID)
}

// ReadFileBytes 按 ISO 内路径把文件读进内存（大小受 max 限制）。
func (v *ISOVolume) ReadFileBytes(isoPath string, max int64) ([]byte, bool) {
	if v == nil || v.r == nil {
		return nil, false
	}
	extent, length, ok := v.lookupPath(isoPath)
	if !ok || int64(length) > max {
		return nil, false
	}
	buf := make([]byte, length)
	if _, err := v.r.ReadAt(buf, int64(extent)*int64(v.blockSize)); err != nil {
		return nil, false
	}
	return buf, true
}

// buildRHEL6EFIBootISOFor 为一台 RHEL6 目标机构造引导 ISO。
// kernelName/initrdName 是资产清单内的相对名；isoName 是整盘 ISO 资产名（取 grub.efi）。
func (s *Service) buildRHEL6EFIBootISOFor(assetDir, kernelName, initrdName, isoName, volumeID, kernelArgs string) ([]byte, error) {
	max := s.cfg.ISOMaxBytes
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	kernel, err := os.ReadFile(filepath.Join(assetDir, filepath.FromSlash(kernelName)))
	if err != nil {
		return nil, err
	}
	initrd, err := os.ReadFile(filepath.Join(assetDir, filepath.FromSlash(initrdName)))
	if err != nil {
		return nil, err
	}
	var grub []byte
	if isoName != "" {
		f, ferr := os.Open(filepath.Join(assetDir, filepath.FromSlash(isoName)))
		if ferr == nil {
			defer f.Close()
			st, serr := f.Stat()
			if serr == nil {
				if vol, perr := ParseISO9660(f, st.Size()); perr == nil {
					for _, p := range []string{"EFI/BOOT/BOOTX64.efi", "EFI/redhat/grub.efi"} {
						if b, ok := vol.ReadFileBytes(p, 4<<20); ok && len(b) > 0 {
							grub = b
							break
						}
					}
				}
			}
		}
	}
	if len(grub) == 0 {
		return nil, fmt.Errorf("efi boot iso: ISO 内未找到 EFI 引导器")
	}
	return RHEL6EFIBootISO(grub, kernel, initrd, volumeID, kernelArgs)
}
