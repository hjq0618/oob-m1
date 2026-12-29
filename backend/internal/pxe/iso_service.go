package pxe

// iso_service.go —— E-61 ImportISO / E-62 ISOList 的 Service 层适配。
// 解析/提取纯逻辑留在 iso9660.go，此处负责输入边界、错误码归一与清单登记。

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"time"
)

// isoDiskName 生成整盘 ISO 的落盘文件名（不含目录）：
//   - Path 输入取源文件名（去扩展名）并收敛到 [A-Za-z0-9._-] 白名单；
//   - Data 输入没有源路径，使用固定中性名 image.iso；
//   - 绝不采用 ISOInput.Name：viewmodel 契约明定 Name 仅为展示标注，不得拼进
//     输出文件系统路径（既有 TestISO_ServiceImportAndList 亦断言此点）；
//   - 结果恒以 .iso 结尾，且必然能通过 safeManifestName（无 .. / % / \ / 绝对路径）。
func isoDiskName(src ISOInput) string {
	stem := "image"
	if p := strings.TrimSpace(src.Path); p != "" {
		base := path.Base(strings.ReplaceAll(p, "\\", "/"))
		stem = strings.TrimSuffix(base, path.Ext(base))
	}
	var b strings.Builder
	for i := 0; i < len(stem); i++ {
		c := stem[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') || c == '.' || c == '-' || c == '_') {
			continue
		}
		if b.Len() < 64 {
			b.WriteByte(c)
		}
	}
	clean := strings.Trim(b.String(), ".")
	if clean == "" || strings.Contains(clean, "..") {
		clean = "image"
	}
	return clean + ".iso"
}

