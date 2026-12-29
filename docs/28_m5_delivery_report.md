# M5 交付总报告 · 统一带外服务器管理工具 V1.0（厂商适配 + 批量编排 + 审计）

> 状态：**可交付（全绿）**。`go build ./...` / `go vet ./...` / `go test ./... -count=1` 连续 3 轮全绿；新增 9 个 M5 契约测试全 PASS；运行期端到端自测对真实单文件二进制 **83/83 PASS**；DDL 同步 / 无外链 / 许可证门禁全通过。
> 配套文档：需求 `24_m5_prd.md`、架构 `25_m5_architecture.md`、数据模型 `26_m5_data_model.md`、接口契约 `27_m5_api_contract.md`；上游 `04_source_plan.md §7.5`（M5 覆盖 N-04/05/08/09/10）。
> 裁定口径：**已上线代码为事实真源，设计文档为设计意图，冲突处以代码为准**（详见 §6）。

## 1. M5 范围与关键裁定

| 裁定 | 内容 |
|---|---|
| DEC-M5-01 | 结构化 actor 模型：`actor_type` 枚举 + 服务端派生 `actor_id`；M5 恒 `unauthenticated-local` / `local-single-tenant`，绝不从请求体取 actor |
| DEC-M5-02 | **仅新增 `audit_logs` 单表**（`002_add_audit_logs`，`user_version` 1→2）；批量编排任务态**进程内**，重启据审计重建 `interrupted` 只读终态；不建流水线表 |
| DEC-M5-03 | 厂商 Profile = stdlib `encoding/json` 文件 `<data>/profiles/vendorprofiles.json`，目录 `0700` / 文件 `0600`；OEM 命令固定字节白名单 `^[A-Za-z0-9_-]{1,64}$`；**T-95 双重拦截**凭据字段与密文 `OOBAGE` 前缀 |
| DEC-M5-04 | 审计异步有界 channel sink（cap 1024 + best-effort drop 计数）+ 单写 goroutine + 批量 INSERT（50 行 / 200ms）；防篡改哈希链 `SHA256(prev_hash ‖ 规范化字段)`；**append-only，无 UPDATE/DELETE 路由**；复用 M1 DSN（单连接、DELETE journal），不切 WAL |
| 零依赖 / 零凭据 | `audit` / `profile` / `pipeline` 三包**绝不 import `internal/cred`**、绝不调用 `Decrypt`/`CredentialOf`；`go.mod` 零变更；go1.22.5 / `CGO_ENABLED=0` |

审计 `op` 复用 `26 §4.5` 与 `04 §8` 已扩展的 5 个 `pipeline_*` 值（create/update/retry/skip/cancel）；**完成态用 `pipeline_update + result=ok` 表达，不新增 `pipeline_complete`**，零 schema 变更。

## 2. 中断与续做过程

本会话在 Wave 1（后端基础层）已交付、Wave 2/3（pipeline 状态机 + web 装配 + 模板/nav）已落代码但未验证的基础上续做。

| 阶段 | 续做内容 |
|---|---|
| Wave 2/3 验证（主理人） | 修复上一会话发现的「9 个 M5 模板误用 `{{define "x.html"}}` 包裹 → `ParseFS` 同名重复定义」问题；重跑 `go test ./internal/web/...` 恢复绿 |
| Wave 4 QA 门禁（主理人） | `web_test.go` 装配 M5 测试替身并新增 **9 个 E-70~E-86 契约测试**；`runtime_selftest.py` 扩展离线 schema + 端点门禁；真实服务端到端 83/83 PASS |
| Wave 4 安全复核（主理人） | 核对 DDL 真源、零凭据泄漏、零链字段外泄、方法/CSRF 守卫、T-95 白名单；修复 7 项缺陷（见 §5） |
| 交付报告（主理人） | 本文件 |

> **专家团调度说明**：本次两次派工（qa-engineer / security-engineer）均因平台频率限制（HTTP 429，配额 2026-11-14 08:21 重置）在成员创建后执行失败，**未产生任何成员执行结果**；故 QA/安全/交付由团队 lead 在 Agent 模式直接接管落地，未编造成员产出。此前 Wave 2 的 `internal/pipeline` 由 be-pipeline 成员完成（9/9 单测 PASS）。

## 3. 交付物清单

### 3.1 后端（Wave 1 + Wave 2）
| 文件 | 职责 |
|---|---|
| `internal/audit/audit.go` | Sink 异步写入 / 哈希链 / `Query` `Export` `Event` `Stats` `Count` `ApplyRetention`（append-only，仅 COUNT 可归档数） |
| `internal/profile/profile.go` | JSON 注册表：`ValidateRaw`+`Validate` T-95 双重拦截、`Update` 原子写、`Delete`/`Bind`/`Resolve`/`BindingsView`/`OEMCommandAllowed` |
| `internal/store/migrate.go` | 迁移泛化（按版本号升序读 `NNN_*.up.sql`，`targetVersion=2`，`current>target` fail-closed） |
| `sql/migrations/002_add_audit_logs.{up,down}.sql` | 14 列 `audit_logs` 表 + 3 个只读查询索引 + 3 个 CHECK 约束（含 `ck_audit_op` 13 值枚举） |
| `internal/pipeline/{config,service}.go` | 进程内 fan-out 状态机：有界并发、逐项重试、取消、`RebuildFromAudit`、优雅 `Close`；`SetRunner` 可注入 |
| `internal/web/router.go` / `middleware.go` | 组 I/J/K 共 17 条路由；`m5WriteExactPaths` + `m5WritePath` 精确判定纯写端点；`New` 五参冻结，M5 经 3 个独立 setter 装配 |
| `internal/web/handler_{profile,pipeline,audit}.go` | 白名单表单读取、T-90~T-100 归一、CSV 导出（BOM + attachment）、保留策略范围校验 |
| `internal/web/{viewmodel,texts}.go` | M5 ViewModel（均不含 password/密文/链字段）、T-90~T-100 与 OK-M5-01~06 固定文案 |
| `cmd/oob-m1/main.go` | ⑦ 构造 pipeline + `SetPipeline`；defer 与 CheckOnly 分支均在 `pxe.Shutdown` 后插 `pipe.Close()` |

