# OOB-M1：桌面介质告警 + GPL 口径修订 + 构建门禁改法清单

本轮按你的三条指示执行：①桌面版介质**暂不硬性限制**，改为「允许选 + 当次明确告警」；②`docs/19–22` 的 GPL 旧口径**改**；③构建门禁/格式化/Secure Boot/DHCP 复核**只列改法，不动手**。

---

## 一、桌面版介质：允许选，但选中即告警（已落地并真机验证）

### 1.1 改了什么

| 位置 | 内容 |
|---|---|
| `internal/pxe/nfsrepo.go` | 新增 `desktopISOOnNFS(assetDir, sha12, isoName) bool` |
| `internal/pxe/install.go` | 新增常量 `warningDesktopISOOnNFS`；NFS 分支就绪后判定并追加告警 |

判据分两级，优先信仓库而非文件名：

1. `<AssetDir>/repo/<sha12>/casper/install-sources.yaml` 里的 `variant`——桌面 24.04 是 `fsimage-layered` 层式清单（`variant: desktop`），server 是 `variant: server`；
2. 仓库尚未导出时，回退到 ISO 文件名含 `desktop`（名字可能被用户改过，只作兜底）。

**不改行为只加告警**：vendor 允许继续下发，产物、菜单、NFS 仓库一切照旧，唯一差别是结果片段里多一条明确提示。

告警文案（按你指定的开头）：

> 此介质无法完成 NFS 装机：Ubuntu 桌面版 ISO 的图形安装器（ubuntu-desktop-bootstrap）在 NFS rootfs 上会停在 Preparing Ubuntu 无法完成安装，请改用 Ubuntu Server ISO（装完服务器版后可再补装桌面）

### 1.2 真机验证（新 exe，23:52 重启后）

用 desktop ISO（`c2e6f4dc37ac`）下发一次，结果片段实际返回：

- 告警列表第一条正是上面那句文案；
- 摘要同时照常显示「安装源已就绪为 NFS 只读仓库（约 5907 MB）」，证明**没有拦截**，只是告知；
- 随后立刻用 server ISO（`5a01a049ff03`）再下发一次，菜单恢复为 `nfsroot=192.168.17.1:/5a01a049ff03`，告警仅剩「该资产无 BMC」那条，`repo/5a01a049ff03/autoinstall.yaml` 785 B 同步重建。

### 1.3 测试

- `TestDesktopISOOnNFS`：文件名兜底、server 名不误判、`variant` 优先于文件名、非法 sha12 不读清单。
- `TestPrepareInstall_DesktopISOOnNFSWarns`：desktop 介质 → 告警必须出现且透出到 Summary，产物仍是 4 个（允许选）；把清单改成 `variant: server` 后同 ISO 不再告警。
- `go test -count=1 ./...` 13 包全绿（pxe 9.102s）。

### 1.4 边界

非 NFS 路线（`url=` 整盘下载）**没有**加这条告警。那是另一个失败原因（整盘进 tmpfs 撑爆内存，已有 P0-B 的内存门槛说明），文案不同，混进来会误导。

---

## 二、`docs/19–22` GPL 口径（已改，附留白说明）

### 2.1 先对齐事实

现役实现**不是**「把 GPL 二进制 embed 进 exe」：`internal/pxe/bundled.go` 从 exe 同目录的 `gpl-assets/` 读文件，`SeedBundledGPLAssets` 启动时落盘到资产目录并**用真实文件回填 SHA256**；`gpl_assets.go` 头注释写死「二进制绝不编译进 exe、绝不伪造」。合规义务由 `gpl-assets/GPL-COMPLIANCE.txt` 承担（许可证、来源、逐文件 SHA256、GPLv2 §3 源码获取途径、删除目录即降级）。

所以旧文档真正的错处是两件：**分发方式**（写成"用户自备、工具不分发"）与 **T-77 文案**（代码里已改成"安装包应已附带并自动就位"）。

### 2.2 改了哪几处

