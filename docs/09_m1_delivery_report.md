# 统一带外服务器管理工具 V1.0 — M1「基础与连接中心」交付总报告

- 作者：主理人（齐活林，team-lead）
- 日期：2026-11-12
- 状态：**放行（CONDITIONAL GO）— 仅限 127.0.0.1 回环 / 本机单操作者 / 单文件分发**
- 配套文档：00_source_plan（方案原文）、01_m1_prd（需求）、02_m1_ui_spec（UI）、03_m1_architecture（架构）、04_m1_data_model（数据模型）、05_m1_api_contract（接口契约）、06_m1_backend_self_test（后端自测）、07_m1_qa_report（QA 验收）、08_m1_security_gate（安全门禁）

---

## 0. 一句话结论

M1 全部设计、实现、联调、安全门禁已完成。**独立复核确认：构建链 10/10 通过、8 包单测全绿、运行期 60/60 用例通过、安全门禁 9 项全过；QA 拦截的 3 个缺陷（BUG-03 / BUG-01 为 P1 阻塞、BUG-02 为 P2）已由后端修复并经主理人独立回归复验通过。** 最终放行范围为「仅 127.0.0.1:8080 回环、本机可信单操作者、单机单文件分发」；**严禁部署到共享网络或生产网络**。

---

## 1. M1 范围（来自方案 §7.1，已冻结）

| 项 | 内容 |
|---|---|
| 目标 | Go 1.22+ 单文件程序，内嵌 Web UI（Gin + 原生 HTML/htmx），提供资产管理 / 连接中心 |
| 技术栈 | Go 1.22.5、Gin v1.10.0、modernc.org/sqlite v1.29.10（纯 Go 无 CGO）、golang.org/x/crypto v0.24.0（argon2.IDKey）、filippo.io/age v1.2.0、htmx 1.9.12（Zero-Clause BSD） |
| 功能 | 资产 CRUD、分组/标签/协议/关键词 AND 筛选、CSV 导入导出、凭据加密落库、TCP 探活三态、仪表盘聚合、单文件静态构建 |
| 明确不做（延后 M2–M7） | IPMI/Redfish 实际操作、iPXE 装机、批量编排、厂商 Profile、审计日志、登录认证与 RBAC、固件升级、多架构发布包 |
| 红线 | 依赖仅 MIT/BSD/Apache/0BSD，禁止 GPL 静态链接；禁止硬编码口令；过 `go vet` 与单测；`CGO_ENABLED=0` 单文件 |

---

## 2. 阶段产物清单

### 2.1 设计文档（project/docs/）
| 文件 | 行数 | 内容 |
|---|---|---|
| 00_source_plan.md | — | 方案原文（落盘供全团共享） |
| 01_m1_prd.md | 834 | 需求规格：AC-01~AC-33、BR-01~BR-20、EX-01~EX-37、TC-01~TC-30、严格模式 6 项门禁 |
| 02_m1_ui_spec.md | 1587 | UI 规格：信息架构、7 条流程、20 组件、完整 CSS 变量令牌、交互状态、微文案 |
| 03_m1_architecture.md | 1030 | 架构：DEC-01~DEC-05、目录规范、字段约束、依赖许可证 |
| 04_m1_data_model.md | 756 | 数据模型：14 列 DDL、索引、迁移/回滚、10 项变更门禁 |
| 05_m1_api_contract.md | 1062 | 接口契约：E-01~E-19、CSRF 双通道、D-05 铁律、脱敏红线、OpenAPI 最小契约 |
| 06_m1_backend_self_test.md | 287 | 后端自测（60/60 运行期用例） |
| 07_m1_qa_report.md | 626 | QA 独立验收（含 BUG-01/02/03，初判阻塞） |
| 08_m1_security_gate.md | 562 | 安全门禁（有条件放行 + SEC-01） |
| 09_m1_delivery_report.md | 本文件 | 交付总报告 |

