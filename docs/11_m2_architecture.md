# M2 IPMI 模块 · 技术架构（11_m2_architecture）· v1.0 定稿

> 阶段：M2（IPMI 模块）　|　依赖基线：M1（03_m1_architecture.md / 05_m1_api_contract.md）
> 风格与 03 对齐；本文件只产出架构决策，不改任何代码；不执行 `go get`。

## 0. 依据、输入与边界声明

### 0.1 依据文档（必须遵循，不推翻、不再反问）

| 文档 | 用途 |
|---|---|
| `docs/00_source_plan.md` §7.2 | M2 原始目标（电源/传感器/SOL、REST+Web、ipmi_sim 验证 85%） |
| `docs/03_m1_architecture.md` | DEC-01~05、§9 认证边界、§10 接口规范、§12 依赖许可证、§13 严格模式门禁、§15 字段约束 |
| `docs/05_m1_api_contract.md` | E-01~E-19 端点表、D-05 铁律、CSRF 双通道、脱敏红线、片段约定、T-xx 错误码总表 |
| `backend/cmd/oob-m1/main.go` | 启动装配顺序：key→db→cred 自检→web.New；M2 在 `startup` 内加 ipmi 装配 |
| `backend/internal/asset/service.go` | `Service.Get(id)→AssetView`（**不含 password_enc**）、`cipher` 注入 |
| `backend/internal/cred/cipher.go` | `Encrypt`/`Decrypt`/`VerifyEnvelope` 公共 API；`Decrypt` 返回 `[]byte`，调用方负责 clear |
| `backend/internal/web/router.go` | 中间件顺序、路由注册、`renderOr500`/`retarget`/成功 OOB 模式、`base()`/`tableData` |
| `backend/internal/probe/probe.go` | `Runner` 模式（并发上限/超时/失败隔离/无定时器）—— M2 的 ipmi 服务照此镜像装配进 `web.App` 与 `main.go` |
| `backend/internal/store/*.go` | `Get`/`GetPasswordEnc`/`ProbeTargets` 投影白名单；新增 `CredentialOf(id)` 的内部封装位置 |

### 0.2 冻结基线遵循声明（取自 M1，M2 不推翻）

1. 仅监听 `127.0.0.1:8080`，无登录/RBAC/认证，无远程访问开关；Host 头白名单精确匹配；CSRF 双通道（头优先 + 表单 `csrf_token` 兜底），写操作全 POST，进程级单 token 仅内存不轮换。
2. 凭据只写不可读：`password_enc` 密文入库，`AssetView` 绝不出现 `password_enc`；解密仅 `internal/cred` 内部；明文口令仅请求内存。
3. **D-05 铁律**：业务校验/操作失败一律 `200 + 带错误片段（HX-Retarget + HX-Reswap）`，绝不返回 4xx；只有 CSRF/Host/方法/系统错误才用 4xx/5xx，并挂 `HX-Retarget` + 前端 `htmx:responseError` 双路径。
4. 单文件静态编译：`CGO_ENABLED=0`、`GOTOOLCHAIN=local`、`go 1.22.5`；依赖仅 MIT/BSD/Apache/0BSD；**禁止 GPL 静态链接**；`go.mod` 固定版本，禁止 `go get -u`/`@latest`。
5. 前端唯一真源 `project/frontend/`，镜像目录 `project/backend/internal/web/{static,templates}` 由 `scripts/sync_static.sh` 生成（GENERATED，禁止手改）；禁止 CDN 外链、禁止内联 script、禁止 `setInterval` 自动触发、片段唯一根+稳定 id、4 个固定挂载点（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）在 `#main` 之外。
6. 统一安全响应头（X-Content-Type-Options / Cache-Control:no-store / X-Frame-Options / CSP 等）；脱敏红线：`password`/`password_enc`/`username 值`/主密钥/KEK/age passphrase/CSRF token/请求体/堆栈 绝不出现在响应/日志/CSV/health/错误。
7. 构建唯一入口 `scripts/build.sh`（sync_static→check_ddl_sync→check_no_cdn→check_licenses→go mod verify→go vet→go test -count=1→CGO_ENABLED=0 build→go version -m 复核）。

### 0.3 本文不包含

- 不写代码、不修改 `go.mod`/`go.sum`、不执行 `go get`。
- 不在本文引入登录/RBAC/审计表（M5 职责），仅预留扩展点。
- `metal-stack/goipmi` 的**最终版本号**由后端在可连通环境下按 §4.2 流程钉死，本文给出推荐区间与硬核实门槛。

---

## 1. 结论速览（M2 拍板决策 DEC-M2-01~07）

