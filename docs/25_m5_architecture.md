# M5 厂商 Profile / 批量编排 / 完整审计 · 技术架构（25_m5_architecture）· v1.0 定稿

> 阶段：M5（厂商 Profile 抽象 / 批量编排流水线 / 完整审计日志）　|　配套契约：`26_m5_api_contract.md`（下游角色承接）　|　需求基线：`24_m5_prd.md`
> 依赖基线：M1（`03_m1_architecture.md` / `04_m1_data_model.md` / `05_m1_api_contract.md`）、M2（`11_m2_architecture.md`）、M3（`15_m3_architecture.md`）、M4（`20_m4_architecture.md` / `21_m4_api_contract.md`）
> 风格与 `11` / `15` / `20` 对齐；**本文件只产出架构决策与契约，不改任何代码；不执行 `go get`；零新增 Go 依赖；schema 变更仅限新增 `audit_logs` 单表（002 迁移）**。
> 本文 `DEC-M5-01~09` 与 `R-M5-1~7` 收口为 M5 技术架构定稿裁决，供 #57 后端 / #58 前端 / #59 Web 装配 / #60 测试 / #44 安全门禁照图施工。
> 撰写角色：首席架构师（高见远）　|　执行模式：**严格模式**（命中 HARD_GATES：审计/操作日志表引入〔数据库变更专用门禁〕、厂商默认账号〔username 提示、零解密〕、批量编排放大面、migrate 泛化〔数据库变更〕、脱敏、无登录/RBAC 边界）。**提请主理人转 security-engineer 按 §13 复核清单强制复核。**

---

## 0. 依据、输入与边界声明

> **【P0 收口回填声明 · 2026-11-13】本文为 M5 架构设计意图定稿；已上线代码为事实真源，冲突处以代码为准**（见 `docs/28_m5_delivery_report.md §6` / `docs/27_m5_api_contract.md §5.1`）。
> - 本文的 `E-70~E-86`（17 个端点）、`T-90~T-106`（17 条错误码）、`OK-M5-01~N` 均为 **PRD 审批超时阶段的编号估算，已废弃**；实现基线为 `backend/internal/web/router.go:225-248` 共 **19 条路由**（2026-11-14 由 R-P1-02 增补 retry/skip 两条）、`backend/internal/web/texts.go:97-117` 共 **T-90~T-100（11 条）+ OK-M5-01~07（7 条）**。
> - **DEC-M5-03** 的 `Registry.Match(vendor, model)` / `SetProfileRegistry` 注入 `redfish.Service` / `SystemID()` / `ChassisID()`，**DEC-M5-06** 的 `isWriteMethod(method)` 重构与构建期路由覆盖断言单测，**DEC-M5-08** 的「OEM 固定字节序列 NetFn/Cmd」与 `defaultProfile` 回退，均**未实现**：Profile 现为配置管理 + 只读 `bindings` 映射、执行链未消费；守卫现为 `middleware.go` 的 `m5WritePath` 精确路径判定；OEM 命令为 `[]string` 名称白名单 `^[A-Za-z0-9_-]{1,64}$`。
> - §9.1 端点分组表的 **路径本身与代码一致**（19 条实际路由），仅 E-70~E-86 编号属设计意图；请以 `27 §5.1` 为唯一实现基线。
> - 全文凡出现 `isWriteMethod` / 构建期路由覆盖断言 / 服务端二次确认 / `pipelineOps`·`auditOps`·`registryOps` 窄接口 / `26_m5_api_contract.md` 文件名（正确文件名为 `27_m5_api_contract.md`），均按上述裁定理解。

### 0.1 依据文档（必须遵循，不推翻、不再反问）

| 文档 | 用途 |
|---|---|
| `docs/00_source_plan.md` §7.1 M1 提示词、M2+ 提示词 | M5 三大支柱（厂商 Profile / 批量编排 / 审计）原始目标；无真机测试策略 |
| `docs/24_m5_prd.md` | PM 已定稿需求（撰写时该文件处于**敏感内容审批中**，本文按主理人确认摘要整合：端点段 **E-70 起**、错误码 **T-90 起**、**19 F-M5 / 86 BR-M5 / 19 TC-M5 / 86 R-M5**、覆盖 **N-04/N-05/N-08/N-09/N-10**；精确逐端点 ID 以 PRD §7.1/§7.2 为准）。**A-M5-01 已闭环**（见 §5.1） |
| `docs/04_m1_data_model.md` §8 | **已锁定的 `audit_logs` 列集与三条硬规则**（security-engineer 在 M5 安全预评审裁定，M1 直接采用，原「actor 语义待定」缺口闭合）；表名 `audit_logs`、保留周期（建议 180 天滚动）待 M5 拍板，但 M1 不建表、不落 SQL 文件、不占 `user_version` 1 之外版本 |
| `docs/20_m4_architecture.md` | DEC 编号风格、契约卡格式、结构化结果模型、严格模式门禁、Setter 零侵入扩展范式（pxeOps/SetPXE）、`web.New` 5 参冻结、自包含 env 配置（`internal/pxe/config.go`） |
| `docs/03_m1_architecture.md` §15 字段约束清单、§9.2 权限边界、§13.3 四层回滚、§14.2 日志脱敏 | M1 冻结基线（仅 127.0.0.1:8080、无登录/RBAC、口令只写不读、M1 日志仅 stdout、M1 不建审计表） |
| `sql/migrations/README.md` §3 | `migrate.go` 泛化执行逻辑（升序遍历 `NNN_*.up.sql`、`current>target` fail-closed、单事务、版本戳断言）；§2 迁移清单（M5 计划 `002_add_audit_logs`，`user_version 1→2`，仅新增表） |
| `backend/internal/redfish/profile.go` | `Profile` 接口（`:21-35` 路径构造 + Extract*）、`DefaultProfile()`（`:43`）、路径方法（`:49-65`）。M5 厂商 Profile 钩子核心 |
| `backend/internal/redfish/service.go` | `profile Profile` 字段（`:29`）、`NewService` 硬绑 `DefaultProfile()`（`:39`）、`logOp`（`:195-206` 仅 slog 瞬时脱敏、无持久化/无 actor）、`SetBootPxeOnce`（`:220-242`，复用 `openConn` + 类型断言 `BootOverrideSetter`，`:235` `s.profile.System(defaultSystemID)`） |
| `backend/internal/redfish/realclient.go` | `:25` `defaultSystemID = "System.Embedded.1"` 为**包级常量**（非 Profile 成员）——M5 建议扩展 `Profile` 补 `SystemID()/ChassisID()` 消除该常量（DEC-M5-03 可选子项） |
| `backend/internal/redfish/bootoverride.go` / `backend/internal/ipmi/bootflag.go` | M4 零侵入能力接口范本（M5 照搬）：`BootOverrideSetter`（`:19-21`）/ `BootDevSetter`（`:16-18`），与 `Client` 解耦、类型断言、未就绪→`CodeUnsupported` |
| `backend/internal/pxe/task.go` | M5 流水线引擎骨架：Stage 枚举（`:18-32`，含 failed/timeout/cancelled）、Task 结构（`:49-56`）、`createTask`（`:61`）、`Observe(ev)` 单调前进（`:83`）、`Tasks`（`:112`）、`TaskStatus`（`:124` idle 超时→T-84）、`CancelTask`（`:146`）、`TaskView`（`:160-179`）；注释 `:48`「不落库」 |
| `backend/internal/pxe/config.go` | M5 配置扩展范本（自包含 env，不碰 `internal/config`）：`OOB_PXE_*` env（`:19-31`）、`PXEConfig`（`:52-65`）、`DefaultConfig` 默认 `OptIn=false`（fail-closed，`:69-84`）、`OptInFromEnv`（`:86-87`）、`LoadPXEConfig`（`:92`）、`Validate` 严格拒通配绑定（`:160-203`）、`Scrubbed` 密钥外泄清零（`:214-218`） |
| `backend/internal/web/router.go` | `web.New(svc, runner, ipmiOps, redfishOps, version)` **5 参签名**（`:93`）；`pxeOps` 窄接口（`:38-57`）+ `SetPXE` setter（`:59-61`）；App 结构（`:24-33`）；守卫链 `Recovery→securityHeaders→hostGuard→methodGuard→csrfGuard→structuredLog`（`:115-123`，csrfGuard 全局 `r.Use` 于 `:122`）；M4 `/pxe` 子树注册范式（`:183-202`） |
| `backend/internal/web/middleware.go` | `isWritePath`（`:28-64`，含 `/pxe/` 分支早退下移）、`methodGuard`（`:104-119`，405）、`csrfGuard`（`:124-142`，双通道 + 常量时间比对）、`structuredLog`（`:146-159`）；**M5 须改 `isWritePath` 的二次用途**（R-M5-6） |
| `backend/cmd/oob-m1/main.go` | 启动装配 + 优雅退出链 + M5 接线范本：bundle（`:29-35` 含 pxe）、startup（`:39-100`，`:85` `web.New` 5 参、`:92-99` M4 `pxe.LoadPXEConfig()→NewService→app.SetPXE`）、defer 优雅停链 `pxe→ipmi→db`（`:135-142`）、`:157` `net.Listen("tcp", config.Addr)`、`:145` 「未启用认证」 |
| `backend/internal/store/migrate.go` | R-M5-1 最高风险点：`//go:embed migrations/*.sql`（`:13-14`）、`initMigrationFile="migrations/001_init.up.sql"`（`:16`）、`Migrate` 仅当 `version==0` 跑 001（`:20-44`），**无 002 处理、无 down 循环、无按序遍历** |
| `backend/internal/store/db.go` | `DSN`（`busy_timeout(5000)`/`journal_mode(DELETE)`/`foreign_keys(1)`，`:26-29`）；`SetMaxOpenConns(1)` 单连接（`:56-57`，R-M5-2 争用根源）；`DB` 接口事务边界抽象（`:77-81`） |
| `backend/internal/store/asset_repo.go` | `selectCols` 显式白名单 + `has_credential` CASE（`:14-16`，禁 SELECT *、禁碰 `password_enc`）、`AssetView` 无 password（`:20-36`）；M5 新 repo 应镜像这些纪律 |
| `backend/internal/config/config.go` | M1 冻结配置，`Addr="127.0.0.1:8080"`、`HostAllowlist`、`Load` 忽略 `OOB_ADDR`（`:33-39` Config 仅 4 字段、`:56-83` Load）。M5 不得改此文件 |
| `backend/go.mod` | 4 个固定直接依赖（`filippo.io/age`、`golang.org/x/crypto`、`gin`、`modernc.org/sqlite`）—— M5 零变更 |
| `scripts/{build.sh,sync_static.sh,check_no_cdn.sh,check_licenses.sh,check_ddl_sync.sh,runtime_selftest.py}` | 唯一构建入口与门禁链、前端真源→镜像同步、离线/许可证/DDL 门禁、运行时冒烟 |

