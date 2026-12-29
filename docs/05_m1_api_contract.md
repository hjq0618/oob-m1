# M1 接口契约（05_m1_api_contract）· v1.0 定稿

> 任务 #6 交付 | 架构师：高见远（architect） | 执行模式：**严格模式**（命中凭据、访问控制边界、口令/隐私数据、数据库字段、静态编译发布）
> 状态：**v1.0 定稿（DDL 已锁定，无任何 DDL 待定占位符残留）** | 依据 `04_m1_data_model.md` 最终 DDL（Go 1.22.5 + modernc.org/sqlite v1.29.10 + `CGO_ENABLED=0` 离线 41 项全通过）
> 下游：#7 后端实现、#8 前端实现、#9 联调验收、#10 安全门禁。跨成员信息一律经 team-lead 中转。

---

## 0. 文档控制与依据

### 0.1 版本演进（v0.9 → v1.0）

| 版本 | 形态 | 说明 |
|---|---|---|
| v0.9 | 并行起草（内部草稿） | 按主理人「并行起草、串行定稿」授权，在 #5 DDL 定稿前先起草不依赖 DDL 的部分（端点表、状态码矩阵、htmx 片段、CSRF、返回体、安全头、Mock 形态），DDL 相关字段位统一标注为「待校准」 |
| **v1.0（本文）** | **串行定稿** | #5 最终 DDL 已在目标运行时实测通过并由主理人转发。将 v0.9 草稿与 DDL 校准合并，**直接以 v1.0 落盘**：所有原拟标注为「待校准」的请求/响应字段、只读列清单、CSV 列映射、排序字段白名单，均在 §2 / §8 / §9 以最终 DDL 锁定；主理人 6 项实现口径写入 §7。**全文无占位符残留，可直接照图施工** |

> 说明：v0.9 与 v1.0 落在同一文件，因 #5 DDL 在起草窗口内即已定稿，两条线合并产出，未单独保留 v0.9 快照。此为主理人「把 v0.9 校准升 v1.0」指令的等价落地。

### 0.2 依据与不可推翻项

| 来源 | 承接内容 |
|---|---|
| `00_source_plan.md` | §7.1 M1 提示词、§5 许可证红线 |
| `01_m1_prd.md` | F-01~F-15 字段表、V-01~V-12 校验、T-xx 文案、BR 业务规则、AC 验收、CSV §6.3、探活 §6.4 |
| `02_m1_ui_spec.md` | §1.3 E-01~E-19 端点草案、§1.4 片段边界、C-01~C-20 组件、D-01~D-10 风险决策 |
| `03_m1_architecture.md` | DEC-01~DEC-05、§7 CSRF、§9 认证/权限、§10 接口规范、§11.4 health、§15 字段约束、§16 给 #6 的 10 条输入 |
| `04_m1_data_model.md` | **最终 DDL（14 列）**、§5.1 显式列白名单投影、§5.2 排序白名单、§5.4 仪表盘 SQL、§5.5 CSV 闭环、§6 状态枚举 |
| 主理人冻结基线 | **A-01~A-12**（不得推翻、不再反问） |
| 主理人 6 项实现口径 | 见 §7，均不改 DDL |

### 0.3 契约形态裁定（架构 §16.2 第 10 条）

M1 主体是 `text/html` 片段服务，不是 JSON REST API。故采用：

1. **等价 Markdown 接口契约为主**（本文件 §1~§10，逐端点给出方法/路径/请求/响应/错误码/关联组件）；
2. **`/health` 最小 OpenAPI 3 片段**（§11.2，仅覆盖唯一 JSON 端点）；
3. **Mock 用模板 Golden File + `httptest` 契约测试**（§12），不引入 Mock 服务器与前端构建工具。

> 工具包 `api_standard` 允许「OpenAPI 或等价 Markdown 接口契约」，不强行把 19 个 HTML 片段端点塞进 OpenAPI。

### 0.4 本文不包含

- 不推翻 A-01~A-12、DEC-01~DEC-05、#5 最终 DDL 的任何裁定；
- 不写 Go/HTML 业务实现代码（#7/#8）、不定义 DB 迁移（#5 已完成）；
- 不含任何真实 BMC 地址、真实口令、真实密文、主密钥值、CSRF token 值；
- 不新增端点（**尤其不新增「可再导入模板」端点**，见 §7 第 1 条 / §8）。

### 0.5 全局术语与字段口径（以 #5 最终 DDL 为唯一准绳）

| 术语 | 口径 |
|---|---|
| **物理列** | `assets` 表 14 列，见 §2.1；物理列名**不对外暴露** |
| **对外字段** | 表单/CSV/片段中使用的逻辑名；`group` 为对外名，物理列是 `asset_group` |
| **`password`** | 仅存在于**写入请求内存**的输入态字段，**不建物理列**、不入库、不回填、不出任何响应 |
| **`password_enc`** | 只读密文物理列，**绝不出现在任何响应体/片段/JSON/CSV/日志/错误/health/堆栈** |
| **`has_credential`** | 非入库派生只读标记，仅出现在 `AssetView`；取值 `已设置` / `未设置` |
| **AssetView** | repo 层显式列白名单投影的对外模型，**不含 `password_enc` 字段** |
| **业务校验失败** | V-01~V-12 / T-01~T-10、唯一键冲突、CSV 逐行/文件级失败 → **200 + 带错误片段**（D-05 铁律） |
| **安全边界失败** | CSRF / Host / 方法 → 403 / 400 / 405 + Toast |
| **系统级失败** | 未预期异常 → 500 + C-19 级脱敏页 / Toast |

---

## 1. 全局契约（19 个端点一律适用）

### 1.1 三类统一返回体（架构 §10.1）

| 类型 | Content-Type | 适用端点 | 约定 |
|---|---|---|---|
| **HTML 整页 / 片段** | `text/html; charset=utf-8` | E-01~E-18 | 每片段**有且仅有一个根元素**且带稳定 `id`；服务端渲染；前端不做业务校验结论 |
| **JSON** | `application/json; charset=utf-8` | **仅 E-19 `/health`** | 白名单字段（§11.1），不含任何敏感值 |
| **CSV 下载** | `text/csv; charset=utf-8` + `Content-Disposition: attachment` | **仅 E-15 导出** | 固定 14 列、UTF-8 BOM、公式注入转义、**不走 htmx swap** |

### 1.2 统一安全响应头（所有响应，无例外）

```
X-Content-Type-Options: nosniff
Referrer-Policy: no-referrer
Cache-Control: no-store
X-Frame-Options: DENY
Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'
```

- `Cache-Control: no-store` **必须**：含 CSRF token 的页面/片段禁止被任何中间层缓存。
- `style-src 'unsafe-inline'` 仅为 C-19 启动/错误页内联最小 CSS；因 D-01 禁止片段内联 `<script>`，`script-src 'self'` 可行；htmx 具体版本若需放宽由 #8 实测确认、#10 复核。
- **禁止**任何 `http(s)://` CDN 外链（D-07）。

### 1.3 请求侧守卫（认证与访问边界，架构 §9）

M1 **无登录 / 无 Session / 无 Cookie / 无 RBAC / 无 Token 鉴权**，唯一主体为「本机操作者」。每个请求按顺序过以下守卫：

| # | 守卫 | 规则 | 失败 |
|---|---|---|---|
| 1 | 网络边界 | 仅 `net.Listen("tcp","127.0.0.1:8080")` | 不可达（无 HTTP 响应） |
| 2 | Host 白名单 | **精确匹配**（含端口）`127.0.0.1:8080`；非法 Host 入口层拒绝、不进业务逻辑 | **400** + 最小错误片段 / T-11 |
| 3 | 方法守卫 | 写端点仅 POST；对写端点直接 GET | **405**（或 403）+ Toast / T-11 |
| 4 | CSRF | 所有非 `GET/HEAD/OPTIONS` 请求 | **403**，不进入业务、零数据变更 / T-11 |
| 5 | 只读字段保护 | 写请求中的 `id`/时间戳/探活结果/`password_enc` | **静默忽略**（V-12），不报错、不覆盖 |

> **Host 白名单说明**：默认唯一常量 `127.0.0.1:8080`。若 #7 需放行 `localhost:8080`，须作为**显式常量**加入白名单数组，**禁止通配 / 后缀匹配 / 正则模糊匹配**（防 DNS rebinding，AC-22）。

**通用请求头**：

| 头 | 适用 | 说明 |
|---|---|---|
| `Host` | 全部 | 白名单精确匹配 |
| `X-CSRF-Token` | 全部写请求 | 头优先通道（§3） |
| `HX-Request: true` | htmx 请求 | 服务端可用于区分整页 / 片段（非必需依赖） |
| `HX-Target` / `HX-Current-URL` | htmx 请求 | 前端上下文，服务端不作为安全边界 |
| `X-Requested-With` | — | M1 不依赖 |

### 1.4 状态码矩阵（架构 §10.2 + D-05 定死）

| 码 | 语义 | 触发 | 响应体 / htmx 头 |
|---|---|---|---|
| **200** | 成功 **或业务校验失败** | 所有正常 GET 片段；成功写；V-01~V-12 失败；`bmc_ip` 唯一键冲突 T-03；导入逐行/文件级失败报告；id 不存在 T-12（htmx） | 成功=目标片段(+OOB Toast)；失败=**带错误的片段** + `HX-Retarget: #form-slot`/`#import-report` + `HX-Reswap: innerHTML` |
| **400** | 入口层参数/Host 非法 | 非法 Host、畸形请求（入口层，不进业务） | 最小错误片段 + `HX-Retarget: #toast-stack` |
| **403** | CSRF 校验失败 | 缺/错 token；**不产生任何数据变更**（AC-21） | 最小 Toast(T-11) + `HX-Retarget: #toast-stack` + `HX-Reswap: beforeend` |
| **404** | 资源不存在 | 编辑/删除/探活目标 id 不存在（**仅非 htmx 直连**） | 最小错误片段；**htmx 请求按 D-05 用 200 + Toast(T-12) 承载** |
| **405** | 方法不允许 | 对写端点直接发 GET（AC-20） | 最小错误片段 + Toast / T-11 |
| **500** | 未预期内部错误 | Recovery 兜底 | C-19 级脱敏页 / Toast(T-22) + `HX-Retarget` + `HX-Trigger` |
| 503 | 服务未就绪 | 启动自检未通过时**不监听**（fail-closed），M1 运行期不产生 | — |

> **D-05 铁律**：业务校验失败**绝不返回 4xx**（htmx 默认不 swap 4xx，会静默无反应）。只有「安全边界失败（CSRF/Host/方法）」与「系统级失败」用 4xx/5xx，且必须挂 `HX-Retarget` + 前端 `htmx:responseError` 双路径保证有反馈。

### 1.5 错误码体系

