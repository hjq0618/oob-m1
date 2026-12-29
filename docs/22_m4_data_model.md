# M4「iPXE 装机服务」· 数据模型评估（22_m4_data_model）· v1.0

> 阶段：M4（iPXE 装机服务）　|　评估角色：数据建模师（库清源 / dm-m4）
> 依据基线：M1（`04_m1_data_model.md`、`sql/migrations/001_init.up.sql`、`sql/database.sql`、`sql/seed/dev_seed.sql`、`sql/README.md`、`sql/migrations/README.md`、`backend/internal/store/{migrate,db,asset_repo}.go`、`scripts/{check_ddl_sync,sync_static,build}.sh`）、M2（`11_m2_architecture.md` DEC-M2-04）、M3（`17_m3_data_model.md`、`18_m3_delivery_report.md`）、M4 Phase-0 定盘产物（`19_m4_prd.md`）、源方案 `00_source_plan.md` §5 许可证红线 / §7.4 / §7.5、`03_m1_architecture.md` §7.3 D-05 / §14.2 日志脱敏、`HARD_GATES.md`
> 风格：沿用 `17_m3_data_model.md`「零 schema 变更」的论证格式（结论速览 → 逐项裁定 → 不改动声明 → 替代/可选预案 → 门禁提示 → 给下游摘要）
> **本文只做数据模型裁定与草案，不修改任何代码、不修改任何 SQL 文件**（遵照任务书）。文中全部 DDL / 脚本改造均为**写在文档内的提案**，供主理人裁定后由下游落地。
> **文档编号纪律**：M4 文档自 19 起；本文固定为 `project/docs/22_m4_data_model.md`，**不占用 19 / 20 / 21 / 23**。
> 执行模式：**严格模式**（任务涉及「文件上传〔ISO 导入〕 / 用户隐私与日志脱敏 / 静态编译发布 / 新增对外网络监听面 / 数据库变更门禁」多类 `HARD_GATES.md` 场景）。但因为**基线裁定为零 schema 变更**，M4 本体**不触发**「数据库变更专用门禁 10 项」；该 10 项门禁仅在 §10 附录 B 的「不启用预案」被正式批准时适用（与 M3 §9 同构）。

---

## 0. 依据、输入与边界声明

### 0.1 关键既有事实（已逐文件打开核验，非引用转述）

| # | 事实 | 来源（实际核验） | 对 M4 的含义 |
|---|---|---|---|
| F-01 | `assets` 表 14 列、`uq_assets_bmc_ip` 表级 UNIQUE、9 个命名 `ck_assets_*` CHECK、4 个显式 `idx_assets_*` 索引；`PRAGMA user_version = 1` | `001_init.up.sql:17-75`；本次临时库实测 | M4 若加表/加列，必须绕开这一整块冻结结构；零变更则整块逐字不动 |
| F-02 | `password_enc` 是只读密文（`OOBAGE` 版本头 CHECK）、禁索引；`AssetView` / `selectCols` 显式列白名单投影，绝不含该列 | `001_init.up.sql:24,53-55`；`asset_repo.go:14-36` | 凭据通道与 `assets` 表是**同一份 `.db` 文件**；任何迁移/回滚都作用于含密文的文件 |
| F-03 | `migrate.go` 硬编码 `initMigrationFile = "migrations/001_init.up.sql"`、目标 `= 1`；`version==0` 才执行 001，`version!=1` 一律 `unsupported database user_version` 报错 | `migrate.go:16-44` | **只支持 0→1**；bump 到 2 必须重写循环与 fail-closed 分支 |
| F-04 | `//go:embed migrations/*.sql` 已是通配；但 `backend/internal/store/migrations/` 目录内**当前只有 `001_init.up.sql` 一个文件** | `migrate.go:13-14`；`Glob` 实测 | 通配本身不用改；缺的是「把新文件同步进该目录」与「循环执行」 |
| F-05 | `check_ddl_sync.sh` 只 `diff` 一个 `001_init.up.sql`（SRC/DST 均为单文件常量） | `check_ddl_sync.sh:6-15` | 新增任何 `002_*.sql` 都不会被门禁发现（静默漂移风险） |
| F-06 | `sync_static.sh` 只 `cp` 一个 `001_init.up.sql` 到 embed 镜像目录（DDL_SRC/DDL_DST 单文件常量） | `sync_static.sh:21-30` | 即使把 `002` 写进真源 `sql/migrations/`，也不会进入 `//go:embed` 视野 |
| F-07 | `build.sh` 顺序为「2 sync_static → 3 check_ddl_sync → … → 9 go build」 | `build.sh:37-70` | 两个脚本是构建期 DDL 一致性的唯一守门点，改造须保持该顺序 |
| F-08 | `sql/database.sql` 是「由 001 派生的完整快照」，头部明令 **禁止对 `user_version >= 1` 的已上线库重跑**（会把版本戳回退、破坏迁移链） | `database.sql:8-21` | bump 到 2 后快照必须整体重做，且该禁令阈值要同步改为 2 |
| F-09 | `dev_seed.sql` 8 行种子、全部 `NULL password_enc`、固定 UTC RFC3339、`INSERT…SELECT…WHERE NOT EXISTS` 幂等、严禁生产库 | `dev_seed.sql:31-81` | 新增表须同步补种子与期望值，且**不得伪造密文**（A-02 启动解密自检） |
| F-10 | `002_add_audit_logs`（1→2）已预留给 **M5 审计日志表** | `sql/migrations/README.md:24`、`database.sql:155`、`04_m1_data_model.md §8`、`17_m3_data_model.md §5.4` | M4 若占 `002`，M5 必须顺移 `003`（2→3），并连带改 4 份文档 |
| F-11 | M2 SOL 会话（DEC-M2-04）、M3 虚拟介质/固件/库存/日志（R-03/04/05）**均为进程级内存态，零 schema 变更** | `11_m2_architecture.md §6`、`17_m3_data_model.md §1/§2` | 运行态不落库是本项目已确立的架构惯例 |
| F-12 | M4 PRD 已定盘：**A-PXE-05 / BR-PXE-18 默认零 schema 变更**；`N-PXE-13` 把「持久化装机任务历史 / 新增数据库表或列」列为**需求变更单 + §10.6 门禁**才可做；`AC-PXE-23` 要求 `check_ddl_sync.sh`「DDL 逐字一致（零 schema 变更）」 | `19_m4_prd.md:40,116,125,507,689,845,945,994` | 数据建模师**不应单方面推翻**已落盘的 Phase-0 产品裁定 |
| F-13 | M4 PRD 明确：批量编排 / 厂商 Profile / 审计日志属 **M5**；装机任务是**单机、进程内瞬时**；`opt-in` 启用状态**默认不跨重启持久化**（M4-R-15：重启自动开放对外监听是风险） | `19_m4_prd.md:81,116,406,490,506,754-755,845` | 「任务状态落库」「启用状态落库」都直接违反产品/安全裁定 |
| F-14 | 4 份默认应答模板为**自研纯文本、经 `//go:embed` 内嵌**；GPLv2 二进制（iPXE/wimboot）**必须独立资源文件分发、不内嵌不伪造**；资源清单 manifest 的 `present` 字段「由校验计算，不伪造」 | `19_m4_prd.md:23,99,110,113,455-459,493`；`00_source_plan.md §5` | M4 可服务的内容**天然是文件**；把「文件是否存在」写进库等于制造陈旧态 |
| F-15 | D-05：Web 管理面业务失败一律 `200 + Toast/片段`，绝不 4xx；数据面协议 ERROR/404/静默丢弃是协议语义，不适用 D-05 | `03_m1_architecture.md §7.3`；`19_m4_prd.md:19,204,541` | 新增配置文件的读写失败必须映射到 200+固定文案 Toast |
| F-16 | 日志脱敏白名单：仅 `asset_id / bmc_ip / action / result / duration_ms / code`；禁 `username` 值、口令、密文、主密钥、CSRF、请求体、**DB 文件路径** | `03_m1_architecture.md §14.2`；`19_m4_prd.md §10.4` | 配置文件含 `target_ip / gateway / next_server / 路径`，**全部禁止进日志** |

> **本次实际执行的验证**（临时库位于系统 `%TEMP%`，**未在项目目录创建/修改任何文件**）：Python 3.13.14 + SQLite 3.53.1 下，实测 001 基线计数（§9）、以及附录 B 的 `002` 预案在「空库 0→1→2」与「既有 M1~M3 库 1→2」两条路径上的语法 / CHECK / UNIQUE / 索引 / 幂等 / 成对回滚 / `assets` 行与 `password_enc` 原样保留。**未在目标运行时 Go 1.22.5 + modernc.org/sqlite v1.29.10 实测**（见 §7.3「未实际验证」标注）。

### 0.2 与 `19_m4_prd.md` A-PXE-05 的关系

A-PXE-05 把「装机任务状态是否落库」的裁决权明确交给「**数据建模 + 架构师**」（`19_m4_prd.md:994`）。本文即履行该裁决：

- **维持** A-PXE-05 的默认（零 schema 变更），并补齐它尚未给出的部分：**装机 Profile / 应答模板「用户跨重启需要保留」这一持久化需求的确切落点**（任务书要求③）。
- 任务书「M4 要管理装机 Profile、资源清单、装机任务状态与菜单」描述的是**数据域**，不等于「必须入 SQLite」。本文按**数据性质**拆成三类（§0.4），分别落到「配置文件 / 文件系统 / 进程内存」，从而既满足持久化诉求，又不把 `.db` 拖进对外数据面。
- 若主理人在评审后**书面推翻** A-PXE-05，§10 附录 B 已备好完整、可执行、已实测的 `002` 提案与 `migrate.go` / 两个脚本 / 快照 / 种子的改造清单，无需二次设计。

### 0.3 边界声明

- 不推翻 M1 冻结基线（A-01~A-12、DEC-01~06）、M2（DEC-M2-01~07）、M3（R-01~R-06 / DEC-M3-01/03）、M4 PRD 已定盘项。
- **不设计接口正文 / 不写 Go 业务代码 / 不改任何 SQL 文件**；文中 DDL 与脚本片段均为提案文本。
- 不占用文档 19 / 20 / 21 / 23；本文只落盘 `22_m4_data_model.md`。
- 本文不含任何真实 BMC 地址、真实口令、真实密文、主密钥值；验证用的密文形态串仅为 `OOBAGE1:AAAA:BBBB` 占位格式串。
- 不涉及金额 / 库存 / 订单；M4 无并发扣减类需求。幂等性由「单写者 + 原子 rename + 内容哈希」保证（§4.3/§4.4）。

### 0.4 三类 M4 数据的性质区分（本裁定之骨架）

| 类别 | 数据 | 性质 | 权威源 | 落点 | 跨重启 |
|---|---|---|---|---|---|
| **Ⅰ 配置态**（用户编排，需持久化） | 数据面服务配置（监听/端口/DHCP 模式/资源根/next-server）、装机 Profile（OS 类型/版本/内核/initrd/应答模板/变量）、用户自定义应答模板覆盖 | 用户 authored、低频写、结构化、量小 | 用户 | **本地配置文件**（JSON / 纯文本，原子写） | ✅ **保留** |
| **Ⅱ 资源态**（可分发 / 可重建） | manifest 声明式清单、GPL 引导镜像、ISO 导入产物（vmlinuz/initrd）、生成的 ipxe 脚本 / 菜单 / 渲染后应答文件 | 文件即数据；`present`/SHA256 是**对文件系统的实时观测** | 文件系统 | **本地资源目录**（只读服务根） | ✅ 保留（二进制）/ ✅ 可重建（产物） |
| **Ⅲ 运行态**（观测性瞬时） | `opt-in` 启用/停用状态、服务状态机、装机任务状态与阶段时间线、清单校验结果、DHCP/TFTP/HTTP 会话与计数 | 进程级、高频、崩溃后必然陈旧 | 进程内存 | **进程内存**（map + mutex，仿 M2 SOL / M3 vmSession） | ❌ **不保留**（且为安全设计） |

> **核心洞察**：「用户跨重启需要保留」是**持久化**需求，不是**入关系库**需求。Ⅰ/Ⅱ 类用文件即可完整满足；把它们塞进 `assets` 所在的同一个 `.db`，反而会同时破坏「凭据库最小暴露面」与「只读服务不得把数据库内容暴露给 PXE 客户端」两条硬约束（§2.4 论证 ②③、§6.3）。

### 0.5 输出包索引（数据模型输出模板 8 项 → 本文位置）

| 模板项 | 本文位置 |
|---|---|
| 1. 实体清单 | §5.1 |
| 2. 表结构 | §3.2（零变更：既有 `assets` 逐字不动）+ §10.B.4（不启用预案） |
| 3. 表关系 | §3.2 / §5.1（逻辑引用、无外键）+ §10.B.4 |
| 4. 索引清单 | §5.4 + §10.B.5 |
| 5. 状态枚举与状态机 | §5.2 |
| 6. 数据权限 / 归属字段 | §5.3 |
| 7. 建表 SQL | §3.1「无（零变更）」+ §10.B.2/B.3（不启用预案全文） |
| 8. 变更门禁 | §8 风险清单 + §10.B.10（预案的 10 项门禁） |

---

## 1. 结论速览（核心裁决）

