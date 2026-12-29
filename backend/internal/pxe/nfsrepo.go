// nfsrepo.go —— casper（Ubuntu/Kylin 桌面系）的 NFS 只读仓库准备与引导参数。
//
// 背景（2026-11-21 实测 + 源码取证）：
//   - casper 1.498 的 netboot=url 会把整盘 ISO wget 进 initramfs 的 tmpfs，
//     内存需求 = 2×ISO，4 GB 机器装 5.78 GB Desktop ISO 必然失败；
//   - casper 的 do_netmount() 另有 netboot=nfs 分支，用 nfsmount -o nolock -o ro
//     挂载后只要求 <mountpoint>/casper/*.squashfs 存在，不再下载整盘；
//   - 因此只需把 ISO 里的 casper/filesystem.squashfs 抽出来做成只读仓库。
//
// 导出根约定：NFS 服务导出 <AssetDir>/repo，客户端路径为 /<sha12>，其下保留
// 整张 ISO 的目录树（casper/ 各分层 squashfs、.disk/、pool/、dists/…）。
//
// 为什么是整树而不是单个 filesystem.squashfs：Ubuntu 24.04 起 casper 目录
// 不再有单一 filesystem.squashfs，改为一组 minimal.*.squashfs 分层镜像
// （install-sources.yaml 里 type: fsimage-layered），且 subiquity 还要从
// pool/ 与 dists/ 取安装包；只导单文件会缺件。整树导出磁盘占用≈ISO 大小，
// 但目标机只按页读取，不把整盘拉进内存，这才是 4 GB 机器的解法。
package pxe

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// CasperRepo 描述一份已就绪的 casper 仓库。
type CasperRepo struct {
	SHA12    string // 整盘 ISO 的 sha256 前 12 位（目录名）
	Root     string // 仓库目录：<repoBase>/<sha12>
	Squashfs string // 实际落盘的 squashfs 路径
	Bytes    int64  // squashfs 字节数
}

// RepoBaseDir 返回仓库根目录（NFS 导出根）。
func RepoBaseDir(assetDir string) string {
	return filepath.Join(assetDir, "repo")
}

// CasperRepoReady 报告某 ISO 的 casper 仓库是否已就绪：<repoBase>/<sha12>/casper
// 下至少存在一个非空 .squashfs 层（24.04 起没有单一 filesystem.squashfs）。
func CasperRepoReady(assetDir, sha12 string) (CasperRepo, bool) {
	if sha12 == "" {
		return CasperRepo{}, false
	}
	return casperRepoReadyAt(filepath.Join(RepoBaseDir(assetDir), sha12))
}

// casperRepoReadyAt 在给定仓库根上做就绪判定（Prepare 内部复用，避免二次拼路径）。
func casperRepoReadyAt(root string) (CasperRepo, bool) {
	sha12 := filepath.Base(root)
	layers, _ := filepath.Glob(filepath.Join(root, "casper", "*.squashfs"))
	var best string
	var bestSize int64
	for _, p := range layers {
		fi, err := os.Stat(p)
		if err != nil || fi.IsDir() || fi.Size() <= 0 {
			continue
		}
		if fi.Size() > bestSize {
			best, bestSize = p, fi.Size()
		}
	}
	if best == "" {
		return CasperRepo{}, false
	}
	// Bytes 报整树占用而不是最大 squashfs 层大小：一键装机摘要要告诉现场
	// 「仓库占了多少磁盘」。只报最大层时，3.73 GB 的整树会被说成 776 MB，
	// 运维据此估算 AssetDir 空间必然偏差。Squashfs 仍指向最大层，作为就绪标志。
	return CasperRepo{SHA12: sha12, Root: root, Squashfs: best, Bytes: dirTotalBytes(root)}, true
}

// dirTotalBytes 累加目录树下所有常规文件的字节数（不跟随符号链接）。
// 遍历失败一律忽略：这是展示口径，不该让就绪判定失败。
func dirTotalBytes(root string) int64 {
	var total int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if fi, e := d.Info(); e == nil && fi.Mode().IsRegular() {
			total += fi.Size()
		}
		return nil
	})
	return total
}

