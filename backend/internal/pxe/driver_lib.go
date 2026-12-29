package pxe

// driver_lib.go —— Windows 驱动库（第 3/5 项）：扫描 / 结构校验 / 上传落地 / 整包软删 / 重新校验。
//
// 口径（与用户逐条确认）：
//   - 驱动包落地目录固定为 <assetDir>/drivers/win/x64/<包>/，网卡与存储驱动同库；
//   - 「可用」第一层是结构完整性：必须有 .inf、必须有 .sys、INF 声明的源文件要齐；
//     这层不猜，缺什么就在页面上逐条列出；
//   - 第二层是 INF 段与目标 build 的适用性（inf_models.go），随介质变化，
//     因此扫描时接收目标描述；判不出（目标未检出）时给「未判定」，绝不冒充「不适用」；
//   - 删除只能整包、且软删（挪到 .trash），绝不逐文件删（会破坏 [SourceDisksFiles]）；
//   - 有非终态任务、且该包文件已出现在 boot/oobdrv/ 时拒绝删除（活跃引用拦截）；
//   - 「重新校验」只读重算并刷新校验时间，绝不改 boot/oobdrv/、不改包内容。

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

const (
	// driverLibTrashDir 是软删落点（相对驱动库根）：不参与扫描，也不参与注入。
	driverLibTrashDir = ".trash"
	// driverVerifyIndexFile 记录「上次校验时间」，随包删除/重新校验维护。
	driverVerifyIndexFile = ".verify.json"
	// driverUploadMaxBytes 是单包解包后总字节上限，与 WinPE 注入上限同源：
	// 超过就塞不进 RAM 盘，收下也没意义。
	driverUploadMaxBytes = winPEDriverMaxTotalBytes
	// driverArchiveMaxEntries 防御压缩炸弹：条目数上限。
	driverArchiveMaxEntries = 2000
)

// 驱动库错误：经 web 层 AsCode 归一为固定 T-xx Toast（零插值、不回显路径/文件名）。
var (
	ErrDriverNotFound = errors.New("pxe: driver package not found")
	ErrDriverExists   = errors.New("pxe: driver package exists")
	ErrDriverInUse    = errors.New("pxe: driver package in use")
	ErrDriverName     = errors.New("pxe: driver package name invalid")
	ErrDriverArchive  = errors.New("pxe: driver archive unsupported or broken")
	ErrDriverNoINF    = errors.New("pxe: driver package has no inf")
	ErrDriverNoSYS    = errors.New("pxe: driver package has no sys")
	ErrDriverTooLarge = errors.New("pxe: driver package too large")
)

// DriverPackage 是驱动库列表的一行（页面直接消费；无绝对路径、无凭据）。
type DriverPackage struct {
	Name            string   // 包目录名
	Files           int      // 收录文件数（含 INF 声明的非白名单扩展名文件）
	Bytes           int64    // 总字节
	SizeText        string   // 如 "1.7 MB"
	INFNames        []string // 包内 .inf（基名）
	HardwareIDCount int      // 全部 INF 的硬件 ID 条数
	Sections        []string // 有硬件 ID 的段名清单（如 Intel.NTamd64.10.0）
	Problems        []string // 结构完整性问题（阻断注入）
	Warnings        []string // 非阻断提示
	Valid           bool     // Problems 为空且文件齐全
	VerifiedAt      string   // 上次校验时间（RFC3339；空=未校验）

	// 适用性：按「全部已导入 Windows 介质」逐份判定，Media 是每份结论。
	TargetLabel  string // 单目标兼容字段（仅当只给一份介质时填）；空=未检出
	TargetBuild  int
	Tier         string   // precise / broad / not-applicable / undetermined（取全部介质里最好的结论）
	TierText     string   // ✓ 精确 / △ 泛段 / ✗ 不适用 / 灰 未判定
	TierClass    string   // ok / warn / bad / muted
	TierDetail   string   // 结论说明
	MatchSummary []string // 每个 INF 段的结论（✓/△/✗ + 原因）

	Media       []MediaMatch // 已导入的每一份 Windows 介质的结论（按 build 升序）
	MediaLabels []string     // 适配的介质标签（带 ✓ / △ 前缀），如 "✓ 2019 (10.0.17763)"
	MediaText   string       // 页面副行：适配版本清单；无适配介质时给原因
	MediaFull   string       // 全部介质逐份结论（鼠标悬停看完整）
}

