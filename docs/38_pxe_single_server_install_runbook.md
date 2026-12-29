# 单台服务器 PXE 装机 · 详细操作流程（Runbook）

> 目标读者：要在机房给**一台**服务器装系统的运维工程师。
> 本文按「第 0 步 → 第 8 步」写，每一步说明：**做什么、在哪个页面、每个字段填什么、这个字段/选项/按钮是干什么的、填错或留空会怎样、怎么算成功**。
> 配套总览见 `37_operation_guide.md`；端点契约见 `21_m4_api_contract.md`；链路实现见 `project/backend/internal/pxe/`。

---

## 本版变更（务必先读 30 秒）

本轮代码已把 PXE 装机从「需手工补引导链」改造成「页面一键打通」：

- **全链路已打通**：`DHCP → iPXE → 启动菜单 → 内核/initrd → 应答文件` 由「一键装机」自动编排生成并登记，目标机 PXE 启动时自动逐跳取用，**全程无需手工填路径、无需改代码、无需手工补引导链**。
- 旧版正文里「当前构建全链路未打通」「附录 A 手动补齐引导链」「附录 B 代码修复建议」，以及 `M4-R-08 / AC-PXE-25` 之类「端到端自动装机遗留风险」表述**已全部作废**，本版按新 UI 重写。
- 仍需保留的两条边界（不是"打通"问题，是工具定位问题）：① **GPL 引导器随安装包附带（`gpl-assets/`），首次启动自动落盘并回填 SHA256**，正常无需人工导入（缺项时才用第 3 步的可选手动替换流程）；② **工具只验证到服务端分发逻辑**，真实网卡 PXE 引导与操作系统内部安装需现场验证（见附录二）。

> 一句话：安装包已自带四个架构的 GPL 加载器，你只需准备目标 OS 的 ISO，在「装机服务」页填一次「一键装机」表单，点一次按钮并确认，然后让目标机 PXE 启动即可。

---

## 第 0 步：准备清单与规划表

### 0.1 准备清单（开工前备齐，否则中途会卡）

| # | 物品 | 说明 / 怎么定 |
|---|---|---|
| 1 | **一台装工具的本机** | 放 `oob-m1-windows-amd64.exe`，且有一块网卡接在**装机网段**上；DHCP/TFTP/HTTP 都绑这块网卡的 IP |
| 2 | **目标机（要装系统的那台）** | 网卡支持 PXE 网络引导；知道它是 BIOS 还是 UEFI（三种加载器已随包附带，不需要你挑文件） |
| 3 | **同一装机网段** | 工具机与目标机在同一二层网段，工具机 IP、目标机 IP、网关在同一子网；例 `192.168.50.0/24` |
| 4 | **目标机 BMC 凭据（可选）** | 若希望一键装机**自动**下发「下次 PXE 启动」，需先登记该资产的 BMC（IPMI/Redfish）账号口令；不登记也能装机，只是第 7 步要手动让目标机进 PXE |
| 5 | **目标 OS 安装 ISO** | 如 Ubuntu 22.04 / CentOS 7 的 `.iso`；用于提取 `vmlinuz` / `initrd.img`。Windows 见附录二「wimboot 骨架限制」 |
| 6 | **GPL 引导器** | **随安装包附带**（`gpl-assets/`：BIOS / UEFI x64 / UEFI ARM64 / wimboot 四个）。首次启动自动落盘到 `pxe-assets/boot/` 并回填真实 SHA256，通常**无需任何操作**；只有在缺某个架构或想换官方最新版时才走第 3 步的可选替换流程。GPLv2 源码获取方式见包内 `GPL-COMPLIANCE.txt` |

### 0.2 规划表（把这些值先定好，第 5 步会逐个填进表单）

以「工具机与目标机接同一台交换机、独立装机网段 `192.168.50.0/24`」为例：

| 项 | 示例值 | 含义 / 怎么定 |
|---|---|---|
| 工具机装机网卡 IP（`bind`） | `192.168.50.10` | 工具机接在装机网段上的那块网卡的**静态单播 IP**；PXE 的 DHCP/TFTP/HTTP 都绑它 |
| 目标机装机 IP（`target_ip`） | `192.168.50.100` | 装机期间给目标机用的 IP，写进内核参数 `ip=` 与应答文件；装完由 OS 接管 |
| 网关（`gateway`） | `192.168.50.1` | 目标机默认网关，写进内核参数 `gw=`；纯内网装可填工具机 IP 或同网段网关 |
| `next_server` | 留空（= `bind`） | 目标机从哪里拉引导/内核/应答；一般与 `bind` 相同，**留空即自动取 `bind`** |
| DHCP 模式（`dhcp_mode`） | `proxy` | `proxy`=只补「从哪启动」不分配 IP（现网推荐）；`standalone`=自己分配 IP（仅隔离专网，否则与现网 DHCP 冲突） |
| 目标机固件 | BIOS / UEFI x64 / UEFI ARM64 | 决定第 3 步导入 `undionly.kpxe` / `ipxe.efi` / `ipxe-arm64.efi` |
| 目标 OS（`os_type`） | `ubuntu` / `centos-rhel` / `kylin` / `uos` / `openeuler` / `debian` / `suse` / `windows` | 决定启动菜单分支；openEuler 复用 el7plus kickstart、默认无桌面；Windows 仅骨架，见附录二 |
| OS 版本（`os_version`） | `22.04` / `7.9` | 写入菜单与应答文件 |
| 应答模板（`template`） | `kickstart` / `preseed` / `autoinstall` / `unattend` | RHEL 系→kickstart；Debian/Ubuntu 传统→preseed；Ubuntu 22.04+→autoinstall；Windows→unattend（骨架） |
| 主机名（`hostname`） | `node-01` | 写进应答文件 |
| 本机 ISO 路径（`iso_path`） | 如 `D:\iso\ubuntu-22.04.iso` | 留空则复用此前已导入的内核/initrd；第一次装机建议填 |
| 关联资产 ID（`asset_id`） | 可留空 | 填了会自动下发「下次 PXE 启动」；留空只生成引导链 |

