# M3 Redfish 模块 · 数据模型评估（17_m3_data_model）· v1.0

> 阶段：M3（Redfish 模块）　|　评估角色：数据建模师（库清源）
> 依据基线：M1（`04_m1_data_model.md` / `001_init.up.sql` / `internal/store/*`）、M2（`11_m2_architecture.md` / `internal/ipmi/service.go`）、源方案 `00_source_plan.md` §7.3
> 风格与 M1 / M2 对齐；**本文只做数据模型裁定与草案，不修改任何代码、不修改任何 SQL 文件**（遵照任务要求）。
> 执行模式：**标准评估模式**（M3 裁定为零 schema 变更，故不触发数据库变更 10 项门禁；若采纳末尾「可选缓存预案」，则按 §9 走门禁）。

---

## 0. 依据、输入与边界声明

### 0.1 关键既有事实（已从代码与文档核验）

| 事实 | 来源 | 对 M3 的含义 |
|---|---|---|
| `assets` 表已含 `protocol CHECK IN ('IPMI','Redfish')` 枚举 | `001_init.up.sql`、`04_m1_data_model.md` §3.3 | **Redfish 资产 = `protocol='Redfish'` 的一行**，无需新表/新枚举 |
| 凭据以 `password_enc`（age 信封密文，`OOBAGE1:` 版本头）存储，属 `assets` 只读列；`AssetView` 不含该列 | `asset_repo.go` `selectCols` / `AssetView` | Redfish 凭据**直接复用** `password_enc`，与 IPMI 同源 |
| 内部只读投影 `store.CredentialOf(db, id) → (username, passwordEnc, found, err)` | `asset_repo.go:238` | Redfish 连接构造可直接复用，**绝不进入 web/AssetView** |
| M2 零 schema 变更（`DEC-M2-04`）：SOL 会话为进程级内存态 `Service.sessions map[int64]*solSession`，全局上限 4、空闲 30min `AfterFunc` 清理、`CloseAll()` 退出释放 | `11_m2_architecture.md` §6、§3.3；`ipmi/service.go` | M3 内存态结构**照此镜像**，保持一致性 |
| `migrate.go` 当前硬编码 `initMigrationFile = "migrations/001_init.up.sql"`、`target=1`；`sync_static.sh` 仅同步 `001_init.up.sql` | `migrate.go:16`；`sync_static.sh:21-22` | 任何新增迁移都需同步改这两处（见 §6） |
| M5 计划在 `002_add_audit_logs`（`user_version 1→2`）加审计表 | `migrations/README.md` §2、`04_m1_data_model.md` §8 | M3 新增表若发生，版本号须与 M5 协调（见 §5.4 / §9） |

### 0.2 边界声明

- **本文不推翻 M1 冻结基线**（A-01~A-12）、不推翻 M2 决策（DEC-M2-01~07）。
- 不设计 API 端点与返回体（属架构/接口阶段）。
- 不写 Go 业务代码；仅给出**内存态结构体草案**与**可选缓存表的 SQL/store 草案**供下游参考。
- 不含任何真实 BMC 地址 / 真实口令 / 真实密文 / 主密钥值。

---

## 1. 结论速览（核心裁决）

| # | 评估项 | 裁定 | 一句话理由 |
|---|---|---|---|
| **R-01** | M3 是否需要新增 SQLite 表 / 字段 | **否（基线）** | 全部 Redfish 能力可由「复用 `assets` 表 + 内存态会话 + 按需实时读 BMC」覆盖 |
| **R-02** | 资产侧 | **直接复用 `assets`**，协议置 `Redfish`，凭据复用 `password_enc` | 表已支持该枚举；凭据通道与 IPMI 同源，零改造 |
| **R-03** | 虚拟介质挂载会话 | **内存态**（仿 M2 SOL `sessions` map） | 进程级、全局上限、退出释放；BMC 侧挂载状态是权威源，重启用实时读，持久化只会引入陈旧态 |
| **R-04** | 库存清点 / 事件日志缓存 | **基线不落库**（按需实时读 + 前端展示） | 数据量小、实时性要求高、落库带来陈旧态与敏感字段入库风险；如需缓存，§5 给出可选表设计 |
| **R-05** | 其他 Redfish 专属字段（root 路径 / ISO 源 / Profile） | **不入库** | 根路径恒为 `/redfish/v1`；ISO 源是挂载入参；厂商差异由 M5 的 YAML Profile 承载，非 DB 列 |
| **R-06** | `PRAGMA user_version` 是否 bump | **不 bump（保持 1）** | 无 schema 变更；与 M2（DEC-M2-04）一致 |