### 3.2 前端与测试（Wave 3 + Wave 4）
- `frontend/templates/`：9 个 M5 模板（`batch_{list,detail,items}.html`、`profile_{list,form,view,oem_preview}.html`、`audit_{logs,result}.html`）+ `nav.html` / `appshell.html` 三个入口。真源 → `backend/internal/web/templates/` 镜像由 `sync_static.sh` 单向同步（DEC-01）。
- `internal/web/web_test.go`：新增 `TestM5_*` 9 例（方法守卫 405、CSRF 双通道、审计零链字段/零凭据、HX retarget、T-95 拦截、批量动作白名单与全生命周期、保留策略范围、服务未装配 fail-closed、模板唯一根）。
- `scripts/runtime_selftest.py`：新增离线 schema 门禁（user_version/列数/索引/CHECK）、审计端点与导出 12 列白名单、批量/Profile/保留策略端点门禁、审计旁路落库与脱敏复核。

## 4. 门禁与验证结果

| 门禁 | 结果 |
|---|---|
| `go build ./...` / `go vet ./...` | **OK / 0 问题** |
| `go test ./... -count=1` | **13 包全 ok，连续 3 轮 PASS** |
| `go test ./internal/pipeline/... -count=10` | **PASS**（竞态修复后的高并发重复验证） |
| `go test ./internal/web/... -run '^TestM5' -v -count=1` | **9/9 PASS** |
| `python -m py_compile scripts/runtime_selftest.py` | **OK** |
| `runtime_selftest.py`（真实二进制 + `127.0.0.1:8080`） | **SUMMARY: 83/83 PASS**，其中 M5 门禁 20 项全 PASS、审计旁路落库 `rows=2` |
| `scripts/check_ddl_sync.sh` | **OK**：全部迁移副本与真源逐字一致 |
| `scripts/check_no_cdn.sh` | **OK**：115 个 html/js/css 无资源外链、script 标签体为空且 src 指向 `/static/` |
| `scripts/check_licenses.sh` | **PASS**：0BSD 原文 / htmx 1.9.12 sha256 / THIRD_PARTY_NOTICES / 4 固定依赖 / 无 CGO sqlite |
| `go test -race` | **未执行**：本沙箱无 gcc（`CGO_ENABLED=1` 报 `cgo: C compiler "gcc" not found`）。已用 `pipeline -count=10` + 全量 ×3 替代；建议 CI 补 C 工具链后补跑 |

## 5. 本次修复的缺陷（7 项）

1. **模板重复定义**（上会话遗留，本会话验证）：9 个 M5 模板误加 `{{define "x.html"}}` 包裹，与「文件即模板名」机制冲突导致整个 web 包 `ParseFS` 失败。去包裹后恢复绿。
2. **`internal/store/db_test.go` 陈旧断言**：`user_version 应为 1` 与 M5 002 迁移冲突 → 改为断言 `targetVersion`（=2）。
3. **审计模板注释回显内部字段名**：`audit_logs.html` / `audit_result.html` 注释含 `prev_hash/hash` 字面，进入对外 HTML → 改为「防篡改链字段 / 不回显任何内部字段名」，使零链字段门禁可断言且符合 27 §5 脱敏口径。
4. **DEC-01 真源/镜像偏差（重要）**：Wave 3 的 9 个 M5 模板与 `nav.html`/`appshell.html` 入口**只写进 embed 镜像**，真源 `frontend/templates/` 无对应文件；且 `001_init.down.sql` 嵌入副本缺失导致全量 `check_ddl_sync.sh` FAIL。→ 11 个模板回写真源，执行 `sync_static.sh`（补齐 4 个 DDL 副本 + 镜像逐字节一致 + manifest），`check_ddl_sync.sh` 转 OK。
5. **`runtime_selftest.py` 初版 4 个误报**：`file:%s?mode=ro` URI 在 Windows 盘符/反斜杠下不可用 → 改普通路径 + `PRAGMA query_only=ON`；断言 `audit_logs 零索引` 与 DDL 事实（3 个 `idx_audit_*`）矛盾 → 改为 3 个只读索引且零凭据索引；成功文案写在 `HX-Trigger` 响应头而非 body → 改为断言 `#batch-list`/`#profile-list` 根 + Toast 头；合法批量动作 `power-off` 会真实派发 BMC → 改用无网络 `probe`；保留策略文案改用前缀匹配避免全角标点字节差异。
6. **`internal/pipeline/service.go` 并发竞态（重要，生产代码）**：`runJob`/`runItem` 调用了名字带 `Locked` 的 `setJobStatusLocked`/`setItemStageLocked` 却**未持 `s.mu`**（与 `CancelJob`/`ListJobs`/`JobDetail` 并发读写同一 `j.Status`/`j.Items`）；且 `runJob` 无条件把状态置 `running`，会覆盖「CreateJob 后立刻 CancelJob」已写入的 `canceled`，使 `finishJob` 误判 `completed` 并错发 ok final 审计。表现即 `TestCancelJob` 偶发 `want canceled, got "completed"`。→ 全部改用加锁版 `setItemStage`；`runJob` 持锁且仅 `queued` 时置 `running`；`finishJob` 以 `j.cancel` 取消信号为权威归并 `canceled`，绝不误发 ok final。
7. **flaky 根因消除**：修复 6 后 `pipeline -count=10`、全量 ×3 均稳定 PASS。

## 6. 代码与设计文档的偏离（以代码为准）

设计文档（25/26/27）在 PRD 审批窗口内按摘要估算成文，与实际落地存在系统性差异。**裁定：以已上线代码为事实真源**（M1~M4 冻结契约不破坏优先）；文档保留为设计意图，若需严格对齐须走变更单并回归全量契约测试。

