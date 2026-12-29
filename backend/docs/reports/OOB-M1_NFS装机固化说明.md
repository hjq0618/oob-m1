# OOB-M1 NFS 装机：两项固化落地说明

对应上一份《OOB-M1_NFS装机端到端跑通报告》第六节的欠账第 1、2 条。这两项此前只能靠环境变量和手工放文件维持，现已写进产品代码并加回归测试。

## 改动

- `backend/internal/pxe/nfsrepo.go` — 新增常量 `casperNFSMaskArgs`：`systemd.mask=NetworkManager.service` / `NetworkManager-wait-online.service` / `casper-md5check.service`。注释写清三条的由来，并显式标注**不得加 `systemd-networkd*`**（subiquity 的 `netplan apply` 依赖它，mask 掉会 `returned non-zero exit status 1`）。
- `backend/internal/pxe/nfsrepo.go` — 新增 `writeRepoAutoinstall(assetDir, sha12, answer)` 与 `isHex12`。它把本次下发的 autoinstall 答案写到 `<AssetDir>/repo/<sha12>/autoinstall.yaml`，写前去掉 `#cloud-config` 首行（介质根不按 cloud-config 数据源解析），只处理含 `autoinstall:` 的产物。
- `backend/internal/pxe/install.go` — NFS 分支里把 `casperNFSMaskArgs` 直接拼进 `INSTALL_SOURCE_ARGS`，并在仓库就绪后调用 `writeRepoAutoinstall`。写失败只打一行 stderr、不阻断计划生成（HTTP 的 user-data 通道仍可用）。
- `backend/internal/pxe/nfsrepo_test.go` — 新增两条固化用例：`TestCasperNFSMaskArgs`、`TestWriteRepoAutoinstall`。后者覆盖“历史残留被覆盖”“非 autoinstall 产物不写”“非法 sha12 不写且不建目录（防路径穿越）”。

为什么必须同步介质根而不是只靠 `ds=nocloud-net`：Canonical 的 autoinstall 数据源优先级里介质根高于 cloud-config。上一次调试就踩到——手工留在仓库根的旧答案仍带 `packages: [ubuntu-desktop]` 和 `set-name: all`，后者会把承载 NFS root 的网卡改名，安装当场停死。这类“残留文件静默盖掉新答案”的错装必须由服务端主动消除。

## 验证

- `go build ./...` → 通过
- `go vet ./...` → 无输出
- `go test -count=1 ./...` → 13 个包全部 `ok`（`internal/pxe` 8.243s，`internal/web` 12.942s）
- 新增用例：`TestCasperNFSMaskArgs` PASS、`TestWriteRepoAutoinstall` PASS

端到端（不靠任何手工注入）：

- 把 `OOB_PXE_EXTRA_CMDLINE` 置空、把仓库根的 `autoinstall.yaml` 备份并删除后，重新下发 `/pxe/install/once`
- 菜单 `imgargs` 自动带出三条 mask：
  `... netboot=nfs nfsroot=192.168.17.1:/5a01a049ff03 systemd.mask=NetworkManager.service systemd.mask=NetworkManager-wait-online.service systemd.mask=casper-md5check.service autoinstall ds=nocloud-net;s=http://192.168.17.1:8081/answer/baefa6c68d90/`
- 仓库根的 `autoinstall.yaml` 被自动重建（785 字节）：无 `#cloud-config` 首行、无 `set-name`、含 `uri: "file:/cdrom"`
- 服务端日志无 `repo autoinstall sync failed`

## 未验证 / 存疑

- **未再完整重装一遍**。本轮固化的产物与上一轮实机装通的组合逐字等价（同样的三条 mask、同一份答案），唯一差异是这次没带 `systemd.debug_shell=1`（那是排障用的 tty9 root shell，与安装结果无关）。重启目标机后它直接从已装好的盘进到 `pxe-test login:`（盘 2889.6 MB），PXE 一次性任务未再触发，因此这一轮无法作为“重新装一次”的证据。
- **覆盖写与 NFS 读并发时的行为未验证**。`atomicWriteBytes` 是 rename 覆盖；Windows 上若该文件正被 NFS 服务端的读句柄持有，rename 可能因共享冲突失败。函数返回值会被 `install.go` 捕获并只打日志，属于已知降级，未做并发实测。
- 反向操作未做：若运维手工删掉仓库根的 `autoinstall.yaml`，只有下一次 `/pxe/install/once` 才会补回；单纯重启目标机不会触发。