| # | 问题 | 拍板结论（一句话） |
|---|---|---|
| **DEC-M2-01** | IPMI 客户端选型 | **首选 `metal-stack/goipmi`（纯 Go RMCP 客户端，Apache-2.0）作为主实现**；内嵌 `ipmitool` 二进制仅作为「可选 CLI 兜底」在文档记录（含 Windows 二进制获取/提取约束），**不作为 M2 验收必达项** |
| **DEC-M2-02** | SOL 串口控制台通道 | **用 SSE（Server-Sent Events）做 BMC→浏览器输出流 + `POST /sol/input` 接收按键，零新增依赖**（`net/http` 原生即可，无需 websocket 库）；SSE 是 GET 仍须过 Host 白名单，按键 POST 须过 CSRF 双通道；会话在内存维护，不限 sqlite |
| **DEC-M2-03** | 凭据使用边界（安全核心） | 新增 `internal/ipmi` 包，连接解析：给定资产 id → `store.CredentialOf(id)` 返回 `(username, passwordEnc, found)`（**仅在 ipmi 包内部使用，绝不进入 AssetView/web**）→ `cipher.Decrypt(passwordEnc)` 得 `[]byte`（用后立即 clear）→ 构造 goipmi 客户端（`host=bmc_ip`、`port` 取资产 port 或默认 623、`user`、`pass`）；明文口令仅在连接作用域内存在、连上后即 clear；日志只记 `asset_id + bmc_ip`，绝不记 `username`/口令/密文 |
| **DEC-M2-04** | 数据库变更 | **零 schema 变更**：M2 不新增任何表/列/索引，不 bump `user_version`（审计表留给 M5）；IPMI 操作结果均为瞬时、不落库 |
| **DEC-M2-05** | 端点组织 | 新建端点集中在 `/assets/:id/ipmi` 子树下（E-20~E-27），避免与 M1 的 E-01~E-19 路径冲突；复用现有中间件（Host/CSRF/方法守卫）与 D-05/CSRF 双通道；高危电源动作（off/cycle/reset/断电）须二次确认（复用 `confirm_dialog` 模式） |
| **DEC-M2-06** | 严格模式 | M2 保持严格模式开启；M2 不引入登录/RBAC，但**显著扩大了凭据使用面与新增至 BMC 的网络出向**，故强制让 security-engineer 复核凭据使用路径（§9） |
| **DEC-M2-07** | 验证策略 | 定义可注入的「假/loopback RMCP transport」（`io.ReadWriteCloser`，在内存模拟 RMCP 握手与命令应答），使电源/传感器解析可在无真机、无 ipmi_sim 下做单测（覆盖 85%）；另给出 ipmi_sim（OpenIPMI）集成验证步骤文档化（补剩余部分） |

| 项 | 结论 |
|---|---|
| 是否阻塞下一步 | **否**；#7（后端）/#8（前端）/#9（QA）/#10（安全门禁）可并行开工 |
| 最大风险 | **M2-R-01 凭据出向泄密面扩大**（明文口令离开本机赴 BMC）、**M2-R-02 无鉴权回环 + 新增 BMC 出向被本机恶意进程借道**（详见 §9） |
| 严格模式 | 已启用；6 项门禁产物见 §9；涉及凭据/网络出向/口令脱敏的设计按最高等级设计，security-engineer 复核 |

---

### 2.0 主理人实施裁定（离线环境：改用自包含纯 Go 客户端，不依赖 goipmi）

设计阶段以 `metal-stack/goipmi` 为主实现假设，但**实施期实测冻结环境无法解析该依赖**：`goproxy.cn` 虽可达（HTTP 200），但对该模块回退到 `direct` 走 `git ls-remote github.com`，被沙箱禁止交互式认证而失败（exit 128）；`lwch/goipmi` 同样不可获取，且历史上亦无法核验其 `go` 指令 ≤ 1.22.5 / SOL API 形态，构成实质阻塞。

主理人裁定：**M2 不引入任何外部 IPMI 库，改为在 `internal/ipmi` 内实现最小自包含纯 Go IPMI 2.0 RMCP+ 客户端**，仅依赖标准库 + 已有的 `golang.org/x/crypto`（AES-CBC / HMAC-SHA1 / SHA1，已是 M1 直接依赖）。此举：
- 零新增模块依赖 → 离线可构建，规避网络/版本/许可证不确定性；
- 与 M1 单文件 / `CGO_ENABLED=0` / 禁 GPL 静态链接 红线完全一致（且更干净）；
- 与 DEC-M2-07 的「可注入 transport + fakeClient」验证策略天然契合：真实 RMCP+ 帧级实现经 loopback transport 做加解密/握手往返单测，解析/归一化与处理器逻辑经 `fakeClient` 单测，无真机下即可覆盖 85%。

**对外行为、端点（E-20~E-27）、SOL（SSE+POST）、凭据内部使用边界（DEC-M2-03）、零 schema 变更（DEC-M2-04）、严格模式门禁（§9）全部不变**；仅 IPMI 客户端的具体实现来源由「外部库」改为「自包含代码」。原 §2.1~§2.4 的 goipmi 选型论证与回退预案作为历史记录保留，但**实际落地以本条裁定为准**。

## 2. 【DEC-M2-01】IPMI 客户端选型论证 + 版本核查 + 回退

### 2.1 两种候选与取舍理由

| 候选 | 形态 | 优点 | 缺点 | 结论 |
|---|---|---|---|---|
| **`metal-stack/goipmi`（首选）** | 纯 Go RMCP 客户端（Apache-2.0） | 纯 Go、`CGO_ENABLED=0` 下可直接静态链接；跨平台（M6 要 linux/arm64/loong64/mips64le/riscv64）；**结构化输出**天然规避跨厂商文本解析脆弱性；许可证在 MIT/BSD/Apache 红线内 | 需确认冻结工具链（go 1.22.5）下可拉取兼容版本；RMCP 实现需自测覆盖 | **M2 主实现** |
| `ipmitool`（内嵌二进制，BSD-3） | 外部 CLI，子进程调用 + 解析文本输出 | 业界事实标准、厂商兼容面广 | Windows 版 `ipmitool.exe` 难稳定获取/构建；内嵌+落盘提取违背「无临时文件含凭据/单文件」哲学；文本解析跨厂商脆弱；引入子进程与 shell 风险 | **降级兜底（可选，非 M2 必达）**，见 §2.4 |

