# M3 Redfish 模块 · 技术架构（15_m3_architecture）· v1.0 定稿

> 阶段：M3（Redfish 模块）　|　依赖基线：M1（03_m1_architecture.md / 05_m1_api_contract.md）、M2（11_m2_architecture.md / 12_m2_api_contract.md）
> 风格与 11 对齐；本文件只产出架构决策，不改任何代码；不执行 `go get`；零新增 Go 依赖。
> 主理人 M3 裁定 DEC-M3-01~06 为强制遵循项，不推翻、不再反问。

## 0. 依据、输入与边界声明

### 0.1 依据文档（必须遵循，不推翻、不再反问）

| 文档 | 用途 |
|---|---|
| `docs/00_source_plan.md` §7.3 | M3 原始目标（自动发现 / 电源温度健康 / 事件日志 / 虚拟介质挂载 ISO / 固件升级 / 硬件库存；原定 gofish，冻结环境不可解析外部库） |
| `docs/03_m1_architecture.md` | DEC-01~05、§9 认证边界、§10 接口规范、§12 依赖许可证、§13 严格模式门禁、§15 字段约束 |
| `docs/05_m1_api_contract.md` | E-01~E-19 端点表、D-05 铁律、CSRF 双通道、脱敏红线、片段约定、T-xx 错误码总表 |
| `docs/11_m2_architecture.md` | M2 范本：包结构（Client 接口 / fakeClient / realClient / Service / clientForTest 缝 / credential 内部使用 / 日志白名单）、端点规划、可测性、严格模式门禁 |
| `docs/12_m2_api_contract.md` | M2 _endpoint 契约范本、T-50~T-58、二次确认交互、结果模型 |
| `docs/17_m3_data_model.md` | M3 数据模型补充（零 schema 变更声明、资产协议枚举、凭据复用、虚拟介质/固件不落库） |
| `backend/internal/ipmi/{service.go,client.go,rmcp.go,fru.go}` | 实现范本：自包含最小纯 Go 客户端 + 注入缝 + 凭据内部化 + 日志白名单 |
| `backend/internal/web/{handler_ipmi.go,router.go,middleware.go,viewmodel.go,texts.go}` | web 层集成范本：precheck / 二次确认 / D-05 / CSRF 双通道 / 错误码映射 |
| `backend/internal/store/asset_repo.go` | `Get`（白名单投影，无密文）、`CredentialOf`（仅 internal/ipmi 调用） |
| `backend/internal/cred/cipher.go` | `Decrypt` 返回 `[]byte`，调用方负责 clear |
| `frontend/templates/{ipmi_console,ipmi_result,sensor_table,sol_terminal,fru_table,ipmi_confirm}.html` | 前端片段范本（唯一根 id / 稳定结构 / 不含凭据） |
| `frontend/static/{app.js,app.css}` | 前端交互唯一入口；禁内联 script / 禁 CDN / 禁 setInterval / 4 固定挂载点 |
| `scripts/{build.sh,sync_static.sh,check_no_cdn.sh,check_licenses.sh}` | 构建门禁：sync_static→check_ddl_sync→check_no_cdn→check_licenses→go mod verify→go vet→go test→CGO_ENABLED=0 build→go version -m |

### 0.2 冻结基线遵循声明（取自 M1，M3 不推翻）

1. 仅监听 `127.0.0.1:8080`，无登录/RBAC/认证，无远程访问开关；Host 头白名单精确匹配；CSRF 双通道（头优先 + 表单 `csrf_token` 兜底），写操作全 POST，进程级单 token 仅内存不轮换。
2. 凭据只写不可读：`password_enc` 密文入库，`AssetView` 绝不出现 `password_enc`；解密仅 `internal/cred` 内部；明文口令仅请求内存。
3. **D-05 铁律**：业务校验/操作失败一律 `200 + 带错误片段（HX-Retarget + HX-Reswap）`，绝不返回 4xx；只有 CSRF/Host/方法/系统错误才用 4xx/5xx，并挂 `HX-Retarget` + 前端 `htmx:responseError` 双路径。
4. 单文件静态编译：`CGO_ENABLED=0`、`GOTOOLCHAIN=local`、`go 1.22.5`；依赖仅 MIT/BSD/Apache/0BSD；**禁止 GPL 静态链接**；`go.mod` 固定版本，禁止 `go get -u`/`@latest`。
5. 前端唯一真源 `project/frontend/`，镜像目录 `project/backend/internal/web/{static,templates}` 由 `scripts/sync_static.sh` 生成（GENERATED，禁止手改）；禁止 CDN 外链、禁止内联 script、禁止 `setInterval` 自动触发、片段唯一根+稳定 id、4 个固定挂载点（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）在 `#main` 之外。
6. 统一安全响应头（X-Content-Type-Options / Cache-Control:no-store / X-Frame-Options / CSP 等）；脱敏红线：`password`/`password_enc`/`username 值`/主密钥/KEK/age passphrase/CSRF token/请求体/堆栈 绝不出现在响应/日志/CSV/health/错误。
7. 构建唯一入口 `scripts/build.sh`（见 0.1）。

### 0.3 本文不包含

