# M1 数据模型与建表 SQL（04_m1_data_model）

> 任务 #5 交付 | 数据建模师：库清源（data-modeler） | 执行模式：**严格模式**（数据库变更，命中 `HARD_GATES.md`）
> 阶段：Phase 2 第二棒 | 状态：待 #7 / #9 / #10 执行验证

---

## 0. 依据、输入与边界声明

### 0.1 依据

| 来源 | 内容 |
|---|---|
| `docs/00_source_plan.md` | 方案原文 §7.1 M1 提示词、§5 许可证红线 |
| `docs/01_m1_prd.md` | V-01~V-12 校验规则、BR-01~BR-20 业务规则、AC 验收、R 风险、G-07 仪表盘、§数据补救 |
| `docs/02_m1_ui_spec.md` | 页面清单、仪表盘「分组数」修订、CSV 导出→编辑→再导入闭环 |
| `docs/03_m1_architecture.md` | DEC-01~DEC-05、**§15 字段约束清单**、§9.2 权限边界、§10.3 排序白名单、§11.3 DB 位置与 PRAGMA、§13.3 四层回滚、§14.2 日志脱敏 |
| 主理人冻结基线 | A-01~A-12（不得推翻、不再反问） |
| 工具包门禁 | `HARD_GATES.md` 数据库变更专用门禁 10 项 + 严格模式 6 项 |

### 0.2 冻结基线遵循声明

A-01~A-12 全部作为**建模输入常量**纳入本文，本文只做「在此约束下如何落成物理表」的裁定，不修改任何一条：仅监听 `127.0.0.1:8080`、无登录/RBAC/单租户、主密钥优先级与 fail-closed、密文自带 `OOBAGE1` 版本头、`bmc_ip` 单列唯一、探活三态仅手动 TCP 且目标仅 IP 字面量、tags 英文分号分隔、username 可导出禁进日志、CSV 固定表头/固定导出列、公式注入转义归 CSV 序列化层、物理删除不可恢复、口令只写不读、M1 日志仅 stdout、M1 不建审计日志表（M5 承接）。

### 0.3 本文不包含

- 不推翻架构 §15 的任何字段 / 类型 / 索引裁定；
- 不提前实现登录 / RBAC / 多租户 / 审计表 / 密钥轮换（M2+/M5）；
- 不定义 API 端点与返回体（任务 #6）、不写 Go 业务代码（任务 #7）；
- 不含任何真实 BMC 地址、真实口令、真实密文、主密钥值。

### 0.4 事实 / 假设 / 待确认标注

| 标记 | 内容 |
|---|---|
| 【事实】 | 架构 §15、PRD V-01~V-12、A-01~A-12 明文条款 |
| 【假设·已实测】 | `PRAGMA user_version` 可在事务内设置、`database.sql` 多语句整体 Exec、`001_init.up/down.sql` 事务化执行 —— 已在 Go 1.22.5 + modernc.org/sqlite v1.29.10 + `CGO_ENABLED=0` 下实测通过（§12.1） |
| 【假设·待 #7 复核】 | M1 之前无存量库（全新项目），故 `user_version=0` 即空库；`VACUUM INTO` 在 modernc 驱动下可直接调用（SQLite 层语法已在 Python sqlite3 3.53.1 单独验证通过）；迁移 SQL 以 `go:embed` 加载的具体方式 |
| 【待确认·非阻塞】 | 见 §14；均为实现口径细化，**不改表结构、不需迁移**，无异议按本文默认执行 |

---

## 1. 结论速览

- **建模结论**：M1 只有 **1 个持久化实体 `assets`（14 列）**，无关联表、无外键、无触发器、无视图、无种子业务数据。派生只读标记 `has_credential` 不入库。
- **唯一真源**：`sql/migrations/001_init.up.sql`（运行时 DDL）→ `sql/database.sql`（完整快照）。成对回滚 `001_init.down.sql`，`user_version` 0 ↔ 1。
- **索引**：1 个表级 `UNIQUE(bmc_ip)`（自动生成唯一索引）+ 4 个显式普通索引；`password_enc` / `username` / `tags` / `vendor` **一律禁建索引**。
- **最大风险**：**DM-01 数据库与主密钥必须配对**（错配 → 启动解密自检失败 fail-closed）；**DM-02 `SELECT *` 或索引把 `password_enc` 带出**（全量凭据泄露）。二者均由「显式列白名单投影 + 禁索引 + 配对备份」三重缓解。
- **是否阻塞下一步**：不阻塞 #6 / #7。DDL 已冻结，可直接进入接口契约与后端实现。
- **验证状态**：**SQL 层已实际验证通过**。Python 内置 `sqlite3`（SQLite 3.53.1）43 项全通过；目标运行时 **Go 1.22.5 + modernc.org/sqlite v1.29.10 + `CGO_ENABLED=0`** 41 项全通过（含 DSN 三项 PRAGMA、多语句整体 Exec、事务内 `user_version`、全部 CHECK/UNIQUE、幂等、成对回滚、`OOBAGE2` 版本族兼容）；`VACUUM INTO` 一致性备份单独验证通过。**未覆盖**：Go repo 层显式列投影、`internal/cred` 加解密与启动解密自检、CSV 序列化层、Web 层、人工备份恢复演练 —— 由 #7 / #9 / #10 执行回填（详见 §12.1）。

---

## 2. 实体建模与关系

### 2.1 实体清单

| 实体 | 说明 | 关键字段 | 关系 | 是否入库 |
|---|---|---|---|---|
| **资产 Asset** | M1 唯一主实体：一台带外管理设备及其连接参数 | `id`, `name`, `bmc_ip`, `protocol`, `username`, `password_enc`, `asset_group`, `tags`, `port`, `probe_status`, `last_probe_at`, 时间戳 | 无（单表） | **是**（`assets`） |
| 凭据 Credential | 口令输入态（明文）与存储态（密文） | 明文 `password` 仅请求内存；密文 `password_enc` 是 `assets` 的一列 | 内嵌于资产，1:1 | 明文**否** / 密文**是** |
| 分组 Group | 资产的单值分类属性，用于筛选与仪表盘「分组数」 | `asset_group` | 属性，非实体 | 作为列 |
| 标签 Tag | 资产的多值标记，英文分号分隔字符串 | `tags` | 属性，非实体 | 作为列 |
| 探活结果 ProbeResult | 资产最近一次手动 TCP 探活的三态结果与时间 | `probe_status`, `last_probe_at` | 资产上的状态字段 | 作为列 |
| 派生标记 has_credential | `password_enc IS NOT NULL AND password_enc <> ''` 推导 | — | 只读、非入库 | **否**（仅 `AssetView`） |
| 用户 / 角色 / 租户 | M1 无登录、无 RBAC、单机单租户（A-01） | — | — | **否** |
| 审计日志 | M5 承接（架构 §9.2 / A-01） | — | — | **否**（§8 给预留设计） |

### 2.2 实体关系

```
[Asset] 1 ── 1 [Credential 存储态]     （同表一列 password_enc，非独立实体，不 JOIN）
[Asset] * ── 1 [Group 名称]            （单值属性列 asset_group，无 group 表）
[Asset] 1 ── * [Tag 字符串项]          （单行分号分隔，无关联表）
[Asset] 1 ── 1 [ProbeResult 状态]      （同表两列，非独立实体）
```

**无 1:N / N:N 物理关系，无外键，无 JOIN 路径。** 所有查询都是单表扫描 / 索引查找，天然规避 N+1 与跨表权限漏洞。

### 2.3 为何 M1 不拆关联表（逐项裁定）

| 候选拆分 | 不拆的理由 | 代价 / 触发重设计的信号 |
|---|---|---|
| `tags` -> `asset_tags` + `tags` 关联表 | ① A-07/08/09 冻结为英文分号分隔字符串；② CSV 导入/导出要求「单行往返」，关联表会让 9 列固定表头与 14 列固定导出列的闭环复杂度激增；③ M1 无标签独立管理、无按标签聚合统计、无标签编辑页；④ 单表可参数化 `LIKE` 覆盖筛选 | 出现「标签字典管理 / 按标签多维聚合 / 标签重命名全局生效」时，M2+ 走变更单建 `asset_tags(asset_id, tag)` 并回填；届时 `(asset_id, tag)` 复合索引 + `tags` 列需保留兼容 CSV |
| `asset_group` -> `groups` 字典表 | 分组是**单值自由文本**（V-08 ≤64），无分组 CRUD、无分组权限、无分组层级；仪表盘只需 `COUNT(DISTINCT)` | 出现分组 CRUD / 分组权限 / 树形层级时再抽表 |
| `vendor` -> 字典表 | 自由文本（V-05 ≤64），无厂商管理需求 | 同上 |
| 凭据 -> 独立 `credentials` 表 | ① 1:1 内嵌，拆表反而增加 JOIN 与泄露面；② 「显式列白名单投影、禁 `SELECT *`」在同表内更可控；③ 单文件 / 单连接下无性能收益；④ 密文与资产同事务写入，避免「资产写成功、凭据写失败」的不一致 | 出现密钥轮换 / 多版本密文 / 跨资产共享凭据时，M2+ 抽 `cred_versions`，**必须保持同一主密钥且不得丢历史密文** |
| 探活结果 -> `probe_results` 历史表 | A-05/06 只要求「三态 + 最近一次时间」，不要求历史趋势 | 出现探活历史曲线 / 告警时再建，M1 不提前 |
| `users` / `roles` / `tenants` | A-01 无登录 / RBAC / 多租户，单库单租户 | M2+ 引入时按 §7.3 扩展 |

> 原则：**避免过早复杂化**（`database.table_design` 质量门禁），但把「触发重设计的信号」写清，避免后期静默返工。

---

## 3. 完整表结构

### 3.1 `assets` 字段表

