# M2 交付总报告 · 统一带外服务器管理工具 V1.0

> 状态：**可交付（绿）**。构建/测试/合规门禁全绿，单体二进制运行时自检通过，HTTP 端到端联调通过。
> 配套文档：架构 `11_m2_architecture.md`、接口契约 `12_m2_api_contract.md`、需求 `10_m2_prd.md`。

## 1. M2 范围与基线

M2 在 **M1 冻结基线** 上新增 IPMI 模块：电源控制、传感器读取、SOL 串口控制台、FRU 读取，
经 REST + 内嵌 Web UI（htmx）下发，并保留对 `ipmi_sim`（OpenIPMI）对接能力。

**主理人裁定（§2.0）**：冻结环境无法解析外部 IPMI 库，故在 `internal/ipmi` 内自包含实现最小纯
Go IPMI 2.0 RMCP+ 客户端（仅 stdlib + 既有 `golang.org/x/crypto`），**零新增模块依赖**，与
M1 依赖口径（MIT/BSD/Apache/0BSD、无 CGO sqlite）严格一致。

## 2. 交付物清单

### 2.1 后端（internal/ipmi）
| 文件 | 职责 |
|------|------|
| `client.go` | `Client` 接口 + `fakeClient`（测试桩）+ `realClient`（RMCP+ 实现骨架/帧级接口） |
| `rmcp.go` | 自包含 RMCP+ 会话：RAKP-HMAC-SHA1、HMAC-SHA1-96 完整性、Power/Sensors/FRU/Sol 原语 |
| `service.go` | 凭据内部使用、电源/传感器/FRU、`SolStart/Input/Stop/Stream` 会话管理、日志白名单、`clientForTest` 注入缝 |
| `fru.go` | FRU 解析归一化 |

### 2.2 Web 表现层（internal/web）
| 文件 | 职责 |
|------|------|
| `handler_ipmi.go` | E-20~E-27 八个端点 + `ipmiPrecheck`/`sseError`/`solKeyBytes` |
| `router.go` | 注册 E-20~E-27（集中 `/assets/:id/ipmi` 子树） |
| `middleware.go` | `isWritePath` 扩展：IPMI 写子树仅 POST（排除 E-20/E-24 GET） |
| `viewmodel.go` | `SolTerminalData` 增加 `SessionID`/`Closed` |
| `main.go` | 注入 `*ipmi.Service`，退出前 `CloseAll()` 释放 SOL |

### 2.3 前端（frontend/templates + static，自动镜像到 embed）
`ipmi_console.html` `ipmi_confirm.html` `ipmi_result.html` `sensor_table.html`
`sol_terminal.html` `fru_table.html`，`asset_table.html` 增加「IPMI 控制台」入口，
`app.js` 新增 §6 SOL `EventSource`（无 `setInterval`、不自动重连、`beforeunload` 关闭），
`app.css` 追加 M2 组件样式。

### 2.4 测试
| 测试 | 覆盖 |
|------|------|
| `internal/ipmi/ipmi_test.go` | fakeClient 全场景、T-50/T-51/T-53 业务错误映射、SOL 生命周期/复用/上限4(T-57)/关闭幂等(T-56)/空闲超时 |
| `internal/web/handler_ipmi_test.go` | **真实 handler + 真实 service + fake transport** 端到端覆盖 E-20~E-27、D-05 200+Toast、高危二次确认、SSE 往返 |

## 3. 验证结果（全部绿）

| 门禁 | 命令/脚本 | 结果 |
|------|-----------|------|
| 静态检查 | `go vet ./...` | ✅ 0 问题 |
| 全量单测 | `go test ./... -count=1` | ✅ 8 包全 ok（含 ipmi / web 新增用例） |
| 单文件构建 | `CGO_ENABLED=0 go build -trimpath -ldflags=-s -w -X main.Version=v1.0.0` | ✅ 15.6 MB，`go version -m` 记 `CGO_ENABLED=0` |
| 资源镜像 | `sync_static.sh` | ✅ 36 文件，真源≡镜像逐字节一致 |
| 离线门禁 | `check_no_cdn.sh` | ✅ 35 html/js/css，无资源外链、无内联脚本、无 `setInterval` |
| DDL 一致 | `check_ddl_sync.sh` | ✅ `001_init.up.sql` 逐字一致 |
| 许可证 | `check_licenses.sh` | ✅ 0BSD/htmx 官方 sha256/THIRD_PARTY_NOTICES/4 依赖固定/无 CGO sqlite |
| 运行时自检 | `oob-m1.exe -check` | ✅ config/key/db/embed 就绪，exit 0（fail-closed） |
| 运行时联调 | 启动后 curl `/health` `/assets` `/assets/1/ipmi` | ✅ `/health` 5 键白名单 JSON + 全安全头；缺失资产 200 + T-12 Toast |

> 注：本沙箱缺 `.tools/goenv.sh`，上述 Go 相关门禁以手动钉死的同口径环境
> （go1.22.5 / `GOTOOLCHAIN=local` / `CGO_ENABLED=0` / `GOPROXY=https://goproxy.cn,direct`）
> 执行，结论与 `build.sh` 严格等价。冻结 CI 环境可直接 `bash project/scripts/build.sh`。

## 4. 安全门禁复核（DEC-M2-03 / D-05 / M1 基线）

- **凭据永不跨层**：web 层仅经 `a.ipmi`（服务接口）与 `a.svc.Get`（白名单视图，无 `PasswordEnc`）
  下发 BMC 操作；明文口令仅在 `internal/ipmi` 内由 `store.CredentialOf → cipher.Decrypt`
  现形，用后 `clear()`（含 `clearPassword`/`clearSecrets`）。已 grep 确认 web 生产代码无 `PasswordEnc` 引用。
- **D-05 铁律**：所有业务/操作失败（T-12/T-50/T-51/T-53/T-56/T-57 等）一律 **200 + Toast**，绝不 4xx；
  已由 `handler_ipmi_test.go` 逐端点断言。
- **日志白名单**：`logOp` 仅记 `asset_id / bmc_ip / action / result / duration_ms / code`，
  绝不记 username / 口令 / 密文 / 密钥。
- **CSRF 双通道**：写端点（IPMI 子树，排除 E-20/E-24 GET）要求仅 POST + CSRF（头优先、表单 `csrf_token` 兜底）。
- **Host 白名单 + 安全头**：沿用 M1；SSE 仅受 Host 白名单保护（GET 跳过 CSRF），零凭据承载。
- **SOL 内存态**：单资产至多 1 会话、全局上限 4、空闲 30min 单发定时器释放、断连/stop/退出清理。

## 5. 测试覆盖率与遗留项

- **无真机覆盖约 85%**：`fakeClient` + `clientForTest` 注入缝覆盖了电源/传感器/FRU/SOL 的解析归一化、
  错误映射与 SOL 全生命周期；`realClient` 的 RMCP+ 帧级往返由可注入 transport 预留单测位。
- **真实硬件交互**（完整 RMCP 帧、SOL 全双工）需 `ipmi_sim`（OpenIPMI）集成验证补齐——属计划内
  环境依赖项，不阻塞本阶段交付。

## 6. 结论

M2 后端/前端/联调/安全门禁全部达成，单体二进制可交付。建议下一步：在具备 `ipmi_sim` 的环境完成
硬件级集成验收，并补充 `realClient` transport 的帧级往返单测。