| 层 | 编码 | 规则 |
|---|---|---|
| **对外文案** | `T-xx`（PRD 第 8 节 / §5.2） | 模板化、**不插值任何用户输入值**（BR-09 / D-06）；仅允许插入系统生成的行号 / 计数 / 枚举 / 端口常量 |
| **内部日志** | `E-VALIDATION` / `E-CSRF` / `E-HOST` / `E-METHOD` / `E-CRYPTO` / `E-DB` / `E-CSV` / `E-PROBE` / `E-INTERNAL` | 稳定 code，仅 stdout，不落盘（架构 §14.2） |
| **JSON 错误体** | 仅 `/health` 与极少数非 htmx 请求 | `{"code":"E-INTERNAL","message":"<通用脱敏文案>"}`，**不含 request body / 堆栈 / 字段值** |
| **导入报告明细** | `{line, reasonCode}` | 只含行号 + 原因编码，**不含失败行任何字段值**（BR-13） |

**T-xx 文案总表**（对外唯一口径，#8 直接渲染，不自行改写）：

| 码 | 文案 | 触发 |
|---|---|---|
| T-01 | 名称不能为空，且长度需为 1–64 个字符 | V-01 |
| T-02 | BMC IP 格式不合法，请填写合法的 IPv4/IPv6 地址 | V-02 |
| T-03 | 该 BMC IP 已存在，请勿重复添加 | V-03 / UNIQUE 冲突 / 重复提交 |
| T-04 | 协议仅支持 IPMI 或 Redfish | V-04 |
| T-05 | 厂商名称不能超过 64 个字符 | V-05 |
| T-06 | 填写口令时必须同时填写账号 | V-06 |
| T-07 | 口令长度不能超过 256 个字符 | V-07 |
| T-08 | 分组名称不能超过 64 个字符 | V-08 |
| T-09 | 单个标签不超过 32 字符、最多 10 个，且不能包含分号 | V-09 |
| T-10 | 探活端口需为 1–65535 之间的整数 | V-10 |
| **T-11** | 请求校验失败，请刷新页面后重试 | V-11 / CSRF / Host / 方法 / 非本机访问 |
| T-12 | 资产不存在或已被删除 | 编辑/删除/探活目标 id 不存在 |
| T-20 | 未检测到主密钥，服务已停止启动。请配置主密钥后重试 | **启动期**（非 HTTP 响应） |
| T-21 | 检测到已有加密凭据但与当前主密钥不匹配，服务已拒绝启动 | **启动期**（非 HTTP 响应） |
| **T-22** | 请求处理失败，请稍后重试 | 通用脱敏错误（500 / 写入失败 / 加密失败） |
| T-23 | 资产库不可写或被占用，请检查文件路径与权限 | **启动期** |
| T-24 | 资产库读取失败，请使用备份恢复 | **启动期** |
| T-30 | 请先选择 CSV 文件 | 导入未选文件 |
| T-31 | CSV 表头不符合模板，请下载模板后重试 | 缺必需列 / 列名不符 |
| T-32 | CSV 文件编码需为 UTF-8 | 非 UTF-8 |
| T-33 | CSV 文件不能超过 5 MB | 超大小 |
| T-34 | CSV 数据行不能超过 10000 行 | 超行数 |
| T-35 | 第 {n} 行：字段数量与表头不一致，已跳过 | 行字段数不符（{n}=系统行号） |
| T-36 | 导入完成：共 {n} 行，成功 {a}，跳过 {b}，失败 {c}，详见下方明细 | 导入汇总（BR-13，v1.0 契约补齐） |
| T-40 | 探活目标地址不合法 | 目标未过 V-02 |
| T-41 | 操作正在进行中，请勿重复提交 | 批量探活重复触发 / 并发写冲突 |
| T-42 | 监听端口 {port} 已被占用，请更换端口后重试 | **启动期** |
| T-43 | 内嵌前端资源加载失败 | **启动期** / 运行期模板失败 |
| — | 资产已保存 | 创建/编辑成功 Toast |
| — | 探活完成：可达 {a}，不可达 {b} | 批量探活成功（计数为系统生成） |
| — | 当前无资产数据，已导出空表 | 空库导出（EX-25） |

> T-20/21/23/24/42/43 属**启动致命失败**，按 A-02 fail-closed `os.Exit(非0)` 不监听，输出至 stdout，**不产生 HTTP 响应**（C-19 精确定位见架构 §11.5）。

**导入报告 `reasonCode` 稳定编码**（§8.3，给 #7 实现、#9 断言）：

| reasonCode | 含义 | 计入 |
|---|---|---|
| `R-DUP` | `bmc_ip` 与库内或本批前行重复（V-03） | skip |
| `R-FIELDCOUNT` | 单行字段数与表头不一致（T-35） | 失败 |
| `R-V01`…`R-V10` | 对应 V-01~V-10 单行校验失败 | 失败 |
| `R-NOFILE` / `R-HEADER` / `R-ENCODING` / `R-SIZE` / `R-ROWS` | T-30 / T-31 / T-32 / T-33 / T-34 文件级整体失败 | 整批不入库 |

### 1.6 脱敏红线（字段级，#10 静态扫描判定）

**绝对禁止出现在任何响应体 / 片段 / JSON / CSV / 日志 / 错误 / health / 堆栈 / URL**：

```
OOB_MASTER_KEY（主密钥）、临时内存密钥、
golang.org/x/crypto/argon2 的 argon2.IDKey 派生的 KEK、age passphrase、
password（明文）、password_enc（密文）、
username 的值（仅禁日志/错误，允许在表单/表格/CSV 中出现）、
CSRF token 值、完整请求体、CSV 失败行字段值、Cookie/Header 全量、DB 文件路径
```

- `username` 口径：**可编辑、可展示、可导出 CSV**，但**禁止进 stdout 日志 / 错误文案 / /health**（架构 §14.2、#5 §11.5）。
- 唯一对外凭据标记：`has_credential`（`已设置` / `未设置`），派生自 `password_enc IS NOT NULL AND password_enc <> ''`。
- **编辑态口令框 `value` 恒为空**，占位提示「留空表示不修改」；口令留空时 `password_enc` 保持原值不变（BR-02 / AC-11）；**M1 无「清空口令」入口**。
- 错误文案模板化，不回显用户输入值（D-06）；导入报告只含 `{line, reasonCode}`。

### 1.7 幂等与防重复提交

| 机制 | 口径 |
|---|---|
| 幂等键 | **业务唯一键 `bmc_ip`**（DB `UNIQUE` 兜底并发）+ CSV 导入 `skip` 首行胜出 + 前端双路径锁 + 后端事务；M1 **不引入** `Idempotency-Key` 头 |
| 前端锁 | `htmx:beforeRequest` 上锁（按钮 `disabled` + `aria-busy` + 「处理中…」）；`htmx:afterRequest` **与** `htmx:responseError` **双路径无条件解锁** |
| 后端 | 创建/导入捕获 `UNIQUE constraint failed: assets.bmc_ip` → 转 T-03 / `skip`；批量探活进行中禁止重复触发 → T-41 |
| 重复提交 | 返回 T-03 / T-41，计数不变，不产生脏数据 |

---

## 2. 字段契约（#5 最终 DDL 锁定 · 本文核心）

> 本章是 v1.0 相对 v0.9 的**主要校准内容**：所有请求/响应字段、只读列、CSV 列映射、排序白名单均以 #5 最终 DDL 为准，无占位符。

### 2.1 `assets` 物理模型（14 列，锁定不可变）

```sql
CREATE TABLE IF NOT EXISTS assets (
  id INTEGER PRIMARY KEY AUTOINCREMENT,
  name TEXT NOT NULL, bmc_ip TEXT NOT NULL, protocol TEXT NOT NULL,
  vendor TEXT, username TEXT, password_enc TEXT, asset_group TEXT,
  tags TEXT, port INTEGER,
  probe_status TEXT NOT NULL DEFAULT '未探测',
  last_probe_at TEXT, created_at TEXT NOT NULL, updated_at TEXT NOT NULL,
  CONSTRAINT uq_assets_bmc_ip UNIQUE (bmc_ip),
  CONSTRAINT ck_assets_name CHECK (length(trim(name)) >= 1 AND length(name) <= 64),
  CONSTRAINT ck_assets_protocol CHECK (protocol IN ('IPMI','Redfish')),
  CONSTRAINT ck_assets_vendor CHECK (vendor IS NULL OR length(vendor) <= 64),
  CONSTRAINT ck_assets_username CHECK (username IS NULL OR length(username) <= 64),
  CONSTRAINT ck_assets_password_enc_version CHECK (password_enc IS NULL OR password_enc = '' OR substr(password_enc,1,6) = 'OOBAGE'),
  CONSTRAINT ck_assets_asset_group CHECK (asset_group IS NULL OR length(asset_group) <= 64),
  CONSTRAINT ck_assets_tags CHECK (tags IS NULL OR length(tags) <= 340),
  CONSTRAINT ck_assets_port CHECK (port IS NULL OR (port BETWEEN 1 AND 65535)),
  CONSTRAINT ck_assets_probe_status CHECK (probe_status IN ('未探测','可达','不可达'))
);
CREATE INDEX IF NOT EXISTS idx_assets_asset_group  ON assets (asset_group);
CREATE INDEX IF NOT EXISTS idx_assets_protocol     ON assets (protocol);
CREATE INDEX IF NOT EXISTS idx_assets_probe_status ON assets (probe_status);
CREATE INDEX IF NOT EXISTS idx_assets_updated_at   ON assets (updated_at DESC, id DESC);
```

- 无 `password` 明文列；`group` 物理列名为 `asset_group`（SQL 保留字避让）。
- `password_enc` / `username` / `tags` / `vendor` **一律禁建索引**。
- 时间字段无 `DEFAULT CURRENT_TIMESTAMP`，由 store 层显式传 UTC RFC3339。
- 密文 CHECK 只锁 `OOBAGE` 版本族前缀（兼容未来 `OOBAGE2`）。
- 运行时 DSN：`file:<path>?_pragma=busy_timeout(5000)&_pragma=journal_mode(DELETE)&_pragma=foreign_keys(1)`，`SetMaxOpenConns(1)`，`PRAGMA user_version` 0→1。

### 2.2 字段映射表（对外名 ↔ 物理列，锁死）

