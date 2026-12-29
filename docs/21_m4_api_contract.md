# M4 iPXE 装机服务 · 接口契约（21_m4_api_contract）· v1.0 定稿

> 阶段：M4（iPXE 装机服务）　|　配套架构：`20_m4_architecture.md`　|　需求基线：`19_m4_prd.md`
> 风格与 `05_m1_api_contract.md` / `12_m2_api_contract.md` / `16_m3_api_contract.md` 对齐；**本文件只产出契约，不改任何代码；不执行 `go get`；零新增 Go 依赖；零 schema 变更**。
> 架构 `DEC-M4-01~06` 为强制遵循项。本文采用「**等价 Markdown 接口契约**」（沿用 M1 §16.2 / M2 / M3 裁定），逐端点给出 METHOD / 路径 / 请求字段 / 响应片段根 id / 成功与失败行为 / 错误码 / 是否二次确认 / htmx 头。
> 撰写角色：首席架构师（高见远）　|　执行模式：严格模式。

---

## 0. 文档控制与依据

### 0.1 版本与形态

- M4 新增端点记为 **E-50~E-69**（20 个编号）；承接 M1 `E-01~E-19`、M2 `E-20~E-27`、M3 `E-30~E-40`；后续阶段建议 `E-70 起`。其中 E-67 `/pxe/resources/import`、E-68 `/pxe/service/optin`、E-69 `/pxe/install/once` 为本轮「一键打通引导链」新增端点（详见 §5.3）。**原「脚本生成 / 只读预览」两个编号（E-57 `/pxe/script/generate`、E-58 `/pxe/script/preview`）已随老式生成脚本链路彻底删除：路由从 `internal/web/router.go` 移除，调用返回 404，编号永久空置、不再复用**；菜单改为按 OS 从固定模板渲染，一键装机唯一入口为 `PrepareInstall`（E-69）。现存可用端点 18 个。
- M4 新增业务错误码 **T-70~T-86**（17 条，预留 `T-87~T-89`）；成功文案 **OK-PXE-01~14**；均由 `internal/web/texts.go` 的 `Texts` map 承载（与 M1/M2/M3 同机制）。
- **PXE 数据面（DHCP / TFTP / HTTP）是独立协议监听，不占 E- 编号、不走 Web 守卫**（架构 DEC-M4-02 / PRD §2.3）。单列 §6。

### 0.2 依据与不可推翻项（M1/M2/M3 冻结基线）

- **D-05 铁律**（Web 管理面）：业务失败 = 200 + 片段/Toast，绝不 4xx；仅 CSRF/Host/方法/系统错误用 4xx/5xx。
- **CSRF 双通道**（头 `X-CSRF-Token` 优先 + 表单 `csrf_token` 兜底；DEC-03）；写操作全 POST。
- **脱敏红线**：`password`/`password_enc`/`username 值`/主密钥/KEK/age passphrase/CSRF token/请求体/堆栈 不出现于任何响应/日志/CSV/health/错误。
- **片段边界**：4 固定挂载点（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）在 `#main` 之外；片段唯一根 + 稳定 id；禁内联 `<script>`；M4 业务片段统一 `HX-Reswap: outerHTML`（§4.2）。
- **凭据边界**：凭据只在 `internal/ipmi`/`internal/redfish` 内部现形；**M4 自身零凭据解密调用点**（DEC-M4-04）。
- **零 schema 变更**（PRD A-PXE-05）：所有 M4 状态为进程内瞬时 / 本地文件，无新增表/列。

### 0.3 本文不包含

- 厂商 Profile 差异（M5）、批量编排（M5）、审计日志（M5）、WinPE/WIM 提取（M6）、Secure Boot 真实签名工具链（客户环境）、QEMU 端到端实跑（遗留风险 M4-R-08）。
- 不定义 DHCP/TFTP 二进制线格式细节（见架构 §2.2 与 `internal/pxe` 单测）；§6 只定义**数据面 HTTP 只读路径契约**与 DHCP/TFTP 的失败语义口径。

---

## 1. 全局契约（M4 一律沿用 M1/M2/M3）

### 1.1 三类统一返回体（M1 §1.1）

| 类型 | Content-Type | 适用 |
|---|---|---|
| HTML 整页 / 片段 | `text/html; charset=utf-8` | E-50（控制台整页/主区）、E-51~E-69 全部片段 |
| SSE 流 | `text/event-stream` | **无**（M4 无 SSE；进度展示用 htmx 原生轮询 `hx-trigger="every 5s"`，见 §4.3） |
| JSON | `application/json` | **无**（M4 不新增 JSON 端点；保留 M1 仅 `/health`） |

> 数据面 HTTP 资源服务是**独立 handler**（不同 listener），返回 `application/octet-stream` / `text/plain; charset=utf-8`，见 §6；不受本节主 Router 返回体制约。

### 1.2 统一安全响应头（所有 Web 面响应，无例外，M1 §1.2）

`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`Cache-Control: no-store`、`X-Frame-Options: DENY`、`Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`。

> 所有 E-50~E-69 片段响应同样下发上述安全头（含 `no-store`）。数据面资源响应见 §6.5（另有 `no-store` + `nosniff`，但不套用主 Web 的 CSP/X-Frame-Options/DENY）。

### 1.3 请求侧守卫（M1 §1.3，M4 复用 + 扩展）

| 端点 | 守卫 |
|---|---|
| E-50（GET `/pxe`） | Host 白名单（唯一 GET） |
| E-51~E-69（POST） | Host 精确白名单 + CSRF 双通道 + 方法（仅 POST） |
| PXE 数据面（DHCP/TFTP/HTTP） | **不经** `hostGuard`/`methodGuard`/`csrfGuard`；独立协议级校验（报文合法性、清单白名单、路径穿越拒绝、大小/超时上限） |

> **`isWritePath` 扩展（后端必须照做，架构 §9.5）**：现有 `middleware.go` 的 `isWritePath` 开头 `if !strings.HasPrefix(p, "/assets/") { return false }` 会提前早退，导致 `/pxe/...` 判不到写路径、GET 不 405。M4 需：① 把该前置早退**下移**；② 新增 `if p == "/pxe" { return false }`（E-50 放行）；③ 新增 `if strings.HasPrefix(p, "/pxe/") { return true }`（E-51~E-62、E-64~E-69，覆盖全部 `/pxe/` 前缀写端点，含本轮新增的 E-67/E-68/E-69）；④ 新增 `if strings.Contains(p, "/pxe/") { return true }`（E-63 `/assets/:id/pxe/boot-once`）。`csrfGuard` 按方法判定，无需改动即覆盖全部 POST。

### 1.4 状态码矩阵（M1 §1.4 + M4 补充）

| 场景 | HTTP | 响应体 | htmx 头 |
|---|---|---|---|
| 成功 GET 控制台（E-50） | 200 | 整页/主区片段 | 默认 |
| 成功写 / 成功只读刷新（E-51~E-69） | 200 | 目标片段（+ OOB Toast） | `HX-Retarget` + `HX-Reswap: outerHTML`（§4.2） |
| **业务/操作失败**（T-70~T-86 / T-12 / T-41） | **200** | 固定文案 Toast 或带错误片段 | `HX-Retarget: #toast-stack` + `HX-Reswap: beforeend` |
| 高危写二次确认（E-51/E-52/E-63） | **200** | 确认对话框片段 | `HX-Retarget: #dialog-slot` + `HX-Reswap: outerHTML` |
| CSRF 失败 | 403 | 最小 Toast(T-11) | `#toast-stack` + `beforeend` |
| 非法 Host / 畸形请求 | 400 | 最小错误片段(T-11) | `#toast-stack` + `beforeend` |
| 方法不允许（GET 写 E-51~E-69） | 405 | 最小错误片段(T-11) | `#toast-stack` + `beforeend` |
| 未预期内部错误 | 500 | C-19 脱敏页 / Toast(T-22) | `#toast-stack` + `HX-Trigger` |
| 启动致命失败 | —（不监听） | stdout | T-20/21/23/24/42/43（M1 同） |
| **PXE 数据面协议拒绝** | 404(HTTP) / ERROR(TFTP) / 静默丢弃(DHCP) | 协议语义响应，**无 Web Toast** | 无（见 §2.2 / §6.6） |

### 1.5 错误码体系（M1 §1.5 复用 + M4 新增）

- 对外文案 `T-xx`，模板化、**零插值**（不回显任何用户输入值：IP/网关/端口/OS 版本/文件名/路径/厂商/资产名/ISO 名/BMC 原文一律不进 Toast）。
- 内部日志：Web 面复用 `E-CSRF`/`E-HOST`/`E-METHOD`/`E-INTERNAL`；M4 新增 `E-PXE-*`（`E-PXE-DHCP-MALFORMED`/`E-PXE-DIST-INTEGRITY`/`E-PXE-BOOT-*`/`E-PXE-ISO-*` 等），仅记 `action`/`result`/`code`/`duration_ms`/脱敏计数。
- M4 复用 M1 `T-11`（CSRF/Host/方法）、`T-12`（资产不存在）、`T-22`（通用脱敏）、`T-41`（重复提交）；`T-51`/`T-61`（凭据口径）归一进 `T-82`。
- M4 新增 `T-70~T-86`（业务/操作层，200+Toast），完整固定文案见 §7。

---

## 2. 两面失败语义（D-05 适用边界，架构 DEC-M4-02 / PRD §2.3）

> 这是 M4 与前三里程碑最本质的差别，前后端必须分别实现，不得混用。

### 2.1 Web 管理面（E-50~E-69，走 `127.0.0.1:8080`）

继承 M1 全部守卫（Host 精确白名单 + CSRF 双通道 + 写操作全 POST + D-05）。**业务/操作失败一律 200 + 固定文案 Toast，绝不 4xx**；只有 CSRF(403)/Host(400)/方法(405)/系统(500) 用 4xx/5xx。成功 = 200 + `OK-PXE-xx` Toast + 片段刷新。

### 2.2 PXE 数据面（DHCP / TFTP / HTTP，独立监听集合）

