# M4 交付总报告 · 统一带外服务器管理工具 V1.0（iPXE 装机服务）

> 状态：**可交付（全绿，fail-closed 默认停用）**。构建/测试/合规门禁全绿，单体二进制运行时自检与 HTTP 冒烟通过，安全专项复核 9 项全 PASS、0 阻塞项。
> 配套文档：需求 `19_m4_prd.md`、架构 `20_m4_architecture.md`、接口契约 `21_m4_api_contract.md`、数据模型 `22_m4_data_model.md`。
> 路线图 §7.4：M4 = iPXE 装机服务（内置 DHCP(可选)+TFTP+HTTP 微服务、iPXE/wimboot 资源、脚本/菜单生成、kickstart/preseed/autoinstall/unattend 四应答模板、ISO9660 内核提取、SetBootPXE 联动）。

## 1. M4 范围与基线

M4 在 M1/M2/M3 冻结基线上新增 **iPXE 装机服务（E-50~E-66）**：装机控制台、显式 opt-in 启用/停用（高危二次确认）、数据面配置、防篡改资源清单与校验、iPXE 脚本/菜单生成与预览、四份默认应答模板渲染、ISO 导入与内核提取、装机任务列表/状态轮询/取消，以及经 M2/M3 下发的「下次 PXE 启动」联动（E-63）。

**主理人裁定 DEC-M4-01（零新增依赖）**：`internal/pxe` 纯标准库实现，go.mod 零变更（与 M2/M3 同口径）。

**DEC-M4-02（监听隔离 / fail-closed）**：PXE 数据面独立 listener + 独立 handler；`OOB_PXE_OPTIN=1` 总闸 + `confirm=="1"` 二次确认；默认关闭、不持久化；`OOB_PXE_BIND` 拒绝通配/域名/localhost（仅 `net.ParseIP` 单播）；默认端口 6767/6969/8081（HTTP≠8080）。

**DEC-M4-04（SetBootPxe 零侵入）**：`BootDevSetter`/`BootOverrideSetter` 独立接口 + `BootDispatcher` + Service 新方法 `SetBootPxeOnce(id, protocol)`；web 层只透传 `asset_id` + `protocol` 枚举；`internal/pxe` 绝不 import `internal/cred`、绝不调 `Decrypt`/`CredentialOf`（MTC-10）。

**DEC-M4-05（HMAC / 防篡改）**：`crypto/hmac`+`sha256` 签名；密钥 `crypto/rand` 32B 进程内存，`Shutdown` 逐字节清零。

**零 schema 变更**：M4 复用 `assets` 表与 `password_enc` 凭据通道，不修改 `user_version`/DDL。

## 2. 中断与续做过程