| 对外/CSV/表单名 | 物理列 | 类型 | 必填 | 只读 | 校验 | 出现位置 |
|---|---|---|---|---|---|---|
| `id` | `id` | INTEGER PK | 系统生成 | **是** | — | 表格/CSV 导出/路径参数；写请求中静默忽略 |
| `name` | `name` | TEXT NOT NULL | **是** | 否 | V-01 | 表单/表格/CSV 导入导出 |
| `bmc_ip` | `bmc_ip` | TEXT NOT NULL UNIQUE | **是** | 否 | V-02 / V-03 | 表单/表格/CSV 导入导出/探活定位 |
| `protocol` | `protocol` | TEXT NOT NULL | **是** | 否 | V-04 | 表单/表格/CSV/筛选/仪表盘 |
| `vendor` | `vendor` | TEXT NULL | 否 | 否 | V-05 | 表单/表格/CSV |
| `username` | `username` | TEXT NULL | 条件 | 否 | V-06 | 表单/表格/CSV；**禁进日志/错误/health** |
| `password` | **不建列** | — | 否 | 只写 | V-07 | **仅写入请求内存**（表单/CSV 导入）；绝不出现在任何响应 |
| `password_enc` | `password_enc` | TEXT NULL | 否 | **是** | 密文格式由 `internal/cred` 校验 | **仅 DB 内部**；绝不对外 |
| `group` | **`asset_group`** ⚠️ | TEXT NULL | 否 | 否 | V-08 | 表单/表格/CSV/筛选/仪表盘；映射只在 CSV 序列化层与 AssetView 发生 |
| `tags` | `tags` | TEXT NULL | 否 | 否 | V-09 | 表单/表格/CSV；英文分号 `;` 分隔 |
| `port` | `port` | INTEGER NULL | 否 | 否 | V-10 | 表单/表格/CSV；空则按协议推导 443/623 **不回写** |
| `probe_status` | `probe_status` | TEXT NOT NULL | 系统维护 | **是** | CHECK 三态 | 表格/CSV 导出/仪表盘；仅探活写回；写请求静默忽略 |
| `last_probe_at` | `last_probe_at` | TEXT NULL | 系统维护 | **是** | UTC RFC3339 | 表格/CSV 导出；写请求静默忽略 |
| `created_at` | `created_at` | TEXT NOT NULL | 系统维护 | **是** | UTC RFC3339 | 表格/CSV 导出；写请求静默忽略 |
| `updated_at` | `updated_at` | TEXT NOT NULL | 系统维护 | **是** | UTC RFC3339 | 表格/CSV 导出/默认排序；**探活不刷新**；写请求静默忽略 |
| `has_credential` | **非入库派生** | — | — | **是** | `password_enc IS NOT NULL AND password_enc <> ''` | **仅 AssetView / 编辑表单**；取值 `已设置`/`未设置`；不进 CSV |

**`group` ↔ `asset_group` 映射锁死**：对外（表单 `name="group"`、query `?group=`、CSV 列名 `group`、AssetView 字段 `Group`）一律用 `group`；物理列名 `asset_group` 只出现在 repo 层 SQL 与 DDL，**不对外暴露**。映射责任在 CSV 序列化层与 `AssetView`（#7）。

### 2.3 对外 `AssetView`（repo 显式列白名单投影，禁 `SELECT *`）

```sql
SELECT id, name, bmc_ip, protocol, vendor, username, asset_group, tags, port,
       probe_status, last_probe_at, created_at, updated_at,
       CASE WHEN password_enc IS NOT NULL AND password_enc <> '' THEN 1 ELSE 0 END AS has_credential
FROM assets
WHERE ...                          -- 全部参数化 ?
ORDER BY updated_at DESC, id DESC  -- 排序字段来自白名单常量
LIMIT ? OFFSET ?;
```

- `AssetView` 结构体**不含 `password_enc` 字段**；`password_enc` 仅作为 `CASE` 判定输入，**绝不能作为投影列输出**。
- 任何 handler / 模板 / JSON 序列化**不得再接触原始行**。

### 2.4 写请求字段白名单（9 个可写业务字段 + csrf_token）

**E-09 / E-10 / E-14 允许提交的字段**：

```
csrf_token, name, bmc_ip, protocol, vendor, username, password, group, port, tags
```

| 字段 | 类型 | 说明 |
|---|---|---|
| `csrf_token` | string | 表单隐藏字段（双通道兜底，§3） |
| `name` | string | V-01，去首尾空白 1–64 |
| `bmc_ip` | string | V-02 IPv4/IPv6 字面量，V-03 全库唯一 |
| `protocol` | string | V-04，忽略大小写归一为 `IPMI` / `Redfish` |
| `vendor` | string | 可空，V-05 ≤64 |
| `username` | string | 可空，V-06 ≤64；`password` 非空时必填 |
| `password` | string | 可空，V-07 ≤256 且无 NUL；**编辑态留空 = 不修改** |
| `group` | string | 可空，V-08 ≤64 单值 → 映射 `asset_group` |
| `port` | integer | 可空，V-10 1–65535；空不回写推导值 |
| `tags` | string | 可空，V-09 英文分号分隔、单标签 ≤32、≤10 个、去重 |

**只读字段静默忽略清单（V-12 / BR-19）**：写请求中若出现以下字段，**一律静默忽略，不报错、不覆盖、不进日志**：

```
id, created_at, updated_at, probe_status, last_probe_at, password_enc, has_credential
```

> 物理只读列共 6 个：`id` / `created_at` / `updated_at` / `probe_status` / `last_probe_at` / `password_enc`；`has_credential` 为非入库派生只读；`password`（输入态）不建列。

### 2.5 校验规则 V-01~V-12 → 字段 → T-xx（写请求逐字段）

| 规则 | 字段 | 约束 | 失败文案 | 落点 |
|---|---|---|---|---|
| V-01 | `name` | 去首尾空白非空，1–64，无控制字符 | T-01 | 应用层（DB CHECK 兜底长度） |
| V-02 | `bmc_ip` | 合法 IPv4/IPv6 字面量；无空白/URL/命令字符 | T-02 | 应用层 + 探活前再校验 |
| V-03 | `bmc_ip` | 全库唯一（编辑时排除自身） | T-03 | DB `UNIQUE` 兜底并发 |
| V-04 | `protocol` | `IPMI` / `Redfish`（忽略大小写归一） | T-04 | 应用层 + DB CHECK |
| V-05 | `vendor` | ≤64、无控制字符 | T-05 | 应用层 + DB CHECK |
| V-06 | `username` | ≤64；**`password` 非空时必填** | T-06 | **仅应用层**（请求态语义，DB 无法表达，见 #5 §3.4） |
| V-07 | `password` | ≤256、无 NUL、无复杂度要求 | T-07 | 应用层（明文不入库） |
| V-08 | `group` | ≤64、单值、无控制字符 | T-08 | 应用层 + DB CHECK |
| V-09 | `tags` | 单标签 ≤32、≤10 个、去重、不含 `;` | T-09 | 应用层（DB 仅 `length<=340` 兜底） |
| V-10 | `port` | 空或 1–65535 整数 | T-10 | 应用层 + DB CHECK |
| V-11 | 整体 | 合法 CSRF + 方法非 GET | T-11 | 中间件 |
| V-12 | 整体 | 只读字段出现在写请求 → 静默忽略 | 无提示 | handler / repo |

**业务校验失败响应**（D-05）：`200` + 带字段级错误的表单片段（根 `#form-slot`）或导入报告片段（根 `#import-report`）；口令框恒空、非口令字段回填、**重新下发 `csrf_token`**；`HX-Retarget` + `HX-Reswap: innerHTML`。

### 2.6 状态枚举（锁定）

| 字段 | 枚举 | 默认 | 说明 |
|---|---|---|---|
| `protocol` | `IPMI` / `Redfish` | — | 统一大写存储 |
| `probe_status` | `未探测` / `可达` / `不可达` | `未探测` | **无「探测中」中间态**（前端瞬时态不入库） |
| `has_credential` | `已设置` / `未设置` | `未设置` | 派生只读 |
| 密文版本头 | `OOBAGE1`（未来 `OOBAGE2`…） | — | DB CHECK 只锁版本族 `OOBAGE` |

---

## 3. CSRF 双通道规则（DEC-03，架构 §7）

### 3.1 token 模型

| 项 | 裁定 |
|---|---|
| 生成 | 进程启动 `crypto/rand` 32B → `base64.RawURLEncoding` → 存 `internal/web` 内存（`sync.RWMutex`） |
| 作用域 | **进程级单 token**，生命周期内**不轮换**；进程重启即失效（旧页面 403 + T-11，语义自洽） |
| 存储 | **仅内存**；不写 DB / 日志 / CSV / API / health；**不作为 Cookie** |
| 校验原语 | `crypto/subtle.ConstantTimeCompare`（stdlib） |

### 3.2 下发 / 注入 / 校验三段式

1. **下发**：AppShell `<meta name="csrf-token" content="{{.CSRFToken}}">`（每次整页输出）；**每个**写表单含 `<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">` —— 新增/编辑表单、删除确认表单、导入表单、**导出隐藏表单**；`render.go` 的 ViewModel 基类统一带 `.CSRFToken`。
2. **注入**：`app.js` 在 `htmx:configRequest` 中对所有 `method ∉ {GET,HEAD,OPTIONS}` 统一 `xhr.setRequestHeader('X-CSRF-Token', tokenFromMeta)`；token 只从 meta 读，**禁止硬编码**。
3. **校验**：`middleware.go` 对所有非 `GET/HEAD/OPTIONS` 请求：
   - **头优先**：取 `X-CSRF-Token`；
   - **表单字段兜底**：为空则回退取表单字段 `csrf_token`（**multipart 导入与原生表单导出必需**）；
   - 与内存 token 常量时间比对；
   - **失败 → 403，不进入任何业务逻辑、零数据变更、不刷新 token、不回显输入值**。

### 3.3 双通道必要性（**不得简化为只校验 header**）

> D-04 规定导出用**隐藏 `<form method="post">` 原生提交**，它**不经过 htmx**，`htmx:configRequest` 不会为它注入头 —— 若后端只校验 header，**导出必然 403**。同理 multipart 导入建议头与表单字段两者都带。

定死：**「`X-CSRF-Token` 头优先 + 表单 `csrf_token` 字段兜底」双通道**。这是 AC-21 与 E-15 能否通过的关键。

### 3.4 403 行为与 token 重下发

| 场景 | HTTP | 响应体 | htmx 响应头 |
|---|---|---|---|
| **CSRF 失败** | 403 | 最小 Toast 片段（T-11，不含输入值） | `HX-Retarget: #toast-stack`、`HX-Reswap: beforeend` |
| 非法 Host / 方法不允许 | 400 / 405 | 最小错误片段 | `HX-Retarget: #toast-stack` |
| 未预期内部错误 | 500 | C-19 级脱敏页 / Toast(T-22) | `HX-Retarget` + `HX-Trigger` |

- 前端配合：`htmx:responseError` 兜底提示 T-11 + **解锁**（D-03 双路径）。
- **token 重下发时机**：凡服务端渲染任何含表单或写按钮的片段（E-07/E-08/E-11/E-13、校验失败重渲染、OOB 刷新的表单）都重新输出 `.CSRFToken` 隐藏字段；AppShell 每次整页输出 meta。M1 token 稳定，「重下发」= 重新输出同一个当前 token。

---

## 4. htmx 响应头与片段约定

### 4.1 片段边界（D-01 / UI §1.4）

| 约定 | 规则 |
|---|---|
| 片段唯一根 | 每片段返回**有且仅有一个根元素**，带稳定 `id`，便于 `hx-target` 精确命中 |
| 固定挂载点 | `#form-slot`、`#dialog-slot`、`#import-report`、`#toast-stack` **必须置于 AppShell 中 `#main` 之外**，跨页面复用，不被 `innerHTML` 整页替换误删 |
| 容器职责 | `#main` 只承载页面级内容 |
| 默认 swap | `innerHTML`；表格/表单/报告一律替换自身容器，不整页刷新 |
| OOB 用法 | 仅用于「一次请求连带刷新统计卡 / 筛选项 / Toast / 状态列」，`hx-swap-oob="true"`；**禁止用 OOB 承载主内容** |
| 页面导航 | TopNav 用 `hx-get` + `hx-push-url="true"`；表分片/URL 状态序列化进 query |
| 禁止事项 | 片段禁内嵌 `<html>/<head>/<body>`、禁重复引入 CSS/JS、**禁内联 `<script>`**（统一 `app.js` 监听 `htmx:load` 委托） |

