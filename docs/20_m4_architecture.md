# M4 iPXE 装机服务 · 技术架构（20_m4_architecture）· v1.0 定稿

> 阶段：M4（iPXE 装机服务）　|　配套契约：`21_m4_api_contract.md`　|　需求基线：`19_m4_prd.md`
> 依赖基线：M1（`03_m1_architecture.md` / `05_m1_api_contract.md`）、M2（`11_m2_architecture.md` / `12_m2_api_contract.md`）、M3（`15_m3_architecture.md` / `16_m3_api_contract.md` / `18_m3_delivery_report.md`）
> 风格与 `11` / `15` 对齐；**本文件只产出架构决策与契约，不改任何代码；不执行 `go get`；零新增 Go 依赖；零 schema 变更**。
> 本文 `DEC-M4-01~06` 为 M4 技术架构定稿裁决，供 #39 后端 / #40 前端 / #41 Web 装配 / #42 测试 / #44 安全门禁照图施工。
> 撰写角色：首席架构师（高见远）　|　执行模式：**严格模式**（命中 HARD_GATES：文件上传〔ISO 导入〕、新增对外网络监听面〔PXE 数据面 opt-in〕、GPL 合规〔独立资源分发〕、服务启停与回滚、用户隐私/日志脱敏、静态编译发布）。**提请主理人转 security-engineer 按 §13 复核清单强制复核。**

---

## 0. 依据、输入与边界声明

### 0.1 依据文档（必须遵循，不推翻、不再反问）

| 文档 | 用途 |
|---|---|
| `docs/00_source_plan.md` §7.4 / §5 / §6 | M4 原始目标（DHCP+TFTP+HTTP；iPXE 镜像/wimboot `//go:embed` 内嵌；QEMU 端到端验收）、GPLv2 许可证红线（独立资源分发、绝不静态链接）、无真机测试策略 |
| `docs/19_m4_prd.md` | PM 已定稿需求：两面隔离表 §2.3、E-50~E-66 §7.1、T-70~T-86 §7.2、OK-PXE-01~10 §7.3、变量/清单/校验 §5、业务规则 §6、AC/TC §10、验证 §11、不做清单 §12、A-PXE 待确认 §13 |
| `docs/15_m3_architecture.md` / `16_m3_api_contract.md` | DEC 编号风格、契约卡格式、结构化结果模型、严格模式门禁、验证命令范式 |
| `docs/18_m3_delivery_report.md` | `web.New` 5 参冻结、M3 有条件放行、R-08「真实仿真/硬件交互未实跑」遗留口径 |
| `backend/internal/config/config.go` | `Addr="127.0.0.1:8080"` 冻结常量、`HostAllowlist`、`Config`、`Load`（`OOB_ADDR` 出现即忽略并告警） |
| `backend/cmd/oob-m1/main.go` | `startup()` 装配顺序、fail-closed、`net.Listen(config.Addr)`、`defer` 清理链（`b.ipmi.CloseAll()` → `b.db.Close()`） |
| `backend/internal/web/router.go` | `web.New(svc, runner, ipmiOps, redfishOps, version)` **5 参签名**、`ipmiOps`/`redfishOps` 窄接口、Router 中间件链、路由分组 |
| `backend/internal/web/middleware.go` | `isWritePath`（含 `/assets/` 前置早退）、`hostGuard`/`methodGuard`/`csrfGuard`/`reject`/`structuredLog` |
| `backend/internal/ipmi/client.go`、`redfish/client.go` | `Client` 接口、`fakeClient`、`IPMIError`/`RedfishError`、`NewErr`/`AsCode`、`T-50~`/`T-60~` 常量范式 |
| `backend/internal/redfish/service.go`、`ipmi/service.go` | `openConn(id)` 凭据内部化 + 用后 `clear`、`SetClientForTest` 注入缝、`CloseAll()`、`http.Client{Timeout}` + 有限重试 |
| `backend/internal/redfish/realclient.go` | 纯 stdlib + 超时 + 状态码归一化 + 不记录响应体的实现范式 |
| `backend/internal/web/{handler_redfish.go,viewmodel.go,texts.go,embed.go,render.go}` | `outerHTML` 片段范式（M1 BUG-02）、ViewModel 基类、`Texts` map、`//go:embed all:static all:templates`、`ParseFS` |
| `backend/go.mod` | 5 个固定直接依赖（`filippo.io/age`、`golang.org/x/crypto`、`gin`、`modernc.org/sqlite`、`klauspost/compress`）—— M4 仅 openEuler 24.03 zstd 例外 |
| `scripts/{build.sh,sync_static.sh,check_no_cdn.sh,check_licenses.sh,check_ddl_sync.sh,runtime_selftest.py}` | 唯一构建入口与 10 步门禁链、前端真源→镜像同步、离线/许可证/DDL 门禁、运行时冒烟 |

### 0.2 冻结基线遵循声明（取自 M1/M2/M3，M4 不推翻）

1. 主 Web 仅监听 `127.0.0.1:8080`（`config.Addr` 冻结常量，不读 `OOB_ADDR`）；Host 头精确白名单匹配；CSRF 双通道（头优先 + 表单 `csrf_token` 兜底）；写操作全 POST；进程级单 token 仅内存。
2. 无登录 / RBAC / 认证 / 审计表（M5 职责）；唯一角色为本机操作者。
3. 凭据只写不可读：`password_enc` 密文入库，`AssetView` 无 `password_enc`；解密仅 `internal/cred` + `internal/ipmi` + `internal/redfish` 内部；明文口令仅请求内存，构造完认证头即 `clear`。**M4 自身零凭据解密调用点**。
4. **D-05 铁律**：Web 管理面业务校验/操作失败一律 `200 + 带错误片段（HX-Retarget + HX-Reswap）`，绝不返回 4xx；仅 CSRF/Host/方法/系统错误用 4xx/5xx。
5. 单文件静态编译：`CGO_ENABLED=0`、`GOTOOLCHAIN=local`、`go 1.22.5`；依赖仅 MIT/BSD/Apache/0BSD；**禁止 GPL 静态链接**；`go.mod` 固定版本，禁止 `go get -u`/`@latest`。
6. 前端唯一真源 `project/frontend/`，镜像 `project/backend/internal/web/{static,templates}` 由 `scripts/sync_static.sh` 生成（GENERATED，禁止手改）；禁 CDN 外链、禁内联 `<script>`、禁自有 `setInterval`；片段唯一根 + 稳定 id；4 固定挂载点（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）在 `#main` 之外。
7. 统一安全响应头（`nosniff` / `no-store` / `DENY` / CSP）；脱敏红线：`password`/`password_enc`/`username 值`/主密钥/KEK/age passphrase/CSRF token/请求体/堆栈 绝不出现在响应/日志/CSV/health/错误。
8. 构建唯一入口 `scripts/build.sh`。
9. **零 schema 变更**（PRD A-PXE-05）：装机服务配置、资源清单、脚本/模板产物、任务状态均为进程内瞬时状态或本地文件，不新增数据库表/列。

### 0.3 本文不包含

- 不写代码、不修改 `go.mod`/`go.sum`、不执行 `go get`、不新增任何 Go 模块依赖。
- 不修改 `config.Addr` / `HostAllowlist` / 主 Gin Router / `web.New` 5 参签名 / `web_test.go` 既有 stub（见 DEC-M4-02 与 DEC-M4-04）。
- 不引入登录/RBAC/审计表（M5）；厂商 Profile 差异留 M5；批量编排留 M5。
- 不内嵌 / 不打包 / 不伪造任何 GPLv2 二进制；不提供 Secure Boot 真实签名工具链；不做 WinPE/WIM 提取；不实跑 QEMU 端到端自动装机（遗留风险 M4-R-08）。

---

## 1. 结论速览（DEC-M4-01~06）

| # | 问题 | 拍板结论（一句话） |
|---|---|---|
| **DEC-M4-01** | 依赖选型 | 在 `backend/internal/pxe` 内**自包含纯 Go stdlib 实现** proxyDHCP / TFTP(RFC1350) / HTTP 装机资源服务，仅用 `net`/`encoding/binary`/`net/http`/`crypto/*`/`encoding/json`/`io`/`os`/`path`/`sync` 等标准库 + 既有 `store`/`asset`/`ipmi`/`redfish`；**`go.mod` 零变更**，不引入 `pin/tftp`、`pixiecore`、`Boots`、dnsmasq |
| **DEC-M4-02** | 监听隔离（**本阶段最关键**） | 主 Web 基线零改动；PXE 数据面为**独立子系统**（独立 listener + 独立 handler，不复用主 Router、不经 `hostGuard`/`csrfGuard`）；**双闸门 fail-closed**（进程级 env 总闸 + 运行时 E-51 二次确认），默认关闭、默认不持久化、拒绝通配绑定、只暴露只读清单白名单路径；提供高位端口默认值（`6767`/`6969`/`8081`）以避免与现网标准 PXE 端口 67/69 冲突 |
| **DEC-M4-03** | GPL 资源外部化 | **不使用 `//go:embed` 内嵌 GPL 二进制、不在仓库提交/伪造占位二进制**；改为外部资源目录 `pxe-assets/` + 文本清单 `manifest.json`（文件名/版本/arch/许可/来源/期望 sha256/kind），启动时与每次分发前校验摘要，缺失/不符 fail-closed + 固定提示 T-77。**现役修订见 §4.1a：分发包以旁置 `gpl-assets/` 随包附带并在启动时落盘回填真实 SHA256，不 embed / 不静态链接 / 不伪造三条不变。** |
| **DEC-M4-04** | 联动 M2/M3 SetBootPXE | **不修改** `ipmi.Client`/`redfish.Client` 接口、不修改 `fakeClient` 原文件、不修改 `web.New` 5 参、不修改 `web_test.go` stub；用「**独立能力接口 + 类型断言 + Service 新方法（复用 `openConn` 凭据内部化）+ web 层可选 setter 装配 + `pxeOps` 窄接口**」零侵入扩展，能力未就绪 → T-82 兜底 |
| **DEC-M4-05** | 防篡改与 Secure Boot | 应答文件（E-60 `generated/` 产物）用 `crypto/hmac`+`sha256` 生成签名与读取校验；**`generated/` 前缀且 `Source=="generated"` 的自研产物豁免进程内 HMAC（重启必失配）、SHA256 强制校验不豁免；外部 GPL/kernel/initrd/ISO 的 HMAC 不放宽**；一键装机产物只登记真实 SHA256。密钥为**进程内存一次性随机 32B**（不复用主密钥明文、不落库、不写日志、退出清零），可选 env 覆盖；资源清单用 `sha256`；Secure Boot 仅给「关闭 SB / 签名 shim+镜像」两条路径的**配置开关 + 操作文档**，真实签名工具链登记遗留。（原 E-57 脚本/菜单生成链路已删除） |
| **DEC-M4-06** | ISO 导入边界 | 纯 stdlib 解析 ISO9660（PVD + 路径表/目录记录）提取 `vmlinuz`/`initrd`；**文件名白名单 + 大小上限 + 固定输出目录 + 原子落盘**，绝不把 ISO 内路径拼进文件系统路径；Windows WIM/WinPE 提取 **Out of Scope**（T-81 兜底） |