// INFMediaTarget 是一份已导入 Windows 介质的判定目标。
type INFMediaTarget struct {
	Build   int
	Display string
	Label   string // 如 "2019 (10.0.17763)"；空时按 build 现算
}

// MediaMatch 是驱动包对某一份介质的结论。
type MediaMatch struct {
	Label     string
	Tier      string
	TierText  string
	TierClass string
	Detail    string
}

// DriverPackages 扫描驱动库并按给定（单份）目标给出适用性结论（只读）。
// build<=0 表示目标未检出：结构校验照做，适用性一律「未判定」。
func (s *Service) DriverPackages(build int, arch, display string) ([]DriverPackage, error) {
	var targets []INFTarget
	if build > 0 {
		targets = append(targets, NewINFTarget(build, arch, display))
	}
	return s.driverPackagesForTargets(targets)
}

// DriverPackagesForMedia 按「全部已导入 Windows 介质」逐份判定适用性（页面主口径）。
// 空目标 = 没有可检出 build 的 Windows 介质，整片显示「未判定」。
func (s *Service) DriverPackagesForMedia(targets []INFMediaTarget) ([]DriverPackage, error) {
	return s.driverPackagesForTargets(mediaTargetsToINF(targets))
}

func (s *Service) driverPackagesForTargets(targets []INFTarget) ([]DriverPackage, error) {
	root, err := s.driverLibRoot()
	if err != nil {
		return nil, err
	}
	idx := readDriverVerifyIndex(root)
	out, err := scanDriverPackages(root, targets)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].VerifiedAt = idx[out[i].Name]
	}
	return out, nil
}

// mediaTargetsToINF 把页面传来的介质描述转成 INF 判定目标（去重 build、按 build 升序）。
func mediaTargetsToINF(targets []INFMediaTarget) []INFTarget {
	seen := map[int]bool{}
	out := make([]INFTarget, 0, len(targets))
	for _, t := range targets {
		if t.Build <= 0 || seen[t.Build] {
			continue
		}
		seen[t.Build] = true
		out = append(out, NewINFTarget(t.Build, "", t.Display))
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Build < out[j].Build })
	return out
}

// winDriverInjectSummary 生成一行「驱动注入摘要」：按包列出对本次目标 build 的判定，
// 只用于告知（���入行为仍是全量交给 PnP 匹配），失败时静默不阻断备料。
func (s *Service) winDriverInjectSummary(build int, display string, only []string) (string, error) {
	pkgs, err := s.DriverPackages(build, "amd64", display)
	if err != nil {
		return "", err
	}
	onlySet := map[string]bool{}
	for _, n := range only {
		if n = strings.TrimSpace(n); n != "" {
			onlySet[n] = true
		}
	}
	var parts []string
	for _, p := range pkgs {
		if len(onlySet) > 0 && !onlySet[p.Name] {
			continue
		}
		parts = append(parts, p.Name+" "+p.TierText)
	}
	if len(parts) == 0 {
		return "", nil
	}
	target := "未判定（介质未检出 build）"
	if build > 0 {
		target = fmt.Sprintf("%d", build)
		if fam := osVersionName(build); fam != "" {
			target = fam + " (" + target + ")"
		}
	}
	return "驱动注入摘要（目标 " + target + "）：" + strings.Join(parts, "；") + "——判定只影响提示，注入仍全量交给 PnP 按硬件 ID 匹配", nil
}

