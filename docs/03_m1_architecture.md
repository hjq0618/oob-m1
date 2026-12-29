# M1 技术架构与目录规范（03_m1_architecture）

> 项目：统一带外服务器管理工具 V1.0 · M1 基础与连接中心
> 任务编号：#4（Phase 2 第一棒）｜ 执行人：架构师 高见远（architect）
> 执行模式：**严格模式**（`HARD_GATES.md`：本任务含凭据加密、访问控制边界、口令隐私数据、数据库设计、静态编译发布，命中 5 类高风险场景）
> 版本：v1.0 ｜ 日期：2026-11-11 ｜ 状态：**已完成，不阻塞 #5 / #6 / #7 / #8**
> 输出语言：简体中文

---

## 0. 依据、输入与边界声明

### 0.1 依据文档

| 来源 | 用途 |
|---|---|
| `project/docs/00_source_plan.md` §7.1（M1 提示词）、§5（许可证红线） | 技术栈、单文件/静态编译/依赖许可证硬约束 |
| `project/docs/01_m1_prd.md` | F-01~F-15 字段表、V-01~V-12 校验、BR-01~BR-20、G-01~G-08、T-xx 文案、AC-01~AC-33、R-01~R-15、四层回滚 |
| `project/docs/02_m1_ui_spec.md` | AppShell/常驻层、P-01~P-05、E-01~E-19 端点草案、C-01~C-20（含 C-19）、§1.4 片段边界、D-01~D-10 风险决策 |
| `project/docs/00_env_setup.md` | Go 1.22.5 自包含工具链、依赖实测可用版本与许可证、构建/激活命令、GOPROXY/GOTOOLCHAIN 坑 |
| 主理人冻结基线裁定 A-01~A-12 | 访问边界、主密钥、唯一键、探活、CSV、脱敏红线 |
| 工具包 `03_architecture/*` 12 个 SKILL.md + `routing/HARD_GATES.md` | 输出模板、反模式、严格模式 6 项门禁 |
| `pkg.go.dev/filippo.io/age` 与 age 上游 `scrypt.go`/LICENSE（本任务联网核实） | `NewScryptRecipient/SetWorkFactor/NewScryptIdentity/Encrypt/Decrypt` API、BSD-3-Clause 许可证 |

### 0.2 冻结基线遵循声明（不推翻、不再反问）

A-01~A-12 全部作为**架构输入常量**纳入本文，本文只做「在此约束下如何落地」的技术裁定，不修改任何一条：仅监听 `127.0.0.1:8080`、无登录/RBAC、Host 白名单、主密钥优先级与 fail-closed、临时密钥规则、启动解密自检、`bmc_ip` 单列唯一键、探活边界、CSV 固定表头/列、公式注入转义、口令脱敏红线、M1 日志仅 stdout。

### 0.3 本文不包含

不含业务实现代码（属 #7/#8）、不含 DDL 正文（属 #5）、不含逐端点完整请求/响应体（属 #6，本文给「接口规范 + 给 #6 的输入摘要」）。本文所有命令为**设计与验收口径**，本任务**未实际运行**构建/测试，须由 #7/#9/#10 执行并回填实测结果。

---

## 1. 结论速览（5 个拍板决策）

| # | 问题 | 拍板结论（一句话） |
|---|---|---|
| **1** | go:embed 与前后端目录分工 | **`project/frontend/` 为唯一真源**；`project/backend/internal/web/{static,templates}` 为**构建期镜像（GENERATED，纳入 .gitignore，禁止手改）**；`project/scripts/sync_static.*` 负责清空→拷贝→离线扫描→哈希校验；`scripts/build.*` 为唯一构建入口，强制「先同步再 go build」；`//go:embed all:static all:templates` 在编译期把资源打进二进制，镜像缺失即编译失败，天然保证单文件自包含 |
| **2** | 凭据加密可落地实现 | **`argon2.IDKey(masterKey, per-credential salt16, t=1, m=8MiB, p=1, keyLen=32)` 派生 32B KEK → base64 作 passphrase → `age.NewScryptRecipient` + `SetWorkFactor(1)` 信封加密**；密文格式 **`OOBAGE1:<b64(salt16)>:<b64(age_ciphertext)>`**（自带版本标识）；每条凭据独立随机 salt + age 内部随机 fileKey/salt/nonce ⇒ 同明文两次密文必不同；解密用 `NewScryptIdentity`；启动时取库中任一条密文做解密自检。age = **BSD-3-Clause，合规** |
| **3** | CSRF 与 htmx 交互 | **进程级单 token（启动 `crypto/rand` 32B，内存态，生命周期内不轮换）**；AppShell `<meta>` + 每表单隐藏字段 + `htmx:configRequest` 注入 `X-CSRF-Token`；后端对全部非 GET 请求「头优先 + 表单字段兜底」常量时间比对，失败 **403 + Toast**；**业务校验失败一律 200 + 表单/报告片段（D-05 定死）**，仅 CSRF/Host/方法/系统错误用 4xx/5xx；凡含表单的片段重渲染必重新下发 token |
| **4** | 单文件构建与干净环境 | `CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -buildvcs=false -ldflags="-s -w -X …" -o oob-m1.exe ./cmd/oob-m1`；DB 默认落在**可执行文件同目录** `oob-m1.db`、创建即 `0600`、`journal_mode=DELETE` 避免 WAL 残留；`/health` 仅返回白名单状态字段；**C-19 为硬编码 Go 常量 HTML（内联最小 CSS、零外部引用），用于运行期 500 兜底，启动自检失败则 fail-closed 退出、不监听端口**；干净环境判定=空目录仅 1 个 exe + 断网可访问首页/静态资源/health |
| **5** | 依赖与许可证 | go.mod 固定 4 个直接依赖（gin **v1.10.0**/MIT、modernc.org/sqlite **v1.29.10**/BSD-3、x/crypto **v0.24.0**/BSD-3、age **v1.2.0**/BSD-3）+ 本地 `htmx.min.js`（BSD 系，随附 LICENSE）；`go list -m all` 遍历 LICENSE + GPL/LGPL/AGPL 关键词扫描 + `THIRD_PARTY_NOTICES.md` 随包；**降级预案永不引入 CGO**（禁 `mattn/go-sqlite3`），现代 sqlite 缺失时优先切镜像/离线缓存，最坏才换纯 Go KV 且需主理人批准 |

| 项 | 结论 |
|---|---|
| 是否阻塞下一步 | **否**；#5（数据模型）、#6（接口契约）、#7（后端）、#8（前端）可并行开工 |
| 最大风险 | **AR-01 主密钥与数据库必须配对**（丢失/错配 → 历史密文永久不可解，fail-closed 拒绝启动）；**AR-02 无鉴权回环服务被 DNS rebinding / 反向代理绕过**（靠 Host 白名单 + CSRF + 页面/启动警告缓解，风险已显式接受） |
| 严格模式 | 已启用；6 项门禁产物见 §13；涉及登录/权限/凭据/支付的设计一律自动带入安全视角（M1 无登录，但 CSRF/主密钥/口令脱敏按最高等级设计） |

---

## 2. 技术栈选型与替代方案

### 2.1 选型表

| 层 | 选型 | 版本/形态 | 理由 | 替代方案（及不采用原因） |
|---|---|---|---|---|
| 语言/运行时 | **Go** | `go 1.22.5`（ops 实测自包含工具链） | 单文件、零运行时依赖、交叉编译成熟；`net/http` 与 `embed` 为stdlib，无需外部 Web 服务器 | Rust（生态/工期）、C#/.NET（需运行时，违反 AC-01） |
| HTTP 框架 | **Gin** | `github.com/gin-gonic/gin v1.10.0` | 方案 7.1 指定；路由/中间件/参数绑定成熟；MIT | 标准库 `net/http` + Go 1.22 `ServeMux`（**降级预案**，见 §12.5）；Echo/Fiber（无必要） |
| 本地库 | **modernc.org/sqlite** | `v1.29.10` | 纯 Go 无 CGO，`CGO_ENABLED=0` 下可用（ops §6.3 实测 `SELECT 1` PASS）；BSD-3 | `mattn/go-sqlite3`（**禁止**：CGO）；`go.etcd.io/bbolt`（MIT，仅作灾难降级，需改 repository 层） |
| KDF | **`argon2.IDKey`（IDKey 混合变体）** | `golang.org/x/crypto/argon2` `v0.24.0` | 方案 7.1 指定；IDKey 混合变体抗 GPU/侧信道优于 argon2i；BSD-3 | scrypt（x/crypto，性能相近）、PBKDF2（不推荐，抗 GPU 弱） |
| 信封加密 | **filippo.io/age** | `v1.2.0`，Scrypt recipient/identity | 方案 7.1 指定；标准 `age-encryption.org/v1` 格式、随机 fileKey + ChaCha20-Poly1305 认证加密、API 全公开无需自研编码；BSD-3 | X25519 recipient（**M2+ 演进方向**，需 bech32 自编码或 DEK 信封 + meta 表，见 §6.5）；自研 AEAD 信封（**禁止**，安全需人工复核且偏离方案） |
| 前端 | **原生 HTML + html/template + htmx（本地）+ 少量原生 JS** | `htmx.min.js` 随源码分发，`//go:embed` 内嵌 | 方案 7.1 指定；无 npm / 无构建工具 / 无 CDN；服务端渲染天然规避前后端分离的接口漂移；htmx BSD 系 | Vue/React（需构建链，违反单文件）；纯原生 JS fetch（手写 DOM 更新，工期高） |
| 模板引擎 | **Go `html/template`** | stdlib | 自动上下文转义，防 XSS；`ParseFS` 直接吃 `embed.FS`；零依赖 | text/template（**禁止**：无 HTML 转义） |
| 静态资源 | **`embed.FS` + `http.FS`** | stdlib | 编译期内嵌，运行时零文件依赖；`go:embed` 模式不匹配即编译失败 | `go-bindata`/`rice`（额外工具链，违反无构建工具） |
| 配置 | 环境变量（`OOB_` 前缀）+ 少量 flag | stdlib `os.Getenv`/`flag` | 无配置文件落盘（配合「日志不落盘」），便于容器/自动化；fail-closed 校验 | YAML/TOML 配置文件（引入依赖 + 落盘风险） |
| 日志 | stdout 单行结构化 | stdlib `log/slog` | M1 明确不落盘、不接 APM；`slog` 结构化且可自定义 Handler 脱敏 | zap/logrus（额外依赖，无必要） |
| 测试 | `go test` + `net/http/httptest` | stdlib | ops 已验证 `go vet`/`go test` 可用；Gin 可用 httptest 免真实端口 | testify（额外依赖，M1 不必要） |
| 构建 | `scripts/build.sh` / `.ps1` | 自行编排 | 唯一入口强制「同步→构建→vet→test→许可证/外链扫描」 | goreleaser（M6 多架构再引入） |

### 2.2 为什么适合单人/单机全栈、可扩展路径

- **不过度架构**：单体单进程、无微服务、无缓存、无消息队列、无外部服务；分层仅 6 个 `internal` 包，接口清晰但不过度抽象。
- **学习与维护成本**：全部依赖仅 4 个 Go module + 1 个 JS 文件；前端零构建。
- **部署复杂度**：`CGO_ENABLED=0` 静态单文件，拷贝即用。
- **后期可扩展路径**：`internal/keychain` 预留平台密钥链 provider；`internal/web` 用 `http.Handler` 接口隔离 Gin（可降级）；`cred` 密文带 `OOBAGE1` 版本头（未来算法升级/密钥轮换可识别 v2）；`internal/probe` 与 `internal/asset` 分离（M2/M3 复用凭据解密）；`user_version` 版本化迁移（M2+ 加审计表）。
- **明确不推荐**：任何需要 CGO 的组件、任何 CDN/外链、任何前端构建工具、任何把口令/密钥写入配置文件的做法。
- **可能返工点**：若主理人后续决定采用最新生态依赖（ops R4），需升级工具链至 Go 1.26+ 并重跑全部环境验收；本文固定版本策略使该返工成本可控但不为零。

---

## 3. 【拍板 1】go:embed 与前后端目录分工（唯一真源 + 构建期镜像）

### 3.1 问题本质

`//go:embed` 的四条硬规则：① 只能嵌入**声明该指令的 Go 包所在目录及其子目录**内的文件；② 路径不得含 `..`、不得为绝对路径；③ 默认忽略以 `.`/`_` 开头的文件（需 `all:` 前缀）；④ 模式必须至少匹配到一个文件，否则**编译报错**。方案 7.1 要求 `cmd/`、`internal/web`、`internal/asset`、`internal/cred`，而 frontend-engineer 在 `project/frontend/` 写静态资源 —— 两者目录不重叠，必须给出唯一无歧义的镜像关系。

### 3.2 拍板方案（DEC-01）

```
【唯一真源 · 人写】                 【构建期镜像 · GENERATED · 禁止手改】
project/frontend/                  project/backend/internal/web/
├── static/                   ==>  ├── static/        (//go:embed all:static)
│   ├── htmx.min.js                │   ├── htmx.min.js
│   ├── app.js                     │   ├── app.js
│   ├── app.css                    │   ├── app.css
│   └── LICENSES/htmx-LICENSE.txt  │   └── LICENSES/htmx-LICENSE.txt
└── templates/                ==>  └── templates/     (//go:embed all:templates)
    ├── appshell.html                  ├── appshell.html
    └── …（片段模板）                   └── …
              ↑
   project/scripts/sync_static.sh / .ps1   （唯一搬运通道）
```