// ImportISO 解析 ISO9660 并把 vmlinuz / initrd（以及 RHEL 系的 install.img /
// .treeinfo）提取到固定目录 iso/<ISO真实SHA256前12位>/，同时把整盘 ISO 原子落盘到
// 同一目录，并以 kind="iso-image" + 真实 SHA256 登记 manifest（无 HMAC，重启稳定）。
//
// 现场背景：kickstart 的 url --url= 与内核命令行 inst.repo/inst.stage2 之前指向
// 整盘 ISO 文件，dracut 无法从 ISO 文件中取 stage2，报 /dev/root does not exist。
// 现在 stage2/treeinfo 与整盘 ISO 共用 iso/<sha12>/ 安装树（install.img 在
// images/ 子目录，与 .treeinfo 的 mainimage 一致），resolveInstallURL 优先从
// treeinfo 推导出它的 URL。
//
// 失败：非 ISO9660 / 损坏 / 超限 / 路径非法 → T-80；未找到内核 / WIM → T-81。
// 失败不落半成品（atomicWrite 内部已清理临时文件；整盘 ISO 摘要不符则删除落盘文件）。
// 返回结构 / 错误码 / Artifacts 语义与改造前完全一致（ISO 条目不进 Artifacts，
// 避免污染 collectKernelPair 的 kernel/initrd 配对与 ISOList 的既有口径）。
func (s *Service) ImportISO(src ISOInput) (ImportResult, error) {
	// F-04：导入串行化。同一时刻只允许一份 ISO 落盘/解包/登记；并发重复 POST
	// 排队执行，后续者按既有 sha12 幂等口径覆盖同名目录，不产生半成品清单条目。
	s.isoImportMu.Lock()
	defer s.isoImportMu.Unlock()

	s.mu.RLock()
	dir := s.cfg.AssetDir
	max := s.cfg.ISOMaxBytes
	s.mu.RUnlock()
	if max <= 0 {
		max = defaultISOMaxBytes
	}
	// 体积上限分工：本地文件路径（iso_path）由管理员指定、走流式读取，无内存风险，
	// 不因其体积拒绝（guard 抬到极大，仅拦 size<=0 的空文件）；仅 Web 上传（Data）
	// 沿用 max 作为安全上限（默认 32 GiB，配合 handler 流式落盘足够），防止任意上传者
	// 撑爆内存/磁盘。这样真实 GB 级 ISO 用本地路径导入永远不会被「超限」挡住。
	guard := max
	copyMax := max
	if strings.TrimSpace(src.Path) != "" {
		guard = 1 << 62
		// 本地路径由管理员显式指定：原子落盘与提取的「单文件」上限也必须同步放开，
		// 否则 16.53 GiB / 21.61 GiB 的 openEuler everything DVD 会在复制阶段被 max 拦下。
		copyMax = 1 << 62
	}

	var r io.ReaderAt
	var size int64
	switch {
	case src.Data != nil:
		size = int64(len(src.Data))
		r = bytes.NewReader(src.Data)
	case strings.TrimSpace(src.Path) != "":
		info, err := os.Lstat(src.Path)
		if err != nil {
			s.diag.Inc(DiagISOReject)
			return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
		}
		if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			s.diag.Inc(DiagISOReject)
			return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
		}
		size = info.Size()
		f, err := os.Open(src.Path)
		if err != nil {
			s.diag.Inc(DiagISOReject)
			return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
		}
		defer f.Close()
		r = f
	default:
		s.diag.Inc(DiagISOReject)
		return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
	}
	if size <= 0 || size > guard {
		s.diag.Inc(DiagISOReject)
		return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
	}

	// R-12 阶段计时：已接收（size 确定）→ 校验（整盘 SHA256）→ 解包（内核/WIM/仓库提取）→ 完成。
	tStart := time.Now()
	verifyStart := tStart

	// 先探测 UDF：真实 Windows 安装盘只有在 UDF 卷里才有 sources/boot.wim
	// （ISO9660 基础卷无 Joliet）。UDF 优先于 Joliet/ExtractKernel 分流，
	// 避免误判为 Linux ISO → ExtractKernel 找不到 vmlinuz → T-81 → 整盘不落盘。
	// 非 UDF 的 Linux ISO 只多几次 ReadAt 探测即返回 nil，零功能回归。
	udfSet := detectUDFWIM(r, size, max)
	vol, err := ParseISO9660(r, size)
	if err != nil && udfSet == nil {
		// 既非 ISO9660 也无可用 UDF WIM → T-80。
		s.diag.Inc(DiagISOReject)
		return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
	}
	// 先流式算整盘 ISO 的真实 SHA256（ReaderAt 对 Path/Data 两种输入统一，不整盘入内存）。
	// sha12 同时是提取产物的落盘目录，保证 treeinfo / install.img 与整盘 ISO 同处
	// iso/<sha12>/，构成 dracut 可挂载的安装树。
	h := sha256.New()
	if _, err := io.Copy(h, io.NewSectionReader(r, 0, size)); err != nil {
		s.diag.Inc(DiagISOReject)
		return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
	}
	isoSum := hex.EncodeToString(h.Sum(nil))
	sha12 := isoSum[:12]
	verifyMS := time.Since(verifyStart).Milliseconds()
	extractStart := time.Now()
	if vol != nil {
		vol.outSHA12 = sha12
	}
	outDir := filepath.Join(dir, "iso")
	// 分流优先级：UDF WIM → Joliet WIM → ExtractKernel。
	// Windows ISO（真实安装盘只在 UDF 卷里有 sources/boot.wim）走 WIM 提取，
	// 跳过 ExtractKernel 的 T-81 门禁；Linux ISO（麒麟/Ubuntu）无 WIM 时
	// 逐字沿用原 ExtractKernel 链路，零回归。
	var artifacts []Artifact
	wimRoute := false
	wimInstallSkipped := false
	switch {
	case udfSet != nil:
		artifacts, err = ExtractWIMFromUDF(r, udfSet, outDir, sha12, max)
		wimRoute, wimInstallSkipped = true, udfSet.installSkipped
	case vol != nil && vol.hasBootWIM(max):
		artifacts, err = vol.ExtractWIM(outDir, max)
		wimRoute, wimInstallSkipped = true, vol.wimInstallSkipped
	default:
		artifacts, err = vol.ExtractKernel(outDir, max)
	}
	if err != nil {
		if errors.Is(err, errISOTravers) || AsCode(err) == CodeKernelMissing {
			return ImportResult{Code: CodeKernelMissing}, NewErr(CodeKernelMissing)
		}
		return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
	}
	extractMS := time.Since(extractStart).Milliseconds()
	// 整盘 ISO：原子落盘并复核落盘摘要，杜绝占位哈希 / 半截文件。
	isoRel := path.Join("iso", sha12, isoDiskName(src))
	isoFull := filepath.Join(dir, filepath.FromSlash(isoRel))
	gotSum, werr := atomicWrite(isoFull, io.NewSectionReader(r, 0, size), copyMax)
	if werr != nil || !strings.EqualFold(gotSum, isoSum) {
		_ = os.Remove(isoFull)
		s.diag.Inc(DiagISOReject)
		return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
	}
	// casper 系（Ubuntu/Kylin 桌面）额外把整张 ISO 的目录树导出到只读 NFS 仓库
	// （<AssetDir>/repo/<sha12>/），供 netboot=nfs 直接挂载，目标机不再把整盘
	// ISO 下载进内存。失败不阻断导入：菜单会自动回退 url=。
	if vol != nil && vol.HasCasperSession() {
		if cfg, cerr := s.Config(); cerr == nil {
			_, _ = PrepareCasperRepo(isoFull, RepoBaseDir(cfg.AssetDir), sha12, max)
		}
	}
	// Joliet 仓库解包：repodata/ 与 Packages/ 按 Joliet 长名落到同一 iso/<sha12>/
	// 安装树。repomd.xml 的 href 是长名，Anaconda/DNF 按 href 逐字节请求，
	// 用 type1 卷的 8.3 大写截断名落盘必 404（"Error checking software source"）。
	// 无 Joliet 卷的 ISO（Debian/Ubuntu）返回空集合，不影响既有导入语义。
	// UDF-only 镜像（无 ISO9660 PVD）vol 为 nil，跳过仓库解包（UDF Windows ISO 无 repodata）。
	var repoArtifacts []Artifact
	var repoTruncated bool
	var rerr error
	if vol != nil {
		// SUSE 系（x86_64/ + media.1/）包不在 Packages/，必须整树解包，
		// 否则 boot/x86_64/loader、repodata/、media.1/products 全缺，装机必报
		// "Cannot access installation media"。其余族沿用 repodata+Packages 解包。
		if vol.hasInstallTree() {
			repoArtifacts, rerr = vol.extractInstallTree(outDir, max)
		} else {
			repoArtifacts, repoTruncated, rerr = vol.extractInstallRepo(outDir, max)
		}
	}
	if rerr != nil {
		_ = os.Remove(isoFull)
		s.diag.Inc(DiagISOReject)
		return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
	}

	entries := make([]ISOEntry, 0, len(artifacts))
	// 介质 OS 归类：结构特征（WIM / casper / treeinfo / stage2 / pxeboot）为主，
	// 卷标 / 文件名 / treeinfo product 字段为辅；无法可靠区分时留空（未归类），
	// 由显式选择 + 未归类告警兜底，绝不猜测归类造成介质错配。
	sig := mediaSignals{
		label:    volVolumeID(vol),
		fileName: isoDiskName(src),
		treeInfo: volRootFileText(vol, ".treeinfo") + "\n" + volRootFileText(vol, ".discinfo") + "\n" + volDiskInfo(vol),
	}
	scanSig := func(list []Artifact) {
		for _, a := range list {
			switch a.Kind {
			case "wim":
				sig.hasWIM = true
			case "treeinfo":
				sig.hasTreeinfo = true
			case "stage2":
				sig.hasStage2 = true
			case "kernel", "initrd":
				lower := strings.ToLower(a.Name)
				if strings.Contains(lower, "casper") || strings.Contains(lower, "squashfs") {
					sig.hasCasper = true
				}
			}
		}
	}
	scanSig(artifacts)
	scanSig(repoArtifacts)
	sig.kernelPXEBoot = volKernelPXEBoot(vol)
	mediaOS := classifyMediaOS(sig)
	// Debian netinst 的 apt 源在 ISO 的 dists/ + pool/ 里，原导入链路只提取内核/
	// initrd，导致 preseed 的 mirror 404、apt-setup 报 Release is not signed。
	// 归类为 debian 时把整棵安装树按 Joliet 原路径解包，再用实例专用 key 重签。
	// 解包/签名失败一律 fail-closed：宁可导入失败，也不留下“能引导但装不上”的假绿。
	debianTreeFiles := 0
	var debianTreeBytes int64
	var debianSuites []string
	if vol != nil && mediaOS == "debian" {
		cfg, cerr := s.Config()
		if cerr != nil {
			_ = os.Remove(isoFull)
			s.diag.Inc(DiagISOReject)
			return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
		}
		n, nbytes, terr := vol.ExtractDebianTree(outDir, max)
		if terr != nil {
			_ = os.Remove(isoFull)
			s.diag.Inc(DiagISOReject)
			return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
		}
		debianTreeFiles, debianTreeBytes = n, nbytes
		if n > 0 {
			// 文本版 netboot 的 initrd 不带 ahci/mptspi/virtio_blk，存储驱动只能从
			// 安装树的 udeb 补。缺闭包则安装器看不到盘（症状 No root file system），
			// 因此导入阶段必须补齐，补不齐 fail-closed（T-137）。
			if cerr := EnsureDebianStorageClosure(cfg.AssetDir, sha12); cerr != nil {
				_ = os.Remove(isoFull)
				s.diag.Inc(DiagISOReject)
				return ImportResult{Code: CodeDebianDIStorageMissing}, cerr
			}
			suites, serr := s.SignDebianRepo(cfg.AssetDir, sha12)
			if serr != nil {
				_ = os.Remove(isoFull)
				s.diag.Inc(DiagISOReject)
				return ImportResult{Code: CodeDistIntegrity}, NewErr(CodeDistIntegrity)
			}
			debianSuites = suites
		}
	}
	if m, merr := s.ensureManifest(); merr == nil {
		// 整盘安装源：kind 严格为 "iso-image"（kickstart 安装源 URL 依赖此值）；
		// expected_sha256 取 atomicWrite 返回的落盘真实摘要，绝不写 64 个 0 占位；
		// hmac_sha256 恒为空（进程内密钥重启即失效，运行期产物必须重启稳定）。
		// 清单项登记失败即删除落盘 ISO，绝不留下清单外的孤儿安装源。
		if err := m.AddOrUpdate(ManifestItem{
			Name: isoRel, Arch: "any", Version: "1", License: "self",
			Source: "iso-import", ExpectedSHA256: gotSum, Kind: "iso-image",
			Present: true, VerifyStatus: "校验通过", Size: size, OSKey: mediaOS,
		}); err != nil {
			_ = os.Remove(isoFull)
			s.diag.Inc(DiagISOReject)
			return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
		}
		// 仓库项（repodata / repo-package）有 2921+ 个：必须用批量登记，
		// 一次性改内存 + 只 persist 一次 manifest.json（否则每次都全量重写，卡顿）。
		// 同时把 kernel/initrd/stage2/treeinfo 一起塞进同一批，进一步收敛写盘。
		batch := make([]ManifestItem, 0, len(artifacts)+len(repoArtifacts))
		appendItems := func(list []Artifact) {
			for _, a := range list {
				rel, jerr := filepath.Rel(dir, a.Path)
				if jerr != nil || strings.HasPrefix(rel, "..") {
					continue
				}
				rel = filepath.ToSlash(rel)
				batch = append(batch, ManifestItem{
					Name: rel, Arch: "any", Version: "1", License: "self",
					Source: "iso-extract", ExpectedSHA256: a.SHA256, Kind: a.Kind,
					Present: true, VerifyStatus: "校验通过", Size: a.Size, OSKey: mediaOS,
				})
			}
		}
		appendItems(artifacts)
		appendItems(repoArtifacts)
		if err := m.AddOrUpdateBatch(batch); err != nil {
			_ = os.Remove(isoFull)
			s.diag.Inc(DiagISOReject)
			return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
		}
		// 覆盖导入在新产物全部登记成功后再剪旧条目：提取 / 落盘 / 仓库解包 /
		// 清单登记任一环节失败，都不得删除既有同 sha12 介质（DEF-3：先剪后验
		// 会在失败后留下缺介质的清单）。keep 为本轮新登记条目名集合，prune 只剪
		// 不在集合内的旧同名残留，不会误删本轮新产物。
		keep := make(map[string]bool, len(batch)+1)
		keep[isoRel] = true
		for _, it := range batch {
			keep[it.Name] = true
		}
		s.pruneStaleISOImages(m, dir, sha12, keep)
		// install.wim 卷清单预检：已落盘且非空时读 WIM 头资源表内的元数据 XML，把
		// Index/Name/Edition 回写该 wim 清单项。任何失败都静默降级（不阻断导入、
		// 不报错），清单不写 wim_volumes，页面/计划链路按「未预检」由 WinPE 兜底。
		for _, a := range artifacts {
			if a.Kind == "wim" && strings.EqualFold(a.Name, "sources/install.wim") {
				s.attachWIMVolumes(m, dir, sha12, path.Join("iso", sha12, a.Name))
				break
			}
		}
	}
	for _, a := range artifacts {
		entries = append(entries, ISOEntry{
			Name: a.Name, Kind: a.Kind, Size: a.Size, Sha256: a.SHA256,
			SHA12: sha12, OSKey: mediaOS,
		})
	}
	// ImportResult 无 warnings 字段（viewmodel.go 不在本批改动白名单内），
	// 告警并入已有 Summary（web 层 ImportSummary 直接展示），OK 语义不变。
	summary := "已导入"
	if wimRoute && wimInstallSkipped {
		summary = "已导入；警告：install.wim 未自动提取（UDF 目录中不可见、读取失败或超过体积上限），请手工放入 iso/" + sha12 + "/sources/，否则 WinPE 内 unattend 需自备安装源"
	}
	if debianTreeFiles > 0 {
		summary = fmt.Sprintf("已导入；Debian 安装树已解包 %d 个文件（%.1f MiB），本地仓库已签名（%s），preseed 将使用签名本地源",
			debianTreeFiles, float64(debianTreeBytes)/(1<<20), strings.Join(debianSuites, ","))
	}
	if repoTruncated {
		summary += fmt.Sprintf("；警告：仓库目录项超过 %d 上限，清单已被截断，缺失的 RPM 会导致装机时仓库 404，请换用包数更少的介质或拆分仓库", isoRepoMaxEntries)
	}
	return ImportResult{
		OK: true, Artifacts: entries, Summary: summary, Code: "",
		ReceivedBytes: size, VerifyMS: verifyMS, ExtractMS: extractMS,
		TotalMS: time.Since(tStart).Milliseconds(),
	}, nil
}

