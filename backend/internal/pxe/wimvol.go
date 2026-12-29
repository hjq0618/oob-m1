package pxe

// wimvol.go —— Windows install.wim 卷清单预检（v5 第二组 / 介质侧）。
//
// 红线对齐 errors.go 包注释：
//   - 纯标准库（encoding/binary + encoding/xml + unicode/utf16），零新增 Go 模块
//     依赖；不调用宿主机 DISM、不假设提权；
//   - 解析失败一律降级为「未能预检」：绝不阻断 ISO 导入、绝不让计划生成报错，
//     最终索引口径由 WinPE 内 get-wiminfo 兜底；
//   - 本文件不输出 HTML / 用户输入值 / 路径 / 卷名原文到 Toast；错误只走 T-xx 码。
//
// 解析路径：直接读 WIM 文件头资源表里的元数据 XML（毫秒级、离线），不再调用
// 外部命令。卷清单在 ISO 导入成功路径（iso_service.go ImportISO）挂到该
// install.wim 的清单项上（ManifestItem.WIMVolumes，可选 JSON 字段，缺省不写）。
// 计划链路通过 MediaWIMVolumes / ValidateWIMIndex 只读查询；越界校验挂在哪一层
// 由计划链路（install.go）决定，本文件只提供可被调用的纯函数。

import (
	"encoding/binary"
	"encoding/xml"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"
)

const (
	// wimHeaderSize 是 WIM 头固定长度（0xD0）；资源表从偏移 0x30 开始。
	wimHeaderSize = 208
	// wimResourceTableEntries 遍历资源表的最大项数（真实 WIM 一般 3 项以内）。
	wimResourceTableEntries = 8
	// wimResourceMaxBytes 单个资源读取上限：XML 实际约 11.5KB，4MB 足够兜底，
	// 防止异常偏移把整盘读入内存。
	wimResourceMaxBytes = 4 << 20
	// wimResourceEntrySize 每项 24 字节：sizeFlags | offset | originalSize。
	wimResourceEntrySize = 24
)

// wimMagic 是 WIM 文件头 8 字节魔数（MSWIM + 3 个 NUL）。
var wimMagic = []byte("MSWIM\x00\x00\x00")

// WIMVolume 是 install.wim 内一个卷（映像索引）的可读清单项。
// Edition 缺失时留空。
//
// Name 口径：优先 XML 的 <DISPLAYNAME>，缺失时回退 <NAME>。必须与 WinPE 内
// `dism /get-wiminfo` 的 Name 行同源——dism 输出的就是 DISPLAYNAME（如
// 「Windows Server 2019 Standard（桌面体验）」），而 <NAME> 是
// 「Windows Server 2019 SERVERSTANDARDDESKTOPEXPERIENCE」这类稳定标识，
// 两者不相等；装机的 name 模式按 dism 输出匹配，若清单给 <NAME> 会恒 0 命中。
type WIMVolume struct {
	Index   int    `json:"index"`
	Name    string `json:"name"`
	Edition string `json:"edition"`
}

// wimManifestLoader 是包级清单注入缝：返回进程内当前清单；nil 时从默认资源根
// 的 manifest.json 磁盘加载。计划链路在同包内可直接复用清单，无需重复读盘。
var wimManifestLoader func() (*Manifest, error)

// wimFileScan 是 WIM 文件解析注入缝：生产恒为 parseWIMVolumesFromFile；测试可
// 替换以计数解析次数 / 打桩，不触达真实文件。
var wimFileScan = parseWIMVolumesFromFile

// wimXMLDoc / wimXMLImage 对应 WIM 元数据 XML 的 <WIM><IMAGE> 结构。
// 标签名与大小写按 WIM 规范（IMAGE / NAME / EDITIONID / INSTALLATIONTYPE）。
type wimXMLDoc struct {
	Images []wimXMLImage `xml:"IMAGE"`
}

type wimXMLImage struct {
	Index int    `xml:"INDEX,attr"`
	Name  string `xml:"NAME"`
	// EDITIONID / INSTALLATIONTYPE 在 WIM XML 里位于 <WINDOWS> 子节点下。
	Windows struct {
		EditionID   string `xml:"EDITIONID"`
		InstallType string `xml:"INSTALLATIONTYPE"`
		Arch        string `xml:"ARCH"`
		// VERSION 是目标系统的 10.0.<BUILD> 事实源（介质 OS 检测用，见 wim_meta.go）。
		// 实测微软 install.wim 的 VERSION 嵌在 <WINDOWS> 内，不在 <IMAGE> 直下。
		Version struct {
			Major int `xml:"MAJOR"`
			Minor int `xml:"MINOR"`
			Build int `xml:"BUILD"`
		} `xml:"VERSION"`
		// DISPLAYNAME 仅作展示（如 Windows Server 2019 SERVERSTANDARD）。
		DisplayName string `xml:"DISPLAYNAME"`
	} `xml:"WINDOWS"`
}

