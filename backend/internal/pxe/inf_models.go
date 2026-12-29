package pxe

// inf_models.go —— INF 的 [Manufacturer]/[Models] 段解析与「对该目标系统是否适用」判定。
//
// 口径（第 2/5 项，与用户确认）：
//   - 判定只有四态：精确(✓) / 泛段(△) / 不适用(✗) / 未判定(灰)；
//   - 「泛段」指 INF 只声明了架构、不写版本约束的段（如 NTamd64），驱动能被 SetupAPI 选中，
//     但厂商没对具体版本作承诺；
//   - 目标 build 未知（介质检测失败）时一律「未判定」，绝不把未知当成不适用；
//   - 一个 INF 可含多个 Models 段，对外只给一个结论，段级明细放在 Matches 里供页面展开；
//   - 纯函数：不读盘、不写盘、不依赖服务实例。

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
	"unicode/utf16"
)

// 判定四态。页面按此渲染 ✓ / △ / ✗ / 灰。
const (
	INFTierPrecise       = "precise"        // ✓ 版本与架构都匹配
	INFTierBroad         = "broad"          // △ 只有架构段（NTamd64），无版本约束
	INFTierNotApplicable = "not-applicable" // ✗ 有 Models 段但版本/架构都不匹配
	INFTierUndetermined  = "undetermined"   // 灰 build 未检出或 INF 无可用段
)

// INFModel 是 Models 段里的一行：显示名 + 安装节 + 一到多个硬件 ID。
type INFModel struct {
	Description    string
	InstallSection string
	HardwareIDs    []string
}

// INFDecoration 是 [Manufacturer] 里声明的「装饰名」，如 NTamd64.10.0。
//
// 微软规范字段序为 Arch/Major/Minor/ProductType/SuiteMask/Build，但厂商常把 build 直接写在
// 第 3 位（NTamd64.10.0.17763），因此第 3 位按「≤3 视为产品类型、>3 视为 build」处理。
type INFDecoration struct {
	Raw         string
	Arch        string // amd64 / x86 / arm64；空表示没写架构（非法写法，按宽泛处理）
	Major       int
	Minor       int
	ProductType int // 1=工作站版 3=服务器版；0=未指定
	Build       int // 精确 build；0=未指定
	HasVersion  bool

	// 范围段（A...B）：下界/上界各自是一个完整装饰，build=0 表示该级不限。
	IsRange bool
	LoMajor int
	LoMinor int
	LoBuild int
	HiMajor int
	HiMinor int
	HiBuild int
}

// INFModelsSection 是一个 Models 段及其装饰。
// Declared 表示该段名是否被 [Manufacturer] 显式声明（未声明但形似 NT<arch> 的段会被收下并告警）。
type INFModelsSection struct {
	Name       string
	BaseName   string
	Decoration INFDecoration
	Models     []INFModel
	Declared   bool
}

// INFInfo 是一个 INF 的解析结果（只含判定需要的部分，不做完整 INF 语义）。
type INFInfo struct {
	SignatureOK     bool
	Class           string
	Provider        string
	CatalogFile     string
	ModelSections   []INFModelsSection
	HardwareIDCount int
	Warnings        []string
}

// INFTarget 是判定用的目标描述。
type INFTarget struct {
	Arch   string // amd64 / x86 / arm64
	Build  int    // 0 = 未检出
	Server *bool  // nil = 未知（介质展示名没给出版本类型）
}

// INFMatch 是单个段的判定明细。
type INFMatch struct {
	Section string
	Tier    string
	Reason  string
	Models  int
}

// INFApplicability 是一个 INF 对某目标的总结论。
type INFApplicability struct {
	Tier     string
	Section  string
	Detail   string
	Matches  []INFMatch
	Warnings []string
}

// ParseINF 解析 INF 文本（自动处理 UTF-16 BOM 与无 BOM 的 UTF-16）。
func ParseINF(data []byte) INFInfo {
	return parseINFText(decodeINFText(data))
}

