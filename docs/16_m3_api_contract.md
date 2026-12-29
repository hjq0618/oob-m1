# M3 Redfish 模块 · 接口契约（16_m3_api_contract）· v1.0 定稿

> 阶段：M3（Redfish 模块）　|　配套架构：`15_m3_architecture.md`
> 风格与 `05_m1_api_contract.md` / `12_m2_api_contract.md` 对齐；本文件只产出契约，不改任何代码；不执行 `go get`；零新增 Go 依赖。
> 主理人 M3 裁定 DEC-M3-01~06 为强制遵循项。

## 0. 文档控制与依据

### 0.1 版本与形态

- 本文采用「**等价 Markdown 接口契约为主**」（沿用 M1 §16.2 / M2 裁定），逐端点给出方法/路径/请求/响应根 id/htmx 头/错误码/关联组件。
- M3 新增端点沿用 M2 端点编号序列，记为 **E-30~E-40**（M1 为 E-01~E-19，M2 为 E-20~E-27）。

### 0.2 依据与不可推翻项（M1/M2 冻结基线）

- D-05 铁律（业务失败 = 200 + 片段；仅安全/系统失败用 4xx/5xx）。
- CSRF 双通道（头优先 + 表单 `csrf_token` 兜底，DEC-03）。
- 脱敏红线（§1.6）：`password`/`password_enc`/`username 值`/主密钥/KEK/age passphrase/CSRF token/请求体/堆栈 不出现于任何响应/日志/CSV/health/错误。
- 片段边界：4 个固定挂载点（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）在 `#main` 之外；片段唯一根 + 稳定 id；禁止内联 `<script>`；默认 `innerHTML`。
- 写操作全 POST；统一安全响应头 + `no-store`。
- 凭据只在 `internal/redfish` 内部现形（DEC-M3-03）；web 层绝不触碰。

### 0.3 本文不包含

- 厂商 Profile 的具体路径实现（仅留 `Profile` 接口 + 默认 DMTF 标准；M5 填充，见 15 §3.3）。
- 本地 ISO 文件上传（延至 M4）；M3 的虚拟介质挂载/固件升级**仅接受外部镜像 URI 字符串**。
- 登录/RBAC/审计（M5）。

---

## 1. 全局契约（M3 一律沿用 M1/M2）

### 1.1 三类统一返回体（M1 §1.1）

| 类型 | Content-Type | 适用 |
|---|---|---|
| HTML 整页 / 片段 | `text/html; charset=utf-8` | E-30（控制台整页）、E-31~E-40 片段 |
| SSE 流 | `text/event-stream; charset=utf-8` | **无**（M3 为 REST/JSON，无 SSE 端点；状态展示用 htmx 轮询，见 §6） |
| JSON | `application/json` | 无（M3 不新增 JSON 端点；保留 M1 仅 `/health`） |

### 1.2 统一安全响应头（所有响应，无例外，M1 §1.2）

`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`Cache-Control: no-store`、`X-Frame-Options: DENY`、`Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`。

> M3 无 SSE，故无 SSE 头特例；所有片段响应同样下发上述安全头（含 `Cache-Control: no-store`）。

### 1.3 请求侧守卫（M1 §1.3，M3 复用）

| 端点 | 守卫 |
|---|---|
| E-30（GET） | Host 白名单 |
| E-31~E-40（POST） | Host + CSRF 双通道 + 方法（仅 POST） |

> `middleware.go` 的 `isWritePath` 需扩展：凡路径含 `/redfish/`（且非 E-30 控制台 GET 根 `/assets/:id/redfish`）一律判定为写路径，要求仅 POST（类比 M2 的 `/ipmi/` 处理）。E-30 控制台路径不含 `/redfish/`（为 `/assets/:id/redfish` 末尾无斜杠），放行 GET。

### 1.4 状态码矩阵（M1 §1.4 + M3 补充）

| 场景 | HTTP | 响应体 | htmx 头 |
|---|---|---|---|
| 成功 GET 控制台/片段 | 200 | 目标片段 | 默认 |
| 成功写（电源/发现/温度/日志/库存/虚拟介质/固件） | 200 | 目标片段 + OOB Toast | `HX-Retarget`/`HX-Trigger` |
| **业务/操作失败**（非 Redfish / 无凭据 / 连接失败 / 认证失败 / 超时 / 解析失败 / 不支持 / 虚拟介质失败 / 固件失败） | **200** | Toast 或带错误片段 | `HX-Retarget: #toast-stack`/`#dialog-slot` |
| 高危写二次确认 | **200** | 确认对话框片段 | `HX-Retarget: #dialog-slot` |
| CSRF 失败 | 403 | 最小 Toast | `#toast-stack` + `beforeend` |
| 非法 Host / 畸形请求 | 400 | 最小错误片段 | `#toast-stack` |
| 方法不允许（GET 写） | 405 | 最小错误片段 | `#toast-stack` |
| 未预期内部错误 | 500 | C-19 脱敏页 / Toast(T-22) | `#toast-stack` + `HX-Trigger` |
| 启动致命失败 | —（不监听） | stdout | T-20/21/23/24/42/43（M1 同） |

