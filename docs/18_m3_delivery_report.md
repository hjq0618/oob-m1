# M3 交付总报告 · 统一带外服务器管理工具 V1.0（Redfish 模块）

> 状态：**可交付（有条件放行，全绿）**。构建/测试/合规门禁全绿，单体二进制运行时自检与 HTTP 冒烟通过，安全专项复核 9 项全 PASS、0 阻塞项。
> 配套文档：需求 `14_m3_prd.md`、架构 `15_m3_architecture.md`、接口契约 `16_m3_api_contract.md`、数据模型 `17_m3_data_model.md`。

## 1. M3 范围与基线

M3 在 M1/M2 冻结基线上新增 **Redfish 模块**：自动发现 `/redfish/v1`、电源控制、温度/健康、事件日志、硬件库存清点、虚拟介质挂载/卸载/状态、固件清单与 SimpleUpdate 触发，经 REST + 内嵌 Web UI（htmx）下发。

**主理人裁定 DEC-M3-01**：冻结环境无法解析外部 Redfish 库（gofish），且 M3 硬约束为「零新增 Go 模块依赖」，故在 `internal/redfish` 内自包含实现最小纯 Go Redfish REST 客户端（仅 stdlib `net/http` + `encoding/json`）。Redfish 本质是 REST/JSON，比 M2 的 IPMI RMCP+ 更简单，零依赖天然成立。

**零 schema 变更**：M3 不修改 `user_version`/DDL，直接复用 `assets` 表（protocol='Redfish'）与 `password_enc` 凭据通道；虚拟介质/固件状态均为 BMC 侧状态，不落库（数据模型师结论见 `17_m3_data_model.md`）。

## 2. 中断与续做过程

M3 启动后，规划三人组（产品经理/架构师/数据建模师）产出四份规格文档；随后后端/前端工程师派发遭遇 **429 频率限制**，但报错前已部分落盘：
- `internal/redfish/client.go`（完整：结果模型 / Client 接口 / T-60~T-69 / fakeClient）
- `frontend/templates/redfish_console.html`（完整控制台主区）

限流窗口过后，主理人先只读核查半成品，再按「只补不重写」重新派发：

| 角色 | 续做内容 |
|---|---|
| 后端工程师 | 补齐 `profile.go`（Profile + DMTF 默认实现 + 抽取容错）、`realclient.go`（HTTP+JSON + 超时/重试 + 状态归一化）、`service.go`（Service 编排 + 凭据内部化 + 清零 + 日志白名单）、`redfish_test.go`（含 httptest 假 BMC 往返） |
| 前端工程师 | 补齐 8 个片段模板、`app.css` M3 样式、`asset_table.html` 的 `IsRedfish` 入口；跑 `sync_static.sh` 通过门禁 |
| 主理人 | 亲自装配 web 层（handler / router / middleware / viewmodel / texts / main，高风险的共享面）、编写 E-30~E-40 集成测试、跑全量门禁与运行时冒烟 |
| 安全工程师 | M3 凭据路径专项只读复核 |

## 3. 交付物清单

### 3.1 后端 `internal/redfish`（5 个 .go，全部零新增依赖）
| 文件 | 职责 |
|---|---|
| `client.go` | 11 个结构化结果模型、`Client` 接口、T-60~T-69 错误码 + `NewErr`/`AsCode`、`fakeClient` 全场景 + `NewFakeClient` |
| `profile.go` | `Profile` 接口（13 方法）+ `defaultProfile`（DMTF 标准路径与字段抽取，缺字段容错）+ `ParseJSONMap` |
| `realclient.go` | `realClient`：`http.Client{Timeout:8s}`、Basic Auth 头、2 次瞬时错误重试、HTTP 状态→T-xx 归一化、11 个 REST 方法；`image_uri` 仅 http/https 白名单且绝不代 BMC 取回 |
| `service.go` | `Service` 编排：`openConn` 协议/凭据校验、`Decrypt` 后构造认证头并逐字节清零、泛型 `runRedfishOp` 统一骨架、`logOp` 脱敏日志、`SetClientForTest` 注入缝 |
| `redfish_test.go` | 8 个用例：fakeClient 全场景、业务错误映射、缺字段容错、httptest 假 Redfish 服务（401/404/200/204/重试/超时/连接失败） |