| 项 | 结论 |
|---|---|
| 是否阻塞下一步 | **否**；#39 后端 / #40 前端 / #41 Web 装配 / #42 测试可并行开工；#44 安全门禁须按 §13 复核 |
| 端点段 / 错误码段 | **E-50~E-66**（17 个，预留 E-67~E-69）；**T-70~T-86**（17 条，预留 T-87~T-89）；成功文案 **OK-PXE-01~10**；理由见 §10 |
| 最大风险 | **DEC-M4-02 / M4-R-01**：M4 首次引入「外部 PXE 客户端 → 工具」的**入向监听面**，与 M1 冻结「仅回环、无认证」存在根本张力；隔离失效或误启用将向内网暴露服务，且 DHCP 与现网冲突（M4-R-04）。见 §13 |
| 严格模式 | 已启用；命中 HARD_GATES（对外监听面 / 文件上传 / GPL 合规 / 服务启停回滚 / 脱敏 / 静态发布）。**强制 security-engineer 复核** §13 清单 |
| 新增依赖 | 仅 1 项例外；`klauspost/compress v1.17.9` 仅用于 openEuler 24.03 `.zst` 解压（其余仍为原 4 项直接依赖） |
| QEMU 端到端 | **遗留风险，本阶段未完成、未实跑**；以协议级自测证明服务端逻辑正确性（§12.3），交付措辞零越界 |

---

## 2. 【DEC-M4-01】依赖与协议实现裁定（零新增依赖）

### 2.1 裁定

方案 §7.4 建议 `github.com/pin/tftp`(BSD-3)、`pixiecore`、`Boots`(Tinkerbell, Apache-2.0) 作引导服务参考/裁剪。但：

1. **冻结环境硬约束**（M2 DEC-M2-01 / M3 DEC-M3-01 已两次验证）：模块代理/直连 GitHub 被沙箱阻断，无法在可连通环境拉取并核验版本；`scripts/check_licenses.sh` 把 5 个直接依赖逐字固定，新增任何模块都破坏「零新增 Go 模块依赖」红线（结构性约束 (b)、G-PXE-11、N-PXE-09）。
2. **M4 主体是 UDP + HTTP，标准库可完整实现**：
   - DHCP：`net.ListenUDP` + `encoding/binary` 编解码 BOOTP/DHCP 固定头 + TLV 选项，无需外部库；
   - TFTP：RFC1350 是有界状态机（RRQ/ACK/DATA/ERROR），用 `net` UDP + `io.Reader` 即可；
   - HTTP 资源：`net/http` + 独立 `http.ServeMux`；
   - 校验/签名/解析：`crypto/sha256`、`crypto/hmac`、`crypto/rand`、`crypto/subtle`、`encoding/json`、`io`、`bufio`。
3. 与 M2/M3「自包含纯 Go + `fake` 注入缝」验证策略天然契合（PRD §11.2 要求 `SetXxxForTest` 注入缝），无真机即可覆盖服务端逻辑。

**裁定**：`internal/pxe` 自包含纯 stdlib 实现。**`go.mod` / `go.sum` 零变更**；`go version -m` 不得出现 `pin/tftp`、`pixiecore`、`Boots`、`gofish`、`dnsmasq`。

> **2026-11-30 例外（openEuler 24.03）**：24.03 everything DVD 的 `repodata/*-primary.xml.zst` 使用 zstd，stdlib 无 zstd 解码。为还原超过 Joliet 64 字符的 108 个 RPM 真实名，新增 `github.com/klauspost/compress v1.17.9`（BSD-3-Clause），仅 import `zstd` 解压子包。该依赖是本裁定「零新增依赖」的唯一例外，已登记 `THIRD_PARTY_NOTICES.md §3.1`；离线构建需随包携带模块缓存，发布评审需确认此例外。

### 2.2 协议实现取舍（RFC1350 等）

| 协议 | 实现范围 | 明确取舍（写清理由，供后端照做） |
|---|---|---|
| DHCP | BOOTP 固定头（236B）+ magic cookie `0x63825363` + TLV 选项；解析/构造 DISCOVER/OFFER/REQUEST/ACK；实现 Option 53(msg type)/54(server id)/60(PXEClient Class ID)/66(next-server)/67(bootfile)/93(client arch)/97(GUID)/255(end) | **默认 `off`（不启 DHCP）**；`proxy` = proxyDHCP，只补 Option 60/66/67/43(PXE) 与 `siaddr`/`file`，**不分配 `yiaddr`、不含 lease/地址池**（避免与现网 DHCP 抢池，M4-R-04）；`standalone` 仅在显式高危确认下启用最小地址分配（N-PXE-15 不实现完整租约表）；畸形/截断报文**静默丢弃 + 脱敏计数**，不 panic、不回 Toast |
| TFTP | RRQ / DATA(块号递增) / ACK / ERROR；固定 512B 块；末块 <512B 结束；块超时重传（有限次数） | **不支持 OACK/选项协商（RFC2347 blksize/tsize/timeout）**：理由 = 有界状态机、降低实现与攻击面，iPXE 客户端对标准 512B 块兼容；遇到 RRQ 携带选项 → 按标准 512B 分块服务（不回 OACK），或按清单外文件语义拒绝。绝不实现 WRQ（数据面**只读**）。传输标识符（TID）用独立 UDP socket，不复用监听 socket |
| HTTP 资源 | 独立 `http.Server` + `http.ServeMux`；仅 GET/HEAD；清单内相对路径精确匹配 | **只读**、路径白名单、`io.LimitReader` 大小上限、`Cache-Control: no-store`、MIME 显式设置；**不注册** `/`、`/assets`、`/health`、任何管理 API；未命中 → 404（T-75 协议语义） |

### 2.3 依赖方向（单向，与 M2/M3 同形态）

```
main.go → web ─┬→ asset / probe（既有）
               ├→ ipmi / redfish（既有，DEC-M4-04 追加最小能力）
               └→ pxe（新增，窄接口 pxeOps，可选装配）  ← 本文主体
internal/pxe ─┬→ store.Get（只读白名单投影，无密文）/ asset（协议视图）
              ├→ ipmi.Service / redfish.Service（仅调用新 SetBootPxeOnce，零凭据解密）
              └→ stdlib only（net / crypto / encoding / io / os / path / sync / time）；
                 openEuler 24.03 zstd 解压例外：github.com/klauspost/compress/zstd（仅只读解压）
internal/pxe 绝不 import internal/cred；绝不调用 Decrypt / CredentialOf。
```

---

## 3. 【DEC-M4-02】监听隔离裁定（本阶段最关键）

> 这是 M4 与 M1 冻结基线的根本张力点：M1 `config.Addr="127.0.0.1:8080"` 冻结、`HostAllowlist={"127.0.0.1:8080"}` 精确匹配、主 Gin Router 挂 `hostGuard`/`methodGuard`/`csrfGuard`；而 PXE 客户端来自外部网卡、**无合法 Host 头、无 CSRF 概念**、需要 UDP 67/69 与 HTTP 资源端口。二者必须隔离。

### 3.1 六条强制保证（对应任务书 ①~⑥）

1. **主 Web 基线零改动**：`config.Addr`、`HostAllowlist`、`config.Load`（不读 `OOB_ADDR`）、主 `http.Server{Handler: b.app.Router(), ReadHeaderTimeout: 5s}`、`net.Listen("tcp", config.Addr)` 全部不变；`web.New` 5 参签名不变。
2. **独立子系统**：PXE 数据面是 `internal/pxe.Service` 自持的 **3 个独立 listener**（DHCP UDP / TFTP UDP / HTTP TCP）+ **独立 handler**（独立 `http.ServeMux`，不是 Gin），**不复用主 Router、不经过 `hostGuard`/`csrfGuard`/`methodGuard`/`structuredLog`**；数据面有独立的脱敏诊断日志（仅 `code`/`result`/`count`，不含请求体/路径/输入值）。
3. **双闸门 fail-closed**：见 §3.2。进程启动**恒不监听任何 PXE 端口**（AC-PXE-01）；仅当「env 总闸 = 允许」**且**「E-51 二次确认 POST」都满足，`Service.Enable()` 才创建 listener；任一启动失败 → 已开监听**全回滚**、`state` 回「已停用」（T-71）。
4. **只读白名单**：数据面只暴露 `manifest` 清单内引导资源（§3.5），绝不暴露资产库、凭据、管理 API、主 Web 路径；独立 mux 只注册白名单精确路径。
5. **端口与权限**：Windows **没有** Unix/Linux 的 1024 以下特权端口限制，普通进程即可绑定 UDP 67 / 69，**不需要管理员权限**；唯一硬约束是端口不被占用（VMnet1 的 VMware DHCP 若开启会占 67 冲突）与 Windows 防火墙 UDP 67/68/69 入站规则放行。默认**高位端口**（`6767`/`6969`/`8081`）用于隔离/测试场景；现网需 67/69 时按 §3.1 端口与冲突指引配置（A-PXE-02）。
6. **DHCP 默认 `off` / `proxy` 不分配 IP**：默认 `off`（仅 TFTP+HTTP）；`proxy` 只补 PXE 选项不分配地址、不与现网 DHCP 抢地址池；`standalone` 需额外高危二次确认 + 明确冲突警示（BR-PXE-16 / M4-R-04）。

### 3.2 配置项（名称 / 默认值 / 校验规则）

> 全部为 `internal/pxe` 专属配置，**与 `config.Config`（主 Web）分别存放、互不覆盖**（§2.3 铁律③）；命名前缀 `OOB_PXE_*` 与 M1 `OOB_*` 隔离；`config.Load` 不解析这些变量（由 `pxe.LoadPXEConfig()` 独立解析），保证主 Web 配置零改动。

