统一带外服务器管理工具
方案总结与开发提示词
IPMI + Redfish + iPXE 一体化集成方案 · 技术附录
版本：V1.0　|　日期：2026-11-11
密级：内部使用
目录
1. 方案总览与核心设计决策1
2. 分阶段开发路线图1
3. 最终功能清单（用户视角）1
4. 操作系统支持矩阵（含老版本）1
5. 开源集成与复用清单（含许可证、自研边界）1
6. 无真机测试策略1
7. 分阶段开发提示词（可直接执行）1
7.1 M1 基础与连接中心1
7.2 M2 IPMI 模块1
7.3 M3 Redfish 模块1
7.4 M4 iPXE 装机服务1
7.5 M5 厂商适配 + 批量编排 + 审计1
7.6 M6 多架构 / 国产 OS 构建与验证1
7.7 M7 文档与发布包1

1. 方案总览与核心设计决策
一句话目标：用 Go 编写单文件、免安装的可执行程序，内嵌 Web UI，将 IPMI、Redfish、iPXE 三类带外能力整合进同一个图形界面，覆盖跨厂商（主流 + 国内厂商）、跨操作系统（Windows / 主流 Linux / 国产 OS）、跨芯片架构（x64 / ARM64 / 龙芯 LoongArch / RISC-V 等）的服务器管理场景。
1.1 已确认的核心决策
=== TABLE ===
决策项 | 结论 | 理由
主体语言 | Go（单文件、零运行时依赖） | 真正免安装；原生跨 OS / 多架构；交叉编译成熟
GUI 形态 | 内嵌 Web UI（Go 本地 HTTP 服务 + 浏览器），可选升级 Fyne 原生窗口 | 无 GUI 库依赖，所有架构可跑；后端共用
开发策略 | 集成而非重写，最大化复用开源 | 自研量降至约 20–30%，风险与工期可控
验证策略 | 无真机下用仿真器 + 虚拟机验证约 85% | IPMI/Redfish 用仿真 BMC，iPXE 用 QEMU 虚拟机
OS 装机范围 | Ubuntu / CentOS / 麒麟 / 统信 / Windows（含较老版本） | iPXE 与 OS 无关；靠模板 + ISO 导入
=== END TABLE ===
1.2 真正需要自研的 4 块（价值核心）
协议层与引导服务由开源承担，自研集中在：① 统一图形控制台 / UX；② 厂商 Profile 适配层（归一化差异）；③ 批量编排引擎（流水线、并发、审计）；④ 单文件打包 + 凭据加密。
2. 分阶段开发路线图
共 7 个里程碑，每个阶段独立交付、独立可验证；前 6 阶段均可在无真机环境下完成开发与验证，真机仅在 M6 末做试点。
=== TABLE ===
阶段 | 目标 | 关键交付物 | 无真机验证方式 | 主要复用 OSS | 工作量
M1 | 基础与连接中心 | Web UI 脚手架、资产管理、凭据加密 | 启服务 / 导入 CSV / UI 跑通 | Go、Gin、modernc/sqlite、x/crypto | 中
M2 | IPMI 模块 | 电源 / 传感器 / SOL 控制台 | OpenIPMI ipmi_sim 联调 | ipmitool（内嵌）、goipmi | 中
M3 | Redfish 模块 | 发现 / 电源 / 日志 / 虚拟介质 | sushy-tools + DMTF mockup | gofish（DMTF） | 中
M4 | iPXE 装机服务 | 内置 DHCP/TFTP/HTTP + 镜像 + 脚本模板 | QEMU 虚拟机 PXE 装机 | Boots/pixiecore、pin/tftp、iPXE、wimboot | 高
M5 | 厂商适配 + 批量编排 + 审计 | 厂商 Profile、流水线、审计日志 | 用仿真器伪造集群跑流水线 | 自研为主 | 高
M6 | 多架构 / 国产 OS 构建与验证 | CI 矩阵、静态编译、真机试点 | QEMU 用户态跑各架构二进制；真机末段 | goreleaser | 中
M7 | 文档与发布包 | 用户手册、发布包 | 文档评审 / 包自检 | — | 低
=== END TABLE ===

