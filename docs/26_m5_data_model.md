# M5「厂商适配 + 批量编排 + 审计」· 数据模型（26_m5_data_model）· v1.1（按 DEC-M5-02/03 收窄）

> 阶段：M5（厂商 Profile / 批量编排流水线 / 审计日志）　|　建模角色：数据建模师（库清源 / dm-m4）
> 依据基线：M1（`04_m1_data_model.md §8` 审计列集锁定、`001_init.up.sql`）、M4（`22_m4_data_model.md` 零 schema 评估与附录 B 迁移改造模板）、M5 架构（`25_m5_architecture.md` DEC-M5-01~09）、M5 PRD（`24_m5_prd.md`）、迁移规范（`sql/migrations/README.md §3`）、迁移源码（`backend/internal/store/migrate.go`）、构建脚本（`scripts/sync_static.sh`、`scripts/check_ddl_sync.sh`、`scripts/build.sh`）、`HARD_GATES.md`
> 风格：严格对齐 `22_m4_data_model.md` 的章节结构与严谨度（结论速览 → 逐项裁定 → 不改动声明 → DDL/迁移草案 → 门禁 → 给下游摘要）。
> **本文只做数据模型裁定 + 可执行 DDL/迁移草案 + JSON 文件规格，不修改任何代码、不修改任何 SQL 文件（除本文落盘外）**（遵照任务书）。文中全部 DDL / 脚本改造 / JSON 规格均为**写在文档内的提案文本**，供主理人裁定后由下游落地。
> **文档编号纪律**：M5 文档自 24 起；本文固定为 `project/docs/26_m5_data_model.md`，**不占用 24（PRD）/ 25（架构）/ 27+**。
> **版本说明（v1.1）**：相对 v1.0（4 表草案），本版按已锁定的 `25_m5_architecture.md` DEC-M5-02/03 收窄——**M5 仅新增 1 张 DB 表 `audit_logs`，不建 pipelines/pipeline_tasks 表；厂商 Profile 由「入库」改为「stdlib `encoding/json` 文件」，零 schema、与凭据库物理隔离**。v1.0 的 `vendor_profiles`/`pipelines`/`pipeline_tasks` 三表被本版裁决否决。
> **回填版本（2026-11-13 · v1.1-r1）**：§4.2 厂商 Profile JSON 草案与全文旧术语按**已上线代码为事实真源**回填，依据 `docs/28_m5_delivery_report.md §6/§7`（代码与设计文档偏离裁定）；本文其余章节保留为**设计意图**。裁定口径：**代码为事实真源，文档为设计意图，冲突处以代码为准**（28 §6）。本次仅回填本文档，零代码 / 零 DDL（`sql/` 已冻结） / 零脚本改动。
> 执行模式：**严格模式**（M5 触发「数据库变更专用门禁 10 项」—— `HARD_GATES.md`；且涉及新增对外审计面 / 凭据库同文件 / 批量高危编排）。

---

## 0. 依据、输入与边界声明

### 0.1 关键既有事实（已逐文件打开核验，非引用转述）

| # | 事实 | 来源（实际核验） | 对 M5 的含义 |
|---|---|---|---|
| F-01 | `assets` 表 14 列、`uq_assets_bmc_ip` 表级 UNIQUE、9 个命名 `ck_assets_*` CHECK、4 个显式 `idx_assets_*` 索引；`PRAGMA user_version = 1` | `001_init.up.sql:17-75`；M4 实测 | M5 若新表/改列，必须绕开这一整块冻结结构；红线：绝不 ALTER/DROP/重建 `assets.password_enc` |
| F-02 | `password_enc` 只读密文（`OOBAGE` 版本头 CHECK）、禁索引；`AssetView` 显式列白名单投影，绝不含该列 | `001_init.up.sql:24,53-55`；`asset_repo.go` | 凭据通道与 `assets` 表是**同一份 `.db`**；M5 新表与 `assets` 零 DB 层关联 |
| F-03 | `migrate.go` 硬编码 `initMigrationFile = "migrations/001_init.up.sql"`、`version==0` 才执行 001、`version!=1` 直接 fail-closed | `migrate.go:16,21,29-42` | **只支持 0→1**；M5 必须改循环与 `target=2` 分支 |
| F-04 | `//go:embed migrations/*.sql` 已是通配，但 `backend/internal/store/migrations/` 内**当前只有 `001_init.up.sql`** | `migrate.go:13-14`；`Glob` 实测 | 通配本身不用改；缺「把新文件同步进该目录」与「循环执行」 |
| F-05 | `check_ddl_sync.sh` 只 `diff` 一个 `001_init.up.sql`（`SRC`/`DST` 单文件常量） | `check_ddl_sync.sh:6-14` | 新增 `002_*` 不被门禁发现（静默漂移风险） |
| F-06 | `sync_static.sh` 只 `cp` 一个 `001_init.up.sql` 到 embed 镜像目录 | `sync_static.sh:21-30` | 即使把 `002` 写进真源也不会进入 `//go:embed` 视野 |
| F-07 | `build.sh` 顺序「2 sync_static → 3 check_ddl_sync → … → 9 go build」 | `build.sh`（M4 文档引） | 两脚本是构建期 DDL 一致性的唯一守门点 |
| F-08 | `sql/database.sql` 是「由 001 派生的完整快照」，头部明令**禁止对 `user_version>=1` 的已上线库重跑** | `database.sql` 头部 | bump 到 2 后快照必须整体重做，且禁令阈值改 `>=2` |
| F-09 | `dev_seed.sql` 8 行种子、全部 `NULL password_enc`、`WHERE NOT EXISTS` 幂等、严禁生产库 | `dev_seed.sql:10-15,31-81` | `audit_logs` 无需种子；`assets` 种子期望值不变 |
| F-10 | `04_m1_data_model.md §8` **已锁定 `audit_logs` 权威列集**：`id`/`occurred_at`/`actor_type`(枚举 unauthenticated-local｜session｜service｜system)/`actor_id`/`op`/`target_kind`/`target_id`/`result`(ok｜fail)/`error_code`/`request_id`/`detail_masked`/可选 `prev_hash`/`hash`；三条硬规则：服务端派生、脱敏复用 M1 红线、append-only | `04_m1_data_model.md:387-403` | **M5 审计表 DDL 的唯一权威**；覆盖 PRD §5.3 早先「自由文本 actor ≤64」草稿（A-M5-01 已裁决采用 §8 结构化模型） |
| F-11 | `24_m5_prd.md` 已定盘：M5 **不引入登录/RBAC/账号体系**（N-08/N-M5-02）；审计 append-only 不可篡改；`actor` 兼容无登录降级；端点 E-70~；错误码 T-90~T-99（固定文案零插值；**PRD 设计意图**，代码实为 **T-90~T-100 共 11 条**，含 T-100「Profile 不存在」，见 §4.2 回填 / 28 §6） | `24_m5_prd.md:85,170,410-474` | 数据模型必须满足：零登录、actor 服务端派生、审计不可篡改、脱敏 |
| F-12 | M1 延后项 N-04/N-05/N-08/N-09/N-10 已由 M5 PRD 覆盖：N-08（跨阶段 RBAC，M5 仅 actor）/ N-09（全量审计 append-only） | `24_m5_prd.md:12`；`04_m1_data_model.md §8` | M5 满足：新建表不 ALTER `assets`、零外键逻辑引用、`password_enc` 版本头 CHECK 只校验族前缀 OOBAGE |
| F-13 | M4 结论**零 schema 变更**，`user_version` 仍 = 1；`002` 编号空出归 M5，无需顺移 | `22_m4_data_model.md §1 R-02 / Q-M4-08` | M5 接管 `002`（1→2）；`04 §8` 早期预留名 `002_add_audit_logs` 即本迁移 |
| **F-14** | **DEC-M5-02（架构 25 §1/§3 已锁定）**：M5 **仅新增 1 张 DB 表 `audit_logs`**（`002_add_audit_logs`，`user_version 1→2`）；**不另建流水线表**——批量任务态在进程内（`internal/pipeline` 持有 `pxe/task.go` 状态机 + `RetryPolicy`），每次阶段跃迁经审计 sink 持久化到 `audit_logs`，重启据审计重建终态视图 | `25_m5_architecture.md:55,65,148-163` | **否决 v1.0 的 `pipelines`/`pipeline_tasks` 表**；批量编排结果是「审计事件流 + 进程内重建」，非持久化表 |
| **F-15** | **DEC-M5-03（架构 25 §1/§2 已锁定）**：厂商 Profile 用 **stdlib `encoding/json` 文件**（**零新增依赖，不用 YAML、不建表**），`Registry` 按 `vendor`/`model` 匹配 + `SetProfileRegistry` 注入 `redfish.Service`；建议扩展 `Profile` 补 `SystemID()/ChassisID()`（**以上「按 vendor/model 匹配 + SetProfileRegistry 注入 + SystemID()/ChassisID() 扩展」均为设计意图，未实现**；真实结构为扁平 `Profile` + `Bindings` 只读映射，见 §4.2 回填 / 28 §6） | `25_m5_architecture.md:66,85-144` | **否决 v1.0 的 `vendor_profiles` 表**；厂商 Profile 是「JSON 文件 + 进程内 Registry」，零 schema、与凭据库物理隔离 |

### 0.2 与 `04_m1_data_model.md §8`、`24_m5_prd.md`、`25_m5_architecture.md`、`22_m4_data_model.md` 的关系