| 配置项（env，运行时可由 E-54 覆盖，进程内瞬时） | 默认值 | 校验规则 | 违反 → |
|---|---|---|---|
| `OOB_PXE_OPTIN` | `""`（空=禁用） | **进程级总闸**：仅 `1` 表示「允许」Web 控制台出现启用入口且 E-51 可生效；其余值/未设一律禁用。未设时 E-51 返回 T-70 且控制台展示「需在启动参数显式开启」 | T-70 |
| `OOB_PXE_BIND` | `""`（空=不允许启用） | **必须显式单播 IP 字面量**（`net.ParseIP` 通过）；**拒绝** `0.0.0.0` / `::` / `*` / 空 / 域名 / `localhost`；拒绝等于主 Web 绑定 `127.0.0.1:8080` 组合；回环 `127.0.0.1` 允许但仅用于协议自测。任务书「拒绝通配或要求二次显式确认」——本文裁定**直接拒绝通配**（更严格，不给 `OOB_PXE_ALLOW_WILDCARD` 逃逸口） | T-85 |
| `OOB_PXE_DHCP_PORT` | `6767` | 1–65535 整数；未占用；Windows 无 1024 以下特权端口限制、绑定 67 不需要管理员权限；须确保 VMnet1 本地 DHCP 关闭（VMnetDHCP 服务 Running 不等于占用 UDP 67）；不得与另两个数据面端口/8080 冲突 | T-71 / T-85 |
| `OOB_PXE_TFTP_PORT` | `6969` | 同上（Windows 绑定 69 不需要管理员权限；TFTP 为单播 RRQ，保持绑定具体 IP） | T-71 / T-85 |
| `OOB_PXE_HTTP_PORT` | `8081` | 同上；**不得等于 8080** | T-71 / T-85 |
| `OOB_PXE_DHCP_MODE` | `off` | 枚举 `off` / `proxy` / `standalone`；`standalone` 需 E-51 追加高危二次确认 + 冲突警示 | T-85 |
| `OOB_PXE_ASSET_DIR` | `./pxe-assets`（相对 exe 目录或绝对） | 必须存在且为目录；非符号链接；仅此目录内清单文件可读 | T-76 / T-85 |
| `OOB_PXE_NEXT_SERVER` | 取 `OOB_PXE_BIND` | IP 字面量（禁域名）；下发 Option 66；一键装机 BASE_URL 亦取此值 | T-85 |
| `OOB_PXE_ISO_MAX_BYTES` | `34359738368`（32 GiB） | 正整数；上传改为流式落临时文件再导入（不再整文件读入内存），`iso_path` 按文件流式读取，均用 `io.LimitReader` 强制 | T-80 |
| `OOB_PXE_HMAC_KEY` | `""`（空=进程启动 `crypto/rand` 生成 32B，仅内存） | 若显式提供须为 `Base64(32B)`；**绝不复用 `OOB_MASTER_KEY`、绝不落库、绝不写日志**；`Shutdown` 清零。见 DEC-M4-05 | T-86（校验失败） |
| `OOB_PXE_TASK_TIMEOUT` | `15m` | `time.ParseDuration` 合法且 >0；无新引导事件超阈值 → T-84 | T-84 |

**V-PXE 校验映射**（PRD §5.4）：V-PXE-02（地址非空/合法/≠主 Web）→ T-85；V-PXE-03（端口范围/占用/权限）→ T-71；V-PXE-04（DHCP 模式枚举 + standalone 额外确认）→ T-85；V-PXE-15（Host+CSRF+仅 POST）→ T-11（由主 Router 守卫负责，数据面不套用）。

> **与 PRD A-PXE-03 的一致性**：opt-in 状态**默认不跨重启持久化**（进程内瞬时）。`OOB_PXE_OPTIN` 是「能否启用」的**静态总闸**（防止打包默认暴露），不是「自动启用」——即使设了总闸，仍必须 E-51 二次确认才真正监听。二者叠加满足「进程启动不自动开启任何 PXE 监听」。

### 3.3 双闸门状态机

```
进程启动：pxe.NewService(...) → state = 已停用(disabled)，零 listener
         （Shutdown 对 disabled 态是 no-op，幂等）
   │
   ├─ OOB_PXE_OPTIN != 1 ──► E-51 恒 T-70，控制台无启用入口（fail-closed）
   │
   └─ OOB_PXE_OPTIN == 1 ──► E-51 首次 POST(confirm!=1) → 200 + 暴露面二次确认片段
                              （展示将监听的地址/端口/DHCP 模式/影响范围，BR-PXE-15）
                              E-51 确认 POST(confirm=1) → Enable():
                                 ValidateConfig（T-85）→ 校验资源清单（缺 GPL → T-77 告警不阻断）
                                 → 依次启动 DHCP/TFTP/HTTP 三 listener
                                 任一失败 → 关闭已开监听（全回滚）→ state=已停用 → T-71
                                 全成功 → state=运行中 + OK-PXE-01
   │
   E-52 确认 → Disable()：关闭三 listener（幂等）→ state=已停用 + OK-PXE-02
   进程退出 → Shutdown(ctx)：同 Disable，带超时，幂等
```

### 3.4 隔离的落地证据（可静态/运行时核验）

- **静态**：`internal/pxe` 内**零** `import "oob-m1/internal/web"`、零 `config.Addr` 引用、零 `HostAllowlist` 引用；`main.go` 的 `net.Listen("tcp", config.Addr)` 唯一且不变。
- **运行时 AC-PXE-01**：进程启动后 `netstat` 仅 `127.0.0.1:8080`；未启用时 E-53/E-55/E-63 全 T-70（原 E-57 端点已删除）；E-51 启用后仅数据面独立端口出现，**8080 绑定与功能不变**。
- **数据面不反向调用 Web 写接口**（§2.3 铁律⑤）：`internal/pxe` 不持有 `*web.App`、不发内部 HTTP 到 `127.0.0.1:8080`。

### 3.5 数据面只读路径白名单（详见 `21_m4_api_contract.md` §6）

- HTTP 独立 mux **只**注册清单内相对路径（如 `/boot/undionly.kpxe`、`/boot/boot.ipxe`、`/menu/…`、`/answer/…`、`/kernel/<iso>/vmlinuz`、`/initrd/…`；`/script/` 前缀仍登记兼容旧清单项但不再由已删除的 E-57 生成），由 `manifest` 精确 `name` 查表得到安全句柄，**绝不 `os.Open(用户提供的路径)`**；`path.Clean` + 拒绝 `..`/绝对路径/符号链接/URL 编码穿越。菜单经 E-69 `PrepareInstall` 按 OS 从固定模板 `install_menu*.txt` 渲染。
- 未命中 → 404（T-75 口径，协议语义）；方法非 GET/HEAD → 405；**不产生 Web Toast**。
- DHCP 畸形报文静默丢弃（T-72 管理面诊断汇总口径）；TFTP 清单外/穿越 → ERROR 报文（T-73）；传输超时 → 终止会话（T-74）。

---

## 4. 【DEC-M4-03】GPL 资源外部化裁定（比方案更严格）

### 4.1 裁定

方案 §7.4 第 2 条要求把 iPXE 镜像、wimboot 经 `//go:embed` 内嵌为独立资源；§5 红线要求「独立资源分发、绝不静态链接」。本文**比方案更严格**裁定：

1. **不使用 `//go:embed` 把 GPLv2 二进制打进单文件 exe**：`//go:embed` 会把字节编译进主程序二进制，构成事实上的「与主程序同体分发」，GPLv2 合规争议大，且污染 `CGO_ENABLED=0` 单文件红线（结构性约束 (c)）。
2. **不在本仓库提交、不伪造任何占位二进制**（PRD 交付边界声明、N-PXE-12、AC-PXE-18）：`pxe-assets/boot/` 二进制目录加入 `.gitignore`；仓库里**没有任何** `undionly.kpxe`/`ipxe.efi`/`ipxe-arm64.efi`/`wimboot` 文件，也不放 0 字节占位。
3. 改为**外部资源目录 + 文本清单**：manifest 声明文件名/版本/arch/许可/来源/期望 sha256/kind，工具只做存在性与哈希校验。
4. `//go:embed` **仅用于自研纯文本**（`internal/pxe/templates/*.txt` 四份应答模板 + iPXE 脚本骨架，自有许可证）；`backend/internal/web/embed.go` 的 `//go:embed all:static all:templates` 保持不变（不新增二进制）。

### 4.1a 现役修订（2026-11-21）：由「用户自备」改为「随包旁置目录」

上述裁定的**红线三条不变**（不 `//go:embed` 进主程序、不静态链接、不伪造占位二进制），变更的只是**分发载体**：

1. 分发包在 exe 旁附带 `gpl-assets/` 目录（`undionly.kpxe` / `ipxe.efi` / `ipxe-arm64.efi` / `wimboot` + `GPL-COMPLIANCE.txt`），**不进入主程序二进制**。启动时 `SeedBundledGPLAssets` 把它们落盘到资产目录 `boot/`，并**用真实文件计算 SHA256 回填 `manifest.json`**（绝不写假绿）；已一致就位的文件不被旧版本覆盖。
2. 合规义务由随包 `GPL-COMPLIANCE.txt` 承担：许可证（GPLv2）、来源 URL、逐文件 SHA256、以及 GPLv2 §3 的源码获取途径（iPXE / wimboot 上游仓库与 tag）。本项目自身代码为 0BSD，与上述 GPLv2 组件相互独立、不混合编译。
3. **降级路径必须一直可用**：删除 `gpl-assets/` 后启动自动跳过随包登记，页面仍有官方下载地址与手动导入入口（E-67），功能不受影响。
4. 因此原文 §4.1 第 2 条「不在本仓库提交」收窄为「**不在 backend 源码 embed 路径、不写入产物仓库**」；`gpl-assets/` 是否纳入版本库由发布流程决定，与许可证结论无关。

### 4.2 目录结构与清单格式

```
pxe-assets/                      # 外部资源根（OOB_PXE_ASSET_DIR，默认 ./pxe-assets）
├── manifest.json                # 文本清单，仓库可提交（无二进制）
├── README.md                    # 客户补齐步骤（GPL 自备指引）
├── boot/                        # 用户自备 GPLv2 二进制 —— .gitignore，仓库不提交、不伪造
│   ├── undionly.kpxe            # BIOS x86
│   ├── ipxe.efi                 # UEFI x64
│   ├── ipxe-arm64.efi           # UEFI ARM64
│   └── wimboot                  # Windows 引导（GPLv2）
├── generated/                   # 工具生成产物（脚本/菜单/应答/签名），进程内 + 本地文件，可重建
│   ├── <task>.ipxe
│   ├── <task>.ipxe.cfg
│   ├── <task>.<ks|seed|autoinstall|xml>
│   └── <name>.sig               # HMAC-SHA256 签名（DEC-M4-05）
└── iso/                         # E-61 导入 ISO 的提取产物（vmlinuz/initrd），固定目录
    └── <sha256 前缀>/<白名单文件名>
```

`manifest.json` 项字段（对齐 PRD §5.3，纯数据非 DDL）：

```json
{
  "version": 1,
  "items": [
    { "name": "boot/undionly.kpxe", "arch": "bios-x86", "version": "官方发布版",
      "license": "GPLv2", "source": "https://ipxe.org/ (用户自备，工具不分发)",
      "expected_sha256": "<64 hex>", "kind": "gpl_binary", "present": false },
    { "name": "script/<task>.ipxe", "arch": "any", "license": "self",
      "expected_sha256": "<64 hex>", "kind": "script", "hmac_sha256": "<64 hex>" }
  ]
}
```

- `kind ∈ {gpl_binary, kernel, initrd, script, answer, menu}`；`arch ∈ {bios-x86, uefi-x64, uefi-arm64, any}`；GPLv2 项固定标注「独立资源、不静态链接」。
- `present` 由校验计算，**绝不伪造「已就位」**；`expected_sha256` 缺失/不符 → T-76；`kind=gpl_binary` 且缺失 → T-77。
- 清单本身是文本文件，不落库（零 schema 变更）；生成产物写入 `generated/`，进程内 ViewModel 引用之。

### 4.3 校验时机（A-PXE-07 三触发）

