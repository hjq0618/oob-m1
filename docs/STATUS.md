# STATUS —— 当前进度快照（给下一个会话的“记忆”）

> 每次阶段收口时更新本文件；它比聊天记忆可靠。最近更新：2026-12-02

## 一句话现状

分区 × 固件四状态矩阵共 44 格，当前 **V=34 / U=3 / N=7 / X=0**（2026-12-03 凌晨）。kickstart el7+ 八格、preseed 八格、el6 BIOS 四格、autoinstall 八格、AutoYaST 六格已整机 V；剩 Windows 三格 U 与 7 格 N（el6 UEFI 4 / SUSE auto_lvm 2 / Windows custom BIOS 1）。能力状态已由仓库台账单一来源驱动，
运行期“台账 V 却仍按 U 告警”的两套账缺陷已消除。

## 已完成的机制（不要再重复实现）

- `docs/capability-ledger.csv` 是唯一事实源（含 `介质标识` 列，PS 三格 `30ca12a15cae`，其余 `unrecorded`）。
- `backend/cmd/gencap` 生成 `internal/pxe/capabilities_ledger.json`（go:embed）；`mustBuildCapabilities()` 用台账覆盖状态，冲突 panic。
- `generationForMedia` + `LookupCapabilityForMedia`：介质换代（Debian 看 `repo_suite`，其余看 `os_version`）自动降 U，告警“证据失效”。
- `capabilities_sync_test.go` 卡同步；`build.ps1` 先跑测试再编译；`docs/AGENTS.md` 写死规则。
- 聊天目录的 `分区固件能力台账.csv` 改为单向导出：`docs/export-ledger.ps1`（禁止手改该副本）。
- P8-MED-NETBOOT（引导件 ↔ 安装树配对提示）已完成：`Service.DebianBootPairing` 只读查配对；
  介质行显示徽标（匹配 / 不配对 / 未换 netboot / 读不到树版本）；配对失败时 T-129 审计码不变，
  但 Toast 直接讲出两边版本（`PXEError.Boot` + `AsBootPair`）。历史条目 Version="1" 时只读地从 initrd 反推。

## 当前 V 的 34 格（截至 2026-12-03）

KS7-AP-B、KS7-AP-U、KS7-AL-B、KS7-AL-U、KS7-CP-B、KS7-CP-U、KS7-AD-B、KS7-AD-U、KS6-AP-B、KS6-AL-B、KS6-CP-B、KS6-AD-B、PS-AP-B、PS-AL-B、PS-CP-B、PS-AL-U、PS-CP-U、PS-AP-U、PS-AD-U、PS-AD-B、AI-AP-B、AI-AP-U（均整机通过，证据见实施日志）。**preseed 八格 + el6 BIOS 四格 + el7+（Kylin V10）八格 + AI-AP（Ubuntu autoinstall 自动分区）两格已 V。**

1. **el7+ 列（KS7-*）已收口**：八格全部整机 V（BIOS 四格 k4-e2、UEFI 四格 k4-e4），T-138 已用“无 ESP 片段”反证生效。
2. **AI 族已解阻塞（2026-12-02）**：两处 autoinstall 序列化缺陷修复后，AI-AP-B / AI-AP-U 整机通过（详见下方「AI 族修复」）。
3. 下一批：WIN-AUTO-B/U、WIN-CUSTOM-U（三格，受 Windows 介质与 WinPE 前置约束）→ 再决定 N 格（el6 UEFI 四格、AY-AL 两格、WIN-CUSTOM-B）是否进 P4。
3. N 的 7 格（el6 UEFI 4 + SUSE auto_lvm 2 + Windows custom BIOS 1）属开发池，不在 P4 范围内。

### advanced 语义边界（已定清，2026-12-02）

- advanced 不生成几何：`buildPreseedPlan/buildKickstartPlan` 等在该模式直接返回并只加告警「几何由用户片段决定」；`ValidatePartitionPlan` 对 advanced 跳过固件结构校验（空分区计划合法）。
- 片段逐行去空行/去注释后**原样**写入产物（Debian preseed 位于 `grub-installer/bootdev` 之后、`partman/confirm` 之前），因此片段必须自带 `partman-auto/method|disk|choose_recipe` 与 `expert_recipe`（或等价指令）。
- `firmware=auto` + advanced 直接 T-133，必须显式 bios/uefi（片段无法推断固件）。
- 内置 `AdvancedTemplatePreseedPartman` 全是注释行 → 选中它但不清空手机片段会渲染成「无分区配置」，安装器会退回交互分区；整机验收必须给真片段。
- 各 advanced 预填模板首行都加了「UEFI 需 ESP」的注释提示（注释不算数，仍需用户真的写出 ESP 行）。
- **已落地（2026-12-02）**：新增 T-138「UEFI + advanced 片段无 ESP」存在性弱校验（`validateAdvancedESP` → `advancedFragmentHasESP`，注释行不计）。片段带 `/boot/efi`、`--fstype=efi`、`efi`/`esp` 整词或 SUSE XML `<mount>/boot/efi</mount>` 即放行；BIOS 片段不校验。只拦「完全没有 ESP」，不判尺寸/位置/顺序。单测 `TestValidatePartition_AdvancedUEFIRequiresESP` 覆盖 KS/preseed/AutoYaST × 有/无/仅注释 × BIOS 零回归。

## AI 族修复（2026-12-02，已落地）

整机暴露两处 autoinstall 序列化缺陷，均改在 `internal/pxe/profile_plan_render.go`：

1. **BIOS ptable 语义串台**：`autoinstallPlanStorageLines()` 原样下发 kickstart 的 `mbr`，curtin 对齐表只认 `msdos`/`gpt` → `KeyError: 'mbr'`。现统一走 `curtinPtable()` 翻译（mbr→msdos），计划里的 `mbr` 仍只用于 `flag: boot` 判断。
2. **UEFI ESP 缺 grub_device**：subiquity `needs_bootloader_partition()` 要求“带 `grub_device: true` + 已格式化 + 挂 `/boot/efi`”，原来只打 `flag: boot` → `did not create needed bootloader partition`。现 UEFI 下 ESP 追加 `grub_device: true`。
3. **T-139 下发前自检**（`validateAutoinstallStorage`）：ptable 非 msdos/gpt、或 UEFI 缺 ESP grub_device/挂载点，渲染后直接 `CodePartitionCurtinStorage` 拒绝，备料即失败而不是装到一半才炸；advanced 片段自带 `ptable: mbr` 同样拒绝。
4. 单测：`profile_answer_test.go` 断言 BIOS 产物含 `ptable: msdos` 且绝不含 `ptable: mbr`；UEFI 产物 ESP 段含 `flag: boot`+`grub_device: true`+`path: /boot/efi`；并直接对改坏的产物验证 T-139 两分支。

**遗留（已修，2026-12-02 二次整机确认）**：swap 分区原来只有 `format`、没有 `path: swap` 的 mount，curtin 不写 fstab swap 行，装好的系统改用 `/swap.img`。现在 `autoinstallPlanStorageLines()` 给 RoleSwap（及 swap LV）输出 `path: swap` 的 mount；k4-e2 两轮整机读盘 fstab 均含 `# swap was on /dev/sda2 during curtin installation` + `… swap swap sw 0 0`，swap 分区 SWAPSPACE2 签名在位。注意：swap 不自动挂载**不是**系统默认规范，而是 curtin 必须显式声明 `path: swap` 才落 fstab。

## 装完自启收尾：BMC 复位（2026-12-02，已落地并整机验证）

**根因**：netboot=nfs 装机结束、系统 reboot 时 live 环境的 `cdrom.mount` 卸不掉（`Failed unmounting cdrom.mount - /cdrom.`），机器停在全黑、永不重启。此前试过在 `late-commands` 里 `umount -l/-f /cdrom`，两版表现完全一致——因为 **late-commands 在目标系统 `/target` 的 chroot 里执行，根本没有 live 环境的 `/cdrom`**，这条路径原理上修不了，已从产物里删除（`profile_answer.go`），回执命令仍由 `installdone_hook` 按需补 `late-commands` 节。

**改法**（产品代码）：
- `internal/pxe/bootlink.go`：`ipmiBootPort`/`redfishBootPort` 增加 `Power(id, action)`；`BootPort` 接口与 `BootDispatcher` 增加 `PowerCycleOnce(assetID, protocol)`（IPMI `cycle` / Redfish `cycle`；未知协议、nil 端口、BMC 报错一律归 T-82）。
- `internal/pxe/installdone.go`：新增 `installFinishDelay=45s`、`(*Service).PowerCycle(mac)`、`schedulePowerCycle(mac)`；`installDoneHandler` 的 default 分支在 `CompleteInstall` 之后**无论 Hdd 覆盖成功与否**都排一次复位，响应文案改为 `install done; next boot set to hdd; power cycle scheduled` / `install done; bmc power cycle scheduled (<protocol>)`。
- 语义：回执在 late-commands 阶段就发，安装器还要收尾，所以延迟 45s 再复位；装成功时这次复位打在重启过程中的无害位置，卡死时它就是唯一出路。

**整机验证（k4-e2 / AI-AP-B / Redfish）**：宿主机侧新增 Redfish 仿真 `D:\test\bmc-sim\hostbmc\sim.py`（自签 CA 由 `gen_cert.py` 生成，`OOB_REDFISH_CA_FILE` 改为 `certs\ca-both.crt`），把 `ComputerSystem.Reset` 真的翻译成 `vmrun stop hard` + `start`，并把 `BootSourceOverride` 落到 vmx 的 `bios.bootOrder`。一次完整跑通的时序：`17:46:27 boot_override Hdd/Once` → `17:47:12 reset_request ForceRestart`（45s）→ `17:47:17 vmrun stop hard rc=0` → `boot_order_applied hdd,ethernet0` → 重新上电 → `r3-01.png` 停在 `Ubuntu 24.04.5 LTS k4-e2 tty1 / k4-e2 login:`，全程无人工干预。读盘 fstab 同时确认 swap 已进表。

**注意（复跑必看）**：VM 没有 BMC NVRAM，`BootSourceOverride` 必须由仿真改 `bios.bootOrder` 才生效；只做 reset 不改引导顺序，机器会重新 PXE 进安装菜单（第一次实测就撞到，已停 VM 未致重装）。

## 环境要点（复跑时照做）

- 服务：`D:\test\bmc-sim\restart_oob.ps1` → `cfg5.ps1` → `login.ps1`；每次重启必重跑 cfg5 且重新登录。
- VM `k4-e2`：`E:\test-vm\k4-e2\k4-e2.vmx`（BIOS、4GB、32GB），VNC `127.0.0.1::5912`。
- VM `k4-e4`：`E:\test-vm\k4-e4\k4-e4.vmx`（EFI、4GB、32GB lsalogic），VNC `127.0.0.1::5914`，MAC `00:0C:29:AA:BB:14`。
- 备料：`D:\test\bmc-sim\p4_reverify_prep.ps1 -PlanId <n>`（k4-e2）；`D:\test\bmc-sim\p4_e4_prep.ps1 -PlanId <n>`（k4-e4）。
- 模板 29=custom_plain BIOS，30=其 batch；31=auto_lvm UEFI（k4-e4），32=其 batch；33=custom_plain UEFI（k4-e4），34=其 batch；35=auto_plain UEFI（k4-e4），36=其 batch；37=advanced UEFI（k4-e4），38=其 batch；39=advanced BIOS（k4-e2），40=其 batch。
- 读盘取证脚本：`D:\test\stage3\{find_fstab2.py,scan_df.py}`（k4-e4）、`{find_fstab_e2.py,scan_df_e2.py}`（k4-e2）；关机后直接扫 vmdk 找 fstab 与安装期 df。
- 收尾铁律：停 `oob-m1-fixed`，确认 67/69/8080/8081/2049 无监听。

## 未决

- `介质标识` 对 KS 历史行只能 `unrecorded`（无真实哈希）。
- Ubuntu d-i 8 格未进台账口径，当前默认 U。
- Windows/Ubuntu 列卡在介质产品化（MED-WINPE-WIM、MED-UBUNTU-TREE）。




## 收尾复位按族收窄（2026-12-02，已落地并整机复验）

上一版对所有带 BMC 的目标都强制复位，会把本来能自己重启的族多断一次电（可能截断首启 resize2fs/fsck）。现改为按「本次实际渲染的应答族」决定：

- `installdone.go`：`installTarget` 增加 `powerCycle` 字段；新增 `SetInstallPowerCycle(mac, on)`、`NeedsInstallPowerCycle(mac)`；`RegisterInstallTarget` 重登记时保留既有策略（准入 upsert 不会把标记清掉）。
- `install.go`：备料落盘成功后 `s.SetInstallPowerCycle(macHex, ubuntuAutoinstall)` —— 只有 Ubuntu autoinstall（netboot=nfs，已证会卡 `Failed unmounting cdrom.mount`）排复位；kickstart / preseed / autoyast / Windows 只做 Hdd 覆盖。
- `installDoneHandler`：只在标记为 true 时 `schedulePowerCycle`；响应文案随之二分（`…; power cycle scheduled` / `…`）。
- 单测：新增「未标记族不得动电源」「标记族必须 cycle 到指定资产」「重登记保留策略」三组断言。

**整机复验（k4-e2 / AI-AP-B）**：收窄后复跑，`18:14:53 boot_override Hdd/Once → 18:15:38 ForceRestart → vmrun stop rc=0 → boot_order_applied hdd,ethernet0 → tty1 login`（`r4-01.png`），与收窄前一致，证明 autoinstall 路径未回归。非 autoinstall 族的「不复位」目前只有单测覆盖，未单独跑整机。

## 非 autoinstall 族不复位：整机反证（2026-12-02 晚）

用 Debian 12 preseed auto_plain BIOS（计划 26，PS-AP-B 族）在 k4-e2 上做负向对照，BMC 走 Redfish 资产 3（宿主机仿真）。

- 备料回执只登记 `SetBootTarget(Hdd/Once)`，`NeedsInstallPowerCycle=false`。
- 回执日志：`18:36:35 install done action=install_done protocol=Redfish asset_id=3 result=hdd_set power_cycle=false`。
- 宿主机仿真事件日志全程只有一条 `boot_override target=Hdd enabled=Once`，**没有 `reset_request`**。
- 安装器自行重启后从磁盘引导，`18:40:35` 停在 `Debian GNU/Linux 12 k4-e2 tty1 login:`（`d3-01.png`），无需人工干预。
- 磁盘 fstab 正常（`/ was on /dev/sda3`、`/boot on /dev/sda1`），说明本轮安装完整。

结论：复位策略确实只对 Ubuntu autoinstall 生效，其余族只做 Hdd 一次性覆盖，且这些族的安装器本来就会自己重启，不需要也不应额外断电。

**踩坑（测试环境侧，非产品）**：vmx 的 `bios.bootOrder` 若基线是「网卡优先」，仿真复位后会把顺序还原成网卡优先，导致装完又回 PXE 反复重装（本轮第一遍就这样空转了 4 轮）。基线设成 `hdd,ethernet0` 即可：空盘时自然落到网络安装，装完自然从盘启动。

## AI-AP-U（UEFI）收尾复位整机复跑（2026-12-02 晚）

此前 UEFI 侧只靠同链路推断，本轮补跑完整单轮：k4-e4（EFI / 4GB / 32GB 空盘，Ubuntu 24.04.5，计划 64），BMC 走 Redfish 资产 3（宿主机仿真）。

时序：

```
18:45:13  iPXE 拉起 netboot（空盘，EFI 落回网络）
18:48:49  install done  result=hdd_set  power_cycle=true
18:49:34  reset_request ForceRestart（回执后 45s）
18:49:36  vmrun stop hard rc=0
18:50:39  cloud-init 生成 SSH host key（Ubuntu 24.04.5 LTS k4-e4）
→ 随后出现 k4-e4 login:
```

读盘 fstab 确认 swap 已落表：`# swap was on /dev/sda3 during curtin installation` + `/dev/disk/by-uuid/b0d5e742-… swap swap sw 0 0`，`/` 在 sda4、`/boot` 在 sda2、`/boot/efi` 在 sda1（vfat）。即 UEFI 与 BIOS 两侧的 swap 修复与复位语义均已整机闭环。

## AI-AL 两格：volgroup 挂 format id 缺陷修复 + 整机通过（2026-12-02 晚）

**缺陷**：autoinstall 的 LVM 段把 `lvm_volgroup.devices` 写成 `[fmt-pv]`（format 的 id），subiquity 取回的是 `Filesystem` 对象，读 `.size` 直接抛 `'Filesystem' object has no attribute 'size'`，安装停在 unable to continue。

**修法**（两处渲染器，同一根因）：
- `profile_plan_render.go` 的 RolePV：删掉 `type: format / id: fmt-pv / fstype: lvm`，`devices: [part-pv]`（分区 id，PV 由 curtin 自己 pvcreate）。
- `form_storage.go` 的 LVM 分支同样改法。
- 单测：`TestAutoinstall_CustomPlainLVM` 断言 `devices: [part-pv]` 且不得出现 `fstype: lvm`；`profile_answer_test.go` LVM 用例补 `devices: [part-pv]` 与反向断言。

