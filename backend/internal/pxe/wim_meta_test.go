package pxe

// wim_meta_test.go —— 介质 OS 检测的纯函数与退化路径单测。
// 不依赖真实 4.4 GB 镜像：用最小合法 WIM 头 + 一段 UTF-16LE 的 XML 资源构造样本。

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"oob-m1/internal/store"
)

// buildTestWIM 写一个只有头部与 XML 资源的样本文件（资源表第 1 项指向 XML）。
func buildTestWIM(t *testing.T, xmlText string) string {
	t.Helper()
	const xmlOffset = 512
	// UTF-16LE + BOM（与真实 WIM 元数据一致），编号都用 1 个码元。
	units := []uint16{0xFEFF}
	for _, r := range xmlText {
		units = append(units, uint16(r))
	}
	payload := make([]byte, 2*len(units))
	for i, u := range units {
		binary.LittleEndian.PutUint16(payload[i*2:], u)
	}
	hdr := make([]byte, wimHeaderSize)
	copy(hdr[:8], wimMagic)
	binary.LittleEndian.PutUint64(hdr[0x30:], uint64(len(payload))) // sizeFlags
	binary.LittleEndian.PutUint64(hdr[0x38:], xmlOffset)            // offset
	binary.LittleEndian.PutUint64(hdr[0x40:], uint64(len(payload)))
	body := append(hdr, make([]byte, xmlOffset-wimHeaderSize)...)
	body = append(body, payload...)

	path := filepath.Join(t.TempDir(), "install.wim")
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatalf("write test wim: %v", err)
	}
	return path
}

const testWIMXML = `<?xml version="1.0" encoding="UTF-8"?>
<WIM><TOTALBYTES>1</TOTALBYTES>
<IMAGE INDEX="1"><DIRCOUNT>1</DIRCOUNT>
<WINDOWS><ARCH>9</ARCH><EDITIONID>ServerStandard</EDITIONID><INSTALLATIONTYPE>Server</INSTALLATIONTYPE>
<VERSION><MAJOR>10</MAJOR><MINOR>0</MINOR><BUILD>17763</BUILD><SPBUILD>4189</SPBUILD></VERSION>
</WINDOWS>
<NAME>Windows Server 2019 SERVERSTANDARD</NAME>
</IMAGE>
<IMAGE INDEX="2"><WINDOWS><VERSION><MAJOR>10</MAJOR><MINOR>0</MINOR><BUILD>17763</BUILD></VERSION></WINDOWS>
<NAME>Windows Server 2019 SERVERDATACENTER</NAME>
</IMAGE>
</WIM>`

func TestReadWimMeta_FromXMLResource(t *testing.T) {
	path := buildTestWIM(t, testWIMXML)
	meta, err := ReadWimMeta(path)
	if err != nil {
		t.Fatalf("ReadWimMeta: %v", err)
	}
	if meta.Build != 17763 || meta.Major != 10 || meta.Minor != 0 {
		t.Fatalf("version want 10.0.17763, got %d.%d.%d", meta.Major, meta.Minor, meta.Build)
	}
	if meta.DisplayName != "Windows Server 2019 SERVERSTANDARD" {
		t.Fatalf("display name = %q", meta.DisplayName)
	}
	if meta.ImageCount != 2 {
		t.Fatalf("image count = %d, want 2", meta.ImageCount)
	}
	if meta.EditionID != "ServerStandard" {
		t.Fatalf("edition = %q", meta.EditionID)
	}
}