### 4.2 htmx 响应头清单（服务端下发）

| 头 | 用途 | 典型值 |
|---|---|---|
| `HX-Retarget` | 覆盖本次响应的 `hx-target` | `#form-slot` / `#import-report` / `#toast-stack` / `#asset-table` / `#probe-{id}` |
| `HX-Reswap` | 覆盖 swap 方式 | `innerHTML` / `beforeend` / `outerHTML` |
| `HX-Trigger` | 触发前端事件（Toast / 关闭表单 / 解锁） | `{"showToast":{...}}` / `{"assetSaved":true}` |
| `HX-Redirect` | 客户端整页跳转（可选，M1 优先用 OOB 多片段） | `/assets` |
| `HX-Push-Url` | 更新浏览器 URL（与 `hx-push-url` 配合） | `/assets?group=...&page=2` |
| `HX-Refresh` | 强制整页刷新（可选兜底） | `true` |

### 4.3 D-05 铁律的响应头落地

```
业务校验失败 → 200 + 带错误片段
  HX-Retarget: #form-slot        （或 #import-report）
  HX-Reswap:   innerHTML

安全边界失败（CSRF/Host/方法）→ 403 / 400 / 405 + 最小 Toast
  HX-Retarget: #toast-stack
  HX-Reswap:   beforeend

系统级失败 → 500 + C-19 级脱敏页 / Toast(T-22)
  HX-Retarget: #toast-stack
  HX-Trigger:  {"showToast":{...}}

成功写 → 200 + 目标片段 + OOB Toast
  HX-Trigger:  {"showToast":{...}}   或 OOB #toast-stack beforeend
```

### 4.4 Toast 统一反馈通道（E-18）

- 非独立 URL；通过 `HX-Trigger` 响应头 + OOB 片段（根 `id="toast-stack"`，`hx-swap-oob="beforeend"`）。
- 承载所有 T-xx 文案与成功文案；**不含输入值 / 口令 / 密文 / 密钥 / 堆栈**。
- 关联组件：C-16 `Toast`。

---

## 5. 完整端点契约 E-01~E-19

### 5.1 端点总览表（写操作全 POST，架构 §16.1）

| 编号 | 方法 | 路径 | 用途 | 目标 / swap | 关联组件 | 守卫 |
|---|---|---|---|---|---|---|
| E-01 | GET | `/` | AppShell 整页（meta csrf-token、常驻层、4 固定挂载点） | 浏览器导航 | C-01/02/03/04 | Host |
| E-02 | GET | `/dashboard` | 仪表盘整页 / `#main` 片段 | `#main` / innerHTML | C-05 | Host |
| E-03 | GET | `/ui/dashboard/stats` | 统计片段（手动刷新，不轮询） | `#dashboard-stats` | C-05 | Host |
| E-04 | GET | `/assets` | 资产列表整页 | `#main` | C-06/07/08 | Host |
| E-05 | GET | `/ui/assets/table?group=&tag=&protocol=&q=&sort=&page=&size=` | 表格+分页（**筛选唯一数据源**） | `#asset-table` | C-07/08/15/17 | Host |
| E-06 | GET | `/ui/assets/filter-options` | 分组/标签/协议 `<option>`（OOB 刷新） | 对应 `<select>` | C-06 | Host |
| E-07 | GET | `/ui/assets/new` | 空表单（含 csrf 隐藏字段，password 恒空） | `#form-slot` | C-09/10/20 | Host |
| E-08 | GET | `/ui/assets/{id}/edit` | 已填表单 + `has_credential`（password 恒空） | `#form-slot` | C-09/10 | Host |
| E-09 | **POST** | `/assets` | 创建资产 | `#form-slot` / OOB `#asset-table` | C-09/16 | Host+CSRF+方法 |
| E-10 | **POST** | `/assets/{id}/update` | 更新资产（password 空=不修改） | 同 E-09 | C-09/16 | Host+CSRF+方法 |
| E-11 | GET | `/ui/assets/{id}/delete-confirm` | 删除确认对话框（含 csrf token） | `#dialog-slot` | C-12 | Host |
| E-12 | **POST** | `/assets/{id}/delete` | 物理删除（不可恢复） | `#asset-table` OOB + Toast | C-12/16 | Host+CSRF+方法 |
| E-13 | GET | `/import` | 导入面板（multipart + csrf 隐藏字段） | `#main` | C-13 | Host |
| E-14 | **POST** | `/assets/import` | 执行导入 | `#import-report` | C-13/14 | Host+CSRF+方法 |
| E-15 | **POST** | `/assets/export` | 导出 CSV（**隐藏 form 原生提交，不走 htmx**） | `Content-Disposition: attachment` | C-06 | Host+CSRF(**表单兜底**)+方法 |
| E-16 | **POST** | `/assets/{id}/probe` | 单资产探活（仅手动） | `#probe-{id}` / OOB | C-15/18 | Host+CSRF+方法 |
| E-17 | **POST** | `/assets/probe` | 批量探活（仅手动，不轮询） | `#asset-table` / OOB | C-07/15/18 | Host+CSRF+方法 |
| E-18 | — | `HX-Trigger` + OOB | Toast 统一反馈通道 | `#toast-stack` / beforeend | C-16 | — |
| E-19 | GET | `/health` | JSON 健康检查（白名单，非 UI） | — | — | Host |

**写操作不用 GET 的落地校验**：E-09/E-10/E-12/E-14/E-15/E-16/E-17 全 POST；禁止 `/assets/delete?id=…`、`/assets/probe?id=…`；删除/探活入口为 `<button hx-post>` 而非 `<a href>`（UI §1.3 已给 grep 校验命令）。

### 5.2 逐端点契约卡

#### 组 A · 整页 / 片段 GET（E-01~E-08、E-11、E-13）

**E-01 `GET /` — AppShell 整页**
- 请求：无参数；`Host` 白名单。
- 成功：`200` `text/html; charset=utf-8`，完整 HTML 文档（根 `<html>`）。含 `<meta name="csrf-token">`、WarningBanner（常驻、任何断点不隐藏）、ProbeNotice、TopNav、`#main`、以及 `#main` **之外**的 `#form-slot` / `#dialog-slot` / `#import-report` / `#toast-stack`。携带 §1.2 全部安全头 + `no-store`。
- 失败：`500` → C-19 脱敏页。
- 组件：C-01 / C-02 / C-03 / C-04。

**E-02 `GET /dashboard` — 仪表盘整页 / 片段**
- 请求：`HX-Request: true` + `HX-Target: #main` 时返回片段；否则整页（AppShell + 内容）。
- 成功：`200`，根 `#main`（片段态）。数据：资产总数、**分组数**（§7 第 5 条口径）、协议分布（**按固定枚举补 0**）、探活状态分布（补 0）、最近一次探活时间。
- 备注：统计刷新走 E-03 手动触发，**不做自动轮询**。空库展示引导态。
- 组件：C-05 / C-17。

**E-03 `GET /ui/dashboard/stats` — 统计片段**
- 成功：`200`，唯一根 `id="dashboard-stats"`（`innerHTML`）。4 项统计：2 张数值 StatCard（总资产 / 分组数）+ 协议分布 + 探活聚合。
- 口径：分组数 `COUNT(DISTINCT asset_group) WHERE asset_group IS NOT NULL AND trim(asset_group) <> ''`；协议分布按 `IPMI`/`Redfish` 固定枚举补 0；探活按 `未探测`/`可达`/`不可达` 补 0。
- 组件：C-05。

**E-04 `GET /assets` — 资产列表整页**
- 请求：可选 `group` / `tag` / `protocol` / `q` / `sort` / `page` / `size`（同 E-05，序列化进 URL，`hx-push-url="true"`）。
- 成功：`200`，整页（AppShell）或 `#main` 片段（HX 态），含筛选栏 + `#asset-table`（表格+分页）。
- 组件：C-06 / C-07 / C-08。

**E-05 `GET /ui/assets/table` — 表格+分页片段（唯一数据源）**
- query 参数见 §9.1；筛选 AND 组合；`sort` 白名单见 §9.2。
- 成功：`200`，唯一根 `id="asset-table"`（含分页控件本身，`innerHTML`）。行数据来自 `AssetView` 白名单投影（§2.3），**不含 `password_enc` / `password`**。
- 组件：C-07 / C-08 / C-15 / C-17 / C-18（加载中）。
- 备注：`#asset-table` 是筛选/排序/分页状态的**唯一渲染源**，禁止统计卡/分页/表格各自维护状态。

**E-06 `GET /ui/assets/filter-options` — 筛选项片段（OOB）**
- 成功：`200`，OOB 片段刷新各 `<select>`（`hx-swap-oob="true"`）：分组去重、标签去重、协议固定枚举 `[IPMI, Redfish]`。
- 触发：新增/编辑/删除成功后 OOB 连带刷新。
- 组件：C-06。

**E-07 `GET /ui/assets/new` — 空表单片段**
- 成功：`200`，根 `id="form-slot"`；含 `csrf_token` 隐藏字段、`protocol` 下拉、9 个可写字段；**`password` value 恒空**。
- ViewModel 基类必带 `.CSRFToken`。
- 组件：C-09 / C-10 / C-20。

**E-08 `GET /ui/assets/{id}/edit` — 编辑表单片段**
- path：`id` 为正整数。
- 成功：`200`，根 `id="form-slot"`；已填 9 个可写字段（对外名 `group`）+ `has_credential` 标记；**`password` value 恒空** + 占位「留空表示不修改」；含 `csrf_token`。
- id 不存在：htmx 请求 → `200` + Toast(T-12) + `HX-Retarget: #toast-stack`；非 htmx 直连 → `404` 最小错误片段。
- 组件：C-09 / C-10 / C-11。

**E-11 `GET /ui/assets/{id}/delete-confirm` — 删除确认片段**
- 成功：`200`，根 `id="dialog-slot"`；含 `csrf_token`、`targetName`、`targetIp`、确认/取消；文案含「**删除后不可恢复，建议先导出 CSV 备份**」。
- id 不存在：`200` + Toast(T-12)。
- 组件：C-12。

**E-13 `GET /import` — 导入面板**
- 成功：`200`，整页或 `#main` 片段；含 `<form enctype="multipart/form-data" method="post">`、`csrf_token` 隐藏字段、`.csv` 文件输入、固定表头与大小/编码约束提示。
- 组件：C-13。

#### 组 B · 写 POST（E-09、E-10、E-12）

**E-09 `POST /assets` — 创建资产**
- 请求：`application/x-www-form-urlencoded`；字段 = `csrf_token` + §2.4 的 9 可写字段；只读字段静默忽略；`X-CSRF-Token` 头优先。
- **成功**：`200` + 主响应 `#asset-table` 表格片段（`HX-Retarget: #asset-table`、`HX-Reswap: innerHTML`）+ OOB Toast「资产已保存」(`#toast-stack` beforeend) + OOB `#dashboard-stats` + OOB `filter-options` select + `HX-Trigger: {"assetSaved":true}`（前端据此清空/关闭 `#form-slot`）+ `HX-Push-Url: /assets`。
- **业务校验失败**（V-01~V-12 / T-01~T-10 / 唯一键 T-03 / 加密失败 T-22）：`200` + 带字段级错误的表单片段（根 `#form-slot`；口令框恒空、非口令字段回填、**重新下发 `csrf_token`**）+ `HX-Retarget: #form-slot` + `HX-Reswap: innerHTML`。
- CSRF 失败：`403` + Toast(T-11) + `HX-Retarget: #toast-stack`。系统失败：`500` + T-22。
- 组件：C-09 / C-10 / C-11 / C-16 / C-20。