| # | 物理列名 | 对外/CSV 名 | 类型 | 可空 | 默认 | 唯一 | 只读 | 说明 / 约束来源 |
|---|---|---|---|---|---|---|---|---|
| 1 | `id` | `id` | `INTEGER PRIMARY KEY AUTOINCREMENT` | 否 | 系统生成 | 是 | **是** | 稳定不可用户指定；CSV 导入忽略（V-12） |
| 2 | `name` | `name` | `TEXT NOT NULL` | 否 | — | 否 | 否 | 去首尾空白 1–64、无控制字符（V-01）；DB 兜底 `length(trim(name))>=1 AND length(name)<=64` |
| 3 | `bmc_ip` | `bmc_ip` | `TEXT NOT NULL` | 否 | — | **是（业务唯一键）** | 否 | 仅 IPv4/IPv6 字面量（V-02）；**表级 `UNIQUE` 兜底并发**（A-04）；不做 `(ip,port)` 复合键 |
| 4 | `protocol` | `protocol` | `TEXT NOT NULL` | 否 | — | 否 | 否 | `CHECK IN ('IPMI','Redfish')`；忽略大小写后归一（V-04） |
| 5 | `vendor` | `vendor` | `TEXT NULL` | 是 | NULL | 否 | 否 | ≤64、无控制字符（V-05） |
| 6 | `username` | `username` | `TEXT NULL` | 是 | NULL | 否 | 否 | ≤64；**口令非空时必填**（V-06）；**可导出、禁进日志**（架构 §14.2） |
| 7 | — | `password` | **不建列** | — | — | — | 只写 | 明文仅请求内存，绝不持久化（A-08/口令红线） |
| 8 | `password_enc` | **不对外** | `TEXT NULL` | 是 | NULL | 否 | **是** | **禁建索引**；格式 `OOBAGE1:<b64url(salt16)>:<b64url(age_ciphertext_binary)>`，单行 ASCII、自带版本头；NULL/空 = 未设置；任何 API/页面/CSV/日志/错误/health/堆栈不得输出 |
| 9 | **`asset_group`** | `group` | `TEXT NULL` | 是 | NULL | 否 | 否 | `group` 是 SQL 保留字（GROUP BY），物理列改名；≤64 单值（V-08）；CSV 层负责 `group` ↔ `asset_group` 映射 |
| 10 | `tags` | `tags` | `TEXT NULL` | 是 | NULL | 否 | 否 | **英文分号 `;` 分隔**（不与 CSV 逗号冲突）；单标签 ≤32、≤10 个、去重、不含 `;`（V-09）；M1 不做关联表 |
| 11 | `port` | `port` | `INTEGER NULL` | 是 | NULL | 否 | 否 | `CHECK 1..65535`（V-10）；空按协议推导 443(Redfish)/623(IPMI) **仅连接用、不回写字段** |
| 12 | `probe_status` | `probe_status` | `TEXT NOT NULL` | 否 | `'未探测'` | 否 | **是** | `CHECK IN ('未探测','可达','不可达')`；仅探活写回；编辑不重置（A-05/06） |
| 13 | `last_probe_at` | `last_probe_at` | `TEXT NULL` | 是 | NULL | 否 | **是** | UTC RFC3339；未探测为 NULL；系统维护 |
| 14 | `created_at` | `created_at` | `TEXT NOT NULL` | 否 | — | 否 | **是** | UTC RFC3339，系统维护 |
| 15 | `updated_at` | `updated_at` | `TEXT NOT NULL` | 否 | — | 否 | **是** | UTC RFC3339；编辑刷新；列表默认 `ORDER BY updated_at DESC, id DESC` |

> 计数说明：上表 15 行中含「`password` 不建列」一行，故**实际物理列 14 个**（`PRAGMA table_info('assets')` 返回 14）。派生字段 `has_credential` 不入库、仅出现在 `AssetView`。

### 3.2 约束清单

| 约束名 | 类型 | 定义 | 目的 |
|---|---|---|---|
| `sqlite_autoindex_assets_1`（自动生成） | 表级 UNIQUE | `CONSTRAINT uq_assets_bmc_ip UNIQUE (bmc_ip)` | 业务唯一键，**DB 层兜底并发重复插入**（A-04）、CSV 幂等重导基石（BR-12） |
| `ck_assets_name` | CHECK | `length(trim(name)) >= 1 AND length(name) <= 64` | 防全空白名称、长度兜底 |
| `ck_assets_protocol` | CHECK | `protocol IN ('IPMI','Redfish')` | 枚举归一（V-04） |
| `ck_assets_vendor` | CHECK | `vendor IS NULL OR length(vendor) <= 64` | V-05 兜底 |
| `ck_assets_username` | CHECK | `username IS NULL OR length(username) <= 64` | V-06 长度兜底 |
| `ck_assets_password_enc_version` | CHECK | `password_enc IS NULL OR password_enc = '' OR substr(password_enc,1,6) = 'OOBAGE'` | **版本头兜底**；只锁版本族，不锁 v1 |
| `ck_assets_asset_group` | CHECK | `asset_group IS NULL OR length(asset_group) <= 64` | V-08 兜底 |
| `ck_assets_tags` | CHECK | `tags IS NULL OR length(tags) <= 340` | 上界兜底（10×32 + 9 分号 = 329，取 340） |
| `ck_assets_port` | CHECK | `port IS NULL OR (port BETWEEN 1 AND 65535)` | V-10 |
| `ck_assets_probe_status` | CHECK | `probe_status IN ('未探测','可达','不可达')` | 三态（A-05/06） |
| `NOT NULL` | 列约束 | `name`, `bmc_ip`, `protocol`, `probe_status`, `created_at`, `updated_at` | 必填性 |
| `DEFAULT` | 列约束 | `probe_status DEFAULT '未探测'` | 新建资产初始态 |

**无外键**（单表）、**无触发器**、**无视图**、**无软删除列**（物理删除 A-10，不可恢复 + 二次确认）。

### 3.3 关键 DDL 片段（完整可执行文本见 `sql/database.sql` / `sql/migrations/001_init.up.sql`）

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
    CONSTRAINT ck_assets_password_enc_version
        CHECK (password_enc IS NULL OR password_enc = '' OR substr(password_enc,1,6) = 'OOBAGE'),
    CONSTRAINT ck_assets_asset_group CHECK (asset_group IS NULL OR length(asset_group) <= 64),
    CONSTRAINT ck_assets_tags CHECK (tags IS NULL OR length(tags) <= 340),
    CONSTRAINT ck_assets_port CHECK (port IS NULL OR (port BETWEEN 1 AND 65535)),
    CONSTRAINT ck_assets_probe_status CHECK (probe_status IN ('未探测','可达','不可达'))
);
```

### 3.4 校验分层（DB 层 vs 应用层）

DB 层 CHECK 只承担**结构简单、不可绕过、SQLite 可表达**的兜底；语义校验由应用层 V-01~V-12 主责。这是刻意分层，不是遗漏：

| 规则 | 落点 | 理由 |
|---|---|---|
| NOT NULL / 长度上界 / 枚举 / 端口范围 / 密文版本族前缀 | **DB CHECK** | 结构不变量，任何写入路径（含 CLI、灾备恢复）都应被兜住 |
| `bmc_ip` 全库唯一 | **DB UNIQUE** | 唯一能兜住并发重复的机制，应用层 `SELECT` 判重无法覆盖竞态 |
| IP 字面量合法性（V-02，禁域名/URL/命令字符） | 应用层 | SQLite 无内置 REGEXP（modernc 未启用扩展），且 IP 语义校验属业务层；目标地址还须在探活前再校验一次防 SSRF |
| 控制字符（V-01/05/08 的「无控制字符」） | 应用层 | SQLite 无正则；用 `GLOB` + `char()` 拼字符集脆弱且易误杀 |
| `tags` 拆分 / 去重 / ≤10 / 单标签 ≤32 / 不含 `;`（V-09） | 应用层 | DB 无法表达字符串内分项语义；DB 只给 `length<=340` 上界兜底 |
| `username` 条件必填（口令非空时必填，V-06） | **应用层** | **关键裁定**：DB 只能表达「本行有密文 ⇒ username 非空」，无法表达「本次请求提交了明文口令 ⇒ username 必填」这一**请求态**语义。二者不等价：CSV `update` 模式「口令列为空则保持原密文」（BR-12）时，导入行 `username` 留空会清空账号，若落 DB CHECK 会误杀合法导入。故不落库约束，由 V-06 保证 |
| `password` 长度 ≤256 / 不含 NUL（V-07） | 应用层 | 明文不入库 |
| 只读字段静默忽略（V-12） | 应用层 | 属请求处理语义，DB 无关 |
| CSRF / 方法非 GET（V-11） | 中间件 | 与 DB 无关 |

### 3.5 五项关键建模裁定

1. **时间字段不用 `DEFAULT CURRENT_TIMESTAMP`**：SQLite 的 `CURRENT_TIMESTAMP` 格式是 `YYYY-MM-DD HH:MM:SS`（无 `T`、无 `Z`、非 UTC 标注），不符合 A-11「UTC RFC3339」且会破坏 CSV 直出一致性。`created_at` / `updated_at` 不设默认值，由 `internal/store` 显式以 `time.Now().UTC().Format(time.RFC3339)` 传参；`last_probe_at` 同理。代价：纯 SQL 插入必须显式给时间（测试种子已遵守）。
2. **密文 CHECK 只锁版本族 `OOBAGE`，不锁 `OOBAGE1:`**：架构要求密文自带版本标识以便未来 bump 到 v2。若 DB 硬编码只允许 `OOBAGE1`，未来 `OOBAGE2` 写入会被 CHECK 挡住，反而制造升级障碍。当前 `substr(...,1,6)='OOBAGE'` 既保证「必须有版本头」，又允许 `OOBAGE1` / `OOBAGE2` / … 平滑演进；精确格式（`OOBAGE1:<b64url(salt16)>:<b64url(age_ct)>`）由 `internal/cred` 校验。
3. **不加「有密文 ⇒ username 非空」CHECK**：见 §3.4。
4. **探活写回默认不刷新 `updated_at`**：`updated_at` 语义为「台账信息最后被用户编辑的时间」，探活是系统观测行为、已由 `last_probe_at` 单独记录；若刷新会让刚探活的资产跳到列表最前，使「最近编辑」失真。探活 SQL 应为 `UPDATE assets SET probe_status = ?, last_probe_at = ? WHERE id = ?;`（**不触碰 `updated_at`**）。若产品希望探活也进入「最近更新」，只需在该 UPDATE 追加 `updated_at = ?`，**不改表结构、不需迁移**，属纯实现口径（§14 Q-DM-01）。
5. **`group` -> `asset_group` 物理改名**：`group` 是 SQL 保留字（GROUP BY），若坚持使用必须全程加双引号，极易在拼接 SQL / ORM / 报表工具中漏引号。改名后对外与 CSV 仍叫 `group`，映射只在 CSV 序列化层与 `AssetView` 发生，DB 列名不对外暴露。

---

## 4. 索引设计

### 4.1 索引清单

| 表 | 索引名 | 字段 | 类型 | 理由 |
|---|---|---|---|---|
| `assets` | `sqlite_autoindex_assets_1`（由 `uq_assets_bmc_ip` 自动生成） | `bmc_ip` | **UNIQUE** | 业务唯一键；DB 层兜底并发重复插入（A-04）；CSV 导入 `skip` 判重与幂等重导的最后防线；`WHERE bmc_ip = ?` 编辑判重 / 探活定位 |
| `assets` | `idx_assets_asset_group` | `asset_group` | 普通 | `?group=` 筛选、仪表盘**分组数**统计（UI v1.0 修订）、分组下拉枚举 |
| `assets` | `idx_assets_protocol` | `protocol` | 普通 | `?protocol=` 筛选、协议分布统计 |
| `assets` | `idx_assets_probe_status` | `probe_status` | 普通 | 探活结果分布统计、按状态筛选 |
| `assets` | `idx_assets_updated_at` | `(updated_at DESC, id DESC)` | 普通复合 | 列表默认 `ORDER BY updated_at DESC, id DESC` 的覆盖索引，保证稳定可复现排序 |
| `assets` | 主键（`INTEGER PRIMARY KEY` = rowid） | `id` | 隐式 | 按 id 查询 / 更新 / 物理删除 |
| **禁建** | — | `password_enc` | — | **避免密文被索引间接暴露 / 误查，缩小泄露面**（架构 §15 硬约束）；任何索引 / 全文索引 / 表达式索引都禁止 |
| **禁建** | — | `username`, `tags`, `vendor`, `last_probe_at`, `created_at` | — | 搜索用前后 `%` LIKE，索引无法命中；`username` 属脱敏字段；M1 数据量 ≤10000 行，建索引只增写放大 |

> 对架构 §15「`idx_assets_updated_at` 普通索引」的**等价增强**：把 `id` 纳入为次列（前导列仍是 `updated_at`，索引名不变、索引数量不变），使默认 `ORDER BY updated_at DESC, id DESC` 可被完全覆盖，避免同一 `updated_at` 值时的临时排序。退化为单列 `(updated_at)` 功能等价，仅大表排序性能略降。

### 4.2 慢查询风险与优化建议

| 查询 | 风险 | M1 判定 | M2+ 优化路径 |
|---|---|---|---|
| `?q=` 模糊搜索：`(name LIKE ? OR bmc_ip LIKE ? OR vendor LIKE ? OR asset_group LIKE ? OR tags LIKE ?)`，参数形如 `%kw%` | **前导通配导致索引失效 → 全表扫描** | 可接受：CSV 导入上限 10000 行，单表内存命中率高 | 若需 FTS5，须先确认 modernc.org/sqlite 编译含 FTS5，且**虚拟表不得包含 `password_enc`** |
| `?tag=` 标签筛选：`tags LIKE '%;tag;%'`（需前后补分号边界） | 全表扫描；字符串内含分号误匹配需边界处理 | 可接受（同上） | 拆 `asset_tags` 关联表（§2.3 触发条件） |
| 仪表盘 `COUNT(DISTINCT asset_group)` / `GROUP BY` 聚合 | 全表聚合 | 可接受 | 数据量大时物化统计表，M1 不需要 |
| 列表 `ORDER BY name` / `ORDER BY bmc_ip` | 无对应索引，需临时排序 | 可接受（≤10000 行、分页 size ≤100） | 按实际使用频率补索引，须走变更单 |
| 并发重复插入 | `SQLITE_BUSY` / `UNIQUE` 冲突 | `SetMaxOpenConns(1)` + `busy_timeout=5000` 串行化；`UNIQUE` 兜底并转为 T-03 / 导入 `skip` | — |

**无 JOIN、无 N+1、无跨表事务**（单表）。

---

## 5. 查询路径、白名单与 CSV 契约

### 5.1 显式列白名单投影（**禁止 `SELECT *`**）

`internal/store/asset_repo.go` 对外只使用以下投影；`AssetView` 结构体**不含 `password_enc` 字段**，`password_enc` 仅可作为 `CASE` 的判定输入，**绝不能作为投影列输出**：

```sql
SELECT id, name, bmc_ip, protocol, vendor, username, asset_group, tags, port,
       probe_status, last_probe_at, created_at, updated_at,
       CASE WHEN password_enc IS NOT NULL AND password_enc <> '' THEN 1 ELSE 0 END AS has_credential
