# 变更记录（CHANGELOG）

> 本文件记录 2026-11-21 至 2026-11-29 各轮改动，每条写「问题 → 改法 → 验证」。
> 口径：**已修** = 有页面/接口/日志/屏幕原文且在新二进制上复现通过；**部分** = 主路径可用但真实入口仍有缺口；**未修** = 明确不做或做不通，全部单列，不用推测代替结论。
> 当前阶段版本：`v0.1.20261129`（exe 19,054,080 B，SHA256 `25144D572A7ACFFD22650C9AB4228CDC109108747B0B2903CF2580612B1142B4`）。
> 验证基线：`go build ./...` / `go vet ./...` exit 0，全量 `go test ./... -count=1` 全绿（13 包）+ 空库冒烟 `GET /login=200` + 本轮 live 掩码表单闭环。
> 逐条证据见 `docs/reports/`（26 份报告，`OOB-M1_历史测试记录总账.md` 为归并版）。

---

## 一、R0 基础链路（2026-11-21 ~ 11-22）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| 1 | CentOS yum 只取 RPM 头部，服务端忽略 `Range` 回 200 全量，客户端 RST 后无限重试 | HTTP 层实现 `Range` 语义 | BIOS/UEFI 各 500+ 包装完进桌面 |
| 2 | iPXE 脚本 `iseq` 比较失败会中止整段脚本，BIOS 链路断 | 菜单改带 `\|\|` 兜底 / 分支化 | BIOS 链路复通 |
| 3 | UEFI 装机后已消费目标仍应答二次 DHCP，卡在 iPXE | `Consumed` 目标对 EFI arch 不再应答，交回固件启动顺序 | 重启后自动进系统 |
| 4 | 桌面装机完成但只有文本登录（`/usr/bin/X` 缺失） | 补 xorg 包组，`%post` 按 `desktop` 推 target | `systemd get-default` + GDM 实测 |
| 5 | Kylin UEFI 内核 panic：iPXE EFI 不在 `boot_params` 交 initrd | 菜单 UEFI 分支追加 `initrd=initrd.img`（BIOS 行不动） | 509/509 包装完进 `login:` |
| 6 | Kylin 图形安装器无法被 kickstart 驱动 | `desktop=ukui` → `graphical` + `@^kylin-desktop-environment` | 无人工点击装完 |
| 7 | OL6（RHEL6 世代）导入即 `CodeKernelMissing`，根 `repodata` 为空壳 | 内核/initrd 兼容路径 + `extractAuxRepos` 从 `Server/repodata` 抽 repo | 757 包全量装完 |
| 8 | RHEL6 UEFI iPXE 直载内核 `Exec format error` | 每目标机生成 EFI 引导 ISO（`answer/<stem>-efi.iso`） | 真机从光盘 EFI 起内核 |
| 9 | 装完兜底自启动失效；`efibootmgr` 标签写死 `CentOS` | 标签改中性 `OOB-M1 Linux` + 去重，BCD/NVRAM 兜底补齐 | 摘盘重启直接进硬盘 |
| 10 | Ubuntu 4 GB 目标机把整盘 ISO 下进 tmpfs，1.77 GB 处 `No space left` | 改走 NFS 只读仓库（`netboot=nfs`），答案文件写进导出根 | Ubuntu 24.04 UEFI 端到端 |
| 11 | 自研 NFS 全局 `wmu` 一把锁，单连接卡死即全站死锁 | 每连接写队列 + 单写 goroutine、属性缓存、读缓冲池、rsize 降 32 KB、并发 8 | 协议层逐行核对无「有 call 无 reply」 |
| 12 | NFS 端口未进 `Validate()` 去重（可配成 111/67/69/8081 仍保存成功） | 纳入 `seen`，111 作预置占用 | 单测锁定 |
| 13 | `CasperRepo.Bytes` 报最大 squashfs 层（776 MB vs 实际 3.7 GB） | 新增 `dirTotalBytes` 报整树 | 单测锁定 |
| 14 | 删整盘 ISO 留下 3.7 GB 孤儿 `repo/<sha12>` | `iso-image` 分支追加 `removeRepoSnapshot` | 单测锁定 |
| 15 | 两机先后备料互相覆写全局 `boot/boot.ipxe`；standalone 首问 MAC 抢地址 | 每机 `boot/<mac12>.ipxe` + MAC 准入 + 保留地址锁 MAC | 单测 11 例 + 真机 |
| 16 | 随包不含 iPXE/wimboot，现场要自备 | `gpl-assets/` 随包 4 文件 + `SeedBundledGPLAssets` 回填真实 SHA256 + GPL 合规说明 | 冒烟：四项「已就位」 |
| 17 | 默认资产目录随 cwd 漂移；空目录直接 T-76 | 改 exe 同目录；`EnsureDefaultManifest` 生成最小清单 | 单测 4 例 |
| 18 | 无登录认证，GPL 资产下载地址 404 | 口令登录 + 三个官方地址修正 | `/login` 200 |
| 19 | 装机完成态无带外覆盖，装完不自启 | `CompleteInstall(mac)` 按登记分流 Redfish `Hdd`；IPMI 一律 T-82 不假装成功 | 真机验证 |

---

## 二、R2 第一轮 Web 24 项（2026-11-23）

第一轮测试覆盖约 110 个交互点，**通过 48 / 失败 24**（P0×2）。本轮 24 项全部落地（2 项留语义未做）。

| 级别 | 问题 | 改法 |
|---|---|---|
| P0-1 | 一键装机 100% 报 T-85 | 补 `target_os`/`target_ip`，拆出 T-88/T-89/T-101 |
| P0-2 | 审计零记录 | 统一 `auditTrail` 中间件覆盖全部写路由 |
| 额外 | 批量审计整批丢行（`authenticated-admin` 违反枚举） | 改 `session / local-admin`（`ck_audit_actor_type` 只允许四值） |
| P1-3/4 | 装机成功任务列表为空；预览地址与实际下发不一致 | `RegisterInstallTask` + 预览同源 |
| P1-5 | 端口改了不即时生效 | 保存即停监听 → 按新配置重建 → 自检 |
| P1-6 | 内置菜单中文注释变 `??????` | UTF-8 重写两份菜单 |
| P1-7 | 总闸徽标与状态块不同步 | 统一数据源 |
| P1-8 | Profile 预览走 GET，CSRF 令牌进 URL | 改 `method=post`，令牌出 URL |
| P1-9 | 结构化应答模板回读丢 `target_os` | 空串不覆盖 select 默认值 |
| P2-10~24 | 另存命名/连点重复、ISO 空提交文案、导入指示、删除入口、探活 toast、资产计数、地址栏还原、批量 probe 假成功、时间本地化、84 处 `name`、审计枚举下拉、`vv1.0.0`、导入原因列 | 逐项修复（P2-12 产物名去后缀、P2-13「设为首选」只留语义未做） |

---

## 三、R4 v3：第三轮 17 条（2026-11-23）

第二轮清库后全量回归 + 真机 5 台：上一轮 19 已修 / 4 部分 / 0 仍失败，**新发现 17 条**（P0×1 P1×5 P2×9 P3×2）。v3 结论 **12 已修 / 2 部分 / 3 未修**；21 条建议 **12 做 / 2 部分 / 7 不做**。

| 编号 | 问题 | 状态 |
|---|---|---|
| F-01 (P0) | 无介质选择、未绑定取首条 → 内核/应答跨 OS 错配 | 已修：显式介质 + `os_key` 归类 + 唯一来源（v6 又补 `wim_volumes` 预检） |
| F-02 | 选方案不预填 | 已修：回填 +「来自方案 PLAN1」 |
| F-03 | 同 IP 换 MAC 旧租约残留、静默跳过 | 已修：重登记清租约 + 诊断 |
| F-04 | 模板静态 IP/主机名覆盖表单值 | 已修：请求值优先 + 覆盖告知（v4 D 组再收口） |
| F-05 | 任务中间阶段不可达 | 已修：DHCP/TFTP/HTTP/回执四处打点（v4 A4 增「监听中/已认领」） |
| F-06 (P1) | Windows 装机断在 WinPE 内 | 当时未修；v5 改 DISM 路线 + v6 真机装到 OOBE（主路径已通） |
| F-07 | Once-Consumed 失败重试被引回本地盘 | **未修**，见 `§六 未修项` |
| F-08 | Windows 模板分区/LVM/桌面三下拉不生效 | 部分 → v4 C 组换 `win_*` 专属控件组后已修 |
| F-09 | 结构化表单控件无 `name` | 已修：23/23 |
| F-10 | T-85 一个码混用多原因 | 已修：拆 T-102/T-103/T-104 + 字段高亮 |
| F-11 | 审计总量不随筛选收敛 | 已修 |
| F-12 | 资产分页越界 | 已修：钳回并提示 |
| F-13 | 终态任务再取消仍报成功 | 已修：`T-106` |
| F-14 | 审计漏点（SOL/export、探针豁免） | 部分 → v4 F 组补 `/audit/export` 后转已修，SOL 仍不做 |
| F-15 (P2) | standalone 绑 `0.0.0.0:67` 跨网卡应答风险 | **未修**，见 `§六 未修项` |
| F-16 | `off` 语义不清 | 已修文案 → v4 B 组行为侧收口：off 不绑 67 |
| F-17 | 预检无 UI 入口 | 已修：按钮 + 5 字段面板（v6 修「卷清单不随介质刷新」） |

**21 条建议的落点**：已做 12（方案/资产预填、介质下拉、字段级错误高亮、结构化表单 `name`、必填门禁对齐、预检入口、任务时间线接事件、审计总量跟随筛选、任务状态机接事件、参数拆码、租约清扫 + 64 条 LRU 上限、预览与下发同源）；部分 2（审计补漏只做豁免声明、`install_spec.go` 已落地但方案/任务未引用同一快照）；不做 7（均给可量化理由：Tab 懒加载丢字段、ISO 导入异步化需跨请求状态、任务/租约/准入落库需迁移与幂等键、配置三源、方案引用建表、接口→IP 掩码网关模型缺环境、导航重排）。

---

## 四、R5 v4：六组 20/20（2026-11-23 ~ 11-24）

| 组 | 内容 | 结果 |
|---|---|---|
| A 监听模式 | 空 MAC 监听 + DHCP 观察面板 +「用这台」回填 + 已认领两态 | 4/4，真机认领 `00:0c:29:17:01:02` |
| B `off` 语义 | `off` 不绑 67；standalone/proxy/off 三向切换；T-71 带端口原因；不适用码隐藏；文案同步 | 4/4 |
| C `win_*` 控件组 | `_pxe_os_fields.html` 片段复用；只放后端真消费字段；`target_os` 条件渲染 + 序列化跳过；服务端忽略脏字段 | 4/4（「三处复用」实为两处，批量表单本无 OS 字段组） |
| D `static_ip` 可空 | 空 `static_ip` = DHCP（`--bootproto=dhcp`）；编辑页占位；存量模板不动 | 3/3 |
| E 启停清过期 | 启用成功后 `PurgeExpired`（失败不清）；停用不清 + 审计可区分；页面说明 | 3/3 |
| F 审计导出 | `/audit/export` 登记 `op=export/kind=audit`；失败也记 fail | 2/2 |

验证期抓出并当场修掉的真缺陷：`app.css .wb-form__grid{display:grid}` 压掉 `[hidden]`；DHCP 预览被 `TargetIP` 门禁挡回；停用/启用审计两行不可区分。

---

## 五、R6 v5 + v6（2026-11-24）

**v5（PASS 585 → 619）**

- 三层表单：首屏 5 项 / 必填 3 项 / 折叠不提交 / 跨 OS 剔除；`data-wb-os-only` 补**视觉隐藏**（原先只有序列化过滤）。
- DISM 路线收口：删整个 `pass="windowsPE"` 段、密钥迁 `specialize`、`/index:` 接真实键、name 模式 WinPE 内 `get-wiminfo` 精确匹配、`win_source_path` 接下载 URL、WIM 卷清单纯 Go 读头表（绕开 `dism /get-wiminfo` 非提权 740）。
- 删除「安装方式」控件，内置由 `desktop` 推导（`none` → `text` + `skipx` + `multi-user.target`）。
- 验证期补修：`target_os` 缺 `data-wb-profile-field`（显隐不联动）、`desktop=none` 仍强制 `graphical.target`、重导入「先剪后验」、`/pxe/templates/render` 吞掉 T-107。

