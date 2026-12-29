# OOB-M1：iSCSI SAN boot 可行性核实与 NFS 路线

日期：2026-11-21　环境：Windows 工具机 + VMware 目标机 Ubuntu 24.04（4 GB 内存，BIOS）　范围：仅核实，未改代码

---

## 1. 结论

**iSCSI SAN boot 在 Ubuntu 24.04 live 上不可行，不建议继续投入。NFS 路线可行，且是唯一能在 4 GB 目标机装完 Ubuntu 的方案。**

两条子路径都断：

| 路径 | 做法 | 断点 |
|---|---|---|
| A. `sanboot` 直挂 | `sanboot iscsi:...` 或 `sanboot http://.../x.iso`，把远端 ISO 当 INT13 硬盘 | 5.78 GB ISO 走 INT13 不可靠（iPXE 论坛 3 GB ISO 即报 `EDD: Error 0400 reading sector`）；即便起来，内核接管后 iPXE 的 INT13 驱动失效，ISO 内容不可再访问 |
| B. `sanhook` + iBFT | 只挂不引导，让内核登录 iSCSI，casper 用 `live-media=/dev/sdX` | **Ubuntu live initrd 里没有 iSCSI 用户态工具**（见下），内核无法登录，`/dev/sdX` 不会出现 |

## 2. 决定性证据：目标机 initrd 解剖结果

对象是本次实测导入的真实产物 `E:\project\pxe-assets\iso\c2e6f4dc37ac\initrd`（75,104,318 字节）。它是多段拼接的 cpio：

| 段 | 位置 | 形态 | 内容 |
|---|---|---|---|
| 1 | 0 起 | 明文 cpio newc | 微码（`kernel/x86/microcode/*.bin`），5 条 |
| 2 | ~8.0 MB 起 | 明文 cpio newc | firmware + `usr/lib/modules/6.8.0-41-generic/*`，1,542 条 |
| 3 | 52,207,104 起 | **zstd 压缩 cpio**，解压后 51,113,984 字节 | 主 initramfs，**1,135 条** |

对第 3 段（也就是真正跑 `/init` 的那段）逐条检索：

```
检索 iscsi|ibft  →  0 条
检索 nfs        →  scripts/nfs, usr/bin/nfsmount
检索 casper     →  scripts/casper(35 KB), scripts/casper-bottom/*(40+), scripts/casper-premount/20iso_scan
```

**关键陷阱**：第 2 段的模块列表里能看到 `scsi/iscsi_tcp.ko.zst`、`libiscsi.ko.zst`、`scsi_transport_iscsi.ko.zst`，很容易误判成"支持 iSCSI"。但这些只是内核驱动模块，**没有 `iscsistart` / `iscsiadm` / `scripts/iscsi` 这些用户态登录工具**，模块再全也连不上 target。Ubuntu 的 open-iscsi 只在装了 `open-iscsi` 包并配置过 root-on-iSCSI 时才会被 initramfs-tools 的 hook 打进 initrd，live ISO 构建不带。

## 3. 决定性证据：casper 源码里官方就有 NFS 分支

`scripts/casper` 的 `do_netmount()`（第 207 行起）原文逻辑：

```sh
if [ "${NETBOOT}" = "url" ] ; then
    do_urlmount            # ← 我们已实测：wget 整盘 ISO 到 tmpfs
elif [ "${NETBOOT}" != "nfs" ] && do_cifsmount ; then
    rc=0
elif do_nfsmount ; then    # ← nfsmount -o nolock -o ro${NFSOPTS} "${NFSROOT}" "${mountpoint}"
```

`do_nfsmount()`（第 232 行）调用 `usr/bin/nfsmount`，参数来自命令行 `nfsroot=server:/dir[,opts]` 的逗号后部分。挂载成功后校验：

- `is_casper_path $mountpoint`：只要求 `$mountpoint/casper/` 下有 `*.squashfs`；
- `matches_uuid`：只有显式传了 `uuid=` 才校验 `.disk/casper-uuid*`，不传就跳过。

结论：**只要 NFS 导出目录里有 `casper/filesystem.squashfs`，casper 就能起来，不需要解开整个 ISO**。

## 4. 三条路线对比