**核心论据**：单文件 `CGO_ENABLED=0` + 跨平台（M6）下，Windows 版 `ipmitool.exe` 难以稳定获取/构建，内嵌+落盘提取又违背「无临时文件含凭据/单文件」哲学，且文本解析跨厂商脆弱；`goipmi` 纯 Go、Apache-2.0 可静态链接、跨平台、结构化输出，与 M1 的「纯 Go、零 CGO、跨架构」基线完全一致。

### 2.2 只读版本核查结果（本沙箱实测）

> 任务要求：`source .tools/goenv.sh && go list -m -versions metal-stack/goipmi`，并检查其 `go.mod` 是否声明 `go>=1.23+`；**不得 `go get`、不得改 `go.mod`/`go.sum`**。

**核查结论（诚实记录）**：本编写环境（沙箱）**无法连通 GitHub / 模块代理上游**，故未能在此程序化确认 `metal-stack/goipmi` 的可用版本与其 `go.mod` 的 `go` 指令。已尝试的全部只读通道均被网络阻断：

| 通道 | 命令 / URL | 结果 |
|---|---|---|
| `go list -m -versions`（完整路径） | `go list -m -versions github.com/metal-stack/goipmi` | 退出 1，代理回退直连 GitHub 报 `could not read Username`（git 被阻） |
| goproxy.cn | `…/github.com/metal-stack/goipmi/@v/list` | `not found: … git ls-remote … exit status 128`（上游 GitHub 不可达） |
| goproxy.io / proxy.golang.org | 同上 | 直连 GitHub 失败 / 502 |
| jsDelivr CDN / raw.githubusercontent / GitHub API | `…/go.mod`、`/tags` | `not found` / 连接超时 / 404 |

**替代核实（WebSearch，只读）**：goipmi 生态（含 `metal-stack/goipmi`、`siderolabs/goipmi`、`lwch/goipmi`、`elbandi/goipmi` 等）**普遍为 Apache-2.0、纯 Go 的 RMCP/IPMI 实现**，满足许可证与静态链接红线。其中 **`github.com/lwch/goipmi` 还内置 `Simulator`（`NewSimulator`/`NewConnection`/`Send`/`SetHandler`）**——与 §2.3 的 loopback 测试策略高度契合，可作为 goipmi 不可用时的**同生态备选**（仍 Apache-2.0、纯 Go）。

**由此得出的工程结论**：

- goipmi 生态为 Apache-2.0 + 纯 Go，与 M1 许可证红线、`CGO_ENABLED=0` 基线**无冲突**；
- `metal-stack/goipmi` 的**版本号与 `go` 指令必须且只能由后端在可连通环境下按 §2.3 流程硬核实后钉死**，本架构文档不臆测版本；
- 已实测事实（网络受限）不构成对选型的否决，但构成**实施前置门禁**（见 §2.3）。

### 2.3 后端实施前置门禁（在可连通环境硬核实，交 #7 执行并回填）

```
# ① 列出版本（冻结工具链下，GOPROXY 须含 goproxy.cn 并 fallback direct）
source .tools/goenv.sh
go list -m -versions github.com/metal-stack/goipmi

# ② 选定一个版本后，确认其 go.mod 的 go 指令 ≤ 1.22.5（只读，不改 go.mod/go.sum）
#    方式 A：go mod download 仅拉取 .mod 到缓存（不写 go.mod），随后读取缓存内 go.mod 的 `go` 行
go mod download -x github.com/metal-stack/goipmi@vX.Y.Z 2>&1 | tail -3
#    方式 B（纯外读，绝不触碰项目）：经代理取 .mod 文本
curl -sS "https://goproxy.cn/github.com/metal-stack/goipmi/@v/vX.Y.Z.mod"

# ③ 硬门槛（任一不满足即触发 §2.4 回退）
#    - go.mod `go` 指令 ≤ 1.22.5（否则触发工具链升级，违反 GOTOOLCHAIN=local）
#    - LICENSE 首行为 Apache-2.0（BSD/MIT 亦可，须在 THIRD_PARTY_NOTICES 登记）
#    - 纯 Go（无 #cgo / 无 C 依赖），CGO_ENABLED=0 可编

# ④ 钉死版本并复核（不 @latest、不 -u）
go get github.com/metal-stack/goipmi@vX.Y.Z
go mod verify && go vet ./... && go test ./... && CGO_ENABLED=0 go build ./...
go version -m oob-m1.exe | grep -E 'metal-stack/goipmi|CGO_ENABLED'
scripts/check_licenses.sh   # 确认无 GPL 静态链接
```

**推荐版本区间（实施期按 ② 核实后收敛）**：选取 `go` 指令 ≤ 1.22.5 的**最新稳定 tag**；若最新 tag 的 `go` 指令 > 1.22.5，则向下取最近一个满足 ≤ 1.22.5 的 tag。goipmi 系长期低 churn、stdlib 主导的库，历史发布 `go` 指令多落在 1.17–1.21 区间，预计满足；但**未经 §2.3 实测确认前，一律按「未确认」处理**。

### 2.4 回退预案（若 goipmi 不可用 / 全部版本 `go>=1.23`）

