# M2 IPMI 模块 · 接口契约（12_m2_api_contract）· v1.0 定稿

> 阶段：M2（IPMI 模块）　|　配套架构：`11_m2_architecture.md`
> 风格与 `05_m1_api_contract.md` 对齐；本文件只产出契约，不改任何代码；不执行 `go get`。

## 0. 文档控制与依据

### 0.1 版本与形态

- 本文采用「**等价 Markdown 接口契约为主**」（沿用 M1 §16.2 第 10 条裁定），逐端点给出方法/路径/请求/响应根 id/htmx 头/错误码/关联组件。
- M2 新增端点沿用 M1 端点编号序列，记为 **E-20~E-27**（M1 为 E-01~E-19）。

### 0.2 依据与不可推翻项（M1 冻结基线）

- D-05 铁律（业务失败 = 200 + 片段；仅安全/系统失败用 4xx/5xx）。
- CSRF 双通道（头优先 + 表单 `csrf_token` 兜底，DEC-03）。
- 脱敏红线（§1.6）：`password`/`password_enc`/`username 值`/主密钥/KEK/age passphrase/CSRF token/请求体/堆栈 不出现于任何响应/日志/CSV/health/错误。
- 片段边界：4 个固定挂载点（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）在 `#main` 之外；片段唯一根 + 稳定 id；禁止内联 `<script>`；默认 `innerHTML`。
- 写操作全 POST；统一安全响应头 + `no-store`。

### 0.3 本文不包含

- goipmi 的最终版本号（见 `11_m2_architecture.md` §2.3 实施门禁）。
- 登录/RBAC/审计（M5）。

---

## 1. 全局契约（M2 一律沿用 M1）

> M2 不新建全局规则，以下逐条继承 M1 §1，M2 仅补充 SSE 子条款（见 §6）。

### 1.1 三类统一返回体（M1 §1.1）

| 类型 | Content-Type | 适用 |
|---|---|---|
| HTML 整页 / 片段 | `text/html; charset=utf-8` | E-20（控制台整页）、E-21~E-27 片段 |
| SSE 流 | `text/event-stream; charset=utf-8` | **仅 E-24** |
| JSON | `application/json` | 无（M2 不新增 JSON 端点；保留 M1 仅 `/health`） |

### 1.2 统一安全响应头（所有响应，无例外，M1 §1.2）

`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`Cache-Control: no-store`、`X-Frame-Options: DENY`、`Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`。

> SSE 响应（E-24）同样下发上述安全头（含 `Cache-Control: no-store`）；`connect-src 'self'` 是 SSE 跨站阻断的关键（见 §6.3）。

### 1.3 请求侧守卫（M1 §1.3，M2 复用）

| 端点 | 守卫 |
|---|---|
| E-20（GET） | Host 白名单 |
| E-21/22/23/25/26/27（POST） | Host + CSRF 双通道 + 方法（仅 POST） |
| E-24（GET SSE） | Host 白名单（CSRF 对 GET 跳过，与 M1 一致） |

### 1.4 状态码矩阵（M1 §1.4 + M2 补充）

| 场景 | HTTP | 响应体 | htmx 头 |
|---|---|---|---|
| 成功 GET 控制台/片段 | 200 | 目标片段 | 默认 |
| 成功写（电源/传感器/SOL/FRU） | 200 | 目标片段 + OOB Toast | `HX-Retarget`/`HX-Trigger` |
| **业务/操作失败**（非 IPMI / 无凭据 / 连接失败 / 认证失败 / 超时 / 解析失败 / SOL 不存在 / SOL 满） | **200** | Toast 或带错误片段 | `HX-Retarget: #toast-stack`/`#dialog-slot`/`#dialog` |
| 高危电源二次确认 | **200** | 确认对话框片段 | `HX-Retarget: #dialog-slot` |
| CSRF 失败 | 403 | 最小 Toast | `#toast-stack` + `beforeend` |
| 非法 Host / 畸形请求 | 400 | 最小错误片段 | `#toast-stack` |
| 方法不允许（GET 写） | 405 | 最小错误片段 | `#toast-stack` |
| 未预期内部错误 | 500 | C-19 脱敏页 / Toast(T-22) | `#toast-stack` + `HX-Trigger` |
| 启动致命失败 | —（不监听） | stdout | T-20/21/23/24/42/43（M1 同） |

### 1.5 错误码体系（M1 §1.5 复用 + M2 新增）

