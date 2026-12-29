# M1 Go 构建环境准备说明（00_env_setup）

> 项目：统一带外服务器管理工具 V1.0 · M1 基础与连接中心
> 任务编号：#1 准备 M1 Go 构建环境 ｜ 执行人：运维工程师 常无虞（ops-engineer）
> 执行模式：**严格模式**（`deployment_ops.server_prepare` + `deployment_ops.env_variables_config` + `HARD_GATES.md`）
> 日期：2026-11-11 ｜ 版本：v1.0 ｜ 状态：**已完成，环境可用，不阻塞 M1 后端开发**
> 依据：`project/docs/00_source_plan.md` 第 7.1 节（M1 提示词）、第 5 节（许可证红线）

---

## 0. 结论速览

| 项 | 结论 |
|---|---|
| 当前判断 | 工作区内已备妥 **Go 1.22.5 windows/amd64** 自包含工具链，`CGO_ENABLED=0` 静态单文件编译已实测通过 |
| 推荐动作 | 后端 / QA 使用本文 §2.4 的激活命令（或 `source .tools/goenv.sh` / `. .\.tools\goenv.ps1`）后即可开工 |
| 是否阻塞下一步 | **否**；但需 team-lead 就「依赖版本策略」做一次决策（见 R2/R3/R4） |
| 最大风险 | **默认 `GOPROXY` 下所有依赖下载失败**（`sum.golang.org` 不可达）+ **`@latest` 依赖要求 Go ≥ 1.26 触发工具链自动下载卡死**；两者均已有确定解法并在本文固化 |
| 系统影响 | 未修改系统 PATH、注册表、用户全局环境变量；未改动 `project/backend`、`project/frontend`、`project/sql` 任何内容 |

---

## 1. 上线前置检查

| 项 | 结论 | 阻塞项 |
|---|---|---|
| 方案原文已读（7.1 技术栈 / 第 5 节许可证红线） | 已读；M1 需 Go 1.22+、Gin、modernc.org/sqlite（纯 Go 无 CGO）、x/crypto/argon2 + age、go:embed、`CGO_ENABLED=0` 静态单文件 | 无 |
| 安全门禁 / 上线验收结论 | 本任务为**本地构建环境准备**，非生产部署，不触发生产上线门禁；M1 安全门禁由 `security-engineer`（任务 #10）负责，本任务不替代、不绕过 | 无 |
| 本机原有 Go | `go version` 报 command not found；`C:/Users/29424/go` 仅 GOPATH 缓存，非工具链（沿用已确认事实） | 无 |
| 公网可达性 | `proxy.golang.org` 可达；`go.dev/dl/go1.22.5.windows-amd64.zip` 302 → `dl.google.com` 可下载（本次实测 HTTP 200） | 无 |
| 磁盘空间 | E: 455G / 已用 322G / **可用 134G**；本次工具链+缓存共 1.4G，充足 | 无 |
| 工具（git 2.55 / python3 / curl 8.22 / unzip 6.00 / GNU tar 1.35） | 全部可用 | 无 |
| 回滚方案与备份 | 已定义（§9）：删除 `.tools` 即可完全回滚；无数据库对象、无破坏性变更 | 无 |
| 密钥合规 | 环境配置与脚本中**无任何口令 / 密钥**；M1 运行期主密钥由应用从环境变量或系统密钥链读取，本环境不提供、不写死 | 无 |

---

## 2. 环境与配置

### 2.1 工具链

| 项 | 值 |
|---|---|
| 工具链根目录（GOROOT） | `E:/WorkBuddy/2026-11-11-22-17-40/.tools/go` |
| go 可执行文件 | `E:/WorkBuddy/2026-11-11-22-17-40/.tools/go/bin/go.exe` |
| 版本 | `go version go1.22.5 windows/amd64` |
| 平台 | windows / amd64 / GOAMD64=v1 |
| 官方压缩包 | `.tools/_download/go1.22.5.windows-amd64.zip`（76,262,299 字节，保留以便离线重建） |
| 下载来源 | `https://go.dev/dl/go1.22.5.windows-amd64.zip` → 302 → `https://dl.google.com/go/go1.22.5.windows-amd64.zip`（HTTP 200，3.1s） |
| SHA256 | `59968438b8d90f108fd240d4d2f95b037e59716995f7409e0a322dcb996e9f42` |
| 校验方式 | 与官方 `https://go.dev/dl/?mode=json&include=all` 中该文件的 `sha256` 字段比对 → **PASS 一致** |
| 解压方式 | `unzip -q -o <zip> -d <工作区>/.tools/`（官方 zip 顶层目录即 `go/`） |
| 安装范围 | **仅工作区内**；未写入 `C:\Program Files`、未改系统 PATH / 注册表 / 用户全局环境变量 |

> 注：官方独立的 `.sha256` 文件 URL 实际返回 HTML 重定向页，故改用官方 JSON 接口取校验值；误下载的 HTML 伪校验文件已清理。

### 2.2 目录规划

| 路径 | 用途 | 体积 | 回滚 |
|---|---|---|---|
| `.tools/go/` | Go 工具链（GOROOT） | 238M | 随 `.tools` 删除 |
| `.tools/gomodcache/` | 模块下载缓存（GOMODCACHE，自包含） | 930M | 随 `.tools` 删除 |
| `.tools/gocache/` | 编译缓存（GOCACHE，自包含） | 164M | 随 `.tools` 删除 |
| `.tools/_download/` | 官方 zip 原件（离线重建用） | 75M | 随 `.tools` 删除 |
| `.tools/_probe/` | 环境验证用临时 module 与产物（非业务代码） | 11M | 随 `.tools` 删除 |
| `.tools/goenv.sh` / `.tools/goenv.ps1` | 环境激活脚本 | 数 KB | 随 `.tools` 删除 |
| `project/docs/00_env_setup.md` | 本文档（**唯一在 `.tools` 之外的产物**） | 数 KB | 需单独删除 |