| 决策项 | 裁定 |
|---|---|
| 唯一真源 | **`project/frontend/`**。frontend-engineer 只写这里；backend-engineer **不得**修改镜像目录任何文件 |
| 镜像目录 | `project/backend/internal/web/static/`、`project/backend/internal/web/templates/`。**纳入 `.gitignore`**、目录内放 `GENERATED.md` 说明「由 sync_static 生成，手改会被覆盖」 |
| 为何不把镜像提交进版本库 | 双份文件必然漂移，破坏唯一真源；且 `go:embed` 模式不匹配即编译失败，可作为「未同步就构建」的强制门禁 |
| 并行不冲突的落地条件 | ① frontend 在 M1 开工前先落**最小可编译骨架**（`appshell.html`、`htmx.min.js`、`app.js`、`app.css` 占位）；② backend 本地先跑一次 `sync_static` 生成镜像即可编译；③ 此后双方各自迭代，backend 每次 `build` 自动重新同步，永远拿到最新真源 |
| 冲突边界 | frontend 写 `project/frontend/**`；backend 写 `project/backend/**`（镜像目录除外）；`project/scripts/**` 由 ops/architect 共同维护；路径零重叠 |

### 3.3 `sync_static` 脚本职责（幂等、可判定、失败非零退出）

1. 校验真源存在且 `static/htmx.min.js`、`static/app.js`、`static/app.css`、`templates/appshell.html`、`static/LICENSES/htmx-LICENSE.txt` 齐全非空；缺一即报错退出。
2. **先清空**镜像两目录（防止真源中已删除的文件残留后被 embed 进二进制），再递归拷贝，保持相对路径结构。
3. **离线门禁扫描**：镜像内所有 `.html/.js/.css` 不得出现 `src=|href=|url(|fetch(` 形式的 `https?://` 外链（D-07）；`app.js` 不得含 `setInterval` / `htmx:load` 自动触发探活（D-08）；模板不得含内联 `<script>`（D-01，统一 `app.js` + `htmx:load` 委托）。命中即失败退出。
4. 生成 `static/asset-manifest.sha256`（逐文件 `路径 sha256`），并对真源与镜像逐文件校验一致；不一致即失败。
5. 打印同步文件数与清单；**连续执行两次结果完全一致（幂等）**。
6. 提供 `sync_static.sh`（Git Bash / CI）与 `sync_static.ps1`（PowerShell）双实现，语义一致。

### 3.4 构建顺序与「干净环境单文件」保证

```
[1] source .tools/goenv.sh（或 . goenv.ps1）        # ops 提供，GOTOOLCHAIN=local / GOPROXY=goproxy.cn / CGO_ENABLED=0
[2] project/scripts/sync_static.sh                   # 真源 → 镜像 + 离线扫描 + 哈希校验（失败即中止）
[3] cd project/backend && go mod tidy               # 仅依赖变更时；禁止 go get -u / @latest
[4] CGO_ENABLED=0 GOTOOLCHAIN=local go build -trimpath -buildvcs=false \
        -ldflags="-s -w -X main.Version=v1.0.0 -X main.BuildTime=<UTC> -X main.Commit=<sha>" \
        -o oob-m1.exe ./cmd/oob-m1
[5] go vet ./...  →  go test ./...                   # AC-28
[6] go version -m oob-m1.exe                        # 判定 CGO_ENABLED=0 / -buildmode=exe / dep 清单
[7] scripts/check_licenses.sh + check_no_cdn.sh     # §12.4 GPL 门禁 + D-07
    （scripts/build.sh 封装以上全部，禁止绕过它直接 go build）
```

**保证机制（四重）**：
- `//go:embed all:static all:templates` 声明于 `internal/web/embed.go`，`var FS embed.FS`；Go 编译器在**编译期**把匹配文件字节写入二进制只读数据段，运行时零文件依赖 → 断网可用（AC-29）。
- 镜像目录缺失/为空 → `go:embed` 模式不匹配 → **编译失败**，不可能产出「缺资源的二进制」。
- 启动自检（§4.3）：`FS.ReadFile("static/htmx.min.js")` 非空、`template.ParseFS(FS,"templates/*.html")` 成功、C-19 常量页可用；任一失败 **fail-closed 拒绝启动**。
- Gin 装配：`sub, _ := fs.Sub(FS, "static"); r.StaticFS("/static", http.FS(sub))`；`r.SetHTMLTemplate(template.Must(template.ParseFS(FS, "templates/*.html")))`（**不得**用 `LoadHTMLGlob`，那是磁盘路径，embed 下失效）。

### 3.5 替代方案（不采用，记录以备演进）

| 方案 | 不采用原因 |
|---|---|
| 直接把 `project/frontend` 作为 Go 包目录（把 go.mod 上移到 project/ 或把前端放 backend 内） | 违反工具包目录规范（前端必须在 `project/frontend/`）、frontend 与 backend 目录耦合、单人或多人协作边界模糊 |
| `//go:embed ../frontend/...` | `go:embed` 禁止 `..`，**技术上不可行** |
| 运行时从磁盘读 `project/frontend`（不 embed） | 违反「单文件干净环境可启动」AC-01 |
| 把镜像目录提交进版本库 | 双份漂移、破坏唯一真源（见 §3.2） |

---

## 4. 整体架构与模块划分 / 数据流

### 4.1 分层架构（文本架构图）

```
┌───────────────────────────── 浏览器（127.0.0.1，唯一合法客户端） ─────────────────────────────┐
│  AppShell：WarningBanner(常驻未认证警告) / ProbeNotice / TopNav / #main                        │
│  固定挂载点（#main 之外）：#form-slot  #dialog-slot  #import-report  #toast-stack   【D-01】  │
│  htmx.min.js + app.js（本地内嵌，htmx:configRequest 注入 CSRF / 双路径解锁 / htmx:load 委托）  │
└───────────────────────────────────────┬────────────────────────────────────────────────────┘
                                        │ HTTP（仅 127.0.0.1:8080；Host 白名单）
┌───────────────────────────────────────▼────────────────────────────────────────────────────┐
│ cmd/oob-m1/main.go   启动编排：config → key → db+migrate → cred 自检 → web 装配 → Listen     │
├───────────────────────────────────────────────────────────────────────────────────────────┤
│ internal/web  （表现层 / 唯一的对外边界）                                                      │
│   middleware：Recovery(C-19 兜底) → 安全响应头 → Host 白名单 → 方法守卫 → CSRF → 结构化日志    │
│   router：E-01~E-19 ｜ render：html/template 片段 / OOB / HX-Trigger / HX-Retarget           │
│   embed.go：embed.FS（static + templates）｜ startup_error.go：C-19 硬编码常量页              │
├───────────────┬───────────────────┬──────────────────┬────────────────────────────────────┤
│ internal/asset│ internal/csv(asset)│ internal/probe    │ internal/cred                       │
│  model/view   │  导入逐行容错/导出 │  TCP DialTimeout  │  key（主密钥加载/自检）              │
│  validate Vxx │  公式注入转义      │  2s / 并发 16     │  cipher（OOBAGE1 信封）             │
│  service 编排 │  报告脱敏         │  IP 字面量白名单  │  【唯一持有主密钥与明文口令的包】     │
├───────────────┴───────────────────┴──────────────────┴────────────────────────────────────┤
│ internal/store  sql.DB（modernc sqlite，单连接，显式列白名单投影，参数化查询，禁止 SELECT *）  │
│ internal/config 环境变量解析 / 冻结项校验 ｜ internal/keychain 平台密钥链 provider（可选）     │
└───────────────────────────────────────┬───────────────────────────────────────────────────┘
                                        ▼
                        oob-m1.db（0600，与可执行文件同目录；密文入库）
```

### 4.2 模块职责与依赖方向

| 包 | 职责 | 允许依赖 | 禁止 |
|---|---|---|---|
| `cmd/oob-m1` | 唯一 main；启动顺序编排、退出码、`--check` 预检、`-X` 版本变量 | config/cred/store/web | 业务逻辑 |
| `internal/config` | 环境变量/flag、默认值、冻结项校验（`OOB_ADDR` 不可覆盖）、fail-closed | stdlib | 读取密钥内容 |
| `internal/keychain` | 平台密钥链 provider 接口与平台实现（M1 可选） | stdlib（+ 平台 API） | CGO、外部命令 |
| `internal/cred` | 主密钥加载（优先级）、argon2.IDKey + age 加解密、启动解密自检 | config/keychain/x-crypto/age | 把密钥/明文/密文输出到日志、DB 之外、CSV、API、错误、health、堆栈 |
| `internal/store` | sql.Open、0600、PRAGMA、`user_version` 迁移、参数化 CRUD/筛选/分页/统计 | database/sql + modernc driver | `SELECT *` 直接对外映射、拼接 SQL、缓存密文 |
| `internal/asset` | Asset / **AssetView（对外白名单模型，含 `has_credential`，绝不含口令字段）**、V-01~V-12 校验、业务编排、CSV、只读字段忽略 | store/cred | 把 `password_enc` 放进任何 ViewModel |
| `internal/probe` | 仅手动触发的 TCP 连通性探测、三态写回 | store | 协议握手、认证、解密凭据、域名/命令拼接、定时器 |
| `internal/web` | 路由、中间件、CSRF、模板渲染、片段/OOB/Toast、C-19、embed | asset/probe/cred(仅自检状态)/config/gin | 内联 script、GET 写、在片段里输出口令字段 |
| `project/frontend` | HTML 模板 + CSS/JS/htmx 唯一真源 | — | CDN 外链、构建工具、内联 script |

**依赖方向铁律**：`web → asset/probe → store/cred`，**单向**；`cred` 不反向依赖 `web`/`asset`；`store` 不认识 `age`/口令语义（只把 `password_enc` 当不透明 TEXT）。

### 4.3 四条关键数据流

1. **启动**：`config` 解析 → `cred.LoadMasterKey`（env > keychain > ephemeral(受 A-02 约束) > fail-closed）→ `store.Open`（0600 / PRAGMA / 迁移）→ `cred.StartupSelfCheck`（取库中任一 `password_enc` 非空记录走一遍解密；成功=匹配，失败=拒绝启动 T-21，**不删不改任何密文**；空库且 ephemeral 时按 A-02 判定）→ `web.New`（embed 自检 + 模板 ParseFS + CSRF token 生成）→ 打印固定未认证警告 → `net.Listen("tcp","127.0.0.1:8080")` → Serve。
2. **新增/编辑资产（含口令）**：POST → Host/方法/CSRF 中间件 → `asset.Validate`（V-01~V-12，静默忽略只读字段 V-12）→ `bmc_ip` 唯一键检查 → `cred.Encrypt`（仅内存明文，**仅密文入库**）→ 事务提交 → 200 + 表格片段 + OOB Toast（`HX-Trigger`）；校验失败 → **200 + 带字段级错误的表单片段**（口令框恒空、非口令字段回填、重新下发 token）。
3. **CSV 导入**：POST multipart（内存解析、**不落临时文件**）→ 文件级校验（大小/行数/表头/BOM/字段数）→ 逐行：`Validate` → `skip/update` 幂等（首行胜出）→ 逐行加密入库（逐行容错）→ 报告 `{line, reasonCode}`（**不含任何字段值**）。导出：固定 14 列、UTF-8 BOM、公式注入转义、**隐藏 `<form method=post>` 原生提交**、`Content-Disposition: attachment`、**不含 `password`/`password_enc`**。
4. **探活**：仅 `click → hx-post`（禁定时器/自动触发）→ V-02 IP 字面量白名单 → `port` 空则按协议推导（Redfish 443 / IPMI 623，**不回写**）→ `net.DialTimeout` 2s、并发上限 16、失败隔离 → 写回 `probe_status`/`last_probe_at` → 三态（颜色+文字+图标三重编码）+ IPMI「仅供参考」。

### 4.4 部署拓扑

单机单进程：`oob-m1.exe`（含全部静态资源）+ 运行期自动生成 `oob-m1.db`。无反向代理、无容器编排、无网关、无外部服务。**明确禁止**部署到共享/生产网络（写入启动日志、页面常驻条、M7 用户手册）。

---

## 5. 完整目录结构规范（到文件级）