| 维度 | 文档口径 | 代码事实（真源） |
|---|---|---|
| 端点路径 | 27 §5：`/batch/pipelines`、`/batch/pipelines/:id/{run,retry,skip,status,cancel}`、`/batch/nodes`、`/profiles`、`/profiles/:name/{validate,edit}`、`/audit/logs`、`/audit/stats` | 收窄为 `/profile`（单数）、`/batch`、`/audit` 三子树 **19 条**（P0 时 17 条，P1 增补 2 条）：Profile 列表/表单/视图 + 创建/更新/删除/绑定/OEM 预览；批量列表/详情/明细 + 创建/取消；审计页/单条 + 导出/保留策略。**新增**文档未定义的 `/audit/retention`；**2026-11-14 补** `/batch/:id/retry`、`/batch/:id/skip`（R-P1-02）；**仍未实现** `/batch/pipelines*`、`/batch/nodes`、`/profiles/:name/{validate,edit}`、`/audit/{logs,stats}` 等独立端点 |
| HTTP 方法 | 27 §5：E-70 唯一 GET，其余 E-71~E-85 **全部 POST**（含列表/详情/统计） | 列表/详情/明细/筛选均为 **GET**（REST 语义 + htmx `hx-get` 轮询），仅创建/更新/删除/绑定/预览/取消/导出/保留策略为 POST。`isWritePath` 保留路径精确判定，未做 `isWriteMethod` 重构，以避免破坏 M1~M4 既有守卫链 |
| 二次确认 | 27 §4：E-71/72/73/74/81/83/85 服务端 `confirm!=1` 返回 `#dialog-slot` 确认片段 | **2026-11-14 已补服务端 `confirm=1` 双闸**（R-P1-01）：`POST /batch` 的高危动作（`power-off` / `pxe-once`）与新增的 `/batch/:id/retry`、`/batch/:id/skip`；其余（cancel / delete / retention / OEM 预览）仍仅前端 `hx-confirm`，属**显式降级**（`27 §5.1.1`） |
| 错误码 / 成功文案 | 27 §9 锁定 T-90~T-99（10 条）；25 §9.1 估算 T-90~T-106（已被 27 覆盖） | `texts.go` 实为 **T-90~T-100（11 条）+ OK-M5-01~07（7 条）**（`OK-M5-07` 于 2026-11-14 随 R-P1-02 新增）；多出 T-100（Profile 不存在），且编号↔语义映射按实际端点重排 |
| Profile 结构 | 26 §4.2：嵌套 `vendor` / `model_regex` / `redfish.{system_id,chassis_id,path_overrides,boot_override}` / `ipmi.oem_commands.{action:{data_b64}}` / `default_username` | `profile.Profile` 扁平化：`Name` `Vendor` `DefaultUsername` `RedfishBasePath` `OEMCommands []string` `Notes`；`Document` 增 `Bindings map[string]string`（厂商→Profile 映射）。无 model_regex / 嵌套 redfish / ipmi / data_b64 |
| 审计表索引 | 26 文字口径易读作「零索引」 | `002_add_audit_logs.up.sql` 实际建 **3 个只读查询索引**（`idx_audit_occurred/op/target`）；append-only 指无 UPDATE/DELETE 路由，不等于无索引。零索引门禁仅针对 `password_enc` |
| setter 接口 | 27 §2：`pipelineOps`/`auditOps`/`registryOps` 窄接口 | `SetPipeline`/`SetAudit`/`SetProfileRegistry` 直接接具体类型；可测试性由 `pipeline.SetRunner(fakeRunner)` 提供 |
| 审计完成态 | — | 复用 `pipeline_update + result=ok` 作 ok final，**不新增 `pipeline_complete`**；落在 26 §4.5 / 04 §8 已扩展的 5 个 op 约束内，零 schema 变更 |
| 构建期路由覆盖断言 | 27 §2.1 要求遍历 `r.Routes()` 的覆盖单测 | 未实现；改由 `TestM5_MethodGuard405` + `TestM5_CSRF_WriteEndpoints` 逐端点实测 405/403/200 覆盖 |

## 7. 遗留与后续建议

- **竞态检测（P0-2 已提供可执行入口，真实执行仍待 CI）**：本沙箱无 gcc，`-race` 至今**未真实执行**。`scripts/build.sh` 步骤 10 / `scripts/build.ps1` 步骤 10 已固化为条件门禁：检测到 gcc 时局部 `CGO_ENABLED=1 go test -race ./internal/pipeline/... ./internal/web/... ./internal/audit/... -count=1`；缺 gcc 打印 WARN；`OOB_REQUIRE_RACE=1` 严格 CI 下缺 gcc 立即 fail。CI 必须提供 C 工具链并设该变量补跑，未补跑前不得宣称竞态已验证。替代证据：`internal/pipeline -count=10` 与全量 `go test ./... -count=1` 连续 3 轮全绿。详见 §9.2。
- **批量任务态为进程内**：重启后仅据 `audit_logs` 重建 `interrupted` 只读视图（DEC-M5-02），不恢复执行；如需持久任务队列属后续里程碑。
- **审计 append-only**：`ApplyRetention(days)` 仅返回可归档行数（30–1825 天），**绝不删行**；真实归档/清理需独立运维流程与变更单。
- **文档对齐（P0-1 已收口）**：§6 偏离已按「代码为事实真源」回填进 25/26/27 三份文档，不再作为开放偏离；若要把实现反向收敛到 PRD 契约卡，仍须走需求变更单并回归 M1~M4 全量契约测试。详见 §9.1。
- **平台限制**：M5 Wave 4 阶段专家团派工曾受 429 频率限制，QA/安全/交付由团队 lead 直接完成；**P0 阶段派工信道已恢复**（arch-p0 / dm-p0 / ops-p0 三路成功启动），其中 26 数据模型与构建门禁由成员交付，25/27 契约回填因成员长时间零落盘由 team-lead 接管完成。

## 8. 结论