- **`04 §8` 是 `audit_logs` 的权威列集**（F-10）：本文 §4.1 的 `audit_logs` DDL 逐字采用其锁定列集与三条硬规则，**不另起炉灶**。PRD §5.3 的「自由文本 `actor` ≤64」草稿以 §8 覆盖（A-M5-01 已裁决）。
- **`25_m5_architecture.md` 是 M5 架构定稿**（DEC-M5-01~09）：其 DEC-M5-02/03 **直接约束本文数据模型形态**——单表 + JSON 文件，已否决 v1.0 的 4 表草案。本文是 DEC-M5-02/03 在数据模型层的落地裁定。
- **`24_m5_prd.md` 提供数据域边界**（F-11）：不引入 RBAC、append-only、Profile 禁存口令、D-05、T-90~T-99 零插值。本文据此定稿字段约束与脱敏红线。
- **`22_m4_data_model.md` 是结构与迁移改造模板**：其附录 B（B.6 迁移循环、B.7 脚本扩展、B.8 快照重做）直接复用为本文件 §5 的基础；M5 与 M4 同属「零外键惯例 + 不碰 `password_enc`」。

### 0.3 边界声明

- 不推翻 M1 冻结基线（A-01~A-12、DEC-01~06）、M2/M3/M4 已定盘项、`04_m1_data_model.md §8` 已锁定审计列集、M5 架构 `25_m5_architecture.md` DEC-M5-01~09。
- **`04_m1_data_model.md §8` 已落盘，本文不再修改它**；本文只在 §4.1 引用其锁定列集并落 DDL，不重复改 04 文档。
- **不设计接口正文 / 不写 Go 业务代码 / 不改任何既有 SQL 文件**（除本文落盘外）；文中 DDL / JSON 规格 / 脚本片段均为提案文本。
- 不占用文档 24 / 25 / 27+；本文只落盘 `26_m5_data_model.md`。
- 本文不含任何真实 BMC 地址、真实口令、真实密文、主密钥值；验证用密文形态串仅为 `OOBAGE1:AAAA:BBBB` 占位格式串。
- 不涉及金额 / 库存 / 订单；M5 批量编排天然是单库内逻辑引用，无跨库扣减。

### 0.4 三类 M5 数据的性质区分（本裁定之骨架）

| 类别 | 数据 | 落点 | 跨重启 | 性质 |
|---|---|---|---|---|
| 既有 | `assets`（M1） | 单表 14 列，含 `password_enc` | ✅ 持久 | 凭据与台账唯一真源；M5 **零交集、零触碰** |
| Ⅰ 审计 | 谁/目标/时间/动作/结果/明细（脱敏） | **新建 DB 表 `audit_logs`**（唯一新增表），append-only | ✅ 持久 | 结构化、服务端派生、防篡改链；`04 §8` 锁定列集 |
| Ⅱ 厂商 Profile | 厂商差异归一化配置（含占位符，禁口令） | **stdlib `encoding/json` 文件**（`data/profiles/vendorprofiles.json`），**零 schema、零表、与凭据库物理隔离** | ✅ 持久（文件） | 配置态；**设计意图**为运行时匹配引用，实现为 `bindings` 只读映射、执行链未消费（见 §4.2 回填 / 28 §6）；M4 文件目录约定作加载基底 |
| Ⅲ 批量编排 | 流水线定义/状态/进度/重试 | **进程内**（`internal/pipeline` 持有 `pxe/task.go` 状态机 + `RetryPolicy`）+ **每次跃迁 Emit `audit_logs` 事件** | ⚠️ 运行态不落库；重启据 `audit_logs` **重建终态视图** | 不建表（DEC-M5-02）；终态经审计重建，未落终态标记 `interrupted` |

> **与 v1.0 的关键区分（DEC-M5-02/03 收窄）**：v1.0 曾规划 `vendor_profiles`/`pipelines`/`pipeline_tasks` 三表入库；架构定稿 DEC-M5-02/03 否决之——厂商 Profile 改为 JSON 文件（零 schema、零依赖、与凭据库物理隔离），批量编排态留在进程内并经审计落盘重建（不建表）。M5 **新增 DB 对象仅为 1 张表 `audit_logs`**。

### 0.5 输出包索引（数据模型输出模板 8 项 → 本文位置）

| 项 | 位置 |
|---|---|
| 1 实体清单 | §6.1（Asset / AuditLog 表 / VendorProfile 文件 / PipelineJob 进程内态） |
| 2 表结构 | §4.1 `audit_logs` 字段表 + §4.2 厂商 Profile JSON 结构 + §4.3 批量编排进程内态 |
| 3 表关系 | §4.1 / §6.1（`audit_logs.target_id` 对 `assets.id` 逻辑引用，零外键） |
| 4 索引清单 | §6.4（仅 `audit_logs` 3 索引） |
| 5 状态枚举与状态机 | §6.2（`audit_logs` append-only；`PipelineItem` 复用 `pxe.Stage`） |
| 6 数据权限字段 | §6.3（无 RBAC；`actor_type`/`actor_id` 服务端派生） |
| 7 建表 SQL | §4.5 `002_add_audit_logs.up.sql` / §5.1 `002_add_audit_logs.down.sql` |
| 8 变更门禁 | §9（HARD_GATES 10 项）+ §10（风险，含进程内重建已知限制） |

---

## 1. 结论速览（核心裁决）

| # | 评估项 | 裁定 | 一句话理由 |
|---|---|---|---|
| **R-01** | M5 是否新增表 / 字段 | **是，仅新增 1 张表 `audit_logs`；不建 `pipelines`/`pipeline_tasks`/`vendor_profiles`** | DEC-M5-02 单表范围；厂商 Profile 改为 JSON 文件（DEC-M5-03）；`assets` 零交集 |
| **R-02** | 是否 bump `PRAGMA user_version` | **是，1 → 2** | 首个 M5 迁移；M4 零变更使 `002` 空出（F-13） |
| **R-03** | 迁移形式 | **单个 `002_add_audit_logs.up.sql` 仅建 `audit_logs`**（1→2，单事务） | 合并避免编号碎片化；`04 §8` 早期预留名即此 |
| **R-04** | `audit_logs` 列集来源 | **以 `04_m1_data_model.md §8` 为权威** | A-M5-01 已裁决；覆盖 PRD §5.3「自由文本 actor」草稿 |
| **R-05** | 厂商 Profile 存储选型 | **stdlib `encoding/json` 文件（零 schema、零表、零新增依赖）** | DEC-M5-03；与凭据库 `.db` 物理隔离；沿用 M4 外部资源目录约定 |
| **R-06** | 外键策略 | **零外键**（沿用 M1/M4 惯例） | `audit_logs.target_id` 与 `assets.id` 逻辑引用；`foreign_key_check` 恒空 |
| **R-07** | 是否修改 `assets` / `password_enc` / CHECK / UNIQUE | **绝不触碰（零交集）** | F-01/F-02；M5 迁移不 ALTER/DROP `assets`、不对其/ `vendor`/`username`/`tags` 建索引 |
| **R-08** | 是否引入登录/RBAC/账号体系 | **否**（N-08/N-M5-02） | M5 仅 `actor` 标识（服务端派生 `actor_type`/`actor_id`）；访问分级留 N-08 |
| **R-09** | 是否触发数据库变更 10 项门禁 | **是，全文 §9 已填齐** | M5 新增 1 表属 HARD_GATES 数据库变更场景 |
| **R-10** | 凭据调用边界 | **M5 编排/Profile/审计层零 `Decrypt`/`CredentialOf` 调用点** | 复用 M1/M4：仅 `internal/ipmi` + `internal/redfish` 接触凭据（F-02/F-11） |

> ## ✅ 核心结论
> **M5 新增 DB 对象收窄为：1 张表 `audit_logs`（由 `002_add_audit_logs` 迁移 1→2，单事务）+ 1 个 stdlib `encoding/json` 厂商 Profile 文件（零 schema、零表、与凭据库物理隔离）+ 进程内批量编排态（每次阶段跃迁 Emit 审计、重启据审计重建终态）。`assets` 与 `password_enc` 及其全部 CHECK/UNIQUE/索引逐字不动；沿用 M1 零外键惯例；`audit_logs` 采用 `04 §8` 锁定的服务端派生 actor 模型与 append-only 铁律；M5 不引入登录/RBAC。v1.0 的 `vendor_profiles`/`pipelines`/`pipeline_tasks` 三表被 DEC-M5-02/03 否决。**

---

## 2. 三项重点权衡（任务书点名边界）

### 2.1 审计表：为什么以 `04 §8` 为权威而非 PRD §5.3 自由文本草稿
- PRD §5.3 早先写「`actor` 自由文本 ≤64」，但 security-engineer 在 M5 安全预评审已裁定**结构化 actor 模型**（F-10），主理人 A-M5-01 闭环采用。`04 §8` 将该裁定固化为列集：`actor_type`(4 枚举) + `actor_id`(服务端派生占位)。
- 理由：① 无登录场景下 `actor_type` 恒 `unauthenticated-local`、`actor_id` 恒 `local-single-tenant`，避免客户端伪造「谁」；② 未来引入登录（**未排期，不属 M6**，见 A-M5-13）为**零 schema 迁移**（在已校验会话 guard 上下文绑定 `actor_type=session` + 真实 `actor_id`，不在操作点重解析）；③ `detail_masked` 是结构化掩码对象而非请求体 dump，复用 M1 脱敏红线。

