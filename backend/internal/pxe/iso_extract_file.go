// iso_extract_file.go —— 按 ISO 内相对路径提取单个文件（NFS 仓库准备用）。
//
// 与 ExtractKernel 的白名单挑选不同，这里由调用方指定 ISO 内路径
// （如 casper/filesystem.squashfs、.disk/info），用于把 casper 需要的
// squashfs 单独抽成 NFS 可导出的仓库目录，避免整盘 ISO 下载进内存。
package pxe

import (
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// isoListBaseDir 列出一个基础卷（PVD/type1）目录的项。名字是 8.3 ASCII，
// 可能带 ";1" 版本后缀，这里剥掉。有界行为与 jolietListDir 一致：
// 单目录区 ≤8MiB、单记录 ≤4096、扇区填充跳到下一块边界、坏记录跳过。
func (v *ISOVolume) isoListBaseDir(extent, length uint32) []jolietDirEntry {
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
		i += L
		if 33+idLen > L {
			continue
		}
		raw := string(rec[33 : 33+idLen])
		if idLen == 1 && (raw[0] == 0x00 || raw[0] == 0x01) {
			continue // . 与 ..
		}
		raw = strings.TrimSuffix(raw, ";1")
		out = append(out, jolietDirEntry{
			name:   raw,
			isDir:  rec[25]&0x02 != 0,
			extent: binary.LittleEndian.Uint32(rec[2:6]),
			length: binary.LittleEndian.Uint32(rec[10:14]),
		})
	}
	return out
}

// splitISOPath 把 "casper/filesystem.squashfs" 拆成段，拒绝空段与 ".."。
func splitISOPath(p string) []string {
	p = strings.TrimPrefix(strings.ReplaceAll(strings.TrimSpace(p), "\\", "/"), "/")
	p = strings.TrimSuffix(p, "/")
	if p == "" || strings.Contains(p, "..") {
		return nil
	}
	segs := strings.Split(p, "/")
	for _, s := range segs {
		if s == "" {
			return nil
		}
	}
	return segs
}

// lookupFrom 从某卷的根目录逐段下降，定位文件。joliet 决定用 Joliet 名解码
// 还是基础卷 8.3 名；中间段必须命中目录，最后一段必须命中普通文件。
func (v *ISOVolume) lookupFrom(root, rootLen uint32, joliet bool, segs []string) (jolietDirEntry, bool) {
	dirs := []jolietDirEntry{{isDir: true, extent: root, length: rootLen}}
	for i, seg := range segs {
		last := i == len(segs)-1
		var next []jolietDirEntry
		for _, d := range dirs {
			var ents []jolietDirEntry
			if joliet {
				ents = v.jolietListDir(d.extent, d.length)
			} else {
				ents = v.isoListBaseDir(d.extent, d.length)
			}
			for _, e := range ents {
				if !strings.EqualFold(e.name, seg) {
					continue
				}
				if last == e.isDir {
					continue // 中间段要目录、末段要文件
				}
				next = append(next, e)
				if len(next) >= isoJolietMaxDirs {
					break
				}
			}
		}
		if len(next) == 0 {
			return jolietDirEntry{}, false
		}
		dirs = next
	}
	return dirs[0], true
}

// lookupPath 按 ISO 内相对路径定位文件，优先 Joliet 长名卷、回退基础卷。
func (v *ISOVolume) lookupPath(isoPath string) (uint32, uint32, bool) {
	segs := splitISOPath(isoPath)
	if v == nil || len(segs) == 0 {
		return 0, 0, false
	}
	if v.hasJoliet && v.jolietRootLen != 0 {
		if e, ok := v.lookupFrom(v.jolietRoot, v.jolietRootLen, true, segs); ok {
			return e.extent, e.length, true
		}
	}
	if v.pvdRootLen != 0 {
		if e, ok := v.lookupFrom(v.pvdRoot, v.pvdRootLen, false, segs); ok {
			return e.extent, e.length, true
		}
	}
	// 兜底：解析期白名单已收录的产物（vmlinuz/initrd 等），用目录+名匹配。
	want := strings.Join(segs, "/")
	for i := range v.files {
		f := &v.files[i]
		got := f.name
		if f.dir != "" {
			got = f.dir + "/" + f.name
		}
		if strings.EqualFold(got, want) {
			return f.extent, f.length, true
		}
	}
	return 0, 0, false
}

// ExtractFileTo 把 ISO 内 isoPath 指向的文件写到 outFile（原子落盘）。
// 匹配大小写不敏感，Joliet 长名优先。max <= 0 时用 defaultISOMaxBytes；
// 超出 max 返回 CodeISOBad。
func (v *ISOVolume) ExtractFileTo(isoPath, outFile string, max int64) (int64, error) {
	if v == nil {
		return 0, NewErr(CodeISOBad)
	}
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	extent, length, ok := v.lookupPath(isoPath)
	if !ok {
		return 0, NewErr(CodeKernelMissing)
	}
	off := int64(extent) * v.blockSize
	n := int64(length)
	if off < 0 || n <= 0 || off+n > v.size || n > max {
		return 0, NewErr(CodeISOBad)
	}
	if err := ensureDir(filepath.Dir(outFile)); err != nil {
		return 0, NewErr(CodeISOBad)
	}
	tmp := outFile + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, NewErr(CodeISOBad)
	}
	written, cerr := io.Copy(f, io.NewSectionReader(v.r, off, n))
	if cerr != nil {
		f.Close()
		os.Remove(tmp)
		return 0, NewErr(CodeISOBad)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return 0, NewErr(CodeISOBad)
	}
	if written != n {
		os.Remove(tmp)
		return 0, NewErr(CodeISOBad)
	}
	if err := os.Rename(tmp, outFile); err != nil {
		os.Remove(tmp)
		return 0, NewErr(CodeISOBad)
	}
	return written, nil
}

