# M5 厂商适配 + 批量编排 + 审计 · 接口契约（27_m5_api_contract）· v1.0 定稿

> 阶段：M5（厂商 Profile / 批量编排流水线 / 审计日志）　|　配套架构：`25_m5_architecture.md`（DEC-M5-01~09）　|　配套数据模型：`26_m5_data_model.md v1.1`　|　需求基线：`24_m5_prd.md`
> 风格与 `05_m1_api_contract.md` / `12_m2_api_contract.md` / `16_m3_api_contract.md` / `21_m4_api_contract.md` 对齐；**本文件只产出契约，不改任何代码；不执行 `go get`；零新增 Go 依赖；schema 变更仅限新增 `audit_logs` 单表（002 迁移，1→2）**。
> 架构 `DEC-M5-01~09` 为强制遵循项。本文采用「**等价 Markdown 接口契约**」（沿用 M1 §16.2 / M2 / M3 / M4 裁定），逐端点给出 METHOD / 路径 / 请求字段 / 响应片段根 id / 成功与失败行为 / 错误码 / 是否二次确认 / htmx 头。
> 撰写角色：首席架构师（高见远）　|　执行模式：严格模式（命中 HARD_GATES：审计日志表、厂商默认账号、批量放大、migrate 泛化、脱敏、无登录/RBAC 边界；并入 #44 安全门禁）。

---

## 0. 文档控制与依据

> **【P0 收口回填声明 · 2026-11-13】** 本文已按**已上线代码**重锁实现基线。裁定口径：**代码为事实真源，文档为设计意图，冲突处以代码为准**（见 `docs/28_m5_delivery_report.md §6`）。
> - 现行端点：`backend/internal/web/router.go:225-248` 共 **19 条**，见 §5.1；现行文案：`backend/internal/web/texts.go:97-117` 共 **11 条错误码 + 7 条成功文案**，见 §7 / §8。
> - **§1~§4、§6、§9 中凡涉及 `isWriteMethod` 重构、除 E-70 外全 POST、服务端二次确认 `confirm` 分支、构建期路由覆盖断言单测、`E-70~E-85` 端点编号的表述，均为 PRD 阶段设计意图、未实现**；实现采用 `middleware.go` 的 `m5WritePath` 精确路径判定 + `methodGuard` + `csrfGuard` 双通道。一律以 §5.1 / §7 / §8 为准。

### 0.1 版本与形态

- M5 实现基线（**以代码为事实真源**）：`backend/internal/web/router.go:225-248` 共 **19 条路由**，分属 `/profile`（单数）、`/batch`、`/audit` 三子树；见 §5.1。
- M5 业务错误码 **T-90~T-100（11 条）**、成功文案 **OK-M5-01~07（7 条）**，逐字锁定于 `backend/internal/web/texts.go:97-117`；见 §7 / §8。
- **M5 无任何独立协议监听面**（不同于 M4 的 PXE DHCP/TFTP/HTTP 数据面）：M5 全部端点经主 `Gin` Router 走 `127.0.0.1:8080`，不引入新 listener、不占额外端口（DEC-M5-05 / PRD BR-M5-12）。§6 专述此差异。
- **本文件是 M5 端点 / 错误码 / 成功文案的唯一权威锁定**（2026-11-13 P0 收口按已上线代码回填）。`25_m5_architecture.md §9.1` 的 `E-70~E-86` / `T-90~T-106` 及本文旧稿的 `E-70~E-85（16）/ T-90~T-99（10）/ OK-M5-01~09` 均为 **PRD 阶段设计意图，已废弃**。冲突处以代码为准，详见 §5.1 / §7 / §8 与 `docs/28_m5_delivery_report.md §6`。

### 0.2 依据与不可推翻项（M1/M2/M3/M4 冻结基线 + M5 裁决）

- **D-05 铁律**（Web 管理面）：业务失败 = 200 + 片段/Toast，绝不 4xx；仅 CSRF/Host/方法/系统错误用 4xx/5xx（继承 M1/M4）。
- **CSRF 双通道**（头 `X-CSRF-Token` 优先 + 表单 `csrf_token` 兜底；DEC-M5-05 沿用 M1 DEC-03）；写操作全 POST。
- **脱敏红线**：`password`/`password_enc`/`username 值`/主密钥/KEK/age passphrase/CSRF token/请求体/堆栈 不出现于任何响应/日志/CSV/health/错误；`detail_masked` 仅结构化掩码对象（复用 M1 §14.2 + `04 §8`）。
- **片段边界**：4 固定挂载点（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）在 `#main` 之外；片段唯一根 + 稳定 id；禁内联 `<script>`；M5 业务片段统一 `HX-Reswap: outerHTML`（§4.2）。
- **凭据边界**：凭据只在 `internal/ipmi`/`internal/redfish` 内部现形；**M5 编排层（`internal/pipeline`）与 Profile 层（`internal/profile`）零 `Decrypt`/`CredentialOf` 调用点**（DEC-M5-02/03 / PRD BR-M5-10 / MTC-10）。
- **结构化 actor 模型（DEC-M5-01 / A-M5-01 已闭环）**：审计 `actor_type`/`actor_id` **永远服务端派生**（M5 恒 `unauthenticated-local` / `local-single-tenant`），**绝不取客户端字段**；PRD §5.3 早先「自由文本 actor≤64」草稿被否决；未来登录阶段（未排期，不属 M6，见 A-M5-13）仅填 `session` 实现零 schema 迁移。
- **单表范围（DEC-M5-02）**：M5 仅新增 `audit_logs` 一张表（002 迁移 1→2）；厂商 Profile 为 stdlib `encoding/json` 文件（`<data>/profiles/vendorprofiles.json`），批量编排任务态进程内（不建流水线表）。
- **Web 扩展形态（DEC-M5-05/06，实现口径）**：`web.New` 五参冻结不变；`SetPipeline`/`SetAudit`/`SetProfileRegistry` 独立 setter 直接接具体类型（未采用窄接口）；`/profile`（单数）、`/batch`、`/audit` 三子树共 19 条路由复用既有守卫链；守卫保留 `isWritePath` + `m5WritePath(p)` 精确判定，**未实现** `isWriteMethod` 重构与构建期路由覆盖断言单测。

### 0.3 本文不包含

- 厂商 Profile 的 YAML/JSON 字段细节（PRD §5.2 / 数据模型 §4.2 已定）；批量编排引擎内部（状态机/RetryPolicy，架构 §3）；审计 sink 实现（架构 §4）；具体 DDL/迁移 SQL（数据模型 §4.4 / 架构 §7）。
- 不定义对外协议监听线格式（M5 无数据面）。

---

## 1. 全局契约（M5 一律沿用 M1/M2/M3/M4）

### 1.1 三类统一返回体（M1 §1.1）

| 类型 | Content-Type | 适用 |
|---|---|---|
| HTML 整页 / 片段 | `text/html; charset=utf-8` | E-70（控制台整页/主区）、E-71~E-85 全部片段 |
| SSE 流 | `text/event-stream` | **无**（M5 无 SSE；进度展示用 htmx 原生轮询 `hx-trigger="every 5s"`，见 §4.3） |
| JSON | `application/json` | **无**（M5 不新增 JSON 端点；保留 M1 仅 `/health`） |

### 1.2 统一安全响应头（所有 Web 面响应，无例外，M1 §1.2）