> **核心结论：M3 不修改 schema，复用 M1 既有 `assets` 表与 `password_enc` 凭据通道；虚拟介质挂载会话采用与 M2 SOL 一致的内存态结构，库存/日志默认不缓存。**

---

## 2. 逐项裁定与论证

### 2.1 资产侧：直接复用 `assets`（R-02）

Redfish 管理的对象和 IPMI 完全一致——一台 BMC 及其连接参数（IP、账号、口令、厂商、分组、标签）。M1 建表时已把 `protocol` 设计为 `'IPMI' | 'Redfish'` 枚举：

```sql
CONSTRAINT ck_assets_protocol CHECK (protocol IN ('IPMI','Redfish'))
```

因此「新增一台 Redfish 资产」= `INSERT INTO assets (..., protocol='Redfish', ...)`，**无任何 DDL 变更**。

凭据复用 `password_enc` 的理由：
1. **同源同密钥**：Redfish 与 IPMI 都靠同一把 `OOB_MASTER_KEY` 解 age 信封；复用 `password_enc` 即自动继承 M1 的全部安全约束（版本头校验、禁索引、启动解密自检、与主密钥配对备份）。
2. **`CredentialOf` 已通吃**：`store.CredentialOf(db, id)` 仅按 `id` 取 `username + password_enc`，与协议无关，Redfish 包可直接调用，无需新函数。
3. **规避泄露面**：若另建 Redfish 专用凭据表，会新增 JOIN 与密文第二存储点，扩大 DM-02 暴露面，得不偿失。

### 2.2 虚拟介质挂载会话：内存态（R-03，推荐）

虚拟介质挂载（InsertMedia / EjectMedia）在 Redfish 语义上是一个**对 BMC 的动作**；挂载后的「当前挂载状态」是 **BMC 侧权威状态**（可随时 `GET VirtualMedia` 查询）。本工具的「挂载会话」只承载三件事：

1. 进行中的挂载/卸载**操作进度**（可能伴随 SSE 进度流）；
2. 持有的 Redfish 客户端句柄（含 BMC 会话 token / basic-auth，而非明文口令）；
3. 并发与生命周期的边界控制。

这三点与 M2 SOL 会话高度同构，故**照 M2 镜像为进程级内存态**：

- 进程退出/关闭由 `CloseAll()` 释放（类比 `ipmi.CloseAll()`）。
- 全局并发上限 + 单资产至多 1 个活跃挂载会话。
- 空闲 / 断连自动回收，**不持久化**。重启后若需展示挂载状态，直接实时读 BMC（`GET /redfish/v1/Systems/.../VirtualMedia`）即可。

**为何不落库**：① 持久化的是「本工具认为已挂载」而非「BMC 真实挂载」，进程崩溃/强杀后二者必分叉，反而误导用户；② 跨进程持久化需求不存在（M1 单机单连接、无多实例）；③ 与 M2「零 schema 变更」保持一致，降低回归面。

### 2.3 库存清点 / 事件日志：默认不缓存（R-04，推荐）

- **实时性优先**：库存/日志是运营排错时的按需读取，用户点开即读、刷新即新；M1/M2 全部走「按需实时读」，M3 保持同一心智模型。
- **数据量级可控**：单资产一次读取，前端表格分页展示即可；无「全量聚合/历史趋势」需求（那是 M5 批量编排的事）。
- **落库的三重代价**：① 陈旧态（缓存与 BMC 不一致）；② 写入放大与失效策略（TTL/主动失效）；③ **敏感字段入库风险**（事件日志可能含用户名/IP，库存含序列号；虽非凭据，但落入 `redfish_cache.payload` 仍需脱敏审计）。
- 故基线**不落库**。

### 2.4 其他 Redfish 专属字段：一律不入库（R-05）

