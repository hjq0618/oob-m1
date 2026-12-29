package pxe

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// TestService_ImportGPLAssetBackfillsManifest 验证 E-67 导入回填：
// 写盘 + 重算 SHA256 + 回填 manifest.json，并拒绝非 gpl_binary 名与超限。
func TestService_ImportGPLAssetBackfillsManifest(t *testing.T) {
	dir := t.TempDir()
	NewFakeManifest(dir) // 写入 manifest.json，含 boot/undionly.kpxe (gpl_binary, 占位哈希)

	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)

	payload := []byte("#!ipxe\n# test gpl binary payload\n")
	res, err := s.ImportGPLAsset("boot/undionly.kpxe", payload)
	if err != nil {
		t.Fatalf("ImportGPLAsset returned error: %v", err)
	}
	if !res.OK {
		t.Fatalf("ImportGPLAsset not OK: %+v", res)
	}

	got, rerr := os.ReadFile(filepath.Join(dir, "boot", "undionly.kpxe"))
	if rerr != nil {
		t.Fatalf("binary not written to disk: %v", rerr)
	}
	if !bytes.Equal(got, payload) {
		t.Fatalf("written binary mismatch")
	}

	wantSum := sha256Bytes(payload)
	m2, lerr := LoadManifest(dir)
	if lerr != nil {
		t.Fatalf("reload manifest failed: %v", lerr)
	}
	it, ok := m2.Lookup("boot/undionly.kpxe")
	if !ok {
		t.Fatalf("entry missing after import")
	}
	if it.ExpectedSHA256 != wantSum {
		t.Fatalf("sha256 not backfilled: got %s want %s", it.ExpectedSHA256, wantSum)
	}
	if !it.Present {
		t.Fatalf("present flag not set after import")
	}

	// 拒绝：清单中存在的非 gpl_binary 项（fake.ipxe 为 script）。
	if _, e2 := s.ImportGPLAsset("script/fake.ipxe", payload); e2 == nil {
		t.Fatalf("expected rejection for non-gpl_binary name")
	}
	// 拒绝：清单不存在的项。
	if _, e3 := s.ImportGPLAsset("boot/does-not-exist.kpxe", payload); e3 == nil {
		t.Fatalf("expected rejection for unknown manifest name")
	}
	// 拒绝：超限。
	if _, e4 := s.ImportGPLAsset("boot/ipxe.efi", make([]byte, MaxGPLBinaryBytes+1)); e4 == nil {
		t.Fatalf("expected rejection for oversize payload")
	}
}