| # | 评估项 | 裁定 | 一句话理由 |
|---|---|---|---|
| **R-01** | M4 是否新增 SQLite 表 / 列 / 索引 | **否（基线）** | 三类数据分别由「配置文件 / 资源目录 / 进程内存」覆盖，无一项需要关系模型 |
| **R-02** | 是否 bump `PRAGMA user_version` | **否，保持 `1`** | 零 DDL 变更；且 `002`（1→2）已预留给 M5 审计表，占用会引发跨阶段版本返工 |
| **R-03** | 装机 Profile 与应答模板是否持久化 | **是，但落本地配置文件，不落库** | 满足「用户跨重启需要保留」；4 份默认模板仍 `//go:embed` 只读内置，用户覆盖写 `<data>/pxe/templates/` |
| **R-04** | 资源清单是否适合放文件系统而非数据库 | **是，文件系统是唯一真源** | manifest 的 `present`/SHA256 由文件实时计算（PRD §5.3「不伪造」）；GPLv2 二进制必须独立资源文件（§5 许可证红线） |
| **R-05** | 装机任务状态 | **纯进程内存态** | 批量编排与审计属 M5（§7.5 / BR-PXE-17/N-PXE-13）；落库会产生崩溃后陈旧「运行中」任务并抢占 M5 审计表设计 |
| **R-06** | `opt-in` 启用 / 服务状态 | **纯内存态，恒不持久化** | M4-R-15 / A-PXE-03：重启必须回到「已停用」，否则自动开放对外监听面 |
| **R-07** | 是否修改 `assets` / `password_enc` / CHECK / UNIQUE | **绝不触碰（零交集）** | 见 §6.1 红线声明 + §7.1 验证 SQL |
| **R-08** | `migrate.go` / `check_ddl_sync.sh` / `sync_static.sh` / `database.sql` / `dev_seed.sql` | **M4 本体全部不改** | 零迁移；`check_ddl_sync.sh` 继续「只校验 001」即通过（AC-PXE-23）。通用化扩展仅作为 §10.B.7 的前瞻加固提案 |
| **R-09** | 是否触发数据库变更 10 项门禁 | **基线不触发** | 无表结构变更；仅当 §10 附录 B 预案被书面批准并走需求变更单时按 B.10 执行 |
| **R-10** | M4 装机资源只读服务 | **零 DB 句柄（结构性保证）** | 数据面 handler 不持有 `*sql.DB`，服务根只含 Ⅱ 类文件；配置文件与 `.db` 物理隔离，PXE 客户端无路径可达任何数据库内容 |

> ## ✅ 核心结论
> **M4 零 schema 变更：不新增任何表 / 字段 / 索引，不新增迁移文件，`PRAGMA user_version` 保持 `1`，`assets.password_enc` 及其全部 CHECK/UNIQUE 约束、凭据路径逐字不动。**
> 装机 Profile / 用户模板 / 服务配置的「跨重启保留」由 `<可执行文件目录>/pxe/` 下的**配置文件（原子写）**承接；资源清单与可分发产物由**文件系统**承接（唯一真源）；装机任务状态与服务启用状态为**进程内存态**（M5 承接批量编排与审计）。
> 此裁定与 M2/M3 一脉相承，并**同时满足**「只读服务不得把数据库内容暴露给 PXE 客户端」——因为数据面根本不接触数据库。
> 完整、已实测但**默认不启用**的 `002_m4_pxe` 预案及 `migrate.go` / 两脚本 / 快照 / 种子改造清单见 §10 附录 B，供主理人在推翻 A-PXE-05 时直接取用。

---

## 2. 三项重点权衡（任务书点名）

### 2.1 装机 Profile 与应答模板：需要持久化，但落「配置文件」而非「表」

**先承认需求的真实性**：装机 Profile（OS 类型 / 版本 / `kernel_ref` / `initrd_ref` / 应答模板 / 变量集）是用户编排的成果，一键装机（`PrepareInstall`）的菜单与应答渲染要反复复用；丢一次就要全部重填，体验不可接受。因此「进程内瞬时」**不适用于 Ⅰ 类配置态**，A-PXE-05 里把「服务配置 / 资源清单 / 脚本模板产物 / 任务状态」一律并列为「瞬时或本地文件」的表述，在本文被细化为：**配置态与资源态持久化，运行态瞬时**（§0.4）。（原「脚本生成 E-57」链路已删除，菜单改由 `install_menu*.txt` 固定模板按 OS 渲染。）

**但持久化的落点必须是文件，理由：**

1. **数据形状就是文件**：Profile 的 `kernel_ref` / `initrd_ref` / `answer_file` 是清单内**相对路径**；应答模板与固定菜单模板（`install_menu*.txt`）是纯文本；一键装机生成物是 `boot/boot.ipxe`、`menu/<stem>.ipxe.cfg`、`answer/<stem>.<ext>` 纯文本。这些在 TFTP/HTTP 数据面本来就以文件字节流分发。存进 `TEXT` 列后再导出成文件，等于引入「库内副本 ↔ 磁盘文件」双真源，正是 M3 §2.3 拒绝缓存的三重代价（陈旧态 / 写入放大 / 敏感字段入库）。（原 E-57「生成物是 ipxe 脚本文本」的独立生成链路已删除。）
2. **校验分层已有前例**：M1 `04_m1_data_model.md §4` 确立「DB 只做结构性兜底，语义校验由应用层 V-xx 承担」。M4 PRD 已定义 V-PXE-01~15（枚举、IP 字面量、字符白名单、路径白名单、占位符未替换校验）。对量级为「几十条」的本地配置，用 `encoding/json` + 应用层白名单校验即可，无需为它引入事务、索引与迁移链。
3. **零新增 Go 模块依赖**（BR-PXE-03）：`encoding/json` 是标准库；若走 YAML（M5 厂商 Profile 用 YAML，§7.5）会引入新模块，M4 明确禁止。JSON 配置文件是唯一不破坏零依赖约束的结构化持久化形式。
4. **备份解耦**：配置 / 模板 / Profile **不含任何敏感值**（§6.2），可独立备份，且**不需要与主密钥配对**；而 `.db` 的备份必须与 `OOB_MASTER_KEY` 来源配对（A-02/A-03）。把非敏感配置混进 `.db`，等于强迫用户按凭据级流程备份一个 PXE 变量表。

**具体落法**（完整约定见 §4）：内置 4 份默认模板仍 `//go:embed` **只读、随二进制版本走**；用户自定义/覆盖模板写 `<data>/pxe/templates/<kind>.tpl`；Profile 集写 `<data>/pxe/profiles.json`；渲染时「用户覆盖 > 内置默认」，且**模板内口令/产品密钥/域凭据一律保持占位符**（V-PXE-09 / BR-PXE-08），渲染结果不含真实值。

### 2.2 资源清单：文件系统为唯一真源

- PRD §5.3 把 `present` 定义为「**由校验计算，不伪造**」；`expected_sha256` 是期望值，实际 SHA256 来自对文件的读取（BR-PXE-05/06）。**把 `present` 或「校验通过」写进任何持久层，都是把观测值当事实存**，重启/文件被删后必然撒谎。M3 R-04 已就「库存清点 / 事件日志缓存」给出同构结论。
- GPLv2 红线（`00_source_plan.md §5`、BR-PXE-04）：`undionly.kpxe` / `ipxe.efi` / `ipxe-arm64.efi` / `wimboot` **必须作为独立资源文件处理，绝不静态链接、绝不 `//go:embed`、绝不伪造占位二进制**；现役分发方式为分发包旁置 `gpl-assets/` 随包附带、启动时落盘并回填真实 SHA256（见 `20_m4_architecture.md` §4.1a）。这条直接排除了把镜像放 BLOB 列的可能。
- ISO 导入产物（vmlinuz/initrd）与生成的脚本/菜单/应答文件都是**可重建产物**：由 Profile + 模板 + manifest 确定性生成，`generated/` 整体可删、可重建，不值得入任何持久层。
- 因此 manifest 是**声明式清单文件**（`<data>/pxe/manifest.json`，内置默认经 embed，用户可覆盖），只声明 `name / arch / kind / license / source / expected_sha256`；`present`、校验结果、校验时间戳一律**运行时计算、只存内存**（§5.2 状态机）。

### 2.3 装机任务状态：进程内内存态

- **范围边界**：源方案 §7.5 明确「批量编排 / 厂商 Profile / 审计日志」是 M5；PRD 结构性约束 (e)、BR-PXE-17、N-PXE-13 重申 M4 **不做可追溯审计、不做批量流水线**，装机任务是**单机**维度。M4 落库任务历史既越界，又与 M5 `audit_logs` 表设计重复。
- **语义边界**：BR-PXE-12 明确任务阶段**仅由服务端可观测的协议事件驱动**（DHCP 已响应 → 引导文件已分发 → 脚本已下发 → … → 引导阶段完成移交 OS），移交后工具**无法观测 OS 内部安装进度**。这类「观测流」天然属于进程生命周期；进程退出后所谓「运行中」任务只会误导用户。PRD 已为此准备了 T-83「任务不存在或已过期，请刷新任务列表」与 T-84 超时。
- **与 M2/M3 同构**：M2 SOL `Service.sessions map[int64]*solSession`（全局上限 4、空闲 30min `AfterFunc` 清理、`CloseAll()`），M3 `vmSession`。M4 应采用同样的 `map[string]*pxeTask` + `sync.RWMutex` + 空闲超时 + `CloseAll()`（§5.2）。
- **丢失后果**：任务列表清空、进行中任务显示 T-83；PXE 客户端已在本地继续引导（工具仅观测），**不丢任何资产 / 凭据 / 用户配置**。详见 §4.6 分级表。

### 2.4 为什么「加表」不如「文件 + 内存」（9 条论证）

| # | 论证 | 依据 |
|---|---|---|
| ① | **凭据库最小暴露面**：`.db` 是唯一含 `password_enc` 的文件、与主密钥配对、启动解密自检 fail-closed。任何迁移/回滚都作用于该文件；PXE 配置是非敏感数据，不该被绑进凭据的备份/恢复/fail-closed 生命周期 | A-02/A-03；`sql/README.md §5/§6`；`001_init.up.sql:12` 红线 |
| ② | **只读服务的结构性隔离**：PXE 数据面是 M4 首次引入的**外部可达入向监听**。若 Profile/manifest/模板入 `.db`，TFTP/HTTP handler 就必须持有 `*sql.DB` 才能取内容，等于给外部 PXE 客户端开出一条通往含密文库的代码路径。文件方案让数据面**根本不打开数据库**，任务书要求⑤ 由「约定」升级为「结构上不可能」 | `19_m4_prd.md §2.3` 五条隔离铁律、§2.2 权限矩阵 |
| ③ | **避免双真源 / 陈旧态**：文件本就要落到磁盘供 TFTP/HTTP 分发；库内再存一份必然出现「库说有、盘上没有」 | `17_m3_data_model.md §2.3`；PRD §5.3 `present` 计算口径 |
| ④ | **许可证红线**：GPLv2 二进制必须独立资源文件，BLOB 列会模糊「独立分发」边界并使 `check_licenses.sh` 的文件扫描失效 | `00_source_plan.md §5`；BR-PXE-04/05 |
| ⑤ | **零新增依赖**：JSON 走标准库；加表虽不新增 Go 模块，但会新增**迁移链**这一运行时依赖面（`migrate.go` 循环、embed 镜像、快照、种子、README 全部要改） | BR-PXE-03；F-03~F-10 |
| ⑥ | **跨阶段版本占用**：`002_add_audit_logs`（1→2）已预留 M5。M4 占 `002` → M5 顺移 `003`，并需同步改 `migrations/README.md` / `database.sql` / `04_m1_data_model.md §8` / `17_m3_data_model.md §5.4` 四处 | F-10；M3 §5.4 已预警 |
| ⑦ | **PRD / QA 已定盘**：A-PXE-05、BR-PXE-18、N-PXE-13、AC-PXE-23 都假定零 schema；M4-R-14 把「schema 变更蔓延」列为**风险**而非目标。推翻需需求变更单，级联影响 UI/架构/数据模型/后端/前端/测试/安全 7 个角色 | F-12；`19_m4_prd.md §10.6` |
| ⑧ | **规模不划算**：单机单用户（A-01）、`SetMaxOpenConns(1)`、Profile 量级几十条、无 JOIN / 无聚合 / 无分页 / 无并发写。关系库的事务、索引、约束优势全部用不上；单写者 + 原子 rename 足够 | `db.go:56`；`03_m1_architecture.md §14.3` |
| ⑨ | **架构惯例**：M2/M3 对「运行态 / 派生数据」一律内存态；M3 连 `root 路径 / ISO 源 / 厂商 Profile` 都明确「不入库，走 YAML Profile」。M4 沿用同一心智模型，回归面最小 | F-11；`17_m3_data_model.md §2.4` |

### 2.5 反方意见与「应当改为加表」的触发条件（诚实的推翻条件）

不回避加表的合理场景。若**主理人评审后**出现以下任一条，应改走 §10 附录 B（并先走需求变更单）：

| 触发条件 | 为何那时加表才合理 |
|---|---|
| 需要**多用户 / RBAC / 数据归属**（M5 引入登录、会话、水平越权） | 文件无归属字段与权限控制；需要 `owner_scope` 列 + 查询限制 |
| 需要**可追溯任务历史 / 审计报表**（M5 明确要「审计写入 sqlite」） | 内存态无法留痕；应由 M5 统一设计 `audit_logs`，而不是 M4 抢先建半张任务表 |
| 需要**跨进程 / 多实例共享** Profile（当前 A-01 单机单进程） | 文件并发写会退化为 last-write-wins；需要事务 |
| Profile 数量达到需要**检索 / 排序 / 分页 / 关联资产**（当前几十条全量载入） | 需要索引与查询规划 |
| 要求 Profile 与资产做**强引用完整性**（当前无 FK，逻辑引用即可） | 需要外键或级联约束 |

> 注意：即便触发，**也应由 M5 统一规划**（M5 本来就要加 `audit_logs` 与厂商 Profile），而不是 M4 单独 bump 一次、M5 再 bump 一次。这是 R-02 保持 `user_version = 1` 的额外理由。

---

## 3. M4 不修改 schema 的明确声明与复用契约

### 3.1 明确声明（对应任务书要求①/④）