- 不写代码、不修改 `go.mod`/`go.sum`、不执行 `go get`、不新增任何 Go 模块依赖。
- 不在本文引入登录/RBAC/审计表（M5 职责），仅预留扩展点。
- 厂商 Profile 的具体路径差异**仅留接口 + 默认 DMTF 标准 Profile**，各厂商实现（Dell iDRAC / HPE iLO / 华为 iBMC / 新华三 HDM / 浪潮 / 联想 XCC / 中兴 / 曙光 / AMI MegaRAC 等）填充延至 M5。
- 本地 ISO 文件上传 / TFTP/HTTP 托管延至 M4；M3 的虚拟介质挂载与固件 SimpleUpdate **仅接受外部镜像 URI 字符串**（如 `http://host/image.iso`），不在 M3 处理任何文件上传/落盘（保持 stdlib-only 与单文件红线）。

---

## 1. 结论速览（M3 拍板决策 DEC-M3-01~06）

| # | 问题 | 拍板结论（一句话） |
|---|---|---|
| **DEC-M3-01** | Redfish 客户端选型 | **在 `backend/internal/redfish` 内自包含实现最小纯 Go Redfish REST 客户端**，仅依赖标准库 `net/http` + `encoding/json`，**零新增模块依赖**（冻结环境无法解析 gofish，且 gofish 即便可用也属外部 Apache-2.0 库，违反「零新增依赖」红线） |
| **DEC-M3-02** | 可测性缝 | **沿用 M2 可测性缝**：`Client` 接口 + `fakeClient`（参数化样本）+ `Service.clientForTest` 注入；无真机下以 sushy-tools 虚拟 BMC + DMTF mockup 覆盖约 90%（高于 M2 的 85%，因 REST/JSON 更易于内存伪造） |
| **DEC-M3-03** | 凭据使用边界（安全核心） | 新增 `internal/redfish` 包，连接解析：给定资产 id → `store.CredentialOf(id)`（仅 redfish 包内部使用）→ `cipher.Decrypt` 得 `[]byte` → 构造 `Authorization` 认证头后即 `clear`；明文口令**仅在 `openConn` 作用域内存在、构造完认证头即 clear**；web 层绝不触碰凭据；日志只记 `asset_id + bmc_ip + action + result + duration_ms + code`，绝不记 `username`/口令/密文/密钥 |
| **DEC-M3-04** | 端点组织与安全 | 新建端点集中于 `/assets/:id/redfish` 子树（E-30~E-40），与 M1 的 E-01~E-19、M2 的 `/assets/:id/ipmi` 路径隔离；高危写动作（电源 off/cycle/reset/forceoff、虚拟介质挂载/卸载、固件 SimpleUpdate）**二次确认 + D-05**（业务失败一律 200+Toast，绝不 4xx） |
| **DEC-M3-05** | 错误码 | Redfish 专属错误码 **T-60~T-69**，映射为 Toast（与 M2 的 T-50~T-58 同机制，落 `web/texts.go` 的 `Texts` map） |
| **DEC-M3-06** | HTTP 调用与厂商差异 | Redfish 为 REST/JSON；HTTP 调用须带超时（`http.Client{Timeout}`）与有限重试（建议 2 次，仅对瞬时错误/5xx/超时）；错误按厂商差异归一化（HTTP 状态码 → T-xx）；**URL 路径差异抽象为厂商 Profile 钩子**（M5 填充，M3 先留 `Profile` 接口 + 默认 DMTF 标准实现） |

| 项 | 结论 |
|---|---|
| 是否阻塞下一步 | **否**；#7（后端）/#8（前端）/#9（QA）/#10（安全门禁）可并行开工 |
| 最大风险 | **M3-R-01 凭据出向泄密面扩大**（明文口令离开本机赴 BMC、以 Basic Auth 头形式存在）、**M3-R-02 无鉴权回环 + 新增 BMC 出向被本机恶意进程借道** |
| 严格模式 | 已启用；M3 不引入登录/RBAC，但显著扩大了凭据使用面与新增至 BMC 的 HTTPS 出向，故强制让 security-engineer 复核凭据使用路径（§9） |
| 新增依赖 | **零**。仅 stdlib（`net/http`、`encoding/json`、`net/url`、`strings`、`time`、`io` 等）；复用既有 `store`/`cred`/`asset` |

---

## 2. 【DEC-M3-01】Redfish 客户端选型裁定（零外部库，类比 M2 §2.0）

设计阶段曾计划用 `gofish`（DMTF，Apache-2.0）作为 Redfish 客户端。但实测冻结环境与 M2 同理：模块代理/直连 GitHub 均被沙箱阻断，无法在可连通外拉取并核验版本；且引入任何外部库都违反 **M1「零新增 Go 依赖 / 仅 MIT/BSD/Apache/0BSD」红线与「单文件禁 GPL」本意**（即便 gofish 是 Apache-2.0，新增依赖本身即破坏「零新增模块依赖」的 M3 硬约束）。

主理人裁定：**M3 不引入任何外部 Redfish 库，改在 `internal/redfish` 内实现最小自包含纯 Go Redfish REST 客户端**，仅依赖标准库 + 已有的 `golang.org/x/crypto`（仅复用于既有 `cipher`，Redfish 客户端本身不新增对 x/crypto 的依赖）。此举：
- 零新增模块依赖 → 离线可构建，规避网络/版本/许可证不确定性；
- 与 M1 单文件 / `CGO_ENABLED=0` / 禁 GPL 静态链接 红线完全一致；
- 与 DEC-M3-02 的「`fakeClient` + 注入缝」验证策略天然契合：真实 HTTP/JSON 往返经 sushy-tools 虚拟 BMC 做端到端单测，解析/归一化/错误映射经 `fakeClient` 单测，无真机下即可覆盖 90%。