| 触发 | 动作 | 失败表现 |
|---|---|---|
| ① 服务启动时（E-51 启用前自检） | 逐项存在性 + SHA256；缺 GPL 资源 → **T-77 告警但不阻断启用**（避免因无法下载二进制导致服务完全不可用，A-PXE-07） | T-76（清单项非法）/ T-77（告警） |
| ② 每次资源读取/分发前（TFTP RRQ / HTTP GET） | `VerifyArtifact(name)`：SHA256 与 manifest 一致 + 脚本/应答 HMAC 一致；不符 → **拒绝分发** | 协议层 404 / TFTP ERROR；管理面 T-86 口径（分发前完整性校验失败） |
| ③ 手动 E-56 | 全量计算 SHA256 与 manifest 比对，逐项标注「校验通过/校验失败」 | T-76 / T-77 / OK-PXE-03（全通过） |

固定提示（T-77，零插值）：`必需的引导资源未就位（iPXE 镜像 / wimboot），请按资源清单自行准备；本工具不内嵌、不伪造该二进制`。

### 4.4 客户环境补齐步骤（写进 `pxe-assets/README.md`，M6/M7 承接分发）

1. 用户从 iPXE 官方 / wimboot 发布页**自行下载** GPLv2 二进制（工具不分发、不下载）。
2. 放入 `pxe-assets/boot/`，文件名与 `manifest.json` 的 `name` 一致。
3. 按 manifest 的 `expected_sha256` 核对本地文件摘要。
4. Web 控制台 E-56 校验完整性 → 全部通过（OK-PXE-03）。
5. 按 §3.2 配置 `OOB_PXE_*` → E-51 二次确认启用。
6. 回滚说明：回滚到 M3 版本即「无 iPXE 功能但资产/CSV/探活/IPMI/Redfish 完好」，**用户自备资源不删**（只清 `generated/` 产物）；回滚后清单校验如实报「缺失」（T-77），不伪造就位。

---

## 5. 【DEC-M4-04】联动 M2/M3 SetBootPXE 裁定（零侵入扩展）

> **问题**：现有 `ipmi.Client`（6 方法）/`redfish.Client`（11 方法）接口**没有**设置「下次 PXE 启动」的方法；`web.New` 是 5 参且 `web_test.go` 用 `New(svc, runner, stubIPMI{}, stubRedfish{}, "v1.0.0-test")` 依赖该签名；`ipmi.Client`/`redfish.Client` 由 `fakeClient` 实现。任务书要求：扩展能力但**不破坏 fakeClient、web 测试、web.New 签名**。

### 5.1 五条零侵入原则

1. **不改 `web.New` 5 参签名**：新增能力用**可选 setter** `func (a *App) SetPXE(ops pxeOps)` 在 `startup()` 里 `web.New(...)` 返回后装配；`web_test.go` 不调用该 setter → `a.pxe == nil` → E-50~ 走 T-70 兜底，**零破坏、零 nil panic**。
2. **不改 `ipmi.Client` / `redfish.Client` 接口定义**：直接给接口加方法会强制所有 `fakeClient` 补方法（破坏）。改用**独立能力接口 + 类型断言**。
3. **不改 `fakeClient` 原文件、不改 `redfishOps`/`ipmiOps` 窄接口**：新能力走独立接口，老 fake 即使不实现，类型断言失败 → 返回「能力未就绪」→ T-82 兜底（不 panic、不编造既有能力，A-PXE-04）。
4. **web 层经 `pxeOps` 窄接口调用**：M4 全部 17 个 Web 端点只依赖 `pxeOps`（在 `web` 包定义），不直接依赖 `*pxe.Service` 具体类型，便于 stub 注入（与 `ipmiOps`/`redfishOps` 同形态）。
5. **M4 零凭据解密**：Dispatcher 只调用 `ipmi.Service.SetBootPxeOnce(id)` / `redfish.Service.SetBootPxeOnce(id)`，凭据在那些包内部的 `openConn(id)` 现形并 `clear`；`internal/pxe` 绝不 `import internal/cred`、绝不调用 `Decrypt`/`CredentialOf`（MTC-10 / M4-R-06 / AC-PXE-09「M4 代码中零 `Decrypt`/`CredentialOf` 调用点」）。

### 5.2 确切 Go 函数签名（分层）

**第 1 层：底层独立能力接口（各自包内新增文件，不改 `Client` 接口）**

```go
// internal/ipmi/bootflag.go（新增）
// BootDevSetter 是独立于 Client 的能力接口；realClient 与（可选）fakeClient 实现之。
// 标准做法：Chassis "Set System Boot Options"(NetFn 0x00, Cmd 0x08) 的
// Boot Flags Parameter #5：boot device selector = force PXE，且 persistent=0（once，不改持久启动顺序）。
// 兼容做法：等价于 `ipmitool chassis bootdev pxe options=efiboot` 或 raw
// `0x00 0x08 0x05 0x80 0x04 0x00 0x00 0x00`（以 IPMI 2.0 spec Boot Flags 为准，后端按厂商固件校验）。
type BootDevSetter interface {
    SetBootDevPxeOnce() error
}

// internal/redfish/bootoverride.go（新增）
// BootOverrideSetter 独立于 Client。标准做法：
// PATCH {SystemPath} body {"Boot":{"BootSourceOverrideEnabled":"Once",
//      "BootSourceOverrideTarget":"Pxe","BootSourceOverrideMode":"UEFI"|"Legacy"}}
// 厂商 Profile 的路径/字段差异（Dell iDRAC / HPE iLO / 华为 iBMC …）留 M5（DEC-M3-06 Profile 钩子），
// M4 仅用 DefaultProfile() 的 DMTF 标准 System(id) 路径，差异 → T-82 兜底。
type BootOverrideSetter interface {
    SetBootPxeOnce(systemPath string) error
}
```

**第 2 层：Service 新方法（各自 `service.go` 追加，复用 `openConn` 凭据内部化）**

```go
// internal/ipmi/service.go 追加（不改既有方法）
// BootResult 为脱敏结果：Status(ok|fail) / Detail(T-xx 或固定文案)，绝不含口令/密文/username。
type BootResult struct { Status string; Detail string }
func (s *Service) SetBootPxeOnce(id int64) (BootResult, error) {
    c, err := s.openConn(id)        // 复用既有：协议校验 + CredentialOf + Decrypt + clear；明文仅此处现形
    if err != nil { return BootResult{}, err }   // *IPMIError → web 归一 T-82
    defer c.Close()
    setter, ok := c.(BootDevSetter) // 类型断言：老 fakeClient 未实现 → 能力未就绪
    if !ok { return BootResult{}, NewIPMIError(CodeUnsupported /* 归一 T-82 */) }
    if err := setter.SetBootDevPxeOnce(); err != nil { return BootResult{}, err }
    return BootResult{Status: "ok"}, nil
}

// internal/redfish/service.go 追加（同形态）
func (s *Service) SetBootPxeOnce(id int64) (BootResult, error) {
    c, err := s.openConn(id)        // 复用既有 Basic Auth 构造 + clear
    if err != nil { return BootResult{}, err }   // *RedfishError → web 归一 T-82
    defer c.Close()
    setter, ok := c.(BootOverrideSetter)
    if !ok { return BootResult{}, NewErr(CodeUnsupported /* 归一 T-82 */) }
    if err := setter.SetBootPxeOnce(s.profile.System("")); err != nil { return BootResult{}, err }
    return BootResult{Status: "ok"}, nil
}
```

> `fakeClient` 若需覆盖联动成功/失败：在**新增文件** `bootflag_fake_test.go` / `bootoverride_fake_test.go` 里追加这两个方法（返回可控场景），**原 `client.go` 零改动**；生产 `realClient` 在 `bootflag_real.go` / `bootoverride_real.go` 实现。类型断言保证老 fake 不实现也不崩。

**第 3 层：Dispatcher（`internal/pxe`，零凭据）**

```go
// internal/pxe/bootlink.go（新增）
type BootPort interface { // 仅依赖窄方法，便于 web/pxe 测试注入 fake
    SetBootPxeOnce(id int64) (BootResult, error)
}
type BootDispatcher struct {
    ipmi    interface{ SetBootPxeOnce(id int64) (ipmi.BootResult, error) }
    redfish interface{ SetBootPxeOnce(id int64) (redfish.BootResult, error) }
}
func NewBootDispatcher(i *ipmi.Service, r *redfish.Service) *BootDispatcher
// 按 protocol 分流；其它协议 → T-82；未启用/能力未就绪/凭据缺失/BMC 失败 → 归一 T-82（脱敏，不回显 BMC 原文）
func (d *BootDispatcher) SetBootPxeOnce(assetID int64, protocol string) (BootResult, error)
```

**第 4 层：`pxeOps` 窄接口（web 包）+ 可选装配（不改 `web.New`）**

```go
// internal/web/router.go 追加（App 新增字段 pxe pxeOps；New 签名不变）
type pxeOps interface {
    Console() (pxe.ConsoleView, error)
    Enable(cfg pxe.PXEConfig, confirm string) (pxe.ServiceStatus, error)
    Disable(confirm string) (pxe.ServiceStatus, error)
    Status() (pxe.ServiceStatus, error)
    Config() (pxe.PXEConfig, error)
    SaveConfig(cfg pxe.PXEConfig) error
    Resources() ([]pxe.ResourceEntry, error)
    Verify() (pxe.VerifyResult, error)
    Templates() ([]pxe.TemplateEntry, error)
    RenderTemplate(name string, vars map[string]string) (pxe.RenderResult, error)
    ImportISO(src pxe.ISOInput) (pxe.ImportResult, error)
    ISOList() ([]pxe.ISOEntry, error)
    SetBootPxeOnce(assetID int64, protocol string) (pxe.BootResult, error) // E-63，内部走 BootDispatcher
    PrepareInstall(in pxe.InstallInput) (pxe.InstallPlan, error) // E-69 一键装机唯一编排入口（取代已删除的 GenerateScript/PreviewScript）
    Tasks() ([]pxe.TaskView, error)
    TaskStatus(id string) (pxe.TaskView, error)
    CancelTask(id string) error
    // 老式 GenerateScript(v ScriptVars)/PreviewScript(v ScriptVars) 已彻底删除：
    // 菜单改由 PrepareInstall 按 OS 从固定模板 install_menu*.txt 渲染（E-69）。
}
func (a *App) SetPXE(ops pxeOps) { a.pxe = ops } // 可选装配；不调用 → a.pxe==nil → E-50~ 走 T-70

// main.go startup() 追加（web.New 5 参不变）：
//   pxeSvc := pxe.NewService(db, svc, ipmiSvc, redfishSvc, pxeCfg)
//   app.SetPXE(pxeSvc)
//   b.pxe = pxeSvc   // 挂 defer 清理链，见 §8.3
```

### 5.3 错误码映射（联动 E-63）

