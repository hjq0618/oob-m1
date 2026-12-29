package pxe

// iso_meta.go —— 介质（ISO）OS 元数据的检测与落库编排。
//
// 口径（本轮与用户确认）：
//   - 系统版本的唯一来源是介质：Windows 用 install.wim 的 XML 元数据（build），
//     Linux 用介质内的 .treeinfo / etc/os-release / .disk/info；方案不再登记 os_version；
//   - 每份介质必须有一个可进菜单/应答的「版本记号」（Version，如 6.10 / V10 / 24.04.5 / 2019），
//     Display 只是人可读展示名，两者分开；
//   - 检测不到版本记号时允许留空，由介质列表的「补版本」入口写明（source=manual）；
//     版本为空即视为「待补版本」，备料阶段 fail-closed，绝不回落默认值；
//   - 检测失败退化到「按 ISO 文件名推测」，页面必须标出 source=filename-guess；
//   - 只读介质与 DB，不写资产目录、不改模板正文（补版本只改 iso_meta 一行）。

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"oob-m1/internal/store"
)

// linuxVersionRe 从 ISO 文件名里抽取版本号片段（如 24.04.5 / 7.9 / V10）。
var linuxVersionRe = regexp.MustCompile(`(?i)\b(v?\d+\.\d+(?:\.\d+)?|v\d+)\b`)

// linuxBareNumberRe 是文件名里没有 x.y 版本时的兜底（如 CentOS-7-x86_64）。
var linuxBareNumberRe = regexp.MustCompile(`\b\d+\b`)

// normalizeVersionToken 把候选版本片段归一成可进菜单/应答的版本记号：
// trim 引号与尾随标点、拒空白、必须通过 ipxeSafe；不合格返回空（交给人工补版本）。
// 形如 "v10" → "V10"，其余大小写保持原样（24.04.5 / 6.10 / 2019）。
func normalizeVersionToken(s string) string {
	s = strings.TrimSpace(s)
	s = strings.Trim(s, `"'`)
	s = strings.TrimRight(s, ".,;")
	if s == "" || strings.ContainsAny(s, " \t\r\n") || !ipxeSafe(s) {
		return ""
	}
	if len(s) > 32 {
		return ""
	}
	if s[0] == 'v' && len(s) > 1 && s[1] >= '0' && s[1] <= '9' {
		s = "V" + s[1:]
	}
	return s
}

// versionTokenFromText 从自由文本（name / PRETTY_NAME / .disk/info 首行）里抽版本记号：
// 先取 x.y / x.y.z / V\d+，没有就取第一个独立数字（UnionTechOS 20 这类）。
func versionTokenFromText(s string) string {
	if tok := normalizeVersionToken(linuxVersionRe.FindString(s)); tok != "" {
		return tok
	}
	return normalizeVersionToken(linuxBareNumberRe.FindString(s))
}

// windowsVersionToken 把 build 号转成菜单用版本记号（2019 / 2022 / 10.0.17763）：
// 只收录已知产品族，未收录 build 用机制化写法，绝不拼假产品名。
func windowsVersionToken(build int) string {
	if build <= 0 {
		return ""
	}
	if fam := osVersionName(build); fam != "" {
		return fam
	}
	return fmt.Sprintf("10.0.%d", build)
}

// isoWinSource 相对资产根的 Windows 介质元数据候选路径（小写比较）。
var isoWinSourceCandidates = []string{
	"sources/install.wim",
	"sources/install.esd",
	"sources/boot.wim",
}

// osVersionName 把 build 号映射成产品族名（仅用于菜单标题与展示文案）。
// 未收录的 build 返回空串：调用方必须整段回退到方案登记值，不得拼出假名字。
func osVersionName(build int) string {
	switch {
	case build == 7600 || build == 7601:
		return "2008R2"
	case build == 9200:
		return "2012"
	case build == 9600:
		return "2012R2"
	case build == 14393:
		return "2016"
	case build == 17763:
		return "2019"
	case build == 20348:
		return "2022"
	case build == 22000 || build == 22621 || build == 22631 || build == 26100:
		return "11"
	case build >= 10240 && build < 22000:
		return "10"
	default:
		return ""
	}
}

// BuildLabel 是页面上永远可见的机制化写法（家族名未知时也不空）。
func BuildLabel(build int) string {
	if build <= 0 {
		return "未判定"
	}
	fam := osVersionName(build)
	if fam == "" {
		return fmt.Sprintf("10.0.%d", build)
	}
	return fmt.Sprintf("%s (10.0.%d)", fam, build)
}