### 2.2 厂商 Profile 入库 vs YAML vs JSON 文件（DEC-M5-03 裁定）
- M4 已建立外部目录约定 `<data>/pxe/` 下 `config.json`/`profiles.json`（零 schema、原子写、与凭据库物理隔离）——这是**文件资源**范式，不是 DB 表。
- 冻结环境硬约束（同 M4 DEC-M4-01）：模块代理/直连 GitHub 被沙箱阻断，新增任何解析库破坏「零新增 Go 模块依赖」红线（`check_licenses.sh` 逐字固定 4 依赖）。**YAML 解析库必不可取**。
- **裁定（R-05 / DEC-M5-03）：用 stdlib `encoding/json` 文件**（零新增依赖、不用 YAML、不建表）。厂商 Profile 是「文件 + 进程内 `Registry`」——**设计意图**：`Registry.Match(vendor, model)` 在运行时按 `assets.vendor` 取 Profile（**未实现**；代码事实为 `Bindings` 只读映射 + `Resolve`/`BindingsView`，执行链未消费 Profile，见 §4.2 回填 / 28 §6）；JSON 经 `os.ReadFile` 加载（非 embed），与凭据库 `.db` **物理隔离**。铁律：文件内**绝不存明文口令/密钥/真实凭据**（T-95，业务规则定义见 `24_m5_prd.md` 的 Profile 铁律条目），加载校验器为 T-95 `ValidateRaw` + `Validate` 双拦截（键名黑名单 / `OOBAGE` 前缀 / OEM 命令白名单，见 §4.2）。
- 与 v1.0 的区别：v1.0 曾入库 `vendor_profiles` 表以「支撑批量编排关联查询」。架构定稿 DEC-M5-02/03 选择更保守的「JSON 文件 + 进程内 Registry」（**设计意图为运行时匹配；实现为只读绑定映射，见 §4.2 回填 / 28 §6**），因为批量编排本身是进程内态、无需跨重启结构化检索表，且 JSON 文件延续 M4 零 schema/物理隔离纪律。

### 2.3 批量编排为何不落表（与 M4 任务本质不同，DEC-M5-02）
- M4 装机任务是**单机进程内瞬时态**（§0.4 注），落库会产生崩溃后陈旧「运行中」任务。M5 批量编排是**跨资产扇出作业**，但架构裁定（DEC-M5-02）**不另建 `pipeline_jobs` 表**：
  - 每次阶段跃迁经审计 sink **Emit 一条 `audit_logs` 事件**（op=update/probe/import…，target_kind=asset，target_id=item.AssetID，detail_masked=结构化掩码）；
  - 进程重启后，运行中的批量任务据 `audit_logs` **重建终态视图**——已落终态事件的 item 标记完成、未落终态事件的标记 `interrupted`；
  - 与 `04 §8` / `sql/migrations/README.md §2` 锁定的**单表范围**一致。
- 因此 M5 新增 DB 表仅 `audit_logs` 一张；`pipelines`/`pipeline_tasks` 不建表（v1.0 草案被否决）。运行态在 `internal/pipeline` 进程内 `map[string]*PipelineJob`，复用 `pxe/task.go` 的 `Stage` 状态机与 `RetryPolicy`，不把编排数据面与含密文 `assets` 建立 DB 层关联。

---

## 3. M5 不修改 `assets` / 不碰 `password_enc` 的明确声明与复用契约

### 3.1 明确声明（对应任务书「全部新建、不 ALTER assets、不碰 password_enc」）
> **M5 不 ALTER、不 DROP、不重建 `assets` 表；不修改 `password_enc` 列类型、不更新密文、不对其或 `vendor`/`username`/`tags` 建立任何索引。** `002_add_audit_logs.up.sql` 仅 `CREATE TABLE`（1 张新表 `audit_logs`）+ `CREATE INDEX`（新表 3 索引）+ `PRAGMA user_version = 2`。厂商 Profile **不建表**（走 JSON 文件）。`assets` 的 9 个 CHECK、`uq_assets_bmc_ip`、4 个 `idx_assets_*` 全部逐字保留（V-M5 期望值见 §8）。

### 3.2 与既有 `assets` 表的关系（零交集）
- `audit_logs.target_id` 引用 `assets.id`，但**仅逻辑引用**（INTEGER 值），**不建 FOREIGN KEY**（R-06）。理由：① 不与含密文 `assets` 建立 DB 层关联；② 避免迁移/回滚顺序陷阱；③ 单机单用户无需级联完整性；④ `foreign_keys=ON` 仅保持一致性，`PRAGMA foreign_key_check` 恒空（F-12）。

### 3.3 复用清单（对下游的契约）
| 项 | 约定 |
|---|---|
| 时间格式 | 与 `assets` 一致：`TEXT NOT NULL` UTC RFC3339，显式传入 `store.NowUTC()`（= `time.Now().UTC().Format(time.RFC3339)`）；**不用** `DEFAULT CURRENT_TIMESTAMP`（格式非 RFC3339） |
| 脱敏红线 | 复用 M1 §14.2 + `04 §8` 脱敏清单：`detail_masked` 严禁写主密钥/KEK/age passphrase/`password` 明文/`password_enc`/解密后凭据值/CSRF token/完整请求体/raw multipart/DB 文件路径 |
| 凭据调用边界 | M5 编排/Profile/审计层零 `Decrypt`/`CredentialOf` 调用点；仅 `internal/ipmi` + `internal/redfish` 接触凭据（F-02/F-11） |
| 构建门禁 | `sync_static.sh` → `check_ddl_sync.sh` → `go build`；M5 改造后两脚本按 §5.3 通过（001+002 链） |

---

## 4. M5 新增数据对象（1 表 + 1 JSON 文件 + 进程内态）

> DB 侧全部新建、不 ALTER `assets`、不碰 `password_enc`、不建 `pipelines`/`vendor_profiles` 表。以下给出 `audit_logs` 表字段、厂商 Profile **JSON 文件结构规格（§4.2 已按代码回填）**、进程内批量编排**状态模型**。

### 4.1 `audit_logs`（§8 权威列集，append-only）

| 字段 | 类型 | 可空 | 默认 | 约束 / 说明 |
|---|---|---|---|---|
| `id` | INTEGER | 否 | PK AUTOINCREMENT | 系统生成、只读 |
| `occurred_at` | TEXT | 否 | — | UTC RFC3339；写时生成，不可改（§8 用名 `occurred_at`，PRD §5.3 用 `created_at`，以 §8 为准） |
| `actor_type` | TEXT | 否 | — | CHECK 4 值：`unauthenticated-local`｜`session`｜`service`｜`system`；M5 无登录恒 `unauthenticated-local` |
| `actor_id` | TEXT | 否 | — | **服务端派生**（占位 `local-single-tenant`）；绝不取客户端字段 |
| `op` | TEXT | 否 | — | CHECK：`create`｜`update`｜`delete`｜`import`｜`export`｜`probe`｜`login`｜`key_rotate`（§8 用名 `op`，PRD §5.3 用 `action`，以 §8 为准） |
| `target_kind` | TEXT | 是 | NULL | 目标实体类型（如 `asset`/`profile`/`batch`/`audit`/`system`） |
| `target_id` | INTEGER | 是 | NULL | 目标 id（逻辑引用）；系统级操作可空 |
| `result` | TEXT | 否 | — | CHECK：`ok`｜`fail`（§8 用 ok/fail，覆盖 PRD success/failure/denied） |
| `error_code` | TEXT | 是 | NULL | 业务错误码（如 `T-90`）；可空 |
| `request_id` | TEXT | 是 | NULL | 服务端生成请求标识，用于关联排查（绝不取客户端头） |
| `detail_masked` | TEXT | 是 | NULL | **结构化掩码对象**（JSON），非请求体 dump；脱敏复用 M1 红线 |
| `duration_ms` | INTEGER | 是 | NULL | **可选**，承 M1 stdout `duration_ms` 映射（§8 未单列、PRD §5.3 列出，归可选列） |
| `prev_hash` | TEXT | 是 | NULL | 防篡改链前驱哈希（可选） |
| `hash` | TEXT | 是 | NULL | 防篡改链本行哈希（可选） |

- **三条硬规则（F-10）**：① `actor_type`/`actor_id` 永远服务端派生；② `detail_masked` 脱敏复用 M1 红线；③ append-only：无 `UPDATE`/`DELETE` 路由，仅只读查询，写入只走服务端 sink（DEC-M5-04 有界 channel + 单写 goroutine + 批量 INSERT）。
- **权限**：仅本机操作者可读（无登录降级统一可读）；DB 层不授予写改删权限（N-M5-02/N-M5-05）。
- **索引（§8:397 / 架构 25 §5.2）**：`idx_audit_occurred(occurred_at DESC, id DESC)`、`idx_audit_op(op, occurred_at DESC)`、`idx_audit_target(target_kind, target_id)`。
  - 索引命名说明：正式命名以 `sql/migrations/002_add_audit_logs.up.sql:49-51` 为准——`idx_audit_occurred(occurred_at DESC, id DESC)`、`idx_audit_op(op, occurred_at DESC)`、`idx_audit_target(target_kind, target_id)`。早期设计草案曾以 `created_at` / `action` / `asset_id` 语义指代查询维度，对应关系为 `created_at`→`occurred_at`（时间范围查询）、`action`→`op`（按动作检索）、`asset_id`→`target_kind='asset' & target_id`（按资产检索，由 `idx_audit_target` 复合索引覆盖）。