---

## 第 1 步：启动工具，进入「装机服务」

**做什么**：把工具跑起来，打开装机服务控制台。

1. 把 `oob-m1-windows-amd64.exe` 放到工具机某目录，**双击启动**。
   - 首次运行自动在同目录生成 `oob-m1.key`（主密钥）与 `oob-m1.db`（资产/审计库）。
   - **本轮无需再为装机预设环境变量**：总闸可在页面点按钮开，「一键装机」还会自动开，双击即可。
   - 可选：若希望进程一启动就把「启用总闸」预置为开启，可在启动前设 `set OOB_PXE_OPTIN=1`（进程级预开启，只放行、不会自动起监听）。其它可选变量见 `37_operation_guide.md` 第 12 章。
2. 浏览器打开 **`http://127.0.0.1:8080`**（不要用 `localhost`，Host 白名单只放行 `127.0.0.1:8080`）。
3. 在**顶栏 7 个菜单**里点「**装机服务**」（`/pxe`）。菜单高亮会自动同步到当前页，不需要刷新网页。

**怎么算成功**：看到「iPXE 装机服务控制台」，含「服务状态」「数据面高级配置（默认折叠）」「资源清单与完整性校验」「iPXE 脚本与启动菜单」「应答文件模板」「ISO 导入与内核提取」「装机任务」「一键装机（自动打通引导链）」等区块。

> 页面顶部两条常驻提示是设计如此：装机服务默认停用、启用为高危 opt-in；装机任务只反映服务端可观测的引导阶段，不承诺 OS 内部安装进度百分比。

---

## 第 2 步：看 `#pxe-status` 两个状态灯，缺什么补什么

**做什么**：先判断前置资源是否已齐，不齐就先补（第 3、4 步），不要直接点一键装机。

控制台上方 `#pxe-status` 区有两行状态灯，含义如下：

| 状态灯 | 亮「已就位」 | 亮「缺失」 | 缺了去哪一步 |
|---|---|---|---|
| 引导器 | 「引导器已就位」（随包自动就位，通常开箱即绿） | 「缺少引导器：随包 gpl-assets/ 未找到，请用下方"GPL 引导镜像"手动导入」 | **第 3 步**：确认/导入至少一个架构的 GPL 引导器 |
| 内核/initrd | 「内核/initrd 已就位」 | 「尚未导入 ISO 或提取内核」 | **第 4 步**：导入 ISO（或确认已有 `iso/` 提取产物） |

判据是**真实落盘 + 清单 SHA256 合法**：引导器要求清单里 `gpl_binary` 项真实存在、SHA256 非全 0（占位哈希不算）；内核/initrd 要求 `kernel` 与 `initrd` 两项**同时**就位。

顺带看一眼「服务状态」区两枚徽章（不影响第 3、4 步，但先建立概念）：

| 徽章 | 取值 | 含义 |
|---|---|---|
| 运行状态 | 运行中 / 已停用（默认）/ 启用中 / 停用中 / 启动失败 | DHCP/TFTP/HTTP 三监听是否真在跑 |
| 总闸 | 「总闸已开启」/「总闸未开启」 | 是否**允许**启用装机服务；开启只放行、不自动起监听 |

**怎么算成功**：两个状态灯都是「已就位」。只要有一个是「缺失」，就按对应步骤补齐再回来。

---

## 第 3 步：确认 GPL 引导器已就位（通常无需操作）

**做什么**：确认四个架构的引导加载器已经就位。**正常情况什么都不用做**：安装包旁的 `gpl-assets/` 会在服务启动时自动落盘到 `pxe-assets/boot/`、重算真实 SHA256 并回填 `manifest.json`，日志里会有一条 `bundled pxe assets seeded`。

**在哪个页面**：「装机服务」→「资源清单与完整性校验」区 →「GPL 引导镜像」卡片（`#pxe-gpl`）。四个条目都应显示「已就位」并带真实哈希。

### 3.1 什么情况下才需要往下看

| 现象 | 原因 | 怎么做 |
|---|---|---|
| 某架构显示「缺失」/ 占位哈希全 0 | 分发包里没有该文件（有人删了 `gpl-assets/`，或只拷贝了 exe） | 按 3.2 用官方地址下载后走 3.3 手动导入 |
| 想换成自建的 iPXE 版本 | 定制引导脚本 / 加网卡驱动 | 直接走 3.3 导入替换，系统会重算哈希 |
| 日志提示 seed 跳过 | 现场已有版本且清单哈希与现盘一致 | 正常：随包旧版本不会覆盖你换上的新版本 |