M5（厂商适配 + 批量编排 + 审计）已按「零新增依赖、零凭据解密、零 schema 外扩、M1~M4 契约不回归」完成落地：后端 3 个新包 + 002 单表迁移 + 17 条路由 + 9 个前端模板全部就位；构建、静态检查、单元测试、契约测试、真实二进制运行期自测与全部合规门禁均为绿。**结论：可交付**。

> Go 门禁执行口径：`go1.22.5` / `GOTOOLCHAIN=local` / `CGO_ENABLED=0` / `GOPROXY=https://goproxy.cn,direct` / `GOSUMDB=off` / `GOFLAGS=-mod=mod`，与 `scripts/build.sh` 等价。冻结 CI 可直接 `bash project/scripts/build.sh`。

---

## 9. P0 收口（2026-11-13 交付后）

> 交付后经资深评审判定「M1~M5 路线图已闭环，问题不在继续加功能，而在交付包收口」，用户选择 **先做 P0 收口**：文档/契约回填 + 竞态检测入口 + 门禁固化，暂不直接发版、不先做 P1/P2。

### 9.1 P0-1 契约 / 文档回填（代码为事实真源）

| 文档 | 回填内容 | 交付方 |
|---|---|---|
| `docs/25_m5_architecture.md` | 文首加「已上线代码为事实真源」全局声明；`E-70~E-86` / `T-90~T-106` / `OK-M5-01~N` 估算全部标为已废弃，改锁 17 条路由 / 11 条错误码 / 6 条成功文案；§9.1 编号分配表三行重写；DEC-M5-03 / 05 / 06 逐条标注实现口径与「未实现」项（`Registry.Match`、`SetProfileRegistry` 注入、`isWriteMethod` 重构、构建期路由覆盖断言、窄接口、`defaultProfile` 回退）；§9.1 端点分组表加「路径正确、编号为设计意图」声明；§9.2 / §10 / §13 相关行同步（共 13 处） | team-lead（接管） |
| `docs/26_m5_data_model.md` | §4.2 厂商 Profile JSON 整块重写为 `Document{Profiles,Bindings}` + 扁平 6 字段；删除 `version` / `model_regex` / 嵌套 `redfish`·`ipmi` / `data_b64`·`netfn`·`cmd`；补 `0700`/`0600` 原子写、T-95 双拦截、`Load()` 文件缺失回退空集合、T-100、`bindings` 只读映射、执行链未消费 Profile；索引口径澄清为 14 列 + 3 个 `idx_audit_*` + 3 个 CHECK，零索引门禁仅针对 `password_enc`；全文 19 处旧术语标注 + 3 处派工措辞清理 | dm-p0 + team-lead |
| `docs/27_m5_api_contract.md` | 文首加全局回填声明；§5.1 整表替换为 `router.go:225-245` 的 **17 条实际路由**（含 handler / 片段根 / 守卫），删除已失效的「路径冲突解歧」裁定；§5.2 逐端点契约卡保留为历史资料并加「不得据此开发或验收」醒目声明；§0.1 / §7 / §8 按 `texts.go:97-116` 重锁 **T-90~T-100（11 条）** 与 **OK-M5-01~06（6 条）**；另修 §1~§3 四处残留旧口径（共 10 处） | team-lead（接管） |

**验证**：27 §5.1 实测 17 行路由、§7 实测 11 条错误码、§8 实测 6 条成功文案；26 §4.2 JSON 示例经 Go 1.22.5 `DisallowUnknownFields()` 实跑反序列化通过（`profiles=2 bindings=2 unknown_fields=none oem_whitelist=ok`）；arch-p0 的独立只读调研结论（17 条路由 / 11 条错误码 / 6 条成功文案 / 25 的 7 处偏离）与回填口径逐项一致，构成 fresh-eyes 交叉验证。三份文档均保留「代码为事实真源、冲突处以代码为准」裁定。

### 9.2 P0-2 竞态检测可执行入口

`scripts/build.sh` / `scripts/build.ps1` 步骤 10 固化条件门禁：有 gcc → 局部 `CGO_ENABLED=1 go test -race ./internal/pipeline/... ./internal/web/... ./internal/audit/... -count=1`（Bash 用命令前缀、Windows 侧用 `try/finally` 保存恢复 CGO 环境变量并追加恢复后断言，**均不污染后续 `CGO_ENABLED=0` 单文件构建**）；缺 gcc → WARN；`OOB_REQUIRE_RACE=1` → 立即 fail。三分支均已实跑验证。**真实竞态检测仍未执行**（沙箱无 gcc），必须由提供 C 工具链的 CI 补跑。

### 9.3 P0-3 构建门禁固化

- `scripts/build.sh` 由 10 步扩为 **12 步**（142 行）：新增步骤 6 `py_compile runtime_selftest.py`、步骤 10 `-race` 条件门禁；python 探测补 `OOB_PY` 优先 + 每候选 `sys.exit(0)` 可用性验证（规避 WindowsApps App Execution Alias 存根）。
- `scripts/build.ps1` 同步 **12 步**（246 行，Windows PowerShell 5.1 解析器 **0 错误**、BOM `EF BB BF` 保留）；步骤 9 加 `-count=1`，消除 Windows CI 的 `(cached)` 掩盖风险；步骤 6 采用候选可用性验证 + `$LASTEXITCODE` 判定。
- 新建 `scripts/runtime_gate.sh`（P0 收口时为 234 行 / 6 步；**P1 追加审计链校验后为 302 行 / 7 步**，见 §9.9）：唯一临时目录 + 32B Base64 主密钥 + `cygpath -w` 换算 + 固定 env 构建临时二进制 + 受管理后台启动 + `/health` 轮询 + 92 项运行期自测 + `trap` 必停服务；无 `rm -rf` / 通配符删除 / `nohup` / `disown` / `setsid`。
- 两个构建脚本顶部均补 **CI 串联命令**。**2026-11-14 更正**：单一入口已收敛为 `bash project/scripts/ci.sh`（内部依次调用 `build.sh` → `runtime_gate.sh`，任一步失败即停，统一退出码见 §9.10），不再要求手工串 `OOB_REQUIRE_RACE=1 bash scripts/build.sh && bash scripts/runtime_gate.sh`。采用「静态门禁 / 运行期门禁」分层，不合并、不新建第三入口。