- `password_enc` 相关：本表**零密文索引、零密文列**。
- **索引口径澄清（对齐 `docs/28_m5_delivery_report.md §6`，消除「零索引 / 无索引」误读）**：`audit_logs` **实建 3 个只读查询索引** `idx_audit_occurred` / `idx_audit_op` / `idx_audit_target`（见 §4.5 冻结 DDL / §6.4 / `002_add_audit_logs.up.sql:49-51`）；文中「零索引」门禁**仅针对 `password_enc` 凭据列**（V-M5-06），**不是「审计表零索引 / 无索引」**；append-only 指**无 `UPDATE` / `DELETE` 路由**（写入只走服务端 sink），不等于无索引。

### 4.2 厂商 Profile（stdlib `encoding/json` 文件，零 schema / 零表 / DEC-M5-03）

> **本小节替代 v1.0 的 `vendor_profiles` 表 DDL。** 厂商 Profile 是**文件 + 进程内 Registry**，不是 DB 表：零 schema 演进、零新增依赖、与凭据库 `.db` 物理隔离。
> **2026-11-13 回填**：下方 JSON 顶层结构、字段映射、加载/写/并发纪律均按已上线代码 `backend/internal/profile/profile.go` 重写（依据 `docs/28_m5_delivery_report.md §6/§7`）。旧草案的顶层 `version`、嵌套 `redfish` / `ipmi`、`model_regex`、`path_overrides` / `boot_override` / `system_id` / `chassis_id`、`data_b64` / `netfn` / `cmd` 与运行时 `Registry.Match` / `SetProfileRegistry` 注入**均不存在或未实现**；裁定口径以代码为事实真源。

**文件位置与隔离纪律**
- 默认路径：`data/profiles/vendorprofiles.json`（`profile.go:61` 常量 `fileName = "vendorprofiles.json"`；`profile.New(dir)` 的 `dir` 为空时回退 `./data/profiles`，与 `.db` 凭据库分开存放）。
- 目录权限 **`0700`**（`dirPerm`）、文件权限 **`0600`**（`filePerm`），常量见 `profile.go:60-64`；与 `.db`/`0600` 同级纪律，防本机其他用户直读。
- **与凭据库物理隔离**：Profile 文件不含任何密文/密钥；若与 `.db` 同盘，备份/恢复流程各自独立（绝不把 Profile 文件混入 `.db` 备份卷的主密钥配对逻辑）。

**JSON 顶层结构（回填：按 `profile.Document` / `profile.Profile`，落 `data/profiles/vendorprofiles.json`）**
```json
{
  "profiles": [
    {
      "name": "dell-poweredge",
      "vendor": "Dell",
      "default_username": "root",
      "redfish_base_path": "/redfish/v1/Systems/System.Embedded.1",
      "oem_commands": ["GetPowerState", "SetBootPxeOnce"],
      "notes": "Dell PowerEdge iDRAC 默认账号提示与 OEM 命令白名单；不含任何口令或密文"
    },
    {
      "name": "hpe-proliant",
      "vendor": "HPE",
      "default_username": "Administrator",
      "redfish_base_path": "/redfish/v1/Systems/1",
      "oem_commands": ["GetHealthStatus"],
      "notes": "HPE ProLiant iLO 默认账号提示；不含任何口令或密文"
    }
  ],
  "bindings": {
    "Dell": "dell-poweredge",
    "HPE": "hpe-proliant"
  }
}
```
> 上例可被 Go `encoding/json` 直接反序列化为 `profile.Document`（`profile.go:32-35`）与 `[]profile.Profile`（`profile.go:22-29`）：顶层**仅** `profiles` + `bindings` 两个键，**无 `version` 字段**；`oem_commands` 为 `[]string`（命令名白名单），不是嵌套对象；`bindings` 为 `map[string]string`（vendor → profile name）。示例值均不含 `OOBAGE` 前缀、不含 `forbiddenKeys` 键名、OEM 命令均匹配 `^[A-Za-z0-9_-]{1,64}$`，可通过 T-95 双拦截。

**字段映射（回填：`backend/internal/profile/profile.go`）**

| 层级 | 字段 | Go 类型 | JSON 键 | 说明 |
|---|---|---|---|---|
| 顶层 `Document` | `Profiles` | `[]Profile` | `profiles` | Profile 列表；文件缺失时 `Load()` 回退空集合 `[]Profile{}` |
| 顶层 `Document` | `Bindings` | `map[string]string` | `bindings` | 厂商 → Profile 名映射（**仅映射，不含任何凭据**）；`Resolve` / `BindingsView` 只读 |
| `Profile` | `Name` | `string` | `name` | Profile 唯一标识；`Get` / `Update` / `Delete` / `Bind` 按名定位 |
| `Profile` | `Vendor` | `string` | `vendor` | 厂商文本（与 `assets.vendor` 对应，作为 `bindings` 的键来源） |
| `Profile` | `DefaultUsername` | `string` | `default_username` | **仅 username 提示**，绝不解密 `password_enc`；为合法提示字段，不在 T-95 黑名单内 |
| `Profile` | `RedfishBasePath` | `string` | `redfish_base_path` | Redfish 基路径提示（配置值；执行链未消费，见下方功能边界） |
| `Profile` | `OEMCommands` | `[]string` | `oem_commands` | OEM 命令**字符串数组**，每项须匹配白名单 `^[A-Za-z0-9_-]{1,64}$` |
| `Profile` | `Notes` | `string` | `notes` | 备注文本（禁含密文 / 凭据字面量） |

**功能边界（代码事实，依据 `docs/28_m5_delivery_report.md §6/§7`）**
> **厂商适配当前为「配置管理 + 只读绑定映射」**：`internal/profile` 仅提供 JSON 文件的加载 / 校验 / 原子写，以及 `List` / `Get` / `Update` / `Delete` / `Bind` / `Resolve` / `BindingsView` / `OEMCommandAllowed`；`internal/ipmi` / `internal/redfish` **执行链未消费 Profile**（未注入 Registry、未按 `asset.vendor` 取 Profile、未走 `SetProfileRegistry`）。
> 草案中的 `model_regex`、`redfish.path_overrides` / `boot_override` / `system_id` / `chassis_id`、`ipmi.oem_commands.data_b64`（`netfn` / `cmd` 字节序列），以及「运行时 `Registry.Match(vendor, model)` 匹配 + 回退 `redfish.DefaultProfile()` + `SetProfileRegistry` 注入 `redfish.Service` + `openConn`/`SetBootPxeOnce` 取 Profile」**均未实现**，属设计意图（28 §6「Profile 结构」行 / §7「文档对齐」项）。如需收敛到运行期匹配，须走变更单并回归 M1~M4 全量契约测试。

> **裁定落地（R-P1-03 / R-P1-06 · 2026-11-14）**：V1.0 **确认收窄**为「配置管理 + 只读绑定展示 + 校验器」，执行链不消费 Profile；上述运行期匹配 / `defaultProfile` 回退 / OEM 字节序列执行**统一推入 V1.1**，需变更单。`Resolve(vendor)` 现状为**精确查表、无 prefix / default 回退**，且执行链无消费方（属为 V1.1 预留的入口），其语义已由 `TestRegistryResolveExactOnly` 锁定。**永久不做**：由 Profile 的 `default_username` 参与真实认证 —— 撞主理人约束 4（`BR-M5-10`），且会把「默认凭据」产品化（详见 `29_p1_ruling.md §8.1`）。

**加载 / 写 / 并发纪律（回填：`backend/internal/profile/profile.go`）**

| 项 | 约定（代码事实） |
|---|---|
| 构造 / 加载 | `profile.New(dir)`（`:74-79`，`dir` 为空回退 `./data/profiles`）+ `Load()`（`:89-118`）：`os.ReadFile` → `ValidateRaw` → `json.Unmarshal` → `Validate`。**文件缺失回退空集合 `Document{Profiles: []Profile{}}`、不报错**（`:93-98`，非「fail-closed 启动拒绝」）；内容非法（凭据键 / `OOBAGE` 密文前缀 / 非法 OEM 命令）由 `ValidateRaw` 返回 `ProfileError{Code:"T-95"}`；草案的 `NewRegistryFromDir` **不存在** |
| T-95 双拦截 | ① `ValidateRaw`（`:122-150`）：扫描**原始 JSON** 每个 profile 的键名黑名单 `forbiddenKeys`（`:49-54`：`password`/`password_enc`/`passwd`/`pwd`/`secret`/`secret_key`/`credential`/`credentials`/`api_key`/`apikey`/`private_key`/`privatekey`/`token`/`token_value`，精确小写匹配）+ `looksLikeCipher`（`:153-157`，值去引号后以 `OOBAGE` 开头）+ `oem_commands` 白名单；② `Validate`（`:160-169`）：对结构化 `Document` 复核每条 `OEMCommands`。白名单 `oemCmdRe = ^[A-Za-z0-9_-]{1,64}$`（`:58`），`OEMCommandAllowed`（`:358`）。`Update` 写前同样跑 `ValidateRaw` + `Validate`（`:215-220`） |
| 原子写 | `Update`（`:192-242`）：`json.MarshalIndent` → 双校验 → `os.MkdirAll(dir, 0700)` → 写 `vendorprofiles.json.tmp`（`0600`）→ `os.Chmod(tmp, 0600)` → `os.Rename` 原子替换；`Delete`（`:245-284`）/ `Bind`（`:287-333`）同款原子写。目录 `0700` / 文件 `0600`（常量 `:60-64`） |
| 并发锁 | `Registry` 用 `sync.RWMutex`（`:67-71`）保护 `dir` / `doc`：`Load` / `Update` / `Delete` / `Bind` 写加 `Lock`，`List` / `Get` / `Resolve` / `BindingsView` / `Dir` 读加 `RLock` |
| 绑定 / 解析 | `Bind(vendor, name)`（`:287-333`）先校验 profile 存在，不存在返回 `CodeProfileNotFound` = **T-100**；`Resolve`（`:336-343`）/ `BindingsView`（`:347-355`）只读映射；**无 `Registry.Match`、无 `model_regex`、无 `DefaultProfile` 回退** |
| 错误码 | `CodeProfileInvalid` = **T-95**（凭据键 / 密文 / 非法 OEM 命令）；`CodeProfileNotFound` = **T-100**（Profile 不存在 / 已被删除，`Delete` `:245-258`、`Bind` `:301-303`）；均由 `ProfileError{Code}` 承载（`:37-46`、`:362-363`）。下游错误码全集实为 **T-90~T-100（11 条）**，见 28 §6 |
| 依赖方向 | `internal/profile` 仅依赖 `stdlib`（`encoding/json` / `fmt` / `os` / `path/filepath` / `regexp` / `strings` / `sync`）；**绝不 import `internal/cred`**、绝不 `Decrypt` / `CredentialOf`（`profile.go:8`） |