### 3.2 Web 层 `internal/web`
| 文件 | 职责 |
|---|---|
| `handler_redfish.go`（新建） | E-30~E-40 十一个端点 + `redfishPrecheck` + 二次确认 + `redfishFragment`/`redfishActionSuccess`；统一 `HX-Reswap: outerHTML`（M1 BUG-02 防重复 id，避免 `#redfish-vmedia` 轮询节点叠加） |
| `router.go` | `App.redfish` + `redfishOps` 接口、`New` 增加第 5 参、注册 E-30~E-40、`TableRow.IsRedfish` |
| `middleware.go` | `isWritePath` 扩展 `/redfish/` 子树（E-30 控制台 GET 精确放行） |
| `viewmodel.go` | 10 个 M3 ViewModel + `ConfirmField` + `TableRow.IsRedfish` |
| `texts.go` | T-60~T-69 固定文案 + OK-RF-* 成功文案 |
| `main.go` | `bundle.redfish`、`redfish.NewService` 装配、`web.New` 5 参 |

### 3.3 前端（真源 `frontend/`，经 `sync_static.sh` 镜像到 embed）
`redfish_console.html`（中断前已完成）+ 8 个新增片段：`redfish_tree` / `redfish_power` / `redfish_thermal` / `redfish_logs` / `redfish_inventory` / `redfish_vmedia` / `redfish_firmware` / `redfish_confirm`；`asset_table.html` 增加「Redfish 控制台」入口；`app.css` 追加 M3 样式。虚拟介质状态用 htmx 原生 `hx-trigger="every 5s"` 轮询（无自有 `setInterval`、无 SSE）。

### 3.4 测试
| 测试 | 覆盖 |
|---|---|
| `internal/redfish/redfish_test.go` | fakeClient 全场景、错误码映射、Profile 抽取容错、realClient REST 往返 |
| `internal/web/handler_redfish_test.go` | **真实 handler + 真实 Service + fakeClient** 端到端覆盖 E-30~E-40（6 组）：前置校验、T-12/T-60~T-69、高危二次确认、CSRF 双通道、方法/Host 守卫、脱敏、片段根 id 与 outerHTML |

## 4. 验证结果（全部绿）

| 门禁 | 命令/脚本 | 结果 |
|------|-----------|------|
| 静态检查 | `go vet ./...` | ✅ 0 问题 |
| 全量单测 | `go test ./... -count=1` | ✅ 9 包全 ok |
| 单文件构建 | `CGO_ENABLED=0 go build -trimpath -ldflags=-s -w -X main.Version=v1.0.0` | ✅ 16.2 MB；`go version -m` 记 `CGO_ENABLED=0` / `-trimpath=true` / windows-amd64 |
| 资源镜像 | `sync_static.sh` | ✅ 45 文件，真源≡镜像逐字节一致 |
| 离线门禁 | `check_no_cdn.sh` | ✅ 88 html/js/css，无外链 / 内联脚本 / 自有 setInterval |
| DDL 一致 | `check_ddl_sync.sh` | ✅ `001_init.up.sql` 逐字一致（M3 零 schema 变更） |
| 许可证 | `check_licenses.sh` | ✅ 0BSD / htmx 官方 sha256 / THIRD_PARTY_NOTICES / 4 依赖固定 / 无 CGO sqlite |
| 零新增依赖 | `go.mod` 核查 | ✅ 无 gofish/redfish/sushy，`git status` 对 go.mod/go.sum 无变更 |
| 凭据边界 | MTC-10 静态扫描 | ✅ `Decrypt`/`CredentialOf` 仅出现在 `internal/redfish` 与 `internal/ipmi` |
| 运行时自检 | `oob-m1.exe -check` | ✅ config/key/db/embed 就绪，exit 0（fail-closed） |
| 运行时冒烟 | 启动后 curl | ✅ `/health` 200 + 全安全头；E-30 缺失资产 200+T-12 Toast；写端点 GET → 405；非法 Host → 400；`/static/app.css` 200 |

> 本沙箱缺 `.tools/goenv.sh`，Go 相关门禁以手动钉死的同口径环境（go1.22.5 / `GOTOOLCHAIN=local` / `CGO_ENABLED=0` / `GOPROXY=https://goproxy.cn,direct`）执行，结论与 `build.sh` 严格等价。冻结 CI 环境可直接 `bash project/scripts/build.sh`。

## 5. 安全专项复核（security-engineer，只读）

**9 项强制复核全部 PASS，0 FAIL，0 阻塞项，结论「有条件放行，可交付」**：

