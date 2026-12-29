package pxe

import (
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

// debianBootKernel 返回带 HdrS 头与 Debian 版本串的假内核，只用于结构校验。
func debianBootKernel(ver string) []byte {
	b := fakeKernel()
	b = append(b, []byte("Linux version "+ver+" (test@test) #1 SMP")...)
	return b
}

func registerDebianMedia(t *testing.T, dir string, m *Manifest, sha, osKey string) {
	t.Helper()
	name := "iso/" + sha + "/debian-12.11.0-amd64-netinst.iso"
	putArtifact(t, dir, m, name, "iso-image", []byte("fake-iso"), true)
	if err := m.AddOrUpdate(ManifestItem{
		Name: name, Arch: "any", Version: "1", License: "self", Source: "test",
		ExpectedSHA256: sha256Bytes([]byte("fake-iso")), Kind: "iso-image",
		Present: true, VerifyStatus: "校验通过", Size: 8, OSKey: osKey,
	}); err != nil {
		t.Fatal(err)
	}
}

func putDebianModulesUdeb(t *testing.T, dir, sha, ver string) {
	t.Helper()
	path := filepath.Join(dir, "iso", sha, "pool", "main", "l", "linux-signed-amd64",
		"scsi-modules-"+ver+"-di_1_amd64.udeb")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("udeb"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReplaceDebianBootArtifacts_ReplacesKernelAndInitrd(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "debian")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-35-amd64")
	putArtifact(t, dir, m, "iso/"+sha+"/vmlinuz", "kernel", []byte("old-iso-kernel"), true)
	putArtifact(t, dir, m, "iso/"+sha+"/initrd.gz", "initrd", []byte("old-iso-initrd"), true)

	kernel := debianBootKernel("6.1.0-35-amd64")
	initrd := []byte("netboot-initrd-body")
	res, err := s.ReplaceDebianBootArtifacts(DebianBootInput{ISOSha12: sha, Kernel: kernel, Initrd: initrd, KernelVersion: "6.1.0-35-amd64"})
	if err != nil {
		t.Fatalf("替换 Debian 引导件失败: %v", err)
	}
	if !res.OK || len(res.Artifacts) != 2 {
		t.Fatalf("结果不符: %+v", res)
	}

	nk, ni := collectKernelPair(m, dir, nil, sha)
	if nk != "iso/"+sha+"/"+debianBootKernelName || ni != "iso/"+sha+"/"+debianBootInitrdName {
		t.Fatalf("替换后内核/initrd 配对不符: kernel=%q initrd=%q", nk, ni)
	}
	for _, old := range []string{"iso/" + sha + "/vmlinuz", "iso/" + sha + "/initrd.gz"} {
		for _, it := range m.Items {
			if it.Name == old {
				t.Fatalf("旧引导件条目仍残留: %s", old)
			}
		}
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(old))); !os.IsNotExist(err) {
			t.Fatalf("旧引导件文件仍残留: %s", old)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(nk))); err != nil {
		t.Fatalf("新内核未落盘: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(ni))); err != nil {
		t.Fatalf("新 initrd 未落盘: %v", err)
	}
}

func TestReplaceDebianBootArtifacts_RejectsTreeVersionMismatch(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "debian")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-50-amd64")

	_, err := s.ReplaceDebianBootArtifacts(DebianBootInput{
		ISOSha12: sha,
		Kernel:   debianBootKernel("6.1.0-35-amd64"), KernelVersion: "6.1.0-35-amd64",
		Initrd: []byte("initrd"),
	})
	if AsCode(err) != CodeDebianBootVersionMismatch {
		t.Fatalf("版本不匹配应归一 %s，得到 %q (err=%v)", CodeDebianBootVersionMismatch, AsCode(err), err)
	}
}

func TestReplaceDebianBootArtifacts_RejectsNonDebianMedia(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "ubuntu")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-35-amd64")

	_, err := s.ReplaceDebianBootArtifacts(DebianBootInput{
		ISOSha12: sha,
		Kernel:   debianBootKernel("6.1.0-35-amd64"), KernelVersion: "6.1.0-35-amd64",
		Initrd: []byte("initrd"),
	})
	if AsCode(err) != CodeOSMediaMismatch {
		t.Fatalf("非 Debian 介质应归一 %s，得到 %q (err=%v)", CodeOSMediaMismatch, AsCode(err), err)
	}
}

func TestReplaceDebianBootArtifacts_RejectsInitrdKernelMismatch(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "debian")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-35-amd64")

	_, err := s.ReplaceDebianBootArtifacts(DebianBootInput{
		ISOSha12: sha,
		Kernel:   debianBootKernel("6.1.0-35-amd64"), KernelVersion: "6.1.0-35-amd64",
		Initrd: gzipBody(t, "cpio: lib/modules/6.1.0-39-amd64/kernel"),
	})
	if AsCode(err) != CodeDebianBootVersionMismatch {
		t.Fatalf("initrd 内核版本与声明不符应归一 %s，得到 %q (err=%v)", CodeDebianBootVersionMismatch, AsCode(err), err)
	}
}

func TestReplaceDebianBootArtifacts_AcceptsInitrdKernelMatch(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "debian")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-39-amd64")

	if _, err := s.ReplaceDebianBootArtifacts(DebianBootInput{
		ISOSha12: sha,
		Kernel:   debianBootKernel("6.1.0-39-amd64"), KernelVersion: "6.1.0-39-amd64",
		Initrd: gzipBody(t, "cpio: lib/modules/6.1.0-39-amd64/kernel"),
	}); err != nil {
		t.Fatalf("版本一致不应报错: %v", err)
	}
}

func gzipBody(t *testing.T, s string) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write([]byte(s)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestReplaceDebianBootArtifacts_RejectsKernelWithoutVersion(t *testing.T) {
	const sha = "0123456789ab"
	s, dir, m := newInstallService(t)
	registerDebianMedia(t, dir, m, sha, "debian")
	putDebianModulesUdeb(t, dir, sha, "6.1.0-35-amd64")

	_, err := s.ReplaceDebianBootArtifacts(DebianBootInput{
		ISOSha12: sha,
		Kernel:   bytes.Repeat([]byte{0xEB, 0x05}, 1024),
		Initrd:   []byte("initrd"),
	})
	if AsCode(err) != CodeKernelMissing {
		t.Fatalf("非法内核应归一 %s，得到 %q (err=%v)", CodeKernelMissing, AsCode(err), err)
	}
}
