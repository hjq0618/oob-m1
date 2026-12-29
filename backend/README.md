# OOB-M1 带外装机工具

单机自包含的 PXE 装机服务：Go 后端 + Web 控制台 + 自带 DHCP / TFTP / HTTP / NFS 数据面，用于在无外部 DNS/DHCP 环境里把 Linux（CentOS/RHEL、Kylin、Ubuntu、Oracle Linux）与 Windows 从裸盘装成系统。

> 本仓库为 2026-11-24 阶段版本：数据已清空，可直接以空库启动。

## 版本与变更

当前版本 `v0.1.20261124`（阶段版本：数据已清空，可直接以空库启动）。

- **改了什么** → `CHANGELOG.md`：按 R0 / 第一轮 / v3 / v4 / v5+v6 五个批次逐条记录「问题 → 改法 → 验证」，并附 `T-70 ~ T-107` 错误码总表与未修项清单。
- **凭什么这么改** → `docs/reports/`：9 份实现与修复说明（NFS 路线、认证与分发改造、GPL 口径修订、P0-B 实施等落地记录）。各系统真机实测与分轮测试报告属交付归档，不随仓库分发。
- 验证基线：`go vet ./...` exit 0；`go test ./... -count=1` 13 包全 ok（623 PASS / 0 FAIL / 4 SKIP）；空库冒烟 `GET /login=200`、`err.log` 0 字节。

注意：报告里引用的证据截图目录（`_qa4*/`、`_qa5*/`、`_qa6_win/`）已在阶段收口时按清理要求删除，仓库内只保留结论与文字证据，截图不可再取。

## 目录结构

```
cmd/oob-m1/            程序入口（启动、迁移、资产目录初始化）
internal/asset/        资产与 CSV 导入
internal/audit/        审计落库与保留策略
internal/config/       配置与校验
internal/cred/         BMC 凭据加密
internal/ipmi/         IPMI 客户端
internal/pipeline/     批量任务编排
internal/probe/        端口/带外探活
internal/profile/      厂商标配方案
internal/pxe/          数据面核心：DHCP/TFTP/HTTP/NFS、引导链、应答渲染、介质解析
internal/redfish/      Redfish 客户端与 Profile
internal/store/        SQLite 存储与迁移
internal/web/          Gin 路由、HTMX 页面、内嵌模板与静态资源
dist/                  构建产物（当前为 windows/amd64 可执行文件）
gpl-assets/            随包 iPXE / wimboot 二进制与 GPL 合规说明
docs/reports/          实现与修复说明（9 份）
CHANGELOG.md           各轮改动、错误码总表、未修项
```

## 构建

需要 Go 1.22.5（Windows/amd64）：

```powershell
cd E:\project\backend
go vet ./...
go test ./... -count=1
go build -o dist\oob-m1-windows-amd64.exe .\cmd\oob-m1
```

模板与静态资源通过 `//go:embed all:static all:templates` 内嵌，改 `internal/web/static` 或 `templates` 后必须重新构建并重启，否则页面不更新。

## 运行

三个环境变量必须同时给出，否则会因主密钥不匹配报 `T-21`，或在 exe 同目录另建空库：

```powershell
$env:OOB_DB_PATH    = 'E:\project\backend\oob-m1.db'
$env:OOB_KEY_FILE   = 'E:\project\backend\oob-m1.key'
$env:OOB_ADMIN_PASSWORD = '<管理员口令>'
Start-Process -FilePath 'dist\oob-m1-windows-amd64.exe' -WorkingDirectory (Get-Location) `
  -RedirectStandardOutput 'oob-web.out.log' -RedirectStandardError 'oob-web.err.log'
```

- 控制台：`http://127.0.0.1:8080/`（口令登录）
- 数据面默认：UDP 67 DHCP、UDP 69 TFTP、TCP 8081 HTTP、TCP 2049 NFS，绑定装机网段（如 `192.168.17.1`）
- 首次启动会在 exe 同目录生成 `pxe-assets/`（含 `manifest.json`），若 `gpl-assets/` 随包存在会自动落盘五个引导资产（BIOS / UEFI x64 ipxe+snponly / UEFI ARM64 / wimboot）并回填真实 SHA256

## 测试

```powershell
go test ./... -count=1                # 全量，当前 623 PASS / 0 FAIL / 4 SKIP
go test ./internal/web -count=1       # 页面与路由
go test ./internal/pxe -count=1       # 数据面与应答渲染
```

4 个 SKIP 为既有环境门控：2 个 Windows 符号链接权限、2 个需 `PXE_REAL_ISO` 指向真实 ISO。

## 部署介质

- 镜像源与介质目录不随仓库分发；在「装机配置 → 介质导入」里导入 ISO 后由 `pxe-assets/iso/<sha12>/` 存放解包结果。
- 真实装机前确认：目标网段、网关、`220–230` 地址池，以及目标机磁盘控制器驱动是否在 `boot.wim` 内（RAID/HBA 机型需注入厂商驱动或改用 AHCI）。

## 已知限制（当前阶段）

- 不做存储驱动注入：WinPE 侧无对应驱动时 `diskpart` 看不到磁盘。
- 装机任务、DHCP 租约、MAC 准入均为进程内状态，重启即丢。
- Windows 真机流程走到 OOBE 产品密钥页，未进桌面；版本号未从屏幕读回。
- `off` 模式不占 67 端口，但仍提供 TFTP/HTTP/NFS。
- standalone 模式 DHCP 绑通配地址，多网卡环境存在跨网段应答风险。
- 二次 DHCP 在 `ipxe=false` 时 chain 不下发（`IsIPXE()` 只认 Option 77），根因未定位。
- Once-Consumed 目标装机失败后重试会被引回本地盘，需重新登记。

完整清单（含 16 项未验证项与逐项原因）见 `CHANGELOG.md` §七。

## 第三方与合规

`gpl-assets/` 内为 GPLv2 的 iPXE / wimboot 官方构建，来源、版本、SHA256 与源码获取方式见 `gpl-assets/GPL-COMPLIANCE.txt`；其它第三方声明见 `THIRD_PARTY_NOTICES.md`。