`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`Cache-Control: no-store`、`X-Frame-Options: DENY`、`Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`。

> 所有 E-70~E-85 片段响应同样下发上述安全头（含 `no-store`）。

### 1.3 请求侧守卫（M1 §1.3，M5 复用 + 扩展）

| 端点 | 守卫 |
|---|---|
| E-70（GET `/batch`） | Host 白名单（唯一 GET） |
| E-71~E-85（POST） | Host 精确白名单 + CSRF 双通道 + 方法（仅 POST，经 `m5WritePath` 精确判定） |

> **写方法判定口径（回填更正 · 2026-11-14）**：本节旧稿曾描述「`isWritePath(path)` 改为 `isWriteMethod(method)` 的重构」与「新增构建期路由覆盖断言单测，断言 `/batch`、`/audit`、`/profiles` 子树命中写方法判定」。**两句均与代码不符，现更正为实际实现**：
>
> 1. **`isWriteMethod` 重构未采用**。代码保留 `isWritePath(path)` + M5 专用的 `m5WritePath(p)`：`m5WriteExactPaths`（`/profile/bind`、`/audit/export`、`/audit/retention`）逐个精确匹配，`m5WritePath` 以「前缀 + 后缀」判定（`/batch/` × `cancel|retry|skip`、`/profile/` × `update|delete|oem/preview`）。原因：`/profile` 与 `/batch` 是 GET 列表 / POST 创建**双语义路径**，按方法一刀切会把读端点误判成写端点。
> 2. **构建期路由覆盖断言已实现**（R-P1-05，2026-11-14）：`TestRouteCoverage_M5Endpoints`（`web_test.go:1704`）遍历 `engine.Routes()`，断言 M5 三子树**恰好 19 条**、必含 `POST /batch/:id/retry|skip`、**不得含**已废弃的 `/batch/pipelines`、`/profiles`、`/audit/logs`；失败时打印实际清单。另有 `TestAudit_NoMutationRoutes`（`web_test.go:1762`）断言 `/audit` 子树**不存在** `DELETE`/`PUT`/`PATCH` 路由（append-only 的架构级钉死）。
> 3. **`/profiles` 这个前缀在代码中不存在**（真实为单数 `/profile`），旧稿此处的复数写法属 PRD 阶段残留，已一并更正。

### 1.4 状态码矩阵（M1 §1.4 + M5 补充）

| 场景 | HTTP | 响应体 | htmx 头 |
|---|---|---|---|
| 成功 GET 控制台（E-70） | 200 | 整页/主区片段 | 默认（可 `HX-Push-Url: /batch`） |
| 成功写 / 成功只读刷新（E-71~E-85） | 200 | 目标片段（+ OOB Toast） | `HX-Retarget` + `HX-Reswap: outerHTML`（§4.2） |
| **业务/操作失败**（T-90~T-100 / T-12） | **200** | 固定文案 Toast 或带错误片段 | `HX-Retarget: #toast-stack` + `HX-Reswap: beforeend` |
| 高危写二次确认（E-71/E-72/E-73/E-74/E-81/E-83/E-85） | **200** | 确认对话框片段 | `HX-Retarget: #dialog-slot` + `HX-Reswap: outerHTML` |
| CSRF 失败 | 403 | 最小 Toast(T-11) | `#toast-stack` + `beforeend` |
| 非法 Host / 畸形请求 | 400 | 最小错误片段(T-11) | `#toast-stack` + `beforeend` |
| 方法不允许（GET 写 E-71~E-85） | 405 | 最小错误片段(T-11) | `#toast-stack` + `beforeend` |
| 未预期内部错误 | 500 | C-19 脱敏页 / Toast(T-22) | `#toast-stack` + `HX-Trigger` |
| 启动致命失败 | —（不监听） | stdout | T-20/21/23/24/42/43（M1 同） |

### 1.5 错误码体系（M1 §1.5 复用 + M5 新增）

- 对外文案 `T-xx`，模板化、**零插值**（不回显任何用户输入值：节点组名/规模数字/厂商名/Profile 文件名/actor 文本/路径/BMC 原文一律不进 Toast）。
- 内部日志：Web 面复用 `E-CSRF`/`E-HOST`/`E-METHOD`/`E-INTERNAL`；M5 新增 `E-M5-*`（如 `E-M5-PIPELINE`/`E-M5-PROFILE`/`E-M5-AUDIT`），仅记 `action`/`result`/`code`/`duration_ms`/脱敏计数。
- M5 复用 M1 `T-11`（CSRF/Host/方法）、`T-12`（资产/目标不存在）、`T-22`（通用脱敏）、`T-41`（重复提交）；M4 `T-70`（服务未启用，仅 M4 数据面口径，M5 不沿用其语义）、`T-82`（能力未就绪/通道失败，批量编排经 M1~M4 通道失败时归一）。
- M5 新增 `T-90~T-100`（11 条，业务/操作层，200+Toast），完整固定文案见 §7。

---

## 2. 两面失败语义（D-05 适用边界，DEC-M5-02 / PRD §2.3）

### 2.1 Web 管理面（E-70~E-85，走 `127.0.0.1:8080`）

继承 M1 全部守卫（Host 精确白名单 + CSRF 双通道 + 写操作全 POST + D-05）。**业务/操作失败一律 200 + 固定文案 Toast，绝不 4xx**；只有 CSRF(403)/Host(400)/方法(405)/系统(500) 用 4xx/5xx。成功 = 200 + `OK-M5-xx` Toast + 片段刷新。

### 2.2 M5 无独立数据面（对比 M4）

M4 的 PXE DHCP/TFTP/HTTP 是**独立协议监听**，不占 E- 编号、不走 Web 守卫。M5 **不存在此类数据面**：厂商 Profile 加载、批量编排执行（经 M1~M4 既有 `internal/ipmi`/`internal/redfish`/`internal/pxe` 通道）、审计写入全部在进程内完成，仅通过 Web 管理面端点暴露。因此 **M5 不定义 §6 之外的任何协议路径**；所有交互均经 E-70~E-85 的 Web 守卫（§6 详述）。

---

## 3. CSRF 双通道与 D-05 落地（M5 细则）

### 3.1 token 模型（继承 DEC-03）

进程级单 token（M1 已在 `web.App.csrf` 内存态）；M5 所有 POST 端点复用同一 `X-CSRF-Token` 头 + 表单 `csrf_token` 兜底；含写表单/写按钮的 M5 片段重渲染必重新下发 token。E-70 控制台 GET 不校验（但仍下发 `csrf_token` 隐藏字段供后续 POST）。

### 3.2 M5 端点 CSRF 落地对照

| 端点 | 通道 | 失败表现 |
|---|---|---|
| E-71~E-85 POST | 头优先 → 表单兜底 | 403 + T-11 Toast（M1 一致） |
| E-70 GET | 不校验（GET） | — |

### 3.3 D-05 落地（M5）