| 顺序 | 情形 | 回退动作 | 红线 |
|---|---|---|---|
| 1 | `metal-stack/goipmi` 在代理/离线缓存不可拉取 | 试 `siderolabs/goipmi` / `lwch/goipmi`（同生态 Apache-2.0 纯 Go），同样走 §2.3 门禁 | 仍须纯 Go、Apache/MIT/BSD、go 指令 ≤ 1.22.5 |
| 2 | 上述均不可用 | 启用 **ipmitool CLI 兜底**：把 `ipmitool`（BSD-3）作为独立资源随发布包分发（**不静态链接**），后端以 `exec.Command` 调用并解析文本；文本解析做厂商容错归一化 | 不内嵌进二进制、不在运行期把口令写临时文件/命令行（用 `-I lanplus` + 环境变量/ stdin 喂口令，或确认 ipmitool 不回显）；Windows 二进制须随发布包提供并校验哈希 |
| 3 | ipmitool 二进制也无法获取 | 上报主理人作为阻塞项，M2 电源/传感器/SOL **降级为「仅显示连接入口 + 明确不支持」**，不强行自研 RMCP | 禁止手写未复核的密码学/协议实现上线 |

> 回退方案仍满足 DEC-05/§12.5「永不引入 CGO / 禁止 GPL 静态链接」；ipmitool 作为 **GPL-free 的 BSD-3 独立资源**分发，符合 M1 红线（GPL 组件才须独立分发，BSD-3 同理以资源方式随包更稳妥）。

---

## 3. 【DEC-M2-02】SOL 通道设计（SSE + POST 输入，零新增依赖）

### 3.1 为什么 SSE 而不是 WebSocket

- **零新增依赖**：`net/http` 原生支持 `text/event-stream` 响应流与 `EventSource` 前端消费，无需引入任何 websocket 库（避免新增依赖破坏 DEC-05 依赖红线）。
- **单向为主、按键回传为辅**：BMC→浏览器是单向推送（SSE 天然契合）；浏览器→BMC 的按键量小且离散，用 `POST /sol/input` 即可，无需全双工。
- **与 CSP 兼容**：CSP `connect-src 'self'` 允许同源 `EventSource`；SSE 是 GET，天然受 Host 白名单保护（见 §3.4 安全论证）。

### 3.2 会话生命周期

| 阶段 | 动作 | 状态 |
|---|---|---|
| 开启 | `POST /assets/:id/ipmi/sol/start` → 校验协议/IPMI 凭据 → 构造 goipmi 客户端并以 SOL 模式连接 BMC → 在内存注册 `SolSession{ID, AssetID, Status: active, CreatedAt, LastActivity}` → 返回终端片段（含 `EventSource` 目标 URL） | active |
| 流推送 | `GET /assets/:id/ipmi/sol/stream`（SSE） → 把 BMC 输出按行/按块以 `data:` 事件推送给浏览器；后端以独立 goroutine 从 goipmi SOL 读取并写入 `http.Flusher` | streaming |
| 按键 | `POST /assets/:id/ipmi/sol/input` → CSRF 双通道校验 → 把按键字节写入 goipmi SOL 输入 | active |
| 关闭 | `POST /assets/:id/ipmi/sol/stop`、或客户端断连（`request.Context().Done()`）、或空闲超时 → 释放 goipmi 连接、从内存注销会话 | closed |

### 3.3 并发上限与清理机制

| 项 | 裁定 |
|---|---|
| 单资产会话 | 每 `asset_id` 至多 1 个 SOL 会话（同一资产重复 `start` → 复用或返回 T-57 提示已有活跃会话） |
| 全局上限 | SOL 并发会话总数上限 **4**（常量，可经运维注释调整）；超出返回 **T-57「SOL 会话数已达上限」**（200 + Toast，按 D-05） |
| 空闲清理 | 会话 `LastActivity` 超过 **30 分钟** 无输入输出 → 后台定时（进程内 `time.AfterFunc`，**非 setInterval 前端轮询**）触发 `stop`；**后端无全局轮询定时器扫描**，仅在会话创建时挂一个 `AfterFunc` |
| 断连清理 | SSE handler 监听 `c.Request.Context().Done()`，客户端关闭 `EventSource` 即释放会话与 BMC 连接 |
| 进程退出清理 | `main.go` 退出前调用 `ipmi.CloseAll()` 释放全部 SOL 会话与 BMC 连接（类比 `db.Close()`） |
| 凭据清理 | SOL 会话内的 BMC 连接使用的明文口令，在 `start` 阶段 `Decrypt` 后立即 `clear()`，连接对象仅持有 goipmi 句柄，不再持有明文 |

> **禁止 `setInterval` 自动触发（M1 红线 §5/D-01）**：前端 `EventSource` 是事件驱动长连，不需轮询；后端清理用 `time.AfterFunc` 单发定时器（每会话一个，关闭即取消），不构成周期性全局扫描。

### 3.4 SSE 安全论证（为什么 GET 流不破坏安全边界）

- SSE 端点是 GET，按 M1 中间件顺序：`securityHeaders → hostGuard → methodGuard → csrfGuard → structuredLog`。`hostGuard` 对**所有方法**生效，非法 Host 直接拒绝（不进业务）；`csrfGuard` 对 GET 跳过校验（与 M1 一致）。
- **跨站 `EventSource` 不可行**：远程页面发起的 `EventSource` 其 `Host` 头为远程主机，无法匹配 `127.0.0.1:8080` 白名单 → `hostGuard` 拒绝；叠加 CSP `connect-src 'self'`，双重阻断。
- SOL 输出流**绝不携带** `password`/`password_enc`/`username 值`/密钥（脱敏红线 §6）；流内容仅为 BMC 串口回显（可能含 BIOS/OS 文本，属预期展示，不含本工具凭据）。
- 按键 `POST /sol/input` 走完整 CSRF 双通道（头优先 + 表单兜底），失败 403（与 M1 一致）。

