package pxe

// wimvol_test.go —— install.wim 卷清单预检回归（v5 第二组 / 介质侧）。
//
// 解析路径：纯标准库读 WIM 头资源表 + 元数据 XML，不调用外部命令、不假设提权。
// 覆盖：
//   - 真实 install.wim（存在则断言 4 个卷；缺失 t.Skip 注明）；
//   - 测试内合成极简 WIM：entry0 压缩/二进制、entry1 明文 XML（UTF-16LE / UTF-8）；
//   - 无 XML 资源 → 降级 nil；非 WIM 文件 → 降级 nil；
//   - 清单查询命中 / 未提取 / 未解析；ValidateWIMIndex 越界 / 空 key / 非数字 /
//     清单缺失降级；导入期解析失败不阻断；老清单向后兼容。

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf16"
)

// realWIMPath 是现场 Windows Server 2019 样本（4 个镜像）；文件缺失时相关用例
// t.Skip 并注明，不造假。
const realWIMPath = `E:\project\pxe-assets\iso\f651cf4972bc\sources\install.wim`

const sampleWIMXML = `<WIM><IMAGE INDEX="1"><WINDOWS><EDITIONID>EdA</EDITIONID><INSTALLATIONTYPE>Server Core</INSTALLATIONTYPE></WINDOWS><NAME>Alpha</NAME></IMAGE><IMAGE INDEX="2"><WINDOWS><EDITIONID>EdB</EDITIONID></WINDOWS><NAME>Beta</NAME></IMAGE></WIM>`

func utf16LEBytes(s string) []byte {
	u := utf16.Encode([]rune(s))
	b := make([]byte, len(u)*2)
	for i, v := range u {
		binary.LittleEndian.PutUint16(b[i*2:], v)
	}
	return b
}

// syntheticWIMBytes 拼一个极简 WIM：0xD0 头 + 资源表 + 载荷。
// binaryLead=true 时 entry0 放一段压缩二进制（应被跳过），entry1 放 XML；
// xmlUTF16=true 时 XML 用 UTF-16LE + FF FE BOM，否则 UTF-8 + EF BB BF BOM。
func syntheticWIMBytes(xml string, xmlUTF16 bool, binaryLead bool) []byte {
	hdr := make([]byte, wimHeaderSize)
	copy(hdr[0:8], wimMagic)
	var payloads [][]byte
	if binaryLead {
		payloads = append(payloads, []byte("COMPRESSED-METADATA-BINARY-0123456789"))
	}
	var xmlBody []byte
	if xmlUTF16 {
		xmlBody = append([]byte{0xFF, 0xFE}, utf16LEBytes(xml)...)
	} else {
		xmlBody = append([]byte{0xEF, 0xBB, 0xBF}, []byte(xml)...)
	}
	payloads = append(payloads, xmlBody)

	offset := uint64(wimHeaderSize)
	for i, p := range payloads {
		base := 0x30 + i*wimResourceEntrySize
		size := uint64(len(p))
		binary.LittleEndian.PutUint64(hdr[base:], size|(2<<56))
		binary.LittleEndian.PutUint64(hdr[base+8:], offset)
		binary.LittleEndian.PutUint64(hdr[base+16:], size)
		offset += size
	}
	var out []byte
	out = append(out, hdr...)
	for _, p := range payloads {
		out = append(out, p...)
	}
	return out
}

func TestParseWIMVolumesXML_UTF16AndUTF8(t *testing.T) {
	utf16Body := append([]byte{0xFF, 0xFE}, utf16LEBytes(sampleWIMXML)...)
	vols := parseWIMVolumesXML(utf16Body)
	if len(vols) != 2 {
		t.Fatalf("UTF-16LE XML 应解析出 2 卷: %+v", vols)
	}
	if vols[0].Index != 1 || vols[0].Name != "Alpha" || vols[0].Edition != "EdA / Server Core" {
		t.Fatalf("卷 1 解析不符: %+v", vols[0])
	}
	if vols[1].Index != 2 || vols[1].Name != "Beta" || vols[1].Edition != "EdB" {
		t.Fatalf("卷 2 解析不符（无 InstallationType 应只留 EditionID）: %+v", vols[1])
	}

	utf8Body := append([]byte{0xEF, 0xBB, 0xBF}, []byte(sampleWIMXML)...)
	if vols := parseWIMVolumesXML(utf8Body); len(vols) != 2 {
		t.Fatalf("UTF-8 XML 应解析出 2 卷: %+v", vols)
	}
}