// ImportDriverPackage 接收 .zip / .cab 包体，落地到驱动库并做结构校验。
// 硬门槛（无 .inf / 无 .sys / 超 64 MB）不留在库里，直接拒绝；缺 INF 声明文件等
// 软问题照收并逐条列出，由注入侧按原口径告警。
func (s *Service) ImportDriverPackage(fileName string, data []byte) (DriverPackage, error) {
	if len(data) == 0 {
		return DriverPackage{}, NewErr(CodeDriverNoFile)
	}
	root, err := s.driverLibRoot()
	if err != nil {
		return DriverPackage{}, NewErr(CodeDriverLibIO)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return DriverPackage{}, NewErr(CodeDriverLibIO)
	}

	s.driverMu.Lock()
	defer s.driverMu.Unlock()

	work, err := os.MkdirTemp("", "oob-drv-")
	if err != nil {
		return DriverPackage{}, NewErr(CodeDriverLibIO)
	}
	defer os.RemoveAll(work)

	unpacked := filepath.Join(work, "unpacked")
	if err := os.MkdirAll(unpacked, 0o755); err != nil {
		return DriverPackage{}, NewErr(CodeDriverLibIO)
	}

	switch strings.ToLower(filepath.Ext(fileName)) {
	case ".zip":
		if err := unzipDriverArchive(data, unpacked); err != nil {
			return DriverPackage{}, mapDriverArchiveErr(err)
		}
	case ".cab":
		if err := unpackDriverCab(data, unpacked, work); err != nil {
			return DriverPackage{}, mapDriverArchiveErr(err)
		}
	default:
		return DriverPackage{}, NewErr(CodeDriverUnpack)
	}

	contentRoot, err := driverContentRoot(unpacked)
	if err != nil {
		return DriverPackage{}, NewErr(CodeDriverNoINF)
	}
	name := driverPackageName(contentRoot, fileName)
	if name == "" {
		return DriverPackage{}, NewErr(CodeDriverName)
	}
	dest := filepath.Join(root, name)
	if _, serr := os.Stat(dest); serr == nil {
		return DriverPackage{}, NewErr(CodeDriverExists)
	}

	// 门槛先于落盘：缺 .sys / 超限的包不留在库里，避免注入前才发现。
	if _, perr := probeDriverPackage(contentRoot, name, nil); perr != nil {
		return DriverPackage{}, perr
	}
	if err := moveDriverDir(contentRoot, dest); err != nil {
		return DriverPackage{}, NewErr(CodeDriverLibIO)
	}

	idx := readDriverVerifyIndex(root)
	idx[name] = nowRFC3339()
	writeDriverVerifyIndex(root, idx)

	row, perr := probeDriverPackage(dest, name, nil)
	if perr != nil {
		return DriverPackage{}, perr
	}
	row.VerifiedAt = idx[name]
	return row, nil
}

// DeleteDriverPackage 整包软删到 .trash（保留现场可人工找回），并做活跃引用拦截。
func (s *Service) DeleteDriverPackage(name string) error {
	name = strings.TrimSpace(name)
	if !validDriverPackageName(name) {
		return NewErr(CodeDriverName)
	}
	root, err := s.driverLibRoot()
	if err != nil {
		return NewErr(CodeDriverLibIO)
	}

	s.driverMu.Lock()
	defer s.driverMu.Unlock()

	dir := filepath.Join(root, name)
	if st, serr := os.Stat(dir); serr != nil || !st.IsDir() {
		return NewErr(CodeDriverNotFound)
	}

	// 活跃引用拦截：有非终态任务，且该包文件已出现在 boot/oobdrv/（上次备料注入过它）。
	if inUse, ierr := s.driverPkgInActiveUse(name); ierr == nil && inUse {
		return NewErr(CodeDriverInUse)
	}

	trash := filepath.Join(root, driverLibTrashDir)
	if err := os.MkdirAll(trash, 0o755); err != nil {
		return NewErr(CodeDriverLibIO)
	}
	target := filepath.Join(trash, name+"-"+time.Now().UTC().Format("20060102T150405Z"))
	if err := moveDriverDir(dir, target); err != nil {
		return NewErr(CodeDriverLibIO)
	}

	idx := readDriverVerifyIndex(root)
	delete(idx, name)
	writeDriverVerifyIndex(root, idx)
	return nil
}

// RevalidateDrivers 只读重算（结构 + 段 + 适用 + 大小），并刷新校验时间。
// name 为空表示全部；不移动/不拷贝/不删除任何文件，绝不触碰 boot/oobdrv/。
func (s *Service) RevalidateDrivers(name string, build int, arch, display string) ([]DriverPackage, error) {
	var targets []INFTarget
	if build > 0 {
		targets = append(targets, NewINFTarget(build, arch, display))
	}
	return s.revalidateDriversForTargets(name, targets)
}

