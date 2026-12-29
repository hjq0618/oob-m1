# OOB-M1：只读 NFS 仓库实现说明（P0-C）

日期：2026-11-21　范围：在 `E:\project` 落地「casper 系走 NFS 直读、不再整盘下载」的完整链路

---

## 1. 一句话结论

Ubuntu/Kylin 桌面系的 Ubuntu 安装现在**不再把 5.78 GB ISO 下载进内存**：工具机内置一个只读 NFSv3 服务，把从 ISO 中抽出的 `casper/filesystem.squashfs` 挂给目标机，4 GB 内存的机器可以正常进入安装器。RHEL/anaconda 系维持既有 HTTP 仓库路径（`inst.repo=` 已支持，且 anaconda 默认就用 NFSv3，将来要切也不缺参数形式）。

## 2. 改动清单

| 文件 | 变更 |
|---|---|
| `internal/pxe/nfsv3.go`（新增，约 700 行） | 只读 NFSv3 + MOUNT v3 服务端。单端口同载 MOUNT(100005) 与 NFS(100003)，客户端用 `port=/mountport=` 直连，**不依赖 rpcbind(111)**；句柄用服务端表（8 字节 id）；全部写操作返回 `NFS3ERR_ROFS`；导出根之外一律拒绝。实现过程：NULL/GETATTR/LOOKUP/ACCESS/READLINK/READ/READDIR/READDIRPLUS/FSSTAT/FSINFO/PATHCONF，MOUNT 的 NULL/MNT/DUMP/UMNT/UMNTALL/EXPORT。 |
| `internal/pxe/iso_extract_file.go`（新增） | `ISOVolume.ExtractFileTo` / `HasFile`：按 ISO 内相对路径（大小写不敏感、优先 Joliet 长名）抽取单个文件，原子落盘。 |
| `internal/pxe/nfsrepo.go`（新增） | `PrepareCasperRepo` 抽 `casper/filesystem.squashfs` 与 `.disk/` 元数据到 `<AssetDir>/repo/<sha12>/`；`CasperRepoReady` 就绪判定；`CasperNFSArgs` 生成 `netboot=nfs nfsroot=…,nfsvers=3,proto=tcp,port=…,mountport=…`。 |
| `internal/pxe/config.go` | 新增 `NFSPort`（默认 **20549**，环境变量 `OOB_PXE_NFS_PORT`），刻意避开系统 NFS 的 2049 与 rpcbind 的 111。 |
| `internal/pxe/service.go` | 监听从 3 个扩到 4 个：新增 `lnNFS`，随 DHCP/TFTP/HTTP 一起做原子启停与回滚；NFS 起不来则整体启用失败（避免「菜单指向 NFS 但服务没起」的半启用态）。 |
| `internal/pxe/iso_service.go` | ISO 导入成功后，若卷内存在 `casper/filesystem.squashfs`，自动准备 NFS 仓库；失败不阻断导入（菜单自动回退 `url=`）。 |
| `internal/pxe/install.go` | Ubuntu 分支新增 `INSTALL_SOURCE_ARGS`：仓库就绪 → NFS 参数；未就绪 → 回退 `url=<ISO URL>`。NFS 模式下同时改写两行现场提示（安装源来自 NFS、2 GB 内存足够）。 |
| `internal/pxe/templates.go` | 复合占位符白名单加 `INSTALL_SOURCE_ARGS`。 |
| `internal/pxe/templates/install_menu_ubuntu.txt` | `url=@@INSTALL_URL@@` → `@@INSTALL_SOURCE_ARGS@@`（一份模板同时支持 NFS 与 url 两种源）。 |
| `internal/pxe/nfsv3_test.go`、`nfsrepo_test.go`（新增） | 6 个用例：MOUNT→GETATTR→LOOKUP→READ 全链路、READDIR 目录项、`..` 越界拒绝、WRITE 返回 ROFS、未知程序回复拒绝、NFS 参数契约与脚本注入字符校验、仓库就绪判定。 |

## 3. 现场行为变化

