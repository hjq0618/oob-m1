package pxe

// debian_repo_test.go —— Debian 安装树签名与资源目录切换的回归测试。

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"golang.org/x/crypto/openpgp"
	"golang.org/x/crypto/openpgp/clearsign"
)

// Windows 上 filepath.FromSlash 会把安装树的 "/" 转成 "\"，而 safeJoin 的
// safeManifestName 明确拒绝反斜杠；解包时若先转分隔符，所有文件都会被静默跳过
// （ExtractDebianTree 返回 0 个文件）。本测试锁定“相对名必须保持 / 形态”。
func TestDebianTreeSafeJoinKeepsSlashForm(t *testing.T) {
	base := t.TempDir()
	rel := path.Join("dists", "bookworm", "Release")
	if _, err := safeJoin(base, rel); err != nil {
		t.Fatalf("斜杠相对名应可安全拼接: %v", err)
	}
	if runtime.GOOS == "windows" {
		if _, err := safeJoin(base, filepath.FromSlash(rel)); err == nil {
			t.Fatal("Windows 反斜杠相对名不应通过 safeJoin（解包调用方不得先转分隔符）")
		}
	}
}

func TestSignDebianRepo_ProducesVerifiableSignatures(t *testing.T) {
	asset := t.TempDir()
	tree := filepath.Join(asset, "iso", "abcdefabcdef")
	suite := filepath.Join(tree, "dists", "bookworm")
	if err := os.MkdirAll(suite, 0o755); err != nil {
		t.Fatal(err)
	}
	release := []byte("Origin: Debian\nSuite: bookworm\nCodename: bookworm\nComponents: main\n")
	if err := os.WriteFile(filepath.Join(suite, "Release"), release, 0o644); err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	suites, err := s.SignDebianRepo(asset, "abcdefabcdef")
	if err != nil {
		t.Fatalf("签名失败: %v", err)
	}
	if len(suites) != 1 || suites[0] != "bookworm" {
		t.Fatalf("suite 列表不符: %v", suites)
	}
	pubBytes, err := os.ReadFile(filepath.Join(asset, repoKeyDirName, "public.asc"))
	if err != nil {
		t.Fatalf("公钥未生成: %v", err)
	}
	keyring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(pubBytes))
	if err != nil {
		t.Fatalf("公钥不可解析: %v", err)
	}
	// net-retriever 的 gpgv 只读二进制 keyring，安装树根必须同时暴露 .gpg。
	binPub, err := os.ReadFile(filepath.Join(tree, repoPublicKeyBinaryName))
	if err != nil {
		t.Fatalf("二进制公钥未生成: %v", err)
	}
	if _, err := openpgp.ReadKeyRing(bytes.NewReader(binPub)); err != nil {
		t.Fatalf("二进制公钥不可解析: %v", err)
	}
	sig, err := os.ReadFile(filepath.Join(suite, "Release.gpg"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := openpgp.CheckDetachedSignature(keyring, bytes.NewReader(release), bytes.NewReader(sig)); err != nil {
		t.Fatalf("Release.gpg 验签失败: %v", err)
	}
	inRelease, err := os.ReadFile(filepath.Join(suite, "InRelease"))
	if err != nil {
		t.Fatal(err)
	}
	block, _ := clearsign.Decode(inRelease)
	if block == nil {
		t.Fatal("InRelease 不是 clearsign 格式")
	}
	if _, err := openpgp.CheckDetachedSignature(keyring, bytes.NewReader(block.Bytes), block.ArmoredSignature.Body); err != nil {
		t.Fatalf("InRelease 验签失败: %v", err)
	}
	// 安装树根必须暴露公钥，preseed 的 local0/key 才能下载。
	if _, err := os.Stat(filepath.Join(tree, repoPublicKeyName)); err != nil {
		t.Fatalf("安装树根缺公钥: %v", err)
	}
	// 私钥必须留在 AssetDir 私有目录，不能出现在 HTTP 安装树内。
	if _, err := os.Stat(filepath.Join(tree, repoKeyDirName)); !os.IsNotExist(err) {
		t.Fatalf("私钥目录不得位于安装树: err=%v", err)
	}
	if runtime.GOOS != "windows" {
		if mode := fileMode(t, filepath.Join(asset, repoKeyDirName, "private.asc")); mode&0o077 != 0 {
			t.Fatalf("私钥权限过宽: %o", mode)
		}
	}
}

func fileMode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func TestServiceSaveConfig_AssetDirSwitchResetsManifest(t *testing.T) {
	s, oldDir, _ := newInstallService(t)
	// 该构造注入的是测试清单缝；本用例验证真实目录切换，先撤掉缝。
	s.SetManifestForTest(nil)
	cfg, err := s.Config()
	if err != nil {
		t.Fatal(err)
	}
	newDir := t.TempDir()
	cfg.AssetDir = newDir
	if err := s.SaveConfig(cfg); err != nil {
		t.Fatalf("切换资源目录失败: %v", err)
	}
	m, err := s.ensureManifest()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.EqualFold(filepath.Clean(m.dir), filepath.Clean(newDir)) {
		t.Fatalf("manifest 仍指向旧目录: got=%s want=%s", m.dir, newDir)
	}
	if _, err := os.Stat(filepath.Join(newDir, "manifest.json")); err != nil {
		t.Fatalf("新目录未落盘 manifest.json: %v", err)
	}
	if filepath.Clean(oldDir) == filepath.Clean(newDir) {
		t.Fatal("测试前提错误：新旧目录相同")
	}
}