// RevalidateDriversForMedia 按「全部已导入 Windows 介质」重算（页面「校验 / 重新校验全部」走这里）。
func (s *Service) RevalidateDriversForMedia(name string, targets []INFMediaTarget) ([]DriverPackage, error) {
	return s.revalidateDriversForTargets(name, mediaTargetsToINF(targets))
}

func (s *Service) revalidateDriversForTargets(name string, targets []INFTarget) ([]DriverPackage, error) {
	name = strings.TrimSpace(name)
	if name != "" && !validDriverPackageName(name) {
		return nil, NewErr(CodeDriverName)
	}
	root, err := s.driverLibRoot()
	if err != nil {
		return nil, NewErr(CodeDriverLibIO)
	}
	out, err := scanDriverPackages(root, targets)
	if err != nil {
		return nil, NewErr(CodeDriverLibIO)
	}

	s.driverMu.Lock()
	defer s.driverMu.Unlock()
	idx := readDriverVerifyIndex(root)
	stamp := nowRFC3339()
	if name == "" {
		for i := range out {
			idx[out[i].Name] = stamp
		}
	} else {
		found := false
		for i := range out {
			if out[i].Name == name {
				idx[name] = stamp
				found = true
				break
			}
		}
		if !found {
			return nil, NewErr(CodeDriverNotFound)
		}
	}
	writeDriverVerifyIndex(root, idx)
	for i := range out {
		out[i].VerifiedAt = idx[out[i].Name]
	}
	return out, nil
}

// ---------- 扫描与结构校验 ----------

// driverLibRoot 取驱动库根目录绝对路径（<assetDir>/drivers/win/x64）。
func (s *Service) driverLibRoot() (string, error) {
	s.mu.RLock()
	assetDir := s.cfg.AssetDir
	s.mu.RUnlock()
	if strings.TrimSpace(assetDir) == "" {
		return "", NewErr(CodeDriverLibIO)
	}
	return filepath.Join(assetDir, filepath.FromSlash(winPEDriverRelDir)), nil
}