func TestParseWIMVolumesXML_GarbageDegrades(t *testing.T) {
	for _, in := range [][]byte{
		{},
		[]byte("COMPRESSED-METADATA-BINARY-0123456789"),
		[]byte("<OTHER><IMAGE INDEX=\"1\"></IMAGE></OTHER>"),
	} {
		if vols := parseWIMVolumesXML(in); len(vols) != 0 {
			t.Fatalf("非 WIM XML 应解析为空: %q → %+v", in, vols)
		}
	}
}

func TestParseWIMVolumesFromFile_SyntheticWIM(t *testing.T) {
	dir := t.TempDir()
	for _, utf16 := range []bool{true, false} {
		path := filepath.Join(dir, "install.wim")
		if err := os.WriteFile(path, syntheticWIMBytes(sampleWIMXML, utf16, true), 0o600); err != nil {
			t.Fatal(err)
		}
		vols := parseWIMVolumesFromFile(path)
		if len(vols) != 2 {
			t.Fatalf("utf16=%v 合成 WIM 应解析出 2 卷（entry0 二进制应跳过）: %+v", utf16, vols)
		}
		if vols[0].Name != "Alpha" || vols[1].Name != "Beta" {
			t.Fatalf("卷名不符: %+v", vols)
		}
	}
}

func TestParseWIMVolumesFromFile_NoXMLResourceDegrades(t *testing.T) {
	dir := t.TempDir()
	// 只有一段压缩二进制、没有 XML 资源。
	path := filepath.Join(dir, "install.wim")
	if err := os.WriteFile(path, syntheticWIMBytes("", false, true), 0o600); err != nil {
		t.Fatal(err)
	}
	if vols := parseWIMVolumesFromFile(path); len(vols) != 0 {
		t.Fatalf("无 XML 资源应降级为空: %+v", vols)
	}

	// 非 WIM 文件（魔数不符）。
	plain := filepath.Join(dir, "plain.wim")
	if err := os.WriteFile(plain, []byte("FAKE-INSTALL-WIM-PAYLOAD"), 0o600); err != nil {
		t.Fatal(err)
	}
	if vols := parseWIMVolumesFromFile(plain); len(vols) != 0 {
		t.Fatalf("非 WIM 文件应降级为空: %+v", vols)
	}
}

func TestParseWIMVolumesFromFile_RealInstallWIM(t *testing.T) {
	if _, err := os.Stat(realWIMPath); err != nil {
		t.Skipf("真实 install.wim 不存在，跳过现场解析: %v", err)
	}
	vols := parseWIMVolumesFromFile(realWIMPath)
	if len(vols) != 4 {
		t.Fatalf("真实样本应解析出 4 个卷，实际 %d: %+v", len(vols), vols)
	}
	for i, v := range vols {
		if v.Index != i+1 {
			t.Fatalf("卷索引应为 1..4: %+v", vols)
		}
	}
	if vols[1].Name == "" {
		t.Fatal("index=2 卷应有 Name")
	}
	for _, v := range vols {
		t.Logf("real volume: index=%d name=%q edition=%q", v.Index, v.Name, v.Edition)
	}
}

func TestWIMVolumes_FromManifest(t *testing.T) {
	dir := t.TempDir()
	m := &Manifest{Version: 1, dir: dir}
	const sha12 = "f651cf4972bc"
	m.Items = []ManifestItem{
		{Name: "iso/" + sha12 + "/sources/boot.wim", Kind: "wim"},
		{
			Name: "iso/" + sha12 + "/sources/install.wim", Kind: "wim",
			WIMVolumes: []WIMVolume{
				{Index: 1, Name: "Standard", Edition: "Std"},
				{Index: 2, Name: "Datacenter", Edition: "DC"},
			},
		},
	}

	vols, ok := wimVolumesFromManifest(m, sha12)
	if !ok || len(vols) != 2 {
		t.Fatalf("应命中 install.wim 卷清单: %+v ok=%v", vols, ok)
	}
	// 返回副本：改动结果不应回写物理清单。
	vols[0].Name = "mutated"
	if it, _ := m.Lookup("iso/" + sha12 + "/sources/install.wim"); it.WIMVolumes[0].Name == "mutated" {
		t.Fatal("返回卷清单必须是副本，不得暴露内部切片")
	}

	if _, ok := wimVolumesFromManifest(m, "625044388ee6"); ok {
		t.Fatal("未提取 install.wim 的介质应返回 false")
	}
	if _, ok := wimVolumesFromManifest(m, "invalid!"); ok {
		t.Fatal("非法 sha12 应返回 false")
	}
}