### 9.4 门禁实跑结果

> 三项加固（Windows 侧加 `-count=1`、Bash 侧 python 可用性验证、CI 串联注释）由 team-lead 落盘，**已由 ops-p0 独立实跑复核通过**（Task #72）。下表为复核后的最终结论；`go.mod` / `go.sum` / `runtime_selftest.py` / `sql/` / Go 源码 sha 全程未变。

| 项 | 结果 |
|---|---|
| `bash scripts/build.sh` 完整 12 步 | EXIT=0，`PASS: 全部 12 步通过`；步骤 6 新 python 探测命中 `Python 3.13.14` + py_compile OK；13 包 `go test -count=1` 全绿无 `(cached)`；步骤 10 缺 gcc 打印 WARN（预期） |
| Windows 侧 `build.ps1` 完整 12 步 | EXIT=0，`PASS: 全部 12 步通过`；步骤 9 **13 行 `ok` 均带真实耗时、零 `(cached)`**（加固前为全部 cached），步骤 11/12 通过证明局部 CGO 环境变量未泄漏 |
| `bash -n` / Windows 侧语法解析 | `build.sh` / `runtime_gate.sh` 均 OK；`Parser::ParseFile` **0 错误**、BOM `EF BB BF` 保留 |
| 双平台产物一致性 | 两侧均为 `PASS: 全部 12 步通过`、sha256 `e5f462b2…bf7f`，16,764,928 字节，**完全一致** |
| `bash scripts/runtime_gate.sh` | 加固后回归 `SUMMARY: 83/83 PASS`、EXIT=0；`/health` 第 2 次探测就绪、`Version=v1.0.0` 注入生效、服务 PID 已回收、8080 无残留 |
| `OOB_REQUIRE_RACE=1` 且缺 gcc | 两侧均 FAIL、非零退出（严格 CI 分支验证） |
| 冻结文件 | `go.mod` / `go.sum` / `runtime_selftest.py` / `sql/` / Go 源码 sha 全程未变 |

### 9.5 遗留风险（不阻塞 P0 收口，如实登记）

1. **真实 `go test -race` 未执行**：沙箱无 gcc/C 工具链，两侧只打印 WARN；CI 必须提供 C 工具链并设 `OOB_REQUIRE_RACE=1` 补跑，未补跑前不得宣称竞态已验证。
2. **CI 必须串联两步**：构建脚本本身**不自动调用**运行期门禁，须按 §9.3 的命令串执行，否则 92 项运行期断言会被跳过。
3. Windows 侧构建需放宽执行策略，且依赖 `OOB_PY` 或本机可用 python 工具链。
4. `runtime_gate.sh` 服务以 `kill`（TerminateProcess）收尾，非优雅退出；无 `cygpath` 的回退分支尚未实际验证（本沙箱有 cygpath）。
5. **厂商适配的能力边界（延后项 N-05）**：当前为「配置管理 + 只读 `bindings` 映射」，`internal/ipmi` / `internal/redfish` 执行链未消费 Profile；PRD 设想的运行时 `Registry.Match(vendor, model)` 匹配、`defaultProfile` 回退、OEM 字节序列执行均未实现。若要收敛须走变更单并回归 M1~M4 全量契约测试（**N-05** 验收口径仍待裁定，属 P1）。
6. 审计 `ApplyRetention(days)` 仅返回可归档行数、绝不删行；真实归档 / 轮转 / 备份恢复演练属 P1。
7. **批量编排的「手动重试 / 跳过」缺失（延后项 N-04）**：`internal/pipeline` 仅有**自动逐项重试策略**（`RetryPolicy{MaxRetries,Backoff,PerItem}`，`config.go`），**无手动 retry / skip 的 service 方法与路由**（`router.go` 无 `retry`/`skip` 命中）。而 PRD `F-M5-03`、`AC-M5-04`、`AC-M5-05`、`BR-M5-05` 均要求「失败节点可重试（二次确认）/ 跳过」。`texts.go` 的 `T-98` / `OK-M5-06` 与 `ck_audit_op` 的 `pipeline_retry` / `pipeline_skip` **文案与审计枚举已预留、端点未实现** —— 属半成品状态，验收口径待裁定（属 P1）。
8. **M5 高危动作缺服务端二次确认双闸**：M2/M3/M4 均为服务端 `confirm=1` 双闸（`handler_ipmi.go:98-102`、`handler_pxe.go:246/275/574`、`handler_redfish.go:154/247/277/346`），而 M5 的 `POST /batch`（`handler_pipeline.go:53` `handleBatchCreate`）与 `POST /profile/:name/delete` 等写端点**只在前端 `hx-confirm`、`POST /batch` 连 `hx-confirm` 也没有**，服务端无 `confirm` 分支。这使 `BR-M5-04`「首次 POST 只返回确认片段不执行；`confirm=1` 才执行；对齐 M4 双闸」与 `M5-R-02`（严重度高）在服务端未成立 —— 直接构造 POST 即可发起批量断电 / 装机。属 P1 安全项。

### 9.6 结论

**P0 收口完成**：交付包已从「代码全绿但文档与契约严重漂移、门禁靠手工执行」收敛为「文档按代码回填、门禁固化进构建流水线、运行期自测一键可执行、双平台产物一致」。M5 交付结论「可交付」不变；V1.0 发版仍建议先完成 §9.5 第 1、2 项（CI 补 C 工具链跑真实 `-race`、CI 串联运行期门禁），再进入 P2 冻结与发布流程。

---

### 9.7 追加裁定 A-M5-13（里程碑口径澄清 · 2026-11-14）