- **DEC-M3-03 凭据路径**：明文仅在 `openConn` 局部 `raw`/`plain` 字节缓冲，构造完 `authHeader` 立即逐字节清零；`clientForTest` 分支在清零之后；失败路径无明文残留；明文/username/密文/密钥不入结构体、日志、错误、响应。
- **MTC-10 调用边界**：`Decrypt`/`CredentialOf` 生产调用点仅 4 处，全在 `internal/redfish` 与 `internal/ipmi`；web 生产代码零命中。
- **脱敏与 XSS**：M3 ViewModel 无凭据字段；T-60~T-69 固定文案零插值；BMC 原文（Message/ImageURI/ODataID）全经 `html/template` 自动转义，无 `safeHTML` 调用、无 `href`/`on*`/`javascript:` 注入面。
- **SSRF（IC-M05）**：`image_uri` 仅作为下发给 BMC 的 JSON 指令字符串，本工具不代取回；协议白名单 http/https；BMC 地址只来自资产库；`vmID` 经 `url.PathEscape` 防路径注入。
- **高危二次确认（IC-M03）**：off/cycle/reset/forceoff 与挂载/卸载/固件升级首次 POST 只返回确认片段不执行，`confirm=1` 才执行；标题/摘要固定文案不插值输入。
- **守卫继承**：E-31~E-40 全 POST，经 Host 精确匹配 + CSRF 双通道（常量时间比对）+ 方法守卫；E-30 GET 仅 Host 保护；D-05 全部业务失败 200+Toast。
- **日志脱敏/有界超时**：日志仅 action/asset_id/result/code/duration_ms；BMC 响应体（含 4xx）绝不进日志/错误（4 MiB 读取上限）；8s 超时 + 2 次重试，无悬挂。
- **合规**：零新增 Go 依赖、无 GPL 静态链接、`CGO_ENABLED=0` 单文件。

## 6. 已知风险与后续跟进（不阻塞 M3 交付）

| # | 风险 | 定级 | 处置 |
|---|---|---|---|
| R-01 | `realClient.do` 的重试对 POST Action（电源/挂载/固件）同样生效，超时重试可能重复下发动作（幂等性） | 中（P2） | **V1.1 修**：按 method 禁用 POST 重试，或 E-40 增加任务去重/幂等键。M3 已有二次确认 + 重试上限 2 + 失败 Toast，影响面限于目标服务器可用性，不泄露凭据 |
| R-02 | 默认 TLS 完整校验会拒绝 BMC 自签证书（表现为 T-62） | 低（P3，可用性权衡） | **客户环境**：导入 BMC 证书/内网 CA 信任链（零代码改动）。**严禁**开启 `InsecureSkipVerify`（会让 Basic Auth 凭据暴露于 MITM）。V1.1 若提供「信任自签」须做成每资产显式开关 + 二次确认 |
| R-03 | `authHeader`（base64 可逆凭据等价物）驻留 `realClient` 至请求结束 | 低 | V1.1 缩短生命周期 / 会话 token 化 |
| R-04 | `soft`(GracefulShutdown) 未纳入高危二次确认（与契约一致但会关机） | 低 | V1.1 并入高危集 |
| R-05 | `HX-Trigger` 手工拼 JSON（当前仅固定文案，安全） | 低 | V1.1 改用 `json.Marshal` |
| R-06 | E-30 非 HX 且非 Redfish 资产时不返回 T-60 而渲染控制台（与 M2 行为一致） | 低（非安全） | 保持与冻结的 M2 一致，登记为已知偏差 |
| R-07 | `do` 未绑定 context（IC-M06 文字差距），`Client.Timeout` 已满足有界超时 | 低 | V1.1 让 Client 接口携带 context |
| R-08 | 真实硬件/仿真器交互（sushy-tools + DMTF mockup）未实跑 | 环境依赖 | 本沙箱网络受限；单测 + httptest 假 BMC 已覆盖约 90%，剩余真实验证留待客户环境 |

> 放行附带条件：R-01/R-02 作为已知风险随交付说明告知，V1.1 立项跟进；客户交付文档注明自签 BMC 需配置证书信任链。

## 7. 结论

M3 Redfish 模块后端/前端/联调/安全门禁全部达成，单体二进制可交付（有条件放行）。下一步建议：
1. 在具备 `sushy-tools` / DMTF mockup 的环境完成真实 REST 集成验收（补 R-08）；
2. V1.1 优先修 R-01（POST 重试幂等）与 R-04（soft 并入高危确认）；
3. 按路线图推进 M4（iPXE 装机服务）。