// decodeWIMText 按 BOM 把资源字节解码为字符串：UTF-16LE / UTF-16BE / UTF-8
// （含各自 BOM）；无 BOM 按 UTF-8 处理。WIM 现场 XML 实测为 UTF-16LE（FF FE）。
func decodeWIMText(b []byte) string {
	switch {
	case len(b) >= 2 && b[0] == 0xFF && b[1] == 0xFE:
		return string(utf16.Decode(utf16LEUnits(b[2:])))
	case len(b) >= 2 && b[0] == 0xFE && b[1] == 0xFF:
		return string(utf16.Decode(utf16BEUnits(b[2:])))
	case len(b) >= 3 && b[0] == 0xEF && b[1] == 0xBB && b[2] == 0xBF:
		return string(b[3:])
	default:
		return string(b)
	}
}

// utf16LEUnits 把小端 UTF-16 字节流解成 uint16 码元（奇数尾部丢弃）。
func utf16LEUnits(b []byte) []uint16 {
	n := len(b) / 2
	units := make([]uint16, n)
	for i := 0; i < n; i++ {
		units[i] = binary.LittleEndian.Uint16(b[i*2:])
	}
	return units
}

// utf16BEUnits 把大端 UTF-16 字节流解成 uint16 码元（奇数尾部丢弃）。
func utf16BEUnits(b []byte) []uint16 {
	n := len(b) / 2
	units := make([]uint16, n)
	for i := 0; i < n; i++ {
		units[i] = binary.BigEndian.Uint16(b[i*2:])
	}
	return units
}

// assembleEdition 合并 EditionID 与 InstallationType：口径为
// 「<EditionID> / <InstallationType>」；任一段为空时只保留非空段；都空则留空。
func assembleEdition(editionID, installType string) string {
	ed := strings.TrimSpace(editionID)
	ty := strings.TrimSpace(installType)
	switch {
	case ed == "":
		return ty
	case ty == "":
		return ed
	default:
		return ed + " / " + ty
	}
}

// parseWIMVolumesXML 解析一段 WIM 元数据 XML 字节，抽取每个卷的
// Index/Name/Edition；不是 XML / 解析失败 / 无合法卷时返回空切片（降级口径）。
func parseWIMVolumesXML(data []byte) []WIMVolume {
	text := strings.TrimSpace(decodeWIMText(data))
	if !strings.HasPrefix(text, "<WIM") {
		return nil
	}
	var doc wimXMLDoc
	if err := xml.Unmarshal([]byte(text), &doc); err != nil {
		return nil
	}
	var out []WIMVolume
	for _, img := range doc.Images {
		if img.Index <= 0 {
			continue
		}
		// DISPLAYNAME 优先：与 WinPE 内 dism 的 Name 行同源；老 WIM 无该字段时回退 NAME。
		name := strings.TrimSpace(img.Windows.DisplayName)
		if name == "" {
			name = strings.TrimSpace(img.Name)
		}
		out = append(out, WIMVolume{
			Index:   img.Index,
			Name:    name,
			Edition: assembleEdition(img.Windows.EditionID, img.Windows.InstallType),
		})
	}
	return out
}

// parseWIMVolumesFromFile 打开 install.wim，读文件头资源表，定位元数据 XML 资源
// 并解析卷清单。任何一步失败（打不开 / 非普通文件 / 魔数不符 / 偏移越界 / 无 XML
// 资源 / 解析为空）都返回 nil，由调用方按「未能预检」降级。偏移超过 4GiB 走
// int64 ReadAt，无 32 位问题；不按行扫描整盘。
func parseWIMVolumesFromFile(wimPath string) []WIMVolume {
	if data := readWIMXMLResource(wimPath); data != nil {
		return parseWIMVolumesXML(data)
	}
	return nil
}