**发现的冲突**：`docs/00_source_plan.md §2 / §7.6` 定义 **M6 = 多架构 / 国产 OS 构建与验证**（CI 矩阵、goreleaser、QEMU 跨架构冒烟、真机试点、发布包签名），七个里程碑中**没有任何一个是登录 / RBAC**；但 M5 阶段的安全裁定在 12 处表述中写作「M6 登录仅填 `session` 实现零 schema 迁移」，把「登录」错误挂到了 M6 编号上。

**裁定（A-M5-13）**：

1. **M6 维持路线图原义**：多架构 / 国产 OS 构建与验证，不含登录能力。
2. **登录 / RBAC / 账号体系不属任何已排期里程碑**，视为未排期能力；若未来引入，仍可在「已校验会话的 guard 上下文」绑定 `actor_type=session` + 真实 `actor_id`，实现零 schema 迁移。
3. `ck_audit_actor_type` 的四值枚举（`unauthenticated-local` / `session` / `service` / `system`）与 `ck_audit_op` 的 `login` 值，性质为 **schema 预留**，不构成 M6 交付承诺。
4. A-M5-01 的结论不变（M5 不引入登录 / RBAC）；本裁定只澄清「登录由哪个里程碑交付」，答案是：**目前没有任何已排期里程碑承载它**。

**回填范围（5 个文件、13 处）**：`04_m1_data_model.md` ×2、`25_m5_architecture.md` ×8、`26_m5_data_model.md` ×1、`27_m5_api_contract.md` ×1（另补 1 处裁定引用）、`00_source_plan.md` ×1（新增「里程碑口径注」）。全 docs 检索「M6 + 登录」共现已归零；`M6 = 多架构` 的约 35 处原文未改动。

**编号说明**：`A-M5-02` 在 `24_m5_prd.md` 中已被「审计表 schema」占用（A-M5-01~12 均已使用），故本裁定取下一个可用编号 **A-M5-13**。

**对排期的影响（修正 §9.6 结论）**：M6（多架构构建）与 P2（发布）在交付语义上是同一件事的两面 —— 客户范围含麒麟 / 统信与 arm64 / loong64 / riscv64，只出 `windows/amd64` 的「V1.0」**不构成完整发布**。因此建议 **P2 与 M6 合并为「V1.0 发布工程」**，而非 `P1 → P2 → M6` 串行；登录（若确认为需求）另立里程碑，工作量属 V1.1 / V2.0 级（actor 语义 + RBAC 模型 + 会话管理 + 全部 17 条路由权限判定）。

> **放行书撰写提示**：P2 的安全放行书不得写「认证：无（M6 将引入）」。按本裁定应写「认证：无（本地单租户设计；登录 / RBAC 属未排期能力，schema 已预留，见 A-M5-13）」。

---

### 9.8 P1 裁定入口（2026-11-14）

P1 三项（延后项 N-04 / N-05 验收口径、审计归档 / 备份演练、文档要求但未落地的测试）的裁定已单独落盘为 **`docs/29_p1_ruling.md`**，共 5 条裁定 `R-P1-01 ~ R-P1-05`。

**关键结论（供发版决策直接引用）**：

1. **`R-P1-01` 是发版阻断项**：M5 的高危动作（`POST /batch` 批量断电 / 装机）**没有服务端 `confirm=1` 双闸**，而 M2/M3/M4 全部实现（`handler_ipmi.go:98-102`、`handler_redfish.go:154` 等），M5 只在浏览器端有 `hx-confirm`，且 `batch_list.html:6` 的创建表单连 `hx-confirm` 都没有 → 直接构造 POST 即可发起批量断电，相对既定基线属**能力回退（fail-open）**，违反 `BR-M5-04` 与 `M5-R-02`（严重度 高）。
2. **`R-P1-02` 是验收口径阻断项**：`internal/pipeline` 仅有自动逐项重试策略，**无手动 retry / skip 端点**，与 `F-M5-03` / `AC-M5-04` / `AC-M5-05` / `BR-M5-05` 四处硬约束冲突；但 `T-98` / `OK-M5-06` 文案与 `ck_audit_op` 的 `pipeline_retry` / `pipeline_skip` 枚举**均已预留**，属半成品状态。裁定建议补任务级最小可用端点（需主理人签字）。
3. **`R-P1-03` 主动收窄**：厂商 Profile 在 V1.0 仅为「配置资料库 + 只读绑定展示」，`Resolve(vendor)` 是**无人调用的死代码**（`profile.go:336-344`），执行链不消费 Profile；硬补需改 M2/M3 契约签名，不建议。
4. **`R-P1-04` 归档不删行**：`ApplyRetention` 只计数不删行是**正确行为**（删中间行会断哈希链），裁定「冷备导出 + 热表不动」，分段归档需 `user_version` 2→3，推 V1.1。
5. **`R-P1-05` 补 3 项防漂移测试**（哈希链篡改检测 / 路由覆盖断言 / 无删改接口断言），其余 2 项随实现同期交付。

> **对 §9.6 结论的修正**：V1.0 发版前置条件除 §9.5 第 1、2 项（CI 跑真实 `-race`、串联运行期门禁）外，**还须完成 `R-P1-01`**；`R-P1-02` 需先取得主理人对「补端点 / 收窄验收」的裁定。

---

### 9.9 P1 执行记录（R-P1-04 归档 / 演练 / 门禁接入 · 2026-11-14）

**裁定依据**：`29_p1_ruling.md §5`（R-P1-04：冷备导出 + 热表不动）。**应用代码零改动。**

#### 9.9.1 交付物

| 项 | 内容 |
|---|---|
| 新增 | `scripts/audit_archive.py`（636 行，纯 stdlib，**只读**打开 SQLite） |
| 修改 | `scripts/runtime_gate.sh`（234 → **302 行 / 6 → 7 步**） |

`audit_archive.py` 三个模式：归档取证（`--db --out --days`，出 `audit_export.csv` + `anchor.json`）、完整性核查（`--verify [--anchor]`）、自测（`--selftest`）。退出码契约：**0 通过 / 1 断链或锚点不符 / 2 用法或环境错误**。只读实现用 `sqlite3.connect("file:///<abs>?mode=ro", uri=True)`，实测对同一库归档前后全文件 sha256 逐字节一致、无 `-wal`/`-shm`/`-journal` 残留。