**v6（PASS 619 → 623）**

预检四处成因判定：介质未归类（否）、`wim_volumes` 空（Win10 本就无 `install.wim`）、`firstPlanISOSha12` 只取首个 batch 方案（命中）、payload 不带卷清单且换介质不刷新（命中）。修法：payload 逐介质带 `win_volumes/preflight/preflight_text` 五态，前端按当前选中介质重算。页面复验：f651 出 4 卷 → 切 Win10 变文本框 +「未提取 install.wim」→ 切回恢复 4 项。

Windows 真机 run2 已装到 OOBE（`/index:2` apply 成功），版本未读回、停产品密钥页。

---

## 六、错误码总表（T-70 ~ T-107）

全部 200 + Toast 落地、文案逐字冻结零插值（IP/端口/路径/文件名/OS 版本/资产名一律不回显）。来源 `internal/web/texts.go`、`internal/pxe/errors.go`。

| 码 | 含义 | 引入轮次 |
|---|---|---|
| T-70 | 装机服务未启用 | M4 |
| T-71 | 装机服务启动失败（端口占用/绑定权限/配置） | M4 |
| T-72 | DHCP 报文解析失败或非法 | M4 |
| T-73 | TFTP 资源不存在或路径非法 | M4 |
| T-74 | TFTP 传输失败或超时 | M4 |
| T-75 | HTTP 资源不存在或路径非法 | M4 |
| T-76 | 资源清单校验失败（缺失或校验和不匹配） | M4 |
| T-77 | 必需引导资源未就位（iPXE/wimboot） | M4 |
| T-78 | iPXE 脚本或菜单生成失败 | M4 |
| T-79 | 应答模板不存在或渲染失败 | M4 |
| T-80 | ISO 导入失败（未选文件/不可读/损坏/非 ISO9660） | M4 |
| T-81 | 未能从 ISO 提取内核与 initrd | M4 |
| T-82 | 设置「下次 PXE 启动」失败（含 IPMI 协议，不假装成功） | M4 |
| T-83 | 装机任务不存在或已过期 | M4 |
| T-84 | 任务长时间无引导事件，判定超时 | M4 |
| T-85 | 配置非法：监听地址/端口/PXE 网段；主 Web 监听地址不可改 | M4 |
| T-86 | 分发前完整性校验失败 | M4 |
| T-87 | `bind=0.0.0.0` 时需显式 `next_server` | M4 |
| T-88 | 未选择目标操作系统 | **v3** |
| T-89 | 目标操作系统不在支持列表 | **v3** |
| T-90 | 模板创建/更新通用失败 | M5 |
| T-91 | 模板字段校验失败 | M5 |
| T-92 | 模板名称重复 | M5 |
| T-93 | 任务状态非法（终态不可再操作） | M5 |
| T-94 | 任务阶段非法 | M5 |
| T-95 | Profile 内容非法 | M5 |
| T-96 | 审计查询参数非法 | M5 |
| T-97 | 审计导出失败 | M5 |
| T-98 | 任务不存在 | M5 |
| T-99 | 审计记录不存在 | M5 |
| T-100 | Profile 不存在 | M5 |
| **T-101** | 所选 ISO 介质声明的目标系统与本次选择不一致 | **v3 / v6 增强** |
| **T-102** | DHCP 模式非法（仅 standalone / proxy / off） | **v3** |
| **T-103** | 方案声明的目标系统与应答模板目标系统冲突 | **v3** |
| **T-104** | 版本号含空格（`V10 SP3` 应写 `V10-SP3`） | **v3** |
| **T-105** | 当前目标系统无匹配介质（多命中亦告警） | **v3** |
| **T-106** | 终态任务不可取消 | **v3** |
| **T-107** | Windows 镜像索引超出卷清单范围（未能预检时以 WinPE 内 `get-wiminfo` 为准） | **v5/v6** |

---

## 七、未修 / 部分 / 待优化（如实边界）

**未修（4 项）**

| 项 | 原因 | 影响 |
|---|---|---|
| F-15 standalone 绑 `0.0.0.0:67` | 需 `IP_UNICAST_IF` + 目的地址/子网过滤，且需多网卡环境自证 | 多网卡机器存在向其它网段应答风险 |
| F-07 Once-Consumed 失败重试被引回本地盘 | 自动重置涉及「是否允许二次擦盘」产品口径 | 现场二次开机不进安装链，需重新登记 |
| 存储驱动注入（`boot.wim` + 目标系统 `dism /add-driver`） | 当前完全不做驱动注入 | `boot.wim` 无驱动即 `diskpart` 看不到盘（v6 run1 实证，RAID/HBA 大概率复现） |
| 二次 DHCP `ipxe=false` → chain 不下发 | `IsIPXE()` 只认 Option 77，根因未定位（需抓包比对原始选项） | Windows 真机 run3/4/5 均卡此点 |

**部分（2 项）**：ISO 导入无异步任务 + 轮询（4 GB 仍占住请求）；`install_spec.go` 已统一校验但方案/任务未引用同一 Spec 快照。

**明确不做**：SOL 会话审计登记、资产 `target_mac` 字段与 Redfish 读 MAC、服务端并发双 POST 幂等、`gofmt -w` 全仓。

**待优化（按收益）**：磁盘可见性预检 + 说人话的失败提示、Windows 装后版本读回、OOBE 跳过产品密钥、任务/租约/准入落库、方案切换前置提示、E-60 预览表单补齐 `target_os/iso_sha12/win_*`、`pxe_config` 审计 detail、`-race` 与打包指纹同步。

**未验证 16 项**（proxy 真机端到端、Kylin 4 GB 根因、UOS 应答、Windows 装后 SKU、版本读回、≥3 台并发、失败项下的取消/重试/跳过、登录锁定叠加、IPMI/Redfish 真电源、审计边界参数、桌面组合真装、UI 视觉走查、租约自然过期、预览内嵌应答全文、早期引导帧、T-105 线上可见性）——逐项原因见 `docs/reports/OOB-M1_历史测试记录总账.md` §四。

---

## 七.5、F-02 ~ F-06 回归核查与收口（2026-11-25）

> 口径：先对照代码与既有回归测试逐条核对，已被前几轮锁定的不重复改动；只补真实缺口。
> 验证基线：`go vet ./...` exit 0、`go test ./... -count=1` 13 包全 ok、`go build ./...` exit 0；空库冒烟 `GET /health=200`、`GET /pxe=200`、`GET /pxe-config=200`。

| 编号 | 核对结论 | 本轮改动 | 验证 |
|---|---|---|---|
| F-02 GPL 初始化死锁 | 核心死锁前几轮已修：`SeedBundledGPLAssets` 先 `EnsureDefaultManifest` 再读 bundle，缺目录也能落清单，页面手动导入不再被堵；`TestSeedBundledGPLAssets_MissingDirStillInitializesManifest` 已锁定 | 补 `ReseedBundledGPLAssets()` 页面一键「按随包目录重新就位」入口（`POST /pxe/resources/reseed`）；`build.ps1` 完整性清单补 `snponly.efi`（与 `build.sh`/`build_matrix_local.sh` 对齐） | 编译通过；资源页按钮随 `/pxe-config` 首屏下发；seed 既有测试全绿 |
| F-03 snponly.efi 缺失 | 资产三处副本均已含 `snponly.efi`；UEFI 首选 snponly、缺位回退 ipxe.efi；`snponly_boot_test.go` 已锁定 | 预检 UEFI 判定改为 snponly/ipxe 任一可用即就位；新增 `TestProxyBootfile_AllSelectionsCoveredByBundledAssets`：各 Option 93 架构所选 NBP 必须在随包清单内 | 新测试 PASS；预检口径与 `bootfileFor` 回退一致 |
| F-04 ISO 导入 UI 滞后 | 同步 HTMX POST；提交防重锁、按 sha12 幂等重导、阶段耗时展示已具备；未引入异步任务（沿用既有「部分」口径） | 服务端 ISO 导入串行化（`isoImportMu`），并发重复 POST 排队、不互相覆写；导入提示补超时/兜底刷新与避免重复提交说明 | 既有 `iso_idempotency_test.go` 全绿；web 包测试通过 |
| F-05 standalone target_mac | 保留 v4 既有契约：空 MAC = 监听/认领模式（`f05_standalone_claim_test.go` 锁定），本轮不改为必填；未登记跳过已有诊断码 `E-PXE-DHCP-SKIP-NOT-REGISTERED` | proxy 路径拒绝时按原因记跳过快照（not-registered / no-bootfile），不再只计聚合码；诊断页与「最近一次跳过」在 proxy 模式同样可见明确原因 | standalone 三个 F-05 测试全绿 |
| F-06 Once/Consumed 状态残留 | 消费后 BIOS 走 local chain / UEFI 不应答、重登记清消费态、同 IP 换 MAC 驱逐 + 孤儿 chain 回收已具备；状态仍为进程内存态（落库属既有待优化项，本轮不做） | 启动自检按窄口回收上一轮残留的 per-MAC chain（`TestStartupSelfCheck_ReclaimsStaleChainsOnFreshService`）；状态页新增当前准入登记总览（MAC/IP/主机名/系统/一次性/已消费/专用链） | 新测试 PASS；web 桩与模板渲染通过 |

**本轮未做（既有口径，未越界）**：ISO 异步任务 + 进度轮询；任务/租约/准入表落库与多目标并发原子持久化；standalone 强制 target_mac（与 v4 监听契约冲突，需产品口径确认后再改）。

### 打包复核（2026-11-25）

- 清空 `backend/dist/` 运行时数据：`oob-m1.db`、`oob-m1.key`、`admin-password.txt`、`oob-m1.startup.log`、`pxe-assets/`（已解包介质/链/清单）、旧二进制与旧 `SHA256SUMS`；源码、根目录 `gpl-assets/` 随包二进制、`.tools/` 工具链保留。
- 构建门禁：`go mod verify` 通过、`go vet ./...` exit 0、`go test ./... -count=1` 13 包全 ok、`runtime_selftest.py` `py_compile` 通过。
- 产物：`backend/dist/oob-m1-windows-amd64.exe`（18,147,328 B，`CGO_ENABLED=0 / GOOS=windows / GOARCH=amd64 / -trimpath=true`，`-X main.Version=v1.0.0`）；旁置 `gpl-assets/` 6 项齐全；`SHA256SUMS` 与产物一致。
- 冒烟：全新临时库启动，`GET /health=200`（`db/key ready`，`version=1.0.0`），`GET /pxe-config=200` 且随包重就位按钮在；冒烟产生的 `pxe-assets/` 已清出交付包。
- 待办（未越界）：`frontend/` 真源与 `internal/web/` embed 镜像存在历史漂移，本轮未做真源→镜像同步以免覆盖镜像侧新 UI；`.tools/goenv.ps1`/`goenv.sh` 缺失，正式门禁脚本当前需手工等价环境变量。

---

## 七.6、监听链路闭环复核与两处缺口修复（2026-11-25）

> 现象报告：一键装机 MAC 必填 → MAC 靠监听 DHCP 获取 → 开监听又要先装机，形成死循环。
> 复核结论：当前源码 / 最新构建中 **MAC 并非必填**（`oneclickRequiredFields=template_id/target_os/target_ip`；空 MAC = 监听认领，F-05 契约保留），DHCP 监听也可脱离装机任务独立启用；报告的闭环在当前构建不复现，最可能来自仍驻留内存的旧二进制进程。实测另定位到两处真实残留缺口并修复。