| 文档 | 改动 |
|---|---|
| `19_m4_prd.md` | 「M4 交付边界声明」改为"不 embed 进主程序、不静态链接"；其后新增**现役口径修订**引用块；T-77 文案表同步为代码现役文案；清单内联标注「需自备，本工具不内嵌、不伪造」→「安装包附带、仍缺失请用官方地址导入」（该文件内全部出现处） |
| `20_m4_architecture.md` | DEC-M4-03 加现役修订指引；新增 **§4.1a 现役修订**（分发载体、合规义务、降级路径、原第 2 条「不在本仓库提交」的收窄解释） |
| `21_m4_api_contract.md` | E-67 合规红线句改为"不 embed/不静态链接/不伪造 + 旁置 `gpl-assets/`"；T-77 文案表同步；E-55 清单内联标注描述同步 |
| `22_m4_data_model.md` | §5 GPLv2 红线句改为"独立资源文件处理 + 现役随包分发"，并指向 20 §4.1a |

19 的修订块结尾写了一句兜底：「下文凡出现「工具不分发 / 用户自备」的表述，均按本小节口径阅读。」——这是有意为之，理由见下。

### 2.3 有意保留的 37 处

`不分发 / 需自备 / 用户自备 / 不打包` 在四份文档里还剩 37 处（19 有 18 处、20 有 7 处、21 有 10 处、22 有 4 处）。保留原因：

- 其中多数是**历史裁定记录**（"当时沙箱无法下载 GPL 二进制，故 M4 交付服务+清单"），逐句改成现役会把"当时为什么这么定"抹掉；
- 一部分语义仍然正确（`22` 的资源目录树里"用户自备 GPL 镜像"这一栏，现役依然支持自备覆盖）；
- 真正的对外错处（T-77 文案、分发方式定义）已在 2.2 全部改正。

如果要求**全文统一**（不留任何旧措辞），这属于一次机械化改写：我可以按"逐句给出旧→新 diff 清单"的方式做，但需要你确认是否要覆盖历史裁定语义。

---

## 三、第 3 项：怎么改（只列方案，未动代码）

### 3.1 构建 12 步门禁（`scripts/build.ps1` / `build.sh`）

现状比预期好：`build.ps1` 已经是完整 12 步（1 冻结环境 → 2 `sync_static.ps1` → 3 DDL 逐字节 diff → 4 离线门禁复核 → 5 许可证 0BSD+依赖 → 6 `py_compile runtime_selftest.py` → 7 `go mod verify` → 8 `go vet ./...` → 9 `go test ./... -count=1` → 10 `-race`（缺 gcc 时按 `OOB_REQUIRE_RACE` 决定跳过还是 Fail）→ 11 单文件构建 → 12 `go version -m` 复核），末尾还有 GPL 旁置分发准备。缺的不是脚本，是**它从没被整跑过一次**。

改法：

1. **先跑基线**：`powershell -File scripts\build.ps1`，把首跑失败点记下来。已知三个高风险点：第 2 步会重写 `backend/internal/web/{static,templates}`（GENERATED 镜像，可能产生 diff）、第 5 步对 0BSD 642 B 与官方 sha256 做硬校验、第 6 步依赖 Python 可执行探测。
2. **处理镜像 diff**：若第 2 步产生 diff，说明 `project/frontend/templates` 真源与镜像不同步；以真源重跑 `sync_static`，diff 一并提交，否则第 2 步永远有噪音。
3. **race 策略固定**：本机无 gcc，保持 `WARN 跳过`；发布前在带 C 工具链的机器上 `OOB_REQUIRE_RACE=1` 跑一次留证。
4. **`build.sh` 待核**：`grep '/12'` 在 sh 里没有命中，需确认它是否与 ps1 同构（我未验证）。不同构就以 ps1 为权威门禁，sh 降为 Linux 冒烟，并在两边都写清"以哪个为准"。
5. **落盘证据**：把 12 步输出重定向到 `scripts/build.log` 并随交付物归档——现在的问题是"跑了但没证据"。

### 3.2 `gofmt` 债（33 个文件）

`gofmt -l .` 当前返回 33 个文件（含 `cmd/oob-m1/main.go`、`internal/pxe/script.go`、`internal/web/*_test.go` 等）。改法两步，顺序不能反：