---

## 4. 【DEC-M2-03】凭据使用内部设计（安全核心）

### 4.1 数据流（单向，凭据只在 `internal/ipmi` 内部现形）

```
web handler (E-20~E-27)
   │  仅传 asset_id + bmc_ip + port + protocol（来自 AssetView，无 password）
   ▼
internal/ipmi.Service.Open(id, bmcIP, port)
   │  store.CredentialOf(id) → (username, passwordEnc, found)   // 仅 ipmi 包调用，绕过 AssetView
   │  if !found → T-51
   │  plain := cipher.Decrypt(passwordEnc) → []byte             // 来自 internal/cred
   │  client := goipmi.Open(bmcIP, port, username, plain)
   │  clear(plain)                                              // 连上即 clear，明文仅作用于域内
   ▼
goipmi client（持有句柄，不再持有明文口令）
```

### 4.2 `store.CredentialOf(id)` 的内部封装（新增，仅 `internal/ipmi` 调用）

- 位置：`backend/internal/store/asset_repo.go`（与 `GetPasswordEnc` 并列）。
- 签名：`func CredentialOf(db DB, id int64) (username, passwordEnc string, found bool, err error)`。
- 实现：`SELECT username, password_enc FROM assets WHERE id = ?`，`sql.ErrNoRows → found=false`；**绝不进入 `AssetView`、绝不进入任何 web 层**。
- 与现有 `GetPasswordEnc(db, id) (string, error)` 的关系：合并为返回 `(username, passwordEnc, found)`，避免 ipmi 包两次查询；`GetPasswordEnc` 保留不动（M1 自用）。

### 4.3 明文口令生命周期

| 阶段 | 处理 |
|---|---|
| 读取密文 | `CredentialOf` 返回 `passwordEnc`（`[]byte`/`string`），**不落日志、不进响应** |
| 解密 | `cipher.Decrypt` 返回 `[]byte`；**调用方（ipmi 包）负责 `clear`** |
| 构造连接 | `plain` 作为 goipmi 口令参数传入 |
| 清除 | 连接建立后**立即 `clear(plain)`**；明文仅在 `Open` 函数作用域内存在，绝不逃逸到结构体字段/日志/错误 |
| 失败路径 | 任何失败（认证失败 T-53/连接失败 T-52/超时 T-54）均先 `clear(plain)` 再返回错误 |

### 4.4 日志口径（对照脱敏红线 §6）

| 允许记录 | 禁止记录 |
|---|---|
| `asset_id`、`bmc_ip`、`action`、`result`、`duration_ms`、`code`（如 `E-IPMI`） | `username` 值、`password` 明文、`password_enc` 密文、KEK、age passphrase、主密钥、CSRF token、请求体、堆栈、DB 路径 |

- 新增内部日志 `code`：`E-IPMI`（IPMI 操作层）、`E-SOL`（SOL 会话层），仅 stdout、不落盘（与 M1 `E-*` 约定一致）。
- **T-53「BMC 认证失败」等文案模板化，不插值 username/口令**；错误仅回显「请核对账号与口令」，与脱敏红线一致。

---

## 5. 模块分层图（单向依赖，镜像 M1 §4）

```
                          ┌─────────────────────────────┐
                          │  internal/web  (App + 路由)  │  ← 表现层（已有，E-20~E-27 在此注册）
                          └───────────────┬─────────────┘
                                          │ 调用（传入 asset_id / bmc_ip / port，绝不传 password）
                                          ▼
                          ┌─────────────────────────────┐
                          │   internal/ipmi  (M2 新增)    │  ← IPMI 编排：连接/电源/传感器/SOL/FRU
                          │   - Open(id,bmcIP,port)      │     持有 goipmi 客户端接口 + Client 假实现
                          │   - Power / Sensors / Sol*   │
                          └───────┬───────────────┬──────┘
                                  │               │
                store.CredentialOf│               │cipher.Decrypt
                                  ▼               ▼
                    ┌──────────────────┐   ┌──────────────────┐
                    │  internal/store  │   │  internal/cred   │  ← 解密仅此包内部（M1 已有）
                    │ (CredentialOf)   │   │  (Cipher)        │
                    └──────────────────┘   └──────────────────┘
                                          │
                                          ▼
                                  ┌──────────────────┐
                                  │  internal/asset  │  ← M1 已有（Get→AssetView，无 password_enc）
                                  └──────────────────┘

依赖方向：web → ipmi → {store, cred}；web → asset → {store, cred}；web → probe → store。
全部向下、单向、无环。internal/ipmi 不反向依赖 internal/asset（避免触碰 AssetView 不含密文的约束）。
```

### 5.1 装配方式（镜像 `probe.Runner`）

- `main.go`：`startup()` 内 `NewService(db, cipher)` 之后新增 `ipmiSvc := ipmi.NewService(db, cipher)`；`web.New(svc, runner, ipmiSvc, Version)` 多收一个参数（与 `probe.Runner` 注入方式一致）。
- `web.New` 把 `ipmiSvc` 存入 `App`，路由在 `Router()` 内注册 E-20~E-27。
- `main.go` 退出前：`ipmiSvc.CloseAll()` 释放 SOL 会话（类比 `db.Close()`）。