> **里程碑口径注（A-M5-13 · 2026-11-14）**：**登录 / RBAC / 账号体系不属于任何已排期里程碑**。M6 严格按上表定义为「多架构 / 国产 OS 构建与验证」，不含登录能力；M5 审计表的 `actor_type` 四值枚举与 `op=login` 仅为「将来引入登录时可零 schema 迁移」的 **schema 预留**，不构成 M6 交付承诺。历史上 M5 安全裁定曾以「M6 登录」表述指代该预留，已按本注统一更正。
 
=== TABLE ===
每个阶段结束都应有可运行产物（单文件二进制 + 可演示功能），确保风险与进度随时可见。
=== END TABLE ===
3. 最终功能清单（用户视角）
=== TABLE ===
能力域 | 最终实现的功能
资产管理 / 连接中心 | 录入 / 导入（CSV）BMC 的 IP、协议、账号、厂商；分组、标签、搜索；凭据本地加密；连接状态探活
IPMI 控制 | 电源（开机 / 关机 / 重启 / 断电 / 复位）、机箱状态、温度 / 电压 / 风扇读数、FRU、用户管理、SOL 串口控制台、UID 指示灯、ipmitool 兜底私有命令
Redfish 管理 | 自动发现 /redfish/v1、电源 / 温度 / 健康、事件日志、BIOS / 启动项设置、虚拟介质挂载 ISO、固件升级、硬件库存清点
iPXE 网络装机 | 内置 DHCP + TFTP + HTTP 微服务；管理 iPXE 镜像；自动生成启动脚本与菜单（批量装麒麟 / CentOS / Windows 无人值守、硬件诊断、系统救援）；经 IPMI/Redfish 设 PXE 启动
批量任务 / 编排 | 对一组节点并行执行"重启 → PXE 装机 → 校验"流水线；可视化进度；失败重试 / 跳过
审计与安全 | 所有操作留痕（谁 / 哪台 / 何时 / 何动作 / 结果）；高危动作二次确认；最小权限建议
跨厂商适配 | 厂商 Profile（YAML）自动套用默认账号、Redfish 路径、OEM 命令模板；覆盖 Dell iDRAC、HPE iLO、Lenovo XCC/IMM、Supermicro、浪潮、华为 iBMC、新华三 HDM、中兴、曙光及 AMI MegaRAC 系
可观测 / 报告 | 节点健康总览看板、温度 / 功耗趋势、一键导出资产与操作报告（CSV / HTML）
=== END TABLE ===
4. 操作系统支持矩阵（含老版本）
=== TABLE ===
操作系统 | 引导方式 | 自动应答机制 | 老版本支持
Ubuntu | iPXE 加载 vmlinuz+initrd（HTTP） | 老版 preseed；20.04+ cloud-init autoinstall | ✅ 含 14.04 起（legacy + UEFI）
CentOS / RHEL 系 | 同上 | Kickstart（ks.cfg） | ✅ CentOS 5/6/7/8、Stream、Rocky/Alma
openEuler | iPXE 加载 images/pxeboot/vmlinuz+initrd.img（HTTP） | Kickstart（复用 el7plus 骨架；`@core` 最小系统，不提供图形桌面） | ✅ 20.03 LTS SP4 / 22.03 LTS SP4 / 24.03 LTS everything DVD 实测
银河麒麟 Kylin | Server V10 基于 CentOS；桌面基于 Ubuntu | 复用 Kickstart / preseed | ✅ 需用户提供对应 ISO
统信 UOS | 服务器版基于 Debian | preseed / 厂商应答 | ⚠️ 服务器版可行；消费 / 桌面版评估
Windows | iPXE → wimboot 加载 WinPE → unattend.xml | unattend.xml + SMB / HTTP 安装源 | ✅ 老到 Win7 / Server 2008/2012
=== END TABLE ===
 