**对外行为、端点（E-30~E-40）、凭据内部使用边界（DEC-M3-03）、零 schema 变更（§6）、严格模式门禁（§9）全部按本裁定落地**；仅 Redfish 客户端的具体实现来源由「外部库」改为「自包含代码」。原 gofish 选型论证作为历史记录保留，但**实际落地以本条裁定为准**。

### 2.1 两种候选与取舍

| 候选 | 形态 | 优点 | 缺点 | 结论 |
|---|---|---|---|---|
| **`gofish`（DMTF）** | 外部纯 Go Redfish 客户端（Apache-2.0） | 结构化对象模型、厂商兼容面较广 | 需解析外部依赖（冻结环境不可达）；**新增 Go 模块依赖，违反 M3 零新增依赖硬约束**；版本/`go` 指令需复核 | **不采用** |
| **自包含 `internal/redfish`（stdlib `net/http`+`encoding/json`）** | 包内最小 REST 客户端 | 零新增依赖、离线可构建、与单文件红线一致；结构清晰易单测；路径差异用 Profile 钩子抽象 | 需自行实现 JSON 归一化与厂商差异映射（工作量在中，但 REST/JSON 比 RMCP 帧简单得多） | **M3 主实现（DEC-M3-01）** |

---

## 3. 【DEC-M3-06】HTTP 调用设计（超时 + 重试 + 厂商 Profile 钩子）

### 3.1 为什么不用 SSE / WebSocket

Redfish 是**请求-响应型 REST/JSON**：发现、读数、日志、库存均为「点查」；电源/虚拟介质/固件为「发命令 + 轮询状态」。没有 IPMI SOL 式的长流。因此：
- **无 SSE 端点**（M2 的 E-24 SSE 不适用 M3）；
- 虚拟介质状态展示用 **htmx 原生轮询**（`hx-trigger="every 5s"`，htmx 内部计时，非自有 `setInterval`），满足「禁 setInterval」红线（sync_static 仅 grep 自有 `static/*.js`、`templates/*.html` 中的字面 `setInterval`；htmx.min.js 为官方第三方发行版，豁免，与 M2 一致）。

### 3.2 HTTP 客户端与超时/重试

| 项 | 裁定 |
|---|---|
| 客户端 | `realClient` 持有 `http.Client{Timeout: redfishHTTPTimeout}`（常量，建议 `8s`，注释可运维调整）；不共享全局 client 状态 |
| 认证 | 默认 **HTTP Basic Auth**：`Authorization: Basic base64(username:password)`；认证头在 `openConn` 构造后**立即 clear 明文口令**，客户端仅保留认证头字符串（不保留明文） |
| 传输 | 默认 `https://{bmc_ip}:{port}`（Redfish 标准 443）；`port` 取资产 port，空则 443；M5 Profile 可改为 `http` 或自定义基地址 |
| 重试 | 仅对**瞬时错误**重试：连接失败/超时/`http.Status>=500`（除 501/505）/`429`；重试上限 `redfishMaxRetry=2`，固定短退避（如 200ms）；**非瞬时错误（401/403/404/400）不重试**，直接归一化为 T-xx |
| 归一化 | HTTP 状态码 → 错误码映射（见 §8 / 12 文档 §2）：`401/403→T-63`、`连接不可达/超时→T-62/T-64`、`404（资源不存在）→T-66`、`JSON 解析失败/字段缺失→T-65`、其余非 2xx→`T-66` |
| 厂商差异 | 同一语义（如「电源状态」「温度集合」）在不同 BMC 的 JSON 字段名/路径不同 → 由 **Profile 钩子**提供路径模板与字段抽取函数（M5 填充各厂商；M3 仅实现默认 DMTF 标准） |
| 安全 | 响应体**绝不承载本工具凭据**；返回的 BMC 数据（温度/日志/库存）可展示，但任何字符串字段渲染前按前端 `textContent`/`html/template` 自动转义（防 BMC 数据 XSS，类比 SOL 的 `appendSol` 用 textContent） |

### 3.3 厂商 Profile 钩子（DEC-M3-06 接口）

```go
// Profile 抽象 Redfish 路径与字段抽取差异；M3 仅提供默认 DMTF 标准实现，
// M5 填充各厂商 Profile（Dell iDRAC / HPE iLO / 华为 iBMC / 新华三 HDM / 浪潮 / 联想 XCC / 中兴 / 曙光 / AMI MegaRAC）。
type Profile interface {
    ServiceRoot() string                       // "/redfish/v1"
    System(id string) string                  // "/redfish/v1/Systems/{id}"
    Chassis(id string) string                 // "/redfish/v1/Chassis/{id}"
    Thermal(chassisID string) string          // "/redfish/v1/Chassis/{id}/Thermal"
    LogService(systemID string) string        // "/redfish/v1/Systems/{id}/LogServices/{lsid}/Entries"
    VirtualMedia(systemID string) string      // "/redfish/v1/Systems/{id}/VirtualMedia"
    UpdateService() string                    // "/redfish/v1/UpdateService"
    // 字段抽取（厂商差异归一化）：输入已解析的 JSON map，输出标准结果结构
    ExtractPowerState(map[string]any) string
    ExtractTemperatures(map[string]any) []ThermalReading
    ExtractLogs(map[string]any) []LogEntry
    ExtractInventory(map[string]any) []InventoryItem
    ExtractVMedia(map[string]any) []VirtualMediaEntry
    ExtractFirmware(map[string]any) []FirmwareEntry
}
```

