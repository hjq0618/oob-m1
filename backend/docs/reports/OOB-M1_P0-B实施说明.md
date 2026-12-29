# OOB-M1 P0-B 实施说明（Ubuntu 内存门槛）

> 2026-11-21 · 依据 P0 实测（4 GB 目标机装 5.78 GB Desktop ISO 在 1770 MB 处 `No space left on device`）

## 一、方案变更：原「squashfs 分离」不可行

原计划是把 `casper/filesystem.squashfs` 单独分发、用 `netboot=url url=…/filesystem.squashfs` 把内存需求从 11.6 GB 降到约 7.2 GB。核对官方契约与实机报告后，这条路在 **Ubuntu 24.04 上不成立**：

| 依据 | 内容 |
|---|---|
| 官方 manpage（casper 1.498, noble） | `netboot=url` 时 `iso-url=`/`url=` **必须指向 `.iso`**（"the ISO will be downloaded and mounted"）；`todisk=` 只是把已下载介质再拷到盘上，下载仍在 tmpfs |
| 上游实测（Rescuezilla 2.6.2，24.04 内核） | `netboot=url url=…squashfs` → `wget: bad address ''`；`netboot=http` 已移除（回退 CIFS）；`fetch=` 被忽略；**只有整盘 ISO + `url=` 能工作** |
| 对比 | `netboot.xyz` 里 `netboot=url url=…squashfs` 的写法只适用于 20.04 及更早 |

结论：24.04 没有「零拷贝挂 squashfs」的能力，任何试图省内存的参数只会把失败点前移到 `wget`。真正能降内存的只有 **NFS 挂载（`netboot=nfs`）** 或 **iSCSI/虚拟光驱（iVentoy 那条路）**，两者都需要新增服务端能力，不在本次范围内。

## 二、本次落地：把门槛算清楚并明确告知

不改变任何引导参数，只保证现场**在按键之前**就知道内存够不够。

### 改动文件

- `backend/internal/pxe/install.go`
  - 新增 `ubuntuISOBytes()`：优先 `os.Stat` 真实落盘 ISO，回退 manifest 运行时 `Size`；拿不到返回 `ok=false`，绝不猜数字。
  - Ubuntu autoinstall 分支按 `ceil(2×ISO)` 算出 GB 门槛，写入 `Plan.ISOBytes` / `Plan.RequiredRAMBytes`，并向 `Summary` 追加一句（含 ISO 大小与「≥ N GB」）。
  - 刻意**不写进 `Warnings`**：既有 W4 契约是「有整盘 ISO 时 Warnings 为空」，门槛属于「告知」不是「故障」。
- `backend/internal/pxe/templates.go`
  - `renderCompositeKeys` 增加 `INSTALL_RAM_NOTE`（整行 echo，与 `INSTALL_SOURCE_NOTE` 同一套 compose 机制，不经 `ipxeSafe` 单值校验）。
- `backend/internal/pxe/templates/install_menu_ubuntu.txt`
  - `:linux_install` 段新增 `@@INSTALL_RAM_NOTE@@`，位置在「安装源就绪」提示之后、`sleep 5` 之前。
- `backend/internal/pxe/ubuntu_ram_test.go`（新增，3 个用例）
  - 读真实文件大小（用 `Truncate` 造稀疏 ISO，不写 6 GB 数据）；文件删除后必须回到 unknown。
  - 1.2 GB ISO → `RequiredRAMBytes = 3 GB`、Summary 含「≥ 3 GB」、菜单 `echo … at least 3 GB`、Warnings 仍为空。
  - 缺介质 → 门槛为 0、Summary 不出现数字、菜单如实写 `requirement unknown`，且仍落 4 个产物。
- `docs/37_operation_guide.md`（8.9 节重写、Q14 重写）、`docs/38_pxe_single_server_install_runbook.md`（故障表新增一行）

### 现场可见的变化