> **M4 不修改 schema。** 不新增任何表、列、索引、触发器、视图；不新增迁移文件（`sql/migrations/` 内文件集合保持 `{001_init.up.sql, 001_init.down.sql, README.md}`）；**不 bump `PRAGMA user_version`（恒为 `1`）**；`sql/database.sql` 完整快照、`sql/seed/dev_seed.sql`、`migrate.go`、`check_ddl_sync.sh`、`sync_static.sh`、`sql/migrations/README.md`、`sql/README.md` **全部逐字不动**。
>
> **绝不修改或重写 `assets.password_enc` 列**：不 `ALTER`、不 `DROP`、不改类型、不重建表、不 `UPDATE` 密文、不建任何索引 / 全文索引。**不触碰 `assets` 既有 CHECK 约束**（9 个 `ck_assets_*`，含 `ck_assets_password_enc_version`）**与唯一键**（`uq_assets_bmc_ip` / `sqlite_autoindex_assets_1`）**与 4 个显式索引**。**凭据路径完全不变**：`store.CredentialOf` 仍仅供 `internal/ipmi` 与 `internal/redfish` 调用；`M4 自身零凭据解密调用点**（BR-PXE-11）。
>
> **新增数据（配置 / 模板 / manifest / 生成物）不得存放任何明文口令、BMC 账号、`password_enc` 密文、主密钥 / KEK / age passphrase / 任何主密钥派生材料**（§6.2）。附录 B 的预案表同样受此约束，且用 CHECK 做了 DB 层兜底（B.2/B.4）。

### 3.2 与既有 `assets` 表的关系（零交集）

| 用途 | M4 是否使用 | 说明 |
|---|---|---|
| 资产 CRUD / `AssetView` / `selectCols` | **仅在联动路径按 `asset_id` 复用** | E-63「设为下次 PXE 启动」经 M2/M3 既有通道，只传 `asset_id` 与动作意图；`protocol` 分流、`has_credential` 派生判空（PRD §5.1） |
| `store.CredentialOf` / `cipher.Decrypt` | **零调用** | M4 不读、不解密、不传递任何凭据；静态扫描边界见 §6.3 |
| `password_enc` 列 / 密文 CHECK | **零交集** | 不读不写不索引不投影 |
| `assets` 其余 CHECK / UNIQUE / 索引 | **零交集** | 不 ALTER、不重建、不调整 |
| 新增外键指向 `assets` | **无** | 延续 M1「单连接 / 无外键」约定（F-01、`database.sql:57`、M3 §5 预案亦无 FK）；`foreign_keys=ON` 仅保持与未来一致，`PRAGMA foreign_key_check` 恒为空 |

> **表关系结论**：M4 不产生任何新表关系。配置 / 资源 / 运行态三类数据之间只有**逻辑引用**（Profile 的 `kernel_ref` 等字段引用 manifest 清单内的相对路径），由应用层 V-PXE-08 白名单校验维护，无需 FK、无需 JOIN、无需级联删除。

### 3.3 复用清单（对下游的契约）

| 能力 | 复用对象 | 约束 |
|---|---|---|
| 联动目标资产定位 | `store.Get` / `AssetView` / `has_credential` | 仅取 `id / protocol / has_credential`；`username`/`password_enc` 绝不进 M4 |
| 一次性 PXE 启动下发 | M2 `internal/ipmi` / M3 `internal/redfish` 既有能力接口 | 能力缺口按 A-PXE-04 由架构师/主理人裁决；不存在时给 T-82，M4 不自行解密 |
| 时间源 | `store.NowUTC()`（`time.Now().UTC().Format(time.RFC3339)`） | 若 M4 需在内存/日志中记 UTC 时间，复用同一时间源；**不用 `DEFAULT CURRENT_TIMESTAMP`**（格式非 RFC3339） |
| 启动自检 / `/health` | M1 既有 | M4 不新增 DB 状态键；PXE 服务状态由 Web 面单独呈现（`19_m4_prd.md §10.4`） |
| 构建门禁 | `sync_static.sh` → `check_ddl_sync.sh` → `go build` | M4 零 DDL 变更，两脚本按现状即通过（AC-PXE-23） |

---

## 4. 替代存储方案的确切约定（任务书要求③ —— 本文核心交付）

### 4.1 目录布局与路径

**根**：`<data>/pxe/`，其中 `<data>` = `.db` 所在目录，即 M1 冻结的「`<可执行文件目录>/`，可用 `OOB_DB_PATH` 覆盖」（`sql/README.md §3`）。新增覆盖变量 **`OOB_PXE_DIR`**（缺省 `<data>/pxe`），须经与 `OOB_DB_PATH` 同款的「禁 `?` `#`」DSN 类字符校验与路径白名单（`db.go:36-38` 同款）。

```
<data>/
├── oob-m1.db                    ← M1 唯一数据库（含 password_enc）；M4 零触碰
└── pxe/                         ← M4 数据根；0700（Windows 尽力 0700 + 目录 ACL）
    ├── config.json              ← Ⅰ 类：数据面服务配置（持久化）
    ├── profiles.json            ← Ⅰ 类：装机 Profile 集合（持久化）
    ├── manifest.json            ← Ⅱ 类：声明式资源清单（持久化；present/校验结果不写入）
    ├── .lock                    ← 单写者进程锁（O_CREATE|O_EXCL，退出释放；见 §4.4）
    ├── templates/               ← Ⅰ 类：用户自定义/覆盖应答模板（纯文本）
    │   ├── kickstart.tpl
    │   ├── preseed.tpl
    │   ├── autoinstall.tpl
    │   └── unattend.tpl
    ├── resources/               ← Ⅱ 类【只读服务根 A】：用户自备 GPL 镜像 + ISO 导入产物
    │   ├── boot/                ←   undionly.kpxe / ipxe.efi / ipxe-arm64.efi / wimboot（用户自备）
    │   └── kernels/             ←   ISO 提取的 vmlinuz / initrd，按内容哈希命名
    └── generated/               ← Ⅱ 类【只读服务根 B】：可重建产物
        ├── menu.ipxe            ←   启动菜单
        ├── <profile_id>.ipxe    ←   每 Profile 的 ipxe 脚本
        └── answer/              ←   渲染后应答文件（仅占位符，无真实口令）
```

**目录隔离铁律（对应要求⑤）**：

1. **只读服务根只有 `resources/` 与 `generated/` 两棵子树**；`config.json` / `profiles.json` / `manifest.json` / `templates/` / `.lock` **不在任何服务根内**。TFTP/HTTP handler 的解析从服务根开始 `filepath.Clean` + `filepath.Rel` 校验，拒绝 `..`、绝对路径、符号链接逃逸、清单外文件（BR-PXE-14）。
2. **`oob-m1.db` 与 `pxe/` 是兄弟目录，不是父子/包含关系**；PXE 客户端无任何相对路径可从服务根走到 `.db`。
3. **数据面 handler 不持有 `*sql.DB`、不 import `internal/store` / `internal/cred` / `database/sql`**（§6.3 静态断言）。这是「不得把数据库内容暴露给 PXE 客户端」的**结构性保证**，而非靠 handler 自觉。
4. 首次启动若 `pxe/` 不存在：按内置默认**创建目录与 `manifest.json`/`config.json` 出厂值**，并把 4 份 `//go:embed` 默认模板标记为可用（不落盘、不覆盖用户文件）；缺 GPL 资源时如实报 T-77，**不创建任何伪造二进制**（BR-PXE-04/05、AC-PXE-18）。

### 4.2 文件格式与字段约束

**统一格式**：UTF-8 JSON（`encoding/json`，标准库，零新增依赖）；顶层带 `"schema_version": 1`，读取时校验版本，未知版本 → 拒绝加载并给 T-85 类固定文案 Toast（**不静默按新格式解析**）。所有文件 `0600`；单个文件上限 **256 KiB**；Profile 数量上限 **256**；字符串字段禁控制字符；路径字段仅允许 `[A-Za-z0-9._/-]` 且**不得**以 `/` 开头、不得含 `..`。

| 文件 | 关键字段 | 约束 / 禁入 |
|---|---|---|
| `config.json` | `listen_addr`、`dhcp_mode`（`off`/`proxy`/`standalone`）、`tftp_port`、`http_port`、`resource_root`、`next_server`、`timeout_minutes`、`schema_version` | **必须不含 `enabled` / `service_state` / `task_*` 任何运行态字段**（§4.5、M4-R-15）。监听地址校验 V-PXE-02：不得等于 `127.0.0.1:8080`；默认不自动选 `0.0.0.0` |
| `profiles.json` | `profiles[]`：`id`（`[a-z0-9_-]{1,64}`）、`name`、`os_type`（§5.2 枚举）、`os_version`、`kernel_ref`、`initrd_ref`、`answer_template`、`answer_file`（**手填字段已下线**：仅作旧 Profile 兼容保留，一键装机时应答路径由 `PrepareInstall` 按 OS 自动派生）、`variables`（仅 V-PXE-08 白名单非敏感变量：`target_ip`/`gateway`/`next_server`/`bootfile`/`os_version` 等；`TargetOS`/`ISOSha12` 为 E-69 一键装机权威事实源）、`menu_label`、`sort_order` | **禁 `password` / `passwd` / `secret` / `username` / `bmc_*` / `OOBAGE*` 任何键或值**；`kernel_ref`/`initrd_ref`/`answer_file` 必须是 manifest 清单内相对路径（V-PXE-08）；口令/产品密钥/域凭据**只允许占位符存在于模板，不允许出现在 Profile 变量** |
| `manifest.json` | `items[]`：`name`、`arch`（`bios-x86`/`uefi-x64`/`uefi-arm64`/`any`）、`kind`（`gpl_binary`/`kernel`/`initrd`/`script`/`answer`/`menu`）、`license`、`source`、`expected_sha256`（64 hex） | **禁 `present` / `verified` / `last_verified_at` 等观测字段**——它们由校验实时计算、只存内存（PRD §5.3「不伪造」）；GPLv2 项必须标注「独立资源、不静态链接」 |
| `templates/*.tpl` | 纯文本模板体 | 口令 / 产品密钥 / 域凭据**一律占位符**，渲染后校验「无未替换占位符 + 结果不含真实值」（V-PXE-09 / BR-PXE-08）；**禁 `OOBAGE` 密文形态串** |

> 时间格式：若配置中确需时间戳（如 `updated_at`），统一 **UTC RFC3339 字符串**，复用 `store.NowUTC()`；与 `assets.created_at/updated_at` 完全一致，**不用** SQLite `DEFAULT CURRENT_TIMESTAMP`。

### 4.3 原子写入

所有 Ⅰ 类配置写入（`E-54 保存配置`、Profile 增改删、模板覆盖）走同一路径，**禁止原地截断写**：

```
1. 校验：V-PXE-01~15 全通过 + 敏感字段黑名单扫描（§4.2）→ 否则不写、200 + 固定文案 Toast
2. 序列化：json.MarshalIndent（稳定键序）
3. 写临时文件：<data>/pxe/.<name>.<pid>.<rand>.tmp   权限 0600，O_CREATE|O_EXCL|O_WRONLY
4. f.Sync()（fsync 文件内容）
5. os.Rename(tmp, target)（同一目录、同一文件系统 → 原子替换；覆盖已有文件）
6. 目录 fsync（尽力；Windows 上降级为不阻塞）
7. 失败路径：删除 tmp、保留原文件不变、返回错误码 → 200 + Toast；**绝不留下半截配置**
8. 成功后再刷新进程内只读快照（§4.4）
```

- **幂等**：同一内容重复保存产生相同字节（稳定键序 + 无随机字段），`sha256` 一致；重复触发 E-54 不产生副作用。
- **崩溃一致性**：任意时刻崩溃，磁盘上要么是旧版完整文件、要么是新版完整文件；`.tmp` 残留由下次启动清理。
- **`generated/` 产物**：同样用 tmp+rename 写，并同步写 `.sha256` 伴随文件；分发前用 BR-PXE-06 校验，不符即 T-86 阻止分发。
- **ISO 导入**：先写 `resources/kernels/` 临时区，解析/提取/哈希全部成功后再原子发布；失败**不落半成品**（BR-PXE-10）。

### 4.4 并发读写

| 维度 | 约定 |
|---|---|
| 进程模型 | 沿用 A-01 **单机单进程**、`db.SetMaxOpenConns(1)` 的心智模型。**不支持多进程并发写**；`.lock`（`O_CREATE|O_EXCL`）在启动时获取，第二实例检测到锁即拒绝启用数据面并给固定提示，避免两个进程互相覆盖配置 |
| 写 | 单写者：`pxeStore.mu sync.Mutex` 串行化全部 Ⅰ 类写入；一次写入 = 一次完整快照替换（不是字段级增量），避免交叉更新 |
| 读（Web 管理面） | `sync.RWMutex` 读锁，读**进程内只读快照**（启动时一次性载入），不每次读磁盘 |
| 读（PXE 数据面） | **只读文件**、只从 `resources/` + `generated/` 白名单路径读；**不持有 DB 句柄、不持有配置写锁**；manifest 白名单在启用时冻结为只读快照，运行期不随配置写变化（避免启用中改配置导致服务根漂移） |
| 与 SQLite 的关系 | **完全无并发交互**：M4 不产生对 `.db` 的写；联动路径只在 M2/M3 内部经既有单连接读凭据，与 M4 内存态无共享可变状态 |
| 启用/停用 | `opt-in` 启停持有独立互斥锁，停用后立即关闭全部 PXE 监听并释放会话（BR-PXE-02）；与配置写锁分离，避免长监听阻塞保存 |

### 4.5 进程重启后状态（逐项）

| 数据 | 重启后 | 说明 |
|---|---|---|
| `config.json` | ✅ 保留并自动加载 | 但**不含 `enabled`**；服务状态机恒初始化为 **`已停用(默认)`**（A-PXE-03 / M4-R-15 / G-PXE-10） |
| `profiles.json` | ✅ 保留 | 用户编排的装机 Profile 完整恢复，满足「用户跨重启需要保留」 |
| `templates/*.tpl` | ✅ 保留 | 用户覆盖优先于 `//go:embed` 内置 4 份默认模板 |
| `manifest.json` | ✅ 保留 | 声明式清单恢复；`present`/校验结果**重置为「未校验」**，由 E-56 重算 |
| `resources/` 二进制与内核产物 | ✅ 保留 | 用户自备 GPL 资源、ISO 提取产物不因重启丢失 |
| `generated/` 脚本 / 菜单 / 应答 | ✅ 保留但视为**缓存** | 启动/首次分发前按 `.sha256` 重新校验或确定性重建；不信任陈旧产物（BR-PXE-06） |
| **`opt-in` 启用状态 / 服务状态机** | ❌ **不保留，恒回「已停用」** | **安全设计**：绝不因重启自动开放对外 DHCP/TFTP/HTTP 监听（M4-R-15） |
| **装机任务状态 / 阶段时间线 / 进度事件** | ❌ **不保留，map 清空** | 进行中任务消失 → E-65 给 T-83；超时阈值 A-PXE-12 失效；M5 承接可追溯历史 |
| 清单校验结果 / 会话 / 计数指标 | ❌ 不保留 | 运行结果，非事实 |
| `assets` / `password_enc` / `user_version` | ✅ 原样，`user_version = 1` | M4 零触碰 |

### 4.6 丢失状态的后果（分级）