// decodeINFText 在 decodeWIMText 之上补一层「无 BOM 的 UTF-16」识别：
// 不少厂商（含 Intel）的 .inf 直接是 UTF-16LE 而不带 BOM，按 UTF-8 读会得到满屏 NUL。
func decodeINFText(b []byte) string {
	s := decodeWIMText(b)
	if !strings.Contains(s, "\x00") || len(b) < 4 || len(b)%2 != 0 {
		return s
	}
	even, odd := 0, 0
	for i := 0; i < len(b); i += 2 {
		if b[i] == 0 {
			even++
		}
		if b[i+1] == 0 {
			odd++
		}
	}
	switch {
	case odd > even:
		return string(utf16.Decode(utf16LEUnits(b)))
	case even > odd:
		return string(utf16.Decode(utf16BEUnits(b)))
	}
	return s
}

// decorationSuffix 从段名里取装饰部分：找第一个 ".NT" 之后的内容。
// 例："Intel.NTamd64.10.0" → "NTamd64.10.0"；"Vendor.NTamd64.6.1...NTamd64.10.0" → 同样取到 "NT…"。
func decorationSuffix(sectionName string) string {
	lower := strings.ToLower(sectionName)
	for from := 0; ; {
		i := strings.Index(lower[from:], ".nt")
		if i < 0 {
			return ""
		}
		at := from + i + 1
		// ".NT" 后面必须是架构名，避免误把 "NT" 开头的普通单词当装饰。
		rest := strings.ToUpper(lower[at:])
		for _, arch := range []string{"NTAMD64", "NTX86", "NTARM64"} {
			if strings.HasPrefix(rest, arch) {
				return sectionName[at:]
			}
		}
		from = at
	}
}

func parseINFText(text string) INFInfo {
	info := INFInfo{}
	sections := splitINFSections(text)
	if len(sections) == 0 {
		info.Warnings = append(info.Warnings, "INF 无可识别段落")
		return info
	}

	byName := make(map[string][]string, len(sections))
	for _, s := range sections {
		byName[strings.ToLower(s.Name)] = s.Lines
	}

	if v, ok := byName["version"]; ok {
		kv := infKeyValues(v)
		info.SignatureOK = strings.EqualFold(strings.Trim(kv["signature"], `"'`), "$windows nt$")
		info.Class = kv["class"]
		info.Provider = kv["provider"]
		info.CatalogFile = kv["catalogfile"]
	}

	var mfr []mfrEntry
	if lines, ok := byName["manufacturer"]; ok {
		mfr = parseINFManufacturer(lines)
	}
	if len(mfr) == 0 {
		info.Warnings = append(info.Warnings, "INF 缺少可解析的 [Manufacturer] 段，改用段名启发式识别")
		mfr = heuristicManufacturerEntries(sections)
	}

	declared := map[string]bool{}
	for _, e := range mfr {
		names := []string{e.Base}
		for _, d := range e.Decorations {
			names = append(names, e.Base+"."+d.Raw)
		}
		for _, name := range names {
			lower := strings.ToLower(name)
			declared[lower] = true
			lines, ok := byName[lower]
			if !ok {
				continue
			}
			sec := INFModelsSection{Name: name, BaseName: e.Base, Declared: true}
			if decoRaw, ok := decorationFor(name, e.Base, e.Decorations); ok {
				if d, parsed := parseINFDecoration(decoRaw); parsed {
					sec.Decoration = d
				} else {
					info.Warnings = append(info.Warnings, "无法解析装饰名："+decoRaw+"（段 "+name+"）")
				}
			}
			sec.Models = parseINFModels(lines)
			info.HardwareIDCount += countHardwareIDs(sec.Models)
			// 空段（如 [Intel] 只是个占位）不参与判定，但保留段名便于页面解释。
			info.ModelSections = append(info.ModelSections, sec)
		}
	}

	// 未声明但形似 Models 的段（有些 INF 把段名写错/多空格）：收下并告警，不静默丢弃。
	for _, s := range sections {
		lower := strings.ToLower(s.Name)
		if declared[lower] || isKnownNonModelSection(lower) {
			continue
		}
		d, ok := parseINFDecoration(decorationSuffix(s.Name))
		if !ok || !d.HasVersion {
			continue
		}
		sec := INFModelsSection{Name: s.Name, Decoration: d, Models: parseINFModels(s.Lines)}
		info.HardwareIDCount += countHardwareIDs(sec.Models)
		info.ModelSections = append(info.ModelSections, sec)
		info.Warnings = append(info.Warnings, "段 "+s.Name+" 未被 [Manufacturer] 声明，已按装饰名单独判定")
	}

	return info
}