| 维度 | A. 内置只读 NFSv3（推荐） | B. 维持内存门槛（已实现） | C. 自制 initrd 注入 open-iscsi |
|---|---|---|---|
| 4 GB 目标机能否装完 | 能 | **不能**（需 ≥12 GB） | 理论上能 |
| 新增工作量 | 中高（NFSv3 server + 仓库准备 + 菜单参数），约 2–3 人日 | 零 | 中，但每次 ISO 版本升级都要重做 |
| 新增依赖 | 无（Go 内置，免装 Windows NFS 组件） | 无 | 破坏官方 initrd 完整性，Secure Boot / 校验风险 |
| 磁盘占用 | +2.8 GB（只提 squashfs） | 0 | +initrd 体积 |
| 可维护性 | 好 | 最好 | 差 |

## 5. A 方案设计要点

**仓库准备**（控制面新增一步）
- 从已导入的 ISO 中只抽两个东西：`casper/filesystem.squashfs`（约 2.8 GB）与 `.disk/`（casper-uuid 等元数据），落到 `<assets>/repo/<sha12>/`。
- `vmlinuz` / `initrd` 维持现有 HTTP 分发，不进 NFS。
- 提取方式：工具机用 `Mount-DiskImage` 挂 ISO 后拷贝，或 Go 侧引入只读 ISO9660 解析（`diskfs`）——前者零依赖，建议先做前者。

**NFS 服务**（`pxe` 包新增）
- 只读、TCP、NFSv3；实现 RPC 的 `NULL / GETATTR / LOOKUP / READ / READDIR / READDIRPLUS / ACCESS / FSSTAT / FSINFO / PATHCONF`，MOUNT 的 `MNT / UMNT / NULL`。
- 端口固定：NFS 2049、MOUNT 自选（如 2048）。**不要依赖 rpcbind/portmap(111)**——Windows 上占 111 需要额外权限且易冲突；改为在 `nfsroot` 的选项里带 `port=2049,mountport=2048` 让客户端直连。
- 文件句柄用"路径哈希 + inode 校验"，避免路径穿越；导出根之外一律拒绝。

**菜单参数**（`install_menu_ubuntu.txt` 的 `:linux_install`）
```
kernel  ... ip=dhcp netboot=nfs nfsroot=<server>:<export>,proto=tcp,port=2049,mountport=2048 ro quiet splash
```
并把已有的 `INSTALL_RAM_NOTE` 从"必须 ≥12 GB"改为"已启用 NFS 只读仓库，内存需求约 2 GB"。

**内存账**：casper 不再 wget 整盘，改为 loop 挂 NFS 上的 squashfs（loop over NFS 文件是允许的），常驻内存降到 2–3 GB 量级；代价是首屏读取比本地盘慢，实测速率参考现有 100 Mbps 链路 5.5 MB/s。

## 6. 实施顺序建议

| 阶段 | 内容 | 验收 |
|---|---|---|
| P0-C1 | 仓库准备：从 ISO 抽 `casper/filesystem.squashfs` + `.disk`，控制面加"仓库就绪"状态与页面提示 | 目录结构正确、大小与 ISO 内一致、SHA256 通过 |
| P0-C2 | Go 只读 NFSv3 服务：先用 Linux 主机 `mount -o port=...,mountport=...` 验证协议正确 | 外部 NFS 客户端可挂载并读到文件 |
| P0-C3 | 菜单切 `netboot=nfs`，VM 实测 4 GB 目标机跑通 casper → subiquity | 目标机进入安装器，`df` 内存占用 < 4 GB |

## 7. 需要你确认

1. 走 A 还是 B（B 的好处是零风险，代价是目标机要 12 GB 内存）。
2. 若走 A：Windows 工具机上允不允许我执行 `Mount-DiskImage` 挂 ISO 抽 squashfs（需要一次磁盘/镜像操作权限）。
3. 若走 A：NFS 端口用 2049/2048 固定端口方案是否可接受（免装 Windows NFS 组件、免占 111）。

## 8. 本次核实留下的东西

- 临时工具：`E:\project\.tools\rdscan\`（zstd 段定位与解压）、`E:\project\.tools\cpio-ls\`（cpio 枚举），均为一次性分析工具，不属于产品代码，可随时删除。
- 解出的 initrd 明文与展开目录：`E:\project\.tools\rdscan\main.cpio`（51 MB）、`x\`（部分符号链接因 Windows 权限未解出，脚本文件正常）。
- **产品代码零改动**，回滚点不变（`E:\project.backup.20261121b`）。
