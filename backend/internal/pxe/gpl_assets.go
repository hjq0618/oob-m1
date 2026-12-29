package pxe

// gpl_assets.go —— E-67 GPL 引导镜像下载信息 + 用户自备导入回填（DEC-M4-03/05）。
//
// 红线（与 21_m4_api_contract.md §5.3 / 架构 §4.2 一致）：
//   - 二进制绝不编译进 exe、绝不伪造。随安装包分发时以旁置的 gpl-assets/ 目录
//     提供（bundled.go 启动时落盘并回填真实哈希），同步承担 GPLv2 的源码提供
//     义务（见分发包内 GPL-COMPLIANCE.txt）；也可由运维用官方地址替换。
//   - 导入是用户显式上传动作：写盘 + 重算 SHA256 + 回填 manifest.json 对应项
//     expected_sha256（杜绝"假绿"——只有用户真实上传的二进制才回填哈希）。
//   - 导入目标名受清单白名单约束（仅已声明的 gpl_binary 项），路径经
//     safeManifestName 校验，绝不接受任意路径 / 越权写盘。

import (
	"os"
	"path/filepath"
)

// GPLBinary 是需用户自备的 GPLv2 引导镜像官方下载信息（仅展示，不托管二进制）。
type GPLBinary struct {
	Name string // 清单内相对路径（boot/...）
	Arch string // 架构标识
	URL  string // 官方下载地址（纯文本参考，工具不分发其字节）
}

// MaxGPLBinaryBytes 用户自备 GPL 二进制大小上限（64 MiB，仅用于导入边界）。
const MaxGPLBinaryBytes int64 = 64 * 1024 * 1024

// GPLDownloadLinks 返回四个引导镜像的官方下载地址（固定值，纯参考）。
// 安装包通常已附带 gpl-assets/（见 bundled.go）；此处的地址用于：缺某个架构时
// 让运维可替换为最新官方版本，或核对随包文件来源。
// 注意历史上 x86_64 / arm64 的官方路径已变（原 https://boot.ipxe.org/ipxe.efi 与
// .../arm64/ipxe.efi 现在都 404），以下为可用路径。
func GPLDownloadLinks() []GPLBinary {
	return []GPLBinary{
		{Name: "boot/undionly.kpxe", Arch: "bios-x86", URL: "https://boot.ipxe.org/undionly.kpxe"},
		{Name: "boot/ipxe.efi", Arch: "uefi-x64", URL: "https://boot.ipxe.org/x86_64-efi/ipxe.efi"},
		// snponly.efi 只封装固件 SNP 驱动：VMware/服务器 e1000e、vmxnet3 下比
		// 完整驱动版 ipxe.efi 更可靠（完整版实测接管不到网卡），UEFI x64 NBP 首选。
		{Name: "boot/snponly.efi", Arch: "uefi-x64", URL: "https://boot.ipxe.org/x86_64-efi/snponly.efi"},
		{Name: "boot/ipxe-arm64.efi", Arch: "uefi-arm64", URL: "https://boot.ipxe.org/arm64-efi/ipxe.efi"},
		{Name: "boot/wimboot", Arch: "any", URL: "https://github.com/ipxe/wimboot/releases/latest"},
	}
}

// ImportGPLAsset 用户显式上传自备 GPL 引导镜像：写盘 + 重算 SHA256 +
// 回填 manifest.json 对应项 expected_sha256（DEC-M4-05 防假绿）。
// name 必须是清单中已声明的 gpl_binary 项（白名单），否则 T-76；
// 文件空 / 超限（MaxGPLBinaryBytes） → T-80；写盘 / 清单持久化失败 → T-76。
// 操作对资产目录与清单是显式、可逆的用户动作，不要求服务已启用，也不二次确认
// （与 E-61 ISO 导入同口径：用户上传自己合法持有的二进制）。
func (s *Service) ImportGPLAsset(name string, data []byte) (ImportResult, error) {
	s.mu.RLock()
	dir := s.cfg.AssetDir
	s.mu.RUnlock()

	m, err := s.ensureManifest()
	if err != nil {
		return ImportResult{Code: CodeManifest}, NewErr(CodeManifest)
	}
	it, ok := m.Lookup(name)
	if !ok || it.Kind != "gpl_binary" {
		s.diag.Inc(DiagTFTPReject)
		return ImportResult{Code: CodeManifest}, NewErr(CodeManifest)
	}
	if len(data) == 0 || int64(len(data)) > MaxGPLBinaryBytes {
		s.diag.Inc(DiagISOReject)
		return ImportResult{Code: CodeISOBad}, NewErr(CodeISOBad)
	}
	safe, ok := safeManifestName(name)
	if !ok {
		s.diag.Inc(DiagTFTPReject)
		return ImportResult{Code: CodeManifest}, NewErr(CodeManifest)
	}
	dest := filepath.Join(dir, filepath.FromSlash(safe))
	if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
		return ImportResult{Code: CodeManifest}, NewErr(CodeManifest)
	}
	if err := atomicWriteBytes(dest, data); err != nil {
		return ImportResult{Code: CodeManifest}, NewErr(CodeManifest)
	}
	sum := sha256Bytes(data)
	it.ExpectedSHA256 = sum
	it.Present = true
	it.VerifyStatus = "已就位"
	if err := m.AddOrUpdate(it); err != nil {
		return ImportResult{Code: CodeManifest}, NewErr(CodeManifest)
	}
	return ImportResult{
		OK:        true,
		Summary:   "已导入并回填 SHA256",
		Code:      "",
		Artifacts: []ISOEntry{{Name: filepath.Base(name), Kind: "gpl_binary", Size: int64(len(data)), Sha256: sum}},
	}, nil
}