// probeDriverPackage 读取一个包目录，做结构校验并解析全部 INF。
// targets 非空时同时按每份目标算适用性结论；硬门槛（无 INF / 无 SYS / 超限）返回错误。
func probeDriverPackage(dir, name string, targets []INFTarget) (DriverPackage, error) {
	row := DriverPackage{Name: name}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return row, NewErr(CodeDriverLibIO)
	}

	var infNames, allFiles []string
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		allFiles = append(allFiles, e.Name())
		if strings.EqualFold(filepath.Ext(e.Name()), ".inf") {
			infNames = append(infNames, e.Name())
		}
	}
	if len(infNames) == 0 {
		row.Problems = append(row.Problems, "包内没有 .inf，无法作为驱动包")
		return row, NewErr(CodeDriverNoINF)
	}

	// 先算 INF 声明的源文件（可能是不在白名单里的扩展名，如 Intel 的 .din）。
	needNames := map[string]bool{}
	infos := make([]INFInfo, 0, len(infNames))
	for _, inf := range infNames {
		data, rerr := os.ReadFile(filepath.Join(dir, inf))
		if rerr != nil {
			row.Problems = append(row.Problems, inf+"：INF 文件不可读")
			continue
		}
		for _, f := range infSourceFiles(string(data)) {
			needNames[strings.ToLower(f)] = true
		}
		info := ParseINF(data)
		if !info.SignatureOK {
			row.Warnings = append(row.Warnings, inf+"：Signature 不是 $Windows NT$，Windows 可能拒绝加载")
		}
		infos = append(infos, info)
	}

	sort.Strings(infNames)
	row.INFNames = infNames

	have := map[string]bool{}
	hasSys := false
	var bytes int64
	var files int
	for _, f := range allFiles {
		lower := strings.ToLower(f)
		have[lower] = true
		if !winPEDriverExts[strings.ToLower(filepath.Ext(f))] && !needNames[lower] {
			continue
		}
		st, serr := os.Stat(filepath.Join(dir, f))
		if serr != nil || st.IsDir() || st.Size() == 0 {
			continue
		}
		files++
		bytes += st.Size()
		if strings.EqualFold(filepath.Ext(f), ".sys") {
			hasSys = true
		}
	}
	row.Files = files
	row.Bytes = bytes
	row.SizeText = humanBytes(bytes)

	if !hasSys {
		row.Problems = append(row.Problems, "包内没有 .sys：drvload / DISM 无从加载")
		return row, NewErr(CodeDriverNoSYS)
	}
	if bytes > driverUploadMaxBytes {
		row.Problems = append(row.Problems, "包总体积超过注入上限（64 MB）")
		return row, NewErr(CodeDriverTooLarge)
	}

	var missing []string
	for _, f := range sortedKeys(needNames) {
		if !have[f] {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		row.Problems = append(row.Problems, "缺 INF 声明的源文件："+strings.Join(missing, ", "))
	}

	hasCat := false
	var catNames []string
	for _, f := range allFiles {
		if strings.EqualFold(filepath.Ext(f), ".cat") {
			hasCat = true
			catNames = append(catNames, f)
		}
	}
	if !hasCat {
		// 没有签名目录的包，drvload 在 WinPE 里必然报 0xE000022F（第三方 INF 无数字签名信息），
		// DISM 注入同样会被拒。这不是「可能报错」的提示级问题，必须在库页面就阻断。
		row.Problems = append(row.Problems, "包内没有 .cat：缺签名目录，drvload/DISM 注入必然失败（0xE000022F）")
	} else if uncovered, determined := catalogCoverage(dir, catNames, infNames); determined && len(uncovered) > 0 {
		// 有 .cat 不等于签名覆盖本包：cat 成员表按文件哈希索引，缺成员的 INF 仍会报 0xE000022F。
		row.Problems = append(row.Problems, "包内 .cat 未覆盖 "+strings.Join(uncovered, ", ")+
			"（目录成员表里没有该 INF 的哈希），drvload/DISM 注入仍会失败（0xE000022F）")
	}

	for _, info := range infos {
		row.HardwareIDCount += info.HardwareIDCount
		for _, sec := range info.ModelSections {
			if len(sec.Models) > 0 {
				row.Sections = append(row.Sections, sec.Name)
			}
		}
		row.Warnings = append(row.Warnings, info.Warnings...)
	}
	if len(row.Sections) == 0 {
		row.Warnings = append(row.Warnings, "INF 没有声明任何硬件 ID 段，注入后不会匹配任何设备")
	}

	row.Valid = len(row.Problems) == 0
	applyDriverVerdict(&row, infos, targets)
	sortDriverStrings(&row)
	return row, nil
}