### 1.5 错误码体系（M1 §1.5 复用 + M3 新增）

- 对外文案 `T-xx`，模板化、不插值用户输入值（仅系统生成枚举/端口常量）。
- 内部日志 `E-RF`（新增）/ 复用 `E-CSRF`/`E-HOST`/`E-METHOD`/`E-INTERNAL`。
- M3 复用 M1 的 `T-11`（CSRF/Host/方法）、`T-12`（资产不存在）、`T-22`（通用脱敏）。
- M3 新增 `T-60~T-69`（业务/操作层，200+Toast），映射为 Toast。

---

## 2. M3 新增错误码总表（T-60~T-69）

> 全部为**业务/操作层失败**，按 D-05 一律以 **200 + Toast（或确认片段）** 落地；不返回 4xx。T-60~T-69 文本由 `internal/web/texts.go` 的 `Texts` map 新增（与 M1 T-01~T-43、M2 T-50~T-58 同机制）。

| 码 | 文案 | 触发（关联端点） | 是否发 BMC 出向 |
|---|---|---|---|
| **T-60** | 该资产协议不是 Redfish，无法使用 Redfish 控制台 | E-30/E-31~E-40 命中 `protocol != 'Redfish'` | 否 |
| **T-61** | 该资产未配置完整凭据（账号或口令缺失），无法连接 BMC | `CredentialOf` 返回 `found=false`（E-31~E-40） | 否 |
| **T-62** | 无法连接到 BMC（地址或端口不可达），请检查网络与端口 | `realClient` 拨号/连接失败（E-31~E-40） | 已尝试（失败） |
| **T-63** | BMC 认证失败（账号或口令错误），请核对凭据 | Redfish 返回 401/403 或会话获取失败（E-31~E-40） | 是 |
| **T-64** | Redfish 操作超时，请稍后重试 | `http.Client{Timeout}` 触发或重试耗尽（E-31~E-40） | 是 |
| **T-65** | Redfish 响应解析失败（JSON 结构异常或字段缺失），已记录资产 ID | `encoding/json` 解码失败 / Profile 抽取缺字段（E-31~E-40） | 是 |
| **T-66** | 该 BMC 不支持所请求的资源或操作（如虚拟介质/日志服务不存在），请检查固件版本 | Redfish 返回 404 / 操作不被支持（E-31/E-34/E-36/E-37/E-39/E-40） | 是 |
| **T-67** | 虚拟介质操作失败（挂载/卸载被拒绝或状态冲突），请检查当前挂载状态 | VirtualMedia InsertMedia/EjectMedia 返回非预期（E-36/E-37/E-38） | 是 |
| **T-68** | 固件升级触发失败（SimpleUpdate 被拒绝或镜像 URI 不可达），请检查镜像地址与权限 | UpdateService.SimpleUpdate 返回非预期（E-40） | 是 |
| **T-69** | 未发现 Redfish 服务根（/redfish/v1 无响应或返回非预期状态码），请确认该 BMC 支持 Redfish | 发现阶段 `GET /redfish/v1` 失败/非 2xx（E-31） | 是 |

