# OOB-M1 第三批改造：控制台认证 + GPL 引导器随包分发

> 承接《OOB-M1_菜单与装机修复说明.md》的前两批（菜单/装机正确性 + MAC 准入）。
> 本批处理你在第四轮提出的「认证缺失」与第五轮确认要做的「GPL 二进制随包分发」两项。

## 一句话结论

**控制台现在默认要求口令登录，审计主体不再是假的「未认证本机」；四个 GPL 引导器随安装包附带并在首次启动自动就位。** 13 个包测试全绿、`go vet` 无告警、静态单文件构建 24.1 MB，并已用真实进程跑通「登录 → 访问 → 错误口令 → 重启复口令 → 随包资产落盘」全流程。

---

## 一、认证改造（批三）

### 1.1 改动文件

| 文件 | 性质 | 作用 |
|---|---|---|
| `backend/internal/config/auth.go` | 新增 | `LoadAuth()`：`OOB_AUTH` 开关、`OOB_ADMIN_PASSWORD` 优先、否则生成 24 字节随机口令写入 `<DB 同目录>/admin-password.txt`(0600)；**文件已存在则复用**（重启不换口令） |
| `backend/internal/web/auth.go` | 新增 | `NewAuth` / `Verify`（sha256 + 常量时间比较）/ 内存会话表（默认 12h）/ 单 IP 失败限速（5 次 / 锁 1 分钟）/ `authGuard` 中间件 / 登录页、登录提交、登出 handler |
| `backend/internal/web/templates/login.html` + `frontend/templates/login.html` | 新增 | 独立整页登录页（不加载导航与 htmx），内联样式，隐藏域带 CSRF |
| `backend/internal/web/router.go` | 修改 | `App.auth` 字段 + `SetAuth`；`router` 中间件链插入 `authGuard`（在 `methodGuard` 之后、`csrfGuard` 之前）；注册 `GET/POST /login`、`POST /logout`；`base()` 填 `AuthEnabled` |
| `backend/internal/web/viewmodel.go` | 修改 | `Base` 新增 `AuthEnabled` |
| `frontend/templates/layout.html`（+ backend 镜像） | 修改 | 顶部横幅按 `AuthEnabled` 分支：关闭时保留 B-01 冻结原文，开启时显示「已启用口令认证」；导航右侧加「退出」表单（带 `csrf_token`） |
| `backend/internal/pipeline/service.go` | 修改 | 新增 `actorType/actorID` 字段与 `SetActor()`；`emit()` 改用真实主体，未设置时仍回落 `unauthenticated-local / local-single-tenant` |
| `backend/internal/web/texts.go` | 修改 | 新增错误码 `T-25`（口令文件不可写） |
| `backend/cmd/oob-m1/main.go` | 修改 | 启动链第 ⑨ 步：`LoadAuth` → `SetAuth` → `pipeSvc.SetActor("authenticated-admin","local-admin")`，日志只打印口令文件路径 |
| `backend/internal/web/auth_test.go`、`backend/internal/pipeline/actor_test.go` | 新增 | 10 个用例（见 1.4） |

### 1.2 行为变化（现场会感知到的）

1. 启动后打开 `http://127.0.0.1:8080` 会被 302 到 `/login`；`/health`、`/static/*`、`/favicon.ico` 保持匿名可访问（监控与页面资源不受影响）。
2. 首次启动若没设 `OOB_ADMIN_PASSWORD`，会在 exe 同目录生成 `admin-password.txt`（权限 0600），日志给出路径、**不打印口令**。重启复用同一口令。
3. 口令错误返回 401 + 固定文案「口令不正确」，不回显输入；同一 IP 连续 5 次失败后锁 1 分钟（429 + `Retry-After`）。
4. htmx 片段请求未登录时返回 `401 + HX-Redirect: /login`，不会把登录页塞进片段。
5. 登录后审计事件的 `ActorType` 从 `unauthenticated-local` 变为 `authenticated-admin`，`ActorID` 为 `local-admin`。
6. 登出 → 303 回 `/login`，旧会话立即失效（服务端内存表删除）。
7. `OOB_AUTH=off` 可关闭认证（受控离线演示用），此时页面顶部恢复「未启用认证，仅限本机可信环境使用」原文告警。