- 结果摘要：`…；Ubuntu 整盘 ISO 5.78 GB 需先下载进目标机内存（casper 的 tmpfs 默认只占物理内存 50%），目标机内存需 ≥ 12 GB`
- iPXE 菜单进入安装分支前：`echo Target RAM must be at least 12 GB - casper downloads the ISO into RAM (2x ISO size)`
- 介质缺失时：菜单 `requirement unknown`，不编数字

> 措辞用 `at least` 而非 `>=`：`validateCompositeValue` 会拒绝 `>`、`;`、`$`、引号（本次踩到一次 T-78）。

## 三、验证证据

```
go vet ./...            → 无输出（exit 0）
gofmt -l <改动文件>      → 无输出
go test -count=1 ./...  → 13 包全 ok（pxe 8.565s、web 11.515s）
go build -trimpath ./cmd/oob-m1 → 24.1 MB
```

新增用例：

```
=== RUN TestUbuntuISOBytesReadsRealSize              --- PASS (0.02s)
=== RUN TestPrepareInstall_UbuntuRAMRequirementWarns --- PASS (0.11s)
=== RUN TestPrepareInstall_UbuntuRAMNoteUnknownWhenISOMissing --- PASS (0.09s)
```

端到端（真实 5.78 GB Desktop ISO，重新备料后读结果片段与菜单原文）：

```
install=200
Ubuntu 整盘 ISO 5.78 GB 需先下载进目标机内存（casper 的 tmpfs 默认只占物理内存 50%），目标机内存需 ≥ 12 GB
echo Target RAM must be at least 12 GB - casper downloads the ISO into RAM (2x ISO size)
```

## 四、未验证 / 风险

1. **没有在 ≥12 GB 内存的目标机上把安装真正跑完**：宿主总内存 23.8 GB、可用 9.6 GB，开 12 GB 虚拟机会挤压宿主；因此「12 GB 门槛是否足够走完 subiquity + autoinstall」仍是按 2×ISO 的理论值与 4 GB 失败点推出的结论，未实测闭环。
2. 门槛按 **tmpfs=50% RAM** 的默认值推算。casper 支持 `size=` 调 overlay 大小，但调到 90% 会把系统推到 OOM 边缘，本工具不生成该参数。
3. ISO 大小的读取依赖落盘文件；若 manifest 项存在但文件被外部删除，会退化成 unknown（不阻断备料）。
4. 仍未做 NFS / iSCSI 路线——那是真正能「小内存装大 ISO」的方案，见下。

## 五、下一步（按收益排序）

| 方案 | 效果 | 代价 |
|---|---|---|
| **NFS 挂载**（`netboot=nfs nfsroot=`） | squashfs 直接从 NFS 挂载，**不占目标机内存**，4 GB 机器也能装 Desktop | Go 内嵌 NFS server（或依赖 Windows NFS 服务）+ 目标机 initramfs 的 nfs 客户端可用性需实测；1–2 天 |
| **iSCSI SAN boot**（iPXE `sanboot`） | 把 ISO 作虚拟光驱，零内存、零等待，最接近 iVentoy | 内置 iSCSI target，3–5 天，端口 3260 与防火墙要一并处理 |
| **镜像分级** | 页面直接推荐 Server ISO 并显示各 ISO 的内存门槛 | 0.5 天（可先做：门槛数字已经在算了，只差一个推荐文案） |

我的建议：先做「镜像分级」把 Server ISO 推荐做出来（现场多数场景够用），再评估 NFS——它比 iSCSI 工程量小、对 Windows 单 exe 的侵入也更小。

## 六、回滚

只涉及 `install.go` / `templates.go` / `install_menu_ubuntu.txt` 三个文件与新增测试/文档；回滚点 `E:\project.backup.20261121b`。回滚后需重新构建并重新备料（菜单含新占位符，旧产物会因 SHA 不匹配被拒，属预期）。