**整机证据**
- AI-AL-B（k4-e2 / BIOS）：`20:04:55 install done power_cycle=true → 20:05:40 ForceRestart → 从盘进 k4-e2 login`（al-03.png）；fstab `swap on /dev/vg0/swap`、`/ on /dev/vg0/root`、`/boot on /dev/sda1`。
- AI-AL-U（k4-e4 / EFI）：`20:17:23 install done → 20:18:08 ForceRestart → k4-e4 login`（alu-02.png）；fstab `swap on /dev/vg0/swap`、`/ on /dev/vg0/root`、`/boot on /dev/sda2`、`/boot/efi on /dev/sda1`。

两格状态已由 U 升 V。

## AI-CP 两格：custom_plain 首轮失败的真正原因是「分区总和超过盘容量」（2026-12-02 夜）

**过程纠正**：先前判断"改 root 20→14GB 后仍在同点失败"不成立——台账里 e2 的准入 plan_id 一直是 70（root 20GB），第二版模板 71/72 建好后从未真正下发，20:35 那一轮仍用的 root 20GB。核对服务端产物（`dist/pxe-assets/answer/000c29aabb12/user-data`）确认分区为 2048+4096+8192+20480=34816MiB > 32GB 盘 32768MiB。

**整机证据（按 71/72 重新下发后一次通过）**
- AI-CP-B（k4-e2 / BIOS，计划 72：boot 2 / swap 4 / home 8 / root 14 GB）：`20:58:16 取应答 → 21:05:13 install done power_cycle=true → 21:05:58 ForceRestart → 21:06:03 boot_order_applied hdd,ethernet0 → 进 k4-e2 login`（cpb-21.png）；读盘 fstab `/boot=sda1、swap=sda2、/home=sda3、/=sda4`（均 ext4）。
- AI-CP-U（k4-e4 / EFI，计划 74：esp 512M / boot 2 / swap 4 / home 8 / root 14 GB）：`21:14:32 取应答 → 21:17:52 install done power_cycle=true → 21:18:37 ForceRestart → 21:18:48 起 → k4-e4 login`（cpu-02.png）；fstab `/boot/efi=sda1 vfat、/boot=sda2、swap=sda3、/home=sda4、/=sda5`。

两格状态已由 U 升 V；台账 V=26 / U=11 / N=7 / X=0，`gencap` + `build.ps1` 全部通过。

**遗留（产品侧待决）**：`prep` 只对"未声明盘容量、按 grow 生成"给告警，对"各分区尺寸之和 > 实际盘容量"不做前置拦截也不告警，超容量配置可被直接下发，安装要到 curtin `block-meta simple` 才失败且控制台不给出可读原因。是否加前置校验（按分区几何求和 + 盘容量比对，失败即拒）需产品决策。

## 容量前置校验：补齐 LV 合计 + 未声明容量给实际占用（2026-12-02 夜）

**缺陷（两处口径漏洞）**
1. `ValidatePartitionPlan` 的容量判断只累加物理分区的固定尺寸，**LVM 的 LV 完全没算**：custom_plain+LVM 下 root=40GB 装在 32GB 盘上会被放行（PV 是 grow，固定量全在各 LV 里）。
2. 未声明 `disk_size_gb` 时只给“按 grow 策略生成”的泛化告警，不告诉用户几何实际占了多少，超容量只能等安装器在 `block-meta simple` 失败。

**改法**（`internal/pxe/partition_plan.go`）
- 新增 `declaredSizeMB(plan)`：固定尺寸物理分区 + 固定尺寸 LV 求和，grow(0) 不计。
- `ValidatePartitionPlan` 的容量判断改用该求和，超容量返回既有 `T-134`（CodePartitionCapacity）；`grow` 计数逻辑不变。
- 未声明容量分支：有固定尺寸时告警带出合计 MiB 与 GB（“实际盘容量不得小于该值；未声明时无法在下发前拦截”），否则保留原文案。
- 单测 `TestCapacityCoversLVAndUndeclaredTotal`：LVM 54GB/32GB → T-134；28GB/32GB 放行；直分区 34GB/32GB（整机首轮失败的形状）→ T-134；未声明容量放行且告警含 `34816MiB`。

**验证**
- `build.ps1` 三步全过（gencap 21,499 字节 / 全量测试 / 编译）。
- 服务端运行期：建模板 answer 75 / plan 76（custom_plain bios，root20+swap4+home8+disk_size_gb=32）→ `PREPARE` 直接 `{"ok":false,"failures":[{"mac":"000c29aabb12","code":"T-134"}]}`，未生成产物；换 answer 77 / plan 78（root14 同声明）→ `{"ok":true,"prepared":1}`。即“超容量在下发前被拒、合规几何照常放行”两个方向都有运行期证据。

## 容量声明进网页表单（用户选「按 1 来」，2026-12-02 夜）

- 决策：不动必填、不从资产带默认，在「自定义分区」区加显式「磁盘容量（GB）」输入框，留空=未声明。
- 后端：`profilePayload.DiskSizeGB` 改 `flexInt`（`"32"`/`32` 都收，空/null→0，非法→T-79），网页提交形态不再被拒。
- 模板/前端：`_pxe_os_fields.html` 新字段 + hint；`app.js` 加 0~4096 整数校验，序列化时空串跳过、有值 `Number()`；契约字段集 `v4ExpectedProfileFields` 同步补键。
- 文案补洞：`web/texts.go` 原无 T-130~T-139，容量拒绝在页面只显示兜底「请求处理失败，请稍后重试」；本次补 `T-134` 专条说明（超容量/低于最小要求 + 核对容量与分区）。
- 运行期（网页口径，字符串 "32"）：plan 80（root20）→ T-134 且 failures 文案已是新说明；plan 82（root14）→ `prepared=1`。
- 浏览器冒烟（Chromium）：字段在「应答模板」面板可见且带 placeholder/hint；`33.5` 被原生校验拦下并提示范围；`32` 通过，POST body 为 `"disk_size_gb":32`（数字）。
- 现状：字段仍可选，未声明时只能告警不能拦（是否改必填仍未决）。

## autoinstall advanced 渲染缺陷修复 + AI-AD 两格整机转 V（2026-12-02 深夜）

**缺陷**：`renderAutoinstallAnswer` 的 advanced 分支逐行 `strings.TrimSpace` 再统一补 4 空格，YAML 片段原有层级被抹平——`config` 列表项里的 `id`/`match`/`size` 全被顶到 `storage` 同级，subiquity 必判存储配置不合法（整机现场报 `autoinstall config did not create needed bootloader partition`）。

**修法**：新增 `dedentYAMLBlock(raw)`——按非空、非注释行求公共最小缩进统一去掉，再补 4 空格；空行与整行注释不输出。KS / preseed 单行指令与 AutoYaST 整段拼接路径不变。单测 `TestRenderProfileAnswer_AutoinstallAdvancedKeepsYAMLNesting` 正反断言层级。

**整机**（片段均自带 `grub_device`、BIOS 用 `ptable: msdos`）
- AI-AD-B（plan 90 / k4-e2）：`23:10:27 install done power_cycle=true → 23:11:12 ForceRestart → 23:11:17 boot_order hdd,ethernet0 → login`；fstab `/ on sda1 ext4`，swap 回退 swap.img。
- AI-AD-U（plan 92 / k4-e4）：`23:19:02 install done power_cycle=true → 23:19:47 ForceRestart → 23:20:53 cloud-init final → login`；fstab `/ on sda2 ext4`、`/boot/efi on sda1 vfat`（GPT）。
- 台账 V=28 / U=9 / N=7 / X=0；`build.ps1` 全过，导出副本已刷新。

**顺带确认的设计行为**：`ptable: mbr` 被 T-139 拦下（curtin 只认 msdos/gpt），属 fail-closed 预期，不是缺陷。

## AutoYaST 六格整机验证（2026-12-02 夜 → 12-03 凌晨）

AY-AP-B / AY-AP-U / AY-CP-B / AY-CP-U / AY-AD-B / AY-AD-U 全部整机通过并升 V；台账 **V=34 / U=3 / N=7 / X=0**，`build.ps1` 三步全过。

- 时序口径：AutoYaST `final_reboot=true` 由安装器自重启，产品只设一次 HDD 引导 → `install done` 记 `power_cycle=false`；六格均进到 `k4-e2 / k4-e4 login`。
- 几何口径：AP 为 /boot 4G + swap 2G + / max（UEFI 另加 ESP 512M）；CP/AD 用 2/2/14 GiB，磁盘逐 GiB 对上；BIOS 下 YaST 会在 GPT 盘自动补 4MiB `bios_boot`。
- 已知约束（非缺陷）：advanced 片段里写 kickstart 的 `<bootable>` 会让 YaST 判整份 profile 不可用，需只写 mount/filesystem/size；这条要补进 advanced 模板示例与前端提示。
- 环境性重试：AY-CP-U 首轮 initrd 拉取超时、AY-AD-U 首轮 PXE 无 bootfile，reset 后均正常。

剩余 U：WIN-AUTO-B/U、WIN-CUSTOM-U；N：KS6 四格、AY-AL-B/U、WIN-CUSTOM-B。

## Windows 列首次整机尝试：介质与 WinPE 阶段（2026-12-03 早）

目标是把 WIN-AUTO-B 从 U 清成 V，先把 P8 的 Windows 介质前置走通，结果卡在 WinPE 启动阶段。

- 介质：导入 `cn_windows_server_2019_updated_march_2019_x64_dvd_c1ffb46c.iso`，sha12 `f651cf4972bc`，display `Windows Server 2019 SERVERSTANDARDCORE`，build 17763，version 2019；`sources/boot.wim`（571,082,756B）与 `sources/install.wim`（4,483,839,391B）均自动落盘。Win10 ISO（`85283df61130`）只有 `install.esd`，产品按设计只提取 boot.wim 并提示手工放 install.wim——该提示路径实测存在。
- 字段口径：Windows 分区模式用 `win_partition_mode`（auto/custom）；把 `partition_mode` 写进 Windows body 会直接 T-79「应答模板不存在或渲染失败」。模板 109 / 方案 110（`win_image_mode=name`、`win_image_key=Windows Server 2019 SERVERSTANDARDDESKTOPEXPERIENCE`）。
- 备料（plan 110 / k4-e2）通过，warnings 含「该组合尚未完成整机验收」「未声明盘容量」「已注入 5 个 WinPE 驱动（i40e）」；产物有 boot/install.bat、unattend-bios/uefi.xml、diskpart-*.txt、winpeshl.ini。
- 整机：k4-e2 BIOS 网络引导 → wimboot 载入 boot.wim（08:20:24）→ install.bat 起 cmd → `drvload i40eb68.inf` 成功（“已成功加载”）→ **`wpeinit` 不返回**：08:21 至 08:35 屏幕停在 `WinPE DRIVER LOAD END`，始终没有 `NETWORK DIAGNOSTIC START`，服务端也没有 install.bat 探测与 install.wim 下载请求。
- 诊断通道受限：手改 dist 里的 install.bat（跳过 drvload、加 wpeinit 前后标记）会被资源清单 sha256 拦下（iPXE 报 `Not found 2d0c613b`）；同步 manifest 后必须重启服务，而重启会把 per-MAC 一次性 chain（`boot/000c29aabb12.ipxe`）当孤儿回收（再复现 404），重新 prepare 又覆盖手改的 install.bat。即目前没有“既保留 chain 又替换 install.bat”的路径。
- 结论：WIN-AUTO-B 未通过，Windows 三格仍 U；阻塞点在 WinPE 启动阶段，不在分区几何（diskpart 尚未执行）。下一步需要产品决策：调整 install.bat 的 wpeinit 顺序/超时、换 WinPE 源（Win10 PE vs Server PE），或补一个可观测的 WinPE 调试入口。


## WinPE 调试通道与 Windows 首装贯通（2026-12-03 上午）

按「方向 3」先补调试通道，再回头查 wpeinit。调试通道一上线就把两个真实阻塞点挖出来了，并一路把安装流程推到系统首启。

**新增产品能力（已入库、单测覆盖）**

- `GET /pxe/install/stage?mac=&stage=[&rc=]`：WinPE 阶段上报。只收单播 MAC、阶段名白名单（小写字母/数字/_/-/.，≤40），落结构化日志并追加到 `<AssetDir>/winpe-logs/<mac>.log`；响应固定 `stage recorded`。`internal/pxe/winpe_stage.go`。
- `POST /pxe/install/log?mac=&name=`：PE 内文件回传（`wpeinit.log` 等），4 MiB 上限，落 `winpe-logs/<mac>-<name>`。
- `cmd/oob-m1` 新增两个 PE 内子命令（都在任何配置初始化之前分派）：`post <url> <file>`（整份 POST）、`waitstage <stageURL> [<logURL> <logFile>]`（后台等网络通再上报并回传日志）、`netready <probeURL> <dst> <maxSec>`（有上限的探测轮询）。
- `install.bat` 生成器：脚本开头拉后台探针、`wpeinit` 前不再同步等网络；关键节点（`prewpeinit` / `net_probe_ok` / `diskpart_done` / `wim_fetch_start` / `wim_fetch_done` / `dism_start` / `dism_done` / `bcd_done` / `receipt_done` / `fail`）逐个上报；失败时把 `X:\Windows\System32\wpeinit.log` 回传。无 MAC 渲染时完全不出这些行（零回归）。

**用调试通道查出的三个真实原因**

1. **wpeinit 挂死的真因是 PE 里没有可用网卡**：VM 网卡是 `e1000`，Server 2019 的 boot.wim 不再内置该驱动，`ipconfig` 输出「Windows IP 配置」下无任何适配器，`wpeinit` / `wpeutil initializenetwork` 都会永久阻塞且不打印任何东西。把 VM 网卡改成 `e1000e` 后，`prewpeinit` → `net_probe_ok` 只隔 1 秒。这条也说明：之前那 15 分钟“卡在 DRIVER LOAD END”不是脚本顺序问题。
2. **diskpart 看不到磁盘**：VM 磁盘控制器是 `lsilogic`，PE 无对应驱动，diskpart 报「你指定的磁盘无效 / 没有选择磁盘」。改成 `lsisas1068` 后 `diskpart_done` 正常，分区 clean/convert mbr/active/format 全过。
3. **按名选卷匹配不上**：`dism /get-wiminfo` 里 Server 2019 的卷名是「Windows Server 2019 Standard (桌面体验)」，模板里填的英文 key `SERVERSTANDARDDESKTOPEXPERIENCE` 匹配不到，`dism` 立刻失败。改用 `win_image_mode=index` + `win_image_key=2`（模板 111 / 方案 112）后一路通过。

**整机结果（k4-e2 / BIOS / plan 112）**

`prewpeinit 10:03:11 → net_probe_ok 10:03:12 → diskpart_done 10:03:17 → wim_fetch_start → wim_fetch_done 10:05:05（4.48GB/108s）→ dism_start → dism_done 10:07:41 → bcd_done 10:08:21 → receipt_done 10:08:32`，随后从硬盘启动进入 Windows Server 2019 登录界面。

**当前卡点（下一步）**

- 首启进了完整 OOBE（要先输产品密钥），说明 `C:\Windows\Panther\unattend.xml` 没生效：Administrator 口令不是模板里的 `Oob!2345`，空口令与 `Oob12345` 均被拒，本轮无法登录验证「可用」。
- 因此 WIN-AUTO-B 仍记 U：装机链路（分区 → 装源 → 应用镜像 → 引导文件 → 回执）已实证贯通，但「首启自动化 + 可登录」未过。
- 另发现测试床两个硬约束：4 GiB 内存下 Desktop Experience 首启会永久停在 boot logo（提到 6 GiB 后正常进 OOBE）；`bios.bootOrder=ethernet0` 会在装完重启后二次 PXE 重装，必须装完即停并断网卡再从硬盘引导。

**环境收尾**：VM 已停、网卡连接恢复、`bios.bootOrder` 已删、服务与 9443 未起；`lifecycle` 无残留监听。


### 追加：/Apply-Unattend 已加但首启仍忽略（2026-12-03 13:00-13:50）

- 清空 `E:` 回收站后（可用 42 GB）备料恢复 200，`T-78` 确认为空间不足导致。
- `install.bat` 新增 `dism /image:C:\ /apply-unattend:C:\Windows\Panther\unattend.xml` + 阶段 `unattend_applied`；控制台取证确认 **rc=0「操作成功完成」**（截图 `E:\test\stage3\ua-rc0.png`），三处应答文件也在盘上。
- 首启仍然弹「现在该输入产品密钥了」（`ua-oobe.png`）；跳过密钥进入锁屏，Administrator 输入模板口令 `Oob!2345` 仍报「密码不正确」（`ua-login.png` / `ua-badpw.png`）。
- 附加观察：锁屏与登录界面语言仍为镜像自带的 zh-CN 混排，说明 specialize 的 `International-Core` 也未生效——**oobeSystem/specialize 整段都没跑**，不是口令字段的问题。
- 结论：DISM 铺的是 ISO 里的 install.wim，离线 `apply-unattend` 只登记不改变「镜像未被 generalize」这一前提，首启走的是 OEM 自己的 OOBE 流程。下一步要么在 WinPE 离线改注册表把镜像标记为已 generalize（Setup\Status\SysprepStatus + OOBE\UnattendFile），要么改走 setup.exe 原生安装。
- 环境：D: 已满（`D:\$RECYCLE.BIN` 44.7 GB、`software` 157 GB），虚拟磁盘已回到 `E:\test-vm\k4-e2\k4-e2.vmdk`；本轮结束已停 VM、停服务、释放 67/69/8080/8081/2049。