| 候选字段 | 不入库理由 | 落点 |
|---|---|---|
| Redfish ServiceRoot 路径 | 恒为 `/redfish/v1`，由代码常量提供，无差异 | `redfish` 包内常量 |
| 挂载 ISO 的源 URI / 类型 | 挂载**入参**，每次调用由前端/接口提交，非资产属性 | 挂载请求体（内存） |
| 厂商 Profile（Dell iDRAC / HPE iLO / 华为 iBMC … 的路径与 OEM 差异） | 源方案 §7.3 明确「M5 再填充」，用 YAML Profile 而非 DB 列承载差异 | M5 `vendor_profiles/*.yaml` |

> 若未来某厂商要求「每资产持久化一个私有根路径覆盖」，那是 M5 Profile 体系的事，到时按变更单评估，不属于 M3 基线。

---

## 3. M3 不修改 schema 的明确声明（对应要求③）

> **M3 不修改 schema，复用 M1 既有 `assets` 表与 `password_enc` 凭据通道。** 不新增任何表、列、索引；不 bump `user_version`（保持 1）；不新增迁移文件。

复用清单（对下游的契约）：

| 用途 | 复用对象 | 说明 |
|---|---|---|
| Redfish 资产 CRUD | `store.Insert` / `store.Update` / `store.Delete` / `store.Get` / `store.List` / `store.ExportRows` | 仅 `protocol` 字段取 `'Redfish'`，其余字段语义不变 |
| 凭据解密通道 | `store.CredentialOf(db, id)` | 仅 `internal/redfish` 调用，绕过 `AssetView`，绝不进 web 层 |
| 对外白名单投影 | `selectCols` + `AssetView` | 仍不含 `password_enc`；`has_credential` 派生标记照常 |
| 仪表盘/筛选 | `store.StatsOf` / `store.FilterOptions` / `store.ProbeTargets` | 协议分布已含 `Redfish`；`?protocol=Redfish` 筛选开箱即用 |
| 端口推导 | M1 规则：`port` 空 → Redfish 推 443 仅连接用、不回写 | `redfish` 包 `openConn` 复用同一推导 |

---

## 4. 内存态结构草案（参照 M2 SOL，对应要求③）

> 草案仅用于评审；不写入代码。结构与 M2 `ipmi.Service` / `solSession` 对偶。

### 4.1 常量（镜像 M2）

```go
const (
    vmLimit      = 4                // 虚拟介质并发挂载会话全局上限（与 SOL 一致，可经运维注释调整）
    vmIdleTimeout = 30 * time.Minute // 空闲自动释放（单发定时器，非前端轮询）
)
```

### 4.2 会话结构体

```go
// vmSession —— 虚拟介质挂载会话（进程级内存态，绝不持久化）。
// 安全：仅持有 Redfish 客户端句柄（含 BMC 会话 token / basic-auth），不持有明文口令；
//      明文口令在 openConn 解密后立即 clear（见 §4.4）。
type vmSession struct {
    ID         string    // 内存生成，非用户输入（如 "vm-<assetID>-<nano>"）
    AssetID    int64
    ImageURI   string    // 挂载的 ISO 远程 URI（来自资产库/用户提交，绝不记口令）
    ImageType  string    // CD | DVD | Floppy（系统枚举，非用户输入）
    Status     string    // mounting | mounted | unmounting | closed
    CreatedAt  time.Time
    LastActive time.Time
    client     Client    // Redfish 客户端句柄（已 clear 明文口令）
    stopTimer  *time.Timer
}

// VmSession —— 对外只读视图（web 层用），绝不含凭据/口令/token。
type VmSession struct {
    ID           string
    AssetID      int64
    ImageURI     string
    ImageType    string
    Status       string
    CreatedAt    string // UTC RFC3339
    LastActivity string // UTC RFC3339
}
```

### 4.3 Service 编排（与 `ipmi.Service` 同构）