#### 9.9.2 门禁接入（步骤 6/7，非阻断 WARN）

插入位置：`runtime_gate.sh:255-291`，位于 `runtime_selftest.py` 通过之后、`trap cleanup` 生效之前，对本次临时库执行 `audit_archive.py --verify`。

* **非阻断**：失败只 `WARN`，最终退出码仍只由 selftest 决定；`rc=0/1/2` 三分支文案区分（rc=1 才是"链真有问题"，rc=2 明确写"请勿误读为审计异常"）。
* 转阻断（P2）三个条件已写入脚本注释。
* 顺带修复一个**真实隐患**：该脚本原有 python 探测用 `command -v` 单判，Windows 下会命中 WindowsApps 存根（9009）导致 selftest 与审计校验**双双假失败**；已换成 `build.sh` 同款加固口径（`OOB_PY` 优先 + 每个候选 `import sys; sys.exit(0)` 验证）。**已用"调用即返 9009 的假存根"实测：自动跳过并选用真 python。**

**实跑结果（两次）**：`SUMMARY: 92/92 PASS`、`EXIT=0`（接入本步骤时为 83/83；随后追加 9 条「确认闸」断言 → 92，见 §9.9.5）。首次运行的库内有 **2 条真实审计行**（批量编排旁路写入），说明该步不是空跑；且**服务进程仍持有该库连接时 `mode=ro` 打开依然成功**——"边跑边校验"可行。

#### 9.9.3 备份 / 恢复演练（真跑，非写脚本）

源库由 `runtime_selftest.py` 跑出的真实数据（rc=0 / 83/83），`oob-m1.db` + `OOB_MASTER_KEY` 成对复制到**全新空目录**：

| 校验项 | 源库 | 恢复库 | 结论 |
|---|---|---|---|
| `/health` | — | **200** | 启动成功 |
| `PRAGMA user_version` | 2 | 2 | 一致 |
| `audit_logs` 行数 | 2（id 1-2） | 2（id 1-2） | 一致 |
| `assets` 行数 | 4（含密文 1 条） | 4 | 一致 |
| `audit_archive.py --verify` | rc=0 | **rc=0** | 链完整 |

> 恢复环境能启动本身即证明主密钥能解开历史密文：启动流程会对库中 `password_enc` 走 `cred.VerifyEnvelope` 自检，失败即拒绝启动。故"恢复成功" = 库可读 + 密钥匹配 + 历史凭据可解，三者同时成立。

**负向演练（两条，均 fail-closed 于端口监听之前）**：

| 场景 | 实际行为 |
|---|---|
| 只复制库、**不给** `OOB_MASTER_KEY` | 进程退出码 **1**，`[T-20] 未检测到主密钥，服务已停止启动` |
| 有库、但 `OOB_MASTER_KEY` 换成另一把 32B Base64 | 进程退出码 **1**，`[T-21] 检测到已有加密凭据但与当前主密钥不匹配，服务已拒绝启动` |

补充实测：错误 key 场景下进程数 0、`netstat` 无 `:8080 LISTENING`、`/health` 无响应 → **启动即拒绝，根本不监听**，不是"起得来但解密报错"。**丢 key 不是降级运行，是直接起不来。**

#### 9.9.4 能力边界（须写入放行书，不得省略）

1. **脚本不复算 `hash` 内容**：若篡改的是**表尾最后一行**且只改字段不改 `hash`，`--verify` 检不出。内容复算由 Go 侧 `TestAudit_HashChainTamperDetected` 承担（R-P1-05 第 1 项），二者**互补不可替代**。
2. **`anchor.json` 无防伪**（明文 JSON、无 HMAC）：能改库者亦能改锚点。定位是"防误操作 + 内部对账"，**不是**对抗有权限攻击者。
3. **`T-20` 的成立前提是"平台密钥链无值"**：`LoadMasterKey` 优先级为 env > 平台密钥链 > `OOB_ALLOW_EPHEMERAL_KEY` > fail-closed。放行书若写"丢 key 必拒启动"，须限定为"且平台密钥链无值"。
4. **`--anchor` 比对路径未在演练中覆盖**：演练仅跑 `--verify`；带锚点比对属 P2 发布后 checklist 项。
5. **门禁内该库文件名为 `gate.db`**（脚本既有命名，非 `oob-m1.db`）；如要统一命名属另一件事。
6. **非阻断语义的 rc=1/2/99 分支未做端到端验证**：用"从真实文件抽取的代码块 + 桩脚本"验证（六个分支最终退出码均符合预期）；端到端只覆盖 rc=0。未在门禁内注入破坏动作，以免污染门禁语义。

#### 9.9.5 运行期断言条数变更（83 → 92）

| 时点 | 条数 | 说明 |
|---|---|---|
| P0 收口 | **83** | `runtime_selftest.py` 原有覆盖 |
| P1（2026-11-14） | **92** | 追加 **9 条「R-P1-01 服务端二次确认双闸」断言**（`runtime_selftest.py:445-491`） |

**9 条断言覆盖**：高危 `power-off` 无 `confirm` → 200 + `#dialog-slot`；确认片段不含 `#batch-list`；无成功 Toast；不回显口令/密文；**零建单 —— 拒绝前后任务 ID 集合完全相同**；`confirm=1` → 建单 + `OK-M5-01`；**确认后恰新增 1 个任务（集合差 == 1）**；`GET /batch/1/retry` → 405；任务集合可取证（防空集假 PASS）。

> **取证方式说明**：「零建单」不靠统计页面文本或 `<tr>` 数量，而是用正则取出 `href="/batch/<id>"` 的**任务 ID 集合**做集合相等判定，并前置断言"既有集合非空"——否则模板改版导致正则失效时会**空对空假 PASS**。