> 说明：
> - **T-12（资产不存在或已被删除）** 直接复用 M1，覆盖 E-30~E-40 的 `id` 解析不存在。
> - **T-11 / T-22** 复用 M1（CSRF/Host/通用脱敏）。
> - T-63/T-68 文案**绝不回显 username/口令**；只说「请核对凭据 / 请检查镜像地址」。
> - T-65/T-66/T-67/T-69 仅作用于对应子树，发 BMC 出向前已判空，避免空打。

---

## 3. CSRF 双通道与 D-05 落地（M3 细则）

### 3.1 token 模型（继承 DEC-03）

进程级单 token（M1 已在 `web.App.csrf` 内存态）；M3 所有 POST 端点复用同一 `X-CSRF-Token` 头 + 表单 `csrf_token` 兜底。含写表单/写按钮的 M3 片段重渲染必重新下发 token（与 M1 §7.2 一致）。

### 3.2 M3 端点 CSRF 落地对照

| 端点 | 通道 | 失败表现 |
|---|---|---|
| E-31~E-40 POST | 头优先 → 表单兜底 | 403 + T-11 Toast（M1 一致） |
| E-30 GET | 不校验（GET） | — |

### 3.3 D-05 铁律在 M3 的落地

```
业务/操作失败（T-60~T-69 / T-12）→ 200 + Toast
  HX-Retarget: #toast-stack
  HX-Reswap:   beforeend

高危写二次确认（电源 off/cycle/reset/forceoff / 虚拟介质挂载/卸载 / 固件升级）→ 200 + 确认对话框片段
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

## 4. htmx 响应头与片段约定（M3 补充）

### 4.1 片段边界（继承 D-01 / M1 §4.1）

- M3 新增片段根 id：`#redfish-console`（E-30 控制台主区）、`#redfish-tree`（E-31 发现树）、`#redfish-power`（E-32）、`#redfish-thermal`（E-33）、`#redfish-logs`（E-34）、`#redfish-inventory`（E-35）、`#redfish-vmedia`（E-36/37/38）、`#redfish-firmware`（E-39/40）、`#redfish-confirm`（E-32/36/37/40 二次确认，置于 `#dialog-slot`）。
- 上述片段**唯一根 + 稳定 id**；`#dialog-slot`/`#toast-stack` 等固定挂载点仍在 `#main` 之外（M1 既有）。
- 禁止内联 `<script>`；虚拟介质状态展示由 `app.js` 委托、用 htmx 原生 `hx-trigger="every 5s"` 轮询（非自有 `setInterval`，豁免同 htmx.min.js）。
- 资产列表行新增 Redfish 入口：`asset_table.html` 在 `{{if .IsIPMI}}…IPMI 控制台{{end}}` 旁新增 `{{if .IsRedfish}}<button … hx-get="/assets/{{.ID}}/redfish" …>Redfish 控制台</button>{{end}}`；`viewmodel.go` 的 `TableRow` 新增 `IsRedfish bool`（协议 == "Redfish"）。

### 4.2 htmx 响应头清单（M1 §4.2 复用）

`HX-Retarget` / `HX-Reswap` / `HX-Trigger` / `HX-Push-Url` 同 M1；M3 无 SSE，无 SSE 专属头。

---

## 5. 完整端点契约卡 E-30~E-40

### 5.1 端点总览表（M3）