- 对外文案 `T-xx`，模板化、不插值用户输入值（仅系统生成枚举/端口常量）。
- 内部日志 `E-IPMI` / `E-SOL`（新增）/ 复用 `E-CSRF`/`E-HOST`/`E-METHOD`/`E-INTERNAL`。
- M2 复用 M1 的 `T-11`（CSRF/Host/方法）、`T-12`（资产不存在）、`T-22`（通用脱敏）、`T-10`（端口范围，若需校验资产 port）。

---

## 2. M2 新增错误码总表（T-50~T-58）

> 全部为**业务/操作层失败**，按 D-05 一律以 **200 + Toast（或确认片段）** 落地；不返回 4xx。T-50~T-58 文本由 `internal/web/texts.go` 的 `Texts` map 新增（与 M1 T-01~T-43 同机制）。

| 码 | 文案 | 触发（关联端点） | 是否发 BMC 出向 |
|---|---|---|---|
| **T-50** | 该资产协议不是 IPMI，无法使用 IPMI 控制台 | E-20/E-21/E-22/E-23/E-27 命中 `protocol != 'IPMI'` | 否 |
| **T-51** | 该资产未配置完整凭据（账号或口令缺失），无法连接 BMC | `CredentialOf` 返回 `found=false`（E-21/22/23/27） | 否 |
| **T-52** | 无法连接到 BMC（地址或端口不可达），请检查网络与端口 | goipmi 拨号失败（E-21/22/23/27） | 已尝试（失败） |
| **T-53** | BMC 认证失败，请核对账号与口令 | BMC 返回认证错误完成码（E-21/22/23/27） | 是 |
| **T-54** | IPMI 操作超时，请稍后重试 | 操作超时限（E-21/22/23/27） | 是 |
| **T-55** | IPMI 响应解析失败（厂商文本格式异常），已记录资产 ID | 解析归一化异常（E-22/E-27） | 是 |
| **T-56** | SOL 会话不存在或已关闭，请先开启 SOL | E-24/E-25/E-26 命中会话不存在 | 部分 |
| **T-57** | SOL 会话数已达上限，请先关闭其他会话 | 并发 SOL 超上限（E-23） | 否 |
| **T-58** | BMC 返回非预期完成码（命令不被支持或执行失败） | BMC 完成码非 0x00（E-21/22/27） | 是 |

> 说明：
> - **T-12（资产不存在或已被删除）** 直接复用 M1，覆盖 E-20~E-27 的 `id` 解析不存在。
> - **T-11 / T-22** 复用 M1（CSRF/Host/通用脱敏）。
> - T-53/T-58 文案**绝不回显 username/口令**；只说「请核对账号与口令」。
> - T-56/T-57 仅作用于 SOL 子树，发 BMC 出向前已判空，避免空打。

---

## 3. CSRF 双通道与 D-05 落地（M2 细则）

### 3.1 token 模型（继承 DEC-03）

进程级单 token（M1 已在 `web.App.csrf` 内存态）；M2 所有 POST 端点复用同一 `X-CSRF-Token` 头 + 表单 `csrf_token` 兜底。含写表单/写按钮的 M2 片段重渲染必重新下发 token（与 M1 §7.2 一致）。

### 3.2 M2 端点 CSRF 落地对照

| 端点 | 通道 | 失败表现 |
|---|---|---|
| E-21/22/23/25/26/27 POST | 头优先 → 表单兜底 | 403 + T-11 Toast（M1 一致） |
| E-24 GET SSE | 不校验（GET，M1 一致） | —（由 Host 白名单保护，§6.3） |
| E-20 GET | 不校验（GET） | — |

### 3.3 D-05 铁律在 M2 的落地

```
业务/操作失败（T-50~T-58 / T-12）→ 200 + Toast
  HX-Retarget: #toast-stack
  HX-Reswap:   beforeend

高危电源二次确认 → 200 + 确认对话框片段
  HX-Retarget: #dialog-slot
  HX-Reswap:   outerHTML

安全边界失败（CSRF/Host/方法）→ 403 / 400 / 405 + 最小 Toast
  HX-Retarget: #toast-stack
  HX-Reswap:   beforeend

系统级失败 → 500 + C-19 级脱敏页 / Toast(T-22)
  HX-Retarget: #toast-stack
  HX-Trigger:  {"showToast":{...}}
```

---

## 4. htmx 响应头与片段约定（M2 补充）

### 4.1 片段边界（继承 D-01 / M1 §4.1）