- M3 的 `defaultProfile` 实现 DMTF 标准 Redfish 字段（如 `PowerState`、`Temperatures[].ReadingCelsius`、`Logs`/`Entries`、`VirtualMedia[].Inserted`、`FirmwareInventory`）。
- `Service.profile` 默认 `defaultProfile`；M5 在装配时按资产 `Vendor` 注入对应 Profile，**M3 不依赖任何厂商特例代码**。

---

## 4. 【DEC-M3-03】凭据使用内部设计（安全核心）

### 4.1 数据流（单向，凭据只在 `internal/redfish` 内部现形）

```
web handler (E-30~E-40)
   │  仅传 asset_id + bmc_ip + port + protocol（来自 AssetView，无 password）
   ▼
internal/redfish.Service.openConn(id)
   │  store.CredentialOf(id) → (username, passwordEnc, found)   // 仅 redfish 包调用，绕过 AssetView
   │  if !found → T-61
   │  plain := cipher.Decrypt(passwordEnc) → []byte             // 来自 internal/cred
   │  authHeader := "Basic " + base64(user:plain)               // 仅此一步用明文
   │  clear(plain)                                              // 构造完认证头即 clear，明文仅作用于域内
   │  client := newRealClient(baseURL, authHeader, timeout, retry, profile)
   ▼
realClient（持有认证头字符串，不再持有明文口令）
   │  GET/POST /redfish/v1/... 带 Authorization 头
```

### 4.2 明文口令生命周期

| 阶段 | 处理 |
|---|---|
| 读取密文 | `CredentialOf` 返回 `passwordEnc`（`string`），**不落日志、不进响应** |
| 解密 | `cipher.Decrypt` 返回 `[]byte`；**调用方（redfish 包）负责 `clear`** |
| 构造认证头 | `plain` 仅用于拼 `username:password` 并 base64，产出 `Authorization` 头字符串 |
| 清除 | 认证头构造完成后**立即 `clear(plain)`**；明文仅在 `openConn` 函数作用域内存在，绝不逃逸到结构体字段/日志/错误 |
| 失败路径 | 任何失败（认证失败 T-63/连接失败 T-62/超时 T-64）均先 `clear(plain)` 再返回错误 |

### 4.3 日志口径（对照脱敏红线 §0.2.6）

| 允许记录 | 禁止记录 |
|---|---|
| `asset_id`、`bmc_ip`、`action`、`result`、`duration_ms`、`code`（如 `E-RF`） | `username` 值、`password` 明文、`password_enc` 密文、KEK、age passphrase、主密钥、CSRF token、请求体、堆栈、DB 路径、BMC 响应原始 body（含可能泄露的凭据字段时） |

- 新增内部日志 `code`：`E-RF`（Redfish 操作层），仅 stdout、不落盘（与 M1 `E-*` 约定一致）。
- **T-63「BMC 认证失败」等文案模板化，不插值 username/口令**；错误仅回显「请核对账号与口令」。
- BMC 返回的 JSON 即使是 4xx 响应体也**不进日志**（避免意外承载凭据字段）；仅在解析失败时记录 `asset_id`（T-65/T-66 文案已含「已记录资产 ID」）。

---

## 5. 模块分层图（单向依赖，镜像 M1 §4 / M2 §5）

```
                          ┌─────────────────────────────┐
                          │  internal/web  (App + 路由)  │  ← 表现层（已有，E-30~E-40 在此注册）
                          └───────────────┬─────────────┘
                                          │ 调用（传入 asset_id / bmc_ip / port，绝不传 password）
                                          ▼
                          ┌─────────────────────────────┐
                          │  internal/redfish (M3 新增)   │  ← Redfish 编排：发现/电源/温度健康/日志/库存/虚拟介质/固件
                          │   - openConn(id)             │     持有 Client 接口 + fakeClient + realClient(HTTP+JSON)
                          │   - Discover/Power/Thermal/  │     + Profile 钩子 + clientForTest 注入缝
                          │     Logs/Inventory/VMedia/   │
                          │     Firmware                 │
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
```

依赖方向：`web → redfish → {store, cred}`；`web → asset → {store, cred}`；`web → probe → store`。
全部向下、单向、无环。`internal/redfish` 不反向依赖 `internal/asset`（避免触碰 AssetView 不含密文的约束）。

### 5.1 装配方式（镜像 M2 §5.1，类比 `probe.Runner` / `ipmi.Service`）

- `main.go`：`startup()` 内 `redfishSvc := redfish.NewService(db, cipher)`；`web.New(svc, runner, ipmiSvc, redfishSvc, Version)` 多收一个参数（与 `ipmi.Service` 注入方式一致）。
- `web.New` 把 `redfishSvc` 存入 `App`（字段 `redfish redfishOps`），路由在 `Router()` 内注册 E-30~E-40。
- `redfish.Service` 的 `profile` 默认 `defaultProfile`；M5 在装配时按 `Vendor` 注入厂商 Profile。
- `main.go` 退出前无需额外释放（Redfish 为无状态请求-响应，无长连会话，区别于 M2 的 SOL；但若 M5 引入会话 token 池，再加 `CloseAll`）。