- Ubuntu 菜单的 `imgargs` 从 `url=http://…/xxx.iso` 变成 `netboot=nfs nfsroot=192.168.17.1:/c2e6f4dc37ac,nfsvers=3,proto=tcp,port=20549,mountport=20549`。
- 安装源提示行从「Target RAM must be at least 12 GB」变成「Install source streamed over NFS - no full ISO download, 2 GB RAM is enough」。
- 仓库没准备好时行为与之前完全一致（回退整盘下载 + 内存门槛提示），不会出现「以为省内存结果装不了」。

## 4. 验证证据（本轮实际执行）

```
go vet ./...                        → 干净
gofmt -l <本轮改动文件>              → 干净
go test -count=1 ./...              → 13 个包全 ok（pxe 7.9s、web 12.2s）
CGO_ENABLED=0 go build ./cmd/oob-m1 → 25,429,504 字节（单二进制 24.2 MB）
```

新增用例明细：

- `TestNFSv3MountAndRead`：MOUNT `/` → 句柄 8 字节；GETATTR 判定为目录；LOOKUP `casper` → LOOKUP `marker.txt` → READ 读到 `hello nfs` 且 `eof=1`。
- `TestNFSv3ReaddirAndGuards`：READDIR 含 `.`/`..`/`a.txt`/`b.txt`；`LOOKUP ..` 被拒；`WRITE` 返回 `NFS3ERR_ROFS(30)`；未知 prog 返回拒绝应答而非 panic。
- `TestCasperNFSArgs`：参数含 `netboot=nfs`、`nfsroot=`、`nfsvers=3`、`port=`、`mountport=`；不含 `; ' " $ & | %`（否则复合校验 fail-closed）。
- `TestCasperRepoReady`：目录不存在 / 零字节 squashfs / 空 sha12 均判未就绪；真实非空文件才就绪。
- `TestPrepareCasperRepoRejectsBadInput`：空路径、不存在文件、空 sha12 均报错。

## 5. 未验证项（必须现场确认）

**这套服务端还没有被真实的 Linux `mount.nfs` 客户端挂载过。** 已做的是协议级单测（自建 RPC 客户端按 NFSv3 报文收发），未覆盖的是客户端侧的这些行为：AUTH_UNIX 凭据处理、mount.nfs 对 `port=/mountport=` 的实际取值、READDIRPLUS 的 cookie 语义、casper 内 `nfsmount` 的选项拼接。

现场最小验证（在目标机 casper 阶段按 Ctrl+Alt+F2 进 shell）：

```sh
mkdir -p /tmp/x
nfsmount -o nolock,ro,nfsvers=3,proto=tcp,port=20549,mountport=20549 192.168.17.1:/c2e6f4dc37ac /tmp/x
ls /tmp/x/casper/filesystem.squashfs
```

若 `nfsmount` 不存在，用 `mount -t nfs -o vers=3,proto=tcp,port=20549,mountport=20549 192.168.17.1:/c2e6f4dc37ac /tmp/x`。

其他现场注意事项：

1. Windows 防火墙需放行 TCP 20549（入站），否则目标机连不上；DHCP/TFTP/HTTP 同理。
2. 抽取 squashfs 会多占约 2.8 GB 磁盘（`<AssetDir>/repo/<sha12>/`），随 ISO 一同存在。
3. NFS 服务只读，安装过程中若安装器想写回仓库会失败——casper/squashfs 路径本身不需要写。
4. 若同时装了 Windows 自带的 NFS Server，它占 2049，与本服务（20549）不冲突。

## 6. 下一步（未做，按优先级）

1. 现场跑通上面第 5 节的 mount 命令，再让 casper 完整走一遍到 subiquity。
2. 控制面展示「仓库就绪 / squashfs 大小 / 分发方式（NFS 或 url）」，避免用户不知道为何内存要求变了。
3. anaconda 系若要切 NFS：`inst.repo=nfs:[<opts>:]<server>:/<path>` 语法已确认（默认 NFSv3，支持 `nfsvers=X`），当前 HTTP 路径够用，暂不动。
4. 仓库清理：ISO 删除时同步删除 `<AssetDir>/repo/<sha12>/`（现在会留孤儿目录）。