---

## 6. 【DEC-M2-04】零数据库 schema 变更声明

| 项 | 裁定 |
|---|---|
| 新增表 | **无** |
| 新增列 / 索引 | **无**（IPMI 结果瞬时、不落库） |
| `PRAGMA user_version` | **不 bump**（M1 为 1；审计表/迁移留给 M5） |
| 新增迁移文件 | **无**（`store/migrations/` 不做变更；`store.Migrate` 行为不变） |
| 凭据读取 | 复用现有 `assets` 表的 `username`/`password_enc` 列，仅新增只读投影 `CredentialOf`，**不改任何 DDL** |
| 回滚影响 | M2 回滚**不涉及数据库对象**（见 §9.3），只需回退代码与依赖 |

> 与 M1 §14.1 / §15 的字段约束完全兼容：`password_enc` 仍是只读列、禁止建索引、禁止出现在 `AssetView`；M2 仅新增一个**绕过 `AssetView` 的内部只读查询**，且限定调用方为 `internal/ipmi`。

---

## 7. M2 端点汇总（E-20~E-27，集中在 `/assets/:id/ipmi` 子树）

| 编号 | 方法 | 路径 | 用途 | 目标 / swap | 守卫 | 关联 DEC |
|---|---|---|---|---|---|---|
| E-20 | GET | `/assets/:id/ipmi` | IPMI 控制台整页/片段（仅 IPMI 协议；非 IPMI 资产返回 T-50，按 D-05 用 200+Toast） | `#main` / 错误 `#toast-stack` | Host | M2-05 |
| E-21 | **POST** | `/assets/:id/ipmi/power` | 电源动作 `action=on\|off\|cycle\|reset\|soft`；高危（off/cycle/reset）二次确认 | 成功 `#ipmi-result`；确认 `#dialog-slot`；错误 `#toast-stack` | Host+CSRF+方法 | M2-03/05 |
| E-22 | **POST** | `/assets/:id/ipmi/sensors` | 重新读取并渲染传感器表片段 | `#sensor-table` / innerHTML | Host+CSRF+方法 | M2-05 |
| E-23 | **POST** | `/assets/:id/ipmi/sol/start` | 开启 SOL 会话、返回终端片段 | `#sol-terminal` | Host+CSRF+方法 | M2-02/03 |
| E-24 | GET | `/assets/:id/ipmi/sol/stream` | **SSE** 输出流（仅会话激活时） | `text/event-stream` | Host（CSRF 对 GET 跳过） | M2-02 |
| E-25 | **POST** | `/assets/:id/ipmi/sol/input` | 按键（CSRF 双通道） | `#sol-terminal`（回显由 SSE 推回） | Host+CSRF+方法 | M2-02 |
| E-26 | **POST** | `/assets/:id/ipmi/sol/stop` | 关闭会话 | `#sol-terminal` / 清空 | Host+CSRF+方法 | M2-02 |
| E-27 | **POST** | `/assets/:id/ipmi/fru`（可选） | FRU 读取 | `#fru-table` / innerHTML | Host+CSRF+方法 | M2-05 |

> 与 M1 的 E-01~E-19 **路径无冲突**（子树 `/assets/:id/ipmi/*` 独立）。写操作全 POST（E-21/22/23/25/26/27）；E-24 为 GET（SSE）。高危电源动作二次确认复用 M1 `confirm_dialog` 片段（根 `#dialog-slot`）。
> 完整逐端点契约卡见 `12_m2_api_contract.md`。

---

## 8. 结构化结果模型（供前端渲染 + 单测断言）

```go
// PowerResult —— E-21 电源操作结果
type PowerResult struct {
    Action string // on|off|cycle|reset|soft（系统枚举，非用户输入）
    Status string // ok | fail（成功/失败）
    Detail string // 模板化文案（T-xx 或成功文案），不插值输入值
}

// SensorReading —— E-22 传感器归一化
type SensorReading struct {
    Name   string // 归一化名称
    Value  string // 数值（字符串，保留原始精度）
    Unit   string // 归一化单位（°C / V / RPM / % / A / W …）
    Status string // ok | warn | crit | na（阈值状态）
    Raw    string // 原始厂商文本（仅用于展示/排错，不进日志/错误）
}

// SensorResult —— E-22 批量
type SensorResult struct {
    Status   string           // ok | fail
    Detail   string           // T-xx 或成功文案
    Readings []SensorReading  // 归一化后的传感器列表
}

// SolSession —— E-23/24/26 会话状态
type SolSession struct {
    ID           string // 会话标识（内存生成，非用户输入）
    AssetID      int64
    Status       string // active | closed
    CreatedAt    string // UTC RFC3339
    LastActivity string // UTC RFC3339
}

// FruResult —— E-27（可选）
type FruResult struct {
    Status string
    Detail string
    Fields map[string]string // 厂商/型号/序列号/部件号 等（脱敏：不含口令）
}
```

> 所有 `Detail`/`Raw` 字段为模板化文案或厂商原文展示，**绝不承载 `password`/`password_enc`/`username`/密钥**；`Raw` 仅前端展示，不进日志。

---

## 9. 严格模式 6 项门禁产物（M2，类比 M1 §13 / 05 §14）

### 9.1 风险清单（架构层）

