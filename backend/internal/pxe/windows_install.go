package pxe

// windows_install.go —— Windows 装机的介质侧产物：diskpart 分区脚本与 WinPE 引导批处理。
//
// 设计取舍（与 profile_answer.go 的首次启动应答配套）：
//   - 分区由 install.bat 调 diskpart 预先分区：只有先有可写盘，才能把 install.wim
//     下载到目标盘，再由 DISM apply-image 落盘；
//   - UEFI 与 BIOS 各一套 diskpart 脚本：UEFI 建 EFI+MSR+系统分区（GPT），
//     BIOS 建单主分区（MBR，标记 active）；
//   - 两套 diskpart 脚本都以固定文件名注入 WinPE 的 X:\Windows\System32\，由 install.bat 按
//     固件探测结果选择，菜单里不需要再做分支；
//   - install.wim 走 HTTP 下载到目标盘 C:\sources\，下载后比对字节数，绝不把 4.85 GB
//     安装源塞进内存盘（8 GB 目标机会 OOM）；
//   - 镜像选卷在 install.bat 内完成：index 模式直接 /index:<N>；name 模式先用
//     dism /get-wiminfo 解析索引/名称配对，按名称精确匹配，找不到或重名歧义都
//     不 apply，打印可用卷清单后留在 WinPE 排查。

import (
	"path/filepath"
	"strconv"
	"strings"
)

// windowsFirmwares 是 Windows 装机支持的两类固件；渲染产物与菜单注入按此顺序排列。
var windowsFirmwares = []string{"uefi", "bios"}

// planFirmware 返回 Windows 方案「实际会被执行」的固件：与 install.bat 的
// `set "OOBFW=<plan>"` 同口径——只有明确 uefi 才走 UEFI，其余（空/未知/大小写
// 变体）一律按 bios，避免备料校验、渲染与运行期三处口径不一致。
func planFirmware(pc profileConfig) Firmware {
	if fw := Firmware(strings.ToLower(strings.TrimSpace(string(pc.Firmware)))); fw == FirmwareUEFI {
		return FirmwareUEFI
	}
	return FirmwareBIOS
}

// windowsDiskpartStub 是「该固件在当前组合下未实现」时写到 boot/ 的占位脚本：
// 菜单只注入计划固件那一份，所以它不会被 WinPE 取用；保留落盘只是为了 boot/
// 目录里两份文件名始终齐全（install.bat 的 OOBFW 来自计划，永不读取另一份）。
var windowsDiskpartStub = []byte("select disk 0\r\nlist disk\r\nexit\r\n")