```
E:/WorkBuddy/2026-11-11-22-17-40/
├── .tools/                                   【ops 提供，不入库、不交付】Go 1.22.5 + 缓存 + goenv.*
└── project/                                  【唯一交付源】
    ├── backend/                              Go module 根（go.mod 在此）
    │   ├── go.mod                            module oob-m1 ; go 1.22.5 ; 4 个固定直接依赖
    │   ├── go.sum                            提交，禁止手工编辑
    │   ├── cmd/
    │   │   └── oob-m1/
    │   │       ├── main.go                   启动编排 / 退出码 / --check 预检 / flag
    │   │       ├── version.go                -X 注入 Version / BuildTime / Commit（禁止注入密钥）
    │   │       └── main_test.go
    │   └── internal/
    │       ├── config/config.go, config_test.go
    │       ├── keychain/keychain.go, keychain_windows.go, keychain_unix.go, keychain_stub.go
    │       ├── cred/
    │       │   ├── key.go                    主密钥优先级 / Base64 32B 校验 / ephemeral / fail-closed
    │       │   ├── cipher.go                 OOBAGE1 信封 + argon2.IDKey + age 加解密
    │       │   ├── startup_check.go          启动时密文解密自检
    │       │   ├── cipher_test.go            往返 / 两次不同 / 篡改 / 错密钥 / 版本头 / 自检
    │       │   └── key_test.go
    │       ├── store/
    │       │   ├── db.go                    sql.Open / 0600 / PRAGMA / MaxOpenConns(1)
    │       │   ├── migrate.go               user_version 版本化 DDL（SQL 由 #5 提供）
    │       │   ├── asset_repo.go            CRUD / 筛选 / 分页 / 统计（显式列白名单，参数化）
    │       │   └── db_test.go
    │       ├── asset/
    │       │   ├── model.go                 Asset / AssetView（has_credential 派生）
    │       │   ├── validate.go              V-01~V-12 / 只读字段静默忽略 / IP 字面量白名单
    │       │   ├── service.go               业务编排（唯一键 / 凭据加密调用 / 事务）
    │       │   ├── csv.go                   导入逐行容错 / 导出固定列 / 公式注入转义 / 报告脱敏
    │       │   ├── validate_test.go
    │       │   └── csv_test.go
    │       ├── probe/probe.go, probe_test.go
    │       └── web/
    │           ├── embed.go                 //go:embed all:static all:templates → embed.FS
    │           ├── static/                 【GENERATED / .gitignore】sync_static 生成
    │           │   ├── GENERATED.md
    │           │   ├── htmx.min.js
    │           │   ├── app.js
    │           │   ├── app.css
    │           │   ├── asset-manifest.sha256
    │           │   └── LICENSES/htmx-LICENSE.txt
    │           ├── templates/              【GENERATED / .gitignore】
    │           │   ├── GENERATED.md
    │           │   ├── appshell.html        WarningBanner / ProbeNotice / TopNav / #main / 4 个固定挂载点 / csrf meta
    │           │   ├── dashboard.html       P-01
    │           │   ├── asset_table.html     E-05（筛选唯一数据源）
    │           │   ├── asset_form.html      P-03（新增/编辑共用；password 恒空）
    │           │   ├── delete_confirm.html  P-05
    │           │   ├── import.html          P-04（multipart + csrf 隐藏字段）
    │           │   ├── import_report.html   导入结果报告（仅行号+原因编码）
    │           │   ├── filter_options.html  E-06
    │           │   ├── probe_badge.html     三态 + 三重编码
    │           │   └── toast.html           E-18 / OOB
    │           ├── router.go                E-01~E-19 注册 / StaticFS / SetHTMLTemplate
    │           ├── middleware.go            Recovery / 安全响应头 / Host / 方法 / CSRF / 日志
    │           ├── csrf.go                  token 生成 / 注入 / 常量时间校验
    │           ├── render.go                片段渲染 / OOB / HX-Trigger / HX-Retarget / ViewModel
    │           ├── startup_error.go         C-19：Go 常量 HTML（内联最小 CSS，零外部引用）
    │           ├── handler_page.go          GET 整页与片段：E-01~E-08 / E-11 / E-13
    │           ├── handler_write.go         POST：E-09 / E-10 / E-12
    │           ├── handler_csv.go           POST：E-14 导入 / E-15 导出
    │           ├── handler_probe.go         POST：E-16 / E-17
    │           ├── handler_health.go        GET：E-19 /health（JSON 白名单）
    │           └── web_test.go              CSRF 403 / Host 拒绝 / GET 写 405 / 片段边界 / 脱敏
    ├── frontend/                            【唯一真源】frontend-engineer 唯一写入目录
    │   ├── static/  htmx.min.js, app.js, app.css, LICENSES/htmx-LICENSE.txt
    │   ├── templates/ （与 backend 镜像同名同构）
    │   └── README.md                        真源声明 / 命名 / 禁 CDN / ViewModel 字段契约
    ├── sql/
    │   ├── database.sql                     #5 交付：DDL + 约束 + 索引 + user_version
    │   ├── migrations/                     版本化迁移 SQL + 成对回滚 SQL
    │   └── README.md                       备份 / 回滚 / **数据库与主密钥必须配对回退**
    ├── scripts/
    │   ├── sync_static.sh / .ps1            真源→镜像 / 离线扫描 / 哈希校验（§3.3）
    │   ├── build.sh / .ps1                 唯一构建入口（§3.4）
    │   ├── check_licenses.sh                go list -m all + LICENSE 扫描 + GPL 门禁
    │   └── check_no_cdn.sh                  D-07 外链扫描
    ├── tests/                               #9 集成 / E2E 用例与脚本
    ├── docs/                                00 / 01 / 02 / 03（本文）/ 05_api（#6）
    ├── THIRD_PARTY_NOTICES.md               所有 Go 依赖 + 资源文件许可证随附清单
    ├── .env.example                         仅变量名与占位说明，**无任何真实密钥/口令**
    ├── .gitignore                           忽略 .tools/、镜像目录、*.db*、*.exe、日志、build 产物
    ├── README.md
    └── START_HERE.md
```

**命名规则**：Go 包全小写单数；模板文件 `snake_case.html`；片段根元素 id 与模板用途一致；环境变量统一 `OOB_` 前缀；端点路径与 E-01~E-19 一一对应（不得自造路径）。

---

## 6. 【拍板 2】凭据加密的可落地实现

### 6.1 组合方式（DEC-02，唯一无歧义）

> **argon2.IDKey 从 32B 主密钥 + 每凭据独立随机 salt 派生 32B KEK → base64 作 passphrase → age Scrypt recipient 信封加密 → 外层 `OOBAGE1` 版本化容器存入 `password_enc`。**

采用 age **Scrypt(passphrase) recipient/identity** 模式，而非 X25519 recipient/identity 模式。理由：X25519 模式需要从主密钥确定性构造 `AGE-SECRET-KEY-1…` Bech32 私钥字符串，而 `filippo.io/age` **未导出**从 raw 32B 构造 identity 的公开 API（只有 `GenerateX25519Identity()` 随机生成与 `ParseX25519Identity(string)` 解析），自研 bech32 编码会增加出错面与复核成本；Scrypt 模式 API 全公开、零自研编码，且 age 内部每次加密自带**随机 16B salt + 随机 fileKey + ChaCha20-Poly1305 随机 nonce**，天然满足「同明文两次密文不同」。

### 6.2 精确算法与参数

| 项 | 值 | 说明 |
|---|---|---|
| 主密钥 | `OOB_MASTER_KEY` = Base64(32 字节) | 加载后校验解码长度恰为 32B，否则 fail-closed；仅存 `cred` 包内存 |
| 每凭据 salt | `crypto/rand.Read(16)` | **每条凭据独立**，新增/编辑填新口令/导入每行都重新生成 |
| KDF | `argon2.IDKey(masterKey[0:32], salt16, time=1, memory=8*1024 /*8 MiB*/, threads=1, keyLen=32)` | **`argon2.IDKey`（IDKey 混合变体）**；参数见 §6.3 理由 |
| passphrase | `base64.StdEncoding.EncodeToString(kek32)` | 44 字符高熵 ASCII，不是人记口令 |
| age recipient | `r, _ := age.NewScryptRecipient(passphrase); r.SetWorkFactor(1)` | **必须显式下调 workFactor**，见 §6.3 |
| age identity | `age.NewScryptIdentity(passphrase)`；建议 `SetMaxWorkFactor(2)` 防恶意密文 DoS | 解密侧 |
| 加密 | `w, _ := age.Encrypt(&buf, r); w.Write(plaintext); w.Close()` | age 自带 `age-encryption.org/v1` 头、随机 fileKey、认证标签 |
| 解密 | `rd, _ := age.Decrypt(bytes.NewReader(ct), identity); io.ReadAll(rd)` | 任何错误 → 通用脱敏失败，不区分原因对外 |

**密文容器格式（存入 `password_enc` TEXT，单行 ASCII）**

```
OOBAGE1:<base64url(salt16)>:<base64url(age_ciphertext_binary)>
   ▲        ▲                    ▲
  版本标识  每凭据独立 salt      age 标准二进制密文（自带 age-encryption.org/v1 头）
```

- `OOBAGE1` = magic + 主版本 1（**密文自带版本标识**）；解析时按 `:` 切 3 段，校验 magic，未知版本 → 明确报错（拒绝当作 v1 处理，为 M2+ 算法升级/密钥轮换预留识别能力）。
- 加密参数（t/m/p/keyLen、age workFactor）**写死为编译期常量，不暴露环境变量**；v1 隐含该组参数，未来 v2 可改参数并靠版本头区分，避免「同一库中不同记录参数不一致」或「改配置导致历史密文不可解」。
- `password_enc` 为 TEXT；**空串/NULL = 未设置凭据**；派生只读标记 `has_credential = (password_enc != '')`，**非入库字段**。

### 6.3 关键工程判断（为什么要这样定参数）

1. **主密钥是 256 位高熵随机值，不是人记口令**。argon2.IDKey 在此的真实职责是「**域分离 + 每凭据独立密钥派生**」，而非「抗离线字典攻击」。因此无需 RFC 9106 的 2GiB / t=3 高成本参数。
2. **CSV 批量导入上限 10000 行**（BR-11）。若采用常见的 `m=64MiB, t=3, p=4`，单行加密约 100ms+，全量导入将达 1000 秒级，属不可接受的性能陷阱；若采用 age 默认 `workFactor=18`（约 1s/次）更会是 10000 秒级灾难。**本方案 `t=1 / m=8MiB / p=1` + `SetWorkFactor(1)`** 使单次加密为毫秒级，逐行导入可控（导入时串行或并发上限受控，避免 argon2 内存叠加）。
3. 安全强度由「主密钥熵 + 每凭据独立 salt + age 的 AEAD 认证加密」共同保证；`SetWorkFactor(1)` 不削弱整体强度（scrypt 在此只是 age 的格式契约，不承担抗爆破职责）。
4. **若未来主密钥来源改为可记忆口令**，必须上调 argon2 参数并重新评估导入性能，同时 bump 版本头为 `OOBAGE2` —— 已列入 §14 待确认项与风险清单 AR-05。

### 6.4 自检、失败处理与许可证

- **启动自检（A-03）**：`SELECT password_enc FROM assets WHERE password_enc <> '' LIMIT 1` → 用当前主密钥 + 该密文的 salt 走完整解密流程；成功=匹配；任何失败（`NoIdentityMatchError` / 格式错 / 版本未知）= **拒绝启动，打印 T-21，不删不改任何密文、不落任何明文**。空库且 `OOB_ALLOW_EPHEMERAL_KEY=1` 时按 A-02：库中存在历史密文即拒绝启动。
- **加密失败**（随机数源失败 / argon2 参数异常 / age 写失败）：整条不入库、事务回滚、口令字段清空、**通用脱敏 T-22 日志**（`code=E-CRYPTO`，不含任何值）。
- **解密失败**（M1 仅自检与 M2+ 内部使用）：不回显密文/明文/输入值；不写入日志。
- **明文生命周期**：仅存在于请求处理内存；`AssetView` 与所有模板数据**不承载** `password` 字段；导入明文一次性内存处理，不写临时文件/日志/报告；函数返回前用 `clear()`（Go 1.21+）清零明文与 KEK 缓冲。
- **age 许可证结论**：`filippo.io/age v1.2.0` 上游 LICENSE 为 **BSD 3-Clause**（源码头 `Use of this source code is governed by a BSD-style license`，ops §6.4 实测读取 LICENSE 判定 BSD-3），其依赖 `golang.org/x/crypto`（BSD-3）、`filippo.io/edwards25519`（BSD-3）同为宽松许可。**符合 MIT/BSD/Apache 红线，无 GPL 静态链接**。

### 6.5 替代方案（M2+ 演进，非 M1）

| 方案 | 说明 | 何时启用 |
|---|---|---|
| **X25519 + DEK 信封** | 启动时用主密钥解密库中 `meta(age_identity_enc)` 得到一个随机生成的 X25519 identity；每条凭据 `age.Encrypt(w, identity.Recipient())`，argon2 只在启动一次，CSV 批量性能最佳，且空库也能自检 | M2+ 需要密钥轮换/多收件人/大批量导入性能优化时；需新增 meta 表并偏离 PRD BR-01「每凭据 argon2」文字，故 M1 不采用 |
| 多 recipient / 密钥轮换 | 版本头 `OOBAGE2` + recipient 列表，支持旧密钥解密、新密钥重加密 | 主理人明确要做轮换时（M1 冻结不做） |
| 自研 AEAD 信封 | 禁止（偏离方案 7.1 且需人工密码学复核） | 永不 |

---

## 7. 【拍板 3】CSRF 与 htmx 交互规范

### 7.1 token 模型（DEC-03）

| 项 | 裁定 |
|---|---|
| 生成 | 进程启动时 `crypto/rand` 32 字节 → `base64.RawURLEncoding` → 存 `internal/web` 内存（`sync.RWMutex` 保护） |
| 作用域 | **进程级单 token**，生命周期内**不轮换**；进程重启即失效（旧页面提交返回 403 + T-11「请刷新页面后重试」，语义自洽） |
| 为何不 per-session / 不每请求轮换 | M1 无登录、无 session、无 cookie 基础设施；且 htmx 页面同时存在多个含表单片段（form-slot / dialog-slot / import panel），轮换会导致并发片段持有不同 token 而互相失效 |
| 存储 | **仅内存**；不写 DB/日志/CSV/API/health；不作为 Cookie（避免引入会话与 SameSite 复杂度） |
| 校验原语 | `crypto/subtle.ConstantTimeCompare`（stdlib，无新增依赖） |

### 7.2 下发 / 注入 / 校验三段式

1. **下发**（D-02 ①②）
   - AppShell `<meta name="csrf-token" content="{{.CSRFToken}}">`（每次整页输出）；
   - **每个**写表单含 `<input type="hidden" name="csrf_token" value="{{.CSRFToken}}">`：新增/编辑表单、删除确认表单、导入表单、**导出隐藏表单**；
   - `render.go` 的 ViewModel 基类统一带 `.CSRFToken`，任何渲染表单的片段必填。
2. **注入**（D-02 ③）：`app.js` 在 `htmx:configRequest` 中对所有 `method ∉ {GET,HEAD,OPTIONS}` 统一 `xhr.setRequestHeader('X-CSRF-Token', tokenFromMeta)`；token 只从 meta 读取，**禁止硬编码**。
3. **校验**（D-02 ④）：`middleware.go` 对所有非 GET/HEAD/OPTIONS 请求：
   - 取 `X-CSRF-Token` 头（优先）；为空则回退取表单字段 `csrf_token`（**multipart 导入与原生表单导出必需**）；
   - 与内存 token 常量时间比对；
   - **失败 → 403，不进入任何业务逻辑、不产生数据变更、不刷新 token、不回显输入值**。

> **高见远要点（双通道的必要性）**：D-04 规定导出用**隐藏 `<form method="post">` 原生提交**，它**不经过 htmx**，因此 `htmx:configRequest` 不会为它注入头 —— 若后端只校验 header，导出必然 403。故定死「**头优先 + 表单隐藏字段兜底**」双通道。同理 multipart 导入建议两者都带（头由 htmx 注入 + 表单隐藏字段）。