| 底层来源 | IPMI/Redfish 内部码 | Web 归一 | 说明 |
|---|---|---|---|
| 资产不存在（web 前置 `a.svc.Get`） | — | T-12 | 复用 M1，D-05 200+Toast |
| 协议非 IPMI/Redfish、`has_credential` 未设置 | CodeNotIPMI / CodeNotRedfish / CodeNoCred | **T-82** | M4 不读取凭据内容，仅用 `AssetView` 派生布尔判空 |
| 通道不可用 / 能力未就绪（类型断言失败）/ 凭据缺失 / BMC 失败 / 不支持 | CodeConnect / CodeUnsupported / CodeAuth / CodeTimeout / CodeParse | **T-82** | 脱敏，不回显 BMC 原文、不插值资产名 |
| 服务未 opt-in | — | **T-70** | E-63 下发前置校验（PRD §3.5 假设），避免下发后无服务可引导 |
| 成功 | Status=ok | **OK-PXE-07 / OK-PXE-08** | 创建装机任务（阶段「已下发 PXE 启动」） |

> **A-PXE-04 裁决（需主理人确认）**：M3 的 N-RF-02 把「启动项设置」列为 M5+，M2/M3 已交付范围**不含**此能力。本文裁定采用「**最小能力扩展变更单**」：在 `internal/ipmi`/`internal/redfish` 各追加 1 个独立能力接口 + 1 个 Service 方法 + 1 个 realClient 实现文件（复用 `openConn` 凭据内部化），**不改既有接口/fakeClient/web 测试/web.New**。**能力未就绪时以 T-82 明示「未就绪」，绝不编造既有能力**。若主理人选择「不改 M2/M3 包、E-63 本阶段只做占位」，则 `BootDispatcher` 恒返回 T-82，端点与契约不变（降级路径已内建）。厂商 Profile 差异留 M5。

---

## 6. 【DEC-M4-05】防篡改与 Secure Boot 裁定

### 6.1 防篡改（HMAC-SHA256 + SHA256）

- **生成（现役口径）**：E-60 应答文件渲染产物以 `mac = HMAC-SHA256(key, canonicalBytes)` 签名，签名以独立文件 `<name>.sig`（`generated/`）或 manifest 项 `hmac_sha256` 字段记录（**不落库**）；产物同时记 `sha256`。**一键装机 `PrepareInstall` 产物（boot/menu/answer/kernel/initrd 链）只登记真实 SHA256、不写 HMAC**。原 E-57 脚本/菜单生成链路已删除，不再产生签名产物。四份模板与菜单骨架内的口令/密钥/产品密钥/域凭据**一律占位符**（BR-PXE-08/09）。
- **generated/ 自研产物 HMAC 豁免（DEC-M4-05 现役修正）**：`generated/` 前缀且 `Source=="generated"` 的自研产物（E-60 应答/渲染链）**豁免进程内 HMAC 校验**（HMAC 密钥 `crypto/rand` 进程内随机、重启必失配，`manifest.go isRestartSafeGenerated` 判定），但 **SHA256 强制校验不豁免**；外部 GPL 引导镜像 / kernel / initrd / ISO 的 HMAC **一律不放宽**。E-56 校验失败回传 `#pxe-resources` 片段并按 `FailedItems` 渲染逐项明细。
- **读取/分发前校验**：`VerifyArtifact(name)` 用 `crypto/subtle` 的 `hmac.Equal` 常量时间比对签名 + `sha256` 比对清单；不符 → **阻止分发**（T-86 口径，协议层 404/ERROR），绝不「带病分发」。
- **密钥来源与生命周期（安全核心）**：
  1. `internal/pxe` **绝不 `import internal/cred`**、绝不复用 `cred.MasterKey` 明文或派生值；
  2. **默认**：进程启动时 `crypto/rand.Read(32)` 生成一次，仅存 `Service` 内存字段 `[]byte`，**不落库、不写文件、不进日志、不进响应**，进程退出即失效（签名仅进程内有效，重启后旧产物需重新生成——以「不持久化密钥」换取「零密钥泄露面」，取舍明确）；
  3. **可选**：`OOB_PXE_HMAC_KEY` env 提供 `Base64(32B)` 支持跨重启校验，但须显式设置、须与 `OOB_MASTER_KEY` 不同值、绝不落库；
  4. `Shutdown` 时 `for i := range key { key[i] = 0 }` 清零。
- **资源清单**：`manifest.json` 每项 `expected_sha256` 用 `crypto/sha256`，启动时/分发前/手动三校验（§4.3）。

### 6.2 Secure Boot 两条路径（仅配置开关 + 操作文档，真实签名工具链遗留）

| 路径 | `PXEConfig.SecureBootMode` 枚举 | 文档说明（写进交付文档，对齐 PRD §11.5） | 代价 |
|---|---|---|---|
| ① 关闭 SB 引导 | `disable_sb` | 目标固件临时关闭 Secure Boot，使未签名官方 `ipxe.efi`/`ipxe-arm64.efi` 可引导；装机完成后恢复开启 | 需带外/现场改固件，期间 SB 保护关闭；适用实验室/内网可控环境 |
| ② 签名镜像 | `signed_shim` | 客户用**自有签名密钥**对 iPXE 二进制签名，并把 shim/MOK/证书登记进固件信任链（db） | 需客户自建签名与信任链管理（本工具不做）；适用生产/合规不允许关 SB |

- **M4 不提供真实签名工具链**（N-PXE-03），仅为上述两路径提供配置枚举 + 文档开关；文档须注明「**SB 开启 + 未签名 iPXE 镜像 → 引导失败，非本工具缺陷**」。
- `secure_boot_mode` 是**配置字段**（本地/进程内），非数据库列，零 schema 变更。

---

## 7. 【DEC-M4-06】ISO 导入边界裁定

### 7.1 实现范围

纯 stdlib 解析 **ISO9660**：
1. 跳过 16 个系统区扇区，读 **PVD**（sector 16，type=1，标识符 `CD001`），取 `Logical Block Size`（通常 2048）、`Volume Space Size`、`Path Table` LBA、`Root Directory Record`。
2. 走**路径表或根目录记录**递归（有界深度，如 ≤8，防环/DOS），按文件名定位 `vmlinuz*` / `initrd*`。
3. 用目录记录里的 `Extent LBA` + `Data Length` 构造 `io.NewSectionReader(iso, offset, length)` 读取，写入 `generated/`/`iso/`，记录 `sha256` 并纳入 manifest。

### 7.2 防目录穿越与资源耗尽（BR-PXE-10 / M4-R-10）