| 协议 | 失败表现 | 对应 T-xx（仅管理面诊断汇总口径） | 是否产生 Web Toast |
|---|---|---|---|
| DHCP | 畸形/截断 DISCOVER/REQUEST、选项非法 → **静默丢弃 + 脱敏计数**；`off` 模式不响应 | T-72 | **否** |
| TFTP | 清单外文件 / `..` / 绝对路径 / 符号链接逃逸 → **TFTP ERROR 报文**；块重传耗尽 / 读写超时 → 终止会话；分发前哈希不符 → 拒绝分发 | T-73 / T-74 / T-86 | **否** |
| HTTP | 清单外路径 / 目录穿越 / 编码穿越 / 方法非 GET·HEAD → **404 / 405**；分发前哈希不符 → 404 + 拒绝分发 | T-75 / T-86 | **否** |

> **裁定**：数据面的 ERROR 报文 / 404 / 静默丢弃是**协议规范语义**，不视为「业务失败 4xx」，**不产生 Web Toast、不套用 D-05 / CSRF / Host 白名单**（PRD §2.3 D-05 适用边界澄清、A-PXE-01）。T-72~T-75 的文案只用于管理面诊断汇总展示，**绝不回给协议对端**。

---

## 3. CSRF 双通道与 D-05 落地（M4 细则）

### 3.1 token 模型（继承 DEC-03）

进程级单 token（M1 已在 `web.App.csrf` 内存态）；M4 所有 POST 端点复用同一 `X-CSRF-Token` 头 + 表单 `csrf_token` 兜底；含写表单/写按钮的 M4 片段重渲染必重新下发 token（与 M1 §7.2 一致）。E-50 控制台 GET 不校验（但仍下发 `csrf_token` 隐藏字段供后续 POST）。

### 3.2 M4 端点 CSRF 落地对照

| 端点 | 通道 | 失败表现 |
|---|---|---|
| E-51~E-69 POST | 头优先 → 表单兜底 | 403 + T-11 Toast（M1 一致） |
| E-50 GET | 不校验（GET） | — |

### 3.3 D-05 落地（M4）

```
业务/操作失败（T-70~T-86 / T-12 / T-41）→ 200 + 固定文案 Toast
  HX-Retarget: #toast-stack
  HX-Reswap:   beforeend
  （Toast 零插值：不回显 IP/端口/文件名/路径/资产名/OS 版本/BMC 原文）

高危写二次确认（E-51 启用 / E-52 停用 / E-63 联动下发 / standalone 模式）→ 200 + 确认对话框片段
  HX-Retarget: #dialog-slot
  HX-Reswap:   outerHTML
  （确认片段展示暴露面摘要/动作意图，但绝不插值用户输入值到 Toast；确认 POST 带 confirm=1 才执行）

成功写 / 成功只读刷新 → 200 + 目标片段（outerHTML）+ OOB Toast(OK-PXE-xx)
  HX-Retarget: <目标根 id>
  HX-Reswap:   outerHTML
  HX-Trigger:  {"showToast":{"level":"success","message":"<OK-PXE-xx 固定文案>"}}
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
| E-51 | opt-in 启用（对外开监听）；`standalone` 模式**追加**一次独立冲突警示 | `confirm!=1` → 200 + `#dialog-slot` 暴露面确认片段 | `confirm=1` → 执行 `Enable` |
| E-52 | 停用（关闭监听） | `confirm!=1` → 200 + `#dialog-slot` 确认片段 | `confirm=1` → 执行 `Disable` |
| E-63 | 经 M2/M3 下发「下次 PXE 启动」（资产维度高危） | `confirm!=1` → 200 + `#dialog-slot` 确认片段 | `confirm=1` → 执行下发 + 创建任务 |
| E-68 | 运行期启用总闸开 / 关（双闸之一；关闭立即停监听） | `confirm!=1` → 200 + `#dialog-slot` 确认片段（Action `optin-on`/`optin-off`） | `confirm=1` + `on=1`/`on=0` → 执行 `SetOptIn` |
| E-69 | 一键装机全链编排（覆盖当前活动引导链） | `confirm!=1` → 200 + `#dialog-slot` 确认片段（Action `install-once`，11 字段透传） | `confirm=1` → 执行 §5.3 六步编排 |

> 二次确认锁 + 按钮禁用 + 后端幂等兜底（EX-PXE-25）：重复启用/停用/下发/导入/总闸/一键装机不产生双启动/双下发/双产物，按幂等处理。E-67（GPL 二进制导入）为用户显式上传动作，**无二次确认**（同 E-61 口径）。

---

## 4. htmx 响应头与片段约定（M4 补充）

### 4.1 片段边界与根 id（继承 D-01 / M1 §4.1）

| 片段根 id | 归属端点 | 说明 |
|---|---|---|
| `#pxe-console` | E-50 | 控制台主区（服务状态/配置/资源/脚本/模板/ISO/任务/一键装机各区容器，含 `#pxe-status` 状态灯与 `#pxe-gpl` GPL 下载区），整页态为 `<html>` |
| `#pxe-status` | E-50（内联） | 两个前置资源状态灯：「引导器已就位 / 缺少引导器」「内核/initrd 已就位 / 尚未导入」 |
| `#pxe-gpl` | E-50（内联）/ E-67 | 四个 GPL 引导镜像官方下载地址（纯文本）+「导入并回填哈希」表单 |
| `#pxe-service` | E-51 / E-52 / E-53 / E-68 | 服务状态区（状态/DHCP 模式/监听摘要/总闸徽章与开关按钮） |
| `#pxe-config` | E-54 | 配置表单区 |
| `#pxe-resources` | E-55 / E-56 / E-67 | 资源清单 / 校验结果 / GPL 导入回填结果区 |
| ~~`#pxe-script`~~ | ~~E-57 / E-58~~（已删除） | **老式脚本/菜单生成与只读预览区已下线**：路由与片段一并删除，菜单改由 E-69 一键装机从固定 OS 模板渲染（`install_menu*.txt`）；装机配置页保留纯文本模板管理 |
| `#pxe-templates` | E-59 / E-60 | 四模板清单 / 渲染结果区 |
| `#pxe-iso` | E-61 / E-62 | ISO 导入结果 / 已导入产物清单区 |
| `#pxe-tasks` | E-63（联动创建任务）/ E-64 / E-65 / E-66 | 装机任务列表 / 阶段进度区 |
| `#pxe-oneclick` | E-69 | 一键装机区（表单态 / 结果态：5 个 URL + 下一步提示；也作 E-69 确认 POST 的 `hx-target`） |
| `#dialog-slot` | E-51/E-52/E-63/E-68/E-69 二次确认 | 固定挂载点（`#main` 之外），沿用 M1；确认成功统一由 `dialogSlotClearHTML()` OOB 清空 |
| `#toast-stack` | 全部失败/成功 Toast | 固定挂载点（`#main` 之外），沿用 M1 |

- 上述片段**唯一根 + 稳定 id**；`#dialog-slot`/`#toast-stack` 等固定挂载点仍在 `#main` 之外。
- 禁止内联 `<script>`；进度刷新由 htmx 原生 `hx-trigger="every 5s"` 驱动（见 §4.3）。

### 4.2 片段统一 `HX-Reswap: outerHTML`（延续 M1 BUG-02 / M3 `handler_redfish.go`）

- M4 **全部业务片段**的片段根 id 与 `HX-Retarget` 目标区域**同名**（如 `HX-Retarget: #pxe-resources` + 片段根 `<div id="pxe-resources">`）。若用 `innerHTML` 会产生嵌套重复 id（M1 BUG-02）；尤其 `#pxe-tasks` / `#pxe-resources` 自带 htmx 轮询节点，用 `innerHTML` 会叠加双层轮询节点。故**统一 `HX-Reswap: outerHTML` 整体替换**。
- **唯一例外**：追加型 Toast 用 `HX-Retarget: #toast-stack` + `HX-Reswap: beforeend`（Toast 是追加而非替换根）。安全边界 `reject()` 的最小 Toast 亦为 `beforeend`（M1 冻结）。
- 二次确认片段：`HX-Retarget: #dialog-slot` + `HX-Reswap: outerHTML`；确认成功后 OOB 清空对话框（M3 `redfishActionSuccess` 范式）。
- **统一 OOB 清空机制 `dialogSlotClearHTML()`**：`internal/web/oob.go` 定义该函数返回逐字固定的 `<div id="dialog-slot" class="wb-dialog-slot" hx-swap-oob="true"></div>`，是**所有确认成功出口的统一关闭机制**。凡「确认弹框触发的成功写」——M4 `pxeActionSuccess`（E-51/E-52/E-68/E-69）、`pxeBootSuccess`（E-63），以及 M2/M3/M5 的 `redfishActionSuccess`、`writeSuccess`、批量编排 create/cancel/retry/skip 等——都在成功响应体后追加这一段，由 htmx 以 OOB outerHTML 替换 `#dialog-slot` 从而关闭弹框。前端 `app.js` 另有**收窄后的兜底**：仅当收到 success Toast 且本次请求确实由 `#dialog-slot` 内确认表单发起时，才补关一次，避免误关一个本该保留的对话框；失败提示保留确认框供重试。

### 4.3 无自有 `setInterval` + 前端真源/镜像同步

- **禁止自有 `setInterval` 自动触发**（`scripts/sync_static.sh` 的 `grep -RIn 'setInterval'` 门禁）；进度/状态轮询一律用 htmx 原生 `hx-trigger="every 5s"`（`hx-get`/`hx-post` 到 E-53/E-65，配 §4.2 的 `outerHTML` 防叠加）。
- 前端唯一真源 `project/frontend/{static,templates}`；镜像 `project/backend/internal/web/{static,templates}` 由 `scripts/sync_static.sh` 生成（**GENERATED，禁止手改**）。M4 新增片段真源：`pxe_console.html` / `pxe_service.html` / `pxe_config.html` / `pxe_resources.html` / `pxe_script.html` / `pxe_templates.html` / `pxe_iso.html` / `pxe_tasks.html` / `pxe_confirm.html`；`web.NewRenderer()` 的 `fs.Glob(FS,"templates/*.html")` + `ParseFS` 自动收集，无需改 `render.go`。
- 禁 CDN 外链、禁内联 `<script>`（`check_no_cdn.sh`）；自研纯文本应答模板放 `internal/pxe/templates/*.txt`（pxe 包内独立 `//go:embed`，不进镜像、非 Web 片段）；**GPL 二进制绝不 embed**。

### 4.4 htmx 响应头清单

`HX-Retarget` / `HX-Reswap` / `HX-Trigger` / `HX-Push-Url` 同 M1/M2/M3；M4 无 SSE、无 SSE 专属头。E-50 整页导航可用 `HX-Push-Url: /pxe`（沿用 M1 整页切换）。

---