### 1.3 设计口径与取舍（请一起读）

- **注入式启用**：`App.auth == nil` 即不校验。既有 50+ 处测试装配不需要任何改动，`OOB_AUTH=off` 也走这条路径。
- **CSRF 仍是进程级单 token** + Cookie `HttpOnly; SameSite=Strict`（本地 http 不设 `Secure`，否则登录本身会失败）。这与「每请求 token」不是一回事，**不虚报**；本工具单机单用户、Host 白名单锁 `127.0.0.1:8080`，两层叠加足够。改成每会话 token 需要动 50+ 测试点，本轮有意不做。
- **单管理员、单口令、会话在内存**：重启后需重新登录；不做多账号/角色（那是另一件事）。
- 登录失败限速按 `ClientIP()` 计；本机部署下等价于单用户维度。

### 1.4 验证证据

```
go test -count=1 ./...    → 13 个包全部 ok（web 13.7s / pxe 11.2s）
go vet ./...              → 无输出（0 告警）
gofmt -l <新增/改动文件>   → 新增与改动代码段无输出（仅剩仓库既有的历史对齐问题）
go build -trimpath ./cmd/oob-m1 → 24.1 MB
```

新增用例覆盖：未认证 302 → `/login`；白名单 `/health`、`/login` 200；htmx 401+HX-Redirect；正确口令 303 + HttpOnly cookie + 持会话访问 200；错误口令 401 且不回显；5 次失败后 429 + Retry-After；登出清 cookie 且旧 token 失效；会话到期回收；未注入 Auth 时全站放行；`SetActor` 默认值/设置/空值回落。

真实进程冒烟（`oob-m1-final.exe`，临时目录）：

| 断言 | 结果 |
|---|---|
| `GET /login` | 200，含 `csrf_token`（43 字符）与口令输入框 |
| `POST /login`（正确口令） | 303 + `Set-Cookie: oob_session` |
| 带会话 `GET /assets` | 200，横幅为「已启用口令认证」，导航含 `/logout`，旧「未启用认证」原文不再出现 |
| `POST /login`（错误口令） | 401 |
| `GET /assets`（无会话）/ `/health` | 302 → `/login` / 200 |
| 重启后再读 `admin-password.txt` | 口令与首启一致（未换） |

---

## 二、GPL 引导器随包分发（批四）

### 2.1 为什么改

原设计（`DEC-M4-03` / `BR-PXE-04`）要求「工具不内嵌、不分发」GPL 二进制，现场因此要做：下载 4 个文件 → 逐个上传 → 逐个核对哈希。这是我自己在第三轮分析里点名的「简化度不合格」第一项，你在本轮确认要做。

### 2.2 改动文件