// isoDerivedKind 是 ISO 导入链路产物的统一 kind 白名单：
// kernel/initrd 是 iPXE 交付物，iso-image 是整盘安装源，
// stage2/treeinfo 是 RHEL 系解开的安装树标识（dracut 定位 stage2 必需），
// wim 是 Windows ISO 解出的 boot.wim / install.wim（落在 sources/ 子目录）。
// 展示、删除、重导清理三处共用同一口径，避免「清单里有但页面看不到/删不掉」。
func isoDerivedKind(kind string) bool {
	switch kind {
	case "kernel", "initrd", "iso-image", "stage2", "treeinfo", "wim":
		return true
	default:
		return false
	}
}

// isISOKind 是「按 iso/<sha12>/ 前缀清理时可删除」的完整 kind 集合：
// 展示面（ISOList）仍只用 isoDerivedKind 隐藏仓库项，但覆盖重导 / 删除 ISO
// 必须把 repodata / Packages 一并清掉，否则仓库孤儿会撑爆磁盘与清单。
func isISOKind(kind string) bool {
	return isoDerivedKind(kind) || kind == "repodata" || kind == "repo-package"
}

// isoSHA12FromName 从清单名 iso/<sha12>/... 提取 12 位小写十六进制目录前缀，
// 供删除 iso-image 时按前缀联清理仓库文件；格式不符返回 false。
func isoSHA12FromName(name string) (string, bool) {
	rest := strings.TrimPrefix(name, "iso/")
	if rest == name {
		return "", false
	}
	sha12, _, _ := strings.Cut(rest, "/")
	if len(sha12) != 12 {
		return "", false
	}
	for i := 0; i < len(sha12); i++ {
		c := sha12[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return "", false
		}
	}
	return sha12, true
}