// isoMetaFromAssets 检测某个已导入介质（iso/<sha12>/）的 OS 元数据。
// 检测顺序：Windows 的 install.wim → Linux 的 .treeinfo / etc/os-release / .disk/info
// → 按文件名推测。返回行的 Source 恒为 store 白名单里的值；检测不到时 Build=0、Source 为空。
func isoMetaFromAssets(assetDir, sha12 string) store.ISOMetaRow {
	row := store.ISOMetaRow{Sha12: sha12}
	dir := filepath.Join(assetDir, "iso", sha12)

	for _, rel := range isoWinSourceCandidates {
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if st, err := os.Stat(full); err != nil || st.IsDir() || st.Size() == 0 {
			continue
		}
		meta, err := ReadWimMeta(full)
		if err != nil {
			continue
		}
		row.Build = int64(meta.Build)
		row.Display = meta.DisplayName
		if row.Display == "" {
			row.Display = meta.Name
		}
		row.Version = windowsVersionToken(meta.Build)
		row.Source = store.ISOMetaSourceWIMXML
		row.DetectedAt = nowRFC3339()
		return row
	}

	// Linux 介质：treeinfo / os-release / Ubuntu 的 .disk/info 都是介质内的机器事实，
	// 与 install.wim 同级；只写展示名与来源，不伪造 build（Linux 没有 Windows build 概念）。
	if row, ok := linuxMetaFromAssets(assetDir, sha12, dir); ok {
		return row
	}

	// 退化：按该目录里那份 .iso 的文件名推测（微软官方命名带 2019/2022 这类词，
	// Linux 发行版名里带 7.9 / 24.04 这类版本号）。
	if name := isoFileName(dir); name != "" {
		if build := guessBuildFromISOName(name); build > 0 {
			row.Build = int64(build)
			row.Version = windowsVersionToken(build)
			row.Display = name
			row.Source = store.ISOMetaSourceFilenameGuess
			row.DetectedAt = nowRFC3339()
			return row
		}
		if label, ver := guessLinuxMetaFromISOName(name); label != "" {
			row.Display = label
			row.Version = ver
			row.Source = store.ISOMetaSourceFilenameGuess
			row.DetectedAt = nowRFC3339()
			return row
		}
	}
	return row
}

// linuxMetaFromAssets 依次尝试 .treeinfo、etc/os-release、.disk/info：
// 先在已提取的介质目录里找（导入时 treeinfo 会被提取），找不到再直接读整盘 ISO。
func linuxMetaFromAssets(assetDir, sha12, dir string) (store.ISOMetaRow, bool) {
	row := store.ISOMetaRow{Sha12: sha12}

	try := func(source string, parse func(string) (string, string)) bool {
		for _, cand := range linuxMetaCandidates(source) {
			// 1) 已提取到资产的副本（小文件，优先）
			if data := readSmallFile(filepath.Join(dir, filepath.FromSlash(cand)), 256<<10); len(data) > 0 {
				if label, ver := parse(string(data)); label != "" {
					row.Display = label
					row.Version = ver
					row.Source = source
					row.DetectedAt = nowRFC3339()
					return true
				}
			}
			// 2) 直接从整盘 ISO 里读（Ubuntu 这类没有 treeinfo 的介质）
			if data, ok := readFileFromISO(isoFileNameOrEmpty(dir), cand, 256<<10); ok {
				if label, ver := parse(string(data)); label != "" {
					row.Display = label
					row.Version = ver
					row.Source = source
					row.DetectedAt = nowRFC3339()
					return true
				}
			}
		}
		return false
	}

	if try(store.ISOMetaSourceTreeInfo, parseLinuxTreeInfo) {
		return row, true
	}
	if try(store.ISOMetaSourceOSRelease, parseLinuxOSRelease) {
		return row, true
	}
	if try(store.ISOMetaSourceDiskInfo, parseUbuntuDiskInfo) {
		return row, true
	}
	return store.ISOMetaRow{}, false
}

// linuxMetaCandidates 给出某一类 Linux 元数据在介质内的候选路径。
func linuxMetaCandidates(source string) []string {
	switch source {
	case store.ISOMetaSourceTreeInfo:
		return []string{".treeinfo"}
	case store.ISOMetaSourceOSRelease:
		return []string{"etc/os-release", "usr/lib/os-release"}
	case store.ISOMetaSourceDiskInfo:
		return []string{".disk/info"}
	}
	return nil
}

