package pxe

import (
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// winPEDriverDirName 是 WinPE 驱动包的约定目录（相对资产根）：
// <assetDir>/drivers/win/x64/<任意厂商或型号子目录>/<package>/...
// 只要子目录里存在 .inf，就把同目录下的 .inf/.sys/.cat/.dll/.exe 视为一个驱动包。
const winPEDriverRelDir = "drivers/win/x64"

// winPEDriverMaxTotalBytes 限制单次注入的总字节，避免把整包驱动塞进 WinPE 内存盘
// （wimboot 的额外 initrd 是全部读进 RAM 的）。
const winPEDriverMaxTotalBytes = 64 << 20

// winPEDriverFile 是一个待注入 WinPE 的驱动文件（扁平名 + 内容）。
type winPEDriverFile struct {
	Name string
	Data []byte
}

// winPEDriverSet 是一次备料可用的驱动集合。
// Files 按名字排序保证确定性；INFs 是 install.bat 里逐个 drvload 的入口文件。
// Unknown 是「方案里勾了但库里没有」的包名（只告警，不阻断备料）。
type winPEDriverSet struct {
	Files    []winPEDriverFile
	INFs     []string
	Warnings []string
	Unknown  []string
}

// Empty 表示没有可注入的驱动（目录不存在或为空）。
func (s winPEDriverSet) Empty() bool { return len(s.INFs) == 0 }

// winDriverInjectSkip 判定本次是否完全不注入驱动：
//   - mode=off：方案显式关闭注入（非 Windows 方案误开开关后能真正改回来）；
//   - mode=custom 且列表为空：自定义注入但一个包都没勾，等价于不带驱动。
//
// 返回第二值是要透出的告警文案（不注入时不静默）。
func winDriverInjectSkip(mode string, names []string) (bool, string) {
	switch mode {
	case "off":
		return true, "Windows 驱动注入已在方案里关闭，本次不带任何驱动"
	case "custom":
		if len(names) == 0 {
			return true, "方案选择了自定义注入但未勾选任何驱动包，本次不注入驱动"
		}
	}
	return false, ""
}

var winPEDriverExts = map[string]bool{
	".inf": true, ".sys": true, ".cat": true, ".dll": true, ".exe": true,
}

// infSourceFiles 解析 INF 里的 [SourceDisksFiles] 段，返回其列出的文件名。
// SetupAPI 在 PE 里加载 INF 时要按该段把源文件拷贝进驱动库，缺任何一个都会
// 让 drvload 直接报 0x80070002（找不到文件）——所以这些文件必须一并注入，
// 哪怕它们的扩展名不在白名单（如 Intel i40e 的 i40eb68.din）。
func infSourceFiles(infText string) []string {
	var out []string
	inSec := false
	for _, raw := range strings.Split(infText, "\n") {
		line := strings.TrimSpace(strings.TrimSuffix(raw, "\r"))
		if line == "" || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") {
			inSec = strings.EqualFold(strings.TrimSpace(line), "[SourceDisksFiles]")
			continue
		}
		if !inSec {
			continue
		}
		name := line
		if i := strings.Index(name, "="); i >= 0 {
			name = name[:i]
		}
		name = strings.Trim(strings.TrimSpace(name), `"'`)
		if name != "" && !strings.ContainsAny(name, "/\\") {
			out = append(out, name)
		}
	}
	return out
}

// collectWinPEDrivers 扫描 <assetDir>/drivers/win/x64 下的驱动包。
// 规则：
//   - 每个含 .inf 的目录算一个包，只收同目录内的白名单扩展名文件（不递归下载子目录）；
//   - 重名文件（不同厂商同名的 .sys/.cat 等）会让 WinPE 的 System32 互相覆盖，
//     因此整包跳过并记告警，绝不“猜一个”；
//   - 缺 .sys 的包视为无效包跳过（只有 inf 什么也加载不了）；
//   - 总字节超限时按目录名排序截断，并记告警。
func collectWinPEDrivers(assetDir string) (winPEDriverSet, error) {
	return collectWinPEDriversSelected(assetDir, nil)
}

