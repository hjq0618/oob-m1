package pxe

// driver_lib_test.go —— 驱动库（第 3/5 项）的扫描 / 上传 / 删除 / 重新校验。
// 全部离线：临时资产目录 + 合成 INF/zip，不碰真实驱动包、不绑端口。

import (
	"archive/zip"
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newDriverTestService(t *testing.T) (*Service, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := DefaultConfig()
	cfg.AssetDir = dir
	s := NewService(nil, nil, nil, nil, cfg)
	return s, dir
}

func writeDriverPkg(t *testing.T, assetDir, name string, files map[string][]byte) string {
	t.Helper()
	dir := filepath.Join(assetDir, filepath.FromSlash(winPEDriverRelDir), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for n, data := range files {
		if err := os.WriteFile(filepath.Join(dir, n), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// sampleDriverFiles 复刻真实 i40e 包的文件集合（内容用假字节，只关心结构与 INF）。
func sampleDriverFiles(inf string) map[string][]byte {
	return map[string][]byte{
		"i40eb68.inf":  []byte(inf),
		"i40eb68.sys":  bytes.Repeat([]byte{1}, 4096),
		"i40eb68.cat":  []byte("cat"),
		"i40ebmsg.dll": bytes.Repeat([]byte{2}, 1024),
		"i40eb68.din":  []byte("din"),
	}
}

func zipOf(t *testing.T, files map[string][]byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for n, data := range files {
		w, err := zw.Create(n)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestDriverPackages_ScansAndVerdicts(t *testing.T) {
	s, assetDir := newDriverTestService(t)
	writeDriverPkg(t, assetDir, "intel-i40e-x722", sampleDriverFiles(testINFIntel))

	pkgs, err := s.DriverPackages(17763, "amd64", "Windows Server 2019 SERVERSTANDARDCORE")
	if err != nil {
		t.Fatalf("扫描驱动库失败：%v", err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("应有 1 个包，实得 %d", len(pkgs))
	}
	p := pkgs[0]
	if !p.Valid {
		t.Fatalf("包结构应完整，problems=%v", p.Problems)
	}
	if p.Tier != INFTierPrecise || p.TierText != "✓ 精确" {
		t.Fatalf("对 Server 2019 应为精确匹配，实得 %q/%q（%s）", p.Tier, p.TierText, p.TierDetail)
	}
	if p.HardwareIDCount != 5 {
		t.Fatalf("硬件 ID 条数 = %d，期望 5", p.HardwareIDCount)
	}
	// testINFIntel 没有 [SourceDisksFiles]，所以不在白名单的 .din 不计入可注入文件（4/5）。
	if p.Files != 4 || p.Bytes <= 0 {
		t.Fatalf("文件统计异常：files=%d bytes=%d", p.Files, p.Bytes)
	}
	if len(p.Sections) != 2 {
		t.Fatalf("应有 2 个带硬件 ID 的段，实得 %v", p.Sections)
	}
	if p.VerifiedAt != "" {
		t.Fatalf("手工放置的包不该有校验时间，实得 %q", p.VerifiedAt)
	}

	// 目标介质换成 2008R2：同一包应判「不适用」而不是「未判定」。
	pkgs, err = s.DriverPackages(7601, "amd64", "")
	if err != nil {
		t.Fatal(err)
	}
	if pkgs[0].Tier != INFTierNotApplicable {
		t.Fatalf("对 2008R2 应判不适用，实得 %q", pkgs[0].Tier)
	}
}

func TestDriverPackages_NoCatIsBlocked(t *testing.T) {
	// 2026-12-04 B4：缺 .cat 的包在 WinPE 里 drvload 实测报 0xE000022F
	// （第三方 INF 无数字签名信息），必须在结构校验就判不可用。
	s, assetDir := newDriverTestService(t)
	files := sampleDriverFiles(testINFIntel)
	delete(files, "i40eb68.cat")
	writeDriverPkg(t, assetDir, "intel-i40e-no-cat", files)

	pkgs, err := s.DriverPackages(17763, "amd64", "Windows Server 2019 SERVERSTANDARDCORE")
	if err != nil {
		t.Fatalf("扫描驱动库失败：%v", err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("应有 1 个包，实得 %d", len(pkgs))
	}
	p := pkgs[0]
	if p.Valid {
		t.Fatalf("缺 .cat 的包不该判 Valid，problems=%v warnings=%v", p.Problems, p.Warnings)
	}
	detail := strings.Join(p.Problems, "；")
	if !strings.Contains(detail, ".cat") || !strings.Contains(detail, "0xE000022F") {
		t.Fatalf("problems 应点名 .cat 与 0xE000022F，实得 %q", detail)
	}
}

func TestDriverPackages_NoTargetIsUndetermined(t *testing.T) {
	s, assetDir := newDriverTestService(t)
	writeDriverPkg(t, assetDir, "intel-i40e-x722", sampleDriverFiles(testINFIntel))
	pkgs, err := s.DriverPackages(0, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 || pkgs[0].Tier != INFTierUndetermined {
		t.Fatalf("目标未检出时应为未判定，实得 %+v", pkgs)
	}
	if pkgs[0].TierText != "灰 未判定" {
		t.Fatalf("未判定的展示文案不对：%q", pkgs[0].TierText)
	}
}

// TestDriverPackagesForMedia_AllMediaVerdicts 守护「适用性按全部已导入介质判定」：
// 同一包对 2019 / 2022 都应命中，并把两个版本都列出来；只有 2008R2 时判不适用。
func TestDriverPackagesForMedia_AllMediaVerdicts(t *testing.T) {
	s, assetDir := newDriverTestService(t)
	writeDriverPkg(t, assetDir, "intel-i40e-x722", sampleDriverFiles(testINFIntel))

	pkgs, err := s.DriverPackagesForMedia([]INFMediaTarget{
		{Build: 20348, Display: "Windows Server 2022 SERVERSTANDARDCORE"},
		{Build: 17763, Display: "Windows Server 2019 SERVERSTANDARDCORE"},
	})
	if err != nil {
		t.Fatalf("按全部介质扫描失败：%v", err)
	}
	if len(pkgs) != 1 {
		t.Fatalf("应有 1 个包，实得 %d", len(pkgs))
	}
	p := pkgs[0]
	if p.Tier != INFTierPrecise || p.TierText != "✓ 精确" {
		t.Fatalf("对 10.0 世代应为精确匹配，实得 %q/%q", p.Tier, p.TierText)
	}
	if len(p.Media) != 2 {
		t.Fatalf("应为每份介质各一条结论，实得 %+v", p.Media)
	}
	// 多目标时按 build 升序，2019 在前、2022 在后。
	if !strings.Contains(p.Media[0].Label, "17763") || !strings.Contains(p.Media[1].Label, "20348") {
		t.Fatalf("介质结论未按 build 升序：%+v", p.Media)
	}
	if len(p.MediaLabels) != 2 {
		t.Fatalf("适配版本应逐条列出，实得 %v", p.MediaLabels)
	}
	if !strings.Contains(p.MediaText, "2019") || !strings.Contains(p.MediaText, "2022") {
		t.Fatalf("适用版本清单缺版本：%q", p.MediaText)
	}
	if p.TargetLabel != "" {
		t.Fatalf("多介质时不应再给出单目标标签，实得 %q", p.TargetLabel)
	}

	// 只导入 2008R2：同一包应判「不适用」，且理由里点名该版本。
	pkgs, err = s.DriverPackagesForMedia([]INFMediaTarget{{Build: 7601, Display: "Windows Server 2008 R2 SERVERSTANDARDCORE"}})
	if err != nil {
		t.Fatal(err)
	}
	if pkgs[0].Tier != INFTierNotApplicable {
		t.Fatalf("对 2008R2 应判不适用，实得 %q", pkgs[0].Tier)
	}
	if !strings.Contains(pkgs[0].MediaText, "均不适用") || !strings.Contains(pkgs[0].MediaText, "7601") {
		t.Fatalf("不适用时应点名已导入版本，实得 %q", pkgs[0].MediaText)
	}
}

// TestRevalidateDriversForMedia_RefreshesStamp 守护「重新校验按全部介质重算并刷新校验时间」。
func TestRevalidateDriversForMedia_RefreshesStamp(t *testing.T) {
	s, assetDir := newDriverTestService(t)
	writeDriverPkg(t, assetDir, "intel-i40e-x722", sampleDriverFiles(testINFIntel))
	targets := []INFMediaTarget{
		{Build: 17763, Display: "Windows Server 2019"},
		{Build: 20348, Display: "Windows Server 2022"},
	}
	pkgs, err := s.RevalidateDriversForMedia("", targets)
	if err != nil {
		t.Fatalf("重新校验失败：%v", err)
	}
	if len(pkgs) != 1 || pkgs[0].VerifiedAt == "" {
		t.Fatalf("校验时间未刷新：%+v", pkgs)
	}
	if len(pkgs[0].MediaLabels) != 2 {
		t.Fatalf("重新校验应重算全部介质，实得 %v", pkgs[0].MediaLabels)
	}
}

func TestProbeDriverPackage_MissingDeclaredSourceFile(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "pkg"), 0o755); err != nil {
		t.Fatal(err)
	}
	inf := testINFIntel + "\n[SourceDisksFiles]\ni40eb68.sys = 1\ni40eb68.din = 1\n"
	for n, data := range map[string][]byte{
		"i40eb68.inf": []byte(inf),
		"i40eb68.sys": bytes.Repeat([]byte{1}, 16),
	} {
		if err := os.WriteFile(filepath.Join(dir, "pkg", n), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	row, err := probeDriverPackage(filepath.Join(dir, "pkg"), "pkg", nil)
	if err != nil {
		t.Fatalf("缺声明文件属软问题，不该返回硬错误：%v", err)
	}
	if row.Valid {
		t.Fatal("缺 INF 声明的源文件应判结构阻断")
	}
	joined := strings.Join(row.Problems, "|")
	if !strings.Contains(joined, "i40eb68.din") {
		t.Fatalf("问题清单应点名缺失文件，实得 %v", row.Problems)
	}
}

func TestImportDriverPackage_Zip(t *testing.T) {
	s, assetDir := newDriverTestService(t)
	data := zipOf(t, sampleDriverFiles(testINFIntel))
	row, err := s.ImportDriverPackage("intel-i40e.zip", data)
	if err != nil {
		t.Fatalf("zip 导入失败：%v", err)
	}
	if row.Name != "intel-i40e" {
		t.Fatalf("包名应为上传文件名去扩展名，实得 %q", row.Name)
	}
	if !row.Valid || row.HardwareIDCount != 5 {
		t.Fatalf("导入后的结构校验结果不对：%+v", row)
	}
	if row.VerifiedAt == "" {
		t.Fatal("导入应写入校验时间")
	}
	// 同名再传：拒绝且不覆盖既有包。
	if _, err := s.ImportDriverPackage("intel-i40e.zip", data); AsCode(err) != CodeDriverExists {
		t.Fatalf("同名重复导入应返回 T-120，实得 %q", AsCode(err))
	}
	// 包目录里应真的落了文件。
	dir := filepath.Join(assetDir, filepath.FromSlash(winPEDriverRelDir), "intel-i40e")
	if _, serr := os.Stat(filepath.Join(dir, "i40eb68.inf")); serr != nil {
		t.Fatalf("导入后包目录缺少 inf：%v", serr)
	}

	// 重新扫描时校验时间应带出来。
	pkgs, err := s.DriverPackages(17763, "amd64", "Windows Server 2019")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 || pkgs[0].VerifiedAt == "" {
		t.Fatalf("列表应回显上次校验时间：%+v", pkgs)
	}
}

func TestImportDriverPackage_RejectsBroken(t *testing.T) {
	s, assetDir := newDriverTestService(t)

	// 只有 inf、没有 sys。
	infOnly := map[string][]byte{"only.inf": []byte(testINFIntel)}
	if _, err := s.ImportDriverPackage("no-sys.zip", zipOf(t, infOnly)); AsCode(err) != CodeDriverNoSYS {
		t.Fatalf("缺 .sys 应返回 T-117，实得 %q", AsCode(err))
	}
	// 只有 sys、没有 inf。
	sysOnly := map[string][]byte{"only.sys": bytes.Repeat([]byte{1}, 16)}
	if _, err := s.ImportDriverPackage("no-inf.zip", zipOf(t, sysOnly)); AsCode(err) != CodeDriverNoINF {
		t.Fatalf("缺 .inf 应返回 T-116，实得 %q", AsCode(err))
	}
	// 非法扩展名。
	if _, err := s.ImportDriverPackage("bad.7z", []byte("x")); AsCode(err) != CodeDriverUnpack {
		t.Fatalf("不支持的格式应返回 T-115，实得 %q", AsCode(err))
	}
	// 被拒绝的包不能留在库里。
	if _, serr := os.Stat(filepath.Join(assetDir, filepath.FromSlash(winPEDriverRelDir), "no-sys")); serr == nil {
		t.Fatal("被结构门槛拒绝的包不应留在驱动库")
	}
}

func TestDeleteDriverPackage_MovesToTrash(t *testing.T) {
	s, assetDir := newDriverTestService(t)
	writeDriverPkg(t, assetDir, "intel-i40e-x722", sampleDriverFiles(testINFIntel))

	if err := s.DeleteDriverPackage("intel-i40e-x722"); err != nil {
		t.Fatalf("整包删除失败：%v", err)
	}
	root := filepath.Join(assetDir, filepath.FromSlash(winPEDriverRelDir))
	if _, serr := os.Stat(filepath.Join(root, "intel-i40e-x722")); serr == nil {
		t.Fatal("删除后原目录不应存在")
	}
	trash, _ := os.ReadDir(filepath.Join(root, driverLibTrashDir))
	if len(trash) != 1 {
		t.Fatalf(".trash 里应有 1 个包，实得 %d", len(trash))
	}
	if err := s.DeleteDriverPackage("intel-i40e-x722"); AsCode(err) != CodeDriverNotFound {
		t.Fatalf("重复删除应返回 T-122，实得 %q", AsCode(err))
	}
	if err := s.DeleteDriverPackage("../etc"); AsCode(err) != CodeDriverName {
		t.Fatalf("路径穿越式包名应被拒绝，实得 %q", AsCode(err))
	}
}

func TestDeleteDriverPackage_InUseBlocked(t *testing.T) {
	s, assetDir := newDriverTestService(t)
	writeDriverPkg(t, assetDir, "intel-i40e-x722", sampleDriverFiles(testINFIntel))

	// 模拟「上次备料注入过它」：boot/oobdrv 里有同名文件 + 一条非终态任务。
	artifact := filepath.Join(assetDir, "boot", "oobdrv")
	if err := os.MkdirAll(artifact, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifact, "i40eb68.sys"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	s.tasks["pxe-1"] = &Task{ID: "pxe-1", Stage: StageScript}
	s.mu.Unlock()

	if err := s.DeleteDriverPackage("intel-i40e-x722"); AsCode(err) != CodeDriverInUse {
		t.Fatalf("有在跑任务引用时应拒绝删除（T-119），实得 %q", AsCode(err))
	}

	// 任务落到终态后放行（产物文件仍在，但不再被视为「在用」）。
	s.mu.Lock()
	s.tasks["pxe-1"].Stage = StageDone
	s.mu.Unlock()
	if err := s.DeleteDriverPackage("intel-i40e-x722"); err != nil {
		t.Fatalf("任务结束后应允许删除：%v", err)
	}
}

func TestRevalidateDrivers_RefreshTimestamp(t *testing.T) {
	s, assetDir := newDriverTestService(t)
	writeDriverPkg(t, assetDir, "intel-i40e-x722", sampleDriverFiles(testINFIntel))

	// 手工造一个空索引，确认重新校验真的会写时间。
	root := filepath.Join(assetDir, filepath.FromSlash(winPEDriverRelDir))
	if err := os.WriteFile(filepath.Join(root, driverVerifyIndexFile), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	pkgs, err := s.RevalidateDrivers("", 17763, "amd64", "Windows Server 2019")
	if err != nil {
		t.Fatal(err)
	}
	if len(pkgs) != 1 || pkgs[0].VerifiedAt == "" {
		t.Fatalf("重新校验后应回填校验时间：%+v", pkgs)
	}
	if _, err := s.RevalidateDrivers("missing-pkg", 17763, "amd64", ""); AsCode(err) != CodeDriverNotFound {
		t.Fatalf("对不存在的包重校验应返回 T-122，实得 %q", AsCode(err))
	}
	// 重新校验不得改动包内容。
	st, serr := os.Stat(filepath.Join(root, "intel-i40e-x722", "i40eb68.inf"))
	if serr != nil || st.Size() == 0 {
		t.Fatalf("重新校验后包内容不应丢失：%v", serr)
	}
}

func TestCollectWinPEDriversSelected(t *testing.T) {
	dir := t.TempDir()
	infA := testINFIntel
	filesA := sampleDriverFiles(infA)
	writeDriverPkg(t, dir, "pkg-a", filesA)
	// 第二个包：文件名全部改名，避免触发「重名整包跳过」。
	filesB := map[string][]byte{
		"zzz.inf":  []byte(testINFIntel),
		"zzz.sys":  bytes.Repeat([]byte{3}, 2048),
		"zzz.cat":  []byte("cat"),
		"zzz.dind": []byte("d"),
	}
	writeDriverPkg(t, dir, "pkg-b", filesB)

	// 全量（nil）：两个包都在。
	all, err := collectWinPEDriversSelected(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(all.INFs) != 2 {
		t.Fatalf("全量应注入 2 个 INF，实得 %v", all.INFs)
	}

	// 只勾 pkg-a：只剩它的 INF，且不含 zzz.*。
	one, err := collectWinPEDriversSelected(dir, []string{"pkg-a"})
	if err != nil {
		t.Fatal(err)
	}
	if len(one.INFs) != 1 || one.INFs[0] != "i40eb68.inf" {
		t.Fatalf("按勾选只应收 pkg-a，实得 %v", one.INFs)
	}
	for _, f := range one.Files {
		if strings.HasPrefix(strings.ToLower(f.Name), "zzz") {
			t.Fatalf("未勾选的包文件混入注入集合：%s", f.Name)
		}
	}
	if len(one.Unknown) != 0 {
		t.Fatalf("勾选的包都存在，不应有 Unknown：%v", one.Unknown)
	}

	// 勾了不存在的包：只记 Unknown，不报错、不注入。
	miss, err := collectWinPEDriversSelected(dir, []string{"nope", "pkg-b"})
	if err != nil {
		t.Fatalf("缺包只告警，不该返回错误：%v", err)
	}
	if len(miss.Unknown) != 1 || miss.Unknown[0] != "nope" {
		t.Fatalf("Unknown 应为 [nope]，实得 %v", miss.Unknown)
	}
	if len(miss.INFs) != 1 {
		t.Fatalf("仍应注入 pkg-b，实得 %v", miss.INFs)
	}
}

func TestWinDriverInjectSummary(t *testing.T) {
	s, assetDir := newDriverTestService(t)
	writeDriverPkg(t, assetDir, "intel-i40e-x722", sampleDriverFiles(testINFIntel))
	line, err := s.winDriverInjectSummary(17763, "Windows Server 2019 SERVERSTANDARDCORE", nil)
	if err != nil {
		t.Fatalf("生成注入摘要失败：%v", err)
	}
	if !strings.Contains(line, "2019 (17763)") || !strings.Contains(line, "intel-i40e-x722") ||
		!strings.Contains(line, "精确") {
		t.Fatalf("摘要内容不含目标版本或包判定：%q", line)
	}
	// 只勾一个不存在的包 → 摘要为空（不伪造）。
	if line, _ := s.winDriverInjectSummary(17763, "", []string{"nope"}); line != "" {
		t.Fatalf("未选中任何存在的包时摘要应为空，实得 %q", line)
	}
}

func TestSanitizeDriverPackageName(t *testing.T) {
	cases := map[string]string{
		"Intel I40E (X722) 1.16.202.6": "intel-i40e-x722-1.16.202.6",
		"  ...Intel...  ":              "intel",
		strings.Repeat("a", 80):        strings.Repeat("a", 64),
	}
	for in, want := range cases {
		if got := sanitizeDriverPackageName(in); got != want {
			t.Fatalf("sanitize(%q) = %q，期望 %q", in, got, want)
		}
	}
	if validDriverPackageName(strings.Repeat("a", 65)) {
		t.Fatal("超长包名应判非法")
	}
	if validDriverPackageName(".trash") {
		t.Fatal(".trash 不能作为可操作包名")
	}
}
