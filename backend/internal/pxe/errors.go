// Package pxe 实现 M4 iPXE 装机服务（DEC-M4-01~06）。
//
// 设计红线（与 M2/M3 同形态，见 docs/20_m4_architecture.md）：
//   - 纯标准库，零新增 Go 模块依赖；
//   - 业务错误只返回 T-xx 错误码，文案由 internal/web/texts.go 统一渲染；
//     pxe 包绝不输出 HTML / 用户输入值 / 路径 / BMC 原文 / 密钥；
//   - 内部凭据解密零调用点：本包绝不 import internal/cred，绝不调用
//     Decrypt / CredentialOf（MTC-10 静态扫描）。
//   - 日志只记 action / result / code / duration_ms 与脱敏计数。
package pxe

import "errors"

// M4 业务错误码（T-70~T-86，固定文案见 21_m4_api_contract.md §7，零插值）。
// 复用 M1：T-11 / T-12 / T-22 / T-41 由 web 层处理；此处 CodeGeneric 兜底为 T-22。
const (
	CodeDisabled      = "T-70" // 装机服务未启用
	CodeStartFail     = "T-71" // 监听启动失败 / 已开监听须全回滚
	CodeDHCPMalformed = "T-72" // DHCP 畸形报文（仅管理面诊断汇总口径）
	CodeTFTPReject    = "T-73" // TFTP 清单外 / 路径非法（诊断口径）
	CodeTFTPTimeout   = "T-74" // TFTP 重传耗尽 / 超时（诊断口径）
	CodeHTTPReject    = "T-75" // HTTP 清单外 / 路径穿越（诊断口径）
	CodeManifest      = "T-76" // 清单缺文件 / SHA256 不符 / 清单项非法
	CodeGPLMissing    = "T-77" // GPL 引导资源缺失（告警，不阻断启用）
	CodeScript        = "T-78" // 脚本/菜单变量非法 / 占位符未替换
	CodeTemplate      = "T-79" // 应答模板缺失 / 渲染失败
	CodeISOBad        = "T-80" // ISO 非 ISO9660 / 损坏 / 超限 / 路径非法
	CodeKernelMissing = "T-81" // 未找到内核 / WIM 提取不做
	CodeBootLink      = "T-82" // 联动下发失败（能力未就绪 / 通道不可用 / 脱敏）
	CodeTaskNotFound  = "T-83" // 装机任务不存在或已过期
	CodeTaskTimeout   = "T-84" // 任务长时间无引导事件
	CodeConfig        = "T-85" // 配置非法（地址 / 端口 / DHCP 模式 / 主 Web 绑定）
	CodeDistIntegrity = "T-86" // 分发前完整性校验失败 / HMAC 密钥非法
	CodeNextServer    = "T-87" // next_server 未配置且 bind=0.0.0.0，无法推断下发的 Option 66 地址
	CodeOSMissing     = "T-88" // 未提供目标操作系统（方案与表单都没有），无法生成引导链
	CodeOSUnsupported = "T-89" // 目标操作系统不在支持列表（麒麟/CentOS·RHEL/Ubuntu/UOS/Windows）
	// CodeOSMediaMismatch：ISO 模板声明的 os_key 与本次请求的目标操作系统不一致。
	CodeOSMediaMismatch = "T-101"
	// CodeDHCPModeInvalid：dhcp_mode 不在 standalone / proxy / off 白名单内。
	// T-102（从 T-85 拆出，字段 dhcp_mode）。
	CodeDHCPModeInvalid = "T-102"
	// CodePlanOSAnswerMismatch：方案声明的 target_os 与应答模板正文 target_os 不一致。
	// T-103（从 T-85 拆出，字段 target_os）。
	CodePlanOSAnswerMismatch = "T-103"
	// CodeOSVersionSpace：os_version 含空白字符（版本名必须用连字符等安全字符，
	// 如 V10 SP3 应写为 V10-SP3）。T-104（从 T-85 拆出，字段 os_version）。
	CodeOSVersionSpace = "T-104"
	// CodeMediaNoMatch：当前目标 OS 没有任何已导入且 os_key 匹配的安装介质。
	CodeMediaNoMatch = "T-105"
	// CodeImageIndexOutOfRange：所选 Windows 镜像索引（/index:）超出该介质
	// install.wim 卷清单（WIM 元数据 XML 预检得到的 Index 范围）。清单未预检
	// 成功时不抛此码，交由 WinPE 兜底（见 wimvol.go ValidateWIMIndex）。
	CodeImageIndexOutOfRange = "T-107"
	// 阶段 3 准入清单（②）新增错误码，文案见 web/texts.go。
	// CodeAdmissionFull：准入清单已满（上限 30 台），需先删掉一台再加。
	CodeAdmissionFull = "T-108"
	// CodeAdmissionLocked：该台已下发装机计划（有在跑任务），锁定后不可修改 / 删除，
	// 需先在 ⑤ 终止任务。
	CodeAdmissionLocked = "T-109"
	// CodeAdmissionNotFound：准入清单里没有这台机器（可能已删除或被释放）。
	CodeAdmissionNotFound = "T-110"
	// CodeAdmissionMACImmutable：MAC 是准入身份，不允许修改；换机请删除后重新登记。
	CodeAdmissionMACImmutable = "T-111"
	// CodePoolUnset：地址池不可用（监听地址为空或非法，推导不出同 /24 段）。
	// 与「清单已满」区分开，避免把「没配置」误报成「加满了」。
	CodePoolUnset = "T-112"
	// CodeAnswerFormatOSMismatch：纯文本应答模板声明的格式与方案目标 OS 不兼容
	// （preseed 只能喂 Ubuntu 的 d-i，kickstart 在 Ubuntu 没有链路）。模板本身与 OS 无关，
	// 因此只在「方案 + 模板」合成引导链时按显式格式校验，绝不按 OS 反推格式。
	CodeAnswerFormatOSMismatch = "T-113"
	// 驱动库（第 3/5 项）：上传 / 结构校验 / 整包删除的错误码，文案见 web/texts.go。
	// CodeDriverNoFile：未选择驱动包文件，或文件不可读。
	CodeDriverNoFile = "T-114"
	// CodeDriverUnpack：驱动包压缩格式不支持或解包失败（仅支持 .zip / .cab）。
	CodeDriverUnpack = "T-115"
	// CodeDriverNoINF：包内没有 .inf，无法作为驱动包。
	CodeDriverNoINF = "T-116"
	// CodeDriverNoSYS：包内没有 .sys，drvload / DISM 无从加载。
	CodeDriverNoSYS = "T-117"
	// CodeDriverTooLarge：包总体积超过注入上限（64 MB）。
	CodeDriverTooLarge = "T-118"
	// CodeDriverInUse：该包正被在跑任务使用（上次备料已注入），不能删除。
	CodeDriverInUse = "T-119"
	// CodeDriverExists：同名驱动包已存在。
	CodeDriverExists = "T-120"
	// CodeDriverName：驱动包名非法（仅允许单段 [A-Za-z0-9._-]，最长 64）。
	CodeDriverName = "T-121"
	// CodeDriverNotFound：驱动包不存在（可能已删除）。
	CodeDriverNotFound = "T-122"
	// CodeDriverLibIO：驱动库目录不可读写（资产目录未配置或权限不足）。
	CodeDriverLibIO = "T-123"
	// CodeMediaVersionMissing：介质没有版本记号（未检出且未补版本），无法生成
	// 菜单标题 / 应答世代分支。T-124：系统版本的唯一来源改为介质后，这里 fail-closed，
	// 绝不回落默认值（如 24.04）。
	CodeMediaVersionMissing = "T-124"
	// CodeMediaVersionInvalid：人工补版本的版本记号非法（空值、含非法字符、超长）。
	// T-125；含空白字符仍走 T-104（提示用连字符）。
	CodeMediaVersionInvalid = "T-125"
	// CodeDebianBootVersionMismatch：Debian netboot 引导件内核版本与安装树里的
	// 驱动模块 udeb 版本不一致。T-129：d-i 按内核版本加载 *-modules-<ver>-di，
	// 不匹配会在 “Load installer components” 阶段直接失败，必须在替换入口拦下。
	CodeDebianBootVersionMismatch = "T-129"
	// 分区 × 固件能力矩阵（P1，设计 §五）：能力状态与策略拒绝分开。
	// T-130：X 不支持（目标系统/安装器/固件本身没有这个能力），永久拒绝。
	CodePartitionUnsupported = "T-130"
	// T-131：N 未实现（目标系统能做到、产品还没写），可排期解除。
	CodePartitionUnimplemented = "T-131"
	// T-132：站点要求“仅已验证”（require_verified=true），该格为 U。
	CodePartitionUnverified = "T-132"
	// T-133：advanced 分区无法推断固件，必须显式声明（firmware=auto 不允许）。
	CodePartitionAdvancedAuto = "T-133"
	// T-134：磁盘容量不足或低于该族最小要求（需 disk_size_gb）。
	CodePartitionCapacity = "T-134"
	// T-135：运行期固件与声明不一致，安装被拒绝启动（目标机引导期）。
	CodePartitionFirmwareMismatch = "T-135"
	// T-136：内部兜底：族 × 模式 × 固件组合未定义（防漏格）。
	CodePartitionUndefined = "T-136"
	// T-137：Debian 安装树缺少存储驱动 udeb 闭包（sata/scsi/ata 及依赖），
	// 安装器会看不到块设备；导入阶段 fail-closed，不允许带缺陷入树。
	CodeDebianDIStorageMissing = "T-137"
	// T-138：UEFI + advanced 手写片段里没有 EFI 系统分区（无 /boot/efi、efi、esp
	// 关键行）。片段几何由用户自负，漏写 ESP 时备料阶段不会失败，要到安装器
	// grub 阶段才炸，故在此做存在性弱校验提前拦下。
	CodePartitionAdvancedNoESP = "T-138"
	// T-139：autoinstall 渲染出的 curtin 存储段不满足安装器硬性要求——
	// ptable 只认 msdos/gpt（kickstart 语义的 mbr 会 KeyError），且 UEFI
	// 必须有带 grub_device: true 并挂到 /boot/efi 的分区。渲染后自检，
	// 不合格直接拒绝下发，避免装到一半才炸。
	CodePartitionCurtinStorage = "T-139"
	// T-140：自定义分区几何与该固件的磁盘格式不兼容——MBR 最多 4 个主分区，
	// 超过时 diskpart 会在 clean 之后才失败（盘已擦），故在备料阶段拒绝。
	CodePartitionGeometry = "T-140"
	// T-141：Windows 装机未提供产品密钥。发布版 install.wim 不带密钥时首启
	// OOBE 必定停在「现在该输入产品密钥了」，而跳过该页会把系统留在半 OOBE
	// （2026-12-03 整机实测：能设口令但登不进桌面）。密钥只能由方案/模板提供，
	// 备料阶段 fail-closed，不让「能备料、装到一半卡住」的假绿流到现场。
	CodeWinProductKeyMissing = "T-141"
	CodeGeneric              = "T-22" // 通用脱敏错误（缺省）
)