`.tools` 合计 **1.4G**。将 `GOMODCACHE` / `GOCACHE` 一并收敛到 `.tools` 内，是为了保证「删除 `.tools` 即完全回滚」，不污染用户全局 `C:/Users/29424/go`。

### 2.3 环境变量表

| 变量 | 用途 | 示例值（脱敏；无密钥） | 必须 |
|---|---|---|---|
| `GOROOT` | 指定自包含工具链根目录 | `E:/WorkBuddy/2026-11-11-22-17-40/.tools/go`（PowerShell 用 `E:\...`） | 是 |
| `PATH` | 前置 `$GOROOT/bin`，使 `go` 可调用 | `$GOROOT/bin;$PATH`（PS）／`/e/.../go/bin:$PATH`（Git Bash，见下） | 是 |
| `GOPROXY` | 模块代理；**本案必须使用可达镜像** | `https://goproxy.cn,direct` | 是 |
| `GOSUMDB` | 校验库；保留完整性校验，不关闭 | `sum.golang.google.cn` | 是 |
| `GOTOOLCHAIN` | **禁止 Go 自动下载/切换工具链**（否则遇高版本依赖会卡死） | `local` | 是 |
| `CGO_ENABLED` | M1 验收要求静态编译、零外部运行时依赖 | `0` | 是 |
| `GOMODCACHE` | 模块缓存收敛到工作区，保证干净回滚 | `E:/.../.tools/gomodcache` | 推荐 |
| `GOCACHE` | 编译缓存收敛到工作区 | `E:/.../.tools/gocache` | 推荐 |
| `GOOS` / `GOARCH` | 目标平台（M1 本机验证） | `windows` / `amd64` | 可选 |
| `GOFLAGS` | 默认不设置；避免隐式改变依赖解析 | — | — |
| **M1 主密钥** | **本环境不提供、不设置、不写死**；由 M1 应用在运行时从环境变量或系统密钥链读取 | 无 | 见 §13 |

**关键坑（实测踩到并已修复）**：Go 原生程序需要 `GOROOT` 为 Windows 形式 `E:/...`，但 **Git Bash 的 `PATH` 不识别 `E:/...`**，必须用 POSIX 形式 `/e/...`。`.tools/goenv.sh` 已用 `cygpath` 自动转换并做 PATH 去重；PowerShell 侧无此问题。

**环境变量作用域**：以上变量均通过脚本/内联命令在**当前 shell 会话**内设置，重开终端需重新激活；不会持久化为系统级配置。

### 2.4 可复制的开发 / 构建命令

#### PowerShell（推荐，Windows 原生）

```powershell
# 方式 A：一键激活（必须 dot-source，才会留在当前会话）
. "E:\WorkBuddy\2026-11-11-22-17-40\.tools\goenv.ps1"
Set-Location "E:\WorkBuddy\2026-11-11-22-17-40\project\backend"
go mod tidy
go build -trimpath -ldflags="-s -w" -o oob-m1.exe .\cmd\...
go vet ./...
go test ./...

# 方式 B：单行内联（不依赖执行策略，复制即用）
$env:GOROOT="E:\WorkBuddy\2026-11-11-22-17-40\.tools\go"; $env:PATH="$env:GOROOT\bin;$env:PATH"; $env:GOPROXY="https://goproxy.cn,direct"; $env:GOSUMDB="sum.golang.google.cn"; $env:GOTOOLCHAIN="local"; $env:CGO_ENABLED="0"; $env:GOMODCACHE="E:\WorkBuddy\2026-11-11-22-17-40\.tools\gomodcache"; $env:GOCACHE="E:\WorkBuddy\2026-11-11-22-17-40\.tools\gocache"; go version
```

> 若 PowerShell 执行策略阻止 `. goenv.ps1`，用方式 B；或临时 `Set-ExecutionPolicy -Scope Process -ExecutionPolicy Bypass -Force`（仅当前进程，不改系统策略）。

#### Git Bash

```bash
# 方式 A：一键激活
source "E:/WorkBuddy/2026-11-11-22-17-40/.tools/goenv.sh"
cd "E:/WorkBuddy/2026-11-11-22-17-40/project/backend"
go mod tidy
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o oob-m1.exe ./cmd/...
go vet ./...
go test ./...

# 方式 B：单行内联（注意 GOROOT 与 PATH 必须写成两条语句，不可在同一 export 中引用）
export GOROOT="E:/WorkBuddy/2026-11-11-22-17-40/.tools/go"
export PATH="$(cygpath -u "$GOROOT")/bin:$PATH"
export GOPROXY="https://goproxy.cn,direct" GOSUMDB="sum.golang.google.cn" GOTOOLCHAIN=local CGO_ENABLED=0 GOMODCACHE="E:/WorkBuddy/2026-11-11-22-17-40/.tools/gomodcache" GOCACHE="E:/WorkBuddy/2026-11-11-22-17-40/.tools/gocache"
go version
```

> `go.mod` 建议固定直接依赖版本（见 §6.2），并设置 `go 1.22.5`；**禁止执行 `go get -u` / 直接 `@latest`**，理由见 R2/R3。

---

## 3. 部署步骤（按顺序，含本次实际执行记录）