| 编号 | 方法 | 路径 | 用途 | 目标 / swap | 守卫 | 错误码 |
|---|---|---|---|---|---|---|
| E-30 | GET | `/assets/:id/redfish` | Redfish 控制台整页/片段 | `#main` | Host | T-60 / T-12 |
| E-31 | POST | `/assets/:id/redfish/discover` | 自动发现 ServiceRoot + 资源树 | `#redfish-tree` / innerHTML | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-69/T-12 |
| E-32 | POST | `/assets/:id/redfish/power` | 电源动作（高危 off/cycle/reset/forceoff 二次确认） | `#redfish-power` / `#dialog-slot` | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-12 |
| E-33 | POST | `/assets/:id/redfish/thermal` | 读取电源状态/温度/健康 | `#redfish-thermal` / innerHTML | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-12 |
| E-34 | POST | `/assets/:id/redfish/logs` | 事件日志读取 | `#redfish-logs` / innerHTML | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-12 |
| E-35 | POST | `/assets/:id/redfish/inventory` | 硬件库存清点 | `#redfish-inventory` / innerHTML | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-12 |
| E-36 | POST | `/assets/:id/redfish/vmedia/mount` | 虚拟介质挂载 ISO（高危写，二次确认） | `#redfish-vmedia` / `#dialog-slot` | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-67/T-12 |
| E-37 | POST | `/assets/:id/redfish/vmedia/unmount` | 虚拟介质卸载（高危写，二次确认） | `#redfish-vmedia` / `#dialog-slot` | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-67/T-12 |
| E-38 | POST | `/assets/:id/redfish/vmedia/status` | 虚拟介质状态展示（htmx 轮询） | `#redfish-vmedia` / innerHTML | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-67/T-12 |
| E-39 | POST | `/assets/:id/redfish/firmware` | 固件清单读取（只读） | `#redfish-firmware` / innerHTML | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-12 |
| E-40 | POST | `/assets/:id/redfish/firmware/update` | 固件 SimpleUpdate 触发（高危写，二次确认；接受 image_uri） | `#redfish-firmware` / `#dialog-slot` | Host+CSRF+方法 | T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-68/T-12 |

### 5.2 逐端点契约卡

#### E-30 `GET /assets/:id/redfish` — Redfish 控制台

- 请求：路径参数 `id`；Host 白名单。
- 前置：`id` 不存在 → T-12（200+Toast，D-05）；`protocol != 'Redfish'` → T-60（200+Toast）。
- 成功：`200` `text/html`，控制台整页/片段（根 `#main` 内 `#redfish-console`），含发现/电源/温度/日志/库存/虚拟介质/固件入口区、`#dialog-slot`（确认对话框）；`csrf_token` 隐藏字段随片段下发。
- 失败：`500` → C-19（运行期模板失败）。
- 响应根 id：`#redfish-console`（片段态）/ `<html>`（整页态）。组件：C-RF-Console。

#### E-31 `POST /assets/:id/redfish/discover` — 自动发现

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：凭据解析同 E-32 → `realClient` `GET /redfish/v1`（带超时+重试）→ Profile 抽取 ServiceRoot 的 Systems/Chassis/Managers 集合 → `DiscoveryResult`。
- 成功：`200` `#redfish-tree` 片段（`DiscoveryResult`）。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-69）；`id` 不存在 T-12。
- **绝不发起 BMC 出向**的情形：T-60（非 Redfish）、T-61（无凭据）、T-12（不存在）。
- 响应根 id：`#redfish-tree`。组件：C-RF-Discover。

#### E-32 `POST /assets/:id/redfish/power` — 电源操作

- 请求：`action=on|off|cycle|reset|forceoff|soft`（表单字段 `action`）；CSRF 双通道；仅 POST。
- 高危判定：`off`/`cycle`/`reset`/`forceoff` 为高危（断电/重启/硬复位）。**首次 POST 不立即执行**，返回二次确认片段（根 `#dialog-slot`，含确认按钮 `hx-post` 同一路径并带 `confirm=1`）；确认 POST（`confirm=1`）才执行。
- 执行流程：`id` → `AssetView.Get`（协议/IP/port）+ `CredentialOf` → `Decrypt` → 构造 Basic Auth 头 → `clear` → `realClient` 电源命令（ResetType 映射：on→On/off→ForceOff/cycle→ForceRestart/reset→GracefulRestart/forceoff→ForceOff/soft→GracefulShutdown）→ `PowerResult`。
- 成功（确认后）：`200` `#redfish-power` 片段（`PowerResult{Action,Status:ok,Detail,CurrentPowerState}`）+ OOB Toast。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-66）；`id` 不存在 T-12。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#redfish-power`。组件：C-RF-Power。