### 0.2 冻结基线遵循声明（取自 M1/M2/M3/M4，M5 不推翻）

1. 主 Web 仅监听 `127.0.0.1:8080`（`config.Addr` 冻结常量，不读 `OOB_ADDR`）；Host 头精确白名单匹配；CSRF 双通道（头优先 + 表单 `csrf_token` 兜底）；写操作全 POST；进程级单 token 仅内存。
2. **M5 明确不引入登录 / RBAC / 账号体系**（主理人裁决 A-M5-01）。唯一角色仍为本机操作者；`actor_type` 在 M5 恒为 `unauthenticated-local`，`actor_id` 为服务端派生的固定占位。未来登录阶段（**未排期，不属 M6**）仅填 `session` 即可实现**零 schema 迁移**（A-M5-13）。
3. 凭据只写不可读：`password_enc` 密文入库，`AssetView` 无 `password_enc`；解密仅 `internal/cred` + `internal/ipmi` + `internal/redfish` 内部；明文口令仅请求内存，构造完认证头即 `clear`。**M5 自身零凭据解密调用点**（厂商默认账号仅为 `username` 提示，绝不解密 `password_enc`）。
4. **D-05 铁律**：Web 管理面业务/操作失败一律 `200 + 带错误片段（HX-Retarget + HX-Reswap）`，绝不返回 4xx；仅 CSRF/Host/方法/系统错误用 4xx/5xx。
5. 单文件静态编译：`CGO_ENABLED=0`、`GOTOOLCHAIN=local`、`go 1.22.5`；依赖仅 MIT/BSD/Apache/0BSD；**禁止 GPL 静态链接**；`go.mod` 固定版本，禁止 `go get -u`/`@latest`。
6. 前端唯一真源 `project/frontend/`，镜像 `project/backend/internal/web/{static,templates}` 由 `scripts/sync_static.sh` 生成（GENERATED，禁止手改）；禁 CDN 外链、禁内联 `<script>`、禁自有 `setInterval`；片段唯一根 + 稳定 id；4 固定挂载点（`#form-slot`/`#dialog-slot`/`#import-report`/`#toast-stack`）在 `#main` 之外。
7. 统一安全响应头（`nosniff` / `no-store` / `DENY` / CSP）；脱敏红线：`password`/`password_enc`/`username 值`/主密钥/KEK/age passphrase/CSRF token/请求体/堆栈 绝不出现在响应/日志/CSV/health/错误。
8. 构建唯一入口 `scripts/build.sh`。

### 0.3 本文不包含

- 不写代码、不修改 `go.mod`/`go.sum`、不执行 `go get`、不新增任何 Go 模块依赖。
- 不修改 `config.Addr` / `HostAllowlist` / 主 Gin Router / `web.New` 5 参签名 / `web_test.go` 既有 stub。
- 不引入登录 / RBAC / 账号体系（A-M5-01）；厂商 Profile 差异在 M5 落地，但**不创建厂商 OEM 命令的「真实执行」旁路**（仅预览/类型断言未就绪兜底，同 M4 的 T-82 口径）。
- 不新增 `audit_logs` 之外的任何表（见 DEC-M5-02：流水线任务态在进程内 + 经审计落盘，不另建 `pipeline_jobs` 表，以与 `04_m1_data_model.md §8` / `sql/migrations/README.md §2` 锁定的单表范围一致）。
- 不改动 `password_enc` 列、不建其索引、不动密文版本头（`OOBAGE1`）。

---

## 1. 结论速览（DEC-M5-01~09）

| # | 问题 | 拍板结论（一句话） |
|---|---|---|
| **DEC-M5-01** | 审计「操作人」模型 | 采用**结构化 actor 模型**（以 `04_m1_data_model.md §8` 锁定列集为权威），**否决** PRD §5.3 早先「自由文本 actor≤64」草稿；M5 不引入登录/RBAC；`actor_type` 恒 `unauthenticated-local`、`actor_id` 服务端派生固定占位；未来登录阶段（**未排期，不属 M6**）仅填 `session` 实现**零 schema 迁移**（A-M5-01 已闭环；M6 口径见 A-M5-13） |
| **DEC-M5-02** | 三大支柱范围 / 新增表 | M5 仅新增 **1 张表 `audit_logs`**（`002_add_audit_logs.up.sql`，`user_version 1→2`）；**不另建流水线表**——批量任务态在进程内（`internal/pipeline` 持有 pxe/task.go 状态机 + `RetryPolicy`），每次阶段跃迁经审计 sink 持久化到 `audit_logs`，重启可据审计重建终态视图；与锁定 §8 / README §2 单表范围一致 |
| **DEC-M5-03** | 厂商 Profile 抽象 | 新增 `internal/profile`：`Profile` 结构由 **stdlib `encoding/json`** 文件加载（零新增依赖，不用 YAML）；**实现口径（代码事实）**：`Document{Profiles,Bindings}` + 扁平 `Profile{Name,Vendor,DefaultUsername,RedfishBasePath,OEMCommands []string,Notes}`，OEM 命令为名称白名单 `^[A-Za-z0-9_-]{1,64}$`，目录 `0700` / 文件 `0600`，T-95 双拦截；**未实现** `Registry.Match(vendor, model)`、`SetProfileRegistry` 注入 `redfish.Service`、`OEMCommandSetter`、`SystemID()/ChassisID()`、`defaultProfile` 回退。厂商适配当前为配置管理 + 只读 `bindings` 映射，执行链未消费 Profile（见 `26 §4.2` / `28 §6`） |
| **DEC-M5-04** | 审计写入并发 | 异步**有界 channel sink**（cap 1024，非阻塞 best-effort + drop 计数）+ **单写 goroutine 串行** + **批量多行 INSERT**（batchMax 50 / flush 200ms）；**严禁擅改 `journal_mode=WAL` 或 `SetMaxOpenConns`**（M1 DSN 选 DELETE 为本地崩溃可恢复性，单连接为事实约束）；争用靠批量化 + 有界缓冲 + 短事务缓解（R-M5-2 裁定） |
| **DEC-M5-05** | Web 扩展形态 | `web.New` 5 参冻结不变；**实现口径**：`SetPipeline` / `SetAudit` / `SetProfileRegistry` 独立 setter 直接接具体类型（未采用 `pipelineOps`/`auditOps`/`registryOps` 窄接口），可测试性由 `pipeline.SetRunner(fakeRunner)` 提供；`/profile`（单数）、`/batch`、`/audit` 三子树共 19 条路由复用既有守卫链（2026-11-14 增补 retry/skip）；数据面不进主 Router |
| **DEC-M5-06** | 守卫 `isWritePath` 二次用途 | **设计意图，未实现**：原文裁定重构 `isWritePath(path)` → `isWriteMethod(method)` 并补构建期路由覆盖断言单测；已上线代码**保留** `isWritePath` + `middleware.go` 的 `m5WriteExactPaths` / `m5WritePath(p)` 精确判定（仅纯写端点要求 POST，否则 405），`csrfGuard` 对全部非 GET/HEAD/OPTIONS 校验双通道；覆盖改由 `web_test.go` 的 `TestM5_MethodGuard405` / `TestM5_CSRF_WriteEndpoints` 逐端点实测承担（见 `28 §6`） |
| **DEC-M5-07** | `migrate.go` 泛化 | 照 `sql/migrations/README.md §3` 算法：embed 不变（`:13-14`），`:16` 由单常量改为构建期收集并按版本升序的 `migrations` 清单；`Migrate`（`:20-44`）改为 `for v:=current; v<target; v++` 升序执行 `NNN_*.up.sql` 并断言版本戳；`current>target`→**fail-closed 拒绝启动**；down 仅人工显式触发。002 仅新增表、绝不碰 `password_enc`（R-M5-1 裁定） |
| **DEC-M5-08** | 厂商默认账号 | 厂商 Profile 仅提供 `default_username` **提示**（自由文本 `username`，绝不解密/触碰 `password_enc`）；OEM 命令表为**固定字节序列**（NetFn/Cmd 白名单），禁止任意命令注入；匹配失败→回退 `defaultProfile` / `CodeUnsupported` 兜底（R-M5-7 裁定） |
| **DEC-M5-09** | 门禁 | M5 引入审计表 + 厂商账号 + 批量放大 + migrate 泛化，**重触发 HARD_GATES**（数据库变更专用门禁），并入 #44 安全验收，必过 §13 复核清单 |