func TestValidateWIMIndex(t *testing.T) {
	const sha12 = "f651cf4972bc"
	origLoader := wimManifestLoader
	defer func() { wimManifestLoader = origLoader }()

	// 清单可用：2 个卷。
	wimManifestLoader = func() (*Manifest, error) {
		return &Manifest{Version: 1, Items: []ManifestItem{{
			Name: "iso/" + sha12 + "/sources/install.wim", Kind: "wim",
			WIMVolumes: []WIMVolume{{Index: 1}, {Index: 2}},
		}}}, nil
	}
	cases := map[string]error{
		"":    nil,
		"  ":  nil,
		"abc": nil,
		"0":   nil,
		"-1":  nil,
		"1":   nil,
		"2":   nil,
		"99":  NewErr(CodeImageIndexOutOfRange),
	}
	for key, want := range cases {
		err := ValidateWIMIndex(sha12, key)
		if want == nil {
			if err != nil {
				t.Fatalf("key=%q 应返回 nil，得到 %v", key, err)
			}
			continue
		}
		if AsCode(err) != CodeImageIndexOutOfRange {
			t.Fatalf("key=%q 越界应返回 T-107，得到 %v", key, err)
		}
	}

	// 清单缺失 / 未解析：越界也降级返回 nil（WinPE 兜底）。
	wimManifestLoader = func() (*Manifest, error) { return nil, errManifestInvalid }
	if err := ValidateWIMIndex(sha12, "99"); err != nil {
		t.Fatalf("拿不到清单时应降级 nil，得到 %v", err)
	}
	wimManifestLoader = nil
}

// 真实卷清单（4 卷）下：index=4 合法 nil，index=99 越界 T-107。
func TestValidateWIMIndex_RealWIM(t *testing.T) {
	if _, err := os.Stat(realWIMPath); err != nil {
		t.Skipf("真实 install.wim 不存在，跳过: %v", err)
	}
	vols := parseWIMVolumesFromFile(realWIMPath)
	if len(vols) == 0 {
		t.Fatal("真实样本应解析出卷清单")
	}
	const sha12 = "f651cf4972bc"
	origLoader := wimManifestLoader
	defer func() { wimManifestLoader = origLoader }()
	wimManifestLoader = func() (*Manifest, error) {
		return &Manifest{Version: 1, Items: []ManifestItem{{
			Name: "iso/" + sha12 + "/sources/install.wim", Kind: "wim", WIMVolumes: vols,
		}}}, nil
	}
	if err := ValidateWIMIndex(sha12, "4"); err != nil {
		t.Fatalf("index=4 在真实清单范围内应 nil，得到 %v", err)
	}
	if err := ValidateWIMIndex(sha12, "99"); AsCode(err) != CodeImageIndexOutOfRange {
		t.Fatalf("index=99 越界应返回 T-107，得到 %v", err)
	}
}