=== TABLE ===
老版本可行性的关键：工具采用模板驱动 + ISO 自助导入，不捆绑任何版权介质；引导机制与 OS 版本无关，只需匹配对应应答模板与引导文件。极老 32 位 / 无 PXE 能力的系统不在范围；老 OS + 新硬件的驱动注入列为高级场景（二期）。
=== END TABLE ===
5. 开源集成与复用清单（含许可证、自研边界）
=== TABLE ===
能力层 | 复用组件 | 许可证 | 自研量
PXE / 引导服务 | Boots（Tinkerbell）/ pixiecore / dnsmasq（参考） | Apache-2.0 / GPLv2⚠️ | 薄封装
iPXE 固件 | iPXE 官方镜像 | GPLv2 | 仅打包为独立资源
TFTP / HTTP / DHCP | pin/tftp、net/http、纯 Go DHCP lib | BSD-3 / MIT | 几乎零
Redfish 客户端 | gofish（DMTF） | Apache-2.0 | 薄封装 + Profile
IPMI | ipmitool（内嵌）/ goipmi | BSD-3 / Apache-2.0 | 封装 + SOL 转发
Windows PXE | wimboot + WinPE | GPLv2 | 仅打包为独立资源
本地资产 / 凭据 | modernc/sqlite、x/crypto（age） | BSD-3 / BSD | 小（schema + 加密）
图形界面 | Go embed 前端（htmx）/ Fyne / Wails | MIT / Apache | 主要自研点
构建 / 测试 | goreleaser、sushy-tools、OpenIPMI ipmi_sim、QEMU | MIT / Apache / GPL | 几乎零
=== END TABLE ===
许可证红线：GPL 组件（iPXE、wimboot）必须作为独立资源文件分发 / 内嵌，绝不静态链接进主程序；避免内嵌 GPLv2 的 dnsmasq，优先纯 Go 引导组件；每个内嵌组件上线前逐一核对许可证。
6. 无真机测试策略
=== TABLE ===
模块 | 无真机可验证度 | 替代真机的开源工具
Redfish | 90% | sushy-tools（虚拟 BMC）+ DMTF mockup server
IPMI | 85% | OpenIPMI ipmi_sim + ipmitool 联调
iPXE | 100% | QEMU / KVM 虚拟机 PXE 启动
跨平台 / 多架构 | 100% | CI 矩阵编译 + QEMU 用户态跑各架构二进制
批量编排 / 审计 | 100% | 用仿真器伪造节点集群跑流水线
=== END TABLE ===
真机仅用于：厂商私有 OEM 差异、固件升级 / 虚拟介质真实副作用、底层硬件行为（SOL 乱码、风扇策略）。这些都可放到 M6 末由客户侧小批量试点。
7. 分阶段开发提示词（可直接执行）
以下 7 段提示词可直接复制到 AI 编程助手（如 Cursor / Claude / Codex / 通义灵码）中逐阶段执行。每段均含目标、技术栈、任务、验收标准与约束。
7.1 M1 基础与连接中心
=== TABLE ===
你是一名资深 Go 后端工程师。为"统一带外服务器管理工具"搭建 M1 阶段脚手架。
【目标】实现一个单文件 Go 程序，启动内嵌 Web UI（Gin + 原生 HTML/JS，无需前端构建工具），提供资产管理 / 连接中心功能。
【技术栈与复用】Go 1.22+；Gin（HTTP）；modernc.org/sqlite（纯 Go 无 CGO 本地资产库）；golang.org/x/crypto/argon2 + age 做凭据加密；前端用原生 HTML + htmx（BSD）最小化 JS。
【任务】
1. 项目结构：cmd/、internal/web、internal/asset、internal/cred。
2. Web 服务：首页仪表盘 + 资产列表页 + 新增 / 编辑资产表单。
3. 资产数据模型：ID、名称、BMC IP、协议(IPMI/Redfish)、厂商、账号、加密后的密码、分组、标签。
4. 凭据加密：密码用 argon2 派生密钥 + age 信封加密后入库；主密钥从本机密钥链 / 环境变量读取，绝不落明文。
5. CSV 批量导入 / 导出。
6. 用 //go:embed 内嵌前端静态资源，CGO_ENABLED=0 静态编译。
【验收】go build 产出单文件；启动后浏览器可增删改查资产；数据库中密码为密文；CSV 导入导出正常；无外部运行时依赖。
【约束】所有依赖必须 MIT/BSD/Apache 兼容；不提交任何硬编码口令；代码通过 go vet 与基础单测。
=== END TABLE ===
7.2 M2 IPMI 模块
=== TABLE ===
你是一名 Go 工程师，在 M1 的 Web 框架上扩展 IPMI 模块。
【目标】实现 IPMI 电源控制、传感器读取、SOL 串口控制台。
【技术栈与复用】优先内嵌 ipmitool 二进制（BSD-3）通过命令行调用并解析输出；可选 metal-stack/goipmi（纯 Go RMCP）封装常用操作；前端复用 M1 的 htmx 页面。
【任务】
1. IPMI 连接配置：从资产管理读取 IP / 账号 / 密码（解密后用于连接）。
2. 电源操作：开机 / 关机 / 重启 / 断电 / 复位，返回结构化结果。
3. 传感器：解析 sensor list，归一化为 名称 / 值 / 单位 / 状态。
4. SOL 控制台：通过 ipmitool -I lanplus sol activate 建立会话，前端以类终端展示，支持发送按键。
5. 提供 REST 接口 + Web 页面。
【验收】对接 OpenIPMI 的 ipmi_sim 仿真 BMC，能完成上述全部操作并正确解析；无真机下 85% 功能可验证。
【约束】口令来自解密后的凭据，不落盘；ipmitool 作为独立二进制随发布包分发（BSD 许可）；输出解析需容错不同厂商文本格式。
=== END TABLE ===
7.3 M3 Redfish 模块
=== TABLE ===
你是一名 Go 工程师，在既有框架上扩展 Redfish 模块。
【目标】实现 Redfish 自动发现、电源 / 温度、事件日志、虚拟介质挂载。
【技术栈与复用】使用 gofish（DMTF，Apache-2.0）作为 Redfish 客户端；前端复用 htmx。
【任务】
1. 自动发现：GET /redfish/v1，解析 ServiceRoot，构建资源树。
2. 电源与温度：读取 Chassis / System 的电源状态、温度、健康。
3. 事件日志：读取 LogService 条目并归一化展示。
4. 虚拟介质：实现 挂载 ISO / 卸载，调用 VirtualMedia 接口（用 sushy-tools 验证）。
5. 厂商 Profile 钩子：将 Redfish 路径差异抽象到 Profile，M5 再填充。
6. REST 接口 + Web 页面。
【验收】对接 sushy-tools 虚拟 BMC 与 DMTF mockup server，能完成发现 / 读状态 / 读日志 / 挂载虚拟介质；无真机下 90% 功能可验证。
【约束】所有 HTTP 调用带超时与重试；错误按厂商差异做归一化；不静态链接任何 GPL 组件。
=== END TABLE ===
7.4 M4 iPXE 装机服务
=== TABLE ===
你是一名 Go 工程师，实现本工具的 iPXE 网络装机核心。
【目标】内置 DHCP（可选）+ TFTP + HTTP 微服务，托管 iPXE 镜像并自动生成启动脚本与菜单。
【技术栈与复用】Boots（Tinkerbell, Apache-2.0）或 pixiecore 作为引导服务参考/裁剪；github.com/pin/tftp（BSD-3）作 TFTP；iPXE 官方镜像与 wimboot 作为 GPLv2 独立资源内嵌；QEMU 用于验证。
【任务】
1. 内置服务：启 DHCP（可选，分配 next-server 与 boot file）、TFTP（服务 undionly.kpxe / ipxe.efi / ipxe-arm64.efi）、HTTP（服务脚本与 ISO）。
2. 镜像管理：将 iPXE 镜像、wimboot 经 //go:embed 内嵌为独立资源。
3. 脚本生成：根据模板 + 变量（OS 类型、版本、IP、网关、应答文件）生成 ipxe 脚本与菜单。
4. 应答模板库：kickstart / preseed / autoinstall / unattend 各一份默认模板；支持"导入 ISO 自动提取 vmlinuz/initrd/wim"。
5. 联动：调用 M2/M3 的接口把目标设为"下次 PXE 启动"。
【验收】用 QEMU 虚拟机 PXE 启动，从本工具拉取 ipxe.efi 与脚本，完成一次 Ubuntu 20.04 + CentOS 7 的自动装机（无真机 100% 可验证）。
【约束】GPL 组件仅作独立资源分发，不静态链接；脚本与镜像支持签名校验防篡改；UEFI Secure Boot 提供"关闭 SB 引导"与"签名镜像"两条路径。
=== END TABLE ===
7.5 M5 厂商适配 + 批量编排 + 审计
=== TABLE ===
你是一名 Go 工程师，补齐跨厂商适配、批量编排与审计。
【目标】用厂商 Profile 归一化差异，实现批量流水线编排与全量审计日志。
【技术栈与复用】复用 M1–M4 的 IPMI/Redfish/iPXE 接口；Profile 用 YAML；编排用 Go goroutine + errgroup；审计写入 sqlite。
【任务】
1. 厂商 Profile：YAML 定义默认账号、Redfish 根路径、OEM 命令模板、特殊字段；工具按厂商自动套用；绝不硬编码口令。
2. 批量编排：对节点组并行执行"重启 → PXE 装机 → 上线校验"等流水线；并发控制、失败重试 / 跳过、进度可视化。
3. 审计日志：记录 操作人 / 目标 / 时间 / 动作 / 结果；高危动作二次确认。
4. 覆盖厂商：Dell iDRAC、HPE iLO、Lenovo XCC/IMM、Supermicro、浪潮、华为 iBMC、新华三 HDM、中兴、曙光、AMI MegaRAC 系，预留扩展点。
【验收】用仿真器伪造 10 台异构节点集群，跑通一条完整批量装机流水线并生成审计报表；无真机 100% 可验证。
【约束】Profile 只含"默认示例 + 改密提示"；所有差异通过配置而非代码分支处理；操作必须留痕。
=== END TABLE ===
7.6 M6 多架构 / 国产 OS 构建与验证
=== TABLE ===
你是一名 Go / DevOps 工程师，负责跨平台多架构构建与验证。
【目标】产出各平台单文件可执行程序，并在国产 OS 与多架构上验证。
【技术栈与复用】goreleaser（MIT）跑 GOOS/GOARCH 矩阵；CGO_ENABLED=0 纯静态编译；QEMU 用户态跑各架构二进制做冒烟。
【任务】
1. 构建矩阵：windows/amd64、linux/amd64、linux/arm64、linux/loong64（龙芯）、linux/mips64le、linux/riscv64。
   > 注（2026-11-14 修订）：V1.0 实际构建矩阵为 **6 目标**——windows/amd64、windows/arm64、linux/amd64、linux/arm64、linux/loong64、linux/riscv64。`linux/mips64le` 因嵌入的 `modernc.org/sqlite@v1.29.10` 不支持该架构（交叉编译报 `undefined: sqlite3_index_constraint`）已移除；`windows/arm64` 为 V1.0 新增。最终以 `docs/32_release_permit_v1.md §2.2.1` 为准。
