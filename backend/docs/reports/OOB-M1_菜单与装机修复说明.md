# OOB-M1 菜单与装机链路修复说明

日期：2026-11-21　范围：`E:\project`（backend/internal/pxe 为主）

## 一句话结论

这轮只落地「装错 / 装不上」这一类**可独立、可回滚**的修复：菜单默认项、未知架构兜底、静态网络参数、安装源就绪提示、网关不再猜。认证、数据模型（MAC 字段）、每机并行装机**没有动**——它们要改 DB 迁移和全局中间件，需要你先拍板。

> 后续批次（控制台认证 + GPL 引导器随包分发）见同目录《OOB-M1_认证与分发改造说明.md》；本文件保持为前两批（菜单/装机 + MAC 准入）的记录。

## 改动清单

| 文件 | 改动 | 为什么 |
|---|---|---|
| `pxe/templates/install_menu.txt`<br>`install_menu_ubuntu.txt`<br>`install_menu_windows.txt` | 重写（+77 −29 行） | 默认项从「安装」改为「本地硬盘启动」，标题显示 MAC 与目标 IP，安装前 5 秒中止窗口，失败可回菜单重试，结束用 `exit` |
| `pxe/dhcp.go` | +8 −1 | 未知 Option 93 架构不再兜底 BIOS 引导器，改为静默不应答 |
| `pxe/templates.go` | +43 −8 | 静态 `ip=` 改为 dracut 冒号分段格式；`--netmask` 进 kickstart；新增 `INSTALL_SOURCE_NOTE` 复合占位符；`netmask` 纳入白名单 |
| `pxe/install.go` | +50 −9 | 网关不再回退成 TargetIP（off 必填、DHCP 可空并告警）；掩码校验并透传；菜单按介质就绪状态打印提示 |
| `web/handler_pxe.go` | +1 | 把表单已有的 `netmask` 传给 `InstallInput` |
| `pxe/safety_fixes_test.go` | 新增 158 行 | 6 个回归用例，锁死上述行为 |
| 3 个既有测试 | +18 −6 | 同步断言（静态行新增 `--netmask`、菜单标题、Windows 模板夹具） |

## 逐项说明

**1. 默认项不再是一键装盘。** 旧菜单 `choose --default linux_install --timeout 30`：网段里任何机器 PXE 启动，30 秒后没人动键盘就自动格式化装盘。现在默认项是 `item local` + `sanboot --drive 0x80 || exit`，安装项必须人工选。即使 `--timeout` 的单位在固件间有差异（1/100 秒或秒），两种解释下最坏结果都只是「菜单一闪而过 + 启动本地硬盘」，不会误装。

**2. 多机同开能分辨。** 菜单标题加入 `${net0/mac}` 与目标 IP（iPXE 运行时变量，不经服务端替换）。

**3. 误触有中止窗口。** 进入安装分支先 `echo` 安装源就绪状态 → `sleep 5`，期间可 Ctrl-B 进 shell 或直接断电。

**4. 失败不再只丢进 shell。** `:failed` 给提示并 `prompt` 回菜单重试；`:done` 改用 `exit`，避免 UEFI 固件反复网络启动。

**5. 未知架构不再下发错引导器。** 旧行为 default → `undionly.kpxe`，在 UEFI/ARM 机器上是非法映像，直接黑屏回 BIOS。现在返回空并静默不应答，让固件自己回落到下一个启动项。

**6. 静态模式真的能装上了。** 旧 `imgargs` 写 `ip=<ip> gw=<gw>`，`gw=` 不是内核参数，dracut 缺默认路由会掉 emergency shell；kickstart 的 `network --bootproto=static` 又没有 `--netmask`（按 /24 猜，/22、/16 现场必错）。现在内核参数是 `ip=<ip>::<gw>:<mask>`，kickstart 带 `--netmask=`，掩码由表单传入并校验。

**7. 网关不再猜。** 旧代码在网关为空时回退成 `TargetIP`，等于把目标机自己当网关写进应答文件。现在 off 模式缺网关直接返回 T-85；proxy/standalone 允许留空并给出可读告警（网关由 DHCP 下发）。

**8. Ubuntu 不再写死 `ip=dhcp`。** 旧模板让 off（无 DHCP）模式下的 Ubuntu 装机必然失败。现改为与 RHEL 同一套 `IMGARGS_NET` 复合注入。

## 验证

改前基线（确认原本是绿的，避免把既有失败算到自己头上）：

```
go test ./internal/pxe/... ./internal/web/...   → ok 10.8s / ok 13.8s
```

改后（`go1.22.5`，`CGO_ENABLED=0`，含第二批）：

```
go test  -count=1 ./...                 → 13 个包全部 ok（pxe 16.0s，web 17.9s）
go vet   ./...                          → 退出码 0，无告警
gofmt -l 改动文件                        → 无输出
go build -trimpath ./cmd/oob-m1         → 成功，产物 24.1 MB
```

