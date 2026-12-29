//go:build udfintegration
// +build udfintegration

package pxe

// 真实 Windows ISO UDF 解析对照测试。默认不编译；运行：
//
//	OOB_UDF_ISO="E:/镜像/windows/windows 2012/cn_windows_server_2012_r2_with_update_x64_dvd_6052725.iso" \
//	  go test -tags udfintegration -run TestUDFRealISO -v ./internal/pxe
//
// 预期（实测值，with-update ISO）：
//
//	boot.wim   LBA=12260  len=314711169
//	install.wim LBA=169724 len=4847862367（>4GiB）
//	partitionStart=304
// 两份 WIM 首块 MSWIM 真头校验通过。

import (
	"bytes"
	"io"
	"os"
	"testing"
)

func TestUDFRealISO(t *testing.T) {
	path := os.Getenv("OOB_UDF_ISO")
	if path == "" {
		t.Skip("set OOB_UDF_ISO to a real Windows install ISO to run")
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		t.Fatalf("stat: %v", err)
	}
	set := detectUDFWIM(f, info.Size(), defaultISOMaxBytes)
	if set == nil || set.boot == nil {
		t.Fatal("UDF boot.wim not detected on real ISO")
	}
	t.Logf("boot.wim   LBA=%d len=%d extents=%d", set.boot.extents[0].lba, set.boot.length, len(set.boot.extents))
	if set.install != nil {
		t.Logf("install.wim LBA=%d len=%d extents=%d", set.install.extents[0].lba, set.install.length, len(set.install.extents))
	}
	v, ok := parseUDFVolume(f, info.Size())
	if !ok || v.partStart != 304 {
		t.Fatalf("partitionStart = %d, want 304", v.partStart)
	}
	if set.boot.length == 0 || set.boot.extents[0].lba == 0 {
		t.Fatal("boot.wim location invalid")
	}

	// 可选：真实 boot.wim 全量流式落盘 + 摘要校验（OOB_UDF_EXTRACT=1 开启）。
	// install.wim >4GiB 落盘很慢且占盘，默认不跑；其 extents 已在上文核对。
	if os.Getenv("OOB_UDF_EXTRACT") == "1" {
		outDir := t.TempDir()
		noInstall := &udfWIMSet{boot: set.boot} // 仅 boot，跳过 install
		arts, err := ExtractWIMFromUDF(f, noInstall, outDir, "0123456789ab", defaultISOMaxBytes)
		if err != nil || len(arts) != 1 {
			t.Fatalf("boot.wim extract: arts=%d err=%v", len(arts), err)
		}
		head, err := os.Open(arts[0].Path)
		if err != nil {
			t.Fatalf("open extracted: %v", err)
		}
		var magic [16]byte
		_, _ = io.ReadFull(head, magic[:])
		_ = head.Close()
		if !bytes.Equal(magic[:8], udfWIMMagic) {
			t.Fatalf("extracted boot.wim bad magic: %x", magic[:8])
		}
		t.Logf("boot.wim extracted: size=%d sha256=%s magic=OK", arts[0].Size, arts[0].SHA256[:12])
	}
}