```
业务/操作失败（T-90~T-100 / T-12）→ 200 + 固定文案 Toast
  HX-Retarget: #toast-stack
  HX-Reswap:   beforeend
  （Toast 零插值：不回显节点组名/规模/厂商名/Profile 文件名/actor 文本）

高危写二次确认（E-71 创建 / E-72 执行 / E-73 重试 / E-74 跳过 / E-81 编辑 / E-83 导出 / E-85 取消）→ 200 + 确认对话框片段
  HX-Retarget: #dialog-slot
  HX-Reswap:   outerHTML
  （确认片段展示规模/暴露面摘要，但绝不插值用户输入值到 Toast；确认 POST 带 confirm=1 才执行）

成功写 / 成功只读刷新 → 200 + 目标片段（outerHTML）+ OOB Toast(OK-M5-xx)
  HX-Retarget: <目标根 id>
  HX-Reswap:   outerHTML
  HX-Trigger:  {"showToast":{"level":"success","message":"<OK-M5-xx 固定文案>"}}
  （高危确认成功后附 OOB 清空 #dialog-slot）

安全边界失败（CSRF/Host/方法）→ 403 / 400 / 405 + 最小 Toast(T-11)
  HX-Retarget: #toast-stack
  HX-Reswap:   beforeend

系统级失败 → 500 + C-19 级脱敏页 / Toast(T-22)
  HX-Retarget: #toast-stack
  HX-Trigger:  {"showToast":{...T-22...}}
```

### 3.4 二次确认契约（高危写）

| 端点 | 高危判定 | 首次 POST | 确认 POST |
|---|---|---|---|
| E-71 | 创建批量流水线（扇出多资产高危动作） | `confirm!=1` → 200 + `#dialog-slot` 确认片段（展示节点组规模/阶段集/规模副作用警示） | `confirm=1` → 创建 + 启动 |
| E-72 | 执行流水线（实际下发重启/装机到多台） | `confirm!=1` → 200 + `#dialog-slot` 确认片段 | `confirm=1` → 执行 |
| E-73 | 失败节点重试（单节点重跑阶段） | `confirm!=1` → 200 + `#dialog-slot` | `confirm=1` → 重试 |
| E-74 | 失败节点跳过 | `confirm!=1` → 200 + `#dialog-slot` | `confirm=1` → 跳过 |
| E-81 | 编辑厂商 Profile（绝不含真实口令） | `confirm!=1` → 200 + `#dialog-slot` | `confirm=1` → 保存 |
| E-83 | 导出审计报表（脱敏） | `confirm!=1` → 200 + `#dialog-slot` | `confirm=1` → 生成报表 |
| E-85 | 取消流水线（终止多资产编排） | `confirm!=1` → 200 + `#dialog-slot` | `confirm=1` → 取消 |

> 二次确认锁 + 按钮禁用 + 后端幂等兜底（对齐 M4 EX-PXE-25）：重复创建/执行/重试/导出不产生双创建/双执行。

---

## 4. htmx 响应头与片段约定（M5 补充）

### 4.1 片段边界与根 id（继承 D-01 / M1 §4.1）

| 片段根 id | 归属端点 | 说明 |
|---|---|---|
| `#batch-console` | E-70 | 批量编排控制台主区（节点组管理区、流水线创建/列表区、进度时间线、重试/跳过/取消），整页态为 `<html>` |
| `#batch-nodes` | E-77 | 节点组管理区（资产选择/组织/校验结果） |
| `#profiles` | E-78 / E-79 / E-80 / E-81 | 厂商 Profile 列表/查看/校验/编辑区 |
| `#audit-logs` | E-82 / E-83 | 审计日志查询/导出报表区 |
| `#audit-stats` | E-84 | 审计统计区 |
| `#dialog-slot` | E-71/E-72/E-73/E-74/E-81/E-83/E-85 二次确认 | 固定挂载点（`#main` 之外），沿用 M1 |
| `#toast-stack` | 全部失败/成功 Toast | 固定挂载点（`#main` 之外），沿用 M1 |

- 上述片段**唯一根 + 稳定 id**；`#dialog-slot`/`#toast-stack` 等固定挂载点仍在 `#main` 之外。
- 禁止内联 `<script>`；进度刷新由 htmx 原生 `hx-trigger="every 5s"` 驱动（见 §4.3）。

### 4.2 片段统一 `HX-Reswap: outerHTML`（延续 M1 BUG-02 / M3 / M4 §4.2）

- M5 **全部业务片段**的片段根 id 与 `HX-Retarget` 目标区域**同名**（如 `HX-Retarget: #audit-logs` + 片段根 `<div id="audit-logs">`）。用 `innerHTML` 会产生嵌套重复 id；尤其 `#batch-console` / `#audit-logs` 自带 htmx 轮询节点，用 `innerHTML` 会叠加双层轮询节点。故**统一 `HX-Reswap: outerHTML` 整体替换**。
- **唯一例外**：追加型 Toast 用 `HX-Retarget: #toast-stack` + `HX-Reswap: beforeend`（Toast 是追加而非替换根）。安全边界 `reject()` 的最小 Toast 亦为 `beforeend`（M1 冻结）。
- 二次确认片段：`HX-Retarget: #dialog-slot` + `HX-Reswap: outerHTML`；确认成功后 OOB 清空对话框 `<div id="dialog-slot" hx-swap-oob="true"></div>`（M3 `redfishActionSuccess` 范式）。

### 4.3 无自有 `setInterval` + 前端真源/镜像同步

- **禁止自有 `setInterval` 自动触发**（`scripts/sync_static.sh` 的 `grep -RIn 'setInterval'` 门禁）；进度/状态轮询一律用 htmx 原生 `hx-trigger="every 5s"`（E-75 列表轮询、E-76 单流水线进度轮询、E-82 审计查询按需，配 §4.2 的 `outerHTML` 防叠加）。
- 前端唯一真源 `project/frontend/{static,templates}`；镜像 `project/backend/internal/web/{static,templates}` 由 `scripts/sync_static.sh` 生成（**GENERATED，禁止手改**）。M5 新增片段真源：`batch_console.html` / `batch_nodes.html` / `profiles.html` / `audit_logs.html` / `audit_stats.html` / `m5_confirm.html`；`web.NewRenderer()` 的 `fs.Glob(FS,"templates/*.html")` + `ParseFS` 自动收集，无需改 `render.go`。
- 禁 CDN 外链、禁内联 `<script>`（`check_no_cdn.sh`）；自研纯文本应答模板走 `internal/*` 包内 `//go:embed`，不进镜像、非 Web 片段。

### 4.4 htmx 响应头清单

`HX-Retarget` / `HX-Reswap` / `HX-Trigger` / `HX-Push-Url` 同 M1/M2/M3/M4；M5 无 SSE、无 SSE 专属头。E-70 整页导航可用 `HX-Push-Url: /batch`（沿用 M1 整页切换）。

---

## 5. 完整端点契约（实现基线，19 条）

### 5.1 端点总览表（M5 已上线实现基线 · 唯一权威）

> **回填声明（2026-11-13 · P0 收口）**：本表按 `backend/internal/web/router.go:225-245` 逐行重写，取代本文旧稿的 E-70~E-85 端点表与 `docs/25_m5_architecture.md §9.1` 的编号估算。`/profile` 与 `/batch` 均为 **GET(列表) / POST(创建) 双语义路径**；`web.New` 五参冻结，M5 服务经 `SetPipeline` / `SetAudit` / `SetProfileRegistry` 独立 setter 装配。