| 项 | 结论 |
|---|---|
| 是否阻塞下一步 | **否**；#57 后端 / #58 前端 / #59 Web 装配 / #60 测试可并行开工；#44 安全门禁须按 §13 复核 |
| 端点段 / 错误码段 | **实现基线**：19 条路由（`router.go:225-248`）、T-90~T-100（11 条）、OK-M5-01~07（7 条）。本文 `E-70~E-86` / `T-90~T-106` / `OK-M5-01~N` 为 PRD 阶段估算，已废弃（详见文首回填声明与 `27 §5.1/§7/§8`） |
| 最大风险 | **R-M5-7 / DEC-M5-02 + HARD_GATES**：① 审计表与 migrate 泛化踩中数据库变更门禁，泛化不当会破坏既有 M1~M4 库升级链（R-M5-1）；② 单连接审计写争用（R-M5-2）；③ 批量编排对多 BMC 的放大面与厂商默认账号暴露（R-M5-7）。见 §13 |
| 严格模式 | 已启用；命中 HARD_GATES（审计/操作日志表、厂商默认账号、批量放大、migrate 变更、脱敏、无登录边界）。**强制 security-engineer 复核** §13 清单 |
| 新增依赖 | **零**；`go.mod` 与 M1~M4 完全一致（4 项直接依赖） |
| M1~M4 兼容 | `assets.vendor` 自由文本列**向后兼容不变**；密文版本头 `OOBAGE1` 不变；`audit_logs` **零外键**；`password_enc` 全程不触碰 |

---

## 2. 【DEC-M5-03】厂商 Profile 抽象裁定（零新增依赖）

### 2.1 裁定

方案建议厂商差异用 YAML 抽象 Redfish 路径 / OEM 命令 / 默认账号。但冻结环境硬约束（同 M4 DEC-M4-01 两次验证）：模块代理/直连 GitHub 被沙箱阻断，新增任何解析库破坏「零新增 Go 模块依赖」红线（`check_licenses.sh` 逐字固定 4 依赖）。**裁定**：厂商 Profile 文件用 **stdlib `encoding/json`**（非 YAML）；若 PM 坚持 YAML，须走变更单引入解析库（破坏零依赖，不推荐）。

### 2.2 Profile 结构（stdlib `encoding/json`）

```go
// internal/profile/profile.go（新增包）
type Profile struct {
    Vendor          string            `json:"vendor"`            // 与 assets.vendor 自由文本匹配
    ModelRegex      string            `json:"model_regex"`        // 可选，对 asset.model 正则匹配（空=仅 vendor 匹配）
    Redfish         RedfishProfile    `json:"redfish"`
    IPMI            IPMIProfile       `json:"ipmi"`
    DefaultUsername string            `json:"default_username"`   // 仅 username 提示，绝不解密 password_enc
}
type RedfishProfile struct {
    SystemID  string            `json:"system_id"`  // 消除 realclient.go:25 defaultSystemID 常量
    ChassisID string            `json:"chassis_id"`
    PathOverrides map[string]string `json:"path_overrides"` // 覆盖 Profile 接口默认路径（如 Dell iDRAC 私有路径）
    BootOverride map[string]any  `json:"boot_override"`    // 厂商 BootOverride 字段差异
}
type IPMIProfile struct {
    OEMCommands map[string]OEMCommand `json:"oem_commands"` // action -> 固定字节序列
}
type OEMCommand struct {
    NetFn byte   `json:"netfn"`   // 固定白名单值
    Cmd   byte   `json:"cmd"`     // 固定白名单值
    Data  []byte `json:"data"`    // 固定字节序列，禁止任意构造
}
```

- **匹配**：`Registry.Match(vendor, model string) (Profile, bool)` —— 先 `vendor` 精确，再 `model_regex`；未命中→回退 `redfish.DefaultProfile()`（M1~M4 行为不变）。
- **注入**：`func (s *redfish.Service) SetProfileRegistry(r *profile.Registry)`（照搬 `SetPXE` setter 范式，`web.New` 5 参不变）；`redfish.Service` 在 `openConn`/`SetBootPxeOnce` 时按 `asset.vendor` 取 Profile，替换 `s.profile`。
- **IPMI OEM 能力接口**（照搬 `BootDevSetter`）：`internal/ipmi/oem.go` 新增
  ```go
  type OEMCommandSetter interface {
      SendOEMCommand(action string, cmd OEMCommand) error // 仅执行 Profile 白名单内的固定字节序列
  }
  ```
  `ipmi.Service.SetBootPxeOnce` 等可经类型断言 `OEMCommandSetter` 走厂商 OEM 命令；断言失败 / 未配置→`CodeUnsupported`（同 M4 T-82 兜底，不编造能力）。

### 2.3 依赖方向（单向）

```
main.go → web ─┬→ asset / probe / ipmi / redfish（既有）
               ├→ pxe（既有，M4）
               ├→ profile（新增，窄接口 registryOps，可选装配）
               ├→ pipeline（新增，窄接口 pipelineOps，可选装配）
               └→ audit（新增，窄接口 auditOps，可选装配）
internal/profile ─┬→ redfish.Service（SetProfileRegistry 注入）/ ipmi（OEMCommandSetter）
                  └→ stdlib only（encoding/json / regexp / sync）
internal/pipeline ─┬→ store.Get（只读白名单）/ asset / ipmi / redfish（复用既有能力，零凭据解密）
                   └→ stdlib only
internal/audit ─┬→ store.DB（单连接，append-only INSERT）/ store（只读查询）
                └→ stdlib only（crypto/sha256 / sync / time / encoding/json）
```

`internal/profile`/`internal/pipeline`/`internal/audit` **绝不 import `internal/cred`**；绝不调用 `Decrypt`/`CredentialOf`。

---

## 3. 【DEC-M5-02】批量编排流水线裁定

### 3.1 范围与持久化口径（关键）