| 控制 | 规则 |
|---|---|
| 文件名白名单 | 仅 `^(?i)(vmlinuz[^/\\]*\|initrd[^/\\]*)$`；**绝不**把 ISO 内的目录路径拼进输出文件系统路径；正则拒绝 `/`、`\`、`..`、绝对路径 |
| 固定输出目录 | 产物一律写 `pxe-assets/iso/<sha256 前缀>/<白名单文件名>`，路径由工具生成，不接受用户/ISO 提供的路径片段 |
| 大小上限 | `OOB_PXE_ISO_MAX_BYTES`（默认 32 GiB）；上传经 `io.LimitReader` 流式落临时文件再导入（不再整文件读入内存），`iso_path` 按文件流式读取；**本地 `iso_path` 由管理员指定、流式、不受此体积上限拒绝**；仅 Web 上传受上限保护；单产物大小上限独立校验 |
| 非符号链接 | 目标用 `os.Lstat` 校验，符号链接拒绝 |
| 原子落盘 | 写临时文件 → 校验 SHA256 → `os.Rename` 原子落；**失败不落半成品**（`os.Remove` 临时 + 不写 manifest） |
| 失败码 | 非 ISO9660 / 损坏 / 超限 / 路径非法 → **T-80**；未找到内核 / 不支持布局 / WIM → **T-81**（明确「WIM 提取不做」） |

### 7.3 明确 Out of Scope

- **Windows WIM / WinPE 提取不做**（N-PXE-02）：Windows 路径在 M4 只生成 `unattend` 模板 + `wimboot` 引导脚本骨架；ISO 导入只提取 Linux `vmlinuz`/`initrd`，未找到给 T-81。理由：WIM 解析（LZMS/XPRESS 压缩、多映像、XML）复杂度高，纯 stdlib 实现成本与攻击面不可控，留二期/M6。
- 不捆绑任何真实 OS 安装介质 / 版权介质（N-PXE-14）；单测用**合成的最小 ISO9660**（含 PVD + 目录记录 + 模拟内核文件），不含任何真实版权介质（PRD §11.2 第 5 类）。

---

## 8. 包结构、文件清单与关键函数签名

### 8.1 `internal/pxe` 文件清单（每个 `.go` 的职责）

| 文件 | 职责 | 关键函数/类型签名（摘要） |
|---|---|---|
| `config.go` | `PXEConfig` 结构、`OOB_PXE_*` 解析、默认值、V-PXE-02/03/04 校验 | `type PXEConfig struct{ OptIn bool; Bind string; DHCPPort,TFTPPort,HTTPPort int; DHCPMode string; AssetDir,NextServer string; ISOMaxBytes int64; HMACKey []byte; TaskTimeout time.Duration; SecureBootMode string }`；`func DefaultConfig() PXEConfig`；`func LoadPXEConfig() (PXEConfig, error)`；`func (c PXEConfig) Validate() error`（→ T-85/T-71） |
| `service.go` | `Service` 结构、生命周期、状态机、并发编排、优雅关闭、可测性注入缝 | `type Service struct{ mu sync.RWMutex; state State; cfg PXEConfig; listeners [3]io.Closer; wg sync.WaitGroup; tasks map[string]*Task; hmacKey []byte; assets *asset.Service; ipmi *ipmi.Service; redfish *redfish.Service; manifest *Manifest; diag *Diag }`；`func NewService(db *sql.DB, assets *asset.Service, i *ipmi.Service, r *redfish.Service, cfg PXEConfig) *Service`；`func (s *Service) Enable(cfg PXEConfig, confirm string) (ServiceStatus, error)`；`func (s *Service) Disable(confirm string) (ServiceStatus, error)`；`func (s *Service) Status() ServiceStatus`；`func (s *Service) Start() error`；`func (s *Service) Stop() error`；`func (s *Service) Shutdown(ctx context.Context) error`；`func (s *Service) SetListenerForTest(fn func(kind string) (net.PacketConn, error))`；`func (s *Service) pxeOps()` 适配 |
| `dhcp.go` | DHCP/BOOTP 报文编解码、Option TLV、三模式响应构造、畸形丢弃 | `func ParseDHCP(b []byte) (*DHCPMessage, error)`；`func BuildProxyReply(req *DHCPMessage, cfg PXEConfig) ([]byte, error)`；`func EncodeOptions(opts ...Option) []byte`；`const magicCookie = 0x63825363`；`func (s *Service) serveDHCP(ctx context.Context, pc net.PacketConn) error` |
| `tftp.go` | RFC1350 RRQ/ACK/DATA/ERROR 状态机、512B 块、重传/超时、清单校验 | `func (s *Service) serveTFTP(ctx context.Context, pc net.PacketConn) error`；`func (s *Service) handleRRQ(addr net.Addr, name string, mode string) (<-chan []byte, error)`；`const tftpBlockSize = 512`；`func (s *Service) resolveArtifact(name string) (io.ReadCloser, string, error)`（清单精确匹配 + 摘要校验） |
| `httpserver.go` | 独立 `http.Server` + `http.ServeMux`，只读白名单、MIME、大小上限、404/405 | `func (s *Service) newResourceMux() *http.ServeMux`；`func (s *Service) serveHTTP(ctx context.Context, ln net.Listener) error`；`func (s *Service) assetHandler(w http.ResponseWriter, r *http.Request)`；`func mimeFor(name string) string` |
| `manifest.go` | 清单结构、加载、存在性 + SHA256 校验、GPL 标注、present 计算 | `type Manifest struct{ Version int; Items []ManifestItem }`；`type ManifestItem struct{ Name, Arch, Version, License, Source, ExpectedSHA256, Kind, HMACSHA256 string; Present bool }`；`func LoadManifest(dir string) (*Manifest, error)`；`func (m *Manifest) VerifyAll(dir string) (VerifyResult, error)`；`func (m *Manifest) VerifyArtifact(dir, name string) error` |
| `integrity.go` | HMAC-SHA256 生成/校验、SHA256 摘要、密钥生命周期 | `func (s *Service) initHMACKey() error`（rand/env）；`func (s *Service) sign(b []byte) []byte`；`func (s *Service) verify(b, mac []byte) bool`（`hmac.Equal`）；`func sha256File(path string) (string, error)`；`func (s *Service) wipeHMACKey()` |
| `script.go` | **渲染共享基础**（老式生成链路已删除，仅保留共用函数） | **已删除**：`ScriptVars` / `ValidateScriptVars` / `GenerateScript` / `PreviewScript` / `buildScript`（原 E-57/E-58 生成脚本链路）。**保留**：`ipxeSafe(s string) bool`（iPXE 字符白名单）、`escapeIPXE(s string) string`、`baseTemplateVars(...)`、`substitute(...)`、`assertNoPlaceholder(b []byte) error`、`shortHash(...)`、`writeGenerated(...)`、`validIPv4(...)`——供 E-60 应答渲染与 `install.go` 一键装机共用；渲染后仍校验「无未替换占位符」（否则 T-79/T-78 兼容码），不落半成品 |
| `templates.go` | 四份自研纯文本应答模板（`//go:embed templates/*.txt`）、变量渲染 | `//go:embed templates/*.txt`；`func ListTemplates() []TemplateEntry`；`func RenderTemplate(name string, vars map[string]string) (RenderResult, error)`（→ T-79）；模板内口令/密钥恒占位符 |
| `iso9660.go` | ISO9660 PVD/路径表/目录记录解析、内核提取、白名单/大小/原子落盘 | `func ParseISO9660(r io.ReaderAt, size int64) (*ISOVolume, error)`；`func (v *ISOVolume) ExtractKernel(outDir string, max int64) ([]Artifact, error)`；`func safeArtifactName(name string) (string, bool)`；`func atomicWrite(path string, r io.Reader, max int64) (string, error)` |
| `task.go` | 装机任务进程内状态机、阶段推进、idle 超时 | `type Stage string`（8 阶段 + 旁路）；`type Task struct{ ID, AssetID, Protocol, Stage string; CreatedAt, UpdatedAt time.Time }`；`func (s *Service) createTask(assetID int64, protocol string) Task`；`func (s *Service) Observe(taskID string, ev BootEvent)`；`func (s *Service) TaskStatus(id string) (TaskView, error)`（→ T-83/T-84）；`func (s *Service) CancelTask(id string) error` |
| `bootlink.go` | DEC-M4-04 Dispatcher：按 protocol 分流到 ipmi/redfish `SetBootPxeOnce`，零凭据 | `type BootDispatcher struct{ ipmi *ipmi.Service; redfish *redfish.Service }`；`func NewBootDispatcher(i *ipmi.Service, r *redfish.Service) *BootDispatcher`；`func (d *BootDispatcher) SetBootPxeOnce(assetID int64, protocol string) (BootResult, error)` |
| `errors.go` | T-70~T-86 常量、`PXEError`、`NewErr`/`AsCode`（同 M2/M3 范式） | `const (CodeDisabled="T-70"; CodeStartFail="T-71"; …; CodeDistIntegrity="T-86"; CodeGeneric="T-22")`；`type PXEError struct{ Code string }`；`func NewErr(code string) error`；`func AsCode(err error) string` |
| `viewmodel.go` | 结果模型（供 `pxeOps` 与 web 渲染，无任何凭据字段） | `ConsoleView` / `ServiceStatus` / `ResourceEntry` / `VerifyResult` / `TemplateEntry` / `RenderResult` / `ISOInput` / `ImportResult` / `ISOEntry` / `BootResult` / `InstallInput`（含 `TargetOS`/`ISOSha12`） / `InstallPlan` / `TaskView` / `BootEvent`。**`ScriptResult`/`ScriptVars` 已随老式生成链路删除** |
| `fake.go`（或 `_test.go` 配套的 `export_test.go`） | `SetListenerForTest` / fake manifest / fake dispatcher 注入缝（PRD §11.2） | `func (s *Service) SetBootDispatcherForTest(d BootPort)`；`func NewFakeManifest(dir string) *Manifest` |
| `templates/*.txt` | 四份应答模板纯文本（kickstart/preseed/autoinstall/unattend）+ iPXE 脚本骨架 | 仅自研纯文本，自有许可证；**绝不在此放 GPL 二进制** |

> `*_test.go`（`dhcp_test.go` / `tftp_test.go` / `httpserver_test.go` / `script_test.go` / `templates_test.go` / `iso9660_test.go` / `manifest_test.go` / `integrity_test.go` / `bootlink_test.go` / `service_test.go`）由 #42 QA 承接；模板黄金快照（golden file）放 `testdata/`。

### 8.2 Service 生命周期、并发模型与超时

**状态机**（PRD §4.5）：`已停用(默认)` → `启用中` → `运行中` → `停用中` → `已停用`；旁路 `启动失败`。进程启动恒 `已停用`，`Enable` 用 `mu` + CAS 保证幂等（EX-PXE-25 重复点击不双启动）。

**并发模型**：
- `Enable` 成功后启动 **3 个协议 goroutine**（`serveDHCP` / `serveTFTP` / `serveHTTP`），全部纳入 `s.wg`；每个 goroutine 持有自己的 `net.PacketConn`/`net.Listener`，由 `ctx.Done()` + `SetDeadline`/`Close()` 双路退出。
- DHCP 单 goroutine 顺序读循环（proxyDHCP 无状态、直接构造 reply，避免泛洪放大；单报文 ≤2048B）；畸形报文静默丢弃 + `diag` 脱敏计数（`E-PXE-DHCP-MALFORMED`）。
- TFTP 主 goroutine 收 RRQ，为**每个会话**起独立 goroutine + 独立临时 TID socket（RFC1350），`wg` 跟踪；块重传上限 `maxRetransmit=5`、每块 `SetDeadline(1s)`；会话数上限（如 32）防耗尽。
- HTTP 用 `http.Server{Handler: mux, ReadHeaderTimeout: 5s, ReadTimeout: 15s, WriteTimeout: 30s, MaxHeaderBytes: 1<<20}`，独立 `Serve(ln)`。
- 所有共享态（`state`/`cfg`/`tasks`/`diag`/`listeners`）用 `s.mu sync.RWMutex` 保护；`tasks` 为进程内 `map[string]*Task`（零 schema 变更）。
- `Enable` 三监听**任一失败全回滚**（关闭已开的、`wg.Wait()`、state 回 `已停用`、T-71）。

**超时清单**：DHCP/TFTP 单报文 `SetDeadline`；HTTP 各级 timeout；TFTP 重传耗尽 → 终止会话（T-74）；任务 idle `OOB_PXE_TASK_TIMEOUT`（默认 15m）无新引导事件 → T-84；`Shutdown(ctx)` 全局有界（如 5s context）。

### 8.3 优雅关闭如何挂到 `main.go` 的 `defer` 清理链（不改主 Web 监听）

现状 `main.go`：
```go
type bundle struct { db *sql.DB; app *web.App; ipmi *ipmi.Service; redfish *redfish.Service }
defer func() {
    if b != nil { b.ipmi.CloseAll(); _ = b.db.Close() }
}()
ln, _ := net.Listen("tcp", config.Addr)   // 唯一主 Web 监听，冻结不变
srv := &http.Server{ Handler: b.app.Router(), ReadHeaderTimeout: 5*time.Second }
```

**M4 装配（架构裁定，后端照做）**：
1. `bundle` 增加字段 `pxe *pxe.Service`；`startup()` 里在 `web.New(svc, runner, ipmiSvc, redfishSvc, Version)` **之后**追加：
   ```go
   pxeCfg, _ := pxe.LoadPXEConfig()                    // 默认 OptIn=false、零监听
   pxeSvc := pxe.NewService(db, svc, ipmiSvc, redfishSvc, pxeCfg) // 构造期不启监听（fail-closed）
   app.SetPXE(pxeSvc)                                  // 可选装配，web.New 5 参不变
   return &bundle{db: db, app: app, ipmi: ipmiSvc, redfish: redfishSvc, pxe: pxeSvc}, "", nil
   ```
2. `defer` 清理链**顺序**（关键）：
   ```go
   defer func() {
       if b != nil {
           if b.pxe != nil { _ = b.pxe.Shutdown(context.WithTimeout(...)) } // ① 先停数据面三监听（幂等，disabled 态 no-op）
           b.ipmi.CloseAll()                                                 // ② 关 SOL 会话
           _ = b.db.Close()                                                   // ③ 最后关 DB
       }
   }()
   ```
   `Shutdown` 必须**幂等**（重复调用安全）、**带超时**、**在 db 关闭前**（任务/清单读取依赖 `store.Get`）；对未启用态是 no-op，保证 `cfg.CheckOnly` 的 `-check` 分支自检也不触发任何 PXE 监听。
3. **绝不**：在 `startup()` 里调用 `pxeSvc.Start()`/创建 listener；不改 `net.Listen("tcp", config.Addr)`；不改 `web.New` 参数；不改 `srv.Handler`。PXE 监听只可能由 E-51 opt-in 在 `Service.Enable()` 内创建（§3.3）。

---

## 9. 端点段、错误码段与前端契约（详见 `21_m4_api_contract.md`）

### 9.1 编号分配表（裁定）

| 段 | 范围 | 裁定 | 理由 |
|---|---|---|---|
| 端点 | **E-50~E-66**（17 个），预留 E-67~E-69，后续 E-70 起 | 全盘采纳 PRD §7.1 | 与 PM 已定稿编号、QA 的 TC/AC、前端片段命名逐项对齐；改动只会制造不一致 |
| 错误码 | **T-70~T-86**（17 条），预留 T-87~T-89，后续 T-90 起 | **裁定采用 T-70~T-86**，而非任务书下限建议的 `T-70~T-79` | 任务书写「T-70~T-79（或你认为更合适的段）」；PRD §7.2 已按 17 条失败路径（含 T-80 ISO、T-81 内核、T-82 联动、T-83/84 任务、T-85 配置、T-86 分发完整性）落到 T-70~T-86，AC-PXE-14 明确「T-70~T-86 全部 200+Toast」。若压缩到 T-79 会丢弃 7 条已对齐文案、破坏 PM/QA/前端契约。故取上界 T-86，预留 T-87~T-89 |
| 成功文案 | OK-PXE-01~10 | 采纳 PRD §7.3 | 与 M3 `OK-RF-*` 同机制，`web/texts.go` 的 `Texts` map 承载，零插值 |
| 复用 M1 | T-11（CSRF/Host/方法）、T-12（资产不存在）、T-22（通用脱敏）、T-41（重复提交）、T-51/T-61（凭据口径→归一 T-82） | 沿用 | M2/M3 已验证 |