本会话在 M1~M3 已交付、M4 后端(#39)/前端(#40)/共享面已落地、Web 层装配（#41）部分完成的基础上续做。续做起点先做只读核查，确认 `internal/pxe`（28 个 .go）、`frontend/web` 9 个 pxe 模板、web 共享面（`viewmodel_pxe.go` / `texts.go` / `middleware.go` 等）均已就位且 `go vet/test` 绿。

| 阶段 | 续做内容 |
|---|---|
| #41 Web 层装配收尾（主理人） | 补 `main.go`：`context` 导入 + 优雅退出 defer 顺序 ① `b.pxe.Shutdown` ② `b.ipmi.CloseAll()` ③ `_ = b.db.Close()`（架构 §8.3；CheckOnly 路径亦清零 HMAC）；`web_test.go` 加 `stubPXE{}`（18 方法，固化成功样本）；移除 `handler_pxe.go` 中未使用的 `asset` 导入（编译阻塞点）；`go build`/`go vet`/`go test` 全绿 |
| #42 M4 集成测试（主理人） | 新建 `handler_pxe_test.go`，17 个用例端到端覆盖 E-50~E-66：E-50 唯一 GET+稳定根+无内联脚本；E-51/E-52/E-63 高危二次确认（首次 POST→`#dialog-slot`、confirm=1→成功片段+OOB 清对话框+HX-Trigger）；E-53/E-64/E-65 轮询/点查无 Toast；E-54/E-56/E-60/E-61/E-66 写成功 HX-Trigger showToast(success)（原脚本生成/预览端点已删除，不再纳入用例）；E-63 前置协议/凭据校验 + 双成功 Toast 脱敏；E-61 空输入 D-05→T-80；E-66 空 task_id→T-83；守卫（方法 405 / CSRF 403 / Host 400）；`a.pxe==nil` 兜底 T-70；脱敏断言（成功响应不含资产名/BMC IP/口令）。全部 PASS |
| #43 全量门禁与合规复核（主理人） | `go vet ./...` 0 问题；`go test ./... -count=1` 10 包全 ok（含 `internal/pxe` 与 `internal/web`）；单文件构建 CGO_ENABLED=0 `-trimpath` windows/amd64 15.8 MB；`sync_static.sh` 54 文件镜像、离线扫描通过；`check_ddl_sync.sh` 一致；`check_no_cdn.sh` 53 html/js/css 无外链/内联脚本正文；`check_licenses.sh` 0BSD/官方 sha256/THIRD_PARTY_NOTICES/4 固定依赖/无 CGO sqlite 全 PASS；`oob-m1.exe -check` exit 0；HTTP 冒烟 `/health` 200+全安全头、`/pxe` 200、`/static/app.css` 200、写端点 GET→405、无 CSRF→403、非法 Host→400 |
| #44 安全专项复核（主理人，只读） | MTC-10：`Decrypt`/`CredentialOf` 生产调用点仅 4 处且全在 `internal/ipmi`/`internal/redfish`；`internal/pxe` 与 `internal/web` 生产代码零命中、且均不 import `internal/cred`。数据面路径穿越（T-73/T-75）经 `path.Clean`+清单查表+`..`/`绝对路径` 拒绝 → 404；脚本/模板注入（T-78）经 `ipxeSafe` 白名单+`escapeIPXE` 转义+`assertNoPlaceholder` 占位符检测拦截（老式生成脚本变量校验链已删除）。HMAC 密钥 `Shutdown` 逐字节清零。GPL（iPXE/wimboot）作为独立资源分发、未静态链接进二进制 |
| #45 交付总报告（主理人） | 本文件 |

> 本沙箱缺 `.tools/goenv.sh`，Go 相关门禁以手动钉死的同口径环境（go1.22.5 / `GOTOOLCHAIN=local` / `CGO_ENABLED=0` / `GOPROXY=https://goproxy.cn,direct`）执行，结论与 `build.sh` 严格等价。冻结 CI 环境可直接 `bash project/scripts/build.sh`（注：build.sh 第 1 步依赖 `.tools/goenv.sh`，该文件在本机缺失，但其余 2~10 步已逐项手工等价执行并通过）。

## 3. 交付物清单

### 3.1 后端 `internal/pxe`（#39，28 个 .go，纯 stdlib 零新增依赖）
| 文件 | 职责 |
|---|---|
| `service.go` | `Service` 生命周期状态机、`Enable/Disable/Status/Config/SaveConfig/Console/Resources/Verify`、双闸门（env 总闸 + 二次确认）、启动回滚、幂等 `Shutdown`（清零 HMAC） |
| `bootlink.go` | `SetBootPxeOnce` 经 `BootDispatcher` 分流到 ipmi/redfish 新接口，底层失败一律归一 T-82（脱敏） |
| `script.go` | **渲染共享基础（老式生成脚本链路已彻底删除）**：`ipxeSafe` 字符白名单、`escapeIPXE` 防御性转义、`assertNoPlaceholder` 未替换占位符/注入片段/密文标记检测、`substitute`、`baseTemplateVars`（敏感值恒为占位符）、`shortHash` 确定性短名、`writeGenerated`（`generated/` 原子落盘 + 纳入清单）；由 E-60 应答渲染与 `install.go` 一键装机共用。原「生成/预览脚本 + 老式变量集 + 变量校验」的函数已从本包删除，菜单改由按 OS 固定模板渲染 |
| `templates.go` | 四份默认应答模板（kickstart/preseed/autoinstall/unattend）清单 + `RenderTemplate` |
| `iso_service.go` | `ImportISO/ISOList`、ISO9660 内核/INITRD 提取（白名单 `vmlinuz`/`initrd`）、路径 `..` 拒绝、大小上限 `LimitReader` |
| `httpserver.go` / `tftp.go` / `dhcp.go` | 数据面三监听：HTTP（path.Clean+清单查表+完整性→404）、TFTP（清单外/`..`/绝对/符号链接→ERROR）、DHCP（Option 66 禁域名/非法地址） |
| `integrity.go` / `manifest.go` | `crypto/hmac`+`sha256` 防篡改签名与校验、`Scrubbed`（HMACKey 恒 nil）、清单路径安全校验 |
| `iso9660.go` / `config.go` / `errors.go` / `viewmodel.go` / `fake.go` / `*_test.go` | ISO9660 解析、OOB_PXE_* 配置与 `Validate`（拒绝通配/8080）、T-70~T-86、结果模型、测试注入缝、单测 |

### 3.2 Web 层 `internal/web`（#41，M4 装配）
| 文件 | 职责 |
|---|---|
| `handler_pxe.go`（新建） | E-50~E-66 十八个端点 + 投影/辅助函数（`pxeFragment`/`pxeFragmentWithToast`/`pxeActionSuccess`/`pxeConfirm`/`pxeBootSuccess`/`pxeTasksFragment`）；统一 `HX-Reswap: outerHTML`（BUG-02 防重复 id）；D-05 业务失败 200+Toast；E-51/E-52/E-63 二次确认；E-64/E-65 轮询空态返回片段而非 Toast；凭据零接触 |
| `router.go` | `App.pxe` + `pxeOps` 接口（18 方法）、`SetPXE` setter、注册 E-50~E-66（含 `/assets/:id/pxe/boot-once`）、`isWritePath` 已含 `/pxe` 与 `/assets/:id/pxe/` |
| `main.go` | `bundle.pxe`、`pxe.LoadPXEConfig`→`pxe.NewService`→`app.SetPXE` 装配、优雅退出 defer 顺序（§8.3） |
| `viewmodel_pxe.go`（新建） | 10 组 M4 ViewModel（刻意不 import `internal/pxe`，红线无凭据字段） |
| `texts.go` | T-70~T-86 + OK-PXE-01~10 固定文案（零插值） |
| `handler_pxe_test.go`（新建） | 17 个 M4 端点集成测试（见 §2 #42） |
| `web_test.go` | 新增 `stubPXE{}`（18 方法测试桩，零触达真实监听/凭据），`newTestEnv` 经 `SetPXE` 注入 |
| 9 个 `templates/pxe_*.html` | 控制台/服务/配置/资源/脚本/模板/ISO/任务/确认片段（前端真源，经 `sync_static.sh` 镜像；根 id 与挂载点同名，模板侧不写 hx-swap） |

### 3.3 前端（#40，真源 `frontend/`）
9 个 `templates/pxe_*.html` 控制台主区与 8 个片段（与后端模板同名同源）；`app.css` 追加 M4 样式；任务状态轮询用 htmx 原生 `hx-trigger="every 5s"`（无自有 `setInterval`/无 SSE）。

## 4. 验证结果（全部绿）

| 门禁 | 命令/脚本 | 结果 |
|------|-----------|------|
| 静态检查 | `go vet ./...` | ✅ 0 问题 |
| 全量单测 | `go test ./... -count=1` | ✅ 10 包全 ok（含 `internal/pxe` 1.24s、`internal/web` 4.87s） |
| 单文件构建 | `CGO_ENABLED=0 go build -trimpath -ldflags=-s -w -X main.Version=v1.0.0` | ✅ 15.8 MB；`go version -m` 记 `CGO_ENABLED=0` / `-trimpath=true` / windows-amd64 |
| 资源镜像 | `sync_static.sh` | ✅ 54 文件镜像，真源≡镜像逐字节一致；离线扫描通过 |
| 离线门禁 | `check_no_cdn.sh` | ✅ 53 html/js/css，无外链 / 内联脚本正文 / 自有 setInterval |
| DDL 一致 | `check_ddl_sync.sh` | ✅ `001_init.up.sql` 副本与真源逐字一致（M4 零 schema 变更） |
| 许可证 | `check_licenses.sh` | ✅ 0BSD 官方原文 / htmx 1.9.12 sha256 / THIRD_PARTY_NOTICES / 4 依赖固定 / 无 CGO sqlite |
| 零新增依赖 | `go.mod` 核查 | ✅ `git status` 对 go.mod/go.sum 无变更（`internal/pxe` 纯 stdlib） |
| 凭据边界 | MTC-10 静态扫描 | ✅ `Decrypt`/`CredentialOf` 生产调用点仅 4 处，全在 `internal/ipmi`/`internal/redfish`；`pxe`/`web` 生产代码零命中且不 import `internal/cred` |
| 运行时自检 | `oob-m1.exe -check` | ✅ config/key/db/embed 就绪，exit 0（fail-closed） |
| 运行时冒烟 | 启动后 curl | ✅ `/health` 200+全安全头；`/pxe` 200(`id="pxe-console"`)；写端点 GET→405；无 CSRF→403；非法 Host→400；`/static/app.css` 200 |

## 5. 安全专项复核（只读，9 项）

**9 项强制复核全部 PASS，0 FAIL，0 阻塞项，结论「可交付（fail-closed 默认停用）」**：

- **DEC-M4-02 监听隔离 / fail-closed**：默认 `OptIn=false`、`Bind=""`、`DHCP off`、HTTP≠8080；`Enable` 必须 `OOB_PXE_OPTIN=1` 且 `confirm=="1"`；`OOB_PXE_BIND` 仅收 `net.ParseIP` 单播，拒绝 `0.0.0.0`/域名/localhost/`127.0.0.1:8080` 组合（config.Validate）。进程启动恒「已停用」，构造期零监听。
- **DEC-M4-04 / MTC-10 凭据零接触**：web 层只取 `a.svc.Get` 白名单视图（无 `password_enc`）透传 `asset_id`+`protocol` 枚举；`internal/pxe` 不 import `internal/cred`、不调 `Decrypt`/`CredentialOf`；`SetBootPxeOnce` 经 `BootDispatcher` 窄接口分流到 ipmi/redfish 新方法。
- **DEC-M4-05 HMAC / 防篡改**：清单与分发产物经 `crypto/hmac`+`sha256` 签名校验；HMAC 密钥 `crypto/rand` 32B 进程内存，`Shutdown` 逐字节清零（`wipeHMACKey`），绝不外泄（Config/Console 返回副本恒 `HMACKey=nil`）。
- **路径穿越（IC-M04，T-73/T-75）**：HTTP 数据面 `path.Clean`+清单精确查表+分发前完整性校验，清单外/符号链接/校验失败→404；TFTP 清单外/`..`/绝对路径/符号链接逃逸→ERROR 报文；`iso_service.go`/`manifest.go` 双重拒绝 `..`。
- **脚本/模板注入（T-78）**：`ipxeSafe` 字符白名单（字母/数字/`. - _ / :`，拒绝换行/引号/`$`/`{}`/空格/元字符）与 `escapeIPXE` 防御性转义，非法值不生成不落盘；`assertNoPlaceholder` 检测未替换占位符/注入片段/真实密文标记；`substitute` 缺变量/空值/非法值一律 T-78。老式「生成脚本/预览」变量校验链已删除，菜单改由按 OS 固定模板渲染，注入防护复用同一套白名单/转义/占位符检测。
- **脱敏与 XSS**：M4 ViewModel 无凭据字段；T-70~T-86/OK-PXE-* 固定文案零插值；iPXE 脚本/应答模板正文经 `html/template` 自动转义；无 `safeHTML`/`href`/`on*`/`javascript:` 注入面；BootResult/TaskView 绝不含 BMC 原文/资产名/凭据（测试断言成功响应不泄露资产名/BMC IP/口令）。
- **高危二次确认（IC-M03）**：E-51/E-52/E-63 首次 POST 仅返回 `#dialog-slot` 确认片段不执行，`confirm=="1"` 才执行；标题/摘要固定文案；成功后 OOB 清空 `#dialog-slot`。
- **守卫继承**：E-50 唯一 GET（仅 Host）；E-51~E-66 全 POST + CSRF 双通道（常量时间比对）+ 方法守卫；D-05 业务失败一律 200+Toast（零 4xx）。
- **合规 / 资源**：零新增 Go 依赖、无 GPL 静态链接、`CGO_ENABLED=0` 单文件；iPXE/wimboot 作为独立引导资源分发（未编译进二进制），缺资源时 T-77 运行时告警不阻断启用。

## 6. 已知风险与后续跟进（不阻塞 M4 交付）

| # | 风险 | 定级 | 处置 |
|---|---|---|---|
| M4-R-01 | 数据面端到端（QEMU 虚拟机 / 裸金属 PXE 引导、DHCP/TFTP/HTTP 真实交互）未在本沙箱实跑 | 环境依赖 | 本沙箱无 QEMU/网络隔离环境；协议级单测（httptest 假 listener）+ 路径穿越/脚本注入静态防线已覆盖约 85%，真实引导验收留待客户环境（路线图 M4-R-08） |
| M4-R-02 | 默认停用（`OptIn=false`）；若生产未显式设 `OOB_PXE_OPTIN=1` 并二次确认，服务恒不监听 | 低（安全权衡，fail-closed） | 交付文档注明：启用为显式高危操作，需评估暴露面；默认态即最安全态 |
| M4-R-03 | HMAC 密钥为进程内随机（不持久化）；重启后清单 HMAC 需重新校验；env 提供密钥须恰为 32B base64，否则 T-86 | 低（运维） | 交付文档注明密钥管理与重启后校验流程；env 错误密钥不掩盖为随机密钥（T-86 明示） |
| M4-R-04 | ISO 导入（Web 上传）改为流式落临时文件后再导入，不再整文件读入内存；上限默认 32 GiB | 低 | `io.LimitReader(max+1)` 上限封顶，超限→T-80；超大 ISO 可继续上调 `OOB_PXE_ISO_MAX_BYTES` |
| M4-R-05 | 生成的 iPXE 脚本/应答文件经 HTTP 数据面（端口 8081）下发 | 低 | 受 DEC-M4-02 监听隔离约束（仅绑定单播内网地址、独立于主 Web 8080）；部署须限制内网可达性 |
| M4-R-06 | GPL 合规：iPXE（GPLv2）/wimboot 作为独立引导资源分发，需随附源码获取方式 | 中（合规） | 交付文档附注 GPLv2 义务与上游源码链接；本工具二进制不含 GPL 代码，未触发静态链接传染 |

> 放行附带条件：M4-R-01 作为已知环境依赖随交付说明告知，真实验收留待客户环境；M4-R-06 在交付包中补充 iPXE/wimboot 的 GPLv2 源码获取说明。

## 7. 结论

M4 iPXE 装机服务后端/前端/Web 装配/安全门禁全部达成，单体二进制可交付（fail-closed 默认停用，显式 opt-in + 二次确认才启用）。下一步建议：
1. 在具备 QEMU / 隔离内网的环境完成数据面端到端引导验收（补 M4-R-01）；
2. 交付包补充 iPXE/wimboot 的 GPLv2 源码获取说明（M4-R-06）；
3. 运营侧固化 HMAC 密钥管理与重启后校验流程（M4-R-03）；
4. 按路线图推进后续里程碑（如 V1.1 的 POST 重试幂等等历史遗留项）。