// BootPairDetail 是 Debian netboot ↔ 安装树版本配对失败时随错误返回的“事实”，
// 仅供 web 层拼人话提示：只含内核版本串与安装树版本串，不含路径、文件名或凭据。
type BootPairDetail struct {
	// Kind 说明哪一处不一致：initrd（上传的 initrd 与声明内核不同）/
	// declared（声明版本与安装树模块不符）/ tree（安装树里找不到模块）。
	Kind string
	// NetbootVersion 是本次声明/上传的 netboot 内核版本（可能为空）。
	NetbootVersion string
	// InitrdVersion 是从 initrd 反推的真实内核版本（可能为空）。
	InitrdVersion string
	// TreeVersions 是安装树 pool 里实际存在驱动模块的版本。
	TreeVersions []string
}

// PXEError 携带 T-xx 业务错误码，供 web 层 AsCode → 固定文案 Toast（D-05：200 + Toast）。
// 刻意不携带任何底层 error / 输入值 / 路径，避免泄漏。
type PXEError struct {
	Code string
	// Boot 仅在 Debian 引导件配对失败时非空；版本串属机器事实，不含敏感信息。
	Boot *BootPairDetail
}

func (e *PXEError) Error() string { return "pxe operation failed: " + e.Code }

// NewErr 返回 *PXEError{Code: code}。code 必须是上面的常量之一。
func NewErr(code string) error { return &PXEError{Code: code} }

// newBootErr 返回带版本事实的 T-129，供页面直接展示两边版本。
func newBootErr(d BootPairDetail) error {
	if d.Kind == "" {
		d.Kind = "declared"
	}
	return &PXEError{Code: CodeDebianBootVersionMismatch, Boot: &d}
}

// AsBootPair 取出配对失败的事实；非配对错误返回 nil。
func AsBootPair(err error) *BootPairDetail {
	var pe *PXEError
	if errors.As(err, &pe) {
		return pe.Boot
	}
	return nil
}

// AsCode 提取 PXEError 的错误码，缺省回退通用脱敏文案 T-22。
func AsCode(err error) string {
	var pe *PXEError
	if errors.As(err, &pe) {
		return pe.Code
	}
	return CodeGeneric
}