// PrepareCasperRepo 把整张 ISO 的 Joliet 目录树导出到 <repoBase>/<sha12>/，
// 供 NFS 只读导出。返回最大的那个 squashfs 层作为就绪标志。
// 任一步失败返回 T 码错误；已写出的文件保留（下次导入会整树覆盖）。
func PrepareCasperRepo(isoPath, repoBase, sha12 string, max int64) (CasperRepo, error) {
	isoPath = strings.TrimSpace(isoPath)
	if isoPath == "" || sha12 == "" {
		return CasperRepo{}, NewErr(CodeISOBad)
	}
	f, err := os.Open(isoPath)
	if err != nil {
		return CasperRepo{}, NewErr(CodeISOBad)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil || fi.Size() <= 0 {
		return CasperRepo{}, NewErr(CodeISOBad)
	}
	v, err := ParseISO9660(f, fi.Size())
	if err != nil {
		return CasperRepo{}, NewErr(CodeISOBad)
	}
	if !v.HasCasperSession() {
		return CasperRepo{}, NewErr(CodeKernelMissing)
	}

	root := filepath.Join(repoBase, sha12)
	total, err := v.ExportISOTo(root, max)
	if err != nil {
		return CasperRepo{}, err
	}
	repo, ok := casperRepoReadyAt(root)
	if !ok {
		return CasperRepo{}, NewErr(CodeISOBad)
	}
	repo.Bytes = total
	return repo, nil
}

// CasperNFSArgs 生成 casper 的内核参数片段（不含前导空格）。
// server 是服务端 IPv4；port 是 NFS/MOUNT 共用端口（仅用于 portmap 应答，不再
// 写进 nfsroot）。
//
// 关键坑（2026-11-21 实机取证）：nfsroot 里绝不能带 ",选项"。casper 把整串原样
// 交给 klibc 的 nfsmount，而它只按第一个冒号切分 server，剩下的（含
// ",nfsvers=3,proto=tcp,port=2049"）会被当作导出路径发给 MOUNT MNT，服务端只能
// 回 No such file or directory。实测日志：
//
//	nfs mount rejected: dirpath="/c2e6f4dc37ac,nfsvers=3,proto=tcp,port=2049,mountport=2049"
//
// 所以这里只写 server:/dir，协议与端口全部交给 portmap(111) 协商 —— 这也是本
// 服务端同时提供 portmap 与 UDP NFS 的原因。
func CasperNFSArgs(server, sha12 string, port int) string {
	_ = port
	return fmt.Sprintf("netboot=nfs nfsroot=%s:/%s", server, sha12)
}

// casperNFSMaskArgs 是 NFS 仓库装机的默认内核参数（不含前导空格）。
//
// 两条都是 2026-11-21 实机定稿的必需项，缺任一条都装不完：
//   - NetworkManager*：live 层的 NM 会接管网卡并在装机过程中打断 NFS root
//     连接；mask 掉后 boot 才能从「卡在 snap.seeded + udevd blocked」推进到
//     local-fs.target。
//   - casper-md5check：casper 会对整棵仓库做全量 MD5，制造海量随机读，
//     boot 阶段就要多等数分钟且极易把连接拖死。
//
// 不要在这里加 systemd-networkd*：subiquity 的 Network/apply_config 依赖
// netplan → networkd，mask 掉会直接失败（"returned non-zero exit status 1"）。
const casperNFSMaskArgs = "systemd.mask=NetworkManager.service" +
	" systemd.mask=NetworkManager-wait-online.service" +
	" systemd.mask=casper-md5check.service"

// writeRepoAutoinstall 把本次下发的 autoinstall 答案同步写到安装介质根
// （<assetDir>/repo/<sha12>/autoinstall.yaml）。
//
// 为什么必须同步而不是只靠 ds=nocloud-net：Canonical 的数据源优先级里，
// 介质根（与 casper/ 同级）高于 cloud-config 的 NoCloud；介质根一旦留着上一次
// 的答案，就会静默盖掉本次动态答案。实机踩过：残留文件仍带
// packages: [ubuntu-desktop] 与 set-name: all，后者把承载 NFS root 的网卡改名，
// 安装当场停死。
//
// 只处理 autoinstall 产物；首行 #cloud-config 是 cloud-config 数据源专用标识，
// 介质根不按 cloud-config 解析，写之前去掉避免歧义。
func writeRepoAutoinstall(assetDir, sha12 string, answer []byte) error {
	if len(answer) == 0 || !isHex12(sha12) {
		return nil
	}
	text := string(answer)
	if !strings.Contains(text, "autoinstall:") {
		return nil
	}
	text = strings.TrimPrefix(text, "#cloud-config\n")
	return atomicWriteBytes(filepath.Join(assetDir, "repo", sha12, "autoinstall.yaml"), []byte(text))
}

// desktopISOOnNFS 判定本次下发的整盘介质是否为 Ubuntu 桌面版。
//
// 为什么需要：desktop ISO 能通过 NFS rootfs 引导到 GNOME 桌面，但它的图形
// 安装器 ubuntu-desktop-bootstrap 会永久停在「Preparing Ubuntu…」（8 GB 内存
// 复测同一位置），装不出系统。结果是菜单点了、屏也亮了，用户直到几十分钟后
// 才发现什么都没装。
//
// 判据优先级：
//  1. 仓库根的 casper/install-sources.yaml 里的 variant（最权威：桌面 24.04 是
//     fsimage-layered 层式清单，variant: desktop；server 是 variant: server）；
//  2. ISO 文件名含 desktop（仓库尚未导出时的兜底，名字可能被用户改过，只作兜底）。
//
// 注意：这里只判「桌面介质」，不判产品是否允许选它——是否允许由上层决定，
// 本函数只负责把事实说准，绝不替用户拦截。
func desktopISOOnNFS(assetDir, sha12, isoName string) bool {
	if isHex12(sha12) {
		p := filepath.Join(assetDir, "repo", sha12, "casper", "install-sources.yaml")
		if b, err := os.ReadFile(p); err == nil {
			lower := strings.ToLower(string(b))
			if strings.Contains(lower, "variant: desktop") {
				return true
			}
			if strings.Contains(lower, "variant: server") {
				return false
			}
		}
	}
	return strings.Contains(strings.ToLower(filepath.Base(isoName)), "desktop")
}

// isHex12 校验 sha12 形态，防止把外部输入直接拼进仓库路径（路径穿越）。
func isHex12(s string) bool {
	if len(s) != 12 {
		return false
	}
	for _, r := range s {
		if (r < '0' || r > '9') && (r < 'a' || r > 'f') {
			return false
		}
	}
	return true
}