// readWIMXMLResource 打开 WIM/ESD，读文件头资源表，返回第一段形如 WIM XML 的
// 资源字节；任何一步失败（打不开 / 非普通文件 / 魔数不符 / 偏移越界 / 无 XML）
// 返回 nil，由调用方按「未能获取」降级。偏移超过 4GiB 走 int64 ReadAt。
// 只读头部与那段 XML（实测约 11.5KB），绝不加载镜像本体。
func readWIMXMLResource(wimPath string) []byte {
	f, err := os.Open(wimPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || !fi.Mode().IsRegular() || fi.Size() <= 0 {
		return nil
	}
	var hdr [wimHeaderSize]byte
	if _, err := io.ReadFull(f, hdr[:]); err != nil {
		return nil
	}
	if !bytesEqual(hdr[:8], wimMagic) {
		return nil
	}
	for i := 0; i < wimResourceTableEntries; i++ {
		base := 0x30 + i*wimResourceEntrySize
		if base+wimResourceEntrySize > wimHeaderSize {
			break
		}
		sizeFlags := binary.LittleEndian.Uint64(hdr[base:])
		offset := binary.LittleEndian.Uint64(hdr[base+8:])
		size := sizeFlags & 0x00FFFFFFFFFFFFFF
		if size == 0 || offset == 0 || int64(offset) >= fi.Size() {
			continue
		}
		if size > wimResourceMaxBytes {
			size = wimResourceMaxBytes
		}
		buf := make([]byte, size)
		n, err := f.ReadAt(buf, int64(offset))
		if err != nil && err != io.EOF {
			continue
		}
		buf = buf[:n]
		if strings.Contains(decodeWIMText(buf), "<WIM") {
			return buf
		}
	}
	return nil
}

func bytesEqual(a, b []byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// installWIMRel 返回 install.wim 在清单内的相对名（iso/<sha12>/sources/install.wim）；
// sha12 非法时返回空串。与 windowsInstallWIMRel 同一口径。
func installWIMRel(sha12 string) string {
	if !validISOSha12(sha12) {
		return ""
	}
	return "iso/" + sha12 + "/sources/install.wim"
}

// wimVolumesFromManifest 在给定清单内按 sha12 查 install.wim 的卷清单；
// 未提取 / 未解析 / 解析为空时返回 (nil, false)。返回的是副本，调用方不可变动物理清单。
func wimVolumesFromManifest(m *Manifest, sha12 string) ([]WIMVolume, bool) {
	rel := installWIMRel(sha12)
	if rel == "" || m == nil {
		return nil, false
	}
	it, ok := m.Lookup(rel)
	if !ok || len(it.WIMVolumes) == 0 {
		return nil, false
	}
	return append([]WIMVolume(nil), it.WIMVolumes...), true
}

// wimVolumesWithBackfill 先查清单；清单项无 wim_volumes 但默认路径
// iso/<sha12>/sources/install.wim 落盘存在且非空时，读取时就地解析并回写清单、
// 持久化（加锁、幂等、失败静默返回 false）。只对默认 install.wim 生效，不碰
// 自定义 win_source_path。清单加载失败 / 文件缺失 / 非 WIM / 解析为空 → (nil,false)。
func wimVolumesWithBackfill(m *Manifest, sha12 string) ([]WIMVolume, bool) {
	rel := installWIMRel(sha12)
	if rel == "" || m == nil {
		return nil, false
	}
	if vols, ok := wimVolumesFromManifest(m, sha12); ok {
		return vols, true
	}
	full := filepath.Join(m.dir, filepath.FromSlash(rel))
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() ||
		info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 {
		return nil, false
	}
	vols := wimFileScan(full)
	if len(vols) == 0 {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.Items {
		if m.Items[i].Name != rel {
			continue
		}
		// 双重检查：并发下可能已被其它调用回填，避免重复解析 / 覆盖。
		if len(m.Items[i].WIMVolumes) > 0 {
			return append([]WIMVolume(nil), m.Items[i].WIMVolumes...), true
		}
		m.Items[i].WIMVolumes = vols
		m.persistLocked()
		return append([]WIMVolume(nil), vols...), true
	}
	// 清单项缺失（老清单只登记了 iso-image、漏了 wim 项）：补一条最小 wim 项，
	// 仅挂卷清单，不补 SHA256 / 大小等其它字段。
	m.Items = append(m.Items, ManifestItem{
		Name: rel, Kind: "wim", Source: "iso-extract", Present: true, WIMVolumes: vols,
	})
	m.persistLocked()
	return append([]WIMVolume(nil), vols...), true
}

// wimManifestCache 缓存磁盘清单，按 (路径, mtime, 大小) 失效。
// 每次 /pxe 装配都会按 ISO 介质逐条调 MediaWIMVolumes，缺省实现要从磁盘读
// 1MB 的 manifest.json 再反序列化 2900+ 项（实测 20~25ms/次），一趟首屏三四次
// 就多花 60ms 以上。清单只在导入 / 删除 / 卷清单回填时变化（都会重写文件、
// 改 mtime），因此按 mtime+size 判定即可省掉重复解析，又不会读到旧内容。
var wimManifestCache struct {
	mu   sync.Mutex
	path string
	mod  time.Time
	size int64
	m    *Manifest
}

// loadWIMManifest 取当前清单：注入缝优先，缺省从默认资源根 manifest.json 磁盘加载；
// 加载失败返回 error，由查询侧按「未预检」降级。
func loadWIMManifest() (*Manifest, error) {
	if wimManifestLoader != nil {
		return wimManifestLoader()
	}
	dir := strings.TrimSpace(os.Getenv(EnvAssetDir))
	if dir == "" {
		dir = resolveDefaultAssetDir()
	}
	path := filepath.Join(dir, manifestFileName)
	wimManifestCache.mu.Lock()
	defer wimManifestCache.mu.Unlock()
	if info, err := os.Stat(path); err == nil {
		if wimManifestCache.m != nil && wimManifestCache.path == path &&
			wimManifestCache.size == info.Size() && wimManifestCache.mod.Equal(info.ModTime()) {
			return wimManifestCache.m, nil
		}
		m, lerr := LoadManifest(dir)
		if lerr != nil {
			return nil, lerr
		}
		wimManifestCache.path, wimManifestCache.mod, wimManifestCache.size = path, info.ModTime(), info.Size()
		wimManifestCache.m = m
		return m, nil
	}
	return LoadManifest(dir)
}

// winImageIndexByName 在介质卷清单里按名字定位唯一的镜像索引。
// 返回 (索引, 是否唯一命中, 清单是否可用)。
//
// 为什么需要它：卷清单的名字来自 WIM XML（模板与前端选项同源），而 WinPE 内
// `dism /get-wiminfo` 的 Name 行是本地化的 DISPLAYNAME（如「Windows Server 2019
// Standard（桌面体验）」），两者字符串不同源，install.bat 按名字现场匹配必然 0
// 命中。服务端能唯一确定索引时直接下发 /index:N，即可绕过该差异；定位不到时
// 返回 resolved=false 或 found=false，由调用方保留现场解析并按降级提示告警。
func winImageIndexByName(sha12, name string) (int, bool, bool) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, false, false
	}
	vols, ok := MediaWIMVolumes(sha12)
	if !ok || len(vols) == 0 {
		return 0, false, false
	}
	idx, hits := 0, 0
	for _, v := range vols {
		if strings.EqualFold(strings.TrimSpace(v.Name), name) {
			hits++
			idx = v.Index
		}
	}
	if hits != 1 {
		return 0, false, true
	}
	return idx, true, true
}

// MediaWIMVolumes 按介质 sha12 返回 install.wim 卷清单。
// bool=false 表示未提取 / 未解析 / 解析为空（未预检），调用方按降级口径处理。
// 清单缺卷清单但 install.wim 落盘存在时，读取时就地回填（见 wimVolumesWithBackfill）。
func MediaWIMVolumes(sha12 string) ([]WIMVolume, bool) {
	m, err := loadWIMManifest()
	if err != nil {
		return nil, false
	}
	return wimVolumesWithBackfill(m, sha12)
}

// ValidateWIMIndex 校验所选镜像索引是否在卷清单范围内（供计划链路调用）。
// 口径：
//   - key 为空或非数字：返回 nil，交给下游按既有口径回退 index=1；
//   - 拿不到卷清单（未提取 / 未解析）：返回 nil，降级由 WinPE 兜底；
//   - 清单可用且索引越界：返回 CodeImageIndexOutOfRange(T-107)；
//   - 本函数不处理 name 模式匹配。
func ValidateWIMIndex(sha12, key string) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	n, err := strconv.Atoi(key)
	if err != nil || n < 1 {
		return nil
	}
	vols, ok := MediaWIMVolumes(sha12)
	if !ok {
		return nil
	}
	if n > len(vols) {
		return NewErr(CodeImageIndexOutOfRange)
	}
	return nil
}

// attachWIMVolumes 在 install.wim 已落盘且非空时，读 WIM 头资源表解析卷清单并回写
// 对应清单项。任何失败（文件不可读 / 非 WIM / 无 XML 资源 / 解析为空）一律静默
// 降级：不阻断导入，清单项不写 wim_volumes，查询侧按「未预检」处理。
// 调用时机：清单批量登记成功之后；写盘失败不影响进程内视图（沿用 manifest 口径）。
func (s *Service) attachWIMVolumes(m *Manifest, dir, sha12, wimRel string) {
	if m == nil || wimRel == "" || !validISOSha12(sha12) {
		return
	}
	full := filepath.Join(dir, filepath.FromSlash(wimRel))
	info, err := os.Lstat(full)
	if err != nil || !info.Mode().IsRegular() ||
		info.Mode()&os.ModeSymlink != 0 || info.Size() <= 0 {
		return
	}
	vols := wimFileScan(full)
	if len(vols) == 0 {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.Items {
		if m.Items[i].Name == wimRel {
			m.Items[i].WIMVolumes = vols
			m.persistLocked()
			return
		}
	}
}