```go
type Service struct {
    db      *sql.DB
    ciph    *cred.Cipher
    mu      sync.Mutex
    lim     int
    idleTimeout time.Duration
    sessions map[int64]*vmSession // key = asset_id，单资产至多 1 个活跃挂载会话
    // clientForTest 仅供单测注入 fakeClient / loopback，绕过真实 HTTPS 拨号（对应 DEC-M2-07）
    clientForTest func() Client
}

func NewService(db *sql.DB, ciph *cred.Cipher) *Service { /* 初始化 sessions map、lim、idleTimeout */ }

// CloseAll 释放全部 vmSession 与 BMC 连接（main 退出前调用，幂等；镜像 ipmi.CloseAll）。
func (s *Service) CloseAll() { /* 停 timer + client.Close() + delete */ }

// VmMount 开启挂载会话（E-xx）：超全局上限返回 T-xx（与 SOL 的 T-57 对偶）；
// 同资产已有活跃会话则复用或拒绝。
func (s *Service) VmMount(id int64, imageURI, imageType string) (VmSession, error) { /* ... */ }
func (s *Service) VmUnmount(id int64) error { /* ... */ }
func (s *Service) VmStatus(id int64) (VmSession, bool) { /* ... */ }

// 以下为按需实时读（无会话态，类比 ipmi.Sensors）：
func (s *Service) Discover(id int64) (ServiceRootView, error)    // GET /redfish/v1 构建资源树
func (s *Service) PowerThermal(id int64) (PowerThermalView, error) // Chassis/System 电源/温度/健康
func (s *Service) EventLog(id int64) ([]LogEntry, error)          // LogService 条目归一化
func (s *Service) Inventory(id int64) (InventoryView, error)       // 硬件库存清点
```

### 4.4 凭据使用边界（与 M2 DEC-M2-03 完全一致）

```go
// openConn 加载资产（协议白名单）、解密口令、构造 Redfish 客户端、立即 clear 明文。
func (s *Service) openConn(id int64) (Client, error) {
    v, found, err := store.Get(s.db, id)          // AssetView，无 password_enc
    if !found { return nil, newErr(T-12) }
    if v.Protocol != "Redfish" { return nil, newErr(T-50) } // 非 Redfish 资产拒绝
    user, enc, has, err := store.CredentialOf(s.db, id) // 仅 internal/redfish 调用
    if !has || enc == "" || user == "" { return nil, newErr(T-51) }
    plain, err := s.ciph.Decrypt(enc)             // []byte，调用方负责 clear
    if err != nil { return nil, newErr(T-22) }
    client := newRealClient(v.BMCIp, portOr(v.Port, "443"), user, plain)
    clear(plain)                                  // 连上即 clear，明文仅作用域内存在
    return client, nil
}
```

> 内存态生命周期与 M2 完全对偶：全局上限 4、单资产 1 会话、空闲 30min `AfterFunc` 清理、`c.Request.Context().Done()` 断连清理、`CloseAll()` 退出清理、明文口令 `clear` 时机一致。

---

## 5. 可选/二期预案：若需缓存表（对应要求②「如需缓存」）

> **本预案默认不启用。** 仅当实测发现「事件日志/库存体量大、实时读明显卡顿」时，由主理人裁定后启用。启用即视为 schema 变更，须走 §9 门禁。
> 设计原则：① 单表 `redfish_cache` 以 `(asset_id, cache_kind)` 为主键，payload 存归一化 JSON/文本，避免为每个组件建规范化表；② **无外键**（延续 M1 单连接/无外键约定）；③ payload **严禁含口令/密文/密钥**，且 BMC 回传的日志/库存须先做脱敏过滤再入库；④ 与 `password_enc` 零交集。

### 5.1 完整 CREATE TABLE（SQLite 语法）

```sql
-- redfish_cache：Redfish 库存/事件日志/发现的本地缓存（可选/二期）。
-- 主键 (asset_id, cache_kind)；payload 仅存 BMC 归一化结果，脱敏后入库。
CREATE TABLE IF NOT EXISTS redfish_cache (
    asset_id    INTEGER NOT NULL,                          -- 逻辑引用 assets.id（应用层维护，无 FK）
    cache_kind  TEXT    NOT NULL,                          -- 'inventory' | 'eventlog' | 'discovery'
    payload     TEXT    NOT NULL,                          -- BMC 归一化 JSON/TEXT；脱敏：不含口令/密文/密钥/凭据
    fetched_at  TEXT    NOT NULL,                          -- UTC RFC3339；由 store 显式传入，不用 DEFAULT CURRENT_TIMESTAMP
    PRIMARY KEY (asset_id, cache_kind),
    CONSTRAINT ck_redfish_cache_kind
        CHECK (cache_kind IN ('inventory','eventlog','discovery'))
);
```