| 编号 | 风险 | 影响范围 | 触发条件 | 严重度 | 缓解 / 处置 |
|---|---|---|---|---|---|
| **M2-R-01** | 明文口令离开本机赴 BMC，出向链路被本机抓包/中转泄露 | 单资产 BMC 凭据 | IPMI/SOL 连接建立 | **高** | `Decrypt` 后立即 `clear`（§4.3）；明文仅 `Open` 作用域；日志只记 `asset_id+bmc_ip`；不写临时文件 |
| **M2-R-02** | 无鉴权回环 + 新增 BMC 出向，被本机恶意进程借道探测内网 BMC | 内网 BMC 被越权操作 | 本机恶意进程调用 `/assets/:id/ipmi/*` | **高** | 复用 M1 §9.1 六项缓解（Host 白名单 + CSRF + 页面/启动警告）；BMC 目标仅限于资产库内 `bmc_ip`（白名单取自 DB，防 SSRF）；**禁止任意 host 参数** |
| **M2-R-03** | `CredentialOf` 被误用于 web/asset 层，导致 `password_enc` 外泄 | 全量凭据 | 调用方越界 | **高** | `CredentialOf` 注释强制「仅 internal/ipmi」；#10 静态扫描 `cipher.Decrypt`/`CredentialOf` 调用点必须限定在 `internal/ipmi`；新增 grep 门禁（见 §10） |
| **M2-R-04** | SOL 会话泄漏/无限增长拖垮进程 | 进程内存/句柄 | `stop` 未释放、断连未感知、并发无上限 | 中 | §3.3 并发上限 4 + `AfterFunc` 空闲清理 + `Context.Done()` 断连清理 + 退出 `CloseAll` |
| **M2-R-05** | SSE 被跨站 `EventSource` 借道读取 BMC 串口 | BMC 串口内容外泄 | 远程页面构造同源 Host | 中 | §3.4 Host 白名单 + CSP `connect-src 'self'` 双阻断；SSE 不携带本工具凭据 |
| **M2-R-06** | goipmi 版本 `go` 指令 > 1.22.5 触发工具链升级 | 构建中断 | 未走 §2.3 门禁即 `go get` | 中 | §2.3 硬门槛 + `GOTOOLCHAIN=local`；不 `@latest`/`-u` |
| **M2-R-07** | goipmi 含 GPL 传递依赖被静态链接 | 合规/发布 | 新增依赖未核对 | 中 | `check_licenses.sh` + `go version -m` + `THIRD_PARTY_NOTICES.md`（沿用 M1 §12.4），交 #10 |
| **M2-R-08** | 厂商文本解析脆弱导致误判/崩溃 | 传感器/FRU 展示 | 非预期厂商格式 | 中 | 解析容错（缺字段→`na`/空，不 panic）；goipmi 结构化输出优先；单测覆盖多厂商样本 |
| **M2-R-09** | 高危电源动作（off/cycle/reset）误触发导致业务中断 | 目标服务器断电/重启 | 二次确认被绕过 | 中 | 复用 `confirm_dialog` 二次确认；确认 POST 与执行 POST 分离，确认态不立即执行 |

> **security-engineer 复核清单（DEC-M2-06 强制）**：确认 M2-R-01~M2-03 的凭据路径、`clear` 时机、日志口径、`CredentialOf` 调用边界；确认 M2-R-02 的 BMC 目标白名单（仅资产库内 `bmc_ip`）；复核 SSE 跨站阻断（M2-R-05）。#10 安全门禁须将 M2 凭据路径作为重点项。

### 9.2 测试用例（架构级，正常/边界/异常/权限/并发）

| 编号 | 类型 | 用例 | 期望 |
|---|---|---|---|
| MTC-01 | 正常 | 用 loopback transport 模拟「开机成功」 | `PowerResult{Action:on,Status:ok}`；无真机 |
| MTC-02 | 正常 | loopback 模拟多传感器 → 归一化 | `SensorResult.Readings` 名称/值/单位/状态齐全，跨厂商样本覆盖 |
| MTC-03 | 异常 | 认证失败（loopback 返回错误完成码） | T-53，明文已 clear，日志无 username/口令 |
| MTC-04 | 异常 | 连接不可达 / 超时 | T-52 / T-54（200+Toast，D-05） |
| MTC-05 | 权限 | E-21/22/25/26 不带/带错 CSRF | 403，零 BMC 出向，T-11 |
| MTC-06 | 权限 | 非 IPMI 资产访问 E-20 | T-50（200+Toast，D-05） |
| MTC-07 | 权限 | 资产无凭据访问 E-21 | T-51（200+Toast）；不发起 BMC 连接 |
| MTC-08 | 权限 | 非法 Host / GET 写 E-21 | 400/405（入口层拒绝，M1 一致） |
| MTC-09 | 安全 | grep 全仓/响应/日志：无 `password`/`password_enc`/`username 值`/密钥 | AC-A04 同口径，M2 无新增泄露点 |
| MTC-10 | 安全 | `CredentialOf`/`cipher.Decrypt` 调用点仅限 `internal/ipmi` | 静态扫描命中即 FAIL |
| MTC-11 | 并发 | 重复 `sol/start` / 超 4 并发会话 | T-57 复用或拒绝，会话数有界 |
| MTC-12 | 边界 | SOL 空闲 30min 后自动释放；客户端断连即释放 | 会话注销、BMC 连接关闭、内存回落 |
| MTC-13 | 异常 | 运行期 panic（goipmi 异常） | 500 + C-19 脱敏页，无堆栈/口令泄露 |
| MTC-14 | 合规 | `go version -m` + `check_licenses.sh` + `go vet` + `go test` | 含 goipmi、CGO_ENABLED=0、无 GPL、全过 |
| MTC-15 | 正常 | ipmi_sim 集成验证（OpenIPMI） | 真实 BMC 仿真下电源/传感器/SOL 全通（补 MTC-01~03 剩余真机部分） |