| 步骤 | 操作 | 命令（可复现） | 本次实际结果 |
|---|---|---|---|
| 1 | 建目录 | `mkdir -p .tools/_download .tools/_probe/{hello/assets,deps,buildcheck}` | 成功 |
| 2 | 下载工具链 | `curl -fL --retry 3 --connect-timeout 20 -o .tools/_download/go1.22.5.windows-amd64.zip https://go.dev/dl/go1.22.5.windows-amd64.zip` | HTTP 200，76,262,299 B，3.1s |
| 3 | 完整性校验 | `sha256sum <zip>` 对比 go.dev/dl JSON 的 `sha256` | **PASS**（值一致） |
| 4 | 解压 | `unzip -q -o <zip> -d .tools/` | 生成 `.tools/go/`，238M |
| 5 | 版本验证 | `.tools/go/bin/go.exe version` | `go version go1.22.5 windows/amd64` |
| 6 | 环境隔离验证 | `command -v go`（未激活会话） | not found，系统 PATH 未污染 |
| 7 | 静态编译探针 A | `CGO_ENABLED=0 go build`（含 `go:embed` 的最小程序） | 编译+运行成功，`go version -m` 显示 `CGO_ENABLED=0` |
| 8 | 依赖可达性探测 | `go mod download -json <4 模块>@latest` | **失败**（见 §6.2 / R1/R2）→ 触发排障 |
| 9 | 端点连通性诊断 | `curl` 逐个探测 sumdb / 各 proxy | 定位根因，确定修复配置 |
| 10 | 依赖验证 B（固定版本 + 修复配置） | `GOTOOLCHAIN=local go mod download -json <模块>@<兼容版本>` | **4/4 成功** |
| 11 | 全栈冒烟编译 | `go mod tidy` + `CGO_ENABLED=0 go build` + 运行 | **成功**，产出单文件 9.3M（§6.3） |
| 12 | 许可证核对 | 读取 `gomodcache` 内各模块 LICENSE | MIT / BSD-3，符合红线（§6.4） |
| 13 | 环境脚本落地并实测 | `source goenv.sh` / `. goenv.ps1` | 均通过，含幂等性验证 |
| 14 | 最终验收检查 | 见 §12 | 全部 PASS |

**部署顺序结论**：下载 → 校验 → 解压 → 会话级环境变量 → 依赖解析 → 静态编译验证 → 交付命令。本任务无数据库、无后端/前端进程、无网关，故不涉及「数据库 → 后端 → 前端 → 网关」的发布顺序。

---

## 4. 数据库初始化与备份

- 本任务**不涉及任何数据库变更**，未执行任何 DDL/DML，符合「禁止没有备份就做破坏性变更」门禁。
- M1 运行期使用 `modernc.org/sqlite`（纯 Go，本地文件库），数据库文件由**后端实现阶段**（任务 #7）创建，不属于环境准备范围。
- 本次已验证该驱动在 `CGO_ENABLED=0` 下可用：`sql.Open("sqlite", ":memory:")` + `Ping` + `SELECT 1` 均通过（§6.3）。
- 备份/回滚：环境层无数据库对象；`.tools` 内亦无运行期数据文件，删除 `.tools` 不影响任何业务数据。
- 提醒后端/QA：M1 生成的 `*.db` 属于运行期数据，需按 `deployment_ops.database_init_backup` 另行制定备份与迁移策略（M1 阶段建议至少明确文件路径、初始化方式、清空/重置步骤）。

---

## 5. 灰度与观察指标

本任务非线上发布，**无灰度批次、无流量切换**。以下为「环境就绪度」观察指标，供后端/QA 在每次构建时对照：

| 指标 | 阈值 / 期望 | 处置 |
|---|---|---|
| `go version` | 恒为 `go1.22.5 windows/amd64` | 出现其它版本 → 检查 `GOROOT` / `GOTOOLCHAIN` |
| 依赖下载单模块耗时 | ≤ 30s（本次 0–9s） | > 60s → 检查 `GOPROXY` / `GOSUMDB` 可达性 |
| `go mod tidy` 退出码 | 0 | 非 0 → 按 §11 排障 |
| sumdb 校验 | 正常生成 `go.sum`，无 `verifying go.mod` 报错 | 报错 → 切 §11「sumdb 校验失败」 |
| 工具链切换 | 输出中**不得**出现 `switching to goX.Y` | 出现 → 立即确认 `GOTOOLCHAIN=local` 并 pin 版本 |
| `CGO_ENABLED` | `go env CGO_ENABLED` = `0`；`go version -m` 含 `build CGO_ENABLED=0` | 为 1 → 静态化失败，禁止进入验收 |
| 构建产物 | 单个 `.exe` 文件，`go version -m` 可见 dep 清单 | 产物缺失/附带 dll → 失败 |
| 磁盘可用空间 | ≥ 5G | < 5G → 清理 `_download` / `gocache` |
| 系统 PATH | 未激活会话 `command -v go` 为 not found | 出现 go → 存在全局污染，需排查 |

---

## 6. 验证结果

### 6.1 工具链验证

| 编号 | 验证命令 | 期望 | 实测 | 判定 |
|---|---|---|---|---|
| V-01 | `<ROOT>/.tools/go/bin/go.exe version` | `go version go1.22.5 windows/amd64` | 一致 | PASS |
| V-02 | `sha256sum <zip>` vs 官方 JSON | 哈希一致 | `59968438…e9f42` 一致 | PASS |
| V-03 | `go env GOROOT GOVERSION GOOS GOARCH` | 指向 `.tools/go`、windows/amd64 | 一致 | PASS |
| V-04 | `command -v go`（未激活） | not found | not found | PASS |
| V-05 | `CGO_ENABLED=0 go build`（go:embed 程序）+ 运行 | 编译成功、单文件、embed 生效 | `M1_TOOLCHAIN_OK embed=v1.22.5-embed-ok`，1,438,720 B | PASS |
| V-06 | `go version -m hello.exe` | 含 `build CGO_ENABLED=0`、`-buildmode=exe` | 含 | PASS |

> `file` 命令在本机 Git Bash 不可用；已用 Go 官方 `go version -m` 替代判定，结论不受影响（如实记录）。

### 6.2 依赖可用性（核心）

**A 组：默认配置 `GOPROXY=https://proxy.golang.org,direct` + 默认 `GOSUMDB=sum.golang.org`，`@latest`** —— 全部失败，用于暴露风险：

| 模块 | 解析到的版本 | 结果 | 失败原因 | 耗时 |
|---|---|---|---|---|
| `github.com/gin-gonic/gin` | v1.12.0 | **失败** | `verifying go.mod: initializing sumdb.Client … Get "https://sum.golang.org/…"` | 25s |
| `modernc.org/sqlite` | v1.62.0 | **失败** | 同上 | 24s |
| `golang.org/x/crypto` | v0.58.0 | **失败** | 同上 | 23s |
| `filippo.io/age` | v1.3.2 | **失败** | 同上 | 22s |

