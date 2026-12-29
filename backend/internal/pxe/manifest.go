package pxe

// manifest.go —— 外部资源清单（DEC-M4-03 / DEC-M4-05）。
//
// GPLv2 二进制绝不内嵌、绝不提交、绝不伪造占位；清单只做存在性 + SHA256 +
// （脚本/应答类）HMAC 校验。缺 gpl_binary 允许、不阻断启用，仅 T-77 告警；
// 自研脚本/模板类缺失或摘要不符才 fail-closed。
// 三校验时机：① 启动自检 ② 每次分发前 ③ E-56 手动触发。

import (
	"encoding/json"
	"errors"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

const manifestFileName = "manifest.json"

// 合法清单项 kind / arch 枚举。
// "iso-image" 是 ImportISO 保留的整盘安装源（真实 SHA256、无 HMAC）：
// AddOrUpdate 与 LoadManifest 都必须放行，否则条目登记不进去、且重启后
// 整份 manifest.json 会被判非法而导致全链路 fail-closed。
var validKinds = map[string]bool{
	"gpl_binary": true, "kernel": true, "initrd": true,
	"script": true, "answer": true, "menu": true,
	"iso-image": true, "treeinfo": true, "stage2": true,
	// Windows ISO 从 Joliet sources/ 提取的 boot.wim / install.wim。
	// 不放行会导致重启后整份 manifest.json 被判非法而全链路 fail-closed。
	"wim": true,
	// Joliet 仓库解包产物：repodata/ 元数据 + Packages/ 下的 RPM。
	// 二者都必须放行，否则重启后整份 manifest.json 被判非法而 fail-closed。
	"repodata": true, "repo-package": true,
	// install-tree：SUSE 系（openSUSE/SUSE）ISO 的完整安装树（x86_64/noarch/
	// media.1/boot/docu 等）按相对路径落盘。SUSE 的 RPM 不在 Packages/，只在
	// x86_64/ 与 noarch/，旧解包路径产不出可装树的根因在此。
	"install-tree": true,
	// RHEL6 世代（OL6/CentOS6）UEFI 装机用的自造引导光盘
	// （answer/<stem>-efi.iso，见 efibootiso.go）。不放行会让登记失败。
	"efi-boot-iso": true,
}

// ManifestItem 与 21_m4_api_contract.md §5.3 / 架构 §4.2 字段一致。
// Size 为运行时计算的展示值，不写入 JSON。
type ManifestItem struct {
	Name           string `json:"name"`
	Arch           string `json:"arch"`
	Version        string `json:"version"`
	License        string `json:"license"`
	Source         string `json:"source"`
	ExpectedSHA256 string `json:"expected_sha256"`
	// PrevSHA256 是上一次落盘内容的摘要（原子替换的窗口期白名单）。
	// 产物覆写采用「先写临时文件 → 更新清单 → 再 rename 到目标名」：目标名下的
	// 文件在极短窗口内可能仍是旧内容，而清单已指向新摘要。分发前校验接受
	// ExpectedSHA256 或 PrevSHA256 任一命中，避免窗口期把合法产物判成 404。
	PrevSHA256 string `json:"prev_sha256,omitempty"`
	Kind       string `json:"kind"`
	// OSKey 是该介质在导入时归类的目标 OS（kylin/centos-rhel/uos/ubuntu/windows）；
	// 空串表示未能归类（老介质），介质自动匹配时按未知处理，不参与 os_key 精确匹配。
	OSKey string `json:"os_key,omitempty"`
	// WIMVolumes 是该 install.wim 清单项在导入时由 WIM 头资源表元数据 XML 预检
	// 出的卷清单（Index/Name/Edition）。仅 kind="wim" 且 install.wim 非空、
	// 解析成功时填写；缺省不写 = 向后兼容老清单。纯展示/校验口径：不参与
	// SHA256 / HMAC 完整性校验，重导或解析失败时整体留空。
	WIMVolumes   []WIMVolume `json:"wim_volumes,omitempty"`
	HMACSHA256   string      `json:"hmac_sha256,omitempty"`
	Present      bool        `json:"present,omitempty"`
	Size         int64       `json:"-"`
	VerifyStatus string      `json:"-"`
}

// Manifest 是纯文本清单的进程内表示，不落库（零 schema 变更）。
type Manifest struct {
	Version int            `json:"version"`
	Items   []ManifestItem `json:"items"`

	dir     string // 资源根目录（未导出，不进 JSON）
	mu      sync.RWMutex
	hmacKey []byte // 由 Service 注入，仅进程内存

	// persistCalls 统计 persistBestEffort 实际落盘次数（进程内诊断，不进 JSON）。
	// 用于回归守护「批量登记只写一次 manifest.json」——2921 个 RPM 若逐个
	// persist，每次都全量重写 manifest.json，导入会灾难性卡顿。
	persistCalls int
}

// skipDistributionHashKind 是分发前（TFTP/HTTP 每次 GET）跳过全量 SHA256 的
// kind：repodata/Packages 有 2921+ 文件、总量 3.6GB，逐次读盘算哈希会让
// Anaconda 下载 IO 翻倍；wim（boot.wim 数百 MB / install.wim 可达数 GB）同理。
// 完整性由导入落盘摘要 + Anaconda 的 repomd checksum / RPM 签名双重保证；
// Lstat 符号链接 / 普通文件 / 大小上限检查全部保留。
func skipDistributionHashKind(kind string) bool {
	return kind == "repodata" || kind == "repo-package" || kind == "install-tree" || kind == "wim"
}

// skipLargeHashKind 是启动自检允许跳过全量 SHA256、只查存在性/Lstat 的
// "大体积安装源" kind。除整盘 ISO、stage2（install.img，实测 927MB）与
// wim（boot.wim / install.wim）外，repodata/Packages（实测 3.6GB、2921 文件）同样纳入：否则 Enable 会因数 GB
// 哈希 + 数千文件读盘卡死。完整性由导入时的落盘哈希 + Anaconda 的 repomd
// checksum / RPM 签名双重保证；缺失、符号链接、非普通文件仍 fail-closed。
func skipLargeHashKind(kind string) bool {
	switch kind {
	case "iso-image", "stage2", "repodata", "repo-package", "install-tree", "wim":
		return true
	default:
		return false
	}
}

// 校验失败的哨兵错误（调用方按场景归一为 T-76 / T-86 / 协议层 404/ERROR）。
var (
	errManifestInvalid = errors.New("pxe: manifest invalid")
	errArtifactMissing = errors.New("pxe: artifact missing")
	errArtifactName    = errors.New("pxe: artifact name invalid")
	errArtifactHash    = errors.New("pxe: artifact hash mismatch")
	errArtifactHMAC    = errors.New("pxe: artifact hmac mismatch")
	errArtifactSymlink = errors.New("pxe: artifact is symlink")
)

// safeManifestName 校验清单内相对路径：path.Clean 后必须逐字不变，拒绝
// 绝对路径 / .. / 反斜杠 / 空 / 以 / 开头 / URL 编码残余（%）。
func safeManifestName(name string) (string, bool) {
	if name == "" || strings.ContainsAny(name, "\\%") {
		return "", false
	}
	clean := path.Clean(name)
	if clean != name || clean == "." || clean == ".." ||
		strings.HasPrefix(name, "/") || strings.HasPrefix(clean, "../") ||
		strings.Contains(clean, "..") {
		return "", false
	}
	return clean, true
}

// LoadManifest 读取 <dir>/manifest.json 并做结构性校验。
// 文件缺失 / JSON 非法 / 版本非 1 / 项 name 非法 / kind 非法 / 摘要非 64hex
// 一律返回 errManifestInvalid（由 Service 归一 T-76）。
func LoadManifest(dir string) (*Manifest, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errManifestInvalid
	}
	b, err := os.ReadFile(filepath.Join(dir, manifestFileName))
	if err != nil {
		return nil, errManifestInvalid
	}
	var m Manifest
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, errManifestInvalid
	}
	if m.Version != 1 {
		return nil, errManifestInvalid
	}
	seen := make(map[string]bool, len(m.Items))
	for i := range m.Items {
		it := &m.Items[i]
		if _, ok := safeManifestName(it.Name); !ok {
			return nil, errManifestInvalid
		}
		if !validKinds[it.Kind] {
			return nil, errManifestInvalid
		}
		if it.ExpectedSHA256 != "" && !isHex64(it.ExpectedSHA256) {
			return nil, errManifestInvalid
		}
		if it.HMACSHA256 != "" && !isHex64(it.HMACSHA256) {
			return nil, errManifestInvalid
		}
		if seen[it.Name] {
			return nil, errManifestInvalid
		}
		seen[it.Name] = true
		it.VerifyStatus = "未校验"
	}
	m.dir = dir
	return &m, nil
}