| 编号 | 缺口 | 本轮改动 | 验证 |
|---|---|---|---|
| G-1 监听面板不实时刷新 | 「刷新监听记录」按钮只重渲染整页加载时的静态 payload，无回源 XHR；启用服务 / 目标机上电后必须整页刷新才能看到新 MAC | 新增只读 JSON 端点 `GET /ui/pxe/observed`（白名单投影，与整页 `#pxe-console-data` 数据岛同源）；`pxe_console.js` 刷新按钮改为 XHR 拉取并重渲染，失败给可见提示，不引入 `fetch()`（保持离线 / 无外链门禁） | `TestPxe_ObservedEndpoint_ReturnsJSONArray` PASS；临时构建实测端点 200 `{"observedRequests":[]}`，嵌入 JS 含新端点 |
| G-2 standalone 预启用端口未下移 | 67/69 端口下移此前只在一键装机提交时做；从装机配置 / 服务页直接启用 standalone 仍监听 6767/6969，而 PXE ROM 只向 67/69 广播，预装机阶段嗅探不到真实 Discover | 抽出共享口径 `pxe.ApplyStandaloneDefaultPorts`（standalone 且仍是内置默认端口才下移；显式自定义端口、proxy/off 一律不动）；配置保存、服务启用、一键装机三条链路同口径 | `TestConfig_ApplyStandaloneDefaultPorts` + `TestPxe_ConfigSave_*` / `TestPxe_Enable_StandaloneDefaultPortsShift` 共 5 例 PASS；实测 standalone 保存后回显 DHCP 67 / TFTP 69 |

**验证基线**：`go vet ./...` exit 0；`go test ./... -count=1` 13 包全 ok；`sync_static.ps1` 离线门禁扫描 70 个 html/js/css 通过，真源 ≡ 镜像 71 文件逐字节一致；临时目录构建冒烟 `/health=200`、`/ui/pxe/observed=200`、`/static/pxe_console.js=200`。

**未验证 / 存疑**：真机 DHCP Discover 端到端（本机无真实 PXE 目标机 / 网卡）；67/69 与 VMware VMnetDHCP 共存冲突未在本机复测；`-race` 因无 gcc 跳过。

**本轮未做（既有口径，未越界）**：未把 `target_mac` 改为强制必填（与 v4 空 MAC 监听认领契约冲突）；任务 / 租约 / 准入仍为进程内存态；ISO 异步任务与进度轮询。

---

## 七.7、UOS 桌面分支真机验证与三项收口测试（2026-11-28）

> 验证对象：`oob-m1-windows-amd64.exe`（18,654,720 B，SHA256 `6246A392EB088CCFBBD74A796F907BAC5CAB8BF946E92EB286EA7E4BF21F9BED`）。

**已过（真机屏幕原文为证）**

| 项 | 结论 | 证据 |
|---|---|---|
| UOS 20 桌面（DDE）BIOS 无人值守 | 1532 包装完 → `install done mac=000c29121722` → 重启进 DDE greeter，root/`Uos@2024test` 登录进桌面 | `%packages=@^workstation-product-environment`；中途无「Error setting up base repository」 |
| UEFI 引导链端到端 | `firmware="efi"` + snponly → iPXE → dracut 拉 stage2 → anaconda 1540 包 → `install done mac=000c29121733` → 重启由固件从本地盘起 → DDE 登录界面 | 机器内 `/boot/efi/EFI/{BOOT,uos}`；`/root/oob-m1-uefi-fallback.log` 记录 shim/grub/mmx 三条 copied |
| 麒麟 V10 桌面回归 | kylin 介质根级 `Packages/repodata`，ks `url=…/iso/6f0d388af9f8/`、`autopart --type=lvm`、`@^kylin-desktop-environment`，1428 包装完 → UKUI 登录 → root/`Kylin@2024test` 进桌面 | `default.target` 扩到 kylin 的分支成立；`comps` 实际只有 `kylin-desktop-environment` 与 `ukui-desktop` 组 |

**关键发现（影响既有结论口径）**：UOS 装后 EFI 目录实际是 `EFI/uos`，**不存在 `EFI/uniontech`**；能引导完全依赖本轮新增的**通配兜底**（`ls /boot/efi/EFI/*/"$f"`）把 efi 文件复刻进 `EFI/BOOT`。因此 `profile_answer.go` 里 `uniontech` 显式分支属冗余保险，真正起作用的是通配项，后续不要把它当作可删的死代码。

### R-01「登记这台」疑似无请求 —— 已定位并修复（2026-11-28）

> 复现结论修正：**请求其实是发出的**（服务端日志 `POST /pxe/admission/upsert status=200`），但服务端回的是 `ok:false` 业务拒绝；同时 `openAdmissionDialog` 在发请求前就 `closeSlot()` 关掉了弹层，失败只剩一条会自己消失的红色 toast，于是现场观感就是「点了没反应、机器没登记」。

**改法**（`frontend/static/pxe_admission.js`，已 `sync_static.ps1` 同步镜像，62 个 html/js/css 离线门禁通过、真源≡镜像）：

- `submitJSON` 增加可选 `handlers.{ok,fail}`；新增/修改弹层走该回调。
- 新增/修改弹层不再「先关弹层再提交」：提交时禁用按钮并置 `data-inflight`，**成功才整页刷新**（弹层随刷新消失，行为与原先一致）；**失败保留弹层与已填 MAC/主机名**、解锁按钮、toast 给出服务端原文原因。

**验证**（新二进制 `9D4C242E8368F947E6872E696AAEF7C022FF9FFE85982FA5773AC1626289538D`，18,655,744 B）：

- 失败路径（未配数据面）：点击后弹层仍在、MAC 值与主机名保留、按钮恢复可点，toast 原文「地址池不可用：监听地址为空或非法…」；请求已发出。
- 成功路径（配好数据面后同一弹层再点一次）：落库 `000c29121766 → 192.168.17.220`，页面刷新后准入清单出现该行；测试行已删。
- 门禁：`go vet ./internal/web/` exit 0；`go test ./internal/web/ ./internal/pxe/ -count=1` 两包 ok。

### 不再列为缺陷（用户裁定）

- **R-02 数据面配置重启后需重配**：按设计如此（配置不落盘），启用时报 T-85 属预期诊断，**不是缺陷**，已从修复清单移除。
- **R-03 方案下拉脏条目 `5:192.168.17.222`**：已清除（删除 `install_templates` id5，现库内模板为 20/21/24/25/26/27/28/29）。

**本轮数据清理（已执行）**：删除新增模板 id30/31（kylin 应答/方案）；删除 `pxe_targets` 中 `000c29121722/733/744` 三行；删除对应 `answer/*.ks`、`menu/*.ipxe.cfg`、`boot/*.ipxe` 9 个产物文件；删除 `D:\test\uos-efi`、`D:\test\kylin-eval` 两套评测机目录（`uos-eval` 保留）。改库前备份 `dist/oob-m1.db.bak-before-20261128-cleanup`。审计日志按留痕口径未删。

**收尾状态**：exe 进程已停止，67/69/2049/8080/8081 与 5901–5903 均无监听，三台测试 VM 已关机。

---

## 七-B、Windows 链路：WinPE 网卡驱动注入 + 真机串链（2026-11-28）

目标：让 Windows 2019 分支在「WinPE 网卡不可用 / 存储看不到盘」这类现场真实服务器场景下不再静默失败。驱动包由助手自取（用户不提供）。

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| W-1 | WinPE 阶段无网卡驱动 → 后续 `fetch` 全失败，但报错落在「下载失败」，看不出是网卡 | 新增 `internal/pxe/winpe_drivers.go`：扫描 `<assetDir>/drivers/win/x64`，含 `.inf` 的目录算一包，白名单扩展名，重名整包跳过、缺 `.sys` 跳过、总量 64 MB 上限；`install.go` 产出 `boot/oobdrv/<file>` 并在 iPXE 菜单追加额外 `initrd` | 单测 6 例；真机菜单实测挂上 5 个文件 |
| W-2 | 只有 drvload 让 WinPE 能用网卡，装完的系统仍无网卡 | `renderWindowsInstallBATDrivers`：`wpeinit` 之前 `drvload`，`dism /apply-image` 之后 `dism /image:C:\ /Add-Driver /Driver:X:\oobdrv /Recurse` | 真机 install.bat 顺序取证；单测断言 drvload 在 wpeinit 前、Add-Driver 在 apply 后 |
| W-3 | 失败原因不明：网卡不通时只打「下载失败」 | 在 `wpeinit` 后加实证探测：用 `oob-fetch.exe` 拉 `<probeURL>`（由 wimURL 截到 `/iso/` + `/boot/install.bat`），成功打 `NIC reachable: HTTP probe ok`，失败打 `NIC UNAVAILABLE` 并 `goto fail` | 真机：`NIC reachable: HTTP probe ok`（`e2.png`） |
| W-4 | 驱动包来源（用户不提供）：VMware Tools `windows.iso` 内嵌 cab 是 delta 压缩，`expand.exe` 报 `Delta Package Expander Returned 0xca00a009`（27 个 cab 全失败）；宿主非提权无法 `dism /Mount-Wim`；Intel 官网直下 403 | 走微软 Update Catalog：脚本 Search → DownloadDialog → 取 `downloadInformation[0].files[0].url` 拉 cab 再 `expand.exe`。选 `Intel - Net - 1.16.202.6`（`i40eb68.*`，`[Intel.NTamd64.10.0]`，覆盖 Server 2019/17763，readme 支持 X722）；`Get-AuthenticodeSignature` 对 `.cat`/`.sys` 均 Valid | 落地 `pxe-assets/drivers/win/x64/intel-i40e-x722-1.16.202.6/`（5 文件） |
| W-5 | `drvload` 对任何 INF 都报 `0x80070002`（含 WinPE 自带 `wstorvsc.inf`） | 真因是 INF `[SourceDisksFiles]` 声明的文件未随包注入（i40e 声明 `i40eb68.sys/.din/i40ebmsg.dll`，`.din` 被扩展名白名单漏掉）。新增 `infSourceFiles()`：凡 INF 声明且同目录存在的文件一律收（不限扩展名），声明了但缺失则产告警 | 单测 `TestCollectWinPEDrivers_IncludesINFSourceFiles` / `_WarnsOnMissingINFSourceFile`；补 `.din`(3,048 B) 后菜单含该 initrd |
| W-6 | WinPE 侧落位误判：曾把 wimboot 额外 initrd 当成铺在 `X:\` 根，install.bat 路径全改成 `X:\<name>` | 真因是 VNC 打字丢字符（`\`、`*`、`"` 未映射）导致 `dir` 输出看着像「根目录有文件」。实测 `dir /b X:\Windows\System32\` 证明 install.bat 与驱动都在 System32。引入常量 `winPEExtraDir="X:\Windows\System32\"`，全部路径回退 | `d2.png` 决定性截图；单测 5 条路径断言 + 「禁止 X:\ 根裸引用」 |
| W-7 | WinPE 里 `findstr` 不存在（旧探测误报 NIC 不可用） | 删除 findstr 依赖，改 `find` 读 `PEFirmwareType` 判固件（实测 `firmware=bios`） | 真机 + 单测断言无 findstr |
| W-8 | 存储看不到盘：VM 用 `lsilogic`(53C1030)，Server 2019 WinPE 无 inbox 驱动，`diskpart` 报「没有可以显示的固定磁盘」 | 先试 `lsisas1068`（virtualHW 19 下报「无可用 PCIe 插槽」）→ 改 SATA（`sata0:0.present/fileName/deviceType`）。既有诊断行 `=== OOB-M1 diskpart: no fixed disk visible (check storage driver) ===` 保留并证实有效 | SATA 后 diskpart 一次成功（清盘/转 MBR/建分区/active/格式化/分配盘符）；`e3.png` 为改前证据、`g2.png` 为改后 |
| W-9 | Windows 方案 `answerBody` 为空时套用了默认模板（RHEL kickstart），装到中途 Setup 报「无法分析或处理无人参与应答文件」 | `install.go`：`effectiveOS=="windows"` 且无应答正文 → 备料期 fail-closed 返回 `CodeTemplate`；补单测 `TestPrepareInstall_WindowsWithoutAnswerBodyFailsClosed` | 单测；真机改前证据 `g3.png` |
| W-10 | 首启失败：DISM 直装 + bcdboot + unattend 后重启进入「安装 Windows」并弹「计算机意外地重新启动或遇到错误」，未进 OOBE | 离线读盘取证（自写 sparse VMDK 解析 + `dissect.ntfs`）拿到 `C:\Windows\Panther\setuperr.log`：`Callback_Unattend_InitEngine ... hrResult = 0x80070057`，且 Panther 里的 `unattend.xml` 内容是 RHEL kickstart（1,887 B）。即失败盘属于 W-9 修复**之前**那次备料的产物（23:00），而非新模板。用修复后的资产（合法 XML, 3,462 B）重跑整条链路后一次通过 | 重跑真机：diskpart 成功 → `fetch: 4483839391 bytes` → DISM 83%→100% → 驱动注入 → bcdboot → 重启进 LogonUI；登录后 `hostname`=`WIN2019DRV`、IP `192.168.17.228`、`pnputil /enum-drivers \| findstr i40e` 命中 `i40eb68.inf`、`C:\Windows\Panther\unattend.xml` 已被 FirstLogonCommands 删除；再次 `shutdown /r` 直接回登录界面（`m2.png`、`m7.png`、`m8.png`、`n1.png`） |