端点探测结论：

| 端点 | 结果 |
|---|---|
| `https://sum.golang.org/supported` | **CONNECT tunnel failed, 502**（不可达，根因） |
| `https://proxy.golang.org/sumdb/sum.golang.org/supported` | 404（官方 proxy 不代理校验库，Go 因此回退直连并超时） |
| `https://goproxy.cn` | **200**（0.18s） |
| `https://goproxy.io` | 200（3.29s，备选） |
| `https://sum.golang.google.cn/supported` | 404（注：单独探测为 404，但配合 `goproxy.cn` 时 Go 客户端校验实际通过，见 B 组） |

**B 组：修复配置 `GOPROXY=https://goproxy.cn,direct` + `GOSUMDB=sum.golang.google.cn` + `GOTOOLCHAIN=local`，固定兼容版本** —— 全部成功：

| 模块 | 固定版本 | 下载 | 声明 `go` 指令 | 与 go1.22.5 | 耗时 |
|---|---|---|---|---|---|
| `github.com/gin-gonic/gin` | **v1.10.0** | 成功（已落盘 `gomodcache`） | `go 1.20` | 兼容 | 2s |
| `modernc.org/sqlite` | **v1.29.10** | 成功 | `go 1.20` | 兼容 | 9s |
| `golang.org/x/crypto` | **v0.24.0** | 成功 | `go 1.18` | 兼容 | 0s |
| `filippo.io/age` | **v1.2.0** | 成功 | `go 1.19` | 兼容 | 1s |

> 上述 4 个版本为 2024 年与 Go 1.22.5 同期版本，**建议由 architect / backend-engineer 在 `go.mod` 中固化**，理由见 R2/R3。
> 另实测：在 `@latest` 下 `golang.org/x/crypto@v0.58.0 requires go >= 1.26.0; switching to go1.26.11`，进程因自动下载工具链卡死超时（EXIT=124）；设置 `GOTOOLCHAIN=local` 后该行为被禁止，改为明确报错。

### 6.3 全栈冒烟编译（直接坐实 M1「go build 产出单文件」验收）

在 `.tools/_probe/buildcheck/` 独立临时 module 中，用最小探测程序同时调用 4 个库（Gin `httptest` 请求 / modernc sqlite `SELECT 1` / argon2 派生 / age 加解密闭环），`go.mod` 固定 §6.2 B 组版本：

| 步骤 | 命令 | 结果 |
|---|---|---|
| 传递依赖解析 | `go mod tidy` | **EXIT=0**，全部传递依赖均为 2024 年同期版本 |
| 静态编译 | `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o stackcheck.exe .` | **BUILD_EXIT=0** |
| 运行 | `./stackcheck.exe` | `M1_STACK_OK gin=200 sqlite=1 argon2_keylen=32 age_roundtrip=true` |
| 构建元数据 | `go version -m stackcheck.exe` | `go1.22.5`；`build CGO_ENABLED=0`；dep 清单含 gin v1.10.0 / x-crypto v0.24.0 / age v1.2.0 等 |
| 产物 | `stackcheck.exe` | **9,304,064 字节单文件**，无附带 dll / 无外部运行时依赖 |

结论：**Go 1.22.5 + 固定依赖版本 + `CGO_ENABLED=0` 完全满足 M1 静态单文件验收**，且 `go:embed` 已在 V-05 单独验证。

### 6.4 许可证合规核对（方案第 5 节红线）

| 模块 | LICENSE 文件首行/条款特征 | 判定 | 红线 |
|---|---|---|---|
| `github.com/gin-gonic/gin v1.10.0` | `The MIT License (MIT)` | MIT | 合规 |
| `modernc.org/sqlite v1.29.10` | BSD 3-Clause 条款文本 | BSD-3 | 合规 |
| `golang.org/x/crypto v0.24.0` | BSD 3-Clause 条款文本 | BSD-3 | 合规 |
| `filippo.io/age v1.2.0` | BSD 3-Clause 条款文本 | BSD-3 | 合规 |

- 4 个直接依赖均为 **MIT / BSD-3**，无 GPL 组件被静态链接进主程序，符合 M1 约束「所有依赖必须 MIT/BSD/Apache 兼容」及方案第 5 节「GPL 组件仅作独立资源分发、绝不静态链接」红线。
- 本次仅核对 **直接依赖**。传递依赖（gin 的 sonic / validator、modernc 的 libc / gc 等）以及 M4 的 iPXE / wimboot（GPLv2）**必须在 M1 安全门禁（任务 #10）与 M4 阶段逐一复核**，本环境准备不替代该项检查。
- 方案第 5 节原文将 `x/crypto（age）` 并列登记为 `BSD-3 / BSD`，本次实测确认 age 为 BSD-3-Clause，与登记一致。

### 6.5 未实际验证 / 明确标注项

| 项 | 说明 |
|---|---|
| 回滚删除操作 | **未实际执行**（删除将销毁本次产物）；命令与验证方式见 §9，已逐条给出 |
| 交叉编译 / 多架构 / 国产 OS | 属 M6（任务范围外），本次仅验证 windows/amd64 |
| `file` 命令判定文件类型 | 本机不可用，已用 `go version -m` 替代 |
| `sum.golang.google.cn` 校验链路细节 | 单独探测 `/supported` 返回 404，但配合 `goproxy.cn` 时 Go 客户端校验与 `go.sum` 生成均成功；未抓包深究代理内部路径 |
| 真实生产构建 | 本次为工作区本地环境，无生产部署；上线门禁由其他任务负责 |
| 依赖 `@latest` 在 Go 1.22.5 下编译 | 已确认**不可行**（需 Go ≥ 1.26），未尝试升级工具链编译 |

---

## 7. 风险清单（严格模式必填）

