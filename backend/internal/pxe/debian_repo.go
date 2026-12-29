package pxe

// debian_repo.go —— Debian 安装树的解包与本地 apt 仓库签名。
//
// 背景：Debian netinst 的 apt 源不是整盘 ISO 文件，而是 ISO 里的
// dists/ + pool/ 目录树。d-i 的 base-installer 与 apt-setup 都按 HTTP 相对
// 路径抓取；如果只提取 vmlinuz/initrd，现场会停在“Downloading a file failed”
// 或 “Release is not signed”。本文件做两件事：
//  1) 从 ISO 的 Joliet 卷按原路径解包 dists/ 与 pool/ 到 iso/<sha12>/；
//  2) 用本实例的专用 GPG key 重签每个 dists/<suite>/Release，生成
//     Release.gpg / InRelease，并把公钥以 oob-repo-key.asc 暴露在安装树根。
//
// 安全边界：ISO 内路径逐段校验（可打印 ASCII、拒绝 . / .. / 斜杠 / 反斜杠），
// 落盘前用 safeJoin 限定在 iso/<sha12>/ 内；单文件与总量均有上限，拒绝符号链接。

import (
	"bytes"
	"crypto"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/crypto/openpgp"
	"golang.org/x/crypto/openpgp/armor"
	"golang.org/x/crypto/openpgp/clearsign"
	"golang.org/x/crypto/openpgp/packet"
)

const (
	isoDebianMaxFiles      = 20000
	isoDebianMaxDepth      = 12
	isoDebianMaxTotalBytes = int64(8) << 30 // 8 GiB：覆盖 netinst / DVD 安装树
	repoKeyDirName         = ".oob-repo-key"
	repoPublicKeyName      = "oob-repo-key.asc"
	// 二进制公钥：d-i 的 net-retriever 用 gpgv 读 /usr/share/keyrings/archive.gpg，
	// 只认二进制 keyring，不读 apt 的 trusted.gpg.d；安装器需要把它 append 进
	// archive.gpg，才能在不关闭校验的前提下拉安装器组件。
	repoPublicKeyBinaryName = "oob-repo-key.gpg"
)

// ExtractDebianTree 把 Joliet 卷根下的 dists/ 与 pool/ 原路径解包到
// <outDir>/<outSHA12>/，返回文件数与字节数。无 Joliet / 无这两个目录时
// 返回 0,nil（非 Debian 介质走原链路，零回归）。
func (v *ISOVolume) ExtractDebianTree(outDir string, max int64) (int, int64, error) {
	if v == nil || !v.hasJoliet || v.outSHA12 == "" {
		return 0, 0, nil
	}
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	base := filepath.Join(outDir, v.outSHA12)
	if err := ensureDir(base); err != nil {
		return 0, 0, NewErr(CodeISOBad)
	}
	files, total := 0, int64(0)
	visited := make(map[uint32]bool)
	var walk func(dir jolietDirEntry, rel string, depth int) error
	walk = func(dir jolietDirEntry, rel string, depth int) error {
		if depth > isoDebianMaxDepth || visited[dir.extent] {
			return nil
		}
		visited[dir.extent] = true
		for _, child := range v.jolietListDir(dir.extent, dir.length) {
			if child.name == "." || child.name == ".." || !safeTreeSegment(child.name) {
				continue
			}
			childRel := path.Join(rel, child.name)
			if len(childRel) > 1024 {
				return NewErr(CodeISOBad)
			}
			if child.isDir {
				if err := walk(child, childRel, depth+1); err != nil {
					return err
				}
				continue
			}
			if child.length == 0 || int64(child.length) > max {
				continue
			}
			if files >= isoDebianMaxFiles || total+int64(child.length) > isoDebianMaxTotalBytes {
				return NewErr(CodeISOBad)
			}
			dest, err := safeJoin(base, childRel)
			if err != nil {
				continue // 不安全路径：跳过单项，不阻断整盘导入
			}
			if info, serr := os.Lstat(dest); serr == nil {
				if info.Mode()&os.ModeSymlink != 0 {
					continue
				}
				if info.Mode().IsRegular() && info.Size() == int64(child.length) {
					files++
					total += int64(child.length)
					continue // 已解包且大小一致：幂等跳过，避免重复导入重写整棵树
				}
			}
			sr := io.NewSectionReader(v.r, int64(child.extent)*v.blockSize, int64(child.length))
			if _, werr := atomicWrite(dest, sr, max); werr != nil {
				return NewErr(CodeISOBad)
			}
			files++
			total += int64(child.length)
		}
		return nil
	}

	top := jolietDirEntry{isDir: true, extent: v.jolietRoot, length: v.jolietRootLen}
	for _, e := range v.jolietListDir(top.extent, top.length) {
		if !e.isDir || e.name == "." || e.name == ".." {
			continue
		}
		if !strings.EqualFold(e.name, "dists") && !strings.EqualFold(e.name, "pool") {
			continue
		}
		if !safeTreeSegment(e.name) {
			continue
		}
		if err := walk(e, e.name, 0); err != nil {
			return files, total, err
		}
	}
	return files, total, nil
}