| # | 方法 | 路径 | handler | 用途 | 片段根 / 响应 | 守卫 |
|---|---|---|---|---|---|---|
| 1 | GET | `/profile` | `handleProfileList` | 厂商 Profile 列表 | `#profile-list` | Host |
| 2 | GET | `/profile/templates` | `handleProfileForm` | 新建 Profile 表单 | `#profile-form` | Host |
| 3 | GET | `/profile/:name` | `handleProfileView` | 查看单个 Profile | `#profile-view` | Host |
| 4 | POST | `/profile` | `handleProfileCreate` | 创建 Profile | Toast（`HX-Trigger`） | Host+CSRF |
| 5 | POST | `/profile/:name/update` | `handleProfileUpdate` | 更新 Profile | Toast | Host+CSRF+方法(405) |
| 6 | POST | `/profile/:name/delete` | `handleProfileDelete` | 删除 Profile | Toast | Host+CSRF+方法(405) |
| 7 | POST | `/profile/bind` | `handleProfileBind` | 绑定 vendor→Profile | Toast | Host+CSRF+方法(405) |
| 8 | POST | `/profile/:name/oem/preview` | `handleProfileOEMPreview` | OEM 命令只读预览（不执行 BMC） | `#profile-oem-preview` | Host+CSRF+方法(405) |
| 9 | GET | `/batch` | `handleBatchList` | 批量任务列表 | `#batch-list` | Host |
| 10 | GET | `/batch/:id` | `handleBatchDetail` | 任务详情 | `#batch-detail` | Host |
| 11 | GET | `/batch/:id/items` | `handleBatchItems` | 任务明细轮询片段 | `#batch-items` | Host |
| 12 | POST | `/batch` | `handleBatchCreate` | 创建批量任务（**高危动作需 `confirm=1`**，见 §5.1.1） | Toast（`HX-Trigger`）／确认时 `#dialog-slot` | Host+CSRF+**二次确认** |
| 13 | POST | `/batch/:id/cancel` | `handleBatchCancel` | 取消任务 | Toast | Host+CSRF+方法(405) |
| 14 | POST | `/batch/:id/retry` | `handleBatchRetry` | **任务级重试**：仅重跑失败项（**需 `confirm=1`**） | Toast（`OK-M5-06`）／确认时 `#dialog-slot` | Host+CSRF+方法(405)+**二次确认** |
| 15 | POST | `/batch/:id/skip` | `handleBatchSkip` | **任务级跳过**：失败项置跳过（**需 `confirm=1`**） | Toast（`OK-M5-07`）／确认时 `#dialog-slot` | Host+CSRF+方法(405)+**二次确认** |
| 16 | GET | `/audit` | `handleAuditPage` | 审计查询页 | `#audit-query` | Host |
| 17 | GET | `/audit/:id` | `handleAuditEvent` | 单条审计事件详情 | `#audit-result` | Host |
| 18 | POST | `/audit/export` | `handleAuditExport` | CSV 导出（12 列白名单，attachment） | 文件下载 | Host+CSRF+方法(405) |
| 19 | POST | `/audit/retention` | `handleAuditRetention` | 保留策略 30–1825 天（仅计数，不删行） | Toast | Host+CSRF+方法(405) |

#### 5.1.1 高危动作的服务端二次确认双闸（R-P1-01）

> **补入日期 2026-11-14**：P0 收口时 M5 的确认**只在浏览器端**（`hx-confirm`），且 `POST /batch` 连 `hx-confirm` 都没有，而 M2/M3/M4 全部高危 POST 都是服务端 `confirm=1` 双闸 —— 属相对基线**能力回退（fail-open）**。经裁定 R-P1-01 补齐。

- **高危动作集合** = `power-off`、`pxe-once`（单点声明于 `handler_pipeline.go` 的 `highRiskBatchActions`）。`power-on` / `probe` 属低危，无 `confirm` 直接执行。
- **闸门位置**：`handleBatchCreate` 在 `asset_ids` / `action` 校验**之后**判闸 —— 故 T-91 / T-92 的语义不变，不会因缺 confirm 被抢先返回。
- **无 `confirm=1` 时**：渲染 `batch_confirm.html` 到 `#dialog-slot`（200 + `HX-Retarget` / `HX-Reswap`），**零建单、零 `result=ok` 审计**。片段含：动作、目标节点数、资产 ID 摘要（>10 台显示前 10 + `等 N 台`，N 取**目标总台数**）、确认表单（隐藏域 `csrf_token` / `confirm=1`，create 另带 `action` / `asset_ids` / `note`）、取消按钮。
- **`/batch/:id/retry` / `/batch/:id/skip`** 同样双闸 —— 重跑等价于再次批量断电 / 装机，属高危。
- **不补双闸的写端点（显式降级）**：`/batch/:id/cancel`、`/profile/:name/delete`、`/audit/retention` 保留 `hx-confirm`。理由：三者均**不放大规模副作用**（cancel 为失败安全方向、delete / retention 为可重建的配置类操作）。须写入上线放行书「已知偏差」。

#### 5.1.2 任务级 retry / skip 的状态口径（R-P1-02）

> 与「任务已终态 → T-94」的字面口径存在冲突，现按**可用性优先**明确如下（这是实现口径，非设计遗漏）。

| 任务状态 | retry / skip 行为 |
|---|---|
| 存在失败项、且无执行在飞 | **允许**（这是唯一有价值的场景） |
| 执行中 / 重试在飞（`job.active`） | `T-98`（幂等闸：不双入队） |
| **已取消** | `T-94` |
| 已完成但**已无失败项** | `T-98` |
| 任务不存在 | `T-93` |

> **为何不把「已完成」一律判 T-94**：`finishJob` 在全部项结束后一律置 `completed`，而「有失败项」正是 retry / skip 唯一的使用场景 —— 若 `completed` 即拒绝，这两个端点在真实业务里**永远不会可用**。故「已完成 + 仍存在失败项」放行。

| 编号说明 | 内容 |
|---|---|
| 路由总数 | **19 条**（`router.go:225-248`） |
| 代码注释内的 `E-87` / `E-88` | 仅为 `router.go` 注释里的**局部序号**，**不构成契约**；契约标识一律以「方法 + 路径」为准（P0 收口已判定 `E-70~E-86` 为 PRD 阶段估算并废弃） |


> **守卫实现口径（代码事实）**：`methodGuard` 仅对 `m5WriteExactPaths`（`/profile/bind`、`/audit/export`、`/audit/retention`）与 `m5WritePath(p)` 前后缀匹配的纯写端点要求仅 POST，否则 405；`m5WritePath` 的 `/batch/` 分支覆盖 `cancel` / `retry` / `skip` 三个后缀。`csrfGuard` 对**所有**非 GET/HEAD/OPTIONS 校验双通道 CSRF（`X-CSRF-Token` 头优先、表单 `csrf_token` 兜底），失败 → 403 + T-11 + `HX-Retarget: #toast-stack`。**已实现**服务端二次确认 `confirm` 分支（R-P1-01，见 §5.1.1，覆盖 `POST /batch`、`/batch/:id/retry`、`/batch/:id/skip`）。DEC-M5-06 的 `isWriteMethod(method)` 重构仍未采用（保留 `m5WritePath` 精确判定），构建期路由覆盖断言由 `TestRouteCoverage_M5Endpoints` 承担（R-P1-05）。
>
> **端点红线（继承 M1~M4）**：① 响应体 / CSV / health / 日志绝不出现 `password` / `password_enc` / `username 值` / 主密钥 / 密文 / CSRF token / 请求体 / 堆栈；② 审计 ViewModel 与 CSV 导出不暴露 `prev_hash` / `hash` 防篡改链字段；③ 固定文案零插值；④ Host 精确白名单；⑤ D-05：业务失败一律 **200 + 固定文案 Toast**，仅 CSRF(403) / Host(400) / 方法(405) / 系统(500) 用 4xx/5xx；⑥ 片段根 id 唯一、`HX-Reswap: outerHTML`；⑦ M5 不新增对外监听面，全部走 `127.0.0.1:8080` 主 Web；⑧ `audit_logs` append-only，无 `UPDATE` / `DELETE` 路由。