// install.wim 在目标机上的落点：目标盘本地目录（install.bat 下载到此处），
// 不放进 X: 内存盘。
const (
	winLocalWIMDir  = `C:\sources`
	winLocalWIMPath = winLocalWIMDir + `\install.wim`
	// winDefaultSourceRel 是 win_source_path 缺省时的介质内相对路径。
	winDefaultSourceRel = "sources/install.wim"
	// winFetchExeName 是注入 WinPE 的自带下载器文件名（产物 boot/oob-fetch.exe）。
	winFetchExeName = "oob-fetch.exe"
	// winPEExtraDir 是 wimboot 额外 initrd 在 WinPE 里的落点（实测为
	// X:\Windows\System32\），WinPE 内一切自研产物都从这里取。
	winPEExtraDir = `X:\Windows\System32\`
)

// windowsInstallWIMRel 返回安装源相对 HTTP 根的路径 `iso/<sha12>/<rel>`。
// rel 为介质目录内相对 WIM 路径（win_source_path），空值回退 sources/install.wim。
// sha12 非法时返回空串，由调用方报缺安装源。
func windowsInstallWIMRel(sha12, rel string) string {
	if !validISOSha12(sha12) {
		return ""
	}
	if rel == "" {
		rel = winDefaultSourceRel
	}
	return "iso/" + sha12 + "/" + rel
}

// renderWindowsDiskpart 生成给定固件的 diskpart 脚本（CRLF，diskpart 逐行执行）。
// auto 模式：UEFI 三区 / BIOS 单区；custom 模式 UEFI 出 ESP+MSR+自定义分区，
// BIOS 出 MBR 主分区（首个 active，最多 4 个）。
func renderWindowsDiskpart(c profileConfig, firmware string) []byte {
	fw := Firmware(firmware)
	if fw != FirmwareBIOS && fw != FirmwareUEFI {
		return nil
	}
	plan, err := BuildPartitionPlan(c, FamilyWindows, fw)
	if err != nil {
		// 能力表决定该组合不可实现/未实现时，调用方必须先报错；这里不猜几何。
		return nil
	}
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\r\n") }
	line("select disk 0")
	line("clean")
	if fw == FirmwareBIOS {
		line("convert mbr")
	}
	if fw == FirmwareUEFI {
		line("convert gpt")
	}
	custom := c.WinPartitionMode == "custom" && len(c.WinPartitions) > 0
	winIdx := 0
	for _, p := range plan.Partitions {
		switch p.Role {
		case RoleESP:
			line("create partition efi size=" + strconv.Itoa(p.SizeMB))
			line("format fs=fat32 quick")
			// ESP 必须分配盘符：UEFI 下 bcdboot 要用 /s <ESP> 显式指定引导分区。
			line("assign letter=S")
		case RoleMSR:
			line("create partition msr size=" + strconv.Itoa(p.SizeMB))
		case RolePrimary, RoleRecovery:
			if p.SizeMB > 0 {
				line("create partition primary size=" + strconv.Itoa(p.SizeMB))
			} else {
				line("create partition primary")
			}
			if p.Role == RoleRecovery {
				winIdx++
				line("set id=27")
				continue
			}
			if fw == FirmwareBIOS && len(p.Flags) > 0 && p.Flags[0] == "active" {
				line("active")
			}
			fs := "ntfs"
			if strings.EqualFold(p.FS, "fat32") {
				fs = "fat32"
			}
			format := "format fs=" + fs + " quick"
			label := "Windows"
			letter := "C"
			if custom && winIdx < len(c.WinPartitions) {
				if c.WinPartitions[winIdx].Label != "" {
					label = c.WinPartitions[winIdx].Label
				}
				if c.WinPartitions[winIdx].Letter != "" {
					letter = c.WinPartitions[winIdx].Letter
				}
			}
			if label != "" {
				format += " label=\"" + label + "\""
			}
			line(format)
			if letter != "" {
				line("assign letter=" + letter)
			}
			winIdx++
		}
	}
	line("exit")
	return []byte(b.String())
}

// renderWindowsInstallBAT 生成 WinPE 引导批处理：探测固件 → 选应答/分区脚本 →
// diskpart → 下载 install.wim 到 C:\sources → 校验字节数 → DISM apply-image 落盘 →
// bcdboot 写引导。
// wimURL 由调用方用 baseURL + WIM 相对路径拼好；wimBytes 为 0 时不校验大小。
// imageMode/imageKey 决定选卷："index" 按序号（空回退 1）；"name" 在 WinPE 内
// get-wiminfo 按镜像名解析索引，找不到或重名歧义都不 apply。
func renderWindowsInstallBAT(wimURL string, wimBytes int64, imageMode, imageKey string) []byte {
	return renderWindowsInstallBATDrivers(wimURL, wimBytes, imageMode, imageKey, nil, "", "", "", "")
}

// renderWindowsInstallBATDrivers 是带 WinPE 驱动注入的版本：drivers 为已铺到
// WinPE 的 X:\Windows\System32\ 的驱动文件（含 .inf/.sys/.cat），.inf 在 wpeinit
// 之前逐个 drvload，整包在 install.wim 落盘后再用 dism 注入目标系统。
// 空 drivers 时输出与 renderWindowsInstallBAT 完全一致（零回归）。
// mac / installURL 非空时，在重启前追加一次「装机完成」回执（与 Linux 应答族同一端点
// /pxe/install/done?mac=），Windows 的完成信号只能在这里拿到 —— WinPE 装完即重启，
// 没有应答文件可挂 %post。回执失败只回显，不阻断重启。
// productKey 非空时在落盘后用 dism /Set-ProductKey 把安装密钥写进离线镜像：镜像是
// 发布版 install.wim，不带密钥时首启 OOBE 必定停在「现在该输入产品密钥了」，跳过
// 这一页会让系统留在半 OOBE 状态（2026-12-03 实测：能设口令但登不进去）。
// firmware 是计划声明的固件（bios/uefi，空或未知按 bios）：决定分区脚本、应答选择
// 与 bcdboot 分支。WinPE 里没有可靠的运行期固件判据（详见函数内注释），不能用探测值。
func renderWindowsInstallBATDrivers(wimURL string, wimBytes int64, imageMode, imageKey string, drivers []winPEDriverFile, mac, installURL, productKey, firmware string) []byte {
	var b strings.Builder
	line := func(s string) { b.WriteString(s + "\r\n") }
	line("@echo off")
	// name 模式需要在 for/f 状态机内回写 OOBIDX/OOBMATCH/OOBPICK，必须开延迟扩展。
	line("setlocal enabledelayedexpansion")
	// wimboot 把菜单里的每一条额外 initrd 原样铺在 WinPE 的 X:\Windows\System32\
	// （initrd 的目标名就是文件全名，不带子目录；实测 X:\ 根下没有这些文件），
	// 因此 WinPE 内一切自研产物的路径都用 winPEExtraDir + 文件名。
	// 探测地址：从 install.wim 的 URL 推回同一服务的 boot/install.bat，
	// 用来做「到底能不能连到装机服务」的实证探测。
	probeURL := wimURL
	serviceBase := ""
	if i := strings.Index(wimURL, "/iso/"); i > 0 {
		probeURL = wimURL[:i] + "/boot/install.bat"
		serviceBase = wimURL[:i]
	}
	// 阶段上报（见 winpe_stage.go）：每到一个关键节点回打一次 GET，服务端只看日志
	// 与 winpe-logs/<mac>.log。没有 mac 或推不出服务根地址时整段不生成（零回归）。
	macHex := macKey(mac)
	stageEnabled := macHex != "" && serviceBase != ""
	stage := func(name string) {
		if stageEnabled {
			line("call :stage " + name)
		}
	}
	if stageEnabled {
		line("echo === OOB-M1 stage prober armed (reports once network is up) ===")
	}
	// 驱动必须在 wpeinit 之前加载：wpeinit 负责初始化网络栈，网卡驱动后到只会拿到空适配器。
	if len(drivers) > 0 {
		line("echo === OOB-M1 WinPE DRIVER LOAD START ===")
		// drvload 校验第三方 INF 的 catalog 依赖加密服务；WinPE 默认不主动拉起 cryptsvc，
		// 这里显式启动一次（失败静默）。2026-12-04 实测该步不足以解决 0xE000022F，
		// 真正原因是签名 EKU（FOD 包清单签名不满足驱动发布验证），保留为防御性动作。
		line("net start cryptsvc >nul 2>&1")
		for _, f := range drivers {
			if !strings.EqualFold(filepath.Ext(f.Name), ".inf") {
				continue
			}
			line("drvload " + winPEExtraDir + f.Name)
			line("if errorlevel 1 echo === OOB-M1 drvload FAILED: " + f.Name + " ===")
		}
		line("echo === OOB-M1 WinPE DRIVER LOAD END ===")
	}
	// wpeinit 之前网络栈还没起来，此刻同步上报只会白等；改为拉一个后台探针：
	// 它自己等网络通，然后打 prewpeinit 标记并回传那一刻的 wpeinit.log。
	// wpeinit 返回后正常路径继续往下走，探针已自行退出。
	if stageEnabled {
		stageURL := serviceBase + winpeStagePath + "?mac=" + macHex + "&stage=prewpeinit"
		logURL := serviceBase + winpeLogPath + "?mac=" + macHex + "&name=wpeinit.log"
		line("start \"oobstage\" /b " + winPEExtraDir + winFetchExeName + " waitstage \"" + stageURL + "\" \"" + logURL + "\" \"X:\\Windows\\System32\\wpeinit.log\"")
	}
	line("echo === OOB-M1 wpeutil initializenetwork (detached) ===")
	// 网络初始化拆成「后台发起 + 前台有上限等待」。实测本环境里 `wpeinit` 与
	// `wpeutil initializenetwork` 都会在 WinPE 控制台里静默挂死、永不返回，且目标机
	// 连 ARP 都不出现；若前台同步调用，整个装机就死在这一步。改为 start /b 发起，
	// 由 netready 轮询探测地址，超时就报明确失败，不再无界等待。
	line("start \"oobinit\" /b wpeutil initializenetwork")
	line("echo === OOB-M1 WinPE NETWORK DIAGNOSTIC START ===")
	line("ipconfig")
	line("echo === OOB-M1 WinPE NETWORK DIAGNOSTIC END ===")
	line("echo === OOB-M1 NIC probe: " + probeURL + " ===")
	line(winPEExtraDir + winFetchExeName + " netready \"" + probeURL + "\" X:\\oob-net-probe.bat 120")
	line("if errorlevel 1 set \"OOBNETFAIL=1\"")
	if stageEnabled {
		line("if defined OOBNETFAIL call :stage net_probe_fail")
	}
	line("if not defined OOBNETFAIL goto net_ready")
	line("echo === OOB-M1 initializenetwork timeout, falling back to detached wpeinit ===")
	line("start \"oobinit2\" /b wpeinit")
	line(winPEExtraDir + winFetchExeName + " netready \"" + probeURL + "\" X:\\oob-net-probe.bat 180")
	line("if errorlevel 1 echo === OOB-M1 NIC UNAVAILABLE: cannot reach install service (WinPE NIC driver missing or DHCP timeout) ===")
	line("if errorlevel 1 set \"OOBNETFAIL=1\"")
	if stageEnabled {
		line("if defined OOBNETFAIL call :stage net_probe_fail2")
	}
	line("if defined OOBNETFAIL goto fail")
	line(":net_ready")
	line("echo === OOB-M1 NIC reachable: HTTP probe ok ===")
	stage("net_probe_ok")
	// 固件以「计划」为准，不在运行期猜。固件本来就是 BuildPartitionPlan 的输入，
	// 分区几何与 bcdboot 分支必须和计划一致，否则会装出与固件不匹配的盘。
	// 2026-12-03 实测：Server 2019 的 WinPE 里 HKLM\SYSTEM\CurrentControlSet\Control
	// 下根本没有 PEFirmwareType（ISO 原生引导的 Setup PE 同样没有，
	// HKLM\SYSTEM\Setup 里也没有），原先「探测 → 缺省 bios」会把 EFI 机器装成
	// MBR 单分区，bcdboot /f BIOS，EFI 固件无从引导（启动后弹 Boot Manager 死循环）。
	// 因此这里直接渲染计划值；PEFirmwareType 仅作交叉校验，不一致只告警不改变行为
	// （与 fw-mismatch.ipxe 同一口径：现场事实以屏幕提示暴露，不静默改道）。
	planFw := string(FirmwareBIOS)
	seenFw := "0x1"
	if strings.EqualFold(strings.TrimSpace(firmware), string(FirmwareUEFI)) {
		planFw = string(FirmwareUEFI)
		seenFw = "0x2"
	}
	line("set \"OOBFW=" + planFw + "\"")
	line("for /f \"tokens=3\" %%A in ('reg query HKLM\\SYSTEM\\CurrentControlSet\\Control /v PEFirmwareType 2^>nul ^| find /i \"PEFirmwareType\"') do if /i not \"%%A\"==\"" + seenFw + "\" echo === OOB-M1 firmware-mismatch planned=" + planFw + " seen=%%A ===")
	line("echo === OOB-M1 firmware=%OOBFW% (from plan) ===")
	// 所有自研产物都在 X:\Windows\System32\（见函数头关于 wimboot initrd 落位的说明），
	// winpeshl.ini 也从那里以相对名启动本脚本（WinPE 当前目录即 System32）。
	line("copy /y " + winPEExtraDir + "unattend-%OOBFW%.xml " + winPEExtraDir + "unattend.xml >nul")
	// setup 会自动搜索各固定盘根目录下的 autounattend.xml；X: 是 WinPE 的
	// RAM disk，实测放在 X: 上的应答不被 setup 采纳（仍进交互语言页），
	// 因此把应答落到目标本地盘根目录（此时 diskpart 已建好 C:）。
	line("copy /y " + winPEExtraDir + "unattend-%OOBFW%.xml X:\\autounattend.xml >nul")
	line("if not exist " + winPEExtraDir + "unattend.xml goto fail")
	line("if not exist X:\\autounattend.xml goto fail")
	line("diskpart /s " + winPEExtraDir + "diskpart-%OOBFW%.txt")
	// diskpart 失败最常见于 WinPE 看不到固定盘（存储控制器缺 inbox 驱动，
	// 如 VMware LSI Logic SCSI）：补一行明确标记，便于现场屏幕判定；既有
	// fail 行为与 cmd /k 保持不变。
	line("if errorlevel 1 echo === OOB-M1 diskpart: no fixed disk visible (check storage driver) ===")
	line("if errorlevel 1 goto fail")
	line("if not exist C:\\ goto fail")
	stage("diskpart_done")
	line("copy /y " + winPEExtraDir + "unattend-%OOBFW%.xml C:\\autounattend.xml >nul")
	line("if not exist C:\\autounattend.xml goto fail")
	line("if not exist " + winLocalWIMDir + " mkdir " + winLocalWIMDir)
	line("echo === OOB-M1 downloading install.wim ===")
	line("echo URL: " + wimURL)
	stage("wim_fetch_start")
	// WinPE 2012 R2 既无 PowerShell 也无 certutil，下载只能靠产品自带的
	// oob-m1 fetch 子命令（同版本二进制由本工具注入 X:\Windows\System32\）。
	line(winPEExtraDir + winFetchExeName + " fetch " + wimURL + " " + winLocalWIMPath + " " + strconv.FormatInt(wimBytes, 10))
	line("if errorlevel 1 goto fail")
	line("if not exist " + winLocalWIMPath + " goto fail")
	line("for %%A in (" + winLocalWIMPath + ") do set \"OOBSZ=%%~zA\"")
	line("echo === OOB-M1 install.wim size=%OOBSZ% ===")
	if wimBytes > 0 {
		line("if not \"%OOBSZ%\"==\"" + strconv.FormatInt(wimBytes, 10) + "\" goto fail")
	}
	stage("wim_fetch_done")
	// DISM 直接部署 + bcdboot 写引导：实测 setup.exe /unattend: 在 2012 R2 WinPE
	// 里不应用 windowsPE 段，故应答文件只放 C:\Windows\Panther\unattend.xml，
	// 供首次启动应用 specialize/oobeSystem；选卷由下面的 /index 或名称解析完成。
	line("echo === OOB-M1 applying install.wim with DISM ===")
	stage("dism_start")
	if imageMode == "name" && imageKey != "" {
		// name 模式：get-wiminfo 逐行配对 Index/Name，精确按名称取索引。
		// 状态机：OOBIDX 记录当前 Index，遇到 Name 行与目标名比对，命中计数并记下索引；
		// 找不到（MATCH=0）或重名歧义（MATCH>1）都不 apply，打印可用卷清单后 goto fail。
		// 必须带 /English：中文 WinPE 的 dism 输出是「索引 / 名称 / 描述 / 大小」，
		// 按英文字段名匹配会恒为 0 命中，实测直接跳 fail（无任何提示）。
		line("set \"OOBNAME=" + imageKey + "\"")
		line("set \"OOBIDX=\"")
		line("set \"OOBMATCH=0\"")
		line("set \"OOBPICK=\"")
		line("for /f \"usebackq delims=\" %%L in (`dism /English /get-wiminfo /wimfile:" + winLocalWIMPath + " 2^>^&1`) do (")
		line("  echo %%L")
		line("  rem split on colon only; value keeps internal spaces; tolerates \"Index: 1\" and \"Index : 1\"")
		line("  for /f \"tokens=1,* delims=:\" %%M in (\"%%L\") do (")
		line("    set \"OOBKEY=%%M\"")
		line("    set \"OOBVAL=%%N\"")
		line("    if defined OOBVAL if \"!OOBVAL:~0,1!\"==\" \" set \"OOBVAL=!OOBVAL:~1!\"")
		line("    if \"!OOBKEY:~-1!\"==\" \" set \"OOBKEY=!OOBKEY:~0,-1!\"")
		line("    if /i \"!OOBKEY!\"==\"Index\" set \"OOBIDX=!OOBVAL!\"")
		line("    if /i \"!OOBKEY!\"==\"Name\" if /i \"!OOBVAL!\"==\"!OOBNAME!\" (")
		line("      set /a OOBMATCH+=1")
		line("      set \"OOBPICK=!OOBIDX!\"")
		line("    )")
		line("  )")
		line(")")
		line("if \"!OOBMATCH!\"==\"1\" goto oob_name_picked")
		line("echo === OOB-M1 volume name \"!OOBNAME!\" not found or ambiguous; available volumes:")
		line("dism /English /get-wiminfo /wimfile:" + winLocalWIMPath)
		line("goto fail")
		line(":oob_name_picked")
		line("dism /apply-image /imagefile:" + winLocalWIMPath + " /index:!OOBPICK! /applydir:C:\\")
	} else {
		// index 模式：序号取表单值，空回退 1。
		index := imageKey
		if index == "" {
			index = "1"
		}
		line("dism /apply-image /imagefile:" + winLocalWIMPath + " /index:" + index + " /applydir:C:\\")
	}
	line("if errorlevel 1 goto fail")
	stage("dism_done")
	// 产品密钥必须在 bcdboot 之前写进离线镜像：镜像里没有密钥时，首启 OOBE 一定会
	// 停在「现在该输入产品密钥了」；用 alt+L 强行跳过会留下半 OOBE 状态——口令写进去了
	// 但账户不可登录（实测报「指定的域不存在，或无法联系」）。失败只回显 rc、不阻断，
	// 便于在同一轮里区分「写密钥失败」与「写了但 OOBE 仍弹页」。
	if productKey != "" {
		line("echo === OOB-M1 setting offline product key ===")
		line("dism /image:C:\\ /Set-ProductKey:" + formatWinProductKey(productKey))
		line("echo === OOB-M1 set-productkey rc=%errorlevel% ===")
	}
	// 目标系统驱动注入：把同一批驱动文件复制到 X:\oobdrv（RAM 盘上自建的隔离目录，
	// 避免 dism 扫描 System32 里 WinPE 自带的 INF），再用 dism 离线注入 C:\Windows。
	// 失败只回显 rc，不阻断装机（装完至少还能进系统）。
	if len(drivers) > 0 {
		line("echo === OOB-M1 target system driver inject START ===")
		line("if not exist X:\\oobdrv mkdir X:\\oobdrv")
		for _, f := range drivers {
			line("copy /y " + winPEExtraDir + f.Name + " X:\\oobdrv\\" + f.Name + " >nul")
		}
		line("dism /image:C:\\ /Add-Driver /Driver:X:\\oobdrv /Recurse")
		line("echo === OOB-M1 target system driver inject rc=%errorlevel% ===")
	}
	// 落盘成功后回显镜像版本/版本号到屏幕（B6 取证用）：离线映像查询，失败也
	// 保留原始输出并继续引导流程，不阻断安装；不做 errorlevel 检查、不重定向。
	// 先放宽控制台可视行数（mode.com 在 WinPE 为 inbox；失败忽略，不阻断）。
	line("mode con lines=50")
	line("echo === OOB-M1 image edition check ===")
	line("dism /image:C:\\ /get-currentedition")
	line("dism /image:C:\\ /get-version")
	// 版本结果停留约 30s 便于截屏：timeout 为主用（WinPE 6.3+ inbox）；
	// 老版本或缺控制台导致 timeout 非 0 时，回退 ping 环回计时（31 个包 ≈30s）。
	// 停顿不检查 errorlevel，不阻断后续引导。
	line("timeout /t 30 /nobreak")
	line("if errorlevel 1 ping -n 31 127.0.0.1 >nul")
	line("echo === OOB-M1 writing boot files ===")
	// bcdboot 优先，按固件走各自的参数：
	//   - BIOS：把 PC/AT 引导代码写到 MBR 卷 C:（/s C: /f BIOS）；
	//   - UEFI：把 bootmgfw.efi 与 BCD 写到 ESP（/s S: /f UEFI），ESP 由 diskpart
	//     脚本里的 assign letter=S 挂出。
	// 只有 bcdboot 失败时才用 bcdedit 手工造 BCD（否则会把 bcdboot 写好的
	// BCD 覆盖成不完整存储，实测导致 0xc0000098）。
	line("if /i \"%OOBFW%\"==\"uefi\" goto oobfw_boot_uefi")
	line("bcdboot C:\\Windows /s C: /f BIOS >nul 2>&1")
	line("echo bcdboot-bios rc=%errorlevel%")
	line("if not errorlevel 1 goto oobfw_boot_done")
	line("echo === OOB-M1 bcdboot BIOS failed, building BCD with bcdedit ===")
	line("copy /y C:\\Windows\\Boot\\PCAT\\bootmgr C:\\bootmgr >nul")
	line("echo copy-bootmgr rc=%errorlevel%")
	line("if not exist C:\\Boot mkdir C:\\Boot")
	line("if exist C:\\Boot\\BCD del /f /q C:\\Boot\\BCD")
	line("bcdedit /createstore C:\\Boot\\BCD")
	line("echo createstore rc=%errorlevel%")
	line("bcdedit /store C:\\Boot\\BCD /create {bootmgr} /d \"Windows Boot Manager\"")
	line("echo create-bootmgr rc=%errorlevel%")
	line("bcdedit /store C:\\Boot\\BCD /set {bootmgr} device partition=C:")
	line("bcdedit /store C:\\Boot\\BCD /set {bootmgr} timeout 30")
	line("bcdedit /store C:\\Boot\\BCD /create {default} /d \"Windows Server\" /application osloader")
	line("echo create-default rc=%errorlevel%")
	line("bcdedit /store C:\\Boot\\BCD /set {default} device partition=C:")
	line("bcdedit /store C:\\Boot\\BCD /set {default} osdevice partition=C:")
	line("bcdedit /store C:\\Boot\\BCD /set {default} path \\Windows\\system32\\winload.exe")
	line("bcdedit /store C:\\Boot\\BCD /set {default} systemroot \\Windows")
	line("bcdedit /store C:\\Boot\\BCD /set {bootmgr} displayorder {default}")
	line("bcdedit /store C:\\Boot\\BCD /enum all")
	line("bootsect /nt60 C: /force /mbr")
	line("echo bootsect rc=%errorlevel%")
	line("goto oobfw_boot_done")
	line(":oobfw_boot_uefi")
	line("bcdboot C:\\Windows /s S: /f UEFI >nul 2>&1")
	line("echo bcdboot-uefi rc=%errorlevel%")
	line("if not errorlevel 1 goto oobfw_boot_done")
	// UEFI 兜底：手工把 bootmgfw.efi 铺到 ESP 的 \\EFI\\Microsoft\\Boot\\，
	// 再在该处建 BCD（UEFI 用 winload.efi，不是 BIOS 的 winload.exe）。
	line("echo === OOB-M1 bcdboot UEFI failed, staging bootmgfw onto ESP ===")
	line("if not exist S:\\EFI\\Microsoft\\Boot mkdir S:\\EFI\\Microsoft\\Boot")
	line("copy /y C:\\Windows\\Boot\\EFI\\bootmgfw.efi S:\\EFI\\Microsoft\\Boot\\bootmgfw.efi >nul")
	line("echo copy-bootmgfw rc=%errorlevel%")
	line("if exist S:\\EFI\\Microsoft\\Boot\\BCD del /f /q S:\\EFI\\Microsoft\\Boot\\BCD")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /createstore")
	line("echo createstore-efi rc=%errorlevel%")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /create {bootmgr} /d \"Windows Boot Manager\"")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /set {bootmgr} device partition=S:")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /set {bootmgr} timeout 30")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /create {default} /d \"Windows\" /application osloader")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /set {default} device partition=C:")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /set {default} osdevice partition=C:")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /set {default} path \\Windows\\system32\\winload.efi")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /set {default} systemroot \\Windows")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /set {bootmgr} displayorder {default}")
	line("bcdedit /store S:\\EFI\\Microsoft\\Boot\\BCD /enum all")
	line(":oobfw_boot_done")
	// 固件启动顺序收尾：bcdboot 只创建 \\EFI\\Microsoft\\Boot\\bootmgfw.efi 并注册一条
	// NVRAM 启动项，**不改 BootOrder**（Linux 的 grub2-install/efibootmgr 会自己置首，
	// Windows 不会）。若固件顺序里网络或旧系统排在 Windows 之前，装完重启就会被 PXE
	// 再抓一次，叠加一次性装机的宽限期即成「二次擦盘」。UEFI 下用 {fwbootmgr} 把
	// {bootmgr} 提到首位；BIOS 没有 {fwbootmgr}，命令必然失败，只告警不阻断。
	line("if /i \"%OOBFW%\"==\"uefi\" bcdedit /set {fwbootmgr} displayorder {bootmgr} /addfirst")
	line("if /i \"%OOBFW%\"==\"uefi\" if errorlevel 1 echo === OOB-M1 WARN fwbootmgr addfirst failed, firmware may ignore boot order ===")
	line("if /i \"%OOBFW%\"==\"uefi\" bcdedit /enum {fwbootmgr}")
	stage("bcd_done")
	line("echo === OOB-M1 staging first-boot unattend ===")
	// 应答文件铺三处：Panther 是 setup 的首选位置；Sysprep 与系统盘根目录是
	// setup 的另外两个搜索位置。实测只在 Panther 放一份时会整段被忽略（首启仍弹
	// 完整 OOBE、管理员口令不生效），三处同源复制把「搜索位置没命中」这条彻底排除。
	line("if not exist C:\\Windows\\Panther mkdir C:\\Windows\\Panther")
	line("if not exist C:\\Windows\\System32\\Sysprep mkdir C:\\Windows\\System32\\Sysprep")
	line("copy /y " + winPEExtraDir + "unattend-%OOBFW%.xml C:\\Windows\\Panther\\unattend.xml >nul")
	line("copy /y " + winPEExtraDir + "unattend-%OOBFW%.xml C:\\Windows\\System32\\Sysprep\\unattend.xml >nul")
	line("copy /y " + winPEExtraDir + "unattend-%OOBFW%.xml C:\\unattend.xml >nul")
	stage("unattend_staged")
	line("if not exist C:\\Windows\\Panther\\unattend.xml echo === OOB-M1 WARN panther unattend missing ===")
	line("if not exist C:\\unattend.xml echo === OOB-M1 WARN root unattend missing ===")
	line("dir /b C:\\Windows\\Panther\\unattend.xml C:\\Windows\\System32\\Sysprep\\unattend.xml C:\\unattend.xml")
	// 关键一步：DISM 铺出来的是安装介质里的 install.wim（不是 sysprep /generalize 出来的
	// 母盘），首启不会走 specialize，光把文件丢在 Panther 下会被整段忽略——实测三次首启
	// 都还是完整 OOBE、管理员口令不生效。/Apply-Unattend 会把应答注册进离线镜像的
	// setup 状态，首启才会按 specialize/oobeSystem 应用。失败只回显 rc、不阻断装机，
	// 便于在同一轮里看出「注册失败」与「注册成功但仍不生效」的区别。
	line("echo === OOB-M1 registering unattend into offline image ===")
	line("dism /image:C:\\ /apply-unattend:C:\\Windows\\Panther\\unattend.xml")
	line("echo === OOB-M1 apply-unattend rc=%errorlevel% ===")
	stage("unattend_applied")
	// 不再离线伪造 generalize 状态（SystemSetupInProgress / CleanupState /
	// GeneralizationState）。那条路是「apply-unattend 明明 rc=0 却看不到 specialize」时
	// 的补丁，代价是给镜像留一份永远清不掉的 SysprepStatus：2026-12-03 实测首启 OOBE
	// 能完整跑完、语言与产品密钥都对，但登录 Administrator 报「指定的域不存在，或无法
	// 联系」，离线读盘 SystemSetupInProgress 已被 setup 复位为 0，而
	// GeneralizationState=7 / CleanupState=2 原样留着 —— 账户登录态就是被它带歪的。
	// 现在 apply-unattend 已能把应答正常注册给首启的 specialize/oobeSystem，这层不需要了。
	// 装机完成回执：WinPE 装完立刻 wpeutil reboot，没有应答文件可挂 %post，
	// 因此必须在这里打一次。复用产品自带的 oob-fetch（WinPE 里保证存在），
	// 失败只回显不阻断；服务端收到后会推进任务到完成阶段并按资产改下次启动。
	if u := installDoneURLFor(mac, installURL); u != "" {
		line("echo === OOB-M1 install done receipt ===")
		line(winPEExtraDir + winFetchExeName + " fetch " + u + " X:\\oob-install-done.txt")
		line("if errorlevel 1 echo === OOB-M1 WARN install done receipt failed (install itself completed) ===")
		stage("receipt_done")
	}
	line("echo === OOB-M1 install finished, rebooting ===")
	line("wpeutil reboot")
	line("goto end")
	line(":fail")
	stage("fail")
	line("echo === OOB-M1 INSTALL FAILED - WinPE kept for manual recovery ===")
	line("echo last-stage=%OOBSTAGE%")
	line("echo firmware=%OOBFW%")
	line("echo ---OOB diag---")
	line("if exist C:\\bootmgr echo bootmgr=ok")
	line("if exist C:\\Boot\\BCD echo bcd=ok")
	line("if exist C:\\Windows\\Panther echo panther-dir=ok")
	line("if exist C:\\Windows\\Panther\\unattend.xml echo panther-xml=ok")
	line("if exist C:\\Windows\\system32\\winload.exe echo winload=ok")
	line("if exist C:\\Windows\\Boot\\PCAT\\bootmgr echo pcat-bootmgr=ok")
	line("dir /b " + winPEExtraDir + "unattend-bios.xml " + winPEExtraDir + "unattend-uefi.xml 2>nul")
	line("dir /b C:\\Windows\\Panther 2>nul")
	line("echo Check " + winPEExtraDir + "unattend-*.xml " + winPEExtraDir + "diskpart-*.txt and " + winLocalWIMPath)
	if stageEnabled {
		// 失败时把 PE 自身诊断日志回传（见 winpe_stage.go 的 /pxe/install/log）：
		// wpeinit.log 记录网络栈初始化过程，是 wpeinit 卡住时唯一的一手材料。
		// URL 必须加引号：带两个查询参数（mac + name），cmd 会把未加引号的 & 当命令分隔符。
		line("if exist X:\\Windows\\System32\\wpeinit.log " + winPEExtraDir + winFetchExeName + " post \"" + serviceBase + winpeLogPath + "?mac=" + macHex + "&name=wpeinit.log\" X:\\Windows\\System32\\wpeinit.log")
	}
	line("cmd /k")
	line(":end")
	if stageEnabled {
		// 阶段上报子程序：一次 GET（fetch 子命令），失败只落到 X:\\oob-stage.txt，不阻断装机。
		line(":stage")
		line("set \"OOBSTAGE=%~1\"")
		line(winPEExtraDir + winFetchExeName + " fetch \"" + serviceBase + winpeStagePath + "?mac=" + macHex + "&stage=%~1\" X:\\oob-stage.txt >nul 2>&1")
		line("exit /b 0")
	}
	return []byte(b.String())
}