| 丢失对象 | 后果 | 级别 | 补偿 |
|---|---|---|---|
| `generated/`（脚本/菜单/应答） | 无功能损失，由 Profile + 模板 + manifest 确定性重建 | **可重建** | 下次生成/分发前重建 |
| 清单校验结果 / 任务状态 / 服务状态 | 校验状态回「未校验」、任务列表清空（T-83）、服务回「已停用」 | **无影响（且为安全期望）** | E-56 重算 / 重新 opt-in |
| `manifest.json` | 回退到 `//go:embed` 内置声明式默认清单；`resources/` 内文件不丢 | 低 | 用户重新补自定义项；缺 GPL 资源如实 T-77 |
| `templates/*.tpl` | 回退内置 4 份默认模板，用户自定义模板丢失 | 中（需重配） | 用户重新录入；不影响资产/凭据 |
| `profiles.json` / `config.json` | 用户编排的 Profile 与服务配置需重新录入；**服务保持「已停用」不会自动暴露监听** | 中（需重配） | 由 §4.7 备份恢复；**不丢任何资产、凭据、主密钥** |
| `resources/` 二进制 | 引导资源缺失 → T-77；这些本就是用户自备（工具不分发） | 中 | 用户按清单重新准备；ISO 产物可重新导入 |
| **`oob-m1.db` / `password_enc` / 主密钥** | **不受任何上述情形影响**（物理隔离、零写入） | **零** | 沿用 M1 与主密钥配对备份 |

**备份约定**：`pxe/` 目录可独立打包备份（与 `.db` 解耦，**不需要记录主密钥来源标识**，因为不含敏感值）；备份前先完成一次原子写并 `fsync`；恢复时整目录替换、校验 `schema_version` 与 SHA256 清单。`.db` 的备份/恢复仍严格按 `sql/README.md §5/§6` 与 `OOB_MASTER_KEY` 配对执行，**两套备份流程互不替代**。

### 4.7 与 D-05 / 脱敏日志红线 / 只读服务的一致性（任务书要求⑤）

**(a) D-05（业务失败 `200` + Toast，绝不 4xx）**

M4 新增的**全部文件侧失败**都属于 Web 管理面业务/操作失败，必须按 D-05 落地：

| 失败场景 | 响应 | 文案 |
|---|---|---|
| 配置/Profile 校验失败（V-PXE-xx、敏感字段黑名单命中、路径越界） | `200` + 带错误的表单片段 / Toast | 固定 T-7x/T-8x 文案，**不插值用户输入值**（BR-PXE-19） |
| 配置文件读失败 / JSON 损坏 / `schema_version` 未知 | `200` + Toast | 固定文案（T-85 类）；**服务保持「已停用」**，不 fail-closed 整个工具 |
| 原子写失败（磁盘满 / 权限 / rename 失败） | `200` + Toast + 脱敏日志 | T-22 类通用文案；**原文件不变、tmp 清理**（PRD EX-15 同款） |
| manifest 校验失败 / 缺文件 / 哈希不符 / 缺 GPL 镜像 | `200` + 报告片段 | T-76 / T-77 / T-86 |
| ISO 导入 / 模板渲染 / 一键装机备料失败 | `200` + 片段 | T-79 / T-80 / T-81 / T-85（T-78 为已下线兼容码，不再触发） |
| 任务不存在 / 超时 | `200` + Toast | T-83 / T-84 |

- **仅**「安全边界失败（CSRF / 非法 Host / GET 写）」用 `403/400/405`；**系统级未预期异常**用 `500` + C-19 脱敏页。
- **数据面**（DHCP/TFTP/HTTP）的畸形报文静默丢弃、TFTP ERROR、HTTP 404 是**协议正常语义**，按 `19_m4_prd.md §2.3` 产品裁定**不适用 D-05、不产生 Web Toast**。
- 因为 M4 **不新增任何 DB 读路径**，所以不存在「SQL 错误被误映射成 4xx / 5xx 或把 SQL 错误文本回显」的新风险面。

**(b) 脱敏日志红线**

- 日志白名单**只新增**这些**枚举/计数**字段：`action`（`config_save`/`profile_write`/`manifest_verify`/`iso_import`/`service_enable`/`service_disable`/`install_prepare`/`task_event`；原 `script_generate` 随 E-57 删除而移除）、`result=ok|fail`、`code=E-PXE-*`、`duration_ms`、阶段事件枚举、协议错误计数、任务超时率、`asset_id`（仅联动 E-63）。
- **禁止进入任何日志 / 响应 / Toast / CSV / health / 堆栈**：`listen_addr` / `target_ip` / `gateway` / `next_server` 等配置**值**、`os_version` 等用户输入值、**ISO 完整用户路径**、**配置文件全文 / 模板正文 / 生成脚本全文 / 渲染后应答文件内容**、占位口令值、`username` 值、`password_enc`、主密钥 / KEK / age passphrase、CSRF token、请求体、**`.db` 文件路径**（`03_m1_architecture.md §14.2` 已禁）、BMC 响应原文。
- 错误文案一律 `internal/web/texts.go` 固定模板，**零插值**（BR-PXE-19）；`pxe/` 内文件因不含敏感值，即使被误打包也不会造成凭据泄露（纵深防御）。
- 静态扫描口径（交安全工程师）：`internal/pxe` 与 `internal/web/handler_pxe*.go` 中 `password` / `password_enc` / `username` / `CredentialOf` / `Decrypt` / `OOB_MASTER_KEY` 命中数 = **0**。

**(c) M4 装机资源只读服务（不得把数据库内容暴露给 PXE 客户端）**

| 保证层 | 机制 |
|---|---|
| 结构上 | 数据面 handler **不持有 `*sql.DB`**、不 import `internal/store` / `internal/cred` / `database/sql`；`internal/pxe` 包内对上述符号的静态扫描命中数 = 0 |
| 路径上 | 服务根仅 `resources/` + `generated/`；`filepath.Clean` + `Rel` 双重校验，拒绝 `..`/绝对路径/符号链接/清单外文件（BR-PXE-14，T-73/T-75） |
| 目录上 | `oob-m1.db` 与 `pxe/` 兄弟隔离；`config.json` / `profiles.json` / `manifest.json` / `templates/` **不在服务根内** |
| 内容上 | 一键装机的 chain 脚本/菜单/应答只由 `profiles.json` + 固定 OS 模板（`install_menu*.txt`）+ manifest 渲染，经 `PrepareInstall` 编排；权威事实源为 `InstallInput.TargetOS` + `InstallInput.ISOSha12`（12 位小写 hex，锁定 `iso/<sha12>/`），kernel/initrd/install_url 按 sha12 精确取；变量来自**用户在 Web 表单提交并经 V-PXE-08 白名单校验的值**，**绝不从 `assets` 表读取任何列来填充产物**（PRD §5.1）。（原「生成脚本 E-57」链路已删除。） |
| 协议上 | 只读服务只响应 DHCP DISCOVER/REQUEST、TFTP RRQ、HTTP GET；拒绝任何写操作与清单外请求；服务未 opt-in 时**根本不监听** |
| 验证上 | 集成测试构造 `GET /../../oob-m1.db`、`GET /../config.json`、符号链接逃逸等用例，断言 404/ERROR 且响应体不含任何 `assets` 字段或 `OOBAGE` 串 |

---

## 5. 实体清单 / 状态机 / 数据权限 / 索引（输出模板 §1/§4/§5/§6）

### 5.1 实体清单（全部为**逻辑实体，零落库**）

| 实体 | 说明 | 关键字段 | 落点 | 关系 |
|---|---|---|---|---|
| `PxeServiceConfig` | 数据面服务配置 | `listen_addr`, `dhcp_mode`, `tftp_port`, `http_port`, `resource_root`, `next_server`, `timeout_minutes` | `config.json` | 被 `PxeServiceState` 读取（内存） |
| `PxeProfile` | 装机 Profile | `id`, `name`, `os_type`, `os_version`, `kernel_ref`, `initrd_ref`, `answer_template`, `answer_file`（**手填已下线**，兼容保留；应答案由 `PrepareInstall` 按 OS 自动派生，Ubuntu autoinstall 落 `answer/<stem>/user-data`+`meta-data`）, `variables`, `menu_label`, `sort_order` | `profiles.json` | **逻辑引用** `ManifestItem.name`（相对路径）、`AnswerTemplate.kind` |
| `AnswerTemplate` | 应答模板（内置 4 份 + 用户覆盖） | `kind`, `body`（占位符）, `builtin: bool` | `//go:embed`（只读）+ `templates/*.tpl` | 被 `PxeProfile.answer_template` 逻辑引用 |
| `ManifestItem` | 声明式资源清单项 | `name`, `arch`, `kind`, `license`, `source`, `expected_sha256` | `manifest.json` | 指向 `resources/` / `generated/` 内相对路径 |
| `ResourceFile` | 实际引导资源 / 内核产物 | 文件字节、`sha256`（运行时计算） | `resources/` | 与 `ManifestItem` 一一对应（校验时比对） |
| `GeneratedArtifact` | 渲染应答（E-60）/ 一键装机产物（E-69 chain 脚本 + 固定 OS 模板菜单 + 应答） | 文件字节、真实 `.sha256`（`generated/` 自研产物豁免进程内 HMAC、SHA256 强制） | `generated/`（应答）/ `boot`/`menu`/`answer`（一键产物） | 由 `PxeProfile` + `AnswerTemplate` + `InstallInput.TargetOS`/`ISOSha12` 确定性派生。（原 E-57 脚本生成产物已删除。） |
| `PxeServiceState` | 服务状态机 | `state`, `dhcp_mode`, `bound_listeners` | **进程内存** | 读 `config.json`，恒初始化 `已停用` |
| `PxeTask` | 装机任务与阶段时间线 | `id`, `asset_id`, `stage`, `events[]`, `created_at`, `last_event_at` | **进程内存** `map` | 逻辑引用 `assets.id`（仅经 M2/M3 通道） |
| `VerifyResult` | 清单校验结果 | `present`, `sha256_ok`, `verified_at` | **进程内存**（不落盘） | 对 `ResourceFile` 的实时观测 |

### 5.2 状态枚举与状态机

| 对象 | 枚举 | 落库 | 说明 |
|---|---|---|---|
| 装机服务状态 | `已停用(默认)` → `启用中` → `运行中` → `停用中` → `已停用`；旁路 `启动失败` | ❌ 内存 | 进程启动恒「已停用」；启动失败须回滚已开监听（`19_m4_prd.md §4.5`） |
| DHCP 模式 | `off`(默认) / `proxy` / `standalone` | ✅ `config.json` | `standalone` 需额外高危确认（BR-PXE-16） |
| OS 类型 | `ubuntu` / `centos-rhel` / `kylin` / `uos` / `windows` | ✅ `profiles.json` | 决定引导分支与默认应答模板（PRD §4.5） |
| 架构 | `bios-x86` / `uefi-x64` / `uefi-arm64` / `any` | ✅ `manifest.json` | — |
| 模板种类 | `kickstart` / `preseed` / `autoinstall` / `unattend` | ✅ 配置 | 4 份内置默认 |
| 清单项种类 | `gpl_binary` / `kernel` / `initrd` / `script` / `answer` / `menu` | ✅ `manifest.json` | 决定是否适用 T-77 |
| 清单校验状态 | `未校验` → `校验中` → `全部通过` / `存在缺失或哈希不符` | ❌ 内存 | 重启回「未校验」 |
| 装机任务阶段 | `待引导` → `已下发 PXE 启动` → `DHCP 已响应` → `引导文件已分发(iPXE)` → `脚本已下发` → `内核+initrd 已分发` → `应答文件已分发` → `引导阶段完成(移交 OS)`；旁路 `失败` / `超时` / `已取消(预留)` | ❌ 内存 | 仅服务端可观测协议事件驱动，阶段可跳过；移交 OS 后不展示进度（BR-PXE-12）；超时阈值 A-PXE-12（默认 30min 无新事件） |
| 凭据状态 | `已设置` / `未设置` | 派生 | 复用 M1 `has_credential`；M4 不读取凭据内容 |

**内存态生命周期（仿 M2 SOL / M3 vmSession）**：`map[string]*PxeTask` + `sync.RWMutex`；全局任务上限、空闲 `time.AfterFunc` 超时清理、`CloseAll()` 在进程退出 / 服务停用时释放全部任务与监听；`PxeServiceState` 与任务 map 同生命周期。**明文/凭据不进入任何上述结构**。

### 5.3 数据权限 / 数据归属字段（scope）

- M4 继承 M1「**无登录 / 无 RBAC / 单机单用户**」（`19_m4_prd.md §2.1`）。因此**不引入 `owner_id` / `tenant_id` / `scope` 列或字段**：在没有身份主体时引入归属字段只会制造虚假的权限语义，并在 M5 引入 RBAC 时成为需要重做的字段（正是「正本清源」要避免的返工）。
- 权限边界由**三层**保证，而非归属字段：① Web 管理面 `127.0.0.1:8080` + Host 精确白名单 + CSRF 双通道 + 写操作全 POST；② PXE 数据面资源清单白名单 + 路径校验 + 默认关闭（PRD §2.2/§2.3）；③ 目录隔离（§4.1）。
- **越权风险点与缓解**：
  | 风险 | 缓解 |
  |---|---|
  | 路径穿越读到 `config.json` / `.db` | 服务根白名单 + `filepath.Rel` 校验 + 目录隔离（§4.1） |
  | 符号链接逃逸到清单外文件 | `Lstat` 拒符号链接 + 清单内相对路径（BR-PXE-10/14） |
  | 脚本注入（iPXE 脚本可执行） | V-PXE-08 白名单 + 转义 + 渲染后「无未替换占位符」校验 |
  | 数据面反向调用 Web 写接口 | 隔离铁律⑤；数据面无 HTTP 客户端出站写能力 |
  | 非 opt-in 自动暴露 | 启用状态内存态、重启恒「已停用」（M4-R-15） |
  | 多进程并发写覆盖 | `.lock` + 单写者互斥（§4.4） |
- **M5 预留**：若 M5 引入登录/RBAC/多用户，届时才需要为 PXE 配置增加归属与查询限制；**那属于 M5 变更单**，M4 不预埋半成品归属字段。

### 5.4 索引清单（零变更：期望值逐字不变）