**E-10 `POST /assets/{id}/update` — 更新资产**
- 请求：同 E-09；**`password` 留空 = 保持原 `password_enc` 不变**（BR-02 / AC-11）；唯一键比对排除自身；忽略只读字段；刷新 `updated_at`、**不重置 `probe_status` / `last_probe_at`**。
- 成功 / 失败 / CSRF / 系统：同 E-09。
- id 不存在：`200` + Toast(T-12)。
- 组件：同 E-09。

**E-12 `POST /assets/{id}/delete` — 物理删除**
- 请求：`csrf_token`（+ `X-CSRF-Token` 头）。
- 成功：`200` + `#asset-table` 表格片段（`HX-Retarget: #asset-table`）+ OOB Toast（删除成功）+ OOB `#dashboard-stats` + OOB `filter-options`。
- id 不存在：`200` + Toast(T-12)。CSRF 失败：`403` + T-11。
- **无软删除、不可恢复**（A-10）；二次确认由 E-11 前置。
- 组件：C-12 / C-16。

#### 组 C · CSV（E-14、E-15）

**E-14 `POST /assets/import` — 执行导入**
- 请求：`multipart/form-data`，字段名 **`file`**；同时带 `csrf_token` 隐藏字段（+ `X-CSRF-Token` 头由 htmx 注入）。
- 文件约束：`http.MaxBytesReader` 5 MB、≤10000 数据行、UTF-8（BOM 自动剥离）、单行字段数与表头一致、**内存解析不落临时文件**、非 CSV 内容拒绝。
- **表头口径（§7 第 1 条 / §8）**：必需列集合固定 9 列 + 允许额外只读列，**按列名取值**；额外列按 V-12 静默忽略。**禁止逐字表头比对**（会破坏「导出→编辑→再导入」闭环）。
- 成功 / 部分成功 / 整体失败 **一律 `200` + 导入报告片段**（根 `id="import-report"`）+ `HX-Retarget: #import-report` + `HX-Reswap: innerHTML`。
- 报告数据结构：总行数 / 成功 / 跳过 / 失败计数（T-36 汇总）+ 明细 `{line, reasonCode}`（§1.5 编码表）；**不含任何失败行字段值、不含口令**。
- 重复行按 `bmc_ip` 计 `skip`（`R-DUP`），`UNIQUE` 约束兜底幂等；CSV 内部自重复首行胜出。
- 文件级失败（T-30/31/32/33/34）→ `200` + 报告片段「整体失败」态（**不是 4xx**，D-05）。
- CSRF 失败：`403` + T-11。组件：C-13 / C-14。

**E-15 `POST /assets/export` — 导出 CSV**
- 请求：**隐藏 `<form method="post">` 原生提交，不走 `hx-post`、不用 GET**（D-04）；字段 = `csrf_token` 隐藏字段（**必须**，原生提交无 htmx 注入头）+ 当前筛选参数（`group`/`tag`/`protocol`/`q`/`sort`）。
- **CSRF 校验走「表单字段兜底」通道** —— 这是 §3.3 双通道的关键验证点（AC-21 / E-15）。
- 成功：`200` `text/csv; charset=utf-8` + `Content-Disposition: attachment; filename="assets-<UTC>.csv"` + UTF-8 BOM + **固定 14 列**：
  ```
  id,name,bmc_ip,protocol,vendor,username,group,port,tags,probe_status,last_probe_at,created_at,updated_at
  ```
  **绝不含 `password` / `password_enc` / `has_credential`**；对 `= + - @ \t \r` 开头值**前置单引号 `'`**（后端 CSV 序列化层职责，A-09）。
- 空库：仍返回仅表头 CSV（EX-25）；「当前无资产数据，已导出空表」由前端静态提示承载（原生提交无 Toast 通道）。
- CSRF 失败：`403` + 最小 HTML 错误页（非 htmx 场景）；系统失败：`500`。
- 禁止：`<a href>` GET、`hx-post`、把筛选参数放进 URL query 后 GET。

#### 组 D · 探活（E-16、E-17）

**E-16 `POST /assets/{id}/probe` — 单资产探活**
- 请求：`csrf_token`（+ 头）。
- 处理：目标 `bmc_ip` 先过 V-02（仅 IP 字面量，防 SSRF）→ TCP connect（`DialTimeout` 2s）→ 写回 `UPDATE assets SET probe_status=?, last_probe_at=? WHERE id=?`（**不刷新 `updated_at`**，§7 第 2 条）。
- 成功：`200` + `ProbeStatusBadge` 片段（根 `id="probe-{id}"`）+ `HX-Retarget: #probe-{id}` / OOB；IPMI 资产附「仅供参考」说明。
- 目标地址非法：`200` + Toast(T-40)，**不发起连接**。id 不存在：`200` + Toast(T-12)。
- 仅手动触发，**无定时器 / 无自动重试**。组件：C-15 / C-18。

**E-17 `POST /assets/probe` — 批量探活**
- 请求：`csrf_token`（+ 可选当前筛选/选中 id 集合）。
- 处理：并发上限 16、单条 2s 超时、失败隔离（单条失败记 `不可达` 不中断批量）、进行中禁止重复触发（T-41）；**不做协议握手、不解密凭据**。
- 成功：`200` + `#asset-table` 表格片段（状态列已更新）+ OOB Toast「探活完成：可达 {a}，不可达 {b}」+ OOB `#dashboard-stats`。
- 重复触发：`200` + Toast(T-41)。CSRF 失败：`403` + T-11。
- 组件：C-07 / C-15 / C-18。

#### 组 E · Toast / health（E-18、E-19）

**E-18 Toast 统一反馈通道**：见 §4.4，非独立 URL，`HX-Trigger` + OOB `#toast-stack` beforeend。组件 C-16。

**E-19 `GET /health` — JSON 健康检查**
- 请求：无 CSRF（GET）；仍受 Host 白名单。
- 成功：`200` `application/json; charset=utf-8`，白名单字段见 §11.1。
- 失败：启动自检未通过时**根本不监听**（fail-closed），运行期不产生 503；M1 **不提供降级只读模式**。
- 组件：无（供 ops 冒烟，非 UI）。

---

## 6. 关键端点请求/响应字段明细（给 #7/#8 直接实现）

| 端点 | 请求承载 | 请求字段 | 成功响应根 id | 失败响应根 id |
|---|---|---|---|---|
| E-05 | query | `group,tag,protocol,q,sort,page,size` | `#asset-table` | Toast |
| E-07/E-08 | path（E-08） | — | `#form-slot` | Toast(T-12) |
| E-09/E-10 | form-urlencoded | `csrf_token` + 9 可写字段 | `#asset-table`(+OOB) | `#form-slot`（带错误） |
| E-11 | path `id` | — | `#dialog-slot` | Toast |
| E-12 | form + path `id` | `csrf_token` | `#asset-table`(+OOB) | Toast |
| E-14 | multipart | `file` + `csrf_token` | `#import-report` | `#import-report`（报告态） |
| E-15 | form（原生） | `csrf_token` + 筛选参数 | CSV 文件流 | 最小 HTML 错误页 |
| E-16 | form + path `id` | `csrf_token` | `#probe-{id}` | Toast |
| E-17 | form | `csrf_token`(+选中集) | `#asset-table`(+OOB) | Toast |
| E-19 | — | — | JSON | `{"code":...}` |

**E-09/E-10 表单字段细节**：`password` 为 `<input type="password">`，**新增态可空、编辑态 `value` 恒空**；`protocol` 为 `<select>` 固定 `[IPMI, Redfish]`；`group` 字段名严格用 `group`（不是 `asset_group`）；`tags` 用英文分号分隔文本；`port` 为 `type=number` 可空。

---

## 7. 主理人裁定的 6 项实现口径（均不改 DDL，写进契约）

> 来源：主理人转发 #5 最终 DDL 时的裁定。#7/#8/#9 以此为唯一口径，不得自行变更。

**① CSV 闭环张力 → 方案 A**
- 导入按「**必需列集合固定 9 列**（`name,bmc_ip,protocol,vendor,username,password,group,port,tags`）+ **允许额外只读列**、**按列名取值**」校验；
- 额外列（`id` / `probe_status` / `last_probe_at` / `created_at` / `updated_at`）按 **V-12 静默忽略**；
- **不新增「可再导入模板」端点**（路径 B 不采用）；
- 导出仍为**固定 14 列**且不含任何口令字段；
- 重复行按 `bmc_ip` 计 `skip`，`UNIQUE` 约束兜底幂等；
- **契约强约束**：导入端点必须明确「**按列名取值、逐字表头比对会破坏闭环**」（见 §5.2 E-14 / §8.1）。

**② 探活不刷新 `updated_at`**
- 固定 SQL：`UPDATE assets SET probe_status=?, last_probe_at=? WHERE id=?`；
- `updated_at` **仅表示台账编辑时间**，探活是系统观测行为、已由 `last_probe_at` 单独记录；
- 影响：编辑资产才刷新 `updated_at`；探活后资产**不跳到列表最前**（保持「最近编辑」语义）。

**③ 排序字段白名单**
- 仅 `updated_at` / `name` / `bmc_ip` + `asc|desc`；**恒附加 `, id DESC`**；默认 `updated_at DESC, id DESC`；
- **禁止** `password_enc` / `username` / `tags` 等进入 `ORDER BY`（SQL **标识符无法参数化**，白名单是唯一防线）；**值一律参数化**；
- 完整映射见 §9.2。

**④ 复合索引 `idx_assets_updated_at (updated_at DESC, id DESC)`**
- 对架构 §15 单列索引的**等价增强**（索引名、数量不变），覆盖默认稳定排序，避免同一 `updated_at` 值时的临时排序；退化为单列功能等价，仅大表排序性能略降。

**⑤ 仪表盘分组数口径**
- `SELECT COUNT(DISTINCT asset_group) FROM assets WHERE asset_group IS NOT NULL AND trim(asset_group) <> ''`（NULL 与空串/纯空白不计入「未分组」）；
- 协议分布 / 探活状态分布需**按固定枚举补 0** 再交给模板（`IPMI`/`Redfish`、`未探测`/`可达`/`不可达`），避免 UI 漏显示。

**⑥ 审计日志表**
- **M1 不建审计日志表、不占 `user_version` 版本号**，M5 预留；M1 用 stdout 结构化日志（仅 stdout、不落盘）作临时替代，脱敏清单见 §1.6。

---

## 8. CSV 导入 / 导出闭环契约

### 8.1 导入表头（方案 A，锁定）

**必需列集合（9 列，缺任一即整体失败 T-31）**：

```
name,bmc_ip,protocol,vendor,username,password,group,port,tags
```

**校验规则**：