---

## 6. 【DEC-M3-04 衍生】零数据库 schema 变更声明

| 项 | 裁定 |
|---|---|
| 新增表 | **无** |
| 新增列 / 索引 | **无**（Redfish 操作结果瞬时、不落库；虚拟介质挂载状态、固件升级进度均为 BMC 侧状态，仅前端/内存呈现） |
| `PRAGMA user_version` | **不 bump**（M1 为 1；审计表/迁移留给 M5） |
| 新增迁移文件 | **无**（`store/migrations/` 不做变更；`store.Migrate` 行为不变） |
| 凭据读取 | 复用现有 `assets` 表的 `username`/`password_enc` 列，仅复用既有只读投影 `CredentialOf`，**不改任何 DDL** |
| 回滚影响 | M3 回滚**不涉及数据库对象**（见 §9.3），只需回退代码 |

> 与 M1 §15 / 17_m3_data_model.md 字段约束完全兼容：`password_enc` 仍是只读列、禁止建索引、禁止出现在 `AssetView`；M3 仅复用一个**绕过 `AssetView` 的内部只读查询**，且限定调用方为 `internal/redfish`（与 M2 对 `internal/ipmi` 的约束并列）。

---

## 7. M3 端点汇总（E-30~E-40，集中于 `/assets/:id/redfish` 子树）

| 编号 | 方法 | 路径 | 用途 | 目标 / swap | 守卫 | 关联 DEC |
|---|---|---|---|---|---|---|
| E-30 | GET | `/assets/:id/redfish` | Redfish 控制台整页/片段（仅 Redfish 协议；非 Redfish 资产返回 T-60，按 D-05 用 200+Toast） | `#main` / 错误 `#toast-stack` | Host | M3-04 |
| E-31 | **POST** | `/assets/:id/redfish/discover` | 自动发现 ServiceRoot + 资源树 | `#redfish-tree` / innerHTML | Host+CSRF+方法 | M3-04/06 |
| E-32 | **POST** | `/assets/:id/redfish/power` | 电源动作 `action=on\|off\|cycle\|reset\|forceoff\|soft`（高危 off/cycle/reset/forceoff 二次确认） | `#redfish-power` / `#dialog-slot` | Host+CSRF+方法 | M3-03/04 |
| E-33 | **POST** | `/assets/:id/redfish/thermal` | 读取电源状态 / 温度 / 健康 | `#redfish-thermal` / innerHTML | Host+CSRF+方法 | M3-04/06 |
| E-34 | **POST** | `/assets/:id/redfish/logs` | 读取事件日志并归一化 | `#redfish-logs` / innerHTML | Host+CSRF+方法 | M3-04/06 |
| E-35 | **POST** | `/assets/:id/redfish/inventory` | 硬件库存清点 | `#redfish-inventory` / innerHTML | Host+CSRF+方法 | M3-04/06 |
| E-36 | **POST** | `/assets/:id/redfish/vmedia/mount` | 虚拟介质挂载 ISO（高危写，二次确认；接受 image_uri） | `#redfish-vmedia` / `#dialog-slot` | Host+CSRF+方法 | M3-04 |
| E-37 | **POST** | `/assets/:id/redfish/vmedia/unmount` | 虚拟介质卸载（高危写，二次确认） | `#redfish-vmedia` / `#dialog-slot` | Host+CSRF+方法 | M3-04 |
| E-38 | **POST** | `/assets/:id/redfish/vmedia/status` | 虚拟介质状态展示（htmx 轮询 `every 5s`，非 setInterval） | `#redfish-vmedia` / innerHTML | Host+CSRF+方法 | M3-04 |
| E-39 | **POST** | `/assets/:id/redfish/firmware` | 固件清单读取（只读） | `#redfish-firmware` / innerHTML | Host+CSRF+方法 | M3-04/06 |
| E-40 | **POST** | `/assets/:id/redfish/firmware/update` | 固件 SimpleUpdate 触发（高危写，二次确认；接受 image_uri，本地上传延至 M4） | `#redfish-firmware` / `#dialog-slot` | Host+CSRF+方法 | M3-04 |

> 与 M1 的 E-01~E-19、M2 的 `/assets/:id/ipmi/*` **路径无冲突**（子树 `/assets/:id/redfish/*` 独立）。写操作全 POST（E-31~E-40）；E-30 为 GET（控制台整页）。高危写动作（E-32 off/cycle/reset/forceoff、E-36 挂载、E-37 卸载、E-40 升级）二次确认复用 `confirm_dialog` 模式（根 `#dialog-slot`）。完整逐端点契约卡见 `16_m3_api_contract.md`。

---

## 8. 结构化结果模型（供前端渲染 + 单测断言）