// safeTreeSegment 校验 ISO 内单个路径片段：只允许可打印 ASCII，拒绝路径分隔符、
// 控制字符与 ..，长度上限 255。Debian 包名允许 + ~ : 等字符，因此不做白名单收窄。
func safeTreeSegment(name string) bool {
	if name == "" || len(name) > 255 || name == "." || name == ".." ||
		strings.Contains(name, "..") || strings.ContainsAny(name, "/\\") {
		return false
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x21 || name[i] > 0x7e {
			return false
		}
	}
	return true
}

// SignDebianRepo 为 iso/<sha12>/dists/*/Release 生成 Release.gpg 与 InRelease，
// 并把 ASCII-armored 公钥写到安装树根 oob-repo-key.asc。返回签过的 suite 列表。
// 私钥保存在 AssetDir/.oob-repo-key/private.asc，权限 0600，绝不进入 HTTP 安装树。
func (s *Service) SignDebianRepo(assetDir, sha12 string) ([]string, error) {
	if !validISOSha12(sha12) {
		return nil, NewErr(CodeConfig)
	}
	keyDir := filepath.Join(assetDir, repoKeyDirName)
	ent, err := loadOrCreateRepoKey(keyDir)
	if err != nil {
		return nil, NewErr(CodeDistIntegrity)
	}
	pub, perr := publicKeyArmor(ent)
	if perr != nil {
		return nil, NewErr(CodeDistIntegrity)
	}
	if werr := atomicWriteBytes(filepath.Join(keyDir, "public.asc"), pub); werr != nil {
		return nil, NewErr(CodeDistIntegrity)
	}
	tree := filepath.Join(assetDir, "iso", sha12)
	releasePaths, err := filepath.Glob(filepath.Join(tree, "dists", "*", "Release"))
	if err != nil {
		return nil, NewErr(CodeDistIntegrity)
	}
	sort.Strings(releasePaths)
	suites := make([]string, 0, len(releasePaths))
	for _, rel := range releasePaths {
		data, rerr := os.ReadFile(rel)
		if rerr != nil || len(data) == 0 {
			return nil, NewErr(CodeDistIntegrity)
		}
		suite := filepath.Base(filepath.Dir(rel))
		if !safeTreeSegment(suite) {
			continue
		}
		var sig bytes.Buffer
		cfg := &packet.Config{DefaultHash: crypto.SHA256, RSABits: 3072}
		if serr := openpgp.DetachSign(&sig, ent, bytes.NewReader(data), cfg); serr != nil {
			return nil, NewErr(CodeDistIntegrity)
		}
		if werr := atomicWriteBytes(filepath.Join(filepath.Dir(rel), "Release.gpg"), sig.Bytes()); werr != nil {
			return nil, NewErr(CodeDistIntegrity)
		}
		var in bytes.Buffer
		w, cerr := clearsign.Encode(&in, ent.PrivateKey, cfg)
		if cerr != nil {
			return nil, NewErr(CodeDistIntegrity)
		}
		if _, werr := w.Write(data); werr != nil {
			_ = w.Close()
			return nil, NewErr(CodeDistIntegrity)
		}
		if cerr := w.Close(); cerr != nil {
			return nil, NewErr(CodeDistIntegrity)
		}
		if werr := atomicWriteBytes(filepath.Join(filepath.Dir(rel), "InRelease"), in.Bytes()); werr != nil {
			return nil, NewErr(CodeDistIntegrity)
		}
		suites = append(suites, suite)
	}
	if len(suites) == 0 {
		return nil, NewErr(CodeDistIntegrity)
	}
	if werr := atomicWriteBytes(filepath.Join(tree, repoPublicKeyName), pub); werr != nil {
		return nil, NewErr(CodeDistIntegrity)
	}
	bin, berr := publicKeyBinary(ent)
	if berr != nil {
		return nil, NewErr(CodeDistIntegrity)
	}
	if werr := atomicWriteBytes(filepath.Join(tree, repoPublicKeyBinaryName), bin); werr != nil {
		return nil, NewErr(CodeDistIntegrity)
	}
	return suites, nil
}