### 3.2 四个引导器与官方地址（仅在缺失时需要）

| 清单内名称 | 架构 / 用途 | 官方地址 |
|---|---|---|
| `boot/undionly.kpxe` | BIOS x86 | `https://boot.ipxe.org/undionly.kpxe` |
| `boot/ipxe.efi` | UEFI x64 | `https://boot.ipxe.org/x86_64-efi/ipxe.efi` |
| `boot/ipxe-arm64.efi` | UEFI ARM64 | `https://boot.ipxe.org/arm64-efi/ipxe.efi` |
| `boot/wimboot` | Windows 引导 | `https://github.com/ipxe/wimboot/releases` |

> 三个 iPXE 文件与 wimboot 都是 GPLv2，随包二进制的版本与 SHA256 记录在 `GPL-COMPLIANCE.txt`；替换版本后请同步更新该文件里的哈希说明。

**至少一个架构就位即可**（`PrepareInstall` 只要求"至少一个真实落盘、SHA256 匹配的 `gpl_binary`"）；随包默认四个全在，所以这条正常不会踩到。

### 3.3 手动导入 / 替换（可选）

| 控件 | 是干什么的 | 怎么用 |
|---|---|---|
| 「目标镜像」下拉（`asset_name`） | 指定这份文件对应清单里的哪一项，决定落盘位置与清单条目 | 选 `boot/undionly.kpxe` 等对应项 |
| 「GPL 二进制文件」（`asset_file`） | 你要替换/补齐的文件；上限 **64 MiB** | 选文件 |
| 「**导入并回填哈希**」按钮 | `POST /pxe/resources/import`（E-67）：写盘到 `boot/<name>` → **自动重算真实 SHA256** → 回填 `manifest.json` 对应项 → 刷新清单 | 点它 |

**怎么算成功**：Toast 出现「GPL 引导镜像已导入，SHA256 已回填清单」（OK-PXE-11），清单该项显示「已就位」并带真实哈希；回到第 2 步，引导器状态灯变「已就位」。

> **防假绿口径未变**：只有真实字节才会回填哈希；占位哈希（全 0）不会被填成"看起来通过"。随包 seed 与手动导入走的是同一条 `ImportGPLAsset` 路径。

---

## 第 4 步：导入 ISO（取得内核 / initrd），或复用已有 `iso/` 产物

**做什么**：让工具拿到目标 OS 的 `vmlinuz` 与 `initrd.img`，供启动菜单引导。

**在哪个页面**：「装机服务」→「ISO 导入与内核提取」区（`#pxe-iso`）。

| 控件 | 是干什么的 | 怎么用 |
|---|---|---|
| 「ISO 文件」（`iso_file`） | 上传安装 ISO，受 ISO 大小上限约束（默认 32 GiB；上传改为流式落盘，不再整文件入内存） | 选你的 `.iso` |
| 「或本地已放置 ISO 的相对路径」（`iso_path` 区的路径输入） | 若 ISO 已在资源目录下，填相对路径省一次上传 | 填相对路径，禁绝对路径与 `..` |
| 「**导入 ISO 并提取内核**」按钮 | `POST /pxe/iso/import`（E-61）：解析 ISO9660，提取 `vmlinuz` / `initrd` 到 `iso/` 下并按真实 SHA256 登记清单 | 点它 |
| 「查看已导入产物」 | `POST /pxe/iso/list`（E-62）：列出已导入 ISO 与提取产物 | 用来确认内核/initrd 是否已在 |

工具仅解析 ISO9660 并提取 `vmlinuz` / `initrd`；**Windows WIM 提取不做**；导入失败不落半成品。

**关于 `iso_path` 留空的含义（第 5 步表单里也有这个字段，这里一次讲清）**：

- 第 5 步「一键装机」表单里的 `iso_path` **留空 = 不重新导入 ISO，复用此前已导入的内核/initrd**（`iso/` 下已有的提取产物）。适合：同样的 ISO 已经装过一次、或第 4 步刚导过。
- **留空 + 从未导入过任何 ISO** → 第 6 步会找不到内核/initrd，报 **T-81**（未能从 ISO 提取内核与 initrd）。
- 填了合法 ISO 路径 → 第 6 步会**现场导入这一份并优先用它配对**内核/initrd；路径非法 / 非 ISO9660 / 损坏 / 超限 → **T-80**；ISO 里没有可提取的 `vmlinuz`+`initrd` → **T-81**。

**怎么算成功**：「已导入产物」里能看到 kernel 与 initrd 两项（含大小、SHA256）；回到第 2 步，第二盏状态灯变「内核/initrd 已就位」。

---

## 第 5 步：填写「一键装机」11 个字段（逐个讲清）

**做什么**：在「一键装机（自动打通引导链）」区（`#pxe-oneclick`）把这次装机的参数一次填好。这是全篇**唯一必填的表单**，填完点第 6 步的按钮即可。

> 下面每一列都要看懂：**这个空是干什么的 / 填错会怎样 / 留空会怎样**。字段值只接受白名单字符：`bind`、`next_server`、`target_ip`、`gateway` 要 IP 字面量；`os_version`、`hostname` 只允许字母数字与 `. - _`（禁空白、禁 `/` 等元字符）；口令 / 密钥类一律占位符，不在本表单里。