// EvalINFApplicability 给出「这个 INF 对这版目标系统是否适用」的单一结论。
// 优先级：只要有一个段精确匹配就 ✓；否则有泛段就 △；全部段都不匹配才 ✗；信息不足则灰。
func EvalINFApplicability(info INFInfo, target INFTarget) INFApplicability {
	app := INFApplicability{Tier: INFTierUndetermined, Warnings: info.Warnings}

	if target.Build <= 0 {
		app.Detail = "目标系统版本未检出，无法判定适用性"
		return app
	}
	if len(info.ModelSections) == 0 {
		app.Detail = "INF 未声明 [Manufacturer]/[Models] 段"
		return app
	}
	if target.Arch == "" {
		app.Detail = "目标架构未知，无法判定适用性"
		return app
	}

	withModels := 0
	for _, sec := range info.ModelSections {
		if len(sec.Models) == 0 {
			continue
		}
		withModels++
		tier, reason := sec.Decoration.matchTarget(target)
		app.Matches = append(app.Matches, INFMatch{Section: sec.Name, Tier: tier, Reason: reason, Models: len(sec.Models)})
		switch tier {
		case INFTierPrecise:
			if app.Tier != INFTierPrecise {
				app.Tier = INFTierPrecise
				app.Section = sec.Name
				app.Detail = sec.Name + "：版本与架构均匹配（" + reason + "）"
			}
		case INFTierBroad:
			if app.Tier == INFTierUndetermined {
				app.Tier = INFTierBroad
				app.Section = sec.Name
				app.Detail = sec.Name + "：" + reason
			}
		}
	}

	if withModels == 0 {
		app.Tier = INFTierUndetermined
		app.Detail = "INF 的 Models 段里没有任何硬件 ID 行"
		return app
	}
	if app.Tier == INFTierUndetermined {
		app.Tier = INFTierNotApplicable
		app.Detail = fmt.Sprintf("所有 Models 段都不匹配目标 %s（build %d）", target.Arch, target.Build)
	}
	return app
}

// NewINFTarget 归一化目标描述。arch 为空时按 x64 处理——本产品的驱动目录与 WinPE
// 本身就是 drivers/win/x64 契约，不接受 32 位目标。
func NewINFTarget(build int, archRaw, displayName string) INFTarget {
	arch := winArchOf(archRaw)
	if arch == "" {
		arch = "amd64"
	}
	return INFTarget{Arch: arch, Build: build, Server: inferServerFromDisplay(displayName)}
}

// BuildLabelForINF 只用于文案：把 build 写成 10.0.17763 这种，未检出返回空串。
func BuildLabelForINF(build int) string {
	if build <= 0 {
		return ""
	}
	maj, min := osMajorMinorOfBuild(build)
	return fmt.Sprintf("%d.%d.%d", maj, min, build)
}

// winArchOf 把 WIM <ARCH> 数字码或常见写法归一化成 amd64/x86/arm64。
func winArchOf(raw string) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	switch s {
	case "amd64", "x64", "x86_64", "64", "9":
		return "amd64"
	case "x86", "i386", "i686", "32", "0", "1":
		return "x86"
	case "arm64", "aarch64", "12":
		return "arm64"
	}
	return s
}

// osMajorMinorOfBuild 给出 build 对应的主/次版本号（INF 装饰名里写的就是这一级）。
func osMajorMinorOfBuild(build int) (int, int) {
	switch {
	case build <= 0:
		return 0, 0
	case build >= 10240:
		return 10, 0
	case build >= 9600:
		return 6, 3
	case build >= 9200:
		return 6, 2
	case build >= 7600:
		return 6, 1
	case build >= 6000:
		return 6, 0
	case build >= 3790:
		return 5, 2
	default:
		return 0, 0
	}
}