1. **先清债**：`gofmt -w` 分批（建议按包分 3～4 批），每批后 `go build ./... && go test -count=1 ./...` 全绿再进下一批。一次 33 文件全量格式化会产生无法 review 的巨型 diff，且万一夹带逻辑变更无从察觉。
2. **再加门禁**：清到 0 之后，在 `build.ps1` 插一步 `gofmt -l` 非空即 Fail（建议放在第 8 步 `go vet` 之前，命名为 8a 以免打乱现有编号）。顺序反了门禁会永远红。

风险：`gofmt -w` 只改空白/换行/对齐，理论零逻辑变更；但仍需每批跑全量测试，因为仓库里有 GPL 头注释块，个别手写对齐块会被重排。

### 3.3 Secure Boot（`secure_boot_mode`）

现状：`config.go` 里 `disable_sb|signed_shim|""` 只做枚举校验（第 229-230 行），**代码里没有任何签名或校验行为**；实机全程 `disable_sb`。也就是说 `signed_shim` 是个名不副实的开关。

三个选项：

1. **（建议）诚实收窄**：UI/文档把 `signed_shim` 标为「预留，未实现签名链」，服务启用时若选它给一条 Warning（不进 Validate 阻断）。改动约 3 处：`config.go` 保持枚举、`web` 表单提示文案、`docs` 对应段落。零风险，消除误导。
2. **半实现**：`signed_shim` 时下发已签名的 `shimx64.efi`+`grubnetx64.efi`（需用户自备签名材料），iPXE 换 `ipxe.efi` 并校验签名状态。需要真实签名材料，本机无外网也无签名工具链，做不了验证。
3. **完整实现**：引入 `sbsign`/`pesign` 工具链——违背「单文件 + 零新增依赖」红线，不建议。

### 3.4 DHCP `yiaddr` 复核（更正：这条其实不欠）

之前把它列为"未按字节复核"，核实后应划掉：

- 实现：`dhcp_standalone.go:324` `copy(reply[16:20], ipV4)`，standalone 的 `yiaddr` 就是保留 IP；proxy 分支（`dhcp.go:235`）恒为 0，两者互不污染；
- 测试：`dhcp_standalone_test.go` 有 18 组用例，逐字节断言 OFFER/ACK 的 `yiaddr` 一致、`Option 1/3/6/51/58/59` 齐备、定向广播 `yiaddr|^netmask` 计算（含非 /24）、四级发送降级、以及 `yiaddr=0.0.0.0 / 255.255.255.255 / 组播` 三个反例必须 `(nil,false)`。

真正缺的只有「真机抓包对照」：本机无管理员权限，`pktmon` 不可用。若仍要补这个证据，改法是：在目标机 tty 里 `tcpdump -i ens33 -vv -n port 67`（VNC 文本 console 可用键盘），抓一次 OFFER 人工核对；或把那份 hex dump 存成 `testdata` 做 byte-exact 夹具（不需要真机，但需要先抓到一次）。

### 3.5 建议执行顺序

| 顺序 | 事项 | 预估 | 风险 |
|---|---|---|---|
| 1 | 跑 `build.ps1` 基线、记录失败点 | 10 min | 第 2 步可能改 GENERATED 镜像 |
| 2 | 清 `gofmt` 债（分批）＋加门禁 | 40 min | 巨型 diff，需分批 |
| 3 | `signed_shim` 诚实收窄（选项 1） | 15 min | 低 |
| 4 | `yiaddr` 除名（已达标），只留现场抓包手段 | 文档改动 | 无 |
| 5 | `build.sh` 与 ps1 对齐 | 20 min | 需先确认是否同构 |

---

## 四、验证与副作用登记

- `go build ./...`、`go test -count=1 ./...` 全绿（13 包）；新 exe 25,525,760 B。
- 服务重启后 `startup self-check passed`，TCP/UDP 111/2049、HTTP 8081 均在监听。
- **副作用（如实登记）**：验证桌面告警时下发了一次 desktop ISO，`repo/c2e6f4dc37ac/autoinstall.yaml` 被本轮答案覆盖成 785 B（该目录原有一份手工答案）。这是第一轮固化「每次下发同步介质根答案」的预期行为；那套 desktop 仓库已弃用，若将来再用 desktop 介质，答案会按当次内容重写。
- 回滚点：`E:\project.backup.20261121b`；本轮改动集中在 `internal/pxe/{nfsrepo,install}.go`、两份测试、四份 `docs`。