> **条数以 `SUMMARY:` 行为准**。本文 §1~§9.4 中出现的 `83/83` 是 P0 收口与 Wave 4 当时的**历史记录**，未改动，以免篡改交付史。

---

### 9.10 门禁单一入口 `ci.sh`（2026-11-14）

**问题**：`build.sh` **不自动调用** `runtime_gate.sh`，运行期断言靠「人记得再跑一次」。P0 阶段差点因此漏检（当时 13 行测试全为 `(cached)`，靠人工复核才发现）。

**交付**：新增 `project/scripts/ci.sh`（312 行），一步串两步。`build.sh` / `build.ps1` 仅改顶部注释指向该入口，逻辑零改动。

#### 9.10.1 退出码契约（**语义透传**，非严格透传）

| 码 | 含义 |
|---|---|
| 0 | 两步全过 |
| **10** | 构建门禁失败（摘要同时打印 `build.sh` 的原始 rc） |
| **20** | 运行期门禁失败（同上打印原始 rc） |
| **124** | 运行期门禁超时（`timeout` 惯例码） |
| **3** | 前置失败：`127.0.0.1:8080` 被占用（未进入运行期门禁） |
| 2 | 用法 / 环境错误（如 `OOB_CI_TIMEOUT` 非法） |

> **为何不严格透传**：`build.sh` 与 `runtime_gate.sh` 失败**都返回 1**，纯透传必然全是 1，无法区分「构建挂了」还是「运行期挂了」。故按语义分层，同时打印原始 rc 保留可追溯性。

#### 9.10.2 六条分支实测

| 分支 | 退出码 | 关键证据 |
|---|---|---|
| 正常 | **0** | `RESULT: PASS`；`build: PASS (12/12)`、`runtime: PASS (92/92)`（**均从摘要行解析，不写死**） |
| 构建失败（`OOB_REQUIRE_RACE=1` 且无 gcc） | **10** | `runtime: SKIPPED（绝不带着坏产物跑运行期断言）`；`[gate]` 行数 **0** |
| 运行期失败 | **20** | `build: PASS (12/12)` 保留；无残留目录、8080 释放 |
| 端口占用（跑前占 8080） | **3** | 打印占用 PID + 镜像名；**未执行任何 build 步骤** |
| 构建期间端口被抢 | **3** | `step=preflight-before-runtime`；`[gate]` 行数 **0** |
| 超时（`OOB_CI_TIMEOUT=5`） | **124** | `WARN: 这是 CI 保护，不是断言失败`；8080 已无监听（gate 的 `trap cleanup` 生效） |

**耗时（三次采样）**：`build=51/51/59s`、`runtime=17/17/18s`、`total=74/74/82s`。
**副产品证据**：三次 `sha256` 完全相同（`26101b18…506a`）→ 可重复构建在 CI 入口这条路径上也被证据化。

#### 9.10.3 关键发现：整条链路只能跑在 Windows + Git Bash

`ci.sh` 解决了编排层，但**执行层是 Windows 绑定的**：

| 证据 | 位置 |
|---|---|
| 构建断言产物 `GOOS=windows` | `build.sh:138-139` |
| 运行期门禁**本地执行** `oob-m1.exe`，并依赖 `cygpath` | `runtime_gate.sh:192-193`、`:168-180` |
| 端口检查用 `netstat -ano` / `tasklist`；超时回收用 `taskkill` | `ci.sh` 前置检查与 `reclaim_after_timeout()` |

**结论：接 CI 必须用 `windows-latest` + `shell: bash`，不能指望 `ubuntu-latest` 跑完整链路。**

**由此推出两 job 架构**（而非一个大 job）：

| Job | Runner | 跑什么 | 额外获得 |
|---|---|---|---|
| **A 功能门禁** | `windows-latest` + bash | `bash project/scripts/ci.sh` | 12 步构建 + **92 项运行期断言** |
| **B 竞态与跨平台断言** | `ubuntu-latest` | `bash project/scripts/build.sh`（**不带** `OOB_REQUIRE_RACE` 的 Windows job 跑不了 `-race`；Linux 有 gcc） | ① **真实 `-race`**；② **`0600/0700` 强制校验**（`profile_test.go:101` 在 Windows 上整段跳过，等于**从未被断言过**）；③ 无平台密钥链时的 `T-20` fail-closed 路径 |

> Job B 的可行性依据：`build.sh` 是**交叉编译**到 `windows/amd64`（`CGO_ENABLED=0`），在 Linux 上可执行并满足第 138 行的 `GOOS=windows` 断言；但 `go test` 会在 Linux 目标上运行，从而首次真正覆盖上述三项。**此结论尚未在 Linux 上实测**，属待验证项，不得据此宣称已验证。

#### 9.10.4 遗留（如实登记）

1. `--kill-after` 触发 SIGKILL（rc=137）的路径**未实测** —— 实测只到 124（SIGTERM 后 gate 的 `trap cleanup` 自行清理干净），说明正常路径走不到 SIGKILL。`reclaim_after_timeout()` 里「按 `oob-m1.exe` 强杀」几行为**未实测代码**。
2. `runtime_gate.sh` 失败时 `KEEP_ARTIFACTS=1` 会保留 `/tmp/oob-gate-*`（含 16MB 临时二进制）供诊断，CI 上会逐次累积，需定期清理或做成开关。
3. 端口 **硬编码 8080**（`HEALTH_URL` 与启动端口均写死）→ 同机**不能并行跑两个门禁**。`ci.sh` 已加前置检查，会在 3 秒内明确报错而非 90 秒超时，但根因在 gate。
4. `timeout` / `cygpath` 缺一即降级：`timeout` 缺失时 `ci.sh` 只 `WARN` 并退化为无超时直跑（不假装有保护）；`cygpath` 缺失时 gate 的回退分支**从未实测**。
5. `ci.sh` 会重写仓库内交付物 `project/backend/oob-m1.exe`（与单独跑 `build.sh` 行为一致）。若希望 CI 只在临时目录产出，需改 `build.sh`。