| 编号 | 风险 | 影响范围 | 触发条件 | 严重度 | 处置 | 状态 |
|---|---|---|---|---|---|---|
| R1 | `sum.golang.org` 直连不可达（502），默认 `GOPROXY` 下所有依赖下载失败 | 后端、QA 全部构建 | 使用默认 `GOSUMDB` | **高** | 改用 `GOPROXY=https://goproxy.cn,direct` + `GOSUMDB=sum.golang.google.cn`（实测 4/4 成功） | **已缓解，配置已固化** |
| R2 | 依赖 `@latest` 已是 2026 年版本，`x/crypto@v0.58.0` 要求 `go >= 1.26.0`，触发 Go 工具链自动下载并卡死 | M1 构建中断、阻塞验收 | 用 `@latest` / `go get -u` 且未设 `GOTOOLCHAIN=local` | **高** | 强制 `GOTOOLCHAIN=local`；`go.mod` pin §6.2 B 组版本 | **已缓解；需 team-lead 确认版本策略** |
| R3 | 后端若在实现时自行 `go get` 最新版，会重新触发 R2 | M1 交付物无法构建 | 未遵循固定版本约束 | 高 | 本文 §2.4 / §13 明令禁止 `go get -u`；建议 architect 在接口/架构文档中同步该约束 | **待后端落实** |
| R4 | 若项目决定采用最新生态依赖，需升级工具链至 Go 1.26+ | 环境基线需重建 | team-lead / architect 决策 | 中 | 方案原文要求「Go 1.22+」，升级不违背方案；但需重新下载 zip、校验 SHA256、重跑 §12 全部验收，成本约 10 分钟 | **待决策** |
| R5 | `GOPROXY` 依赖第三方镜像 `goproxy.cn` 可用性 | 依赖拉取 | 镜像故障 / 网络策略变化 | 中 | 备选 `https://goproxy.io,direct`（实测 200）；最坏 `GOSUMDB=off` 应急（见 R11 与 §11，需记录并事后复核 `go.sum`） | 已有预案 |
| R6 | 依赖许可证未逐一全量核对（含传递依赖、M4 GPL 资源） | 合规 / 发布 | 直接发布 | 中 | 已在 §6.4 核对 4 个直接依赖；移交 M1 安全门禁（#10）与 M4 复核 | **待后续任务** |
| R7 | `.tools` 体积 1.4G；删除 `.tools` 会同时清空模块缓存，重建需联网 | 回滚后重建 | 执行回滚 | 低 | E 盘可用 134G；保留 `_download` zip 可离线恢复工具链，缓存可重新拉取 | 可接受 |
| R8 | 环境变量仅会话级有效，新开终端忘记激活 | 单次构建失败 | 新终端直接敲 `go` | 低 | 提供 `goenv.sh` / `goenv.ps1` 与内联命令；脚本末尾输出 `go version` 作为激活反馈 | **已缓解** |
| R9 | Git Bash 的 `PATH` 不识别 `E:/...` 盘符形式 | `go` 找不到 | 直接照抄 PowerShell 写法 | 中 | `goenv.sh` 已用 `cygpath` 转 POSIX 路径并做 PATH 去重，实测通过 | **已修复** |
| R10 | 未设置全局 Go，其他依赖全局 `go` 的工具会找不到 | 团队协作 | 其他脚本假设全局 go | 低 | 统一按 §2.4 激活；此为「不改系统环境」约束的预期代价 | 已接受 |
| R11 | 应急关闭 `GOSUMDB=off` 会丧失模块完整性校验 | 供应链安全 | 镜像全面不可达 | 中 | 仅作临时止血，须记录时间/操作人/模块清单，恢复后立即重跑 `go mod verify` 并复核 `go.sum` | 预案 |
| R12 | 探测用临时程序含样本字节 `env-probe-sample` | 误判为硬编码口令 | 代码扫描 | 低 | 已在源码注释标明为探测样本、非任何真实口令；全部位于 `.tools/_probe`，随回滚删除 | 已说明 |

---

## 8. 测试用例与验证命令（严格模式必填）

| 编号 | 场景类型 | 命令 | 期望结果 | 实测 |
|---|---|---|---|---|
| TC-01 | 正常 | `<ROOT>/.tools/go/bin/go.exe version` | `go version go1.22.5 windows/amd64` | PASS |
| TC-02 | 正常 | `go env GOROOT GOPROXY GOSUMDB GOTOOLCHAIN CGO_ENABLED` | 值与 §2.3 一致 | PASS |
| TC-03 | 正常 | `CGO_ENABLED=0 go build -trimpath -o hello.exe .`（含 `go:embed`） | 编译成功，运行打印 embed 内容 | PASS |
| TC-04 | 正常 | `go mod download -json <模块>@<固定版本>` ×4 | 4/4 EXIT=0，落盘 `gomodcache` | PASS |
| TC-05 | 正常（端到端） | `go mod tidy` + `CGO_ENABLED=0 go build` + 运行 `stackcheck.exe` | `M1_STACK_OK … age_roundtrip=true`，单文件 | PASS |
| TC-06 | 异常 | 默认配置下 `go mod download <模块>@latest` | 明确失败（`sumdb.Client` 错误），**用于验证风险识别** | PASS（符合预期） |
| TC-07 | 异常 | `@latest` + 未设 `GOTOOLCHAIN` | `requires go >= 1.26.0; switching to go1.26.11` 并超时 | PASS（符合预期） |
| TC-08 | 边界 | `GOTOOLCHAIN=local` + `@latest` | 禁止自动切换，改为明确报错而非静默下载 | PASS |
| TC-09 | 异常 | 默认 `GOROOT` 未设置 / 路径写成 PowerShell 形式用于 Bash | 及时发现路径坑（已修复脚本） | PASS（已修复） |
| TC-10 | 重复 / 幂等 | 连续 `source goenv.sh` 3 次，统计 PATH 中工具链 bin 条目数 | 恒为 1，不膨胀 | PASS（=1） |
| TC-11 | 隔离 / 权限 | 未激活会话 `command -v go`；`ls -A project/{backend,frontend,sql,tests,scripts}` | not found；5 个目录均 0 条目 | PASS |
| TC-12 | 完整性 | `sha256sum <zip>` 对比官方 JSON | 一致 | PASS |
| TC-13 | 合规 | 读取 4 个模块 LICENSE | 仅 MIT / BSD-3，无 GPL | PASS |
| TC-14 | 回滚 | `rm -rf .tools`（**未实际执行**） | 删除后系统无残留、业务目录不受影响 | 未实际验证，命令见 §9 |