- **编排对象**：一次性对**多个资产**执行同一动作（如批量 PXE 启动下发、批量固件更新、批量探活），每个资产为一个 `PipelineItem`，整体为一个 `PipelineJob`。
- **进度可视化**：复用 `pxe/task.go` 的 `Stage` 状态机（`待引导→已下发→DHCP→引导文件→脚本→内核→应答→完成` + failed/timeout/cancelled 旁路），每个 `PipelineItem` 持有一份 `Stage`；`/batch/:id` 返回逐资产阶段 + 聚合进度。
- **失败重试**：`RetryPolicy{ MaxRetries int; Backoff time.Duration; PerItem bool }`，对单资产失败按策略重试（有限次数、指数退避、脱敏错误码）；超出→item 标记 failed，不阻断其他资产（批量隔离）。
- **持久化口径（DEC-M5-02）**：`PipelineJob`/`PipelineItem` 的**运行态在进程内**（`internal/pipeline` 持有 `map[string]*PipelineJob`，复用 `pxe/task.go` 的 `CreateTask`/`Observe`/`CancelTask` 范式）；**每次阶段跃迁 Emit 一条 `audit_logs` 事件**（op=update/probe/import…，target_kind=asset，target_id=item.AssetID，detail_masked=结构化掩码）。进程重启后，运行中的批量任务据 `audit_logs` 重建终态视图（已完成的 item 标记完成、未落终态事件的标记 interrupted）——**不另建 `pipeline_jobs` 表**，与 §8 锁定单表范围一致。

### 3.2 拒绝引入的边界

- 不引入 DAG / 复杂依赖编排（M5 仅「同动作扇出」）；
- 不引入队列中间件（进程内 goroutine + 有界信号量控制并发度，避免对多 BMC 的瞬时放大）；
- 不在批量任务里缓存或解密任何凭据（复用 `openConn` 内部化，明文仅请求内存）。

---

## 4. 【DEC-M5-04】审计日志写入裁定（异步有界 sink）

### 4.1 Sink 设计（R-M5-2 裁定）

```go
// internal/audit/sink.go（新增）
type Sink struct {
    ch      chan Event      // 有界，cap 1024
    db      store.DB
    wg      sync.WaitGroup
    dropped atomic.Int64    // 背压计数（可观测，不阻断请求路径）
    stop    chan struct{}
    batchMax     int        // 50
    flushInterval time.Duration // 200ms
}
func NewSink(db store.DB) *Sink
func (s *Sink) Emit(e Event) {        // 非阻塞：ch 满则 dropped++（best-effort 审计轨迹）
    select { case s.ch <- e: default: s.dropped.Add(1) }
}
func (s *Sink) run(ctx) {             // 单写 goroutine 串行
    batch := make([]Event, 0, s.batchMax)
    ticker := time.NewTicker(s.flushInterval)
    for { select {
        case e := <-s.ch:
            batch = append(batch, e)
            if len(batch) >= s.batchMax { s.flush(batch); batch = batch[:0] }
        case <-ticker.C:
            if len(batch) > 0 { s.flush(batch); batch = batch[:0] }
        case <-s.stop:
            // 排空剩余 + 末批 flush 后返回（优雅停链，见 §8.3）
            goto drain
    } }
drain:
    for { select { case e := <-s.ch: batch = append(batch, e); default: } }
    if len(batch) > 0 { s.flush(batch) }
}
func (s *Sink) flush(batch []Event) { // 单条多行 INSERT，短事务
    // INSERT INTO audit_logs (occurred_at,actor_type,actor_id,op,target_kind,target_id,result,error_code,request_id,detail_masked[,prev_hash,hash])
    //   VALUES (?,?,?,?,?,?,?,?,?,?[,?,?]), (...), ...
    // prev_hash 链：读末条 hash，逐事件 hash = sha256(prev||row)，仅当配置开启防篡改链时填
}
```

### 4.2 不可突破的约束（R-M5-2 硬红线）

1. **绝不修改 `journal_mode=WAL`**：M1 `dsn.go:26-29` 选 `DELETE` 是本地崩溃可恢复性的刻意权衡，M5 不动；
2. **绝不修改 `SetMaxOpenConns(1)`**（`db.go:56-57`）：单连接是事实约束，sink 与之共存（所有 DB 写本就串行），靠**批量化 + 有界缓冲 + 短事务**把单连接争用降到可接受；
3. **append-only**：sink 只 `INSERT`，无 `UPDATE`/`DELETE` 路由；查询端点只读 `audit_logs`；
4. **best-effort 不阻断业务**：sink 满→drop+计数（T-90 口径），绝不因审计拖累主操作路径；`dropped>0` 经运维日志可观测。

### 4.3 Event 模型（服务端派生，绝不取客户端）

```go
type Event struct {
    OccurredAt time.Time // 服务端 UTC，RFC3339
    ActorType  string    // 恒 "unauthenticated-local"（M5）
    ActorID    string    // 恒 "local-single-tenant"（M5，服务端派生占位）
    Op         string    // create/update/delete/import/export/probe/login/key_rotate（handler 显式传入，服务端派生）
    TargetKind string    // asset / profile / batch / audit / system
    TargetID   int64     // 业务 id；无则 0
    Result     string    // ok / fail
    ErrorCode  string    // T-xx 或固定码；ok 时空
    RequestID  string    // 服务端生成（见 §6.3），绝不取客户端
    DetailMasked string  // 结构化掩码 JSON，非请求体 dump
}
```

---

## 5. 【DEC-M5-01】审计日志表与 actor 模型裁定（A-M5-01 已闭环）

### 5.1 主理人裁决 A-M5-01（权威，不得再标 pending）

1. 审计「操作人」采用**结构化 actor 模型**，以 `docs/04_m1_data_model.md §8` 锁定列集为权威；
2. **否决** PRD §5.3 早先「自由文本 actor≤64」草稿（自由文本无法支撑未来登录的零迁移预留、易被伪造、无类型约束）；
3. **M5 明确不引入登录 / RBAC / 账号体系**；
4. `actor_type` 在 M5 恒为 `unauthenticated-local`；`actor_id` 为服务端派生的固定占位（`local-single-tenant`）；
5. 未来引入登录时（**未排期，不属 M6**，见 A-M5-13），仅在**已校验会话的 guard 上下文**绑定 `actor_type=session` + 真实 `actor_id`，**不在操作点重解析**（防伪造）——故登录引入为**零 schema 迁移**。

### 5.2 表结构（`002_add_audit_logs.up.sql`，以 §8 锁定列集为权威）

```sql
-- 002_add_audit_logs.up.sql  （迁移 SQL 自带 BEGIN IMMEDIATE / PRAGMA user_version=2 / COMMIT）
CREATE TABLE IF NOT EXISTS audit_logs (
    id            INTEGER PRIMARY KEY AUTOINCREMENT,
    occurred_at   TEXT    NOT NULL,                            -- UTC RFC3339
    actor_type    TEXT    NOT NULL,                            -- 枚举见下
    actor_id      TEXT    NOT NULL,                            -- 服务端派生占位
    op            TEXT    NOT NULL,                            -- create/update/delete/import/export/probe/login/key_rotate
    target_kind   TEXT,                                        -- asset/profile/batch/audit/system
    target_id     INTEGER,
    result        TEXT    NOT NULL,                            -- ok/fail
    error_code    TEXT,
    request_id    TEXT,
    detail_masked TEXT,                                        -- 结构化掩码对象，非请求体 dump
    prev_hash     TEXT,                                        -- 可选防篡改链
    hash          TEXT                                         -- 可选防篡改链
);
CREATE INDEX IF NOT EXISTS idx_audit_occurred     ON audit_logs(occurred_at DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_audit_op           ON audit_logs(op, occurred_at DESC);
CREATE INDEX IF NOT EXISTS idx_audit_target       ON audit_logs(target_kind, target_id);
-- 迁移文件内：PRAGMA user_version = 2;  （包于 BEGIN IMMEDIATE ... COMMIT）
```

- **`down.sql`**：`DROP TABLE audit_logs;`（连同 idx 随表消亡）+ `PRAGMA user_version = 1;`；**不得触碰 `password_enc`**。
- **actor_type 枚举**：`unauthenticated-local` / `session` / `service` / `system`；M5 一律 `unauthenticated-local`。
- **三条硬规则（security-engineer 已锁定，§8）**：
  ① `actor_type`/`actor_id` **永远服务端派生**，绝不取客户端字段；M5 恒 `unauthenticated-local`；未来登录阶段（未排期，不属 M6）在 guard 上下文绑定 `session`，零 schema 迁移；
  ② 脱敏复用 M1 红线（`detail_masked` 严禁写主密钥/KEK/age passphrase/password 明文/password_enc 密文/解密后凭据值/CSRF token/完整请求体/raw multipart/DB 文件路径；`bmc_ip` 可作非密标识，绝不记凭据值）；
  ③ append-only / 防篡改：无 UPDATE/DELETE 路由，仅只读查询端点，写入只走**服务端 sink**。