| # | 字段（页面标签） | 这个空是干什么的 | 填错会怎样 | 留空会怎样 |
|---|---|---|---|---|
| 1 | `bind`「本机 PXE 服务监听 IP」 | 工具机在**装机网段**上的单播 IP，DHCP/TFTP/HTTP 三监听都绑它 | 填 `0.0.0.0` / 通配 / 域名 / `localhost` → **T-85**（配置非法）；填 `127.0.0.1`（回环）目标机根本连不上，页面明确提示禁止；非本机 IP 会绑不上 → 启动失败 T-71 / T-85 | **必填**，留空直接 **T-85**，无法对内网提供引导服务 |
| 2 | `next_server`「iPXE 取资源地址」 | 写进 DHCP Option 66 与菜单 URL 前缀，告诉目标机「找谁要引导/内核/应答」 | 填域名 / 非法 IP → **T-85** | **自动取 `bind`**（一般留空即可） |
| 3 | `dhcp_mode`「DHCP 模式」 | 下拉：`proxy`（默认，只补启动信息、不分配 IP）/ `standalone`（自己分配 IP） | 填这两种以外的值 → **T-85**；选 `standalone` 会自行分配 IP，**可能与现网 DHCP 冲突导致网络故障**，仅隔离专网可用 | **默认 `proxy`** |
| 4 | `target_ip`「目标机装机 IP」 | 写进内核参数 `ip=` 与应答文件，作为目标机安装期固定 IP | 非合法单播 IPv4（含 `0.0.0.0`）→ **T-85** | **当前实现按合法单播 IPv4 校验，留空会 T-85**；请务必按第 0 步规划表填实 |
| 5 | `gateway`「网关」 | 写进内核参数 `gw=` | 非合法单播 IPv4 → **T-85** | **回退为与 `target_ip` 相同的值**（同网段保守回退），纯内网装可接受 |
| 6 | `os_type`「操作系统类型」 | 下拉 5 选 1：`ubuntu` / `centos-rhel` / `kylin` / `uos` / `windows`，决定启动菜单分支与内核参数 | 非法值 → **T-85**；`windows` 见附录二骨架限制 | 下拉框始终有值（默认 `ubuntu`）；被改成空/非法 → **T-85** |
| 7 | `os_version`「操作系统版本」 | 如 `22.04`、`7.9`，写入启动菜单与应答文件 | 含空白或 `/` 等非法字符 → **T-85** | **服务端默认版本 `24.04`**（写入菜单/应答） |
| 8 | `hostname`「目标机主机名」 | 写进应答文件的主机名 | 含空白或非法字符 → **T-85** | **服务端默认 `oob-node`** |
| 9 | `template`「应答文件模板」 | 下拉 4 选 1：`kickstart` / `preseed` / `autoinstall` / `unattend`，决定应答文件类型与扩展名（`.ks` / `.seed` / `.autoinstall` / `.xml`）与菜单里的应答参数 | 非法值 → **T-85**；选错模板（如 Ubuntu 22.04 选 `preseed`）菜单里的 `inst.ks=` 式参数可能不被目标 OS 的应答方式接受，需按 OS 选 | **默认 `kickstart`** |
| 10 | `iso_path`「本机 ISO 路径」 | 填了 → 第 6 步现场导入这一份 ISO 并提取内核/initrd | 路径非法 / 非 ISO9660 / 损坏 / 超限 → **T-80**；提取不到内核 → **T-81** | **复用此前已导入的内核/initrd**（不重新导入）；若从未导入过 → **T-81**（详见第 4 步） |
| 11 | `asset_id`「关联资产 ID（可选）」 | 填了 → 给该资产自动下发「下次 PXE 启动」 | 填了但资产不存在 / 没配 BMC 凭据 / 协议非 IPMI·Redfish → **不会自动下发**，但引导链照常生成（best-effort，不会让整链失败）；可到资产列表手动点 | **只生成引导链，不改目标机启动项**（第 7 步自己让目标机进 PXE） |

### 5.1 两个下拉的"对号入座"速查

| 目标系统 | `os_type` | `template` | 说明 |
|---|---|---|---|
| RHEL / CentOS / 麒麟 / UOS | `centos-rhel` / `kylin` / `uos` | `kickstart` | 菜单用 `inst.ks=` 指向应答文件 |
| Ubuntu 22.04+ / Debian 新装 | `ubuntu` | `autoinstall` | 新版无人值守 |
| Ubuntu / Debian 传统 | `ubuntu` | `preseed` | 菜单应答参数切换为 `preseed/url=` |
| Windows | `windows` | `unattend` | **仅骨架**，见附录二 |

### 5.2 配置类字段与清单的关系（避免"填了没生效"）

- `bind` / `next_server` / `dhcp_mode` 这三个字段会在第 6 步**自动保存进数据面配置**（叠加到当前配置），不需要先去「数据面配置」区手点「保存配置」。
- 其余端口、资源目录、ISO 上限、超时等沿用「数据面配置」区当前值（或环境变量 / 自动探测值）；一般不用改。HTTP 端口默认 **8081**，结果页 URL 都带这个端口。