---

## 9. 回滚方案（严格模式必填）

### 9.1 影响面

| 层面 | 变更内容 | 回退方式 |
|---|---|---|
| 代码 | **无业务代码改动**；仅 `.tools/_probe/` 下环境探测程序（非业务代码） | 随 `.tools` 删除 |
| 配置 | **未改**系统 PATH / 注册表 / 用户全局环境变量；仅会话内 export | 关闭终端即自动失效，无需操作 |
| 工具链 | `.tools/go/`（解压产物） | 删除 `.tools` |
| 第三方依赖 / 缓存 | `.tools/gomodcache/`、`.tools/gocache/` | 删除 `.tools` |
| 数据库 | 无数据库对象、无 DDL/DML | 无需回退 |
| 文档 | `project/docs/00_env_setup.md`（唯一 `.tools` 外产物） | 单独删除 |
| 业务目录 | `project/{backend,frontend,sql,tests,scripts}` 全程 0 改动 | 无需回退 |

### 9.2 一键回滚命令

```powershell
# PowerShell（回滚前如需离线重建能力，请先备份 zip 到工作区外）
Copy-Item "E:\WorkBuddy\2026-11-11-22-17-40\.tools\_download\go1.22.5.windows-amd64.zip" "E:\go1.22.5.windows-amd64.zip.bak"
Remove-Item -Recurse -Force "E:\WorkBuddy\2026-11-11-22-17-40\.tools"
Remove-Item -Force "E:\WorkBuddy\2026-11-11-22-17-40\project\docs\00_env_setup.md"
```

```bash
# Git Bash
cp "E:/WorkBuddy/2026-11-11-22-17-40/.tools/_download/go1.22.5.windows-amd64.zip" "E:/go1.22.5.windows-amd64.zip.bak"
rm -rf "E:/WorkBuddy/2026-11-11-22-17-40/.tools" "E:/WorkBuddy/2026-11-11-22-17-40/project/docs/00_env_setup.md"
```

### 9.3 回滚后验证

```bash
command -v go || echo "OK: 系统 PATH 无 go 残留"
ls -A "E:/WorkBuddy/2026-11-11-22-17-40/"        # 期望：仅 project
ls -A "E:/WorkBuddy/2026-11-11-22-17-40/project/" # 期望：backend docs frontend scripts sql tests
ls -A "E:/WorkBuddy/2026-11-11-22-17-40/project/docs/" # 期望：不再有 00_env_setup.md
```

### 9.4 重建（回滚后需恢复时）

按 §3 步骤 1–5 重新执行；若已备份 zip，可跳过下载，但**必须重新做 SHA256 校验**后再解压：

```bash
sha256sum "E:/go1.22.5.windows-amd64.zip.bak"   # 期望 59968438b8d9…e9f42
unzip -q -o "E:/go1.22.5.windows-amd64.zip.bak" -d "E:/WorkBuddy/2026-11-11-22-17-40/.tools/"
```

> 回滚演练（TC-14）**未实际执行**，以免销毁本次交付产物；命令与验证步骤已完整给出，可在需要时按序执行。

---

## 10. 监控与告警清单 / 日志与监控点（严格模式必填）

本环境为**本地构建工具链**，无常驻服务、无生产流量，故不接入 APM/告警系统；以下为构建链路可观测点。

| 监控点 | 采集方式 / 日志入口 | 告警阈值 | 排查入口 |
|---|---|---|---|
| 工具链版本 | `go version`（激活脚本每次输出） | 非 `go1.22.5` | `go env GOROOT`、`GOTOOLCHAIN` |
| 环境激活状态 | `go env GOROOT GOPROXY GOSUMDB GOTOOLCHAIN CGO_ENABLED` | 任一与 §2.3 不符 | 重新 `source goenv.sh` |
| 依赖下载 | `go mod tidy` / `go mod download` 标准输出 | 出现 `verifying go.mod`、`timeout`、`dial tcp` | §11「sumdb / 下载超时」 |
| 工具链自动切换 | 构建日志中搜索 `switching to go` | 出现即告警 | 确认 `GOTOOLCHAIN=local` + pin 版本 |
| 静态化结果 | `go version -m <产物>` | 缺 `build CGO_ENABLED=0` | 检查 `CGO_ENABLED`、是否引入 CGO 依赖 |
| 产物完整性 | `ls -la <产物>`、`go version -m` | 产物缺失 / 出现附带 dll | 重新构建 |
| 构建日志留存 | 建议 `go build ... 2>&1 | tee <工作区>/build.log` | — | 日志不要写入版本库；含路径但不含密钥 |
| 磁盘水位 | `df -h E:/` | 可用 < 5G | 清理 `_download` / `gocache` |
| 许可证变更 | 新增依赖时读取其 LICENSE | 出现 GPL/LGPL/AGPL | 立即停止合入，转安全门禁 |

**关键链路排查路径**：`go version` → `go env` → `go mod download` → `go mod tidy` → `go build` → `go version -m` → 产物运行。任一步失败即按 §11 对应条目处置，不跳步。

---

## 11. 失败处理方案（严格模式必填）