| 项 | 口径 |
|---|---|
| 取值方式 | **按列名取值**（`header -> index` 映射），**严格禁止逐字表头比对 / 按位置取值** |
| 额外列 | **允许**，且只读列（`id`,`probe_status`,`last_probe_at`,`created_at`,`updated_at`）按 **V-12 静默忽略** |
| 缺失必需列 | 整体失败 → T-31 / `R-HEADER`，整批不入库 |
| 未知多余列 | 忽略，不报错（PRD §6.3） |
| 闭环保证 | 14 列导出文件可直接编辑后再导入（**逐字表头比对会直接拒绝 14 列文件，闭环断裂**） |
| `group` 映射 | CSV 列名 `group` → 物理列 `asset_group` |
| `password` | 一次性明文输入，仅内存读取并立即加密写 `password_enc`；**不写临时文件 / 不进日志 / 不进错误明细 / 不进报告** |
| 重复行 | 按 `bmc_ip` 计 `skip`（`R-DUP`），CSV 内部自重复首行胜出，`UNIQUE` 兜底幂等 |

> **闭环张力显式提示（给 #7/#9）**：A-07 冻结导入必需 9 列，而导出是 14 列台账视图；两者靠「按列名取值 + 只读列忽略」闭合。这是 v1.0 锁定的唯一实现路径，#9 必须以「导出 14 列 → 编辑 → 再导入 → 记录数不变、无重复」作为端到端验收用例（AC-05 / AC-11 / #5 §10.9 V-19）。

### 8.2 导出列（固定 14 列，锁定）

```
id,name,bmc_ip,protocol,vendor,username,group,port,tags,probe_status,last_probe_at,created_at,updated_at
```

- `asset_group` → `group`；**绝不含 `password` / `password_enc` / `has_credential`**。
- UTF-8 BOM；`Content-Disposition: attachment`。
- **公式注入防护**：对以 `= + - @ \t \r` 开头的值**前置单引号 `'`**（BR-10 / A-09），属**后端 CSV 序列化层**职责，**不在 DB 层**处理（DB 不改写值，否则破坏闭环一致性）。
- 时间字段 UTC RFC3339 直出；`probe_status` 中文枚举直出。

### 8.3 导入报告数据结构（E-14 响应片段）

```
ImportReport {
  total:    int,          // 数据行总数（不含表头）
  inserted: int,          // 成功入库
  skipped:  int,          // 跳过（含重复 R-DUP）
  failed:   int,          // 失败
  status:   enum,         // 全部成功 / 部分失败 / 整体失败
  details:  []{ line: int, reasonCode: string }   // 只含行号+原因编码
}
```

- 明细**不含任何字段值**（尤其口令）；汇总文案 T-36。
- 文件级整体失败（T-30~T-34）时 `status=整体失败`、`details` 只有一条 `{line:0, reasonCode:R-*}`。
- 逐行容错（BR-13）：有效行入库、失败行跳过并继续；**全批原子模式延后**；补偿 = 按报告修正 CSV 后重导（BR-12 幂等保证不重复入库）。

---

## 9. 分页 / 排序 / 筛选白名单（E-05，锁定）

### 9.1 query 参数表

| 参数 | 类型 | 默认 | 约束 | 映射 |
|---|---|---|---|---|
| `group` | string | 空（全部） | ≤64；AND | `asset_group = ?` |
| `tag` | string | 空（全部） | 单标签；AND | `(';' || tags || ';') LIKE '%;' || ? || ';%'`（分号边界，值参数化） |
| `protocol` | enum | 空（全部） | `IPMI` / `Redfish`；AND | `protocol = ?` |
| `q` | string | 空 | 关键词；AND | `(name LIKE ? OR bmc_ip LIKE ? OR vendor LIKE ? OR asset_group LIKE ? OR tags LIKE ?)`，前后 `%`，值参数化 |
| `sort` | enum | `updated_at_desc` | 白名单见 §9.2 | 常量映射，禁止拼接 |
| `page` | int | `1` | ≥1 | `OFFSET (page-1)*size` |
| `size` | int | `20` | 1–100，**上限 100** | `LIMIT ?` |

- 全部筛选状态序列化进 URL（`hx-get` E-05 + `hx-push-url="true"`）；四者 AND 组合；「全部」不参与条件（PRD L-3 / B-07）。
- 参数化查询 + 排序字段白名单（AC-23 防 SQL 注入，**禁止拼接**）。

### 9.2 排序字段白名单（#5 §5.2 / 主理人第 3 条，锁定）

`sort` 为**单参数编码方向**（v1.0 拍板，#8 按此生成 `<option value>`），后端用 `map[string]string` **常量映射**，未命中一律回退默认：

| `sort` 取值 | 映射到的 `ORDER BY`（恒附 `, id DESC`） |
|---|---|
| 空 / 未知 / 注入串 | `updated_at DESC, id DESC`（默认） |
| `updated_at_desc` | `updated_at DESC, id DESC` |
| `updated_at_asc` | `updated_at ASC, id DESC` |
| `name_asc` | `name ASC, id DESC` |
| `name_desc` | `name DESC, id DESC` |
| `bmc_ip_asc` | `bmc_ip ASC, id DESC` |
| `bmc_ip_desc` | `bmc_ip DESC, id DESC` |

**禁止出现在 `ORDER BY`（任何情况）**：`password_enc`（红线）、`username`、`tags`、`port`、`vendor`、`protocol`、`asset_group`、`probe_status`、`last_probe_at`、`created_at`、`id`（用户可控）、`has_credential`（非入库）。

> SQL **标识符不能用 `?` 参数化**，故「白名单常量映射 + 值参数化」是唯一正确实现（AC-23 / AC-D10：`sort=password_enc`、`sort=name;DROP` 必须回退默认排序、不报错、不执行注入）。默认排序由复合索引 `idx_assets_updated_at (updated_at DESC, id DESC)` 覆盖（主理人第 4 条）。

---

## 10. 文件上传规则（E-14，架构 §10.3）

| 项 | 规则 |
|---|---|
| 编码 | `multipart/form-data`，字段名 **`file`** |
| 大小 | `http.MaxBytesReader` **5 MB** |
| 行数 | ≤ **10000** 数据行 |
| 编码 | UTF-8（兼容 BOM，自动剥离）；非法编码 → T-32 |
| 表头 | 必需 9 列集合（§8.1），按列名取值；字段数必须与表头一致 |
| 解析 | **内存解析、不落临时文件**；非 CSV 内容拒绝 |
| 危险值 | `= + - @ \t \r` 开头值**按原样文本存储**，不执行、不解释为公式（导入侧不改写，导出侧才前置单引号） |
| 幂等 | 重复行按 `bmc_ip` 计 `skip`；建议整批一个事务 + 逐行判定 + 一次 `COMMIT`；`UNIQUE` 仍为并发兜底（#5 §5.6） |

---

## 11. `/health` 契约（E-19）+ 最小 OpenAPI 3

### 11.1 JSON 白名单（架构 §11.4）

```json
{"status":"ok","version":"v1.0.0","db":"ready","key":"ready","time":"2026-11-11T00:00:00Z"}
```

| 字段 | 取值 | 说明 |
|---|---|---|
| `status` | `ok` / `degraded` | 状态枚举 |
| `version` | string | 构建版本（`-ldflags -X main.Version`） |
| `db` | `ready` / `error` | 状态枚举 |
| `key` | `ready` / `missing` / `mismatch` | **仅状态枚举** |
| `time` | UTC RFC3339 | 服务器时间 |

**禁止出现**：主密钥、密钥哈希/指纹、临时密钥、argon2.IDKey 派生的 KEK、age passphrase、`password` / `password_enc`、账号值、DB 路径、资产数量、环境变量、完整请求体、堆栈、CSRF token。

### 11.2 最小 OpenAPI 3 片段（仅 `/health`，YAML）

```yaml
openapi: 3.0.3
info:
  title: OOB M1 Health Check
  version: v1.0.0
  description: >-
    M1 主体为 text/html 片段服务，逐端点契约见 05_m1_api_contract.md §5。
    本文件仅描述唯一的 JSON 端点 /health。仅监听 127.0.0.1:8080，
    Host 头白名单精确匹配，无认证/RBAC，无外部运行时依赖。
servers:
  - url: http://127.0.0.1:8080
paths:
  /health:
    get:
      summary: 健康检查（ops 冒烟用）
      operationId: getHealth
      security: []
      parameters:
        - in: header
          name: Host
          required: true
          schema:
            type: string
            enum: ['127.0.0.1:8080']
          description: 白名单精确匹配；非法 Host 返回 400
      responses:
        '200':
          description: 服务健康
          content:
            application/json:
              schema:
                type: object
                additionalProperties: false
                required: [status, version, db, key, time]
                properties:
                  status:  { type: string, enum: [ok, degraded] }
                  version: { type: string, example: v1.0.0 }
                  db:      { type: string, enum: [ready, error] }
                  key:     { type: string, enum: [ready, missing, mismatch] }
                  time:    { type: string, format: date-time, example: '2026-11-11T00:00:00Z' }
        '400':
          description: 非法 Host / 畸形请求（入口层拒绝）
          content:
            application/json:
              schema:
                $ref: '#/components/schemas/ErrorBody'
components:
  schemas:
    ErrorBody:
      type: object
      additionalProperties: false
      required: [code, message]
      properties:
        code:    { type: string, example: E-INTERNAL }
        message: { type: string, description: 通用脱敏文案，不含 request body/堆栈/字段值 }
```

> **`additionalProperties: false`** 是对「白名单字段、不含敏感值」的可执行表达；#9 可用它对 `/health` 响应做键集合断言。

---

## 12. Mock 与契约测试（Golden File + `httptest`）

### 12.1 模板 Golden File（#8 前端）

| 项 | 规则 |
|---|---|
| 形态 | 每个片段端点一份**静态 golden HTML**（`testdata/golden/E-03.html` …），存于 `project/backend/internal/web/testdata/golden/`（由 #7 放置，#8 对齐） |
| 占位符 | `{{CSRF_TOKEN}}` / `{{TIME}}` / `{{VERSION}}` / `{{ID}}` 用固定哨兵值替换后再比对，避免动态值导致误报 |
| 断言点 | ① 唯一根元素 + 稳定 `id`；② 不含 `password` / `password_enc` 字面串；③ 无内联 `<script>`；④ 安全响应头齐全；⑤ `csrf_token` 隐藏字段存在 |
| 禁止 | Golden File 中**不得**出现真实 BMC 地址 / 口令 / 密文 / 主密钥（#10 扫描） |

### 12.2 `httptest` 契约测试矩阵（#9 联调验收）

```go
// 19 端点逐项断言（示意，非实现代码）
// 每个用例：httptest.NewRecorder + 构造请求 -> router.ServeHTTP -> 断言
type contractCase struct {
    name       string
    method     string
    path       string
    headers    map[string]string   // Host / X-CSRF-Token / HX-Request
    form       url.Values
    wantStatus int
    wantCT     string              // text/html / application/json / text/csv
    wantRootID string              // 片段根 id
    wantHXHdr  map[string]string   // HX-Retarget / HX-Reswap / HX-Trigger
    wantNoLeak []string            // ["password", "password_enc", "OOBAGE", ...]
}
```

**必测判定点（不少于以下）**：