// inferServerFromDisplay 从介质展示名猜版本类型（Server 版 vs 客户端版）。
// 猜不出返回 nil：产品类型只在两侧都明确时才参与判定，拿不准就不拿来卡人。
func inferServerFromDisplay(display string) *bool {
	n := strings.ToLower(display)
	yes, no := true, false
	switch {
	case strings.Contains(n, "server"):
		return &yes
	case strings.Contains(n, "windows 10"), strings.Contains(n, "windows 11"), strings.Contains(n, "client"):
		return &no
	}
	return nil
}

// ---------- 内部实现 ----------

type infSection struct {
	Name  string
	Lines []string
}

type mfrEntry struct {
	Base        string
	Decorations []INFDecoration
}

// splitINFSections 做最小限度的 INI 切分：识别 [段]、去注释、处理行尾反斜杠续行。
// 不做宏展开（%Intel% 这类字符串值不参与判定，也不需要展开）。
func splitINFSections(text string) []infSection {
	var out []infSection
	var cur *infSection
	cont := ""
	flush := func() {
		if cur != nil {
			out = append(out, *cur)
		}
	}
	for _, raw := range strings.Split(text, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if cont != "" {
			line = cont + " " + line
			cont = ""
		}
		if i := strings.Index(line, ";"); i >= 0 {
			line = strings.TrimSpace(line[:i])
		}
		if line == "" {
			continue
		}
		if strings.HasPrefix(line, "[") {
			end := strings.Index(line, "]")
			if end <= 1 {
				continue
			}
			flush()
			cur = &infSection{Name: strings.TrimSpace(line[1:end])}
			continue
		}
		if strings.HasSuffix(line, "\\") {
			cont = strings.TrimSpace(strings.TrimSuffix(line, "\\"))
			continue
		}
		if cur != nil {
			cur.Lines = append(cur.Lines, line)
		}
	}
	flush()
	return out
}

func infKeyValues(lines []string) map[string]string {
	m := map[string]string{}
	for _, line := range lines {
		i := strings.Index(line, "=")
		if i <= 0 {
			continue
		}
		k := strings.ToLower(strings.TrimSpace(line[:i]))
		if k != "" {
			m[k] = strings.TrimSpace(line[i+1:])
		}
	}
	return m
}

// parseINFManufacturer 解析 `%Vendor% = Base, NTamd64.10.0, NTamd64.10.0.1` 这类行。
func parseINFManufacturer(lines []string) []mfrEntry {
	var out []mfrEntry
	for _, line := range lines {
		i := strings.Index(line, "=")
		if i <= 0 {
			continue
		}
		parts := strings.Split(line[i+1:], ",")
		if len(parts) == 0 {
			continue
		}
		base := strings.TrimSpace(parts[0])
		if base == "" {
			continue
		}
		e := mfrEntry{Base: base}
		for _, p := range parts[1:] {
			raw := strings.TrimSpace(p)
			if raw == "" {
				continue
			}
			if d, ok := parseINFDecoration(raw); ok {
				e.Decorations = append(e.Decorations, d)
			}
		}
		out = append(out, e)
	}
	return out
}

// parseINFDecoration 解析装饰名，如 NTamd64 / NTamd64.10.0 / NTamd64.6.1...NTamd64.10.0。
func parseINFDecoration(raw string) (INFDecoration, bool) {
	d := INFDecoration{Raw: raw}
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return d, false
	}
	if strings.Contains(raw, "...") {
		parts := strings.SplitN(raw, "...", 2)
		lo, okLo := parseINFDecoration(parts[0])
		hi, okHi := parseINFDecoration(parts[1])
		if !okLo || !okHi || !lo.HasVersion || !hi.HasVersion {
			return d, false
		}
		d.Arch = lo.Arch
		if d.Arch == "" {
			d.Arch = hi.Arch
		}
		d.IsRange = true
		d.LoMajor, d.LoMinor, d.LoBuild = lo.Major, lo.Minor, lo.Build
		d.HiMajor, d.HiMinor, d.HiBuild = hi.Major, hi.Minor, hi.Build
		d.HasVersion = true
		return d, true
	}

	toks := strings.Split(raw, ".")
	head := strings.ToUpper(strings.TrimSpace(toks[0]))
	if !strings.HasPrefix(head, "NT") {
		return d, false
	}
	d.Arch = winArchOf(head[2:])
	if len(toks) == 1 {
		return d, true
	}
	d.HasVersion = true
	for idx, tok := range toks[1:] {
		n, err := strconv.Atoi(strings.TrimSpace(tok))
		if err != nil || n < 0 {
			return d, false
		}
		switch idx {
		case 0:
			d.Major = n
		case 1:
			d.Minor = n
		case 2:
			// 规范第 3 位是产品类型，但厂商常直接写 build。
			if n > 0 && n <= 3 {
				d.ProductType = n
			} else {
				d.Build = n
			}
		case 3:
			// SuiteMask 位图，本判定不评估。
		case 4:
			d.Build = n
		}
	}
	return d, true
}

