# 第三方组件与许可证声明（M1 后端随附）

本文件是 `project/backend/` 单文件二进制随附的第三方组件登记清单，由
`project/scripts/check_licenses.sh` 在构建期逐项校验。M1 全部资源本地内嵌，
运行时不发起任何第三方网络请求。

## 1. 允许许可证清单

| 标识 | 名称 | 合规地位 |
| --- | --- | --- |
| `MIT` | MIT License | 允许 |
| `BSD-2-Clause` | Simplified BSD | 允许 |
| `BSD-3-Clause` | New BSD | 允许 |
| `Apache-2.0` | Apache License 2.0 | 允许 |
| `0BSD` | Zero-Clause BSD | **允许**（与上述四类等价合规，主理人裁定） |

`0BSD` 不要求保留版权/许可声明，是最宽松的许可之一；本项目仍主动随附官方
LICENSE 原文并保留 attribution，属于超额合规。

## 2. htmx（唯一随附的前端第三方运行时）

| 项目 | 值 |
| --- | --- |
| 组件 | htmx |
| 版本 | **1.9.12**（npm 包 `htmx.org@1.9.12`） |
| 上游文件 | `dist/htmx.min.js` 官方 minified 发行版 |
| 许可证 | **Zero-Clause BSD (0BSD)** |
| 许可证原文 | `static/LICENSES/htmx-LICENSE.txt`（642 字节，官方原文一字未改） |
| 本地文件 | `static/htmx.min.js`（48349 字节） |
| 官方发行版 sha256 | `449317ade7881e949510db614991e195c3a099c4c791c24dacec55f9f4a2a452`（尾部 48101 字节） |
| 本地改动 | 仅在文件最前面追加 5 行版本/许可证 attribution 注释（0BSD 允许修改与分发）；其后 48101 字节与官方发行版逐字节一致 |
| 运行方式 | 由 `//go:embed all:static` 内嵌，经 `/static/htmx.min.js` 本地加载；无 CDN、无外部资源、无自动轮询 |

校验命令（构建期由 `check_licenses.sh` 执行）：

```bash
tail -c 48101 project/frontend/static/htmx.min.js | sha256sum
# 期望 449317ade7881e949510db614991e195c3a099c4c791c24dacec55f9f4a2a452
```

## 3. Go 模块依赖

`project/backend/go.mod` 固定 5 个直接依赖，禁止 `@latest` / `go get -u`：

| 模块 | 固定版本 | 用途 |
| --- | --- | --- |
| `filippo.io/age` | `v1.2.0` | 凭据密文（Scrypt recipient/identity） |
| `golang.org/x/crypto` | `v0.24.0` | argon2.IDKey 密钥派生 |
| `github.com/gin-gonic/gin` | `v1.10.0` | HTTP 路由与中间件 |
| `modernc.org/sqlite` | `v1.29.10` | 纯 Go SQLite（无 CGO） |
| `github.com/klauspost/compress` | `v1.17.9` | zstd 解压（openEuler 24.03 的 primary.xml.zst 元数据；BSD-3-Clause，见 §3.1） |

构建门禁额外校验：`go.mod` 中**不得**出现 CGO 版 `mattn/go-sqlite3`；
产物必须满足 `CGO_ENABLED=0`（由 `build.sh` 用 `go version -m` 复核）。

### 3.1 `github.com/klauspost/compress` 例外说明（2026-11-30）

- **触发场景**：openEuler 24.03 everything DVD 的 `repodata/*-primary.xml.zst` 使用 zstd，不再是 gzip；不解压就无法还原超过 Joliet 64 字符的 108 个 RPM 真实文件名。
- **仅用解压子包**：代码只 import `github.com/klauspost/compress/zstd`，不做压缩；版本钉死 `v1.17.9`，`go.sum` 双哈希登记。
- **许可证**：BSD-3-Clause（上游 `LICENSE` 同时保留 Go Authors 与 Klaus Post 版权），属于本文件 §1 允许清单。
- **与 DEC-M4-01 的关系**：这是 openEuler 24.03 支持带来的**唯一新增 Go 模块**；替代方案是自研 zstd 解码器（风险远高于收益）或放弃 108 个长名 RPM 的还原。该例外需在发布评审时与「零新增依赖」红线一并确认；离线构建必须随包携带模块缓存或 vendor。 

## 4. SEC-01 裁定落地（golang-lru/v2 · MPL-2.0）

| 项目 | 值 |
| --- | --- |
| 模块 | `github.com/hashicorp/golang-lru/v2` |
| 版本 | `v2.0.7` |
| 上游许可证 | **MPL-2.0**（文件级弱 Copyleft，非 GPL） |
| 裁定（主理人 · 口径 A） | 以 `go version -m oob-m1.exe` 为权威：该模块（含其依赖 `github.com/hashicorp/golang-lru/v2` 与 `rsc.io/quote/v3` 之类传递项）**未静态链接进最终二进制**；24 个实际依赖中无该模块与任何 GPL 组件 |

裁定依据：安全门禁（#10）将 MPL-2.0 列为需关注项，但本方案 §5 红线原意是「不得静态链接 GPL 组件」。
MPL-2.0 本就非 GPL；且经 `go version -m` 核实，golang-lru/v2 仅作为某个依赖的间接项出现于 `go.mod` 解析图，
**并未被编译进 `oob-m1.exe`**（4 个固定直接依赖的实际链接产物中不含该模块）。
按口径 A「以 `go version -m` 实际链接结果为放行依据」，判定为**通过**，不影响放行。

校验命令（可复现）：

```bash
go version -m project/backend/oob-m1.exe | grep -i 'lru\|golang-lru' || echo "golang-lru 未链接进二进制 → PASS"
# 期望输出：空（未匹配），即未静态链接
```

## 5. 变更与回滚

- 升级 htmx：同时替换 `static/htmx.min.js` 与 `static/LICENSES/htmx-LICENSE.txt`，
  重新校验官方发行版 sha256 与本文件版本号，再执行 `sync_static.sh`。
- 回滚：删除本文件与 `project/scripts/check_licenses.sh` 的对应校验项，或回退到
  上一个已登记的 htmx 版本；前端真源与后端镜像均由版本控制恢复，禁止手改镜像目录。
- 任何新引入的第三方资源必须先在本文件登记许可证标识，且该标识须在允许清单内。