#### E-33 `POST /assets/:id/redfish/thermal` — 电源状态/温度/健康

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：凭据解析 → `GET Systems/{id}`（电源态/健康）+ `GET Chassis/{id}/Thermal`（温度集合）→ Profile 抽取 `ThermalResult`。
- 成功：`200` `#redfish-thermal` 片段。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-66）。
- 响应根 id：`#redfish-thermal`。组件：C-RF-Thermal。

#### E-34 `POST /assets/:id/redfish/logs` — 事件日志

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：凭据解析 → `GET LogServices/{id}/Entries` → Profile 抽取 `LogEntry{ID,Severity,Created,Message}`。
- 成功：`200` `#redfish-logs` 片段（按 Severity 着色）。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-66）。
- 响应根 id：`#redfish-logs`。组件：C-RF-Logs。

#### E-35 `POST /assets/:id/redfish/inventory` — 硬件库存

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：凭据解析 → `GET Systems/{id}`（处理器/内存）、`GET Chassis/{id}`（驱动器/网卡/PCIe） → Profile 抽取 `InventoryItem{Name,Type,Model,Serial,Status}`。
- 成功：`200` `#redfish-inventory` 片段。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-66）。
- 响应根 id：`#redfish-inventory`。组件：C-RF-Inventory。

#### E-36 `POST /assets/:id/redfish/vmedia/mount` — 虚拟介质挂载（高危写）

- 请求：表单字段 `vm_id`（虚拟介质标识，如 `Cd`）、`image_uri`（外部 ISO URI）；CSRF 双通道；仅 POST。
- 高危判定：**首次 POST 不立即执行**，返回二次确认片段（根 `#dialog-slot`，展示 `vm_id` + `image_uri` 摘要）；确认 POST（`confirm=1`）才执行。
- 执行流程：凭据解析 → `POST VirtualMedia/{vm_id}/Actions/VirtualMedia.InsertMedia`（body `{"Image":image_uri}`）→ `VirtualMediaResult`。
- 成功：`200` `#redfish-vmedia` 片段（刷新挂载状态）+ OOB Toast。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-67）。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#redfish-vmedia`。组件：C-RF-VMedia。
- **SSRF 说明（M3-R-05）**：`image_uri` 仅作为下发到 BMC 的挂载指令字符串，本工具**不代 BMC 取回该 URI**，故不构成本机 SSRF；仅校验协议为 `http/https` 且前端仅展示，M5 可加白名单。

#### E-37 `POST /assets/:id/redfish/vmedia/unmount` — 虚拟介质卸载（高危写）

- 请求：表单字段 `vm_id`；CSRF 双通道；仅 POST。
- 高危判定：二次确认（同 E-36），确认 POST（`confirm=1`）才执行。
- 执行流程：凭据解析 → `POST VirtualMedia/{vm_id}/Actions/VirtualMedia.EjectMedia` → `VirtualMediaResult`。
- 成功：`200` `#redfish-vmedia` 片段（刷新状态）+ OOB Toast。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-67）。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#redfish-vmedia`。组件：C-RF-VMedia。

#### E-38 `POST /assets/:id/redfish/vmedia/status` — 虚拟介质状态展示（轮询）

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：凭据解析 → `GET VirtualMedia` 集合 → `VirtualMediaResult`。
- 成功：`200` `#redfish-vmedia` 片段（展示每介质 `Inserted`/`ImageURI`/`ConnectedVia`）。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-67）。
- **轮询机制（禁 setInterval）**：`#redfish-vmedia` 片段自身带 `hx-post="/assets/:id/redfish/vmedia/status" hx-trigger="every 5s" hx-swap="innerHTML"`（htmx 原生计时，非自有 setInterval，豁免同 htmx.min.js）；导航离开或关闭即停止（htmx 在节点移除后自动停止触发）。
- 响应根 id：`#redfish-vmedia`。组件：C-RF-VMedia。

#### E-39 `POST /assets/:id/redfish/firmware` — 固件清单读取

- 请求：无业务参数（仅 `id` + CSRF）；仅 POST。
- 流程：凭据解析 → `GET UpdateService/FirmwareInventory` → Profile 抽取 `FirmwareEntry{ID,Name,Version,Status}`。
- 成功：`200` `#redfish-firmware` 片段。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-66）。
- 响应根 id：`#redfish-firmware`。组件：C-RF-Firmware。