### 7.3 403 行为与 D-05 定死（接口规范的关键裁决）

| 场景 | HTTP | 响应体 | htmx 响应头 | 前端配合 |
|---|---|---|---|---|
| **业务校验失败**（V-01~V-12 / T-01~T-10、唯一键冲突 T-03、导入逐行失败 T-30~T-36、CSV 文件级超限） | **200** | 带字段级错误的**表单片段**（根 `#form-slot`）或**导入报告片段**（根 `#import-report`）；口令框恒空、非口令字段回填、**重新下发 csrf_token** | `HX-Retarget: #form-slot` / `#import-report`，`HX-Reswap: innerHTML` | 无需特殊处理，htmx 默认 swap 200 |
| **CSRF 失败** | **403** | 最小 Toast 片段（通用 T-11，不含输入值） | `HX-Retarget: #toast-stack`、`HX-Reswap: beforeend` | `htmx:responseError` 兜底提示 T-11 + 解锁（D-03 双路径） |
| **非法 Host / 方法不允许（GET 写）** | **400 / 405（或 403）** | 最小错误片段 | `HX-Retarget: #toast-stack` | 同上 |
| **未预期内部错误** | **500** | C-19 级脱敏错误页 / Toast（T-22） | `HX-Retarget` + `HX-Trigger` | 同上 |
| **成功写** | **200** | 目标片段（表格/表单/报告）+ OOB Toast（`HX-Trigger`） | 默认 | — |
| **/health** | 200 | JSON（白名单） | — | — |

**铁律（D-05）**：
- **业务校验失败绝不返回 4xx**（htmx 默认不 swap 4xx，会静默无反应）；统一 **200 + 带错误的片段**。
- 只有「安全边界失败（CSRF / Host / 方法）」与「系统级失败」才用 4xx/5xx，且必须挂 `HX-Retarget` + 前端 `htmx:responseError` 双路径保证有反馈。
- 片段内**禁止**内联 `<script>`（D-01）；错误文案由服务端渲染，**不插值用户输入值**（D-06 / BR-09）；失败行报告数据结构只含 `{line, reasonCode}`。
- **token 重下发时机**：凡服务端渲染任何含表单或写按钮的片段（E-07/E-08/E-11/E-13、校验失败重渲染、OOB 刷新的表单）都重新输出 `.CSRFToken` 隐藏字段；AppShell 每次整页输出 meta。M1 因 token 稳定，「重下发」= **重新输出同一个当前 token**（满足 D-02 ⑤ 的可实现语义）；若未来引入 per-session 轮换，此处改为下发新值（预留扩展点）。

### 7.4 防重复提交（D-03，前后端双保险）

- 前端：`htmx:beforeRequest` 上锁（按钮 `disabled` + `aria-busy` + 「处理中…」）；`htmx:afterRequest` **与** `htmx:responseError` **双路径无条件解锁**（覆盖 4xx/5xx 与网络异常）。
- 后端：`bmc_ip` 唯一约束兜底并发重复（BR-04/BR-17）；导入 `skip` 幂等（BR-12，首行胜出）；批量探活进行中禁止重复触发（T-41）。
- M1 **不引入** `Idempotency-Key` 头：幂等由业务唯一键 + 事务 + 前端锁共同保证，符合最小可用。

---

## 8. 环境规划与配置项表

### 8.1 环境划分

| 环境 | 用途 | 主密钥来源 | 说明 |
|---|---|---|---|
| **dev（本机开发）** | #7/#8 编码与联调 | `OOB_MASTER_KEY`（会话级设置）或 `OOB_ALLOW_EPHEMERAL_KEY=1`（空库） | 严禁把真实密钥写进 `.env.example`/代码/测试；`GIN_MODE=debug` 仍禁止输出请求体 |
| **verify（QA 验收 / 干净环境冒烟）** | #9 执行 AC-01~AC-33 | 每次验收临时生成、用完即弃 | 空目录仅拷 1 个 exe；断网；密钥通过环境变量注入 |
| **release（交付态）** | 单文件拷贝到用户本机 | 用户自行配置 `OOB_MASTER_KEY` 或本机密钥链 | 无配置文件落盘；启动失败 fail-closed + T-20 指引 |
| **staging / prod** | **M1 不存在** | — | M1 为本地单机工具，无共享环境；明确禁止部署到共享/生产网络 |

### 8.2 运行期配置项表

| 变量 | 默认值 | 必填 | 敏感 | 说明 |
|---|---|---|---|---|
| `OOB_MASTER_KEY` | 无 | 见 A-02 | **是** | Base64(32B)。优先级 ①。**绝不写入 DB/日志/CSV/API/错误/health/堆栈/示例配置** |
| `OOB_KEYCHAIN_SERVICE` | `oob-m1` | 否 | 否 | 本机密钥链条目名（优先级 ②），`internal/keychain` 使用 |
| `OOB_ALLOW_EPHEMERAL_KEY` | `0` | 否 | 否 | `1` = 仅内存临时密钥、重启失效；**库中已有密文时仍拒绝启动**（A-02）；开启时打印醒目警告 |
| `OOB_DB_PATH` | `<可执行文件同目录>/oob-m1.db` | 否 | 否 | 绝对路径覆盖；用 `os.Executable()` 定位，保证拷贝即用 |
| `OOB_ADDR` | `127.0.0.1:8080` | — | 否 | **冻结常量，不可被配置覆盖**；M1 不实现 `--allow-remote`；出现该 flag 视为未知参数 → 报错退出 |
| `OOB_ALLOWED_HOSTS` | `127.0.0.1:8080,localhost:8080,[::1]:8080` | 否 | 否 | Host 头白名单（含端口精确匹配），防 DNS rebinding |
| `OOB_LOG_LEVEL` | `info` | 否 | 否 | `debug` 时仍强制脱敏 §11.2 清单 |
| `OOB_LOG_FORMAT` | `text` | 否 | 否 | stdout 单行 `key=value`；不落盘 |
| `OOB_PROBE_TIMEOUT` | `2s` | 否 | 否 | TCP DialTimeout（A-06 冻结 2s，配置仅允许 <=2s） |
| `OOB_PROBE_CONCURRENCY` | `16` | 否 | 否 | 并发上限（A-06 冻结 16，配置仅允许 <=16） |
| `OOB_CSV_MAX_BYTES` | `5242880`（5 MB） | 否 | 否 | BR-11 上限 |
| `OOB_CSV_MAX_ROWS` | `10000` | 否 | 否 | BR-11 上限 |
| `GIN_MODE` | `release` | 否 | 否 | 生产默认；禁止 debug 模式输出请求体 |

**加密参数为编译期常量，不进配置表**（见 §6.2）。所有冻结项在 `config.go` 启动时校验：若检测到试图覆盖 `OOB_ADDR`、探活超时/并发超过冻结上限，直接 fail-closed 退出。

### 8.3 构建期环境变量（ops `00_env_setup.md` §2.3 实测生效，本文固化）

> **主理人补充裁定（ops 任务 #1 已实测完成）**：下表环境变量为**实测生效值**，#7/#9 直接复用，不得改用 `@latest` 或升级工具链。

| 变量 | 取值 | 作用 / 为何必须 |
|---|---|---|
| `GOROOT` | `.tools/go`（实测 `go1.22.5 windows/amd64`） | 自包含工具链，不依赖系统 Go；配合 `GOTOOLCHAIN=local` 锁死版本 |
| `PATH` | 追加 `$GOROOT/bin`（Git Bash 用 `/e/...` POSIX 形式） | 保证 `go` 指向自包含工具链 |
| `GOPROXY` | `https://goproxy.cn,direct` | 国内可达代理，实测 4/4 依赖可拉取 |
| `GOSUMDB` | `sum.golang.google.cn` | 校验和数据库，保 `go.sum` 完整性 |
| `GOTOOLCHAIN` | `local` | **关键**：禁止自动下载更高版本工具链（见 §12.1.1 根因） |
| `CGO_ENABLED` | `0` | 纯 Go 静态编译，无 CGO、无外部 `.dll/.so`（AC-01/02） |
| `GOMODCACHE` | `.tools/gomodcache` | 依赖缓存收敛到 `.tools/`，删除即完全回滚、不污染用户目录 |
| `GOCACHE` | `.tools/gocache` | 构建缓存收敛到 `.tools/` |

**禁止项**：`go get -u` / `@latest` / 手工编辑 `go.sum` / 引入 CGO 版 `mattn/go-sqlite3`。

---

## 9. 认证与访问边界 / 权限模型

### 9.1 认证与会话（A-01）

**M1 不构成任何身份鉴别与授权能力**：无账号、无登录、无 Session、无 Token、无 Cookie、无 RBAC。唯一主体为「**本机操作者**」（在本机启动程序并通过本机浏览器访问 `127.0.0.1` 的人）。此边界必须同时写入**启动日志、页面常驻 WarningBanner、M7 用户手册**三处。

**六项缓解（BR-15）**：

| # | 控制点 | 落地位置 |
|---|---|---|
| 1 | 仅 `net.Listen("tcp","127.0.0.1:8080")`，禁止 `0.0.0.0` | `main.go`（AC-30） |
| 2 | Host 头白名单（含端口精确匹配），非法 Host 入口层拒绝、不进业务逻辑 | `middleware.go`（AC-22，防 DNS rebinding） |
| 3 | 启动打印固定未认证警告「未启用认证，仅限本机可信环境使用」 | `main.go` stdout（AC-30） |
| 4 | 页面常驻警告条，任何断点下不隐藏 | `appshell.html` WarningBanner（AC-33 / D-09） |
| 5 | 全部写操作 POST + CSRF Token 强校验 | `router.go` + `middleware.go`（AC-20/21） |
| 6 | 探活目标仅 IP 字面量白名单，防 SSRF/命令注入 | `probe.go`（BR-14 / V-02） |

**明确禁止**：`--allow-remote`（AC-31 由「未知参数 → 报错退出 + 风险提示」等价满足）、非回环绑定、反向代理暴露、任何形式的远程访问。

> **安全视角自动带入**：本设计涉及凭据、口令、访问控制边界与「未来 M2 登录」，已在严格模式下按最高等级设计；若 M2 引入登录/权限/支付，必须重新走 `HARD_GATES.md` 全套门禁并复核本文 §9/§12。

### 9.2 权限模型与数据范围（M1 无 RBAC，但边界写清）

| 主体 | 允许 | 拒绝 |
|---|---|---|
| 本机操作者（回环 + 合法 Host + 合法 CSRF） | 资产 CRUD、搜索筛选、CSV 导入/导出、触发探活、查看仪表盘；本机资产库**全量**数据 | 读取口令明文 / 密文 / 主密钥；篡改只读字段（V-12 静默忽略）；GET 触发写；导出/URL/日志携带口令 |
| 非本机 / 非法 Host / 缺或错 CSRF / GET 写 | 无 | 全部（入口层拒绝） |
| 系统进程（`internal/cred`） | 读取主密钥、加解密凭据、读写本地库 | 把主密钥/明文/密文输出到任何持久化介质、日志或对外通道 |

- **数据范围**：单库单租户，**无数据隔离**；无「他人数据」概念，因此无 ID 枚举越权问题。
- **M1 的「权限」等价物 = 只读字段保护（V-12 / BR-19）**：`id`、`created_at`、`updated_at`、`probe_status`、`last_probe_at`、`password_enc` 出现在写请求中一律**静默忽略**，不报错、不覆盖。
- **单向凭据**：口令「只写不可读」，仅暴露派生标记 `has_credential`；编辑态口令框恒空（「留空表示不修改」）；**M1 无「清空口令」入口**。
- **预留扩展点**：`internal/keychain`、`user_version` 迁移、`http.Handler` 隔离、密文版本头；M2+ 引入登录/RBAC/审计时复用，不在 M1 提前实现。

---

## 10. 接口规范（统一返回体 / 状态码 / 错误码 / htmx 片段约定）

> 本节为**接口规范**；逐端点完整请求/响应体由任务 #6「M1 接口契约」承接，输入摘要见 §15。

### 10.1 三类统一返回体（M1 不是 JSON REST API）

| 类型 | Content-Type | 适用 | 约定 |
|---|---|---|---|
| **HTML 整页 / 片段** | `text/html; charset=utf-8` | E-01~E-18 | 每片段**有且仅有一个根元素**且带稳定 `id`；服务端渲染，前端不做业务校验结论 |
| **JSON** | `application/json; charset=utf-8` | 仅 E-19 `/health` | 白名单字段（§11.4），不含任何敏感值 |
| **CSV 下载** | `text/csv; charset=utf-8` + `Content-Disposition: attachment` | 仅 E-15 导出 | 固定 14 列、UTF-8 BOM、公式注入转义、**不走 htmx swap** |

**统一响应头（所有响应）**：`X-Content-Type-Options: nosniff`、`Referrer-Policy: no-referrer`、`Cache-Control: no-store`（含 CSRF token 的页面**必须禁缓存**）、`X-Frame-Options: DENY`、`Content-Security-Policy: default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; img-src 'self' data:; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'`（`style-src 'unsafe-inline'` 仅为 C-19 内联最小 CSS；因 D-01 禁止片段内联 script，`script-src 'self'` 可行，#8 需实测确认 htmx 版本是否需要放宽）。

**统一错误码体系**：对外只暴露 PRD 的 **T-xx 文案**（如 T-03「该 BMC IP 已存在」、T-11、T-22）；内部日志用稳定 `code`（`E-VALIDATION` / `E-CSRF` / `E-HOST` / `E-METHOD` / `E-CRYPTO` / `E-DB` / `E-CSV` / `E-PROBE` / `E-INTERNAL`）；**错误文案模板化，不插值任何用户输入值**（BR-09 / D-06）；导入报告只含 `{line, reasonCode}`。JSON 错误（仅 /health 与极少数非 htmx 请求）：`{"code":"E-INTERNAL","message":"<通用脱敏文案>"}`，**不含 request body / 堆栈 / 字段值**。