### 9.2 D-05 铁律与两面失败语义

- **Web 管理面（E-50~E-66）**：业务/操作失败一律 **200 + 固定文案 Toast**（`HX-Retarget: #toast-stack` + `HX-Reswap: beforeend`）或带错误片段；绝不 4xx。仅 CSRF(403)/Host(400)/方法(405)/系统(500) 用 4xx/5xx。
- **PXE 数据面**：畸形 DHCP 静默丢弃、TFTP ERROR、HTTP 404 属**协议规范语义**，不产生 Web Toast、不套用 D-05 / CSRF / Host 白名单（PRD §2.3 澄清）。T-72~T-75 仅作**管理面诊断汇总**口径，不对协议对端回 Toast。

### 9.3 片段统一 `HX-Reswap: outerHTML`（延续 M1 BUG-02 / M3）

- M3 `handler_redfish.go` 的 `redfishFragment()` 已用 `a.retarget(c, target, "outerHTML")`（因片段根 id 与目标区域同名，`innerHTML` 会嵌套重复 id；`#redfish-vmedia` 带 htmx 轮询，用 `innerHTML` 会叠双层轮询节点）。**M4 全部业务片段沿用此范式**：
  - 结果区片段（`#pxe-service`/`#pxe-config`/`#pxe-resources`/`#pxe-script`/`#pxe-templates`/`#pxe-iso`/`#pxe-tasks`）→ `HX-Retarget: <对应 id>` + `HX-Reswap: outerHTML`；
  - 二次确认（E-51/E-52/E-63）→ `HX-Retarget: #dialog-slot` + `HX-Reswap: outerHTML`，确认后成功响应附 OOB 清空对话框；
  - Toast → `HX-Retarget: #toast-stack` + `HX-Reswap: beforeend`（追加型，唯一例外）；
  - 失败 Toast 零插值、不回显 IP/端口/文件名/路径/资产名。

### 9.4 前端真源 / 镜像同步 / 无自有 `setInterval`

- 真源 `project/frontend/{static,templates}`；镜像 `project/backend/internal/web/{static,templates}` 由 `scripts/sync_static.sh` 生成（**GENERATED，禁止手改**）。M4 新增片段放真源：`pxe_console.html`、`pxe_service.html`、`pxe_config.html`、`pxe_resources.html`、`pxe_script.html`、`pxe_templates.html`、`pxe_iso.html`、`pxe_tasks.html`、`pxe_confirm.html`；`web.NewRenderer()` 的 `fs.Glob(FS,"templates/*.html")` + `ParseFS` 自动收集，无需改 `render.go`。
- 禁 CDN 外链、禁内联 `<script>`（`check_no_cdn.sh`）、禁自有 `setInterval`（`sync_static.sh` 的 `grep -RIn 'setInterval'` 门禁）。**任务进度刷新用 htmx 原生 `hx-trigger="every 5s"`**（M3 E-38 范式），配合 §9.3 的 `outerHTML` 防叠加。
- 4 固定挂载点（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）在 `#main` 之外；片段唯一根 + 稳定 id。
- 自研纯文本应答模板放 `internal/pxe/templates/*.txt`，用 **pxe 包内独立 `//go:embed`**（不进 `sync_static.sh` 镜像、不是 Web 片段）；**GPL 二进制绝不 embed**。

### 9.5 `isWritePath` 扩展（守卫落点，关键实现细节）

现有 `middleware.go` 的 `isWritePath` 开头有 `if !strings.HasPrefix(p, "/assets/") { return false }`，会**提前早退**导致 `/pxe/...` 永远判不到写路径，GET 不会 405（违反 AC-PXE-13 / EX-PXE-24）。**M4 必须调整前置条件并新增分支**（后端照做）：

```go
func isWritePath(p string) bool {
    if writeExactPaths[p] { return true }
    // M4：/pxe 控制台（E-50 GET，末尾无斜杠）放行；其余 /pxe/ 子树一律仅 POST
    if p == "/pxe" { return false }
    if strings.HasPrefix(p, "/pxe/") { return true }                       // E-51~E-62、E-64~E-66
    if !strings.HasPrefix(p, "/assets/") { return false }                  // 前置早退下移
    if strings.Contains(p, "/pxe/") { return true }                         // E-63 /assets/:id/pxe/boot-once
    if strings.Contains(p, "/ipmi/") && !strings.HasSuffix(p, "/ipmi/sol/stream") { return true }
    if strings.Contains(p, "/redfish/") { return true }
    for _, s := range writeSuffixes { if strings.HasSuffix(p, s) { return true } }
    return false
}
```
CSRF 守卫（`csrfGuard`）按方法判定，对所有非 GET/HEAD/OPTIONS 自动校验，**无需改动**即覆盖 E-51~E-66。Host 守卫不变。数据面独立 handler 不经过以上任何守卫。

---

## 10. 验证命令清单与「无 QEMU 如何证明协议正确性」

> 沿用 M1~M3 冻结基线：构建唯一入口 `scripts/build.sh`（10 步门禁链），开发/调试/安全/数据库任务必须输出验证命令；**本沙箱无法实跑的命令明确标注「未实际验证」**。

### 10.1 验证命令清单（供 #42/#43/#45 执行）

```bash
# ① 前端真源→镜像同步 + 4 个合规脚本（build.sh 内已串联，亦可单项复现）
bash scripts/sync_static.sh
bash scripts/check_ddl_sync.sh        # 零 schema 变更：DDL 真源与嵌入副本逐字一致
bash scripts/check_no_cdn.sh          # 禁 CDN / 禁内联 script
bash scripts/check_licenses.sh        # 依赖固定 + 许可证白名单（无 GPL 静态链接）

# ② Go 依赖指纹 + 静态检查 + 全量单测（零新增依赖证据）
cd backend
go mod verify
go vet ./...
go test ./... -count=1

# ③ 单文件静态构建 + 依赖清单核验
CGO_ENABLED=0 GOTOOLCHAIN=local go build -o oob-m1.exe ./cmd/oob-m1
go version -m oob-m1.exe              # 断言：无 pin/tftp / pixiecore / Boots / gofish；4 原依赖不变，仅 klauspost/compress zstd 例外

# ④ 运行时 -check（fail-closed 自检，不监听任何端口，含主 Web 与 PXE）
OOB_MASTER_KEY=<Base64(32B 随机值)> ./oob-m1.exe -check

# ⑤ AC-PXE-01：进程启动后零 PXE 端口监听（隔离证据）
#    不设 OOB_PXE_OPTIN 启动 → netstat 断言仅 127.0.0.1:8080；
#    未启用时 E-53/E-55/E-63 全 T-70（原 E-57 已删除）；E-51 启用后 8080 绑定不变
python scripts/runtime_selftest.py    # M1 运行时冒烟，扩展 M4 Web 面断言

# ⑥ 协议级自测（本阶段执行，PRD §11.2 五类 + 配套）
go test ./internal/pxe/... -run 'TestDHCP|TestTFTP|TestHTTPResource|TestScriptGolden|TestISO9660|TestManifest|TestIntegrity|TestBootLink|TestServiceLifecycle' -count=1 -v

# ⑦ web 层 E-50~E-66 集成测试（D-05 / CSRF 双通道 / Host / 方法 / 片段根 id / 脱敏 / 零插值）
go test ./internal/web/... -run 'TestPXE' -count=1 -v

# ⑧ 静态合规扫描（零 GPL 二进制 / 零凭据解密调用点 / go.mod 仅 klauspost/compress 例外）
grep -RIn 'go:embed' backend/internal/pxe                       # 期望：仅 templates/*.txt
grep -RInE 'Decrypt|CredentialOf|password_enc' backend/internal/pxe   # 期望：0 命中（M4 零凭据解密）
git diff -- backend/go.mod backend/go.sum                      # 期望：仅 klauspost/compress 例外行
find pxe-assets -type f -exec sha256sum {} \;                  # 与 manifest.json 逐项比对（E-56 语义）

# ⑨ 唯一构建入口（全链，最终放行依据）
bash scripts/build.sh
```

### 10.2 门禁产物（严格模式）

- `scripts/build.sh` 全绿 + `go version -m` 依赖指纹 + `check_licenses.sh` 许可证白名单 + `find`/`git status` 零 GPL 二进制证据 + `grep` 零凭据解密调用点证据 + AC-PXE-01~26 逐项勾选表 + security-engineer §13 复核签字。

### 10.3 无 QEMU 时如何证明协议正确性（如实 reconcile，措辞零越界）

> **本沙箱无 QEMU/KVM、无真实 PXE 固件、网络受限无法下载 GPL 二进制**。方案 §7.4「QEMU 端到端装 Ubuntu 20.04 + CentOS 7，无真机 100% 可验证」在本环境无法执行。以下说明「以协议级自测证明服务端逻辑正确性」的可证范围与不可证边界：

**可证（本阶段执行，覆盖服务端逻辑）**：
| 手段 | 证明对象 | 断言 |
|---|---|---|
| 合成 DHCP 字节流编解码 | Option 53/60/66/67/93、magic cookie、proxy 不含 `yiaddr`/lease、`off` 不响应 | 逐字节 golden；畸形/截断报文静默丢弃不 panic |
| TFTP 状态机往返（内存/高位端口） | RRQ→ACK→DATA→末块 <512B→ERROR、块号递增、重传耗尽 | 清单外/`..`/绝对路径请求**零读取**；T-73/T-74 |
| `httptest` 资源服务 | 清单内 200 + 正确 MIME/Content-Length；清单外/`..`/编码穿越 404 | 无目录逃逸；T-75 |
| 固定菜单模板（install_menu*）+ 四应答模板黄金快照 + 一键装机链 | 5 种 OS × 合法/非法变量逐字节比对；`TargetOS`/`ISOSha12` 精确取介质不串扰 | 无未替换占位符、无真实口令/密钥、无注入片段；T-79（T-78 兼容码保留、无端点触发） |
| 合成最小 ISO9660（无真实版权介质） | PVD/路径表/目录记录解析、`vmlinuz`/`initrd` 提取 | 产物记 SHA256 入清单；异常样本 T-80/T-81 不落半成品 |
| manifest + 防篡改 | 全通过/缺文件/哈希不符/缺 GPL/分发前篡改 | OK-PXE-03 / T-76 / T-77 / T-86；仓库无伪造二进制 |
| web 层集成测试 | E-50~E-66 的 D-05 / CSRF / Host / 方法 / 根 id / 脱敏 / 零插值 | AC-PXE-13~21 |