```go
// DiscoveryResult —— E-31 自动发现
type DiscoveryResult struct {
    Status         string          // ok | fail
    Detail         string          // T-xx 或成功文案
    RedfishVersion string          // ServiceRoot 的 RedfishVersion
    Systems        []ResourceRef   // 系统集合（默认 Profile 取 /redfish/v1/Systems）
    Chassis        []ResourceRef   // 机箱集合
    Managers       []ResourceRef   // 管理控制器集合
}
type ResourceRef struct {
    ID      string // 资源标识（如 "System.Embedded.1"）
    Name    string // 展示名
    ODataID string // @odata.id 全路径（用于后续点查）
}

// PowerResult —— E-32 电源操作结果（对齐 M2 PowerResult 风格）
type PowerResult struct {
    Action          string // on|off|cycle|reset|forceoff|soft（系统枚举，非用户输入）
    Status          string // ok | fail
    Detail          string // T-xx 或成功模板化文案，不插值输入值
    CurrentPowerState string // 操作后读取的当前电源状态（On/Off），仅展示
}

// ThermalReading —— E-33 单条温度/健康
type ThermalReading struct {
    Name           string // 归一化名称（如 "Inlet Temp"）
    ReadingCelsius string // 数值（字符串保留原始精度）
    Status         string // ok | warn | crit | na
}
// ThermalResult —— E-33 批量
type ThermalResult struct {
    Status         string           // ok | fail
    Detail         string
    PowerState     string           // On | Off（来自 Systems）
    Health         string           // OK | Warning | Critical（机箱/系统健康汇总）
    Temperatures   []ThermalReading
}

// LogEntry —— E-34 单条事件日志
type LogEntry struct {
    ID       string // 日志项 ID
    Severity string // OK | Warning | Critical（归一化）
    Created  string // 时间戳（RFC3339 或原始，展示用）
    Message  string // 事件描述（厂商原文，仅展示，不进日志）
}
// LogResult —— E-34 批量
type LogResult struct {
    Status  string     // ok | fail
    Detail  string
    Entries []LogEntry
}

// InventoryItem —— E-35 单条硬件库存
type InventoryItem struct {
    Name   string // 展示名
    Type   string // System | Chassis | Processor | Memory | Drive | NetworkAdapter | PCIeDevice ...
    Model  string // 型号（脱敏：不含口令）
    Serial string // 序列号（脱敏：不含口令）
    Status string // 状态（OK/Warning/Critical/na）
}
// InventoryResult —— E-35 批量
type InventoryResult struct {
    Status  string          // ok | fail
    Detail  string
    Items   []InventoryItem
}

// VirtualMediaEntry —— E-36/37/38 单条虚拟介质
type VirtualMediaEntry struct {
    ID          string // 虚拟介质标识（如 "Cd", "Usb1"）
    Name        string // 展示名
    Inserted    bool   // 是否已插入镜像
    ImageURI    string // 当前挂载的镜像 URI（空表示未挂载；仅展示，不回显为本工具凭据）
    ConnectedVia string // 连接途径（URI / NativeDrive / VirtualMediaRedirect）
    MediaTypes  string // 支持介质类型（如 CD/DVD, USBStick）
}
// VirtualMediaResult —— E-36/37/38 批量
type VirtualMediaResult struct {
    Status  string             // ok | fail
    Detail  string
    Media   []VirtualMediaEntry
}

// FirmwareEntry —— E-39/40 单条固件
type FirmwareEntry struct {
    ID      string // 固件标识
    Name    string // 组件名（如 "BIOS", "iDRAC"）
    Version string // 当前版本
    Status  string // 状态
}
// FirmwareResult —— E-39 读取 / E-40 触发
type FirmwareResult struct {
    Status        string          // ok | fail
    Detail        string
    Inventory     []FirmwareEntry
    UpdateStatus  string          // 仅 E-40：Accepted | Failed（SimpleUpdate 已接受/被拒）
}
```

> 所有 `Detail`/`Message`/`ImageURI`/`Raw` 字段为模板化文案或厂商原文展示，**绝不承载 `password`/`password_enc`/`username`/密钥**；`Message`/`ImageURI` 仅前端展示，不进日志。

---

## 9. 严格模式 6 项门禁产物（M3，类比 M1 §13 / M2 §9）

### 9.1 风险清单（架构层）