### 5.2 逐端点契约卡（PRD 阶段设计意图 · 非实现基线）

> **⚠️ 本节为历史设计稿，不得据此开发或验收**：以下 E-70~E-85 契约卡中的端点路径（`/batch/pipelines`、`/batch/nodes`、`/profiles`、`/audit/logs`、`/audit/stats`）、HTTP 方法（除 E-70 外全 POST）、二次确认 `confirm!=1` 分支、`pipelineOps` / `auditOps` / `registryOps` 窄接口，均与已上线实现不符。**实现基线以 §5.1 为准，错误码以 §7 为准，成功文案以 §8 为准**。保留本节仅供追溯 PRD 设计意图与变更比对；若要收敛到本节设计，须走需求变更单并回归 M1~M4 全量契约测试。

#### E-70 `GET /batch` — 批量编排控制台

- 请求：无业务参数；Host 白名单；仅 GET。
- 前置：控制台**恒可打开**（即便无节点组/流水线，展示空态与引导）；仅当组件装配出现系统级异常 → 500 / T-22。
- 成功：`200` `text/html`，整页/主区片段（根 `#batch-console` / `<html>`），含：节点组管理区、流水线创建/列表区、进度时间线、重试/跳过/取消（以及主导航并列的「厂商 Profile」「审计」入口）；含 `#dialog-slot`、`csrf_token` 隐藏字段。
- 失败：业务层失败（T-90 仅作内联状态提示，不阻断整页）；系统级 500 → C-19 脱敏页。
- 响应根 id：`#batch-console`（片段态）/ `<html>`（整页态）。二次确认：否。htmx 头：整页导航 `HX-Push-Url: /batch`。
- ViewModel：`BatchConsoleData`（§9）。

#### E-71 `POST /batch/pipelines` — 创建流水线（高危二次确认）

- 请求：`csrf_token`（双通道）；`confirm=1` 才执行；表单字段：`name`、`stage_set`（默认 `重启→PXE 装机→上线校验`，可配置）、`node_group`（资产 id 列表 / 标签 / 分组）、`concurrency`（默认 10）。仅 POST。
- 前置校验（V-M5-01/02/03）：节点组至少 1 资产、协议与凭据齐备（缺 → **T-91**）；并发度 1≤c≤上限（超 → **T-98**）；`pipeline_id` 不存在（创建无需，但重名/幂等 → T-41）。
- 二次确认：首次 POST（`confirm!=1`）不执行，返回 `200` + `#dialog-slot` 确认片段（展示节点组规模、阶段集、规模副作用警示 + 确认/取消）。
- 执行流程（确认 POST）：`pipelineSvc.CreateJob(spec)` → 进程内 `PipelineJob`（DEC-M5-02）；每次阶段跃迁 Emit `audit_logs` 事件（actor 服务端派生、op=pipeline_create/update）；返回 job 视图。
- 成功：`200` + `#batch-console` 片段（`outerHTML`）+ OOB 清空 `#dialog-slot` + `HX-Trigger` 成功 Toast（**OK-M5-01**）；随后前端轮询 E-75/E-76。
- 失败：`200` + 固定文案 Toast（T-90/T-91/T-98/T-99）；幂等兜底：重复点击按幂等处理。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#batch-console`。htmx 头：确认态 `HX-Retarget:#dialog-slot`+`HX-Reswap:outerHTML`；结果态 `HX-Retarget:#batch-console`+`HX-Reswap:outerHTML`；失败态 `#toast-stack`+`beforeend`。
- ViewModel：`PipelineListData` / `BatchConfirmData`。

#### E-72 `POST /batch/pipelines/:id/run` — 执行流水线（高危二次确认）

- 请求：路径 `id`；`csrf_token`；`confirm=1` 才执行；仅 POST。
- 前置：`id` 不存在 → **T-90**；节点组凭据缺失（重校验）→ **T-91**；并发/资源超限 → **T-98**。
- 二次确认：首次 POST → `200` + `#dialog-slot` 确认片段（展示将作用于 N 台资产的高危动作意图 + 规模警示）。
- 执行流程（确认 POST）：`pipelineSvc.Run(id)` → goroutine + errgroup + 信号量并发执行各节点阶段（复用 M1~M4 通道）；单节点失败标记 `failed` 隔离、不阻断其它（BR-M5-05）；阶段跃迁 Emit 审计。
- 成功：`200` + `#batch-console` 片段（`outerHTML`）+ OOB 清空 `#dialog-slot` + Toast（**OK-M5-02**）。
- 失败：编排引擎错误/批量执行异常 → **T-92/T-93**（200 + Toast，脱敏，不回显 BMC 原文/资产名）；部分节点失败 → **T-93**（可重试/跳过）。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#batch-console`。htmx 头同 E-71。
- ViewModel：`PipelineDetailData` / `BatchConfirmData`。

#### E-73 `POST /batch/pipelines/:id/retry` — 失败节点重试（二次确认）

- 请求：路径 `id`；`csrf_token`；`confirm=1` 才执行；仅 POST。
- 前置：`id` 不存在 → **T-90**；无失败节点可重试 → **T-93**（诊断口径）。
- 二次确认：首次 POST → `200` + `#dialog-slot` 确认片段。
- 执行流程（确认 POST）：`pipelineSvc.RetryFailed(id)` → 仅对 `failed` 节点重跑其失败阶段（幂等，BR-M5-06）；Emit 审计（op=pipeline_retry）。
- 成功：`200` + `#batch-console` 片段（`outerHTML`）+ OOB 清空 `#dialog-slot` + Toast（**OK-M5-03**）。
- 失败：`200` + T-90/T-93/T-99。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#batch-console`。htmx 头同 E-71。

#### E-74 `POST /batch/pipelines/:id/skip` — 失败节点跳过（二次确认）

- 请求：路径 `id`；`csrf_token`；`confirm=1` 才执行；仅 POST。
- 二次确认：首次 POST → `200` + `#dialog-slot` 确认片段。
- 执行流程（确认 POST）：`pipelineSvc.SkipFailed(id)` → 标记失败节点 `skipped`、更新进度；Emit 审计（op=pipeline_skip）。
- 成功：`200` + `#batch-console` 片段（`outerHTML`）+ OOB 清空 `#dialog-slot` + Toast（**OK-M5-04**）。
- 失败：`200` + T-90/T-99。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#batch-console`。htmx 头同 E-71。

#### E-75 `POST /batch/pipelines/list` — 流水线列表/状态查看（htmx 轮询）

- 请求：`csrf_token`（双通道）；可选 `status` 过滤；仅 POST。（htmx `hx-trigger="every 5s"` 轮询。）
- 流程：`pipelineSvc.ListJobs()` 返回进程内 `PipelineJob` 快照（状态/进度/各 item 阶段）。
- 成功：`200` + `#batch-console` 片段（`outerHTML`），无 Toast。
- 失败：列表空/已清理 → 按空态渲染（**T-90** 仅作内联提示，不阻断）。
- 响应根 id：`#batch-console`。htmx 头：`HX-Retarget:#batch-console`+`HX-Reswap:outerHTML`（**必须 outerHTML**，防轮询节点叠加）。ViewModel：`PipelineListData`。