// mediaSignals 是归类一台安装介质所需的结构化信号；结构特征（WIM / casper /
// treeinfo / stage2 / pxeboot 目录）为主，卷标 / 文件名 / treeinfo product 字段为辅，
// 文件名只作最后兜底，绝不只靠文件名猜测。
type mediaSignals struct {
	hasWIM        bool
	hasCasper     bool
	hasTreeinfo   bool
	hasStage2     bool
	kernelPXEBoot bool // 内核位于 images/pxeboot 或 isolinux 目录（RHEL 系特征）
	label         string
	fileName      string
	treeInfo      string // .treeinfo / .discinfo 正文（product / variant / family 字段）
}

// classifyMediaOS 按高置信信号归类介质目标 OS；无法可靠区分时返回空串（未归类），
// 交给显式选择 + 未归类告警兜底，绝不猜测造成介质错配。
//
// 归一口径：CentOS / RHEL / Oracle Linux / Rocky / Alma / Anolis 统一归 centos-rhel。
func classifyMediaOS(sig mediaSignals) string {
	blob := strings.ToLower(strings.Join([]string{sig.label, sig.fileName, sig.treeInfo}, " "))
	has := func(k ...string) bool {
		for _, kk := range k {
			if strings.Contains(blob, kk) {
				return true
			}
		}
		return false
	}

	switch {
	case sig.hasWIM || has("install.wim", "boot.wim", "windows", "win server", "win10", "win11"):
		return "windows"
	// 只认 casper 结构与 ubuntu/casper 发行版标识。不能把裸 "squashfs" 当
	// Ubuntu 特征：CentOS 7 等 Anaconda 介质的 .treeinfo 会列出
	// LiveOS/squashfs.img（RHEL 系只把它当 stage2），曾因此在 centos 分支
	// 之前被误判为 ubuntu，导致备料 T-101。
	case sig.hasCasper || has("ubuntu", "casper"):
		return "ubuntu"
	case has("debian", "debian gnu/linux"):
		return "debian"
	case has("opensuse", "open suse", "sles", "suse", "suse linux"):
		// SLES / openSUSE 的卷标、文件名、.treeinfo/content 常见这些关键词；
		// 必须在 centos-rhel 的 "enterprise linux" 之前判定，避免 SLES 被吞。
		return "suse"
	case has("kylin", "ukui", "麒麟", "银河麒麟"):
		return "kylin"
	case has("uos", "uniontech", "统信"):
		return "uos"
	// openEuler 单独成族：它的 .treeinfo family=openEuler、comps 只提供
	// gnome-desktop 组（没有 RHEL 的 gnome-desktop-environment 环境），
	// 不能继续伪装成 centos-rhel。只匹配完整 "openeuler"，不匹配裸 "euler"，
	// 避免把华为 EulerOS 等其它产品误吞进来。
	case has("openeuler"):
		return "openeuler"
	case has("centos", "rhel", "red hat", "redhat", "oracle", "rocky", "alma", "anolis", "enterprise linux"):
		return "centos-rhel"
	case sig.hasTreeinfo && sig.hasStage2 && sig.kernelPXEBoot:
		// Anaconda 安装树（treeinfo + install.img + pxeboot/isolinux 内核）：RHEL 系
		// 结构特征成立；卷标/文件名/树info 都没有发行版关键词时归 centos-rhel 大类。
		return "centos-rhel"
	}
	return ""
}