// readSmallFile 读取介质目录里的候选文件；不存在或超限返回 nil。
func readSmallFile(path string, max int64) []byte {
	st, err := os.Stat(path)
	if err != nil || st.IsDir() || st.Size() <= 0 || st.Size() > max {
		return nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	return b
}

// readFileFromISO 在整盘 ISO 内按路径读取小文件（只读 PVD + 目标区间，不解包整张盘）。
func readFileFromISO(isoPath, inner string, max int64) ([]byte, bool) {
	if isoPath == "" || inner == "" {
		return nil, false
	}
	f, err := os.Open(isoPath)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil || st.Size() <= 0 {
		return nil, false
	}
	vol, err := ParseISO9660(f, st.Size())
	if err != nil {
		return nil, false
	}
	return vol.ReadFileBytes(inner, max)
}

// isoFileNameOrEmpty 取介质目录里的第一份 .iso 全路径；没有就返回空。
func isoFileNameOrEmpty(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".iso") {
			continue
		}
		return filepath.Join(dir, e.Name())
	}
	return ""
}

// parseLinuxTreeInfo 读 [general] 的 family / name / version（productmd 的 treeinfo 口径）。
// 展示名优先 name；family + version 拼不出来时才回退。
// 版本记号优先取 version 字段；没有就从 name 里抽（UnionTechOS 20 这类只在名字里带数字）。
func parseLinuxTreeInfo(text string) (string, string) {
	sec := ""
	kv := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			sec = strings.ToLower(strings.Trim(line, "[]"))
			continue
		}
		if sec != "general" {
			continue
		}
		i := strings.Index(line, "=")
		if i <= 0 {
			continue
		}
		kv[strings.ToLower(strings.TrimSpace(line[:i]))] = strings.TrimSpace(line[i+1:])
	}
	ver := normalizeVersionToken(kv["version"])
	if ver == "" {
		ver = versionTokenFromText(kv["name"])
	}
	return composeLinuxLabel(kv["name"], kv["family"], kv["version"]), ver
}

// parseLinuxOSRelease 读 os-release 的 PRETTY_NAME，缺失时用 NAME + VERSION_ID。
// 版本记号取 VERSION_ID，缺失再从 PRETTY_NAME 抽。
func parseLinuxOSRelease(text string) (string, string) {
	kv := map[string]string{}
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		i := strings.Index(line, "=")
		if i <= 0 {
			continue
		}
		kv[strings.ToUpper(strings.TrimSpace(line[:i]))] = strings.Trim(strings.TrimSpace(line[i+1:]), `"'`)
	}
	if pretty := strings.TrimSpace(kv["PRETTY_NAME"]); pretty != "" {
		ver := normalizeVersionToken(kv["VERSION_ID"])
		if ver == "" {
			ver = versionTokenFromText(pretty)
		}
		return clampLabel(pretty), ver
	}
	label := composeLinuxLabel(kv["NAME"], kv["NAME"], kv["VERSION_ID"])
	return label, normalizeVersionToken(kv["VERSION_ID"])
}

// parseUbuntuDiskInfo 取 Ubuntu 光盘 .disk/info 的第一行（如 "Ubuntu-Server 24.04.5 LTS ..."）。
// 版本记号从整理后的首行里抽（24.04.5）。
func parseUbuntuDiskInfo(text string) (string, string) {
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		// 去掉「 - Release amd64 (20260909)」这类构建后缀，只留发行版与版本；
		// Ubuntu 的 .disk/info 还会带 "Noble Numbat" 代号，一并去掉保持简短。
		if i := strings.Index(line, " - "); i > 0 {
			line = strings.TrimSpace(line[:i])
		}
		if i := strings.Index(line, " \""); i > 0 {
			line = strings.TrimSpace(line[:i])
		}
		line = strings.ReplaceAll(line, "Ubuntu-Server", "Ubuntu")
		return clampLabel(line), versionTokenFromText(line)
	}
	return "", ""
}

// composeLinuxLabel 把 name / family / version 拼成一个稳定展示名：
// name 里已经带了版本就不再重复；family + version 是 treeinfo 没有 name 时的兜底。
func composeLinuxLabel(name, family, version string) string {
	name = strings.TrimSpace(name)
	family = strings.TrimSpace(family)
	version = strings.TrimSpace(version)
	if name == "" {
		name = family
	}
	if name == "" {
		return ""
	}
	if version != "" && !strings.Contains(strings.ToLower(name), strings.ToLower(version)) {
		name += " " + version
	}
	return clampLabel(name)
}