#### E-76 `POST /batch/pipelines/:id/status` — 流水线/单节点阶段进度详情（htmx 轮询）

- 请求：路径 `id`；`csrf_token`；仅 POST。（htmx `hx-trigger="every 5s"` 轮询。）
- 流程：`pipelineSvc.JobDetail(id)` 返回阶段枚举时间线（待执行→执行中→成功/失败/跳过/超时/已取消；以 `pxe/task.go` 单调状态机为准）；阶段仅由服务端可观测事件驱动。
- 成功：`200` + `#batch-console` 片段（`outerHTML`），无 Toast。
- 失败：`id` 非法/已清理 → **T-90**（200 + Toast，停止推进）。
- 响应根 id：`#batch-console`。htmx 头：`HX-Retarget:#batch-console`+`HX-Reswap:outerHTML`。ViewModel：`PipelineDetailData`。

#### E-77 `POST /batch/nodes` — 节点组管理（选择/组织/校验）

- 请求：`csrf_token` + 表单：`asset_ids`（显式 id 列表）/ `tags`（标签）/ `group`（分组）。仅 POST。
- 校验（V-M5-01）：组内至少 1 资产、协议与凭据齐备（仅用 `has_credential` 派生布尔判空，**不读凭据内容**）→ 缺 → **T-91**。
- 成功：`200` + `#batch-nodes` 片段（`outerHTML`）+ Toast（**OK-M5-08**）。
- 失败：`200` + T-91（零插值，不回显组名/资产名）。
- 响应根 id：`#batch-nodes`。htmx 头：`HX-Retarget:#batch-nodes`+`HX-Reswap:outerHTML`。ViewModel：`NodeGroupData`。

#### E-78 `POST /profiles` — 厂商 Profile 清单

- 请求：`csrf_token`（双通道）；无业务参数；仅 POST。
- 流程：`registrySvc.List()` 列出 `<data>/profiles/vendorprofiles.json` 全部 Profile（name/match_mode/enabled，绝不返回口令/密钥）。
- 成功：`200` + `#profiles` 片段（`outerHTML`），无 Toast。
- 失败：加载失败（文件缺失/非法）→ **T-94**（按默认兜底渲染）。
- 响应根 id：`#profiles`。htmx 头：`HX-Retarget:#profiles`+`HX-Reswap:outerHTML`。ViewModel：`ProfileListData`。

#### E-79 `POST /profiles/:name` — 查看某 Profile

- 请求：`csrf_token`；路径 `name`；仅 POST。
- 流程：`registrySvc.View(name)` 返回该 Profile 视图（占位符/路径/OEM 模板白名单，**绝不返回真实口令/密钥**）。
- 成功：`200` + `#profiles` 片段（`outerHTML`），无 Toast。
- 失败：`name` 不存在 → **T-94**。
- 响应根 id：`#profiles`。htmx 头：`HX-Retarget:#profiles`+`HX-Reswap:outerHTML`。ViewModel：`ProfileViewData`。

#### E-80 `POST /profiles/:name/validate` — 校验 Profile（无硬编码口令）

- 请求：`csrf_token`；路径 `name`；可选上传的 Profile 内容（或校验已存文件）；仅 POST。
- 流程：`registrySvc.Validate(name)` 解析 JSON、字段齐全校验、关键字黑名单拒绝任何含明文口令/密钥/凭据的文件（RK-10）。
- 成功：`200` + `#profiles` 片段（`outerHTML`）+ Toast（**OK-M5-06**）。
- 失败：非法 YAML/JSON、字段缺失、含明文口令 → **T-95**（200 + Toast）。
- 响应根 id：`#profiles`。htmx 头：成功 `HX-Retarget:#profiles`+`HX-Reswap:outerHTML`；失败 `#toast-stack`+`beforeend`。ViewModel：`ProfileViewData`。

#### E-81 `POST /profiles/:name/edit` — 编辑 Profile（二次确认，无口令明文）

- 请求：`csrf_token` + 表单（同 E-80 内容，但**编辑器不显示也不接受真实口令**，只含占位符/改密提示）；`confirm=1` 才执行；仅 POST。
- 二次确认：首次 POST → `200` + `#dialog-slot` 确认片段（展示「将保存该 Profile，绝不写入真实口令」警示）。
- 执行流程（确认 POST）：`registrySvc.Update(name, p)` → 原子写 JSON（临时文件 + rename），目录权限 `0700`（F-12）；**保存前再校验无明文口令**（T-95 双重拦截）。
- 成功：`200` + `#profiles` 片段（`outerHTML`）+ OOB 清空 `#dialog-slot` + Toast（**OK-M5-05**）。
- 失败：含明文口令/字段非法 → **T-95**（200 + Toast）。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#profiles`。htmx 头同 E-71。

#### E-82 `POST /audit/logs` — 审计日志查询（过滤）

- 请求：`csrf_token` + 表单（均为可选过滤，服务端校验）：`time_from`/`time_to`（RFC3339）、`op`（枚举）、`result`（ok/fail）、`target_kind`、`actor_type`（枚举，见下）、`actor_id`（精确匹配服务端派生值）、`page`/`page_size`。仅 POST。
- **actor 字段说明（DEC-M5-01）**：审计 `actor_type`/`actor_id` 由服务端派生（M5 恒 `unauthenticated-local`/`local-single-tenant`），**客户端绝不提交自由文本 actor**。查询允许按 `actor_type`（枚举）/`actor_id`（精确值）过滤；若 `actor_type` 非枚举值 → **T-97**（服务端枚举校验，非客户端自由文本）。
- 流程：`auditSvc.Query(filter)` 只读查询 `audit_logs`（3 索引覆盖），返回脱敏列表（`detail_masked` 结构化掩码，绝不返回明文口令/密文/密钥）。
- 成功：`200` + `#audit-logs` 片段（`outerHTML`），无 Toast。
- 失败：过滤参数非法（时间范围/分页/枚举）→ **T-96**（200 + Toast）。
- 响应根 id：`#audit-logs`。htmx 头：`HX-Retarget:#audit-logs`+`HX-Reswap:outerHTML`。ViewModel：`AuditLogsData`。

#### E-83 `POST /audit/export` — 审计报表导出（二次确认，脱敏）

- 请求：`csrf_token` + 同 E-82 过滤条件；`confirm=1` 才执行；仅 POST。
- 二次确认：首次 POST → `200` + `#dialog-slot` 确认片段（展示「将导出脱敏报表」）。
- 执行流程（确认 POST）：`auditSvc.Export(filter)` 生成脱敏报表（HTML 表格 + 可选 CSV）；**报表不含任何敏感字段**（无 `password`/`password_enc`/username 值/主密钥/BMC 原文）；CSV 经 base64 嵌入 `data:text/csv` 的 `<a download>` 锚点返回（**无新路由、无新监听、无内联 script**，约束合规）。
- 成功：`200` + `#audit-logs` 片段（`outerHTML`，内嵌报表 + 下载锚）+ Toast（**OK-M5-07**）。
- 失败：过滤非法 → **T-96**（200 + Toast）。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#audit-logs`。htmx 头同 E-71。

#### E-84 `POST /audit/stats` — 审计统计