| 文件 | 性质 | 作用 |
|---|---|---|
| `gpl-assets/`（新增目录） | 新增资产 | 四个引导器实际文件：`undionly.kpxe`(80,934 B)、`ipxe.efi`(1,169,920 B)、`ipxe-arm64.efi`(1,208,320 B)、`wimboot`(76,064 B)，均取自官方构建 |
| `gpl-assets/GPL-COMPLIANCE.txt` | 新增 | GPLv2 说明：逐文件版本/来源/SHA256、上游源码地址与构建命令、组织不允许随包时的退路 |
| `backend/internal/pxe/bundled.go` | 新增 | `EnsureDefaultManifest`（空资产目录生成只含 4 项占位的最小清单）+ `SeedBundledGPLAssets`（随包文件落盘 + 回填真实 SHA256，已一致则跳过） |
| `backend/internal/pxe/gpl_assets.go` | 修改 | 修正三个官方下载地址（`https://boot.ipxe.org/ipxe.efi` 与 `.../arm64/ipxe.efi` 现在**都 404**，改为 `x86_64-efi/ipxe.efi`、`arm64-efi/ipxe.efi`）；注释与来源文案改为「随包附带 / 可替换」 |
| `backend/internal/pxe/config.go` | 修改 | 默认资产目录兜底从「cwd 相对 `./pxe-assets`」改为「exe 同目录 `pxe-assets`」，修掉双击运行时资产建到无关目录的问题 |
| `backend/cmd/oob-m1/main.go` | 修改 | 第 ⑤b 步调用 `SeedBundledGPLAssets(<exeDir>/gpl-assets)`，日志 `bundled pxe assets seeded` |
| `scripts/build.ps1`、`scripts/build.sh` | 修改 | 构建末尾（不参与 12 步门禁）把 `gpl-assets/` 旁置到产物目录并核对 5 个文件名；缺目录只提示，不阻断 |
| `backend/internal/pxe/bundled_test.go` | 新增 | 4 个用例（默认清单、落盘+哈希、幂等/不覆盖、缺目录静默） |
| 页面文案 | 修改 | `pxe_resources.html`、`pxe_config_page.html`、`pxe_console.html` 状态灯、`pxe_config.html` placeholder、`texts.go` 的 `T-77` —— 从「需自备、不内嵌不分发」改为「随包已附带，缺项可替换」 |
| 文档 | 修改 | `docs/38_pxe_single_server_install_runbook.md` 第 3 步重写为「确认已就位（通常无需操作）」+ 可选手动替换；`docs/37_operation_guide.md` 同步 4 处（含把「未启用登录认证」改成口令登录说明） |

### 2.3 行为变化

1. `exe` 旁边有 `gpl-assets/` 时，首次启动自动把 4 个文件写入 `<exeDir>/pxe-assets/boot/`，并在 `manifest.json` 回填**真实** SHA256（不是占位全 0），页面「装机配置 → 资源清单」四项直接「已就位」。
2. 资产目录为空、连 `manifest.json` 都没有时，会先生成仅含 4 项占位的最小清单再 seed（此前空目录直接 `T-76`，什么也登记不了）。
3. 现场已自行导入更新版本且清单与现盘一致 → seed **跳过**，不覆盖用户文件；不一致时以随包/导入为准重新登记。
4. 缺 `gpl-assets/`（例如只拷了 exe）→ 静默跳过，功能等同改造前：页面给官方地址 + 手动导入。
5. 防假绿约束不变：seed 与手动导入走**同一条** `ImportGPLAsset`（写盘 → 重算哈希 → 回填），占位哈希永远不会被填成"看起来通过"。

### 2.4 合规披露（重要）

- 随包分发 GPLv2 二进制会触发 GPLv2 §3 的**源码提供义务**。本包的做法是：`GPL-COMPLIANCE.txt` 给出上游源码地址（`github.com/ipxe/ipxe`、`github.com/ipxe/wimboot`）与构建命令，并声明「以上游对应 tag 重建、哈希与本文件所列一致」。
- **我没有、也无法在此环境提供「逐字节对应源码快照」**。若你的合规要求是「离线随附源码 tar」，需要你把对应 tag 的源码导出后一并放进分发包（或在内部制品库登记）。
- 折中退路已内置：删掉 `gpl-assets/` 即回到「不随包分发、页面给地址 + 手动导入」，功能不变。这条要写进你的合规评审结论。
- 历史规格文档（`19_m4_prd.md`、`20_m4_architecture.md`、`21_m4_api_contract.md`、`22_m4_data_model.md`）里的旧口径 **未回改**（它们是冻结的过程记录）。若要一并以新口径迭代，需要单开一次文档同步。

### 2.5 验证证据

```
go test -count=1 ./...   → 13 包 ok（含 pxe 新增 4 用例）
go vet ./...             → 无输出
go build -trimpath       → 24.1 MB
```