## 5. 完整端点契约卡 E-50~E-69

### 5.1 端点总览表（M4）

| 编号 | 方法 | 路径 | 用途 | 目标 / swap | 守卫 | 主要失败码 | 成功文案 | 二次确认 |
|---|---|---|---|---|---|---|---|---|
| E-50 | GET | `/pxe` | iPXE 装机服务控制台整页/主区 | `#main` / 默认 | Host | T-12 / T-70 | — | 否 |
| E-51 | POST | `/pxe/service/enable` | 显式 opt-in 启用装机服务 | `#pxe-service` / `#dialog-slot` | Host+CSRF+方法 | T-70/T-71/T-77/T-85 | OK-PXE-01 | **是** |
| E-52 | POST | `/pxe/service/disable` | 停用装机服务 | `#pxe-service` / `#dialog-slot` | Host+CSRF+方法 | T-70 | OK-PXE-02 | **是** |
| E-53 | POST | `/pxe/service/status` | 服务状态/监听/DHCP 模式查看 | `#pxe-service` | Host+CSRF+方法 | T-70 | — | 否 |
| E-54 | POST | `/pxe/config` | 保存数据面配置（不触碰主 Web） | `#pxe-config` | Host+CSRF+方法 | T-85/T-71 | OK-PXE-10 | 否 |
| E-55 | POST | `/pxe/resources` | 资源清单查看（manifest + 就位/校验状态） | `#pxe-resources` | Host+CSRF+方法 | T-70 | — | 否 |
| E-56 | POST | `/pxe/resources/verify` | 触发防篡改清单校验（存在性 + SHA256） | `#pxe-resources` | Host+CSRF+方法 | T-76/T-77/T-86 | OK-PXE-03 | 否 |
| ~~E-57~~ | ~~POST~~ | ~~`/pxe/script/generate`~~ | **已删除（老式脚本生成）**：路由移除，调用返回 404；编号空置不复用 | — | — | — | — | — |
| ~~E-58~~ | ~~POST~~ | ~~`/pxe/script/preview`~~ | **已删除（脚本/菜单只读预览）**：路由移除，调用返回 404；编号空置不复用 | — | — | — | — | — |
| E-59 | POST | `/pxe/templates` | 四份默认应答模板清单 | `#pxe-templates` | Host+CSRF+方法 | T-70 | — | 否 |
| E-60 | POST | `/pxe/templates/render` | 渲染指定应答模板（变量替换） | `#pxe-templates` | Host+CSRF+方法 | T-79 | OK-PXE-05 | 否 |
| E-61 | POST | `/pxe/iso/import` | ISO 导入 + ISO9660 内核提取 | `#pxe-iso` | Host+CSRF+方法 | T-80/T-81 | OK-PXE-06 | 否 |
| E-62 | POST | `/pxe/iso/list` | 已导入 ISO 与提取产物清单 | `#pxe-iso` | Host+CSRF+方法 | T-70 | — | 否 |
| E-63 | POST | `/assets/:id/pxe/boot-once` | 经 M2/M3 下发「下次 PXE 启动」 | `#dialog-slot` / `#pxe-tasks` | Host+CSRF+方法 | T-70/T-82/T-12 | OK-PXE-07 / OK-PXE-08 | **是** |
| E-64 | POST | `/pxe/tasks` | 装机任务列表 | `#pxe-tasks` | Host+CSRF+方法 | T-83 | — | 否 |
| E-65 | POST | `/pxe/tasks/status` | 装机任务状态/阶段进度详情 | `#pxe-tasks` | Host+CSRF+方法 | T-83/T-84 | — | 否 |
| E-66 | POST | `/pxe/tasks/cancel` | 取消任务（状态机预留枚举，可延后） | `#pxe-tasks` | Host+CSRF+方法 | T-83 | OK-PXE-09 | 否 |
| E-67 | POST | `/pxe/resources/import` | 用户自备 GPL 引导镜像导入 + SHA256 回填 | `#pxe-resources` | Host+CSRF+方法 | T-80/T-76 | OK-PXE-11 | 否 |
| E-68 | POST | `/pxe/service/optin` | 运行期「启用总闸」开 / 关（高危二次确认） | `#pxe-service` / `#dialog-slot` | Host+CSRF+方法 | T-70 | OK-PXE-12 / OK-PXE-13 | **是** |
| E-69 | POST | `/pxe/install/once` | 一键装机（全链编排，自动打通引导链，高危二次确认） | `#pxe-oneclick` / `#dialog-slot` | Host+CSRF+方法 | T-70/T-77/T-80/T-81/T-85/T-86 | OK-PXE-14 | **是** |

> 端点红线（继承 M1/M2/M3）：① E-50 唯一 GET（仅 Host 保护），其余全 POST + CSRF 双通道；② 任何响应体不含 `password`/`password_enc`/`username 值`/真实口令/密钥；③ 错误响应脱敏、固定文案不插值用户输入；④ Host 精确白名单；⑤ `/health` 不含敏感值；⑥ D-05：业务失败一律 200 + Toast；⑦ 片段根 id 唯一、`HX-Reswap: outerHTML`（§4.2）；⑧ 数据面协议服务不适用 Web 守卫（§2.2 / §6）。

### 5.2 逐端点契约卡

#### E-50 `GET /pxe` — iPXE 装机服务控制台

- 请求：无业务参数；Host 白名单；仅 GET。
- 前置：`a.pxe == nil`（未装配）或 `status != 运行中` 不作为拒绝理由——控制台**恒可打开**以查看「已停用」态与暴露面提示；仅当资源装配出现系统级异常 → 500 / T-22。
- 成功：`200` `text/html`，整页/主区片段（根 `#pxe-console` / `<html>`），含七区：服务状态区、配置区、资源清单校验区、脚本/菜单生成区、应答模板区、ISO 导入区、装机任务区；含 `#dialog-slot`、`csrf_token` 隐藏字段；未 opt-in 时展示「已停用（默认）」+ 暴露面提示（将监听的地址/端口/DHCP 模式/影响范围，BR-PXE-15）。
- 失败：业务层失败（T-70 仅作为内联状态提示，不阻断整页）；系统级 500 → C-19 脱敏页。
- 响应根 id：`#pxe-console`（片段态）/ `<html>`（整页态）。二次确认：否。htmx 头：整页导航 `HX-Push-Url: /pxe`。
- 组件：C-PXE-Console。ViewModel：`PxeConsoleData`（§9）。

#### E-51 `POST /pxe/service/enable` — 显式 opt-in 启用（高危二次确认）

- 请求：`csrf_token`（双通道）；`confirm=1` 才执行；可选携带 E-54 已保存配置或沿用当前 `PXEConfig`。仅 POST。
- 二次确认：**首次 POST（`confirm!=1`）不执行**，返回 `200` + `#dialog-slot` 确认片段（展示将开放的监听地址/端口/DHCP 模式/「会向内网提供 PXE 服务」警示 + 确认/取消；`standalone` 模式**追加**独立冲突警示「可能与现有 DHCP 服务冲突导致网络故障」）。
- 执行流程（确认 POST）：校验 `OOB_PXE_OPTIN==1`（否则 T-70）→ `PXEConfig.Validate()`（V-PXE-02/03/04，非法 → T-85）→ 端口未占用/绑定权限（失败 T-71）→ 资源清单自检（缺 GPL → T-77 **告警不阻断启用**，A-PXE-07）→ 启动 DHCP/TFTP/HTTP 三独立监听（任一失败全回滚 → T-71、state 回「已停用」）→ state=运行中。
- 成功：`200` + `#pxe-service` 片段（`outerHTML`）+ OOB 清空 `#dialog-slot` + `HX-Trigger` 成功 Toast（**OK-PXE-01**）；随后前端轮询 E-53 刷新状态区。
- 失败：`200` + 固定文案 Toast（T-70/T-71/T-77/T-85）；幂等兜底：已「运行中」重复点击按幂等处理，不双启动。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#pxe-service`。htmx 头：确认态 `HX-Retarget:#dialog-slot`+`HX-Reswap:outerHTML`；结果态 `HX-Retarget:#pxe-service`+`HX-Reswap:outerHTML`；失败态 `#toast-stack`+`beforeend`。
- **绝不**：改 `127.0.0.1:8080` 主 Web 绑定；复用主 Router；经 `hostGuard`/`csrfGuard` 之外的路径创建监听。
- 组件：C-PXE-ServiceEnable。

#### E-52 `POST /pxe/service/disable` — 停用装机服务（高危二次确认）

- 请求：`csrf_token`（双通道）；`confirm=1` 才执行；仅 POST。
- 二次确认：首次 POST → `200` + `#dialog-slot` 确认片段（展示「停用后将不再响应任何 PXE 请求」）。
- 执行流程（确认 POST）：`Disable()` 关闭三独立监听（幂等）→ state=已停用；停用后不再响应任何 PXE 请求（§2.3 铁律④）。
- 成功：`200` + `#pxe-service` 片段（`outerHTML`）+ OOB 清空 `#dialog-slot` + Toast（**OK-PXE-02**）。
- 失败：`200` + T-70（服务未启用即操作的幂等态按 OK-PXE-02 或 T-70 兜底，不报错崩）；系统级 500 → T-22。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#pxe-service`。htmx 头同 E-51。
- 组件：C-PXE-ServiceDisable。

#### E-53 `POST /pxe/service/status` — 服务状态 / 监听 / DHCP 模式查看

- 请求：`csrf_token`（双通道）；无业务参数；仅 POST。（htmx `hx-trigger="every 5s"` 轮询此端点。）
- 流程：`Status()` 读进程内状态机；返回状态枚举、DHCP 模式、监听摘要（地址/端口，仅用于状态区展示，**不进 Toast**）。
- 成功：`200` + `#pxe-service` 片段（`outerHTML`），无 Toast。
- 失败：`200` + T-70（未启用时按「已停用」态渲染，不启动监听；诊断口径）。
- 响应根 id：`#pxe-service`。htmx 头：`HX-Retarget:#pxe-service`+`HX-Reswap:outerHTML`（**必须 outerHTML**，防轮询节点叠加）。组件：C-PXE-ServiceStatus。

#### E-54 `POST /pxe/config` — 保存数据面配置（不触碰主 Web）