- 请求：`csrf_token` + 可选时间范围/维度（`op`/`result`/`target_kind`）；仅 POST。
- 流程：`auditSvc.Stats(filter)` 返回按 action/result/时间的聚合计数（脱敏，无敏感值）。
- 成功：`200` + `#audit-stats` 片段（`outerHTML`），无 Toast。
- 失败：参数非法 → **T-96**。
- 响应根 id：`#audit-stats`。htmx 头：`HX-Retarget:#audit-stats`+`HX-Reswap:outerHTML`。ViewModel：`AuditStatsData`。

#### E-85 `POST /batch/pipelines/:id/cancel` — 取消流水线（二次确认）

- 请求：路径 `id`；`csrf_token`；`confirm=1` 才执行；仅 POST。
- 二次确认：首次 POST → `200` + `#dialog-slot` 确认片段（展示「将终止 N 台资产的编排」）。
- 执行流程（确认 POST）：`pipelineSvc.CancelJob(id)` → 标记 `cancelled`、停发新阶段、释放信号量；Emit 审计（op=pipeline_cancel）。
- 成功：`200` + `#batch-console` 片段（`outerHTML`）+ OOB 清空 `#dialog-slot` + Toast（**OK-M5-04**）。
- 失败：`id` 不存在 → **T-90**；`confirm=0` → **T-99**（200 + Toast，不执行）。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#batch-console`。htmx 头同 E-71。

---

## 6. M5 无独立数据面（全部走主 Web Router）

> 本章明确 M5 与 M4 的关键差异（M4 §6 为 PXE 数据面，M5 无对应物）。

- M5 **不引入任何独立协议监听**（无 DHCP/TFTP/HTTP 数据面、无新端口）。厂商 Profile 加载、批量编排执行、审计写入全部在进程内完成，仅经 E-70~E-85 的 Web 管理面暴露。
- 全部 M5 端点受同一守卫链保护：`Recovery → securityHeaders → hostGuard → methodGuard(isWriteMethod) → csrfGuard(全局 r.Use) → structuredLog`。`csrfGuard` 全局覆盖所有新增 POST（DEC-M5-05）；`isWriteMethod` 消除 M4 `isWritePath` 的路径二次用途（DEC-M5-06）。
- M5 **不注册**任何 `GET` 写路由、`PUT`/`DELETE`/`PATCH`、文件下载专用路由（审计导出经 E-83 的 `data:` 锚点，无新路由）；`/health` 维持 M1 白名单字段 + 审计表可写状态（不含敏感值）。
- 批量编排经 M1~M4 既有 `internal/ipmi`/`internal/redfish`/`internal/pxe` 通道执行，**不新增对外连接面**；编排层零 `Decrypt`/`CredentialOf` 调用点（DEC-M5-02/03）。

---

## 7. M5 新增错误码固定文案总表（T-90~T-100，11 条，零插值）

> **回填声明（2026-11-13 · P0 收口）**：下表逐字取自 `backend/internal/web/texts.go:98-108`，取代本文旧稿 T-90~T-99 的 10 条推测文案。全部为 Web 管理面业务/操作层失败，按 D-05 一律 **200 + 固定文案 Toast**，绝不返回 4xx；零插值，节点名 / 资产 ID / 厂商名 / 路径 / BMC 原文一律不回显。

| 码 | 固定对外文案（逐字冻结） | 代码触发点 |
|---|---|---|
| **T-90** | 批量编排服务未就绪，请刷新页面后重试 | pipeline 服务未装配 |
| **T-91** | 请至少选择一台资产后再创建批量任务 | `asset_ids` 为空 |
| **T-92** | 不支持的批量动作，请重新选择 | 动作不在白名单 `power-on` / `power-off` / `pxe-once` / `probe` |
| **T-93** | 批量任务不存在或已过期，请刷新任务列表 | 任务 ID 未命中 |
| **T-94** | 批量任务已完成或已取消，无法再操作 | 终态任务不可取消 |
| **T-95** | 厂商 Profile 含非法字段或密文，已拒绝保存 | `ValidateRaw` 凭据键黑名单 / `OOBAGE` 密文前缀 / OEM 命令白名单 |
| **T-96** | 审计服务未就绪，请刷新页面后重试 | audit sink 未装配 |
| **T-97** | 审计日志导出失败，请稍后重试 | CSV 导出异常 |
| **T-98** | 该批量任务没有可重试的失败项 | 重试动作无可重试项 |
| **T-99** | 审计保留策略参数非法，需为 30–1825 天 | `ApplyRetention(days)` 越界 |
| **T-100** | 厂商 Profile 不存在或已被删除 | `CodeProfileNotFound`（Delete / Bind / View） |

> **复用 M1 码**：T-11（CSRF/Host/方法，403/400/405）、T-12（目标不存在）、T-22（通用脱敏/500）。
> **口径说明**：旧稿把 T-90 定义为「流水线不存在」、T-99 定义为「二次确认」等，均与实现不符；服务端无 `confirm` 分支。完成态审计复用 `pipeline_update + result=ok`，不新增 `pipeline_complete`。

---

## 8. 成功 Toast 固定文案总表（OK-M5-01~07，7 条，零插值）

> **回填声明（2026-11-13 · P0 收口 / 2026-11-14 · P1 追加）**：下表逐字取自 `backend/internal/web/texts.go:110-117`，取代本文旧稿 OK-M5-01~09 的 9 条推测文案。固定文案、零插值；成功写响应通常以 `HX-Trigger` 下发 Toast，并配 `HX-Retarget` / `HX-Reswap: outerHTML`，**不把 Toast 文案放进响应体**。

| 码 | 固定文案 | 代码触发点 |
|---|---|---|
| **OK-M5-01** | 批量任务已创建 | `handleBatchCreate` |
| **OK-M5-02** | 批量任务已取消 | `handleBatchCancel` |
| **OK-M5-03** | 厂商 Profile 已保存 | `handleProfileCreate` / `handleProfileUpdate` |
| **OK-M5-04** | 厂商 Profile 已删除 | `handleProfileDelete` |
| **OK-M5-05** | 审计保留策略已记录 | `handleAuditRetention` |
| **OK-M5-06** | 批量任务重试已下发 | `handleBatchRetry`（`POST /batch/:id/retry`） |
| **OK-M5-07** | 批量任务失败项已跳过 | `handleBatchSkip`（`POST /batch/:id/skip`） |

> **口径说明（2026-11-14 更正）**：P0 收口时本节曾写明「`OK-M5-06` 属预留文案，当前无独立重试端点」——该表述在 R-P1-02 落地后**已失效**：`POST /batch/:id/retry` 与 `POST /batch/:id/skip` 已上线，`OK-M5-06` / `OK-M5-07` 均为**在用文案**。旧稿的 OK-M5-08~09（导出 / 节点组 / 通用配置）在代码中仍不存在。

---

## 9. ViewModel 清单与「无任何凭据字段」声明

### 9.1 ViewModel 清单（对齐 `web/viewmodel.go`）

> 所有 M5 ViewModel 内嵌 `Base`（`CSRFToken`/`Title`/`Version`/`ActiveNav`；`CSRFToken` 为防伪 token、非凭据）；字段契约与 `25_m5_architecture.md §8` 对应。