| 编号 | 风险 | 影响范围 | 触发条件 | 严重度 | 缓解 / 处置 |
|---|---|---|---|---|---|
| **M3-R-01** | 明文口令离开本机赴 BMC，以 Basic Auth 头形式存在，出向链路被本机抓包/中转泄露 | 单资产 BMC 凭据 | Redfish HTTPS 请求建立 | **高** | `Decrypt` 后仅用于构造认证头并立即 `clear`（§4.2）；明文仅 `openConn` 作用域；日志只记 `asset_id+bmc_ip`；不写临时文件；优先 HTTPS（默认 443） |
| **M3-R-02** | 无鉴权回环 + 新增 BMC 出向，被本机恶意进程借道探测内网 BMC | 内网 BMC 被越权操作 | 本机恶意进程调用 `/assets/:id/redfish/*` | **高** | 复用 M1 §9.1 六项缓解（Host 白名单 + CSRF + 页面/启动警告）；BMC 目标仅限于资产库内 `bmc_ip`（白名单取自 DB，防 SSRF）；**禁止任意 host 参数** |
| **M3-R-03** | `CredentialOf` 被误用于 web/asset 层，导致 `password_enc` 外泄 | 全量凭据 | 调用方越界 | **高** | `CredentialOf` 注释强制「仅 internal/redfish/ipmi」；#10 静态扫描 `cipher.Decrypt`/`CredentialOf` 调用点必须限定在 `internal/redfish` 与 `internal/ipmi`；新增 grep 门禁（见 §10） |
| **M3-R-04** | BMC 返回的 JSON/日志内容携带凭据字段或触发 XSS | 响应/前端/日志 | BMC 响应体含敏感字段；前端用 innerHTML 渲染 BMC 字符串 | 中 | 响应体不进日志；前端一律 `textContent`/`html/template` 自动转义渲染 BMC 字段（类比 SOL `appendSol`）；不把 BMC 字符串拼入日志 |
| **M3-R-05** | 虚拟介质/固件接受外部 `image_uri` 被构造为 SSRF/内网探测 | 内网资源 | 攻击者提交指向内网的 `image_uri` | 中 | `image_uri` 仅作为**下发到 BMC 的挂载指令字符串**，由 BMC 去拉取；本工具**不代 BMC 发起对该 URI 的取回请求**，故不构成本机 SSRF；但仍限制协议为 `http/https` 且前端仅作展示（不在本机解析该 URI）；M5 可加白名单 |
| **M3-R-06** | 厂商路径/字段差异导致解析失败或误判 | 读数/日志/库存展示 | 非预期厂商 JSON 结构 | 中 | Profile 钩子抽取函数做容错（缺字段→空/`na`，不 panic）；多厂商样本单测（DMTF/Sushy/Dell/HPE/华为/iBMC 等） |
| **M3-R-07** | 高危写动作（断电/挂载/卸载/升级）误触发导致业务中断 | 目标服务器断电/数据损坏 | 二次确认被绕过 | 中 | 复用 `confirm_dialog` 二次确认（确认 POST 与执行 POST 分离，确认态不立即执行）；E-32/36/37/40 统一走 `#dialog-slot` |
| **M3-R-08** | `http.Client` 无超时导致 goroutine 悬挂 | 进程资源 | BMC 不响应且不关闭连接 | 中 | `http.Client{Timeout}` 固定（§3.2）；重试上限 + 退避；`context` 随请求生命周期 |

> **security-engineer 复核清单（DEC-M3-04 强制）**：确认 M3-R-01~M3-03 的凭据路径、`clear` 时机、认证头构造、日志口径、`CredentialOf`/`Decrypt` 调用边界；确认 M3-R-02 的 BMC 目标白名单（仅资产库内 `bmc_ip`）；复核 M3-R-05 的 `image_uri` 不外发本机请求。#10 安全门禁须将 M3 凭据路径作为重点项。

### 9.2 测试用例（架构级，正常/边界/异常/权限/并发）

| 编号 | 类型 | 用例 | 期望 |
|---|---|---|---|
| MTC-01 | 正常 | `fakeClient`(scenario=ok) 模拟发现成功 | `DiscoveryResult.Status=ok`，Systems/Chassis 非空，无真机 |
| MTC-02 | 正常 | `fakeClient` 模拟电源 on/off/cycle 成功 | `PowerResult{Status:ok}` + 当前电源态 |
| MTC-03 | 异常 | Basic Auth 失败（401）→ T-63 | 200+Toast(T-63)；`clear` 已执行；日志无 username/口令 |
| MTC-04 | 异常 | 连接不可达 / 超时 | T-62 / T-64（200+Toast，D-05） |
| MTC-05 | 权限 | E-32/33/36/37/40 不带/带错 CSRF | 403，零 BMC 出向，T-11 |
| MTC-06 | 权限 | 非 Redfish 资产访问 E-30 | T-60（200+Toast，D-05） |
| MTC-07 | 权限 | 资产无凭据访问 E-31 | T-61（200+Toast）；不发起 BMC 连接 |
| MTC-08 | 权限 | 非法 Host / GET 写 E-32 | 400 / 405（入口层拒绝，M1 一致） |
| MTC-09 | 安全 | grep 全仓/响应/日志：无 `password`/`password_enc`/`username 值`/密钥 | AC-A04 同口径，M3 无新增泄露点 |
| MTC-10 | 安全 | `CredentialOf`/`cipher.Decrypt` 调用点仅限 `internal/redfish`+`internal/ipmi` | 静态扫描命中即 FAIL |
| MTC-11 | 边界 | BMC 返回 404 资源（如不支持 VirtualMedia）→ T-66 | 200+Toast，不重试 |
| MTC-12 | 边界 | 厂商 JSON 缺字段 → 归一化为空/`na`，不 panic | 解析容错通过 |
| MTC-13 | 异常 | 运行期 panic | 500 + C-19 脱敏页，无堆栈/口令泄露 |
| MTC-14 | 合规 | `go version -m` + `check_licenses.sh` + `go vet` + `go test` | 无新增依赖、CGO_ENABLED=0、无 GPL、全过 |
| MTC-15 | 正常 | sushy-tools 虚拟 BMC + DMTF mockup 集成验证 | 真实 REST 跑 E-30~E-40（补 MTC-01~04 剩余真机部分，约 90% 覆盖） |

### 9.3 回滚方案（四层，承接 M1 §13.3 / M2 §9.3）

