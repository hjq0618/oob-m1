package pxe

// iso_idempotency_test.go —— R-12 回归：同一 ISO 重复导入必须同名（幂等），
// 命名只依赖 sha12 目录 + 源文件名；导入结果需透出各阶段字节数/耗时供页面可读展示。

import (
	"os"
	"path/filepath"
	"testing"
)

// 同一本地文件重复导入两次：整盘 ISO 落盘相对名必须完全相同（不含随机时间/数字后缀），
// 且文件名收敛为源文件名（Path 既有口径不变）。
func TestISO_RepeatedImportSameName(t *testing.T) {
	kernel := fakeELF64Kernel("REPEAT-KERNEL")
	initrd := []byte("REPEAT-INITRD")
	img := buildSyntheticISO(t, map[string][]byte{
		"VMLINUZ.;1": kernel, "INITRD.;1": initrd,
	}, false)
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	s.SetManifestForTest(&Manifest{Version: 1, dir: dir})

	// 源文件名即最终落盘名的稳定输入（Path 口径）。
	src := filepath.Join(dir, "centos-7.9.iso")
	if err := os.WriteFile(src, img, 0o600); err != nil {
		t.Fatal(err)
	}

	res1, err := s.ImportISO(ISOInput{Path: src})
	if err != nil || !res1.OK {
		t.Fatalf("第一次导入失败: err=%v res=%+v", err, res1)
	}
	list1, _ := s.ISOList()
	rel1 := isoImageRelName(list1)
	if rel1 == "" {
		t.Fatal("第一次导入后未列出整盘 ISO")
	}

	res2, err := s.ImportISO(ISOInput{Path: src})
	if err != nil || !res2.OK {
		t.Fatalf("第二次导入失败: err=%v res=%+v", err, res2)
	}
	list2, _ := s.ISOList()
	rel2 := isoImageRelName(list2)
	if rel2 == "" {
		t.Fatal("第二次导入后未列出整盘 ISO")
	}

	if rel1 != rel2 {
		t.Errorf("重复导入落盘名不一致（非幂等）：第一次=%q 第二次=%q", rel1, rel2)
	}
	if base := filepath.Base(rel1); base != "centos-7.9.iso" {
		t.Errorf("落盘名应为源文件名 centos-7.9.iso，得到 %q", base)
	}
	// 落盘目录必须由 sha12 隔离：iso/<12位hex>/...
	dirPart := filepath.Base(filepath.Dir(rel1))
	if len(dirPart) != 12 || !validISOSha12(dirPart) {
		t.Errorf("介质目录前缀不是 12 位 sha12: %q", dirPart)
	}
}

// Data 输入仍走固定 image.iso 口径（既有契约），并透出接收字节数与阶段耗时。
func TestISO_ImportProgressFields(t *testing.T) {
	kernel := fakeELF64Kernel("PROGRESS-KERNEL")
	initrd := []byte("PROGRESS-INITRD")
	img := buildSyntheticISO(t, map[string][]byte{
		"VMLINUZ.;1": kernel, "INITRD.;1": initrd,
	}, false)
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	s.SetManifestForTest(&Manifest{Version: 1, dir: dir})

	res, err := s.ImportISO(ISOInput{Data: img, Name: "installer.iso"})
	if err != nil || !res.OK {
		t.Fatalf("导入失败: err=%v res=%+v", err, res)
	}
	if res.ReceivedBytes != int64(len(img)) {
		t.Errorf("已接收字节数不符: 得到 %d 期望 %d", res.ReceivedBytes, len(img))
	}
	if res.VerifyMS < 0 || res.ExtractMS < 0 || res.TotalMS < 0 {
		t.Errorf("阶段耗时不得为负: verify=%d extract=%d total=%d", res.VerifyMS, res.ExtractMS, res.TotalMS)
	}
	if res.TotalMS < res.VerifyMS+res.ExtractMS {
		t.Errorf("总耗时应覆盖校验+解包: total=%d verify=%d extract=%d", res.TotalMS, res.VerifyMS, res.ExtractMS)
	}
	if res.Summary != "已导入" {
		t.Errorf("基线 Summary 应保持「已导入」，得到 %q", res.Summary)
	}
	list, _ := s.ISOList()
	if base := filepath.Base(isoImageRelName(list)); base != "image.iso" {
		t.Errorf("Data 输入落盘名应固定 image.iso，得到 %q", base)
	}
}

func isoImageRelName(entries []ISOEntry) string {
	for _, e := range entries {
		if e.Kind == "iso-image" {
			return e.RelName
		}
	}
	return ""
}