#### E-40 `POST /assets/:id/redfish/firmware/update` — 固件 SimpleUpdate（高危写）

- 请求：表单字段 `target`（固件标识/URI）、`image_uri`（外部镜像 URI）；CSRF 双通道；仅 POST。
- 高危判定：二次确认（同 E-36），确认 POST（`confirm=1`）才执行。
- 执行流程：凭据解析 → `POST UpdateService/Actions/UpdateService.SimpleUpdate`（body `{"ImageURI":image_uri}`）→ `FirmwareResult`（含 `UpdateStatus`）。
- 成功：`200` `#redfish-firmware` 片段 + OOB Toast（升级已接受，实际刷写进度在 BMC 侧，前端可经 E-39 轮询确认）。
- 失败：`200` + Toast（T-60/T-61/T-62/T-63/T-64/T-65/T-66/T-68）。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#redfish-firmware`。组件：C-RF-Firmware。
- **M3 范围说明**：本地 ISO 文件上传/托管延至 M4；M3 仅接受外部 `image_uri`。

---

## 6. 无 SSE / 状态轮询约定（E-38，M3 专属，替代 M2 §6）

### 6.1 为什么 M3 无 SSE

Redfish 为请求-响应型 REST/JSON，无 SOL 式长流；M3 **不提供 SSE 端点**（与 M2 E-24 不同）。虚拟介质/固件状态变化慢，适合**按需点查 + 轮询**。

### 6.2 轮询机制（禁 setInterval 红线）

```
#redfish-vmedia 片段自带（htmx 原生计时，非自有 setInterval）：
<div id="redfish-vmedia" hx-post="/assets/:id/redfish/vmedia/status"
     hx-trigger="every 5s" hx-swap="innerHTML" hx-target="#redfish-vmedia">
   ... 介质状态 ...
</div>
```

- `hx-trigger="every 5s"` 是 htmx 内置轮询，计时逻辑在 htmx.min.js（官方第三方发行版，豁免 sync_static 的 `setInterval` 字面量扫描，与 M2 SSE 豁免口径一致）。
- 节点被替换/移除（导航离开、关闭控制台）后，htmx 自动停止触发，无泄漏、无死循环。
- 固件升级进度亦经 E-39 的同类轮询点查（不在 M3 引入持续流）。

### 6.3 跨站阻断论证（安全）

- 所有写端点走 Host 白名单 + CSRF 双通道；GET 仅 E-30 控制台（Host 保护）。
- 轮询 POST 同样过 CSRF，远程页面无法构造合法 token；CSP `connect-src 'self'` 阻止跨源 `fetch`/`EventSource`。
- 响应体绝不承载本工具凭据（脱敏红线）。

---

## 7. 结构化结果字段（给 #7/#8 直接实现）

> 字段定义见 `15_m3_architecture.md` §8；此处给前端渲染约定。

| 结果类型 | 前端渲染要点 |
|---|---|
| `DiscoveryResult` | `#redfish-tree` 展示 RedfishVersion + Systems/Chassis/Managers 资源列表（链接 `@odata.id`，仅展示不回显凭据） |
| `PowerResult` | `#redfish-power` 显示 `Action` + 状态徽标（ok/fail）+ `Detail` + 当前电源态；高危动作按钮触发 `#dialog-slot` 二次确认 |
| `ThermalResult` | `#redfish-thermal` 显示电源态/健康徽标 + 温度表（Status 色：ok 绿/warn 黄/crit 红/na 灰） |
| `LogEntry[]` | `#redfish-logs` 行：ID / 严重级（OK 灰/Warning 黄/Critical 红）/ 时间 / 消息（`textContent` 渲染防 XSS） |
| `InventoryItem[]` | `#redfish-inventory` 行：名称/类型/型号/序列号/状态（脱敏：不含口令） |
| `VirtualMediaEntry[]` | `#redfish-vmedia` 行：标识/已插入/镜像 URI（仅展示）/连接途径；带挂载/卸载按钮（高危二次确认） |
| `FirmwareEntry[]` | `#redfish-firmware` 行：组件/版本/状态；带 SimpleUpdate 触发按钮（高危二次确认） |