| ViewModel | 归属端点 | 主要字段（均为展示/枚举/进程内瞬时数据） |
|---|---|---|
| `BatchConsoleData` | E-70 | `Base` + `NodeGroups []NodeGroupView` + `Pipelines []PipelineView{ID,Name,Status,Progress,Concurrency,MaxRetries}` + `ProgressBoundaryHint`（固定） |
| `PipelineListData` | E-71/E-75 | `Base` + `Pipelines []PipelineView` + `CreateSummary` |
| `PipelineDetailData` | E-72/E-73/E-74/E-76/E-85 | `Base` + `Pipeline PipelineView` + `Items []PipelineItemView{AssetID,Stage,Status,RetryCount,TimeoutSec}` + `RetrySummary` |
| `NodeGroupData` | E-77 | `Base` + `Groups []NodeGroupView{Name,AssetCount,Valid,CredentialReady}` + `EditSummary` |
| `ProfileListData` | E-78 | `Base` + `Profiles []ProfileView{Name,MatchMode,Enabled}`（**无口令/密钥**） |
| `ProfileViewData` | E-79/E-80/E-81 | `Base` + `Profile ProfileView`（占位符/路径/OEM 模板白名单，**绝不返回真实口令/密钥**）+ `ValidateStatus` |
| `ProfileEditData` | E-81 | `Base` + `Editor ProfileEditForm`（仅占位符/改密提示字段，**无 real_secret 字段**） |
| `AuditLogsData` | E-82/E-83 | `Base` + `Logs []AuditEventView{ID,OccurredAt,ActorType,ActorID,Op,TargetKind,TargetID,Result,ErrorCode,DetailMasked,RequestID}`（脱敏）+ `QuerySummary` |
| `AuditStatsData` | E-84 | `Base` + `Stats AuditStatsView{ByOp,ByResult,ByTime}`（脱敏计数） |
| `BatchConfirmData` / `ProfileConfirmData` / `AuditConfirmData` | E-71/E-72/E-73/E-74/E-81/E-83/E-85 二次确认 | `Base` + `Action`（枚举）+ `Title/Summary`（固定文案/暴露面摘要）+ `Fields []ConfirmField`（**不含凭据值**） |
| `ToastData` / `MinimalMessage` | 全部成功/失败/安全边界 Toast | 复用 M1（`Kind`/`Message`，`Message` 恒取 `Text("T-xx")` 或 `Text("OK-M5-xx")` 固定文案） |

### 9.2 【强制声明】无任何凭据字段

> **以上所有 M5 ViewModel 一律不含任何凭据字段**。具体：

1. **绝不含**：`password` / `password_enc` / `username 值` / 明文口令 / 主密钥 / KEK / age passphrase / 产品密钥 / 域凭据 / BMC 响应原文 / 脚本或模板中占位口令的**真实自备值** / 密文 / 密钥 / 请求体 / 堆栈。
2. **凭据相关仅允许派生布尔**：`has_credential`（M1 既有派生标记，`已设置/未设置`），用于 E-77 节点组判空；**绝不读取、不展示、不传递凭据内容**（PRD BR-M5-10 / MTC-10）。
3. **厂商 Profile ViewModel 仅含占位符/路径/OEM 模板白名单**：`default_account_hint` 为示例如 `admin（口令由操作员设定，已加密存储，绝不在此填写）`；`oem_command_templates` 为固定字节序列白名单；**绝不序列化真实口令/密钥**（数据模型 §4.2 / RK-10）。
4. **审计 `detail_masked` 为结构化掩码对象**（JSON），非请求体 dump；复用 M1 红线（无主密钥/KEK/age passphrase/password 明文/password_enc/解密后凭据值/CSRF token/完整请求体/raw multipart/DB 路径）（`04 §8`）。
5. **配置类字段**（并发度/节点组名等）允许在控制台片段回显，但：① **绝不插值进任何 `T-xx`/`OK-M5-xx` Toast 文案**（零插值铁律）；② **绝不写入日志**（PRD §10.4）。
6. **CSRFToken**（来自 `Base`）是 M1 冻结的防伪 token、进程级内存态，属必要下发字段，**非凭据**、不属「凭据字段」范畴；但按脱敏红线**不出现在日志/错误/health/CSV**。
7. 所有响应体（含片段、Toast、错误片段、`/health`）**绝不出现** `password`/`password_enc`/`username 值`/真实口令/密钥；错误响应脱敏、固定文案不插值用户输入（M1 §1.6 红线，M5 全量继承）。

---

## 10. 系统级错误码映射（复用 M1，M5 不新增）

| 场景 | HTTP | 文案 | htmx 头 |
|---|---|---|---|
| CSRF 失败 | 403 | T-11 | `#toast-stack` + `beforeend` |
| 非法 Host / 畸形请求 | 400 | T-11 | `#toast-stack` + `beforeend` |
| 方法不允许（GET 写 E-71~E-85） | 405 | T-11 | `#toast-stack` + `beforeend` |
| 目标不存在（E-72/E-76/E-85 前置） | 200（D-05） | T-12 | `#toast-stack` + `beforeend` |
| 重复提交（幂等兜底） | 200 | T-41 / OK-M5-*（按幂等处理） | 视端点 |
| 运行期 panic / 模板失败 | 500 | T-22 / C-19 脱敏页 | `#toast-stack` + `HX-Trigger` |
| 启动致命失败 | —（不监听） | T-20/21/23/24/42/43（stdout） | — |

---

## 11. 下游承接与验收映射

| 契约章节 | 承接方 | 验收锚点（PRD） |
|---|---|---|
| §5 逐端点契约卡 | #57 后端 / #59 Web 装配 / #58 前端 | AC-M5-15~20（D-05/CSRF 双通道/Host/方法/根 id/脱敏/零插值）、AC-M5-10（二次确认）、EX-M5-10~14 |
| §6 无独立数据面 | #57 后端 | AC-M5-12（主 Web 冻结 / 无新监听）、BR-M5-12 |
| §7/§8 错误码与成功文案 | #57 后端（`texts.go`/`errors.go`） | AC-M5-16（全部 200+Toast，零插值）、BR-M5-13/17 |
| §9 ViewModel | #57 后端（`viewmodel.go`）/ #58 前端 | AC-M5-17/18（M5 代码零 `Decrypt`/`CredentialOf` 调用点、ViewModel 无凭据字段）、EX-M5-16/17 |
| §3/§4 二次确认与 htmx | #58 前端 / #59 Web 装配 | AC-M5-10/11/15/16、EX-M5-14（幂等）、M1 BUG-02 回归 |
| §1.3 `isWriteMethod` 重构 | #59 Web 装配 | AC-M5-15、构建期路由覆盖断言单测（DEC-M5-06） |
| audit_logs 落盘 / 002 迁移 | #57 后端 + #7 数据建模 | AC-M5-06/07/08、V-M5-01~14（数据模型 §8） |
| 厂商 Profile JSON 加载 | #57 后端（`internal/profile`） | AC-M5-01/02、RK-10 |

> **本文件只产出契约，未修改任何代码；所有验证命令本阶段未实际执行，标注「未实际验证」，由 #57/#58/#59/#60/#44 执行并回填结果。10 台异构集群端到端跑流水线为遗留风险、本阶段未完成、未实跑，交付措辞零越界（同 M4 §11.3）。**
> **与 `25_m5_architecture.md §9.1` 的关系**：本文 §5.1（19 条实际路由）、§7（T-90~T-100，11 条）、§8（OK-M5-01~07，7 条）为 **P0 收口后的实现基线**；旧稿的 E-70~E-85 / T-90~T-99 区间与 25 §9.1 的 E-70~E-86 / T-90~T-106 估算同属 PRD 阶段设计意图，均已被取代。下游实现与验收一律以 §5.1 / §7 / §8 为准。