| # | 断言 | 通过条件 |
|---|---|---|
| 1 | 19 端点方法/路径/状态码 | 与 §5.1 一致；写端点 GET → 405 |
| 2 | Host 白名单 | 非法 Host → 400；不进业务 |
| 3 | CSRF 头优先通道 | 合法 `X-CSRF-Token` 写成功 |
| 4 | **CSRF 表单字段兜底通道** | 无头、仅 `csrf_token` 字段（模拟 E-15 原生提交 / E-14 multipart）→ 成功；**这是双通道关键用例** |
| 5 | CSRF 失败 | 403 + 零数据变更 + Toast(T-11) |
| 6 | **D-05 业务校验失败** | V-01 失败 → **200** + `#form-slot` 片段 + `HX-Retarget`；不是 4xx |
| 7 | 脱敏扫描 | 所有响应体 / 日志 / CSV / health 不出现 `password` / `password_enc` / `username` 值（日志）/ 主密钥 |
| 8 | `/health` 白名单 | 键集合恰为 5 个，`additionalProperties: false` |
| 9 | 排序白名单注入 | `sort=password_enc`、`sort=name;DROP` → 回退默认，不报错、不注入 |
| 10 | CSV 导出 | 固定 14 列、无口令列、`=1+1` → `'=1+1` |
| 11 | CSV 方案 A 闭环 | 14 列导出文件直接再导入 → 只读列被忽略、记录数不变、无重复 |
| 12 | CSV 表头 | 缺必需列 → 200 + 报告整体失败（非 4xx）；逐字比对不得拒绝 14 列文件 |
| 13 | 幂等 | 同 CSV 连导两次 → 第二次全 `skip`；并发双插入同 `bmc_ip` → 1 成功 1 失败 |
| 14 | 编辑口令留空 | `password_enc` 前后完全一致（AC-11） |
| 15 | 探活不刷新 `updated_at` | 探活前后 `updated_at` / `created_at` / `port` 不变（AC-D13） |
| 16 | 片段边界 | 每片段唯一根 + 稳定 id；4 固定挂载点在 `#main` 之外；无内联 script |
| 17 | Golden File 对照 | 模板片段渲染结果与 golden 逐字一致（占位符归一后） |

> 探针位于 `project/backend/..._test.go` 与 `testdata/`，属交付物；#9 可直接复用 #5 的 `verify_m1_db.py` / `dbverify/main.go` 作 DB 侧回归基线。

---

## 13. 状态码 / 错误码矩阵（汇总速查）

| 场景类别 | HTTP | 响应体 | htmx 头 | 文案 |
|---|---|---|---|---|
| 成功 GET 片段 | 200 | 目标片段 | 默认 | — |
| 成功写 | 200 | 目标片段 + OOB Toast | `HX-Retarget`/`HX-Trigger` | 成功文案 |
| **业务校验失败**（V-xx / T-01~T-10 / 唯一键 / 导入逐行 / 文件级 / id 不存在） | **200** | 带错误片段（表单/报告）或 Toast | `HX-Retarget: #form-slot`/`#import-report`/`#toast-stack` | 对应 T-xx |
| CSRF 失败 | **403** | 最小 Toast | `#toast-stack` + `beforeend` | T-11 |
| 非法 Host / 畸形请求 | **400** | 最小错误片段/JSON | `#toast-stack` | T-11 |
| 方法不允许（GET 写） | **405** | 最小错误片段 | `#toast-stack` | T-11 |
| 非 htmx 直连 id 不存在 | **404** | 最小错误片段 | — | T-12 |
| 未预期内部错误 | **500** | C-19 脱敏页 / Toast | `#toast-stack` + `HX-Trigger` | T-22 |
| 启动致命失败（密钥/DB/端口/embed） | —（不监听） | stdout 结构化日志 | — | T-20/21/23/24/42/43 |

**内部 `E-*` → 外部表现映射**：`E-VALIDATION`→200 片段；`E-CSV`→200 报告；`E-DB`(UNIQUE)→200/T-03；`E-CSRF`→403；`E-HOST`→400；`E-METHOD`→405；`E-CRYPTO`/`E-DB`(其他)/`E-PROBE`/`E-INTERNAL`→500/T-22。

---

## 14. 严格模式 6 项门禁产物（接口契约层）

> 任务命中「访问控制边界、口令/隐私数据、数据库字段、静态编译发布」，按 `HARD_GATES.md` 输出 6 项。与架构 §13、#5 §11 对齐，不重复造轮子。

### 14.1 风险清单

| 编号 | 风险 | 严重度 | 契约层缓解 |
|---|---|---|---|
| IC-01 | 双通道 CSRF 被简化为只校验 header → E-15 导出必然 403 | 高 | §3.3 定死双通道；§12.2 用例 4 必测「无头仅表单字段」 |
| IC-02 | D-05 被破坏，业务校验失败返回 4xx → htmx 静默无反应 | 高 | §1.4 / §4.3 铁律；用例 6 断言 200 + 片段 |
| IC-03 | `password`/`password_enc` 被片段/JSON/CSV/错误/health/报告带出 | **高** | §1.6 字段级红线；§2.3 白名单投影；用例 7 全路径扫描 |
| IC-04 | 排序字段拼接导致 SQL 注入 / 密文侧信道 | 高 | §9.2 常量白名单 + 值参数化；用例 9 |
| IC-05 | 逐字表头比对破坏 CSV 闭环 / 只读列被回写 | 中 | §7① / §8.1 方案 A；用例 11/12 |
| IC-06 | `group`↔`asset_group` 映射错位导致筛选/导出失败 | 中 | §2.2 锁死映射 |
| IC-07 | 探活刷新 `updated_at` 导致「最近编辑」失真 | 中 | §7② 固定 UPDATE 语句；用例 15 |
| IC-08 | 片段内联 script / 多根元素 / 固定挂载点被整页替换误删 | 中 | §4.1 边界；Golden File 断言 |
| IC-09 | 403/500 时前端未解锁（按钮永久 disabled） | 中 | §3.4 `htmx:responseError` 双路径解锁 |
| IC-10 | 错误文案插值用户输入值 / 导入报告含口令 | 高 | §1.5 模板化 + `{line, reasonCode}` |

### 14.2 测试用例（正常/边界/异常/权限/并发重复）

见 §12.2 的 17 项必测判定点（覆盖正常 GET/写、边界排序注入与 CSV 表头、异常 403/500/唯一键、权限脱敏、并发重复导入/双提交）。补充：

| 编号 | 场景 | 期望 |
|---|---|---|
| IC-T01 | E-15 导出仅带 `csrf_token` 表单字段、无 `X-CSRF-Token` 头 | 200 CSV（**双通道兜底生效**），非 403 |
| IC-T02 | E-09 提交 `name` 含 `=1+1`、只读字段 `id=999&probe_status=可达` | 200 成功；只读字段被忽略；导出时 `=1+1` → `'=1+1` |
| IC-T03 | E-10 提交 `password=""` 且原 `password_enc` 非空 | `password_enc` 逐字节不变 |
| IC-T04 | 连续两次 POST E-09 同 `bmc_ip` | 第 2 次 200 + T-03，库内仅 1 行 |
| IC-T05 | E-17 批量探活进行中再次触发 | 200 + T-41，不重复探活 |
| IC-T06 | 14 列导出文件原样 POST E-14 | 200 报告：全部 `skip`（`R-DUP`），记录数不变 |

### 14.3 回滚方案（契约层）

| 层 | 回退 |
|---|---|
| 契约文档 | 版本库回退到上一提交；本文件为纯文档，回退不影响数据 |
| 端点/字段 | 契约变更须同步 #7 handler/repo、#8 模板 `hx-*`、#9 Golden File 与 `httptest` 用例；`group`↔`asset_group` 映射只在 CSV 层/AssetView，改口径须三处同改 |
| 数据库 | 遵从 #5 §11.3 四层回滚；**数据库备份必须与主密钥配对**（A-02/A-03），单独替换其一 → 启动解密自检失败 fail-closed |
| 静态资源 | DEC-01 镜像为 GENERATED，删除后重跑 `sync_static`；替换 exe 不动 `.db` |

### 14.4 可判定验收标准

| 编号 | 检查项 | 通过条件 |
|---|---|---|
| IC-A01 | 19 端点契约齐备 | §5.1 表 + §5.2 卡无缺项，写操作全 POST |
| IC-A02 | 字段以 DDL 锁定 | §2 无任何 DDL 待定占位符；14 列 / 只读 6 列 / `group` 映射 / `has_credential` 派生全部明确 |
| IC-A03 | 双通道 CSRF | IC-T01 通过 |
| IC-A04 | D-05 铁律 | 所有业务失败 200 + 片段；仅安全/系统失败 4xx/5xx |
| IC-A05 | 脱敏 | 19 端点响应 + CSV + health + 报告 + 日志扫描无 `password`/`password_enc`/`username` 值 |
| IC-A06 | 排序白名单 | 注入值回退默认、不报错 |
| IC-A07 | CSV 闭环 | 14 列导出 → 再导入幂等、无重复、只读列忽略 |
| IC-A08 | 探活口径 | 探活不刷新 `updated_at` |
| IC-A09 | health 白名单 | 响应键集合恰 5 个 |
| IC-A10 | Mock 可用 | Golden File + `httptest` 17 项判定点全绿 |

### 14.5 日志与监控点（仅 stdout，不落盘）

| 监控点 | 记录（脱敏） | 禁止 |
|---|---|---|
| 请求入口 | `time/level/code/action/asset_id/result/duration_ms` + 固定 `msg` | 完整请求体、Header/Cookie 全量、`username` 值、DB 路径 |
| CSRF/Host/方法失败 | `code=E-CSRF/E-HOST/E-METHOD`、`result=fail` | token 值、输入值 |
| 唯一键冲突 | `code=E-DB`、`action=create/import`、`result=fail` | 字段值（尤其 `bmc_ip` 具体值按脱敏清单处理） |
| CSV 导入汇总 | 总/成功/跳过/失败计数、失败行**行号 + reasonCode** | 失败行任何字段值、口令 |
| 探活汇总 | 可达/不可达/超时计数 | 凭据、目标以外用户输入 |
| 加密/解密 | `code=E-CRYPTO`、`key=mismatch`（仅状态枚举） | 密文、明文、KEK、passphrase、主密钥 |

> 脱敏字段清单见 §1.6；M1 日志仅 stdout、不接 APM、不落盘，由 #9 用 grep 统计 stdout 判定。

### 14.6 失败处理与补偿

| 场景 | 处理 | 补偿 |
|---|---|---|
| 业务校验失败 | 200 + 带错误片段，口令框清空、非口令字段回填、重下发 token | 用户修正后重提（幂等兜底） |
| CSRF/Host/方法失败 | 403/400/405 + Toast(T-11)，零数据变更 | 刷新页面取新 meta token 后重试 |
| 500 内部错误 | C-19 脱敏页 / T-22，事务回滚 | 用户重试（BR-17）；必要时从 `.db` 备份 + 配对密钥恢复 |
| CSV 部分失败 | 逐行容错、报告 `{line, reasonCode}` | 按报告修正后重导，BR-12 幂等不重复入库 |
| 探活超时/失败 | 记 `不可达`、失败隔离不中断批量 | 用户手动重探，无自动重试 |
| 重复提交/导入 | T-03 / T-41 / `skip` 首行胜出 | 计数不变 |