**本轮验证基线**：`go vet ./...` exit 0；`go test ./internal/pxe/ -count=1` ok（29.3s）；真机端到端一次通过：PXE → WinPE（`drvload` + `NIC reachable: HTTP probe ok`）→ `diskpart` 全成功 → `install.wim` 4,483,839,391 B 下载 → DISM 应用 100% → `Add-Driver` → bcdboot → 重启 → LogonUI → 管理员登录 → `WIN2019DRV` / `192.168.17.228` / `i40eb68.inf` 已注册 → 二次重启直接回登录界面。取证：`m2.png`（分区+下载+DISM）、`m7.png`（hostname+ipconfig）、`m8.png`（驱动已注册+Panther 清理）、`n1.png`（重启后登录屏）。

**取证方法补记（VNC 键盘进不去 Setup 时的替代手段）**：自写 `D:\test\vmdk_src.py`（VMware monolithicSparse KDMV 解析）+ `D:\test\vmdk_read2.py`（`dissect.ntfs` 读 NTFS），可在 VM 关机状态下直接从磁盘取 `Panther` 日志、`unattend.xml`，不依赖 VNC/串口。

**本轮数据清理（已执行）**：备份 `D:\test\oob-m1.db.bak-beforedrv`；删除新增模板 id32/33/34 与 `pxe_targets` 的 `000c29121788`；删除 `menu/000c29121788.ipxe.cfg`、`boot/000c29121788.ipxe`、`boot/oobdrv/*`、`answer/000c29121788.{ks,xml}`。驱动素材 `drivers/win/x64/intel-i40e-x722-1.16.202.6/`（5 文件）保留，**未随 exe 分发**。

**收尾状态**：测试 VM `D:\test\win-drv` 已 hard stop（`ethernet0.startConnected` 已回 TRUE），exe 进程已停；67/69/2049/8080/8081/5904 均无监听。

---

## 七-C、Windows 驱动库（第 1/5 项：介质 OS 元数据检测，2026-11-29）

> 本轮范围以用户逐条确认的清单为准，第 1 项先落地：把「目标系统版本」的事实源从人工登记值改成 ISO 里 `install.wim` 的 XML 元数据。不做：覆盖报告/驱动体检模式、`signtool /kp` 严格签名校验、单文件删除、驱动随 exe 内置。

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| M-1 | 方案表单的 `os_version` 是人手填字符串，选错介质时驱动适用性、菜单标题全跟着错 | 新增 `ReadWimMeta`（复用 `wimvol.go` 的 `readWIMXMLResource`，只读文件头 + XML 资源，不加载 4.4 GB 镜像）：取 `<WINDOWS><VERSION><BUILD>` 与 `<NAME>`（微软 WIM 无 `DISPLAYNAME`，回退 `<NAME>`）。`VERSION` 实测嵌在 `<WINDOWS>` 内，不在 `<IMAGE>` 直下 | 真实 `install.wim` 实测 `10.0.17763 images=4 edition=ServerStandard`；合成样本单测 4 条（含非 WIM 拒绝） |
| M-2 | 检测结果无处可存，页面每次刷新都要重读镜像 | 新增迁移 `006_add_iso_meta`（`iso_meta(iso_sha12 PK, build, display, source, detected_at)`，`targetVersion` 5→6）+ `store.ISOMetaRepo`；`source` 白名单 `wim-xml`/`filename-guess`/`manual` | `go test ./internal/store/` 覆盖建表、读写、覆盖式 upsert、`CHECK(length=12)`；实测空库启动后 `user_version=6` |
| M-3 | 检不出时无退化路径，也没法人工重算 | 退化顺序：`install.wim` → `install.esd` → `boot.wim` → 按 ISO 文件名推断（只认 2019/2022/2016/2012R2/2008R2，泛指 10/11 一律不猜）；`build=0` 显示「未判定」而不是「不适用」 | 单测覆盖三段退化（wim-xml → filename-guess → 未检出） |
| M-4 | 菜单标题与实际介质不一致（方案登记 2022，介质是 2019） | `install.go`：Windows 且已解析介质时以检测 build 派生菜单 `OS_VERSION`，登记值降为兜底文案并显式告警；`InstallPlan.WinBuild` 透出 | 端到端：方案登记 `os_version=2022` + iso 21 → 生成的 `menu/000c29121788.ipxe.cfg` 为 `item win_install Install Windows 2019 - ERASES TARGET DISK` |
| M-5 | 介质页看不到版本，也没有重算入口 | `pxe_iso.html` 新增「系统版本（检测）」列（`2019 (10.0.17763)` + `实测`/`文件名推测` 徽标，Linux 行显示 `—`）+ 行内「重新检测」按钮；新增 `POST /pxe/iso/detect`（只读重算 + 覆盖一行，非法 sha12 走 T-xx Toast） | 实测 `/pxe/iso/list` 渲染正确、`/pxe/iso/detect` 200 且 `iso_meta.detected_at` 刷新；`go test ./internal/web/` 两条用例 |

**本轮数据清理（已执行）**：备份 `D:\test\oob-m1.db.bak-beforeisometa`；删除验证用模板 id37–40、`pxe_targets` 的 `000c29121788` 与其 `menu/*.ipxe.cfg`；测试中误用 `<unattend/>` 覆写过的 `boot/unattend-*.xml` 已用合法 profile 应答重跑还原为 3,462 B。`iso_meta` 保留真实检测行（`f651cf4972bc → 17763 wim-xml`）作为缓存。

---

## 七-D、Windows 驱动库（第 2/3 项：INF 适用计算 + 驱动库页，2026-11-29）

> 第 2 项落纯函数（不算 IO）；第 3 项把「驱动包怎么进库、怎么判可用、怎么删」整套落成页面 + 端点。第 4 项（方案级勾选）与第 5 项（注入摘要 + 真机回归）另记。

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| D-1 | 「驱动能不能用」此前只能靠注入时 DISM 报错才知道 | 新增 `inf_models.go`：解析 `[Manufacturer]` 装饰名 `NT<arch>[.major[.minor[.productType[.suite[.build]]]]]`（第 3 位 ≤3 视为产品类型、>3 视为 build），支持范围段 `NTamd64.6.1...NTamd64.10.0`（按 主.次.build 三元组比较，上界不写 build 视为该版本内任意）；四态 `✓精确/△泛段/✗不适用/灰未判定`；缺 `[Manufacturer]` 走段名启发式并告警 | 真实 i40e 包：`class=Net provider=%Intel% ids=74 sections=3 verdict=precise/Intel.NTamd64.10.0`（Server 2019 判 ✓，仅工作站 `.10.0.1` 判 ✗）；`inf_models_test.go` 11 个测试函数 / 10 个表驱动用例 |
| D-2 | 无 INF 段解析的编码容错，真实包却是 ASCII/UTF-16 混杂 | 在既有 `decodeWIMText` 之上补无 BOM UTF-16 识别 | 真实包 ASCII 首字节 `；***` 解析正常；单测覆盖 BOM/无 BOM/ASCII |
| D-3 | 驱动包只能手工塞 `pxe-assets`，上传 0 校验，坏包要到 WinPE 才炸 | 新增 `driver_lib.go`：`.zip` 原生解包（含 zip-slip 防护）、`.cab` 走 `expand.exe`（仅 Windows 宿主），容忍两层外壳目录；硬门槛先于落盘：无 `.inf`→T-116、无 `.sys`→T-117、超 64 MB→T-118；缺 INF `[SourceDisksFiles]` 声明的源文件进 Problems（阻断）、缺 `.cat` 进 Warnings；落地后写 `.verify.json` | `driver_lib_test.go` 9 个用例：扫描/判定、无目标→未判定、缺声明文件阻断、zip 导入、同名 T-120、缺 sys/inf 拒绝且不落盘、软删、在用拦截、重校验 |
| D-4 | 驱动库没有页面，看不到包、大小、适用性、校验时间 | 新增 `pxe_drivers.html`（挂 `/pxe-config` 介质导入区，根 `id="pxe-drivers"`）：`结构 / 适用性 / 文件大小 / 硬件 ID / 上次校验` 列 + 上传表单（multipart，`accept=.zip,.cab`）+ 卡片头「重新校验全部」+ 行内「重新校验 / 删除」，顶部一行摘要与目标介质徽标 | live：`/pxe-config` 含面板；`/pxe/drivers/list` 200 且真包显示「✓ 精确」+「结构完整」+ `2026-11-29 00:50:48 UTC` |
| D-5 | 上传只能整包替换，没有删除；单文件删会破坏 `[SourceDisksFiles]` | `DeleteDriverPackage`：单段包名白名单（T-121）、软删到 `.trash/<name>-<UTC>`、包文件出现在 `boot/oobdrv/` 且存在非终态任务时 T-119 拦截 | live：副本上传 → 重复上传被拒（error Toast）→ 删除后目录进 `.trash`、真包未被误删；单测覆盖 T-122/T-121 |
| D-6 | 判定会随目标介质变，页面没有重算入口 | `RevalidateDrivers(name...)` 只读重算并刷 `.verify.json` 时间戳，不动 `boot/oobdrv/*`；`POST /pxe/drivers/verify`（`name` 空=全部） | live：`/pxe/drivers/verify` 200 + `OK-DRV-03`，校验时间刷新;单测覆盖空索引回填与 T-122 |

**新增错误码**：T-114 未选文件 / T-115 解包失败 / T-116 无 INF / T-117 无 SYS / T-118 超 64 MB / T-119 活跃引用 / T-120 同名已存在 / T-121 包名非法 / T-122 包不存在 / T-123 库 IO；成功文案 `OK-DRV-01/02/03`。

**本轮数据清理（已执行）**：live 冒烟用副本包 `intel-i40e-copy` 已删除，`.trash` 清空；真包 `drivers/win/x64/intel-i40e-x722-1.16.202.6/`（5 文件）与 `.verify.json` 保留；`pxe-assets` 其余产物未动。

---

## 七-E、Windows 驱动库（第 4/5 项：方案级勾选 + 注入摘要，2026-11-29）