- **设计铁律（F-15，保留为设计意图）**：所有差异通过配置而非代码分支；只含默认示例 + 提示 + 占位符；校验器拒绝任何含真实口令/密钥的文件（T-95）。**实现口径以本节回填与 `28 §6` 为准。**

### 4.3 批量编排进程内状态模型（不建表，DEC-M5-02）

> **本小节替代 v1.0 的 `pipelines`/`pipeline_tasks` 两表 DDL。** 批量编排运行态**在进程内**，不落 DB 表；终态经 `audit_logs` 重建。

**进程内结构（提案文本，落 `internal/pipeline`）**
```go
// 不落库；进程内 map 持有
type PipelineJob struct {
    ID        string
    Action    string                     // 扇出动作：pxe-boot / firmware / probe
    Items     map[int64]*PipelineItem    // assetID -> 单资产执行态
    Retry     RetryPolicy
    CreatedAt, UpdatedAt time.Time
}
type PipelineItem struct {
    AssetID   int64
    Stage     pxe.Stage                   // 复用 internal/pxe/task.go Stage 状态机
    Attempts  int
    LastError string
}
type RetryPolicy struct {
    MaxRetries int
    Backoff    time.Duration
    PerItem    bool
}
```

**状态机与 Emit 契约**
- `PipelineItem.Stage` 复用 `pxe/task.go` 的 `Stage` 枚举（待引导→已下发→DHCP→引导文件→脚本→内核→应答→完成 + failed/timeout/cancelled 旁路），`Observe(ev)` **只前进不后退**（`:83-103`）。
- 每次阶段跃迁（含 failed/timeout/cancelled）**Emit 一条 `audit_logs` 事件**：`op`=对应动作（`update`/`probe`/`import`…）、`target_kind='asset'`、`target_id=item.AssetID`、`result=ok|fail`、`detail_masked`=结构化掩码（资产 bmc_ip 作非密标识，绝不记凭据值）、`request_id`=服务端派生。
- 失败按 `RetryPolicy` 有限次数重试（指数退避、脱敏错误码 T-xx）；超出→item 标记 failed，不阻断其他资产（批量隔离）。

**重启重建机制（DEC-M5-02 关键口径）**
- 进程重启后，运行中的批量任务**据 `audit_logs` 重建终态视图**：
  - 对某 `batch` 作业，扫描其关联 `target_kind='asset'` 的审计事件；
  - 已落**终态事件**（succeeded/failed/cancelled/timeout）的 item → 重建为对应**终态**；
  - **未落任何终态事件**的 item（崩溃发生于阶段跃迁之间）→ 标记 **`interrupted`**（粗粒度终态，非精确阶段还原）。
- **已知限制（登记为 §10 RK-11）**：① 进程内运行态不落库，崩溃必丢「进行中」的细粒度进度；② 仅阶段跃迁落审计，故重建只能恢复到「是否终态」，无法精确还原崩溃瞬间所在 Stage；③ 若审计 sink best-effort drop 了部分事件（`dropped>0`，DEC-M5-04），重建视图可能偏差。这些限制由「每次跃迁必落审计 + 运维可观测 `dropped` 计数 + `interrupted` 显式语义」缓解，不在数据模型层补齐（避免引入表）。

### 4.5 完整 `002_add_audit_logs.up.sql`（提案文本，单事务建 1 表）

```sql
-- =============================================================================
-- 002_add_audit_logs.up.sql   user_version: 1 -> 2
-- 用途：M5 新增唯一 1 张表 audit_logs（append-only，承载 N-09）。
-- 地位：运行时 DDL 真源之一（与 001_init.up.sql 并列）。
-- 幂等：CREATE TABLE IF NOT EXISTS / CREATE INDEX IF NOT EXISTS / 版本戳常量。
-- 事务：单事务原子提交；任一步失败自动回滚，user_version 保持 1。
-- 红线：绝不 ALTER/DROP/重建 assets；绝不触碰 password_enc；绝不对其建索引。
-- 厂商 Profile 不建表（走 JSON 文件，见 §4.2）；批量编排不建表（进程内态，见 §4.3）。
-- =============================================================================

BEGIN IMMEDIATE;

-- 审计日志（append-only，04 §8 权威列集；actor 服务端派生；脱敏复用 M1 红线）
CREATE TABLE IF NOT EXISTS audit_logs (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,
    occurred_at       TEXT    NOT NULL,
    actor_type        TEXT    NOT NULL,
    actor_id          TEXT    NOT NULL,
    op                TEXT    NOT NULL,
    target_kind       TEXT,
    target_id         INTEGER,
    result            TEXT    NOT NULL,
    error_code        TEXT,
    request_id        TEXT,
    detail_masked     TEXT,
    duration_ms       INTEGER,
    prev_hash         TEXT,
    hash              TEXT,

    CONSTRAINT ck_audit_actor_type
        CHECK (actor_type IN ('unauthenticated-local','session','service','system')),
    CONSTRAINT ck_audit_op
        CHECK (op IN ('create','update','delete','import','export','probe','login','key_rotate',
                      'pipeline_create','pipeline_update','pipeline_retry','pipeline_skip','pipeline_cancel')),
    CONSTRAINT ck_audit_result
        CHECK (result IN ('ok','fail'))
);

CREATE INDEX IF NOT EXISTS idx_audit_occurred ON audit_logs (occurred_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_audit_op       ON audit_logs (op, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_target   ON audit_logs (target_kind, target_id);

PRAGMA user_version = 2;

COMMIT;
```

---

## 5. 迁移与脚本改造（任务书要求）

### 5.1 迁移算法（遵循 `sql/migrations/README.md §3` 泛化规格）
```go
// README §3 已规格化：升序 NNN_x.up.sql，脚本内自带 PRAGMA user_version=v+1；
// 版本倒挂（current > target）fail-closed 拒绝启动。
target := 2
for v := current; v < target; v++ {
    exec migrations/NNN_x.up.sql   // 自带 BEGIN IMMEDIATE / PRAGMA user_version=v+1 / COMMIT
    assert PRAGMA user_version == v+1
}
```

### 5.2 `002_add_audit_logs.down.sql`（提案文本，仅 DROP 本表）
```sql
-- 002_add_audit_logs.down.sql   user_version: 2 -> 1
-- 仅回退 M5 新增的 audit_logs；绝不触碰 assets / password_enc。
BEGIN IMMEDIATE;
DROP TABLE IF EXISTS audit_logs;   -- 索引随表消亡
PRAGMA user_version = 1;
COMMIT;
```

### 5.3 `migrate.go` 改动点（file:line，提案文本）
| 位置 | 现状 | M5 改造 |
|---|---|---|
| `migrate.go:13-14` | `//go:embed migrations/*.sql` | **无需改**（已通配，能匹配 `002_add_audit_logs.up.sql`） |
| `migrate.go:16` | `const initMigrationFile = "migrations/001_init.up.sql"` | 改为迁移清单/映射，由构建期收集按版本升序：`[]migrationStep{{version:1,file:"001_init.up.sql"},{version:2,file:"002_add_audit_logs.up.sql"}}`，`target = 2` |
| `migrate.go:21` | `ddl, _ := migrationFS.ReadFile(initMigrationFile)` | 改为按 `v` 循环 `ReadFile(migrations[v].file)` |
| `migrate.go:26` | `db.QueryRow("PRAGMA user_version;")` | 保留 |
| `migrate.go:29-42` | `if version == 0 { 执行 001; 断言==1 }` → `if version != 1 { fail-closed }` | 改为 `for v:=current; v<target; v++ { 执行 up(v+1); 断言==v+1 }`；循环后 `if version > target { fail-closed }`（版本倒挂） |
| `migrate.go:40-42` | `if version != 1 { fail-closed }` | 改为 `if version > target { fail-closed }`（二进制比库旧则拒绝启动）；`version` 循环后应 == `target` |