- 请求字段（`csrf_token` + 表单）：`bind`（**单播 IP 字面量；Web 控制台改为本机网卡 IPv4 下拉选择，由后端枚举非回环/非链路本地地址**，仍接受合法字面量）、`dhcp_port` / `tftp_port` / `http_port`（1–65535 整数）、`dhcp_mode`（`off`/`proxy`/`standalone`）、`asset_dir`、`next_server`（IP 字面量）、`iso_max_bytes`（**Web 表单已隐藏，仍可被 API 接受；生产优先用环境变量 `OOB_PXE_ISO_MAX_BYTES` 设置，默认 32 GiB**）、`secure_boot_mode`（`disable_sb`/`signed_shim`）、`task_timeout`。仅 POST。
- 校验（架构 §3.2 / V-PXE-02/03/04）：`bind` 拒绝 `0.0.0.0`/`::`/通配/空/域名、拒绝等于主 Web `127.0.0.1:8080` 组合（→ **T-85**）；端口范围/占用/权限（→ T-85/T-71）；`dhcp_mode` 枚举（→ T-85）；`standalone` 需额外确认标记。
- 成功：`200` + `#pxe-config` 片段（`outerHTML`）+ Toast（**OK-PXE-10**）；配置进程内瞬时、默认不跨重启持久化。
- 失败：`200` + T-85 / T-71（零插值，不回显用户填写的地址/端口值）。
- 响应根 id：`#pxe-config`。htmx 头：`HX-Retarget:#pxe-config`+`HX-Reswap:outerHTML`。组件：C-PXE-Config。
- **红线**：响应体与后续任何 Toast 绝不回显「试图修改主 Web 监听」的具体输入值；`config.Addr` 冻结不变。

#### E-55 `POST /pxe/resources` — 资源清单查看

- 请求：`csrf_token`（双通道）；无业务参数；仅 POST。
- 流程：`Resources()` 读 `manifest.json`，逐项计算 `present`（存在性），展示 `name`/`arch`/`version`/`license`/`source`/`kind`/就位与校验状态；缺失 GPL 项明确标注「安装包附带、仍缺失请用官方地址导入」（T-77 文案口径，但**作为清单内联标注**，非 Toast）。
- 成功：`200` + `#pxe-resources` 片段（`outerHTML`），无 Toast。
- 失败：`200` + T-70（未启用态按只读清单渲染）；manifest 本身非法 → T-76。
- 响应根 id：`#pxe-resources`。htmx 头：`HX-Retarget:#pxe-resources`+`HX-Reswap:outerHTML`。组件：C-PXE-Resources。ViewModel：`PxeResourcesData`（§9，含 `[]ResourceEntry`，**无任何凭据字段**）。

#### E-56 `POST /pxe/resources/verify` — 触发防篡改清单校验

- 请求：`csrf_token`（双通道）；无业务参数；仅 POST。
- 流程：`Verify()` 对已就位项计算 SHA256 与 manifest `expected_sha256` 比对；`generated/` 前缀且 `Source=="generated"` 的自研产物豁免进程内 HMAC（SHA256 仍强制），外部 GPL/kernel/initrd/ISO 项 HMAC 不放宽（架构 DEC-M4-05 / §6.4）；逐项标注「校验通过/校验失败」；**校验结果不伪造「已就位」**。
- 成功（全通过）：`200` + `#pxe-resources` 片段（`outerHTML`，各项「校验通过」标记）+ Toast（**OK-PXE-03**）。
- 失败：缺文件/哈希不符/清单项非法 → **T-76**；缺 GPL 引导镜像 → **T-77**；分发前完整性不符 → **T-86**（均 200 + 固定文案 Toast）。**失败时同样回传 `#pxe-resources` 片段（`outerHTML`）并按 `PxeResourcesData.FailedItems` 渲染逐项明细**（名称/校验状态，脱敏、不含路径与用户输入值），Toast 文案零插值。
- 响应根 id：`#pxe-resources`。htmx 头：成功与失败均 `HX-Retarget:#pxe-resources`+`HX-Reswap:outerHTML`（失败另附固定文案 Toast）。组件：C-PXE-ResourcesVerify。
- 脱敏：校验结果写任务/日志时**不记录完整路径与用户输入值**（PRD §3.2）。

#### ~~E-57 / E-58~~ — 已删除端点（调用返回 404）

> **状态：已彻底删除（本轮定稿）。** `POST /pxe/script/generate`（原「生成 iPXE 脚本 + 启动菜单」）与 `POST /pxe/script/preview`（原「脚本/菜单只读预览」）两个路由已从 `internal/web/router.go` 移除，调用返回 **404**；`ScriptVars` / `ScriptResult` / `GenerateScript` / `PreviewScript` / `ValidateScriptVars` / `buildScript` 已从 `internal/pxe` 删除，`#pxe-script` 片段与 `PxeScriptData` ViewModel 同步下线。**不要再按下列旧契约实现或测试。**
>
> **替代路径（现役契约）**：
> - 菜单不再由表单「生成」，改为**按 OS 从固定模板渲染**：`install_menu.txt`（麒麟 / 欧拉 / centos-rhel 通用）、`install_menu_ubuntu.txt`（autoinstall）、`install_menu_windows.txt`（wimboot）。
> - 一键装机唯一入口 **E-69 `POST /pxe/install/once`**，后端唯一编排入口 `PrepareInstall(in InstallInput) (InstallPlan, error)`；**权威事实源是 `InstallInput.TargetOS` + `InstallInput.ISOSha12`**（12 位小写 hex，锁定 `iso/<sha12>/` 介质目录），`kernel` / `initrd` / `install_url` 按 `sha12` 精确取，多 ISO 不串扰。
> - `answer_file` 手填字段已下线：Ubuntu autoinstall 由 `PrepareInstall` 自动落盘 `answer/<stem>/user-data` + `answer/<stem>/meta-data`；装机配置页保留的是**纯文本模板管理**（E-59 / E-60），不再是「生成脚本 / 只读预览」。
> - 保留的共享渲染函数（`substitute` / `assertNoPlaceholder` / `shortHash` / `writeGenerated` / `escapeIPXE` / `baseTemplateVars` / `ipxeSafe` / `validIPv4`）仅供 E-60 应答渲染与 `install.go` 使用，不构成对外端点。
>
> **兼容标注**：告警码 `T-78`（固定文案保留于 `internal/web/texts.go`）与 `OK-PXE-04` 语义随老链路失效，**保留兼容、不再由任何端点触发**；运行期门禁如仍引用，按「已下线/保留兼容」处理，不删除码本身（细节见 §7 / §8）。

#### E-59 `POST /pxe/templates` — 四份默认应答模板清单

- 请求：`csrf_token`（双通道）；无业务参数；仅 POST。
- 流程：`Templates()` 列出 `kickstart`/`preseed`/`autoinstall`/`unattend` 四份自研纯文本模板（自有许可证）。
- 成功：`200` + `#pxe-templates` 片段（`outerHTML`），无 Toast。
- 失败：`200` + T-70（未启用态按只读清单渲染）。
- 响应根 id：`#pxe-templates`。htmx 头：`HX-Retarget:#pxe-templates`+`HX-Reswap:outerHTML`。组件：C-PXE-Templates。

#### E-60 `POST /pxe/templates/render` — 渲染指定应答模板

- 请求字段（`csrf_token` + 表单）：`template`（四枚举之一）、变量 `map`（`os_version`/`target_ip`/`gateway` 等，口令/产品密钥/域凭据**一律占位符**）。仅 POST。
- 校验（BR-PXE-08/09 / V-PXE-09）：模板存在、变量白名单、渲染后无未替换占位符、结果不含真实口令/密钥。
- 成功：`200` + `#pxe-templates` 片段（`outerHTML`，渲染文本转义展示）+ Toast（**OK-PXE-05**）；产物记 SHA256 + HMAC 签名。
- 失败：模板缺失/变量非法/占位符残留 → **T-79**。
- 响应根 id：`#pxe-templates`。htmx 头：成功 `HX-Retarget:#pxe-templates`+`HX-Reswap:outerHTML`；失败 `#toast-stack`+`beforeend`。组件：C-PXE-TemplateRender。
- **脱敏**：渲染结果及任何 Toast **绝不携带**真实口令/产品密钥/域凭据值。

#### E-61 `POST /pxe/iso/import` — ISO 导入 + ISO9660 内核提取

- 请求：`csrf_token`（双通道）；`multipart/form-data` ISO 文件（或本地已放置 ISO 的相对路径）；仅 POST。
- 校验（BR-PXE-10 / V-PXE-10/11/12 / 架构 DEC-M4-06）：大小上限 `OOB_PXE_ISO_MAX_BYTES`（默认 32 GiB；Web 上传经 `io.LimitReader` 流式落临时文件后再导入，不再整文件读入内存）、扩展名/路径白名单、非符号链接；解析 ISO9660 PVD/路径表/目录记录；仅提取 `vmlinuz`/`initrd`；**文件名白名单 + 固定输出目录 + 原子落盘**，绝不把 ISO 内路径拼进文件系统路径；失败不落半成品。
- 成功：`200` + `#pxe-iso` 片段（`outerHTML`，产物列表 + SHA256）+ Toast（**OK-PXE-06**）；产物自动纳入资源清单（E-62 可列出）。
- 失败：非 ISO9660/读取失败/损坏/大小超限/路径非法 → **T-80**；未找到内核/不支持布局/Windows WIM → **T-81**（明确「WIM 提取不做」）。均 200 + Toast，不落半成品。
- 响应根 id：`#pxe-iso`。htmx 头：成功 `HX-Retarget:#pxe-iso`+`HX-Reswap:outerHTML`；失败 `#toast-stack`+`beforeend`。组件：C-PXE-ISOImport。
- 脱敏：Toast 不回显 ISO 完整路径/文件名；日志不记完整路径（PRD §10.4）。

#### E-62 `POST /pxe/iso/list` — 已导入 ISO 与提取产物清单

- 请求：`csrf_token`（双通道）；无业务参数；仅 POST。
- 流程：`ISOList()` 列出已导入 ISO 与其提取产物（`vmlinuz`/`initrd`，含 SHA256 前缀/大小/kind）。
- 成功：`200` + `#pxe-iso` 片段（`outerHTML`），无 Toast。
- 失败：`200` + T-70。
- 响应根 id：`#pxe-iso`。htmx 头：`HX-Retarget:#pxe-iso`+`HX-Reswap:outerHTML`。组件：C-PXE-ISOList。

#### E-63 `POST /assets/:id/pxe/boot-once` — 经 M2/M3 下发「下次 PXE 启动」（高危二次确认）