> 第 3 项之前是「全量注入」；本轮加上方案级勾选（可选、非必填，默认仍全量），并把「这次注入了哪些包、对目标 build 判成什么」在备料结果里讲清楚。不做：单文件勾选、驱动可用性硬阻断。

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| E-1 | 驱动只能全量注入，没法按方案只带指定包 | `InstallInput.WinDrivers []string`（空 = 全量）；`collectWinPEDriversSelected(assetDir, only)` 只收目录名在 `only` 里的包，64 MB 上限按本次选中集合算；未勾中的包不进 `boot/oobdrv/` 与菜单 `initrd` 行 | 单测：两包场景只勾 A → 注入集合里没有 B 的文件 |
| E-2 | 方案里勾了库里已删除的包会怎样没有定义 | `winPEDriverSet.Unknown` 记录「勾了但库里没有」的包名，备料只告警不 fail（包缺失不影响装机主链） | 单测：`["nope","pkg-b"]` → `Unknown=[nope]` 且仍注入 pkg-b |
| E-3 | 勾选无处可存、页面也看不到可选包 | batch 方案 body 增加可选 `win_drivers` 数组；`handler_pxcetpl.go` 的 `batchWinDrivers` 只收合法包名（`[a-z0-9._-]`、≤64、非 `.trash`），脏值丢弃、缺失/空 = 全量；方案表单新增折叠块「Windows 驱动注入」，含「全部注入」开关 + 每包复选框（带 ✓/△/✗ 徽标） | 单测 `TestBatchWinDrivers_Parse`：`../evil / INTEL / 空串 / .trash / "a b"` 全被丢；`TestPxe_PlanPrepare_PassesWinDrivers` 证明勾选原样进 `PrepareInstall` |
| E-4 | 备料结果只说「已注入 N 个文件」，看不出对当前目标系统是否适用 | `winDriverInjectSummary` 按包生成一行摘要（目标版本 + 每包 ✓精确/△泛段/✗不适用/灰未判定）；`prepareOne` 改为同时返回 `plan.Warnings`，`/pxe/admission/prepare` 响应新增 `warnings` 数组 | live：勾 intel 包备料 → `menu/000c29121789.ipxe.cfg` 只有 5 条 `oobdrv/i40eb68.*`+`i40ebmsg.dll` 的 initrd 行；响应 `warnings` 含「驱动注入摘要（目标 2019 (17763)）：intel-i40e-x722-1.16.202.6 ✓ 精确」 |
| E-5 | 前端没有把 `win_drivers` 序列化 / 回填，且「全部注入」与勾选互相打架 | `app.js`：batch 表单序列化时「全部注入」勾上则不写 `win_drivers`（后端缺省=全量），取消勾选才收集具体包；编辑回填按 body 有无数组勾选复选框并同步开关；勾上开关即禁用具体包复选框 | live：页面可建方案并备料成功；`go test ./internal/web` 断言页面含 `data-wb-driver-toggle / data-wb-driver-block` |

**收尾证据**：`go test ./... -count=1` 全绿（pxe 39.9s、web 40.9s 等 12 包）+ `go vet ./...` exit 0；exe 18,827,776 B / SHA256 `5D6A351A2E5930BF9066E96B35E723BFA91A76023619D202AFBD13D6B1ACB29B`。

**本轮数据清理（已执行）**：live 冒烟建的方案 `drvsel-test` 与应答模板 `drvsel-answer` 已删；准入 `000c29121789`（含在跑任务）已取消并删除；`menu/000c2912178{8,9}.ipxe.cfg`、`boot/oobdrv/*` 已清；真驱动包与驱动库索引保留。

### 七-F 驱动库表格行高压缩（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| F-1 | 驱动库一行被撑到约 90px：单元格里用 `<br>` 塞「主值 + 长说明」两层，适用性副行自我重复（「对 2019 (10.0.17763)：Intel.NTamd64.10.0：版本与架构均匹配（版本与架构均匹配）」），右侧还被截断 | 模板改 `wb-table--compact` + `wb-table-wrap--compact`，两层信息改「主值 + 一行 `.wb-sub` 小字」；`app.css` 新增 `#pxe-drivers` 紧凑块（表 .85rem / th .75rem / badge .75rem，行高 1.2，padding 5px 8px，`height:auto`，按钮 24px） | live 实测行高 47px、表格 `scrollWidth 710` = 容器 `711`（无横向溢出） |
| F-2 | 适用性副行把段名 + 原因 + 括号重复原因整句铺出来 | `shortTierDetail` 剥掉「段名：」前缀与「（…）」重复部分，只留原因；完整 `TierDetail` 进 `title` | 单测 `TestPxeDriverCompactTexts`：`precise` → `版本与架构均匹配` |
| F-3 | 文件 / 大小、硬件 ID、校验时间各占一列，7 列必然横向溢出 | 6 列重排：文件数与体积并入驱动包副行（`5 个文件 · 1.7 MB`），硬件 ID 只留「74 条 / 2 段」（段名全集进 `title`），时间压成 `MM-DD HH:MM`（完整 UTC 进 `title`），操作按钮文案「校验 / 删除」 | live：`<th>` = 驱动包 / 结构 / 适用性 / 硬件 ID / 校验 / 操作 |
| F-4 | 包名里的 `-` 被 `word-break` 折成三行，行高反而更高 | 包名与 `.wb-sub` 一律 `nowrap + ellipsis`，超长走 `title` | live：包名列 `intel-i40e-x722-1.16.202.6` 单行完整显示 |

**收尾证据**：`go vet ./...` exit 0；`go test ./... -count=1` 全绿（pxe 52.2s、web 55.6s 等 12 包）；`sync_static.ps1` 真源≡镜像 64 文件、离线扫描通过；exe 18,830,336 B / SHA256 `72834ED432D92B0F16A78F84E19BD620C12F3941C31261DD60A6C6C5CE6D0938`。页面实拍见 `驱动库_紧凑版.png`。

### 七-G 驱动库三项增强 + 方案级驱动注入三态（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| G-1 | 驱动库「校验」列只显示 `MM-DD HH:MM`，看不出年份 | `PxeDriverItem` 拆 `VerifiedDate`（`YYYY-MM-DD`）+ `VerifiedClock`（`HH:MM UTC`）+ `VerifiedFull`（进 `title`），模板两行展示（日期 mono 主行 / 时间 `.wb-sub`） | live：`2026-11-29` / `02:30 UTC` |
| G-2 | 驱动包一多，驱动库表格把页面拉得很长 | `#pxe-drivers .wb-table-wrap--compact { max-height:26rem; overflow:auto; overscroll-behavior:contain }` + `thead th` sticky（背景 + `inset 0 -1px 0` 分隔线） | live：容器 `maxH=364px`、`overflow=auto`（表头 + 8 行 × 47px），上下左右均可滚 |
| G-3 | 驱动库无法按驱动名 / 适用系统版本检索 | 服务端过滤：`driverLibraryData(q)` + `filterDriverItems`（`strings.Fields` 分词、全词 AND，haystack = 包名 + INF + 段名 + 适用性文案 + 目标标签），`PxeDriversData` 增 `Query/Filtered/Total`；搜索框 `name="q"`、`hx-post /pxe/drivers/list`、`hx-trigger="input changed delay:300ms, search"`、`hx-include="this, #pxe-drv-csrf"`；刷新 / 重新校验 / 行内校验 / 删除全部 `hx-vals` 透传 `q` | live：`q=i40e`、`q=2019`、`q=17763 NTamd64` 均命中 `intel-i40e-x722-1.16.202.6`；`q=zzz-nomatch` 0 行且空态文案带关键词；`name="q" value="2019"` 回填 |
| G-4 | 非 Windows 方案也会带上 Windows 驱动配置，误配后无法取消（老形态只能删光勾选，语义仍像「全量」） | 方案表单加主开关 `data-wb-driver-enable`（**默认不勾**），不勾即序列化 `win_drivers_mode:"off"`；折叠块内 `all/custom` radio 二选一；`InstallSpec.WinDriversMode` 透传，pxe 层新增 `winDriverInjectSkip(mode,names)`（off → skip+告警；custom 且空 → skip+告警），`install.bat` 与菜单 initrd 只在实际收集到包时生成 | live：`ui-drv-off`（kylin、不勾）→ DB body 仅 `{"…","win_drivers_mode":"off"}`，无 `win_drivers`；`ui-drv-test`（windows、custom）→ body `mode:"custom"` + 数组；老方案回填为「启用 + 全部注入」或按非空数组回填 custom，保证老方案仍是全量行为 |
| G-5 | 自定义注入无法在弹框里可视化挑选 | `openDriverPicker` 复用 `#dialog-slot`：5 列（勾选 / 驱动包 / 适用性 / 文件·大小 / 段数），搜索框 `data-wb-drv-filter` 按分词 AND 过滤、空态 `data-wb-drv-nomatch`、计数 `data-wb-drv-count`、确定 `data-wb-drv-confirm` 写回隐藏 input；checkbox 显式 `value = 包名`（否则写出 `"on"`）；弹框内表格 `width:100%` + 列 max-width 消除横向滚动 | live：勾 `intel-i40e-x722-1.16.202.6` → 隐藏 input 为该包名，折叠块提示「已选 1 个包」；重开编辑回填勾选态与包名一致 |
| G-6 | 老方案 body 无 `win_drivers_mode` 时语义要兼容 | `batchWinDrivers` 无 mode 时按「数组空 = all、非空 = custom」回落；mode 大小写归一，非法值回落空；`off` 连带清空 Names | 单测 `TestBatchWinDrivers_Parse` / `TestPxe_PlanPrepare_DriverModeOff` / `TestWinDriverInjectSkip` / `TestPxeConfigPage_ShowsDriverPickBlock` |

| G-7 | 驱动库顶部说明仍写「整个包注入…不做挑选」，与方案级勾选 / 可关闭的现状不一致 | `pxe_drivers.html` 卡片说明改为「整包入库，注入范围由方案决定：全部 / 自定义子集 / 整体关闭（`win_drivers_mode=off`），加载时由 PnP 按硬件 ID 匹配」，文件头口径注释同步 | live：页面说明文本已换新 |
| G-8 | 驱动勾选弹框里包一多（>11 行）撑高弹框、页面被推长，且表头会随滚动跑掉 | 弹框表格：`table-layout: fixed` + 5 列固定占比（`2.75rem / 30% / 24% / 21% / 6rem`），容器 `max-height:22rem`、`overflow-y:auto; overflow-x:hidden`、`header` sticky + 白底 + 底部分隔线 | live（20 个包模拟）：容器 `clientHeight 306 / scrollHeight 836`、`overflowY auto`、`scrollWidth = clientWidth 648`（无横向滚动）；滚动中表头保持吸顶 |

**收尾证据**：`go vet ./...` exit 0；`go test ./... -count=1` 全绿（pxe 53.1s、web 53.1s、pipeline 20.7s、store 18.2s 等 12 包）；`sync_static.ps1` 真源≡镜像 64 文件、离线扫描通过；live 端到端通过（搜索 / 日期两层 / 默认不勾 / custom 与 off body / 老方案回填 / 弹框 20 包滚动）；测试方案 `ui-drv-test`(45)、`ui-drv-off`(46) 已删，DB 仅剩基线模板；服务已停、67/69/8080/8081/2049 无监听；exe 18,851,328 B / SHA256 `732BA91EFF4E60640073E69449BA1CDCF5DE7785703442B3B8A954E9AC9BBFDE`。页面实拍见 `驱动库_搜索与日期两层.png`、`驱动注入_启用与二选一.png`、`驱动注入_弹框勾选.png`、`驱动弹框_多包可滚动.png`、`驱动库_新口径说明.png`。

### 七-H 驱动库：搜索改本地过滤 + 适用性改「全部介质逐份判定」（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| H-1 | 驱动库搜索框输入很卡：每个键都 `hx-post /pxe/drivers/list` 刷新整片，且 `outerHTML` 把输入框整个换掉（焦点丢失、后续字符落到别处） | 改**纯前端过滤**：模板每行带 `data-wb-drv-hay="{{.SearchHay}}"`（服务端拼好的小写串：包名 / INF / 段名 / 结论 / 适配版本 / 文件数 / 体积），`app.js` 新增 `applyDriverLibraryFilter`，`input` 事件就地按「空格分词、全部命中」过滤，并同步「筛出 N / 共 M 个包」摘要与空态行；不再逐键发请求 | live：`2022` / `2019` / `zzz` 即时切换（0 行时显示「没有匹配「zzz」」）；输入无网络往返 |
| H-2 | 适用性只按「第一份 Windows 介质」判定，且列里看不出适配哪个版本；导入 2022 后仍只显示 2019 的结论 | pxe 层新增 `INFMediaTarget` / `MediaMatch`，`DriverPackagesForMedia` / `RevalidateDriversForMedia` 对**全部已导入介质逐份判定**（按 build 升序、去重）；每份介质给出 ✓/△/✗/灰，整体 Tier 取最好结论；页面逐行列出适配版本（`MediaLabels`），完整逐份结论进 `title` | live（本机已导入 2019 + 2022 两份）：`✓ 精确` + `✓ 2019 (10.0.17763)`、`✓ 2022 (10.0.20348)` 两行；`title` = 两份介质各自的结论与原因；单测 `TestDriverPackagesForMedia_AllMediaVerdicts`（双版本命中 / 只给 2008R2 时点名「均不适用」） |
| H-3 | 摘要行挂着「目标介质 2019 (10.0.17763)」徽标，与「按全部介质判定」的新口径冲突 | 去掉该徽标，改为「已导入介质 N 份」（`title` 列出全部版本）；没有任何介质时显示「未导入 Windows 介质，适用性未判定」 | 单测断言模板不再含「目标介质 {{.TargetLabel}}」；live 徽标为「已导入介质 2 份」 |
| H-4 | 重新校验后担心适用性与校验时间不刷新 | 校验 / 重新校验全部改走 `RevalidateDriversForMedia`（按当前全部介质重算 + 写校验时间戳）；按钮 `hx-include` 追加 `[data-wb-drv-filter]`，关键词随请求带走并由服务端 `q` 回填，刷新后搜索词不丢 | live：点行内「校验」→ 时间 `03:33 UTC` → `03:54 UTC`，两个版本结论同时重算；搜索框仍为 `2022`，摘要仍「筛出 1 / 共 1 个包」 |
| H-5 | 多版本挤在一行被省略成「✓ 2019 (10.0.17763)、✓ …」 | 每个适配版本单独一行（`.wb-drv-ver` 块级 + 单行省略），适用性列上限 11rem → 16rem | live：两版本各占一行，行高 61px |

