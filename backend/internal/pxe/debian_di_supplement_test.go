package pxe

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeGzip(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write([]byte(text)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
}

// makeSupplementVersion 造一个版本的随包目录与登记项（摘要按真实内容算）。
func makeSupplementVersion(t *testing.T, asset, ver, suffix string) debianDISupplementVersionEntries {
	t.Helper()
	sup := filepath.Join(asset, debianDISupplementDir, ver)
	if err := os.MkdirAll(sup, 0o755); err != nil {
		t.Fatal(err)
	}
	var stanzas []string
	files := map[string]string{}
	for _, base := range debianDIStorageClosure {
		full := base + "-" + ver + "-amd64-di"
		name := full + "_" + suffix + "_amd64.udeb"
		content := []byte("u:" + full + ":" + suffix)
		if err := os.WriteFile(filepath.Join(sup, name), content, 0o644); err != nil {
			t.Fatal(err)
		}
		sum, err := sha256File(filepath.Join(sup, name))
		if err != nil {
			t.Fatal(err)
		}
		files[name] = sum
		stanzas = append(stanzas, "Package: "+full+"\nVersion: "+suffix+"\nFilename: pool/main/l/linux-signed-amd64/"+name)
	}
	pkg := filepath.Join(sup, "Packages")
	if err := os.WriteFile(pkg, []byte(strings.Join(stanzas, "\n\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sum, err := sha256File(pkg)
	if err != nil {
		t.Fatal(err)
	}
	return debianDISupplementVersionEntries{Date: "test", PackagesSHA256: sum, Files: files}
}

func writeDISupplementManifest(t *testing.T, asset string, versions map[string]debianDISupplementVersionEntries) {
	t.Helper()
	m := debianDISupplementManifest{Schema: debianDIManifestSchema, Arch: debianDIArch, Versions: versions}
	raw, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(asset, debianDISupplementDir, debianDIManifestName)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		t.Fatal(err)
	}
}

// prepareTree 造安装树：pool 里放一个 kernel-image udeb 供版本反推，索引只有 anna。
func prepareTree(t *testing.T, asset, sha, kernelUdeb string) (idxPath, relPath, pool string) {
	t.Helper()
	tree := filepath.Join(asset, "iso", sha)
	pool = filepath.Join(tree, "pool", "main", "l", "linux-signed-amd64")
	if err := os.MkdirAll(pool, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pool, kernelUdeb), []byte("k"), 0o644); err != nil {
		t.Fatal(err)
	}
	idxPath = filepath.Join(tree, "dists", "bookworm", filepath.FromSlash(debianDIIndexRel))
	writeGzip(t, idxPath, "Package: anna\nVersion: 1\nFilename: pool/main/a/anna.udeb\n")
	relPath = filepath.Join(tree, "dists", "bookworm", "Release")
	if err := os.MkdirAll(filepath.Dir(relPath), 0o755); err != nil {
		t.Fatal(err)
	}
	release := "Origin: test\nSuite: bookworm\nMD5Sum:\n 00000000000000000000000000000000 1 main/debian-installer/binary-amd64/Packages.gz\n" +
		"SHA1:\n 0000000000000000000000000000000000000000 1 main/debian-installer/binary-amd64/Packages.gz\n" +
		"SHA256:\n 0000000000000000000000000000000000000000000000000000000000000000 1 main/debian-installer/binary-amd64/Packages.gz\n" +
		"SHA512:\n 0000 1 main/debian-installer/binary-amd64/Packages.gz\n" +
		" 11111111111111111111111111111111 5 contrib/Packages.gz\n"
	if err := os.WriteFile(relPath, []byte(release), 0o644); err != nil {
		t.Fatal(err)
	}
	return idxPath, relPath, pool
}

func TestEnsureDebianStorageClosureAppendsMissingPackages(t *testing.T) {
	asset := t.TempDir()
	sha := "abcdefabcdef"
	idxPath, relPath, pool := prepareTree(t, asset, sha, "kernel-image-6.1.0-35-amd64-di_6.1.137-1_amd64.udeb")
	entry := makeSupplementVersion(t, asset, "6.1.0-35", "6.1.137-1")
	writeDISupplementManifest(t, asset, map[string]debianDISupplementVersionEntries{"6.1.0-35": entry})

	if err := EnsureDebianStorageClosure(asset, sha); err != nil {
		t.Fatalf("补齐失败: %v", err)
	}

	raw, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := gunzipBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, base := range debianDIStorageClosure {
		full := base + "-6.1.0-35-amd64-di"
		if !strings.Contains(string(plain), "Package: "+full+"\n") {
			t.Fatalf("索引缺 %s:\n%s", full, plain)
		}
		if _, err := os.Stat(filepath.Join(pool, full+"_6.1.137-1_amd64.udeb")); err != nil {
			t.Fatalf("pool 缺 %s: %v", full, err)
		}
	}
	rel, err := os.ReadFile(relPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(rel), "00000000000000000000000000000000 1 main/debian-installer/binary-amd64/Packages.gz") {
		t.Fatalf("Release 的 MD5 段未更新:\n%s", rel)
	}
	if !strings.Contains(string(rel), "11111111111111111111111111111111 5 contrib/Packages.gz") {
		t.Fatalf("无关行不应被改动:\n%s", rel)
	}

	// 幂等：再跑一次不应重复追加。
	again, err := os.ReadFile(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(again, raw) {
		t.Fatalf("二次调用应幂等，索引被改动")
	}
}

func TestEnsureDebianStorageClosurePicksRegisteredVersion(t *testing.T) {
	asset := t.TempDir()
	sha := "abcdefabcdef"
	idxPath, _, _ := prepareTree(t, asset, sha, "kernel-image-6.1.0-39-amd64-di_6.1.148-1_amd64.udeb")
	// 两版本并存，只应命中树内的 6.1.0-39。
	v35 := makeSupplementVersion(t, asset, "6.1.0-35", "6.1.137-1")
	v39 := makeSupplementVersion(t, asset, "6.1.0-39", "6.1.148-1")
	writeDISupplementManifest(t, asset, map[string]debianDISupplementVersionEntries{"6.1.0-35": v35, "6.1.0-39": v39})

	if err := EnsureDebianStorageClosure(asset, sha); err != nil {
		t.Fatalf("多版本补齐失败: %v", err)
	}
	raw, _ := os.ReadFile(idxPath)
	plain, _ := gunzipBytes(raw)
	if !strings.Contains(string(plain), "Package: scsi-modules-6.1.0-39-amd64-di\n") {
		t.Fatalf("应追加 6.1.0-39 的 stanza:\n%s", plain)
	}
	if strings.Contains(string(plain), "Package: scsi-modules-6.1.0-35-amd64-di\n") {
		t.Fatalf("不应混入 6.1.0-35 的 stanza:\n%s", plain)
	}
}

func TestEnsureDebianStorageClosureFailsOnUnknownVersion(t *testing.T) {
	asset := t.TempDir()
	sha := "abcdefabcdef"
	prepareTree(t, asset, sha, "kernel-image-6.1.0-37-amd64-di_6.1.140-1_amd64.udeb")
	entry := makeSupplementVersion(t, asset, "6.1.0-39", "6.1.148-1")
	writeDISupplementManifest(t, asset, map[string]debianDISupplementVersionEntries{"6.1.0-39": entry})
	if err := EnsureDebianStorageClosure(asset, sha); AsCode(err) != CodeDebianDIStorageMissing {
		t.Fatalf("未登记版本应 T-137，实际 %v/%s", err, AsCode(err))
	}
}

func TestEnsureDebianStorageClosureFailsOnPackagesDigestMismatch(t *testing.T) {
	asset := t.TempDir()
	sha := "abcdefabcdef"
	prepareTree(t, asset, sha, "kernel-image-6.1.0-35-amd64-di_6.1.137-1_amd64.udeb")
	entry := makeSupplementVersion(t, asset, "6.1.0-35", "6.1.137-1")
	entry.PackagesSHA256 = strings.Repeat("0", 64)
	writeDISupplementManifest(t, asset, map[string]debianDISupplementVersionEntries{"6.1.0-35": entry})
	if err := EnsureDebianStorageClosure(asset, sha); AsCode(err) != CodeDebianDIStorageMissing {
		t.Fatalf("Packages 摘要不符应 T-137，实际 %v/%s", err, AsCode(err))
	}
}

func TestEnsureDebianStorageClosureFailsOnUdebDigestMismatch(t *testing.T) {
	asset := t.TempDir()
	sha := "abcdefabcdef"
	prepareTree(t, asset, sha, "kernel-image-6.1.0-35-amd64-di_6.1.137-1_amd64.udeb")
	entry := makeSupplementVersion(t, asset, "6.1.0-35", "6.1.137-1")
	for name := range entry.Files {
		if strings.HasPrefix(name, "sata-modules") {
			entry.Files[name] = strings.Repeat("f", 64)
		}
	}
	writeDISupplementManifest(t, asset, map[string]debianDISupplementVersionEntries{"6.1.0-35": entry})
	if err := EnsureDebianStorageClosure(asset, sha); AsCode(err) != CodeDebianDIStorageMissing {
		t.Fatalf("udeb 摘要不符应 T-137，实际 %v/%s", err, AsCode(err))
	}
}

func TestEnsureDebianStorageClosureFailsWhenSupplementMissing(t *testing.T) {
	asset := t.TempDir()
	sha := "abcdefabcdef"
	prepareTree(t, asset, sha, "kernel-image-6.1.0-35-amd64-di_6.1.137-1_amd64.udeb")
	err := EnsureDebianStorageClosure(asset, sha)
	if code := AsCode(err); code != CodeDebianDIStorageMissing {
		t.Fatalf("缺补充包应 T-137，实际 %v/%s", err, code)
	}
}