> 所有 `Detail`/`Message`/`ImageURI` 为模板化或厂商原文展示，**绝不承载 `password`/`password_enc`/`username`/密钥**；BMC 字符串一律 `textContent`/`html/template` 转义渲染（防 XSS，类比 SOL `appendSol`）。

---

## 8. 严格模式门禁产物（契约层，对接 `15_m3_architecture.md` §9）

### 8.1 风险清单（对照 M1 §14.1）

| 编号 | 风险 | 严重度 | 契约层缓解 |
|---|---|---|---|
| IC-M01 | `CredentialOf`/`cipher.Decrypt` 被 web/asset 层误用 → `password_enc` 外泄 | **高** | §3.3 + 静态扫描调用点仅限 `internal/redfish`+`internal/ipmi`（MTC-10） |
| IC-M02 | 明文口令构造认证头后未 `clear` 即逃逸到日志/错误 | **高** | §4.2 构造完认证头即 clear；MTC-09 grep 全仓无泄露 |
| IC-M03 | 高危写（断电/挂载/卸载/升级）二次确认被绕过 → 误断电/误刷固件 | 中 | E-32/36/37/40 确认 POST 与执行 POST 分离；确认态不立即执行 |
| IC-M04 | BMC 返回的 JSON/日志含凭据字段或触发 XSS | 中 | §9.1 M3-R-04：响应体不进日志；前端 `textContent`/`html/template` 转义 |
| IC-M05 | 虚拟介质/固件 `image_uri` 被构造为 SSRF/内网探测 | 中 | §5.2 M3-R-05：`image_uri` 仅下发 BMC，本机不取回；校验协议 http/https |
| IC-M06 | `http.Client` 无超时导致 goroutine 悬挂 | 中 | §3.2 `http.Client{Timeout}` 固定 + 重试上限 + context |
| IC-M07 | 厂商路径/字段差异导致解析失败或误判 | 中 | §3.3 Profile 钩子容错；多厂商样本单测（MTC-12） |

### 8.2 测试用例（承接 `15_m3_architecture.md` §9.2，契约可断言点）

| 编号 | 场景 | 期望（契约断言） |
|---|---|---|
| MTC-01 | `fakeClient`(ok) 模拟发现成功 | E-31 返回 `200` + `#redfish-tree`（ok），无真机 |
| MTC-03 | Basic Auth 失败（401） | E-31 返回 `200` + T-63 Toast；响应/日志无 username/口令 |
| MTC-05 | E-32/36/40 错 CSRF | `403` + T-11，零 BMC 出向 |
| MTC-06 | 非 Redfish 资产 E-30 | `200` + T-60 Toast |
| MTC-07 | 资产无凭据 E-31 | `200` + T-61 Toast，不发起 BMC 连接 |
| MTC-08 | 非法 Host / GET 写 E-32 | `400` / `405`（入口层） |
| MTC-11 | BMC 返回 404 资源（如不支持 VirtualMedia） | E-36 返回 `200` + T-66 |
| MTC-12 | 厂商 JSON 缺字段 | 归一化为空/`na`，不 panic |

### 8.3 回滚方案（契约层）

同 `15_m3_architecture.md` §9.3：因零 schema 变更、零新增依赖，回滚**不涉及数据库对象**；代码回退到 M2 提交 + `go.mod` 不变（无新增）。

### 8.4 可判定验收标准

同 `15_m3_architecture.md` §9.4（AC-M01~AC-M06）。

---

## 9. 验证策略（无真机 90% + sushy-tools 补剩余）

### 9.1 可注入 fakeClient（覆盖 90%）