### 追加：离线把镜像标成 generalize 仍不生效（2026-12-03 15:20-15:55）

- `install.bat` 在 `unattend_applied` 之后新增 `image_generalized` 阶段：`reg load HKLM\OOBSYS C:\Windows\System32\config\SYSTEM` → `SystemSetupInProgress=1`、`SysprepStatus\CleanupState=2`、`GeneralizationState=7`、`OOBE\UnattendedCreatedUser=1` → `reg unload`。控制台取证（`E:\test\stage3\g-01.png`）：load rc=0、四次 reg add 全部「操作成功完成」、unload rc=0。
- 首启行为有变化：过 logo 后出现带进度点的「正在准备」阶段（`g-02.png`），耗时明显变长，说明 specialize 确实被触发了一次；但随后仍然停在「现在该输入产品密钥了」（`g-03.png`）。
- 跳过密钥进锁屏（`g-04.png`），Administrator 输入 `Oob!2345` 报的是「指定的域不存在，或无法联系。」（`g-05.png`），不再是「密码不正确」——说明此时账户状态/OOBE 完成度已改变，口令未被评估。
- 结论：DISM 手工铺盘这条路线下，靠 Panther 应答 + apply-unattend + 离线 generalize 标记，都无法让 oobeSystem 的口令落地。剩下唯一被验证过的官方路径是 `setup.exe /unattend:`（安装器自己维护镜像状态）。建议改走该路线，或在产品上明确「DISM 路线不支持首启应答」并把 Windows 格维持 U。
- 环境：VM 已停、服务已停，67/69/8080/8081/2049 已释放；`E:` 可用约 29 GB（新装盘占 13 GB）。

### 追加：取到首启 setup 日志，结论反转（2026-12-03 16:20）

做法：不重装、不动产品代码。给 `k4-e2` 挂上介质 ISO，`bios.bootOrder=cdrom,hdd` 走 Setup 的 WinPE 做「只读诊断」，Shift+F10 起 cmd 直接读已装盘上的 setup 日志。取证截图 `E:\test\stage3\p-1*.png`。

**结论：应答文件是生效的，管理员口令也确实写进去了。**

- `C:\Windows\Panther\setuperr.log`（135 B）只有一条与本次无关的 CBS `0x80070002`。
- `C:\Windows\Panther\UnattendGC\setuperr.log`（663 B）只有五条，且都是「能读能跑但参数不对」：`NETIOUGC.EXE` 的 TCPIP `Ethernet` 子键 0x57（标识符不匹配）、`Shell Unattend ComputerName` 读当前名 0x80070002、`MUIUNATTEND.EXE` 把 UILanguage 设成 en-US 失败（Error 2，镜像里没有 en-US 语言包）。
- `UnattendGC\setupact.log`：`15:38:11 Running 'oobeSystem' pass` → `15:38:12 UserAccounts: Password set for 'Administrator'` → `15:39:05 Exiting 'oobeSystem' pass with status 0x00000000` → `Successfully ran oobeSystem pass`。
- 盘上的 `C:\Windows\Panther\unattend.xml` 已被 Setup 改写成 `<settings pass="oobeSystem" wasPassProcessed="true">` 并抹掉口令值，即这份应答被完整消费过。

**所以前四轮「口令没落地」的判断是错的**。真正卡住的是 OOBE 走不完：模板 113 没有产品密钥（`win_product_key` 空），specialize 里也不输出 ProductKey，Setup 只能弹「现在该输入产品密钥了」；用 alt+L 强行跳过后系统停在半 OOBE 状态，登录时才报「指定的域不存在，或无法联系」而不是「密码不正确」。

**下一步（小改动，不需要换 setup.exe 引擎）**：
1. 产品密钥补齐：模板加 `win_product_key`（Server 2019 Standard KMS 客户端密钥 `N69G4-B89J2-4G8F4-WWYCC-J464C`），让 OOBE 不再停在密钥页；
2. `oobeSystem` 的 International-Core 语言从硬编码 en-US 改成与介质一致（zh-CN），消除 MUIUNATTEND 失败；
3. TCPIP 组件的 `<Identifier>Ethernet</Identifier>` 在 dhcp 模式下干脆不输出（Windows 默认就是 DHCP），消除 0x57；
4. 离线 generalize 那段只保留 `SystemSetupInProgress`、`SysprepStatus`，去掉 `OOBE\UnattendCreatedUser=1`（我们并没有建用户，这个标记会把账户状态带歪）。
- 环境：VM 已停、vmx 已还原（无 bootOrder、网卡 FALSE）、服务已停、67/69/8080/8081/2049 全释放。

### 追加：口令链路走通，WIN-AUTO-B 升 V（2026-12-03 16:40-18:16）

- 第 1 层：撤掉 DHCP 模式下的 TCPIP 组件、删 oobeSystem 的 en-US International-Core，并在 `dism /apply-image` 之后插入 `dism /image:C:\ /Set-ProductKey:<key>`（`renderWindowsInstallBATDrivers` 新增第 8 参 `productKey`），同时删 `OOBE\UnattendCreatedUser`。结果：首启弹「Windows 无法分析或处理 pass [specialize] 的无人参与应答文件」。
- 第 2 层：把密钥写进 XML（带/不带 `WillShowUI`）都会让整份 specialize 失效；进 PE 读 `C:\Windows\Panther\setuperr.log` 拿到 `/settings/ProductKey` + `hrResult=0x80220006`（`v8-01.png`）。结论：Server 2019 不接受 `Microsoft-Windows-Shell-Setup\ProductKey`，密钥只走 dism。渲染器改为完全不在 XML 里写密钥，单测改为 deny `ProductKey`。
- 第 3 层：密钥页消失，但停在「你好 / 区域语言」页（`v9-01.png`）。按拍板复用模板 `locale`/`keyboard`（改可空枚举 `zh_CN.UTF-8`/`en_US.UTF-8`、`cn`/`us`），新增 `winIntlSettings(locale, keyboard)` 映射 zh-CN↔`0804:00000804`、en-US↔`0409:00000409`，非空才在 oobeSystem 末尾写完整 International-Core。
- 第 4 层：OOBE 全跳过但登录报「指定的域不存在，或无法联系」（`v10-03.png`）。PE 读离线 SYSTEM hive：`SystemSetupInProgress=0`、`GeneralizationState=0x7`、`CleanupState=0x2`（`v11-06.png`），判定为离线伪造 generalize 的残留把账户登录态带歪，整段删除该 hack（保留 `dism /apply-unattend`），单测改为 deny `UnattendCreatedUser`/`GeneralizationState`/`CleanupState`/`SystemSetupInProgress`/`HKLM\OOBSYS`。重跑后错误回落到「密码不正确」（`v12-03.png`），账户可达。
- 第 5 层：模板 118 的 `Oob!2345` 仍被拒，逐项排除键鼠通道（点击全部无效、Tab 落到「重置密码」、`type --delay` 语法报 unknown cmd，`v14/v15-*.png`）；换字符集验证：模板 119 / 方案 120 用 `win_admin_password=abcd1234` → 首启零交互直达桌面，登录成功（`v16-02.png`）。因此 `Oob!2345` 的失败判为 VNC 输入通道不可靠（`!` 需 shift+1），产品 `win_admin_password` 链路本身已被证明可用。
- 台账：`WIN-AUTO-B` 由 U 升 V（验证环境 E1，介质 `f651cf4972bc`），证据列写入整机链路（PXE→dism index2→Set-ProductKey→bcdboot→首启→登录）、口令被消费的独立证据（盘上 `unattend.xml` 的 AdministratorPassword 已写成 `*SENSITIVE*DATA*DELETED*`，`v13-02.png`；`UnattendGC\setupact.log` 记 Password set for 'Administrator'）、以及时区生效旁证（客机 18:12 = 本地 CST）。`WIN-AUTO-U` / `WIN-CUSTOM-U` 仍保持 U——未跑整机不写 V。
- 校验：`go run ./cmd/gencap -ledger ../docs/capability-ledger.csv -out internal/pxe/capabilities_ledger.json` 成功（26702 字节）；`go test -count=1 ./...` 全绿（pxe 41.6s、web 37.2s）；`D:\test\_tools\bin\oob-m1-fixed.exe` 已重编译（18:16）。
- 踩坑记录：台账证据列里不能出现半角双引号，否则 gencap 报 `extraneous or missing " in quoted-field`（本轮第一次生成即失败），引号一律用中文引号。
- 环境：服务仍在跑（67/69/8081/2049 监听），VM `k4-e2` 运行中且已登录桌面（可作为 UEFI/custom 复测基线）。收尾需停服务、停 VM、清 vmx `bios.bootOrder`。

### 追加：Windows 固件判定改为「计划即事实」，WIN-AUTO-U 升 V（2026-12-03 18:40-19:05）

- **缺陷**：`install.bat` 用 `reg query HKLM\SYSTEM\CurrentControlSet\Control /v PEFirmwareType` 判固件（0x2=UEFI）。EFI 整机一跑就露：Server 2019 的 WinPE 里这个值**不存在**（`u2-05.png`），`HKLM\SYSTEM\Setup` 下也没有（`u2-06.png`），`bcdedit /enum {current}` 在 PE 里同样拿不到项（`u2-07.png`）。缺省 `OOBFW=bios` → 走 BIOS 分区脚本 + `bcdboot /f BIOS` → 盘上只有一个 32GB 分区（`wmic partition` 单条 `Installable File System`，`u2-04.png`）→ EFI 固件无从引导，Boot Manager 里没有 `Windows Boot Manager`，选硬盘启动又弹回菜单（`u1-04/05/06.png`）。**这不是测试台问题，任何 EFI 真机都会中**。
- **修复**：`renderWindowsInstallBATDrivers` 增加第 9 形参 `firmware`，直接渲染 `set "OOBFW=<计划值>"`（`uefi`/`bios`，空或未知按 bios）；原探测行降级为交叉校验，只在校验不一致时 `echo === OOB-M1 firmware-mismatch planned=... seen=... ===`，不再改变行为（与 `fw-mismatch.ipxe` 同口径）。`install.go` 传 `partCfg.Firmware`。理由：固件本来就是 `BuildPartitionPlan` 的输入，分区几何与 bcdboot 分支必须与计划一致。
- **验证**：模板 121 / 方案 122（`firmware=uefi`、`win_admin_password=abcd1234`、`product_key=N69G4-…-J464C`、`locale=zh_CN.UTF-8`）。整机 EFI 跑通：UEFI PXE → ipxe.efi → wimboot → WinPE → `diskpart-uefi`（ESP 100MB fat32 + MSR 128MB + NTFS 系统区）→ dism index2 → Set-ProductKey → `bcdboot C:\Windows /s S: /f UEFI` → 回执 → 重启 → **首启直入锁屏**（`u3-02.png`，18:58 CST，无密钥页/无语言页）→ 输入 `abcd1234` **登录进桌面**（`u3-03.png`，18:59）。
- 台账：`WIN-AUTO-U` U→V（验证环境 E1，介质 `f651cf4972bc`），证据列写入整机链路 + 上述缺陷与修复。`WIN-CUSTOM-U` 仍为 U（未跑）。
- 测试：新增 `TestWindowsInstallBATFirmwareFromPlan`（uefi/bios/空/未知/大小写五种输入，断言 OOBFW 来自计划、探测不得改道、分区脚本与应答跟随 %OOBFW%、bcdboot 分支存在）；`install_test.go` 中原按「探测能写出 OOBFW=uefi」的断言改为按计划的 `OOBFW=bios`（该用例 profile 未声明固件）。`build.ps1` 三步全绿（pxe 39.8s、web 35.2s），`capabilities_ledger.json` 27743 字节。
- 踩坑：EFI 下同样要抢停（`receipt_done` 后约 50s 自动重启并重新 PXE）；本轮因计数条件写错（拿累计次数判断）白跑了一轮，正确做法是按「本次新增次数」判断。挂 ISO 进 PE 诊断在 EFI 下需 `bootOrder=cdrom` + 启动头 3 秒连发 space。

### 追加：WIN-CUSTOM-U（custom 分区 + UEFI）整机通过并升 V（2026-12-03 19:05-19:30）

- **缺陷（备料阶段把 UEFI-only 方案整体拒掉）**：`install.go` 备料时对 Windows **强制同时** `BuildPartitionPlan(..., FirmwareUEFI)` 与 `BuildPartitionPlan(..., FirmwareBIOS)`，任一失败即整体报错。这行注释写的是「分区脚本与应答一样按固件出两套，由 install.bat 现场探测选择」——可上一轮已经把固件改成「计划即事实」，双校验就过时了：`capability.go` 里 `WinModeCustom + FirmwareBIOS = N（T-131）`，于是 `firmware=uefi` 的 custom 方案被 BIOS 那一侧拖死，`PREPARE` 回 `{"failures":[{"code":"T-131"}],"prepared":0}`，`boot/diskpart-uefi.txt` 还停在上一轮 auto 的内容。
- **修复（最小改法，不动菜单模板）**：只严格校验**计划固件**那一侧（`partCfg.Firmware` 归一化：非 `uefi` 一律按 `bios`，与渲染口径一致）；另一侧仍渲染并落盘，但若该组合在能力表里未实现（渲染返回 nil）就铺 `windowsDiskpartStub`（`select disk 0 / list disk / exit`）占位，并追加一条告警。理由：菜单第 46-49 行无条件注入两份 diskpart initrd，缺文件会让 wimboot 取不到 initrd 而启动失败；而 `install.bat` 的 `OOBFW` 来自计划，**永远不会执行**占位脚本，所以占位必须存在但无害。代价是菜单仍铺一份死文件，属已知冗余（后续可改成按计划条件注入）。
- **新增单测**：`TestPrepareInstall_WindowsCustomUEFIStagesStubForUnimplementedFirmware`——custom+UEFI 备料不得被 T-131 拖死；`diskpart-uefi.txt` 含 ESP/MSR、两条 primary 创建语句、`label="Windows"`/`label="Data"`、`letter=C`/`letter=D`；`diskpart-bios.txt` 必须是占位脚本；必须有告警；链路可服务（`assertInstallChainServable`）。
- **整机**：模板 123 / 方案 124（`win_partition_mode=custom`、`firmware=uefi`、`win_partitions` = C:20GB label Windows + D:0 grow label Data、`win_admin_password=abcd1234`、`product_key=N69G4-…-J464C`、`locale=zh_CN.UTF-8`、index/2）。`PREPARE` 首次返回 `prepared=1`，告警里出现「bios 固件的分区脚本在当前组合下未实现（能力表 N），已铺空脚本占位；install.bat 按计划固件 uefi 执行」。整机链路：UEFI PXE → ipxe.efi → wimboot → WinPE → `diskpart-uefi` → wim_fetch（19:13:45，index2）→ dism（19:16:12）→ bcdboot（19:16:55）→ `unattend_staged/applied` → `receipt_done`（19:17:07，随即抢停）→ 从硬盘 EFI 首启 → 锁屏（`c2-01.png`，19:20 CST，无密钥页/语言页）→ `abcd1234` 登录进桌面（`c2-02.png`，19:21）。
- **分区几何落地证据（不经 GUI）**：`D:\test\bmc-sim\vmdk_gpt.py` 直接解析 `k4-e2.vmdk`（monolithicSparse，头部在 offset 0、grain 128 扇区、gd=0x101d）里的 GPT：part1 EFI system partition 100MiB、part2 Microsoft reserved 128MiB、part3 Basic data **20.000GiB**、part4 Basic data **11.775GiB**（42412032→67106815，正好到盘尾）。与方案的 20GB + `0 grow` 完全一致。宿主机 `diskpart` 挂 vmdk 需要提权，走不通，才改用 Python 解析。
- 台账：`WIN-CUSTOM-U` U→V（验证环境 E3→E1，介质 `f651cf4972bc`），证据列写入整机链路 + GPT 解析结果 + 缺陷与修复；`WIN-CUSTOM-B` 仍为 N（开发池，不在本轮范围）。
- 校验：`build.ps1` 三步全绿（gencap 27743 字节、`go test ./...` 全绿：pxe 44.5s / web 38.9s、`oob-m1-fixed.exe` 已重编译）。
- 踩坑：① 台账证据列禁半角双引号（gencap 会报 `extraneous or missing "`），本轮全部用中文引号；② 写台账时字段下标要按 14 列对齐（最近修改/更新日期/介质标识是 11/12/13），本轮先写错一次 index 已修正；③ `receipt_done` 后仍要抢停（约 50s 自动重启回 PXE）；④ 收尾把 vmx 的 `bios.bootOrder` 改成了 `hdd` 做本地引导验证，收尾需清空。

### 追加：Windows 菜单只注入计划固件一份（清理上一轮遗留的占位 initrd）（2026-12-03 19:35-19:55）