| 表 | 索引 | 字段 | 类型 | M4 动作 |
|---|---|---|---|---|
| `assets` | `idx_assets_asset_group` | `asset_group` | 普通 | 不动 |
| `assets` | `idx_assets_protocol` | `protocol` | 普通 | 不动 |
| `assets` | `idx_assets_probe_status` | `probe_status` | 普通 | 不动 |
| `assets` | `idx_assets_updated_at` | `updated_at DESC, id DESC` | 覆盖 | 不动 |
| `assets` | `sqlite_autoindex_assets_1` | `bmc_ip` | UNIQUE 自动（`origin='u'`） | 不动 |

> **M4 新增索引数 = 0**。`password_enc` / `username` / `tags` / `vendor` 仍禁索引。全部文件侧「索引」只是进程内 map（Profile 按 `id`、任务按 `id`、清单按 `name`），不产生任何 SQLite 对象。

---

## 6. 安全红线声明（任务书要求④ —— 无论结论均成立）

### 6.1 `assets.password_enc` 与既有约束零触碰

| 红线 | 声明 | 验证 SQL（§7.1） |
|---|---|---|
| 不修改 / 不重写 `assets.password_enc` 列 | **绝不** `ALTER`/`DROP`/改类型/重建表/`UPDATE` 密文/索引 | `V-M4-05`（`password_enc` 索引数 = 0）、`V-M4-07`（列数 14、含该列） |
| 不触碰 `assets` 既有 CHECK 约束 | 9 个 `ck_assets_*`（尤其 `ck_assets_password_enc_version`）逐字不动 | `V-M4-08`（9 个命名 CHECK）、`V-M4-09`（负向：非法协议/端口/状态/无版本头仍报错） |
| 不触碰唯一键 | `uq_assets_bmc_ip` / `sqlite_autoindex_assets_1` 逐字不动 | `V-M4-04`（`unique=1 AND origin='u'` = 1） |
| 凭据路径不变 | `store.CredentialOf` 仍仅 `internal/ipmi` / `internal/redfish`；**M4 零解密调用点**；`AssetView` / `selectCols` / CSV 14 列不变 | `V-M4-10` 静态扫描 |
| 不删改密文以绕过密钥错配 | 沿用 A-02/A-03 fail-closed；M4 不产生任何密文写 | — |

### 6.2 新增数据不得存放敏感材料

> **M4 基线不新增任何表**，「新增表不得存放任何明文口令、BMC 账号或主密钥派生材料」在基线上**空真（vacuously true）**；同时把该约束**同等施加于所有新增配置文件 / 模板 / manifest / 生成物 / 内存结构**（§4.2 字段黑名单）：
>
> - 禁止出现：明文口令 / 产品密钥 / 域凭据真实值、`username` 值、BMC 账号、`bmc_ip` 值、`password_enc` 密文、`OOBAGE*` 形态串、`OOB_MASTER_KEY` / KEK / age passphrase / 任何主密钥派生材料。
> - 模板内敏感项**一律占位符**；渲染结果做「无未替换占位符 + 不含真实值」校验（V-PXE-09 / BR-PXE-08）；渲染后应答文件只写 `generated/answer/`（`0600`），不进日志、不进响应 Toast、不进 `.db`。
> - 附录 B 的**预案表**同样受约束：`pxe_profiles` / `pxe_templates` **没有** `password` / `username` / `bmc_*` / `credential` / `key` 任何列，且用 `ck_pxe_profiles_vars_no_secret` / `ck_pxe_templates_body_no_cipher` 做 DB 层兜底（已实测拒绝 `OOBAGE1:` 与 `password` 键，见 §9）。

### 6.3 「只读服务不得暴露数据库内容」的静态断言

交给安全工程师的机器可判定口径（与 MTC-10 同款）：

```
# 在 internal/pxe 与 handler_pxe*.go 内，以下命中数必须全为 0
grep -RInE 'database/sql|internal/store|internal/cred|password_enc|CredentialOf|\.Decrypt\(|OOB_MASTER_KEY' \
     project/backend/internal/pxe project/backend/internal/web/handler_pxe*.go   →  期望 0 命中
# 只读服务根内不得出现 .db / 配置文件
find <data>/pxe/resources <data>/pxe/generated -type f | grep -E '\.db$|config\.json|profiles\.json|manifest\.json'  → 期望 0
# 渲染应答/一键装机产物中不得出现凭据形态串
grep -RIn 'OOBAGE' <data>/pxe/generated   → 期望 0
```

---

## 7. 验证口径（任务书要求⑥）

### 7.1 结构验证 SQL 与期望值（M4 基线，零 schema 变更）

| # | 验证项 | SQL / 命令 | **期望值** |
|---|---|---|---|
| V-M4-01 | 版本戳未 bump | `PRAGMA user_version;` | **`1`** |
| V-M4-02 | 完整性 | `PRAGMA integrity_check;` | **`ok`** |
| V-M4-03 | 外键 / 日志模式 | `PRAGMA foreign_key_check;` / `PRAGMA journal_mode;` | **空结果** / **`delete`** |
| V-M4-04 | UNIQUE 自动索引数 | `SELECT COUNT(*) FROM pragma_index_list('assets') WHERE "unique"=1 AND origin='u';` | **`1`** |
| V-M4-05 | **`password_enc` 零索引** | `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='assets' AND COALESCE(sql,'') LIKE '%password_enc%';` | **`0`** |
| V-M4-06 | **索引计数** | `SELECT COUNT(*) FROM pragma_index_list('assets') WHERE name LIKE 'idx_assets_%';` | **`4`** |
| V-M4-06b | 全库显式索引计数 | `SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name LIKE 'idx_%';` | **`4`** |
| V-M4-07 | `assets` 列数 / 表数 | `SELECT COUNT(*) FROM pragma_table_info('assets');` / `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%';` | **`14`** / **`1`（仅 `assets`）** |
| V-M4-07b | 无新增 M4 表 | `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND (name LIKE 'pxe_%' OR name LIKE '%audit%');` | **`0`** |
| V-M4-08 | `assets` CHECK 数（逐字不变） | `SELECT COUNT(*) FROM pragma_check_list...` 或解析 `sqlite_master.sql` 中 `ck_assets_*` 命名 | **`9`**（名称清单见 §9；注：`sql/migrations/README.md:23` 写作「10 个 CHECK」为文档笔误，DDL 真源实测为 9，不影响真源，建议后续文档勘误） |
| V-M4-09 | 负向：既有约束仍生效 | 插入 `protocol='SSH'` / `port=70000` / `probe_status='探测中'` / `password_enc='raw-cipher'` | 分别报 `ck_assets_protocol` / `ck_assets_port` / `ck_assets_probe_status` / `ck_assets_password_enc_version` |
| V-M4-10 | 凭据调用边界 | 静态扫描 `CredentialOf` / `Decrypt` 生产调用点 | 仅 `internal/ipmi` + `internal/redfish`；`internal/pxe` 与 web 零命中 |
| V-M4-11 | 迁移文件集合 | `ls project/sql/migrations/` | **恰好** `{001_init.up.sql, 001_init.down.sql, README.md}`，**无 `002_*`** |
| V-M4-12 | DDL 快照一致 | `bash project/scripts/check_ddl_sync.sh` | `exit 0` + `OK: 001_init.up.sql 副本与真源逐字一致` |
| V-M4-13 | 配置文件脱敏 / 权限 | `stat` + 内容扫描 | `pxe/` = `0700`、`*.json` = `0600`；文件中 `OOBAGE` / `password` / `username` / `bmc_` 命中数 = **0** |
| V-M4-14 | 只读服务隔离 | 集成测试 `GET /../config.json`、`GET /../../oob-m1.db`、符号链接逃逸 | 全部 404/ERROR；响应体不含任何 `assets` 字段或 `OOBAGE` 串 |
| V-M4-15 | 重启后运行态 | 启服务 → 启用 → 建任务 → 重启 | 服务回「已停用」、任务列表空（E-65 → T-83）、Profile/配置完整恢复、`user_version` 仍 `1` |

> M1 既有 V-01~V-20、`sql/README.md §7`、`dev_seed.sql` 文末验证 SQL **全部继续成立且期望值不变**（含 `SELECT COUNT(*) FROM assets` = 8、`has_credential` 全未设置）。

### 7.2 `check_ddl_sync.sh`「扩展后」的通过标准

**M4 基线**：脚本**不改**，只校验 `001` 即通过（V-M4-12 / AC-PXE-23）。通过标准 = ① 真源 `$SRC` 存在；② embed 副本 `$DST` 存在；③ `diff -u` 无输出；④ `exit 0`；⑤ 输出 `OK: 001_init.up.sql 副本与真源逐字一致`。

**前瞻加固 / 附录 B 预案采用后的通用化扩展**（本节为**提案文本，不在 M4 落地**）：

```
改造点（check_ddl_sync.sh）：
  SRC_DIR="$ROOT/project/sql/migrations"
  DST_DIR="$ROOT/project/backend/internal/store/migrations"
  - 枚举 SRC_DIR 下全部 *.up.sql 与 *.down.sql（LC_ALL=C sort），而非单个常量
  - 对每个文件：DST_DIR 必须存在同名文件，且 diff -u 为空
  - 集合相等：SRC 文件集 == DST 中 *.sql 文件集（无缺失、无 DST 孤儿文件）
  - 每个 NNN_*.up.sql 必须有配对 NNN_*.down.sql；NNN 连续不跳号、不复用
  - 每个 up 脚本内的 `PRAGMA user_version = N` 与其 NNN 一致；最大 N == migrate.go 的 target
  - 任一不符 → 打印文件名 + diff，exit 1；全通过 → 逐文件打印 OK + 总数，exit 0
通过标准（扩展后）：
  ✅ exit 0
  ✅ N 个迁移文件全部「真源 ≡ embed 副本」逐字一致（N=1 为 M4 基线；N=2 为预案）
  ✅ 文件集合双向相等、up/down 成对、编号连续、版本戳自洽
  ✅ build.sh 第 3 步以该 exit code 为准，非 0 即中止构建（禁止静默漂移）
  ✅ M4 基线额外断言「不存在 002_*.sql」——若有人未经变更单私加迁移文件，门禁直接 FAIL
```

`sync_static.sh` 的对应改造（同样为提案）：把 `DDL_SRC`/`DDL_DST` 单文件常量改为**遍历 `DDL_SRC_DIR/*.up.sql`（及 `.down.sql`）逐个 `cp -f` + `cmp -s`**，并清理 DST 中真源已删除的残留 `.sql`（与其现有 §3「先清残留再覆盖」语义一致）；`GENERATED.md` 保持目录非空；幂等（连跑两次结果一致）。**注意**：`//go:embed migrations/*.sql` 已是通配，若把 `.down.sql` 也同步进 embed 目录，销毁性回滚脚本会被编进单文件二进制；建议把 embed 指令收窄为 `//go:embed migrations/*.up.sql`（附录 B.6 详述）。`check_no_cdn.sh` 只扫描 `$MIRROR`（web 静态/模板），**不受影响、无需改**。

### 7.3 验证状态标注（诚实标注「未实际验证」）

| 范围 | 状态 |
|---|---|
| 001 基线的 `user_version` / `integrity_check` / `foreign_key_check` / `journal_mode` / 列数 / 表数 / 索引计数 / CHECK 数 / 索引名清单 | ✅ **本次实测**（Python 3.13.14 + SQLite 3.53.1，临时库，原始输出见 §9） |
| 附录 B `002` 预案：空库 0→1→2、既有库 1→2、9 项负向 CHECK/UNIQUE、成对 down 回滚、`assets` 行与 `password_enc` 原样保留、索引计数 | ✅ **本次实测**（同上，临时库） |
| 目标运行时 **Go 1.22.5 + modernc.org/sqlite v1.29.10**（DSN PRAGMA、多语句整体 `Exec`、事务内 `user_version`、`//go:embed`） | ❌ **未实际验证**（M1 `sql/README.md §10` 已由 #7 在目标驱动实测过同类语义 41 项；预案落地前必须由后端在目标驱动重跑） |
| `check_ddl_sync.sh` / `sync_static.sh` / `build.sh` 全绿、`go vet` / `go test ./... -count=1`、运行时冒烟、QEMU 端到端 | ❌ **未实际验证**（M4 后续阶段责任；QEMU 端到端按 BR-PXE-20 为遗留风险，不得表述为已完成） |
| §4 配置文件原子写在 Windows / 国产 OS / 多架构上的 rename 语义、目录 fsync、`0700` 权限 | ❌ **未实际验证**（M6 多架构矩阵补验） |
| 静态扫描（V-M4-10 / §6.3）、只读服务隔离集成测试（V-M4-14） | ❌ **未实际执行**（交 QA / 安全工程师） |

---

## 8. 数据迁移风险清单（任务书 done 标准）

> M4 基线零迁移，故本清单以「**若改走附录 B 预案**」的风险为主，另含零变更方案自身的风险。