// clampLabel 截断过长的展示名（.disk/info 常有整句描述）。
func clampLabel(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > 96 {
		s = strings.TrimSpace(s[:96])
	}
	return s
}

// guessLinuxMetaFromISOName 按常见 Linux 发行版命名抽取「发行版 + 版本」。
// 只认足够明确的写法；拿不准就返回空，交给页面显示「待补版本」。
func guessLinuxMetaFromISOName(name string) (string, string) {
	n := strings.ToLower(name)
	fam := ""
	switch {
	case strings.Contains(n, "ubuntu"):
		fam = "Ubuntu"
	case strings.Contains(n, "kylin"):
		fam = "Kylin"
	case strings.Contains(n, "uniontech"), strings.Contains(n, "uos"):
		fam = "UnionTechOS"
	case strings.Contains(n, "oracle"):
		fam = "Oracle Linux"
	case strings.Contains(n, "centos"):
		fam = "CentOS"
	case strings.Contains(n, "rocky"):
		fam = "Rocky Linux"
	case strings.Contains(n, "almalinux"):
		fam = "AlmaLinux"
	case strings.Contains(n, "rhel"), strings.Contains(n, "redhat"):
		fam = "Red Hat Enterprise Linux"
	case strings.Contains(n, "openeuler"):
		fam = "openEuler"
	}
	if fam == "" {
		return "", ""
	}
	// 版本号：优先取形如 x.y / x.y.z / V\d+ 的片段；没有就取第一个独立数字
	// （CentOS-7-x86_64 这类只写主版本）。
	vers := linuxVersionRe.FindString(n)
	if vers == "" {
		vers = linuxBareNumberRe.FindString(n)
	}
	if vers == "" {
		return fam, ""
	}
	return clampLabel(fam + " " + strings.ToUpper(vers)), normalizeVersionToken(vers)
}

// isoFileName 返回目录下的第一份 .iso 文件名（仅取基名，绝不把路径外泄）。
func isoFileName(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if strings.EqualFold(filepath.Ext(e.Name()), ".iso") {
			names = append(names, e.Name())
		}
	}
	if len(names) == 0 {
		return ""
	}
	sort.Strings(names)
	return names[0]
}

// guessBuildFromISOName 按微软官方命名习惯推测 build。
// 只认足够明确的年份/代号，模糊写法（泛指 Windows 10/11）一律返回 0：
// 猜错比猜不出更糟——它会让驱动判定给出错误的 ✓。
func guessBuildFromISOName(name string) int {
	n := strings.ToLower(name)
	switch {
	case strings.Contains(n, "2022"):
		return 20348
	case strings.Contains(n, "2019"):
		return 17763
	case strings.Contains(n, "2016"):
		return 14393
	case strings.Contains(n, "2012_r2"), strings.Contains(n, "2012r2"):
		return 9600
	case strings.Contains(n, "2008_r2"), strings.Contains(n, "2008r2"):
		return 7601
	}
	return 0
}

func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// ISOMeta 返回某介质的 OS 元数据：先查库，缺失或未检出时现算并落库。
// 只读语义：除 iso_meta 一行外不改任何状态；db 为 nil（单测直连服务）时只算不落库。
func (s *Service) ISOMeta(sha12 string) (store.ISOMetaRow, error) {
	sha12 = strings.ToLower(strings.TrimSpace(sha12))
	if !isSha12(sha12) {
		return store.ISOMetaRow{}, fmt.Errorf("invalid iso sha12")
	}
	if s.db != nil {
		if row, err := store.NewISOMetaRepo(s.db).Get(sha12); err == nil && isoMetaHasValue(row) {
			return withDerivedVersion(row), nil
		}
	}
	s.mu.RLock()
	assetDir := s.cfg.AssetDir
	s.mu.RUnlock()
	row := isoMetaFromAssets(assetDir, sha12)
	if isoMetaHasValue(row) && s.db != nil {
		_ = store.NewISOMetaRepo(s.db).Upsert(row)
	}
	return withDerivedVersion(row), nil
}

// withDerivedVersion 给「有 build、但历史行没存 version」的缓存行补上派生版本记号：
// 只补返回值，不写库（Windows 版本本来就由 build 唯一决定，无需持久化两份）。
func withDerivedVersion(row store.ISOMetaRow) store.ISOMetaRow {
	if strings.TrimSpace(row.Version) == "" && row.Build > 0 {
		row.Version = windowsVersionToken(int(row.Build))
	}
	return row
}