- M2 新增片段根 id：`#ipmi-console`（E-20 控制台主区）、`#ipmi-result`（E-21 电源结果）、`#sensor-table`（E-22）、`#sol-terminal`（E-23/24/25/26）、`#fru-table`（E-27）、`#ipmi-confirm`（E-21 二次确认，置于 `#dialog-slot`）。
- 上述片段**唯一根 + 稳定 id**；`#dialog-slot`/`#toast-stack` 等固定挂载点仍在 `#main` 之外（M1 既有）。
- 禁止内联 `<script>`；SOL 终端的交互由 `app.js` 监听 `htmx:load` 委托，用原生 `EventSource`（非 `setInterval`）。

### 4.2 htmx 响应头清单（M1 §4.2 复用）

`HX-Retarget` / `HX-Reswap` / `HX-Trigger` / `HX-Push-Url` 同 M1；M2 新增：SSE 端点（E-24）不依赖 htmx 头，由 `Content-Type: text/event-stream` + `HX-*` 仅用于建立后的 OOB Toast。

### 4.3 D-05 的响应头落地（见 §3.3）

---

## 5. 完整端点契约卡 E-20~E-27

### 5.1 端点总览表（M2）

| 编号 | 方法 | 路径 | 用途 | 目标 / swap | 守卫 | 错误码 |
|---|---|---|---|---|---|---|
| E-20 | GET | `/assets/:id/ipmi` | IPMI 控制台整页/片段 | `#main` | Host | T-50 / T-12 |
| E-21 | POST | `/assets/:id/ipmi/power` | 电源动作（高危二次确认） | `#ipmi-result` / `#dialog-slot` | Host+CSRF+方法 | T-50/T-51/T-52/T-53/T-54/T-58/T-12 |
| E-22 | POST | `/assets/:id/ipmi/sensors` | 读取并渲染传感器表 | `#sensor-table` / innerHTML | Host+CSRF+方法 | T-50/T-51/T-52/T-53/T-54/T-55/T-58/T-12 |
| E-23 | POST | `/assets/:id/ipmi/sol/start` | 开启 SOL 会话 | `#sol-terminal` | Host+CSRF+方法 | T-50/T-51/T-52/T-53/T-54/T-57/T-12 |
| E-24 | GET | `/assets/:id/ipmi/sol/stream` | **SSE** 输出流 | `text/event-stream` | Host | T-50/T-56/T-12 |
| E-25 | POST | `/assets/:id/ipmi/sol/input` | 按键 | `#sol-terminal`（回显由 SSE） | Host+CSRF+方法 | T-50/T-56/T-12 |
| E-26 | POST | `/assets/:id/ipmi/sol/stop` | 关闭会话 | `#sol-terminal` / 清空 | Host+CSRF+方法 | T-50/T-56/T-12 |
| E-27 | POST | `/assets/:id/ipmi/fru`（可选） | FRU 读取 | `#fru-table` / innerHTML | Host+CSRF+方法 | T-50/T-51/T-52/T-53/T-54/T-55/T-58/T-12 |

### 5.2 逐端点契约卡

#### E-20 `GET /assets/:id/ipmi` — IPMI 控制台

- 请求：路径参数 `id`；Host 白名单。
- 前置：`id` 不存在 → T-12（200+Toast，D-05）；`protocol != 'IPMI'` → T-50（200+Toast）。
- 成功：`200` `text/html`，控制台整页/片段（根 `#main` 内 `#ipmi-console`），含电源按钮区（`hx-post`）、传感器表占位、SOL 终端挂载点、`#dialog-slot`（确认对话框）;`csrf_token` 隐藏字段随片段下发。
- 失败：`500` → C-19（运行期模板失败）。
- 响应根 id：`#ipmi-console`（片段态）/ `<html>`（整页态）。组件：C-IPMI-Console。

#### E-21 `POST /assets/:id/ipmi/power` — 电源操作

