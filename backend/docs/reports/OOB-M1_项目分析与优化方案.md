# 统一带外管理与 PXE 装机工具（OOB-M1）· 代码事实分析与优化方案

- 评审对象：`E:\project\`（后端 89 个 Go 文件 19,864 行；测试 50 个文件 17,829 行；HTML 模板 126 个 5,951 行；设计文档 29 份约 1.4 MB）
- 评审方式：静态阅读主干代码（`cmd/oob-m1`、`internal/{store,web,pxe,pipeline,audit,asset,ipmi,redfish}`）+ 交付报告交叉核对 + 主流同类产品公开架构比对
- 评审日期：2026-11-21
- 结论口径：**代码为事实真源，文档为设计意图**。凡本文写"事实"处，均给出文件与行号；凡写"未验证"处，不做推断。

---

## 一、结论先行

这套代码的工程质量明显高于"个人做的小工具"：单文件零依赖构建、凭据加密 + 启动解密自检 fail-closed、分发前 SHA256/HMAC 逐项校验、审计哈希链、17.8k 行测试、29 份规格文档——这些在同类自研项目里属于少见的高水位。

但它当前的**产品形态仍是"单机工具箱"，不是"机群管理平台"**，卡点不在功能数量，而在三个结构性假设：

1. **它假设"只有本机一个操作者"**——全链路无认证、CSRF token 是进程级单值、PXE 数据面（8081）对任何能连上的人开放。一旦监听地址离开 127.0.0.1，整台台账和含 root 密码哈希的应答文件就是裸奔的。
2. **它假设"状态可以不落盘"**——批量任务、DHCP 租约、PXE HMAC 密钥、SOL 会话全在内存，重启即失。审计虽在库里，但只够"事后看到 interrupted"，不够"接着跑"。
3. **它假设"同一时刻只装一台、只装一个方案"**——PXE 服务端只有一套 active 引导链，批量装机只是给 N 台机器下发同一个 `pxe-once`（`handler_pxecfg.go:262-266` 自己写明了这一边界）。这决定了它无法做"每机不同主机名/不同 OS/真正并发"的机群装机。

**因此优化主线不是"加功能"，而是把这三条假设换掉**：身份（认证 + 每请求授权）→ 状态（持久化 + 可恢复）→ 每机配置（per-host boot config，而不是全局唯一引导链）。这三件事做完，才谈得上多网段、多机房、HA 和生态集成。

分阶段建议：**Phase 0（1–2 周）止血，Phase 1（4–8 周）补结构与产品化，Phase 2（3–6 个月）再做规模化**。单机房 50 台以内的场景，Phase 0 + Phase 1 足够，不需要照搬 MAAS 的双平面。

---

## 二、项目快照

| 维度 | 事实 |
|---|---|
| 形态 | Go 1.22.5 单二进制，`CGO_ENABLED=0`，Web UI 内嵌（Gin 1.10 + 原生 HTML + htmx 1.9.12），SQLite 纯 Go 驱动 |
| 直接依赖 | `gin`(MIT)、`modernc.org/sqlite`(BSD-3)、`filippo.io/age`(BSD-3)、`golang.org/x/crypto`(BSD-3)，无 CGO、无 GPL 静态链接 |
| 进程拓扑 | 单进程四条监听：`127.0.0.1:8080` 控制台、`:8081` PXE 数据面 HTTP、`:6767` DHCP、`:6969` TFTP（`pxe/config.go:40-42`） |
| 数据 | 单个 SQLite 文件，`journal_mode=DELETE`、`SetMaxOpenConns(1)`（`store/db.go:26-29,56-57`），3 个迁移（assets / audit_logs / templates） |
| 凭据 | age 信封加密，密文前缀 `OOBAGE1:`；主密钥来自 env / 本地 keyring / 临时密钥，启动时取历史密文做一次完整解密自检，失败拒绝启动 |
| 带外 | 自实现 IPMI RMCP+（Open Session + RAKP 1–4 + HMAC-SHA1-96，`ipmi/rmcp.go`）、SOL 会话；自实现 Redfish 客户端、VirtualMedia、FirmwareInventory/Update |
| 装机 | 自实现 DHCP（proxy + standalone 两模式，单保留地址，内存租约表）、TFTP、HTTP Boot 清单分发、ISO9660/Joliet/UDF 解析、wimboot/Windows unattend、Kickstart/Preseed/AutoYaST、iPXE 菜单模板与 HMAC 签名 |
| 编排 | 进程内 job/items 状态机，有界并发、逐项重试、取消、优雅关闭；重启后据审计重建 `interrupted` 只读视图（不恢复执行） |
| 审计 | 异步有界 channel + 单写 goroutine + 批量 INSERT（50 行 / 200 ms）+ SHA256 前驱链 + append-only，复用同一 DB 单连接 |
| 测试 | 单测 17.8k 行（占代码 47%），含大量契约测试；`-race` 仅在检测到 gcc 时条件执行（`scripts/build.sh:100-114`），交付报告明确标注"至今未真实执行" |
| 文档 | M1–M5 各含 PRD / 架构 / API 契约 / 数据模型 / 交付报告，另有 P1 裁定、运维手册、单机 PXE 安装手册 |

### 能力清单（按"真做过 / 受限做过 / 没做"分）

| 能力 | 状态 | 依据 |
|---|---|---|
| 资产台账 CRUD + 分组/标签/协议筛选 + CSV 闭环 | 真做过 | `asset/*`、`store/asset_repo.go`，含公式转义对称还原 |
| TCP 探活三态（禁域名、防 SSRF） | 真做过 | `probe/*` |
| IPMI 电源/传感器/FRU/SOL、Redfish 电源/温度/日志/清单/虚拟介质/固件查询 | 真做过 | `ipmi/*`、`redfish/*` |
| 审计查询/导出/保留策略（不删行） | 真做过 | `audit/*` |
| 厂商 Profile（扁平 6 字段 + OEM 命令白名单） | 受限做过 | `profile/*`，无 model_regex、无执行链消费 |
| 批量编排（电源类动作/探活/pxe-once） | 受限做过 | 状态不落库；动作是固定枚举 |
| PXE 一键装机（单目标、单方案） | 受限做过 | 单 active 引导链，单保留地址 |
| 每资产差异化装机（不同 OS/主机名/分区/应答） | 没做 | `handler_pxecfg.go:262-266` |
| 并发装机（多台同时引导、各自进度） | 没做 | DHCP 单保留地址 |
| 认证 / 会话 / RBAC | 没做 | 全仓无 login/session 实现，`actor_type` 恒 `unauthenticated-local` |
| IPAM / DNS 集成、子网/机架/机房模型 | 没做 | 资产 14 列，无 site/rack/subnet/MAC/serial |
| 镜像源（HTTP 仓库 / 分发缓存 / 断点续传） | 没做 | 只有"ISO 提取"与整盘 ISO 直出 |
| 指标 / 链路追踪 / 告警 | 没做 | 仅 stdout 结构化日志 + `/health` |
| 硬件事务测试（真实 PXE/Redfish mock） | 没做 | E2E 是 HTTP 级自测脚本 + VM 日志 |

---

## 三、代码级评审发现

### 3.1 值得保留的六个设计

1. **工件完整性闭环**：manifest 记录每项 SHA256（外部介质额外 HMAC），分发前查表 + 校验，路径不允许由用户拼接（`pxe/httpserver.go:73-133`）。这比多数自研工具"直接 os.Open 路径"高一个档。
2. **加密与启动自检 fail-closed**：主密钥与库内密文不匹配就拒绝监听，且区分"临时密钥 + 历史密文"这一致命组合（`cmd/oob-m1/main.go:63-83`）。思路正确，应保留并扩展成密钥轮换。
3. **审计哈希链 + 异步旁路**：审计绝不阻塞业务、满即丢弃并计数，链路 `SHA256(prev‖fields)` 可验证（`audit/audit.go:1-9,117-130`）。方向对，但缺少外部锚定（见 P1-6）。
4. **应用层依赖倒置**：web 通过窄接口依赖 `pxeOps/ipmiOps/redfishOps`（`web/router.go:46-121`），测试替换成本低，没有把 store 原始行漏到表现层。
5. **前端零外链 + 本地 htmx**：断网可用、无 CDN、CSP `default-src 'self'`，构建期 `check_no_cdn` 校验。这在离线交付场景是硬要求。
6. **测试密度**：47% 的测试代码比，且以契约测试为主（方法 405、CSRF 双通道、脱敏字段、模板唯一根）。这个习惯应当保留，但要把"契约测试"升级为"API 契约生成 + E2E"。

### 3.2 P0：会直接造成事故的四项

**P0-1 无认证 + 全局 CSRF token + 回环假设**

- 事实：中间件链是 Recovery → 安全头 → Host → 方法 → CSRF → 日志（`web/middleware.go:147-155` 对应的 `Router`），**没有身份中间件**；CSRF 校验的是 `a.csrf.Token()` 这一个进程级常量（`middleware.go:184`），不是会话绑定值。
- 影响：任何本机进程（含恶意脚本、被诱导的浏览器同源请求以外的场景）都能读取全量资产、下发电源指令、触发装机。一旦为了远程使用改成 `0.0.0.0` 或挂反向代理，等于把"能重启任何服务器 + 读所有 BMC 凭据入口"的控制台公开。
- 主流参照：MAAS 用 API key + 用户/团队权限，并把 Web/API 放在 TLS 与负载均衡之后；Foreman 有用户、角色、LDAP/SSO；Tinkerbell 把控制面放在 Kubernetes 的 RBAC 之内。**没有一家成熟方案把"无认证 + 回环"当作可交付形态**。

**P0-2 PXE 数据面完全无授权，应答文件可被任意主机拉走**

- 事实：8081 是独立 `http.Server`，"不经 hostGuard / csrfGuard"，只按清单精确名分发（`pxe/httpserver.go:3-9`）；`/answer/` 与 `/generated/` 都在可读前缀里（`httpserver.go:24-34`）。Kickstart 里含 `rootpw --iscrypted $6$...`（`pxe/profile_answer.go:590`），Debian preseed 同样写入 `$6$` 哈希（同文件:769），Windows unattend 虽改成随机一次性口令（`profile_answer.go:943-945`），Linux 侧仍是可离线爆破的哈希。
- 影响：同一广播域内任何机器（含租户虚拟机、被入侵的办公机）只要知道或猜到路径，就能拿到安装脚本、内核、initrd、整盘 ISO。这不是"信息泄露一点点"，而是"安装链完整暴露 + 凭据哈希外流"。
- 主流做法：Foreman 的模板下载依赖主机身份与 provisioning token；Ironic 用部署期临时 token/会话；Tinkerbell 只对预定义 MAC 应答，并要求 metadata 带硬件标识。共同点是**引导请求必须绑定"哪台机器、什么时间窗"**，而不是"知道路径就能下"。

**P0-3 关键状态全部在内存**

- 事实：批量任务 `job` 明确注释"不落库，重启即丢失"（`pipeline/service.go:118-119`）；DHCP 租约用包级 `sync.Map` + 内存 map（`pxe/dhcp_standalone.go:65-75`）；PXE HMAC 密钥默认 `crypto/rand` 进程内生成、Shutdown 清零（`pxe/integrity.go:21-32`）。
- 影响：装机到一半重启服务 → 任务变 `interrupted` 只读、租约全失效、已签名产物全部失配（`isRestartSafeGenerated` 的豁免只是让分发不 404，签名语义已丢）。现场表现为"重启后同一批机器重复 PXE、进度不可信"。
- 主流参照：MAAS 状态全在 PostgreSQL，工作流由 Temporal 编排；Ironic 的节点状态机在 DB 里，conductor 崩溃后可 resume；Tinkerbell 的 workflow 是 CRD 对象。**"可恢复"是裸机装机的及格线**，因为装机本身就要 10–40 分钟。

**P0-4 `-race` 从未真实执行**

- 事实：`build.sh` / `build.ps1` 仅在检测到 gcc 时跑 `go test -race`，缺 gcc 打 WARN 跳过；交付报告自己写明"至今未真实执行"，并承认 M5 曾出现 `pipeline` 数据竞争（用 `-count=10` 兜底）。本次环境无 Go 工具链，我也无法补跑。
- 影响：并发正确性没有任何机器证据。而这个项目最复杂的正是并发：fan-out 批次、取消与收尾竞态、SSE/SOL 流、DHCP 并发应答。
- 处置：这不是"以后再补"，而是 Phase 0 的准入门槛——CI 必须提供 gcc，`OOB_REQUIRE_RACE=1` 设为默认，不允许再以"缺工具链"放行。

### 3.3 P1：会限制演进的结构性问题

**P1-1 守卫靠"路径字符串黑名单"判定写操作**

`middleware.go:20-113` 维护了 `writeExactPaths`、`m5WriteExactPaths`、`writeSuffixes`、`wave1WritePath`、`m5WritePath` 五套规则，还带注释"前置早退必须下移到 /pxe/ 分支之后，否则永远判不到"。它是靠人记住每条新路由要登记。

- 影响：任何新加写端点漏登记，`methodGuard` 就放行 GET；CSRF 仍会挡（因为按方法判），但"GET 写"语义会静默回归。这类规则无法被静态证明完备。
- 主流做法：路由是**声明式表**（method + path + 中间件 + 权限 + 是否写），守卫从表里派生；启动时断言"所有非 GET 路由都挂了 CSRF 与认证"。Ironic/MAAS 的 API 层都是资源+方法声明，不靠路径后缀猜。

**P1-2 单连接 SQLite 是全局串行点**

`store/db.go:56-57` 强制 1 连接、`journal_mode=DELETE`；审计又复用同一 `*sql.DB`（`audit/audit.go:104`）。

- 影响：一次页面列表查询、一次审计批量 INSERT、一次资产更新全部排队。批量装机 20 台时，审计事件（每次 power/pxe 动作都写）会与 UI 抢同一连接；DELETE journal 下每次提交还要 fsync 两次。
- 主流做法：SQLite 在 WAL 下"多读一写"是标准配置；更大规模直接上 PostgreSQL（MAAS 就是 PG + 独立 rackd 缓存）。本项目不需要马上换库，但必须先把"读并发化、写单点化、审计独立连接"做掉。

**P1-3 单 active 引导链 ⇒ 无法每机差异化**

`handler_pxecfg.go:262-266`：pipeline 的 `pxe-once` 只做 BMC 启动覆盖，不读方案参数，不调用 `PrepareInstall`；"PXE 服务端同一时刻只有一套 active 引导链"。

- 影响：不能同一批里装 CentOS 和 Windows，不能给每台不同的 hostname/IP/分区，不能并发跟踪每台进度。这直接把它锁死在"一次一台、一个方案"。
- 主流做法：Foreman 为每台生成 `pxelinux.cfg/00:MA:CA:AD:D`；MAAS 按 node 状态与所选镜像返回不同 boot 配置；Tinkerbell 每台一份 workflow。**"每机配置"是机群装机的第一性抽象**，不是锦上添花。

**P1-4 自研协议栈过宽，维护成本高于收益**

自研 ISO9660/Joliet/UDF 解析 34 KB（`pxe/iso9660.go`）、自研 DHCP/TFTP、自研 IPMI RMCP+、自研 Redfish 客户端。每一块单独看都写得克制（大小上限、防 DOS、白名单、符号链接拒绝），但合起来是"一个人维护四个协议栈"。

- 影响：发行版 ISO 布局一变（如新版 RHEL 的 `repodata`、Windows 11 的 install.wim 分卷）就要改解析器；协议边界 bug（DHCP option 编码、TFTP 块号回绕、RMCP+ 加密套件）只能靠自测发现。
- 主流做法：DHCP/TFTP 交给 dnsmasq/ISC（MAAS 就是 bundled dnsmasq + rackd 编排）；镜像用发行版官方 netboot 产物 + 校验和；IPMI 用 `ipmitool`/`go-ipmi` 库；Redfish 用成熟 client。**项目应把自研件降级为"适配器"，并允许外部实现替换**。

**P1-5 契约与代码已经漂移，且没有机器校验**

M5 交付报告 §6 自己列了 12 处偏离（文档 20+ 端点 vs 代码 19 条、方法 GET/POST 反转、二次确认"显式降级"、Profile 结构扁平化……），并声明"以代码为准"。但没有任何 CI 断言"文档 = 路由表"。

- 影响：下一个接手的人按文档开发必然踩空；安全审计按文档核查会漏项。
- 主流做法：OpenAPI 作为单一真源，服务端由 spec 生成或 CI 比对 `r.Routes()`；契约测试从 spec 生成用例。

**P1-6 审计链可被"整库重写"绕过**

哈希链只保证"行与行之间的顺序未被单点篡改"。攻击者（或有权限的运维）可以删表重建、重算整条链，链依然自洽。

- 主流做法：定期把链头 hash 外发到不可写目标（syslog/SIEM、对象存储 WORM、另一台主机），或对批次做签名。没有外部锚定，哈希链只是"防误改"，不是"防恶意改"。

### 3.4 P2：工程质量与运维细节

| 编号 | 问题 | 证据 | 建议 |
|---|---|---|---|
| P2-1 | 模板双真源（`frontend/templates` 与 embed 镜像靠脚本同步） | `docs/28` §5.4 曾因只写镜像导致真源缺失 | 保留脚本，但把"镜像 = 真源"改为构建期单向生成 + 一致性断言；长期合并为单目录 |
| P2-2 | 126 个模板碎片，无组件抽象 | `frontend/templates/` 126 文件 | 抽 8–10 个基础组件（表/表单/Toast/对话框/分页），模板只做组合；ViewModel 收敛到一层 |
| P2-3 | 无指标、无追踪、无告警 | 仅 `/health` 5 键 + stdout 日志 | 加 `/metrics`（Prometheus），关键计数器：PXE 分发字节/失败、DHCP 应答/丢弃、job 时长、审计丢弃数 |
| P2-4 | 主密钥无轮换机制 | 单一 `OOBAGE1` 主密钥，密文无 KEK/DEK 分层 | 引入 per-asset DEK + 主密钥包封，支持在线重加密迁移（`OOBAGE2`） |
| P2-5 | 默认端口 6767/6969 与真实 PXE 客户端固定 67/69 不一致 | `pxe/config.go:40-41` | 首次启用时探测 67/69；不可用则明确提示"需端口映射或代理模式"，不要静默用非标端口 |
| P2-6 | 错误码膨胀到 T-11…T-100 | `web/texts.go` | 保留面向用户的固定文案，但内部错误分类改为 `code + 结构化字段`，避免编号继续膨胀 |
| P2-7 | 发版靠手工，`dist/wave1` 有 10 个 `oob-m1.exe.bak-*` | `dist/wave1/` | 版本化发布目录 + SHA256SUMS + 迁移/回滚脚本；CI 产物只读 |
| P2-8 | 文档量（1.4 MB）与代码比例失衡 | `docs/` 29 份 | 收敛为"1 份架构 + 1 份 API + 1 份运维 + 变更记录"，其余归档；文档越多越容易与代码脱节 |

---

## 四、主流同类怎么做的

### 4.1 先分类，避免"对标错对象"

市面上的"同类"实际是三类产品，混着比会得出错误结论：

| 类别 | 代表 | 核心抽象 | 与本项目的关系 |
|---|---|---|---|
| 声明式编排平台 | MAAS、Tinkerbell、Metal3+Ironic、Digital Rebar | 节点状态机 + 每机配置 + 可替换数据面 | 本项目的"未来形态" |
| 传统 PXE 管理 | Foreman + Smart Proxy、Cobbler、FOG | 主机记录 + 模板渲染 + DHCP/TFTP 托管 | 本项目的"当下形态"最接近这一类 |
| 单机/小工具 | iVentoy、PXE Boot Server、厂商 U 盘工具 | 一份菜单 + 一个镜像 | 本项目"一键装机"的能力上限 |
| 资产/带外侧 | NetBox（SoT）、Dell OME、HPE OneView、Lenovo XClarity | DCIM/IPAM 或 BMC 机群运维 | 本项目"资产+OOB"要对齐的体验 |

### 4.2 十二维对标

| 维度 | 本项目 | MAAS | Foreman + Smart Proxy | Tinkerbell | Ironic | Digital Rebar | NetBox |
|---|---|---|---|---|---|---|---|
| 拓扑 | 单进程四端口 | regiond + 多 rackd | Foreman + 每网段 Smart Proxy | 控制面 + Smee + Tink worker | API + conductor + driver | 单二进制 + 多 endpoint | Web + PG |
| 状态存储 | 内存 + 单 SQLite | PostgreSQL | PostgreSQL/MySQL | CRD + DB | DB（节点状态机） | 内置 DB | PostgreSQL |
| 身份/授权 | 无 | API key + 权限；TLS；Vault 可选 | 用户/角色/LDAP | K8s RBAC | Keystone/Ironic API | 用户/租户 | SSO/OIDC |
| DHCP | 自研（proxy/standalone，单目标） | bundled dnsmasq（rackd 编排） | Smart Proxy 管外部 DHCP/dnsmasq | Smee（可 ProxyDHCP、可只答预定义 MAC） | pxe/ipxe driver + 外部 DHCP | 内置 DHCP 插件 | 插件 |
| TFTP/HTTP Boot | 自研 TFTP + 清单式 HTTP | rackd 提供 | Smart Proxy TFTP | Smee 提供 TFTP/iPXE | HTTP + TFTP | 内置 | — |
| 每机配置 | **无**（单 active 链） | 有（按 node/镜像） | 有（`pxelinux.cfg/00:MAC`） | 有（每机 workflow） | 有（node 状态机） | 有（每机任务） | — |
| 并发装机 | 受限 | 是 | 是 | 是 | 是 | 是 | — |
| 镜像/介质 | ISO 解析 + 整盘直出 | rack 级缓存镜像 | 模板 + 媒体库 | HookOS + 镜像 | image server / 对象存储 | 内容包 | — |
| 编排 | 固定动作枚举 + 内存 job | Temporal 工作流 | 安装模板 + 回调 | Tink 工作流 | conductor 状态机 | 任务/工作流引擎 | — |
| 规模 | 单机（未验证 >50 台） | 数千–数万 | 数百–数千 | K8s 规模 | 数据中心级 | 中大型 | 数万资产 |
| HA | 无 | region HA + 多 rackd 接管 | Smart Proxy 多实例 | K8s 多副本 | conductor HA | 多 endpoint | PG 集群 |
| 可观测 | stdout 日志 + /health | Prometheus/日志 | 日志 + 报表 | K8s 生态 | 日志 + 指标 | 任务事件 | 插件 |

> 表中 MAAS、Foreman、Tinkerbell 的架构事实来自公开文档：MAAS 的 region/rack 分工与 PG/Temporal/Vault 组成见 Canonical 官方说明；Foreman 的 Smart Proxy 负责 DHCP/TFTP/DNS、按主机渲染模板、SecureBoot 需 per-host loader 目录，见 Foreman 官方 Provisioning 文档；Tinkerbell 的 Smee/Tink/HookOS/Tootles 分工见 Tinkerbell 官方文档。链接见 §八。

### 4.3 七条共性规律（可复用的"行业答案"）

1. **网络引导服务是可替换的独立组件，不绑在控制面进程里**。Smee、Smart Proxy、dnsmasq、Ironic pxe driver 都是"可以被换掉、可以被多实例、可以放在每个网段"的。
2. **节点状态机是核心抽象**，且必须持久化。Ironic 的 `enroll → manageable → available → deploying → active`、MAAS 的 node status、Tinkerbell 的 workflow 都是同一件事：把"装机"拆成可观测、可重试、可恢复的阶段。
3. **每机配置 > 全局配置**。per-MAC 的引导脚本、每节点镜像、每机 workflow，是支撑"一批机器不同用途"的唯一办法。
4. **身份与授权先于功能**。所有成熟方案的 API 都先解决"你是谁、能做什么"，再谈批量。
5. **介质内容寻址 + 本地缓存**。rack 级缓存、image server、内容包，都是为了避免"每次装机跨越广域网拉 4 GB"。
6. **模板/意图与执行分离**。Foreman 渲染模板但由安装器执行；Tinkerbell 定义 workflow 但由 worker 执行；Ironic 定义 deploy 但由 conductor 执行。本项目现在把"渲染 + 执行 + 状态"揉在一个进程里。
7. **HA 与多站点是架构问题，不是配置问题**。MAAS 的双层、DRP 的多 endpoint，都是先分层再谈冗余。

---

## 五、优化方案

下面按阶段给"要做什么、怎么做、怎么验收"。每项都标注落到哪个文件/表，避免停在口号。

### Phase 0：止血（1–2 周，1 人可完成）

目标：在不改变现有产品边界的前提下，把"会出事故"的四件事堵住。做完即可在受控办公网小范围试用。

#### 0-1 认证 + 会话 + 每会话 CSRF

- 现状：无身份中间件；`a.csrf.Token()` 是进程级常量（`web/csrf.go`、`middleware.go:184`）。
- 目标：所有非 `/health`、非 PXE 引导路径的请求必须带有效会话；CSRF token 绑定会话。
- 落地：
  1. 新增 `internal/auth`：本地账号（`argon2.IDKey`，已有 `x/crypto`）+ 可选 OIDC。表 `users(id, name, pwd_hash, role, created_at, last_login_at)`，迁移 `004_add_users`。
  2. 会话：随机 256-bit sid，服务端存 `sessions(sid_hash, user_id, expires_at, csrf_token)`；Cookie `HttpOnly; SameSite=Lax; Secure`（HTTPS 时）。空闲 30 min、绝对 12 h 过期。
  3. 中间件插在 `hostGuard` 之后、`methodGuard` 之前：`a.sessionGuard`；`csrfGuard` 改为比对会话内 token（保留表单双通道，兼容原生表单导出）。
  4. 登录端点独立限速（每 IP 5 次/分钟），失败不区分"用户不存在/密码错"。
  5. 监听地址仍默认 `127.0.0.1`；新增 `OOB_ADDR` 但**要求同时提供 TLS 证书**，否则拒绝启动（避免"改了地址忘了加密"）。
- 验收：无 Cookie 访问 `/assets` → 302/401；伪造 CSRF → 403 且审计记 `E-CSRF`；`go test -race ./internal/web/...` 绿；一次登录后 100 并发请求无 token 串号。

#### 0-2 引导链 token 化（关掉匿名下载）

- 现状：`/answer/`、`/iso/` 任何来源可读（`pxe/httpserver.go:24-34`）。
- 目标：所有"含凭据或安装脚本"的资源必须带**绑定资产 + 时间窗**的一次性 token；内核/initrd 可保留匿名（无敏感信息），但建议统一走 token 以便计量。
- 落地：
  1. 新增 `boot_tokens` 表：`token_hash, asset_id, purpose, expires_at, used_at, issued_by`。
  2. 生成：`PrepareInstall` / `RenderTemplate` 时签发，URL 形如 `/answer/<name>?t=<token>`，TTL 10 min、单次有效（`used_at` 置位后可允许同机重试 3 次，避免安装器重试失败）。
  3. 校验：`assetHandler` 先查 token → 绑定 MAC（来自 DHCP 应答或 install plan）→ 过期/重放拒绝。校验失败统一 404，不泄露"存在但无权限"。
  4. iPXE 菜单里的 URL 由模板渲染时注入 token，不再硬编码静态路径。
- 验收：无 token 请求 `/answer/x.ks` → 404；同 token 二次使用 → 404；过期 1 分钟后 → 404；正常安装链路 100% 成功。

#### 0-3 状态持久化（job / lease / 密钥）

- 现状：`pipeline/service.go:118-119` 内存 job；`dhcp_standalone.go:65-75` 内存租约；HMAC 密钥进程内。
- 目标：重启后 job 可继续或明确失败重试；DHCP 租约保留；签名产物跨重启稳定。
- 落地：
  1. 迁移 `005_add_jobs`：`jobs(id, action, status, note, created_at, updated_at, retry_json)`、`job_items(job_id, asset_id, stage, attempts, last_error, updated_at)`。`pipeline.Service` 改为"内存缓存 + 每次状态变更写 DB"，启动时 `RecoverFromDB()`：`queued/running` → 标 `interrupted` 并提供"重新入队"按钮（不是静默恢复，避免重复电源操作）。
  2. 租约：`dhcp_leases(mac, ip, expires_at, lease_sec)`，启动加载到内存表，变更异步落库（每 5 s 或每 10 次变更 flush）。
  3. HMAC 密钥：默认改为"落盘 + 0600"（首次生成写 `<data>/pxe.key`，与主密钥同目录），env 覆盖优先；`Shutdown` 仍清零内存。这样重启后 `generated/*` 签名不再失配。
- 验收：装机中 `kill -9` → 重启后 job 显示 interrupted 且可一键重跑；DHCP 重启后同一 MAC 仍拿到同一 IP；签名产物在重启后 `VerifyAll` 通过。

#### 0-4 数据层：WAL + 读并发 + 审计独立写连接

- 现状：`journal_mode(DELETE)` + `SetMaxOpenConns(1)`（`store/db.go:26-29,56-57`）。
- 落地：
  1. DSN 改 `_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(5000)`；把 `foreign_keys(1)` 保留。
  2. 连接池：写连接 1 个（`*sql.DB` 限制 1，或显式 `writeDB`），读连接池 4–8 个（`MaxOpenConns(8)`，每个连接 DSN 带 `query_only=1` 可选）。`store.DB` 接口不变，内部区分 `Reader()/Writer()`。
  3. 审计：`audit.New` 接收独立的写连接（同文件、独立 `*sql.DB`，`MaxOpenConns(1)`），批量 INSERT 不再与 UI 抢同一连接。注意 WAL 下写锁仍是全局的，所以审计 flush 间隔保持 200 ms、单批 ≤50 行，避免长事务。
  4. 加启动自检：WAL 生效、`-wal`/`-shm` 文件权限 0600、备份脚本改为 `VACUUM INTO`（已有一处，扩展到定时）。
- 验收：10k 资产、100 并发列表请求，P95 < 300 ms；审计 1000 事件/秒持续 60 s，零丢弃（或丢弃计数可解释）；备份/恢复演练通过。

#### 0-5 CI 强制 `-race` 与最小供应链校验

- 落地：CI 镜像装 gcc，`OOB_REQUIRE_RACE=1` 设默认；跑 `go test -race ./internal/... -count=3`。`GOSUMDB` 保持开启（当前已是 `sum.golang.google.cn`），并提交 `vendor/` 或至少 CI 校验 `go.sum` 未被改写。
- 验收：连续 50 次 CI 全绿，`-race` 0 报告。

#### 0-6 审计外部锚定

- 落地：每日 00:05 取 `audit_logs` 最后一行 `hash`，写 syslog（`logger -t oob-audit`）或对象存储只追加桶；同时写本地 `audit_anchor.log`（含前一日总数与链头）。查询页显示"最近锚定时间"。
- 验收：删表重建后，运维能用外部锚定发现断链（演练一次）。

### Phase 1：结构与产品化（4–8 周）

目标：把"单机一键装机"升级为"每机可配置、可并发、可对接"的可信工具。这一阶段不做多机房。

#### 1-1 声明式路由表 + 启动断言（替掉 `isWritePath`）

- 落地：`internal/web/routes.go` 定义 `[]Route{Method, Path, Handler, Auth, CSRF, Write, Page}`；`Router()` 遍历注册；`isWritePath` 及其五套规则删除。启动断言：非 GET 路由必须 `CSRF=true`；非公开路由必须 `Auth=true`；`/pxe/` 数据面单独白名单。
- 收益：新增端点不可能漏守卫；安全审计可对着表逐行核；替代 `docs/27` 的手写清单。
- 验收：单测遍历 `r.Routes()`，断言每条都符合声明；故意加一条未声明写路由，测试必须失败。

#### 1-2 PXE 每机引导配置（这是最关键的一项）

- 现状：单 active 引导链（`handler_pxecfg.go:262-266`）。
- 目标：每台资产有独立的安装计划与引导配置，DHCP 按 MAC 返回不同 `filename`/菜单，HTTP 按 MAC 返回不同菜单与应答。
- 落地：
  1. 表 `install_plans(asset_id, os_family, kernel_ref, initrd_ref, answer_ref, menu_ref, version, status, token_ttl, created_at)`；`PrepareInstall` 从"全局 active chain"改为"按 asset 写一行"。
  2. DHCP（proxy 模式）：`BuildProxyReply` 增加按 `chaddr` 查表，命中则返回该资产菜单；未命中返回通用菜单或不应答（取决于模式）。
  3. HTTP：注册 `/menu/00-<mac>.ipxe`（按 MAC 渲染），`/answer/<asset>/<name>`（token 校验）；`/boot/boot.ipxe` 保留为 iPXE 二阶段入口。
  4. 前端：装机页从"一套方案"改为"按资产/按分组下发方案"，展示每台进度（复用 pipeline 视图）。
- 验收：同批 3 台分别装 CentOS / Ubuntu / Windows，各自拿到正确菜单与应答；3 台并发引导，互不串台；每台 hostname/IP/分区不同。

#### 1-3 批量任务改为"可恢复工作流"（最小实现）

- 落地：`pipeline` 的 action 从固定枚举升级为"步骤列表"（YAML/JSON：`power-on → wait-boot → pxe-once → wait-install → power-off`），每步有超时、重试、前置条件；状态写 DB（0-3 已建表）。暂不引入 Temporal/asynq，保持单进程 goroutine + DB 状态。
- 验收：任一步失败可从此步重试；重启后 job 可续跑；单批 20 台耗时与串行基线对比有明确数据。

#### 1-4 镜像/介质模型：从"解析 ISO"到"声明介质"

- 落地：新增 `media` 对象（`kernel/initrd/installer_tree/answer_template/checksum`），三类来源：官方 netboot 目录（首选）、HTTP 仓库（含 `repodata` 直出）、本地 ISO（fallback，仍走现有解析器）。ISO 解析器保留但标记为"兼容路径"，新增 `iso9660` 的外部实现可选（`7z`/`xorriso` 子进程，失败回退）。
- 收益：发行版小版本更新不再依赖改解析器；可以把"提取 ISO"的 34 KB 代码冻结，而不是持续扩。
- 验收：新增一种发行版只需加一条 media 声明 + 一个应答模板，无需改 Go 代码。

#### 1-5 OS 适配 provider 化（拆 `profile_answer.go`）

- 现状：单文件 52 KB，同时处理 Kickstart、Preseed、AutoYaST、Windows unattend、cloud-init。
- 落地：`internal/answer` 定义 `Renderer` 接口（`Family() / Render(ctx, AnswerSpec) ([]byte, error) / Validate(spec)`），五种实现分文件；模板版本化（模板带 `version` 与 `sha256`），渲染前 schema 校验，渲染后做"变量全替换"断言（防止残留 `{{ }}`）。
- 验收：每种 OS 有独立单测 + golden；模板改动不影响其它 OS；渲染结果可 diff 预览。

#### 1-6 契约单一真源（OpenAPI）

- 落地：以路由表生成 OpenAPI 3.1（CI 产出 `docs/openapi.json`），前端/测试/文档引用同一份；`docs/27` 降级为"说明"，不再手写端点表。
- 验收：CI 校验"路由数 = spec 路径数"；删除任一 handler 必须导致 spec 变化从而使 CI 失败。

#### 1-7 可观测与诊断

- 落地：`/metrics`（`promhttp`，纯 Go 无 CGO）：`oob_http_requests_total{path,code}`、`oob_pxe_bytes_total{kind}`、`oob_dhcp_replies_total{mode}`、`oob_job_duration_seconds`、`oob_audit_dropped_total`；PXE 数据面单独的计数器导出到控制面（当前有 `Diagnostics()`，扩展成 Prometheus 格式即可）。日志加 `request_id`（已有 `RequestID` 字段，串起来）。
- 验收：装机一次能在指标里看到 DHCP→TFTP→HTTP→BMC 四段耗时。

#### 1-8 E2E：真实浏览器 + 虚拟 BMC + QEMU PXE

- 现状：E2E 是 HTTP 自测脚本 + VM 日志，无真实 PXE client、无 Redfish mock。
- 落地：GitHub Actions/自建 runner 上跑：`sushy-tools`（Redfish mock）验证电源/介质；`QEMU + iPXE ROM` 或 `qemu -boot n` 验证 DHCP→TFTP→菜单全链路；Playwright 跑关键 UI 流程（新增资产→装机→审计）。项目里已有 `pxe/chain_e2e_test.go` 的进程内链路测试，可作为第一层，QEMU 作为第二层。
- 验收：CI 每晚跑一次全链路；PXE 引导失败会在 10 分钟内定位到哪一段。

### Phase 2：规模化（3–6 个月，按需触发）

**触发条件**（满足任一才做，否则不要提前上）：单网段机器 > 100 台；需要跨网段/跨机房；> 3 个并发装机操作员；需要 7×24 可用；资产 > 5 万。

| 项 | 做法 | 参照 | 代价 |
|---|---|---|---|
| 控制面/数据面分离 | 新增 `oob-pxe` 子命令（同二进制不同 mode），只跑 DHCP/TFTP/HTTP，通过本地 Unix socket/HTTP 从控制面拉"意图"（每 MAC 配置、token 公钥），本地缓存介质 | MAAS rackd、Smee | 中；需要"意图下发 + 缓存失效"协议 |
| 多网段 | 每网段一个数据面实例；控制面记录 `site/rack/subnet`；DHCP 按 `subnet` 选池 | MAAS fabric/rackd | 中；资产模型扩展 |
| 换 PostgreSQL | store 层加 dialect（`sqlite`/`pg`），迁移工具换 `golang-migrate`；审计、jobs、assets 全迁 | MAAS/Ironic/NetBox | 大；需回归全量契约测试 |
| IPAM/DNS | 内置子网/地址池/保留；可选同步 NetBox；部署后写 DNS 记录（BIND/Route53/内置） | MAAS IPAM+DNS、NetBox | 中 |
| HA | 控制面无状态化 + PG；数据面多实例 + 租约/nonce 共享；引导 token 用共享密钥 | MAAS region HA | 大 |
| 固件基线 | 用已有 `FirmwareInventory` 建基线表 + 差异报告 + 批量升级工作流（复用 1-3） | Dell OME / HPE OneView / XClarity | 中 |
| 声明式 API + 生态 | 稳定 REST + Terraform provider / Ansible collection / Webhook 事件 | MAAS Terraform provider、Foreman API | 中 |

### 关键优化项汇总（按投入产出排序）

| 优先级 | 项 | 解决什么 | 工作量 |
|---|---|---|---|
| P0 | 认证 + 会话 CSRF | 从"不能出内网"到"可以放内网" | 3–5 人日 |
| P0 | 引导链 token | 应答文件/介质不再裸奔 | 2–3 人日 |
| P0 | job/lease/密钥落盘 | 重启不再丢装机现场 | 3–5 人日 |
| P0 | WAL + 读并发 + 审计独立连接 | 解除全局串行，UI 不卡 | 2–3 人日 |
| P0 | CI 强制 `-race` | 并发正确性有机器证据 | 1 人日 + CI 资源 |
| P1 | 声明式路由 + 启动断言 | 守卫不再靠人记 | 2–3 人日 |
| P1 | 每机引导配置 | 解锁差异化与并发装机 | 8–12 人日 |
| P1 | 任务工作流化（DB 状态） | 可恢复、可重试、可观测 | 5–8 人日 |
| P1 | 介质模型 + 应答 provider 化 | 降低发行版维护成本 | 6–10 人日 |
| P1 | OpenAPI 单一真源 | 文档与代码不再漂移 | 3–5 人日 |
| P1 | 指标 + E2E 硬件无关回归 | 故障可定位 | 5–8 人日 |
| P2 | 数据面分离 / PG / HA / IPAM | 规模化 | 数人月 |

---

## 六、明确不建议做的五件事

1. **不要为了"像 Metal3"就上 Kubernetes Operator**。Metal3 的价值在于把裸机纳入集群生命周期，代价是 Ironic + K8s + CRD 一整套。你的用户如果只是"几十台服务器装机"，这是纯增复杂度。等真的要做"云平台纳管"再考虑。
2. **不要重写前端框架**。htmx + 服务端渲染已经满足"内网工具"场景，重写成 React/Vue 只会增加构建链、破坏"单文件离线"优势。要做的是组件抽象与 E2E，不是换栈。
3. **不要继续扩自研协议**。尤其不要再自研 DNS、SNMP、NBD/iSCSI、SMB、RAID 配置。每多一个协议栈，维护成本按平方增长；用系统组件或成熟库，把它们作为"可选适配器"。
4. **不要把大介质放进 SQLite 或二进制 embed**。ISO/镜像必须走文件系统或对象存储，DB 只存引用 + 校验和。当前 16 GiB 上限 + 直出设计已接近边界，规模化时必须分离。
5. **不要在单管理员场景先做复杂 RBAC**。先"认证 + 审计 + 管理员/只读两角色"，等出现多团队共用再引入项目/租户维度。过早抽象权限模型，会比没有权限模型更难改。

---

## 七、路线图与验收指标

| 里程碑 | 时间 | 交付 | 退出条件（可量化） |
|---|---|---|---|
| M-A 止血 | 第 1–2 周 | 认证/会话、boot token、job/lease/密钥落盘、WAL、CI `-race` | 匿名访问 0 通过；`kill -9` 后 job 可恢复；10k 资产 P95 < 300 ms；`-race` 50 连绿 |
| M-B 产品化 | 第 3–10 周 | 路由表、每机引导配置、工作流化任务、介质模型、provider 化应答、OpenAPI、指标、E2E | 3 台不同 OS 并发装机成功；新增发行版不改 Go 代码；文档=spec 由 CI 保证 |
| M-C 规模化（按需） | 第 3–6 月 | 数据面分离、多网段、PG、IPAM/DNS、HA、固件基线、Terraform/Ansible | 单控制面纳管 ≥ 3 网段 / ≥ 500 台；数据面单点故障不影响控制面 |

配套的四个"硬指标"（建议写进 CI 与发布门禁）：

- 安全：所有非公开端点 100% 需会话；含凭据资源 100% 走 token；`gosec`/`govulncheck` 0 高危。
- 可靠性：装机任务重启恢复率 100%；DHCP 租约重启保留 100%；审计链每日锚定成功。
- 性能：资产 10k / 并发 100 时 P95 < 300 ms；单批 20 台装机 P95 时长有基线并逐步下降。
- 可维护性：新增一个发行版/一种 BMC 厂商，改动 ≤ 2 个文件、无需改路由与守卫。

---

## 八、附录

### 8.1 关键文件索引（评审重点）

| 关注点 | 文件 |
|---|---|
| 启动装配与优雅退出 | `backend/cmd/oob-m1/main.go` |
| 中间件链与守卫（重点问题） | `backend/internal/web/middleware.go:20-113,143-191` |
| 路由清单（建议改为声明式） | `backend/internal/web/router.go:147-281` |
| 单连接 SQLite | `backend/internal/store/db.go:26-29,56-57` |
| 审计异步写与哈希链 | `backend/internal/audit/audit.go:1-9,97-130` |
| 内存 job 状态机 | `backend/internal/pipeline/service.go:118-139,254-305` |
| PXE 单 active 链边界 | `backend/internal/web/handler_pxecfg.go:262-266` |
| 数据面无鉴权分发 | `backend/internal/pxe/httpserver.go:1-9,24-34,73-133` |
| 单目标 DHCP 与内存租约 | `backend/internal/pxe/dhcp_standalone.go:55-84,356-447` |
| 自研 ISO/UDF 解析 | `backend/internal/pxe/iso9660.go:1-39` |
| 应答文件与口令处理 | `backend/internal/pxe/profile_answer.go:59,483-500,943-945,1099-1107` |
| 端口与默认配置 | `backend/internal/pxe/config.go:39-85` |
| 构建门禁（`-race` 条件执行） | `scripts/build.sh:100-114`、`scripts/build.ps1:206-229` |
| 文档与代码漂移自述 | `docs/28_m5_delivery_report.md` §6 |

### 8.2 参考来源

- MAAS：controllers / 安全架构 / 工作方式 — <https://canonical.com/maas/docs/stable/explanation/controllers/>、<https://canonical.com/maas/docs/latest/explanation/security/>、<https://canonical.com/maas/how-it-works>
- Foreman：Provisioning 与 PXE 流程 — <https://docs.theforeman.org/nightly/Provisioning_Hosts/index-katello.html>、<https://docs.theforeman.org/nightly/Planning_for_Project/index-foreman-el.html>
- Tinkerbell：Smee / 组件总览 — <https://tinkerbell.org/docs/services/smee/>、<https://tinkerbell.org/homepage/>
- 其他产品官网：Cobbler <https://cobbler.github.io/>；OpenStack Ironic <https://opendev.org/openstack/ironic>；Digital Rebar <https://provision.readthedocs.io/>；NetBox <https://netboxlabs.com/>；iVentoy <https://www.iventoy.com/>；Dell OpenManage Enterprise、HPE OneView、Lenovo XClarity 各自官网。

### 8.3 本次评审未验证项

- 本机无 Go 工具链（`go` 不在 PATH，`E:\project\.tools` 不存在），未执行 `go build` / `go vet` / `go test` / `-race`。所有"构建全绿"引用来自项目自带交付报告，未独立复现。
- DHCP/TFTP 在真实裸机与真实网卡上的行为未验证（依据代码注释、单测与 VM 证据日志）。
- "10k 资产 / 100 并发"是建议目标值，不是本项目实测值；WAL 改造后的实际 P95 需在目标硬件上压测确认。
- 厂商 BMC 兼容性（iDRAC/iLO/XCC/Supermicro）未验证，仅确认代码有对应分支与 Profile 机制。
