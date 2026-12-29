# OOB-M1 带外装机工具（项目总仓）

单机自包含的 PXE 装机服务：Go 后端 + Web 控制台 + 自带 DHCP / TFTP / HTTP / NFS 数据面，用于在无外部 DNS/DHCP 环境里把 Linux（CentOS/RHEL、Kylin、UOS、Ubuntu、openSUSE、openEuler、Debian）与 Windows 从裸盘装成系统；同时提供 Redfish / IPMI 带外管理与介质导入。

- 代码入口：`backend/`
- 设计文档：`docs/`（29 份编号文档 + 台账）、`backend/docs/reports/`（9 份实现与修复说明）
- 交付安装包：见仓库 **Releases**（`v1.0.3` 附件 `oob-m1-1.0.3.zip`，35,947,015 字节，SHA256 `81d389f59b3728c3e78a6e87f901f827b369322f157ec09a141d12ce7739846a`）

## 目录结构

```
backend/                  Go 后端与 Web 控制台（含 go.mod、构建/出包脚本）
  cmd/oob-m1/             程序入口
  internal/               PXE 数据面、web、store、redfish、ipmi 等 13 个包
  docs/reports/           9 份实现与修复说明
  gpl-assets/             随包 iPXE / wimboot 二进制与 GPL 说明
  assets/                 入库的运行期资产：debian-di-supplement、drivers\win\x64
  build.ps1               开发构建（台账同步 → 全量测试 → 编译 → 组装 dist\run）
  release.ps1             一键出包（资产同步 → 白名单组装 → SHA256SUMS → 压缩 → 解包复核）
docs/                     设计文档 00~38（29 份）、能力台账、整机验证矩阵、打包规范
goroot/                   Go 1.22.5 工具链（本机自用，未入库）
evidence.zip              验收证据归档（62 MB，未入库）
```

交付安装包不随仓库分发：出包后作为 **Release 附件**上传，`backend/*.zip` 已在 `.gitignore` 中排除。

## 环境要求

- Windows amd64
- Go 1.22.5：`E:\project\goroot\go\bin\go.exe`
- 后端模块根：`backend/`（`go.mod` 所在目录）

`build.ps1` 与 `release.ps1` 里的 `$Go` 已指向上述路径；若换机器需改这两个变量。

## 构建

```powershell
pwsh -NoProfile -File E:\project\backend\build.ps1
```

顺序为：能力台账同步（`gencap`）→ `go test ./...` → 编译到 `backend\dist\bin\oob-m1.exe` → 组装 `backend\dist\run\`。台账与能力表不同步时测试直接失败，构建被挡住。

`dist\run\` 就是可直接运行的目录：`oob-m1.exe` + `gpl-assets\` + `pxe-assets\{debian-di-supplement, drivers\win\x64}`，双击 exe 即可起服务，不需要再手工补目录。

## 出包

```powershell
pwsh -NoProfile -File E:\project\backend\release.ps1 -Version 1.0.3
```

自 1.0.3 起，`debian-di-supplement` 与 `drivers\win\x64` 由 `backend\assets\` 入库，出包时自动镜像同步到 `dist\pxe-assets\`；白名单资源缺任何一项都会中止。出包规则与验收清单见 `docs/打包规范.md`。

WinPE 驱动包只随包 Intel i40e（x722），vmware-vmxnet3 自 1.0.3 起不再分发。

## 运行

```powershell
$env:OOB_DB_PATH        = 'E:\project\backend\oob-m1.db'
$env:OOB_KEY_FILE       = 'E:\project\backend\oob-m1.key'
$env:OOB_ADMIN_PASSWORD = '<管理员口令>'
```

- 控制台 `http://127.0.0.1:8080/`（口令登录）
- 数据面默认 UDP 67（DHCP）、UDP 69（TFTP）、TCP 8081（HTTP）、TCP 2049（NFS），绑定装机网段

三个环境变量必须同时给出，否则会因主密钥不匹配报 `T-21`。

## 测试

```powershell
cd E:\project\backend
& E:\project\goroot\go\bin\go.exe test ./... -count=1
```

基线：13 个包全 ok，623 PASS / 0 FAIL / 4 SKIP（SKIP 为 Windows 符号链接权限与需真实 ISO 的环境门控）。

## 文档索引

| 文档 | 内容 |
|---|---|
| `docs/01_m1_prd.md` ~ `docs/28_m5_delivery_report.md` | M1~M5 各期 PRD / 架构 / 接口 / 数据模型 / 交付报告 |
| `docs/整机验证矩阵.md` | 装机能力×固件×分区组合矩阵与验收口径 |
| `docs/capability-ledger.csv` | 能力状态唯一真源（改动后须跑 `gencap` + `go test`） |
| `docs/打包规范.md` | 随包必需资源白名单、三条硬规矩、出包验收 checklist |
| `docs/STATUS.md` | 结项时的能力、欠账与已知限制总账 |
| `backend/CHANGELOG.md` | 各轮改动、错误码总表（T-xx）、未修项清单 |
| `backend/docs/reports/` | 9 份实现与修复说明（NFS、认证与分发、GPL 口径等落地记录） |

## 未入库内容

- `goroot/`：Go 工具链（215 MB），按机器环境单独部署
- `evidence.zip`：验收证据归档（62 MB），随交付单独存放
- `backend/dist/`：构建产物（`bin\oob-m1.exe`、`run\` 可运行目录），由 `build.ps1` / `release.ps1` 生成
- `backend/*.zip`：交付安装包，出包后作为 Release 附件上传，不入库
- `backend/data/`、`*.db`、`*.key`、日志：运行期数据与凭据

`debian-di-supplement` 与 WinPE 驱动包**已入库**在 `backend/assets/`，不再属于“需手工获取”的资源。

## 已知限制

见 `backend/README.md`「已知限制（当前阶段）」与 `docs/STATUS.md`。要点：不做存储驱动注入、进程内状态重启即丢、Windows 真机停留在 OOBE 密钥页、二次 DHCP 在非 iPXE 环境不下发 chain。

## 第三方与合规

`backend/gpl-assets/` 内为 GPLv2 的 iPXE / wimboot 官方构建，来源、版本、SHA256 与源码获取方式见 `backend/gpl-assets/GPL-COMPLIANCE.txt`；其它声明见 `backend/THIRD_PARTY_NOTICES.md`。