| # | 风险 | 触发 / 影响范围 | 等级 | 缓解 |
|---|---|---|---|---|
| **RK-01** | **版本号与 M5 冲突**：`002_add_audit_logs`（1→2）已预留 M5；M4 占用会迫使 M5 顺移 `003`（2→3），并需同步改 `migrations/README.md §2`、`database.sql §5`、`04_m1_data_model.md §8`、`17_m3_data_model.md §5.4` | 跨 M4/M5 迁移链、4 份文档 | **高** | **采用零变更即完全规避**；若启用预案，先由主理人裁定编号分配，NNN 与 `user_version` 一一对应、递增 +1、不跳号不复用 |
| **RK-02** | **`migrate.go` 硬编码 0→1**：现有代码对 `user_version=1` 的既有 M1~M3 库不会执行任何新 up（且 `version!=1` 直接 fail-closed），对 `user_version=0` 也只跑 001 | 启动时全库升级 | **高** | 必须改为有序迁移循环（B.6）；对 `version=0` 依次跑 001→002、对 `=1` 只跑 002、`=2` 跳过、`>2` fail-closed；每步后重读并断言 `user_version == step.version` |
| **RK-03** | **embed 镜像不同步**：`sync_static.sh` 只 `cp 001`，即使 002 写入真源也不会进入 `//go:embed` 视野 → 启动 `embedded migration unavailable` 或**静默漏迁移** | 构建期 / 运行期 | **高** | B.7 遍历同步 + `check_ddl_sync.sh` 集合相等断言；`build.sh` 保持「先 sync 后 check 后 build」 |
| **RK-04** | **`.db` 含真实密文**：迁移/回滚作用于唯一含 `password_enc` 的文件；误用 `001_init.down.sql`（销毁性，DROP 整表）会**销毁全部资产与密文** | 凭据不可恢复、启动 fail-closed | **高** | 回滚**只允许** `002_m4_pxe.down.sql`（只 DROP 本迁移对象）；禁止用 001 down；迁移前完成 `.db` 备份 + 记录主密钥来源标识（不记值）；与主密钥配对 |
| **RK-05** | **`database.sql` 快照版本戳回退**：快照头部明令禁止对 `user_version>=1` 已上线库重跑；bump 后若只改末尾 `PRAGMA` 而忘了整体重做快照，离线重建库会与迁移链不一致 | 灾备重建 / 空库初始化 | **中高** | B.8：快照必须整体包含全部 DDL + 索引 + `user_version = 2`，并把「禁止重跑」阈值改为 2；加「快照建库」与「migrate.go 升级」两条路径 `sqlite_master` 逐字比对用例 |
| **RK-06** | **DDL 真源/副本漂移**：`check_ddl_sync.sh` 只 diff 001，新增 002 不被校验 | 构建门禁失效 | **中高** | B.7 通用化；M4 基线额外断言「无 002 文件」 |
| **RK-07** | **种子数据伪造密文**：`dev_seed.sql` 若为新表写入 `OOBAGE*` 占位串 → 启动解密自检失败 fail-closed | 启动 | **中** | B.8：新表种子只用文档保留地址段、固定 UTC RFC3339、`WHERE NOT EXISTS` 幂等、**不含任何非空 password_enc / 密文 / 真实口令**；严禁生产库 |
| **RK-08** | **零变更方案：多进程并发写**：两个实例同时改 `profiles.json` 会 last-write-wins | 配置丢失 | **中** | `.lock` + 单写者互斥 + 原子 rename（§4.4）；文档明示「不支持多实例」 |
| **RK-09** | **零变更方案：配置损坏 / 未知 `schema_version`** | 服务不可用 | **中** | 拒绝加载 + 回退出厂默认 + 200 固定文案 Toast；**服务保持「已停用」**，不 fail-closed 整个工具；tmp 残留下次启动清理 |
| **RK-10** | **零变更方案：`generated/` 陈旧产物被分发** | 引导到错误脚本 | **中** | 视为缓存，启动/分发前按 `.sha256` 校验或确定性重建；不符 T-86 阻止分发 |
| **RK-11** | **零变更方案：opt-in 状态被误写进 `config.json`** → 重启自动开放对外监听 | 内网暴露面 | **高** | `config.json` schema **禁止** `enabled`/`service_state`/`task_*` 字段（§4.2）；运行态只在内存；V-M4-15 重启断言；M4-R-15 安全复核 |
| **RK-12** | **只读服务路径穿越 / 符号链接逃逸**读到 `config.json` 或 `.db` | 数据库内容暴露给 PXE 客户端 | **高** | 服务根仅两棵子树 + `Lstat` 拒符号链接 + `Rel` 校验 + 目录隔离 + 静态断言（§4.1/§6.3/V-M4-14） |
| **RK-13** | **占位符被真实口令替换后落盘 / 进日志** | 脱敏红线 | **高** | V-PXE-09 渲染后校验「无未替换占位符且无真实值」；`generated/answer/` `0600`；日志白名单禁值（§4.7b） |
| **RK-14** | **M4 与 M5 表设计重复**：M4 抢先建任务/Profile 表，M5 再加 `audit_logs` 与厂商 Profile → 双重来源、字段冲突 | 跨阶段返工 | **中** | 维持零变更；所有持久化需求按 §2.5 触发条件**统一由 M5 规划** |
| **RK-15** | **快照/真源 CHECK 数文档笔误**：`sql/migrations/README.md:23` 写「10 个 CHECK」，实测 9；若按 10 写验证断言会误报 | 验收误判 | 低 | 以 `001_init.up.sql` 为唯一真源；建议后续文档勘误（不在 M4 修改 SQL） |

---

## 9. 附录 A：本次临时库实测原始期望值（供 QA 复用）

```
# 基线（001_init.up.sql，Python 3.13.14 / SQLite 3.53.1，临时库实测）
user_version                 = 1
integrity_check              = ok
foreign_key_check rows       = 0
journal_mode                 = delete
tables (excl sqlite_%)       = ['assets']
all tables incl internal     = ['assets', 'sqlite_sequence']
assets columns               = 14
assets CHECK count           = 9   # ck_assets_name, _protocol, _vendor, _username,
                                   # _password_enc_version, _asset_group, _tags, _port, _probe_status
assets UNIQUE count          = 1   # uq_assets_bmc_ip
assets indexes               = [idx_assets_updated_at, idx_assets_probe_status,
                                idx_assets_protocol, idx_assets_asset_group,
                                sqlite_autoindex_assets_1]
idx_assets_% count           = 4
unique autoindex count       = 1
password_enc indexed         = 0
total explicit idx_% in db   = 4
```

```
# 附录 B 预案（002_m4_pxe.up.sql，两条路径实测；基线之上执行）
[fresh  0→1→2] user_version=2  integrity_check=ok  foreign_key_check=[]
[seeded 1→2  ] user_version=2  integrity_check=ok  foreign_key_check=[]
tables                     = ['assets', 'pxe_profiles', 'pxe_templates']
assets         cols=14  indexes=[4 显式 + sqlite_autoindex_assets_1]      ← 逐字不变
pxe_profiles   cols=14  indexes=[idx_pxe_profiles_menu_sort,
                                 idx_pxe_profiles_updated_at,
                                 sqlite_autoindex_pxe_profiles_1]
pxe_templates  cols=6   indexes=[idx_pxe_templates_kind,
                                 sqlite_autoindex_pxe_templates_1]
total explicit idx_%       = 7        # 4 (assets) + 2 (profiles) + 1 (templates)
unique autoindex total     = 3
password_enc indexed       = 0
[seeded] assets 行含 OOBAGE1:AAAA:BBBB 在 002 后原样保留
9 项负向全部按预期被拒：
  UNIQUE name / ck_pxe_profiles_os_type / ck_pxe_profiles_answer_template /
  ck_pxe_profiles_vars_no_secret（OOBAGE1: 串）/ ck_pxe_profiles_vars_no_secret（password 键）/
  ck_pxe_profiles_menu_enabled / ck_pxe_profiles_refs_relpath（../ 穿越）/
  ck_pxe_templates_body_no_cipher / ck_pxe_templates_kind
[down 2→1] user_version=1，tables=['assets']，assets 行数与内容不变（含密文占位串）
```

---

## 10. 附录 B：**不启用**的 `002_m4_pxe` 预案

> ### ⚠️ 本附录默认不执行、不落盘、不进入任何构建门禁
> 仅在**主理人书面推翻 A-PXE-05**、并经 `19_m4_prd.md §13.3 变更控制`走完需求变更单（评估对 UI / 架构 / 数据模型 / 后端 / 前端 / 测试 / 安全的影响）后，方可启用。启用即视为 **schema 变更**，必须按 `HARD_GATES.md` 严格模式与 B.10 的 10 项门禁执行。
> 与 M3 §5「可选缓存预案」同构；此处补齐任务书要求②的全部内容（完整可执行 SQL、migrate.go 升级、go:embed 通配、两个脚本、快照与种子同步），供主理人取用。

### B.1 触发条件与前置

- 触发：§2.5 任一条件成立（多用户/RBAC、可追溯任务历史、跨进程共享、需检索/关联、强引用完整性）。
- 前置：需求变更单批准 → 主理人裁定版本号（**优先与 M5 合并规划，避免 M4/M5 各 bump 一次**）→ 更新 `19_m4_prd.md` A-PXE-05/BR-PXE-18/N-PXE-13/AC-PXE-23 → 备份 `.db` 并记录主密钥来源标识 → 测试库演练。

### B.2 `project/sql/migrations/002_m4_pxe.up.sql`（完整可执行提案）

```sql
-- =============================================================================
-- 002_m4_pxe.up.sql   user_version: 1 -> 2   【不启用预案 / 禁止直接落盘】
-- 用途：M4 装机 Profile 与应答模板的持久化（仅当 A-PXE-05 被书面推翻）。
-- 事务：单事务原子提交；任一步失败自动回滚，user_version 保持 1。
-- 幂等：CREATE TABLE IF NOT EXISTS / CREATE INDEX IF NOT EXISTS / 版本戳常量赋值。
-- 前置：journal_mode / busy_timeout / foreign_keys 由运行时 DSN 保证，
--       本文件不得在事务内切换 journal_mode。
-- 红线：① 本文件绝不 ALTER/DROP/重写 assets 表或 assets.password_enc 列；
--       ② 新增表不含任何明文口令 / BMC 账号 / username / 主密钥派生材料列，
--          并用 CHECK 做 DB 层兜底（ck_*_vars_no_secret / *_body_no_cipher）；
--       ③ 所有路径列均为清单内相对路径，禁 '..' / 绝对路径（防路径穿越）；
--       ④ 时间列 UTC RFC3339，由 store.NowUTC() 显式传入，不用 DEFAULT CURRENT_TIMESTAMP；
--       ⑤ 无外键（延续 M1 单连接/无外键约定），逻辑引用由应用层 V-PXE-xx 维护。
-- =============================================================================
BEGIN IMMEDIATE;

CREATE TABLE IF NOT EXISTS pxe_profiles (
    id                INTEGER PRIMARY KEY AUTOINCREMENT,  -- 系统生成、只读
    name              TEXT    NOT NULL,                   -- 1-64，去首尾空白，业务唯一键
    os_type           TEXT    NOT NULL,                   -- 'ubuntu'|'centos-rhel'|'kylin'|'uos'|'windows'
    os_version        TEXT,                              -- <=64；V-PXE-07 字符白名单由应用层承担
    kernel_ref        TEXT,                              -- manifest 清单内相对路径
    initrd_ref        TEXT,                              -- manifest 清单内相对路径
    answer_template   TEXT    NOT NULL,                   -- 'kickstart'|'preseed'|'autoinstall'|'unattend'
    answer_file       TEXT,                              -- 手填字段已下线；兼容保留，manifest 清单内相对路径；应答案由 PrepareInstall 按 OS 自动派生
    variables_json    TEXT    NOT NULL DEFAULT '{}',      -- 仅 V-PXE-08 白名单【非敏感】变量；禁口令/BMC 账号/密文
    menu_label        TEXT,                              -- <=64
    sort_order        INTEGER NOT NULL DEFAULT 0,         -- 菜单排序 0..9999
    menu_enabled      INTEGER NOT NULL DEFAULT 1,         -- 是否进菜单；【不是】服务 opt-in 状态（后者永不持久化）
    created_at        TEXT    NOT NULL,                   -- UTC RFC3339，store.NowUTC() 显式传入
    updated_at        TEXT    NOT NULL,                   -- UTC RFC3339，编辑刷新；默认排序前导列

    CONSTRAINT uq_pxe_profiles_name UNIQUE (name),
    CONSTRAINT ck_pxe_profiles_name
        CHECK (length(trim(name)) >= 1 AND length(name) <= 64),
    CONSTRAINT ck_pxe_profiles_os_type
        CHECK (os_type IN ('ubuntu','centos-rhel','kylin','uos','windows')),
    CONSTRAINT ck_pxe_profiles_os_version
        CHECK (os_version IS NULL OR length(os_version) <= 64),
    CONSTRAINT ck_pxe_profiles_answer_template
        CHECK (answer_template IN ('kickstart','preseed','autoinstall','unattend')),
    -- 变量集：只放非敏感白名单键；DB 层做形态 + 关键字兜底，精确白名单由 V-PXE-08 承担
    CONSTRAINT ck_pxe_profiles_vars_shape
        CHECK (substr(trim(variables_json),1,1) = '{' AND length(variables_json) <= 4096),
    CONSTRAINT ck_pxe_profiles_vars_no_secret
        CHECK (instr(lower(variables_json),'oobage') = 0
           AND instr(lower(variables_json),'password') = 0
           AND instr(lower(variables_json),'passwd') = 0
           AND instr(lower(variables_json),'secret') = 0
           AND instr(lower(variables_json),'username') = 0
           AND instr(lower(variables_json),'bmc_') = 0),
    CONSTRAINT ck_pxe_profiles_refs_relpath
        CHECK ((kernel_ref  IS NULL OR (length(kernel_ref)  <= 255 AND substr(kernel_ref,1,1)  <> '/' AND instr(kernel_ref,'..')  = 0))
           AND (initrd_ref  IS NULL OR (length(initrd_ref)  <= 255 AND substr(initrd_ref,1,1)  <> '/' AND instr(initrd_ref,'..')  = 0))
           AND (answer_file IS NULL OR (length(answer_file) <= 255 AND substr(answer_file,1,1) <> '/' AND instr(answer_file,'..') = 0))),
    CONSTRAINT ck_pxe_profiles_menu_label
        CHECK (menu_label IS NULL OR length(menu_label) <= 64),
    CONSTRAINT ck_pxe_profiles_sort_order
        CHECK (sort_order BETWEEN 0 AND 9999),
    CONSTRAINT ck_pxe_profiles_menu_enabled
        CHECK (menu_enabled IN (0,1))
);

CREATE TABLE IF NOT EXISTS pxe_templates (
    id          INTEGER PRIMARY KEY AUTOINCREMENT,
    name        TEXT    NOT NULL,                          -- 业务唯一键
    kind        TEXT    NOT NULL,                          -- 'kickstart'|'preseed'|'autoinstall'|'unattend'
    body        TEXT    NOT NULL,                          -- 纯文本模板；口令/密钥/域凭据【一律占位符】
    created_at  TEXT    NOT NULL,                          -- UTC RFC3339
    updated_at  TEXT    NOT NULL,                          -- UTC RFC3339
    CONSTRAINT uq_pxe_templates_name UNIQUE (name),
    CONSTRAINT ck_pxe_templates_name
        CHECK (length(trim(name)) >= 1 AND length(name) <= 64),
    CONSTRAINT ck_pxe_templates_kind
        CHECK (kind IN ('kickstart','preseed','autoinstall','unattend')),
    CONSTRAINT ck_pxe_templates_body
        CHECK (length(body) BETWEEN 1 AND 262144),
    -- DB 层兜底：模板正文不得出现 OOBAGE 密文形态串；真实值检测由 V-PXE-09 承担
    CONSTRAINT ck_pxe_templates_body_no_cipher
        CHECK (instr(lower(body),'oobage') = 0)
);

CREATE INDEX IF NOT EXISTS idx_pxe_profiles_menu_sort ON pxe_profiles (menu_enabled, sort_order, id);
CREATE INDEX IF NOT EXISTS idx_pxe_profiles_updated_at  ON pxe_profiles (updated_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_pxe_templates_kind        ON pxe_templates (kind, id);

PRAGMA user_version = 2;
COMMIT;

-- 后置验证（期望值，已实测）：
--   PRAGMA user_version;                                             -> 2
--   PRAGMA integrity_check;                                          -> ok
--   SELECT COUNT(*) FROM pragma_index_list('assets') WHERE name LIKE 'idx_assets_%'; -> 4（不变）
--   SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name LIKE 'idx_%';     -> 7
--   SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND tbl_name='assets'
--          AND COALESCE(sql,'') LIKE '%password_enc%';                -> 0
--   SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'; -> 3
-- =============================================================================
```