| 故障 | 典型现象 | 处置步骤 |
|---|---|---|
| 工具链下载 502 / 超时 | `curl: (7) CONNECT tunnel failed` | ① 重试 `curl -fL --retry 3`；② 改镜像 `https://goproxy.cn/dl/` 或 `https://golang.google.cn/dl/`；③ 用已备份 zip 离线重建并重做 SHA256 校验；④ 仍失败则上报 team-lead（保持任务 in_progress） |
| sumdb 校验失败 | `verifying go.mod: initializing sumdb.Client … Get "https://sum.golang.org"` | ① 确认 `GOSUMDB=sum.golang.google.cn` + `GOPROXY=https://goproxy.cn,direct`（本案已验证可用）；② 备选 `https://goproxy.io,direct`；③ 最后手段 `GOSUMDB=off`（**须记录并事后 `go mod verify` + 人工复核 `go.sum`**，见 R11） |
| `requires go >= 1.26.0` | 依赖版本过高 | ① 立即停止使用 `@latest`；② `go.mod` pin §6.2 B 组版本；③ `go mod tidy` 重解析；④ 若确需最新依赖 → 走 R4 升级工具链并重跑全部验收 |
| `switching to go1.26.11` 卡死 | 进程长时间无输出 / EXIT=124 | ① `GOTOOLCHAIN=local`（已在脚本固化）；② 检查 `go.mod` 是否被写入 `toolchain` 指令，有则删除；③ 清理后重跑 |
| 编译报 CGO / gcc 相关 | `gcc: not found`、`C source files not allowed` | ① 确认 `CGO_ENABLED=0`；② 确认未误引入 CGO 依赖（M1 用 `modernc.org/sqlite` 而非 `mattn/go-sqlite3`）；③ `go env CGO_ENABLED` 复核 |
| `go: command not found` | 新终端直接敲 `go` | ① `source .tools/goenv.sh` / `. .\.tools\goenv.ps1`；② Git Bash 确认 PATH 为 `/e/.../go/bin` 形式（R9）；③ 或用绝对路径 `…/.tools/go/bin/go.exe` |
| `GOROOT` 找不到 / 路径混乱 | `cannot find GOROOT` | ① 确认 `GOROOT` 为 `E:/...`（Go 原生）而 PATH 为 `/e/...`（Git Bash）；② 不要在同一条 `export` 里同时引用尚未生效的 `GOROOT` |
| `go.sum` 校验冲突 | `checksum mismatch` | ① 不要手工改 `go.sum`；② `go clean -modcache` 后按固定配置重跑 `go mod tidy`；③ 若曾 `GOSUMDB=off`，重新开启校验并复核 |
| 磁盘不足 | `no space left on device` | ① 清理 `.tools/gocache` 与 `.tools/_download`；② `.tools/_probe` 可整目录删除（仅为验证产物）；③ 保留 `.tools/go` 与 `gomodcache` |
| 部分成功 / 依赖下载中断 | 仅部分模块落盘 | `go mod download` 可**安全重复执行**（幂等）；重跑即可补齐，无需清理缓存 |
| 镜像整体不可达 | 全部 proxy 超时 | 上报 team-lead 作为阻塞项；已下载的 `gomodcache` 可支撑离线构建（`GOPROXY=off go build`），不丢失已有成果 |

---

## 12. 验收标准（可执行、可判定）

| 编号 | 判定命令 | 通过条件 | 实测 |
|---|---|---|---|
| AC-01 | `<ROOT>/.tools/go/bin/go.exe version` | 精确输出 `go version go1.22.5 windows/amd64` | **PASS** |
| AC-02 | `go env GOROOT` | `E:/WorkBuddy/2026-11-11-22-17-40/.tools/go` | **PASS** |
| AC-03 | `command -v go`（未激活会话） | not found，证明系统 PATH / 注册表 / 全局环境变量未被修改 | **PASS** |
| AC-04 | `sha256sum <zip>` vs go.dev/dl JSON | 值一致 | **PASS** |
| AC-05 | `CGO_ENABLED=0 go build` + `go version -m <产物>` | 编译退出码 0 且含 `build CGO_ENABLED=0` | **PASS** |
| AC-06 | `<ROOT>/.tools/_probe/buildcheck/stackcheck.exe` | 输出 `M1_STACK_OK gin=200 sqlite=1 argon2_keylen=32 age_roundtrip=true` | **PASS** |
| AC-07 | 4 个 `go mod download -json <模块>@<固定版本>` | 4/4 EXIT=0，`Dir` 已落盘，声明 `go` 指令 ≤ 1.22.5 | **PASS** |
| AC-08 | 读取 4 个模块 LICENSE | 仅 MIT / BSD-3，无 GPL 静态链接 | **PASS** |
| AC-09 | `source .tools/goenv.sh` / `. .\.tools\goenv.ps1` | 两者均输出 `go version go1.22.5 windows/amd64`；重复 source 后 PATH 条目数 = 1 | **PASS** |
| AC-10 | `ls -A project/{backend,frontend,sql,tests,scripts}` | 5 个目录均 0 条目（未改动业务内容） | **PASS** |
| AC-11 | §9.2 回滚命令 + §9.3 验证 | 删除后无残留、业务目录不受影响 | **未实际执行**（命令已给出，属预期可判定） |

**总体判定：AC-01 ~ AC-10 全部 PASS，环境可交付；AC-11 为回滚演练，按需执行。**

---

## 13. 运维手册要点

1. **每次新开终端先激活**：`. "E:\...\goenv.ps1"`（PS，必须 dot-source）或 `source "E:/.../goenv.sh"`（Bash）。脚本末尾会打印 `go version` 作为激活成功反馈。
2. **构建固定姿势**：`go mod tidy` → `CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o oob-m1.exe ./cmd/...` → `go vet ./...` → `go test ./...` → `go version -m oob-m1.exe` 确认静态化。
3. **依赖管理红线**：
   - `go.mod` 固定 `go 1.22.5` 与 §6.2 B 组 4 个直接依赖版本；
   - **禁止 `go get -u`、禁止 `@latest`、禁止引入 `mattn/go-sqlite3`（CGO）**；
   - 新增任何依赖前，先核对其 `go` 指令 ≤ 1.22.5 与 LICENSE（MIT/BSD/Apache），并同步安全门禁；
   - 保持 `GOTOOLCHAIN=local`，出现 `switching to goX.Y` 立即停下排查。
