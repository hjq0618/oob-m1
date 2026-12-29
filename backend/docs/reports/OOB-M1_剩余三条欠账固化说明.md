# OOB-M1 NFS 装机 · 剩余三条欠账固化说明（第三轮）

本轮把 NFS 路线跑通后遗留的三条欠账全部落进产品代码，并补齐对应单测。至此"端到端跑通报告"里的七条欠账已消化四条，剩三条属未获授权或需另立口径的改动（见末节）。

---

## 一、三条改动与理由

| # | 问题 | 后果（未改时） | 改动 |
|---|---|---|---|
| 1 | `NFSPort` 未进 `Validate()` 端口去重集合 | 把 NFS 端口设成 111、67、69、8081 都能"保存成功"，随后服务启动才在绑定阶段失败，现场只能看到「NFS 起不来」 | `config.go` 把 `NFSPort` 纳入 `seen`，并把固定 portmap 端口 `111` 作为预置占用项 |
| 2 | `CasperRepo.Bytes` 报的是**最大 squashfs 层**大小 | 3.73 GB 的 server ISO 整树在摘要里被说成"约 776 MB"，按此估 AssetDir 空间会严重偏差（实测整树/层 ≈ 4.8 倍） | `nfsrepo.go` 新增 `dirTotalBytes`，`Bytes` 改为整树总字节 |
| 3 | 删整盘 ISO 时只清 `iso/<sha12>/` 下的清单条目与文件 | `AssetDir/repo/<sha12>` 整树副本无清单条目，删 ISO 后原地留下 3.7 GB 孤儿目录，且不会被任何清理路径回收 | `iso_service.go` 在 `iso-image` 分支追加 `removeRepoSnapshot` |

三条都是"只在现场才暴露"的静默缺陷：单测全绿、装机也能跑通，但配错或删错之后的表现是空间泄漏 / 启动失败，没有任何显式报错。

---

## 二、代码改动

### 1. `backend/internal/pxe/config.go` · `Validate()`

`NFSPort` 既被 `service.go` 用作 NFS/MOUNT 共用监听端口，又要与 TCP+UDP 111 的 portmap 错开；此前后者不在去重集合里，等于放行了必然失败的配置。

```go
// portmapFixedPort 是 rpcbind/portmap 的固定端口：服务端在 TCP+UDP 111 上
// 应答 GETPORT，而 NFS/MOUNT 共用 NFSPort，两者必须错开，否则监听直接失败。
const portmapFixedPort = 111
seen := map[int]bool{mainWebPort: true, portmapFixedPort: true}
for _, p := range []int{c.DHCPPort, c.TFTPPort, c.HTTPPort, c.NFSPort} {
	if p < 1 || p > 65535 || seen[p] {
		return NewErr(CodeConfig)
	}
	seen[p] = true
}
```

`Validate()` 仍是值接收者，未改签名，调用点无影响。

### 2. `backend/internal/pxe/nfsrepo.go` · `Bytes` 口径

```go
return CasperRepo{SHA12: sha12, Root: root, Squashfs: best, Bytes: dirTotalBytes(root)}, true

// dirTotalBytes 累加目录树下所有常规文件的字节数（不跟随符号链接）。
func dirTotalBytes(root string) int64 { ... }
```

`bestSize` 保留，只用于挑"最大层"作为 `Squashfs`，不再兼任 `Bytes`。`PrepareCasperRepo` 返回的 `Bytes = total`（导出时累加）本来就是整树，两条路径现在口径一致。

### 3. `backend/internal/pxe/iso_service.go` · `removeRepoSnapshot`

在 `DeleteISOResource` 的 `it.Kind == "iso-image"` 分支调用，位置紧随既有的 `pruneStaleISOImages`：

```go
func (s *Service) removeRepoSnapshot(dir, sha12 string) {
	if !isHex12(sha12) { return }                       // 非法 sha12 不拼路径
	root := filepath.Join(dir, "repo", sha12)
	if !isoPathWithinDir(dir, root) { return }          // 越界二次校验
	// 不存在或不是目录直接返回；RemoveAll 失败只计 DiagISOReject，不回滚已删的 ISO
}
```

成功删掉后顺带 `os.Remove(dir/repo)`，`repo/` 已空则一并清理，避免留空壳目录。只删该 sha12，其它 ISO 的仓库不受影响（单测已覆盖）。

---

## 三、新增单元测试（三条，一一对应）

| 测试 | 文件 | 断言要点 |
|---|---|---|
| `TestConfigValidateNFSPort` | `config_test.go` | `NFSPort ∈ {111, HTTPPort, DHCPPort, TFTPPort, 0, 70000}` 全部必须被拒；默认 2049 与合法单播基线必须通过 |
| `TestCasperRepoReadyBytesIsTreeTotal` | `nfsrepo_test.go` | 层 10 B + `pool/a.deb` 5 B → `Bytes == 15`（若为 10 即退化成层大小）；`Squashfs` 仍指向最大层 |
| `TestDeleteISOResourceRemovesRepoSnapshot` | `listener_ports_test.go` | 删 `iso/cccccccccccc/image.iso` 后 `repo/cccccccccccc` 与空的 `repo/` 都不存在；另建的 `repo/eeeeeeeeeeee` 不被误删 |