// classifyISOOS 由提取产物 + 仓库产物归纳结构信号（旧调用口径保留）。
func classifyISOOS(artifacts, repoArtifacts []Artifact) string {
	sig := mediaSignals{}
	scan := func(list []Artifact) {
		for _, a := range list {
			switch a.Kind {
			case "wim":
				sig.hasWIM = true
			case "treeinfo":
				sig.hasTreeinfo = true
			case "stage2":
				sig.hasStage2 = true
			case "kernel", "initrd":
				lower := strings.ToLower(a.Name)
				if strings.Contains(lower, "casper") || strings.Contains(lower, "squashfs") {
					sig.hasCasper = true
				}
			}
		}
	}
	scan(artifacts)
	scan(repoArtifacts)
	return classifyMediaOS(sig)
}

// isoSHA12FromRelName 从清单名 iso/<sha12>/... 提取 12 位目录前缀，供 ISOList
// 回填介质锁定键；格式不符返回空串。
func isoSHA12FromRelName(name string) string {
	rest, ok := strings.CutPrefix(name, "iso/")
	if !ok {
		return ""
	}
	sha12, _, _ := strings.Cut(rest, "/")
	if len(sha12) == 12 && validISOSha12(sha12) {
		return sha12
	}
	return ""
}

// backfillMediaOSKeys 对清单里 os_key 为空的介质分组按结构化信号就地重判；
// 判出非空归类则回写同组条目并一次持久化。幂等：已归类条目不动，无变化不落盘；
// 写盘失败不破坏原清单（沿用 manifest 原子写，内存视图优先）。
func (s *Service) backfillMediaOSKeys() {
	m, err := s.ensureManifest()
	if err != nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	groups := map[string][]int{}
	isoName := map[string]string{}
	for i := range m.Items {
		sha12 := isoSHA12FromRelName(m.Items[i].Name)
		if sha12 == "" {
			continue
		}
		groups[sha12] = append(groups[sha12], i)
		if m.Items[i].Kind == "iso-image" {
			isoName[sha12] = m.Items[i].Name
		}
	}
	changed := false
	for sha12, idxs := range groups {
		sig := mediaSignals{}
		for _, i := range idxs {
			it := m.Items[i]
			lower := strings.ToLower(it.Name)
			switch it.Kind {
			case "wim":
				sig.hasWIM = true
			case "treeinfo":
				sig.hasTreeinfo = true
			case "stage2":
				sig.hasStage2 = true
			case "kernel", "initrd":
				if strings.Contains(lower, "casper") || strings.Contains(lower, "squashfs") {
					sig.hasCasper = true
				}
				if strings.Contains(lower, "pxeboot") || strings.Contains(lower, "isolinux") {
					sig.kernelPXEBoot = true
				}
			}
		}
		if name, ok := isoName[sha12]; ok {
			sig.fileName = filepath.Base(name)
		}
		osKey := classifyMediaOS(sig)
		if osKey == "" {
			continue
		}
		for _, i := range idxs {
			if m.Items[i].OSKey == "" {
				m.Items[i].OSKey = osKey
				changed = true
			}
		}
	}
	if changed {
		m.persistLocked()
	}
}

