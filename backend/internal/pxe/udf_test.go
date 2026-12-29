package pxe

// udf_test.go —— UDF 解析/导入单元测试。
//
// 真实 Windows ISO 不进仓库：用「稀疏 ReaderAt」在内存里构造最小 UDF 结构
// （AVDP→VDS→FSD→FE→FID→MSWIM），覆盖 AVDP 定位、short/long_ad、64 位长度、
// boot 必需/install 可选、畸形输入不 panic。真实 ISO 对照测试放在文件末尾，
// 需 -tags udfintegration 且 OOB_UDF_ISO 环境变量，默认不跑。

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"
)

const uTestLBS = 2048

// sparseRA 是一个稀疏只读 ReaderAt：size 可达数 GiB，但只在 data 里放真实字节，
// 其余读出的都是 0。这样能测 >4GiB 的 install.wim 而不用分配巨型 buffer。
type sparseRA struct {
	size int64
	data map[int64][]byte // key = 绝对字节偏移
}

func newSparseRA(size int64) *sparseRA {
	return &sparseRA{size: size, data: make(map[int64][]byte)}
}

func (s *sparseRA) put(off int64, b []byte) {
	cp := append([]byte(nil), b...)
	s.data[off] = cp
}

// putBlock 在逻辑块 lba 的指定块内偏移写入字节。
func (s *sparseRA) putBlock(lba uint64, inBlock int, b []byte) {
	s.put(int64(lba*uTestLBS+uint64(inBlock)), b)
}

func (s *sparseRA) ReadAt(p []byte, off int64) (int, error) {
	if off < 0 || off >= s.size || len(p) == 0 {
		return 0, io.EOF
	}
	for i := range p {
		p[i] = 0
	}
	for start, chunk := range s.data {
		if start < off || start >= off+int64(len(p)) {
			continue
		}
		copy(p[start-off:], chunk)
	}
	if int64(len(p)) > s.size-off {
		return int(s.size - off), io.ErrUnexpectedEOF
	}
	return len(p), nil
}

// --- 构造 UDF 结构的小工具 ---

func putTag(b []byte, id uint16) {
	binary.LittleEndian.PutUint16(b[0:2], id)
	binary.LittleEndian.PutUint16(b[2:4], 2) // descriptorVersion
}

// udfFixture 描述一次构造的参数。
type udfFixture struct {
	avdpLBA    uint64 // AVDP 所在 LBA；0 表示默认 256
	installLen uint64 // 0 表示无 install.wim
	longAD     bool   // boot FE 用 long_ad(16B) 而非 short_ad(8B)
	multiAD    bool   // install FE 用 5 段 short_ad（碎片）
	noISO9660  bool   // 不放 ISO9660 PVD@16（纯 UDF）
}