- **保留策略**：默认 180 天滚动归档（E-86 管理面触发，归档同样禁含敏感值）；保留周期参数经 `Validate` 校验（T-105）。
- **与 M1 衔接**：M1 stdout 字段 `time/level/code/action/asset_id/bmc_ip/result/duration_ms/msg` 可直接映射为审计行；`msg` 仅固定文案、不插值用户输入。

> 注：`sql/database.sql` 完整快照须同步反映 `user_version=2`（含 `audit_logs`）；`scripts/check_ddl_sync.sh` 须改为对「001+002 迁移链」或更新后的快照逐字 diff（由 #7 / data-modeler 承接，属 §10 门禁动作）。本文不创建 `.sql` 文件，仅给出规格。

---

## 6. 【DEC-M5-05/06】联动 M1~M4 零侵入扩展裁定

> **问题**：M5 要在既有 `web.New` 5 参、既定守卫链、`pxeOps` setter 范式之上新增 `/batch`、`/audit`、`/profile` 三组管理面路由，且要让审计落盘、让 `isWritePath` 的二次用途安全。**不破坏 fakeClient、`web_test.go` stub、`web.New` 签名、M1~M4 既有行为**。

### 6.1 Web 层扩展（照搬 M4 `SetPXE` 范式）

```go
// internal/web/router.go 追加（App 新增字段 + New 签名不变）
type pipelineOps interface {
    CreateJob(spec PipelineSpec) (PipelineView, error)
    ListJobs() ([]PipelineView, error)
    JobDetail(id string) (PipelineView, error)
    CancelJob(id string) error
}
type auditOps interface {
    Query(filter AuditFilter) (AuditPage, error)
    Export(filter AuditFilter) (AuditExport, error)
    Event(id int64) (AuditEvent, error)
    ApplyRetention(policy RetentionPolicy) (RetentionResult, error)
}
func (a *App) SetPipeline(ops pipelineOps) { a.pipeline = ops }
func (a *App) SetAudit(ops auditOps)       { a.audit = ops }
// main.go startup() 在 web.New(...) 之后追加：
//   profileSvc := profile.NewRegistry(...)      // 加载 json，失败 fail-closed
//   redfishSvc.SetProfileRegistry(profileSvc)   // 注入厂商 Profile
//   pipelineSvc := pipeline.NewService(db, svc, ipmiSvc, redfishSvc, pipeCfg, auditSink)
//   auditSvc := audit.NewService(db, auditSink)
//   app.SetPipeline(pipelineSvc); app.SetAudit(auditSvc)
//   b.pipeline = pipelineSvc; b.audit = auditSvc   // 挂 defer 清理链
```

- `web_test.go` 不调用 `SetPipeline`/`SetAudit` → `a.pipeline==nil`/`a.audit==nil` → 对应端点走兜底（T-90 类），**零破坏、零 nil panic**。
- `csrfGuard`（`:122` 全局 `r.Use`）对新 POST 自动校验，**无需改动**即覆盖 E-70~E-86。
- Host 守卫不变；数据面（M4 PXE）不经主 Router 的 M5 改动。

### 6.2 `isWritePath` → `isWriteMethod` 重构（R-M5-6 裁定）

`middleware.go` 的 `isWritePath`（`:28-64`）存在**二次用途风险**：① `methodGuard`（`:104-119`）用它判定「写=仅 POST」；② 审计分类曾设想用它推导 op。路径匹配脆弱（新增 `/batch/`、`/audit/` 易漏分支、且 `/assets` 双语义需早退下移）。**裁定**：

```go
// 写 = 非 GET/HEAD/OPTIONS，统一要求 POST（D-05 铁律：写操作全 POST）
func isWriteMethod(m string) bool {
    switch m {
    case http.MethodGet, http.MethodHead, http.MethodOptions:
        return false
    default:
        return true // POST/PUT/DELETE/PATCH 一律视为写，methodGuard 强制 POST
    }
}
// methodGuard 改为：if !isWriteMethod(c.Request.Method) { c.Next(); return }
//                   之后仅允许 POST，其余写方法 → 405（与既有 405 语义一致）
```

- 移除 `isWritePath` 的路径分支依赖；审计 `op` **不再**从路径推导，改由 handler 显式传入 `audit.Emit(Event{Op: ...})`（服务端派生，见 §4.3）。
- **构建期路由覆盖断言单测（设计意图，未实现）**：原文要求遍历 `r.Routes()` 断言所有 POST 均经 `csrfGuard`、无 GET 路由产生状态变更、三子树命中写方法判定。已上线代码未实现该遍历断言，改由 `web_test.go` 的 `TestM5_MethodGuard405` + `TestM5_CSRF_WriteEndpoints` 逐端点实测 405/403/200 覆盖（见 `28 §6`）。

### 6.3 请求 ID 中间件（request_id 服务端派生）

新增轻量中间件在 `structuredLog` 之前生成 `request_id`（`crypto/rand` 16B hex），写入 `gin.Context`；handler Emit 审计时取之填入 `Event.RequestID`。**绝不取客户端头**（防伪造/泄露）。`recovery` 与既有一致。

---

## 7. 【DEC-M5-07】`migrate.go` 泛化裁定（R-M5-1）

> **风险**：`store/migrate.go:20-44` 硬编码仅当 `version==0` 跑 `001_init.up.sql`，无 002 处理、无按序遍历、无 `current>target` 保护。M5 新增 `002_add_audit_logs` 后，既有库（已 `user_version=1`）将无法升级到 2，全新库也无法连续跑 001→002。

### 7.1 具体改法（照 `sql/migrations/README.md §3`）

- **`:13-14` 不变**：`//go:embed migrations/*.sql` + `var migrationFS embed.FS`。
- **`:16` 替换**：由单常量改为构建期收集并按版本升序的清单。
  ```go
  type migrationStep struct { version int; file string }
  var migrations = func() []migrationStep {
      entries, _ := migrationFS.ReadDir("migrations")
      steps := make([]migrationStep, 0, len(entries))
      for _, e := range entries {
          name := e.Name()
          if !strings.HasSuffix(name, ".up.sql") { continue }
          n, err := strconv.Atoi(name[:3]) // NNN_xxx.up.sql 前 3 位 = 目标 user_version
          if err != nil { continue }
          steps = append(steps, migrationStep{version: n, file: "migrations/" + name})
      }
      sort.Slice(steps, func(i, j int) bool { return steps[i].version < steps[j].version })
      return steps
  }()
  ```
- **`:20-44` `Migrate` 改写**：
  ```go
  func Migrate(db *sql.DB) error {
      var version int
      if err := db.QueryRow("PRAGMA user_version;").Scan(&version); err != nil {
          return fmt.Errorf("read user_version: %w", err)
      }
      target := 0
      if len(migrations) > 0 { target = migrations[len(migrations)-1].version } // 当前 = 2
      if version > target {
          // 二进制比库旧 → fail-closed 拒绝启动，禁止自动降级 / 禁止盲目重跑 up
          return fmt.Errorf("binary older than db: targets user_version=%d but db is %d", target, version)
      }
      for v := version; v < target; v++ {
          step := migrations[v] // migrations 按 version 从 1 连续升序，migrations[v].version == v+1
          ddl, err := migrationFS.ReadFile(step.file)
          if err != nil { return fmt.Errorf("embedded migration unavailable: %w", err) }
          if _, err := db.Exec(string(ddl)); err != nil {
              return fmt.Errorf("apply %s: %w", step.file, err)
          }
          if err := db.QueryRow("PRAGMA user_version;").Scan(&version); err != nil {
              return fmt.Errorf("re-read user_version: %w", err)
          }
          if version != step.version {
              return fmt.Errorf("migration %s did not stamp user_version=%d (got %d)", step.file, step.version, version)
          }
      }
      return nil
  }
  ```
- **down 不自动**：回滚仅在人工显式触发（运维脚本/`--down` 调试），禁止启动时自动回滚（README §3）。
- **红线**：002 仅 `CREATE TABLE audit_logs` + 索引 + `PRAGMA user_version=2`，**禁止删/改/重写 `password_enc`**（README §4 红线 1）；迁移 SQL 不得切换 `journal_mode`（红线 4）。

---

## 8. 包结构、文件清单与关键函数签名

### 8.1 新增 / 扩展文件清单