// ISOList 列出已导入 ISO 与提取产物（E-62，只读清单，控制台恒可打开）。
// 放行 kernel / initrd / iso-image / stage2 / treeinfo / wim 六类：现场整盘安装源与
// stage2 此前被过滤，页面只看到 2 行而清单实际有更多项；六类都展示才能逐项
// 删除后重新导入。
// ISO 条目不进 ImportResult.Artifacts（避免污染 collectKernelPair 的配对），
// 但进入本清单（E-62 展示口径），二者刻意不同。
func (s *Service) ISOList() ([]ISOEntry, error) {
	m, err := s.ensureManifest()
	if err != nil {
		return []ISOEntry{}, nil // 清单暂不可用时按空态渲染（不产生系统错误）
	}
	s.backfillMediaOSKeys()
	out := make([]ISOEntry, 0)
	for _, it := range m.Items {
		if !isoDerivedKind(it.Kind) {
			continue
		}
		size := it.Size
		if size == 0 {
			// 清单不持久化 size（json:"-"），重启后靠落盘文件补齐；
			// 只读 stat，不参与任何完整性判定。
			if st, err := os.Stat(filepath.Join(s.cfg.AssetDir, filepath.FromSlash(it.Name))); err == nil && !st.IsDir() {
				size = st.Size()
			}
		}
		out = append(out, ISOEntry{
			RelName: it.Name,
			Name:    filepath.Base(it.Name), Kind: it.Kind,
			Size: size, Sha256: it.ExpectedSHA256,
			SHA12: isoSHA12FromRelName(it.Name), OSKey: it.OSKey,
		})
	}
	return out, nil
}