### B.3 `project/sql/migrations/002_m4_pxe.down.sql`（成对回滚提案）

```sql
-- =============================================================================
-- 002_m4_pxe.down.sql   user_version: 2 -> 1  【不启用预案】
-- 仅 DROP 本迁移新增对象；**绝不触碰 assets 表 / assets.password_enc 列**。
-- 销毁性：会丢失全部 Profile 与模板数据，执行前必须人工确认 + 备份 + 与主密钥配对。
-- 严禁使用 001_init.down.sql 回滚本迁移（它会 DROP 整表、销毁全部密文）。
-- =============================================================================
BEGIN IMMEDIATE;

DROP INDEX IF EXISTS idx_pxe_templates_kind;
DROP INDEX IF EXISTS idx_pxe_profiles_updated_at;
DROP INDEX IF EXISTS idx_pxe_profiles_menu_sort;
DROP TABLE  IF EXISTS pxe_templates;
DROP TABLE  IF EXISTS pxe_profiles;

PRAGMA user_version = 1;
COMMIT;

-- 后置验证：user_version=1；表集仅 assets；assets 14 列 / 4 索引 / 含 password_enc 不变
-- =============================================================================
```

### B.4 表结构 / 字段 / 默认值 / 状态枚举 / 时间格式 / 外键策略

| 表 | 字段 | 类型 | 可空 | 默认 | 说明 |
|---|---|---|---|---|---|
| `pxe_profiles` | `id` | INTEGER PK AUTOINCREMENT | 否 | 自增 | 系统生成、只读 |
| | `name` | TEXT | 否 | — | 1-64，UNIQUE（`uq_pxe_profiles_name`） |
| | `os_type` | TEXT | 否 | — | CHECK 5 值枚举 |
| | `os_version` | TEXT | 是 | NULL | ≤64 |
| | `kernel_ref` / `initrd_ref` / `answer_file` | TEXT | 是 | NULL | manifest 清单内相对路径，CHECK 禁 `..`/绝对；`answer_file` 手填已下线（兼容保留），应答案由 `PrepareInstall` 按 OS 自动派生 |
| | `answer_template` | TEXT | 否 | — | CHECK 4 值枚举 |
| | `variables_json` | TEXT | 否 | `'{}'` | 仅非敏感白名单变量；CHECK 禁密文/口令/BMC 关键字 |
| | `menu_label` | TEXT | 是 | NULL | ≤64 |
| | `sort_order` | INTEGER | 否 | `0` | 0..9999 |
| | `menu_enabled` | INTEGER | 否 | `1` | 0/1；**不是**服务 opt-in 状态 |
| | `created_at` / `updated_at` | TEXT | 否 | — | **UTC RFC3339**，显式传入 |
| `pxe_templates` | `id` / `name` / `kind` / `body` / `created_at` / `updated_at` | INTEGER / TEXT / TEXT / TEXT / TEXT / TEXT | 否 | — | `name` UNIQUE；`kind` CHECK 4 值；`body` 1..262144 且禁 `OOBAGE` |

- **状态枚举**：`os_type`(5) / `answer_template`(4) / `kind`(4) / `menu_enabled`(0,1) / `sort_order`(0..9999)。**装机任务状态机与服务启用状态机不落库**（§5.2），故无 `task_status` / `enabled` 列 —— 这是刻意设计，防止 M4-R-15 重启自动暴露。
- **时间格式**：与 `assets` 完全一致，`store.NowUTC()` = `time.Now().UTC().Format(time.RFC3339)`；**不用** `DEFAULT CURRENT_TIMESTAMP`（其格式 `YYYY-MM-DD HH:MM:SS` 非 RFC3339）。
- **外键策略**：**零外键**。延续 M1「单连接 / 无外键」约定（`database.sql:57`、M3 §5 预案亦无 FK），`foreign_keys=ON` 仅保持与未来一致。`profile.variables_json` 与 manifest 之间、`PxeTask.asset_id` 与 `assets.id` 之间都是**逻辑引用**，由应用层 V-PXE-xx 维护；`PRAGMA foreign_key_check` 恒为空。理由：① 不把外部可达的数据面与含密文的 `assets` 表建立任何 DB 层关联；② 避免 SQLite 外键在迁移/回滚时的顺序陷阱；③ 单机单用户无需级联完整性。
- **关系**：`pxe_profiles.answer_template` →（逻辑）`pxe_templates.kind`；`pxe_profiles.kernel_ref/initrd_ref/answer_file` →（逻辑）manifest 清单项；两表之间**无 FK、无 JOIN 必需**。

### B.5 索引清单（预案）

| 表 | 索引 | 字段 | 类型 | 理由 |
|---|---|---|---|---|
| `pxe_profiles` | `idx_pxe_profiles_menu_sort` | `(menu_enabled, sort_order, id)` | 普通 | 菜单生成：只取启用项并按顺序输出，覆盖查询 |
| `pxe_profiles` | `idx_pxe_profiles_updated_at` | `(updated_at DESC, id DESC)` | 覆盖 | 控制台列表默认稳定排序 |
| `pxe_profiles` | `sqlite_autoindex_pxe_profiles_1` | `name` | UNIQUE 自动 | 表级 UNIQUE 自动生成，不手工建 |
| `pxe_templates` | `idx_pxe_templates_kind` | `(kind, id)` | 普通 | 按 OS 类型/模板种类选择模板 |
| `pxe_templates` | `sqlite_autoindex_pxe_templates_1` | `name` | UNIQUE 自动 | 表级 UNIQUE 自动生成 |

> `variables_json` / `body` 为长文本，**不建索引 / 不建 FTS**（无点查需求，且建索引会扩大敏感字段暴露面）。**全库 `password_enc` 索引数恒 0**。预案后全库显式 `idx_%` = **7**，UNIQUE 自动索引 = **3**，表数（excl `sqlite_%`）= **3**。

### B.6 `migrate.go` 升级方案（任务书要求②）

**现状问题**（F-03）：硬编码单文件、只处理 `0→1`、`version!=1` 直接 fail-closed。

**改造提案**（保持 `store.Migrate(db)` 签名不变）：

```go
//go:embed migrations/*.up.sql          // ← 由 *.sql 收窄为 *.up.sql（见下）
var migrationFS embed.FS

type migration struct {
    version int
    file    string
}
// 有序、NNN 与目标 user_version 一一对应、递增 +1、不跳号、不复用
var migrations = []migration{
    {1, "migrations/001_init.up.sql"},
    {2, "migrations/002_m4_pxe.up.sql"},
}
const targetVersion = 2 // == len(migrations)，可由 len(migrations) 推导避免漂移

func Migrate(db *sql.DB) error {
    var current int
    if err := db.QueryRow("PRAGMA user_version;").Scan(&current); err != nil { ... }

    // ① 未来版本 / 非法版本 → fail-closed，禁止自动降级、禁止盲目重跑 up
    if current < 0 || current > targetVersion {
        return fmt.Errorf("unsupported database user_version=%d (binary target=%d)", current, targetVersion)
    }
    // ② 按序升级：0 新库 → 001(0→1) → 002(1→2)；1 既有 M1~M3 库 → 只跑 002
    for _, m := range migrations {
        if m.version <= current { continue }        // 已应用，跳过（关键：不重跑 001）
        ddl, err := migrationFS.ReadFile(m.file)
        if err != nil { return fmt.Errorf("embedded migration %s unavailable: %w", m.file, err) }
        if _, err := db.Exec(string(ddl)); err != nil {   // 脚本自带 BEGIN IMMEDIATE/COMMIT
            return fmt.Errorf("apply %s: %w", m.file, err)
        }
        // 每步后断言版本戳，防止脚本漏写 PRAGMA 造成半迁移
        var after int
        if err := db.QueryRow("PRAGMA user_version;").Scan(&after); err != nil { ... }
        if after != m.version {
            return fmt.Errorf("migration %s did not stamp user_version=%d (got %d)", m.file, m.version, after)
        }
        current = after
    }
    if current != targetVersion { return fmt.Errorf("unsupported database user_version=%d", current) }
    return nil
}
```

| 场景 | 行为 |
|---|---|
| `user_version = 0`（全新空库） | 依次执行 001（`0→1`）、002（`1→2`），最终 `= 2` |
| `user_version = 1`（既有 M1/M2/M3 库） | **只执行 002**（`1→2`），001 被 `m.version <= current` 跳过；`assets` 全部数据与 `password_enc` 原样保留 |
| `user_version = 2` | 全部跳过，no-op |
| `user_version > 2`（二进制比库旧 / 未来版本） | **fail-closed 拒绝启动**，禁止自动降级、禁止盲目重跑 up（沿用 M1 铁律） |
| 任一步脚本失败 | 该脚本自带 `BEGIN IMMEDIATE…COMMIT`，事务回滚，`user_version` 保持不变；启动报错退出 |

**`//go:embed` 通配改造说明**：

- 现有 `//go:embed migrations/*.sql` **本身已经是通配，能自动匹配新增的 `002_m4_pxe.up.sql`**，语法层面无需改动；真正的缺口是 F-04/F-06：**`sync_static.sh` 只把 001 拷进 `backend/internal/store/migrations/`**，所以新文件根本不在 embed 视野内。
- **建议收窄为 `//go:embed migrations/*.up.sql`**：若把 `.down.sql` 一并同步进 embed 目录，销毁性回滚脚本会被编进单文件二进制（体积增大 + 误用面）。收窄后运行时只嵌 up 脚本；`.down.sql` 保留在 `sql/migrations/` 供 CLI / 灾备使用。
- 每个 up 脚本必须**自带** `BEGIN IMMEDIATE` / `PRAGMA user_version = N` / `COMMIT`（M1 已实测 modernc 支持「事务内 user_version + 多语句整体 Exec」），`migrate.go` 不再包外层事务，避免嵌套。

### B.7 `check_ddl_sync.sh` / `sync_static.sh` / `build.sh` 改造清单（任务书要求②）

| 对象 | 现状 | 预案改造（**提案，M4 基线不改**） |
|---|---|---|
| `scripts/check_ddl_sync.sh` | `SRC`/`DST` 为 `001_init.up.sql` 单文件常量，只 `diff -u` 一次 | 改为遍历 `SRC_DIR/*.up.sql` + `*.down.sql`（`LC_ALL=C sort`）：逐个 `diff -u` 真源 ≡ embed 副本；**集合双向相等**（无缺失、无 DST 孤儿）；每个 up 有配对 down；NNN 连续不跳号；up 内 `PRAGMA user_version = N` 与 NNN 一致且最大 N == `targetVersion`；任一不符打印文件名+diff 并 `exit 1`；全通过逐文件打印 OK 与总数、`exit 0`。**M4 基线可只做「加固」：保留 001 校验，额外断言「不存在 `002_*.sql`」**（不改 schema 也能防私加迁移） |
| `scripts/sync_static.sh` | `DDL_SRC`/`DDL_DST` = `001_init.up.sql` 单文件；`mkdir -p` + `cp -f` + `cmp -s` | 改为 `DDL_SRC_DIR` / `DDL_DST_DIR`：遍历 `DDL_SRC_DIR/*.up.sql`（及 `.down.sql`）逐个 `cp -f` + `cmp -s`；**清理 DST 中真源已删除的残留 `.sql`**（与现有 §3「先清残留再覆盖」语义一致，防止旧 002 残留被 embed）；保留 `GENERATED.md` 使目录非空；幂等（连跑两次一致）。前端镜像逻辑（`REQUIRED` / `check_no_cdn.sh` / manifest）**完全不动** |
| `scripts/check_no_cdn.sh` | 只扫 `$MIRROR`（`internal/web/{static,templates}`） | **无需改**；`.sql` 不在其扫描范围 |
| `scripts/check_licenses.sh` | 依赖固定 / 0BSD / THIRD_PARTY_NOTICES | **无需改**（预案不新增 Go 依赖） |
| `scripts/build.sh` | 步骤 2 sync → 3 check → 9 build | **顺序无需改**；仅建议第 3 步输出打印「已校验 N 个迁移文件」。任何一步非零即中止的既有语义保持 |
| `sql/migrations/README.md` | 清单含 M5 `002`（1→2） | 新增 `002_m4_pxe`（1→2）行；**M5 `002_add_audit_logs` 顺移为 `003_add_audit_logs`（2→3）**；更新 §1 目标版本 = 2、§3 migrate.go 循环逻辑、§6 一致性校验命令（扩展为对比全部迁移文件） |
| `sql/README.md` | §2/§4/§7/§8/§10 中的 `user_version = 1`、验证期望值、上线步骤 | 同步改为 2；§7 增加新表/索引计数验证；§8 上线步骤加「测试库演练 001→002→down→001」；§10 验证状态回填目标驱动实测 |
| `04_m1_data_model.md §8` / `17_m3_data_model.md §5.4` / `18_m3_delivery_report.md §1` | M5 `002` 预留 / M3 零变更结论 | 追加版本协调说明（**历史文档结论本身不改写**，只加注「M4 占用 002 后 M5 顺移 003」） |

### B.8 `sql/database.sql` 完整快照 与 `sql/seed/dev_seed.sql` 同步要求

**`database.sql`（完整快照，必须整体重做，不能只改末尾一行）**：