FROM assets
WHERE ...                          -- 全部参数化 ?
ORDER BY updated_at DESC, id DESC  -- 排序字段来自白名单常量
LIMIT ? OFFSET ?;
```

- 该 SQL 是 **repo 内部**使用，结果映射到 `AssetView`（白名单模型）；任何 handler / 模板 / JSON 序列化不得再接触原始行。
- 写入路径同样使用显式列清单（`INSERT INTO assets (…14 列…) VALUES (…)` / `UPDATE assets SET name=?, …`），只读字段不出现在 SET 子句（V-12）。
- 探活写回单独一条：`UPDATE assets SET probe_status = ?, last_probe_at = ? WHERE id = ?;`（不触碰 `updated_at`，见 §3.5 裁定 4）。

### 5.2 排序字段白名单清单（架构 §10.3 / AC-23）

| 项 | 允许值 | 说明 |
|---|---|---|
| **可排序字段（白名单）** | `updated_at`（默认）、`name`、`bmc_ip` | 仅此 3 个；由 repo 层 `map[string]string` 常量映射命中，未命中回退默认 |
| **排序方向（白名单）** | `asc`、`desc` | 未命中回退 `desc` |
| **稳定次排序（不可被用户覆盖）** | 恒附加 `, id DESC` | 保证结果稳定可复现（同一 `updated_at` 时按 id 决胜） |
| **默认排序** | `updated_at DESC, id DESC` | 由 `idx_assets_updated_at` 覆盖 |
| **禁止出现在 ORDER BY**（任何情况） | `password_enc`（红线）、`username`（脱敏 / 排序侧信道）、`tags`、`port`、`vendor`、`protocol`、`asset_group`、`probe_status`、`last_probe_at`、`created_at`、`id`（用户可控）、`has_credential`（非入库） | 不在产品排序需求内；且标识符无法参数化，白名单是唯一防线 |

> 排序字段是 SQL **标识符**，不能用 `?` 参数化，故「白名单映射 + 常量拼接」是唯一正确实现；**值一律参数化**，禁止把任何用户输入拼进 SQL（AC-23）。若未来要新增可排序字段，须走变更单 + 白名单评审 + 索引评估。

### 5.3 筛选与搜索 SQL 形态（给 #7）

```sql
-- 筛选（参数化，索引可用）
WHERE (? IS NULL OR asset_group = ?)
  AND (? IS NULL OR protocol = ?)
  AND (? IS NULL OR probe_status = ?)
  AND (? IS NULL OR (name LIKE ? OR bmc_ip LIKE ? OR vendor LIKE ? OR asset_group LIKE ? OR tags LIKE ?))
```

- `tags` 筛选注意分号边界：建议存储时统一为无首尾分号的 `a;b` 形式，查询用 `(';' || tags || ';') LIKE '%;' || ? || ';%'`（值仍参数化），避免子串误匹配。
- `page` 默认 1、`size` 默认 20 上限 100（架构 §10.3）。

### 5.4 仪表盘统计 SQL（含 UI v1.0「分组数」）

```sql
-- 资产总数
SELECT COUNT(*) FROM assets;
-- 分组数：NULL 不计入 DISTINCT；空串业务上等同「未分组」，显式排除以保证口径一致
SELECT COUNT(DISTINCT asset_group) FROM assets
 WHERE asset_group IS NOT NULL AND trim(asset_group) <> '';
-- 协议分布（CHECK 保证仅 'IPMI' / 'Redfish'）
SELECT protocol, COUNT(*) FROM assets GROUP BY protocol ORDER BY protocol;
-- 探活状态分布
SELECT probe_status, COUNT(*) FROM assets GROUP BY probe_status;
-- 最近一次探活时间
SELECT MAX(last_probe_at) FROM assets;
```

> 给 #7：分布统计结果可能缺某个枚举（0 条），**后端应按固定枚举补齐 0** 再交给模板，避免 UI 漏显示某一状态；这与 DB 无关但影响 AC-09 可判定性。

### 5.5 CSV 导入 / 导出列映射（A-07/08/09，闭环张力提示）

| 通道 | 固定列 | 与物理列的映射 |
|---|---|---|
| **导入表头（9 列，必需）** | `name,bmc_ip,protocol,vendor,username,password,group,port,tags` | `group` -> `asset_group`；`password` **不入库**（仅内存加密后写 `password_enc`）；`id` 与只读字段不在表头中 |
| **导出列（14 列，固定）** | `id,name,bmc_ip,protocol,vendor,username,group,port,tags,probe_status,last_probe_at,created_at,updated_at` | `asset_group` -> `group`；**绝不含 `password` / `password_enc` / `has_credential`** |

**数据库层影响**：导出列中的 `id`、`probe_status`、`last_probe_at`、`created_at`、`updated_at` 都是**只读字段**（V-12），导入时必须静默忽略。因此 CSV 闭环的正确落地依赖「按列名取值」而非「按位置取值」。

**契约张力（给 #6 / #7 / #9 的显式输入，非反问）**：A-07 要求导入表头固定 9 列，而 UI v1.0 修订要求「导出 → 编辑 → 再导入」闭环；导出的 CSV 是 14 列表头，若导入层做**逐字表头比对**会直接拒绝，闭环断裂。本文给出两条均**不改表结构、不改冻结基线 9 列必需集合**的实现路径：

- **路径 A（推荐）**：导入层按「**必需列集合固定为这 9 列 + 允许额外列**」校验，按列名取值；额外列（`id`、探活列、时间戳）按 V-12 静默忽略。这样 14 列导出文件可直接编辑后再导入。
- **路径 B**：若 #6/#7 坚持逐字 9 列表头，则由 CSV 序列化层额外提供「可再导入模板」下载端点（9 列），导出仍保持 14 列台账视图。

两种路径下重复行都按 `bmc_ip` 计入 `skip`（BR-12），由 `UNIQUE(bmc_ip)` 兜底幂等；`password` 列为空时按 BR-02/BR-12 保持原密文（默认 `skip` 策略下重复行根本不更新，故幂等重导必然成立）。

> **CSV 层职责边界**：导出对 `= + - @` 开头值前置单引号防公式注入，属**后端 CSV 序列化层**（A-09），**不在 DB 层**处理；DB 不做任何值改写，否则会破坏「导出→编辑→再导入」的数据一致性。

### 5.6 并发与幂等

| 场景 | 机制 |
|---|---|
| 并发新增同 `bmc_ip` | **DB `UNIQUE(bmc_ip)` 兜底**；后端捕获 `UNIQUE constraint failed: assets.bmc_ip` → 转 T-03 / 导入 `skip`。应用层先 `SELECT 1 WHERE bmc_ip=?` 判重只是提前给友好提示，**不能替代 DB 约束** |
| CSV 导入逐行容错（BR-13） | 建议**整批一个事务 + 逐行判定**：行内先判 `bmc_ip` 是否存在（同事务内），存在计入 `skip`，不存在才 `INSERT`；校验失败计入失败行并继续；全部处理完一次 `COMMIT`。既保证原子提交，又实现部分成功；`UNIQUE` 仍为并发兜底 |
| CSV 内部自重复 | 首行胜出（BR-12）；同事务内前一行已插入，后一行判重命中 `skip` |
| 探活批量写回 | 并发上限 16、单条 2s 超时、失败隔离；每条独立 `UPDATE`（单连接串行），失败记 `不可达` 不中断批量 |
| 写锁 | `SetMaxOpenConns(1)` + `busy_timeout=5000` + `BEGIN IMMEDIATE`，避免 `SQLITE_BUSY` |
| 删除 | 物理 `DELETE FROM assets WHERE id = ?` + 二次确认；无软删除、不可恢复（A-10） |

---

## 6. 状态枚举与状态机

### 6.1 状态枚举

| 字段 | 枚举值 | 存储 | 默认 | 约束 |
|---|---|---|---|---|
| `probe_status` | `未探测` / `可达` / `不可达` | TEXT（中文，UTF-8） | `'未探测'` | `CHECK IN (...)`（A-05/06 三态硬约束，**无「探测中」中间态**） |
| `protocol` | `IPMI` / `Redfish` | TEXT | — | `CHECK IN (...)`，忽略大小写后归一（V-04） |
| `has_credential`（派生、非入库） | `已设置` / `未设置` | — | `未设置` | `password_enc IS NOT NULL AND password_enc <> ''`，仅出现在 `AssetView` |
| 密文版本头 | `OOBAGE1`（未来 `OOBAGE2` …） | TEXT 前缀 | — | DB CHECK 校验版本族 `OOBAGE` |

### 6.2 状态机（probe_status）

```
                 +------------------ 手动探活（POST /assets/probe，仅用户点击触发） ------------------+
                 |                                                                                 |
   [新建资产] ---> 未探测  ----成功----> 可达  <----成功---- 不可达                                    |
   (DEFAULT,        |  \----失败/超时----> 不可达 <---失败/超时--- 可达                                 |
    last_probe_at    |                                                                              |
    = NULL)          +---- 编辑资产（BR-02）：不重置状态、不写 last_probe_at、只刷新 updated_at --------+