// isoPathWithinDir 判断 sub 是否严格位于 root 之内（删除落盘文件前的二次越界校验）。
// safeManifestName 已挡住 .. / 绝对路径，这里再做一次基于 Abs+Rel 的纵深防御。
func isoPathWithinDir(root, sub string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absSub, err := filepath.Abs(sub)
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(absRoot, absSub)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// DeleteISOResource 删除单个 ISO 资源（清单条目 + 落盘文件），供「删除后重新导入」。
// 安全边界：name 必须过 safeManifestName 且以 "iso/" 开头，
// 且清单项 kind ∈ {kernel,initrd,iso-image,stage2,treeinfo,wim} —— 只许删 ISO 导入产物，
// 绝不误删 boot/ / script/ / answer/ / menu/ 等只读前缀。
// 顺序：先 m.Remove（进程内 + 尽力持久化，保证清单先消失），再删落盘文件；
// 所有 ISO 产物同处 iso/<sha12>/，顺带 best-effort 删空的父目录。
// 任何失败统一归一为 CodeManifest，不新增错误码；文案由 web 层固定渲染。
func (s *Service) DeleteISOResource(name string) error {
	clean, ok := safeManifestName(name)
	if !ok || !strings.HasPrefix(clean, "iso/") {
		return NewErr(CodeManifest)
	}
	m, err := s.ensureManifest()
	if err != nil {
		return NewErr(CodeManifest)
	}
	it, found := m.Lookup(clean)
	if !found || !isoDerivedKind(it.Kind) {
		return NewErr(CodeManifest)
	}
	dir := m.dir
	if dir == "" {
		s.mu.RLock()
		dir = s.cfg.AssetDir
		s.mu.RUnlock()
	}
	full := filepath.Join(dir, filepath.FromSlash(clean))
	if !isoPathWithinDir(dir, full) {
		return NewErr(CodeManifest)
	}
	if rerr := m.Remove(clean); rerr != nil {
		return NewErr(CodeManifest)
	}
	// 落盘文件尽力删除：不存在视为已删；其它失败只记脱敏诊断，不回滚清单。
	// 清单条目消失是主目标；残留孤儿文件无害（可由下次同 sha12 导入覆盖）。
	if rerr := os.Remove(full); rerr != nil && !os.IsNotExist(rerr) {
		s.diag.Inc(DiagISOReject)
	}
	if isoDerivedKind(it.Kind) {
		parent := filepath.Dir(full)
		if parent != filepath.Clean(dir) {
			_ = os.Remove(parent) // 仅当目录为空才成功，best-effort
		}
	}
	// 删除整盘 ISO 时按 iso/<sha12>/ 前缀联删仓库文件 / 清单项（repodata、
	// repo-package 不在 ISOList 展示，无法逐项删除，必须随 ISO 一起清走）。
	if it.Kind == "iso-image" {
		if sha12, ok := isoSHA12FromName(clean); ok {
			s.pruneStaleISOImages(m, dir, sha12, nil)
			// repo/ 前缀不在清单管理范围内（repo/ 下的树是整盘导出，不登记条目），
			// 只靠上面的清单联删会把它整棵留下：一份 server ISO 就是 3.73 GB，
			// 删了 ISO 却还占着等同体积的仓库副本。这里按 sha12 目录名清掉。
			s.removeRepoSnapshot(dir, sha12)
		}
	}
	return nil
}

// pruneStaleISOImages 在新整盘 ISO 产物登记成功后（或删除 iso-image 时），按同一
// sha12 移除旧的 ISO 派生条目与落盘文件，包括 repo 项（repodata/repo-package），
// 实现「同一 ISO 覆盖导入」与「删除 ISO 清理仓库」，避免重复导入累积孤儿。
// 覆盖导入的调用点在 AddOrUpdateBatch 成功之后：失败路径不进本函数，既有条目
// 不被删除（DEF-3）。keep 为本轮新登记条目名集合（删除 ISO 时传 nil），集合内
// 的条目即使同前缀也保留，避免误删本轮新产物。
// 性能：整批在内存中过滤后只 persist 一次——逐个 m.Remove 会重写 manifest.json
// 数千次（2921 个 RPM），造成导入/删除灾难性卡顿。
func (s *Service) pruneStaleISOImages(m *Manifest, dir, sha12 string, keep map[string]bool) {
	prefix := "iso/" + sha12 + "/"
	kept := make([]ManifestItem, 0, len(m.Items))
	changed := false
	for _, it := range m.Items {
		if !isISOKind(it.Kind) || !strings.HasPrefix(it.Name, prefix) {
			kept = append(kept, it)
			continue
		}
		if keep[it.Name] {
			kept = append(kept, it)
			continue
		}
		full := filepath.Join(dir, filepath.FromSlash(it.Name))
		if !isoPathWithinDir(dir, full) {
			kept = append(kept, it) // 二次越界校验不通过：保留清单项，不删文件
			continue
		}
		_ = os.Remove(full)
		changed = true
	}
	if changed {
		m.Items = kept
		m.persistBestEffort()
	}
}

// removeRepoSnapshot 尽力删除 <AssetDir>/repo/<sha12>（NFS 只读仓库的整树副本）。
//
// 为什么必须单独清：repo/ 下的整树导出不登记清单条目，DeleteISOResource 的
// 清单联删覆盖不到它，删掉 ISO 后这份副本会一直占着整盘 ISO 级的磁盘
// （实机一份 server ISO 的仓库是 930 文件 / 3.73 GB）。
//
// 安全边界：sha12 必须过 isHex12（12 位小写 hex），且解析出的路径必须在
// AssetDir 内——两道校验都过才删，避免把外部输入拼进路径。
// 失败只记脱敏诊断，不回滚已成功的 ISO 删除。
func (s *Service) removeRepoSnapshot(dir, sha12 string) {
	if !isHex12(sha12) {
		return
	}
	root := filepath.Join(dir, "repo", sha12)
	if !isoPathWithinDir(dir, root) {
		return
	}
	if fi, err := os.Stat(root); err != nil || !fi.IsDir() {
		return
	}
	// NFS 服务端若仍持有该目录下的读句柄，Windows 会拒绝删除；此时保留残留，
	// 下次同 sha12 导入会整树覆盖，不影响功能。
	if err := os.RemoveAll(root); err != nil {
		s.diag.Inc(DiagISOReject)
		return
	}
	_ = os.Remove(filepath.Join(dir, "repo")) // 仅当 repo/ 已空才成功
}