- **背景**：上一轮为让 custom+UEFI 通过，非计划固件按「铺占位脚本」处理，但菜单第 46-49 行仍无条件注入 `unattend-uefi/bios.xml`、`diskpart-uefi/bios.txt` 四份 initrd，等于让 WinPE 多抓一份永不使用的文件（bios 那份还是 `select disk 0/list disk` 的空壳）。
- **改动**：模板把四行合成两行，固件部分抽成 `@@BOOT_FW@@`；`install.go` 在 Windows 分支注入 `substVals["BOOT_FW"] = string(planFirmware(partCfg))`；新增 `planFirmware(profileConfig)` 统一「只有明确 uefi 才算 UEFI，其余按 bios」的口径（备料校验、渲染、运行期三处共用同一函数）。非计划固件的 `unattend/diskpart` 仍落盘（换固件重下可直接复用），但不再进 initrd，占位脚本从此完全不可达。
- **测试**：`TestPrepareInstall_WindowsUnattendAutoLaunchScripts` 改为断言 bios 那对存在、uefi 那对不得出现；`TestPrepareInstall_WindowsCustomUEFI…` 增加「注入 diskpart-uefi、不得注入 diskpart-bios」；`iso9660_wim_test.go` 的模板夹具补 `BOOT_FW=uefi`。
- **整机复验**（仅改启动链，必须真跑）：清盘重建 → 备料 `prepared=1` → UEFI PXE → WinPE（19:43:06 net_probe_ok）→ diskpart_done 19:43:14 → fetch 19:45:01 → dism 19:47:28 → bcd 19:48:11 → receipt 19:48:23（抢停）→ 硬盘 EFI 首启锁屏（`d1-02.png`，19:50）→ `abcd1234` 登录进桌面（`d1-03.png`，19:51，首次登录的网络发现弹层属正常）。渲染出的 `menu/000c29aabb12.ipxe.cfg` 已核对只有一个固件的一对 initrd。
- 收尾：服务已停、端口 67/69/2049/8080/8081/9443 无监听、VM 已停、vmx `bios.bootOrder` 已清。

### 追加：WIN-CUSTOM-B 与 AY auto_lvm（BIOS/UEFI）三格整机通过并升 V（2026-12-03 20:10-22:40）

- **本轮范围（用户拍板）**：做 `WIN-CUSTOM-B`（Windows custom + BIOS）、`AY auto_lvm`（AutoYaST auto_lvm BIOS/UEFI）；`el6 UEFI ×4` 明确不做，保持 N。全部要求 P4 整机证据才升 V。
- **Windows custom + BIOS**：`buildWindowsPlan` 此前对 custom+BIOS 直接报 T-131（未实现）。改为真实现：MBR 主分区、首个分区带 `active` 标志、无 ESP/MSR、分区数超过 4 报 `T-140`。`renderWindowsDiskpart` 的旧注释（custom 仅 UEFI 生效）同步改掉。模板 125 / 方案 126（C:20GB label Windows、D:grow label Data、`abcd1234`、KMS key、zh_CN）。整机：WinPE `diskpart_done 21:32:54` → `wim_fetch_done 21:34:42` → `dism_done 21:37:06` → `bcd_done 21:37:51` → `receipt_done 21:38:03` → BIOS 从 active 分区引导 → 21:47 锁屏 → `abcd1234` 进 Server 2019 桌面。渲染出的 `boot/diskpart-bios.txt` 逐行核对：`convert mbr`、20GiB 主分区带 `active`、`label="Windows"`、`assign letter=C`、第二条 grow 主分区 `letter=D`，无 ESP/MSR；菜单只注入 bios 那一对 initrd。
- **AutoYaST auto_lvm：三处整机失败才找到正确写法**（本轮最贵的坑）：
  1. 首轮 PV 分区 `partition_type=primary` + 卷组 drive 带 `<use>all</use>` → YaST2 分区弹窗 `Unable to propose a partitioning layout / Disk '/dev/vg0' was not found`（进度 12%）。
  2. 删掉卷组 drive 的 `<use>all</use>` 后**报错完全相同**——说明 use=all 不是原因。
  3. 把 PV 分区改成 `partition_type=lvm` → 变成「profile could not be found or retrieved」（42%），XML 被 schema 判非法，比原报错更糟。
  4. 正解：PV 分区保持 `primary`；**卷组 drive 加 `<type config:type="symbol">CT_LVM</type>`**（Leap 15 的 storage-ng 已废弃 `is_lvm_vg`/`lvm2`，不声明类型时 YaST 把 `/dev/vg0` 当物理盘去找）。改后分区阶段一次通过，装包 51% → 装完 → 重启到 `k4-e2 login`。
- **BIOS 整机证据**：`/dev/sda1`=/boot 4GiB、`/dev/sda2`=PV、vg0 上 swap(2GiB)+root(max)。VMDK 只读解析确认 `LABELONE`+`LVM2 001` 落在 sda2，metadata `seqno=3` 时 `logical_volumes` 含 `swap` 与 `root`。截图 a1-05（装包 51%）、a1-06（启动到 login）、a1-12（登录交互）。
- **UEFI 整机证据**：方案 129/130（hostname `k4-e4`、MAC `00:0C:29:AA:BB:14`、192.168.17.114），vmx `firmware="efi"`。装包 37% → 装完 → UEFI GRUB 菜单自启 → `k4-e4 login`。盘上 PV = `/dev/sda3`（前面有 ESP 与 /boot），vg0 同样 swap+root，metadata seqno3 确认。截图 a2-01/a2-02/a2-03。
- **台账**：`WIN-CUSTOM-B`、`AY-AL-B`、`AY-AL-U` 三行 U→V（证据列含相位时间线、盘上布局、证据图号；阻塞列写「无」并记录关键修法）。矩阵从 37V/3U/4N 变为 **40V/0U/4N**，剩余 4 个 N 全是 el6 UEFI（用户明确不做本期）。`gencap` 输出 30562 字节，`build.ps1` 三步全绿（pxe 40.3s / web 30.4s）。`suse_test.go` 的 auto_lvm 断言补上 `<type config:type="symbol">CT_LVM</type>` 以锁定该修法。
- **环境踩坑**：
  - E 盘被写满（`msg.vmxaiomgr.retryabort.diskfull`，`freeSpace=0`）导致 VM 被「已阻止」；`vmrun stop` 无效，只能 `Stop-Process vmware-vmx -Force`。`Remove-Item` 进回收站不释放空间，必须 `Clear-RecycleBin -DriveLetter E -Force`（一次释放 55.9GB）。**盘满时 `Set-Content` 会把 vmx 写成 0 字节**，之后 `vmrun start` 报「无法读取虚拟机的配置文件」，需按已知参数手工重建（含 `RemoteDisplay.vnc.enabled/port` 两行，漏了 VNC 就连不上）。
  - 为免再写满，VM 盘迁到 `D:\test\k4e2win\k4-e2.vmdk`（32GB）。
  - 为腾空间删了 `pxe-assets\iso\{625044388ee6,6f0d388af9f8,85283df61130}` 三套解包目录与三份 ISO 副本（原始 ISO 仍在 `E:\镜像`，可重新导入）；副作用是备料告警长期多一条「缺少安装介质：麒麟 SP3」。
  - VNC 输入 `!` 打不进去（`key '!'`、`key exclam`、`key shift-1` 均失败，`type` 会丢字符），导致 root 口令 `Oob!2345` 无法登录验证。改用**盘级取证**：`D:\test\bmc-sim\k4e2_scan.py` 全盘扫 `LABELONE`/`_BHRfS_M`，`k4e2_seq.py` 列出各 `seqno` 的 LV 名。注意 `k4e2_gpt.py`（旧）的 grain 索引写法有 bug（GTE 索引错用扇区内偏移），只对 sector 0 正确；头部字段应为 `capacity@12 / grainSize@20 / descriptorOffset@28 / numGTEsPerGT@44 / rgdOffset@48 / gdOffset@56`。
- 收尾：VM 已停，服务待停（本轮结束后统一清理）。

## P6 应答族回执闭环 9 格（2026-12-03 夜）

**口径**：4 个应答族（kickstart / preseed / autoinstall / autoyast）× 2 固件 + Windows（两固件共用 WinPE `receipt_done` 一条链）= 9 格，编号 RCP-*。每格四要素：① 安装器实际执行到回执点 ② 服务端 `install done` ③ 任务落到 `引导阶段完成(移交 OS)` ④ 幂等（重复回执不产生重复副作用）。台账 `docs/应答回执闭环台账.csv`（由 `D:\test\bmc-sim\gen_rcp_ledger.py` 生成，9 行全 V）。

**本轮补跑 3 格（此前只有代码/单测证据，缺留存整机记录）**

| 格 | 方案 / 固件 | 回执时刻 | 装完 |
| --- | --- | --- | --- |
| RCP-KS-B | Kylin V10 SP3 plan 48 / BIOS | 23:10:41、23:10:46（两次） | 从盘进 `k4-e2 login`（ks-b-01.png） |
| RCP-KS-U | Kylin auto_lvm UEFI plan 54 / EFI | 23:21:14、23:21:19（两次） | 从盘进 `k4-e2 login`（ks-u-01.png） |
| RCP-PS-U | Debian 12 preseed auto_plain UEFI plan 36 / EFI | 23:28:54（一次） | `Debian GNU/Linux 12 k4-e2 tty1 login`（ps-u-01.png） |

- kickstart 两次回执同机 5 秒内连发，服务端两条 `action=install_done` 均稳态记录、任务阶段不变，等于把「服务端幂等」从单测抬到了整机。
- preseed 只回执一次，符合 d-i `late_command` 单值键语义；登录提示仍是 `k4-e2`，证明「并入已有行」既发了回执又保住了 hostname 回写——这条是重构时最担心被覆盖的地方。
- 本轮未起 BMC 仿真，故 `result=boot_override_failed code=T-82`；`hdd_set` 成功路径沿用 RCP-PS-B 的历史整机证据（18:36:35 `result=hdd_set power_cycle=false`），BMC 覆盖语义与应答族无关。

**服务端幂等实证（仿真）**：23:02:28 / 23:02:39 / 23:02:50 对同一 MAC 连打三次 `/pxe/install/done`，响应完全一致（`boot override failed`），日志三条同构，无状态污染；阶段终态由 `service_test.go:363-367` 断言（done 之后不被 BootIssued 推进）。

**其余 6 格证据来源**：AI-B/U 与 AY-B/U 用已有整机时间线（STATUS 前文），PS-B 用 12-02 的 preseed 反证轮，WIN 用 P4 的 `receipt_done` 探针与装完登录。

**顺带发现（已修）**：`internal/pxe/installdone_hook.go` 文件头注释原写「AutoYaST / cloud-init autoinstall 不注入，只给告警」，与实现（两族分支均已落地且九格整机通过）不一致。已改为按族列明注入位置（kickstart %post / preseed 并入 late_command / autoyast post-scripts / autoinstall late-commands / windows 走 WinPE receipt_done），并指向 `docs/应答回执闭环台账.csv`；`build.ps1` 三步全过（pxe 39.2s）。

**环境**：本轮三格跑完即停服务、关 VM、端口 67/69/8080/8081/2049 已释放。

## P8 介质与导入完整性收口（2026-12-03 深夜）

**清单与磁盘对账**：`pxe-assets/iso/` 下有 5 个可用介质目录（Debian/麒麟/Ubuntu/SUSE/Win2019），另有 2 个只剩空目录骨架的残壳——`4312c2086b38`（仅空 `sources/`）与 `75b04da99df9`（openEuler 的 Packages/repodata 空骨架），两者都没有任何模板引用，已删除。

**Oracle Linux 6.10 介质缺失（真问题）**：`625044388ee6` 的目录早已被删，但模板 5/9/24/42/44/46 仍在引用它，意味着台账里 el6 BIOS 四格的 V 当时已无法复现。本轮按 `iso_path` 分支重新导入 `E:\镜像\Linux\oracle linux\OracleLinux-R6-U10-Server-x86_64-dvd.iso`：182s 完成，落回 `iso/625044388ee6/`，4175 文件 / 7952MB（整树含 Packages 与 repodata），重新备料 plan 24 → `prepared=1`。