4. **凭据安全**：本环境不提供、不写死任何主密钥。M1 运行期主密钥由应用从环境变量或系统密钥链读取；构建产物与日志中不得出现明文口令（方案 7.1 约束）。
5. **许可证红线**（方案第 5 节）：GPL 组件（iPXE、wimboot）只能作为独立资源分发/内嵌，绝不静态链接；M4 引入前逐一核对。
6. **升级工具链**：若决定升级（R4），须重新下载 → SHA256 校验 → 解压到新目录 → 修改 `goenv.*` 的 `GOROOT` → 重跑 §12 全部 AC → 更新本文档版本号。不要在原目录覆盖解压。
7. **空间维护**：`.tools/_probe`（验证产物）、`.tools/_download`（原始 zip）、`.tools/gocache` 可按需清理；清理 `gomodcache` 会导致下次构建需重新联网拉取。
8. **不要做的事**：不要写系统 PATH / 注册表 / 用户全局环境变量；不要把 `.tools` 提交到版本库；不要在 `project/backend` 之外编写业务代码；不要手工编辑 `go.sum`。
9. **可能返工的点**：若 team-lead 决定改用最新依赖（R4），§2.3 的 `GOTOOLCHAIN` / 版本 pin 策略与 §6 全部验证结果需重做——这是本次最可能的返工来源，建议尽早决策。

---

## 14. 迭代 / 发布说明与移交事项

**环境基线 v1.0（2026-11-11）变更记录**

| 类型 | 内容 |
|---|---|
| 新增 | 工作区自包含 Go 1.22.5 工具链（`.tools/go`），SHA256 已校验 |
| 新增 | 会话级环境配置与两个激活脚本（`.tools/goenv.sh` / `.tools/goenv.ps1`） |
| 新增 | 依赖拉取可行配置：`goproxy.cn` + `sum.golang.google.cn` + `GOTOOLCHAIN=local` |
| 新增 | M1 依赖兼容版本基线（gin v1.10.0 / sqlite v1.29.10 / x-crypto v0.24.0 / age v1.2.0） |
| 新增 | 本文档 `project/docs/00_env_setup.md` |
| 无改动 | `project/backend`、`project/frontend`、`project/sql`、`project/tests`、`project/scripts`；系统 PATH / 注册表 / 用户全局环境变量 |

**移交事项**

| 对象 | 事项 |
|---|---|
| team-lead（齐活林） | ① 决策「依赖版本策略」：采用固定兼容版本（推荐，零额外成本）还是升级工具链至 Go 1.26+（R4）；② 将 R2/R3 结论同步给 architect / backend-engineer |
| architect（#4、#6） | 在技术架构 / 目录规范中固化 `go 1.22.5`、4 个依赖版本、`GOTOOLCHAIN=local`、`CGO_ENABLED=0`；明确 M1 主密钥来源（环境变量 / 系统密钥链），不写死 |
| backend-engineer（#7） | 直接按 §2.4 激活环境开工；`go.mod` 使用 §6.2 B 组版本；禁止 `@latest` / `go get -u` / CGO 版 sqlite |
| qa-engineer（#9） | 使用 §12 的 AC-01~AC-10 作为环境验收清单；验收 M1 产物时用 `go version -m` 判定 `CGO_ENABLED=0` 与单文件 |
| security-engineer（#10） | 在 M1 安全门禁中复核**传递依赖**许可证、无硬编码口令、凭据加密落地；本环境仅核对了 4 个直接依赖 |
| 后续迭代 | M6 多架构构建需在本环境基础上扩展交叉编译矩阵并重新验证；届时若升级工具链，按 §13.6 执行 |

---

## 15. 附录：关键实测输出摘录

```text
# 下载
HTTP_CODE=200
EFFECTIVE_URL=https://dl.google.com/go/go1.22.5.windows-amd64.zip
SIZE_BYTES=76262299
TIME_TOTAL_S=3.102760

# SHA256
LOCAL=59968438b8d90f108fd240d4d2f95b037e59716995f7409e0a322dcb996e9f42
OFFICIAL=59968438b8d90f108fd240d4d2f95b037e59716995f7409e0a322dcb996e9f42
CHECKSUM=PASS

# 工具链
go version go1.22.5 windows/amd64

# go env
E:/WorkBuddy/2026-11-11-22-17-40/.tools/go
go1.22.5  windows  amd64
https://goproxy.cn,direct  sum.golang.google.cn  local  0

# 静态编译探针
M1_TOOLCHAIN_OK embed=v1.22.5-embed-ok  os=windows arch=amd64
build CGO_ENABLED=0 / -buildmode=exe / -trimpath=true / GOOS=windows / GOARCH=amd64

# 默认配置失败（风险证据）
verifying go.mod: initializing sumdb.Client: checking tree#70946351: Get "https://sum.golang.org/…"
golang.org/x/crypto@v0.58.0 requires go >= 1.26.0; switching to go1.26.11  (EXIT=124)

# 固定版本 + 修复配置
gin v1.10.0 [go 1.20]  EXIT=0 2s
modernc.org/sqlite v1.29.10 [go 1.20]  EXIT=0 9s
golang.org/x/crypto v0.24.0 [go 1.18]  EXIT=0 0s
filippo.io/age v1.2.0 [go 1.19]  EXIT=0 1s

# 全栈冒烟
M1_STACK_OK gin=200 sqlite=1 argon2_keylen=32 age_roundtrip=true
stackcheck.exe = 9,304,064 字节（单文件，含全部依赖）
```

---

> 文档结束。所有命令均为本次实际执行或可直接复制执行；明确标注「未实际验证」的项除外。
> 产出遵循严格模式门禁：风险清单（§7）、测试用例/验证命令（§8）、回滚方案（§9）、验收标准（§12）、日志与监控点（§10）、失败处理（§11）齐备。