// scanDriverPackages 遍历驱动库根，逐包校验并按全部目标算适用性；排序保证确定性。
func scanDriverPackages(root string, targets []INFTarget) ([]DriverPackage, error) {
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil // 没有库目录是常态：页面显示空列表，不是错误
		}
		return nil, err
	}
	out := make([]DriverPackage, 0, len(entries))
	for _, e := range entries {
		if !e.IsDir() || strings.EqualFold(e.Name(), driverLibTrashDir) {
			continue
		}
		pkg := filepath.Join(root, e.Name())
		// 目录里没有任何 .inf 的（比如残留的空壳目录）跳过，不占页面一行。
		if !dirHasINF(pkg) {
			continue
		}
		row, perr := probeDriverPackage(pkg, e.Name(), targets)
		if row.Name == "" {
			continue
			// 读取失败的错误已由 probe 记在 row 上；这里只在连行都建不出来时跳过。
		}
		_ = perr
		out = append(out, row)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// applyDriverVerdict 对「全部已导入介质」逐份求适用性：先按 INF 段取每份介质的结论，
// 再在全部介质里取最好的结论作为整体 Tier；适配的版本逐条列进 MediaLabels。
func applyDriverVerdict(row *DriverPackage, infos []INFInfo, targets []INFTarget) {
	row.Media = nil
	row.MediaLabels = nil
	row.MatchSummary = nil
	row.TargetBuild = 0
	row.TargetLabel = ""

	if len(targets) == 0 {
		row.Tier = INFTierUndetermined
		row.TierDetail = "未导入可检出 build 的 Windows 介质，无法判定适用性"
		row.MediaText = "未导入 Windows 介质"
		row.MediaFull = row.TierDetail
		fillTierDisplay(row)
		return
	}
	if len(targets) == 1 {
		row.TargetBuild = targets[0].Build
		row.TargetLabel = BuildLabel(targets[0].Build)
	}

	bestRank := 0
	var bestDetail string
	allLabels := make([]string, 0, len(targets))
	fullLines := make([]string, 0, len(targets))
	for _, t := range targets {
		label := BuildLabel(t.Build)
		if strings.TrimSpace(label) == "" {
			label = fmt.Sprintf("%d", t.Build)
		}
		allLabels = append(allLabels, label)

		tier := INFTierUndetermined
		detail := "该介质版本未检出"
		for _, info := range infos {
			app := EvalINFApplicability(info, t)
			row.MatchSummary = append(row.MatchSummary, app.SectionSummaries()...)
			if rank := tierRank(app.Tier); rank > tierRank(tier) {
				tier, detail = app.Tier, app.Detail
			}
		}
		m := MediaMatch{Label: label, Tier: tier, Detail: detail}
		fillMediaDisplay(&m)
		row.Media = append(row.Media, m)

		line := label + " " + m.TierText
		if s := shortTierDetail(tier, detail); s != "" {
			line += "（" + s + "）"
		}
		fullLines = append(fullLines, line)

		if tier == INFTierPrecise || tier == INFTierBroad {
			prefix := "✓ "
			if tier == INFTierBroad {
				prefix = "△ "
			}
			row.MediaLabels = append(row.MediaLabels, prefix+label)
		}
		if rank := tierRank(tier); rank > bestRank {
			bestRank = rank
			bestDetail = detail
			row.Tier = tier
		}
	}

	row.MediaFull = strings.Join(fullLines, "；")
	switch {
	case len(row.MediaLabels) > 0:
		row.MediaText = strings.Join(row.MediaLabels, "、")
	case bestRank > 0:
		row.MediaText = "已导入介质均不适用（" + strings.Join(allLabels, "、") + "）"
	default:
		row.MediaText = "已导入介质均无法判定"
	}
	row.TierDetail = bestDetail
	if bestRank == 0 {
		row.Tier = INFTierUndetermined
		row.TierDetail = "已导入的 Windows 介质都没有可用判定依据"
	}
	fillTierDisplay(row)
}

// fillMediaDisplay 把单份介质的 Tier 映射成文案与样式类。
func fillMediaDisplay(m *MediaMatch) {
	switch m.Tier {
	case INFTierPrecise:
		m.TierText, m.TierClass = "✓ 精确", "ok"
	case INFTierBroad:
		m.TierText, m.TierClass = "△ 泛段", "warn"
	case INFTierNotApplicable:
		m.TierText, m.TierClass = "✗ 不适用", "bad"
	default:
		m.TierText, m.TierClass = "灰 未判定", "muted"
	}
}

// shortTierDetail 把「段名：原因（原因）」压成只留原因，用于逐份介质的摘要；
// 与 web 层同名函数的口径一致（web 侧只负责页面展示）。
func shortTierDetail(tier, detail string) string {
	d := strings.TrimSpace(detail)
	if tier != "" {
		if i := strings.Index(d, "："); i >= 0 {
			d = strings.TrimSpace(d[i+len("："):])
		}
		if i := strings.Index(d, "（"); i > 0 {
			d = strings.TrimSpace(d[:i])
		}
	}
	return d
}

func tierRank(tier string) int {
	switch tier {
	case INFTierPrecise:
		return 3
	case INFTierBroad:
		return 2
	case INFTierNotApplicable:
		return 1
	}
	return 0
}

// fillTierDisplay 把 Tier 映射成页面文案与样式类（单一映射点，模板不写判断）。
func fillTierDisplay(row *DriverPackage) {
	switch row.Tier {
	case INFTierPrecise:
		row.TierText, row.TierClass = "✓ 精确", "ok"
	case INFTierBroad:
		row.TierText, row.TierClass = "△ 泛段", "warn"
	case INFTierNotApplicable:
		row.TierText, row.TierClass = "✗ 不适用", "bad"
	default:
		row.TierText, row.TierClass = "灰 未判定", "muted"
	}
}

// ---------- 归档解包 ----------

func unzipDriverArchive(data []byte, dest string) error {
	r, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return ErrDriverArchive
	}
	if len(r.File) > driverArchiveMaxEntries {
		return ErrDriverArchive
	}
	var total int64
	for _, f := range r.File {
		name := f.Name
		if strings.Contains(name, "..") || strings.HasPrefix(name, "/") || strings.Contains(name, `\`) {
			return ErrDriverArchive
		}
		if f.FileInfo().IsDir() || !f.Mode().IsRegular() {
			continue
		}
		dst := filepath.Join(dest, filepath.FromSlash(name))
		if !pathWithin(dest, dst) {
			return ErrDriverArchive
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return ErrDriverArchive
		}
		rc, oerr := f.Open()
		if oerr != nil {
			return ErrDriverArchive
		}
		out, cerr := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if cerr != nil {
			rc.Close()
			return ErrDriverArchive
		}
		n, copyErr := io.Copy(out, io.LimitReader(rc, driverUploadMaxBytes+1))
		out.Close()
		rc.Close()
		if copyErr != nil {
			return ErrDriverArchive
		}
		total += n
		if total > driverUploadMaxBytes {
			return ErrDriverTooLarge
		}
	}
	return nil
}

// unpackDriverCab 调系统 expand.exe 解 cab：参数全部由本进程生成，用户只能决定文件名。
// 非 Windows 平台不猜、不引第三方解包器，直接报「格式不支持」。
func unpackDriverCab(data []byte, dest, work string) error {
	if runtime.GOOS != "windows" {
		return ErrDriverArchive
	}
	exe, lerr := exec.LookPath("expand.exe")
	if lerr != nil {
		return ErrDriverArchive
	}
	src := filepath.Join(work, "pkg.cab")
	if err := os.WriteFile(src, data, 0o600); err != nil {
		return ErrDriverArchive
	}
	cmd := exec.Command(exe, src, "-F:*", dest)
	cmd.Dir = work
	if _, rerr := cmd.CombinedOutput(); rerr != nil {
		return ErrDriverArchive
	}
	return nil
}

// driverContentRoot 在解包结果里找真正含 .inf 的目录（容忍一层外壳 + 厂商子目录）。
func driverContentRoot(unpacked string) (string, error) {
	if dirHasINF(unpacked) {
		return unpacked, nil
	}
	for _, d1 := range subDirs(unpacked) {
		full := filepath.Join(unpacked, d1)
		if dirHasINF(full) {
			return full, nil
		}
		for _, d2 := range subDirs(full) {
			second := filepath.Join(full, d2)
			if dirHasINF(second) {
				return second, nil
			}
		}
	}
	// 更深层级不做无界搜索：超过两层说明包本身不规范，让用户自己整理。
	return "", ErrDriverNoINF
}

func dirHasINF(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), ".inf") {
			return true
		}
	}
	return false
}

func subDirs(dir string) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() {
			out = append(out, e.Name())
		}
	}
	sort.Strings(out)
	return out
}

// driverPackageName 决定落地目录名：优先用包内唯一外壳目录名，否则用上传文件名。
func driverPackageName(contentRoot, uploadName string) string {
	base := filepath.Base(contentRoot)
	if base == "unpacked" || base == "" || base == "." || strings.EqualFold(base, "unpacked") {
		base = strings.TrimSuffix(filepath.Base(uploadName), filepath.Ext(uploadName))
	}
	return sanitizeDriverPackageName(base)
}

// sanitizeDriverPackageName 只留 [a-z0-9._-]，非法字符折叠为 '-'，限长 64。
func sanitizeDriverPackageName(name string) string {
	name = strings.ToLower(strings.TrimSpace(name))
	var b strings.Builder
	prevDash := false
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if !ok {
			if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
			continue
		}
		prevDash = r == '-'
		b.WriteRune(r)
	}
	out := strings.Trim(b.String(), "-._")
	if len(out) > 64 {
		out = out[:64]
	}
	return out
}

// validDriverPackageName 只接受单段目录名（拒绝路径穿越与 .trash）。
func validDriverPackageName(name string) bool {
	if name == "" || len(name) > 64 || strings.EqualFold(name, driverLibTrashDir) {
		return false
	}
	if strings.ContainsAny(name, `/\:`) || name == "." || name == ".." {
		return false
	}
	for _, r := range name {
		ok := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-'
		if !ok {
			return false
		}
	}
	return true
}

func pathWithin(base, target string) bool {
	rel, err := filepath.Rel(base, target)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// moveDriverDir 优先 rename；跨卷（临时目录 vs 资产目录）时退化为复制后删源。
func moveDriverDir(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	if err := copyDriverTree(src, dst); err != nil {
		_ = os.RemoveAll(dst)
		return err
	}
	return os.RemoveAll(src)
}

func copyDriverTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, rerr := filepath.Rel(src, p)
		if rerr != nil {
			return rerr
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		in, oerr := os.Open(p)
		if oerr != nil {
			return oerr
		}
		defer in.Close()
		out, cerr := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if cerr != nil {
			return cerr
		}
		_, cpErr := io.Copy(out, in)
		out.Close()
		return cpErr
	})
}

// driverPkgInActiveUse 判断该包是否被在跑任务引用：
// 有非终态任务，且包内文件已出现在 boot/oobdrv/（即上次备料确实注入过它）。
func (s *Service) driverPkgInActiveUse(name string) (bool, error) {
	s.mu.RLock()
	assetDir := s.cfg.AssetDir
	active := false
	for _, t := range s.tasks {
		if t != nil && !isTerminalStage(t.Stage) {
			active = true
			break
		}
	}
	s.mu.RUnlock()
	if !active {
		return false, nil
	}

	artifactDir := filepath.Join(assetDir, "boot", "oobdrv")
	entries, err := os.ReadDir(artifactDir)
	if err != nil {
		return false, nil // 没有产物目录 = 这次没注入过任何包
	}
	injected := map[string]bool{}
	for _, e := range entries {
		if !e.IsDir() {
			injected[strings.ToLower(e.Name())] = true
		}
	}
	pkgEntries, err := os.ReadDir(filepath.Join(assetDir, filepath.FromSlash(winPEDriverRelDir), name))
	if err != nil {
		return false, err
	}
	for _, e := range pkgEntries {
		if e.IsDir() {
			continue
		}
		if injected[strings.ToLower(e.Name())] {
			return true, nil
		}
	}
	return false, nil
}

// ---------- 校验时间索引（.verify.json，单文件原子写） ----------

func readDriverVerifyIndex(root string) map[string]string {
	out := map[string]string{}
	data, err := os.ReadFile(filepath.Join(root, driverVerifyIndexFile))
	if err != nil {
		return out
	}
	var m map[string]string
	if jerr := json.Unmarshal(data, &m); jerr != nil {
		return out
	}
	for k, v := range m {
		out[k] = v
	}
	return out
}

func writeDriverVerifyIndex(root string, idx map[string]string) {
	data, err := json.Marshal(idx)
	if err != nil {
		return
	}
	tmp := filepath.Join(root, driverVerifyIndexFile+".tmp")
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return
	}
	_ = os.Rename(tmp, filepath.Join(root, driverVerifyIndexFile))
}

func mapDriverArchiveErr(err error) error {
	switch {
	case errors.Is(err, ErrDriverTooLarge):
		return NewErr(CodeDriverTooLarge)
	case errors.Is(err, ErrDriverNoINF):
		return NewErr(CodeDriverNoINF)
	}
	return NewErr(CodeDriverUnpack)
}

func sortDriverStrings(row *DriverPackage) {
	sort.Strings(row.INFNames)
	sort.Strings(row.Sections)
	sort.Strings(row.Problems)
	sort.Strings(row.Warnings)
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// humanBytes 只用于展示。
func humanBytes(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for v := n / unit; v >= unit; v /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %s", float64(n)/float64(div), string("KMGTPE"[exp])+"B")
}