新增用例覆盖：未知架构返回空且 `BuildProxyReply` 返回 `errDHCPIgnored`（同时校验已知架构仍正常应答）、三份模板都含 `item local` / `choose --default local` / `${net0/mac}` / `sleep 5` 且不含 `--default linux_install`、off 缺网关拒绝而 proxy 缺网关允许、/22 掩码原样进入内核参数与 kickstart、非法掩码拒绝；以及 MAC 规范化（冒号/短横/12 位紧凑/组播/全零/EUI-64）、填 MAC 生成 `boot/<mac12>.ipxe` 且与全局 chain 内容一致、不填 MAC 零回归、登记后非登记 MAC 拿不到引导文件而登记机拿到 `/boot/<mac12>.ipxe`、清空登记后恢复放开、standalone 保留地址只给登记 MAC。

## 未验证 / 存疑

- **没有跑 `-race`**：本机 Windows 无 gcc，`scripts/build.*` 的竞态检测依旧没真实执行过（这是项目原有缺口，本轮未改变）。
- **没有真机/VM 实跑 PXE**：本机无目标机，菜单与引导链只做了单测与结构断言。`sanboot --drive 0x80` 在纯 UEFI 固件上可能不支持，已用 `|| exit` 兜底回固件。
- **iPXE `choose --timeout` 单位未核实**：不同版本存在 1/100 秒与秒两种说法。默认项改成 local 后两种解释都安全，但「无人值守自动开装」这个便利性也随之取消——现在必须人工按键。
- Windows 装机仍不承诺一遍装成（WinPE 网卡驱动、install.wim 交付是固有问题，本轮未触及）。

## 第二批：MAC 准入 + 每台机独立引导链（已落地）

上一节列的第 1 项已完成。**没有加 DB 迁移**：准入表只存进程内存，产物（`boot/<mac>.ipxe`、`menu/<stem>.ipxe.cfg`）本来就落盘进 manifest。这样既关掉了口子，又不为一个准入判断去改表结构。

| 文件 | 改动 | 作用 |
|---|---|---|
| `pxe/boottarget.go` | 新增 231 行 | 目标登记表（MAC→菜单）、MAC 规范化、`bootfileFor` 统一发放逻辑 |
| `pxe/service.go` | +6 | Service 增加 `targets` 表与独立读写锁 |
| `pxe/install.go` | +107 −27 | 接收 `MAC` 与 `Netmask`、生成 `boot/<mac12>.ipxe`、产物写入成功后登记准入 |
| `pxe/dhcp.go` | +29 −4 | proxy 应答前做 MAC 准入，登记机下发自己的 chain |
| `pxe/dhcp_standalone.go` | +25 −12 | 保留地址锁到登记 MAC；引导文件走同一发放逻辑 |
| `web/handler_pxe.go` | +13 −6 | 传 `target_mac` / `netmask`，并纳入二次确认透传清单 |
| `pxe_console.html`（两份） | +4 | 一键装机表单新增「目标机 MAC（准入，必填）」 |
| `safety_fixes_test.go` | 新增 308 行 | 共 11 个用例，含准入与专用 chain |

**行为变化**

1. 一键装机必须填目标 MAC，才生成该机专用 `boot/<mac12>.ipxe`；两机先后备料不再互相覆写菜单（旧行为是全局唯一 `boot/boot.ipxe`）。
2. **一旦登记过目标，DHCP 只应答这台 MAC**，其它机器的 DISCOVER/REQUEST 静默丢弃；登记机二阶段拿到 `/boot/<mac12>.ipxe` 而不是全局 chain。
3. standalone 模式的唯一保留地址同样锁到该 MAC —— 旧行为是「网段内第一个提问的 MAC 拿走地址」。
4. 未填 MAC 的老链路逐字不变（不登记、不下发专用 chain、不做准入），既有脚本与测试零回归。

**为什么准入开关是「登记表非空才启用」**：如果无条件严格，老现场升级后只要没用一键装机登记过，整段 PXE 会直接不应答，现场会判成「升级把功能弄坏了」。现在只有进入装机流程（登记了目标）才锁定，退出即恢复；而菜单默认项已是本地硬盘启动，两层防护互补。

**已知取舍**：登记表不持久化，进程重启后回到「未登记」状态（准入放开、菜单仍默认本地启动）。要跨重启保持，需要 004 迁移 + store 层；这是有意留白，避免本轮把 DB 拖进来。

---

## 未做（需要你确认后再动）

1. ~~MAC 准入 + 每台机独立菜单~~ —— 已完成（见上节）。
2. **准入登记持久化**（DB 迁移 004）：只影响「重启后是否仍锁定」，不影响本轮安全目标。
3. **认证 / 每请求 CSRF / 审计落库**：涉及全局中间件与表结构，属于另一批。
4. **GPL 二进制随包分发**：改构建脚本与 dist 打包，涉及许可证合规判断，建议你确认后再做。

## 回滚

改前源码备份：`E:\project.backup.20261121`（21 MB，已排除 `dist`、`pxe-assets`、`.git`）。

回滚方式：把上表中对应文件从备份目录复制回去即可；新增的 `boottarget.go`、`safety_fixes_test.go` 直接删除。无需数据库回滚（本轮无 DB 改动）。

编译工具链留在 `E:\project\.tools\go`（Go 1.22.5，215 MB），只为方便你复验；不需要可直接删除整个 `.tools` 目录，不影响程序运行。