// isoMetaHasValue 判断检测结果是否值得落库/命中缓存：
// 版本记号是唯一硬门槛——Windows 由 build 派生，Linux 由介质事实解析；
// 只有 build（历史行）仍算有值（版本可派生），但「有展示名、没版本」不算，
// 这样补过版本的介质不会因为一次无结果的重新检测被清空（见 RedetectISOMeta）。
func isoMetaHasValue(row store.ISOMetaRow) bool {
	if row.Build > 0 {
		return true
	}
	return strings.TrimSpace(row.Version) != "" &&
		strings.TrimSpace(row.Display) != "" &&
		strings.TrimSpace(row.Source) != ""
}

// RedetectISOMeta 强制重新检测并覆盖库里的记录（页面「重新检测」按钮）。
// 优先级：检测出「版本记号」→ 覆盖（含覆盖人工值）；检测不到 → 保留人工版本，
// 只刷新展示名与时间（绝不让一次失败的检测把补过的版本清空）。
func (s *Service) RedetectISOMeta(sha12 string) (store.ISOMetaRow, error) {
	sha12 = strings.ToLower(strings.TrimSpace(sha12))
	if !isSha12(sha12) {
		return store.ISOMetaRow{}, fmt.Errorf("invalid iso sha12")
	}
	s.mu.RLock()
	assetDir := s.cfg.AssetDir
	s.mu.RUnlock()
	row := isoMetaFromAssets(assetDir, sha12)
	if s.db != nil {
		repo := store.NewISOMetaRepo(s.db)
		old, oldErr := repo.Get(sha12)
		if strings.TrimSpace(row.Version) == "" && oldErr == nil &&
			old.Source == store.ISOMetaSourceManual && strings.TrimSpace(old.Version) != "" {
			// 保留人工版本；展示名若检测出新值则刷新，检测不出就沿用旧值。
			merged := old
			if d := strings.TrimSpace(row.Display); d != "" && d != old.Display {
				merged.Display = d
			}
			merged.DetectedAt = nowRFC3339()
			if err := repo.Upsert(merged); err != nil {
				return merged, err
			}
			return merged, nil
		}
		if err := repo.Upsert(row); err != nil {
			return row, err
		}
	}
	return row, nil
}

// SetManualISOMeta 由介质列表「补版本」写入人工版本（source=manual）。
//   - build>0：Windows，版本记号由 build 派生（2019 / 2022 / 10.0.x），展示名同步为 BuildLabel；
//   - build==0：Linux，version 必须是合法版本记号（禁空白，字母数字 . - _ / :，≤32）。
//
// 非法输入返回 T-104（含空白，提示用连字符）或 T-125（其它非法字符/空值）。
func (s *Service) SetManualISOMeta(sha12 string, build int, version string) (store.ISOMetaRow, error) {
	sha12 = strings.ToLower(strings.TrimSpace(sha12))
	if !isSha12(sha12) {
		return store.ISOMetaRow{}, NewErr(CodeConfig)
	}
	var row store.ISOMetaRow
	if s.db != nil {
		if old, err := store.NewISOMetaRepo(s.db).Get(sha12); err == nil {
			row.Display = old.Display
			row.Build = old.Build
		}
	}
	if build > 0 {
		row.Build = int64(build)
		row.Version = windowsVersionToken(build)
		row.Display = BuildLabel(build)
	} else {
		raw := strings.TrimSpace(version)
		if strings.ContainsAny(raw, " \t\r\n") {
			return store.ISOMetaRow{}, NewErr(CodeOSVersionSpace)
		}
		tok := normalizeVersionToken(raw)
		if tok == "" {
			return store.ISOMetaRow{}, NewErr(CodeMediaVersionInvalid)
		}
		row.Build = 0
		row.Version = tok
		if strings.TrimSpace(row.Display) == "" {
			row.Display = tok
		}
	}
	row.Sha12 = sha12
	row.Source = store.ISOMetaSourceManual
	row.DetectedAt = nowRFC3339()
	if s.db != nil {
		if err := store.NewISOMetaRepo(s.db).Upsert(row); err != nil {
			return row, err
		}
	}
	return row, nil
}

// isSha12 判断是否为 12 位小写十六进制（与资产目录命名一致）。
func isSha12(s string) bool {
	if len(s) != 12 {
		return false
	}
	_, err := strconv.ParseUint(s, 16, 64)
	if err != nil {
		return false
	}
	return strings.ToLower(s) == s
}