### 5.2 索引

| 表 | 索引 | 字段 | 类型 | 理由 |
|---|---|---|---|---|
| `redfish_cache` | `idx_redfish_cache_asset` | `asset_id` | 普通 | 按资产清理/查询缓存；`payload` / `fetched_at` 禁索引（无点查需求） |

> 不建 `password_enc` 索引（本表根本不含该列）；`payload` 为长文本 blob，不建 FTS（如需检索由应用层或 M5 物化统计承接）。

### 5.3 迁移脚本草案（若启用）

`project/sql/migrations/002_redfish_cache.up.sql`：

```sql
-- 002_redfish_cache.up.sql   user_version: 1 -> 2（可选/二期）
-- 用途：Redfish 库存/事件日志/发现的本地缓存。
-- 红线：payload 仅存 BMC 归一化结果（脱敏后），绝不存 password/plaintext/credential；
--       本迁移与 assets.password_enc 零交集；正向迁移不触碰 password_enc 列。
BEGIN IMMEDIATE;

CREATE TABLE IF NOT EXISTS redfish_cache (
    asset_id    INTEGER NOT NULL,
    cache_kind  TEXT    NOT NULL,
    payload     TEXT    NOT NULL,
    fetched_at  TEXT    NOT NULL,
    PRIMARY KEY (asset_id, cache_kind),
    CONSTRAINT ck_redfish_cache_kind
        CHECK (cache_kind IN ('inventory','eventlog','discovery'))
);

CREATE INDEX IF NOT EXISTS idx_redfish_cache_asset ON redfish_cache (asset_id);

PRAGMA user_version = 2;
COMMIT;
```

`project/sql/migrations/002_redfish_cache.down.sql`：

```sql
-- 002_redfish_cache.down.sql   user_version: 2 -> 1
-- 仅 DROP 本迁移新增对象，不得触碰 assets.password_enc。
BEGIN IMMEDIATE;
DROP INDEX IF EXISTS idx_redfish_cache_asset;
DROP TABLE IF EXISTS redfish_cache;
PRAGMA user_version = 1;
COMMIT;
```

### 5.4 版本号协调（重要）

`migrations/README.md` 当前把 `002_add_audit_logs`（1→2）预留给 **M5 审计表**。M3 若启用缓存表，版本号需协调：

- M3 先于 M5 落地 → 缓存表占 `002`（1→2），M5 审计表顺移为 `003`（2→3）；
- M5 先于 M3 落地 → 缓存表占 `003`（2→3）；
- 无论如何，**`NNN` 文件名与目标 `user_version` 数值一致、递增 +1、不跳号、不复用**。
- 届时同步更新 `migrations/README.md` 清单与 `database.sql` 快照。

### 5.5 store 层 CRUD 函数签名草案（缓存表）

```go
// UpsertRedfishCache 写入/覆盖某资产的某类缓存（应用层已脱敏 payload）。
func UpsertRedfishCache(db DB, assetID int64, kind, payload, at string) error

// GetRedfishCache 取缓存；found=false 表示无缓存（上层回退到实时读 BMC）。
func GetRedfishCache(db DB, assetID int64, kind string) (payload, fetchedAt string, found bool, err error)

// DeleteRedfishCache 资产删除/编辑时清理其缓存（可选挂载点，避免孤儿行）。
func DeleteRedfishCache(db DB, assetID int64) error

// PurgeRedfishCache 全清（调试/迁移用）。
func PurgeRedfishCache(db DB) error
```

---

## 6. 与现有迁移体系的衔接（若启用 §5 才需要）

M3 基线（零变更）下，`migrate.go` 与 `sync_static.sh` **均无需改动**。仅当启用 §5 缓存表时，须同步修改：