**收尾证据**：`go vet ./...` exit 0；`go test ./... -count=1` 全绿（pxe 25.1s、web 23.3s 等 12 包）；`sync_static.ps1` 真源≡镜像 64 文件、离线扫描通过；live：双介质逐份判定、本地搜索、校验后时间与关键词刷新；服务已停、67/69/8080/8081/2049 无监听；exe 18,870,784 B / SHA256 `F34B2DEEBBA2724AA60AE1B521119EA370BD4D02798D6622D357637FC900D7BB`。页面实拍见 `驱动库_多版本适用性.png`。

## 八、文档索引

- `README.md` — 构建 / 运行 / 测试 / 部署介质 / 已知限制
- `docs/reports/` — 26 份测试与修复报告（含各系统真机实测、NFS 系列、P0、Web 两轮、v3~v6 交付说明）
- `docs/reports/OOB-M1_历史测试记录总账.md` — 三类归并版，逐条对齐 25 份原始报告的原始数字
- `THIRD_PARTY_NOTICES.md`、`gpl-assets/GPL-COMPLIANCE.txt` — 第三方与 GPL 合规


### 七-E 真机回归（VMware WIN2019DRV，2026-11-29 09:2x UTC+8）

- 环境：`D:\test\win-drv\win-drv.vmx`（SATA 20 GB 空盘重建于 buslogic 类型、e1000、MAC `00:0C:29:12:17:88`、BIOS、4 GB），方案 `win_drivers=["intel-i40e-x722-1.16.202.6"]`（只勾一个包），真实介质 `f651cf4972bc`。
- 链路证据：PXE→iPXE→wimboot→WinPE（`NIC probe ok`、`firmware=bios`）→diskpart 全部成功→`fetch: install.wim`→DISM apply→**目标系统驱动注入**→bcdboot→首次引导→登录。
- 注入证据：备料只生成该包 5 个文件（`i40eb68.cat/.din/.inf/.sys` + `i40ebmsg.dll`），`boot/oobdrv/` 与菜单 initrd 行一致；系统内 `pnputil /enum-drivers | findstr /i i40e` 命中 `Original Name: i40eb68.inf`；`hostname=WIN2019DRV`、`IPv4 192.168.17.228`。
- 结论：方案级勾选（子集）不影响装机主链，WinPE 网卡加载与装后 PnP 注入均生效。
- 测试侧备注（非产品缺陷）：Windows 侧不预置表单口令，管理员一次性口令以随机值写入 `boot/unattend-<fw>.xml` 的 `AdministratorPassword`，首次登录后由 FirstLogonCommands 轮换并删除应答文件；VNC 键盘映射里 `*` 必须发 `Shift+8`（keysym 0x38）而非 `0x2a`，否则登录必失败。


### 七-I 介质版本（Linux 也检测）+ 弹框适用版本（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| I-1 | 「系统版本（检测）」列只对 `os_key=windows` 生效，Linux 行一律 `—`；列名也容易被理解成「当前系统版本」 | 列名改**「介质版本（检测）」**；列内容不再按 OS 分支裁剪，Windows 与 Linux 共用同一套「版本 + 来源徽标」渲染 | live：6 份介质全部有值；模板单测断言旧列名不再出现 |
| I-2 | Linux 介质没有版本来源，用户只能看文件名猜 | pxe 层新增 `linuxMetaFromAssets`：依次读介质内 `.treeinfo`（productmd `[general] family/name/version`）→ `etc/os-release`（`PRETTY_NAME`，缺失用 `NAME + VERSION_ID`）→ Ubuntu 的 `.disk/info`；先读已提取到 `iso/<sha12>/` 的副本，没有再直接 `ParseISO9660 + ReadFileBytes` 读整盘 ISO（不解包）；都没有才按文件名推测（新 `guessLinuxLabelFromISOName`） | live：Oracle `Oracle Linux Server 6.10`、Kylin `Kylin Linux Advanced Server-V10`、UOS `UnionTechOS 20`（实测 treeinfo）；Ubuntu `Ubuntu 24.04.5 LTS`（实测 `.disk/info`）；单测覆盖 treeinfo / os-release / `.disk/info` / 文件名四条路径 |
| I-3 | Ubuntu live-server 目录里没有 `.treeinfo`，只按文件名会落到「文件名推测」 | 三类来源共用一个 `readFileFromISO`（整盘 ISO 内按 Joliet 路径读取，只读目标区间）；Ubuntu 的 `.disk/info` 命中后再裁掉 `"Noble Numbat" - Release amd64 (...)` 后缀与 `Ubuntu-Server` 前缀 | live：Ubuntu 行来源徽标为「实测」而非「文件名推测」 |
| I-4 | Linux 行没有「重新检测」按钮，检测结果无法重算 | 按钮对全部 `iso-image` 行渲染；`/pxe/iso/detect` 的 Toast 改为「检测完成：<展示名>」，Windows 仍按 build 文案，来源为推测时注明 | live：Ubuntu 行点「重新检测」后由文件名推测转为 `.disk/info` 实测 |
| I-5 | 重启后「大小」列全变 0（清单不持久化 size，`json:"-"`，只有导入当次进程内有值） | `ISOList` 在 `Size==0` 时只读 `os.Stat` 落盘文件补齐，不参与完整性校验 | live：重启后 6 行大小恢复（Kylin 4,696,293,376 / Ubuntu 4,080,486,400 等） |
| I-6 | 自定义注入弹框的「适用性」列只有 `✓ 精确` + 一行原因，看不到适配哪个版本 | 隐藏目录块补 `data-drv-media="{{.MediaText}}"` / `data-drv-media-full="{{.MediaFull}}"`；`openDriverPicker` 把 media 按「、」拆成每个版本一行（`.wb-sub`），完整逐份结论进 `title`；弹框适用性列 24%→30%、包名 30%→26%、文件列 21%→18% | live：弹框适用性列 `✓ 精确` / `✓ 2019 (10.0.17763)` / `✓ 2022 (10.0.20348)` 三行完整；`clientWidth == scrollWidth == 663`（无横向滚动） |
| I-7 | 驱动表「重新校验」只刷 `#pxe-drivers`，方案页弹框读的隐藏目录不更新，仍是旧版本清单 | 新增模板 `pxe_driver_catalog.html`（同结构 + `hx-swap-oob="outerHTML"`，`id="wb-driver-catalog"`）；`/pxe/drivers/verify` 响应 = `#pxe-drivers` 片段 + OOB 目录，按 id 原地替换 | 接口实测：verify 响应含 1 个 OOB 目录、`data-drv-media` 为最新两版本；单测断言 OOB 与属性契约 |

**收尾证据**：`go vet ./...` exit 0；`go test ./... -count=1` 全绿（pxe 24.3s、web 24.5s 等 12 包）；`sync_static.ps1` 真源≡镜像 65 文件、离线扫描通过；live：6 份介质版本全部有值且 Linux 三份为实测、Ubuntu 由推测转实测、重启后大小列恢复、弹框适用性列三行版本、校验响应带 OOB 目录；exe 18,889,728 B / SHA256 `054E4D5E5F6C50FFCEFBD38FEAB246F56650C1E76D6E45C3EC82A42237C4085B`。页面实拍见 `介质版本_检测列.png`、`驱动弹框_适用版本.png`。


### 七-J 系统版本改为「介质单一来源」，方案不再登记版本（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| J-1 | 版本散在两处：方案登记「目标系统版本」，介质又检测一次；两边不一致时靠文件名子串「择优」，选错介质只有装机时才暴露 | 删除方案的「目标系统版本」字段（`pxe_config_page.html` / `handler_pxe_plan` / `batchScalarFields` 全链路停读 `os_version`）；`PrepareInstall` 先解析介质，再由 `installVersionForMedia` 取版本，介质版本成为唯一来源 | 单测 `TestAutoMatch_MultiHitTakesFirstWithWarning`、`TestPrepareInstall_*` 全绿；live「装机方案」页无 `name="os_version"`、无「目标系统版本」字样 |
| J-2 | 没有可持久化的「版本记号」，展示名（display）被拿来当版本，含空格/中文，无法进菜单与应答 | `iso_meta` 新增 `version` 列（迁移 007，`user_version 6→7`）；`normalizeVersionToken` 只允许字母数字 `. - _ / :`、≤32、禁空白，`v10→V10`；`display` 仍只作展示，不参与判定 | live 启动后 DB `user_version=7`；6 份介质版本 `6.10 / V10 / 20 / 24.04.5 / 2019 / 2022` 全部有值；store 单测覆盖 version 列往返 |
| J-3 | 检测不到版本时无兜底，直接进菜单会拿到空串 | 介质列表新增「补版本」（`POST /pxe/iso/version` + `SetManualISOMeta`），标「待补版本（必填）」；再次「重新检测」读出版本才覆盖人工值，读不出则保留人工版本并只刷新展示名/时间 | live：非法 `V10 SP3` → Toast「版本号不能包含空格…」；`6.10.1` 落库并显示「人工」；「重新检测」恢复实测 `6.10` |
| J-4 | Windows 版本若要求手填展示名，会把自由文本混进版本记号 | 人工只填 build（`17763` 或 `10.0.17763`，`parseWinBuild`），版本由 `windowsVersionToken(build)` 派生为 `2019/2022`，展示名仍用 WIM 的 `Display` | 单测 `parseWinBuild` 正反例；live 两份 Windows 介质 `2019 / 2022` |
| J-5 | 必填只靠前端禁用按钮，直接 POST 就能落一条无版本模板，装机时才炸 | 三层 fail-closed：介质列表禁用「存为模板」；模板 create/update 统一 `templateISOVersionReady`（T-124）；`PrepareInstall` 的 `installVersionForMedia` 再拒一次（sha12 空/无版本/非 ipxeSafe） | live：伪造 `iso_sha12=000000000000` 创建模板 → 200 + error Toast「该介质还没有版本号…」，`/ui/templates?kind=iso` 无该记录；单测 `TestTemplateCreate_RejectsISOWithoutVersion` 锁定 create 与 update 两个入口 |
| J-6 | 方案层保留 `24.04` 默认值，空版本永远被掩盖 | `install_spec.go` 删除默认值与空格校验，`OSVersion` 只作内部兼容透传（Web 已不传）；空格校验迁到「补版本」入口（T-104/T-125 语义保留） | 单测 `TestSetManualISOMeta_CodeOSVersionSpace`、`TestSetManualISOMeta_CodeMediaVersionInvalid` |
| J-7 | preseed 的 `d-i mirror/http/directory` 用 `@@OS_VERSION@@` 拼出 `/iso/24.04` 这种不存在的目录 | 新增 `install_dir` 变量（`installURLPath(install_url)` → `/iso/<sha12>/`），`preseed.txt` 改用它；`RenderTemplate` 无 URL 时兜底 `/iso/` | golden `golden_preseed.seed` 更新；`TestTemplates_RenderGoldenAllFour` / `ServiceTemplatesAndRender` 全绿 |
| J-8 | 迁移测试先 `Migrate` 到最新再回补旧版 DDL，007 的 `ALTER ADD COLUMN` 重复执行报 duplicate column | 迁移类用例改 `newBareDB`（只建空库、不预迁移）再 `applyUpto` 模拟老库；`iso_meta` 的 Get/List 扫描补 `version` 列 | `go test ./internal/store -count=1` 全绿；`TestMigrate004/005` 到 7 通过 |
| J-9 | 新增「补版本」弹层的代码插到了 `openIpxeTemplateDialog` 声明与函数体之间，把函数头吃掉，整份 `app.js` 报 `Uncaught SyntaxError: Unexpected identifier 'document'`；整站 JS 不执行，装机模板四个分区按钮全部点不动 | 恢复 `function openIpxeTemplateDialog(item) {` 并保留 `if (!slot)` 守卫；`sync_static.ps1` 增加 `node --check` JS 语法门禁（无 node 时明确 SKIP），把「一个括号错误 = 全站按钮失效」拦在同步阶段 | live：刷新后控制台 0 个 error；「介质导入 / 应答模板 / 启动菜单 / 装机方案」逐个点击均切到对应面板；「补版本」弹层可打开、可取消；`[js_guard] OK: node --check 通过（5 个自有 JS）` |