**不可证 / 遗留（明确登记，本阶段未完成、未实跑）**：真实 PXE 固件引导握手、iPXE 拉镜像与脚本、OS 无人值守安装全链路 → **M4-R-08 / AC-PXE-25**，留客户环境（同 M3 `18_m3_delivery_report.md` R-08 口径）。客户环境执行步骤见 PRD §11.3（自备 GPL 资源 + ISO → E-51 opt-in → E-63 下发 → QEMU PXE 启动 → E-64/E-65 观察引导阶段）。**任何交付物不得把此步骤表述为「已完成/已验证」**。

---

## 11. 异常处理 / 日志监控 / 缓存 / 第三方（横切）

| 横切 | 裁定 |
|---|---|
| 异常 | Web 面：`PXEError{Code}` → `AsCode` → `web/texts.go` 固定文案 Toast（200，D-05）；系统级 → 500 + C-19 脱敏页 + `HX-Trigger` `showToast(T-22)`（复用 `recovery`）；数据面 → 协议语义（静默丢弃 / ERROR / 404），不转 Web Toast |
| 日志 | Web 面沿用 `structuredLog`（仅 method/path/status/result/duration_ms，不含 query）；数据面独立 `Diag` 脱敏计数，内部码 `E-PXE-*`（如 `E-PXE-DHCP-MALFORMED` / `E-PXE-DIST-INTEGRITY` / `E-PXE-BOOT-*` / `E-PXE-ISO-*`），**不含**明文口令/密文/密钥/BMC 响应原文/ISO 完整路径/用户输入值；操作日志仅时间戳+动作枚举+DHCP 模式+结果+耗时+脱敏错误码（PRD §10.4） |
| 监控 | 无独立监控系统；服务状态/监听/DHCP 模式经 E-53 可见；任务阶段经 E-64/E-65 可见；诊断计数经数据面日志 `result=fail` 可观测（M5 若上审计表另议） |
| 缓存 | Web 面所有响应 `Cache-Control: no-store`（M1 冻结）；数据面资源响应同样 `no-store`（防固件缓存过期脚本），不设 ETag；生成产物以 sha256 版本化，不作浏览器缓存 |
| 第三方 | **零新增第三方服务/库**；iPXE/wimboot 二进制由用户自备（① 不下载、② 不 embed、③ 不伪造）；联动 M2/M3 走既有 `ipmi.Service`/`redfish.Service`（其 BMC 出向是既有能力，M4 不新增出向面）；现网 DHCP next-server/bootfile 配置由客户网络管理员操作，工具只出配置指引 |

---

## 12. 安全控制点清单（供 #44 复核）

1. **DEC-M4-02 隔离**：主 Web 零改动 / 独立 listener+handler / 双闸门 opt-in / 拒绝通配绑定 / 默认 `disabled` 不持久化 / 三监听失败全回滚 / Shutdown 幂等。
2. **数据面只读**：清单精确匹配、路径穿越拒绝、大小上限、`io.LimitReader`、方法仅 GET/HEAD、绝不暴露资产库/凭据/管理 API。
3. **GPL 合规**：零 embed、零提交、零伪造占位二进制；`go version -m` 与仓库扫描双证据。
4. **凭据边界（MTC-10 / M4-R-06）**：`internal/pxe` 零 `Decrypt`/`CredentialOf` 调用点；E-63 只传 `asset_id`+`protocol`+动作意图；凭据仅在 `internal/ipmi`/`internal/redfish` 的 `openConn` 现形并 `clear`。
5. **注入 / 路径穿越（M4-R-09）**：变量白名单 + 转义 + 占位符检测（BR-PXE-08）；固定菜单模板与应答模板口令恒占位符；T-79（T-78 兼容码保留、不再触发）。
6. **ISO 导入面（M4-R-10）**：大小上限 + 文件名白名单 + 固定输出目录 + 非符号链接 + 原子落盘 + 失败不落半成品 + 合成镜像测试。
7. **防篡改（M4-R-12）**：HMAC 密钥不复用主密钥、不落库、不写日志、退出清零；分发前校验不符 → 阻止分发（T-86）。
8. **DHCP 冲突（M4-R-04）**：默认 `off`、`proxy` 不分配 IP、`standalone` 额外高危二次确认 + 冲突警示。
9. **文案脱敏**：T-70~T-86 / OK-PXE-* 零插值；BMC 原文/ISO 路径/用户输入绝不进 Toast/日志/响应。
10. **无认证边界**：M1 冻结无登录/RBAC；数据面无 CSRF/Host 概念，靠「独立监听 + 只读白名单 + 默认关闭」做访问控制，须在交付文档显著提示「仅限可信内网、启用前评估暴露面」。

---

## 13. 最高风险识别与建议（提请主理人 / security-engineer）

> **最高风险 = DEC-M4-02 / M4-R-01「对外监听面扩大」**：M4 是本项目**首次**从「本机 Web 操作者 → 工具 → BMC 的管理面出向连接」扩展到「外部 PXE 客户端 → 工具的**数据面入向监听**」。这与 M1 冻结的「仅 `127.0.0.1:8080`、无认证、Host 精确白名单」存在根本张力。一旦隔离失效（误复用主 Router、误绑通配地址、opt-in 被绕过、三监听部分失败残留半开监听）或误启用，将在**无鉴权**的工具上向内网暴露服务；叠加 `standalone` DHCP 还会与现网 DHCP 冲突导致网络故障（M4-R-04）。次高风险：M4-R-02 GPL 合规、M4-R-06 凭据边界、M4-R-09 脚本注入/路径穿越。

| 优先级 | 风险 | 建议（强制） |
|---|---|---|
| **P0** | 监听隔离失效 / 误暴露（M4-R-01） | 双闸门（env 总闸 + E-51 二次确认）；拒绝 `0.0.0.0`/通配；默认 `disabled` 不跨重启持久化；独立 listener/handler 不复用主 Router；三监听失败全回滚；`Shutdown` 幂等；AC-PXE-01/11/12 静态+运行时双证据；security-engineer 逐项复核 |
| **P0** | DHCP 与现网冲突（M4-R-04） | 默认 `off`；`proxy` 只补选项不分配 IP；`standalone` 额外高危二次确认 + 明确冲突警示；给现网 DHCP Option 66/67 配置指引 |
| **P1** | GPL 合规（M4-R-02） | 零 embed / 零提交 / 零伪造；manifest sha256；`check_licenses.sh` + 仓库扫描；缺资源 fail-closed 固定 T-77 |
| **P1** | 凭据使用面扩大（M4-R-06） | `internal/pxe` 零 `Decrypt`/`CredentialOf`；Dispatcher 只调 Service 新方法；AC-PXE-09 静态扫描 |
| **P1** | 注入 / 路径穿越（M4-R-09） | 变量白名单+转义+占位符检测；数据面清单精确匹配；T-73/T-75/T-79（T-78 兼容码保留） |
| **P2** | ISO 导入面 / 防篡改绕过（M4-R-10/12） | 大小/路径/符号链接/原子落盘；分发前 HMAC+SHA256 校验 |
| **遗留** | QEMU 端到端未实跑（M4-R-08）、WIM 提取、Secure Boot 签名工具链、厂商 Profile、批量编排 | 如实登记「本阶段未完成/未实跑」，交付措辞零越界；留客户环境 / M5 / M6 |

> **严格模式提示**：本文命中 HARD_GATES 多项（新增对外网络监听面、文件上传、GPL 合规、服务启停与回滚、脱敏、静态编译发布）。**提请主理人让 security-engineer 按 PRD §风险表复核清单（M4-R-01/02/04/06/09/10/15）强制复核，并对 A-PXE-04（M2/M3 能力缺口变更单）作最终拍板**；涉及对外监听、文件上传、合规的设计必须人工复核后方可放行。

---

## 14. 待确认项（架构已给默认裁决，不阻塞开发）

| 编号 | 问题 | 架构裁决（默认可执行，主理人可推翻需走变更单） |
|---|---|---|
| A-PXE-01 | 两面隔离具体方案 | 本文 DEC-M4-02 / §3 定稿 |
| A-PXE-02 | DHCP 默认形态 / 现网指引 | 默认 `off`；`proxy` 不分配 IP；`standalone` 额外确认；现网 Option 66/67 指引写文档；高位默认端口 6767/6969/8081 |
| A-PXE-03 | opt-in 形态与持久化 | env 总闸 + E-51 二次确认；默认不跨重启持久化（进程内瞬时） |
| **A-PXE-04** | **M2/M3 一次性 PXE 启动覆盖能力缺口** | **需主理人拍板**：本文裁定「最小能力扩展变更单」（§5，独立能力接口 + Service 方法，零侵入）；能力未就绪 → T-82 明示、不编造既有能力；若主理人选择「不改 M2/M3 包」，则 E-63 恒 T-82 占位，端点与契约不变（降级路径已内建） |
| A-PXE-07 | 防篡改触发时机 / 缺 GPL 是否阻断启用 | 三触发（启动时/分发前/手动）；缺 GPL 资源**不阻断启用，仅 T-77 告警** |
| A-PXE-10 | 端点/错误码/文案最终编号 | E-50~E-66 / T-70~T-86 / OK-PXE-01~10（§9.1），预留 E-67~69 / T-87~89 |
| A-PXE-12 | 任务超时阈值 | 默认 15m（`OOB_PXE_TASK_TIMEOUT`），无新引导事件 → T-84 |
| A-PXE-05 | 零 schema 变更 | 维持：全部进程内瞬时 / 本地文件；任何新增表/列走需求变更单 + §0.2.9 数据库变更专用门禁 |

---

## 15. 下游承接

| 角色 | 依据 | 交付 |
|---|---|---|
| #39 后端（backend-engineer） | §2~§8、`21_m4_api_contract.md` | `internal/pxe` 全部 `.go`、`internal/ipmi`/`redfish` 最小能力扩展、`middleware.go isWritePath` 扩展、`main.go` bundle/defer 装配、`texts.go` T-70~T-86/OK-PXE-* |
| #40 前端（frontend-engineer） | §9.3/§9.4、PRD §4 | `frontend/templates/pxe_*.html` 真源片段、`hx-trigger="every 5s"` 轮询、二次确认弹窗、禁自有 `setInterval` |
| #41 Web 装配（team-lead） | §5.2/§8.3、`21_m4_api_contract.md` §5 | E-50~E-66 handler、`pxeOps` + `SetPXE` 可选装配、`outerHTML` |
| #42 测试（qa-engineer） | §10、PRD AC/TC | 协议级自测、黄金快照、合成 ISO9660、web 层集成测试 |
| #44 安全（security-engineer） | §12/§13 | 复核清单签字、静态扫描证据 |
| #43/#45 门禁与交付 | §10.2、PRD §11 | `build.sh` 全绿、QEMU 遗留如实登记、交付措辞零越界 |

> **本文件只产出架构决策与契约，未修改任何代码；所有验证命令本阶段未实际执行，标注「未实际验证」，由 #42/#43/#45 执行并回填结果。**