// SetHMACKey 注入进程内存密钥副本（Service 调用；绝不写日志/响应）。
func (m *Manifest) SetHMACKey(key []byte) {
	if m == nil {
		return
	}
	m.mu.Lock()
	m.hmacKey = append([]byte(nil), key...)
	m.mu.Unlock()
}

func (m *Manifest) keyCopy() []byte {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return append([]byte(nil), m.hmacKey...)
}

// isRestartSafeGenerated 判断清单项是否为「工具自研、进程内 HMAC 密钥重启必然失配」的产物。
// writeGenerated（script.go）登记的带 HMAC 产物一律 Source=="generated" 且路径以
// "generated/" 开头；一键产物的 writeRegistered 虽也写 Source=="generated" 但刻意
// 不写 HMAC，ISO/内核/initrd/GPL 二进制等外部介质更不满足此条件，HMAC 分支仍生效。
// 这类产物由落盘 SHA256 保证完整性，重启后 HMAC 必然失配；豁免它不是放松校验，
// 而是避免把自研应答产物的失配误报成「GPL 引导镜像三个校验失败」误导用户。
func isRestartSafeGenerated(it ManifestItem) bool {
	return it.Source == "generated" && strings.HasPrefix(it.Name, "generated/")
}

// Lookup 按精确 name 查表（绝不 os.Open 用户路径）。
func (m *Manifest) Lookup(name string) (ManifestItem, bool) {
	if m == nil {
		return ManifestItem{}, false
	}
	clean, ok := safeManifestName(name)
	if !ok {
		return ManifestItem{}, false
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	for _, it := range m.Items {
		if it.Name == clean {
			return it, true
		}
	}
	return ManifestItem{}, false
}

// artifactSHA256Matches 判断给定摘要是否是该清单项的合法内容：
// 当前期望值或原子替换窗口期保留的上一版值任一命中即通过。
// 绝不因为「文件刚被同一次发布覆写」而把产物判成篡改（现场表现为 404）。
func artifactSHA256Matches(it ManifestItem, sum string) bool {
	if sum == "" {
		return false
	}
	if it.ExpectedSHA256 != "" && strings.EqualFold(sum, it.ExpectedSHA256) {
		return true
	}
	return it.PrevSHA256 != "" && strings.EqualFold(sum, it.PrevSHA256)
}

// artifactPath 由「固定资源根 + 清单精确 name」拼出安全路径，绝不接受外部路径片段。
func (m *Manifest) artifactPath(name string) (string, error) {
	clean, ok := safeManifestName(name)
	if !ok {
		return "", errArtifactName
	}
	if _, ok := m.Lookup(clean); !ok {
		return "", errArtifactMissing
	}
	return filepath.Join(m.dir, filepath.FromSlash(clean)), nil
}

// readArtifact 读取清单项字节并做存在性 / 符号链接 / 大小上限 / SHA256 校验。
// 分发前调用；不符返回哨兵错误，由 resolveArtifact 归一为 T-86 / 协议层 404/ERROR。
func (m *Manifest) readArtifact(name string, max int64) ([]byte, error) {
	p, err := m.artifactPath(name)
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(p)
	if err != nil {
		return nil, errArtifactMissing
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return nil, errArtifactSymlink
	}
	if max > 0 && info.Size() > max {
		return nil, errArtifactHash
	}
	f, err := os.Open(p)
	if err != nil {
		return nil, errArtifactMissing
	}
	defer f.Close()
	b, err := readLimited(f, max)
	if err != nil {
		return nil, err
	}
	it, _ := m.Lookup(name)
	if it.ExpectedSHA256 != "" && !artifactSHA256Matches(it, sha256Bytes(b)) {
		return nil, errArtifactHash
	}
	// 自研 generated/ 产物的进程内 HMAC 重启必然失配，仅由 SHA256 把关（见 isRestartSafeGenerated）。
	if it.HMACSHA256 != "" && !isRestartSafeGenerated(it) {
		mac, e := hexDecode(it.HMACSHA256)
		if e != nil || len(mac) == 0 || !verifyWithKey(m.keyCopy(), b, mac) {
			return nil, errArtifactHMAC
		}
	}
	return b, nil
}

// VerifyArtifact 是分发前的完整性校验（存在性 + SHA256 + 可选 HMAC）。
func (m *Manifest) VerifyArtifact(dir, name string) error {
	if m.dir == "" {
		m.dir = dir
	}
	_, err := m.readArtifact(name, 0)
	return err
}

// verifyStatusStartupISOSkipped 是启动自检跳过整盘 ISO 哈希时的可读状态。
// 只由 VerifyStartup 产生；E-56 的 VerifyAll 不会出现该状态。
const verifyStatusStartupISOSkipped = "存在(启动自检跳过ISO哈希)"

// VerifyAll 全量计算（E-56 手动触发），逐项标注「校验通过/校验失败/缺失」。
// 所有 kind 都做存在性 + SHA256；可选 HMAC 对外部介质仍强制校验，仅对自研
// generated/ 产物豁免（进程内密钥重启必然失配，见 isRestartSafeGenerated）。
func (m *Manifest) VerifyAll(dir string) (VerifyResult, error) {
	return m.verifyAll(dir, false)
}

// VerifyStartup 是启用监听时的轻量启动自检：语义与 VerifyAll 一致，但对
// kind ∈ {iso-image, stage2, repodata, repo-package} 的大体积安装源只做存在性 /
// Lstat / 符号链接检查，跳过 sha256File 全量读盘（见 skipLargeHashKind）。
// 现场 3 个麒麟 ISO 合计约 13GB，仓库单盘 3.6GB / 2921 个 RPM，全量哈希会让
// Enable 卡顿约 59 秒；启动自检的哈希结果仅用于诊断计数，不阻断启用。
// 跳过项视为通过（不置 CodeManifest、不拉低 OK），缺失 / 非普通文件 / 符号链接
// 仍按原逻辑 fail-closed；其它 kind（含 gpl_binary 的 MissingGPL 与占位全 0
// 拒绝）保持原有完整校验。E-56 手动 Verify 仍走 VerifyAll，不受影响。
func (m *Manifest) VerifyStartup(dir string) (VerifyResult, error) {
	return m.verifyAll(dir, true)
}

func (m *Manifest) verifyAll(dir string, skipLargeISO bool) (VerifyResult, error) {
	if m == nil {
		return VerifyResult{}, NewErr(CodeManifest)
	}
	if m.dir == "" {
		m.dir = dir
	}
	res := VerifyResult{OK: true, Items: make([]ResourceEntry, 0, len(m.Items))}
	for i := range m.Items {
		it := &m.Items[i]
		p, perr := m.artifactPath(it.Name)
		var status string
		var code string
		if perr != nil {
			status, code = "校验失败", CodeManifest
		} else {
			info, serr := os.Lstat(p)
			switch {
			case serr != nil || (info.Mode()&os.ModeSymlink != 0):
				it.Present = false
				status = "缺失"
				if it.Kind == "gpl_binary" {
					res.MissingGPL = true
					code = CodeGPLMissing
				} else {
					code = CodeManifest // 自研脚本/模板/内核缺失 → fail-closed
				}
			case it.ExpectedSHA256 == "" || !isHex64(it.ExpectedSHA256):
				it.Present = true
				status, code = "校验失败", CodeManifest
			case skipLargeISO && skipLargeHashKind(it.Kind) &&
				!info.Mode().IsRegular():
				// 非普通文件（如目录）无法当大体积安装源分发，保持 VerifyAll 的失败判定。
				it.Present = true
				it.Size = info.Size()
				status, code = "校验失败", CodeManifest
			case skipLargeISO && skipLargeHashKind(it.Kind):
				// 大体积安装源在启动自检中只查存在性（上面已拒绝缺失 / 符号链接 /
				// 非普通文件），不读盘算 SHA256 / HMAC；清单摘要格式仍由上一分支校验过。
				it.Present = true
				it.Size = info.Size()
				status = verifyStatusStartupISOSkipped
			default:
				sum, e := sha256File(p)
				it.Present = true
				it.Size = info.Size()
				if e != nil || !strings.EqualFold(sum, it.ExpectedSHA256) {
					status, code = "校验失败", CodeManifest
				} else if it.HMACSHA256 != "" && !isRestartSafeGenerated(*it) {
					// 自研 generated/ 产物豁免进程内 HMAC（重启必然失配），SHA256 已在上一步通过。
					b, re := os.ReadFile(p)
					mac, he := hexDecode(it.HMACSHA256)
					if re != nil || he != nil || !verifyWithKey(m.keyCopy(), b, mac) {
						status, code = "校验失败", CodeDistIntegrity
					} else {
						status = "校验通过"
					}
				} else {
					status = "校验通过"
				}
			}
		}
		it.VerifyStatus = status
		res.Items = append(res.Items, ResourceEntry{
			Name: it.Name, Arch: it.Arch, Version: it.Version,
			License: it.License, Source: it.Source, Kind: it.Kind,
			Present: it.Present, VerifyStatus: status,
			ExpectedSHA256: it.ExpectedSHA256, HMACSHA256: it.HMACSHA256,
		})
		if code != "" && res.Code == "" {
			res.Code = code
		}
		if status != "校验通过" && status != verifyStatusStartupISOSkipped {
			res.OK = false
		}
	}
	if res.Code == "" {
		res.Summary = "全部通过"
		return res, nil
	}
	res.Summary = "存在缺失项或校验和不匹配"
	return res, NewErr(res.Code)
}

// skipPresenceKinds 是清单投影时跳过逐文件存在性扫描的类别。
// repo-package / repodata 是 ISO 导入产物（麒麟单盘就有 2900+ 个 RPM），
// 每次 /pxe-config、/pxe 装配都 Lstat 一遍要 200ms 以上，是页面卡顿的主因。
// 这两类的就位态由导入/删除链路显式维护（登记时 Present=true，ISO 删除时
// 连同清单项一起移除），页面按登记态展示即可；真的缺文件由 E-56 Verify
// 的全量校验（VerifyAll）发现，不靠列表投影探测。
var skipPresenceKinds = map[string]bool{"repo-package": true, "repodata": true, "install-tree": true}

// refreshPresent 只刷新存在性（E-55 只读清单用，不做哈希计算）。
// 调用方须已持有 m.mu（内部不再取锁，避免 RWMutex 重入）。
func (m *Manifest) refreshPresent() {
	if m == nil {
		return
	}
	for i := range m.Items {
		if skipPresenceKinds[m.Items[i].Kind] {
			continue
		}
		name := m.Items[i].Name
		present := false
		if clean, ok := safeManifestName(name); ok {
			p := filepath.Join(m.dir, filepath.FromSlash(clean))
			if info, e := os.Lstat(p); e == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
				present = true
				m.Items[i].Size = info.Size()
			}
		}
		m.Items[i].Present = present
		if !present {
			m.Items[i].VerifyStatus = "缺失"
		} else if m.Items[i].VerifyStatus == "缺失" || m.Items[i].VerifyStatus == "" {
			m.Items[i].VerifyStatus = "已就位"
		}
	}
}