| 层 | 变更内容 | 回退方式 | 关键点 |
|---|---|---|---|
| 代码 | `internal/redfish/**`、`web` 新增 E-30~E-40、`main.go` 装配 | 版本库回退到 M2 提交；重跑 `build.sh` 出旧二进制 | **不涉及数据库对象**（§6） |
| 依赖 | 无（`go.mod` 不变，零新增依赖） | — | 与 M1 §12.5 一致 |
| 配置 | 无新增环境变量（沿用 M1） | — | — |
| 静态资源 | `templates` 新增 Redfish 片段（经 `sync_static` 镜像） | 删除镜像后重跑 `sync_static` | 镜像为 GENERATED |

### 9.4 可判定验收标准（架构侧）

| 编号 | 判定命令/动作 | 通过条件 |
|---|---|---|
| AC-M01 | `go version -m oob-m1.exe` | 含 `CGO_ENABLED=0`、**无新增 redfish 外部依赖**、无 GPL |
| AC-M02 | grep 全仓响应/日志/`CredentialOf`/`Decrypt` 调用点 | 无泄露点；`Decrypt`/`CredentialOf` 仅 `internal/redfish`+`internal/ipmi` |
| AC-M03 | `fakeClient` 单测（MTC-01~04/08/09/11/12） | 90% 功能无真机可验证、全过 |
| AC-M04 | CSRF/Host/非 Redfish/无凭据 四组请求 | 403 / 拒绝 / T-60 / T-61，且零 BMC 出向 |
| AC-M05 | sushy-tools 集成（MTC-15） | E-30~E-40 全通，覆盖发现/电源/温度/日志/库存/虚拟介质/固件 |
| AC-M06 | `scripts/build.sh` 全链路 | sync_static→check_ddl_sync（无变更）→check_no_cdn→check_licenses→go mod verify→go vet→go test -count=1→CGO_ENABLED=0 build→go version -m |

---

## 10. 验证命令汇总（实施期，交 #7/#9/#10）

```bash
# ① 唯一构建入口（含 M3 零新增依赖断言 + 零 schema 变更断言）
scripts/build.sh

# ② 契约/单测（fakeClient 覆盖 90%）
go test ./internal/redfish/... -count=1     # 发现/电源/温度/日志/库存/虚拟介质/固件 解析与归一化无真机
go test ./internal/web/... -count=1         # E-30~E-40 状态码/头/片段根 id/错误码

# ③ 凭据路径静态扫描（MTC-10）：Decrypt/CredentialOf 调用点仅限 internal/redfish + internal/ipmi
grep -rEn "cipher\.Decrypt|store\.CredentialOf" backend/internal --include='*.go' \
  | grep -vE "internal/(redfish|ipmi)/" && echo "FAIL: 凭据调用越界" || echo "OK: 凭据调用边界合规"

# ④ sushy-tools + DMTF mockup 集成验证（补剩余真机部分，详见 16_m3_api_contract.md §9）
#   启动 sushy-tools 虚拟 BMC（监听 443/https，Redfish 标准根）
#   在 M3 程序中录入该仿真 BMC 资产（protocol=Redfish, bmc_ip=127.0.0.1, port=443, 账号/口令=样例）
#   经真实 REST 跑 E-30~E-40，断言发现/读数/日志/库存/虚拟介质/固件全通
```

---

## 11. 与 M1/M2 基线的一致性声明（无冲突）

1. **监听/认证/Host/CSRF/D-05**：M3 完全复用 M1 中间件与铁律，无新增认证概念（DEC-M3-04）。
2. **凭据只写不可读**：M3 复用的 `CredentialOf` 是**内部只读投影**，限定 `internal/redfish`（与 `internal/ipmi` 并列），不进入 `AssetView`/web，符合 M1 §9.2「单向凭据」。
3. **脱敏红线**：M3 明文口令 `clear` 时机（构造认证头后即 clear）、日志口径、`Message`/`ImageURI` 展示边界，与 M1 §1.6/§14.2、M2 §4.3 一致。
4. **单文件/CGO/许可证**：M3 零新增 Go 依赖、纯 stdlib，**强化**了 M1 DEC-05/§12 红线（无任何外部库，更无 GPL 风险）。
5. **前端真源/sync_static/无 CDN/无内联 script/无 setInterval/片段根 id/4 挂载点**：M3 前端片段（Redfish 控制台/发现树/电源/温度/日志/库存/虚拟介质/固件）遵循 M1 D-01 与 §4.1；虚拟介质状态用 htmx 原生 `every 5s` 轮询（非自有 setInterval，豁免同 htmx.min.js）。
6. **零 schema 变更**：M3 不改 `user_version`/DDL，与 M1 §15、17_m3_data_model.md 字段约束无冲突。
7. **与 M2 一致性**：M3 的 `internal/redfish` 包结构（Client 接口 / fakeClient / realClient / Service / clientForTest 缝）、web 层 precheck / 二次确认 / D-05 / CSRF 双通道 / 错误码映射（T-60~T-69 对应 M2 的 T-50~T-58），均与 M2 范本逐条对齐；RED 子树 `/assets/:id/redfish` 与 IPMI 子树 `/assets/:id/ipmi` 平行隔离。

> 结论：**M3 设计与 M1/M2 冻结基线零冲突**。唯一需主理人/security-engineer 关注的是 DEC-M3-04 的凭据出向面扩大（M3-R-01~M3-03），已在 §9 作为强制复核项落实。