### 2.2 代码与资源
- **后端**：`project/backend/`，41 个 Go 源文件（cmd/oob-m1、internal/{config,keychain,cred,store,asset,probe,web}），`go.mod` 钉死 4 个直接依赖（Go 1.22.5）
- **前端真源**：`project/frontend/`，46 个文件（static/{htmx.min.js,app.js,app.css,LICENSES/htmx-LICENSE.txt} + templates/ 26 个片段/页面 + testdata/golden/ 15 份）
- **SQL 真源**：`project/sql/`，database.sql + migrations/{001_init.up,001_init.down}.sql + seed + README
- **构建/校验脚本**：`project/scripts/`，build(.sh/.ps1)、sync_static(.sh/.ps1)、check_no_cdn、check_licenses、check_ddl_sync、runtime_selftest.py
- **交付产物**：`project/backend/oob-m1.exe`，15,531,008 字节，sha256 `20b183e077670604f3f10890e9242b41c56bdcb9058dee16635bb86eb65dae3d`

### 2.3 QA 回归证据
`project/tests/`：QA_CASES.md、qa_lib.py、qa_acceptance.py、qa_startup_checks.py、qa_static_checks.py、3 份 `*_results.json`、3 个 repro_*.py、evidence/ 归档；其中 `repro_export_roundtrip.py`、`repro_flaky_tamper.py`、`repro_duplicate_id.py` 被主理人直接用于缺陷重验。

---

## 3. 验收结果汇总（主理人独立复核）

| 维度 | 结果 | 证据 |
|---|---|---|
| 构建链 `bash project/scripts/build.sh` | **10/10 EXIT=0** | 主理人重跑：sync_static / check_ddl_sync / check_no_cdn / check_licenses / go mod verify / go vet / `go test -count=1` / CGO_ENABLED=0 build / go version -m 全绿 |
| 单测 `go test ./... -count=1` | **8 包全绿**（含新增 csv_bug03_test、cred 篡改修正、web 回归） | build.sh 第 8 步 + 主理人复核 |
| 运行期端到端 `runtime_selftest.py` | **60/60 PASS** | 后端 + 主理人复核（含 /health 5 键、CRUD、密文落库无明文、CSRF 双通道、Host 400、GET 写 405、探活三态、CSV 闭环与幂等） |
| 安全门禁（#10） | **有条件放行，0 阻塞项** | 08_m1_security_gate.md：9 项全过，P0=0 / P1=0 / P2=2（已缓解）/ P3=5 |
| 干净环境冒烟（AC-01） | **通过** | 仅拷 oob-m1.exe 一个文件 + 主密钥 + 断网，`/`、`/health`、`/static/htmx.min.js` 均 200，目录下无其它必需文件 |
| 静态编译（AC-02/AC-26/AC-27） | **通过** | `go version -m` 含 `CGO_ENABLED=0` / `-trimpath=true` / `GOOS=windows`；24 个实际依赖全 MIT/BSD/ISC/Apache/0BSD，无 GPL 静态链接；无硬编码口令/真实 BMC 地址 |
| 凭据加密（AC-04/AC-15） | **通过** | 同明文两次加密密文不同；全库（含 journal）strings 检索无明文；password_enc 为 `OOBAGE1:...` 密文 |
| 依赖许可证（AC-26） | **通过** | gin MIT / sqlite·x-crypto·age BSD-3 / htmx 0BSD；SEC-01 裁定 see §4 |
| CSV 闭环与幂等（AC-05 / BUG-03） | **通过（修复后）** | 导出 13 列、无口令；导出→编辑→再导入 5 组对照全部值保真；重复导入全 R-DUP 且记录数不变 |
| 表单转义（R-16）/ 探活 SSRF（T-40）/ 主密钥 fail-closed（T-20/T-21） | **通过** | 见 06/07/08 报告 + 主理人运行期复核 |

---

## 4. 缺陷修复与重验（QA 初判阻塞 → 已闭环）