// 解析成功：卷清单回写清单项并持久化到 manifest.json。
func TestAttachWIMVolumes_ParsedAndPersisted(t *testing.T) {
	s, m, dir := wimTestService(t)
	const sha12 = "f651cf4972bc"
	wimRel := "iso/" + sha12 + "/sources/install.wim"
	full := filepath.Join(dir, filepath.FromSlash(wimRel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, syntheticWIMBytes(sampleWIMXML, true, true), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Items = []ManifestItem{{Name: wimRel, Kind: "wim", Source: "iso-extract"}}

	s.attachWIMVolumes(m, dir, sha12, wimRel)
	it, ok := m.Lookup(wimRel)
	if !ok || len(it.WIMVolumes) != 2 {
		t.Fatalf("解析成功应回写 2 个卷: %+v", it)
	}

	// 落盘清单必须带 wim_volumes，且可被 LoadManifest 重新读回。
	b, err := os.ReadFile(filepath.Join(dir, manifestFileName))
	if err != nil {
		t.Fatal(err)
	}
	var onDisk struct {
		Items []ManifestItem `json:"items"`
	}
	if err := json.Unmarshal(b, &onDisk); err != nil {
		t.Fatal(err)
	}
	var persisted *ManifestItem
	for i := range onDisk.Items {
		if onDisk.Items[i].Name == wimRel {
			persisted = &onDisk.Items[i]
		}
	}
	if persisted == nil || len(persisted.WIMVolumes) != 2 {
		t.Fatalf("磁盘清单未持久化卷清单: %s", string(b))
	}
	reloaded, err := LoadManifest(dir)
	if err != nil {
		t.Fatalf("带回写字段的清单必须可重载: %v", err)
	}
	vols, ok := wimVolumesFromManifest(reloaded, sha12)
	if !ok || len(vols) != 2 {
		t.Fatalf("重载后卷清单丢失: %+v", vols)
	}
}

// 非 WIM / 解析失败必须静默降级：attach 不报错、清单项不写 wim_volumes。
func TestAttachWIMVolumes_NotAWIMDegrades(t *testing.T) {
	s, m, dir := wimTestService(t)
	const sha12 = "f651cf4972bc"
	wimRel := "iso/" + sha12 + "/sources/install.wim"
	full := filepath.Join(dir, filepath.FromSlash(wimRel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("FAKE-INSTALL-WIM"), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Items = []ManifestItem{{Name: wimRel, Kind: "wim", Source: "iso-extract"}}

	s.attachWIMVolumes(m, dir, sha12, wimRel)
	it, ok := m.Lookup(wimRel)
	if !ok || len(it.WIMVolumes) != 0 {
		t.Fatalf("解析失败后清单项不应带 wim_volumes: %+v", it)
	}
}

// 导入期解析失败不得阻断 ISO 导入：导入仍 OK，install.wim 清单项无
// wim_volumes（标注未预检）。合成 ISO 内的 wim 是假字节，不是合法 WIM。
func TestImportISO_WIMVolumeParseFailureDoesNotBlock(t *testing.T) {
	boot := []byte("FAKE-WIM-BOOT-PAYLOAD")
	install := []byte("FAKE-WIM-INSTALL-PAYLOAD")
	img := buildJolietISOWithWIM(t, boot, install, 0)
	s, m, dir := wimTestService(t)

	res, err := s.ImportISO(ISOInput{Data: img, Name: "windows.iso"})
	if err != nil || !res.OK {
		t.Fatalf("卷解析失败不应阻断导入: err=%v res=%+v", err, res)
	}
	for _, it := range m.Items {
		if strings.HasSuffix(it.Name, "sources/install.wim") && len(it.WIMVolumes) != 0 {
			t.Fatalf("解析失败的 install.wim 不应带 wim_volumes: %+v", it)
		}
	}
	_ = dir
}

// 老清单（无 wim_volumes 字段）必须向后兼容加载，缺省不写该字段。
func TestManifest_WIMVolumesOmitEmpty(t *testing.T) {
	dir := t.TempDir()
	legacy := []ManifestItem{
		{Name: "iso/625044388ee6/sources/install.wim", Kind: "wim", ExpectedSHA256: strings.Repeat("a", 64)},
	}
	writeManifest(t, dir, 1, legacy)
	reloaded, err := LoadManifest(dir)
	if err != nil {
		t.Fatalf("老清单应正常加载: %v", err)
	}
	it, ok := reloaded.Lookup("iso/625044388ee6/sources/install.wim")
	if !ok || len(it.WIMVolumes) != 0 {
		t.Fatalf("老清单卷清单应为空: %+v", it)
	}
}

// DEF-3：导入在提取/登记阶段失败时，不得删除同 sha12 的既有清单项与落盘文件。
// 旧顺序「先剪后验」会在失败后留下缺介质的清单；本用例守住失败路径不剪旧。
func TestImportISO_FailureKeepsStaleEntries(t *testing.T) {
	// 合法 ISO9660 结构但缺内核：ExtractKernel 报 CodeKernelMissing，失败点在
	// 旧 prune 调用点之后，足以覆盖「先剪后验」回归。
	img := buildISOWithPaths(t, map[string][]byte{
		".TREEINFO;1":          []byte("[stage2]\nmainimage = images/install.img\n"),
		"IMAGES/INSTALL.IMG;1": []byte("hsqsFAKE-STAGE2"),
	})
	sum := sha256.Sum256(img)
	sha12 := hex.EncodeToString(sum[:])[:12]

	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	m := &Manifest{Version: 1, dir: dir}
	s.SetManifestForTest(m)

	oldISO := "iso/" + sha12 + "/old.iso"
	oldWIM := "iso/" + sha12 + "/sources/install.wim"
	for _, rel := range []string{oldISO, oldWIM} {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("OLD-STALE-BYTES"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m.Items = []ManifestItem{
		{Name: oldISO, Kind: "iso-image", Source: "iso-import", ExpectedSHA256: strings.Repeat("a", 64), Present: true},
		{Name: oldWIM, Kind: "wim", Source: "iso-extract", Present: true},
	}
	m.persistLocked()

	res, err := s.ImportISO(ISOInput{Data: img, Name: "installer.iso"})
	if err == nil || res.OK {
		t.Fatalf("缺内核 ISO 应导入失败: err=%v res=%+v", err, res)
	}
	for _, rel := range []string{oldISO, oldWIM} {
		if _, ok := m.Lookup(rel); !ok {
			t.Fatalf("失败后旧清单项 %q 被误删", rel)
		}
		if _, e := os.Lstat(filepath.Join(dir, filepath.FromSlash(rel))); e != nil {
			t.Fatalf("失败后旧文件 %q 被误删: %v", rel, e)
		}
	}
	// 磁盘 manifest.json 仍保留旧条目（清单未被失败导入改写）。
	b, rerr := os.ReadFile(filepath.Join(dir, manifestFileName))
	if rerr != nil {
		t.Fatal(rerr)
	}
	if !strings.Contains(string(b), oldWIM) || !strings.Contains(string(b), oldISO) {
		t.Fatalf("磁盘清单未保留旧条目: %s", string(b))
	}
}

// 读取回填①：清单无 wim_volumes 但 install.wim 落盘存在 → 首次调用解析并回写
// 落盘；第二次走清单不再解析（计数桩）。
func TestMediaWIMVolumes_BackfillFromDisk(t *testing.T) {
	dir := t.TempDir()
	const sha12 = "f651cf4972bc"
	wimRel := "iso/" + sha12 + "/sources/install.wim"
	full := filepath.Join(dir, filepath.FromSlash(wimRel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, syntheticWIMBytes(sampleWIMXML, true, true), 0o600); err != nil {
		t.Fatal(err)
	}
	m := &Manifest{Version: 1, dir: dir}
	m.Items = []ManifestItem{{Name: wimRel, Kind: "wim", Source: "iso-extract", Present: true}}

	origLoader := wimManifestLoader
	defer func() { wimManifestLoader = origLoader }()
	wimManifestLoader = func() (*Manifest, error) { return m, nil }

	calls := 0
	origScan := wimFileScan
	defer func() { wimFileScan = origScan }()
	wimFileScan = func(p string) []WIMVolume { calls++; return origScan(p) }

	vols, ok := MediaWIMVolumes(sha12)
	if !ok || len(vols) != 2 {
		t.Fatalf("首次调用应回填 2 卷: %+v", vols)
	}
	if calls != 1 {
		t.Fatalf("首次应解析 1 次，calls=%d", calls)
	}
	if it, _ := m.Lookup(wimRel); len(it.WIMVolumes) != 2 {
		t.Fatal("解析成功应回写清单项")
	}

	vols2, ok2 := MediaWIMVolumes(sha12)
	if !ok2 || len(vols2) != 2 || calls != 1 {
		t.Fatalf("第二次应走清单不再解析: calls=%d vols=%+v", calls, vols2)
	}
}

// 读取回填②：wim 不存在 / 非 WIM → 返回 false，且不写字段。
func TestMediaWIMVolumes_BackfillDegrades(t *testing.T) {
	dir := t.TempDir()
	const sha12 = "625044388ee6"
	wimRel := "iso/" + sha12 + "/sources/install.wim"
	m := &Manifest{Version: 1, dir: dir}
	m.Items = []ManifestItem{{Name: wimRel, Kind: "wim", Source: "iso-extract", Present: true}}

	origLoader := wimManifestLoader
	defer func() { wimManifestLoader = origLoader }()
	wimManifestLoader = func() (*Manifest, error) { return m, nil }

	// 磁盘无 wim 文件 → false。
	if vols, ok := MediaWIMVolumes(sha12); ok || len(vols) != 0 {
		t.Fatalf("wim 不存在应返回 false: %+v", vols)
	}
	// 落盘假字节（非 WIM）→ false，且清单字段不被写入。
	full := filepath.Join(dir, filepath.FromSlash(wimRel))
	if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("FAKE-INSTALL-WIM"), 0o600); err != nil {
		t.Fatal(err)
	}
	if vols, ok := MediaWIMVolumes(sha12); ok {
		t.Fatalf("非 WIM 应返回 false: %+v", vols)
	}
	if it, _ := m.Lookup(wimRel); len(it.WIMVolumes) != 0 {
		t.Fatalf("非 WIM 不得写 wim_volumes: %+v", it)
	}
}

// TestParseWIMVolumesXML_DisplayNamePreferred 钉死卷名口径：有 <DISPLAYNAME> 时用它
// （与 WinPE 内 dism 的 Name 行同源），缺失时回退 <NAME>。
func TestParseWIMVolumesXML_DisplayNamePreferred(t *testing.T) {
	const xmlDoc = `<WIM>` +
		`<IMAGE INDEX="1"><WINDOWS><DISPLAYNAME>Windows Server 2019 Standard Core</DISPLAYNAME></WINDOWS><NAME>Windows Server 2019 SERVERSTANDARDCORE</NAME></IMAGE>` +
		`<IMAGE INDEX="2"><WINDOWS></WINDOWS><NAME>Legacy Name Only</NAME></IMAGE>` +
		`</WIM>`
	vols := parseWIMVolumesXML([]byte(xmlDoc))
	if len(vols) != 2 {
		t.Fatalf("应解析 2 卷: %+v", vols)
	}
	if vols[0].Name != "Windows Server 2019 Standard Core" {
		t.Fatalf("有 DISPLAYNAME 应优先: %+v", vols[0])
	}
	if vols[1].Name != "Legacy Name Only" {
		t.Fatalf("无 DISPLAYNAME 应回退 NAME: %+v", vols[1])
	}
}

// TestWinImageIndexByName 钉死「按清单名换索引」的口径：唯一命中才换算，
// 未命中/重名/清单不可用时一律不换算（由调用方回退现场解析并告警）。
func TestWinImageIndexByName(t *testing.T) {
	const sha12 = "f651cf4972bc"
	wimRel := "iso/" + sha12 + "/sources/install.wim"
	m := &Manifest{Version: 1, dir: t.TempDir()}
	m.Items = []ManifestItem{{
		Name: wimRel, Kind: "wim",
		WIMVolumes: []WIMVolume{
			{Index: 1, Name: "Windows Server 2019 SERVERSTANDARDCORE"},
			{Index: 2, Name: "Windows Server 2019 SERVERSTANDARD"},
			{Index: 3, Name: "DupName"},
			{Index: 4, Name: "DupName"},
		},
	}}
	orig := wimManifestLoader
	wimManifestLoader = func() (*Manifest, error) { return m, nil }
	t.Cleanup(func() { wimManifestLoader = orig })

	if idx, found, resolved := winImageIndexByName(sha12, "windows server 2019 serverstandard"); !found || !resolved || idx != 2 {
		t.Fatalf("唯一命中应得 index=2（大小写不敏感）: idx=%d found=%v resolved=%v", idx, found, resolved)
	}
	if _, found, resolved := winImageIndexByName(sha12, "Windows Server 2019 SERVERSTANDARDDESKTOPEXPERIENCE"); found || !resolved {
		t.Fatalf("清单里没有的名字应 found=false resolved=true（可告警）")
	}
	if _, found, resolved := winImageIndexByName(sha12, "DupName"); found || !resolved {
		t.Fatalf("重名歧义不得换算: found=%v resolved=%v", found, resolved)
	}
	if _, found, resolved := winImageIndexByName("000000000000", "x"); found || resolved {
		t.Fatalf("清单不可用应 resolved=false: found=%v resolved=%v", found, resolved)
	}
	if _, found, resolved := winImageIndexByName(sha12, "   "); found || resolved {
		t.Fatalf("空名字应 resolved=false: found=%v resolved=%v", found, resolved)
	}
}