- 请求：`action=on|off|cycle|reset|soft`（表单字段 `action`）；CSRF 双通道；仅 POST。
- 高危判定：`off`/`cycle`/`reset` 为高危（断电/重启）。**首次 POST 不立即执行**，返回二次确认片段（根 `#dialog-slot`，含确认按钮 `hx-post` 同一路径并带 `confirm=1`）；确认 POST（`confirm=1`）才执行。
- 执行流程：`id` → `AssetView.Get`（协议/IP/port）+ `CredentialOf`（凭据）→ `Decrypt` → `clear` → goipmi 电源命令 → `PowerResult`。
- 成功（确认后）：`200` `#ipmi-result` 片段（`PowerResult{Action,Status:ok,Detail}`）+ OOB Toast。
- 失败：`200` + Toast（T-50/T-51/T-52/T-53/T-54/T-58）；`id` 不存在 T-12。
- **绝不发起 BMC 出向**的情形：T-50（非 IPMI）、T-51（无凭据）、T-12（不存在）。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#ipmi-result`。组件：C-IPMI-Power。

#### E-22 `POST /assets/:id/ipmi/sensors` — 传感器读取

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：凭据解析同 E-21 → goipmi 传感器列表 → 归一化 `SensorReading{Name,Value,Unit,Status,Raw}`。
- 成功：`200` `#sensor-table` 片段（`SensorResult.Readings`）。
- 失败：`200` + Toast（T-50/T-51/T-52/T-53/T-54/T-55/T-58）。
- 响应根 id：`#sensor-table`。组件：C-IPMI-Sensors。

#### E-23 `POST /assets/:id/ipmi/sol/start` — 开启 SOL

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：凭据解析 → 并发上限检查（超 4 → T-57）→ goipmi SOL 连接 → 注册 `SolSession{active}` → 返回 `#sol-terminal` 片段（含 `EventSource` 目标 `/assets/:id/ipmi/sol/stream`）。
- 成功：`200` `#sol-terminal` 片段 + OOB Toast（会话已开启）。
- 失败：`200` + Toast（T-50/T-51/T-52/T-53/T-54/T-57）。
- 响应根 id：`#sol-terminal`。组件：C-IPMI-SOL。

#### E-24 `GET /assets/:id/ipmi/sol/stream` — SSE 输出流

- 请求：路径 `id`；Host 白名单；**CSRF 对 GET 跳过**（与 M1 一致）。
- 前置：会话不存在/已关闭 → `200` 立即结束流并下发一条 `event: error`（`T-56`）；`id` 不存在 → 200 结束 + T-12 Toast。
- 成功：`200` `text/event-stream; charset=utf-8`，持续推送 BMC 串口输出（`data: <chunk>\n\n`）；保持 `http.Flusher` 刷新；监听 `request.Context().Done()` 断连即释放。
- 安全头：含 §1.2 全部头（含 `Cache-Control: no-store`、`connect-src 'self'`）。
- **流内容仅为 BMC 串口回显，绝不承载本工具凭据**（脱敏红线）。
- 组件：C-IPMI-SOL-Stream。

#### E-25 `POST /assets/:id/ipmi/sol/input` — 按键

- 请求：表单字段 `key`（单字符/转义序列如 `\r`、`\x1b[A` 等）；CSRF 双通道；仅 POST。
- 前置：会话不存在/已关闭 → T-56（200+Toast）；`id` 不存在 → T-12。
- 成功：`200` 最小确认（`{"ok":true}` 或空片段，回显由 E-24 SSE 推回）；更新 `LastActivity`。
- 失败：`200` + Toast（T-50/T-56/T-12）。
- 响应根 id：无主片段（按键回显经 SSE）；可选 OOB Toast。
- 组件：C-IPMI-SOL-Input。

#### E-26 `POST /assets/:id/ipmi/sol/stop` — 关闭会话

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：注销 `SolSession` → 关闭 goipmi SOL 连接 → 释放 BMC。
- 成功：`200` `#sol-terminal` 清空片段 + OOB Toast（会话已关闭）。
- 失败：会话不存在 → T-56（200+Toast，幂等无害）。
- 响应根 id：`#sol-terminal`。组件：C-IPMI-SOL。

#### E-27 `POST /assets/:id/ipmi/fru` — FRU 读取（可选）

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：凭据解析 → goipmi FRU 读取 → 归一化 `FruResult.Fields`（厂商/型号/序列号/部件号，脱敏：不含口令）。
- 成功：`200` `#fru-table` 片段。
- 失败：`200` + Toast（T-50/T-51/T-52/T-53/T-54/T-55/T-58）。
- 响应根 id：`#fru-table`。组件：C-IPMI-FRU。

---

## 6. SSE 约定（E-24，M2 专属）

### 6.1 事件格式

```
event: data
data: <BMC 串口原始字节块（UTF-8 安全转义）>

event: status
data: {"session":"<id>","status":"active"}

event: error
data: <T-56 等模板化文案>

event: closed
data: session closed
```