### 10.2 状态码矩阵

| 码 | 语义 | 触发 |
|---|---|---|
| 200 | 成功 / **业务校验失败（带错误片段）** | 所有正常 GET 片段、成功写、V-xx 失败、唯一键冲突、导入逐行/文件级失败（报告片段） |
| 400 | 入口层参数/Host 非法 | 非法 Host 头、畸形请求（入口层，不进业务） |
| 403 | CSRF 校验失败 | 缺/错 token；**不产生任何数据变更**（AC-21） |
| 404 | 资源不存在 | 编辑/删除/探活目标 id 不存在 → T-12（按 D-05 用 200 + 片段承载，视 htmx 目标而定） |
| 405 | 方法不允许 | 对写端点直接发 GET（AC-20） |
| 500 | 未预期内部错误 | Recovery 兜底 → C-19 级脱敏页 + T-22 |
| 503 | 服务未就绪 | 启动自检未通过时**不监听**，故 M1 运行期不产生 503 |

### 10.3 横切约定

- **片段边界（D-01 / UI §1.4）**：`#form-slot`、`#dialog-slot`、`#import-report`、`#toast-stack` **必须置于 AppShell 中 `#main` 之外**；主内容替换只针对 `#main`；默认 `innerHTML`；OOB 仅用于一次请求连带刷新统计卡/筛选项/Toast/状态列，禁止承载主内容；片段禁止 `<html>/<head>/<body>`、禁止重复引入 CSS/JS、禁止内联 `<script>`（统一 `app.js` 监听 `htmx:load` 委托）。
- **写操作全部 POST**（E-09/E-10/E-12/E-14/E-15/E-16/E-17）；禁止 `/assets/delete?id=…` 之类 GET 写链接；删除/探活入口是 `<button hx-post>` 而非 `<a href>`。
- **导出（D-04）**：隐藏 `<form method="post">` 原生提交，带 `csrf_token` 隐藏字段 + 当前筛选参数；**禁止**改成 `<a href>` GET 或 `hx-post`。
- **幂等键规则**：M1 无 `Idempotency-Key`；采用**业务唯一键幂等**（`bmc_ip` DB 唯一约束 + 导入 `skip` 首行胜出 + 前端双路径锁 + 后端事务）。
- **文件上传规则**：`multipart/form-data`，字段名 `file`，`http.MaxBytesReader` 限制 5 MB、≤10000 行、固定表头、UTF-8（兼容 BOM）、字段数一致；**内存解析、不落临时文件**；非 CSV 内容拒绝；危险起始值按文本存储不解释。
- **分页/排序/筛选**：`?group=&tag=&protocol=&q=&sort=&page=&size=` 序列化进 URL（`hx-push-url="true"`）；`#asset-table` 为**唯一数据源**；`page` 默认 1、`size` 默认 20 上限 100、`sort` 白名单（`updated_at|name|bmc_ip` + `asc|desc`），默认 **`updated_at DESC, id DESC`** 保证结果稳定可复现；**参数化查询 + 排序字段白名单**（AC-23 防 SQL 注入，禁止拼接）。
- **Mock / 契约测试建议**：#6 产出后，由 #8 用模板片段做 Golden File 对照，#9 用 `httptest` 对 19 端点做状态码/头/片段根 id 的契约测试（见 §13.2）。

---

## 11. 【拍板 4】单文件构建与干净环境启动

### 11.1 构建命令与 ldflags（DEC-04）

```bash
CGO_ENABLED=0 GOTOOLCHAIN=local go build \
  -trimpath -buildvcs=false \
  -ldflags="-s -w -X main.Version=v1.0.0 -X main.BuildTime=<UTC-RFC3339> -X main.Commit=<short-sha>" \
  -o oob-m1.exe ./cmd/oob-m1
```

| 开关 | 作用 |
|---|---|
| `CGO_ENABLED=0` | 静态编译；`go version -m` 必须显示 `build CGO_ENABLED=0`（AC-02） |
| `-trimpath` | 去除本机绝对路径，防路径泄露（配合脱敏） |
| `-buildvcs=false` | 不嵌入 VCS 信息 |
| `-s -w` | 去符号表/DWARF，减小体积、减少调试信息泄露面 |
| `-X main.*` | **仅注入版本/构建时间/commit**；**严禁注入任何密钥/口令**（AC-27） |

### 11.2 embed 收集边界

`internal/web/embed.go`：

```go
package web
import "embed"
//go:embed all:static all:templates
var FS embed.FS
```

- 收集范围**仅** `internal/web/static/**` 与 `internal/web/templates/**`；**不**收集 `cmd/`、`project/frontend/`、`.env`、`*.db`、`*.key`、任何 `..` 路径；`all:` 前缀确保 `.`/`_` 开头文件（如 LICENSES）也被纳入。
- 镜像目录由 §3.3 脚本生成；`sync_static` 的离线扫描保证无 CDN 外链（D-07）。

### 11.3 DB 文件位置与权限

| 项 | 裁定 |
|---|---|
| 默认路径 | **`<可执行文件所在目录>/oob-m1.db`**（`os.Executable()` 定位，非 CWD）→ 保证「拷贝单文件到空目录即可启动」AC-01 |
| 覆盖 | `OOB_DB_PATH`（绝对路径） |
| 创建权限 | `os.OpenFile(path, O_CREATE|O_RDWR, 0600)` + 打开后 `os.Chmod(path, 0600)` 收紧（防已存在文件权限过宽）；AC-32 类 Unix 判定 |
| Windows | Go 在 Windows 忽略 POSIX perm；**尽力 0600**，依赖目录 ACL，文档标注「Windows 不保证 POSIX 权限，AC-32 仅类 Unix 判定」，不因此拒绝启动 |
| Journal | **`PRAGMA journal_mode=DELETE`**（默认 rollback journal），避免 `-wal`/`-shm` 常驻文件，简化干净环境判定与备份，同时降低 WAL 中残留数据的排查面（AC-04 全库含临时文件检索无明文命中） |
| 其他 PRAGMA | `busy_timeout=5000`、`foreign_keys=ON`；`db.SetMaxOpenConns(1)`（SQLite 单写，避免锁竞争，符合单用户） |
| 密文 | 入库即密文；任何临时文件/日志/报告不得出现明文（AC-19） |

### 11.4 /health（E-19，AC-25，不含敏感值）

```json
{"status":"ok","version":"v1.0.0","db":"ready","key":"ready","time":"2026-11-11T00:00:00Z"}
```

- **字段白名单**：`status`(ok/degraded)、`version`、`db`(ready/error)、`key`(ready/missing/mismatch，**仅状态枚举**)、`time`(UTC)。
- **禁止出现**：主密钥、密钥哈希/指纹、临时密钥、`password`/`password_enc`、账号值、DB 路径、资产数量、环境变量、完整请求体、堆栈、CSRF token。
- 启动自检失败时根本不进入监听（fail-closed），故 `/health` 只在健康态可用；**M1 不提供降级只读模式**。

### 11.5 启动失败页 C-19 的精确定位（关键裁决）

**矛盾点**：A-02/03 要求主密钥缺失/不匹配时 **fail-closed 拒绝启动**（AC-16：进程退出码 ≠ 0、不监听端口），而 UI 要求 C-19 `StartupErrorPage` —— 若进程已退出，浏览器访问不到任何页面。

**拍板（二者不冲突的唯一定位）**：

| 失败类别 | 行为 | C-19 角色 |
|---|---|---|
| **致命启动失败**：主密钥缺失/不匹配、DB 打不开、embed 自检失败、模板 ParseFS 失败 | **进程 `os.Exit(非0)`，不监听端口**；stdout 打印结构化错误 + T-20/T-21 可操作指引（AC-16/17）；**不删不改任何密文**（AC-17） | 不产生 HTTP 响应；C-19 常量仍编译进二进制备用 |
| **运行期致命错误**（服务已监听后）：Recovery 捕获 panic、模板渲染失败、未预期 500 | 返回 **500 + C-19 级脱敏页** + `HX-Retarget` / Toast（T-22） | **C-19 主用途** |
| `--check` 预检模式（可选） | 只做 config/key/db/embed 自检，输出 T-20/T-21 到 stdout 并退出，不监听；**不落盘任何 HTML**（遵守「M1 日志不落盘」） | 复用同一常量做文案来源 |

**C-19 实现要求**：`internal/web/startup_error.go` 中为 **Go `const` 硬编码 HTML**（不依赖 `embed.FS`，确保 embed 资源不可用时仍可渲染）；**内联最小 CSS**；**不引用** `/static/*`、htmx、app.js、CSS 文件、字体、任何 CDN（D-10）；不执行 JS；不含任何输入值/密钥/堆栈。

**为何不「监听后展示启动错误页」**：会违反 AC-16（拒绝启动 + 非 0 退出），并给 DNS rebinding / 越权访问留下窗口 —— 安全上不可接受。

### 11.6 无外部运行时依赖的判定口径（AC-01 / AC-02 / G-01）

1. `go version -m oob-m1.exe` 含 `build CGO_ENABLED=0`、`-buildmode=exe`，dep 清单仅 4 个直接依赖（MIT/BSD-3）。
2. Linux `ldd oob-m1` → `not a dynamic executable`；`file` → statically linked（本机 `file` 不可用，用 `go version -m` 替代，ops §6.1 已如实记录）。Windows 判定：无同级 `.dll`、无 VC++ Redistributable / .NET / CGO 动态库依赖（系统 DLL 属 Go 运行时自带，不计外部依赖）。
3. **干净环境冒烟**：新建空目录 → 仅拷 `oob-m1.exe` → 配置 `OOB_MASTER_KEY`（或 `OOB_ALLOW_EPHEMERAL_KEY=1` 且空库）→ 启动 → `curl /health` 200、`/` 返回完整 AppShell、`/static/htmx.min.js` 200 → **断网状态 UI 完整可用**；目录内除 exe 与运行时自动生成的 `.db` 外无其他必需文件（AC-01/29）。
4. 二进制与 embed 资源正则扫描：无 `https?://` CDN 外链（D-07）、无硬编码口令/主密钥（AC-27）、无 `password`/`password_enc` 出现在响应体（AC-12）。
5. 依赖许可证扫描通过（§12.4）。

---

## 12. 【拍板 5】依赖清单与许可证核对

### 12.1 go.mod 基线（DEC-05）

```go
module oob-m1

go 1.22.5

require (
    github.com/gin-gonic/gin v1.10.0     // MIT
    modernc.org/sqlite      v1.29.10     // BSD-3-Clause
    golang.org/x/crypto     v0.24.0      // BSD-3-Clause（argon2）
    filippo.io/age          v1.2.0       // BSD-3-Clause
)
```

- 模块名用本地 `oob-m1`（非远程路径），避免 GOPROXY 尝试解析自身。
- 版本完全采用 **ops `00_env_setup.md` §6.2 B 组实测 4/4 可拉取、与 Go 1.22.5 兼容的固定版本**；`GOTOOLCHAIN=local` 常开；**禁止 `@latest` / `go get -u`**（ops R2/R3，实测 `@latest` 会触发 `go >= 1.26` 工具链自动下载卡死）。
- 资源文件：**本地 `htmx.min.js`**（非 Go module），由 `//go:embed` 内嵌，随附 LICENSE。
- `crypto/subtle`、`html/template`、`embed`、`log/slog`、`net/http/httptest` 等均为 **stdlib**，无许可证问题。

#### 12.1.1 依赖版本策略（主理人已拍板，不得变更）

> 依据：ops 任务 #1 实测 4/4 依赖可拉取、`go` 指令均 ≤ 1.22.5；#5 已在目标运行时离线实测通过。

| 项 | 裁定 |
|---|---|
| **Go 版本** | 保持 **Go 1.22.5**，`go.mod` 固定 `go 1.22.5`；**不升级 Go 1.26** |
| **不升级理由** | 方案只要求 Go 1.22+；2026 年 `@latest` 的 `golang.org/x/crypto v0.58.0` 声明 `go >= 1.26.0`，会触发工具链自动下载并卡死；升级需重下工具链 + 重跑全部验收，**零收益** |
| **固定 pin（4/4 实测通过）** | `github.com/gin-gonic/gin v1.10.0`（MIT，go 1.20）、`modernc.org/sqlite v1.29.10`（BSD-3，go 1.20）、`golang.org/x/crypto v0.24.0`（BSD-3，go 1.18）、`filippo.io/age v1.2.0`（BSD-3，go 1.19） |
| **禁止** | `go get -u`、`@latest`、手工编辑 `go.sum`、引入 CGO 版 `mattn/go-sqlite3` |
| **变更成本** | 任何版本变更须重跑 ops §12 全部验收 + #5 DDL 目标运行时验证 + #9 冒烟，属严格模式变更单 |

**与 §12.1 go.mod 的关系**：本节是 §12.1 版本取值的**决策依据与冻结裁定**，二者取值完全一致（`go 1.22.5` + 4 个 pin 版本）；§12.1 给可执行文本，本节给「为何不升级」的可审计理由。

### 12.2 逐个许可证结论

| 依赖 | 版本 | 许可证 | 合规结论 | 依据 |
|---|---|---|---|---|
| `github.com/gin-gonic/gin` | v1.10.0 | **MIT** | ✅ 合规 | ops §6.4 读取 LICENSE 首行 |
| `modernc.org/sqlite` | v1.29.10 | **BSD-3-Clause** | ✅ 合规 | ops §6.4；方案 §5 登记 BSD-3 |
| `golang.org/x/crypto`（argon2） | v0.24.0 | **BSD-3-Clause** | ✅ 合规 | ops §6.4 |
| `filippo.io/age` | v1.2.0 | **BSD-3-Clause** | ✅ 合规 | ops §6.4 + 本任务核实上游 LICENSE/源码头 |
| `htmx.min.js`（本地资源） | 由 #8 选定并锁定 | **BSD 系**（0BSD / BSD-2-Clause，以随附 LICENSE 原文为准） | ✅ 属 MIT/BSD/Apache 兼容红线内 | 方案 §5 登记「htmx（BSD）」；**必须保留文件头版权注释并随附 `htmx-LICENSE.txt`**，由 #10 复核实际版本许可证头 |