| 对象 | 当前行为 | 启用缓存后的改动 |
|---|---|---|
| `internal/store/migrate.go` | 硬编码 `initMigrationFile="001_init.up.sql"`、`target=1` | 改为**遍历 `migrations/*.up.sql`**、按序号升序执行，`target` 改为 `2`（或相应版本）；保持 `current>target` → fail-closed |
| `scripts/sync_static.sh`（DDL_SRC/DST） | 仅 `cp 001_init.up.sql` | 改为同步 `migrations/*.up.sql` 全部文件到 `backend/internal/store/migrations/`（保持 `//go:embed migrations/*.sql` 可命中） |
| `project/sql/database.sql` | 快照止于 `user_version=1` | 末尾追加 `redfish_cache` DDL + 索引 + `PRAGMA user_version = 2`；并跑 `check_ddl_sync` 一致性校验 |
| `project/sql/migrations/README.md` | 清单含 M5 `002` 预留 | 更新版本号分配（见 §5.4） |

> 因 M3 基线裁定零变更，**上述改动当前不执行**，列于此仅作「启用缓存预案」的落地清单。

---

## 7. 安全红线满足说明（对应要求④）

M3 数据模型对 M1 安全红线的继承与加固：

| 红线 | M3 如何满足 |
|---|---|
| **凭据绝不进 `AssetView`** | Redfish 完全复用 M1 的 `selectCols` 白名单投影与 `AssetView`（无 `password_enc`）；新增的 `VmSession` / `ServiceRootView` / `PowerThermalView` / `InventoryView` / `LogEntry` 等对外结构**均不含口令/密文/token**。凭据只经 `store.CredentialOf` 在 `internal/redfish` 内部现形，明文 `Decrypt` 后立即 `clear`，与 M2 一致 |
| **日志不含敏感字段** | `redfish` 包日志口径沿用 M2：仅记 `asset_id` / `bmc_ip` / `action` / `result` / `duration_ms` / `code`；**绝不记 `username` / 口令 / 密文 / KEK / age passphrase / 主密钥 / CSRF token / 请求体 / 堆栈 / DB 路径**（脱敏清单见 `04_m1_data_model.md` §11.5）。BMC 回传的日志/库存 payload **不写 stdout**（仅前端展示，且 §5 入库前必须先脱敏过滤） |
| **密文零索引 / 不重导出** | `password_enc` 仍在 `assets` 原列，禁索引规则不变；CSV 导出链路（14 列、无口令）不变 |
| **与主密钥配对** | 复用 `password_enc` 即继承 M1「库与主密钥配对备份/恢复、错配 fail-closed」铁律，无新增密钥面 |
| **内存态不泄露** | `vmSession` 仅持有 Redfish 客户端句柄（token/auth），明文口令在 `openConn` 内 clear；`CloseAll` 释放句柄；会话不入任何持久层，进程退出即清 |

---

## 8. M3 不改动 schema 的验证清单

因零 schema 变更，M3 不引入新验证对象；以下用于「确认 M3 未破坏既有约束」与「确认 Redfish 复用就绪」：

| # | 验证项 | 期望 |
|---|---|---|
| V-M3-01 | `PRAGMA user_version;` | `1`（未 bump，符合 DEC-M2-04 同类裁定） |
| V-M3-02 | `SELECT COUNT(*) FROM pragma_table_info('assets');` | `14`（列数不变） |
| V-M3-03 | `SELECT COUNT(*) FROM pragma_index_list('assets') WHERE name LIKE 'idx_assets_%';` | `4`（无新增索引） |
| V-M3-04 | `SELECT COUNT(*) FROM sqlite_master WHERE type='table';` | 仅 `assets`（无 `redfish_*` 表，基线） |
| V-M3-05 | `SELECT DISTINCT protocol FROM assets;` | 含 `Redfish`（枚举已就绪，可插入） |
| V-M3-06 | `store.CredentialOf(id)` 对 `protocol='Redfish'` 资产返回 `(username, enc, found=true)` | Redfish 凭据通道可用、与 IPMI 同源 |
| V-M3-07 | 静态扫描 `cipher.Decrypt` / `CredentialOf` 调用点 | 仅限 `internal/ipmi` 与 `internal/redfish`，不进 web/asset |
| V-M3-08 | 内存态：`VmMount` 超全局上限 / 单资产重复 / 空闲 30min / `CloseAll` | 与 M2 SOL 行为对偶（`vmLimit=4`、释放彻底） |

> M1 既有 §10.9 的 V-01~V-20 仍全部成立（结构/约束/索引/幂等/回滚未被触碰）。

---

## 9. 若启用 §5 缓存预案的变更门禁提示