// decorationFor 找出段名对应的装饰原始串（段名 = Base + "." + 装饰）。
func decorationFor(sectionName, base string, decos []INFDecoration) (string, bool) {
	prefix := base + "."
	if len(sectionName) <= len(prefix) || !strings.EqualFold(sectionName[:len(prefix)], prefix) {
		return "", false
	}
	suffix := sectionName[len(prefix):]
	for _, d := range decos {
		if strings.EqualFold(d.Raw, suffix) {
			return d.Raw, true
		}
	}
	// 段名与声明不完全一致时仍按段名后缀解析，不因大小写/空白差异丢掉判定。
	return suffix, true
}

// countHardwareIDs 统计硬件 ID 条数（一行可含多个 ID，页面展示按条数）。
func countHardwareIDs(models []INFModel) int {
	n := 0
	for _, m := range models {
		n += len(m.HardwareIDs)
	}
	return n
}

func parseINFModels(lines []string) []INFModel {
	var out []INFModel
	for _, line := range lines {
		i := strings.Index(line, "=")
		if i <= 0 {
			continue
		}
		desc := strings.TrimSpace(line[:i])
		if desc == "" {
			continue
		}
		parts := strings.Split(line[i+1:], ",")
		if len(parts) < 2 {
			continue
		}
		m := INFModel{Description: desc, InstallSection: strings.TrimSpace(parts[0])}
		for _, h := range parts[1:] {
			h = strings.TrimSpace(h)
			if h != "" {
				m.HardwareIDs = append(m.HardwareIDs, h)
			}
		}
		if m.InstallSection == "" || len(m.HardwareIDs) == 0 {
			continue
		}
		out = append(out, m)
	}
	return out
}

// heuristicManufacturerEntries 在缺 [Manufacturer] 时，按「段名里带 NT<arch>」识别 Models 段。
func heuristicManufacturerEntries(sections []infSection) []mfrEntry {
	var out []mfrEntry
	for _, s := range sections {
		dot := strings.LastIndex(s.Name, ".")
		if dot <= 0 || dot == len(s.Name)-1 {
			continue
		}
		d, ok := parseINFDecoration(s.Name[dot+1:])
		if !ok || !d.HasVersion {
			continue
		}
		base := s.Name[:dot]
		found := false
		for i := range out {
			if strings.EqualFold(out[i].Base, base) {
				out[i].Decorations = append(out[i].Decorations, d)
				found = true
				break
			}
		}
		if !found {
			out = append(out, mfrEntry{Base: base, Decorations: []INFDecoration{d}})
		}
	}
	return out
}

// isKnownNonModelSection 排掉明显的非 Models 段，避免启发式把它们当成硬件表。
func isKnownNonModelSection(lower string) bool {
	if strings.HasPrefix(lower, "strings") || strings.HasPrefix(lower, "sourceDisks") {
		return true
	}
	if strings.HasPrefix(lower, "version") || strings.HasPrefix(lower, "manufacturer") {
		return true
	}
	if strings.HasSuffix(lower, ".services") || strings.HasSuffix(lower, ".hw") ||
		strings.HasSuffix(lower, ".interfaces") || strings.HasSuffix(lower, ".coinstallers") {
		return true
	}
	return false
}