| Bug | 级别 | 根因 | 修复 | 主理人重验 |
|---|---|---|---|---|
| **BUG-03** CSV 公式转义破坏闭环值保真 | P1 阻塞 | `csv.go` 的 `csvSafe()` 对 `= + - @ \t \r` 前缀加前导 `'`，但 `ImportCSV` 字段映射未做对称还原，回导后值失真 | 新增 `unCsvSafe()` 并在 `Input` 构造处对 8 个非口令字段做对称剥离（保留真实前导单引号）；补 11 个边界单测 | `repro_export_roundtrip.py`：**5/5 值保真，NOT_REPRODUCED** |
| **BUG-01** flaky 单测 + 构建缓存掩盖 | P1 | 篡改用例翻转 base64 末字符，RawURLEncoding 非 Strict 时 24% 假阴性；`build.sh` 的 `go test` 被 (cached) 掩盖 | 改用翻转密文中段真实字节后重编码；`build.sh` 第 8 步改为 `go test ./... -count=1` | `go test ./internal/cred -run TestCipher_TamperAndWrongKey -count=100`：**100/100 PASS** |
| **BUG-02** 片段 DOM 重复 id | P2 | 写成功片段 `HX-Retarget` 未设 `HX-Reswap`，htmx 默认 innerHTML 使根 id 与容器 id 嵌套重复 | web 层统一追加 `HX-Reswap: outerHTML`（覆盖 #asset-table / #form-slot / #import-report / #dashboard-stats / #probe-{id}），OOB 不受影响 | 运行期实测：整页容器=1、成功片段根=1、`HX-Reswap: outerHTML` 齐备 → 替换后唯一，无重复（另 `repro_duplicate_id.py` 判定「未复现」） |

> 修复仅改动 `project/backend/`、`project/scripts/`、`06_m1_backend_self_test.md`、`THIRD_PARTY_NOTICES.md`，未触碰 `frontend/`、`sql/` 及其他 docs。

### 4.1 SEC-01 裁定（安全门禁上报，主理人拍板）
`github.com/hashicorp/golang-lru/v2 v2.0.7`（MPL-2.0）出现在 `go list -m all` 依赖图（路径：store → modernc.org/sqlite → modernc.org/gc/v3 → golang-lru/v2），但**未链接进最终二进制**（`go version -m oob-m1.exe` 24 个实际依赖中无该模块及 gc/v3）。按方案 §5 红线「不得静态链接 GPL 组件」之本意、且以 `go version -m` 为权威（工单 #10 自身指定口径），裁定采用**口径 A**：MPL-2.0 未链接不判 FAIL，维持放行。`THIRD_PARTY_NOTICES.md` 已增补该条说明。

### 4.2 C-09（P3，不阻断功能放行）
UI §7.5 标注「未验证」的对比度经 QA 实测：`--color-border-strong on --color-bg` = 1.54:1（WCAG 1.4.11 要求 ≥3:1）；其余 8 组文字对比度全部达标。建议后续微调边框色令牌，已登记为 UI 迭代项，**不影响 M1 功能放行**。

---

## 5. 风险与回滚（强制要求「数据库 + 主密钥」配对）

| 风险 | 等级 | 控制 / 回滚 |
|---|---|---|
| R-01 主密钥丢失 → 历史密文永久不可解 | 高 | 主密钥与 DB 一并备份；回滚必须配对执行，单独替换其一 → 启动解密自检失败 fail-closed |
| R-02 主密钥/明文误落盘或入日志 | 高 | 日志仅 stdout、脱敏清单 14 项；密钥绝不写入 DB/日志/CSV/API/health/堆栈；CSV 备份不含口令（凭据需重录） |
| R-03 无鉴权 + 回环被绕过 → 台账被读改删 | 高 | 仅绑定 127.0.0.1:8080、无 `--allow-remote`、Host 精确白名单、常驻警告条；**禁止部署共享/生产网络** |
| R-04 CSV 明文口令导入泄漏 | 高 | 明文口令仅内存一次性处理，不写临时文件/日志/报告明细 |
| R-08 探活 SSRF / 命令注入 | 高 | 目标仅 IPv4/IPv6 字面量，禁域名/主机名/命令字符，无 `exec.Command` |
| R-10 依赖混入 GPL | 中 | `go list -m all` + `go version -m` 红线扫描脚本化（见 §3）；M4 的 iPXE/wimboot 不得进入 M1 依赖树 |
| R-13 真实口令硬编码 | 高 | 全仓 grep 硬编码赋值 0 命中；`.env.example` 无真实密钥 |
| SEC-03（前瞻）未来主密钥改为人记口令 | 低 | 须上调 argon2 参数并 bump `OOBAGE2`；DDL 已用 `OOBAGE` 族前缀预留 |