2. 静态化：CGO_ENABLED=0；必要时 musl 静态，规避 glibc 差异；验证银河麒麟 / 统信 UOS / openEuler / 龙蜥。
3. 冒烟：每个产物跑 --version + 启 Web 服务 + /health；QEMU 用户态验证 arm64/loong64 二进制可启动。
4. 发布包：内含 iPXE 镜像与 wimboot 的发布包；签名与校验。
5. 真机试点：在 M6 末借客户环境对 1–2 台真机做差异与副作用校验。
【验收】所有目标平台产出可运行单文件；国产 OS 与多架构冒烟通过；发布包自检无误。
【约束】申威 SW64 上 Go 官方支持有限，可暂跳过并标注；GPL 资源保持独立分发。
=== END TABLE ===
7.7 M7 文档与发布包
=== TABLE ===
你是一名技术文档工程师，整理交付物。
【目标】产出用户手册与最终发布包说明。
【任务】
1. 用户手册：安装（拷贝即用）、连接配置、资产管理、IPMI/Redfish 操作、iPXE 装机（含各 OS 模板说明）、批量任务、审计导出。
2. 厂商 Profile 配置说明：字段含义、如何新增厂商。
3. 发布包 README：支持平台矩阵、校验和、已知限制（老 OS + 新硬件驱动注入、UOS 消费版评估等）。
4. 运维与排错：常见错误、日志位置、安全建议。
【验收】文档可被非开发人员照做完成一次完整装机；与 M1–M6 功能一致。
【约束】不泄露任何默认口令明文；标注 GPL 组件的分发方式以符合许可证。
=== END TABLE ===