- 请求：路径参数 `id`（资产主键）；`csrf_token`（双通道）；`confirm=1` 才执行；仅 POST。
- 前置校验（PRD §3.5 / V-PXE-14）：`id` 不存在 → **T-12**（200+Toast，复用 M1，D-05）；`protocol` 非 `IPMI`/`Redfish` → **T-82**；`has_credential` 未设置 → **T-82**（M4 **不读取凭据内容**，仅用 `a.svc.Get` 白名单视图的派生布尔）；装机服务未启用 → **T-70**（避免下发后无服务可引导）。
- 二次确认：首次 POST（`confirm!=1`）→ `200` + `#dialog-slot` 确认片段（展示动作意图「下次 PXE 启动（一次性，不改持久启动顺序）」+ 资产维度摘要，**不回显凭据/资产名到 Toast**）。
- 执行流程（确认 POST）：`a.pxe.SetBootPxeOnce(id, protocol)` → `BootDispatcher` 按 `protocol` 分流到 `ipmi.Service.SetBootPxeOnce(id)` / `redfish.Service.SetBootPxeOnce(id)`（**复用其 `openConn` 凭据内部化**；IPMI 走 chassis bootparam set bootflag force_pxe；Redfish 走 `PATCH Systems/{id}` 的 `Boot/BootSourceOverrideEnabled=Once` + `BootSourceOverrideTarget=Pxe`）→ 创建装机任务（阶段「已下发 PXE 启动」）。**M4 自身零 `Decrypt`/`CredentialOf` 调用点**（架构 DEC-M4-04 / M4-R-06）。
- 成功：`200` + `#pxe-tasks` 片段（`outerHTML`，含新任务）+ OOB 清空 `#dialog-slot` + Toast（**OK-PXE-07** + **OK-PXE-08**）。
- 失败：通道不可用/能力未就绪/凭据缺失/BMC 返回失败/不支持 → **T-82**（200 + Toast，**脱敏，不回显 BMC 原文/资产名/用户输入**）；能力未就绪（老 fake 未实现独立能力接口）以 T-82 明示，不编造既有能力（A-PXE-04）。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#pxe-tasks`。htmx 头：确认态 `HX-Retarget:#dialog-slot`+`HX-Reswap:outerHTML`；结果态 `HX-Retarget:#pxe-tasks`+`HX-Reswap:outerHTML`；失败 `#toast-stack`+`beforeend`。组件：C-PXE-BootOnce。

#### E-64 `POST /pxe/tasks` — 装机任务列表

- 请求：`csrf_token`（双通道）；无业务参数；仅 POST。（htmx `hx-trigger="every 5s"` 轮询。）
- 流程：`Tasks()` 列出进程内瞬时任务（`TaskView`），含阶段时间线；**不承诺 OS 内部安装进度百分比**（BR-PXE-12，UI 常驻边界说明）。
- 成功：`200` + `#pxe-tasks` 片段（`outerHTML`），无 Toast。
- 失败：`200` + T-83（任务列表空/已清理按空态渲染）。
- 响应根 id：`#pxe-tasks`。htmx 头：`HX-Retarget:#pxe-tasks`+`HX-Reswap:outerHTML`（**必须 outerHTML**，防轮询节点叠加）。组件：C-PXE-Tasks。

#### E-65 `POST /pxe/tasks/status` — 装机任务状态 / 阶段进度详情

- 请求：`csrf_token` + `task_id`；仅 POST。（htmx `hx-trigger="every 5s"` 轮询。）
- 流程：`TaskStatus(task_id)` 返回阶段枚举时间线（`待引导`→`已下发 PXE 启动`→`DHCP 已响应`→`引导文件已分发(iPXE)`→`脚本已下发`→`内核+initrd 已分发`→`应答文件已分发`→`引导阶段完成(移交 OS)`；旁路 `失败`/`超时`/`已取消(预留)`）；阶段**仅由服务端可观测的引导事件驱动**，`引导阶段完成` 后不展示 OS 安装百分比。
- 成功：`200` + `#pxe-tasks` 片段（`outerHTML`），无 Toast。
- 失败：任务 id 非法/已被清理 → **T-83**；超过 `OOB_PXE_TASK_TIMEOUT`（默认 15m）无新事件 → **T-84**（200 + Toast，停止推进阶段）。
- 响应根 id：`#pxe-tasks`。htmx 头：成功 `HX-Retarget:#pxe-tasks`+`HX-Reswap:outerHTML`；失败 `#toast-stack`+`beforeend`。组件：C-PXE-TaskStatus。

#### E-66 `POST /pxe/tasks/cancel` — 取消任务（可延后，状态机预留枚举）

- 请求：`csrf_token` + `task_id`；仅 POST。
- 流程：`CancelTask(task_id)` 把任务标记为 `已取消(预留)`；**若本阶段不实现取消，则本编号预留**（PRD §7.1 注），端点返回 T-83 幂等空态，不得产生半成品状态。
- 成功（若实现）：`200` + `#pxe-tasks` 片段（`outerHTML`）+ Toast（**OK-PXE-09**）。
- 失败：任务 id 非法/已清理 → **T-83**。
- 响应根 id：`#pxe-tasks`。htmx 头：成功 `HX-Retarget:#pxe-tasks`+`HX-Reswap:outerHTML`；失败 `#toast-stack`+`beforeend`。组件：C-PXE-TaskCancel。

### 5.3 本轮新增端点契约卡 E-67~E-69（一键打通引导链）

> 三个端点均沿用 §1~§4 全局契约：POST + CSRF 双通道 + Host 精确白名单 + 方法守卫（由全局中间件统一负责，`isWritePath` 已覆盖 `/pxe/` 前缀）；业务失败一律 200 + 固定文案 Toast（D-05），成功一律 200 + 片段 + `HX-Trigger showToast`。E-68 / E-69 为高危二次确认，成功后统一以 `dialogSlotClearHTML()` OOB 清空 `#dialog-slot`（§4.2），前端另有收窄兜底。

#### E-67 `POST /pxe/resources/import` — 用户自备 GPL 引导镜像导入 + SHA256 回填

- 请求：`csrf_token`（双通道）；`asset_name`（清单内 `gpl_binary` 名称，白名单，对应四个 GPL 引导镜像之一）；`asset_file`（`multipart/form-data` 二进制，≤ 64 MiB = `MaxGPLBinaryBytes`）。仅 POST。
- 守卫：Host 精确白名单 + CSRF 双通道 + 方法（仅 POST）。**不要求服务已启用、无二次确认**（与 E-61 同口径：用户导入自己合法持有的二进制，属显式可逆动作）。
- 流程：`ImportGPLAsset(name, data)` 写盘到资源目录 `boot/<name>` → 重算**真实 SHA256** → 回填 `manifest.json` 对应项 `expected_sha256`（防假绿：只有真实上传才回填，占位全 0 哈希不假绿）。
- 成功：`200` + `#pxe-resources` 片段（`outerHTML`）+ `HX-Trigger` 成功 Toast（**OK-PXE-11**）。此端点无对话框需清空。
- 失败：文件空 / 超限 / 读取失败 → **T-80**；清单项非法 / 写盘 / 清单持久化失败 → **T-76**。均 200 + 固定文案 Toast。
- 响应根 id：`#pxe-resources`。htmx 头：`HX-Retarget:#pxe-resources`+`HX-Reswap:outerHTML`；失败 `#toast-stack`+`beforeend`。组件：C-PXE-GPLImport。ViewModel：`PxeResourcesData`（含 `ImportSummary`）。
- 合规红线：工具**不 `//go:embed` 进主程序、不静态链接、不伪造** GPL 二进制；现役分发包以旁置 `gpl-assets/` 随包附带，启动时落盘并回填真实 SHA256（见 `20_m4_architecture.md` §4.1a）；删除该目录即降级为「用户自备 + 官方地址导入」。至少一个架构的加载器真实就位后，E-69 的引导链才会通过（否则 T-77）。页面 `#pxe-gpl` 只给四个官方下载地址（纯文本）与本按钮。

#### E-68 `POST /pxe/service/optin` — 运行期「启用总闸」开 / 关（高危二次确认）

- 请求：`csrf_token`（双通道）；`on`（`"1"` 开 / `"0"` 关）；`confirm=1` 才执行。仅 POST。
- 二次确认：首次 POST（`confirm!=1`）→ `200` + `#dialog-slot` 确认片段（Action 枚举 `optin-on` / `optin-off`；开提示「将允许装机服务监听 DHCP/TFTP/HTTP 等高危端口」，关提示「会立即停止 DHCP/TFTP/HTTP 监听，进行中的引导任务将中断」）。确认 POST 带 `on` + `confirm=1` 才执行。
- 执行流程（确认 POST）：`SetOptIn(on, ConfirmEnable)`；`on=true` 仅置运行期放行位，**绝不自动起监听**（总闸 = 环境变量 `OOB_PXE_OPTIN` 权威 ∨ 页面运行期放行；起监听仍须 E-51 `Enable(cfg,"1")`）；`on=false` 立即 `stopListeners()` 幂等停止 DHCP/TFTP/HTTP 三监听。`confirm!=ConfirmEnable` 返回当前状态 + T-70，不改动任何状态。
- 成功：`200` + `#pxe-service` 片段（`outerHTML`，徽章「总闸已开启 / 未开启」即时刷新）+ OOB 清空 `#dialog-slot`（`dialogSlotClearHTML()`）+ `HX-Trigger` 成功 Toast（`on=1` → **OK-PXE-12**；`on=0` → **OK-PXE-13**）。
- 失败：`confirm!=1` → **T-70**（不改动状态）；系统级 500 → T-22。均 200 + 固定文案 Toast。
- 响应根 id：确认态 `#dialog-slot`；结果态 `#pxe-service`。htmx 头：确认态 `HX-Retarget:#dialog-slot`+`HX-Reswap:outerHTML`；结果态 `HX-Retarget:#pxe-service`+`HX-Reswap:outerHTML`；失败 `#toast-stack`+`beforeend`。组件：C-PXE-ServiceOptIn。ViewModel：`PxeServiceData`（含 `OptInEnabled`）。

#### E-69 `POST /pxe/install/once` — 一键装机（全链编排，自动打通引导链，高危二次确认）