| 文件 | 职责 | 关键函数/类型签名（摘要） |
|---|---|---|
| `internal/profile/profile.go`（新） | Profile 结构（JSON 加载）、Registry、匹配 | `type Profile struct{...}`；`type Registry struct{...}`；`func NewRegistryFromDir(dir string) (*Registry, error)`；`func (r *Registry) Match(vendor, model string) (Profile, bool)`；`func (r *Registry) Default() Profile` |
| `internal/profile/registry_ops.go`（新） | web 层窄接口 + 注入 | `type registryOps interface{ List() ([]ProfileView, error); View(name string) (ProfileView, error); Create(p Profile) error; Update(name string, p Profile) error; Delete(name string) error; Bind(vendor, name string) error; Templates() ([]TemplateEntry, error); OEMPreview(name, action string) (OEMPreview, error) }`；`func (s *redfish.Service) SetProfileRegistry(r *profile.Registry)` |
| `internal/ipmi/oem.go`（新） | 独立能力接口 OEMCommandSetter | `type OEMCommandSetter interface{ SendOEMCommand(action string, cmd profile.OEMCommand) error }`；realClient 实现固定字节序列；fake 不实现→`CodeUnsupported` |
| `internal/pipeline/service.go`（新） | PipelineJob/Item 状态机、RetryPolicy、扇出、取消 | `type PipelineJob struct{ ID string; Action string; Items map[int64]*PipelineItem; Retry RetryPolicy; CreatedAt,UpdatedAt time.Time }`；`type PipelineItem struct{ AssetID int64; Stage pxe.Stage; Attempts int; LastError string }`；`type RetryPolicy struct{ MaxRetries int; Backoff time.Duration; PerItem bool }`；`func NewService(db *sql.DB, svc *asset.Service, ipmi *ipmi.Service, rf *redfish.Service, cfg PipelineConfig, sink *audit.Sink) *Service`；`func (s *Service) CreateJob(spec PipelineSpec) (PipelineView, error)`；`func (s *Service) Observe(itemID int64, ev pxe.BootEvent)`；`func (s *Service) CancelJob(id string) error`；`func (s *Service) Shutdown(ctx)` |
| `internal/pipeline/config.go`（新） | 自包含 env（`OOB_PIPE_*`），不碰 `internal/config` | `type PipelineConfig struct{ MaxConcurrency int; DefaultRetry RetryPolicy; AuditOnTransition bool }`；`func LoadPipelineConfig() PipelineConfig`；`func (c PipelineConfig) Validate() error` |
| `internal/audit/sink.go`（新） | 异步有界 channel sink + 单写 goroutine + 批量 INSERT | `type Sink struct{...}`；`func NewSink(db store.DB) *Sink`；`func (s *Sink) Emit(e Event)`；`func (s *Sink) run(ctx)`；`func (s *Sink) flush(batch []Event)`；`func (s *Sink) Start() / Stop(ctx)` |
| `internal/audit/store.go`（新） | audit_logs 只读查询 + 导出 | `type Store struct{ db store.DB }`；`func (s *Store) Query(f AuditFilter) (AuditPage, error)`；`func (s *Store) Export(f AuditFilter) ([]Event, error)`；`func (s *Store) Event(id int64) (Event, error)`；`func (s *Store) ApplyRetention(p RetentionPolicy) (int, error)`；**显式列白名单投影，绝不选 `*`、绝不碰 `password_enc`** |
| `internal/audit/model.go`（新） | Event / AuditFilter / AuditPage / 脱敏 detail 构造 | `type Event struct{...}`（见 §4.3）；`func MaskedDetail(op string, fields map[string]string) string`（结构化掩码，复用 M1 红线） |
| `internal/audit/errors.go`（新） | T-90~T-106 常量、`AuditError`、`NewErr`/`AsCode` | 同 M2/M3/M4 范式 |
| `internal/audit/viewmodel.go`（新） | PipelineView / AuditPage / AuditEvent / OEMPreview（无任何凭据字段） | |
| `internal/web/{handler_profile.go,handler_pipeline.go,handler_audit.go}`（新） | E-70~E-86 handler，经 `registryOps`/`pipelineOps`/`auditOps` 窄接口 | 复用 M4 `outerHTML` / D-05 / CSRF 范式 |
| `sql/migrations/002_add_audit_logs.up.sql` / `.down.sql`（新，由 #7/data-modeler 落） | 新增 audit_logs（见 §5.2 规格） | |
| `store/migrate.go`（改，见 §7.1） | 泛化迁移 | `:16` 改清单；`:20-44` 改升序循环 + fail-closed |
| `web/router.go`（改） | 新增 `pipelineOps`/`auditOps` + `SetPipeline`/`SetAudit` + 三组路由注册 | 照搬 `:38-61` pxeOps/SetPXE 范式 |
| `web/middleware.go`（改） | `isWritePath`→`isWriteMethod`，移除路径二次用途；新增 requestID 中间件 | `:28-64` 改写；新增 `requestID(c)` |
| `cmd/oob-m1/main.go`（改） | 装配 profile/pipeline/audit + defer 清理链 | `:29-35` bundle 加字段；`:85+` SetProfileRegistry/SetPipeline/SetAudit；defer 顺序 `pipeline→audit→pxe→ipmi→db` |
| `redfish/service.go`（改，最小） | 注入 ProfileRegistry 选择 | `:29` 加 `registry *profile.Registry`；`openConn`/`SetBootPxeOnce` 按 `asset.vendor` 取 Profile |
| `redfish/profile.go`（可选改） | 扩展 `Profile` 补 `SystemID()/ChassisID()` | 消除 `realclient.go:25` 常量（零破坏性，建议项） |
| `sql/database.sql`（改，由 #7 承接） | 快照反映 `user_version=2` + audit_logs | 与 001+002 迁移链一致；`check_ddl_sync.sh` 同步 |

> `*_test.go` 由 #60 QA 承接；构建期路由覆盖断言单测（R-M5-6）置于 `internal/web/router_test.go`。

### 8.2 优雅关闭挂到 `main.go` 清理链（不改主 Web 监听）

现状 `main.go` defer（`:135-142`）为 `pxe.Shutdown → ipmi.CloseAll → db.Close`。M5 调整为：

```go
defer func() {
    if b == nil { return }
    if b.pipeline != nil { b.pipeline.Shutdown(ctx) } // ① 先停编排扇出（幂等）
    if b.audit    != nil { b.audit.Shutdown(ctx) }     // ② 审计 sink 排空末批（幂等）
    if b.pxe      != nil { b.pxe.Shutdown(ctx) }       // ③ M4 数据面三监听
    b.ipmi.CloseAll()                                  // ④ 关 SOL 会话
    _ = b.db.Close()                                   // ⑤ 最后关 DB（审计写依赖 store）
}()
```

`sink.Stop(ctx)` 须**幂等、带超时、排空 channel 末批**（§4.1 drain），保证进程退出前审计轨迹不丢（best-effort 上限内）。对未启用态是 no-op。`net.Listen("tcp", config.Addr)`（`:157`）唯一且不变。

---

## 9. 端点段、错误码段与前端契约（详见 `26_m5_api_contract.md`）

### 9.1 编号分配表（裁定）

| 段 | 范围 | 裁定 | 理由 |
|---|---|---|---|
| 端点 | **19 条实际路由**（`router.go:225-248`） | `E-70~E-86` 编号属 PRD 阶段估算，已废弃 | 以代码为事实真源；实现基线见 `27 §5.1` |
| 错误码 | **T-90~T-100（11 条，`texts.go:98-108`）** | `T-90~T-106` 估算已废弃 | 逐字冻结见 `27 §7` |
| 成功文案 | **OK-M5-01~07（7 条，`texts.go:110-117`）** | `OK-M5-01~N` 估算已废弃 | 逐字冻结见 `27 §8` |
| 复用 M1~M4 | T-11（CSRF/Host/方法）、T-12（资产不存在）、T-22（通用脱敏）、T-82（能力未就绪/厂商不支持） | 沿用 | 已验证 |

**端点分组（与三大支柱对应）**：

> **⚠️ 路径正确、编号为设计意图**：下表说明的是 P0 收口时的 17 条路径（这是本文与代码最接近的一处）；**2026-11-14 起实际为 19 条**，新增 `POST /batch/:id/retry`、`POST /batch/:id/skip` 两条（R-P1-02）本表未列，请以 `27 §5.1` 为唯一实现基线。E-70~E-86 编号属 PRD 阶段估算，已废弃。