### 6.2 生命周期与并发（对应架构 §3）

- 每 `asset_id` 至多 1 个会话；全局并发上限 4。
- 空闲 30 分钟（`time.AfterFunc` 单发定时器，非轮询）或客户端断连（`Context.Done()`）或 `stop`/进程退出 → 释放。
- 明文口令在 `sol/start` 的 `Decrypt` 后立即 `clear`。

### 6.3 跨站阻断论证（安全）

- `hostGuard` 对所有方法生效，非法 Host → 拒绝（不进业务）。
- 远程页面 `EventSource` 的 `Host` 头为远程主机，无法匹配 `127.0.0.1:8080` 白名单 → 拒绝。
- CSP `connect-src 'self'` 阻止跨源 `EventSource`。
- 双重阻断，SSE 不破坏 M1 认证边界（DEC-M2-06 已声明无登录，但 BMC 出向受 Host+凭据白名单约束）。

---

## 7. 结构化结果字段（给 #7/#8 直接实现）

> 字段定义见 `11_m2_architecture.md` §8；此处给前端渲染约定。

| 结果类型 | 前端渲染要点 |
|---|---|
| `PowerResult` | `#ipmi-result` 显示 `Action` + 状态徽标（ok/fail）+ `Detail`；高危动作按钮触发 `#dialog-slot` 二次确认 |
| `SensorReading[]` | `#sensor-table` 行：名称 / 值 / 单位 / 状态色（ok 绿、warn 黄、crit 红、na 灰）；`Raw` 仅 title 提示，不进日志 |
| `SolSession` | `#sol-terminal` 显示连接状态；`EventSource` 自动接收 `event: data` 追加到终端区 |
| `FruResult.Fields` | `#fru-table` 键值表（厂商/型号/序列号/部件号） |

> 所有 `Detail`/`Raw` 为模板化或厂商原文展示，**绝不承载 `password`/`password_enc`/`username`/密钥**。

---

## 8. 严格模式门禁产物（契约层，对接 `11_m2_architecture.md` §9）

### 8.1 风险清单（对照 M1 §14.1）

| 编号 | 风险 | 严重度 | 契约层缓解 |
|---|---|---|---|
| IC-M01 | `CredentialOf`/`cipher.Decrypt` 被 web/asset 层误用 → `password_enc` 外泄 | **高** | §3.3 + 静态扫描调用点仅限 `internal/ipmi`（MTC-10） |
| IC-M02 | 明文口令未 `clear` 即逃逸到日志/错误 | **高** | §4.3 连接后即 clear；MTC-09 grep 全仓无泄露 |
| IC-M03 | 高危电源动作二次确认被绕过 → 误断电 | 中 | E-21 确认 POST 与执行 POST 分离；确认态不立即执行 |
| IC-M04 | SSE 被跨站借道读取 BMC 串口 | 中 | §6.3 Host + CSP 双阻断 |
| IC-M05 | SOL 会话泄漏/无限增长 | 中 | §6.2 上限 + 空闲/断连清理 |
| IC-M06 | SOL 按键 `key` 字段被注入恶意转义序列 | 中 | `key` 仅作字节透传到 BMC，不解释为本工具指令；长度/字符白名单（可打印 + 受控转义） |
| IC-M07 | goipmi 版本触发工具链升级 / GPL 链接 | 中 | `11_m2_architecture.md` §2.3/§2.4 门禁 + `check_licenses.sh` |

### 8.2 测试用例（承接 `11_m2_architecture.md` §9.2，契约可断言点）

| 编号 | 场景 | 期望（契约断言） |
|---|---|---|
| MTC-01 | loopback transport 模拟开机成功 | E-21 返回 `200` + `#ipmi-result`（ok），无真机 |
| MTC-03 | loopback 认证失败完成码 | E-21 返回 `200` + T-53 Toast；响应/日志无 username/口令 |
| MTC-05 | E-21/22/25/26 错 CSRF | `403` + T-11，零 BMC 出向 |
| MTC-06 | 非 IPMI 资产 E-20 | `200` + T-50 Toast |
| MTC-07 | 资产无凭据 E-21 | `200` + T-51 Toast，不发起 BMC 连接 |
| MTC-08 | 非法 Host / GET 写 E-21 | `400` / `405`（入口层） |
| MTC-11 | 超 4 SOL 并发 | E-23 返回 `200` + T-57 |
| MTC-12 | SOL 空闲 30min / 断连 | 会话注销、BMC 连接关闭 |