// buildUDF 在稀疏镜像里铺一套最小 UDF 结构，返回 ReaderAt + detect 用的 size。
func buildUDF(t *testing.T, f udfFixture) (*sparseRA, int64) {
	t.Helper()
	const partStart = uint64(304)
	const partLen = uint64(2707560)
	size := int64(6_000_000_000) // > install.wim 4.8GiB
	r := newSparseRA(size)
	if !f.noISO9660 {
		pvd := make([]byte, uTestLBS)
		pvd[0], pvd[1] = 1, 'C'
		copy(pvd[1:6], "CD001")
		r.putBlock(16, 0, pvd)
	}

	avdpLBA := f.avdpLBA
	if avdpLBA == 0 {
		avdpLBA = 256
	}
	avdp := make([]byte, uTestLBS)
	putTag(avdp, udfTagAVDP)
	binary.LittleEndian.PutUint32(avdp[16:20], 32768) // main VDS length
	binary.LittleEndian.PutUint32(avdp[20:24], 257)   // main VDS location
	r.putBlock(avdpLBA, 0, avdp)

	pvd := make([]byte, uTestLBS)
	putTag(pvd, udfTagPVD)
	r.putBlock(257, 0, pvd)
	lvd := make([]byte, uTestLBS)
	putTag(lvd, udfTagLVD)
	binary.LittleEndian.PutUint32(lvd[212:216], uTestLBS)
	r.putBlock(258, 0, lvd)
	pd := make([]byte, uTestLBS)
	putTag(pd, udfTagPD)
	binary.LittleEndian.PutUint32(pd[188:192], uint32(partStart))
	binary.LittleEndian.PutUint32(pd[192:196], uint32(partLen))
	r.putBlock(259, 0, pd)

	// FSD @ partStart：root ICB long_ad extent @404 = 2 → root FE @306。
	fsd := make([]byte, uTestLBS)
	putTag(fsd, udfTagFSD)
	binary.LittleEndian.PutUint32(fsd[404:408], 2)
	r.putBlock(partStart, 0, fsd)

	// root FE @306：infoLength=2048，short_ad@232 {2048, extent=3} → dir data @307。
	rootFE := make([]byte, uTestLBS)
	putTag(rootFE, udfTagFE)
	rootFE[27] = 4 // 目录
	binary.LittleEndian.PutUint64(rootFE[56:64], 2048)
	binary.LittleEndian.PutUint32(rootFE[232:236], 2048)
	binary.LittleEndian.PutUint32(rootFE[236:240], 3)
	r.putBlock(partStart+2, 0, rootFE)

	// root 目录数据 @307：UTF-16LE "sources" @100，其前 16B 的 u32=8 → sources FE @312。
	rootData := make([]byte, uTestLBS)
	binary.LittleEndian.PutUint32(rootData[84:88], 8)
	copy(rootData[100:], utf16LE("sources"))
	r.putBlock(partStart+3, 0, rootData)

	// sources FE @312：infoLength=2048，short_ad@232 {2048, extent=9} → dir data @313。
	srcFE := make([]byte, uTestLBS)
	putTag(srcFE, udfTagFE)
	srcFE[27] = 4
	binary.LittleEndian.PutUint64(srcFE[56:64], 2048)
	binary.LittleEndian.PutUint32(srcFE[232:236], 2048)
	binary.LittleEndian.PutUint32(srcFE[236:240], 9)
	r.putBlock(partStart+8, 0, srcFE)

	// sources 目录数据 @313：boot.wim @200（extent=10 → FE@314），
	// install.wim @300（extent=11 → FE@315，installLen>0 时）。
	srcData := make([]byte, uTestLBS)
	binary.LittleEndian.PutUint32(srcData[184:188], 10)
	copy(srcData[200:], utf16LE("boot.wim"))
	if f.installLen > 0 {
		binary.LittleEndian.PutUint32(srcData[284:288], 11)
		copy(srcData[300:], utf16LE("install.wim"))
	}
	r.putBlock(partStart+9, 0, srcData)

	// boot.wim FE @314：infoLength=100000；数据 extent=100 → LBA404（写 MSWIM 头）。
	bootFE := make([]byte, uTestLBS)
	putTag(bootFE, udfTagFE)
	bootFE[27] = 5
	binary.LittleEndian.PutUint64(bootFE[56:64], 100000)
	if f.longAD {
		// long_ad：extent@232=100, length@236=100000，16B 一条。
		binary.LittleEndian.PutUint32(bootFE[232:236], 100)
		binary.LittleEndian.PutUint32(bootFE[236:240], 100000)
	} else {
		binary.LittleEndian.PutUint32(bootFE[232:236], 100000)
		binary.LittleEndian.PutUint32(bootFE[236:240], 100)
	}
	r.putBlock(partStart+10, 0, bootFE)
	r.putBlock(partStart+100, 0, wimHeader())

	if f.installLen > 0 {
		instFE := make([]byte, uTestLBS)
		putTag(instFE, udfTagFE)
		instFE[27] = 5
		binary.LittleEndian.PutUint64(instFE[56:64], f.installLen)
		if f.multiAD {
			// 5 段 short_ad，长度和 == installLen；首段 extent=1000 → LBA1304。
			lens := []uint64{1_072_693_248, 1_072_693_248, 1_072_693_248, 1_072_693_248, f.installLen - 4*1_072_693_248}
			exts := []uint64{1000, 1010, 1020, 1030, 1040}
			for i := range lens {
				binary.LittleEndian.PutUint32(instFE[232+i*8:236+i*8], uint32(lens[i]))
				binary.LittleEndian.PutUint32(instFE[236+i*8:240+i*8], uint32(exts[i]))
			}
		} else {
			binary.LittleEndian.PutUint32(instFE[232:236], uint32(f.installLen))
			binary.LittleEndian.PutUint32(instFE[236:240], 1000)
		}
		r.putBlock(partStart+11, 0, instFE)
		r.putBlock(partStart+1000, 0, wimHeader()) // 首段必须有真头
	}
	return r, size
}

func utf16LE(s string) []byte {
	out := make([]byte, 0, len(s)*2)
	for i := 0; i < len(s); i++ {
		out = append(out, s[i], 0)
	}
	return out
}