> 以上为**架构设计口径，本任务未实际运行**；由 #7（单测）、#9（验收）、#10（安全门禁）执行并回填实测。

### 9.3 回滚方案（四层，承接 M1 §13.3）

| 层 | 变更内容 | 回退方式 | 关键点 |
|---|---|---|---|
| 代码 | `internal/ipmi/**`、`web` 新增 E-20~E-27、`main.go` 装配 | 版本库回退到 M1 提交；重跑 `build.sh` 出旧二进制 | **不涉及数据库对象**（DEC-M2-04） |
| 依赖 | `go.mod` 新增 `metal-stack/goipmi` | 回退 `go.mod`/`go.sum` 到 M1 快照；`go mod verify` | 与 M1 §12.5 降级预案衔接 |
| 配置 | 无新增环境变量（沿用 M1） | — | — |
| 静态资源 | `templates` 新增 IPMI 片段（经 `sync_static` 镜像） | 删除镜像后重跑 `sync_static` | 镜像为 GENERATED |

> 因 M2 零 schema 变更（DEC-M2-04），**无「数据库 + 主密钥配对回滚」负担**；发布包回退即用 M1 exe 覆盖（不动 `.db`）。

### 9.4 可判定验收标准（架构侧）

| 编号 | 判定命令/动作 | 通过条件 |
|---|---|---|
| AC-M01 | `go version -m oob-m1.exe` | 含 `CGO_ENABLED=0`、dep 新增 `metal-stack/goipmi`（或回退项），无 GPL |
| AC-M02 | grep 全仓响应/日志/`CredentialOf` 调用点 | 无泄露点；`Decrypt`/`CredentialOf` 仅 `internal/ipmi` |
| AC-M03 | loopback transport 单测（MTC-01~03/08/09） | 85% 功能无真机可验证、全过 |
| AC-M04 | CSRF/Host/非 IPMI/无凭据 四组请求 | 403 / 拒绝 / T-50 / T-51，且零 BMC 出向 |
| AC-M05 | SOL 并发 + 空闲/断连清理 | 会话有界、释放彻底、内存回落 |
| AC-M06 | `scripts/build.sh` 全链路 | sync_static→check_ddl_sync（无变更）→check_no_cdn→check_licenses→go mod verify→go vet→go test -count=1→CGO_ENABLED=0 build→go version -m |

---

## 10. 验证命令汇总（实施期，交 #7/#9/#10）

```bash
# ① 只读版本核查（本沙箱已证明需可连通环境，见 §2.2；以下为实施期命令）
source .tools/goenv.sh
go list -m -versions github.com/metal-stack/goipmi
curl -sS "https://goproxy.cn/github.com/metal-stack/goipmi/@v/vX.Y.Z.mod"   # 确认 go 指令 ≤ 1.22.5

# ② 钉版本 + 复核（不 @latest/-u）
go get github.com/metal-stack/goipmi@vX.Y.Z
go mod verify && go vet ./... && go test ./... && CGO_ENABLED=0 go build ./...
go version -m oob-m1.exe | grep -E 'goipmi|CGO_ENABLED'
scripts/check_licenses.sh

# ③ 唯一构建入口（含 M2 零 schema 断言）
scripts/build.sh

# ④ 契约/单测（loopback transport 覆盖 85%）
go test ./internal/ipmi/... -count=1        # 电源/传感器/SOL 解析无真机
go test ./internal/web/... -count=1         # E-20~E-27 状态码/头/片段根 id/错误码

# ⑤ ipmi_sim 集成验证（补剩余真机部分，详见 12_m2_api_contract.md §9）
#   见 12 文档：启动 OpenIPMI ipmi_sim → 导入样例 BMC → 用真实 RMCP 跑 E-20~E-27
```

---

## 11. 与 M1 基线的一致性声明（无冲突）

1. **监听/认证/Host/CSRF/D-05**：M2 完全复用 M1 中间件与铁律，无新增认证概念（DEC-M2-06）。
2. **凭据只写不可读**：M2 新增的 `CredentialOf` 是**内部只读投影**，限定 `internal/ipmi`，不进入 `AssetView`/web，符合 M1 §9.2「单向凭据」。
3. **脱敏红线**：M2 明文口令 `clear` 时机、日志口径、`Raw` 展示边界，与 M1 §1.6/§14.2 一致。
4. **单文件/CGO/许可证**：goipmi 为纯 Go + Apache-2.0，与 M1 DEC-05/§12 红线兼容；回退项亦满足。
5. **前端真源/sync_static/无 CDN/无内联 script/无 setInterval/片段根 id/4 挂载点**：M2 前端片段（IPMI 控制台/SOL 终端/传感器表/FRU）遵循 M1 D-01 与 §4.1。
6. **零 schema 变更**：M2 不改 `user_version`/DDL，与 M1 §15 字段约束无冲突。

> 结论：**M2 设计与 M1 冻结基线零冲突**。唯一需主理人/security-engineer 关注的是 DEC-M2-06 的凭据出向面扩大，已在 §9 作为强制复核项落实。