// matchTarget 是单个段的判定：返回空 tier 表示不匹配，reason 里写清为什么。
func (d INFDecoration) matchTarget(t INFTarget) (string, string) {
	if d.Arch != "" && t.Arch != "" && !strings.EqualFold(d.Arch, t.Arch) {
		return "", "架构不符（INF 段为 " + d.Arch + "，目标为 " + t.Arch + "）"
	}
	if !d.HasVersion {
		return INFTierBroad, "只声明了架构、没写版本约束，属泛段"
	}
	maj, min := osMajorMinorOfBuild(t.Build)
	if d.IsRange {
		lo := [3]int{d.LoMajor, d.LoMinor, d.LoBuild}
		hi := [3]int{d.HiMajor, d.HiMinor, d.HiBuild}
		if lo[2] == 0 {
			lo[2] = 0
		}
		if hi[2] == 0 {
			hi[2] = 1 << 30 // 上界没写 build 时表示该主/次版本内任意 build
		}
		cur := [3]int{maj, min, t.Build}
		if cmpVersion(cur, lo) < 0 {
			return "", fmt.Sprintf("版本低于范围下界（目标 %s）", BuildLabelForINF(t.Build))
		}
		if cmpVersion(cur, hi) > 0 {
			return "", fmt.Sprintf("版本高于范围上界（目标 %s）", BuildLabelForINF(t.Build))
		}
		return INFTierPrecise, "落在 INF 声明的版本范围内"
	}
	// Windows 的段选择规则是「取不高于目标版本的最高段」（[Manufacturer] 装饰 +
	// [Models] 段），所以段版本 <= 目标版本都能被系统采用，只有段版本严格高于
	// 目标才不适用。旧实现要求主/次版本全等，会把 vmxnet3.inf 的
	// [vmxnet3.NTamd64.6.2] 对 Server 2019（10.0.17763）误判成「✗ 不适用」，
	// 而系统实际就选这个段（2026-12-04 B4 整机实测）。
	seg := [3]int{d.Major, d.Minor, d.Build}
	cur := [3]int{maj, min, t.Build}
	if cmpVersion(seg, cur) > 0 {
		return "", fmt.Sprintf("版本高于目标（段 %d.%d.%d，目标 %d.%d.%d）", d.Major, d.Minor, d.Build, maj, min, t.Build)
	}
	if d.ProductType > 0 && t.Server != nil {
		wantServer := d.ProductType == 3
		if wantServer != *t.Server {
			kind := "工作站版"
			if wantServer {
				kind = "服务器版"
			}
			return "", "产品类型不符（段仅针对" + kind + "）"
		}
	}
	// 段主/次版本与目标相同（且没写更细的 build 约束）——按原口径叫「精确」。
	if d.Major == maj && (d.Minor == 0 || d.Minor == min) && (d.Build == 0 || d.Build == t.Build) {
		return INFTierPrecise, "版本与架构均匹配"
	}
	return INFTierPrecise, fmt.Sprintf("按 Windows 段选择规则向下兼容（段 %d.%d.%d ≤ 目标 %d.%d.%d）",
		d.Major, d.Minor, d.Build, maj, min, t.Build)
}

// cmpVersion 按 (主, 次, build) 三元组比较，返回 -1/0/1。
func cmpVersion(a, b [3]int) int {
	for i := 0; i < 3; i++ {
		if a[i] < b[i] {
			return -1
		}
		if a[i] > b[i] {
			return 1
		}
	}
	return 0
}

// SectionSummaries 只用于页面/日志展示：把各段结论压成一行行文本（已排序，确定性输出）。
func (a INFApplicability) SectionSummaries() []string {
	out := make([]string, 0, len(a.Matches))
	for _, m := range a.Matches {
		label := "✗"
		switch m.Tier {
		case INFTierPrecise:
			label = "✓"
		case INFTierBroad:
			label = "△"
		}
		out = append(out, fmt.Sprintf("%s %s（%d 条硬件 ID）：%s", label, m.Section, m.Models, m.Reason))
	}
	sort.Strings(out)
	return out
}