真实进程冒烟（exe + `gpl-assets/` 同目录）：

| 断言 | 结果 |
|---|---|
| `pxe-assets/boot/` 下文件 | 4 个全部落盘，字节数与 `gpl-assets/` 一致 |
| `manifest.json` | 四项 `present=true`，`expected_sha256` 分别为 `09b92d87…`、`36181cff…`、`0fd8dcc6…`、`5f067ccd…`，与 `Get-FileHash` 结果逐字相同 |
| `/pxe-config` 页 | 200，提示为「安装包已附带」，4 项 `boot/*` 均显示「已就位」 |
| 二次启动 | seed 全部跳过（清单与现盘一致），不重写文件 |

---

## 三、未验证 / 存疑（如实列出）

1. **`-race` 未跑**：本机无 gcc，`OOB_REQUIRE_RACE=1` 会直接 FAIL。新增代码里的并发点只有 `Auth` 的互斥表与 `pipeline.actor()` 的读锁，但**没有竞态检测证据**。
2. **无真实 PXE 硬件验证**：随包二进制是否能在真实网卡 ROM 下引导（BIOS / UEFI x64 / ARM64）无法在本机验证；只验证到「文件落盘 + 哈希 + 清单 + 页面呈现」。
3. **Secure Boot**：随包的 `ipxe.efi` / `ipxe-arm64.efi` 是未签名构建，目标机开 Secure Boot 时仍会拒绝加载（需要 `*-sb` 签名版或关 Secure Boot），本批未处理。
4. **认证只在本机场景验证**：`SameSite=Strict` + 进程级 CSRF 的组合在「同一浏览器多标签」下无问题，但若将来把监听暴露到局域网，需重新评估（当前 Host 白名单锁 `127.0.0.1:8080` 使这种情况不成立）。
5. **口令文件权限**：`0600` 在 Unix 生效；Windows 依赖用户目录 ACL，未做显式 ACL 收紧。
6. **`build.ps1` / `build.sh` 的 12 步门禁未整体跑**（需要 `.tools/goenv.ps1` 环境与 py_compile 等前置）。我只验证了「末尾旁置段」的逻辑等价实现（用同一组 `Copy-Item`/`cp` 命令手工复现）。
7. **GPL 源码快照未提供**（见 2.4）。

---

## 四、回滚

- 前两批回滚点：`E:\project.backup.20261121b`（含菜单/装机 + MAC 准入，21 MB）。
- 本批若需单独撤销认证：删 `backend/internal/config/auth.go`、`backend/internal/web/auth.go`、两份 `login.html`、`auth_test.go`、`actor_test.go`，并回退 `router.go`（去 `authGuard` 与三路由、去 `AuthEnabled`）、`viewmodel.go`、两份 `layout.html`、`pipeline/service.go`（`emit` 改回常量）、`main.go`（删 ⑨ 步）。
- 撤销随包分发：删 `gpl-assets/`，回退 `bundled.go`（含测试）、`main.go` ⑤b 步、两个构建脚本末尾段；`gpl_assets.go` 的 URL 修正是独立 bugfix，建议保留。
- 本批未改动数据库 schema、未新增迁移。

---

## 五、建议的下一步

1. **拿一台真机跑一次**（BIOS 与 UEFI 各一次），确认随包 `undionly.kpxe` / `ipxe.efi` 能取到链脚本——这是目前唯一缺的「真实验收」。
2. **补 gcc 跑 `-race`**（Linux 云主机上即可），把本批的并发点纳入常规 CI。
3. 若要继续简化装机阻力，下一刀应砍在 **ISO（4–10 GB 手传 + 16 GiB 上限）**，而不是继续在二进制上做文章；对应我在首轮报告 Phase 1 的「本机路径导入 / 目录扫描」建议。
4. 装机的「全局单链 + 每台一份」问题（`boot/boot.ipxe` 被后一次备料覆写）还没解，这是「批量装机」真正落地前必须改成每目标一份链脚本的那一步。