- 定义 `internal/redfish` 的 `Client` 接口（与 `realClient` 解耦）：`Discover` / `Power` / `Thermal` / `Logs` / `Inventory` / `VMediaList` / `VMediaInsert` / `VMediaEject` / `FirmwareInventory` / `FirmwareUpdate` / `Close`。
- 提供 `fakeClient`（内存实现，返回固化/参数化样本，含 `scenario` 选择 ok/authfail/timeout/connect/parsefail/unsupported/vmediafail/firmwarefail）与 `clientForTest` 注入缝（DEC-M3-02 可测性，类比 M2 §9.1）。
- 解析/归一化逻辑（电源态、温度 `ReadingCelsius`、日志 Severity、库存字段、虚拟介质 `Inserted`、固件版本、HTTP 状态码→T-60~T-69 映射）全部用 `fakeClient`/样本 JSON 单测，**不依赖真机/不依赖 sushy-tools**。
- 多厂商样本：DMTF 标准 / sushy-tools / Dell iDRAC / HPE iLO / 华为 iBMC 的 Redfish JSON 各 1~2 例，验证 Profile 抽取容错。
- 实施期确认点：`realClient` 是否经 sushy-tools 做端到端 REST 往返（90% 仍可达，因 REST 比 RMCP 易伪造）。

### 9.2 sushy-tools + DMTF mockup 集成验证（补剩余真机部分）

```bash
# ① 启动 sushy-tools 虚拟 BMC（Redfish 标准 /redfish/v1，监听 https 443）
sushy-emulator --config /path/sushy.conf &   # 或 DMTF redfish-mockup-server
# ② 在 M3 程序中录入该仿真 BMC 资产（protocol=Redfish, bmc_ip=127.0.0.1, port=443, 账号/口令=样例）
# ③ 经真实 REST 跑 E-30~E-40：
#    - 自动发现 /redfish/v1 → 资源树
#    - 电源 on/off/cycle/reset/forceoff/soft
#    - 温度/健康读数
#    - 事件日志列表
#    - 硬件库存（处理器/内存/驱动器）
#    - 虚拟介质挂载 ISO / 卸载 / 状态轮询
#    - 固件清单 / SimpleUpdate 触发（image_uri 指向可达 mock 地址）
# ④ 断言：E-31 返回 ok；E-32 幂态正确；E-33 温度表有色；E-34 日志行；E-35 库存行；
#        E-36 挂载成功 Inserted=true；E-37 卸载成功；E-38 轮询刷新；E-39 固件行；E-40 升级已接受
```

> sushy-tools 集成验证在**可连通/有 sushy-tools 的环境**执行（本沙箱网络受限，未实跑）；单测（§9.1）已覆盖 90%，sushy-tools 仅补「真实 REST 帧交互 + 厂商差异」剩余部分。

---

## 10. 与 M1/M2 契约一致性声明

1. **端点编号**：M3 为 E-30~E-40，与 M1 E-01~E-19、M2 E-20~E-27 子树隔离（`/assets/:id/redfish/*`），无路径冲突。
2. **状态码/D-05/CSRF/脱敏/片段边界/安全头**：M3 全量继承 M1 §1/§3/§4/§5，无新增规则。
3. **错误码**：M3 新增 T-60~T-69（业务/操作层，200+Toast），复用 M1 T-11/T-12/T-22；新增 `E-RF` 内部日志 code，遵循 M1 `E-*` 口径（仅 stdout、不落盘）。
4. **凭据**：M3 的 `CredentialOf` 复用与 M2 并列的**内部只读投影**，限定 `internal/redfish`，不进入 web/asset，符合 M1 §9.2「单向凭据」。
5. **零 schema 变更 / 零新增依赖**：M3 不改 `user_version`/DDL、不新增任何 Go 模块依赖，与 M1 §15、`15_m3_architecture.md` §6 无冲突。
6. **单文件/CGO/许可证**：M3 零外部库、纯 stdlib，强化 M1 DEC-05/§12 红线（无任何 GPL 风险）。
7. **前端真源/sync_static/无 CDN/无内联 script/无 setInterval/片段根 id/4 挂载点**：M3 前端片段遵循 M1 D-01；虚拟介质状态用 htmx 原生 `every 5s` 轮询（非自有 setInterval，豁免同 htmx.min.js）。

> **结论：M3 接口契约与 M1/M2 冻结基线零冲突。** 唯一需 security-engineer 关注的是 DEC-M3-04 的凭据出向面扩大（M3-R-01~M3-03 / IC-M01~IC-M02），已在 §8.1 作为重点门禁项落实。