**怎么算填好**：`bind`、`target_ip` 填了合法单播 IPv4；`os_type`、`template` 与模板匹配；首次装机 `iso_path` 填了 ISO 路径（或已确认第 4 步产物就位）；想自动下发就填了 `asset_id`。

---

## 第 6 步：点「一键生成引导链并启用」→ 二次确认 → 看结果页

**做什么**：让工具自动打通整条引导链并起服务。

### 6.1 触发与二次确认

1. 点「**一键生成引导链并启用**」按钮（`POST /pxe/install/once`，E-69）。
2. 弹出**二次确认**对话框（高危动作）：标题「确认一键装机」，摘要「将开启启用总闸、启用 DHCP/TFTP/HTTP、生成并登记引导链」，并列出动作意图。表单里的 **11 个字段会作为隐藏域原样带回**，确认后无需重填。
3. 点「**确认执行**」。首次 POST 只返回确认框、不执行；带 `confirm=1` 的确认 POST 才真正执行。
4. 确认成功后**弹框自动关闭**（成功响应 OOB 清空 `#dialog-slot`），无需手动关。

### 6.2 确认后自动依次执行的 6 步（无需人工干预）

| 序 | 自动动作 | 失败时的表现 |
|---|---|---|
| 1 | **开启用总闸**（`SetOptIn(true)`，只放行、不自动起监听） | 异常 → 固定文案 Toast |
| 2 | **保存配置**：把 `bind` / `next_server` / `dhcp_mode` 叠加进数据面配置并校验（真实校验 `bind`、端口、DHCP 模式） | 非法 → **T-85** |
| 3 | **幂等启用 DHCP / TFTP / HTTP**：已「运行中」则跳过，否则显式启用三监听 | 端口占用 / 绑定失败 → **T-71** / **T-85** |
| 4 | **（可选）导入 ISO**：`iso_path` 填了就现场导入并提取内核/initrd | 非 ISO9660 → **T-80**；提取不到 → **T-81** |
| 5 | **生成并登记引导链**：配对内核/initrd → 选一个真实就位的引导器 → 渲染应答 → 写 3 个产物 `boot/boot.ipxe`（chain）、`menu/<stem>.ipxe.cfg`（菜单）、`answer/<stem>.<ext>`（应答），**均以真实 SHA256 登记进 `manifest.json`** | 缺引导器 → **T-77**；缺内核/initrd → **T-81**；模板/变量非法 → **T-85**；分发前校验不符 → **T-86** |
| 6 | **（可选）下发「下次 PXE 启动」**：`asset_id` 合法且资产条件满足才下发 | best-effort：失败或条件不满足**不影响引导链生成**，结果页会提示「可到资产列表手动点」 |

> 任一步业务失败都是 **200 + 固定文案 Toast**（不会跳 4xx 错误页），且不落半成品——改对字段后重新点一次即可。

### 6.3 结果页：5 个可访问 URL 与下一步

成功后 Toast 为「一键装机引导链已生成，DHCP/TFTP/HTTP 已就绪」（**OK-PXE-14**），`#pxe-oneclick` 区替换为结果片段，展示 **5 个 URL（纯文本，页面不做外链）**：

| 展示项 | 路径（前缀均为 `http://<next_server>:8081/`） | 是什么 |
|---|---|---|
| chain 引导脚本 | `boot/boot.ipxe` | iPXE 二次 DHCP 后取的入口脚本，chain 到菜单 |
| 启动菜单 | `menu/<stem>.ipxe.cfg` | 列出安装项，引用内核/initrd/应答 |
| 内核 vmlinuz | `iso/<sha>/vmlinuz` | 从 ISO 提取并登记的内核 |
| initrd | `iso/<sha>/initrd.img` | 从 ISO 提取并登记的 initrd |
| 应答文件 | `answer/<stem>.<ext>` | 无人值守应答（ks / seed / autoinstall / xml） |

`<stem>` 由 `os_type + os_version + target_ip` 派生；`<ext>` 随 `template` 而定；`<sha>` 是 ISO 提取产物的真实摘要目录。**这些地址仅供按纯文本复制核验**（如排查时用 `curl -I`），页面不托管外链。

**下一步提示**（结果页固定文案，转述）：把目标机设为 PXE 启动并开机/重启即可——DHCP 先下发引导器 → iPXE 二次请求自动取 chain 脚本 → 菜单 → 内核/initrd → 应答文件，**全程无需手工填路径**；启用总闸与 DHCP/TFTP/HTTP 服务已自动就绪。若填了合规的 `asset_id`，会追加「已下发『下次 PXE 启动』」；否则提示「可到资产列表手动点」。

结果页还有「**重新执行**」按钮（回到控制台重新填写）。

**怎么算成功**：Toast OK-PXE-14、弹框已关、5 个 URL 都列出来、结果摘要显示「已登记 3 个引导产物 + 目标/网关/内核/引导器」。

---

## 第 7 步：让目标机 PXE 启动，观察链路

**做什么**：让目标机从网络引导，走完第 6 步生成的链路。三选一：