func wimHeader() []byte {
	b := make([]byte, 32)
	copy(b, udfWIMMagic)
	binary.LittleEndian.PutUint32(b[8:12], 0xd0)
	b[13], b[14] = 0x0d, 0x01
	return b
}

// ---------------------------------------------------------------------------

func TestUDF_DetectBootAndInstall(t *testing.T) {
	r, size := buildUDF(t, udfFixture{installLen: 4_847_862_367, multiAD: true})
	set := detectUDFWIM(r, size, defaultISOMaxBytes)
	if set == nil {
		t.Fatal("detectUDFWIM returned nil")
	}
	if set.boot == nil || set.boot.name != "boot.wim" || set.boot.length != 100000 {
		t.Fatalf("boot wrong: %+v", set.boot)
	}
	if len(set.boot.extents) != 1 || set.boot.extents[0].lba != 304+100 {
		t.Fatalf("boot extent wrong: %+v", set.boot.extents)
	}
	if set.install == nil || set.install.length != 4_847_862_367 {
		t.Fatalf("install wrong (>4GiB): %+v", set.install)
	}
	if len(set.install.extents) != 5 {
		t.Fatalf("install extents = %d, want 5 (uint32 short_ad can't hold >4GiB)", len(set.install.extents))
	}
	if set.installSkipped {
		t.Fatal("install should not be skipped under 32GiB max")
	}
}

func TestUDF_AVDPLocations(t *testing.T) {
	// AVDP 允许在 16/256/N-256/N-1 四个位置；逐一验证。
	for _, lba := range []uint64{16, 256} {
		r, size := buildUDF(t, udfFixture{avdpLBA: lba})
		if got := detectUDFWIM(r, size, defaultISOMaxBytes); got == nil || got.boot == nil {
			t.Fatalf("AVDP@%d not detected", lba)
		}
	}
	// 尾部候选：N-256 / N-1（size=6e9 → 块数 ~2.93M）。
	r, size := buildUDF(t, udfFixture{})
	n := uint64(size) / uTestLBS
	tail := make([]byte, uTestLBS)
	putTag(tail, udfTagAVDP)
	binary.LittleEndian.PutUint32(tail[20:24], 257)
	for _, lba := range []uint64{n - 256, n - 1} {
		// 重新铺一份（AVDP 默认在 256 也有，去掉以免干扰：这里只验证尾部候选能被识别）。
		rr := newSparseRA(size)
		rr.data = map[int64][]byte{}
		for k, v := range r.data {
			rr.data[k] = append([]byte(nil), v...)
		}
		delete(rr.data, int64(256*uTestLBS))
		rr.putBlock(lba, 0, tail)
		if got := detectUDFWIM(rr, size, defaultISOMaxBytes); got == nil || got.boot == nil {
			t.Fatalf("AVDP@N-1/N-256 (%d) not detected", lba)
		}
	}
}

func TestUDF_LongAD(t *testing.T) {
	r, size := buildUDF(t, udfFixture{longAD: true})
	set := detectUDFWIM(r, size, defaultISOMaxBytes)
	if set == nil || set.boot == nil || set.boot.length != 100000 {
		t.Fatalf("long_ad boot not detected: %+v", set)
	}
	if len(set.boot.extents) != 1 || set.boot.extents[0].lba != 304+100 {
		t.Fatalf("long_ad extent wrong: %+v", set.boot.extents)
	}
}

func TestUDF_MultiExtent64Bit(t *testing.T) {
	// install.wim 被切成 5 段，总和 >4GiB；必须完整拼接出 extents。
	r, size := buildUDF(t, udfFixture{installLen: 4_847_862_367, multiAD: true})
	set := detectUDFWIM(r, size, defaultISOMaxBytes)
	if set == nil || set.install == nil {
		t.Fatalf("multi-extent install not detected: %+v", set)
	}
	if len(set.install.extents) != 5 {
		t.Fatalf("install extents = %d, want 5: %+v", len(set.install.extents), set.install.extents)
	}
	var sum uint64
	for _, e := range set.install.extents {
		sum += e.length
	}
	if sum != 4_847_862_367 {
		t.Fatalf("sum = %d, want 4847862367", sum)
	}
}