**回滚四层**：① 代码/产物：删除 exe 即回源码态；② 数据库：`VACUUM INTO`/文件副本 + `001_init.down.sql` + 与同一把主密钥配对回退；③ 配置：恢复环境变量/密钥链条目，绝不删除唯一可用密钥；④ 镜像与依赖：镜像由构建重生成，go.mod/go.sum 回退并重核许可证。

---

## 6. 部署与操作须知（7 项强制）

1. **仅本机运行**：默认监听 `127.0.0.1:8080`，M1 不提供远程访问开关；跨主机访问必须经受信反向代理且你自担越权风险（不建议）。
2. **主密钥**：生产态用 `OOB_MASTER_KEY`（Base64 32 字节高熵随机值）环境变量注入，**绝不**提交进仓库或写死；开发态可用 `OOB_ALLOW_EPHEMERAL_KEY=1` 仅内存临时密钥（重启失效，且库中有历史密文时拒绝启动）。
3. **fail-closed**：缺失主密钥或密钥与库内密文不匹配 → 进程拒绝启动且不监听，`T-20`/`T-21` 指引，绝不降级。
4. **DB 与密钥配对备份**：`oob-m1.db`（默认在 exe 同目录，`OOB_DB_PATH` 可改）与密钥一并备份；恢复时两者必须同源配对。
5. **无认证提示**：页面常驻「未启用认证，仅限本机可信环境使用」警告条；任何误用远程监听将无鉴权暴露全量台账。
6. **CSV 不含口令**：导出列固定 13 列且绝不含任何口令字段；导出文件不能用于凭据恢复。
7. **M2 门禁重触发**：一旦引入登录/RBAC/审计/支付/远程访问，必须重新触发 HARD_GATES 全套门禁，不得沿用 M1「无鉴权 + 回环」缓解结论。

---

## 7. M2 及后续建议

- **优先**：连接中心实质能力（IPMI/Redfish 协议握手式探活与实际控制，M2/M3）；审计日志表（M5，04 已预留设计）；厂商 Profile（M5）。
- **迭代**：C-09 边框对比度微调；真实浏览器 htmx OOB/DOM 自动化回归（关闭 QA 报告的 G-21 未验证项）。
- **发布**：M6 多架构构建矩阵与发布包（当前仅 Windows/amd64 实测，Linux 静态化经 `go version -m` 口径等价但未在本机交叉编译）。
- **合规**：iPXE/wimboot 等 GPLv2 组件只能独立资源分发、绝不静态链接（M4）。

---

## 8. 最终交付物文件清单（可直接取用）

- 设计文档：`project/docs/00~09_*.md`（10 份）
- 后端：`project/backend/`（41 个 .go + go.mod/go.sum + THIRD_PARTY_NOTICES.md）
- 前端真源：`project/frontend/`（46 文件）
- SQL：`project/sql/`（database.sql + 迁移/种子/README）
- 脚本：`project/scripts/`（7 个构建/校验脚本）
- 测试与证据：`project/tests/`（QA_CASES + 4 个 qa_*.py + 3 JSON + 3 repro + evidence/）
- **可运行单文件**：`project/backend/oob-m1.exe`（sha256 `20b183e077670604f3f10890e9242b41c56bdcb9058dee16635bb86eb65dae3d`）

> 本环境自带 Go 1.22.5 工具链（`.tools/go`，不在系统 PATH）：`source .tools/goenv.sh` 后 `bash project/scripts/build.sh` 即可在干净环境复现单文件构建。