```

| 转移 | 触发 | 允许 | 写回字段 |
|---|---|---|---|
| （无）-> `未探测` | 新增资产 / CSV 导入新行 | 是 | `probe_status=DEFAULT '未探测'`, `last_probe_at=NULL` |
| `未探测` -> `可达` | 手动探活 TCP connect 成功（2s 内） | 是 | `probe_status='可达'`, `last_probe_at=UTC RFC3339` |
| `未探测` -> `不可达` | 手动探活失败 / 超时 | 是 | `probe_status='不可达'`, `last_probe_at=UTC RFC3339` |
| `可达` <-> `不可达` | 再次手动探活覆盖 | 是 | 同上（覆盖，不保留历史） |
| 任意态 -> `未探测` | 编辑资产 / CSV 导入 | **否** | 编辑不重置（BR-02）；导入 `skip` 不更新 |
| 任意态 -> 删除 | 物理删除 + 二次确认 | 是 | 行消失，无状态 |
| 自动 / 定时探活 | 定时器 / 页面加载 | **否** | A-05 仅手动 TCP，禁定时与自动触发 |

**允许操作的唯一入口**：`POST /assets/probe`（单条 / 批量，`hx-post`），禁止 GET 写（A-11 / 架构 §10.3）。

### 6.3 异常状态与边界

- 探活超时（2s）、连接被拒、DNS/地址非法（V-02）：一律记 `不可达`，**不抛异常中断批量**；失败隔离。
- 批量探活并发上限 16；进行中禁止重复触发（T-41）。
- IPMI 结果在 UI 标注「仅供参考」——**DB 不区分协议可信度**，属展示层。
- `port` 为空时按协议推导 443/623 **仅用于本次连接**，**不回写 `port` 字段**（BR-20）。
- `has_credential` 单向：口令「只写不可读」，编辑态口令框恒空（留空 = 不修改），**M1 无「清空口令」入口**（PRD Q-05 已定：明文与密文都不返回）。
- 无「探测中」中间态、无历史趋势表（M1）。

---

## 7. 数据权限字段

### 7.1 M1 边界：无租户隔离

| 项 | 裁定 |
|---|---|
| 数据归属字段 | **无** `tenant_id` / `owner_id` / `org_id` / `created_by`。A-01 单机单租户、无登录、无 RBAC，本机资产库对合法操作者**全量可见**，不存在「他人数据」，因此无 ID 枚举越权概念 |
| 主体 | 本机操作者（回环 127.0.0.1 + Host 白名单 + 合法 CSRF + 方法非 GET） |
| 允许 | 资产 CRUD、搜索筛选、CSV 导入导出、手动探活、仪表盘统计；**全量台账** |
| 拒绝 | 读取口令明文 / 密文 / 主密钥；篡改只读字段（V-12 静默忽略）；GET 触发写；导出 / URL / 日志携带口令 |
| M1「权限」的等价物 | ① 只读字段保护（V-12 / BR-19）；② 口令单向只写 + 仅暴露 `has_credential`；③ repo 层显式列白名单投影、禁 `SELECT *` |
| 边界依赖 | 网络边界（仅回环）+ Host 白名单 + CSRF + 页面/启动警告；**禁止部署到共享网络**（架构 AR-02，风险显式接受） |

### 7.2 越权 / 泄露风险与后端校验点

| 风险 | 触发条件 | 缓解 | 校验点 |
|---|---|---|---|
| 无鉴权回环服务被 DNS rebinding / 反向代理 / 本机恶意进程绕过 | 暴露到共享网络或 Host 校验缺失 | Host 白名单（含端口精确匹配）+ CSRF + 方法守卫 + 页面/启动警告（架构 §9.1） | `middleware.go`，DB 层无能为力 |
| `password_enc` 被 `SELECT *` 误映射到对外模型 | repo 图省事用 `SELECT *` | **显式列白名单投影**；`AssetView` 无该字段；代码扫描 AC-12/18/19 | `asset_repo.go` + #10 静态扫描 |
| 密文被索引 / 日志 / 错误 / CSV / health / 堆栈带出 | 建索引、调试日志、崩溃堆栈 | 禁索引 + 脱敏清单（架构 §14.2）+ 模板化错误文案 + Recovery 固定文案 | DDL + 日志层 + #10 |
| DB 文件被本机其他用户直读 | 权限过宽 | `0600` + 目录 ACL（Windows 不保证 POSIX 权限，架构 §11.3） | 启动自检 |
| 只读字段被写请求篡改 | 表单/CSV 携带 `id` / 时间戳 / 探活结果 / `password_enc` | V-12 静默忽略（不报错、不覆盖） | `validate.go` + repo 显式 SET 列清单 |

### 7.3 M2+ 扩展点（**M1 不提前建列**）

引入登录 / RBAC / 多租户时，需通过版本化迁移：① `assets` 增 `tenant_id`（或 `owner_id`）并**全量回填**；② 所有查询追加 `WHERE tenant_id = ?`（含统计、CSV 导出、探活、删除）；③ 索引调整为 `(tenant_id, updated_at DESC, id DESC)` 等复合形式；④ 补越权测试用例（跨租户 ID 枚举）。现在提前建空列只会带来无用字段、无用索引与后续返工，故 M1 不建。审计表同理（§8）。

---

## 8. 审计日志表设计（M1 不建 / M5 预留）

> A-01 明确「M1 不做审计日志表（M5 承接）」。**本节只给设计要点，不建表、不落 SQL 文件、不占 `user_version`**。M1 的 stdout 结构化日志（架构 §14.2）是临时替代，字段可直接映射。
>
> **[2026-11-13 更新 · actor 列级约束已锁定]** security-engineer 在 M5 安全预评审已裁定审计日志 `actor` 模型，M1 §8 直接采用，**原「actor 语义待定」缺口闭合**。M5 落 `002_add_audit_logs.up.sql` 时按本节约定的列集与三条硬规则执行即可，无需再为 `actor` 留白或返工；**未来若引入登录，可「零 schema 迁移」**（登录/RBAC 不属 M6；M6 = 多架构 / 国产 OS 构建，见 A-M5-13；详见下「actor 列级约束」行）。本节约定不推翻任何冻结基线、不占 `user_version` 1 之外的版本号。

| 项 | M5 预留设计要点 |
|---|---|
| 表名 | 建议 `audit_logs`（append-only） |
| 字段 | `id INTEGER PK AUTOINCREMENT`、`occurred_at TEXT NOT NULL`（UTC RFC3339）、`actor_type TEXT NOT NULL`（枚举：`unauthenticated-local` / `session` / `service` / `system`；M5 无登录一律 `unauthenticated-local`）、`actor_id TEXT NOT NULL`（占位如 `local-single-tenant`，**服务端派生**）、`op TEXT NOT NULL`（M1 基线：create/update/delete/import/export/probe/login/key_rotate；**M5 扩展**：pipeline_create/pipeline_update/pipeline_retry/pipeline_skip/pipeline_cancel，用于批量编排审计事件；枚举由 `002_add_audit_logs.up.sql` 的 `ck_audit_op` CHECK 锁定）、`target_kind TEXT`、`target_id INTEGER`、`result TEXT`（ok/fail）、`error_code TEXT`、`request_id TEXT`、`detail_masked TEXT`（**结构化掩码对象，非请求体 dump**）、可选 `prev_hash` / `hash`（防篡改链） |
| 索引 | `(occurred_at DESC, id DESC)`、`(op, occurred_at DESC)`、`(target_kind, target_id)` |
| **actor 列级约束（security-engineer 已锁定）** | ① `actor_type` / `actor_id` **永远服务端派生**，绝不取客户端字段；M5 无登录一律 `unauthenticated-local`；未来若加登录，在**已校验会话的 guard 上下文**绑定 `actor_type=session` + 真实 `actor_id`，不在操作点重解析（防伪造）——故登录引入为**零 schema 迁移**（登录/RBAC 不属 M6，见 A-M5-13）。② 脱敏复用 M1 红线（见下方「脱敏红线」）。③ append-only / 防篡改：无 `UPDATE` / `DELETE` 路由，仅只读查询端点，写入只走**服务端 sink**（与 M5 单连接审计写争用问题配合，建议异步缓冲，R-M5-2） |
| **脱敏红线** | `detail_masked` **严禁**写入：主密钥 / `KEK` / age passphrase / `password` 明文 / `password_enc` 密文 / 解密后凭据值 / CSRF token / 完整请求体 / raw multipart / DB 文件路径（security-engineer 裁定，与 M1 §14.2 清单一致，并补充「解密后凭据值」「raw multipart」）。`detail_masked` 是**结构化掩码对象而非请求体 dump**；`bmc_ip` 可作非密标识，**绝不记凭据值**。M1 既有额外护栏（`username` 值、CSV 失败行字段值、Cookie/Header 全量）一并保留 |
| 写入时机 | 关键操作与业务事务**同事务**（避免「业务成功、审计丢失」），或 outbox 异步（需定义审计写失败是否阻断业务）。M5 拍板，M1 不实现 |
| 权限 | 仅管理员可读；**不可 UPDATE / DELETE**（append-only），DB 层不授予写改删权限 |
| 保留策略 | 建议 180 天滚动 / 按大小归档到加密文件；归档同样禁含敏感值 |
| 迁移 | 计划 `002_add_audit_logs.up.sql` / `.down.sql`，`user_version 1 -> 2`；**仅新增表，禁止触碰 `password_enc` 列**；建表 DDL 直接采用上方已锁定列集（`actor_type`/`actor_id`/`op`/`target_kind`/`target_id`/`result`/`detail_masked` 等），不再为 `actor` 留空白；down 为 `DROP TABLE audit_logs` + 版本戳回退 |
| 与 M1 衔接 | M1 stdout 字段 `time/level/code/action/asset_id/bmc_ip/result/duration_ms/msg` 可直接映射为审计行；`msg` 仅固定文案、不插值用户输入 |

---

## 9. 备份恢复设计

### 9.1 备份策略

| 项 | 裁定 |
|---|---|
| 备份对象 | 单个 `oob-m1.db`（`journal_mode=DELETE`，无 `-wal` / `-shm` 常驻） |
| 方式 A（推荐） | **停服务** -> 确认无 `oob-m1.db-journal` 残留 -> 直接拷贝 `.db` -> `chmod 600` |
| 方式 B（在线一致性） | `VACUUM INTO '/backup/oob-m1-<UTC>.db';`（SQLite 3.27+，不能在事务内执行），生成一致性快照 |
| WAL 残留处理 | 若发现 `-wal` / `-shm`（被第三方工具以 WAL 打开过，journal_mode 持久化在文件头），先执行 `PRAGMA journal_mode=DELETE;` 触发 checkpoint 并清理；`PRAGMA wal_checkpoint(TRUNCATE)` 仅 WAL 场景需要，M1 通常不需要 |
| journal 残留处理 | `-journal` 存在说明事务未正常结束，先启动一次服务让 SQLite 自动回滚恢复，再停服务备份；**禁止在 `-journal` 存在时直接拷贝** |
| 元数据 | 时间（UTC RFC3339）、`sha256`、文件大小、`PRAGMA user_version`、`integrity_check`、二进制版本、**主密钥来源标识**（`env:OOB_MASTER_KEY` / `keychain:oob-m1/master`）——**绝不记录密钥值** |
| 保留周期 | 每日 1 份保留 7 天；每次重大变更（迁移 / 升级）前后各 1 份保留 30 天；M1 单机工具可人工执行或本机计划任务 |
| 恢复演练 | 每月一次：测试目录用 `seed/dev_seed.sql` 演练「备份 -> 恢复 -> 启动解密自检 -> 验证 SQL」，确认备份可用 |

### 9.2 恢复步骤与配对铁律

1. 停服务；2. **恢复同一把主密钥**（按来源标识，不打印值）；3. 校验备份 `sha256` 并放回目标路径 `0600`；4. 启动，观察 stdout 启动自检与 `/health` 的 `db` / `key` 状态枚举；5. 跑 §10.9 验证 SQL；6. 若 `key=mismatch` / 启动被拒 -> **fail-closed 是预期行为**，禁止删改密文绕过，回到步骤 2 核对密钥。

> **铁律（架构 §13.3 / A-02/A-03）**：**数据库备份 / 回滚必须与主密钥配对执行**。单独替换其一 → 启动解密自检失败 → fail-closed 拒绝启动。备份记录密钥**来源标识**，绝不记录密钥**值**。替换 exe **不动 `.db`**。

### 9.3 已知限制

**CSV 导出不含口令（A-08/A-09），故 CSV 备份不能恢复凭据**，只能恢复台账字段；误删 / 导入污染后凭据必须重新录入（PRD §数据补救）。此限制须写入运维手册并在回滚演练中验证。物理删除不可恢复（A-10），唯一可恢复凭据的手段是 `.db` 备份 + 同一把主密钥。

---

## 10. 数据库变更专用门禁 10 项（HARD_GATES，一项不少）

> 适用变更：**M1 首次建库，`user_version 0 -> 1`**。以下 10 项按 `HARD_GATES.md`「数据库变更专用门禁」逐项给出。

### ① 变更目的

为 M1「基础与连接中心」建立唯一主实体 `assets` 的持久化结构，支撑：资产 CRUD、CSV 导入/导出闭环与幂等重导、手动 TCP 探活三态写回、仪表盘统计（总数 / **分组数** / 协议分布 / 探活分布）。同时落实安全基线：口令只写不读、密文自带 `OOBAGE1` 版本头、`bmc_ip` 由 DB 唯一约束兜底并发、`password_enc` 禁索引、repo 显式列白名单投影、数据库与主密钥配对回退。

### ② 影响表 / 字段 / 索引 / 约束

| 类别 | 明细 |
|---|---|
| 表 | **新增** `assets`（1 张，14 列）；无删除表、无重命名表 |
| 字段 | 14 列全新建；其中 `password_enc` 为只读密文列、`asset_group` 为 `group` 保留字避让后的物理列名；**不建 `password` 明文列** |
| 约束 | 1 个 `INTEGER PRIMARY KEY AUTOINCREMENT`；1 个表级 `UNIQUE(bmc_ip)`；10 个命名 CHECK（name / protocol / vendor / username / password_enc 版本族 / asset_group / tags / port / probe_status 共 9 项 + 见 DDL）；6 个 NOT NULL；1 个 `DEFAULT '未探测'`；**无外键**（单表） |
| 索引 | 1 个 UNIQUE 自动索引 `sqlite_autoindex_assets_1`；4 个显式普通索引 `idx_assets_asset_group` / `idx_assets_protocol` / `idx_assets_probe_status` / `idx_assets_updated_at(updated_at DESC, id DESC)`；**`password_enc` 零索引** |
| 其他对象 | 无触发器、无视图、无全文索引、无存储过程 |
| 版本 | `PRAGMA user_version` 0 -> 1 |
| 初始数据 | **无业务种子数据**（空库启动，AC-09 空库引导态由 UI 承担；且不得含真实 BMC 地址 / 真实口令）。测试种子另置 `sql/seed/dev_seed.sql`，仅测试库可用 |

### ③ 兼容性分析（含密文版本标识、旧库升级路径）

| 维度 | 分析 |
|---|---|
| **密文版本标识** | 格式 `OOBAGE1:<b64url(salt16)>:<b64url(age_ciphertext_binary)>` 自带版本头。DB CHECK 只校验版本**族**前缀 `substr(password_enc,1,6)='OOBAGE'`，**不锁死 v1**；未来 bump 到 `OOBAGE2` 时无需改表、无需迁移，`internal/cred` 按前缀分派解密实现即可。若误锁 `OOBAGE1` 反而会挡住 v2 写入 |
| **旧库升级路径** | 【假设】M1 之前无存量库（全新项目），`user_version=0` 即空库，首次启动由 `migrate.go` 执行 `001_init.up.sql`。**未来路径**：`1 -> 2`（M5 审计表）等一律走 `migrations/NNN_*.up.sql` + 成对 `.down.sql`；正向迁移**禁止** `ALTER/DROP` `password_enc`、禁止改类型、禁止重建表时漏列、禁止 `UPDATE` 密文；若因其他变更必须重建表，须原样搬运该列并**保持同一把主密钥** |
| **应用兼容性** | CSV 导入固定 9 列 / 导出固定 14 列，`group` ↔ `asset_group` 与 `password` -> `password_enc` 映射只在 CSV 层与 `AssetView` 发生，**物理列名不对外暴露**；`has_credential` 为派生字段，故未来调整密文判定逻辑不影响任何对外契约 |
| **二进制 / 单文件兼容性** | Go 单文件 + `go:embed`，SQL 由 `migrate.go` 内嵌或读取（DEC-01/04，由 #4/#7 最终裁定嵌入方式）；DDL 变更必须**同时**更新 `001_init.up.sql` 与 `database.sql`，并用 `migrations/README.md` §6 的 diff 命令校验一致性 |
| **密钥配对兼容性** | 库内密文与生成它的主密钥**强绑定**；DB 备份 / 回滚 / 迁移必须与主密钥配对，单独替换其一 → 启动解密自检失败 → fail-closed（A-02/A-03） |
| **版本戳回退风险** | `database.sql` 末尾含 `PRAGMA user_version = 1`；**禁止对 `user_version >= 1` 的已上线库重跑**，否则版本戳被强行回退、迁移链断裂 |
| **排序 / 查询兼容性** | 排序白名单 `updated_at | name | bmc_ip`，新增可排序字段须走变更单；复合索引 `(updated_at DESC, id DESC)` 与默认排序一致 |

### ④ 迁移 SQL（幂等）

- 文件：`sql/migrations/001_init.up.sql`（**运行时唯一真源**），`0 -> 1`。
- 结构：`BEGIN IMMEDIATE;` -> `CREATE TABLE IF NOT EXISTS assets (...);` -> 4 × `CREATE INDEX IF NOT EXISTS ...;` -> `PRAGMA user_version = 1;` -> `COMMIT;`。
- 幂等保证：所有 DDL 带 `IF NOT EXISTS`、版本戳为常量赋值、不插入任何业务数据；**重复执行不报错、不重建表、不重复建索引、不产生重复行**。
- 原子性：单事务；任一步失败自动回滚，`user_version` 保持 0，可安全重跑。
- 关键约束：不在事务内切换 `journal_mode`（会报错）；`journal_mode=DELETE` / `busy_timeout=5000` / `foreign_keys=ON` 由运行时 DSN 保证。
- 完整快照：`sql/database.sql`（含库级 PRAGMA 头 + 同一 DDL + 迁移入口说明），用于空库离线初始化与灾备重建。

### ⑤ 成对回滚 SQL

- 文件：`sql/migrations/001_init.down.sql`，`1 -> 0`，**与 ④ 成对**。
- 真实可执行内容（非原则描述）：

```sql
BEGIN IMMEDIATE;
DROP INDEX IF EXISTS idx_assets_updated_at;
DROP INDEX IF EXISTS idx_assets_probe_status;
DROP INDEX IF EXISTS idx_assets_protocol;
DROP INDEX IF EXISTS idx_assets_asset_group;
DROP TABLE  IF EXISTS assets;      -- 自动删除表级 UNIQUE 生成的 sqlite_autoindex_assets_1
PRAGMA user_version = 0;
COMMIT;
```

- 幂等：`IF EXISTS` + 常量赋值，重复执行不报错，`user_version` 恒为 0；回滚后重跑 `001_init.up.sql` 可回到 1。
- **销毁性 / 红线例外说明**：本脚本 DROP 整表、销毁全部密文，是 M1 **唯一**允许「连带删除 `password_enc`」的场景——它是「整体卸载回空库」，不是「变更列」。「正向迁移禁删改 `password_enc`」约束的是 **002+ 升级迁移**。执行前必须：人工确认 + 完成 ⑦ 备份 + 与主密钥配对；库内已有真实密文时**优先用备份恢复**，不要用本脚本。
- 未来 `002` 的 down 应为 `DROP TABLE audit_logs` + 版本戳回退，同样不得触碰 `password_enc`。

### ⑥ 测试数据与测试步骤（**只能用文档保留地址段**）

- 数据：`sql/seed/dev_seed.sql`，8 行，**全部使用 `192.0.2.0/24`（RFC 5737 TEST-NET-1）与 `2001:db8::/32`（RFC 3849）**；**无任何真实 BMC 地址、无任何真实口令、无任何非空 `password_enc`**（避免伪造密文触发启动解密自检 fail-closed）。`username` 用 `demo_*` 占位账号名。
- 覆盖：IPv4 / IPv6 字面量、IPMI / Redfish、`port` 上下界 1 / 65535 与 NULL、三态探活分布、3 个分组 + 1 个未分组（NULL）、多标签 / 单标签 / 无标签、有 / 无 username、默认排序首行可判定。
- 幂等：采用 `INSERT ... SELECT ... WHERE NOT EXISTS (SELECT 1 FROM assets WHERE bmc_ip = ?)`，重复执行不产生重复行，也不吞掉其它约束错误（优于 `INSERT OR IGNORE`）。

**测试步骤**：

| # | 步骤 | 期望 |
|---|---|---|
| 1 | `sqlite3 /tmp/oob-m1-test.db < sql/database.sql` | 无报错；`user_version=1`、`journal_mode=delete`、`integrity_check=ok` |
| 2 | `sqlite3 /tmp/oob-m1-test.db < sql/seed/dev_seed.sql` | 插入 8 行 |
| 3 | 跑 ⑨ 验证 SQL | 全部逐项通过 |
| 4 | 重复执行步骤 1 与步骤 2 各一次 | `COUNT(*)=8`、无重复 `bmc_ip`、索引数不变（幂等） |
| 5 | 负向约束测试（重复 `192.0.2.1`、`protocol='SSH'`、`port=70000`、`probe_status='探测中'`、无版本头密文） | 分别报 `UNIQUE` / 对应 `CHECK` 失败 |
| 6 | `sqlite3 ... < 001_init.down.sql` -> `PRAGMA user_version` | `0`，`assets` 表与全部索引消失 |
| 7 | 重跑 `001_init.up.sql` | `user_version=1`，表结构恢复 |
| 8 | 备份演练：`VACUUM INTO` 或停服务拷贝 -> 记录 `sha256` + 主密钥来源标识 -> 恢复 -> 启动解密自检 | `key=ready`、自检通过、`integrity_check=ok` |
| 9 | CSV 闭环：导出 14 列（核对无口令列、公式注入转义）-> 编辑 -> 再导入（重复 `bmc_ip` 计入 `skip`） | 记录数不变、无口令列、幂等 |
| 10 | 并发重复插入同 `192.0.2.1` 两条 | 一条成功、一条 `UNIQUE constraint failed`（前端双路径锁 + DB 兜底） |

### ⑦ 备份方案（含 WAL 处理、DB 与主密钥配对）

见 §9 与 `sql/README.md` §5。本次变更各阶段强制点：

- **变更前**：停服务 -> 确认 `journal_mode=delete`、无 `-journal` / `-wal` / `-shm` 残留 -> 拷贝 `.db` -> 记录 `sha256` / `user_version` / `integrity_check` / **主密钥来源标识（不记值）** -> 备份文件 `0600`。
- **WAL 处理**：M1 强制 `DELETE` 模式，正常无 `-wal`/`-shm`；若被第三方工具以 WAL 打开过，先 `PRAGMA journal_mode=DELETE;` 清理，或用 `VACUUM INTO` 生成一致性快照；`-journal` 存在时禁止直接拷贝。
- **配对铁律**：备份 / 回滚 / 恢复**必须与主密钥配对**；记录密钥来源标识，**绝不记录密钥值**；单独替换其一 → fail-closed。
- **保留**：变更前 1 份 + 变更后 1 份，保留 30 天；每日 1 份保留 7 天。
- **限制**：CSV 备份**不能恢复凭据**（导出不含口令），只恢复台账字段；凭据须重新录入。

### ⑧ 上线步骤

1. 预检：DB 路径可写、`0600`、无残留 journal/wal、记录当前 `user_version`。
2. 备份：按 ⑦ 执行并记录元数据。
3. 停服务（单进程）。
4. **测试库演练**：独立测试库跑 `001_init.up.sql` + `dev_seed.sql` + ⑨ 验证 SQL + `001_init.down.sql` 回滚，全部通过才继续。
5. 执行迁移：由启动时 `migrate.go` 按 `user_version` 自动执行（推荐）；或 CLI `sqlite3 oob-m1.db < sql/migrations/001_init.up.sql`。
6. 核对主密钥与备份时**同一把**（不重启换密钥；M1 无密钥轮换）。
7. 启动服务，观察 stdout 启动自检（config/key/db/embed）与 `/health` 的 `status/db/key`（仅状态枚举，无敏感值）。
8. 跑 ⑨ 验证 SQL，逐项比对期望值。
9. 冒烟：新增保留地址资产 -> 导出 CSV（14 列、无口令、`= + - @` 前置单引号）-> 再导入核对幂等（`skip`）-> 手动探活核对三态写回 -> 仪表盘核对分组数。
10. 任一步失败 -> 按 ⑩ 恢复，**不得跳过备份直接重试破坏性操作**。

### ⑨ 验证 SQL（可判定）

| # | SQL / 命令 | 通过条件 |
|---|---|---|
| V-01 | `PRAGMA user_version;` | `1` |
| V-02 | `PRAGMA journal_mode;` | `delete` |
| V-03 | `PRAGMA integrity_check;` | `ok` |
| V-04 | `PRAGMA foreign_key_check;` | 空结果 |
| V-05 | `SELECT COUNT(*) FROM pragma_table_info('assets');` | `14` |
| V-06 | `SELECT COUNT(*) FROM pragma_table_info('assets') WHERE name='password';` | `0`（无明文列） |
| V-07 | `SELECT COUNT(*) FROM pragma_table_info('assets') WHERE name='asset_group';` / `WHERE name='group';` | `1` / `0`（保留字避让） |
| V-08 | `SELECT COUNT(*) FROM pragma_index_list('assets') WHERE name LIKE 'idx_assets_%';` | `4` |
| V-09 | `SELECT COUNT(*) FROM pragma_index_list('assets') WHERE "unique"=1 AND origin='u';` | `1`（UNIQUE 自动索引） |
| V-10 | `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='assets' AND COALESCE(sql,'') LIKE '%password_enc%';` | `0`（密文零索引） |
| V-11 | 插入重复 `192.0.2.1` | `UNIQUE constraint failed: assets.bmc_ip` |
| V-12 | 插入 `protocol='SSH'` / `port=70000` / `probe_status='探测中'` / `password_enc='raw'` | 分别 `CHECK constraint failed: ck_assets_protocol` / `ck_assets_port` / `ck_assets_probe_status` / `ck_assets_password_enc_version` |
| V-13 | `SELECT COUNT(*) FROM assets;`（载入种子后） | `8` |
| V-14 | `SELECT COUNT(DISTINCT asset_group) FROM assets WHERE asset_group IS NOT NULL AND trim(asset_group) <> '';` | `3` |
| V-15 | `SELECT protocol,COUNT(*) FROM assets GROUP BY protocol;` / `SELECT probe_status,COUNT(*) FROM assets GROUP BY probe_status;` | `IPMI 4 / Redfish 4`；`可达 3 / 不可达 2 / 未探测 3` |
| V-16 | `SELECT id FROM assets ORDER BY updated_at DESC, id DESC LIMIT 1;` | `8` |
| V-17 | `SELECT COUNT(*) FROM assets WHERE password_enc IS NOT NULL AND password_enc <> '';` | `0`（种子无伪造密文） |
| V-18 | `SELECT id,name,bmc_ip,protocol,vendor,username,asset_group,tags,port,probe_status,last_probe_at,created_at,updated_at,CASE WHEN password_enc IS NOT NULL AND password_enc<>'' THEN 1 ELSE 0 END AS has_credential FROM assets ...` | 结果列**不含** `password_enc` 本身，仅含派生 `has_credential` |
| V-19 | 重复执行 `database.sql` + `dev_seed.sql` 两次后 `SELECT COUNT(*) FROM (SELECT bmc_ip FROM assets GROUP BY bmc_ip HAVING COUNT(*)>1);` | `0`（幂等） |
| V-20 | 执行 `001_init.down.sql` 后 `PRAGMA user_version;` / `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='assets';` | `0` / `0`；再 up 后回到 `1` |

> 全部命令可在 `sql/README.md` §7 直接复制执行。**实测结论**：结构 / 约束 / 索引 / 幂等 / 回滚类验证（V-01~V-20 对应的 SQL 语义）已在 Python sqlite3 3.53.1 与 modernc.org/sqlite v1.29.10 下全数通过（§12.1）；尚未验证的是 Go 业务层对这些 SQL 的封装（repo / cred / CSV / Web），由 #7 / #9 / #10 回填。

### ⑩ 失败后的恢复策略

| 失败场景 | 恢复动作 | 补偿 |
|---|---|---|
| 迁移事务中途失败（DDL 报错 / 磁盘满 / `SQLITE_BUSY`） | 单事务自动回滚，`user_version` 保持 0 / 原值；排查后重跑 `001_init.up.sql`（幂等） | 无需人工修数据；脱敏错误 T-22 + 用户重试（BR-17） |
| 迁移后启动解密自检失败（`key=mismatch`） | **fail-closed 是预期行为**；禁止删改 / 清空 `password_enc` 绕过；恢复**同一把**主密钥后重启 | 仍失败 -> 按 ⑦ 恢复 `.db` 备份（配对密钥） |
| 备份文件损坏 / `sha256` 不符 | 换用上一份备份 + **对应的**主密钥来源标识 | 定期恢复演练保证备份可用 |
| 版本戳被误回退（重跑 `database.sql` 导致 `user_version` 与实际 schema 不符） | 人工核对 `sqlite_master` 与迁移清单；**禁止盲目重跑 up**（可能重复建对象 / 校验失败）；优先恢复到备份 | 必要时 `PRAGMA user_version = <正确值>;` 由人工显式校正（须记录变更单） |
| 升级到 002 后失败 | 逆序执行 `002_add_audit_logs.down.sql` 回到 1；**不得 DROP 含 `password_enc` 的列** | 回到 M1 基线后重跑验证 SQL |
| 误删 / CSV 导入污染 | 用回滚前导出的 CSV 重新导入（BR-12 幂等，不产生重复）；**CSV 不含口令，凭据须重新录入** | 有 `.db` 备份时优先整库恢复（可保住凭据） |
| 磁盘满 / 写锁竞争 | 事务回滚，返回脱敏错误；清理磁盘 / 等待后重试（幂等兜底） | 探活批量失败隔离，单条失败记 `不可达` 不中断 |
| 回滚脚本误执行（销毁性） | 立即停止服务，保全现场，用 ⑦ 的变更前备份恢复 `.db` + 配对密钥 | 物理删除不可恢复，故「先备份」是硬前提 |

---

## 11. 严格模式 6 项通用门禁（HARD_GATES）

### 11.1 风险清单

| 编号 | 风险 | 影响范围 | 触发条件 | 严重度 | 缓解措施 | 责任方 |
|---|---|---|---|---|---|---|
| **DM-01** | 数据库与主密钥错配（备份/回滚只换其一） | 全量历史凭据永久不可解 | 灾备恢复、版本回退、换机部署 | **高** | 配对执行；备份只记密钥**来源标识**不记值；启动解密自检失败 fail-closed，禁止删改密文绕过 | #7 / 运维 |
| **DM-02** | `password_enc` 被 `SELECT *` / 索引 / 日志 / 导出 / 错误 / 堆栈带出 | 全量凭据泄露、离线爆破 | repo 图省事、调试日志、崩溃堆栈 | **高** | 显式列白名单投影 + `AssetView` 无该字段 + 禁索引 + 脱敏清单（架构 §14.2）+ #10 静态扫描 AC-12/18/19 | #7 / #10 |
| **DM-03** | `bmc_ip` 唯一约束缺失 / 被绕过 | 重复资产、CSV 幂等失效、并发脏数据 | 建表漏 `UNIQUE`、应用层只判重不落约束 | **高** | 表级 `CONSTRAINT uq_assets_bmc_ip UNIQUE` + 验证 V-09/V-11 + 捕获约束错误转 T-03/`skip` | #5 / #7 |
| **DM-04** | 正向迁移删改 `password_enc` 列 | 历史密文丢失 / 密钥错配 | M2+ 重建表、误用 `ALTER TABLE DROP COLUMN` | **高** | 迁移红线写入 `migrations/README.md`；002+ 只新增表；重建表须原样搬运该列 | #7 / 后续变更单 |
| **DM-05** | `user_version` 被 `database.sql` 重跑回退 | 迁移链断裂、后续迁移跳过或重复 | 对已上线库直接重跑快照 | 中 | 文档/README 明令禁止；`migrate.go` 按版本递增执行；启动时 `current > target` fail-closed | #7 |
| **DM-06** | `group` 保留字未改名导致 DDL 失败或拼接 SQL 报错 | 建库失败 / SQL 注入面 | 使用 `group` 作物理列名 | 中 | 物理列 `asset_group`；验证 V-07；CSV 层映射 | #5 |
| **DM-07** | 前后 `%` LIKE / `GROUP BY` 聚合导致全表扫描 | 列表与仪表盘变慢 | 数据量增长 | 低（M1 ≤10000 行） | M1 接受；§4.2 给出 M2+ 优化路径（FTS5 须排除密文 / 关联表 / 物化统计） | #7 |
| **DM-08** | 时间字段误用 `DEFAULT CURRENT_TIMESTAMP` | 非 RFC3339、CSV 直出不一致、排序错乱 | 图省事给默认 | 中 | §3.5 裁定 1；不设默认值，由 store 显式传 UTC RFC3339；验证 V-18 输出格式 | #7 |
| **DM-09** | 测试种子含非空 `password_enc` | 启动解密自检失败、服务拒绝启动 | 伪造密文做种子 | 中 | 种子全部 NULL；「已设置」分支只允许事务内插入并立即 ROLLBACK（`dev_seed.sql` 文末示例） | #9 |
| **DM-10** | 物理删除不可恢复 / CSV 备份不含口令 | 误删后凭据永久丢失 | 误操作、导入污染 | 中 | 二次确认；以 `.db` 备份 + 配对密钥为唯一可恢复凭据手段；限制写入手册并演练 | 运维 / #9 |
| **DM-11** | 迁移不在事务内 / 半途失败留下不一致 schema | 库处于中间态 | 手写迁移脚本 | 中 | 每个 up/down 单事务 `BEGIN IMMEDIATE ... COMMIT`，失败自动回滚 | #7 |
| **DM-12** | `001_init.down.sql` 销毁全部密文且不可逆 | 全库数据丢失 | 误执行回滚脚本 | **高** | 脚本头部人工确认清单 + 先备份 + 配对密钥；真实密文库优先用备份恢复 | 运维 |
| **DM-13** | CSV 14 列导出与 9 列导入表头不匹配 | 「导出→编辑→再导入」闭环断裂 | 导入层逐字表头校验 | 中 | §5.5 路径 A（按列名取值 + 必需列集合）/ 路径 B（额外提供 9 列模板） | #6 / #7 / #9 |

### 11.2 测试用例（正常 / 边界 / 异常 / 权限 / 并发重复）

| 编号 | 类型 | 场景 | 步骤 | 期望（可判定） |
|---|---|---|---|---|
| TC-D01 | 正常 | 空库初始化 | 执行 `database.sql` | `user_version=1`、14 列、4 普通索引、1 UNIQUE、`integrity_check=ok` |
| TC-D02 | 正常 | 新增资产 | 插入保留地址 `192.0.2.10` 全字段 | `probe_status='未探测'`、`last_probe_at=NULL`、`has_credential=0` |
| TC-D03 | 正常 | 探活三态写回 | 手动探活成功 / 失败 | status 变 `可达` / `不可达`，`last_probe_at` 为 UTC RFC3339，`updated_at` **不变**（§3.5 裁定 4） |
| TC-D04 | 正常 | 编辑资产 | 改 name / tags，不改口令 | `updated_at` 刷新；`probe_status` / `created_at` 不变；`password_enc` 保持 |
| TC-D05 | 正常 | 仪表盘统计 | 载入 `dev_seed.sql` | 总数 8、分组数 3、IPMI 4/Redfish 4、可达 3/不可达 2/未探测 3 |
| TC-D06 | 正常 | CSV 导出 | 导出全部 | 固定 14 列、无 `password`/`password_enc`、`= + - @` 开头值前置单引号 |
| TC-D07 | 边界 | `port` 边界 | 分别存 1 / 65535 / NULL | 均通过 CHECK；NULL 时探活按协议推导 443/623 **不回写 `port`** |
| TC-D08 | 边界 | 字符串上界 | `name`=64、`vendor`=64、`asset_group`=64、10 个 32 字符标签 | 全部通过；第 65 字符 / 第 11 个标签被 V-01/05/08/09 拒绝 |
| TC-D09 | 边界 | IPv6 字面量 | 存 `2001:db8::1` | 通过 V-02 并可保存、可探活定位 |
| TC-D10 | 边界 | 空分组 / 空标签 | `asset_group=NULL`、`tags=NULL` | 分组数统计不计 NULL；筛选不报错 |
| TC-D11 | 异常 | 重复 `bmc_ip` | 插入已存在 `192.0.2.1` | `UNIQUE constraint failed: assets.bmc_ip`，转 T-03 |
| TC-D12 | 异常 | 非法枚举 / 端口 / 状态 | `SSH` / `70000` / `探测中` | 对应 CHECK 失败，事务回滚，无脏行 |
| TC-D13 | 异常 | 密文无版本头 | `password_enc='raw-cipher'` | `CHECK constraint failed: ck_assets_password_enc_version` |
| TC-D14 | 异常 | 迁移中途失败 | 模拟 DDL 报错 | 事务回滚，`user_version` 不变，重跑幂等成功 |
| TC-D15 | 异常 | 密钥错配 | 用错主密钥启动（库内有密文） | 启动解密自检失败 -> **fail-closed 拒绝启动**，不删不改密文 |
| TC-D16 | 权限 | 只读字段篡改 | 写请求携带 `id`/`created_at`/`probe_status`/`password_enc` | V-12 静默忽略，原值不变，不报错 |
| TC-D17 | 权限 | 口令脱敏 | 抓取所有 API / 页面 / CSV / 日志 / 错误 / health / 堆栈 | 不出现 `password` / `password_enc` 字段及其值；仅 `has_credential` |
| TC-D18 | 权限 | `SELECT *` 扫描 | 静态扫描 `asset_repo.go` | 无 `SELECT *` 直接映射对外模型；仅显式列白名单 |
| TC-D19 | 权限 | username 脱敏 | 检索 stdout 日志 | 不出现任何 `username` 值（架构 §14.2） |
| TC-D20 | 并发重复 | 并发新增同 `bmc_ip` | 两条连接同时插入 `192.0.2.1` | 1 成功 / 1 `UNIQUE` 失败；无重复行 |
| TC-D21 | 并发重复 | CSV 重复导入 | 同一 CSV 连导两次 | 第二次全部 `skip`，`COUNT(*)` 不变（BR-12 幂等） |
| TC-D22 | 并发重复 | 重复执行迁移 / 种子 | 各执行两次 | 无报错、无重复对象 / 行，`user_version=1` |
| TC-D23 | 回滚 | 001 down -> up | 执行 down 再 up | `user_version` 0 -> 1，表与索引完整恢复 |
| TC-D24 | 备份 | 配对恢复 | 备份 `.db` + 记录密钥来源 -> 恢复 | 启动自检 `key=ready`，`integrity_check=ok`；换密钥则 fail-closed |

### 11.3 回滚方案（四层 + 数据库配对）

| 层 | 回退方式 | 关键点 |
|---|---|---|
| 代码 | 版本库回退到上一提交，重新 `build.sh` 出旧二进制 | 单文件、无数据库对象随代码走 |
| **数据库 + 主密钥（必须配对）** | 执行 `migrations/001_init.down.sql`（`1 -> 0`）或恢复 `.db` 备份；**同时恢复同一把** `OOB_MASTER_KEY` / 密钥链条目 | 单独替换其一 -> 启动自检失败 fail-closed；回滚前备份 `.db` + 记录密钥**来源标识**（不记值）；AC-17 即验证此风险 |
| 配置 | 会话级环境变量，关闭终端即失效 | 不改系统 PATH / 注册表 |
| 静态资源镜像 / 依赖 | 删除镜像后重跑 `sync_static`；依赖回退 `go.mod` 固定版本 | 镜像为 GENERATED，删除不丢真源 |
| 发布包 | 上一版本 exe 覆盖（Windows 先停进程） | **替换 exe 不动 `.db`**，避免触发密钥错配 |

- 销毁性回滚（`001_init.down.sql`）必须人工确认 + 先备份 + 配对密钥；库内有真实密文时优先用备份恢复。
- `002+` 回滚逆序执行对应 `.down.sql`，**禁止 DROP `password_enc` 列**。
- 回滚后必须重跑 §10.9 验证 SQL 与启动解密自检。

### 11.4 可判定验收标准

| 编号 | 检查项 | 判定方式 | 通过条件 |
|---|---|---|---|
| AC-D01 | 快照可执行且幂等 | 空库执行 `database.sql` 两次 | 无报错；对象数不变 |
| AC-D02 | 版本戳正确 | `PRAGMA user_version;` | `1`；down 后 `0`；再 up 后 `1` |
| AC-D03 | 表结构合规 | `pragma_table_info('assets')` | 14 列；无 `password` 列；有 `asset_group` 无 `group` |
| AC-D04 | 唯一约束存在 | `pragma_index_list('assets')` | `"unique"=1 AND origin='u'` 计数 `1` |
| AC-D05 | 密文零索引 | `sqlite_master` 检索 | 计数 `0` |
| AC-D06 | 索引数量 | `name LIKE 'idx_assets_%'` | `4` |
| AC-D07 | CHECK 生效 | §10.9 V-12 五条负向插入 | 全部报对应 `CHECK` / `UNIQUE` 失败 |
| AC-D08 | 无明文 / 无密文外泄 | 扫描 API / 页面 / CSV / 日志 / 错误 / health / 堆栈 | 不出现 `password` / `password_enc` 字段及其值；仅 `has_credential` |
| AC-D09 | 无 `SELECT *` | 静态扫描 `asset_repo.go` | 0 处直接映射对外模型 |
| AC-D10 | 排序白名单 | 注入 `sort=password_enc` / `sort=name;DROP` | 回退默认排序，不报错、不执行注入 |
| AC-D11 | 幂等重导 | 同一 CSV 连导两次 | 第二次全 `skip`，记录数不变 |
| AC-D12 | 仪表盘口径 | 载入种子跑统计 SQL | 总数 8 / 分组数 3 / 协议 4+4 / 状态 3+2+3 |
| AC-D13 | 探活不回写只读字段 | 探活前后比对 | `port` / `updated_at` / `created_at` 不变 |
| AC-D14 | 迁移成对 | 检查 `migrations/` | 每个 `.up.sql` 有同名 `.down.sql`；down 可真实执行 |
| AC-D15 | 备份配对 | 恢复演练 | 同密钥自检通过；换密钥 fail-closed |
| AC-D16 | 时区格式 | 抽样 `created_at` / `updated_at` / `last_probe_at` | 全部匹配 UTC RFC3339（`...Z`） |
| AC-D17 | 无真实数据 | 检索所有 SQL / 文档 | 无真实 BMC 地址、无真实口令、无真实密文、无密钥值 |

### 11.5 日志与监控点（承接架构 §14.2，仅 stdout、不落盘）

| 监控点 | 记录内容（脱敏） | 判定 / 排查入口 |
|---|---|---|
| 启动自检 | `config/key/db/embed` 各阶段结果、`user_version`、迁移执行结果 | `key=ready` / `db=ready`；失败即 fail-closed 不监听 |
| 迁移 | 迁移开始 / 结束、`from_version` -> `to_version`、耗时、错误 `code` | 版本戳与预期不符即告警 |
| 唯一约束冲突 | `code=E-DB`、`action=create/import`、`result=fail`、**不含字段值** | 统计 `UNIQUE` 冲突次数，判断并发 / 重复导入 |
| `SQLITE_BUSY` / 写锁 | `code=E-DB`、`duration_ms`、`result=fail` | 检查是否有多连接 / 未停服务 |
| CHECK 约束失败 | `code=E-DB`、`action`、**不含输入值** | 排查校验层是否漏校验 |
| 启动解密自检失败 | `code=E-CRYPTO`、`key=mismatch`（仅状态枚举） | **禁止输出密文 / 密钥 / 明文**；fail-closed |
| CSV 导入汇总 | 总 / 成功 / 跳过 / 失败计数、失败行**行号 + 原因编码**（不含字段值） | 核对幂等与逐行容错 |
| 探活汇总 | 可达 / 不可达计数、超时计数（不含目标值以外的用户输入） | 探活失败隔离验证 |
| 备份 / 恢复 | 备份时间、`sha256`、`user_version`、**密钥来源标识** | 绝不记录密钥值 / DB 文件路径（架构 §14.2 禁列） |

> 脱敏字段清单（禁出现在任何日志 / 错误 / API / CSV / health / 堆栈）：`OOB_MASTER_KEY`、临时密钥、argon2 KEK、age passphrase、`password` 明文、`password_enc` 密文、**`username` 值**、CSRF token、完整请求体、CSV 失败行字段值、Cookie/Header、DB 文件路径。M1 日志仅 stdout，不落盘、不接 APM；由 #9 用 grep 统计 stdout 判定。

### 11.6 失败处理与补偿

| 场景 | 处理 | 补偿机制 |
|---|---|---|
| 写入失败 / 磁盘满 / 并发锁 | 事务回滚，返回脱敏错误 T-22（不回显输入值） | 用户重试（BR-17 幂等兜底）；必要时从备份恢复 |
| CSV 导入部分行失败 | 逐行容错：有效行入库、失败行跳过并记录「行号 + 原因编码」，报告不含字段值 | 按报告修正 CSV 后重导，BR-12 幂等保证不重复入库 |
| 探活单条超时 / 失败 | 记 `不可达`，失败隔离不中断批量；并发上限 16、2s 超时 | 用户手动重探；无自动重试 |
| 迁移失败 | 单事务自动回滚，版本戳不变 | 排查后重跑（幂等） |
| 密钥错配 / 自检失败 | fail-closed 拒绝启动，不删不改密文 | 恢复同一把主密钥；仍失败则恢复 `.db` 备份（配对密钥） |
| 物理删除误操作 | 不可恢复（A-10） | 以 `.db` 备份 + 配对密钥恢复；CSV 只能恢复台账、凭据须重新录入 |
| 回滚脚本误执行 | 停服务、保全现场 | 用变更前备份恢复；禁止再执行任何破坏性 SQL |
| 重复提交 / 重复导入 | 前端提交中禁用按钮 + 后端 `UNIQUE` 兜底 + 导入 `skip` 首行胜出 | 返回 T-03 / T-41；计数不变 |

---

## 12. 交付物清单与验证状态

| # | 路径 | 内容 | 状态 |
|---|---|---|---|
| 1 | `project/sql/database.sql` | 完整可执行快照：库级 PRAGMA + DDL + 4 索引 + `user_version=1` + 初始数据声明 + 迁移入口说明 | 已落盘 |
| 2 | `project/sql/migrations/001_init.up.sql` | 运行时 DDL 唯一真源，0 -> 1，幂等单事务 | 已落盘 |
| 3 | `project/sql/migrations/001_init.down.sql` | 成对回滚，1 -> 0，真实可执行（DROP + 版本回退） | 已落盘 |
| 4 | `project/sql/migrations/README.md` | 版本规则、迁移清单、migrate.go 逻辑、红线、一致性校验命令 | 已落盘 |
| 5 | `project/sql/seed/dev_seed.sql` | 测试种子（仅 192.0.2.x / 2001:db8::/32，无真实口令 / 密文），幂等 | 已落盘 |
| 6 | `project/sql/README.md` | 操作手册：执行顺序、连接串、备份 / 回滚 / 上线 / 验证 / 红线速查 | 已落盘 |
| 7 | `project/docs/04_m1_data_model.md`（本文） | 建模文档 + 10 项变更门禁 + 6 项通用门禁 | 已落盘 |

### 12.1 实际验证记录（本次建模已执行）

| # | 环境 | 探针 | 结果 |
|---|---|---|---|
| R-1 | Python 3.13.14 + 内置 `sqlite3`（SQLite **3.53.1**） | `E:/WorkBuddy/2026-11-11-22-17-40/.tools/_probe/verify_m1_db.py`（临时探针，非业务代码、不属交付物） | **43 项全通过**：快照可执行、`user_version=1`、`journal_mode=delete`、`integrity_check=ok`、14 列 / 无 `password` 列 / `asset_group` 避让、4 普通索引 + 1 UNIQUE、`password_enc` 零索引、种子 8 行 / 分组数 3 / 协议 4+4 / 状态 3+2+3 / 默认排序首行 id=8 / UTC RFC3339、显式投影不含密文、6 条负向约束全部命中且无脏行、幂等、`OOBAGE2` 版本族兼容、down 0 -> up 1 完整回滚 |
| R-2 | **Go 1.22.5 + modernc.org/sqlite v1.29.10 + `CGO_ENABLED=0`**（ops 准备的自包含工具链，`GOPROXY=off` 离线缓存） | `.tools/_probe/dbverify/main.go` | **41 项全通过**：DSN 三项 PRAGMA（delete / 5000 / foreign_keys=1）、`database.sql` **多语句整体 Exec 成功**（证实「事务内 `PRAGMA user_version`」假设）、14 列 / 索引 / 密文零索引、种子统计、5 条负向约束（错误码 `2067` UNIQUE / `275` CHECK，约束名可定位）、幂等、`OOBAGE2` 兼容、`001_init.down.sql` / `up.sql` 整体 Exec 与版本回退 |
| R-3 | Python `sqlite3` | `VACUUM INTO` 单独验证 | **通过**：备份副本 `user_version=1`、`integrity_check=ok`、8 行、14 列，文件 40960 字节 |
| R-4 | 文本比对 | `migrations/README.md` §6 的 `sed + diff` 命令 | **通过**：`database.sql` 与 `001_init.up.sql` 的 DDL 语句块 52 行逐字一致 |

> 上述探针位于 `.tools/_probe/`（工具区，随 `.tools` 删除即完全回滚），**不是交付物、不写入 `project/`**；#9 可直接复用 `verify_m1_db.py` 与 `dbverify/main.go` 作为回归基线。

### 12.2 仍待验证（明确标注「未实际验证」）

| 范围 | 责任 |
|---|---|
| `migrate.go` 版本循环 / `go:embed` 加载方式 / 启动 `current>target` fail-closed | #7 |
| repo 层显式列白名单投影、排序字段白名单映射、参数化查询、CSV 导入逐行容错与 `skip`、公式注入转义 | #7 / #9 |
| `internal/cred` argon2id + age 加解密、`OOBAGE1` 精确格式、**启动解密自检与 `key=mismatch` fail-closed** | #7 / #10 |
| CSV 导出→编辑→再导入闭环（§5.5 路径 A/B）、幂等重导端到端 | #6 / #7 / #9 |
| Web 层（Host 白名单 / CSRF / GET 写守卫 / 只读字段静默忽略 / 脱敏日志） | #8 / #9 / #10 |
| 人工备份恢复演练（停服务 -> 拷贝 -> 配对主密钥 -> 启动自检）、WAL 残留清理、`0600` 权限 | #9 / 运维 |
| 并发双连接重复插入（`SetMaxOpenConns(1)` 下的实际行为） | #9 |

**结论**：DDL 与迁移 SQL 已在目标驱动下实测可执行、可回滚、幂等；本文产物可交付 #6 / #7 直接使用，无需等待进一步 SQL 层验证。

---

## 13. 给下游的输入摘要

| 对象 | 必须继承的约定 |
|---|---|
| **#6 接口契约（architect）** | 只读字段清单（V-12 静默忽略）；导出固定 14 列 / 导入必需 9 列及 §5.5 闭环张力（推荐按列名取值）；排序白名单 `updated_at\|name\|bmc_ip` + `asc\|desc`、默认 `updated_at DESC, id DESC`、`size<=100`；`has_credential` 为唯一对外凭据标记；探活仅 `POST`；幂等键 = `bmc_ip` 业务唯一键（无 `Idempotency-Key`） |
| **#7 后端实现（backend-engineer）** | `001_init.up.sql` 为 DDL 唯一真源；运行时 DSN 三项 PRAGMA + `SetMaxOpenConns(1)`；`migrate.go` 按 `user_version` 升序执行、失败回滚、`current>target` fail-closed；repo 显式列白名单投影禁 `SELECT *`；排序白名单常量映射 + 值参数化；时间显式 UTC RFC3339；探活 UPDATE 不触碰 `updated_at`；CSV 按列名取值、`group`↔`asset_group`、公式注入转义在 CSV 层；捕获 `UNIQUE` 转 T-03 / `skip`；密文格式与版本头由 `internal/cred` 实现 |
| **#9 联调验收（qa-engineer）** | §10.9 二十条验证 SQL、§11.2 二十四条测试用例、§11.4 十七条验收标准、`sql/seed/dev_seed.sql` 幂等种子；务必覆盖 AC-17（换密钥 fail-closed）与 CSV 闭环幂等 |
| **#10 安全门禁（security-engineer）** | 密文零索引（V-10）、无明文列（V-06）、无 `SELECT *`、脱敏清单（含 `username` 值与 DB 文件路径）、排序白名单注入测试、迁移禁删改 `password_enc`、备份只记密钥来源标识 |
| **team-lead / 运维** | 数据库回滚必须与主密钥配对；`database.sql` 禁止重跑已上线库；CSV 备份不能恢复凭据；`001_init.down.sql` 为销毁性需人工确认 |

---

## 14. 待确认项（非阻塞，无异议按本文默认执行）

| 编号 | 事项 | 本文默认 | 影响 |
|---|---|---|---|
| Q-DM-01 | 探活写回是否刷新 `updated_at` | **不刷新**（`updated_at` 只表示台账编辑时间，探活由 `last_probe_at` 单独记录） | 纯实现口径；若改为刷新只需在探活 UPDATE 追加一列，**不改表结构、不需迁移** |
| Q-DM-02 | CSV 导入表头校验口径（14 列导出文件能否直接再导入） | **路径 A**：必需列集合固定 9 列 + 允许额外只读列、按列名取值（V-12 忽略） | 不改冻结基线 9 列必需集合、不改表结构；路径 B 备选（额外提供 9 列模板端点） |
| Q-DM-03 | `idx_assets_updated_at` 用复合 `(updated_at DESC, id DESC)` | 采用（对架构单列索引的等价增强，索引名与数量不变） | 退化为单列功能等价，仅大表排序性能差异 |
| Q-DM-04 | 迁移 SQL 的运行时加载方式（`go:embed` 内嵌 vs 读文件） | 由 #4/#7 按 DEC-01/DEC-04 最终裁定；本文要求「单文件构建不依赖运行时外部路径」 | 不改 DDL 内容 |
| Q-DM-05 | `audit_logs` `actor` 列级语义 / 列集 | **已由 security-engineer 在 M5 安全预评审锁定**（见 §8：枚举 `unauthenticated-local`/`session`/`service`/`system` + `actor_id` + `op`/`target_kind`/`target_id`/`result`/`detail_masked`，三条硬规则） | 表名 `audit_logs`、保留周期（建议 180 天滚动）仍待 M5 拍板；M1 不建表、不落 SQL 文件、不占 `user_version` |

> 以上均为实现口径细化，**不推翻任何冻结基线、不需要反问主理人、不产生表结构变更**；若相关成员有不同裁定，以主理人转达的最终口径为准，本文产物无需重做（DDL 不受影响）。