// HasFile 报告 ISO 内是否存在 isoPath（大小写不敏感，Joliet 长名优先）。
func (v *ISOVolume) HasFile(isoPath string) bool {
	if v == nil {
		return false
	}
	_, n, ok := v.lookupPath(isoPath)
	return ok && n > 0
}

// HasCasperSession 报告这是不是 casper 系（Ubuntu/Kylin 桌面）ISO：
// casper/ 目录下至少存在一个 .squashfs 层。
//
// 注意 24.04 起的目录形态：casper/ 里不再有单一 filesystem.squashfs，
// 而是 minimal.<variant>.squashfs / minimal.standard.live.squashfs 等多个
// 分层镜像 + install-sources.yaml（type: fsimage-layered），所以判定按
// 「casper 下有任何 .squashfs」而不是按固定文件名。
func (v *ISOVolume) HasCasperSession() bool {
	if v == nil || !v.hasJoliet || v.jolietRootLen == 0 {
		return false
	}
	for _, e := range v.jolietListDir(v.jolietRoot, v.jolietRootLen) {
		if !e.isDir || !strings.EqualFold(e.name, "casper") {
			continue
		}
		for _, c := range v.jolietListDir(e.extent, e.length) {
			if !c.isDir && strings.HasSuffix(strings.ToLower(c.name), ".squashfs") && c.length > 0 {
				return true
			}
		}
	}
	return false
}

// ExtractAt 按 extent/length 直接写出单个文件（原子落盘），供全树导出复用。
func (v *ISOVolume) ExtractAt(extent, length uint32, outFile string, max int64) (int64, error) {
	if v == nil {
		return 0, NewErr(CodeISOBad)
	}
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	off := int64(extent) * v.blockSize
	n := int64(length)
	if off < 0 || n <= 0 || off+n > v.size || n > max {
		return 0, NewErr(CodeISOBad)
	}
	if err := ensureDir(filepath.Dir(outFile)); err != nil {
		return 0, NewErr(CodeISOBad)
	}
	tmp := outFile + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return 0, NewErr(CodeISOBad)
	}
	written, cerr := io.Copy(f, io.NewSectionReader(v.r, off, n))
	if cerr != nil {
		f.Close()
		os.Remove(tmp)
		return 0, NewErr(CodeISOBad)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return 0, NewErr(CodeISOBad)
	}
	if written != n {
		os.Remove(tmp)
		return 0, NewErr(CodeISOBad)
	}
	if err := os.Rename(tmp, outFile); err != nil {
		os.Remove(tmp)
		return 0, NewErr(CodeISOBad)
	}
	return written, nil
}

// ExportISOTo 把整张 ISO 的 Joliet 目录树原样导出到 dst（保持相对路径）。
//
// 为什么不只导 casper/：24.04 的 desktop ISO 把 live 系统拆成多层
// （minimal.standard.live.squashfs + minimal.standard.squashfs + 语言层），
// subiquity 后续还要从 pool/ 与 dists/ 取安装包，只导 casper/ 会缺件；
// 整树导出的代价是磁盘占用≈ISO 大小，收益是目标机不必下载整盘进内存。
//
// maxTotal 是全树字节上限（超出返回 T 码错误）；depth 沿用 isoMaxWalkDepth。
func (v *ISOVolume) ExportISOTo(dst string, maxTotal int64) (int64, error) {
	if v == nil || !v.hasJoliet || v.jolietRootLen == 0 || dst == "" {
		return 0, NewErr(CodeISOBad)
	}
	if maxTotal <= 0 {
		maxTotal = defaultISOMaxBytes
	}
	var total int64
	var files int
	visited := make(map[uint32]bool)
	var walk func(extent, length uint32, rel string, depth int) error
	walk = func(extent, length uint32, rel string, depth int) error {
		if depth > isoMaxWalkDepth || visited[extent] || files > isoRepoMaxEntries {
			return nil
		}
		visited[extent] = true
		for _, c := range v.jolietListDir(extent, length) {
			name, ok := safeRepoName(c.name)
			if !ok {
				continue // 不安全/非 ASCII 名一律跳过，不阻断整树
			}
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			out := filepath.Join(dst, filepath.FromSlash(childRel))
			if c.isDir {
				if err := os.MkdirAll(out, 0o755); err != nil {
					return NewErr(CodeISOBad)
				}
				if err := walk(c.extent, c.length, childRel, depth+1); err != nil {
					return err
				}
				continue
			}
			if c.length <= 0 {
				continue // 0 字节文件（ISO 里偶有占位项）：跳过，不阻断整树
			}
			total += int64(c.length)
			if total > maxTotal {
				return NewErr(CodeISOBad)
			}
			if _, err := v.ExtractAt(c.extent, c.length, out, maxTotal); err != nil {
				return err
			}
			files++
		}
		return nil
	}
	if err := walk(v.jolietRoot, v.jolietRootLen, "", 0); err != nil {
		return 0, err
	}
	return total, nil
}