**收尾证据**：`go test ./... -count=1` exit 0（pxe 28.9s、web 25.4s、store 10.8s 等 12 包）；`sync_static.ps1` 真源≡镜像 65 文件、离线扫描通过、`node --check` 5 个自有 JS 通过；live（新 exe，DB 6→7）：介质页 6 行版本齐全、补版本/非法版本/重检测覆盖语义逐项通过、模板创建对无版本介质 T-124 拒绝且不落库、有版本介质创建成功（校验后删除）、方案页无版本字段、四个分区按钮逐个可切换、补版本弹层可开可关、控制台 0 error；exe 18,911,232 B / SHA256 `11747A29835E360D9D7CBF77D4DCEC963CE2519A86B3FEA509606C2A8F0EF0BB`。

### 七-K 厂商 Profile 新增「厂商驱动」资料库（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| K-1 | 厂商网卡 / 存储驱动入口散在浏览器书签与个人笔记里，现场装系统要临时找 | 「厂商 Profile」下新增子页 `GET /profile/drivers`，与 Profile 页共用两个页签；只存厂商**官网下载页 / 文档页**，不做下载代理、不存带 token 的直链、不存账号口令 | live：页签互跳正常，`/profile` 与 `/profile/drivers` 均 200 |
| K-2 | 内置条目无法覆盖全部现场型号，又不能每次重装都手填 | 内置 25 家厂商（国内 11：华为、新华三、浪潮、联想、曙光、中兴、超聚变、宁畅、烽火、长城、宝德；国外 5：Dell、HPE、Supermicro、Cisco、Fujitsu；网卡芯片 6：Intel、Broadcom、NVIDIA Mellanox、Marvell、Realtek、Chelsio；RAID 3：Microchip Adaptec、Areca、HighPoint），`id=b-* + seed_key` 稳定标识，首次启动灌入 `data/profiles/vendor-drivers.json` | 首次启动文件 25 条；`internal/profile` 单测断言 ≥20 条、全部 https |
| K-3 | 内置条目只读会挡住「链接换域名 / 厂商合并」的现场修正 | 内置条目允许直接改、删；删除持久化、重启不复活；「恢复内置」只按 `seed_key` 补缺失项，**不覆盖人工改过的内置条目** | 单测覆盖「删内置 → 跨重启仍缺 → 恢复回来」与「改过内置 → 恢复不覆盖」；live 删 `b-intel` 后列表消失、restore 后回来 |
| K-4 | 手工新增和内置混在一起，分不清来源；客户端还能伪造 `id/source` | `id=m-<16 hex>`、`source=manual`，`id/source/seed_key` 由服务端掌握并忽略客户端同名字段；类别只接受 `nic/storage/mixed` | 代码核对：`Create` 强制 `m-* / manual`、`Update` 用 `keep.ID/SeedKey/Source` 回填，客户端同名字段不参与落库 |
| K-5 | 下载地址一旦允许任意协议或带账号信息，容易变成钓鱼 / 失效入口 | URL 白名单：仅 `https://`、host 非空、禁 userinfo、长度 ≤512；文本字段有长度上限；非法输入统一 T-126 | 单测：`http://`、`ftp://`、`https://u:p@host`、空 host 全部拒绝；live `http://` 提交返回错误 Toast |
| K-6 | 列表 8 列时整页横向滚动，改 6 列仍溢出；内置条目的通用版本说明每行重复占高度 | 收敛为 4 列（厂商/类别、产品与适用、下载入口、操作），`wb-table-wrap` 内滚动 + 固定列宽 22/48/16/14% + 单元格换行；通用「以官网当前发布为准」不再显示，只显示人工填写的 `version_note` | live 774×690 视口：文档无横向滚动，行高明显下降，表格宽度 = 容器宽度 |
| K-7 | 25 条内置只能上下翻，现场查找慢 | 搜索框纯前端即时过滤（厂商 / 产品 / 类别 / 适用系统 / 备注），显示「匹配 N 条」，无结果显示空态；不发请求、不丢焦点 | live：输入 `intel` 后「匹配 1 条」，仅 Intel 行可见 |
| K-8 | 驱动链接变更没有审计，出问题查不到谁改的 | `/profile/drivers`→create、`:id/update`→update、`:id/delete`→delete、`/restore`→update；`target_kind=profile_driver`，审计筛选下拉增加「厂商驱动」 | live 审计页可按「厂商驱动」筛选，本轮新增/修改/删除/恢复均有记录 |
| K-9 | 内置链接只做过格式校验，没做过可达性核验 | 对 25 条逐条 HTTP 探测；把 404/失效的 Chelsio、Areca、HighPoint 改为 `service.chelsio.com`、`areca.us/support/downloads.html`、`highpoint-tech.com`，其余 403 为站点反爬、405 为 HEAD 不支持，GET 可达 | 修正后三条均可达（HttpOnly 站点的 403/405/406 为反爬或 HEAD 不支持，GET 可访问）；宝德 504 为站点偶发，搜索快照可访问 |

**收尾证据**：`go test ./... -count=1` exit 0（profile 2.7s、web 23.6s 等 13 包全绿）；`sync_static.ps1` 真源≡镜像 68 文件、离线扫描与 `node --check` 通过；最终 exe 在干净目录首启：自动生成 25 条内置、页面 200、`共 25 条`；live CRUD：新增 200（`driverSaved` + 成功 Toast）、修改 200、删除 200、恢复 200、非法 `http://` 返回 T-126 文案；浏览器 774 宽无横向滚动、搜索 `intel` 命中 1 条；测试结束已停进程并确认 67/69/8080/8081/2049 无监听；exe 18,980,352 B / SHA256 `A97CCB5E51ABECC3B6FC9497AEF26E938F0A80B522A3EE4E672AFFA782CB31B6`。

### 七-L 应答模板新增「系统语言」「键盘布局」（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| L-1 | 结构化应答模板把 `lang en_US.UTF-8` / `keyboard us` 写死，现场要装中文系统只能手改应答文件，重启模板又丢 | 结构化 profile body 增加 `locale` / `keyboard`；Linux 渲染统一消费：kickstart → `lang <locale>` / `keyboard <keyboard>`，preseed → `d-i debian-installer/locale string <locale>` / `d-i keyboard-configuration/layoutcode string <keyboard>`，autoinstall → `locale:` / `keyboard.layout:` | 单测逐格式断言渲染原文；live 保存后 `/ui/templates?kind=answer` 的 body 含 `"locale":"zh_CN.UTF-8","keyboard":"cn"`，重新编辑下拉正确回填 |
| L-2 | 语言 / 键盘是自由文本会带出注入与乱枚举（换行、`fr_FR.UTF-8`、`de`） | 后端白名单：`locale ∈ {en_US.UTF-8, zh_CN.UTF-8}`、`keyboard ∈ {us, cn}`；空值分别归一 `en_US.UTF-8` / `us`；非法值 T-79；前端只给固定下拉，空选项由后端归一 | 单测覆盖语言注入、键盘换行、非法 locale / keyboard 全部拒绝；空值渲染与旧模板逐字节一致 |
| L-3 | Windows 的 UI 语言来自安装介质 `install.wim` 的语言资源，表单放开会给出「英文介质装中文」的假承诺 | Windows 把 `locale` / `keyboard` 列进 Linux 专属字段：提交了也忽略并进诊断清单；产物保持 `<InputLocale>en-US</InputLocale>` / `<UILanguage>en-US</UILanguage>`；表单在 Windows 下隐藏两个下拉，只显示「语言由安装介质决定，这里不单独设置」 | 单测：Windows 夹带 `zh_CN.UTF-8` / `cn` 不报错、产物与干净 Windows 应答一致、忽略清单含两项；live 切 Windows 后下拉 `display:none`、说明块可见 |
| L-4 | 老模板 body 没有这两个键，升级后不能改变原产物 | `parseProfileConfig` 对缺失键走默认值；序列化空 SELECT 跳过；只对结构化 profile 表单生效，纯文本应答模板（`kickstart.txt` / `preseed.txt` 等）保持原硬编码不变 | pxe 全量 + web 契约测试全绿；`v4ExpectedProfileFields` 增至 24 项，镜像同步后字段集合完全匹配 |

**收尾证据**：`go test ./internal/pxe -count=1` exit 0（22.6s）；`go test ./... -count=1` exit 0（13 包，pxe 22.6s、web 26.9s）；`sync_static.ps1` 真源≡镜像 68 文件、离线扫描与 `node --check` 通过；浏览器 live 774×690：麒麟模板保存 200、body 含两项、编辑回填 `zh_CN.UTF-8` / `cn`，切 Windows 后字段隐藏且说明可见、文档无横向滚动；**未验证**：中文 + text 安装界面在真实 anaconda 的字体表现、`keyboard=cn` 在 Kylin/UOS/Ubuntu 安装器的实际支持度、中文 Windows ISO 下仍固定 en-US 是否需要补介质语言检测；exe 18,984,448 B / SHA256 `051A54C007B681574CF25AC762EB9A1830CC890C9C1B32C2AAFC05DA587649A3`。

### 七-M 应答模板支持非 /24 静态网络（掩码）（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| M-1 | 表单只有静态 IP / 网关 / DNS，应答与内核 `ip=` 都写死 `/24`，/22、/23、/25 网段装完必不通 | 结构化 profile body 增加 `netmask` 点分字段；空值归一 `255.255.255.0`（/24），模板显式 > 准入目标 `vars.netmask` > 默认 | 单测：/22 模板覆盖准入 /24；老 body 无字段仍 /24，准入 /22 时回退采用 |
| M-2 | 掩码是自由文本会带出 CIDR 简写、非连续掩码、`/0`、`/32`，下游 anaconda / Windows Setup 行为不可控 | 后端 `normalizeProfileNetmask`：严格点分四段、无前导 0、高位连续、前缀 1–31，非法 T-79；前端 `netmaskPrefix` 同口径即时提示「当前按 /22」 | 单测拒绝 `24`、`255.0.255.0`、`0.0.0.0`、`255.255.255.255`、`255.255.255.00`、带 `/25` 的输入；live 输入非法掩码提示「掩码格式不正确」 |
| M-3 | 四处应答渲染器各自写死 `/24`，只改一处会出现应答与真实网段不一致 | kickstart 用 `--netmask=<mask>`；preseed 用 `d-i netcfg/get_netmask string <mask>`；autoinstall / Windows unattend 用换算后的 `<ip>/<prefix>` | 单测逐格式断言 `/22` 原文：kickstart、preseed、autoinstall、Windows 各一条 |
| M-4 | iPXE 内核 `ip=` 取准入目标掩码，与模板里显式 `/22` 可能一大一小，内核阶段就丢网关 | `SpecFromInput` 读取 `profileStaticNetmask` 写入 `spec.Netmask`（`NetmaskFromProfile=true`）；模板值与准入值不同时计划加非阻断告警 | `TestSpecNetmaskFromProfileDrivesKernel`：模板 /22 覆盖准入 /24，`compositeImgargsNet` 输出含 `:255.255.252.0`；老模板继续用准入掩码 |
| M-5 | 表单仍只有三列，现场不知道掩码该填点分还是 CIDR | 「网络与系统 → 静态网络」改静态 IP / 子网掩码 / 网关 / DNS 四列；掩码输入框即时显示 `/22` 换算，静态 IPv4 校验加入掩码专用分支 | live 774×690：字段可见、`255.255.252.0` 显示「当前按 /22」、保存后 body 含 `"netmask":"255.255.252.0"`、编辑回填正确、页面 `scrollWidth=759` 无横向溢出；`v4ExpectedProfileFields` 增至 25 项 |