> **关键陷阱**：每个 up 脚本**自带** `BEGIN IMMEDIATE / PRAGMA user_version=N / COMMIT`，`migrate.go` 不再包外层事务，避免嵌套（架构 25 §7.1；`22_m4_data_model.md B.6` 已论证 modernc 支持事务内 `user_version` 多语句整体 Exec）。`002` 仅 `CREATE TABLE audit_logs` + 3 索引 + `PRAGMA user_version=2`，**禁止删/改/重写 `password_enc`**（README §4 红线 1）；迁移 SQL 不得切换 `journal_mode`（红线 4）。

### 5.4 脚本扩展（现状 → 改造，提案文本）
| 对象 | 现状（file:line） | 改造 |
|---|---|---|
| `scripts/check_ddl_sync.sh` | `SRC`/`DST` 单文件常量（`check_ddl_sync.sh:6-7`）；只 `diff -u` 一次（`:11-14`） | 改为遍历 `SRC_DIR/*.up.sql` + `*.down.sql`（`LC_ALL=C sort`）：逐个 diff 真源 ≡ embed 副本；集合双向相等；每个 up 有配对 down；NNN 连续不跳号；up 内 `PRAGMA user_version=N` 与 NNN 一致且最大 N == `migrate.go` target（=2）；任一不符 `exit 1`；M5 额外断言「`002_add_audit_logs.up.sql` 与 `002_add_audit_logs.down.sql` 成对存在」 |
| `scripts/sync_static.sh` | `DDL_SRC`/`DDL_DST` = `001_init.up.sql` 单文件（`sync_static.sh:21-22`）；`cp -f`+`cmp -s`（`:28-30`） | 改为 `DDL_SRC_DIR`/`DDL_DST_DIR`：遍历 `*.up.sql`（及 `.down.sql`）逐个 `cp -f`+`cmp -s`；**清理 DST 中真源已删除的残留 `.sql`**（与其现有「先清残留再覆盖」语义一致）；保留 `GENERATED.md`；幂等。前端镜像逻辑（`REQUIRED`/`check_no_cdn.sh`/manifest）**完全不动** |
| `scripts/check_no_cdn.sh` / `check_licenses.sh` | 不扫 `.sql` | **无需改** |
| `scripts/build.sh` | 步骤 2 sync → 3 check → 9 build | 顺序无需改；仅建议第 3 步打印「已校验 N 个迁移文件」 |

### 5.5 `sql/database.sql` 快照重做（提案文本）
1. 头部：版本改 `user_version = 2`；「唯一真源」表述改为「`sql/migrations/` 下有序迁移集合（001 + 002）」；**「禁止对 `user_version >= 1` 的已上线库直接重跑」阈值改为 `>= 2`**；口令红线小节追加「新增表不含任何口令/BMC 账号/主密钥派生材料」。
2. 事务体内：保留 `assets` 的 `CREATE TABLE` / 4 个 `CREATE INDEX` **逐字不变**；在同一 `BEGIN IMMEDIATE…COMMIT` 内**追加** §4.5 `audit_logs` 全部 DDL 与 3 个新增索引（与 `002_add_audit_logs.up.sql` 语句块**逐字一致**）。**不追加**任何 `pipelines`/`vendor_profiles` 表（DEC-M5-02/03）。
3. 末尾：`PRAGMA user_version = 1` → **`= 2`**（只出现一次）；版本规则补 `2 = M5`；验证期望值改为 `user_version=2` / 表数（excl `sqlite_%`）= 2 / `assets` 仍 14 列 4 索引 / `password_enc` 索引=0。
4. **关键陷阱**：快照是「空库一次性建到最新版」，**不可**把 002 的 `BEGIN IMMEDIATE` / `PRAGMA user_version = 2` / `COMMIT` 嵌套进 001 事务（SQLite 不支持嵌套，且中间 `=1` 会把版本戳回退）。须合并成单事务、末尾只写一次 `=2`。
5. 一致性验证：`check_ddl_sync.sh` 扩展后，从快照抽取 `CREATE TABLE`/`CREATE INDEX` 分别与 001、002 真源逐字 diff；并加一条用例——比较「`sqlite3 < database.sql` 建出的空库」与「`migrate.go` 0→1→2 升级出的库」的 `sqlite_master` 完全一致。

### 5.6 `sql/seed/dev_seed.sql` 同步（提案文本）
1. **`audit_logs` 无需种子**（审计为运行时生成，非种子数据）——种子保持空，或**不写任何 `audit_logs` 插入**；绝不伪造密文/OOBAGE/审计 actor。
2. **厂商 Profile 不走 SQL 种子**：默认厂商 Profile 以**文件**形式随 `data/profiles/vendorprofiles.json` 分发（§4.2），由 `profile.New(dir)` + `Load()` 启动时加载（**草案 `NewRegistryFromDir` 不存在**，见 §4.2 回填 / 28 §6）；**不在 `dev_seed.sql` 写任何 Profile 表/行**（因为不建表）。
3. 现有 `assets` 8 行种子**逐字保留**（期望值 `COUNT(*) FROM assets` = 8 不变）；头部「前置：必须先执行 `sql/database.sql` 令 `user_version = 1`」改为 **`= 2`**；保留「★ 严禁生产库 ★」。
4. 文末验证 SQL 增加：`COUNT(*) FROM sqlite_master WHERE name LIKE 'idx_%'` = 4(原)+ 3(audit) = 7、`PRAGMA user_version` = 2；负向用例补 `audit_logs` CHECK。
5. **不得在任何种子中伪造密文**；JSON 默认 Profile 文件同样禁含 `OOBAGE`/真实口令。

---

## 6. 实体清单 / 状态机 / 数据权限 / 索引（输出模板 §1/§4/§5/§6）

### 6.1 实体清单

| 实体 | 落点 | 说明 | 关系 |
|---|---|---|---|
| Asset（既有） | `assets` 表 | M1 台账+凭据，14 列 | 被 `audit_logs.target_id` **逻辑引用**（无 FK） |
| AuditLog | `audit_logs` 表（唯一新增表） | append-only 审计（§8 权威列集） | 与 `assets` 逻辑引用；无 UPDATE/DELETE |
| VendorProfile | `data/profiles/vendorprofiles.json` 文件 + 进程内 `Registry` | 厂商差异归一化（禁口令，零 schema） | `bindings`（vendor → profile name）只读映射 + `Resolve`/`BindingsView`；执行链未消费 Profile（§4.2 回填 / 28 §6） |
| PipelineJob / PipelineItem | `internal/pipeline` **进程内 map**（不落库） | 批量编排运行态 + `RetryPolicy` | 每次跃迁 Emit `audit_logs`；重启据审计重建终态（DEC-M5-02） |

### 6.2 状态枚举与状态机
| 实体 | 状态机 | 落点 |
|---|---|---|
| `audit_logs` | **无状态机，append-only**；写入后不更新；防篡改链 `prev_hash`→`hash`（可选） | 持久（DB 表） |
| `PipelineItem`（进程内） | 复用 `pxe.Stage`：待引导→已下发→DHCP→引导文件→脚本→内核→应答→完成 + failed/timeout/cancelled；只前进不后退；失败按 `RetryPolicy` 重试 | 进程内（不落库）；终态经 `audit_logs` 重建 |
| `VendorProfile` | 无状态机；只读 `bindings` 映射，无 `DefaultProfile` 回退（设计意图未实现，见 §4.2 回填 / 28 §6） | 文件 + 进程内 Registry |

### 6.3 数据权限 / 数据归属字段（scope）
- **M5 不引入登录/RBAC/账号体系**（N-08/N-M5-02）：`audit_logs` 对本机操作者**统一可读**（降级），append-only 不可篡改；访问分级（审计员/只读观察者）留 N-08。
- 无多租户 `tenant_id`/`owner_id`（M1 延后项 N-04/N-05 类，M5 不建；若 M2+ 引入登录/RBAC 需全量回填，见 `04_m1_data_model.md §8` 扩展点）。
- `actor_type`/`actor_id`（审计）均由**服务端派生**，绝不取客户端字段（防伪造）。

### 6.4 索引清单（M5 新增，仅 `audit_logs`，零外键）

| 表 | 索引 | 字段 | 类型 | 理由 |
|---|---|---|---|---|
| `audit_logs` | `idx_audit_occurred` | `(occurred_at DESC, id DESC)` | 普通复合 | 时间范围查询（默认倒序） |
| `audit_logs` | `idx_audit_op` | `(op, occurred_at DESC)` | 普通复合 | 按动作检索（对应早期草案 `action` 维度） |
| `audit_logs` | `idx_audit_target` | `(target_kind, target_id)` | 普通复合 | 按资产/实体检索（对应早期草案 `asset_id` 维度：`target_kind='asset'` 时 `target_id` 即 asset_id） |

> 全库显式 `idx_%` 计数：**4（原 assets）+ 3（audit）= 7**。UNIQUE 自动索引：1（仅 assets，`uq_assets_bmc_ip`）。`password_enc` 索引数恒 **0**。`assets` CHECK 9 逐字不变。`vendor_profiles`/`pipelines`/`pipeline_tasks` **不建表**，故无对应索引。
> **口径（对齐 `docs/28_m5_delivery_report.md §6`）**：`audit_logs` 的 3 个 `idx_audit_*` 是**只读查询索引**（非「审计表零索引 / 无索引」）；「零索引」门禁仅针对 `password_enc` 凭据列（V-M5-06）；append-only 指无 `UPDATE`/`DELETE` 路由。详见 §4.1 索引口径澄清。

---