| 方式 | 适用 | 怎么做 |
|---|---|---|
| A. 已自动下发 | 第 5 步填了合规 `asset_id`，结果页提示「已下发」 | 直接给目标机上电/重启 |
| B. 资产列表下发 | 没填 `asset_id` 或想手动 | 「资产列表」→ 找到该资产 → 点「**下次 PXE 启动**」→ 二次确认（高危、一次性，不改持久启动顺序） |
| C. 完全手动 | 没登记 BMC | 开机按 F12 / 进 BIOS 选「网卡启动 / Network Boot」，或 BMC 控制台手动重启进 PXE |

**观察链路**：在「装机服务」→「装机任务（引导阶段）」区看时间线（每 5 秒自动刷新）。服务端可观测的阶段大致为：DHCP 已响应 → 引导文件已分发(iPXE) → 脚本/菜单已下发 → 内核+initrd 已分发 → 应答文件已分发 → 引导阶段完成（移交 OS）。

> **重要边界**：任务只反映**服务端可观测的引导阶段**（DHCP/TFTP/HTTP 是否被请求、是否分发成功），**不展示、不承诺操作系统内部安装进度百分比**。引导阶段结束后 OS 内部安装由目标机自行完成，工具无法观测，需到目标机显示器 / BMC KVM 现场看。

**怎么算成功（引导阶段）**：任务推进到「内核+initrd 已分发 / 应答文件已分发」等阶段，无 404、无超时；目标机进入 OS 安装界面。

**收尾**：装完并确认目标机能从硬盘启动后，回「装机服务」点「停用装机服务」或「关闭启用总闸」降低暴露面（**关闭总闸会立即停止 DHCP/TFTP/HTTP 监听**）；如需留痕，到「审计日志」导出 CSV。

---

## 第 8 步：失败排查表

### 8.1 一键装机 / 引导阶段常见错误码

| 码 | 固定文案（含义） | 代表什么 | 怎么修 |
|---|---|---|---|
| **T-70** | 装机服务未启用，请先在控制台显式启用后再执行该操作 | 服务未启用态下做了需要服务的操作。一键装机本会**自动**开总闸+启用，若出现说明该环节异常 | 回第 6 步重新点「一键生成引导链并启用」；或先到「服务状态」区手动「开启启用总闸」再「启用装机服务」；确认端口未被占用、`bind` 合法 |
| **T-77** | 必需的引导资源未就位（iPXE 镜像 / wimboot）：安装包应已附带并自动就位，若仍缺失请用页面上的官方地址下载后导入 | **没有一个架构的 GPL 引导器真实就位**（全 0 占位不算；`gpl-assets/` 被删或未随包拷贝时出现） | 回**第 3 步**：确认 `gpl-assets/` 与 exe 同目录、重启让 seed 重跑；或在页面导入对应 `boot/*`；确认第 2 步引导器灯变「已就位」 |
| **T-80** | ISO 导入失败：文件不可读、损坏或非 ISO9660 格式 | `iso_path` 指向的文件读不到 / 非 ISO9660 / 超限 / 路径非法 | 核对 ISO 路径与格式；重新用「导入 ISO 并提取内核」上传一次；确认大小未超 ISO 上限（默认 32 GiB） |
| **T-81** | 未能从 ISO 提取内核与 initrd，请确认镜像布局或改用手动指定 | 找不到配对的 `vmlinuz` + `initrd`：`iso_path` 留空且从未导入过 ISO，或 ISO 布局不含可提取内核，或 Windows WIM | 回**第 4 步**导入正确 ISO 并确认「已导入产物」有 kernel/initrd；首次装机别把 `iso_path` 留空；Windows 见附录二 |
| **T-85** | 配置非法：监听地址、端口或 PXE 网段不合法；主 Web 监听地址不可修改 | 第 5 步字段非法或必填留空：`bind` 空/通配/回环、`next_server`/`target_ip`/`gateway` 非法 IP、`dhcp_mode`/`os_type`/`template` 非法、`os_version`/`hostname` 含非法字符 | 按**第 5 步字段表**逐个核对；尤其 `bind`、`target_ip` 必须是合法单播 IPv4 字面量；`OOB_PXE_HTTP_PORT` 不得为 8080 |
| **T-86** | 分发前完整性校验失败：脚本或产物校验和与记录不一致，已阻止分发 | 生成物 / 清单被手工改动、SHA256 与 `manifest.json` 记录不符、或占位哈希 | 不要手改资源目录里的生成物；回**第 6 步重新一键生成**（重算并登记真实 SHA256）；若曾手动改过 `manifest.json` 或 `iso/`，重新导入 ISO / GPL 引导器 |

### 8.2 目标机侧的常见现象