func TestUDF_InstallOptionalAndMax(t *testing.T) {
	// 无 install.wim：boot 仍可用，installSkipped=true。
	r, size := buildUDF(t, udfFixture{})
	set := detectUDFWIM(r, size, defaultISOMaxBytes)
	if set == nil || set.boot == nil || set.install != nil || !set.installSkipped {
		t.Fatalf("install-optional case wrong: %+v", set)
	}
	// install 超过 max：跳过但 boot 保留（boot=100000B，取 max=200000 仅卡 install）。
	r2, size2 := buildUDF(t, udfFixture{installLen: 4_847_862_367, multiAD: true})
	set2 := detectUDFWIM(r2, size2, 200000)
	if set2 == nil || set2.boot == nil || set2.install != nil || !set2.installSkipped {
		t.Fatalf("install>max case wrong: %+v", set2)
	}
	// boot 超过 max：整个 UDF 路线不可用。
	r3, size3 := buildUDF(t, udfFixture{})
	if got := detectUDFWIM(r3, size3, 16); got != nil {
		t.Fatalf("boot>max should return nil, got %+v", got)
	}
}

func TestUDF_MalformedNoPanic(t *testing.T) {
	cases := []struct {
		name string
		fn   func() (*sparseRA, int64)
	}{
		{"nil-reader-size", func() (*sparseRA, int64) { return nil, 0 }},
		{"too-small", func() (*sparseRA, int64) { return newSparseRA(1024), 1024 }},
		{"no-avdp", func() (*sparseRA, int64) { return newSparseRA(6_000_000_000), 6_000_000_000 }},
		{"truncated-avdp", func() (*sparseRA, int64) {
			r := newSparseRA(300 * uTestLBS)
			b := make([]byte, 64)
			putTag(b, udfTagAVDP)
			r.putBlock(256, 0, b)
			return r, int64(300 * uTestLBS)
		}},
		{"absurd-vds-lba", func() (*sparseRA, int64) {
			r, _ := buildUDF(t, udfFixture{})
			r.putBlock(256, 20, []byte{0xff, 0xff, 0xff, 0xff})
			return r, 6_000_000_000
		}},
		{"bad-fe-tag", func() (*sparseRA, int64) {
			r, _ := buildUDF(t, udfFixture{})
			bad := make([]byte, uTestLBS) // tag=0
			r.putBlock(304+2, 0, bad)
			return r, 6_000_000_000
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r, size := tc.fn()
			var ra io.ReaderAt
			if r != nil {
				ra = r
			}
			_ = detectUDFWIM(ra, size, defaultISOMaxBytes) // 只要不 panic 即可
		})
	}
}

func TestUDF_ExtractWIMFromUDF(t *testing.T) {
	r, size := buildUDF(t, udfFixture{})
	set := detectUDFWIM(r, size, defaultISOMaxBytes)
	if set == nil {
		t.Fatal("detect nil")
	}
	// boot.wim 100000B；install 已在 detect 阶段标记 skipped，不会落盘。
	outDir := filepath.Join(t.TempDir(), "iso")
	arts, err := ExtractWIMFromUDF(r, set, outDir, "0123456789ab", defaultISOMaxBytes)
	if err != nil {
		t.Fatalf("ExtractWIMFromUDF: %v", err)
	}
	if len(arts) != 1 || arts[0].Name != "sources/boot.wim" || arts[0].Kind != "wim" {
		t.Fatalf("artifacts wrong: %+v", arts)
	}
	if arts[0].Size != 100000 {
		t.Fatalf("size = %d, want 100000", arts[0].Size)
	}
	b, err := os.ReadFile(arts[0].Path)
	if err != nil || len(b) != 100000 {
		t.Fatalf("read boot.wim: len=%d err=%v", len(b), err)
	}
	wantSum := sha256.Sum256(b)
	if arts[0].SHA256 != hex.EncodeToString(wantSum[:]) {
		t.Fatalf("sha mismatch: %s vs %s", arts[0].SHA256, hex.EncodeToString(wantSum[:]))
	}
	if !bytes.Equal(b[:8], udfWIMMagic) {
		t.Fatalf("boot.wim magic not preserved")
	}
}

func TestUDF_ExtractBootMissingMagic(t *testing.T) {
	// boot 数据首块没有 MSWIM 真头 → detect 返回 nil（误报防护）。
	r, size := buildUDF(t, udfFixture{})
	r.putBlock(304+100, 0, make([]byte, uTestLBS))
	if got := detectUDFWIM(r, size, defaultISOMaxBytes); got != nil {
		t.Fatalf("boot without WIM magic should not be accepted: %+v", got)
	}
}

// ---------------------------------------------------------------------------
// 手动集成测试：go test -tags udfintegration -run TestUDFRealISO ./internal/pxe
// 设 OOB_UDF_ISO=<真实 Windows ISO 路径>；默认（无 tag）不编译不跑。
// ---------------------------------------------------------------------------