## 7. 安全红线声明（任务书要求 + 数据库变更门禁）

### 7.1 `assets.password_enc` 与既有约束零触碰
- 不 ALTER / DROP / 重建 `assets`；不修改 `password_enc` 列类型；不 `UPDATE` 密文；不对其 / `vendor` / `username` / `tags` 建索引（`001_init.up.sql:12`、`sql/migrations/README.md:51-52`、`sql/README.md:79`）。
- 9 个 `ck_assets_*` CHECK、`uq_assets_bmc_ip`、4 个 `idx_assets_*` 全部逐字保留（V-M5 期望值见 §8）。
- 密文格式 `OOBAGE1:<salt16>:<age_ct>` 自带版本头，CHECK 只校验族前缀 `OOBAGE`，便于 `OOBAGE2` 平滑升级（`sql/migrations/README.md:53`）。

### 7.2 新增表 / 文件零敏感值
- `audit_logs` **不存任何明文口令 / BMC 账号 / 主密钥派生材料 / `OOBAGE` 密文**；`detail_masked` 脱敏复用 M1 红线。
- 厂商 Profile **JSON 文件**同样零敏感值：`default_username` 仅「username 提示」文本，绝不解密 `password_enc`；T-95 `ValidateRaw` + `Validate` 双拦截（键名黑名单 / `OOBAGE` 前缀 / OEM 命令白名单，见 §4.2 / 28 §6）拒绝含凭据键或密文形态的文件（BR-M5-02）；`oem_commands` 为 `[]string` 命令名白名单（`^[A-Za-z0-9_-]{1,64}$`），**不含任何 base64 字节序列或嵌套 IPMI/Redfish 对象**（草案结构属设计意图，见 §4.2 回填 / 28 §6）。

### 7.3 凭据调用边界
- M5 编排/Profile/审计层**零 `Decrypt`/`CredentialOf` 调用点**；凭据解密收敛于 `internal/ipmi` + `internal/redfish`（F-02/F-11）。`assets.password_enc` 仅被 M5 用于「节点组凭据判空」（只读 `has_credential` 派生），不解密、不展示（BR-M5-06/10）。

### 7.4 脱敏红线（复用 M1 §14.2 + `04 §8`）
- `detail_masked` / 日志**严禁**写：主密钥 / KEK / age passphrase / `password` 明文 / `password_enc` 密文 / 解密后凭据值 / CSRF token / 完整请求体 / raw multipart / DB 文件路径 / `username` 值 / BMC 响应原文。
- `bmc_ip` 可作非密标识；`target_kind`/`target_id` 为实体引用，不泄露凭据。

### 7.5 厂商 Profile 文件隔离纪律（DEC-M5-03 新增红线）
- 文件与 `.db` 凭据库**物理隔离**存放；目录 `0700`、文件 `0600`；**文件缺失回退空集合、不报错，内容非法返回 T-95**（非「加载失败 fail-closed 启动拒绝」，见 §4.2 回填 / 28 §6）；`Update`/`Delete`/`Bind` 原子写（`vendorprofiles.json.tmp` + `os.Rename`）+ `sync.RWMutex` 并发保护（§4.2）。
- 不把 Profile 文件纳入 `.db` 备份的主密钥配对逻辑（二者独立保管）。

---

## 8. 验证口径（任务书要求）

| # | 验证项 | SQL / 命令 | **期望值** |
|---|---|---|---|
| V-M5-01 | 版本戳 | `PRAGMA user_version;` | **`2`** |
| V-M5-02 | 完整性 | `PRAGMA integrity_check;` | **`ok`** |
| V-M5-03 | 外键 / 日志模式 | `PRAGMA foreign_key_check;` / `PRAGMA journal_mode;` | **空结果** / **`delete`** |
| V-M5-04 | 表数（excl `sqlite_%`） | `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%';` | **`2`**（assets + audit_logs） |
| V-M5-05 | `assets` 列数 / CHECK 9 / UNIQUE 1 | `pragma_table_info('assets')` / `ck_assets_*` / `unique=1 AND origin='u'` | **14** / **9** / **1**（逐字不变） |
| V-M5-06 | `password_enc` 零索引 | `sqlite_master WHERE tbl_name='assets' AND sql LIKE '%password_enc%'` | **`0`** |
| V-M5-07 | 新表存在 | `SELECT COUNT(*) FROM sqlite_master WHERE name IN ('audit_logs');` | **`1`** |
| V-M5-08 | 全库显式 `idx_%` | `sqlite_master WHERE type='index' AND name LIKE 'idx_%'` | **`7`**（4 assets + 3 audit） |
| V-M5-09 | 新表 CHECK 生效 | 插入非法 `actor_type`/`op`/`result` | 分别报对应 CHECK |
| V-M5-10 | 迁移文件集合 | `ls project/sql/migrations/` | **`001_init.up.sql` + `001_init.down.sql` + `002_add_audit_logs.up.sql` + `002_add_audit_logs.down.sql` + `README.md`** |
| V-M5-11 | DDL 快照一致 | `bash project/scripts/check_ddl_sync.sh` | `exit 0` + 全部 `NNN_*.sql` 逐字一致 |
| V-M5-12 | 审计 append-only | 尝试 `UPDATE/DELETE audit_logs` | 应用层拒绝（无路由）；DB 层不授予写改删权限 |
| V-M5-13 | 凭据调用边界 | 静态扫描 `Decrypt`/`CredentialOf` 生产调用点 | 仅 `internal/ipmi` + `internal/redfish`；`internal/pipeline`/`internal/profile`/`internal/audit` 零命中 |
| V-M5-14 | 厂商 Profile 文件 | `ls data/profiles/vendorprofiles.json` + JSON 校验 | 文件存在、`0700` 目录 / `0600` 文件、解析成功、零 `OOBAGE`/真实口令字面量 |
| V-M5-15 | 无冗余表 | `SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%';` | **仅 `assets` + `audit_logs`**（无 `pipelines`/`pipeline_tasks`/`vendor_profiles`） |

> M1 既有 V-01~V-20、`sql/README.md §7`、**全部继续成立且期望值不变**（含 `SELECT COUNT(*) FROM assets` = 8）。

**`check_ddl_sync.sh` 扩展后通过标准**：`exit 0`；全部 `NNN_*.up.sql` + `NNN_*.down.sql` 真源 ≡ embed 副本逐字一致；集合双向相等（无缺失/无孤儿）；up/down 成对；NNN 连续不跳号；up 内 `PRAGMA user_version=N` 与 NNN 自洽；最大 N == `migrate.go` target（=2）；任一失败 `exit 1`。

---

## 9. HARD_GATES 数据库变更专用 10 项门禁（M5 落地必填）

> 以下为 M5 新增 1 表（+1 JSON 文件 + 进程内态）的门禁矩阵，落地前须逐项闭环（参照 `sql/README.md §8` 上线步骤）。范围已按 DEC-M5-02/03 收窄（仅 `audit_logs` 一表），但 10 项门禁逐条仍须过。

| # | 门禁项 | M5 填写 |
|---|---|---|
| 1 | **变更目的** | 新增审计表 `audit_logs`（append-only，承载 N-09 全量审计）；厂商 Profile 走 JSON 文件（DEC-M5-03，零 schema）；批量编排态进程内 + 审计落盘重建（DEC-M5-02，不建表）；不影响 M1 既有资产/凭据表 |
| 2 | **影响表/字段/索引/约束** | 新增 1 表（`audit_logs`，14 列 + 3 命名 CHECK + 3 索引）；`assets` 零改动；`password_enc` 零索引；**无 `pipelines`/`pipeline_tasks`/`vendor_profiles` 表**（DEC-M5-02/03） |
| 3 | **兼容性分析** | 正向迁移只 `CREATE` 不 `ALTER`，既有 `user_version=1` 库安全升级到 2；`assets` 14 列/4 索引/9 CHECK 逐字不变；密文版本头 CHECK 只校验族前缀（兼容 OOBAGE2） |
| 4 | **迁移 SQL** | `sql/migrations/002_add_audit_logs.up.sql`（§4.5，单事务建 `audit_logs` + 3 索引 + `PRAGMA user_version=2`） |
| 5 | **回滚 SQL** | `sql/migrations/002_add_audit_logs.down.sql`（§5.1，DROP `audit_logs` + `PRAGMA user_version=1`；**禁止回退到 `001_init.down.sql`**） |
| 6 | **测试数据与步骤** | `audit_logs` 无种子、`assets` 种子逐字保留；跑 §8 V-M5-01~15；测试库演练 `001→002→down→001`；JSON 默认 Profile 文件经 T-95 校验 |
| 7 | **备份方案** | 升级前按 `sql/README.md §5` 完成 `.db` 备份（单文件 `journal_mode=DELETE`）+ 记录**主密钥来源标识**（不记值）；数据库回滚与主密钥配对；Profile JSON 文件独立保管（不混入 `.db` 备份卷） |
| 8 | **上线步骤** | 预检 → 备份 → 停服 → 测试库演练 → `migrate.go` 自动 `1→2` → 核对主密钥 → 启动自检 → 跑 §8 验证 → 冒烟（E-70~） |
| 9 | **验证 SQL** | §8 V-M5-01~15；`check_ddl_sync.sh` 扩展后通过；`sqlite_master` 表数 = 2、`idx_%` = 7、`password_enc` 索引 = 0 |
| 10 | **失败后的恢复策略** | 迁移失败：`user_version` 保持 1、事务回滚，启动时报错退出（fail-closed）；回退用 `002_add_audit_logs.down.sql` 仅 DROP 新表（不碰 `assets` 密文）；`.db` 损坏用备份+同主密钥恢复；**禁止用 `001_init.down.sql`**（销毁性 DROP 整表） |