### 12.3 传递依赖

`go list -m all` 会带出 gin 的 `validator`/`sonic`/`sse`/`protobuf`/`yaml`/`x/net|x/sys|x/text`、modernc 的 `libc`/`gc`/`memory`/`mathutil`/`strutil`/`token`/`go-humanize`/`uuid`/`bigfft` 等。**本文不对每个传递依赖硬断言许可证**（避免未核实即下结论），改为在 §12.4 用**可重跑的检查命令**逐一核对，并将结果固化到 `THIRD_PARTY_NOTICES.md`；ops §6.4 已明确「传递依赖与 M4 GPL 资源必须在 #10 与 M4 逐一复核」。

### 12.4 禁止 GPL 静态链接的落地检查方式

```bash
# ① 导出完整依赖树（含传递依赖）
go list -m all > docs/deps_modules.txt
go list -m -f '{{.Path}} {{.Version}} {{.Dir}}' all > docs/deps_dirs.txt

# ② 逐模块读取 LICENSE 并扫描禁用许可证关键词（命中即 FAIL）
while read -r p v d; do
  [ -d "$d" ] || continue
  if grep -RIlE 'GNU (GENERAL|LESSER|AFFERO) PUBLIC LICENSE|GPLv?[23]|AGPL|LGPL|SSPL|MPL 2' "$d" --include='LICENSE*' --include='COPYING*' >/dev/null 2>&1; then
    echo "FAIL: $p $v 命中禁用许可证" ; exit 1
  fi
done < docs/deps_dirs.txt
echo "OK: 无 GPL/LGPL/AGPL/SSPL/MPL 静态链接"

# ③ 资源文件许可证随附
# project/frontend/static/LICENSES/htmx-LICENSE.txt 必须存在且随 embed 进入二进制
# 发布包附 THIRD_PARTY_NOTICES.md：逐项列 模块/版本/许可证/来源URL/是否静态链接

# ④ 二进制实际链接核对（比 go.mod 更权威）
go version -m oob-m1.exe | grep -E 'dep\s|CGO_ENABLED'
```

- **红线判定**：依赖树中**不得出现任何 GPL/LGPL/AGPL/SSPL/MPL 组件被静态链接**；M4 才引入的 iPXE / wimboot（GPLv2）**只能作为独立资源文件分发/内嵌，绝不静态链接进主程序**，且 **M1 依赖树中不得出现**（AC-26）。
- `scripts/check_licenses.sh` 封装 ①②③，`scripts/check_no_cdn.sh` 封装 D-07 外链扫描，二者由 `scripts/build.sh` 在构建后置步骤强制调用。
- 该检查对应 AC-26；`go mod verify` 在应急 `GOSUMDB=off` 之后必须补跑（ops R11）。

### 12.5 依赖不可用时的降级预案（**永不引入 CGO**）

| 顺序 | 情形 | 降级动作 | 红线 |
|---|---|---|---|
| 1 | 依赖拉取失败（sumdb / 镜像） | `GOPROXY=goproxy.cn,direct` → `goproxy.io,direct` → `GOPROXY=off` 用已缓存 `.tools/gomodcache` 离线构建 → 最坏 `GOSUMDB=off` 临时止血（**记录时间/操作人/模块清单，事后 `go mod verify` + 人工复核 `go.sum`**） | 沿用 ops §11 / R5 / R11 |
| 2 | `modernc.org/sqlite` 某版本不可拉取 | 回退到已缓存的兼容固定版本；或换更早的同期版本 | **禁止 `mattn/go-sqlite3`（CGO）**；禁止启用 CGO |
| 3 | `modernc.org/sqlite` 完全不可用 | 纯 Go KV（`go.etcd.io/bbolt`，MIT）改 `internal/store` 实现层，需改 repository 与迁移 | 属架构变更，**必须主理人批准**；仍不引入 CGO |
| 4 | `filippo.io/age` 不可用 | 优先离线缓存恢复；极端情况下用 `golang.org/x/crypto/chacha20poly1305` + argon2.IDKey 自封装（仍 BSD、纯 Go），**保留 `OOBAGE1` 版本头** | 需 #10 安全门禁复核；**禁止自研密码学在未复核下上线** |
| 5 | `golang.org/x/crypto` 不可用 | 无合法替代（argon2 为方案指定）→ 上报主理人作为阻塞项 | 禁止 PBKDF2 悄悄替换 |
| 6 | `github.com/gin-gonic/gin` 不可用 | 降级到标准库 `net/http` + Go 1.22 `ServeMux`（方法路由 `POST /assets` 原生支持）；`internal/web` 已用 `http.Handler` 隔离，替换限于 router/middleware | 不引入新依赖 |
| 通用 | 任何情形 | `GOTOOLCHAIN=local` 常开、固定版本、`go.sum` 提交 | 不 `@latest`、不 `go get -u`、不手工改 `go.sum` |

---

## 13. 严格模式 6 项门禁产物

### 13.1 风险清单（架构层，承接 PRD R-01~R-15）

| 编号 | 风险 | 影响范围 | 触发条件 | 严重度 | 缓解 / 处置 |
|---|---|---|---|---|---|
| **AR-01** | 主密钥丢失/轮换/与环境不匹配，历史密文永久不可解 | 全部含口令资产 | 换机、清环境变量、密钥链重置 | **高** | fail-closed（A-02/03）、启动解密自检、**数据库必须与主密钥配对回退**、写入 M7 用户手册、M1 不做轮换 |
| **AR-02** | 无鉴权回环服务被绕过（DNS rebinding / 反向代理 / 本机恶意进程） | 全量台账被读写删、探活被用作内网探测 | 暴露到共享网络或 Host 校验缺失 | **高** | 六项缓解（§9.1）、Host 白名单 + CSRF + 页面/启动警告；认证延后但风险**显式告知**，禁止部署共享网络 |
| **AR-03** | 密钥/明文/密文误落盘、入日志、入 API/CSV/health/堆栈 | 全量凭据泄露 | 调试日志、错误回显、崩溃堆栈、`SELECT *` 误映射 | **高** | 脱敏红线（§14.2）、`AssetView` 白名单模型、repo 显式列投影禁止 `SELECT *`、AC-12/18/19 扫描、#10 复核 |
| **AR-04** | 前后端镜像漂移 / 未同步就构建 → 二进制缺资源或含旧资源 | 断网 UI 不可用 | 绕过 `build.sh` 直接 `go build` | 中 | 唯一真源 + `sync_static` 哈希清单 + `go:embed` 编译期强制 + 启动 embed 自检 + 镜像 `.gitignore` |
| **AR-05** | argon2/age 参数被运行期改动 → 历史密文参数不一致或不可解 | 凭据不可解 | 把加密参数做成可配置 | 中 | **参数编译期常量 + 密文版本头 `OOBAGE1`**；未来升级 bump 版本头（§6.3/6.5） |
| **AR-06** | 双重 KDF 性能陷阱（age 默认 workFactor=18 / argon2 高内存）导致 CSV 导入 10000 行超时 | 导入功能不可用 | 使用默认参数 | 中 | `SetWorkFactor(1)` + argon2 `t=1/m=8MiB/p=1`；导入串行/限并发；#9 用大 CSV 压测 |
| **AR-07** | `group` 为 SQL 保留字导致建表/查询失败 | 资产 CRUD | DDL/查询未转义 | 中 | 物理列名 `asset_group`（对外/CSV 仍 `group`），见 §14.1，交 #5 落实 |
| **AR-08** | 依赖 `@latest` 触发 Go 工具链自动下载卡死 / 引入高版本不兼容 | 构建中断 | `go get -u` / `@latest` | 中 | ops R2/R3 结论固化：`GOTOOLCHAIN=local` + 固定版本 |
| **AR-09** | 传递依赖含 GPL/LGPL 未察觉被静态链接 | 合规/发布 | 新增依赖未核对 | 中 | `check_licenses.sh` + `go version -m` + `THIRD_PARTY_NOTICES.md`，交 #10 |
| **AR-10** | C-19 若实现为「监听后展示启动错误页」会违反 fail-closed 并开放攻击窗口 | 安全边界 | 误解 UI C-19 语义 | 中 | §11.5 唯一定位：启动致命失败=退出不监听；C-19 仅运行期 500 兜底 |

### 13.2 测试用例（架构级，正常/边界/异常/权限/并发重复）

| 编号 | 类型 | 用例 | 期望 | 对应 AC |
|---|---|---|---|---|
| TC-A01 | 正常 | 干净空目录仅拷 1 个 exe + 断网启动 | `/`、`/health`、`/static/htmx.min.js` 均 200，UI 完整 | AC-01/29 |
| TC-A02 | 正常 | 同一明文口令加密两次 | 两个 `OOBAGE1:…` 完全不同；均可解密；库中无明文 | AC-04/15 |
| TC-A03 | 正常 | 编辑留空口令 | `password_enc` 与编辑前**完全一致** | AC-11 |
| TC-A04 | 异常 | 篡改 age 密文 / 换主密钥启动 | 自检失败拒绝启动、退出码≠0、密文不变 | AC-17 |
| TC-A05 | 异常 | 未设置主密钥启动 | 拒绝启动、T-20、无随机密钥文件落盘 | AC-16 |
| TC-A06 | 权限 | 写请求不带/带错 CSRF Token | 403、零数据变更、T-11 | AC-21 |
| TC-A07 | 权限 | 非法 Host / GET 写 | 入口层拒绝 / 405 | AC-20/22 |
| TC-A08 | 权限 | 写请求夹带 `id`/`created_at`/`probe_status`/`password_enc` | 静默忽略，库中值不变 | AC-24 |
| TC-A09 | 边界 | 搜索参数 `' OR 1=1 --` / 超长 / 控制字符 | 正常结果或校验错误，无注入、不 500、不回显输入 | AC-23 |
| TC-A10 | 并发/重复 | 双击保存 / 重复导入同一 CSV / 批量探活中再次点击 | 无重复资产/导入/探活，T-03 或 T-41 | AC-13 |
| TC-A11 | 正常 | `sync_static` 连续执行两次 | 哈希清单一致、镜像无残留、无 CDN 外链 | D-07 / §3.3 |
| TC-A12 | 异常 | 删除 `templates/appshell.html` 后直接 `go build` | **编译失败**（go:embed 模式不匹配） | §3.4 |
| TC-A13 | 边界 | 导入 10000 行含口令 CSV | 在可接受时间内完成、报告脱敏、无临时文件 | BR-11 / AR-06 |
| TC-A14 | 异常 | 运行期 panic | 500 + C-19 页，无堆栈/请求体/密钥泄露 | D-10 / §11.5 |
| TC-A15 | 合规 | `go list -m all` + LICENSE 扫描 + `go vet ./...` + `go test ./...` | 无 GPL、`vet` 无告警、单测全过 | AC-26/28 |

> 以上为**架构设计口径，本任务未实际运行**；由 #7（单测）、#9（验收）、#10（安全门禁）执行并回填实测。

### 13.3 回滚方案（四层，承接 PRD 四层回滚）

| 层 | 变更内容 | 回退方式 | 关键点 |
|---|---|---|---|
| **代码** | `project/backend/**`、`project/frontend/**` | 版本库回退到上一提交；重新 `build.sh` 出旧二进制 | 单文件、无数据库对象随代码走 |
| **数据库 + 主密钥（必须配对）** | `oob-m1.db`（`user_version` 迁移）、主密钥 | **数据库回滚必须与密钥回滚配对执行**：恢复 DB 备份的同时恢复**同一把** `OOB_MASTER_KEY`/密钥链条目；单独替换其一 → 启动自检失败 fail-closed（A-03） | 回滚前备份 `.db` + 记录密钥来源标识（**不记录密钥值**）；AC-17 场景即为此风险的验证 |
| **配置** | 环境变量 | 会话级 export，关闭终端即失效；无需清理系统 | 不改系统 PATH/注册表/全局环境变量 |
| **静态资源镜像 / 依赖** | `internal/web/{static,templates}` 镜像、`.tools/gomodcache` | 删除镜像目录后重跑 `sync_static` 从真源重建；依赖回退到 `go.mod` 固定版本 / 离线缓存 | 镜像为 GENERATED，删除不会丢真源 |
| **发布包** | `oob-m1.exe` + `THIRD_PARTY_NOTICES.md` | 用上一版本 exe 覆盖；停止进程后替换（Windows 需先停进程） | 替换 exe **不动** `.db`，避免触发密钥错配 |

**数据库变更专用门禁（HARD_GATES）**：#5 交付 DDL 时必须同时给「变更目的 / 影响表字段索引约束 / 兼容性分析 / 迁移 SQL / 回滚 SQL / 测试数据与步骤 / 备份方案 / 上线步骤 / 验证 SQL / 失败恢复策略」10 项，本文 §14.1 给出字段级输入。

### 13.4 可判定验收标准（架构侧）