---

## 15. 给 #7 后端 / #8 前端的契约要点清单（主理人原样转发用）

### 15.1 给 #7 后端（backend-engineer）

1. **路由守卫顺序**：Host 白名单精确匹配（非法 400）→ 方法守卫（写端点 GET 405）→ CSRF（非 GET/HEAD/OPTIONS）→ 业务。任何失败**不进业务、零数据变更**。
2. **CSRF 双通道必须实现**：`X-CSRF-Token` 头优先、为空回退表单 `csrf_token`；`crypto/subtle.ConstantTimeCompare`；**只校验 header 会让 E-15 导出必然 403**。token 进程级单值、仅内存、不轮换。
3. **D-05 铁律**：V-01~V-12 / 唯一键 / CSV 文件级与逐行失败 / id 不存在（htmx）一律 **200 + 带错误片段**（`HX-Retarget: #form-slot` / `#import-report` / `#toast-stack`），**绝不返回 4xx**；仅 CSRF/Host/方法用 403/400/405，未预期异常用 500 + C-19 脱敏页。
4. **repo 显式列白名单投影**（§2.3），**禁 `SELECT *`**；`AssetView` 不含 `password_enc`；任何 handler/模板/JSON 不得接触原始行。
5. **字段映射**：对外 `group` ↔ 物理列 `asset_group`；`password` 不建列；写请求只读字段（`id`/`created_at`/`updated_at`/`probe_status`/`last_probe_at`/`password_enc`/`has_credential`）**静默忽略**（V-12）。
6. **编辑口令留空 = 保持原 `password_enc` 不变**；加密用 `golang.org/x/crypto/argon2` 的 `argon2.IDKey`（t=1 / m=8MiB / p=1 / keyLen=32，salt16 来自 `crypto/rand`）+ `age.NewScryptRecipient` + `SetWorkFactor(1)`；密文 `OOBAGE1:<b64url(salt16)>:<b64url(age_ct)>`；DB CHECK 只锁 `OOBAGE` 版本族。
7. **排序白名单**（§9.2）：`sort` 单参数 6 个枚举常量映射到 SQL，恒附 `, id DESC`，默认 `updated_at DESC, id DESC`；**值一律参数化**，禁止拼接标识符。
8. **探活固定 SQL**：`UPDATE assets SET probe_status=?, last_probe_at=? WHERE id=?`（**不触碰 `updated_at`**）；目标先过 V-02 仅 IP 字面量；TCP 2s / 并发 16 / 失败隔离 / 仅手动。
9. **CSV 方案 A**：按列名取值、必需 9 列集合 + 允许额外只读列、**禁止逐字表头比对**、不新增模板端点；额外列按 V-12 忽略；重复按 `bmc_ip` 计 `skip`、`UNIQUE` 兜底幂等；导出固定 14 列、无口令、`= + - @ \t \r` 前置单引号（CSV 序列化层职责，DB 不改写）。
10. **导入**：`multipart/form-data` 字段名 `file`，5 MB / 10000 行 / UTF-8 BOM / 内存解析不落临时文件；报告只含 `{line, reasonCode}` + 计数，不含字段值。
11. **导出 E-15**：隐藏 `<form method="post">` 原生提交，带 `csrf_token` 隐藏字段 + 当前筛选参数；`Content-Disposition: attachment`；**不走 htmx**。
12. **仪表盘**：分组数 `COUNT(DISTINCT asset_group) WHERE asset_group IS NOT NULL AND trim(asset_group) <> ''`；协议/状态分布按固定枚举补 0。
13. **统一响应头**（§1.2）全部响应无例外，含 `Cache-Control: no-store`；`/health` 仅 5 个白名单键。
14. **错误体系**：对外 T-xx 模板化不插值用户输入值；内部 `E-*` code 仅 stdout；JSON 错误体 `{"code","message"}` 不含 body/堆栈/字段值。
15. **时间**：`created_at`/`updated_at`/`last_probe_at` 由 store 层显式 `time.Now().UTC().Format(time.RFC3339)`，不用 `DEFAULT CURRENT_TIMESTAMP`。
16. **M1 不建审计日志表、不占版本号**（M5 预留）；日志仅 stdout 不落盘。

### 15.2 给 #8 前端（frontend-engineer）

1. **端点与 `hx-*` 严格按 §5.1 配置**；写操作一律 `hx-post`，**禁止 GET 写链接**；删除/探活入口是 `<button hx-post>` 而非 `<a href>`。
2. **E-15 导出必须隐藏 `<form method="post">` 原生提交**，带 `csrf_token` 隐藏字段 + 当前筛选参数；**禁止**改成 `<a href>` GET 或 `hx-post`；不走 htmx swap。
3. **CSRF**：AppShell 注入 `<meta name="csrf-token">`；每个写表单（新增/编辑/删除确认/导入/**导出隐藏表单**）含 `csrf_token` 隐藏字段；`app.js` 在 `htmx:configRequest` 对非 GET/HEAD/OPTIONS 注入 `X-CSRF-Token`（token 只从 meta 读，**禁止硬编码**）。
4. **4 个固定挂载点**（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）置于 AppShell 中 **`#main` 之外**；片段唯一根 + 稳定 id；默认 `innerHTML`；OOB 仅用于连带刷新（统计卡/筛选项/Toast/状态列），**禁止承载主内容**。
5. **片段禁止** `<html>/<head>/<body>`、重复引入 CSS/JS、**内联 `<script>`**；交互统一放 `app.js` 监听 `htmx:load` 委托。
6. **表单**：`group` 字段名严格用 `group`（不是 `asset_group`）；`password` 编辑态 `value` **恒空** + 占位「留空表示不修改」；`protocol` 固定 `IPMI`/`Redfish`；`tags` 英文分号分隔；校验失败后**口令框强制清空**、非口令字段保留。
7. **`#asset-table` 是筛选/排序/分页唯一数据源**；query 参数 `?group=&tag=&protocol=&q=&sort=&page=&size=` 序列化进 URL（`hx-get` E-05 + `hx-push-url="true"`）；`sort` option value 用 §9.2 的 6 个枚举值；`page` 默认 1、`size` 默认 20。
8. **提交锁双路径解锁**：`htmx:beforeRequest` 上锁（disabled + `aria-busy` + 「处理中…」）；`htmx:afterRequest` **与** `htmx:responseError` **无条件解锁**（覆盖 4xx/5xx 与网络异常）；`htmx:responseError` 兜底提示 T-11。
9. **Toast/错误**统一走 `HX-Trigger` + OOB `#toast-stack` beforeend；**不得**在前端展示口令/密文/密钥/堆栈/失败行字段值；错误文案由服务端渲染，前端不做业务校验结论。
10. **统计不自动轮询**：E-03 仅手动「刷新统计」触发；批量探活不做定时器、不自动触发；IPMI 探活结果标注「仅供参考」。
11. **WarningBanner 常驻**、任何断点不隐藏；ProbeNotice 说明「仅 TCP 连通性，不代表服务可用或凭据正确」。
12. **Golden File**：为每片段维护 `testdata/golden/*.html`（占位符 `{{CSRF_TOKEN}}`/`{{TIME}}` 等固定哨兵），配合 #9 的 `httptest` 做回归；Golden 中禁含真实 BMC/口令/密文。
13. **响应头 CSP**：`script-src 'self'` 因禁内联 script 可行；若锁定 htmx 版本需放宽，须实测确认并交 #10 复核；**禁止任何 CDN 外链**。

---

## 16. 契约自检

| 检查项 | 结论 |
|---|---|
| 契约能否被 #7/#8 直接实现？ | ✅ 19 端点到方法/路径/请求字段/响应根 id/htmx 头/错误码/关联组件；字段以 #5 DDL 锁定；§15 给出双侧可执行要点清单 |
| 所有 DDL 待定字段是否已按 #5 校准？ | ✅ v1.0 全文无占位符；请求/响应字段（§2）、只读列（§2.4）、CSV 列映射（§8）、排序白名单（§9.2）均以最终 DDL 锁定 |
| 6 项实现口径是否写进契约？ | ✅ §7 逐条落地，且在 §5.2/§8/§9 相关端点重复约束 |
| 权限/认证是否闭环？ | ✅ 无登录但回环 + Host + CSRF 双通道 + 方法守卫 + 只读字段保护 + 口令只写不读；风险 IC-03 显式接受并全路径扫描 |
| 脱敏是否闭环？ | ✅ §1.6 字段级红线 + §2.3 白名单投影 + §11.1 health 白名单 + §12.2 扫描断言 |
| 严格模式 6 项产物 | ✅ §14 齐备（风险清单 / 测试用例 / 回滚 / 可判定验收 / 日志监控点 / 失败处理与补偿） |
| 是否与冻结基线冲突？ | ✅ 全文遵循 A-01~A-12、DEC-01~DEC-05、#5 最终 DDL；未新增端点、未改 DDL |
| 契约形态是否按裁定？ | ✅ 等价 Markdown 为主 + `/health` 最小 OpenAPI 3（§11.2）+ Golden File/`httptest` Mock（§12） |

---

## 17. 待确认项（非阻塞，无异议按本文默认执行）

| 编号 | 事项 | 本文默认 | 影响 |
|---|---|---|---|
| IC-Q01 | E-09/E-10 成功回落方式 | 默认 **OOB 多片段刷新**（`#asset-table` + Toast + 统计 + 筛选项）+ `HX-Trigger: assetSaved` + `HX-Push-Url`；`HX-Redirect: /assets` 为备选 | 纯前端交互口径，不改字段/DDL；#7/#8 二选一后同步 Golden File |
| IC-Q02 | `sort` 单参数编码方向（`updated_at_desc` 等 6 值） | 默认 §9.2 的 6 枚举；若 #8 改用 `sort=field&dir=asc` 双参数，须同步 §9.2 映射表与 #9 注入用例 | 白名单常量集合不变，仅参数形态 |
| IC-Q03 | `HX-Trigger` 事件名与 payload | 默认 `showToast` / `assetSaved`；#7/#8 对齐即可 | 低 |
| IC-Q04 | 批量探活 E-17 是否携带「选中 id 集合」 | 默认携带当前筛选条件或全集（按 UI BulkActionBar）；#7 定义具体字段名并在契约补丁中登记 | 不改 DDL、不新增端点 |
| IC-Q05 | `/health` `degraded` / `key=missing|mismatch` 是否可达 | 默认：启动自检失败即 fail-closed 不监听，运行期仅 `ok/ready/ready`；枚举为未来扩展保留 | 与架构 §11.4 一致 |

> 以上均为**实现层口径细化**，不涉及、也不请求变更任何 A-01~A-12 冻结基线、DEC-01~DEC-05 或 #5 最终 DDL。

---

> 文档结束。作者：架构师 高见远（architect）｜ 严格模式 ｜ 简体中文 ｜ **v1.0 定稿**
> 下游：#7 后端（§2/§3/§5/§7/§9/§15.1）、#8 前端（§4/§5/§6/§12.1/§15.2）、#9 联调验收（§12.2/§14）、#10 安全门禁（§1.6/§3/§9.2/§14）