### 8.3 回滚方案（契约层）

同 `11_m2_architecture.md` §9.3：因零 schema 变更，回滚**不涉及数据库对象**；代码回退到 M1 提交 + `go.mod` 回退到 M1 快照。

### 8.4 可判定验收标准

同 `11_m2_architecture.md` §9.4（AC-M01~AC-M06）。

---

## 9. 验证策略（无真机 85% + ipmi_sim 补剩余）

### 9.1 可注入 loopback RMCP transport（覆盖 85%）

- 定义 `internal/ipmi` 的 `Client` 接口（与 goipmi 客户端解耦）：`Power(action)` / `Sensors()` / `SolStart()` / `SolInput([]byte)` / `SolStop()` / `FRU()`。
- 提供 `fakeClient`（内存实现，返回**固化/参数化样本**）与可选 `loopbackTransport`（`io.ReadWriteCloser`，在内存模拟 RMCP 握手 + 命令应答字节流）。
- 解析/归一化逻辑（电源结果、传感器 `Name/Value/Unit/Status/Raw`、FRU 字段、完成码→T-53/T-58 映射）全部用 `fakeClient`/样本字节流单测，**不依赖真机/不依赖 ipmi_sim**。
- 多厂商样本：Dell iDRAC / HPE iLO / Supermicro / 浪潮 / 华为 iBMC / 新华三 HDM 的传感器文本格式各 1~2 例，验证容错归一化。
- 实施期确认点：goipmi 是否允许注入自定义 transport/dialer；若允许，用 `loopbackTransport` 做端到端 RMCP 帧级单测；若不允许，以 `fakeClient` 覆盖解析层（85% 仍可达）。

### 9.2 ipmi_sim（OpenIPMI）集成验证（补剩余真机部分）

```bash
# ① 安装 OpenIPMI（Linux 验证机）：ipmi_sim + 样例 BMC 配置
# ② 启动仿真 BMC（监听 623/UDP，RMCP）
ipmi_sim -c <样例lan.conf> -f <样例emu_cmd.txt> &
# ③ 在 M2 程序中录入该仿真 BMC 资产（protocol=IPMI, bmc_ip=127.0.0.1, port=623, 账号/口令=样例）
# ④ 经真实 RMCP 跑 E-20~E-27：
#    - 开机/关机/重启/断电/复位 全动作
#    - 传感器列表读取与归一化
#    - SOL 开启 → 键盘输入 → 流回显 → 关闭
#    - FRU 读取（可选）
# ⑤ 断言：E-21 返回 ok；E-22 有归一化行；E-24 SSE 收到 data 事件；E-25 按键回显；E-26 会话关闭
```
> ipmi_sim 集成验证在**可连通/有 OpenIPMI 的环境**执行（本沙箱网络受限，未实跑）；单测（§9.1）已覆盖 85%，ipmi_sim 仅补「真实 RMCP 帧交互 + SOL 全双工」剩余部分。

---

## 10. 与 M1 契约一致性声明

1. **端点编号**：M2 为 E-20~E-27，与 M1 E-01~E-19 子树隔离（`/assets/:id/ipmi/*`），无路径冲突。
2. **状态码/D-05/CSRF/脱敏/片段边界/安全头**：M2 全量继承 M1 §1/§3/§4/§5，无新增规则。
3. **错误码**：M2 新增 T-50~T-58（业务/操作层，200+Toast），复用 M1 T-11/T-12/T-22/T-10；新增 `E-IPMI`/`E-SOL` 内部日志 code，遵循 M1 `E-*` 口径（仅 stdout、不落盘）。
4. **凭据**：M2 的 `CredentialOf` 是 M1 `AssetView` 白名单约束下的**内部只读投影**，限定 `internal/ipmi`，不进入 web/asset，符合 M1 §9.2「单向凭据」。
5. **零 schema 变更**：M2 不改 `user_version`/DDL，与 M1 §15 字段约束无冲突。
6. **单文件/CGO/许可证**：goipmi 纯 Go + Apache-2.0，与 M1 DEC-05/§12 兼容；SSE 零新增依赖。

> **结论：M2 接口契约与 M1 冻结基线零冲突。** 唯一需 security-engineer 关注的是 DEC-M2-06 的凭据出向面扩大（M2-R-01~M2-03），已在 §8.1 作为重点门禁项落实。