启用 `redfish_cache` 即触发 `HARD_GATES.md`「数据库变更专用门禁 10 项」与严格模式。要点速查（不在此展开全文，按 M1 §10 模板补齐）：

1. **变更目的**：为 Redfish 库存/日志/发现加本地缓存，降低实时读频次。
2. **影响**：新增表 `redfish_cache`（4 列）、1 普通索引、1 CHECK；`user_version 1→2`；**不触碰 `assets.password_enc`**。
3. **兼容性**：无密文版本问题；与 M5 审计表版本号协调（§5.4）。
4. **迁移 SQL**：`002_redfish_cache.up.sql`（单事务、`IF NOT EXISTS`、幂等）。
5. **成对回滚**：`002_redfish_cache.down.sql`（仅 DROP 本表，不动 `password_enc`）。
6. **测试数据**：仅用文档保留地址段；payload 用脱敏占位，**不得含任何真实凭据/密文**。
7. **备份方案**：沿用 M1 与主密钥配对备份；新增表随 `.db` 一并备份。
8. **上线步骤**：备份 → 停服 → 测试库演练 up/down → 执行迁移 → 验证 → 冒烟。
9. **验证 SQL**：`user_version=2`、表 4 列、`ck_redfish_cache_kind` 生效、负向 `cache_kind='x'` 失败、down 后回到 1。
10. **失败恢复**：迁移事务回滚 `user_version` 不变；密钥错配 fail-closed；回滚用 `.db` 备份或 down 脚本（不得 DROP `password_enc`）。

---

## 10. 给下游的输入摘要

| 对象 | 必须继承的约定 |
|---|---|
| **架构师（M3 接口/端点）** | Redfish 资产 = `protocol='Redfish'` 的 `assets` 行；端点集中在 `/assets/:id/redfish` 子树（仿 M2 `/ipmi`）；非 Redfish 资产访问返回 T-50；凭据只在 `internal/redfish` 内部经 `CredentialOf` 现形 |
| **后端工程师（#7）** | 零 schema 变更；复用 `store.Get/CredentialOf/Insert/Update`；新增 `internal/redfish` 包，内存态 `vmSession` 镜像 `ipmi.Service`（全局上限 4、空闲 30min、`CloseAll`、明文 `clear`）；`main.go` 装配 `redfishSvc.NewService(db, ciph)` 并在退出前 `redfishSvc.CloseAll()`；`store.Migrate` 行为不变 |
| **前端工程师（#8）** | 展示数据按需实时读 BMC；不缓存到前端 local 存储口令；挂载进度可走 SSE（仿 SOL，过 Host 白名单、按键 POST 过 CSRF） |
| **QA（#9）** | 跑 §8 的 V-M3-01~08 确认零回归；Redfish 沙箱用 sushy-tools + DMTF mockup；重点验证内存态并发/清理与凭据不泄露 |
| **安全工程师（#10）** | 复核 `cipher.Decrypt`/`CredentialOf` 调用边界仅限 `internal/redfish`；grep 全仓响应/日志无 `password`/`password_enc`/`username 值`/密钥；BMC 回传 payload 入库前脱敏（仅当启用 §5） |
| **运维/主理人** | M3 不 bump `user_version`、不新增迁移；若后续启用缓存，须按 §9 门禁 + §5.4 版本号协调 |

---

## 11. 待确认项（非阻塞）

| 编号 | 事项 | 本文默认 | 影响 |
|---|---|---|---|
| Q-M3-01 | `vmLimit` 取 4 还是更大（虚拟介质可能多资产并行） | 与 SOL 一致取 **4**，可运维注释调整 | 纯实现口径，不改表结构 |
| Q-M3-02 | 挂载会话空闲超时取 30min 还是更短（挂载操作本身很快） | **30min**（与 SOL 一致，兼作长挂载态兜底） | 纯实现口径 |
| Q-M3-03 | 是否启用 §5 缓存表 | **默认不启用**（按需实时读） | 启用才走 §9 门禁 + §5.4 版本协调 |
| Q-M3-04 | 资产删除时是否清理 `redfish_cache`（若启用） | 提供 `DeleteRedfishCache` 挂载点（可选） | 无 FK，孤儿行无害，按需 |