1. 头部：版本改 `user_version = 2`；「唯一真源」表述由「`001_init.up.sql`」改为「`sql/migrations/` 下有序迁移集合（001 + 002）」；**「禁止对 `user_version >= 1` 的已上线库直接重跑」阈值改为 `>= 2`**；口令红线小节追加「新增表不含任何口令/BMC 账号/主密钥派生材料」。
2. 事务体内：保留 `assets` 的 `CREATE TABLE` / 4 个 `CREATE INDEX` **逐字不变**；在同一 `BEGIN IMMEDIATE…COMMIT` 内**追加** `pxe_profiles`、`pxe_templates` 的完整 DDL 与 3 个 `CREATE INDEX`（与 `002_m4_pxe.up.sql` 语句块**逐字一致**）。
3. 末尾：`PRAGMA user_version = 1` → **`= 2`**（只出现一次）；§4 版本规则补 `2 = M4`；§5 迁移清单新增 002、M5 顺移 003；§6 验证期望值改为 `user_version=2` / 显式 `idx_%`=7 / 表数=3 / `assets` 仍 14 列 4 索引 / `password_enc` 索引=0。
4. **关键陷阱**：快照是「空库一次性建到最新版」，**不能**把 002 的 `BEGIN IMMEDIATE` / `PRAGMA user_version = 2` / `COMMIT` 直接嵌套进 001 的事务（SQLite 不支持事务嵌套，且中间那句 `PRAGMA user_version = 1` 会把版本戳回退）。必须合并成**单事务、末尾只写一次 `= 2`**。
5. 一致性验证：`check_ddl_sync.sh` 扩展后，需从快照抽取 `CREATE TABLE` / `CREATE INDEX` 语句块，分别与 001、002 真源逐字 `diff`；并加一条用例——比较「`sqlite3 < database.sql` 建出的空库」与「`migrate.go` 0→1→2 升级出的库」的 `sqlite_master` 完全一致。

**`sql/seed/dev_seed.sql`（同步要求）**：

1. 追加 `pxe_profiles` / `pxe_templates` 种子行：`INSERT … SELECT … WHERE NOT EXISTS (SELECT 1 FROM pxe_profiles WHERE name = ?)` 幂等（沿用 BR-12 口径，不用 `INSERT OR IGNORE`）。
2. 合规：仅文档保留地址段（`192.0.2.x` / `2001:db8::/32`）、**无任何真实口令 / 真实 BMC 账号 / 非空 `password_enc` / `OOBAGE*` 形态串**（否则 A-02 启动解密自检 fail-closed）；`variables_json` 只能用 V-PXE-08 白名单键且**不得命中 `ck_pxe_profiles_vars_no_secret` 关键字**（实测会拒绝）；`body` 内口令一律占位符且不含 `OOBAGE`；`created_at`/`updated_at` 用固定 UTC RFC3339 常量。
3. 头部「前置：必须先执行 `sql/database.sql` 令 `user_version = 1`」改为 **`= 2`**；保留「★ 严禁生产库 ★」与全部既有 8 行 `assets` 种子（期望值 `COUNT(*) FROM assets` = 8 不变）。
4. 文末验证 SQL 增加：`COUNT(*) FROM pxe_profiles` / `pxe_templates` 的期望值、`COUNT(*) FROM sqlite_master WHERE name LIKE 'idx_%'` = 7、`PRAGMA user_version` = 2；负向用例补新表 CHECK。
5. **不得在任何种子中伪造密文**（`dev_seed.sql:12-15` 既有铁律同样适用于新表）。

### B.9 版本号与 M5 协调

| 版本 | 迁移 | 说明 |
|---|---|---|
| 0→1 | `001_init.up.sql` | M1 基线，逐字不动 |
| **1→2（预案）** | `002_m4_pxe.up.sql` | M4 占用；M5 原预留的 `002_add_audit_logs` **必须顺移** |
| 2→3（M5） | `003_add_audit_logs.up.sql` | M5 审计日志表；同步更新 `migrations/README.md`、`database.sql §5`、`04_m1_data_model.md §8`、`17_m3_data_model.md §5.4` |
| 规则 | `NNN` 文件名与目标 `user_version` 数值一致、递增 +1、不跳号、不复用；每个 up 有配对 down | 与 M3 §5.4 一致 |

> **强烈建议**：若主理人决定启用预案，优先把 M4 的持久化需求**并入 M5 一次性规划**（M5 本就要加 `audit_logs` 与厂商 Profile），避免 M4/M5 连续两次 bump 带来的双倍回归面。这正是 §1 R-02 维持 `user_version = 1` 的理由之一。

### B.10 数据库变更专用门禁 10 项（`HARD_GATES.md`，仅预案启用时）

1. **变更目的**：M4 装机 Profile 与应答模板需持久化 / 可检索（仅当 §2.5 触发）；必须附需求变更单编号与主理人批准记录。
2. **影响表/字段/索引/约束**：新增 `pxe_profiles`(14 列 / 8 CHECK / 1 UNIQUE)、`pxe_templates`(6 列 / 4 CHECK / 1 UNIQUE)、3 个显式索引、2 个 UNIQUE 自动索引；`user_version 1→2`；**`assets` 与 `password_enc` 零影响**。
3. **兼容性分析**：`user_version=0` 走 001→002；`=1` 只走 002（历史 `password_enc` 密文与主密钥配对不变，启动解密自检不受影响）；`>2` fail-closed；无密文版本兼容问题；与 M5 编号协调见 B.9。
4. **迁移 SQL**：B.2（单事务、`IF NOT EXISTS`、幂等、`BEGIN IMMEDIATE`）。
5. **回滚 SQL**：B.3（只 DROP 本迁移对象，`2→1`；**严禁用 001 down**）。
6. **测试数据与步骤**：仅文档保留地址段；密文用 `OOBAGE1:AAAA:BBBB` 占位格式串验证「既有密文原样保留」；9 项负向 CHECK/UNIQUE 用例（§9）；测试库演练 0→1→2→down→1→2。
7. **备份方案**：沿用 `sql/README.md §5` 与主密钥配对备份，记录 `user_version=1/2` + `sha256` + 主密钥来源标识（不记值）；`VACUUM INTO` 一致性副本；`pxe/` 配置目录独立备份。
8. **上线步骤**：变更单批准 → 备份 → 停服 → 测试库演练 up/down → 改 `migrate.go` + 两脚本 + 快照 + 种子 + README → `build.sh` 全绿 → 启动自动迁移 → 跑 §B.11 验证 → 冒烟（Profile 增改删 / 菜单生成 / 资源校验 / 联动 T-82）。
9. **验证 SQL**：`user_version=2`、`integrity_check=ok`、`foreign_key_check` 空、显式 `idx_%`=7、`assets` 14 列 / `idx_assets_%`=4 / `password_enc` 索引=0、表数=3、负向 CHECK 全部报错、down 后回 1 且 `assets` 完好。
10. **失败恢复策略**：迁移事务回滚 → `user_version` 保持 1；密钥错配 fail-closed（不得删改密文绕过）；回滚用 `.db` 备份或 `002_m4_pxe.down.sql`；**绝不 DROP/UPDATE `password_enc`**；`current>target` 一律拒绝启动；四层回滚（代码 / 数据库+主密钥 / 配置 / 静态资源镜像）中「数据库+主密钥」必须配对。

**严格模式 6 项产物**：风险清单（§8 RK-01~15）、测试用例（§9 / B.11 / `19_m4_prd.md §10.2`）、回滚方案（B.3 / B.10-10）、验收标准（§7 / B.11 / AC-PXE-23 更新）、日志与监控点（§4.7b / `19_m4_prd.md §10.4`）、失败处理（§4.3 / §4.6 / B.10-10）。

### B.11 预案验证口径（与 §7.1 对照）

| 项 | 基线期望 | 预案期望 |
|---|---|---|
| `PRAGMA user_version` | `1` | **`2`** |
| `PRAGMA integrity_check` | `ok` | `ok` |
| `PRAGMA foreign_key_check` | 空 | 空 |
| `PRAGMA journal_mode` | `delete` | `delete` |
| `pragma_index_list('assets') WHERE name LIKE 'idx_assets_%'` | `4` | `4`（不变） |
| `sqlite_master WHERE type='index' AND name LIKE 'idx_%'` | `4` | **`7`** |
| `unique=1 AND origin='u'`（`assets`） | `1` | `1` |
| `password_enc` 相关索引 | `0` | `0` |
| `pragma_table_info('assets')` | `14` | `14` |
| 表数（excl `sqlite_%`） | `1` | **`3`** |
| `check_ddl_sync.sh` | 只校验 001，`exit 0` | 校验 001+002 全部文件、集合相等、up/down 成对，`exit 0` |
| `migrate.go` | 0→1 | 0→1→2 / 1→2 / 2 no-op / >2 fail-closed |

---

## 11. 给下游的输入摘要

| 对象 | 必须继承的约定 |
|---|---|
| **主理人（team-lead）** | 核心结论 **零 schema 变更、`user_version` 保持 1**；§10 附录 B 为**不启用预案**，任何启用须走 `19_m4_prd.md §13.3` 需求变更单 + B.10 门禁；文档 19/20/21/23 不受本文占用 |
| **架构师（arch-m4，文档 20/21）** | 两面隔离新增一条**数据层铁律**：PXE 数据面 handler **零 `*sql.DB` 句柄**；`pxe/` 目录布局（§4.1）与「只读服务根仅 `resources/` + `generated/`」；配置/资源/运行态三层划分（§0.4）；`opt-in` 状态恒不持久化；D-05 在数据面不适用（PRD §2.3） |
| **后端工程师（#39 `internal/pxe`）** | **零 schema 变更，`store.Migrate` 行为不变、不新增 store 文件**；实现 §4.1 目录布局、§4.2 字段白名单与敏感字段黑名单、§4.3 原子写、§4.4 单写者 + 只读快照、§5.2 内存态任务/服务状态机（仿 M2 SOL / M3 vmSession：上限、空闲超时、`CloseAll`）；配置/模板/资源读写**不经过 `.db`**；`internal/pxe` 不 import `internal/store` / `internal/cred` / `database/sql`；`//go:embed` 只用于自研纯文本模板，绝不内嵌或伪造 GPL 二进制（BR-PXE-04）；零新增 Go 模块依赖（JSON 走标准库 `encoding/json`） |
| **前端工程师（#40）** | 所有文件侧失败按 D-05 以 `200 + 固定文案 Toast/片段` 呈现，零插值（BR-PXE-19）；预览区只读、不插值到 Toast；重启后服务状态区恒显示「已停用」；任务区常驻「不展示 OS 内部安装进度」说明；禁用自有 `setInterval`（沿用 M1 D-08） |
| **QA（#42）** | 跑 §7.1 的 V-M4-01~15（重点 V-M4-01 版本戳 / V-M4-05 密文零索引 / V-M4-06 索引计数 4 / V-M4-11 无 002 文件 / V-M4-15 重启运行态）；`check_ddl_sync.sh` 按现状即通过；补 §4.5 重启矩阵与 §4.7(a) 全部 D-05 用例；QEMU 端到端按 BR-PXE-20 记为遗留风险，不得写成已验证 |
| **安全工程师（#44）** | 复核 §6.1（9 个 CHECK + UNIQUE + `password_enc` 零索引逐字不变）、§6.2（新增文件零敏感值）、§6.3 静态断言（数据面零 DB 句柄、服务根无 `.db`/配置、生成物无 `OOBAGE`）、§4.7(b) 脱敏日志白名单、M4-R-15（`config.json` 禁 `enabled` 字段）、BR-PXE-11（M4 零凭据解密调用点，MTC-10 扫描） |
| **运维 / 主理人** | M4 不 bump 版本、不新增迁移、不改 `migrate.go` / 两个脚本 / `database.sql` / `dev_seed.sql`；`pxe/` 目录独立备份（**不需主密钥配对**），`.db` 备份仍与主密钥配对（两套流程互不替代）；回滚只需停服 + 服务回默认关闭 + 配置目录替换 |

---

## 12. 待确认项（非阻塞，均给出默认可执行取值）

| 编号 | 事项 | 本文默认 | 影响 |
|---|---|---|---|
| Q-M4-01 | `<data>/pxe/` 是否允许 `OOB_PXE_DIR` 覆盖 | 允许，缺省 `<data>/pxe`，路径校验同 `OOB_DB_PATH` | 纯实现口径，不改数据模型 |
| Q-M4-02 | 配置文件格式 JSON vs YAML | **JSON**（`encoding/json` 标准库，零新增依赖；M5 厂商 Profile 才用 YAML，BR-PXE-03） | 影响后端解析实现，不改 schema 裁定 |
| Q-M4-03 | `config.json` / `profiles.json` 单文件上限与 Profile 数量上限 | 256 KiB / 256 条 | 纯实现口径；超限按业务失败 200+Toast |
| Q-M4-04 | 装机任务空闲超时阈值 | 30min 无新事件（沿用 A-PXE-12 默认） | 纯实现口径 |
| Q-M4-05 | `generated/` 是否在启动时强制全量重建 | 否，视为缓存：按 `.sha256` 校验或按需确定性重建；不符即 T-86 阻止分发 | 影响启动耗时，不改数据模型 |
| Q-M4-06 | 是否启用 §10 附录 B 预案 | **默认不启用**；启用须主理人书面推翻 A-PXE-05 + 需求变更单 + B.10 门禁 | 启用才触发 schema 变更与全部迁移改造；建议并入 M5 一次性规划 |
| Q-M4-07 | `sql/migrations/README.md:23` 「10 个 CHECK」与 DDL 实测 9 个的文档笔误 | 以 `001_init.up.sql` 为真源，M4 不改 SQL、不改文档；建议后续勘误 | 仅验收断言口径，V-M4-08 以 9 为准 |
| Q-M4-08 | M4 与 M5 版本预留（`002_add_audit_logs`）如何长期协调 | M4 维持 `user_version=1`，`002` 保留给 M5 | 仅当预案启用时才需按 B.9 顺移 M5 至 `003` |

---

> **文档结束**　|　`project/docs/22_m4_data_model.md` v1.0　|　数据建模师（库清源 / dm-m4）
> 落盘范围：**仅本文一个文档**；未修改任何代码、SQL、脚本或其它文档。文中 DDL 与脚本改造均为提案文本。