- 请求：`csrf_token`（双通道）；11 个纯文本字段 `bind` / `next_server` / `dhcp_mode` / `target_ip` / `gateway` / `os_type` / `os_version` / `hostname` / `template` / `iso_path` / `asset_id`（字段名与 `#pxe-oneclick-form` 各 input `name` 严格对齐，无 multipart/file）；`confirm=1` 才执行。仅 POST。
- 字段：`bind` 必填单播 IP（不能 `0.0.0.0` / `127.0.0.1`）；`next_server` 留空取 `bind`；`dhcp_mode` 默认 `proxy`（`proxy`/`standalone`）；`target_ip`/`gateway` IPv4 字面量；`os_type` ∈ `ubuntu`/`centos-rhel`/`kylin`/`uos`/`openeuler`/`debian`/`suse`/`windows`；`os_version`、`hostname` 字符白名单；`template` ∈ `kickstart`/`preseed`/`autoinstall`/`unattend`；`iso_path` 留空复用已导入内核/initrd；`asset_id` 可选，填则自动下发「下次 PXE 启动」。
- 二次确认：首次 POST（`confirm!=1`）→ `200` + `#dialog-slot` 确认片段（Action `install-once`，11 字段作为隐藏域透传、无成功 Toast、无 OOB 清空）。确认 POST 带 `confirm=1` + 全部字段。
- 执行流程（确认 POST，任一步业务失败 200 + Toast、不落半成品）：① 读当前配置叠加 `bind`/`next_server`/`dhcp_mode`；② 自动开总闸 `SetOptIn(true)`（只放行、不起监听）；③ `SaveConfig` 保存配置（此处校验 `bind`/端口/DHCP 模式 → T-85）；④ 幂等启用 DHCP/TFTP/HTTP（已「运行中」则跳过 `Enable`）；⑤ `PrepareInstall` 生成并登记引导链：可选导入 ISO → 配对内核/initrd → 选一个真实就位加载器 → 渲染应答 → 写 `boot/boot.ipxe`（chain 脚本）、`menu/<stem>.ipxe.cfg`（启动菜单）、`answer/<stem>.<ext>`（应答），**均以真实 SHA256 登记 `manifest.json`**；⑥ best-effort 下发「下次 PXE 启动」（`asset_id` 合法时，失败绝不让整条引导链失败）。
- 成功：`200` + `#pxe-oneclick` 结果片段（`outerHTML`）+ OOB 清空 `#dialog-slot`（`dialogSlotClearHTML()`）+ `HX-Trigger` 成功 Toast（**OK-PXE-14**）；结果片段以纯文本展示 5 个 URL（`BaseURL = http://<next>:<HTTPPort>/` + `ChainName`/`MenuName`/`KernelName`/`InitrdName`/`AnswerName`，端口默认 8081，绝不写进 `href`/`src`）与 `NextStep` 下一步提示，可点「重新执行」以 GET 回 `/pxe`。
- 失败：配置/字段非法 → **T-85**；ISO 导入失败 → **T-80**；未提取到内核/initrd → **T-81**；缺 GPL 引导器 → **T-77**；分发前完整性不符 → **T-86**；服务/总闸未启用 → **T-70**；端口占用/启动失败 → T-71；`TargetOS`/`ISOSha12` 非法或介质目录未命中 → **T-85**；模板渲染/占位符未替换 → **T-79**；清单/摘要校验不符 → **T-76**。均 200 + 固定文案 Toast（零插值）。（原「生成物异常 → T-78」随老脚本生成链路删除而失效，保留兼容码但不再由本端点触发。）
- 响应根 id：确认态 `#dialog-slot`；结果态 `#pxe-oneclick`。htmx 头：确认态 `HX-Retarget:#dialog-slot`+`HX-Reswap:outerHTML`；结果态 `HX-Retarget:#pxe-oneclick`+`HX-Reswap:outerHTML`；失败 `#toast-stack`+`beforeend`。组件：C-PXE-InstallOnce。ViewModel：确认态 `PxeConfirmData`（`Fields` 透传 11 字段）、结果态 `PxeInstallOnceData`（§9.1）。

---

## 6. 装机资源 HTTP 服务的对外只读路径（PXE 数据面）

> 本章路径**不是 Web 管理 API**：它们由 `internal/pxe.Service` 的**独立 `http.Server` + 独立 `http.ServeMux`** 提供，绑定 `OOB_PXE_BIND:OOB_PXE_HTTP_PORT`（高位默认 `8081`，可配 67/69 权限说明见架构 §3.1/3.2），**不占 E- 编号、不经过主 Gin Router、不受 `hostGuard`/`methodGuard`/`csrfGuard`/`structuredLog`/D-05 约束**（DEC-M4-02 / PRD §2.3）。服务对象为外部 iPXE 固件/客户端（无浏览器、无 CSRF/合法 Host 概念）。

### 6.1 路径白名单（仅清单内，精确匹配）

| 路径前缀 | 服务内容 | 对应 manifest `kind` |
|---|---|---|
| `/boot/undionly.kpxe` | BIOS x86 iPXE 引导镜像（GPLv2，用户自备） | `gpl_binary` |
| `/boot/ipxe.efi` | UEFI x64 iPXE 引导镜像（GPLv2，用户自备） | `gpl_binary` |
| `/boot/ipxe-arm64.efi` | UEFI ARM64 iPXE 引导镜像（GPLv2，用户自备） | `gpl_binary` |
| `/boot/wimboot` | Windows 引导（GPLv2，用户自备） | `gpl_binary` |
| `/script/<task>.ipxe` | iPXE 脚本（`/script/` 前缀仍注册兼容旧清单项；**不再由 E-57 生成**——该端点已删除，新链路 chain 脚本落在 `boot/boot.ipxe`） | `script` |
| `/menu/<task>.ipxe.cfg` | 启动菜单（按 OS 从固定模板 `install_menu*.txt` 渲染，经 E-69 `PrepareInstall` 落在 `menu/<stem>.ipxe.cfg`；**不再由 E-57 生成**） | `menu` |
| `/answer/<task>.<ks\|seed\|autoinstall\|xml>` | E-60 渲染的应答文件 | `answer` |
| `/kernel/<iso>/vmlinuz` | E-61 提取的内核 | `kernel` |
| `/initrd/<iso>/initrd*` | E-61 提取的 initrd | `initrd` |

- **实现铁律**：URL path 经 `path.Clean` + `manifest` 的 `name` **精确查表**得到安全文件句柄；**绝不 `os.Open(用户提供的路径)`**；拒绝 `..`、绝对路径、符号链接逃逸、URL 编码穿越（如 `%2e%2e%2f`）、清单外文件（BR-PXE-14）。
- **绝不注册**：`/`、`/assets`、`/assets/*`、`/health`、`/pxe/*`（管理 API）、任何凭据相关路径、任何可写路径（无 POST/PUT/DELETE/WRQ）。独立 mux 只有上述只读路由。

**本轮「一键打通引导链」对 §6.1 的补充（数据面 `httpserver.go` / `install.go`，不改变上表）**：

- **别名前缀**：除上表 6 个约定前缀（`resourcePrefixes`）外，独立 mux 另注册 `/iso/` 与 `/generated/` 两个**只读别名前缀**（`aliasPrefixes`，不并入 `resourcePrefixes`），分别对应 E-61 ISO 提取产物 `iso/<sha12>/vmlinuz`、`iso/<sha12>/initrd.img` 与 E-60 应答渲染落在 `generated/` 的产物（原 E-57 脚本生成端点已删除，不再有该来源）——首段不命中已注册前缀时 HTTP 恒 404，别名前缀让这些登记进 manifest 的产物也能被按清单精确名 + SHA256 分发。
- **一键产物路径**（E-69 `PrepareInstall` 生成，落在上表前缀内、HTTP 直接可服务）：chain 脚本 `boot/boot.ipxe`（自研纯文本，kind=`script`，内容 `#!ipxe` + `chain <BASE_URL>menu/<stem>.ipxe.cfg || shell`）、启动菜单 `menu/<stem>.ipxe.cfg`（kind=`menu`）、应答文件 `answer/<stem>.<ext>`（kind=`answer`）。菜单由 `install_menu.txt` 模板注入 9 个白名单值，`kernel`/`initrd`/`imgargs` 引用带端口的真实相对名。
- **URL 必带端口**：`BASE_URL = http://<next_server>:<HTTPPort>/`（`HTTPPort` 默认 `8081`，`OOB_PXE_HTTP_PORT`，不得为 8080）；DHCP 二次请求下发的 chain URI、菜单里的内核/initrd/应答引用、E-69 结果页 5 个 URL 一律带该端口，否则 iPXE 回落到 80 端口取不到文件。
- **首次 / 二次 DHCP 分流**（`dhcp.go`）：Option 77 user-class 含 `iPXE` 判为二次请求 → 下发 `http://<next>:<HTTPPort>/boot/boot.ipxe`；否则按 Option 93 架构下发 TFTP 加载器 `boot/undionly.kpxe` / `boot/ipxe.efi` / `boot/ipxe-arm64.efi`，避免加载回环。
- **真实 SHA256 登记与分发前校验**：一键产物由 `writeRegistered` 取 `atomicWrite` 返回的**真实 SHA256** 写入 `manifest.json`（不写 HMAC——HMAC 密钥进程内、重启即失效，一键产物需重启稳定；`resolveArtifact` 仅在 `HMACSHA256` 非空时才校验 HMAC）。**完整性口径（现役）**：`generated/` 前缀且 `Source=="generated"` 的**自研产物豁免进程内 HMAC**（密钥随机、重启必失配，`manifest.go isRestartSafeGenerated`），但 **SHA256 强制校验不豁免**；外部 GPL 引导镜像 / kernel / initrd / ISO 的 HMAC **不放宽**。E-56 校验失败时回传 `#pxe-resources` 片段并按 `.FailedItems` 渲染逐项明细（`PxeResourcesData.FailedItems`，见 §9），非仅一条 Toast。`assetHandler` 分发前逐项 `resolveArtifact`：存在性 + 清单精确名 + SHA256 一致才分发，**篡改或清单不符即协议层 404**（管理面口径 T-86），绝不「带病分发」。

### 6.2 方法与 MIME