| 编号 | 判定命令/动作 | 通过条件 |
|---|---|---|
| AC-A01 | `go version -m oob-m1.exe` | 含 `CGO_ENABLED=0`、`-buildmode=exe`、dep 仅 4 个 MIT/BSD-3 模块 |
| AC-A02 | 空目录 + 1 exe + 断网启动 + curl 三个端点 | 全部 200，UI 完整，无 CDN 外链 |
| AC-A03 | `sync_static` 两次 + 比对 `asset-manifest.sha256` | 一致；镜像无外链、无残留 |
| AC-A04 | grep 全仓/响应/日志/CSV/health | 无 `password`、`password_enc`、主密钥、账号值、完整请求体 |
| AC-A05 | 启动自检（错密钥 / 无密钥 / ephemeral+历史密文） | 三场景均拒绝启动、退出码≠0、密文不变 |
| AC-A06 | `check_licenses.sh` + `check_no_cdn.sh` | 无 GPL/LGPL/AGPL 静态链接、无外链、LICENSE 随附 |
| AC-A07 | `go vet ./...` + `go test ./...` | 无告警、全通过，覆盖加解密往返/唯一键/CSV 部分失败/探活地址校验 |
| AC-A08 | CSRF / Host / GET 写 / 只读字段篡改 四组请求 | 403 / 拒绝 / 405 / 忽略，且零数据变更 |

### 13.5 日志与监控点（详见 §14）

stdout 单行结构化（`slog`），**不落盘**；关键链路监控点：启动各自检结果、每次写操作、CSRF/Host 拒绝计数、加解密失败、DB 错误、CSV 导入汇总、探活汇总、panic、`/health` 调用。监控点表见 §14.3。

### 13.6 失败处理与补偿

| 故障 | 处置 | 补偿 |
|---|---|---|
| 主密钥缺失/不匹配/DB 打不开/embed 缺失 | fail-closed 退出 + T-20/T-21 指引，不监听、不删改密文 | 用户配置正确密钥或恢复配对备份后重启 |
| 加密失败（随机数源/argon2/age） | 整条不入库、事务回滚、口令框清空、`code=E-CRYPTO` 脱敏日志 | 用户重试；不产生半成品记录 |
| 业务校验失败 | 200 + 带错误片段 + 重新下发 token，不入库不加密 | 用户修正后重提 |
| CSRF / Host / 方法失败 | 403/400/405 + Toast，零变更、不刷新 token | 刷新页面获取 meta 后重试 |
| CSV 部分失败 | 逐行容错，有效行入库，报告 `{line, reasonCode}` | 用户修 CSV 后重导，BR-12 幂等保证不重复入库 |
| CSV 文件级超限/表头错 | 200 + 报告片段（T-31/T-33/34/35），整体失败不入库 | 修正文件重导 |
| 探活超时/失败 | 单条失败隔离、不重试风暴、写 `不可达` + `last_probe_at` | 用户手动重触发；不做自动轮询 |
| 重复提交 | 前端双路径解锁 + 后端唯一约束 + 导入 skip 幂等 | T-03 / T-41 提示 |
| 磁盘写满 / 导入导出中途失败 | 事务回滚、脱敏日志 T-22 | 释放空间后重试 |
| 运行期 panic | Recovery → 500 + C-19 脱敏页 | 日志 `code=E-INTERNAL` 供排查 |
| 依赖不可用 | §12.5 分级降级 | 事后 `go mod verify` 复核 |

---

## 14. 异常处理 / 日志监控 / 缓存 / 第三方 / 安全

### 14.1 异常处理规范

- **分层**：`middleware.Recovery`（捕获 panic，输出 C-19 级 500）→ 中间件（Host/方法/CSRF，4xx）→ `asset.Validate`（业务 200 片段）→ `service`（事务、唯一键、加密）→ `store`（参数化、错误包装为 `E-DB`）。
- **错误分类**：业务可预期（V-xx / 唯一键 / CSV 行）→ 200 片段；安全边界（CSRF/Host/方法）→ 4xx + Toast；系统未预期 → 500 + 通用脱敏 T-22。
- **事务**：新增/编辑/删除/导入单行使用事务；加密失败或写失败即回滚；导入逐行容错**不做全批原子**（BR-13 明确延后）。
- **脱敏铁律**：错误文案模板化、不回显输入值；日志与堆栈不含请求体；导出/报告/URL 不含口令；`AssetView` 不含口令字段；repo 层**显式列白名单投影，禁止 `SELECT *` 直接映射到对外模型**（防止 `password_enc` 被误带出）。

### 14.2 日志与监控方案

| 项 | 裁定 |
|---|---|
| 输出 | **仅 stdout，`log/slog` 单行结构化，不落盘**（A-12 / BR-16） |
| 格式 | `time=… level=… code=… action=… asset_id=… bmc_ip=… result=ok\|fail duration_ms=… msg=…`（`msg` 仅固定文案，不插值用户输入） |
| 允许记录 | 资产 id、bmc_ip、动作类型（create/update/delete/import/export/probe）、结果、耗时、错误 `code`、导入报告的行号+原因编码、探活超时计数、启动自检状态 |
| **脱敏字段清单（禁止出现在任何日志/错误/API/CSV/health/堆栈）** | `OOB_MASTER_KEY`、临时密钥、argon2 KEK、age passphrase、`password` 明文、`password_enc` 密文、**`username` 值**（PRD 6.2 明确账号也不记录）、CSRF token、完整请求体、multipart 原始内容、CSV 失败行的任何字段值、Cookie/Header 全量、堆栈中的请求体、DB 文件路径 |
| 崩溃/堆栈 | Recovery 捕获后只输出 `code=E-INTERNAL` + 固定文案；**禁止**把 panic 值/请求体直接写入日志 |
| 监控点 | 启动各阶段自检（config/key/db/embed）、每次写操作、CSRF 拒绝、Host 拒绝、GET 写、`E-CRYPTO`、`E-DB`、CSV 导入汇总（总/成功/跳过/失败，不含值）、探活汇总、panic、`/health` 调用 |
| 告警/APM | **M1 不接入**（单机工具、无外部服务）；由 #9 用 grep 统计 stdout 判定 |

### 14.3 缓存策略 —— **M1 明确不需要**

- 不引入 Redis / 内存 LRU / HTTP 缓存 / 查询缓存。理由：单机单用户、数据量 ≤ 10000、SQLite 本地查询毫秒级、无并发读压力；引入缓存会带来「缓存与 DB 不一致」以及「凭据密文驻留内存」的额外安全与一致性成本。
- 唯一的「类缓存」是**进程内存中的 CSRF token 与主密钥句柄**（属安全态，不是业务缓存），以及 `embed.FS`（只读静态资源映射，不是缓存）。
- 所有含 CSRF token 的响应强制 `Cache-Control: no-store`；静态资源可缓存但由 `http.FS` 的 ETag/Last-Modified 由 Gin 处理，M1 不做主动缓存头优化。

### 14.4 第三方服务方案 —— **无**

M1 不调用任何外部 API / CDN / 遥测 / 字体 / 邮件 / 支付 / CRM / 对象存储。探活是用户主动发起、对用户自有 BMC 的 TCP connect（属功能行为，不是第三方服务依赖），且受 V-02 IP 字面量白名单、2s 超时、并发 16、不认证不解密约束。`htmx.min.js` 为**随源码分发的本地静态资源**，不是第三方在线服务。

### 14.5 安全架构：控制点清单

| 层 | 控制点 | 落地 | 对应 AC/BR |
|---|---|---|---|
| 网络层 | 仅回环监听、禁止 `--allow-remote` / `0.0.0.0` / 反向代理 | `main.go` | AC-30/31、BR-15 |
| 入口层 | Host 头白名单（含端口）、方法守卫（GET 写拒绝） | `middleware.go` | AC-20/22 |
| 请求层 | CSRF 强校验、写操作全 POST、防重复双路径锁 + 后端幂等 | `csrf.go` / `app.js` | AC-13/21、D-02/03 |
| 输入层 | V-01~V-12、IP 字面量白名单、参数化查询 + 排序白名单、只读字段静默忽略、CSV 大小/行数/表头校验 | `validate.go` / `asset_repo.go` / `csv.go` | AC-23/24、BR-14/19 |
| 数据层 | 口令「只写不可读」、密文入库、`has_credential` 派生、DB 0600、物理删除 + 二次确认 | `cred` / `store` / `service` | AC-04/11/12/14/32、BR-09 |
| 输出层 | 模板 `html/template` 自动转义、CSP、`nosniff`、`no-store`、公式注入转义、UTF-8 BOM、报告脱敏 | `render.go` / `csv.go` / `middleware.go` | AC-08/12、D-06 |
| 密钥层 | 优先级加载、fail-closed、启动自检、ephemeral 约束、不轮换、密钥绝不外泄 | `cred/key.go` | AC-16/17/18、A-02/03 |
| 构建层 | `CGO_ENABLED=0`、`-trimpath`、`-s -w`、无硬编码口令、无 CDN 外链、许可证扫描 | `build.sh` | AC-26/27/29 |
| 运行期 | 结构化脱敏日志、Recovery → C-19、不落盘 | `middleware.go` | D-10、A-12 |

**给主理人的严格模式提示**：本任务命中「登录认证/权限边界、凭据与口令、用户隐私数据、数据库设计、静态编译发布」5 类门禁，已按严格模式输出 6 项产物（§13）。**M2 一旦引入登录/RBAC/支付/审计，必须重新触发 `HARD_GATES.md` 全套门禁，不得沿用本文「无鉴权」的缓解结论。**

---

## 15. 给 data-modeler（任务 #5）的字段约束清单

> 物理 DDL 正文由 #5 产出；下表为**架构侧硬约束**，不得违反 PRD 的必填性/唯一性/只读性/脱敏要求。

| 字段（对外/CSV） | 建议物理列名 | 物理类型 | 必填 | 唯一 | 只读 | 索引 | 约束/说明 |
|---|---|---|---|---|---|---|---|
| `id` | `id` | `INTEGER PRIMARY KEY AUTOINCREMENT` | 系统生成 | 是 | **是** | 主键 | 稳定、不可用户指定；CSV 导入忽略该列 |
| `name` | `name` | `TEXT NOT NULL` | **是** | 否 | 否 | — | 去首尾空白 1–64 字符、无控制字符（V-01） |
| `bmc_ip` | `bmc_ip` | `TEXT NOT NULL` | **是** | **是（业务唯一键）** | 否 | **UNIQUE 唯一约束**（DB 层兜底并发，A-04） | 仅 IPv4/IPv6 字面量（V-02）；**不做 (ip,port) 复合键** |
| `protocol` | `protocol` | `TEXT NOT NULL` | **是** | 否 | 否 | 普通索引 | `CHECK (protocol IN ('IPMI','Redfish'))`，统一大写存储（V-04） |
| `vendor` | `vendor` | `TEXT NULL` | 否 | 否 | 否 | — | ≤64、无控制字符（V-05） |
| `username` | `username` | `TEXT NULL` | 条件必填 | 否 | 否 | — | ≤64；**口令非空时必填**（V-06）；**可导出**，但**禁止进日志** |
| `password`（输入态） | **不建列** | — | 否 | — | 只写 | — | 仅请求内存，绝不持久化 |
| `password_enc`（存储态） | `password_enc` | `TEXT NULL` | 否 | 否 | **是（只读）** | **禁止建索引/全文索引** | **格式 `OOBAGE1:<b64url(salt16)>:<b64url(age_ct)>`**，单行 ASCII；空/NULL = 未设置；**任何 API/日志/CSV/错误/health/堆栈不得输出**；AC-04/15 |
| `group` | **`asset_group`** ⚠️ | `TEXT NULL` | 否 | 否 | 否 | 普通索引 | **`group` 是 SQL 保留字（GROUP BY）**，物理列名必须改 `asset_group` 或全程加双引号；对外/CSV 字段名仍为 `group`；≤64、单值（V-08） |
| `tags` | `tags` | `TEXT NULL` | 否 | 否 | 否 | — | 英文分号 `;` 分隔（不与 CSV 逗号冲突）；单标签 ≤32、≤10 个、去重、不含 `;`（V-09）；M1 不做关联表 |
| `port` | `port` | `INTEGER NULL` | 否 | 否 | 否 | — | `CHECK (port IS NULL OR port BETWEEN 1 AND 65535)`（V-10）；空则按协议推导 443/623 **但不回写**（BR-20） |
| `probe_status` | `probe_status` | `TEXT NOT NULL DEFAULT '未探测'` | 系统维护 | 否 | **是** | 普通索引 | `CHECK IN ('未探测','可达','不可达')`；仅探活写回；编辑不重置（A-05/06） |
| `last_probe_at` | `last_probe_at` | `TEXT NULL` | 系统维护 | 否 | **是** | — | UTC RFC3339 字符串（便于 CSV 直出）；未探测为空 |
| `created_at` | `created_at` | `TEXT NOT NULL` | 系统维护 | 否 | **是** | — | UTC RFC3339 |
| `updated_at` | `updated_at` | `TEXT NOT NULL` | 系统维护 | 否 | **是** | `idx_assets_updated_at` | UTC RFC3339；任何编辑刷新；列表默认 `ORDER BY updated_at DESC, id DESC`（稳定可复现） |
| `has_credential` | **非入库字段（派生）** | — | — | — | **只读** | — | `password_enc IS NOT NULL AND password_enc <> ''` → `已设置/未设置`；仅出现在 `AssetView` |

**索引建议**：`UNIQUE(bmc_ip)`（必须）、`idx_assets_asset_group`、`idx_assets_protocol`、`idx_assets_probe_status`、`idx_assets_updated_at`。搜索 `name/bmc_ip/vendor/asset_group/tags` 用参数化 `LIKE`（大小写不敏感），**禁止拼接 SQL**。

**密文格式与迁移/回滚要求**：
- `password_enc` 必须能容纳 `OOBAGE1:` 前缀 + 两段 base64（建议 `TEXT`，不设长度上限）；**版本头是硬约束**，便于未来识别 v2。
- `PRAGMA user_version` 版本化迁移；每个迁移 SQL 必须配**成对回滚 SQL**；迁移**禁止删改 `password_enc` 列**。
- 连接串建议 `file:<path>?_pragma=busy_timeout(5000)&_pragma=journal_mode(DELETE)&_pragma=foreign_keys(1)`；`SetMaxOpenConns(1)`。
- **回滚必须「数据库 + 主密钥」配对执行**（§13.3）：单独替换其一会让启动自检失败并 fail-closed；备份方案需记录密钥来源标识但**绝不记录密钥值**。
- 迁移前备份 `.db`；空库/新库初始化需可重复执行（DDL `IF NOT EXISTS`）。
- #5 交付须含 `HARD_GATES.md` 数据库变更 10 项门禁（目的/影响/兼容性/迁移 SQL/回滚 SQL/测试数据/备份/上线步骤/验证 SQL/失败恢复）。