**收尾证据**：`go test ./... -count=1` exit 0（13 包，pxe 28.0s、web 32.4s）；`go vet ./...` exit 0；`sync_static.ps1` 真源≡镜像 68 文件、离线扫描与 `node --check` 通过；live 新建麒麟 /22 模板保存 200，`/ui/templates?kind=answer` body 含 `static_ip=192.168.16.5` / `netmask=255.255.252.0`，编辑回填 `/22`，非法掩码即时提示；测试结束已停进程并确认 67/69/8080/8081/2049 无监听；exe 18,990,080 B / SHA256 `5CC27621855B8A3D5F57FC7BB29B008D8EE353588BC7A11D5C8CF994C720318B`。**未验证**：Kylin/UOS/Ubuntu 安装器对 `/31` 的接受度、Windows Setup 对 `Address="ip/prefix"` 非 /24 的接受度、`gateway` 是否落在掩码子网内的阻断策略（当前只做字段校验，不做子网归属硬拒）。

### 七-N Debian 作为独立 preseed 族接入（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| N-1 | Debian 与 Ubuntu 都用 d-i preseed，但安装源、包组、桌面任务、partman 配方和介质识别不同，直接塞进 Ubuntu 分支会生成 `ubuntu-desktop` / Ubuntu 镜像口径 | `family.go` 新增 `FamilyDebianPreseed`；`target_os=debian` 且 `answer_format` 只允许 `preseed`；`install.go` 选 `install_menu_debian.txt` | 单测 `TestAnswerFamily_Classify` / `TestRenderProfileAnswer_DebianPreseed` / `TestPrepareInstall_DebianPreseedMenu` 全绿；Debian 产物无 `ubuntu-desktop`、`casper`、`subiquity`、`inst.ks` |
| N-2 | Debian 安装器认 `preseed/url=`，不认 RHEL 的 `inst.repo` / `inst.stage2`；答案扩展名仍是 `.seed` | Debian 菜单按 `auto=true priority=critical preseed/url=<答案>` 组合，UEFI 分支保留 `initrd=initrd.img`；答案名沿用 `answer/<stem>.seed` | `TestPrepareInstall_DebianPreseedMenu` 断言 imgargs 与答案扩展名 |
| N-3 | d-i 的 apt 源必须是一个安装树目录，整盘 ISO 文件不能当 apt 源；OOB-M1 在 8081 端口，默认 80 会取不到包 | 新增 `resolveDebianInstallURL` 只返回 `/iso/<sha12>/` 目录 URL，并检查 `dists/` 存在；`renderDebianPreseedAnswer` 写 `mirror/http/hostname=host:8081`、`directory=/iso/<sha12>/`，不依赖可能不存在的 `mirror/http/port` | 单测断言 host 含 `:8081`、directory；缺 `dists/` 时仅产生「Debian 安装源未解包」告警，不把整盘 ISO 冒充 apt 源 |
| N-4 | Debian 的桌面包名是 `task-desktop`，不是 `ubuntu-desktop`；`desktop` 白名单原先没有 Debian | `desktopAllowedForOS` 增加 `debian-desktop`（只允许 Debian）；渲染 `tasksel/first multiselect standard, desktop`；前端桌面下拉与说明同步 | 单测 `debian-desktop` 产物只出现 Debian task；Windows / Ubuntu 行为不变 |
| N-5 | Debian ISO 文件名/卷标可识别，但旧 `classifyMediaOS` 不认；`.disk/info` 也没有读取 | `classifyMediaOS` 增加 Debian 分支；`iso_service.go` 读取 `.disk/info` 参与识别；介质 `os_key` 可回填 `debian` | `TestClassifyMediaOS_RealFiveMediaSignals` 新增 `debian-12-netinst` 通过 |
| N-6 | 纯文本 preseed 模板原先只允许 Ubuntu，Debian 会被 T-113 误拒 | `install_spec.go` 的纯文本格式守卫放行 `debian + preseed`；其它 OS 仍拒绝 | `TestPrepareInstall_AnswerFormatOSGuard` 新增「preseed 配 Debian」通过 |
| N-7 | 前端没有 Debian 选项，`answer_format` 分组只对 Ubuntu 显示，切 Debian 后无法选格式；自动项文案只写 autoinstall | 目标系统两处下拉增加 Debian；分组规则支持 `os:ubuntu|debian` 多值命中；自动格式文案改为「按目标系统：Ubuntu 为 autoinstall，Debian 为 preseed」；桌面下拉增加 Debian 图形桌面 | live 774×690：目标系统可选 Debian，应答格式出现 preseed 选项，桌面说明切换为 Debian；保存「Debian12测试」成功，`/ui/templates?kind=answer` body 为 `"target_os":"debian"` |

**收尾证据**：`go test ./... -count=1` exit 0（13 包，pxe 20.1s、web 24.4s）；`go vet ./...` exit 0；`sync_static.ps1` 真源≡镜像 68 文件、离线扫描与 `node --check` 通过；live 774×690 新建 Debian 模板保存 200，body 含 `target_os=debian`，页面无横向溢出；测试结束已停进程并确认 67/69/8080/8081/2049 无监听；exe 19,016,192 B / SHA256 `D06EAEB4868099D854B10DCA9647EA1FD9B1753B4C9F5B551245D66E85089255`。**未验证**：没有 Debian 12 真实 ISO / 虚拟机，未跑 d-i 端到端；`/iso/<sha12>/` 下 `dists/` + `pool/` 的 Debian 安装树尚未由 ISO 导入自动解包（当前要求现场预先准备，缺 `dists/` 会告警）；`mirror/http/hostname` 带 `:8081` 在 Debian 12 d-i 的接受度未真机确认。

### 七-O SUSE 作为独立 AutoYaST 族接入（2026-11-29）

| # | 问题 | 改法 | 验证 |
|---|---|---|---|
| O-1 | SUSE / SLES / openSUSE 用 AutoYaST XML，既不是 kickstart 的 `part/logvol`，也不是 d-i 的 preseed；塞进任一旧族都会生成安装器不认的答案 | `family.go` 新增 `FamilySuseAutoYaST`；`target_os=suse`、`answer_format=autoyast`；空格式归一 `autoyast`，显式 preseed / autoinstall 直接 T-79；`autoyast` 只允许 SUSE | `TestAnswerFamily_Classify` 与 SUSE 渲染单测锁定；`go test ./...` 全绿 |
| O-2 | AutoYaST 字段与 RHEL / Debian 完全不同，不能复用模板 | `renderSUSEAutoYaSTAnswer` 生成 `<language>` / `<timezone>` / `<networking>` / `<users>` / `<partitioning>` / `<software><patterns>`；root 口令只写 SHA512-crypt 密文并标 `encrypted=true`；桌面选 `suse-desktop` 时追加 `gnome_desktop` pattern | `TestRenderSUSEAutoYaSTAnswer` 校验 XML 可解析、root 密文、patterns、无 kickstart / preseed 关键字 |
| O-3 | SUSE 的 LVM 结构未实现，若输出半套 LVM 会让安装器分区失败 | 自动 LVM / 表单 LVM 一律 T-79，要求改用 advanced XML；`validateAutoYaSTFragment` 校验片段完整，拒绝 DOCTYPE / `<?xml` / `<script` / 整份 `<profile>` / 外层 `<partitioning>` | `TestRenderSUSEAutoYaSTAnswer_RejectLVM`、`TestRenderSUSEAutoYaSTAnswer_AdvancedXML` 通过 |
| O-4 | SUSE 不认 `inst.ks` / `inst.repo` / `preseed/url`；整盘 ISO 文件也不能直接当 `install=` 源 | 新增 `install_menu_suse.txt`：`kernel` + `initrd` + `imgargs linux autoyast=<XML> install=<安装树目录>`；UEFI 分支补 `initrd=initrd`；`resolveSUSEInstallURL` 只在磁盘存在 `iso/<sha12>/repodata/` 时给目录 URL，否则回落 `/iso/` 并加告警 | `TestPrepareInstall_SUSEAutoYaSTMenu` 断言答案 `.xml`、`imgargs linux`、`autoyast=` / `install=`、无 RHEL / d-i 参数 |
| O-5 | SUSE 介质内核名是 `boot/x86_64/loader/linux`，不是 `vmlinuz`，旧识别会漏内核 | `safeArtifactName` 放行 `linux`；`artifactKind` 归 kernel；`kernelRank` 给 `boot/x86_64/loader` 目录和 `linux` 文件名加分；`initrd` 按 `initrd*` 识别 | `TestSUSEKernelArtifactNames` 通过；`classifyMediaOS` 新增 `sles-15-sp5`、`opensuse-leap-15.5` 归类为 `suse` |
| O-6 | 前端没有 SUSE 目标系统、AutoYaST 格式、SUSE 桌面与联动，切过去无法保存合法模板 | 两处目标系统加 `SUSE (SLES / openSUSE)`；应答格式分组放行 `os:ubuntu|debian|suse`，新增 `autoyast`；桌面加 `suse-desktop`；`syncProfileAnswerFormat` 在 SUSE 禁用 preseed、非 SUSE 禁用 autoyast；SUSE 下禁用 `auto_lvm` 与 `lvm`，已选 `auto_lvm` 回退 `auto_plain` | live 774×690：目标系统可选 SUSE，preseed 禁用 / autoyast 可用，`auto_lvm` 与 `lvm` 禁用，SUSE 桌面可选，页面 `759×759` 无横向溢出 |
| O-7 | 纯文本 `autoyast` 单文件会被旧模板守卫误放行；菜单预览也不会出现 SUSE | `install_spec.go` 拒绝纯文本 `autoyast`；`templates.go` 为 `autoyast` 映射 `.xml`；`menu_preview.go` 增至 7 份内置菜单并补 SUSE | live 启动菜单下拉可选「SUSE AutoYaST」，弹层正文含 `:start` / `imgargs linux` / `autoyast=`；`TestMenuTemplateTexts_ExposesBuiltinMenus` 通过 |

**收尾证据**：`go test ./... -count=1` exit 0（13 包，日志 `D:\test\suse-full-test.log`）；`go vet ./...` exit 0（`D:\test\suse-vet.log`）；`sync_static.ps1` exit 0，镜像 68 文件、离线扫描与 `node --check` 通过；新 exe 19,054,080 B / SHA256 `25144D572A7ACFFD22650C9AB4228CDC109108747B0B2903CF2580612B1142B4`。live 774×690 保存「SUSE15测试」200，`/ui/templates?kind=answer` body 为 `"target_os":"suse","answer_format":"autoyast","desktop":"suse-desktop"`；内置菜单预览含 `install_menu_suse.txt`；测试结束已停进程并确认 67/69/8080/8081/2049 无监听。**未验证**：没有 SLES 15 / openSUSE Leap 15 真实 ISO、虚拟机或真机，未跑安装器端到端；AutoYaST 的 `enhanced_base` / `gnome_desktop` pattern 名、`eth0` 静态网卡名（真实环境可能是 `ens33`）、`keyboard=cn` 与 `size=max` 的接受度未核对；`/iso/<sha12>/repodata/` 及 RPM 树尚未由 ISO 导入自动解包；SUSE 自动 / 表单 LVM 仍为 T-79，只提供 advanced XML 入口。