| 项 | 规则 |
|---|---|
| 允许方法 | 仅 `GET` / `HEAD`（`HEAD` 返回与 `GET` 同头、无 body）；其它方法 → **405**（T-75 口径） |
| MIME（显式设置，禁 sniff） | `.kpxe` / `.efi` / `wimboot` / `vmlinuz` / `initrd` → `application/octet-stream`；`.ipxe` / `.cfg` / `.ks` / `.seed` / `.xml` → `text/plain; charset=utf-8` |
| Content-Length | 由 `http.ServeContent` / 显式 `Content-Length` 给出，取清单记录的实际字节数 |
| 大小上限 | 单文件 ≤ `OOB_PXE_ISO_MAX_BYTES`；读取一律 `io.LimitReader`；`MaxHeaderBytes: 1<<20` |
| 超时 | `http.Server{ReadHeaderTimeout:5s, ReadTimeout:15s, WriteTimeout:30s}` |

### 6.3 缓存

- 所有数据面资源响应下发 `Cache-Control: no-store`（防固件缓存过期脚本/菜单）、`X-Content-Type-Options: nosniff`；**不设 ETag / Last-Modified / 长缓存**。
- 生成产物以 SHA256 版本化，重新生成即换名或换摘要，客户端每次取最新。

### 6.4 摘要校验（分发前，架构 DEC-M4-03/05）

- 每次资源读取前调用 `VerifyArtifact(name)`：① 文件存在；② `sha256` 与 manifest `expected_sha256` 一致；③ 脚本/菜单/应答项 `HMAC-SHA256` 签名一致（`crypto/subtle` 常量时间比对）。
- 缺失 / 哈希不符 / 签名不符 → **拒绝分发**（协议层 404），管理面诊断口径 **T-86**（分发前完整性校验失败）；绝不「带病分发」。
- 缺 GPL 引导镜像 → fail-closed：该路径 404，管理面 E-55/E-56 以 **T-77** 固定提示「需自备，本工具不内嵌、不伪造」。

### 6.5 数据面响应头（与 Web 面的差异）

| 头 | Web 管理面（E-50~） | 数据面资源服务 |
|---|---|---|
| `Cache-Control: no-store` | ✅ | ✅ |
| `X-Content-Type-Options: nosniff` | ✅ | ✅ |
| `X-Frame-Options: DENY` / CSP / `Referrer-Policy` | ✅（M1 冻结全套） | ❌ **不下发**（iPXE/内核不是浏览器 DOM，无需 CSP/X-Frame-Options；避免误导） |
| Host 精确白名单校验 | ✅ | ❌ **不校验**（PXE 客户端可能不带 Host 或 Host 不合法） |
| CSRF 校验 | ✅（POST） | ❌ 不适用（只读 GET/HEAD） |

### 6.6 失败语义（无 Web Toast）

| 场景 | 数据面响应 | 管理面诊断口径 | 是否 Web Toast |
|---|---|---|---|
| 清单外文件 / 目录穿越 / 编码穿越 / 方法非 GET·HEAD | **404 / 405** | T-75 | 否 |
| TFTP RRQ 清单外 / `..` / 绝对路径 | **TFTP ERROR 报文** | T-73 | 否 |
| TFTP 块重传耗尽 / 读写超时 | 终止会话 | T-74 | 否 |
| DHCP 畸形/截断报文、`off` 模式 | **静默丢弃 + 脱敏计数** | T-72 | 否 |
| 分发前 SHA256/HMAC 不符 | **404 + 拒绝分发** | T-86 | 否 |

> 日志：数据面独立 `Diag` 脱敏计数（内部码 `E-PXE-*`），仅记 `code`/`result`/`count`，**不含请求体/完整路径/文件名/用户输入值/BMC 原文/明文口令**。

---

## 7. M4 新增错误码固定文案总表（T-70~T-86，零插值）

> 全部为 **Web 管理面业务/操作层失败**，按 D-05 一律以 **200 + 固定文案 Toast** 落地，**绝不返回 4xx**。文本由 `internal/web/texts.go` 的 `Texts` map 新增（与 M1 T-01~T-43、M2 T-50~T-58、M3 T-60~T-69 同机制）。**零插值**（BR-PXE-19）：`bmc_ip`/目标机 IP/网关/端口/OS 版本/文件名/路径/厂商/资产名/ISO 名一律不回显；内部日志用稳定 `E-PXE-*` code 记录上下文，绝不含明文口令/密文/密钥/BMC 响应原文；**不得把 BMC 原文、ISO 完整路径、用户输入拼接进 Toast**。

| 码 | 固定对外文案（逐字冻结，零插值） | 触发 | 关联端点 |
|---|---|---|---|
| **T-70** | 装机服务未启用，请先在控制台显式启用后再执行该操作 | 服务未 opt-in 时任何服务/分发/渲染/联动操作（BR-PXE-01） | E-51(前置)/E-53/E-55/E-59/E-62/E-63/E-64（原 E-57 已删除） |
| **T-71** | 装机服务启动失败，请检查监听端口占用、绑定权限与配置 | 端口被现网 DHCP/VMware 占用、绑定失败、监听启动异常；已启动监听须全回滚（BR-PXE-02/15） | E-51/E-54 |
| **T-72** | DHCP 报文解析失败或格式非法，已忽略该请求 | 畸形 DISCOVER/REQUEST、选项截断（**管理面诊断汇总口径**） | 数据面 DHCP（§6.6） |
| **T-73** | TFTP 请求的资源不存在或路径非法，已拒绝 | RRQ 文件不在清单/`..`/绝对路径/符号链接逃逸（BR-PXE-14） | 数据面 TFTP（§6.6） |
| **T-74** | TFTP 传输失败或超时，请检查网络与文件完整性 | 块重传耗尽/读写超时 | 数据面 TFTP（§6.6） |
| **T-75** | HTTP 请求的资源不存在或路径非法，已拒绝 | 资源不在清单/目录穿越（BR-PXE-14） | 数据面 HTTP（§6.6） |
| **T-76** | 资源清单校验失败：存在缺失项或校验和不匹配，请核对资源文件 | manifest 校验：缺文件/SHA256 不符/清单项非法（BR-PXE-05） | E-55/E-56 |
| **T-77** | 必需的引导资源未就位（iPXE 镜像 / wimboot）：安装包应已附带并自动就位，若仍缺失请用页面上的官方地址下载后导入 | GPL 引导镜像缺失（结构性约束 (c) 核心对外文案） | E-51(告警)/E-55/E-56 |
| **T-78** | iPXE 脚本或菜单生成失败，请检查 OS 类型、版本、网络参数与应答文件变量 | 【已下线·保留兼容】原「脚本/菜单生成失败」语义随 E-57/E-58 删除而失效；码与固定文案仍保留于 `texts.go`/`errors.go`，运行期门禁如引用按「已下线/保留兼容」处理，不删除码本身。现役同类失败改由 T-79（应答模板/占位符）承接 | ~~E-57/E-58~~（均已删除，无端点触发） |
| **T-79** | 应答模板不存在或渲染失败，请检查模板与变量 | 模板缺失/变量非法/占位符未替换（BR-PXE-09） | E-60 |
| **T-80** | ISO 导入失败：文件不可读、损坏或非 ISO9660 格式 | 非 ISO9660/读取失败/大小超限/路径非法（BR-PXE-10） | E-61 |
| **T-81** | 未能从 ISO 提取内核与 initrd，请确认镜像布局或改用手动指定 | `vmlinuz`/`initrd` 未找到/不支持布局/Windows WIM 提取不做 | E-61 |
| **T-82** | 设置「下次 PXE 启动」失败，请检查目标资产协议、凭据状态与 BMC 状态 | M2/M3 通道不可用/能力未就绪/凭据缺失/BMC 返回失败（BR-PXE-11，A-PXE-04；脱敏，不回显 BMC 原文） | E-63 |
| **T-83** | 装机任务不存在或已过期，请刷新任务列表 | 任务 id 非法/已被清理（BR-PXE-18 瞬时态） | E-64/E-65/E-66 |
| **T-84** | 装机任务长时间无引导事件，已判定超时 | 超过 `OOB_PXE_TASK_TIMEOUT` 阈值无新协议事件（BR-PXE-12） | E-65 |
| **T-85** | 配置非法：监听地址、端口或 PXE 网段不合法；主 Web 监听地址不可修改 | 配置校验失败/试图修改 `127.0.0.1:8080` 主 Web 绑定/DHCP 模式非法（BR-PXE-02/15/16） | E-54/E-51 |
| **T-86** | 分发前完整性校验失败：脚本或产物校验和与记录不一致，已阻止分发 | 运行时防篡改校验不通过（BR-PXE-06） | E-56 / 数据面分发前（§6.4） |

> **复用 M1 码**：T-11（CSRF/Host/方法，403/400/405）、T-12（资产不存在，E-63 前置）、T-22（通用脱敏/500）、T-41（重复提交幂等兜底）。M2 `T-51`、M3 `T-61`（凭据口径）在 M4 归一进 **T-82**，不单独外显。
> **数据面 T-72~T-75/T-86 仅作管理面诊断汇总**，绝不回给协议对端、不产生 Web Toast（§2.2）。

---

## 8. 成功 Toast 固定文案总表（OK-PXE-01~14，零插值）

> 沿用 M3 `OK-RF-*` 命名与 `internal/web/texts.go` 承载机制；与错误码同为**固定文案、零插值**（不回显 IP/网关/端口/OS 版本/文件名/路径/资产名）；成功色 Toast 挂 `#toast-stack`，3–5s 自动消失；数据区经 `HX-Trigger` / OOB 刷新。成功与失败均以 200 落地（D-05 一致性）。
> 本轮新增 OK-PXE-11~14：`internal/web/texts.go` 的 `Texts` map 新增四项，分别对应 E-67 GPL 导入回填、E-68 总闸开 / 关、E-69 一键装机引导链生成；文案逐字冻结、零插值（OK-PXE-11 此前即 E-67 回填哈希，本表补齐 12/13/14）。