| 现象 | 可能原因 | 处理 |
|---|---|---|
| 目标机不进 PXE | 启动顺序 / 网卡启动未开；`bind` 与目标机不同网段；`dhcp_mode=standalone` 与现网冲突也无响应 | 开机按 F12 / 进 BIOS 选网卡启动；核对 `bind` 网段（第 0 步）；现网用 `proxy` |
| 卡在 DHCP 拿不到引导器 | 对应架构的 GPL 引导器没就位（`gpl-assets/` 缺失）；`dhcp_mode` 与网络环境不匹配 | 确认 exe 同目录有 `gpl-assets/` 并重启（第 3 步）；确认第 2 步引导器灯「已就位」 |
| 拿到加载器后回到 iPXE shell / 空转 | 资源目录下 `boot/boot.ipxe` 被删或摘要不符 | 重新点「一键生成引导链并启用」重建链脚本；用结果页的 chain URL `curl -I` 核验 |
| iPXE 后报 404 | 菜单 / 内核 / 应答文件被改动导致分发前校验拒绝（T-86），或请求 URL 没带 `:8081` 端口 | 不要手改生成物；重新一键生成；核对结果页 5 个 URL 均带 `:8081` |
| 内核起来了但找不到应答文件 | `template` 与目标 OS 不匹配（如 Ubuntu 22.04 选了 `preseed`） | 第 5 步按 5.1 速查选对模板，重新一键生成 |
| Secure Boot 拒绝加载未签名 iPXE | 用了未签名 iPXE 且目标机 Secure Boot 开着 | 目标机 BIOS 关闭 Secure Boot（用未签名 iPXE 时）；签名链不在本工具骨架内 |
| Ubuntu 下载 ISO 到中途报 `No space left on device`（停 `(initramfs)`） | 目标机内存不足：casper 把整盘 ISO 下到 tmpfs（默认仅占 RAM 50%），门槛是 **2×ISO**（5.78 GB Desktop ISO → ≥12 GB） | 按结果摘要/菜单里的「至少 N GB」加内存，或换 Ubuntu Server ISO（约 3 GB → ≥6 GB）；不要改 `url=` 指 squashfs 或 `netboot=http`，24.04 的 casper 不支持 |
| 结果页 5 个 URL 打不开 | 总闸被关 / 服务被停用；或 URL 端口写错 | 关闭总闸会**立即停监听**——重新一键生成或开总闸+启用；URL 必须带 `:8081`（或你配置的 HTTP 端口） |
| 资源校验失败 | 文件缺失 / SHA256 不符 / 清单项非法 | 重新「导入并回填哈希」或「导入 ISO」让系统重算真实 SHA256 |

---

## 附录一：链路时序说明（逐跳取哪个 URL、由谁生成、如何校验）

> 前缀 `http://<next_server>:<HTTPPort>/`，`HTTPPort` 默认 **8081**（`OOB_PXE_HTTP_PORT`，不得为 8080）；`next_server` 留空即取 `bind`。所有 URL **必须带端口**，否则 iPXE 会回落到 80 端口而拿不到文件。

| 环节 | 取哪个 URL / 文件 | 由谁生成 / 下发 | 如何校验 |
|---|---|---|---|
| **① 首次 DHCP**（目标机网卡 PXE ROM，Option 60 = `PXEClient`，Option 77 不含 `iPXE`） | TFTP 下发架构匹配的 GPL 加载器：`boot/undionly.kpxe`（BIOS / Option 93 = 0x00,0x01）、`boot/ipxe.efi`（UEFI x64 / 0x07,0x09,0x10）、`boot/ipxe-arm64.efi`（ARM64 / 0x0B,0x0A） | `dhcp.go` 的 `BuildProxyReply` 按 Option 93 客户端架构 `proxyBootfile(arch)` 选清单内相对名，写进 `file` 与 Option 67；加载器是**随包附带、启动时自动就位的 GPL 二进制**（第 3 步确认） | 清单内 `gpl_binary` 项必须真实落盘、SHA256 非全 0 且匹配（`artifactUsable`）；不符则该路径分发前 404 |
| **② 二次 DHCP**（iPXE 已加载，Option 77 user-class 含 `iPXE`） | 直接下发 HTTP chain URI：`http://<next>:8081/boot/boot.ipxe` | `dhcp.go` 的 `IsIPXE()` 判定（Option 77 转小写含 `ipxe`）后，`BuildProxyReply` 把 `bootfile` 改为该 HTTP URL，避免再次拿加载器形成回环 | 同 ①；二次请求的 user-class 判定区分"首次/二次" |
| **③ chain 脚本** | `/boot/boot.ipxe`（内容 `#!ipxe` + `chain <BASE_URL>menu/<stem>.ipxe.cfg \|\| shell`） | 第 6 步 `PrepareInstall` 生成，`writeRegistered` 以 kind=`script` 原子落盘并登记真实 SHA256（落在已注册的 `/boot/` 前缀，HTTP 直接可服务） | `assetHandler` → `resolveArtifact`：清单精确名 + 存在性 + SHA256 一致才分发；篡改 → 404 |
| **④ 启动菜单** | `/menu/<stem>.ipxe.cfg` | `PrepareInstall` 用 `install_menu.txt` 模板注入 9 个白名单值（OS_TYPE / OS_VERSION / BASE_URL / KERNEL / INITRD / ANSWER / TARGET_IP / GATEWAY / KS_FLAG）生成，kind=`menu` 登记 | 同上；生成前断言「无残留占位符」；变量只含 `ipxeSafe` 白名单字符 |
| **⑤ 内核 / initrd** | `/iso/<sha>/vmlinuz`、`/iso/<sha>/initrd.img`（由菜单 `kernel` / `initrd` 行以 `BASE_URL + 真实相对名` 引用） | 第 4 步 `ImportISO` 从 ISO9660 提取并以 kind=`kernel` / `initrd` 登记真实 SHA256；`PrepareInstall` 的 `collectKernelPair` 按"本次导入产物优先、否则扫清单"配对 | HTTP 已注册 `/iso/`（及 `/generated/`）别名前缀；分发前逐项校验 SHA256，不符 → 404 |
| **⑥ 应答文件** | `/answer/<stem>.<ext>`（菜单 `imgargs` 里 `inst.ks=` / `preseed/url=` 指向它） | `PrepareInstall` 用对应模板渲染，kind=`answer` 登记；扩展名随模板：`kickstart`→`ks`、`preseed`→`seed`、`autoinstall`→`autoinstall`、`unattend`→`xml` | 同上；渲染走 `renderTemplate`，口令/产品密钥/域凭据恒为占位符 |