---

## 10. 数据迁移风险清单（任务书 done 标准 + 沿用 `22 §8` 风格）

| # | 风险 | 触发 / 影响 | 等级 | 缓解 |
|---|---|---|---|---|
| **RK-01** | **误触碰 `password_enc`** | M5 迁移 ALTER/DROP `assets` 或其列、建敏感索引 | **高** | `002_add_audit_logs.up.sql` 纯 `CREATE TABLE`（新表）+ 索引；静态扫描 + §8 V-M5-05/06/07 断言 |
| **RK-02** | **`migrate.go` 硬编码 0→1** 漏迁移 | 既有 `user_version=1` 库不执行 002；`>1` fail-closed | **高** | 改循环（§5.3）；`for v:=current; v<target; v++`；每步断言 `==v+1` |
| **RK-03** | **embed 镜像不同步** | `sync_static.sh` 只 `cp 001`，002 进不了 `//go:embed` | **高** | §5.4 遍历同步 + `check_ddl_sync.sh` 集合相等断言；`build.sh` 保持「先 sync 后 check 后 build」 |
| **RK-04** | **`001_init.down.sql` 销毁性** | 误用会 DROP 整表销毁密文 | **高** | 回滚只允许 `002_add_audit_logs.down.sql`（只 DROP 新表）；禁止用 001 down；迁移前 `.db` 备份+主密钥配对 |
| **RK-05** | **`database.sql` 快照版本戳回退** | bump 后只改末尾 `PRAGMA` 而忘了整体重做 | **中高** | §5.5 整体重做（单事务、末尾只写一次 `=2`、阈值 `>=2`）；加「快照建库 vs migrate 升级」`sqlite_master` 逐字比对用例 |
| **RK-06** | **DDL 真源/副本漂移** | `check_ddl_sync.sh` 只 diff 001 | **中高** | §5.4 通用化；额外断言 `002_add_audit_logs.*` 成对存在 |
| **RK-07** | **种子/默认文件伪造密文/审计** | `dev_seed.sql` 写 `OOBAGE*` 占位 → 启动解密自检 fail-closed；JSON Profile 含真实口令 | **中** | §5.6：`audit_logs` 无种子、`assets` 种子逐字保留；JSON 默认 Profile 经 T-95 `ValidateRaw` + `Validate` 双拦截（14 键黑名单 / `OOBAGE` 前缀 / OEM 白名单，见 §4.2 / 28 §6） |
| **RK-08** | **审计 append-only 误开 UPDATE/DELETE** | 数据被篡改，破坏 N-M5-05 不可篡改 | **中** | DB 层不授予写改删权限；无更新/删除路由；防篡改链 `prev_hash`→`hash`（可选） |
| **RK-09** | **并发写审计（单连接争用）** | 批量编排高频审计写阻塞业务 | **中** | 异步有界 channel sink（DEC-M5-04，cap 1024）+ 单写 goroutine + 批量多行 INSERT（batchMax 50 / flush 200ms）；严禁擅改 `journal_mode=WAL` 或 `SetMaxOpenConns`（R-M5-2 裁定） |
| **RK-10** | **厂商 Profile JSON 校验器未拒绝真实口令** | 出厂/用户 Profile 含明文口令（T-95 漏拦） | **中** | T-95 `ValidateRaw` + `Validate` 双拦截（14 键黑名单 / `OOBAGE` 前缀 / OEM 白名单，见 §4.2 / 28 §6）+ `default_username` 仅提示；文件缺失回退空集合、内容非法返回 T-95（非 fail-closed 启动拒绝） |
| **RK-11** | **进程内编排态丢失 / 审计重建偏差（DEC-M5-02 已知限制）** | 崩溃丢「进行中」细粒度进度；仅阶段跃迁落审计，重启只能重建「是否终态」，无法精确还原崩溃所在 Stage；sink best-effort drop 致视图偏差 | **中** | 每次跃迁必落审计；未落终态 item 标记 `interrupted`（显式语义）；运维可观测 sink `dropped` 计数；重要批量作业以审计终态视图为权威、避免依赖内存态跨重启 |

---

## 11. 给下游的输入摘要

| 对象 | 必须继承的约定 |
|---|---|
| **主理人（team-lead）** | 核心结论：**M5 仅新增 1 表 `audit_logs` + 1 JSON 文件 + 进程内编排态、`user_version` 1→2、单个 `002_add_audit_logs` 迁移、零外键、不碰 `password_enc`、Profile 走 JSON（DEC-M5-03）、批量编排不建表（DEC-M5-02）、actor 采用 §8 模型、不引入 RBAC**；`04 §8` 已锁定审计列集，本文不重复改；文档 24/25/27+ 不受占用 |
| **M5 架构师（arch-m5）** | 以 `25_m5_architecture.md` DEC-M5-01~09 为权威；本文是其数据模型层裁定（单表 + JSON + 进程内态） |
| **M5 后端（be-m5）** | 实现 `audit_logs` DAO + §5.3 `migrate.go` 循环（target=2）+ §5.4 脚本；`internal/profile`（JSON 加载 + `sync.RWMutex` + 原子写 + 0700/0600）、`internal/pipeline`（进程内态 + 阶段跃迁 Emit 审计 + 重启重建 `interrupted`）、`internal/audit`（sink + 只读查询）；三包均不 import `internal/cred` |
| **M5 前端（fe-m5）** | E-70~ 全部 200+固定文案 Toast（D-05、零插值）；审计查询只读展示；Profile 编辑面禁填真实口令（T-95 拦截） |
| **QA（#60 复用）** | 跑 §8 V-M5-01~15；`check_ddl_sync.sh` 扩展后通过；补 §10 风险用例；进程内编排重启重建 `interrupted` 端到端按 RK-11 标注「未实际验证」 |
| **安全工程师（#44 复用）** | 复核 §7（password_enc 零触碰、零敏感值、凭据边界、脱敏红线、JSON 隔离）；M5-R-04（append-only）、M5-R-06（不引入 RBAC）、M5-R-07（凭据边界 MTC-10）、M5-R-12（actor 注入）、§8 V-M5-12/13 静态断言 |
| **运维 / 主理人** | M5 不 bump 版本外的备份流程不变；`.db` 备份仍与主密钥配对；回滚用 `002_add_audit_logs.down.sql`（只 DROP 新表），禁止用 `001_init.down.sql`；Profile JSON 文件独立保管 |

---

## 12. 待确认项（非阻塞，均给出默认可执行取值）

> **本节遗留项为空**：DEC-M5-02/03 已锁定单表 + JSON 文件范围，A-M5-01 已闭环，本文全部设计决策与 `25_m5_architecture.md` DEC-M5-01~09 对齐，无待主理人裁决的开放问题。

| 编号 | 事项 | 本文默认 | 影响 |
|---|---|---|---|
| Q-M5-01 | 审计写入时机（同事务 vs outbox 异步） | **异步有界 sink**（DEC-M5-04），失败不阻断业务 | 性能/一致性权衡，不改 schema |
| Q-M5-02 | 审计保留策略 | 180 天滚动 / 按大小归档到加密文件（§8），归档禁含敏感值 | 运维策略，不改 schema |
| Q-M5-03 | `duration_ms` 是否入库 | **入库（可选列）**，承 M1 stdout 映射 | §4.1 已列；§8 未单列 |
| Q-M5-04 | 厂商 Profile 出厂默认 | 随 `data/profiles/vendorprofiles.json` 分发，启动时 `profile.New(dir)` + `Load()` 加载（**草案 `NewRegistryFromDir` 不存在**，见 §4.2 回填 / 28 §6）；生产态以文件为准 | 文件即「种子」，无 SQL 表种子 |
| Q-M5-05 | 批量编排重启重建精度 | 仅重建「是否终态」；未落终态标记 `interrupted`（RK-11） | 进程内态不落库，已登记为已知限制 |
| Q-M5-06 | `prev_hash`/`hash` 防篡改链是否启用 | 默认**建列但可选填**；M5 先不强制链校验 | 后续强化审计不可篡改 |
| Q-M5-07 | `Profile.SystemID()/ChassisID()` 扩展 | DEC-M5-03 可选子项，消除 `realclient.go:25` 常量，零破坏性；**设计意图，未实现，见 §4.2 回填 / 28 §6** | 建议项，不影响 schema |

---

> **文档结束**　|　`project/docs/26_m5_data_model.md` v1.1　|　数据建模师（库清源 / dm-m4）
> 落盘范围：**仅本文一个文档**；未修改任何代码、SQL（除本文提案文本外）、脚本或其它文档（含 `04_m1_data_model.md §8` 已锁定未改）。v1.0 的 `vendor_profiles`/`pipelines`/`pipeline_tasks` 三表草案被 `25_m5_architecture.md` DEC-M5-02/03 否决，本文据此收窄。文中 DDL / JSON 规格 / 脚本改造均为提案文本，落地须走 §9 HARD_GATES 10 项门禁并实测。**2026-11-13 回填（v1.1-r1）**：§4.2 与全文旧术语按已上线代码为事实真源回填（依据 `docs/28_m5_delivery_report.md §6/§7`），零代码 / 零 DDL / 零脚本改动；本文其余章节保留为设计意图。