| 码 | 固定文案 | 触发端点 |
|---|---|---|
| **OK-PXE-01** | 装机服务已启用 | E-51 |
| **OK-PXE-02** | 装机服务已停用 | E-52 |
| **OK-PXE-03** | 资源清单校验已完成 | E-56（全部通过） |
| **OK-PXE-04** | iPXE 脚本与启动菜单已生成 | 【已下线·保留兼容】原 E-57 成功文案随端点删除失效；码与固定文案仍保留于 `texts.go`，运行期门禁如引用按「已下线/保留兼容」处理，不删除码本身。现役一键装机成功文案为 OK-PXE-14（E-69） | ~~E-57~~（已删除，无端点触发） |
| **OK-PXE-05** | 应答文件已生成 | E-60 |
| **OK-PXE-06** | ISO 已导入，内核与 initrd 已提取 | E-61 |
| **OK-PXE-07** | 已下发「下次 PXE 启动」指令 | E-63 |
| **OK-PXE-08** | 装机任务已创建 | E-63（联动创建任务） |
| **OK-PXE-09** | 装机任务已取消 | E-66（若实现） |
| **OK-PXE-10** | 装机服务配置已保存 | E-54 |
| **OK-PXE-11** | GPL 引导镜像已导入，SHA256 已回填清单 | E-67 |
| **OK-PXE-12** | 装机服务启用总闸已开启 | E-68（`on=1`） |
| **OK-PXE-13** | 装机服务启用总闸已关闭 | E-68（`on=0`） |
| **OK-PXE-14** | 一键装机引导链已生成，DHCP/TFTP/HTTP 已就绪 | E-69 |

---

## 9. ViewModel 清单与「无任何凭据字段」声明

### 9.1 ViewModel 清单（对齐 `project/frontend/README.md §7` 与 `web/viewmodel.go`）

> 所有 M4 ViewModel 内嵌 `Base`（`CSRFToken`/`Title`/`Version`/`ActiveNav`；`CSRFToken` 是防伪 token 且经 M1 冻结机制下发，**非凭据**）；字段契约与 `20_m4_architecture.md §8.1 viewmodel.go` 结果模型 `internal/pxe` 对应。

| ViewModel | 归属端点 | 主要字段（均为展示/枚举/进程内瞬时数据） |
|---|---|---|
| `PxeConsoleData` | E-50 | `Base` + `Service PxeServiceView` + `Config PxeConfigView`（表单回显） + **`OptInEnabled`**（总闸放行态，驱动「总闸已开启 / 未开启」徽章） + **`LoaderReady` / `KernelReady`**（`#pxe-status` 两盏状态灯） + **`Bind` / `NextServer`**（一键装机表单回显） + `GPLDownloads []PxeGPLLink`（E-67 四个官方下载地址，纯文本 `{Name,Arch,URL}`） + `ResourceCount/TaskCount` + `ExposedHint`（暴露面提示文案，固定） + `ProgressBoundaryHint`（BR-PXE-12 常驻说明，固定） |
| `PxeServiceView` | E-50（内嵌于 `PxeConsoleData.Service`） | `Status`/`DHCPMode`/`ListenerSummary` + **`OptInEnabled`**（投影自 `pxe.ServiceStatus.OptIn`） |
| `PxeServiceData` | E-51/E-52/E-53/E-68 | `Base` + `Status`（`已停用/启用中/运行中/停用中/启动失败` 枚举） + `DHCPMode`（`off/proxy/standalone` 枚举） + `ListenerSummary`（地址/端口，仅状态区展示，不进 Toast） + **`OptInEnabled`**（E-68 开关后随片段重渲染，驱动「开启 / 关闭启用总闸」按钮与徽章） |
| `PxeConfigData` | E-54 | `Base` + `Bind/DHCPPort/TFTPPort/HTTPPort/DHCPMode/AssetDir/NextServer/ISOMaxBytes/SecureBootMode/TaskTimeout`（配置表单回显） |
| `PxeResourcesData` | E-55/E-56/E-67 | `Base` + `Items []ResourceEntry{Name,Arch,Version,License,Source,Kind,Present,VerifyStatus,ExpectedSHA256}` + `VerifySummary` + `ImportSummary`（E-67 导入回填结果，系统固定文案） |
| ~~`PxeScriptData`~~ | ~~E-57/E-58~~（已删除） | **【已下线】** 随老式生成脚本链路删除，`ScriptVars`/`ScriptResult`/`PxeScriptData` 均已从 `internal/pxe` 与 `internal/web` 移除。一键装机结果改由 `PxeInstallOnceData`（E-69，`#pxe-oneclick` 呈现 `InstallPlan` 的 5 个 URL/下一步提示）承载；纯文本模板渲染由 `PxeTemplatesData`（E-59/E-60）承载 |
| `PxeTemplatesData` | E-59/E-60 | `Base` + `Templates []TemplateEntry{Name,Kind}` + `RenderedName/Sha256` + `RenderedText`（转义展示） |
| `PxeIsoData` | E-61/E-62 | `Base` + `Items []ISOEntry{Name,Kind,Size,Sha256}` + `ImportSummary` |
| `PxeTasksData` | E-63/E-64/E-65/E-66 | `Base` + `Tasks []TaskView{ID,AssetID,Protocol(枚举),Stage,StageLabel,CreatedAt,UpdatedAt,HasTimeout}` + `ProgressBoundaryHint`（不承诺 OS 安装百分比） |
| `PxeConfirmData` | E-51/E-52/E-63/E-68/E-69 二次确认 | `Base` + `AssetID` + `Action`（枚举：`enable`/`disable`/`boot-once`/`optin-on`/`optin-off`/`install-once`） + `Title/Summary`（固定文案/暴露面摘要） + `Fields []ConfirmField`（动作意图；E-69 透传 11 个一键装机字段，**不含凭据值**） |
| `PxeInstallOnceData` | E-69（结果片段 `#pxe-oneclick`） | `Base` + **7 字段**：`ResultSummary`（结果摘要，固定文案）/ `ChainURL`（chain 引导脚本）/ `MenuURL`（启动菜单）/ `KernelURL`（内核 vmlinuz）/ `InitrdURL`（initrd）/ `AnswerURL`（应答文件）/ `NextStep`（下一步提示，固定文案）。5 个 URL 由 `InstallPlan` 的 `BaseURL`（`http://<next>:<HTTPPort>/`，端口默认 8081）+ 各 `Name` 拼装，**仅作纯文本展示**，绝不写进 `href`/`src` |
| `ToastData` / `MinimalMessage` | 全部成功/失败/安全边界 Toast | 复用 M1（`Kind`/`Message`，`Message` 恒取 `Text("T-xx")` 或 `Text("OK-PXE-xx")` 固定文案） |

### 9.2 【强制声明】无任何凭据字段

> **以上所有 M4 ViewModel 一律不含任何凭据字段**。具体：

1. **绝不含**：`password` / `password_enc` / `username 值` / 明文口令 / 主密钥 / KEK / age passphrase / 产品密钥 / 域凭据 / BMC 响应原文 / 脚本或模板中占位口令的**真实自备值** / 密文 / 密钥 / 请求体 / 堆栈 / ISO 完整磁盘路径。
2. **凭据相关仅允许派生布尔**：`has_credential`（M1 既有派生标记，`已设置/未设置`），用于 E-63 前置判空；**绝不读取、不展示、不传递凭据内容**（PRD §4.4 / BR-PXE-11 / MTC-10）。
3. **联动 E-63 只传** `asset_id` + `protocol` 枚举 + 动作意图给 M2/M3 通道；凭据仅在 `internal/ipmi` / `internal/redfish` 的 `openConn(id)` 作用域内现形并 `clear`（架构 DEC-M4-04）；`internal/pxe` **零 `Decrypt`/`CredentialOf` 调用点**。
4. **`expected_sha256` / `sha256` 是校验和，不是凭据/密文**，允许在 `ResourceEntry`/`ISOEntry` 中展示（用于核对用户自备资源），但**不进 Toast**（Toast 零插值）。
5. **配置类字段**（`bind`/端口/`next_server` 等）是数据面监听配置值，允许在控制台片段/表单中回显（BR-PXE-15 要求启用前展示暴露面），但：① **绝不插值进任何 `T-xx`/`OK-PXE-xx` Toast 文案**；② **绝不写入日志**（PRD §10.4 日志脱敏：不记完整监听配置值中的用户输入、明文口令）。
6. **CSRFToken**（来自 `Base`）是 M1 冻结的防伪 token、进程级内存态，属必要下发字段，**非凭据**、不属「凭据字段」范畴；但按脱敏红线**不出现在日志/错误/health/CSV**。
7. 所有响应体（含片段、Toast、错误片段、`/health`）**绝不出现** `password`/`password_enc`/`username 值`/真实口令/密钥；错误响应脱敏、固定文案不插值用户输入（M1 §1.6 红线，M4 全量继承）。

---

## 10. 系统级错误码映射（复用 M1，M4 不新增）

| 场景 | HTTP | 文案 | htmx 头 |
|---|---|---|---|
| CSRF 失败 | 403 | T-11 | `#toast-stack` + `beforeend` |
| 非法 Host / 畸形请求 | 400 | T-11 | `#toast-stack` + `beforeend` |
| 方法不允许（GET 写 E-51~E-69） | 405 | T-11 | `#toast-stack` + `beforeend` |
| 资产不存在（E-63 前置） | 200（D-05） | T-12 | `#toast-stack` + `beforeend` |
| 重复提交（幂等兜底） | 200 | T-41 / OK-PXE-*（按幂等处理） | 视端点 |
| 运行期 panic / 模板失败 | 500 | T-22 / C-19 脱敏页 | `#toast-stack` + `HX-Trigger` |
| 启动致命失败 | —（不监听） | T-20/21/23/24/42/43（stdout） | — |

---

## 11. 下游承接与验收映射

| 契约章节 | 承接方 | 验收锚点（PRD） |
|---|---|---|
| §5 逐端点契约卡 | #39 后端 / #41 Web 装配 / #40 前端 | AC-PXE-13~21（D-05/CSRF 双通道/Host/方法/根 id/脱敏/零插值） |
| §6 数据面只读路径 | #39 后端（`httpserver.go`/`tftp.go`/`dhcp.go`） | AC-PXE-02/03/04（协议级自测）、EX-PXE-06~09 |
| §7/§8 错误码与成功文案 | #39 后端（`texts.go`/`errors.go`） | AC-PXE-14（全部 200+Toast，零插值）、BR-PXE-19 |
| §9 ViewModel | #39 后端（`viewmodel.go`）/ #40 前端 | AC-PXE-09/17（M4 代码零 `Decrypt`/`CredentialOf` 调用点、ViewModel 无凭据字段） |
| §3/§4 二次确认与 htmx | #40 前端 / #41 Web 装配 | AC-PXE-11/15/16、EX-PXE-25（幂等）、M1 BUG-02 回归 |

> **本文件只产出契约，未修改任何代码；所有验证命令本阶段未实际执行，标注「未实际验证」，由 #42/#43/#45 执行并回填结果。QEMU 端到端自动装机为遗留风险、本阶段未完成、未实跑，交付措辞零越界（同 M3 R-08）。**