**校验机制的统一口径**：所有一键生成物都由 `writeRegistered` 取 `atomicWrite` 返回的**真实 SHA256** 写进 `manifest.json`（不写 HMAC——进程内 HMAC 密钥重启即失效，一键产物需重启稳定）。数据面 HTTP 独立 `ServeMux` 只注册 `/boot/ /script/ /menu/ /answer/ /kernel/ /initrd/` 及别名 `/iso/ /generated/`；`assetHandler` 先 `path.Clean` + 清单精确查表 + 分发前 `resolveArtifact` 校验存在性与 SHA256，**绝不 `os.Open(用户提供的路径)`**；任一不符即协议层 **404**，管理面诊断口径 **T-86**。

---

## 附录二：合规与边界

### 1. GPL 二进制：随包附带（可替换，通常无需操作）

- iPXE（`undionly.kpxe` / `ipxe.efi` / `ipxe-arm64.efi`）与 `wimboot` 为 **GPLv2**，随安装包的 `gpl-assets/` 目录一并分发。服务启动时把它们落盘到 `pxe-assets/boot/`、重算真实 SHA256 并回填 `manifest.json`（`bundled.go` 的 `SeedBundledGPLAssets`，日志 `bundled pxe assets seeded`）。
- 分发 GPLv2 二进制时同步承担源码提供义务：包内 `GPL-COMPLIANCE.txt` 给出上游源码地址、版本与每个文件的 SHA256；组织不接受随包分发时删掉 `gpl-assets/` 即可，服务退回"页面给地址 + 手动导入"模式，功能不变。
- 页面 `#pxe-gpl` 仍提供 4 个官方地址（纯文本）与「导入并回填哈希」按钮，用于缺项补齐或替换自建版本；导入后重算真实 SHA256 回填 `manifest.json`。**占位哈希（全 0）不会被填成"看起来通过"（不假绿）**。
- 一键装机要求**至少一个架构的加载器真实就位**（`collectLoader` 只认"文件存在 + 非符号链接 + SHA256 与清单真实匹配"），否则 **T-77**。

### 2. Windows / wimboot 骨架限制

- Windows 路径只到「`wimboot` 作为 GPL 引导器之一 + `unattend` 应答模板骨架」。**工具不做 WIM 提取**（第 4 步 ISO 提取仅 ISO9660 的 `vmlinuz`/`initrd`）。
- 要给 Windows 真正装机，需自行准备 `boot.wim` / `install.wim` 并配好 wimboot 引导脚本；一键装机生成的通用 Linux 式菜单（`kernel`/`initrd`）对 Windows 只是骨架，超出本工具当前能力范围。

### 3. 只验证到服务端分发逻辑

- 全链路 `DHCP → iPXE → 菜单 → 内核/initrd → 应答` 的**生成、登记、分发逻辑**由服务端实现与端到端测试保证；工具验证了"文件放对位置 + 清单登记对 + 脚本引用对 + 分发前校验"。
- **真实网卡的 PXE ROM 引导行为、Secure Boot、目标机 OS 内部的实际安装过程与结果，需在现场用真实硬件验证**；不同厂商网卡 / 固件对 iPXE 脚本的支持可能有差异。
- 装机任务只反映服务端可观测的引导阶段，**不展示、不承诺操作系统内部安装进度百分比**；OS 装到哪一步，工具看不到。

---

## 附：一页速查（TL;DR）

1. **第 0 步**备齐：工具机 + 目标机 + 同网段 + BMC（可选）+ ISO，定好 `bind`/`target_ip`/`gateway`。GPL 引导器随包自带，不用下载。
2. **第 1 步**双击启动 → `http://127.0.0.1:8080` → 顶栏「装机服务」。
3. **第 2 步**看 `#pxe-status` 两灯，引导器应开箱即绿，内核/initrd 缺就走第 4 步。
4. **第 3 步**确认四个 `boot/*` 已在资源清单里「已就位」（随包 seed 自动完成；缺项才手动导入）。
5. **第 4 步**导入 ISO 取内核/initrd（或复用已有 `iso/` 产物）。
6. **第 5 步**填「一键装机」11 字段（`bind`/`target_ip` 必填合法 IPv4，选对 `os_type`+`template`）。
7. **第 6 步**点「一键生成引导链并启用」→ 二次确认 → 看 5 个 URL + OK-PXE-14。
8. **第 7 步**目标机 PXE 启动（自动/资产页/手动），看「装机任务」引导阶段时间线 → 收尾停用。
9. 出错查**第 8 步**：T-70 服务未启用 / T-77 缺引导器 / T-80 ISO 坏 / T-81 缺内核 / T-85 配置非法 / T-86 校验不符。
