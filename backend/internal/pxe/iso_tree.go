package pxe

// iso_tree.go —— SUSE 系 ISO 的完整安装树解包。
//
// 背景：openSUSE / SUSE 的 RPM 不在 Packages/，而在根级 x86_64/ 与 noarch/；
// 元数据依赖 media.1/products、repodata/，引导件在 boot/x86_64/loader/。
// 旧的 extractInstallRepo 只认 repodata + Packages，导入后安装树是空的，
// 现场只能 Mount-DiskImage + robocopy 手工补（证据不可用于验收）。
//
// 这里按相对路径落盘整棵安装树，并复用 repomd/primary 的真实文件名清单
// 还原 Joliet 截断名（SUSE 的 repodata 长名是 SHA512(128hex)+后缀，143 字符，
// 既不等于 checksum 也超出 Joliet 上限，必须按唯一前缀匹配）。

import (
	"io"
	"path/filepath"
	"strings"
)

type treeFile struct {
	rel    string // ISO 内相对路径（/ 分隔）
	extent uint32
	length uint32
}

var suseTreeDirs = map[string]bool{
	"x86_64":   true,
	"noarch":   true,
	"repodata": true,
	"media.1":  true,
	"boot":     true,
	"docu":     true,
	"efi":      true,
}

// hasInstallTree 判定是否为 SUSE 系安装树：根目录同时具备 x86_64 与 media.1。
// 只有 Joliet 视图可用时才成立（Debian/Ubuntu 无此结构，走旧仓库解包）。
func (v *ISOVolume) hasInstallTree() bool {
	if v == nil || !v.hasJoliet {
		return false
	}
	hasX86, hasMedia := false, false
	for _, e := range v.jolietListDir(v.jolietRoot, v.jolietRootLen) {
		if !e.isDir {
			continue
		}
		switch strings.ToLower(e.name) {
		case "x86_64":
			hasX86 = true
		case "media.1":
			hasMedia = true
		}
	}
	return hasX86 && hasMedia
}

// installTreeFiles 递归收集安装树内所有文件（含根级小文件）。
// 有界：深度 ≤ isoMaxWalkDepth、文件数 ≤ isoRepoMaxEntries、目录按 extent 去重。
func (v *ISOVolume) installTreeFiles() []treeFile {
	out := make([]treeFile, 0, 4096)
	root := v.jolietListDir(v.jolietRoot, v.jolietRootLen)
	visitedDir := make(map[uint32]bool)
	var walk func(rel string, extent, length uint32, depth int)
	walk = func(rel string, extent, length uint32, depth int) {
		if depth > isoMaxWalkDepth || len(out) >= isoRepoMaxEntries || visitedDir[extent] {
			return
		}
		visitedDir[extent] = true
		for _, e := range v.jolietListDir(extent, length) {
			if len(out) >= isoRepoMaxEntries {
				return
			}
			name := e.name
			if name == "" || strings.ContainsAny(name, "/\\") {
				continue
			}
			childRel := name
			if rel != "" {
				childRel = rel + "/" + name
			}
			if e.isDir {
				walk(childRel, e.extent, e.length, depth+1)
				continue
			}
			if e.length == 0 {
				continue
			}
			out = append(out, treeFile{rel: childRel, extent: e.extent, length: e.length})
		}
	}
	for _, e := range root {
		if e.isDir {
			if !suseTreeDirs[strings.ToLower(e.name)] {
				continue
			}
			walk(e.name, e.extent, e.length, 1)
			continue
		}
		// 根级文件（.treeinfo / CHECKSUMS / content / license 等）。
		if e.length > 0 {
			out = append(out, treeFile{rel: e.name, extent: e.extent, length: e.length})
		}
	}
	return out
}

func (v *ISOVolume) extractInstallTree(outDir string, max int64) ([]Artifact, error) {
	if v == nil || v.outSHA12 == "" || !v.hasInstallTree() {
		return []Artifact{}, nil
	}
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	files := v.installTreeFiles()
	if len(files) == 0 {
		return []Artifact{}, nil
	}
	// 用安装树自身构建 repoEntry 视图，供 repomd/primary 解析与命名还原复用。
	entries := make([]repoEntry, 0, len(files))
	for _, f := range files {
		entries = append(entries, repoEntry{
			name:   path_Base(f.rel),
			kind:   treeEntryKind(f.rel),
			extent: f.extent,
			length: f.length,
		})
	}
	// repodata：checksum 映射（CentOS 式截断名）+ 唯一前缀映射（SUSE 长名）。
	checksumFixed := v.repomdRepodataNames(entries)
	prefixFixed := matchTruncatedPackageNames(repoShortNames(entries, "repodata"), v.repomdRepodataRealNames(entries))
	pkgFixed := matchTruncatedPackageNames(repoShortNames(entries, "repo-package"), v.repomdPrimaryRealNames(entries))

	base := filepath.Join(outDir, v.outSHA12)
	out := make([]Artifact, 0, len(files))
	seen := make(map[string]bool, len(files))
	for _, f := range files {
		if int64(f.length) > max {
			continue
		}
		rel := f.rel
		name := path_Base(rel)
		dir := path_Dir(rel)
		kind := treeEntryKind(rel)
		switch kind {
		case "repodata":
			lower := strings.ToLower(name)
			if fixed, ok := prefixFixed[lower]; ok {
				name = fixed
			} else if fixed, ok := checksumFixed[lower]; ok {
				name = fixed
			}
			rel = joinRel(dir, name)
		case "repo-package":
			if fixed, ok := pkgFixed[strings.ToLower(name)]; ok {
				rel = joinRel(dir, fixed)
			}
		}
		if seen[rel] {
			continue
		}
		seen[rel] = true
		targetDir := filepath.Join(base, filepath.FromSlash(dir))
		if err := ensureDir(targetDir); err != nil {
			return nil, NewErr(CodeISOBad)
		}
		dest, err := safeJoin(targetDir, path_Base(rel))
		if err != nil {
			continue
		}
		sr := io.NewSectionReader(v.r, int64(f.extent)*v.blockSize, int64(f.length))
		sum, err := atomicWrite(dest, sr, max)
		if err != nil {
			return nil, NewErr(CodeISOBad)
		}
		out = append(out, Artifact{
			Name: rel, Kind: kind, Size: int64(f.length), SHA256: sum, Path: dest,
		})
	}
	return out, nil
}

func treeEntryKind(rel string) string {
	lower := strings.ToLower(rel)
	switch {
	case strings.HasPrefix(lower, "repodata/"):
		return "repodata"
	case strings.HasPrefix(lower, "x86_64/"), strings.HasPrefix(lower, "noarch/"):
		return "repo-package"
	default:
		return "install-tree"
	}
}

// joinRel / path_Base / path_Dir 是 path 包的最小封装（ISO 内恒用 / 分隔）。
func joinRel(dir, name string) string {
	if dir == "" || dir == "." {
		return name
	}
	return dir + "/" + name
}

func path_Base(rel string) string {
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		return rel[i+1:]
	}
	return rel
}

func path_Dir(rel string) string {
	if i := strings.LastIndex(rel, "/"); i >= 0 {
		return rel[:i]
	}
	return ""
}