**踩坑（环境侧）**：`iso_path` 传中文全路径会被判「文件不可读」。核对真实路径后确认镜像在 `E:\镜像\Linux\oracle linux\` 子目录，改用 `E:\test-iso\ol6.iso` 硬链接（同盘，不占空间）规避非 ASCII 路径后再导入即成功。

**四族备料冒烟**：OL6 / SUSE / Ubuntu 三族 `prepared=1`，告警只剩「未声明盘容量」与「模板 hostname 被本次覆盖」；Windows 族多出一条误报——

**缺陷：Windows 备料误报「缺少安装介质…麒麟 SP3」**
- 根因：`PrepareInstall` 先按 kickstart 口径调 `resolveInstallURL` 得到 `installURL/repoReady/srcWarnings`，Ubuntu/Debian/SUSE 三族随后各自覆盖，**Windows 从未覆盖**，于是把 RHEL 口径的缺介质文案（且点名麒麟）带进了 Windows 的 Warnings；`RepoReady` 也被 RHEL 的 treeinfo 判据污染。
- 修法三处：① `install.go` 在 SUSE 覆盖后加 Windows 分支，清空 `srcWarnings`、`repoReady=false`；② WIM 实 stat 命中处把 `repoReady` 置 true（Windows 的「安装源就绪」就是 install.wim 落盘且非空）；③ `warningMissingISO` 文案去发行版化，改为「导入该方案所用操作系统的 ISO」。
- 单测 `TestPrepareInstall_WindowsMediaWarnings` 两个子用例：WIM 缺失时只报 `warningWinInstallWIMMissing` 且 `RepoReady=false`、Warnings 不含「麒麟/缺少安装介质」；WIM 落盘时 `RepoReady=true` 且两条误报都不出现。
- 运行期复核：plan 122（Win auto UEFI）重新备料，Warnings 只剩 boot.wim 说明、hostname 覆盖、容量、驱动注入四类正常提示。
- `build.ps1` 三步全过（pxe 34.9s / web 29.9s）。

**台账**：`介质与通用项台账.csv` 更新——MED-WINPE-WIM 与 MED-UBUNTU-TREE 由 N 升 V（Ubuntu 口径修订为「整盘 ISO + netboot=nfs，解包树对 casper 无效」），新增 MED-OL6-TREE（V，附 182s 导入与备料复核）。备份 `介质与通用项台账.bak-p8.csv`。

**环境**：冒烟用的 4 条临时准入（bb15~bb18）全部删除；服务已停，67/69/8080/8081/2049/9443 均空闲；VM 未启动。

---

## P7 VirtualMedia 展示兜底（2026-12-04，任务 #118）

**目标**：BMC 不给 `Name`/介质类型时，虚拟介质表不再渲染空白行；挂载/卸载回执与 5s 轮询刷新后的显示必须一致。

**动了两处产品行为（都是缺陷，不是视觉调整）**
1. **展示规范化**（`internal/redfish/profile.go` 的 `vmediaFrom`）：`Name` 为空时回退到镜像 URI 的 basename（去 query/fragment、解百分号编码、只取最后一段）；新增 `MediaType` 字段，取 `InsertedMediaType` → 厂商单值 `MediaType` → 后缀推断（`.iso`→CD/DVD，`.img/.dsk`→USBStick），其余留空，不无依据地猜。`VirtualMediaEntry` 相应加 `MediaType`（`client.go`）。
2. **集合成员展开**（`internal/redfish/realclient.go` 的 `VMediaList`）：真机根因是 DMTF 集合 `Members` 只给 `{"@odata.id": ...}` 引用，原实现只 GET 集合本身，`Inserted/Image/Name` 全拿不到——页面永远显示「未挂载/空白」，与实际状态相反。现在用 `IsRefOnlyCollection` 判定后逐成员补取详情（上限 16 条防病态 BMC），判定与引用提取在 `profile.go`（`VMediaMemberRefs`）。
3. **挂载/卸载回执走同一规范化**：`VMediaInsert`/`VMediaEject` 原来手拼 `VirtualMediaEntry`（无 Name/类型），导致挂载成功瞬间这一行还显示「未知介质」，与下一次轮询结果不一致；改为 `vmediaFrom` 构造。

**前端**（`templates/redfish_vmedia.html`）：介质列空 → 「未知介质」；镜像 URI / 连接方式空 → 「—」；介质类型列按 `MediaType` → `MediaTypes` → 「CD-ROM」三级回退。

**单测**（全绿，`build.ps1` 三步通过：pxe 41.3s / web 31.3s）
- `internal/redfish/vmedia_normalize_test.go`：四种 payload（标准 DMTF / 只有 Image 的最小形态 / `.img`+百分号编码 / 空壳）的 Name 与类型判定；厂商单值 `MediaType`；`.bin` 不得被推断。`TestVMediaRefOnlyCollection` 覆盖引用形态判真、内联形态判假、空集合判假。
- `internal/web/handler_redfish_vmedia_test.go`：三态渲染（最小 payload 兜底、空集合「暂无虚拟介质」、读取失败 T-67）+ 挂载回执带兜底名与类型；断言不出现 `<td></td>`。
- 夹具：`fakeClient` 新增 `vmediaminimal`/`vmediaempty` 场景，最小场景走真实 `vmediaFrom`，否则假数据盖住缺陷。

**仿真核对**（`D:\test\bmc-sim\vmedia_sim.py`，HTTPS 9444，证书复用 hostbmc）
- 故意只回 `Id/Inserted/Image/ConnectedVia`，不回 `Name/MediaTypes`，集合只给引用——即国内 BMC 的典型形态。
- 资产 `P7-VMEDIA-SIM`（127.0.0.1:9444）挂在 id 4；页面流程：加载虚拟介质 → 填 URI → 挂载 → 二次确认 → 5s 轮询 → 卸载 → 二次确认。
- 结果：挂载后该行为 `Kylin-Server-V10-SP3-x86_64.iso / 已挂载 / URI / CD/DVD`，未挂载的 Usb1 行为 `未知介质 / 未挂载 / — / URI / CD-ROM`，无空白单元格。
- 截图：`E:\test\stage3\p7-vmedia-mounted-wide.png`（六列完整）、`p7-vmedia-unmounted.png`。
- 服务端日志可见 `vmedia_list` 单次 106~108ms（两次成员 GET），无错误。

**台账**：任务要求的 `VM-*` 行在 `capability-ledger.csv` 与 `介质与通用项台账.csv` 中均不存在（只有 MED-*/GEN-*/LEGACY-*），故在「介质与通用项台账.csv」新增 `GEN-VMEDIA`（通用轨道，V），证据列指向上述截图与单测；备份 `介质与通用项台账.bak-p7.csv`。

**待清场**：仿真进程、资产、服务与端口需在收尾时一并处理。


## P9 通用装机语义 · 第一轮（GEN-RETRY / GEN-PERSIST，2026-12-04，任务 #121）

### 1. GEN-RETRY：consumed 跨重启丢失（真缺陷，已修）

**复现**：准入 `00:0C:29:AA:BB:21`（`000c29aabb21`，plan 16，k9-retry）→ `GET /boot/000c29aabb21.ipxe`（只有 8081 给）→ 库内 `consumed=1, consumed_at=2026-12-03T16:19:08Z`；重启服务 → 库回落 `consumed=0`。

**根因链**：`RestoreTargets` 逐行调 `SetBootTarget`（新登记语义，`boottarget.go:172-188` 强制 `Consumed:false`，`:210` 立即 `persistTarget` 把库写 0）；随后 `restoreConsumed` 只压内存，注释「不写库，库里已是该值」是错误假设。后果：重启一次库就丢，重启两次内存也丢 → 已装完的机器会被再次引导安装。

**修复**：`target_persist.go` 的 `restoreConsumed` 改为在锁内改内存后**显式 `persistTarget(t)` 写回库**，注释写明原因。`target_persist_test.go` 的 `TestPersist_ConsumedStateSurvivesRestart` 补一条断言：`RestoreTargets` 后**重新读库**仍 `consumed=true`（原测试只断言内存，故漏检）。

**实测（新二进制）**：连续两次重启 → 库始终 `000c29aabb21 / plan 16 / consumed=1 / consumed_at 保留`；`GET /boot/000c29aabb21.ipxe` 返回 404（chain 已回收且不再重建，不会重装）；再 upsert 同 MAC 可重新生成 chain 并再次消费。

### 2. GEN-PERSIST：数据面配置重启持久化（新能力，已实现）

**改动**
- 新增 `internal/pxe/config_persist.go`：落盘 `<数据库同目录>/pxe-config.json`（原子写 tmp+rename，保留 `.bak`，首次启动把默认值固化，损坏文件改名 `.bad` 并回默认）。
- 优先级 **env > 磁盘 > 内置默认**；`applyEnvOverrides` 是唯一实现点，盘值永不覆盖 env 显式字段。
- 逐字段环境适配：`bind` 不在本机网卡 → 丢弃 bind 并连带作废 `pool`；`pool` 与 bind 不同 /24 或含自身 → 丢弃；`asset_dir` 目录不存在 → 回默认；端口非法/冲突（含 8080）→ 回基线；bind 已选定时才跑整体 `Validate`，失败按「池 → bind → 整份」逐级降级。
- `SaveConfig` 在校验通过、监听重建**之前**写盘（配置保存与启动失败解耦）；只存配置，不存 OptIn/服务状态/密钥。
- 逃生开关 `OOB_PXE_CONFIG_PERSIST=0`：不读不写。
- 可观测：启动日志 `pxe config loaded / adapted` 一行 + 数据面配置顶部 `data-wb-config-source` 提示（`ConfigSourceNote()`，`pxeConfig.html` 与 `/pxe-service` 都渲染）。
- 顺带把 `OOB_PXE_SECURE_BOOT_MODE` 收敛为常量，新增 `OOB_PXE_POOL_FROM/TO` 两个 env。

**实测**
1. 首次启动生成 `pxe-config.json`（bind 空 / off / 15m0s 等默认值固化）。
2. 页面保存 `bind=192.168.17.1 / standalone / 池 192.168.17.96–.122 / 22m0s` → 文件同值，页面 `配置来源：页面保存`。
3. **重启后完全保持**（旧行为会回落 `off` + 池空 + 15m0s）——这是本格判 V 的核心证据。
4. 环境漂移模拟：把文件 bind 改成 `192.0.2.77`、池改成同段后重启 → `bind` 与 `pool` 被丢弃、`standalone/22m0s` 保留；日志 `pxe config adapted ignored=bind（不在本机网卡）`，页面顶部同文案。
5. ~~`bind` 仍受「主 Web 监听地址不可修改」门禁（T-85），只能验证「重启保持」，不能页面改写~~ —— **本条为误读，已由下节「补丁（bind 换网卡 / 地址池清空）」更正**：真因是地址池无法清空，修 handler 后 bind 可正常页面改写。

**单测**：`internal/pxe/config_persist_test.go` 6 条（跨重启保持 / env 优先 / 非本机 bind 丢弃并连带池 / 损坏文件回默认且留 `.bad` / `PERSIST=0` 不落盘 / asset_dir 缺失回退），全绿；`build.ps1` 三步通过。

**台账**：`介质与通用项台账.csv` 的 `GEN-RETRY`、`GEN-PERSIST` 均置 V 并写证据；备份 `.bak-p9.csv`。`capability-ledger.csv` 未动（GEN-* 不在该表）。

**下一轮**：GEN-NET / GEN-LOCALE（Kylin BIOS + SUSE UEFI 抽样）、GEN-UEFI-BOOT、GEN-WINDRV 仍需整机证据。

## P9 通用装机语义 · 补丁（bind 换网卡 / 地址池清空）

- 现象：POST `bind=192.168.247.1` + 池留空 → 200 + T-85「监听地址、端口或 PXE 网段不合法；主 Web 监听地址不可修改」，bind 与池均不变；一度被记为「bind 受主 Web 门禁」。
- 真因：`internal/web/handler_pxe.go` 保存逻辑对 `pool_from/pool_to` 用 `FormValue` 判空即忽略，**空值无法清空已设的池**；旧池留在 17 段、新 bind 在 247 段，`Validate` 的「池与 bind 必须同 /24」必然失败，而 T-85 文案把原因笼统写成「主 Web 监听地址不可修改」（F-10 混用码），造成误读。
- 修复：改用 `Request.PostForm` 的**字段存在性**判定——提交了空值就清空池（页面语义「留空 = 同网段 .98-.127」），没提交该字段则保留原值。其余字段维持空值不覆盖。
- 单测：`TestPxe_ConfigSave_PoolCanBeCleared`（清空生效 + 未提交不误清），`TestPxe_ConfigSave*` 4 条全绿；`build.ps1` 三步通过。
- 实测：`bind=192.168.247.1` + 池留空 → 保存成功，`pxe-config.json` 的 `bind` 与 `pool_from/pool_to`（空）同值，`69/8081` 监听切到 `192.168.247.1`，页面显示「配置来源：页面保存（已写入 pxe-config.json）」；恢复 `192.168.17.1 / .98-.127` 同样成功、监听回切。
- 结论：**bind 不存在「不可改」门禁**；台账 `GEN-PERSIST` 阻塞列改写为「无」，并记录该缺陷与修复。

## P9 通用装机语义 · 第二轮（GEN-NET / GEN-LOCALE / GEN-UEFI-BOOT / GEN-WINDRV）

门禁：四格均要求整机证据，故按「一次装机多格复用」用两次装机取证 —— P9-A Kylin V10 UEFI `auto_lvm`（覆盖前三格）、P9-B Win2019 UEFI（覆盖 GEN-WINDRV）。

### P9-A Kylin V10 UEFI（三格判 V）

方案：模板 131（answer「P9 Kylin auto_lvm UEFI static gen」）/ 132（batch，iso_sha12 `6f0d388af9f8`）；准入 `00:0c:29:aa:bb:14` → `k9-gen / 192.168.17.140 / plan 132`。装完清 vmx `bios.bootOrder` 后直接 UEFI 从盘进 `k9-gen login:`。

- **GEN-NET**：`ip a`/`ip route` → ens192 `192.168.17.140/24`、`default via 192.168.17.1 proto static`；`/etc/hostname` → `k9-gen`；`resolv.conf` → `nameserver 223.5.5.5`；`ifcfg-ens192` → `BOOTPROTO=none / IPADDR / PREFIX=24 / GATEWAY / DNS1=223.5.5.5 / ONBOOT=yes`，落盘与运行态一致。截图 `p9-net-01/02`。
- **GEN-LOCALE**：`timedatectl` → `Asia/Shanghai (CST, +0800)`、`2026-12-04 15:23:59 CST`；`localectl` → `LANG=zh_CN.UTF-8`、`VC Keymap: us`、`X11 Layout: us`；`/etc/vconsole.conf` → `KEYMAP="us"`。截图 `p9-loc-01`。
- **GEN-UEFI-BOOT**：`efibootmgr` → `BootCurrent 0004`、`BootOrder` 首项 `0004`、`Boot0004* OOB-M1 Linux` 走**回退路径** `\EFI\BOOT\BOOTX64.EFI`（非 `\EFI\kylin\shimx64.efi`）；ESP 为 `EFI/{BOOT,kylin}`，`BOOT/` 下 `BOOTX64.EFI fbx64.efi GRUBX64.EFI mmx64.efi` 齐全；`/proc/cmdline` 为 `root=/dev/mapper/vg0-root rd.lvm.lv=vg0/root`，无 `pxe/nfsroot` 残留。截图 `p9-boot-01 / p9-efi-01`。BIOS 侧链路另有模板产物 `:local_bios` + `sanboot --drive 0x80 || exit`（UEFI 分支 `exit`）与 P6 `ks-b-01` 整机截图。
- 覆盖局限：三格均只有 Kylin 一族整机证据；Windows 走 dhcp（无静态四元组）、Debian/SUSE 未重核，已写进台账阻塞列。

### P9-B Win2019 UEFI（GEN-WINDRV 判 V）

方案：batch 122 / answer 121（UEFI auto、dhcp、keyboard cn、locale zh_CN.UTF-8、Asia/Shanghai），answer 无 `win_drivers` 字段 = 全量注入。备料 `prepared:1`，摘要「已注入 5 个 WinPE 驱动文件」+「intel-i40e-x722-1.16.202.6 ✓ 精确（目标 2019/17763）」。

- 产物：`boot/oobdrv/` 5 文件（含 SourceDisksFiles 带出的 `.din`，08:09:40）；`boot/install.bat` 有 `drvload X:\Windows\System32\i40eb68.inf` → `copy` 到 `X:\oobdrv` → `dism /Add-Driver /Recurse`；菜单 initrd 列全 5 条 oobdrv。
- 服务端：08:10:30 五个 `boot/oobdrv/*` 全部 `pxe asset served` + `copy done` 到 `192.168.17.141`（UA `iPXE/2.0.0+`）。
- PE 时间线（`winpe-logs/000c29aabb14.log`）：`prewpeinit → net_probe_ok → diskpart_done → wim_fetch_done(4.5GB/108s) → dism_done → bcd_done → unattend_applied → receipt_done`。
- 覆盖局限：注入包 i40e 与 VM 的 e1000e 型号不匹配，「PE 自带驱动不认网卡靠注入救回」的真实缺口未覆盖；装后目标系统侧注入未用 `pnputil` 复核。

### 新发现缺陷（未修，待确认）：宽限期 + 菜单默认项导致重复装机

- 现象：08:16:19 `boot/000c29aabb14.ipxe` 再次被 served（`consumed=1`），08:16:58 第二遍 `prewpeinit` → 再次 diskpart 擦盘 → 08:22:34 第二遍 `receipt_done`，随后第三遍装机（`p9w-02/p9w-03`），实测连续三遍。
- 根因链：`internal/pxe/boottarget.go:40-47` `onceLocalGrace = 30 * time.Minute` 在宽限期内继续下发专用 chain；`internal/pxe/task.go:673-692` `applyMenuItemDefault` 把模板的 `choose --default local` 改写成 `choose --default <installItem>`（一键装机免交互）。于是「装完重启」→ 菜单默认即安装 → 擦盘重装，与设计注释「装完后菜单默认项指向本地硬盘」直接矛盾。
- 影响面：`menu_default_test.go`、`install_test.go:93-105`、`safety_fixes_test.go` 一组断言建立在「必须改写为 install 默认」上，修法（consumed 后回落 local / consumed 即回收 chain / 缩短 grace）需连带调整断言。
- 处理：**未改代码**，等确认。台账 `GEN-RETRY` 阻塞列已记该缺陷（该行 V 部分另指已修的 consumed 跨重启丢失）。

### 取证受阻点（记录，勿重复踩）

- VMware UEFI Boot Manager 经 VNC 收不到 Enter：`enter` / `kp_enter` / `space` / `keydown enter + pause + keyup enter` 全部无效（画面同帧），而 `esc`、`down` 正常。故「从 Boot Manager 选 Windows Boot Manager 进系统」未完成；但启动项注册本身已由列表与 device path 截图 `p9w-07/p9w-10` 证明，Windows 装完可启动另有 P4 `b1-02..04`。
- `vncdo keydown ... pause ... keyup ...` 在本机易被 120s 前台等待转后台，不要串长 pause。

### 收尾

VM `k4-e2` 已 hard stop（`vmrun list` = 0），服务进程已停，67/69/8080/8081/2049/9443 无监听（仅一条 `TIME_WAIT` 到 5912），vmx 无 `bios.bootOrder`。

**台账**：`介质与通用项台账.csv` 四格置 V + 写证据与覆盖局限，`GEN-RETRY` 追加缺陷；备份 `.bak-p9c`。`capability-ledger.csv` 未动（GEN-* 不在该表）。

**下一步**：① 待确认是否修「重复装机」缺陷；② GEN-NET / GEN-LOCALE 若要覆盖 Windows/SUSE/Debian 族需另开抽样；③ `P10 旧待办归并`（#119）仍 pending。

## P10 缺陷修复 · 重复装机（B1）与 Windows 固件启动顺序（B2）

背景：P9-B 整机时实测「装完重启被擦盘重装」连续三遍。定位到两个设计相乘：`onceLocalGrace=30min` 宽限期内照发专用 chain，而备料时 `flipMenuDefaultToInstall` 已把菜单默认项改成安装项（`choose --default local` → `install`），重启后 3 秒倒计时自动开装。模板注释「装完后菜单默认项就是本地硬盘」与实现矛盾。

### B1 修法：用完成回执作为真信号，宽限期退回兜底

- `internal/pxe/boottarget.go` 新增 `installCompletedFor(macHex)`：取该 MAC **最新创建**的任务，`Stage==StageDone` 即视为已装完（`StageDone` 是 sticky 终态，回执 `ObserveByMAC` 写入且发生在目标机重启之前）。
- `bootfileFor` 的 chain 下发条件改为 `t.Once && t.Consumed && (installCompletedFor(mac) || since(ConsumedAt) >= onceLocalGrace)`，并补注释说明因果。
- 不改写函数 `flipMenuDefaultToInstall`：装机**失败**时的自动重试仍需菜单默认项为 install，要卡的只是「已装完」这一态。
- 单测 `internal/pxe/boot_once_done_test.go` 3 条：`TestBootOnce_InstallDone_StopsInstallChain`（**反向验证过**：把新条件短路成 false 后该用例必失败，报「装完回执到达后应改下发本地盘 chain，得到 …/boot/001122334455.ipxe」）、`TestBootOnce_NewerTaskNotDone_KeepsInstallChain`（同 MAC 新建重装任务不被旧 Done 误判）、`TestInstallCompletedFor_NoTaskIsFalse`。

### B2 修法：Windows 装完把 Boot Manager 提到固件顺序首位

- `internal/pxe/windows_install.go` 在 `:oobfw_boot_done` 之后、`receipt_done` 之前插入：
  `if /i "%OOBFW%"=="uefi" bcdedit /set {fwbootmgr} displayorder {bootmgr} /addfirst`，失败只打 WARN（BIOS 无 `{fwbootmgr}`，必然失败，不能阻断），随后 `bcdedit /enum {fwbootmgr}` 留痕。
- 单测 `internal/pxe/windows_fwbootmgr_test.go`：命令存在、限定 UEFI 分支、有失败告警、执行顺序在 `:oobfw_boot_done` 之后且早于回执。
- 产物核对：`boot/install.bat` 第 125-128 行为该三段，第 144 行为回执。

### 构建

`build.ps1` 三步通过：gencap 生成 30562 字节；`go test ./...` 全绿（`internal/pxe` 52.328s）；产物 `D:\test\_tools\bin\oob-m1-fixed.exe`。

### 整机复验（Win2019 UEFI，模板 122 / answer 121，00:0c:29:aa:bb:14）

时间线（`D:\test\stage3\p10_b1b2_evidence.txt` 为原始日志摘录）：

| 时间 | 事件 |
|---|---|
| 08:57:58 | chain `boot/000c29aabb14.ipxe` 分发（**全程仅此 1 次**），菜单随后下发 |
| 08:58:39→09:03:46 | prewpeinit → net_probe_ok → diskpart → wim_fetch(4.5GB) → dism → bcd_done → unattend_applied |
| 09:03:57 | 回执 receipt_done，`install done`（Redfish 仿真资产改启动失败 T-82，属预期） |
| 09:04:02 / 09:05:22 | 固件重启后仍做 PXE 请求（arch=7，ipxe=false），服务端**未再下发 chain** |
| 09:06 | 直接进 Windows 锁屏（`p10-02`），输 `abcd1234` 登录 Administrator 进桌面（`p10-04`） |
| 09:23 | 保留 `bios.bootOrder="ethernet0"` 再硬重启一次 → 仍直接进锁屏（`p10-20`），chain 计数不再增加 |

结论：旧的「连续三遍擦盘」循环消失；两次重启均未被 PXE 拉去重装。

### 未验证 / 存疑

- **B2 的 displayorder 未能直接读出**：VM 内 VNC 键盘无法稳定输入 `{ } | > $`（`vncdotool key` 只接受单字符，shift 组合会丢失导致 `/`→`?`、`"`→`'`），`bcdedit /enum {fwbootmgr}` 三次尝试均未取到输出。现有证据是「产物含该命令 + 单测断言位置 + 重启动行为（bootOrder 指向网络仍直进系统，且服务端在 arch=7 时不应答 → 固件顺位到 Windows）」。「Windows 在固件 BootOrder 中确为第一」未取得直读证据。
- **B6（装后 pnputil 复核 i40e 注入）未取到**：同一 VNC 输入限制，命令未能送出；驱动注入的 PE 侧链路证据仍以 P9-B 为准。
- 宽限期 30 分钟仍作为「回执丢失」兜底：若回执丢了且期间重启，理论上仍可能二次擦盘（已知取舍，未再收紧）。

### 环境收尾

VM `k4-e2` hard stop（`vmrun list` = 0），vmx 已删除 `bios.bootOrder`，服务进程已停，67/69/8080/8081/2049/9443 均无监听。

### 台账

`介质与通用项台账.csv`：`GEN-RETRY` 证据追加修复与两次重启复验、阻塞列改为「无（遗留宽限期兜底取舍）」；`GEN-WINDRV` 追加 B2 收尾与「pnputil 未复核」的未验证说明。备份 `.bak-p10`。

### 后续未做

- B3（Debian/SUSE 族覆盖）、B4（vmxnet3 驱动缺口正反例）仍 pending —— 各需一次整机，且当前 VM 内交互受限，建议下一轮连同 pnputil 复核一起做。

### P10 补：B2/B6 直读取证（离线，零改动）

绕过「VM 内 VNC 键盘打不出 { } | >」的死路，改为读盘：

1. **B2 —— 固件 BootOrder 直读**。解析关机后落盘的 `E:\test-vm\k4-e2\k4-e2.nvram`（UEFI 变量存储，字段布局 VendorGuid@-16 / Attributes@-12 / DataSize@-8 / NameSize@-4），`BootOrder` 第 1 项 = `Boot000C`，其 LoadOption description 为 **Windows Boot Manager**；Kylin×7、OOB-M1 Linux、debian、SCSI 盘、Internal Shell 依次排其后。`bcdedit /set {fwbootmgr} displayorder {bootmgr} /addfirst` 的效果得到直接确认。
2. **B6 —— 驱动注入的系统侧证据**。全盘扫 `k4-e2.vmdk`（14.1 GB，30 s）命中 `C:\Windows\INF\setupapi.offline.log` 的 `[Import Driver Package - X:\oobdrv\i40eb68.inf]` 段：`flq: Copying` 把 5 个文件全部复制进 `DriverStore\FileRepository\i40eb68.inf_amd64_8406997c003838b3\`，随后 `idb: Registered driver package ... with 'oem0.inf'` —— `oem0.inf` 就是 `pnputil /enum-drivers` 列出的 published name，功能等价且细节更多。日志中的 `Needed section [PciSriovSupported] ... 1313` 是 Intel i40e INF 引用 pci.inf 的标准告警，不是失败。

证据：`D:\test\stage3\p10_direct_evidence.md`（结论 + 原文摘录）、`p10_inject_offline_log.txt`（日志段落）。脚本：`D:\test\bmc-sim\nvram_parse.py` / `nvram_boot.py` / `vmdk_scan.py` / `vmdk_dump_log.py`。

采集全程只读：VM 未开机、服务未启动、未改任何产品代码。台账 `GEN-WINDRV` 阻塞列随之清空（余下只有 i40e/e1000e 硬件不匹配的覆盖缺口，转 B4）。

### P10 B3（上半）：Debian preseed 族的 GEN-LOCALE / GEN-NET 整机取证

方案：模板 137 / 方案 138，Debian 12.11（`30ca12a15cae`），auto_plain + UEFI，静态 192.168.17.143/24，
hostname `deb-gen`，locale zh_CN.UTF-8，keyboard cn，Asia/Shanghai，口令 `oob2345`（全小写，见下「VNC 输入」）。

**GEN-LOCALE 通过**：`locale -a` 含 `zh_CN.utf8`（真生成，不只是写变量）；`/etc/default/locale` = `LANG=zh_CN.UTF-8` + `LANGUAGE=zh_CN:zh`；`/etc/default/keyboard` = `XKBLAYOUT="us"`（产品既定：`cn` 非 d-i 的 xkb 布局名，映射为 US）；`timedatectl` = `Asia/Shanghai (CST, +0800)`、`RTC in local TZ: no`。

**GEN-NET 在 Debian 族不成立（新缺陷 B7-c）**：地址可用（`ens192 192.168.17.143/24`、`default via 192.168.17.1`），但落盘是 DHCP —— `/etc/network/interfaces` 写 `iface ens192 inet dhcp`，`/etc/resolv.conf` 为 `nameserver 192.168.17.1`（模板要 223.5.5.5），`interfaces.d` 与 `systemd/network` 皆空，`installer/syslog` 里 netcfg 无 static 记录。即 **.143 来自产品 DHCP 按准入表的保留分配**，preseed 的 `netcfg/get_ipaddress/netmask/gateway/nameservers` 与 `disable_autoconfig true` 没有落到目标系统。现场若无 DHCP 或 DHCP 不给保留地址，装完系统起不来网。待修点在 preseed 静态确认链路，修后需重跑一次 Debian 整机。

**顺带两个现象**
- **B7-a｜Debian auto_lvm（UEFI）分区不自动执行**：同一模板切 `auto_lvm` 后停在「将修改写入磁盘并配置 LVM 吗？」（seed 有 `partman-lvm/confirm`，缺 `confirm_nooverwrite`），答「是」后报「没有定义根文件系统」（`oob-plan-lvm` 配方未被采纳）。同盘同 ISO 切 `auto_plain` 一次通过 → LVM 分支独有。证据 `b3-deb-07.png` / `b3-deb-08.png`。
- **iPXE 传 initrd 偶发断链**：首次尝试传到 29.6/40.7 MB 时对端强关（`wsasend: ... forcibly closed by the remote host`），随后 DHCP 也不再响应；硬重启 VM 后同一文件一次传完。判为虚拟网卡一次性故障。

**额外收获（B1 族覆盖）**：Debian 装机后 `bios.bootOrder` 仍指网络，固件再次走 PXE，服务端按「已装完」不再下发 chain，固件顺位进硬盘 —— B1 的修复在 **preseed 族**同样成立（此前只验过 Windows 族）。

**VNC 输入限制（新增一条）**：`vncdo type` 输入含大写字母的口令（`Oob2345`）会导致登录失败（首字母大小写被吞），`keydown shift` + `key O` 组合也不可靠；改用全小写口令 `oob2345` 后登录一次成功。整机取证应默认使用纯小写/纯数字口令。

证据：`D:\test\stage3\p10_b3_debian_evidence.md`、`b3-deb-07/08/17/18/19/20/21/22.png`。

**B3 剩余**：SUSE（AutoYaST）族尚未取证；Debian 的 auto_lvm 与 static 两个缺陷未修（均需改产品资产，等确认）。

### P10 验收口径纠偏：PS-AL-B / PS-AL-U 降 U（2026-12-04）

**问题**：这两格的 V 是 2026-12-01/02 判的，证据原文写着「LVM 确认框选 Yes 才提交」——
即通过条件里含一次人工确认。当时把这条记进了「最近修改/阻塞问题」列当备注，状态照旧 V。

**为什么当时能过**：`AGENTS.md` 只有「真跑整机 + 证据非空」两条判据，没有一条要求零人工输入；
形式上满足，于是过。但同族其余 42 格的证据措辞全是「全程无交互」，说明真实口径就是零交互，
只有这两格破例，属于标准漂移。

**处置**（已执行）：
1. `AGENTS.md` 新增「验收判据：零交互」一节：V = 全程零人工输入；任一步需要人输入即判 U 并开缺陷；
   人工步骤不得只写成备注；复用旧证据须核对判据、环境组合与原文。
2. `capability-ledger.csv`：PS-AL-B / PS-AL-U 当前状态 `V → U`，阻塞列改为 B7-a 说明，
   保留原证据原文以便审计；顺带清洗了 ID 列被历史写回叠加出的多余引号。
3. 生成器与测试：`gencap` 重生成 `capabilities_ledger.json`（29466 字节，原 30562），
   `go test ./internal/pxe` 全绿（49.271s）。
4. `整机验证矩阵.md` 重生成：**34V/3U/7N → 38V/2U/4N**（脚本原来把所有非 V 都算成 N，已修）。

**新发现的台账数据问题（未修，待确认）**：`PS-AP-U` 行证据列被历史写回拆断，
「 ext4)，无 LVM；安装全程无交互…」这段落进了「阻塞问题」列。列数仍合规，但语义错位。

**判据细则**：`.user_skills/acceptance-evidence-gate`（新建），四道检查为交互计数、证据自证、
备注不得承载缺陷、同族一致性。

### P10 B7-a 修复与零交互整机复验：PS-AL-U 升 V（2026-12-04）

**缺陷**：Debian preseed 的 LVM 分支只写了 `d-i partman-lvm/confirm`，缺
`d-i partman-lvm/confirm_nooverwrite`。Debian 12 里「将修改写入磁盘并配置 LVM 吗？」由后者驱动，
所以每次 auto_lvm 装机必然停在确认框上等人工点「是」——这才是 PS-AL-B/U 历史上"必须点 Yes"的
真实原因，不是环境差异。此前 UEFI 复跑报的「没有定义根文件系统」是同一根因的下游表现。

**改动**（用户已授权）：
- `internal/pxe/profile_plan_render.go`：`len(plan.LVs) > 0` 分支补 `d-i partman-lvm/confirm_nooverwrite boolean true`，附注释。
- `internal/pxe/partition_mode_test.go`：`TestPreseed_CustomPlainLVM` 断言同步加该行。

**整机复验（k4-e2 / EFI / lsisas1068 / 32GB 空盘，模板 139 方案 140，auto_lvm+UEFI+static .143+zh_CN+cn）**：
- **零人工输入**：从 `vmrun start` 到 `deb-gen login:` 只做 VNC 截图，未发任何按键；确认框不再出现。
- `lsblk`：sda1 487M vfat /boot/efi、sda2 977M ext4 /boot、sda3 30.6G LVM2_member、vg0-swap 1.9G、vg0-root 28.6G ext4 /。
- `cmdline`：`root=/dev/mapper/vg0-root ro quiet`（真 LVM 启动）。
- 装完自动进 login，未二次 PXE（B1 在 preseed 族再次成立）。
- 服务端时间线：chain 10:58:29 → seed 10:59:20 → install done 11:01:56（T-82 仅 boot_override 回执失败，preseed 不依赖）。
- 证据：`D:\test\stage3\p10_b7a_evidence.md` + `b7-01..06.png`。

**台账**：PS-AL-U `U → V`（证据整段换为零交互原文，旧 k4-e4 证据保留作审计）；
PS-AL-B 保持 U（BIOS 组合未用修复版重跑）。矩阵重生成 → **39V / 1U / 4N**。
`gencap` 30494 字节，`build.ps1` 三步全绿（pxe 46.520s / web 34.117s）。

### P10 B7-c 修复与零交互整机复验（已修，2026-12-04）

`ip_mode=static` 未落盘到目标系统。根因三层，全部实证：

1. `templates.go` 的 `compositeImgargsNet` 在 `standalone`/`proxy` 固定拼 `ip=dhcp`，d-i 的 initrd
   先把 ens192 配成 DHCP，netcfg 见接口已配好就沿用 → 目标系统写 DHCP（`b7-06.png` cmdline `ip=dhcp`）。
2. d-i 的 initrd 用 ipconfig，`ip=` 第 7 段 `<autoconf>` 缺省 `on`，只写 4 段仍起 DHCP
   （`b7c-05.png`）→ 补 `:::off` 的 `compositeImgargsNetPreseedStatic`。
3. 决定性：即使 `:::off`，netcfg 仍在 preseed 加载**之前**跑完并写 DHCP
   （`b7c-29.png`：`Started DHCP client` → `Writing DHCP stanza for ens192`）。Debian 安装手册 B.4.3：
   用 `preseed/url` 从网络加载预置文件时网络预置通常不生效，官方解法是 `preseed/run` 执行 `kill-all-dhcp; netcfg`。

**改动（用户授权 A+B）**
- A：新增随包脚本 `boot/preseed-netcfg-rerun.sh`（`kill-all-dhcp` + `netcfg`），仅 `preseedStatic` 时在
  `install.go` 的 writes 登记为 `script`（走 PrepareInstall 清单，不手写文件）；seed 增
  `d-i preseed/run string <root>/boot/preseed-netcfg-rerun.sh`（root 由新增 `preseedHTTPRoot` 解析）；
  静态分支补 `d-i netcfg/choose_interface select auto`；`httpserver.go` 的 `mimeFor` 加 `.sh`。
- B（兜底）：late_command 改复合行，主机名回写 + 取 `/etc/network/interfaces` 中非 loopback 的 iface 名
  printf 覆写 interfaces / resolv.conf。首版 `grep -m1 ^iface` 命中 `iface lo inet loopback` 装出
  `iface lo inet static`（`b7c-32.png`，目标系统会没网），已改为 `grep ^iface | grep -v loopback | head -n1`
  并 `set --` 取第二字段。
- 单测：新增 `TestDebianPreseed_StaticNetworkFallbacks`；`TestPrepareInstall_PreseedStaticProfilePinsKernelIP`
  扩展静态断言与 DHCP 反例。`build.ps1` 全绿（pxe 69.263s / web 62.330s）。

**整机复验（k4-e2 / EFI / lsisas1068 / 32GB 空盘，模板 141 方案 142，auto_lvm+UEFI+static .143+zh_CN+cn）**
- **零人工输入**：`vmrun start` → `deb-gen login:` 全程只发 VNC 截图，未发任何按键，无任何交互框。
- A 生效（`b7c-36.png` syslog）：`13:15:12 Starting netcfg` → `ip addr add 192.168.17.143/24 ... dev ens192`
  → `ARPING 192.168.17.1` → `Gateway reachable on ens192` → `Writing static IPv4 stanza for ens192`
  → `preseed: successfully ran ".../boot/preseed-netcfg-rerun.sh"`。其前 13:15:10 的第 57 号 netcfg 仍写
  DHCP（preseed 加载前），随后被 A 覆写。
- 目标系统（`b7c-35.png`）：`auto lo / iface lo inet loopback` + `auto ens192 / iface ens192 inet static /
  address 192.168.17.143 / netmask 255.255.255.0 / gateway 192.168.17.1`；`nameserver 223.5.5.5`；
  `ens192 192.168.17.143/24`；`default via 192.168.17.1 dev ens192 onlink`。
- 重启持久（`b7c-37/38.png`）：重启后仍 .143 静态、默认路由在、`ping -c2 192.168.17.1` 0% 丢失
  → 真落盘，非 DHCP 租约假象。
- 证据：`D:\test\stage3\p10_b7c_evidence.md` + `b7c-33/35/36/37/38.png`、`b7c-29.png`、`b7c-32.png`。

**未做**：Ubuntu 老 preseed 同构缺陷未同步；B8 候选（重启后 per-MAC chain 丢失导致永久 404）已定性未立项。
（BIOS + static 组合已在下一节完成：PS-AL-B 升 V。）

**环境**：VM stop hard、vmx 已剔 bootOrder、服务已停，67/69/8080/8081/2049/9443 无监听。

### P10 PS-AL-B 修复后零交互整机复验：U → V（2026-12-04）

**组合**：VM k4-e2 切 `firmware="bios"`（备份 `k4-e2.vmx.bak-efi-20261204`，删除 nvram 重建 CMOS），
模板 145 / 方案 146，auto_lvm + BIOS + static .143 + locale en_US.UTF-8 + keyboard us + 无桌面 + oob2345，32GB 空盘。

**零交互**：`vmrun start` → `deb-gen login:` 只发 VNC 截图，未发任何按键，无任何交互框；
LVM 确认框未出现（B7-a 的 `confirm_nooverwrite` 修复在 BIOS 下同样有效）。install done 15:23:44。

**结果**
- `lsblk`：sda 32G / sda1 976M part /boot / sda2 31G part（PV）/ vg0-swap 1.9G / vg0-root 29.1G；
  `cmdline` = `root=/dev/mapper/vg0-root ro quiet`；BIOS 布局无 ESP，符合 BIOS 分支。
- `ls /sys/firmware` = `acpi dmi memmap`（无 efi）→ 确证 BIOS。
- `/etc/network/interfaces` 静态四元组正确、`resolv.conf` = 223.5.5.5、`ip route` default via 192.168.17.1。
- `locale` 全 en_US.UTF-8；reboot 后仍 .143、ping 网关 0% 丢失；装完自动进 login 未二次 PXE（B1 在 BIOS 分支成立）。
- 证据：`D:\test\stage3\p10_psalb_evidence.md` + `b7b-06..11.png`。

**台账**：PS-AL-B `U → V`，证据整段换为零交互原文（旧「确认框选 Yes」证据保留审计）；矩阵重生成。

### B7-d：BIOS 下非 en locale 必弹语言选择框（2026-12-04 发现，已按决策 D 修复并整机复验）

**现象**：Debian preseed + BIOS + `locale=zh_CN.UTF-8`（模板 143 / 方案 144）装机停在 d-i「Select a language」。
`/var/log/syslog`（`b7b-04.png`）：

```
15:18:42 localechooser: debian-installer/locale preselected to 'zh_CN.UTF-8' (seen: true)
15:18:42 localechooser: Preseeded locale ignored: unsupported language
```

preseed 本身加载成功（`successfully loaded preseed file` + `preseed/early_command` 拉取 repo key 均成功），
只是 locale 值被 localechooser 判定不支持 → 丢弃 → 语言框等人工选。根因是本次引导用的
`initrd-netboot.gz` 只带 en 语言数据，非 en 语言需在选定语言后从 mirror 下载 udeb，形成先有人选语言、才有语言包的循环。

**A+B 修法被实测证伪**：kernel 行补 `locale=zh_CN.UTF-8` + 补 `initrd=initrd.img`（两分支同形）后整机复验，
仍然弹框，syslog 同一条 `Preseeded locale ignored: unsupported language`（`b7d-10.png` / `b7d-12.png`）。
内核日志显示 `locale=zh_CN.UTF-8` 确实下发但被当未知参数透传；`initrd=initrd.img` 对 BIOS 分支的媒体判定无影响。
原因是 localechooser 读 preseed 的 `debian-installer/locale`，其优先级高于 kernel 行。

**决策 D（最终修法，已落码）**：引导层与目标层解耦。
1. `templates/install_menu_debian.txt` 两分支 kernel 行统一 `console=tty0 locale=@@LOCALE@@ initrd=initrd.img`；
2. `install.go` 的 `substVals["LOCALE"]` 恒为 `en_US.UTF-8`（不再读 profile locale）；
3. `profile_answer.go` 的 Debian preseed 写 `d-i debian-installer/locale string en_US.UTF-8`（不再写模板值）；
4. 目标系统语言改由 `preseed/late_command` 落地：`echo LANG=<locale> > /etc/default/locale` +
   `grep -q ^<locale> /etc/locale.gen || echo "<locale> UTF-8" >> /etc/locale.gen` + `locale-gen`（仅非 en 时追加）。

**整机复验（2026-12-04 18:36，BIOS + auto_lvm + static .143 + zh_CN + keyboard cn，模板 147 / 方案 148）**：
零交互（全程只发截图）从 `vmrun start` 到 `deb-gen login:`，语言框未出现，安装界面英文：
- `b7d-30.png` 已进「Select and install software 11%」；`b7d-31.png` 停在 `deb-gen login:`；
- `/etc/default/locale` = `LANG=zh_CN.UTF-8`，`locale` 全 `zh_CN.UTF-8`，`locale -a` 含 `zh_CN.utf8`（真生成）——`b7d-32/33.png`；
- `lsblk`：sda 32G / sda1 976M `/boot` / sda2 31G / vg0-swap 1.9G / vg0-root 29.1G `/`；cmdline `root=/dev/mapper/vg0-root ro quiet`；
  `ls /sys/firmware` = `acpi dmi memmap`（BIOS）；
- `ens192 192.168.17.143/24`，interfaces 静态四元组正确，`resolv.conf` = 223.5.5.5。
- 未做 reboot 复验：`type 'reboot'` 被运行环境判定为高风险重启拦截，按规则不重试；静态网络持久性沿用 B7-c/PS-AL-B 同段代码的已验证结论。
- 证据：`D:\test\stage3\p10_b7d_evidence.md`、`b7d-30..33.png`（含被证伪的 `b7d-10/12/20/22.png`）。

**口径**：`GEN-LOCALE` 维持 V，对象口径补注「引导界面恒 en，目标系统语言按模板由 late_command 落地」；
Ubuntu d-i preseed（`renderPreseedAnswer`）仍写模板 locale，其菜单模板本就写死 `locale=en_US.UTF-8`，未在本轮改动范围内。

**环境**：VM stop hard、vmx 已剔 bootOrder、服务已停、67/69/8080/8081/2049/9443 无 LISTENING。

### B3 收口：SUSE 族抽样完成 + 能力台账 V 行阻塞列口径清理（2026-12-04）

**一、SUSE（AutoYaST）族抽样，B3 关闭**

- 组合：openSUSE Leap 15.6 + AutoYaST + BIOS + auto_lvm + static 192.168.17.143 + locale zh_CN.UTF-8 + keyboard cn + Asia/Shanghai；模板 149 / 方案 150；VM `k4-e2` 32GB 空盘重建；介质 `iso/a74d4072e639`。
- 零交互：22:05:08 `vmrun start` → 22:07:41「正在安装包 34%」（中文界面）→ 22:13 第二阶段 61% → 22:17 停在 `suse-gen login:`，全程只发截图。
- GEN-NET：`eth0 UP 192.168.17.143/24`；`ifcfg-eth0` = `IPADDR='192.168.17.143/24'` + `BOOTPROTO='static'`；`resolv.conf` = 223.5.5.5。
- GEN-LOCALE：`localectl status` → `System Locale: LANG=zh_CN.UTF-8`、`VC Keymap: cn`；`/etc/locale.conf` = `LANG=zh_CN.UTF-8`；`/etc/vconsole.conf` = `KEYMAP=cn`；`timedatectl` → Asia/Shanghai (CST, +0800)。
- **口径注（勿误判）**：root 会话 `locale` 显示 `LANG=POSIX` 只有 `LC_CTYPE=zh_CN.UTF-8`，是 `/etc/sysconfig/language` 的 `ROOT_USES_LANG="ctype"`（SUSE 默认），不是落盘不一致。
- 顺带取证：sda1 96M `/boot` + sda2 28G PV → `vg0-root` 26G `/` + `vg0-swap` 2G；cmdline `root=/dev/mapper/vg0-root`；`/sys/firmware` = `acpi dmi memmap`（BIOS）。
- 非阻塞观察：启动日志两条 `kdump.service` FAILED（VMware + e1000e 常见），不影响装机与网络。
- 报告：`D:\test\stage3\p10_b3_suse_evidence.md`、`b3s-01..11.png`。

**二、能力台账（docs/capability-ledger.csv）V 行阻塞列口径清理**

扫描发现 6 行状态 V 但阻塞列自相矛盾（残留「缺 P4 整机证据」「待下一轮复跑确认」或把证据正文塞进阻塞列）：
AI-AP-B、AI-AP-U、AI-AL-B、AI-AL-U、AY-AD-B、WIN-CUSTOM-U。已全部改为与 V 自洽的「无（…见证据列）」，
**未改任何状态与证据内容**。清理后 40 个 V 行的阻塞列全部为「无」开头或空；备份 `.bak-blkclean-20261204`。
`build.ps1` 三步全绿（gencap 同步检查 → 全量测试 → 编译；pxe 42.006s / web 35.664s）。

### B4：WinPE 网卡驱动缺口正反例（2026-12-04，负例成立、正例卡在签名）

**做法**：k4-e2 改 UEFI + vmxnet3（备份 `.bak-b4`），建 answer 151/153 + batch 152（off）/154（custom vmxnet3）。

**负例（成立）**：`win_drivers_mode=off` + vmxnet3 网卡，PE 里 ipconfig 无任何适配器，
`NIC UNAVAILABLE: cannot reach install service`，`connectex: A socket operation was attempted to an unreachable network`，
`INSTALL FAILED - WinPE kept for manual recovery`。PE 内 `dir ...\drivers\vmx*.sys` 与 `e1i*.sys` 均「找不到文件」。
→ Win2019 的 vmxnet3 是 FOD 按需功能包，基础镜像与 PE 都不含，缺口真实存在。

**正例（未闭环）**：custom 注入本机导出的 `vmware-vmxnet3-1.8.17.0`（inf+sys+后补 cat），
`DrvLoad: 无法加载 X:\Windows\System32\vmxnet3.inf（错误 0xe000022f）`。
0xE000022F = 第三方 INF 无数字签名信息（缺有效 catalog）。本机 DriverStore 只导出 inf+sys 无 cat；
WinSxS 组件里的 inf/sys 与 DriverStore SHA256 一致；CatRoot 只有 FOD 清单 cat，改名后仍失败；
VMware Tools 的 windows.iso / winPreVista.iso 均不含 vmxnet3。

**顺带两个产品口径缺陷候选（未改代码，待拍板）**：
1. `driver_lib.go` 无 `.cat` 只 WARNING 不阻断入库，实测该包在 PE 里 drvload 必然失败 → 应升级为阻断。
2. `inf_models.go:643-651` 要求段主次版本与目标全等，`[vmxnet3.NTamd64.6.2]` 对 17763 被判「✗ 不适用」，
   而 Windows 段选择规则是取不高于目标的最高段（Win2019 实际用 6.2 段）→ 误报，会误导运维不勾选。

**环境**：VM stop hard、vmx 剔 bootOrder、服务停、67/69/8080/8081/2049/9443 无监听；VM 保持 UEFI+vmxnet3 便于续做。
报告：`D:\test\stage3\p10_b4_evidence.md`、`b4-01..11.png`。


### B4 顺带两缺陷：已修并现场复核（2026-12-04 晚）

用户「改吧」授权后落码，`build.ps1` 三步全绿（pxe 46.022s / web 28.097s，gencap 32861 字节，产物 `D:\test\_tools\bin\oob-m1-fixed.exe`）。

**缺陷 1：缺 .cat 不再放行**
- `driver_lib.go`：无 `.cat` 由 WARNING 升级为 `row.Problems`（文案「包内没有 .cat：缺签名目录，drvload/DISM 注入必然失败（0xE000022F）」），Valid 随之为 false。
- `winpe_drivers.go`：注入侧新增 `hasCat` 判定，缺 cat 整包跳过 + 点名告警。
- `templates/pxe_drivers.html`：结构阻断说明补「缺 .cat」与 0xE000022F。
- 单测：`TestDriverPackages_NoCatIsBlocked`、`TestCollectWinPEDrivers_SkipsPackageWithoutCat`；`DeterministicOrder` / `IncludesINFSourceFiles` / `WarnsOnMissingINFSourceFile` 三夹具补 `.cat`（夹具跟进，断言未弱化）。

**缺陷 2：INF 段版本判定改为向下兼容**
- `inf_models.go` `matchTarget`：由「主/次版本全等」改为 `cmpVersion` 取「不高于目标的最高段」，段高于目标才不适用；段低于目标记 Tier=precise + 说明「按 Windows 段选择规则向下兼容」。
- 单测：新增 `testINFWin8Seg`（仅 `NTamd64.6.2`）+ 表驱动用例「6.2 段对 Server 2019 → 适用」。

**现场复核（驱动库页 POST /pxe/drivers/list，新 exe 起服务后抓取）**
- `zz-tmp-nocat`（临时复制 inf+sys、无 cat）→ 结构阻断 + 上述 0xE000022F 文案；汇总「共 3 个包，其中 2 个结构完整可注入」。
- `vmware-vmxnet3-1.8.17.0`（INF 仅 `[vmxnet3.NTamd64.6.2]`）→ 由此前「✗ 不适用」变为「✓ 精确」+ ✓ 2019 (10.0.17763) + ✓ 10 (10.0.19041)。
- 复核后删除临时包、停服务、端口与 VM 已收尾（Total running VMs: 0，无 LISTENING）。

**新暴露的第三条缺口（未改，待拍板）**
上条 vmxnet3 包塞的是 FOD 清单 cat（非驱动 catalog），结构校验只查文件存在 → 页面判「结构完整」可注入，
但 PE 里 drvload 仍报 0xE000022F。即「有 .cat 文件 ≠ 签名覆盖本包」。
要真闭环需校验 cat 有效性（WinVerifyTrust / 解析 catalog 成员比对 INF 哈希），属新能力，非本轮范围。


### B4-②：cat 签名覆盖校验（已实现）与正例根因（2026-12-04 深夜）

**A. 产品能力：.cat 成员哈希覆盖校验**
- 依据：cat 是 PKCS#7 目录，成员以「文件哈希十六进制串」为名；drvload 校验的是「INF 的哈希是否在 cat 成员表里」。
- 实现：
  - `catalog_cover_windows.go`（//go:build windows）：`catalogCoversFile(cat, target)` 用 CryptCATAdminAcquireContext / CalcHashFromFileHandle / CryptCATOpen / CryptCATEnumerateMember 读成员表比对；读不出成员返回 `ok=false`（降级，不误判）。
  - `catalog_cover_other.go`：非 Windows 一律 `ok=false`，避免跨平台误判。
  - `catalog_cover.go`：`catalogCoverage(dir, cats, infs)` 汇总每个 INF 是否被任一 cat 覆盖，`determined` 表达「是否真的判过」。
  - 接入：`driver_lib.go` 结构校验（未覆盖 → Problems，含 0xE000022F）；`winpe_drivers.go` 注入侧（未覆盖 → 整包跳过 + 点名告警）；驱动库页文案同步。
- 单测：`TestCatalogCoverage_Cases`（5 组：全覆盖/分散/部分/全不覆盖/无法判定降级）、`TestDriverPackages_CatNotCoveringINFIsBlocked`、`TestCollectWinPEDrivers_SkipsCatNotCoveringINF`；`catalogCoversFileFn` 提供测试替身。
- 现场双向（新 exe + 驱动库页）：
  - 正确包 `vmware-vmxnet3-1.8.17.0`（cat 含 `6C41EE…`）→ 结构完整。
  - 反例 `zz-tmp-wrongcat`（用 i40e 的 cat 冒充）→ 结构阻断「包内 .cat 未覆盖 vmxnet3.inf（目录成员表里没有该 INF 的哈希），drvload/DISM 注入仍会失败（0xE000022F）」；汇总「共 3 个包，其中 2 个结构完整可注入」。
  - 注：最初用另一个 build 的 FOD cat 冒充，实测**也覆盖**同一 INF 哈希（同一 vmxnet3.inf 在不同 FOD 版本里哈希相同），说明判据只能识别「完全不覆盖」，不能识别「覆盖但签名不合规」。
- `build.ps1` 全绿（pxe 34.193s / web cached），产物 `D:\test\_tools\bin\oob-m1-fixed.exe`。

**B. B4 正例仍未闭环，根因已精确定位（三重）**
1. 0xE000022F 官方释义 = 「The third-party INF does not contain digital signature information」/ `!!!sig: Driver package failed signature verification`（Microsoft Learn 论坛与 Q&A 原文）。
2. 本机 FOD 的 `vmxnet3.inf` **没有 `CatalogFile=` 指令**（只 `Provider=%MSFT%`、`DriverVer=01/01/2009, 1.8.17.0`）。SetupAPI 驱动签名入口依赖该指令判定「INF 是否声明了签名目录」。
3. 即使替它补上 `CatalogFile=vmxnet3.cat`，INF 内容一变哈希就变，cat 成员表里就不再包含该哈希 —— 又回到未覆盖。而 FOD cat 本身是「Windows 组件包清单」签名，EKU 也不是驱动发布验证所需的那一类。
→ 结论：从本机 DriverStore 导出的 FOD 驱动**在原理上**就不可能通过 drvload。要闭环正例必须拿到 VMware 官方/WHQL 签名的完整驱动包（自带 CatalogFile 且 cat 由驱动发布证书签名）。

**C. 附带产品动作**
`windows_install.go` 在 drvload 前加 `net start cryptsvc >nul 2>&1`（WinPE 默认不拉 cryptsvc，属防御性动作）。2026-12-04 实测该步不解决 0xE000022F，已在代码注释里写明，避免被当成结论。

**D. 环境**
VM stop hard（保持 UEFI+vmxnet3 + 空盘），服务停，67/69/8080/8081/2049/9443 无监听，`Total running VMs: 0`。证据图 `b4c-01.png`（首轮 drvload 失败）、`b4c-05.png`（加 cryptsvc 后仍失败）。

## 2026-12-05 P10 B4 收尾：正例闭环 + 四个产品缺口清账

### 1. 卷清单口径与 dism 不一致（已修）
- 现象：`/English` 让 dism 输出变英文，但 `OOBMATCH` 仍为 0。
- 根因：产品 `WIMVolume.Name` 取 WIM XML 的 `<NAME>`（`Windows Server 2019 SERVERSTANDARDCORE`），WinPE 里 dism 的 `Name` 是 `<DISPLAYNAME>`（`Windows Server 2019 Standard`），永不相等。实测真实 Win2019 介质 XML **没有 DISPLAYNAME**，所以真正生效的是 name→index 换算。
- 修法：`wimvol.go` 改 DisplayName 优先、Name 回退；新增 `winImageIndexByName(sha12,name)`（唯一命中才换算）；`install.go` name 模式先换算、命中改走 index 模式，未命中追加 warning；单测 `TestParseWIMVolumesXML_DisplayNamePreferred`、`TestWinImageIndexByName`。
- 现场：模板 157 原名 `...SERVERSTANDARDDESKTOPEXPERIENCE` 在清单里不存在（配置错），改 `Windows Server 2019 SERVERSTANDARD` 后 `install.bat` 直接 `dism /apply-image ... /index:2`。

### 2. OOBE 语言页（已修，根因 T-79）
- 现象：首启停在「你好 / 选择区域语言键盘」页，破坏零交互。
- 链路：应答缺 `Microsoft-Windows-International-Core` → 模板加 `locale` 后 prepare 报 T-79 → T-79 真因是 windows 分支 locale 枚举只收 `zh_CN.UTF-8`/`en_US.UTF-8`，模板写的 `zh_CN` 被白名单拒。
- 修法：模板写 `zh_CN.UTF-8`（白名单值），产物带 `InputLocale=0804:00000804`、`SystemLocale/UILanguage/UserLocale=zh-CN`；复测语言页不再出现。

### 3. T-141：Windows 产品密钥改为必填（用户拍板）
- 依据：DISM 路线不含 windowsPE pass，不带密钥首启必停密钥页；跳过该页会留半 OOBE（能设口令但登不进去）；`Shell-Setup\ProductKey` 在 Server 2019 判应答无效（0x80220006），只能 `dism /image:C:\ /Set-ProductKey`。
- 实现：`errors.go` 新增 `T-141`；`texts.go` 中文文案；`install.go` Windows 目标缺 key 即 fail-closed；`_pxe_os_fields.html` 加「产品密钥（Windows，必填）」；`app.js` 加第 5 条校验（必填 + 25 位）；`install_test.go` 新增 `TestPrepareInstall_WindowsProductKeyRequired`、11 处夹具补 key；`handler_pxecfg_v4_test.go` 契约加 `product_key`；build.ps1 三步绿。
- 现场：目标系统 `slmgr.vbs -dlv` = `Windows(R), ServerStandard edition` / `产品密钥渠道：Volume:GVLK` / `部分产品密钥：J464C`。
- 口径：此字段是安装密钥，不是激活密钥。GVLK 只让 dism 认出 Standard 版并跳过密钥页；系统装完仍是「未激活」（slmgr 显示「通知」），激活要连内网 KMS，或改填 MAK/零售密钥。页面标签已改「产品密钥（Windows 安装密钥，必填）」，提示里写明「不代表激活」。

### 4. B4 正反例（已闭环）
- 负例（FOD 版 vmxnet3，无 CatalogFile）：PE 内 `ipconfig` 无适配器，两次探测 120s+180s 超时，`NIC UNAVAILABLE` + `INSTALL FAILED`；PE 内无 `vmx*.sys`/`e1i*.sys` —— Win2019 的 vmxnet3 属按需功能包，缺口真实。
- 正例（WHQL 1.9.21.0，Catalog GUID `df25d036-4580-4be2-bfc6-6265997c78ac`）：INF 带 `CatalogFile = vmxnet3.cat`、签名 `CN=Microsoft Windows Hardware Compatibility Publisher`、INF SHA1 = cat 成员[0]；PE 内 DrvLoad 成功、`Ethernet0 = 192.168.17.144`、`NIC reachable`，随后 wim_fetch/dism/bcd/unattend/receipt 全通。
- 三重根因：FOD inf 无 `CatalogFile=`；补行会改哈希导致 cat 不覆盖；FOD cat 是组件包清单签名、EKU 不合规 —— 必须换官方 WHQL 包。
- 产品动作：缺 .cat 升为结构阻断；INF 段版本向下兼容（`[vmxnet3.NTamd64.6.2]` 对 17763 判 ✓ 精确）；新增 cat 成员哈希覆盖校验（`catalog_cover_windows.go`）。

### 5. 整机零交互最终结论
四轮装机均「装完停在锁屏，全程 0 次输入、无语言页、无密钥页」：01:46 / 01:57 / 02:12 / 03:00。最终轮用模板口令 `abcd1234` 一次登录进桌面，`hostname=WINPE-B4`、`ver=10.0.17763.379`、`ipconfig` Ethernet0 `192.168.17.144/24`、网关 `192.168.17.1`，vmxnet3 在目标系统同样生效。

> 记录一个测试方法学坑：vncdo 在 VMware VNC 上发不出大写字母与多数特殊字符（`Oob!2345`/`Oob12345` 因此一直「密码不正确」；另有 `:`→`;`、`|`→`\`、`%` 丢失、`\`→空格、`key backspace` 必须写 `bsp`）。凡需在目标系统键盘输入的验证，口令一律纯小写字母+数字。

### 6. 环境事故（已处理）
D 盘被回收站 55GB 旧 vmdk 占满且中权限删不掉（UAC 提权被拒），一次装机在 wim_fetch 阶段失败。处置：测试运行目录整体迁到 `E:\test-run`（exe / db / key / data / 日志 / cookie），VM 磁盘迁到 `E:\test-vm\k4-e2\k4-e2.vmdk`，截图改存 `E:\test-evidence`。迁移坑：DB 与 `oob-m1.key` 都在 **exe 同目录**，只拷 db 会导致资产密码解不开、prepare 报 T-12。

### 7. 证据
`D:\test\stage3\p10_b4_evidence.md`（七~十二节）、`E:\test-evidence\b4n-01..11.png`。

### 2026-12-05 收尾三件

1. **驱动库清理**：删除无签名的 FOD 包 `vmware-vmxnet3-1.8.17.0`（drvload 必失败 0xE000022F，留着只会被误选）。现驱动库只剩 `intel-i40e-x722-1.16.202.6` 与 WHQL `vmware-vmxnet3-1.9.21.0`。
2. **Windows 缺 locale 告警**：`install.go` 在解析 Windows profile 后检查 `Locale`，为空时追加 `warningWinLocaleMissing`（非阻断）。文案说明「应答不会带 International-Core 段，首启会停在 OOBE 语言页要求人工选择」。单测 `TestPrepareInstall_WindowsLocaleWarning`（缺 locale 告警 / 有 locale 不告警）。
3. **测试脚本补齐**：`D:\test\bmc-sim\b4_win_tpl.ps1` 的 ansBody 补 `product_key`（默认 GVLK）与 `win_admin_password`（默认 abcd1234，纯小写数字以适配 vncdo），`locale` 由 `zh_CN` 改为白名单值 `zh_CN.UTF-8`；新增 `-ProductKey` / `-AdminPwd` 参数。

构建：`build.ps1` 三步全绿（pxe 54.3s / web 49.9s）。

---

## 2026-12-05 带外 IPMI 仿真联调：FRU 修复 + 电源状态查询

**背景**：无真实 BMC（BMC 网段 192.168.17.241–254 全部不可达），按用户决定改走仿真验证——自实现 IPMI 2.0 仿真 BMC，用 pyghmi（OpenStack Ironic 使用的成熟实现）作独立客户端交叉比对。

**已通过（仿真验证，非整机 V）**
- 会话：RMCP+ / RAKP1-4 / HMAC-SHA1-96 / AES-CBC-128 双向可达
- 电源：on / off / cycle 全部成功，状态随之翻转
- 电源状态查询：新增后 off→关机、on→开机，与 pyghmi 一致
- 传感器：CPU 42℃ / 进风 24℃ / 电源模块，3 条读数与 pyghmi 一致
- FRU：厂商 / 产品 / 型号 / 版本 / 序列号 / 资产标签 / 文件 ID，7 字段与 pyghmi 逐项一致

**修复的产品缺陷（FRU 解析，P0）**
1. `internal/ipmi/rmcp.go` `FRU()`：Common Header 的「区起始位置（8 字节单位）」被当作「区长度」→ 产品区偏移算错。改为 `boardOff = common[3]*8`、`productOff = common[4]*8`，并新增 `readFRUArea()` 按区长度分块读完（原单次 32 字节会截断字段）。
2. `internal/ipmi/fru.go`：产品区字段起点由 `area[1]` 改为 `area[3]`（跳过区长度 + 语言码）；板卡区起点由 4 改为 6（跳过 3 字节生产日期）。
3. 同上：原按「类型码查表」识别字段，但 FRU 字段是固定顺序、类型码恒为 `0xC0|len` → 永远匹配不上；改为 `parseOrderedArea` 顺序回填，`0xC1` 作区结束、`0x00` 作填充。
4. 新增 `internal/ipmi/fru_test.go`（6 用例）。

**新增能力**
- `Client.PowerStatus()`：Get Chassis Status（NetFn 0x00 Cmd 0x01），解析 bit0
- `Service.Power(id, "status")` + `PowerResult.PowerState`
- 页面电源区「查询电源状态」按钮 + 结果展示（`ipmi_console.html` / `ipmi_result.html`）
- 单测：`TestParseChassisStatus`、service status 分支、handler status 渲染

**仿真器侧修正（不计入产品缺陷）**
- `Get SDR Repository Info` 记录数放错字节（第 9/10 应为第 2/3），导致产品按规范只读到 `Count=1`、只显示第一条传感器。改为规范布局后产品读出 3 条。

**构建**：`build.ps1` 三步全绿（gencap → 全量 go test → 编译 `D:\test\_tools\bin\oob-m1-fixed.exe`）。

**未做**：SOL（仿真器未实现 Activate Payload）、Hdd 启动覆盖、Redfish 公开样本对拍、Win2022/UOS 进矩阵。

证据：`D:\test\stage3\p10_oob_ipmi_sim_evidence.md`

### 2026-12-05（续）IPMI SOL 与 Hdd 启动

**SOL（仿真器补齐，产品代码未改）**
- 仿真器实现 Activate/Deactivate Payload（NetFn 0x06 Cmd 0x48/0x49）、SOL 出站包序列、入站 ACK+回显。
- 两个关键点：Activate 响应第 5/6 字节必须回最大出站字符数（小端 256），否则 pyghmi 客户端每次只发 1 字节；banner 需延迟 0.8s，等客户端挂上 SOL 回调。
- 产品侧 SSE 收到 banner / `help` 响应 / `hello` 回显；pyghmi Console 独立验证同结果。

**Hdd 启动覆盖（产品新增能力）**
- 新增 `BootDevOnce` 接口（SetBootDevOnce / BootDev 读回），与既有 `BootDevSetter` 并列，老实现零改动。
- realClient：Set/Get System Boot Options Param #5，PXE=selector1（0x04）、硬盘=selector2（0x08），一次性（persistent=0）。
- `Service.SetBootHddOnce` 下发后读回确认，读回不是 hdd 判 T-58。
- 端点 `POST /assets/:id/ipmi/boot/hdd`；页面电源区「下次硬盘启动」按钮。
- 单测：selector/名称映射、成功、BMC 拒绝、读回不一致、能力未就绪、页面渲染。
- 联调：产品下发并读回成功；pyghmi `get_bootdev` 独立读到 `hd`（交叉一致）。

构建：三步全绿；`D:\test\_tools\bin\oob-m1-fixed.exe` 28892672 字节。

证据：`D:\test\stage3\p10_oob_ipmi_sim_evidence.md`（4.4 / 4.5 / 5 节）

### 2026-12-05（续）Redfish 公开样本对拍

**做法**：DMTF 官方 `Redfish-Mockup-Server` 的 `public-rackmount1` 样本集（Redfish 1.15.0，1 System / 1 Chassis / 1 Manager），用 `httptest` 挂成只读 BMC（`/redfish/v1/<path>` → `<root>/<path>/index.json`，非 GET 一律 204），让产品 `realClient` 真实走 HTTP 去读；新增 `internal/redfish/mockup_compat_test.go`，未设 `REDFISH_MOCKUP_DIR` 自动 Skip。

**对拍结果（10 项全过）**：Discover（1.15.0、Systems/Chassis/Managers 全展开、vendor 留空走默认 Profile）、Power（回读 On）、Thermal（3 条：CPU1 41℃、Intake 25℃、CPU2 空读数降级 na）、Inventory（2 条带 Model/Serial）、Logs（2 条 Critical）、VMediaList（2 条引用集合正确展开）、Insert/Eject、BootOnce(Hdd)、FirmwareInventory（修后 3 条 Name/Version 全非空）。不可对拍：Session 认证（静态样本无建会话端点）。

**修掉的缺陷**：`realClient.FirmwareInventory()` 不展开纯引用集合 → 只回 3 个空壳 ID。照 VirtualMedia 做法新增 `MembersRefOnly` / `MemberRefs` / `refOnly`（`profile.go`），逐成员展开（上限 16、单个失败跳过、`/redfish/v1/` 前缀校验）。修后 `Contoso BMC Firmware` / `1.45.455b66-rev4` / OK 全部读出。

**口径**：对拍属「协议兼容性验证」，不构成带外 V（无真实 BMC），台账不写 V。

结果 JSON：`D:\test\stage3\redfish_mockup_compat.json`；样本副本：`D:\test\redfish-mockup\Redfish-Mockup-Server-main\public-rackmount1\`。

### 2026-12-05（续）Windows Server 2022 + UOS 20 进整机矩阵

**Win2022（WIN-AUTO-U-22，UEFI + auto + 有驱动）**
- 介质：`zh-cn_windows_server_2022_updated_sep_2023_x64_dvd_892eeda9.iso`（5.15GB，sha12 `4312c2086b38`），网页导入 334 秒（5,525,116,928 字节）→ 落 `pxe-assets/iso/4312c2086b38/`；install.wim 4 卷，取 index 2 `Windows Server 2022 SERVERSTANDARD`。
- 模板 161 / 方案 164（answer 161 + `win_drivers_mode=all`），product_key 用 2022 GVLK `VDYBN-27WPP-V4HQT-9VMD4-VMK7H`，口令 abcd1234。
- 第一轮失败：WinPE 里 vmxnet3 没驱动 →「Windows IP 配置」为空、卡在 NIC probe（b5-06.png）。改 all 后注入 8 个驱动文件、`vmware-vmxnet3-1.9.21.0 ✓ 精确`。
- 第二轮时间线：09:41:21 diskpart_done → 09:43:18 install.wim 4,733,634,011 字节交付（113 秒）→ dism 10.0.20348.681 → 09:47:34 receipt_done → 自重启 → 09:49 零交互停在 Server 2022 锁屏（b5-09.png）→ 口令登录进桌面（b5-11.png）。
- 已知：装完置启动顺序报 `boot_override_failed code=T-82`（Redfish 资产 3 不可达），机器重启后仍从硬盘正常起。

**UOS 20（KS7-AP-U-UOS，kickstart + auto_plain + UEFI + ukui）**
- 介质：`uniontechos-server-20-1050a-amd64.iso`（8.17GB，sha12 `75b04da99df9`），网页导入 710 秒（8,771,338,240 字节，校验 50.5s、解包 12s），双仓 BaseOS + AppStream 平级解包。
- 模板 165 / 方案 166（`target_os=uos`、`desktop=ukui`、`partition_mode=auto_plain`、dhcp、root 口令 Oob2345）。
- 全自动：ipxe → anaconda 图形进度下载 1536 个 RPM 包 → 装包 → 10:24:58 install done → 重启 → 18:26 零交互到 DDE 图形登录界面（uos-01.png）→ root/Oob2345 登录进 DDE 桌面（uos-03.png）。
- 已知：同样 T-82（无真实 BMC 置不了启动顺序）。

**台账/矩阵**：`capability-ledger.csv` 新增 `WIN-AUTO-U-22`、`KS7-AP-U-UOS` 两行（均为 V，证据列写明 T-82 已知项），`整机验证矩阵.md` 重生成：46 格 / 42 V / 0 U / 4 N。备份 `capability-ledger.csv.bak-b5-20261205`。

**未做**：Windows 2022 的 BIOS/custom 格；UOS 的 auto_lvm/advanced/BIOS 格；登录后桌面内的版本号文本截图（cmd 被服务器管理器遮住，仅存锁屏与桌面两张图）。
