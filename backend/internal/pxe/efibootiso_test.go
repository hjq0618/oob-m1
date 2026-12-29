package pxe

import (
	"bytes"
	"encoding/binary"
	"io"
	"strings"
	"testing"
)

// fakeKernel 是带 HdrS 头的假内核，只用于结构化校验（不打内核）。
func fakeKernel() []byte {
	b := make([]byte, 4096)
	b[0], b[1] = 0xEB, 0x05
	b[0x1FE], b[0x1FF] = 0x55, 0xAA
	copy(b[0x202:], "HdrS")
	binary.LittleEndian.PutUint16(b[0x206:], 10)
	return b
}

func TestBuildEFIBootFAT_RootEntries(t *testing.T) {
	fat, err := buildEFIBootFAT([]efiFile{
		{Path: "EFI/BOOT/BOOTX64.efi", Data: bytes.Repeat([]byte{0x41}, 1024)},
	}, "OL6EFIBOOT")
	if err != nil {
		t.Fatalf("build fat: %v", err)
	}
	if len(fat)%efiSectorSize != 0 {
		t.Fatalf("fat 大小不是扇区整数倍: %d", len(fat))
	}
	// BPB：512B 扇区、8 扇区/簇、1 保留扇区、2 FAT、512 根条目
	if got := binary.LittleEndian.Uint16(fat[11:]); got != efiSectorSize {
		t.Fatalf("bytes/sector=%d", got)
	}
	if fat[13] != efiSPC || fat[16] != efiNFATs {
		t.Fatalf("spc=%d nfats=%d", fat[13], fat[16])
	}
	fatsz := uint32(binary.LittleEndian.Uint16(fat[22:]))
	rootSecs := uint32(efiRootEnts * 32 / efiSectorSize)
	rootOff := int((efiReserved + efiNFATs*fatsz) * efiSectorSize)
	// 根目录必须有一条目录项指向 EFI，且首簇合法（>=2）。历史缺陷就是把首簇
	// 写到 offset 20（FAT32 的高 16 位），导致 cluster=0、固件找不到引导器。
	var found bool
	for i := 0; i < int(rootSecs)*efiSectorSize; i += 32 {
		e := fat[rootOff+i : rootOff+i+32]
		if e[0] == 0 {
			break
		}
		if e[0] == 0xE5 {
			continue
		}
		name := strings.TrimRight(string(e[0:8]), " \x00")
		if e[11] == 0x10 && name == "EFI" {
			found = true
			if cl := binary.LittleEndian.Uint16(e[26:]); cl < 2 {
				t.Fatalf("EFI 目录首簇非法: %d", cl)
			}
		}
	}
	if !found {
		t.Fatalf("根目录缺少 EFI 条目")
	}
}

func TestEFIBootISO_StructureAndReadBack(t *testing.T) {
	grub := bytes.Repeat([]byte{0x7F}, 2048)
	kernel := fakeKernel()
	initrd := bytes.Repeat([]byte{0x22}, 8192)
	iso, err := RHEL6EFIBootISO(grub, kernel, initrd, "OL6 TEST",
		"repo=http://192.168.17.1:8081/iso/625044388ee6/ stage2=http://192.168.17.1:8081/iso/625044388ee6/images/install.img ks=http://192.168.17.1:8081/answer/x.ks ip=dhcp")
	if err != nil {
		t.Fatalf("build iso: %v", err)
	}
	if len(iso)%isoBlockSize != 0 {
		t.Fatalf("iso 大小不是 2048 整数倍: %d", len(iso))
	}
	pvd := iso[16*isoBlockSize:]
	if string(pvd[1:6]) != "CD001" {
		t.Fatalf("PVD 标识错误: %q", pvd[1:6])
	}
	// 布局与 mkisofs 基准一致：16 PVD / 17 El Torito 引导记录卷描述符 / 18 Joliet SVD / 19 Type-L 终结符
	brvd := iso[17*isoBlockSize:]
	if string(brvd[1:6]) != "CD001" || string(brvd[7:30]) != "EL TORITO SPECIFICATION" {
		t.Fatalf("缺少 El Torito 引导记录卷描述符")
	}
	if svd := iso[18*isoBlockSize:]; svd[0] != 2 || string(svd[1:6]) != "CD001" {
		t.Fatalf("Joliet 卷描述符错误: type=%d id=%q", svd[0], svd[1:6])
	}
	if ts := iso[19*isoBlockSize:]; ts[0] != 255 || string(ts[1:6]) != "CD001" {
		t.Fatalf("卷描述符集终结符错误: type=%d id=%q", ts[0], ts[1:6])
	}
	catLBA := binary.LittleEndian.Uint32(brvd[0x47:])
	cat := iso[int(catLBA)*isoBlockSize:]
	if cat[0] != 0x01 || cat[1] != 0xEF {
		t.Fatalf("引导目录头错误: %02x %02x", cat[0], cat[1])
	}
	var sum uint16
	for i := 0; i < 32; i += 2 {
		sum += binary.LittleEndian.Uint16(cat[i:])
	}
	if sum != 0 {
		t.Fatalf("引导目录校验和不为 0: %04x", sum)
	}
	ent := cat[32:]
	if ent[0] != 0x88 || ent[1] != 0x00 {
		t.Fatalf("默认条目错误: %02x %02x", ent[0], ent[1])
	}
	bootIMG := binary.LittleEndian.Uint32(ent[8:])
	if bootIMG == 0 {
		t.Fatalf("引导映像 RBA 为 0")
	}

	// 用产品自己的 ISO 解析器把文件读回来，确保目录树/长度/extent 自洽。
	vol, perr := ParseISO9660(bytes.NewReader(iso), int64(len(iso)))
	if perr != nil {
		t.Fatalf("解析自造 ISO 失败: %v", perr)
	}
	for _, c := range []struct {
		path string
		want []byte
	}{
		{"grub.conf", nil},
		{"images/pxeboot/vmlinuz", kernel},
		{"images/pxeboot/initrd.img", initrd},
	} {
		got, ok := vol.ReadFileBytes(c.path, 8<<20)
		if !ok {
			t.Fatalf("读不到 %s", c.path)
		}
		if c.want != nil && !bytes.Equal(got, c.want) {
			t.Fatalf("%s 内容不一致（got %d bytes, want %d）", c.path, len(got), len(c.want))
		}
		if c.want == nil && !strings.Contains(string(got), "stage2=") {
			t.Fatalf("grub.conf 缺少 stage2 参数:\n%s", got)
		}
	}
	// 引导映像本身也必须在 ISO 里（BMC 虚拟媒体之外的兜底/取证用）。
	if _, ok := vol.ReadFileBytes("ol6efi.img", int64(len(iso))+1); !ok {
		t.Fatalf("ISO 内缺 ol6efi.img")
	}
	_ = io.Discard
}