// loadOrCreateRepoKey 读取或生成实例专用签名 key。私钥不加密（服务无人值守运行），
// 但只落在 AssetDir 私有目录，且文件权限 0600；生成后复用，保证重复导入不换 key。
func loadOrCreateRepoKey(keyDir string) (*openpgp.Entity, error) {
	if err := os.MkdirAll(keyDir, 0o700); err != nil {
		return nil, err
	}
	privPath := filepath.Join(keyDir, "private.asc")
	if data, err := os.ReadFile(privPath); err == nil && len(data) > 0 {
		list, perr := openpgp.ReadArmoredKeyRing(bytes.NewReader(data))
		if perr == nil && len(list) > 0 && list[0].PrivateKey != nil {
			return list[0], nil
		}
	}
	cfg := &packet.Config{RSABits: 3072, DefaultHash: crypto.SHA256}
	ent, err := openpgp.NewEntity("OOB-M1 Local Repository", "local apt repository", "oob-repo@localhost", cfg)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	aw, aerr := armor.Encode(&buf, openpgp.PrivateKeyType, nil)
	if aerr != nil {
		return nil, aerr
	}
	if serr := ent.SerializePrivate(aw, cfg); serr != nil {
		_ = aw.Close()
		return nil, serr
	}
	if cerr := aw.Close(); cerr != nil {
		return nil, cerr
	}
	if err := atomicWriteBytes(privPath, buf.Bytes()); err != nil {
		return nil, err
	}
	_ = os.Chmod(privPath, 0o600)
	return ent, nil
}

// publicKeyArmor 导出 ASCII-armored 公钥，供 apt-setup/local0/key 下载并加入
// 安装器与目标系统的 trusted keyring。
func publicKeyArmor(ent *openpgp.Entity) ([]byte, error) {
	var buf bytes.Buffer
	w, err := armor.Encode(&buf, openpgp.PublicKeyType, nil)
	if err != nil {
		return nil, err
	}
	if err := ent.Serialize(w); err != nil {
		_ = w.Close()
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// publicKeyBinary 导出二进制公钥（OpenPGP packet 流），供安装器的
// /usr/share/keyrings/archive.gpg 直接 append；net-retriever 的 gpgv 只读这个
// 二进制 keyring，ASCII 公钥放 trusted.gpg.d 对它无效。
func publicKeyBinary(ent *openpgp.Entity) ([]byte, error) {
	var buf bytes.Buffer
	if err := ent.Serialize(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// DebianRepoSuite 返回安装树内第一个 dists/<suite>/Release 的 suite 名，
// 供 preseed 的 local0/repository 使用。找不到时返回空串，调用方应告警。
func DebianRepoSuite(assetDir, sha12 string) string {
	if !validISOSha12(sha12) {
		return ""
	}
	matches, err := filepath.Glob(filepath.Join(assetDir, "iso", sha12, "dists", "*", "Release"))
	if err != nil || len(matches) == 0 {
		return ""
	}
	sort.Strings(matches)
	suite := filepath.Base(filepath.Dir(matches[0]))
	if !safeTreeSegment(suite) {
		return ""
	}
	return suite
}