| 支柱 | 端点 | 说明 |
|---|---|---|
| 厂商 Profile | E-70 GET `/profile`、E-71 GET `/profile/:name`、E-72 POST `/profile`、E-73 POST `/profile/:name/update`、E-74 POST `/profile/:name/delete`、E-75 POST `/profile/bind`、E-76 GET `/profile/templates`、E-77 POST `/profile/:name/oem/preview` | 仅 username 提示、OEM 命令预览（不执行真实 BMC） |
| 批量编排 | E-78 POST `/batch`、E-79 GET `/batch`、E-80 GET `/batch/:id`、E-81 POST `/batch/:id/cancel`、E-82 GET `/batch/:id/items` | 扇出 + 进度 + 取消；每次阶段跃迁落审计 |
| 审计 | E-83 GET `/audit`、E-84 POST `/audit/export`、E-85 GET `/audit/:id`、E-86 POST `/audit/retention` | 只读查询 + CSV 导出（D-05 200+Toast）+ 单条 + 保留策略 |

### 9.2 D-05 铁律与失败语义

- **Web 管理面（实现基线 19 条路由，见 `27 §5.1`）**：业务/操作失败一律 **200 + 固定文案 Toast**（`HX-Retarget: #toast-stack` + `HX-Reswap: beforeend`）或带错误片段；绝不 4xx。仅 CSRF(403)/Host(400)/方法(405)/系统(500) 用 4xx/5xx。**服务端二次确认 `confirm` 分支已实现**（R-P1-01：`POST /batch`、`/batch/:id/retry`、`/batch/:id/skip` 三处高危动作；`cancel` / `delete` / `retention` 仍仅前端 `hx-confirm`，为显式降级，见 `27 §5.1.1`）。
- **审计查询/导出**：E-83/E-84 为只读 GET/POST，CSRF 双通道覆盖；导出复用 M1 CSV 固定表头 + 显式列白名单（**绝不导出 `password_enc`/任何凭据**）。
- 失败 Toast 零插值、不回显资产名/厂商名/路径/凭据值。

### 9.3 片段统一 `HX-Reswap: outerHTML`（延续 M1 BUG-02 / M3 / M4）

- 结果区片段（`#profile-list`/`#profile-view`/`#batch-list`/`#batch-detail`/`#audit-query`/`#audit-result`）→ `HX-Retarget: <对应 id>` + `HX-Reswap: outerHTML`。
- 二次确认（E-74/E-81/E-86）→ `HX-Retarget: #dialog-slot` + `HX-Reswap: outerHTML`，确认后成功响应附 OOB 清空对话框。
- Toast → `HX-Retarget: #toast-stack` + `HX-Reswap: beforeend`（唯一例外）。
- 批量进度刷新用 htmx 原生 `hx-trigger="every 5s"`（M3 E-38 范式），配合 `outerHTML` 防叠加。

### 9.4 前端真源 / 镜像同步 / 无自有 `setInterval`

- 真源 `project/frontend/{static,templates}`；镜像 `project/backend/internal/web/{static,templates}` 由 `scripts/sync_static.sh` 生成（GENERATED，禁止手改）。M5 新增片段放真源：`profile_list.html`/`profile_view.html`/`profile_form.html`/`batch_list.html`/`batch_detail.html`/`audit_query.html`/`audit_result.html`/`confirm_dialog.html`；`web.NewRenderer()` 自动收集，无需改 `render.go`。
- 禁 CDN 外链、禁内联 `<script>`、禁自有 `setInterval`；4 固定挂载点在 `#main` 之外；片段唯一根 + 稳定 id。

### 9.5 `isWriteMethod` 扩展（守卫落点，关键实现细节）

`middleware.go` 改为 `isWriteMethod(method)`（§6.2）后，`/batch/`、`/audit/`、`/profile/` 子树的写方法（POST）统一由 `methodGuard` 强制 POST、由 `csrfGuard`（全局 `r.Use`）校验双通道 token；GET 列表/详情页放行。无需为每个子树单独加 `isWritePath` 分支，彻底消除 M4 `isWritePath` 的早退下移脆弱性。`hostGuard` 不变。

---

## 10. 验证命令清单与门禁

> 沿用 M1~M4 冻结基线：构建唯一入口 `scripts/build.sh`（门禁链），开发/调试/安全/数据库任务必须输出验证命令；**本沙箱无法实跑的命令明确标注「未实际验证」**。

```bash
# ① 前端真源→镜像同步 + 合规脚本
bash scripts/sync_static.sh
bash scripts/check_ddl_sync.sh        # 须更新：对 001+002 迁移链（或 user_version=2 快照）逐字 diff
bash scripts/check_no_cdn.sh
bash scripts/check_licenses.sh        # 依赖固定 + 许可证白名单（零新增依赖证据）

# ② Go 依赖指纹 + 静态检查 + 全量单测
cd backend
go mod verify
go vet ./...
go test ./... -count=1

# ③ 单文件静态构建 + 依赖清单核验
CGO_ENABLED=0 GOTOOLCHAIN=local go build -o oob-m1.exe ./cmd/oob-m1
go version -m oob-m1.exe              # 断言：仅 4 直接依赖；无 yaml 解析库

# ④ 运行时 -check（fail-closed 自检，含迁移泛化）
OOB_MASTER_KEY=<Base64(32B 随机值)> ./oob-m1.exe -check
#   断言：user_version 0→1→2 连续升级；current>target 拒绝启动

# ⑤ 迁移泛化验证（既有库 user_version=1 升级到 2；全新库 0→2）
python scripts/runtime_selftest.py    # 扩展 M5 断言

# ⑥ 单测（本阶段执行）
go test ./internal/profile/... ./internal/pipeline/... ./internal/audit/... -count=1 -v
go test ./internal/store/... -run TestMigrate -count=1 -v   # R-M5-1：升序 + fail-closed
go test ./internal/web/... -run 'TestBatch|TestAudit|TestProfile|TestRouteCoverage' -count=1 -v  # 含 R-M5-6 构建期路由断言

# ⑦ 静态合规扫描（零凭据解密 / 零新增依赖 / 单连接不变 / append-only）
grep -RInE 'Decrypt|CredentialOf|password_enc' backend/internal/profile backend/internal/pipeline backend/internal/audit  # 期望：0 命中（M5 零凭据解密）
grep -RInE 'SetMaxOpenConns|journal_mode' backend/internal/store/db.go backend/internal/audit  # 期望：db.go 仅原 1 处；audit 0 命中
grep -RIn 'go:embed' backend/internal/profile                                # 期望：0（JSON 走 os.ReadFile，非 embed）
git status --porcelain backend/go.mod backend/go.sum                         # 期望：空（零变更）

# ⑧ 唯一构建入口（全链，最终放行依据）
bash scripts/build.sh
```

### 10.1 门禁产物（严格模式）

- `scripts/build.sh` 全绿 + `go version -m` 依赖指纹 + `check_licenses.sh` 许可证白名单 + `grep` 零凭据解密调用点证据 + `check_ddl_sync.sh` 对 001+002 一致证据 + R-M5-1~7 逐项勾选表 + security-engineer §13 复核签字。

---

## 11. 异常处理 / 日志监控 / 缓存 / 第三方（横切）

| 横切 | 裁定 |
|---|---|
| 异常 | Web 面：`AuditError{Code}`/`PipelineError`/`ProfileError` → `AsCode` → `web/texts.go` 固定文案 Toast（200，D-05）；系统级 → 500 + 脱敏页 + `HX-Trigger` `showToast(T-22)`（复用 `recovery`）。审计 sink 满→`dropped++`（T-90 口径，best-effort） |
| 日志 | Web 面沿用 `structuredLog`（仅 method/path/status/result/duration_ms，不含 query）；审计落 `audit_logs`（结构化 actor 模型，§5）；操作日志不再仅瞬时 slog——关键操作经 sink 持久化。`detail_masked` 复用 M1 红线，绝不写凭据/密钥/请求体 |
| 监控 | 无独立监控系统；审计查询经 E-83 可见；批量进度经 E-80 可见；sink `dropped` 计数经运维日志可观测（M5 若上外部监控另议） |
| 缓存 | Web 面所有响应 `Cache-Control: no-store`（M1 冻结）；审计/Profile 查询不缓存敏感态；`audit_logs` 查询按需分页 |
| 第三方 | **零新增第三方服务/库**；厂商 Profile 由用户自备 JSON 文件（工具只做 JSON 解析 + 字段校验 + 匹配），不下载、不 embed 厂商私有定义；联动 M2/M3 走既有 `ipmi.Service`/`redfish.Service`（其 BMC 出向是既有能力，M5 不新增出向面） |