## 需要你决定

- 剩余欠账还有 5 条（`install_menu_ubuntu.txt` 第 48 行的 `ds=nocloud-net` 是否保留双通道、`desktop=ubuntu-desktop` 改走 server ISO + 本地 apt 源、`config.go` 的 `Validate()` 补 NFS 端口校验、`CasperRepo.Bytes` 口径、ISO 删除不清理 `repo/<sha12>` 孤儿目录）。要不要一起做，还是先只处理与“装不上/装错”直接相关的前两条。

---

# 第二轮：desktop 与 apt 源策略

## 改动

- `backend/internal/pxe/profile_answer.go` — `apt` 段改为按 `desktop` 条件化：
  - `desktop=none`（最小 server）→ 仍写 `primary: [{arches: [default], uri: "file:/cdrom"}]`，完全离线可装；
  - `desktop=ubuntu-desktop` → **不写 `primary`**，回退安装器默认官方源，只保留 `geoip: false`。
  理由：server ISO 的 `pool` 只含 server 包，`ubuntu-desktop` 及其依赖树根本不在里面，锁到 `file:/cdrom` 会得到一个必然失败的安装；而完全不锁本地又会让离线的最小 server 装死在 `Mirror/cmd-apt-config`，两者必须分开。
- `backend/internal/pxe/install.go` — 在答案渲染之后按产物里的 `    - ubuntu-desktop` 判据追加一条 Warning：“桌面模式：ubuntu-desktop 及其依赖不在安装介质的本地 pool 内，目标机需可达 apt 镜像；离线环境请改用 desktop=none 并在装完后自行补装”。判据直接看最终下发的产物，比再解析一遍 body 更贴近实际。
- `backend/internal/pxe/templates/install_menu_ubuntu.txt` — 在 `imgargs` 上方加注释，固化两条 autoinstall 通道的优先级与“不要手工改介质根那份”的原因（行为不变，`ds=nocloud-net` 作为 HTTP 兜底保留）。
- 测试：新增 `TestRenderProfileAnswer_AptSourceByDesktop`（两种 desktop 的 apt 段差异）、`TestPrepareInstall_UbuntuDesktopWarnsAptMirror`（桌面模式有告警、最小 server 无该告警，且告警透出到 Summary）。

## 为什么保留 `ds=nocloud-net`（而不是改成只走介质根）

两条通道互为兜底：介质根是本地读取、零网络依赖，优先级也更高；`ds` 通道走 HTTP，在介质根被误删或某个版本不读介质根时仍能救回来。真正要防的不是“多一条通道”，而是“两条内容不一致”——这个问题已由上一轮的 `writeRepoAutoinstall` 在每次下发时同步解决，所以保留双通道是净收益。

## 验证

- `go build ./...` → 通过；`go vet ./...` → 无输出
- `go test -count=1 ./...` → 13 个包全部 `ok`（`internal/pxe` 9.811s，`internal/web` 18.340s）
- 新增用例：`TestRenderProfileAnswer_AptSourceByDesktop` PASS、`TestPrepareInstall_UbuntuDesktopWarnsAptMirror` PASS
- 真实下发核对（desktop=none）：菜单注释正常渲染、`imgargs` 完整且三条 mask 在位；`user-data` 的 apt 段为 `geoip: false` + `primary: uri: "file:/cdrom"`；仓库根 `autoinstall.yaml` 同步重建

## 未验证 / 存疑

- **`desktop=ubuntu-desktop` 未做真实装机**。当前实验环境是 host-only、无外网出口，ubuntu-desktop 的依赖树不可能从本地介质拿到，跑一遍只会得到预期内的 apt 失败。这条只能在有外网 apt 镜像的环境验证；单测覆盖的是“答案与告警是否正确生成”，不是“桌面能否装上”。
- 没有改 ISO 选择逻辑：桌面模式仍允许选 desktop ISO。desktop ISO 的 GUI bootstrap 在 NFS rootfs 上已被证伪，但“强制改选 server ISO”涉及资产选择与用户可见行为，属于要你拍板的改动，本次未越界。

## 需要你决定

- 剩余 3 条欠账：`config.go` 的 `Validate()` 补 `NFSPort`/`PortmapPort(111)` 校验、`CasperRepo.Bytes` 展示口径对齐整树、ISO 删除时清理 `repo/<sha12>` 孤儿目录。这三条都不影响“能不能装”，但都会在运维现场造成误判或磁盘残留，建议一起收掉。