---

## 16. 给接口契约阶段（任务 #6）的输入摘要

> 任务 #6 仍由 architect 承接；以下为**已冻结的输入**，#6 只需逐端点补全请求/响应体与错误码映射，不得改动本文约定。

### 16.1 E-01~E-19 端点草案（源自 UI §1.3，写操作全 POST）

| 编号 | 方法 | 路径 | 用途 | 目标 / swap |
|---|---|---|---|---|
| E-01 | GET | `/` | AppShell 整页（含 meta csrf-token、常驻层、4 个固定挂载点） | 浏览器导航 |
| E-02 | GET | `/dashboard` | 仪表盘整页 | `#main` / innerHTML |
| E-03 | GET | `/ui/dashboard/stats` | 统计片段（手动刷新，不轮询） | `#dashboard-stats` |
| E-04 | GET | `/assets` | 资产列表整页 | `#main` |
| E-05 | GET | `/ui/assets/table?group=&tag=&protocol=&q=&sort=&page=&size=` | 表格+分页（**筛选唯一数据源**） | `#asset-table` |
| E-06 | GET | `/ui/assets/filter-options` | 分组/标签/协议 option（OOB 刷新） | 对应 `<select>` |
| E-07 | GET | `/ui/assets/new` | 空表单（含 csrf 隐藏字段，password 恒空） | `#form-slot` |
| E-08 | GET | `/ui/assets/{id}/edit` | 已填表单 + `has_credential`（password 恒空） | `#form-slot` |
| E-09 | **POST** | `/assets` | 创建资产 | 成功 200 表格片段 + Toast；失败 200 表单片段 |
| E-10 | **POST** | `/assets/{id}/update` | 更新资产（password 空=不修改） | 同 E-09 |
| E-11 | GET | `/ui/assets/{id}/delete-confirm` | 删除确认对话框（含 csrf token） | `#dialog-slot` |
| E-12 | **POST** | `/assets/{id}/delete` | 物理删除（不可恢复） | `#asset-table` OOB + Toast |
| E-13 | GET | `/import` | 导入面板（multipart + csrf 隐藏字段） | `#main` |
| E-14 | **POST** | `/assets/import` | 执行导入 | `#import-report`（报告仅行号+原因编码） |
| E-15 | **POST** | `/assets/export` | 导出 CSV（**隐藏 form 原生提交，不走 htmx**） | `Content-Disposition: attachment` |
| E-16 | **POST** | `/assets/{id}/probe` | 单资产探活（仅手动） | `#probe-{id}` / OOB |
| E-17 | **POST** | `/assets/probe` | 批量探活（仅手动，不轮询） | `#asset-table` / OOB |
| E-18 | — | `HX-Trigger` + OOB | Toast 统一反馈通道 | `#toast-stack` / beforeend |
| E-19 | GET | `/health` | JSON 健康检查（白名单，非 UI） | — |

**写操作不用 GET 的落地校验**：E-09/E-10/E-12/E-14/E-15/E-16/E-17 全 POST；禁止 `/assets/delete?id=…`；删除/探活入口为 `<button hx-post>`（UI §1.3 已给 grep 校验命令）。

### 16.2 #6 必须继承的约定（本文已拍板）

1. 三类返回体（HTML 片段 / JSON 仅 health / CSV 仅导出）+ 统一安全响应头 + `no-store`（§10.1）。
2. 状态码矩阵 + **D-05 铁律：业务校验失败 = 200 + 片段；仅安全/系统失败用 4xx/5xx**（§7.3 / §10.2）。
3. 错误码体系：对外 T-xx 文案、内部 `E-*` code、模板化不插值输入值（§10.1）。
4. 片段边界：4 个固定挂载点在 `#main` 之外、唯一根元素+稳定 id、OOB 仅连带刷新、禁内联 script（§10.3 / D-01）。
5. CSRF：meta + 隐藏字段 + `X-CSRF-Token` 头 + 后端「头优先/表单兜底」+ 403 Toast + 片段重下发 token（§7）。
6. 幂等键规则（业务唯一键幂等，无 Idempotency-Key）、文件上传规则、分页/排序白名单（§10.3）。
7. 字段表 F-01~F-15 + `has_credential` + 只读字段静默忽略 V-12（§15 / PRD §5）。
8. CSV 固定表头 `name,bmc_ip,protocol,vendor,username,password,group,port,tags` 与固定导出列 `id,name,bmc_ip,protocol,vendor,username,group,port,tags,probe_status,last_probe_at,created_at,updated_at`（A-07~A-11）。
9. C-19 仅运行期 500 兜底；启动失败 fail-closed 不监听（§11.5）。
10. **OpenAPI 适用性**：M1 主体是 `text/html` 片段服务，#6 采用「**等价 Markdown 接口契约为主 + `/health` 的最小 OpenAPI 3 片段**」；不强行把全部端点塞进 OpenAPI（工具包 `api_standard` 允许「OpenAPI 或等价 Markdown 接口契约」）。Mock 用模板 Golden File + `httptest` 契约测试（§13.2）。

---

## 17. 待确认项（非阻塞，无异议即按本文默认执行）

| 编号 | 事项 | 默认裁定 | 影响面 |
|---|---|---|---|
| Q-01 | 本机密钥链（DPAPI / Keychain / libsecret）在 M1 的实现深度 | 默认 `OOB_MASTER_KEY` 为主；`internal/keychain` 提供接口 + Windows/unix 实现，`keychain_stub.go` 在不支持平台返回明确「不可用」而非静默降级；**不引入 CGO、不调用外部命令** | 低；不改变 A-02 优先级链 |
| Q-02 | `group` 物理列名 | 默认 `asset_group`（对外/CSV 仍 `group`），见 §15 / AR-07 | 低；#5 落实 |
| Q-03 | htmx 具体版本与随附许可证文本（0BSD / BSD-2-Clause） | 由 #8 锁定版本并保留文件头版权注释 + 随附 `htmx-LICENSE.txt`；#10 复核 | 低 |
| Q-04 | argon2 参数是否需按客户安全基线上调 | 默认 `t=1 / m=8MiB / p=1`（基于「主密钥为 256 位高熵」前提）；若主密钥改为可记忆口令，须上调并 bump `OOBAGE2` | 中；见 AR-05 |
| Q-05 | C-19 定位 | 默认 §11.5：启动致命失败=退出不监听；C-19 仅运行期 500 兜底 + `--check` 文案来源 | 低；请 #3/#8 复核语义一致 |
| Q-06 | `OOB_ADDR` 端口是否可配 | 默认**冻结 8080 不可覆盖**（A-01） | 低 |
| ~~Q-07~~ | ~~依赖版本策略~~ | **已关闭**：主理人已拍板锁定 Go 1.22.5 + 4 个 pin 版本、不升级 Go 1.26、禁 `@latest`/`go get -u`/CGO 版 sqlite，见 **§12.1.1** | 已定稿，非待确认 |

> 以上（除已关闭的 Q-07）均为**实现层默认裁定**，不涉及、也不请求变更任何 A-01~A-12 冻结基线。Q-02 已由 #5 最终 DDL 落实为 `asset_group`、Q-07 已由主理人裁定锁定，二者均不再是开放问题。

---

## 18. 验证命令汇总

> 本节区分两类事实：**§18.1 是 ops 任务 #1 已实测 PASS 的既有事实**（可直接作为验收口径）；**§18.2 是主理人裁定的构建命令**（供 #7/#9 复用）；**§18.3 是架构侧设计与单项复核命令**（架构任务本身未实际运行，交 #7/#9/#10 回填）。

### 18.1 ops 实测 PASS 基线（已实测事实，可直接写入验收口径）

> 来源：ops 任务 #1 / `00_env_setup.md` §6；主理人补充裁定转达。以下均为**已执行通过**的结论，非设计假设。

| # | 实测项 | 结果 |
|---|---|---|
| R-1 | 工具链 | `E:/WorkBuddy/2026-11-11-22-17-40/.tools/go/bin/go.exe` = `go1.22.5 windows/amd64` |
| R-2 | 依赖拉取 | 4/4 固定 pin 版本实测下载成功，`go` 指令均 ≤ 1.22.5（gin v1.10.0 / sqlite v1.29.10 / x-crypto v0.24.0 / age v1.2.0） |
| R-3 | 静态编译 | `CGO_ENABLED=0` + `go:embed` 静态编译通过，单文件 **1.44 MB** |
| R-4 | 全栈冒烟 | `go mod tidy` + `CGO_ENABLED=0 go build` 输出 `M1_STACK_OK gin=200 sqlite=1 argon2_keylen=32 age_roundtrip=true` |
| R-5 | 产物 | `stackcheck.exe` **9,304,064 B**，无同级 `.dll`；`go version -m` 含 `build CGO_ENABLED=0` |
| R-6 | 直接依赖许可证 | gin = **MIT**；sqlite / x-crypto / age = **BSD-3-Clause**（传递依赖与 M4 GPL 资源留 #10 安全门禁复核） |

### 18.2 主理人裁定的构建命令（#7 backend / #9 qa 直接复用）

```
激活环境：source .tools/goenv.sh（PowerShell 会话用 dot-source goenv.ps1）
工作目录：cd project/backend
命令序列：
  1) go mod tidy
  2) go build -trimpath -ldflags="-s -w" -o oob-m1.exe .\cmd\...
  3) go vet ./...
  4) go test ./...
```

- 该序列是 **QA/后端的最小可复用冒烟链**，与 §11.1 的 DEC-04 完整 `ldflags`（含 `-X main.Version` / `BuildTime` / `Commit`）不冲突：§11.1 是发布构建唯一入口（`scripts/build.sh`），本节是**快速验证构建**。
- 环境前提即 §8.3 表：`GOTOOLCHAIN=local`、`CGO_ENABLED=0`、`GOPROXY=https://goproxy.cn,direct`、`GOSUMDB=sum.golang.google.cn`，缓存收敛 `.tools/`。
- **禁止**在本序列中夹带 `go get -u` / `@latest`（§12.1.1）。

### 18.3 架构侧单项复核命令（本任务未实际运行，交 #7/#9/#10 回填）

```bash
# 环境激活（ops 提供）
source "E:/WorkBuddy/2026-11-11-22-17-40/.tools/goenv.sh"

# 构建（唯一入口）
bash project/scripts/build.sh            # sync_static → build → vet → test → 许可证/外链扫描

# 单项复核
cd project/backend
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o oob-m1.exe ./cmd/oob-m1
go vet ./...
go test ./...
go version -m oob-m1.exe | grep -E 'CGO_ENABLED|dep '
go list -m all
bash ../scripts/check_licenses.sh
bash ../scripts/check_no_cdn.sh

# 干净环境冒烟（#9 执行）
mkdir -p /tmp/oob-clean && cp oob-m1.exe /tmp/oob-clean/ && cd /tmp/oob-clean
export OOB_MASTER_KEY=<Base64(32B，临时生成)>
./oob-m1.exe &                            # 断网
curl -s http://127.0.0.1:8080/health
curl -s http://127.0.0.1:8080/ | head
curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8080/static/htmx.min.js
```

**验证状态声明（区分已实测与设计口径）**：
- **已实测**：§18.1 的 6 项（工具链 / 依赖拉取 / 静态编译 / 全栈冒烟 / 产物 / 直接依赖许可证）为 **ops 任务 #1 已实际执行通过**的事实，来自 `00_env_setup.md` §6，可直接作为验收口径。
- **未实际验证**：架构任务（#4）本身未执行任何构建、测试或启动命令；§18.2 构建命令、§18.3 复核命令为**设计与验收口径**，其端到端结果以 #7（实现）、#9（联调验收）、#10（安全门禁）回填为准。
- age API 与许可证结论经联网核实 `pkg.go.dev/filippo.io/age` 与上游 `scrypt.go`/LICENSE；Go 依赖版本与许可证以 ops `00_env_setup.md` §6 实测为准；DDL 以 #5 `04_m1_data_model.md` 目标运行时实测为准。

---

## 19. 架构自检

| 检查项 | 结论 |
|---|---|
| 契约能否被前后端直接实现？ | ✅ 目录/端点/片段/CSRF/错误码/字段全部到文件级与端点级，#5/#6/#7/#8 可照图施工 |
| 权限是否闭环？ | ✅ 无 RBAC 但边界写清：回环+Host+CSRF+方法守卫+只读字段保护+口令只写不可读；风险 AR-02 显式接受并三处告知 |
| 高风险点是否覆盖？ | ✅ 主密钥/密文自检/脱敏/CSRF/SSRF/SQL 注入/公式注入/GPL/CGO/单文件/启动失败页/双重 KDF 性能 均有裁定与门禁 |
| 5 个关键问题是否含糊？ | ✅ 每个均给「唯一裁定 + 理由 + 精确参数/命令 + 替代方案 + 失败处理」 |
| 是否与冻结基线冲突？ | ✅ 全文遵循 A-01~A-12，未推翻、未反问；待确认项均为实现层默认 |
| 严格模式 6 项产物 | ✅ §13 齐备（风险清单 / 测试用例 / 回滚方案 / 可判定验收 / 日志监控点 / 失败处理与补偿），另附数据库变更 10 项门禁输入 |

---

> 文档结束。作者：架构师 高见远（architect）｜ 严格模式 ｜ 简体中文
> 下游：#5 数据模型（§15）、#6 接口契约（§16）、#7 后端（§3/§5/§6/§7/§11/§12）、#8 前端（§3.2/§7/§10.3/§11.5/C-19）、#9 QA（§13.2/§18）、#10 安全门禁（§12.4/§14.5）