func TestReadWimMeta_RejectsNonWIM(t *testing.T) {
	path := filepath.Join(t.TempDir(), "not.wim")
	if err := os.WriteFile(path, []byte("hello world, definitely not a wim"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadWimMeta(path); err == nil {
		t.Fatal("want error for non-WIM file")
	}
	if _, err := ReadWimMeta(filepath.Join(t.TempDir(), "missing.wim")); err == nil {
		t.Fatal("want error for missing file")
	}
}

func TestOSVersionNameMapping(t *testing.T) {
	cases := map[int]string{
		7601:  "2008R2",
		9600:  "2012R2",
		14393: "2016",
		17763: "2019",
		20348: "2022",
		19045: "10",
		22631: "11",
		99999: "", // 未收录：必须留空，绝不编名字
		0:     "",
	}
	for build, want := range cases {
		if got := osVersionName(build); got != want {
			t.Errorf("osVersionName(%d) = %q, want %q", build, got, want)
		}
	}
	if label := BuildLabel(0); label != "未判定" {
		t.Errorf("BuildLabel(0) = %q", label)
	}
	if label := BuildLabel(17763); label != "2019 (10.0.17763)" {
		t.Errorf("BuildLabel(17763) = %q", label)
	}
}

func TestGuessBuildFromISOName(t *testing.T) {
	cases := map[string]int{
		"cn_windows_server_2019_updated_march_201.iso": 17763,
		"en_windows_server_2022_x64.iso":               20348,
		"windows_server_2012_R2_vl.iso":                9600,
		"cn_windows_10_business_editions.iso":          0, // 泛指 10，不猜具体 build
		"random.iso":                                   0,
	}
	for name, want := range cases {
		if got := guessBuildFromISOName(name); got != want {
			t.Errorf("guess(%q) = %d, want %d", name, got, want)
		}
	}
}

func TestParseLinuxTreeInfo(t *testing.T) {
	cases := []struct {
		name, text, want, wantVer string
	}{
		{
			name:    "oracle 无 name 用 family+version",
			text:    "[general]\nversion = 6.10\narch = x86_64\nfamily = Oracle Linux Server\nvariants = Server\n",
			want:    "Oracle Linux Server 6.10",
			wantVer: "6.10",
		},
		{
			name:    "kylin name 已含版本不重复",
			text:    "[general]\nfamilly = x\nfamily = Kylin Linux Advanced Server\nversion = V10\nname = Kylin Linux Advanced Server-V10\n",
			want:    "Kylin Linux Advanced Server-V10",
			wantVer: "V10",
		},
		{
			name:    "uos 只有 name，版本从名字里取",
			text:    "[checksums]\nfoo = bar\n\n[general]\narch = x86_64\nfamily = UnionTechOS\nname = UnionTechOS 20\n",
			want:    "UnionTechOS 20",
			wantVer: "20",
		},
		{name: "空文本", text: "", want: "", wantVer: ""},
		{name: "只有别段", text: "[images-x86_64]\nkernel = vmlinuz\n", want: "", wantVer: ""},
	}
	for _, c := range cases {
		got, ver := parseLinuxTreeInfo(c.text)
		if got != c.want || ver != c.wantVer {
			t.Errorf("%s: got (%q,%q), want (%q,%q)", c.name, got, ver, c.want, c.wantVer)
		}
	}
}

func TestParseLinuxOSRelease(t *testing.T) {
	text := "# comment\nNAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nPRETTY_NAME=\"Ubuntu 24.04.5 LTS\"\n"
	if got, ver := parseLinuxOSRelease(text); got != "Ubuntu 24.04.5 LTS" || ver != "24.04" {
		t.Errorf("PRETTY_NAME: got (%q,%q)", got, ver)
	}
	fallback := "NAME=\"CentOS Linux\"\nVERSION_ID=\"7\"\n"
	if got, ver := parseLinuxOSRelease(fallback); got != "CentOS Linux 7" || ver != "7" {
		t.Errorf("NAME+VERSION_ID: got (%q,%q)", got, ver)
	}
}

func TestParseUbuntuDiskInfo(t *testing.T) {
	text := "\nUbuntu-Server 24.04.5 LTS \"Noble Numbat\" - Release amd64 (20260909)\n"
	if got, ver := parseUbuntuDiskInfo(text); got != "Ubuntu 24.04.5 LTS" || ver != "24.04.5" {
		t.Errorf("got (%q,%q)", got, ver)
	}
}

func TestGuessLinuxMetaFromISOName(t *testing.T) {
	cases := map[string][2]string{
		"ubuntu-24.04.5-live-server-amd64.iso":         {"Ubuntu 24.04.5", "24.04.5"},
		"CentOS-7-x86_64-DVD-2009.iso":                 {"CentOS 7", "7"},
		"Kylin-Server-V10-SP3-2403-Release-202404.iso": {"Kylin V10", "V10"},
		"uniontechos-server-20-1050a-amd64.iso":        {"UnionTechOS 20", "20"},
		"random.iso":                                   {"", ""},
	}
	for name, want := range cases {
		got, ver := guessLinuxMetaFromISOName(name)
		if got != want[0] || ver != want[1] {
			t.Errorf("guess(%q) = (%q,%q), want (%q,%q)", name, got, ver, want[0], want[1])
		}
	}
}

func TestISOMetaFromAssets_LinuxTreeInfo(t *testing.T) {
	root := t.TempDir()
	const sha = "625044388ee6"
	dir := filepath.Join(root, "iso", sha)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	tree := "[general]\nversion = 6.10\nfamily = Oracle Linux Server\n"
	if err := os.WriteFile(filepath.Join(dir, ".treeinfo"), []byte(tree), 0o644); err != nil {
		t.Fatal(err)
	}
	row := isoMetaFromAssets(root, sha)
	if row.Source != store.ISOMetaSourceTreeInfo || row.Display != "Oracle Linux Server 6.10" || row.Build != 0 {
		t.Fatalf("want treeinfo/Oracle Linux Server 6.10/0, got %+v", row)
	}
	if !isoMetaHasValue(row) {
		t.Fatalf("linux 检出应视为有效结果: %+v", row)
	}
}

func TestISOMetaFromAssets_LinuxOSRelease(t *testing.T) {
	root := t.TempDir()
	const sha = "97f3d7ffb032"
	dir := filepath.Join(root, "iso", sha)
	if err := os.MkdirAll(filepath.Join(dir, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}
	body := "NAME=\"Ubuntu\"\nVERSION_ID=\"24.04\"\nPRETTY_NAME=\"Ubuntu 24.04.5 LTS\"\n"
	if err := os.WriteFile(filepath.Join(dir, "etc", "os-release"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	row := isoMetaFromAssets(root, sha)
	if row.Source != store.ISOMetaSourceOSRelease || row.Display != "Ubuntu 24.04.5 LTS" {
		t.Fatalf("want os-release/Ubuntu 24.04.5 LTS, got %+v", row)
	}
}

func TestISOMetaFromAssets_WIMThenFallbackThenUnknown(t *testing.T) {
	root := t.TempDir()
	const sha = "f651cf4972bc"

	// 1) 有 install.wim → wim-xml
	wimDir := filepath.Join(root, "iso", sha, "sources")
	if err := os.MkdirAll(wimDir, 0o755); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(buildTestWIM(t, testWIMXML))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wimDir, "install.wim"), body, 0o644); err != nil {
		t.Fatal(err)
	}
	row := isoMetaFromAssets(root, sha)
	if row.Source != store.ISOMetaSourceWIMXML || row.Build != 17763 {
		t.Fatalf("want wim-xml/17763, got %+v", row)
	}

	// 2) 同一介质重新检测时 wim 被删，只剩整盘 ISO → filename-guess
	os.Remove(filepath.Join(wimDir, "install.wim"))
	isoPath := filepath.Join(root, "iso", sha, "cn_windows_server_2022_x64.iso")
	if err := os.WriteFile(isoPath, []byte("stub"), 0o644); err != nil {
		t.Fatal(err)
	}
	row = isoMetaFromAssets(root, sha)
	if row.Source != store.ISOMetaSourceFilenameGuess || row.Build != 20348 {
		t.Fatalf("want filename-guess/20348, got %+v", row)
	}

	// 3) 什么都没有 → build 0、source 空（未判定，不猜）
	row = isoMetaFromAssets(root, "000000000000")
	if row.Build != 0 || row.Source != "" {
		t.Fatalf("want undetected, got %+v", row)
	}
}

func TestIsSha12(t *testing.T) {
	ok := []string{"f651cf4972bc", "000000000000"}
	bad := []string{"", "F651CF4972BC", "f651cf4972b", "f651cf4972bcz"}
	for _, s := range ok {
		if !isSha12(s) {
			t.Errorf("isSha12(%q) want true", s)
		}
	}
	for _, s := range bad {
		if isSha12(s) {
			t.Errorf("isSha12(%q) want false", s)
		}
	}
}

// TestReadWimMeta_RealImageIfProvided 是可选的实物验证：设置 OOB_WIM_META_PROBE
// 指向真实 install.wim 时才执行（默认跳过，避免 CI 依赖 4.4 GB 资产）。
func TestReadWimMeta_RealImageIfProvided(t *testing.T) {
	path := os.Getenv("OOB_WIM_META_PROBE")
	if path == "" {
		t.Skip("OOB_WIM_META_PROBE 未设置，跳过实物验证")
	}
	meta, err := ReadWimMeta(path)
	if err != nil {
		t.Fatalf("ReadWimMeta(%s): %v", path, err)
	}
	t.Logf("real wim meta: %d.%d.%d images=%d display=%q edition=%q arch=%q",
		meta.Major, meta.Minor, meta.Build, meta.ImageCount, meta.DisplayName, meta.EditionID, meta.Arch)
	if meta.Build <= 0 {
		t.Fatalf("real image build not detected")
	}
	if osVersionName(meta.Build) == "" {
		t.Fatalf("real image build %d not covered by osVersionName", meta.Build)
	}
}