写第一条测试时踩了个坑：`DefaultConfig()` 本身是 fail-closed 的（`NextServer` 为空），直接拿它当"合法基线"会被 `Validate()` 拒（`T-85`），故基线按既有 `TestConfig_ValidateRejectsWildcardAndBadPorts` 的做法补 `Bind = "192.168.10.5"`。这是测试构造问题，不是产品缺陷。

---

## 四、验证结果

### 4.1 编译与测试（全部通过）

```
go build ./...                      通过
go vet ./internal/pxe/              通过
go test -count=1 ./...              13 包全 ok
  cmd/oob-m1 3.171s   asset 1.444s   audit 2.427s   config 0.123s
  cred 0.267s         ipmi 2.393s    pipeline 1.223s probe 3.721s
  profile 2.058s      pxe 14.760s    redfish 1.900s  store 1.068s  web 18.825s
```

`pxe` 包耗时与新增测试前（14.992s）基本持平，三条测试没有引入额外等待。

### 4.2 真实下发核对（新 exe，23:24 重启后）

重新构建 `oob-m1-nfs.exe`（25,522,688 B）后跑 `restart-mask.ps1`，再经 Web 下发一次 `install/once`：

- 服务正常启动，`startup self-check passed`，`Validate()` 未误拒默认 2049。
- 监听齐备：TCP+UDP `192.168.17.1:111`、TCP+UDP `192.168.17.1:2049`、HTTP `:8081`。
- 摘要文案由"约 776 MB"变为 **"安装源已就绪为 NFS 只读仓库（约 3561 MB）"**，与磁盘实际一致（931 文件 / 3,735,003,514 B）。
- 菜单未受影响，仍为：

```
imgargs vmlinuz ip=dhcp cloud-config-url=/dev/null netboot=nfs \
  nfsroot=192.168.17.1:/5a01a049ff03 \
  systemd.mask=NetworkManager.service \
  systemd.mask=NetworkManager-wait-online.service \
  systemd.mask=casper-md5check.service \
  autoinstall ds=nocloud-net;s=http://192.168.17.1:8081/answer/baefa6c68d90/
```

- 仓库根 `autoinstall.yaml` 785 B，时间戳 23:26:20 与本次下发同步（说明第一轮的 `writeRepoAutoinstall` 仍在生效，且 `Bytes` 改为整树后没有副作用）。

### 4.3 未在真机复跑装机

本轮只改了校验、展示口径与删除逻辑，**不改任何引导链与数据面代码**，故未重跑整轮 VMware 装机（上一轮端到端结论仍成立）。若要求在装配完成的 4 GB VM 上再验一次，可跑 `restart-mask.ps1` 后重启 VM，预期与上一轮一致。

---

## 五、已知降级与未验证项

1. `removeRepoSnapshot` 用的是 `os.RemoveAll`。**Windows 上若 NFS 服务端仍持有该目录下的读句柄，删除会失败**；此时只 `DiagISOReject` 计数 + 保留残留（下次重建覆盖），不阻断 ISO 删除本身。该并发场景未实测。
2. `Bytes` 改成整树后，`install.go` 的展示仍是 `Bytes/(1<<20)` 的 MB 数字，没有做 GB 分级；3.7 GB 会显示成"约 3561 MB"。属展示优化，未获授权，未动。
3. 反向操作仍不自动：手工删掉 `repo/<sha12>/autoinstall.yaml` 后，只有下一次 `install/once` 才补回，单纯重启目标机不触发。
4. 桌面（`desktop=ubuntu-desktop`）仍只能验答案与告警生成，无法在 host-only 无外网环境完成真实装机（server ISO 的 pool 不含桌面依赖树）。

---

## 六、剩余欠账（三条，均需另获授权）

| # | 事项 | 为什么没做 |
|---|---|---|
| 1 | 桌面模式下强制把 ISO 改选为 server ISO | 会改变用户可见的选择行为（手上有 desktop ISO 的人会突然选不上），属产品决策 |
| 2 | `docs/19–22` 的"GPL 不内嵌不分发"旧口径 | 与当前"认证 + GPL 随包"实现相冲突，但文档口径变更需确认对外表述 |
| 3 | `build.ps1`/`build.sh` 12 步门禁、`gofmt -l` 历史遗留文件、Secure Boot 签名、DHCP `yiaddr` 字节复核 | 与 NFS 路线无关的独立议题，未在本轮范围 |

---

## 七、回滚

- 代码回滚点：`E:\project.backup.20261121b`
- 运行产物：`E:\project\.tools\pxe-run\oob-m1-nfs.exe`（本轮重建）
- 日志：`stdout-nfs7.log` / `stderr-nfs7.log`