---

## 12. 安全控制点清单（供 #44 复核）

1. **DEC-M5-01 actor 模型**：结构化、服务端派生、M5 恒 `unauthenticated-local`；未来登录阶段（未排期，不属 M6）零 schema 迁移；绝不取客户端 actor。
2. **DEC-M5-02 单表范围**：仅 `audit_logs`；不建 `pipeline_jobs`；批量态进程内 + 审计落盘重建。
3. **DEC-M5-04 审计并发**：有界 channel sink + 单写 goroutine + 批量 INSERT；**不改 `journal_mode`/`SetMaxOpenConns`**；append-only、无 UPDATE/DELETE 路由。
4. **DEC-M5-07 migrate 泛化**：升序遍历 + 版本戳断言 + `current>target` fail-closed；002 不碰 `password_enc`。
5. **DEC-M5-08 厂商账号**：仅 `default_username` 提示、零解密；OEM 命令固定字节白名单、禁任意命令。
6. **脱敏红线**：`detail_masked` 结构化掩码，复用 M1 清单（含「解密后凭据值」「raw multipart」）；`bmc_ip` 可作非密标识，绝不记凭据值；Toast/日志/CSV 导出零插值、不回显用户输入。
7. **DEC-M5-06 守卫重构（设计意图，未实现）**：原裁定 `isWriteMethod` 消除路径二次用途 + 构建期路由覆盖断言单测；实现保留 `isWritePath` + `m5WritePath(p)` 精确判定，覆盖由 `web_test.go` 逐端点实测承担。
8. **无认证边界**：M5 仍无登录/RBAC；审计「操作人」统一 `unauthenticated-local`；须在交付文档显著提示「仅限本机可信环境」。
9. **批量放大面**：并发度上限（`MaxConcurrency`）+ 有限重试 + 逐资产隔离；避免对多 BMC 瞬时风暴。
10. **零新增依赖**：`go.mod` 4 依赖不变；Profile 用 stdlib `encoding/json`，无 YAML 解析库。

---

## 13. 最高风险识别与建议（提请主理人 / security-engineer）

> **最高风险 = R-M5-1 migrate 泛化破坏升级链 + R-M5-2 单连接审计争用 + R-M5-7 厂商账号/批量放大**。M5 首次在 M1~M4 已上线库上引入**第二项迁移（002）**并泛化 `migrate.go`，稍有不慎会破坏既有库升级或 fail-closed 失效；同时审计写与既有单连接 DB 争用、厂商默认账号与批量扇出扩大暴露面。

| 优先级 | 风险 | 建议（强制） |
|---|---|---|
| **P0** | migrate 泛化破坏升级链（R-M5-1） | 照 README §3 升序遍历 + 版本戳断言 + `current>target` fail-closed；002 仅新增表、不碰 `password_enc`；`check_ddl_sync.sh` 对 001+002 一致；既有库 1→2 升级实测 |
| **P0** | 单连接审计写争用（R-M5-2） | 有界 channel + 单写 goroutine + 批量 INSERT；**禁改 WAL/MaxOpenConns**；sink 满 best-effort drop；优雅停链排空 |
| **P1** | 厂商默认账号暴露（R-M5-7） | 仅 username 提示、零解密；OEM 命令固定字节白名单；匹配失败回退 defaultProfile |
| **P1** | 批量放大面 | 并发度上限 + 有限重试 + 逐资产隔离；复用既有 `openConn` 凭据内部化 |
| **P1** | 守卫二次用途（R-M5-6） | **未实现**：`isWriteMethod` + 构建期路由覆盖断言单测未落地；现为 `m5WritePath` 精确判定 + `web_test.go` 逐端点 405/403/200 实测，CSRF 全覆盖 |
| **P2** | 审计脱敏越界 | `detail_masked` 结构化掩码 + M1 红线单测；CSV 导出列白名单 |
| **遗留** | 防篡改链（prev_hash/hash）、180 天滚动归档实现细节、未来登录阶段零迁移接线（未排期，不属 M6） | 如实登记；M5 表结构预留列，M6 仅填值不迁表 |

> **严格模式提示**：本文命中 HARD_GATES 多项（审计/操作日志表、厂商默认账号、批量放大、migrate 变更、脱敏、无登录边界）。**提请主理人让 security-engineer 按 §12 清单强制复核，并对 A-M5-01（结构化 actor 模型）作最终确认**；涉及数据库变更、厂商账号、批量编排的设计必须人工复核后方可放行。

---

## 14. 待确认项（架构已给默认裁决，不阻塞开发）

> 本节**遗留项为空**：M5 全部设计决策已在 DEC-M5-01~09 与 R-M5-1~7 收口表中给出默认裁决，无待主理人裁决的开放问题（A-M5-01 已闭环）。

| 编号 | 问题 | 架构裁决（默认可执行，主理人可推翻需走变更单） |
|---|---|---|
| A-M5-01 | 审计「操作人」模型 | **已闭环**：结构化 actor 模型（`04_m1_data_model.md §8` 锁定列集为权威），否决 PRD §5.3 自由文本草稿；M5 不引入登录/RBAC；`actor_type` 恒 `unauthenticated-local`；未来登录阶段（未排期，不属 M6）零 schema 迁移 |
| A-M5-13 | 流水线持久化范围 | 运行态进程内 + 阶段跃迁落 `audit_logs`；**不另建 `pipeline_jobs` 表**（与 §8 单表范围一致）；重启据审计重建终态视图 |
| A-M5-03 | Profile 文件格式 | **stdlib `encoding/json`**（零新增依赖）；YAML 需变更单引入解析库，不推荐 |
| A-M5-04 | 审计保留周期 | 默认 180 天滚动归档（E-86 触发）；参数经 `Validate`（T-105） |
| A-M5-05 | 防篡改链（prev_hash/hash） | 表结构预留列；M5 默认**不开启**链计算（写开销），仅填 NULL；开启为后续可选配置 |
| A-M5-06 | 批量并发度 | `MaxConcurrency` 默认 8（自包含 `OOB_PIPE_*` env），有限重试 backoff 默认 30s×2 |

---

## 15. 下游承接

| 角色 | 依据 | 交付 |
|---|---|---|
| #57 后端（backend-engineer） | §2~§8、`26_m5_api_contract.md` | `internal/profile` / `internal/pipeline` / `internal/audit` 全部 `.go`、`redfish.Service` 最小 ProfileRegistry 注入、`ipmi` OEMCommandSetter、`store/migrate.go` 泛化、`middleware.go isWriteMethod`、`main.go` bundle/defer 装配、`texts.go` T-90~T-106/OK-M5-* |
| #58 前端（frontend-engineer） | §9.3/§9.4、PRD §UI | `frontend/templates/profile_*.html`/`batch_*.html`/`audit_*.html` 真源片段、`hx-trigger="every 5s"` 轮询、二次确认弹窗、禁自有 `setInterval` |
| #59 Web 装配（team-lead） | §6、`26_m5_api_contract.md` §5 | E-70~E-86 handler、`pipelineOps`/`auditOps`/`registryOps` + `SetPipeline`/`SetAudit` 可选装配、`outerHTML`、构建期路由覆盖断言单测 |
| #60 测试（qa-engineer） | §10、PRD AC/TC | 迁移泛化单测、sink 并发单测、Profile 匹配单测、批量重试/隔离单测、路由覆盖断言、脱敏单测 |
| #44 安全（security-engineer） | §12/§13 | 复核清单签字、静态扫描证据（零解密/零依赖/单连接不变/append-only）、A-M5-01 确认 |
| #7 / data-modeler | §5.2、§7.1、§8 | 落 `002_add_audit_logs.up.sql`/`.down.sql`、更新 `sql/database.sql` 快照至 `user_version=2`、`check_ddl_sync.sh` 同步 |

> **本文件只产出架构决策与契约，未修改任何代码；所有验证命令本阶段未实际执行，标注「未实际验证」，由 #57/#58/#59/#60/#44/#7 执行并回填结果。**
> **PRD `docs/24_m5_prd.md` 撰写时处于敏感内容审批中，本文按主理人确认摘要整合（E-70~/T-90~/19 F-M5/86 BR-M5/19 TC-M5/86 R-M5/N-04/05/08/09/10），精确逐端点 ID 以 PRD §7.1/§7.2 为准；若主理人审批通过后需逐条对齐，以 PRD 原文覆盖本摘要。**