func (m *Manifest) entries() []ResourceEntry {
	if m == nil {
		return []ResourceEntry{}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.refreshPresent()
	out := make([]ResourceEntry, 0, len(m.Items))
	for _, it := range m.Items {
		out = append(out, ResourceEntry{
			Name: it.Name, Arch: it.Arch, Version: it.Version,
			License: it.License, Source: it.Source, Kind: it.Kind,
			Present: it.Present, VerifyStatus: it.VerifyStatus,
			ExpectedSHA256: it.ExpectedSHA256, HMACSHA256: it.HMACSHA256,
		})
	}
	return out
}

// AddOrUpdate 把生成产物纳入清单（进程内 + 尽力持久化到 manifest.json）。
// 磁盘写入失败不影响进程内视图（进程内瞬时状态优先）。
func (m *Manifest) AddOrUpdate(it ManifestItem) error {
	if m == nil {
		return errManifestInvalid
	}
	if _, ok := safeManifestName(it.Name); !ok || !validKinds[it.Kind] {
		return errManifestInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.Items {
		if m.Items[i].Name == it.Name {
			m.Items[i] = it
			m.persistLocked()
			return nil
		}
	}
	m.Items = append(m.Items, it)
	m.persistLocked()
	return nil
}

// AddOrUpdateBatch 批量把生成产物纳入清单（进程内 + **一次**持久化）。
// 与逐项 AddOrUpdate 语义一致（同 name 覆盖、非法项拒绝、写盘失败不影响进程内
// 视图），但只在全部登记完成后调用一次 persistBestEffort：ImportISO 登记 2921
// 个 RPM + 10 个 repodata 时，逐项 persist 会全量重写 manifest.json 数千次而卡死。
// 任一项 name/kind 非法则整批拒绝（进程内清单不变），不写半成品清单。
func (m *Manifest) AddOrUpdateBatch(items []ManifestItem) error {
	if m == nil {
		return errManifestInvalid
	}
	for _, it := range items {
		if _, ok := safeManifestName(it.Name); !ok || !validKinds[it.Kind] {
			return errManifestInvalid
		}
	}
	if len(items) == 0 {
		return nil
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	idx := make(map[string]int, len(m.Items)+len(items))
	for i := range m.Items {
		idx[m.Items[i].Name] = i
	}
	for _, it := range items {
		if i, ok := idx[it.Name]; ok {
			m.Items[i] = it // 同 name 覆盖，保持位置稳定
			continue
		}
		idx[it.Name] = len(m.Items)
		m.Items = append(m.Items, it)
	}
	m.persistLocked()
	return nil
}

// Remove 从清单中精确移除一项并尽力持久化。
// 与 AddOrUpdate 完全同一口径：不引入 m.mu（该锁只服务于 hmacKey 副本，
// AddOrUpdate/persistBestEffort 均不加锁），写盘失败不影响进程内视图。
// 名称非法或项不存在时返回哨兵错误，由调用方归一为 T-xx。
func (m *Manifest) Remove(name string) error {
	if m == nil {
		return errManifestInvalid
	}
	clean, ok := safeManifestName(name)
	if !ok {
		return errManifestInvalid
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for i := range m.Items {
		if m.Items[i].Name == clean {
			m.Items = append(m.Items[:i], m.Items[i+1:]...)
			m.persistLocked()
			return nil
		}
	}
	return errArtifactMissing
}

// persistBestEffort 尽力把清单落盘（外部调用点用；内部持锁流程请用 persistLocked）。
func (m *Manifest) persistBestEffort() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.persistLocked()
}

// persistLocked 是 persistBestEffort 的实际实现，调用方必须已持有 m.mu 写锁。
// 持锁写盘是刻意的：发布期间不允许别的 goroutine 看到「清单已改、文件未换」的
// 中间态并据此算出 404（见 AddOrUpdate / writeRegistered 的发布顺序）。
func (m *Manifest) persistLocked() {
	m.persistCalls++
	if m.dir == "" {
		return
	}
	tmp := append([]ManifestItem(nil), m.Items...)
	for i := range tmp {
		tmp[i].Size = 0
		tmp[i].VerifyStatus = ""
	}
	b, err := json.MarshalIndent(struct {
		Version int            `json:"version"`
		Items   []ManifestItem `json:"items"`
	}{Version: m.Version, Items: tmp}, "", "  ")
	if err != nil {
		return
	}
	_ = atomicWriteBytes(filepath.Join(m.dir, manifestFileName), b)
}

// NewFakeManifest 构造可控清单（PRD §11.2 注入缝）：在 dir 写入 manifest.json
// 与一个自研 script 资源，供离线单测验证存在性/哈希/HMAC 三类分支。
func NewFakeManifest(dir string) *Manifest {
	m := &Manifest{Version: 1, dir: dir}
	body := []byte("#!ipxe\n# self-authored test script\nchain http://127.0.0.1/menu/test.ipxe.cfg\n")
	_ = os.MkdirAll(filepath.Join(dir, "script"), 0o700)
	_ = atomicWriteBytes(filepath.Join(dir, "script", "fake.ipxe"), body)
	m.Items = []ManifestItem{
		{
			Name: "script/fake.ipxe", Arch: "any", Version: "1", License: "self",
			Source: "generated", ExpectedSHA256: sha256Bytes(body),
			Kind: "script", HMACSHA256: "",
		},
		{
			Name: "boot/undionly.kpxe", Arch: "bios-x86", Version: "官方发布版",
			License: "GPLv2", Source: "https://ipxe.org/ (用户自备，工具不分发)",
			ExpectedSHA256: strings.Repeat("0", 64), Kind: "gpl_binary",
		},
	}
	m.persistBestEffort()
	return m
}

// sortedNames 返回清单名有序副本（供 mux 注册 / 测试断言稳定）。
func (m *Manifest) sortedNames() []string {
	if m == nil {
		return nil
	}
	out := make([]string, 0, len(m.Items))
	for _, it := range m.Items {
		out = append(out, it.Name)
	}
	sort.Strings(out)
	return out
}