// collectWinPEDriversSelected 是带「方案级勾选」的收集入口：only 非空时只收
// 目录名（包名）在其中的包，64 MB 上限按本次选中集合计算；only 为 nil/空
// 表示全量（历史口径，零回归）。勾了但库里没有的包记入 Unknown，不阻断备料。
func collectWinPEDriversSelected(assetDir string, only []string) (winPEDriverSet, error) {
	set := winPEDriverSet{}
	onlySet := map[string]bool{}
	for _, n := range only {
		if n = strings.TrimSpace(n); n != "" {
			onlySet[n] = true
		}
	}
	filtered := len(onlySet) > 0
	root := filepath.Join(assetDir, winPEDriverRelDir)
	infDirs := map[string][]string{} // dir -> inf 文件名
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			// 目录不存在是常态（默认不注入驱动），不当作错误。
			if p == root {
				return filepath.SkipAll
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if strings.EqualFold(filepath.Ext(p), ".inf") {
			dir := filepath.Dir(p)
			infDirs[dir] = append(infDirs[dir], filepath.Base(p))
		}
		return nil
	})
	if err != nil {
		return set, err
	}
	dirs := make([]string, 0, len(infDirs))
	for d := range infDirs {
		dirs = append(dirs, d)
	}
	sort.Strings(dirs)
	if filtered {
		matched := map[string]bool{}
		for _, dir := range dirs {
			if onlySet[filepath.Base(dir)] {
				matched[filepath.Base(dir)] = true
			}
		}
		for n := range onlySet {
			if !matched[n] {
				set.Unknown = append(set.Unknown, n)
			}
		}
		sort.Strings(set.Unknown)
	}
	if len(infDirs) == 0 {
		return set, nil
	}
	used := map[string]bool{}
	total := 0
	stop := false
	for _, dir := range dirs {
		if filtered && !onlySet[filepath.Base(dir)] {
			continue
		}
		if stop {
			set.Warnings = append(set.Warnings, "WinPE 驱动注入已达字节上限，后续驱动包被跳过："+relUnder(assetDir, dir))
			break
		}
		entries, derr := os.ReadDir(dir)
		if derr != nil {
			set.Warnings = append(set.Warnings, "读取 WinPE 驱动包失败，已跳过："+relUnder(assetDir, dir))
			continue
		}
		var pkg []winPEDriverFile
		hasSys := false
		hasCat := false
		var catNames []string
		conflict := ""
		pkgBytes := 0
		// 本包 INF 在 [SourceDisksFiles] 里声明的源文件（小写名）：无论扩展名都要收，
		// 否则 SetupAPI/drvload 会因为源文件缺失直接失败。
		needNames := map[string]bool{}
		for _, inf := range infDirs[dir] {
			if data, rerr := os.ReadFile(filepath.Join(dir, inf)); rerr == nil {
				for _, name := range infSourceFiles(string(data)) {
					needNames[strings.ToLower(name)] = true
				}
			}
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			inAllow := winPEDriverExts[strings.ToLower(filepath.Ext(name))]
			if !inAllow && !needNames[strings.ToLower(name)] {
				continue
			}
			if used[name] {
				conflict = name
				break
			}
			data, rerr := os.ReadFile(filepath.Join(dir, name))
			if rerr != nil || len(data) == 0 {
				continue
			}
			if strings.EqualFold(filepath.Ext(name), ".sys") {
				hasSys = true
			}
			if strings.EqualFold(filepath.Ext(name), ".cat") {
				hasCat = true
				catNames = append(catNames, name)
			}
			pkg = append(pkg, winPEDriverFile{Name: name, Data: data})
			pkgBytes += len(data)
		}
		if conflict != "" {
			set.Warnings = append(set.Warnings, "WinPE 驱动包内文件名与已收驱动重名（"+conflict+"），整包跳过："+relUnder(assetDir, dir))
			continue
		}
		if !hasSys {
			set.Warnings = append(set.Warnings, "WinPE 驱动包缺 .sys，已跳过："+relUnder(assetDir, dir))
			continue
		}
		// 缺 .cat 时 drvload 会直接报 0xE000022F（第三方 INF 无数字签名信息），
		// 注入进去只会让 PE 静默失败，不如整包跳过并把原因写清。
		if !hasCat {
			set.Warnings = append(set.Warnings, "WinPE 驱动包缺 .cat（无签名目录，drvload 必然失败 0xE000022F），已跳过："+relUnder(assetDir, dir))
			continue
		}
		// 有 .cat 也可能是「别人的 cat」：成员表里没有本包 INF 的哈希时 drvload 照样 0xE000022F。
		if uncovered, determined := catalogCoverage(dir, catNames, infDirs[dir]); determined && len(uncovered) > 0 {
			set.Warnings = append(set.Warnings, "WinPE 驱动包的 .cat 未覆盖 "+strings.Join(uncovered, ",")+
				"（目录成员表无该 INF 哈希，drvload 必然失败 0xE000022F），已跳过："+relUnder(assetDir, dir))
			continue
		}
		if total+pkgBytes > winPEDriverMaxTotalBytes {
			set.Warnings = append(set.Warnings, "WinPE 驱动注入超出总字节上限，已跳过："+relUnder(assetDir, dir))
			stop = true
			continue
		}
		total += pkgBytes
		got := map[string]bool{}
		for _, f := range pkg {
			used[f.Name] = true
			got[strings.ToLower(f.Name)] = true
			set.Files = append(set.Files, f)
		}
		// INF 声明的源文件若在包目录里根本没有，drvload 必然失败，提前在页面上讲明。
		missingSet := map[string]bool{}
		var missing []string
		for _, inf := range infDirs[dir] {
			data, rerr := os.ReadFile(filepath.Join(dir, inf))
			if rerr != nil {
				continue
			}
			for _, name := range infSourceFiles(string(data)) {
				if got[strings.ToLower(name)] || missingSet[strings.ToLower(name)] {
					continue
				}
				missingSet[strings.ToLower(name)] = true
				missing = append(missing, name)
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			set.Warnings = append(set.Warnings, "WinPE 驱动包缺 INF 声明的源文件（drvload 可能失败）："+strings.Join(missing, ",")+" @ "+relUnder(assetDir, dir))
		}
		set.INFs = append(set.INFs, infDirs[dir]...)
	}
	sort.Slice(set.Files, func(i, j int) bool { return set.Files[i].Name < set.Files[j].Name })
	sort.Strings(set.INFs)
	return set, nil
}

// relUnder 只用于告警文案，避免把绝对路径写进页面/日志。
func relUnder(base, p string) string {
	r, err := filepath.Rel(base, p)
	if err != nil {
		return filepath.Base(p)
	}
	return filepath.ToSlash(r)
}
