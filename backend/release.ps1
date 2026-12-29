<#
  OOB-M1 发布打包脚本
  对应规范：E:\project\docs\打包规范.md

  用法：
    pwsh -NoProfile -File .\release.ps1 -Version 1.0.2
    pwsh -NoProfile -File .\release.ps1 -Version 1.0.2 -SkipTests
    pwsh -NoProfile -File .\release.ps1 -Version 1.0.2 -OutDir 'D:\release'

  设计要点（都是踩过的坑）：
   1. 随包资源按白名单复制，不允许“想到什么拷什么”——1.0.1 就是因为漏了
      debian-di-supplement，干净环境导入 Debian 必失败。
   2. 绝不在包目录里运行 exe（-check 也会把 pxe-assets\boot、data\ 落盘到包目录）。
   3. 校验（-check、启动冒烟）一律在解包副本里做，验完删副本。
   4. 停进程只能按 Path 精确匹配，禁止 Get-Process 'oob-m1*' 通配——
      那会把用户自己跑的实例一起杀掉。
#>
[CmdletBinding()]
param(
    [Parameter(Mandatory = $true)][string]$Version,
    [string]$OutDir = 'C:\Users\29424\Doubao\chats\2026-11-25\new-chat-12',
    [switch]$SkipTests
)

$ErrorActionPreference = 'Stop'
$Go    = 'E:\project\goroot\go\bin\go.exe'
$Root  = $PSScriptRoot
$Asset = Join-Path $Root 'dist\pxe-assets'
$AssetSrc = Join-Path $Root 'assets'
$Gpl   = Join-Path $Root 'gpl-assets'
$Stage = Join-Path $OutDir "oob-m1-$Version"
$Zip   = Join-Path $OutDir "oob-m1-$Version.zip"

# ---- 随包资源白名单：新增必需资源必须同时改这里和 docs/打包规范.md ----
# debian-di-supplement：Debian d-i 存储驱动闭包（ahci/scsi/sata/kernel-image 等 udeb），
#                       缺了在干净环境导入任何 Debian ISO 都会 fail-closed（T-137）。
# drivers\win\x64：     WinPE 网卡驱动包（intel i40e x722），Windows PXE 装机用。
#                       vmxnet3 自 1.0.3 起不再随包分发（仅测试环境用，许可不清晰）。
$AssetWhitelist = @(
    'debian-di-supplement',
    'drivers\win\x64'
)

# 包里绝不允许出现的东西（运行期产物 / 用户数据）
$Forbidden = @(
    'data',
    'admin-password.txt',
    'oob-m1.db',
    'oob-m1.key',
    'pxe-config.json',
    'pxe-assets\iso',
    'pxe-assets\answer',
    'pxe-assets\menu',
    'pxe-assets\repo',
    'pxe-assets\boot',
    'pxe-assets\manifest.json',
    'pxe-assets\.oob-repo-key'
)

Set-Location $Root

# ---------- 1. 台账同步 + 全量测试 ----------
if (-not $SkipTests) {
    Write-Host '[1/4] 能力台账同步检查'
    & $Go run ./cmd/gencap -ledger ../docs/capability-ledger.csv -out internal/pxe/capabilities_ledger.json
    if ($LASTEXITCODE -ne 0) { throw '能力表生成失败' }

    Write-Host '[1/4] 全量测试'
    & $Go test ./...
    if ($LASTEXITCODE -ne 0) { throw '测试未通过，禁止出包' }
} else {
    Write-Host '[1/4] 跳过测试（-SkipTests）'
}

# ---------- 2. 清空并重建包目录 ----------
Write-Host "[2/4] 准备包目录 $Stage"
if (Test-Path -LiteralPath $Stage) {
    $busy = Get-Process -ErrorAction SilentlyContinue |
        Where-Object { $_.Path -and $_.Path.StartsWith($Stage, 'OrdinalIgnoreCase') }
    if ($busy) { throw "包目录内有进程占用：$($busy.Id -join ',')，请先停止" }
    cmd /c rd /s /q "$Stage"
    if (Test-Path -LiteralPath $Stage) { throw '旧包目录删除失败（可能被占用）' }
}
New-Item -ItemType Directory -Force -Path $Stage | Out-Null
New-Item -ItemType Directory -Force -Path $OutDir | Out-Null

# ---------- 3. 编译 ----------
# ldflags 里的值不能含空格（Go 会按空格拆分 -X 参数，导致 link 报 usage）
$buildTime = (Get-Date).ToString('yyyy-MM-ddTHH:mm')
$buildTimeText = (Get-Date).ToString('yyyy-MM-dd HH:mm')
$ldflags = "-s -w -X main.Version=$Version -X main.BuildTime=$buildTime"
$exe = Join-Path $Stage 'oob-m1.exe'
Write-Host "[3/4] 编译 $Version（$buildTimeText）"
& $Go build -trimpath -ldflags $ldflags -o $exe ./cmd/oob-m1
if ($LASTEXITCODE -ne 0) { throw '编译失败' }

# ---------- 3.5 运行期资产同步：assets\* → dist\pxe-assets\* ----------
# 白名单资源的唯一可信来源是 backend\assets\（入库）；出包前镜像同步到 dist，
# 保证「克隆仓库 → 出包」不依赖本机残留的 dist 内容。镜像会删掉 src 里已下线的条目。
Write-Host '[3.5/4] 运行期资产同步（assets → dist\pxe-assets）'
if (-not (Test-Path -LiteralPath $AssetSrc)) { throw 'assets 目录缺失（应包含 debian-di-supplement 与 drivers\win\x64）' }
foreach ($rel in $AssetWhitelist) {
    $src = Join-Path $AssetSrc $rel
    if (-not (Test-Path -LiteralPath $src)) { throw "入库资产缺失：assets\$rel" }
    $dst = Join-Path $Asset $rel
    New-Item -ItemType Directory -Force -Path $dst | Out-Null
    Get-ChildItem -LiteralPath $dst -Force | Where-Object { $_.Name -notin @('.trash', '.verify.json') } | ForEach-Object {
        if (-not (Test-Path -LiteralPath (Join-Path $src $_.Name))) {
            Remove-Item -LiteralPath $_.FullName -Recurse -Force
        }
    }
    Get-ChildItem -LiteralPath $src -Force | ForEach-Object {
        if ($_.Name -in @('.trash', '.verify.json')) { return }
        Copy-Item -LiteralPath $_.FullName -Destination $dst -Recurse -Force
    }
}

# ---------- 4. 组装包内容 ----------
Write-Host '[4/4] 组装随包文件'

# 4.1 GPL 引导件（启动时由程序 seed 到 pxe-assets\boot）
$gplStage = Join-Path $Stage 'gpl-assets'
New-Item -ItemType Directory -Force -Path $gplStage | Out-Null
Get-ChildItem -LiteralPath $Gpl -File -Force | ForEach-Object {
    Copy-Item -LiteralPath $_.FullName -Destination $gplStage -Force
}
$gplCount = (Get-ChildItem -LiteralPath $gplStage -File).Count
if ($gplCount -lt 6) { throw "gpl-assets 文件数异常：$gplCount（期望 6）" }

# 4.2 启动脚本（UTF-8，内部 chcp 65001）
$bat = @'
@echo off
chcp 65001 >nul
cd /d "%~dp0"
net session >nul 2>&1
if errorlevel 1 (
  echo 正在申请管理员权限（PXE 需要监听 67/69 端口）...
  powershell -NoProfile -Command "Start-Process -FilePath '%~f0' -Verb RunAs"
  exit /b
)
echo 启动 OOB-M1，控制台地址 http://127.0.0.1:8080
echo 关闭此窗口即停止服务。
oob-m1.exe
pause
'@
Set-Content -LiteralPath (Join-Path $Stage '启动.bat') -Value $bat -Encoding utf8 -NoNewline

# 4.3 随包资产（白名单）
$pxeStage = Join-Path $Stage 'pxe-assets'
foreach ($rel in $AssetWhitelist) {
    $src = Join-Path $Asset $rel
    if (-not (Test-Path -LiteralPath $src)) { throw "必需随包资源缺失：dist\pxe-assets\$rel" }
    $dst = Join-Path $pxeStage $rel
    New-Item -ItemType Directory -Force -Path $dst | Out-Null
    Get-ChildItem -LiteralPath $src -Force | ForEach-Object {
        # drivers 里的 .trash / .verify.json 是运行期状态，不进包
        if ($_.Name -in @('.trash', '.verify.json')) { return }
        Copy-Item -LiteralPath $_.FullName -Destination $dst -Recurse -Force
    }
}
# debian-di-supplement 自带 manifest.json，必须存在
if (-not (Test-Path (Join-Path $pxeStage 'debian-di-supplement\manifest.json'))) {
    throw 'debian-di-supplement\manifest.json 缺失'
}

# 4.4 部署说明
$readme = @"
OOB-M1 安装包 $Version
====================

构建时间：$buildTimeText（UTC+8）
运行平台：Windows x64，单文件可执行，无需安装运行时。

本次变更（$Version）
--------------------
1. Debian d-i 存储驱动闭包（pxe-assets\debian-di-supplement）与 WinPE 网卡驱动包
   （pxe-assets\drivers\win\x64）改为入库资产（backend\assets\），出包前自动同步，
   不再依赖手工拷贝；克隆仓库即可出包。
2. WinPE 驱动包只保留 Intel i40e（x722）。vmware-vmxnet3 驱动自本版起不再随包分发。
3. build.ps1 增加「组装可运行目录 dist\run」步骤：编译完的 exe 连同 gpl-assets 与
   两项资产直接放在一起，双击即可运行，无需再手工补目录。
4. 仓库统一 LF 行尾（.gitattributes），修正克隆后能力表与模板断言误报失败。
功能与 1.0.2 相同。

一、包内文件
------------
oob-m1.exe            主程序（含前端页面，已内嵌）
gpl-assets\           随包 PXE 引导件（iPXE / wimboot / snponly 等），启动时自动就位
pxe-assets\debian-di-supplement\   Debian 安装器存储驱动补丁（导入 Debian ISO 必需）
pxe-assets\drivers\win\x64\       WinPE 网卡驱动包（Intel i40e x722）
启动.bat              双击启动（自动申请管理员权限，PXE 需要）
部署说明.txt          本文件
SHA256SUMS.txt        校验值（相对路径 + SHA256）

二、启动与访问
--------------
1. 把整个目录解压到固定位置（不要放在 U 盘或会被清理的临时目录）。
2. 双击「启动.bat」，会弹一次管理员授权，允许后开始监听。
3. 浏览器打开 http://127.0.0.1:8080
   注意：只监听本机回环，别的电脑访问不到，这是设计如此。
4. 关闭那个命令行窗口即停止服务。

三、登录口令
------------
- 首次启动会在同目录生成 admin-password.txt，里面就是管理员口令，打开复制即可。
- 之后重启会复用这个口令，不会变。
- 想指定口令：启动前设环境变量 OOB_ADMIN_PASSWORD=你的口令。
- 想换口令：删掉 admin-password.txt 再启动，会重新生成。
- 仅在完全隔离的内网演示时，可用 OOB_AUTH=off 关闭认证；生产不要这么干。

四、数据文件（都在同目录，请一起备份）
--------------------------------------
oob-m1.db         台账/模板/准入/审计，全部业务数据
oob-m1.key        主密钥。丢了 db 里的加密字段就解不开，务必和 db 一起备份
pxe-config.json   装机服务配置（首次启动自动生成）
admin-password.txt 管理员口令

备份方法：停掉进程，把上面 4 个文件复制走即可。

五、装机（PXE）怎么开
--------------------
1. 机器上需要一张独立网卡接到待装机的交换机/网段，例如 192.168.17.1/24。
2. 页面进入「装机服务」，先开启总开关（optin），再点启用，两步都要确认。
3. 启用后本机监听：UDP 67（DHCP）、UDP 69（TFTP）、TCP 8081（HTTP）、TCP 2049（NFS）。
   这些端口被占用时启用会失败，先腾出端口。
4. 装完后程序会尝试把机器的启动顺序改回硬盘，这需要能连上目标机的 BMC。
   没有配 BMC（或 BMC 不可达）时，这一步会记一条 T-82 告警，装机结果本身不受影响。

六、导入 Debian ISO 的前置条件
------------------------------
- 包内 pxe-assets\debian-di-supplement\ 必须完整（17 个文件、约 24 MB）。
- 删掉它会导致 Debian ISO 导入失败；这是安装器存储驱动闭包，不是可选资源。
- 其它发行版（Windows / 麒麟 / UOS / openEuler / openSUSE / Ubuntu）不依赖该目录。

七、升级
--------
1. 停掉进程。
2. 用新版本 oob-m1.exe 覆盖旧的，gpl-assets 与 pxe-assets 下的随包资源一并替换。
3. 保留 oob-m1.db / oob-m1.key / pxe-config.json，重新启动即可。

八、卸载
--------
结束 oob-m1 进程，删掉整个目录。程序不在注册表、系统目录、服务列表里留任何东西。

九、自检
--------
命令行执行：oob-m1.exe -check
会检查配置、主密钥、数据库、内嵌资源是否就绪，不监听任何端口，适合上线前跑一遍。
注意：-check 会在当前目录落盘 pxe-assets\boot 与 data\，不要在发布包目录里跑。

十、当前能力范围（一句话）
--------------------------
整机验证矩阵 46 格：通过 42 格（Windows Server 2019/2022、UOS 20、麒麟 V10、openEuler、Debian 12、openSUSE Leap 15.6，覆盖 BIOS/UEFI × 自动/自定义/高级分区），
不实现 4 格（el6 系列 UEFI，已确认不做）。
带外 IPMI/Redfish 因现场无真实 BMC，结论只到「仿真器验证 + 公开样本对拍」，未做真机验收。
"@
Set-Content -LiteralPath (Join-Path $Stage '部署说明.txt') -Value $readme -Encoding utf8

# 4.5 SHA256SUMS（相对路径 + 哈希，覆盖 exe / gpl-assets / pxe-assets 下全部文件）
$lines = New-Object System.Collections.Generic.List[string]
Get-ChildItem -LiteralPath $Stage -Recurse -File -Force | Where-Object { $_.Name -ne 'SHA256SUMS.txt' } |
    Sort-Object FullName | ForEach-Object {
        $rel = $_.FullName.Substring($Stage.Length + 1)
        $h = (Get-FileHash -LiteralPath $_.FullName -Algorithm SHA256).Hash.ToLower()
        $lines.Add("$h  $rel")
    }
Set-Content -LiteralPath (Join-Path $Stage 'SHA256SUMS.txt') -Value ($lines -join "`r`n") -Encoding utf8

$fileCount = (Get-ChildItem -LiteralPath $Stage -Recurse -File -Force).Count

# ---------- 校验：禁止项 + 解包复核 ----------
Write-Host '校验：禁止项检查'
foreach ($f in $Forbidden) {
    if (Test-Path -LiteralPath (Join-Path $Stage $f)) { throw "包里混入运行期产物：$f" }
}

Write-Host '校验：重新压缩并解包比对'
if (Test-Path -LiteralPath $Zip) { Remove-Item -LiteralPath $Zip -Force }
Compress-Archive -Path (Join-Path $Stage '*') -DestinationPath $Zip -CompressionLevel Optimal
$tmp = Join-Path $env:TEMP ("oob-pkgcheck-" + [guid]::NewGuid().ToString('N').Substring(0, 8))
New-Item -ItemType Directory -Path $tmp | Out-Null
try {
    Expand-Archive -LiteralPath $Zip -DestinationPath $tmp -Force
    $n2 = (Get-ChildItem -LiteralPath $tmp -Recurse -File -Force).Count
    if ($n2 -ne $fileCount) { throw "解包文件数不一致：包内 $fileCount，解包 $n2" }
    $bad = 0
    Get-Content -LiteralPath (Join-Path $Stage 'SHA256SUMS.txt') -Encoding utf8 | ForEach-Object {
        if ($_ -match '^([0-9a-f]{64})  (.+)$') {
            $h = $Matches[1]; $rel = $Matches[2]
            $p = Join-Path $tmp $rel
            if (-not (Test-Path -LiteralPath $p)) { Write-Host "缺失: $rel"; $bad++; return }
            $hh = (Get-FileHash -LiteralPath $p -Algorithm SHA256).Hash.ToLower()
            if ($hh -ne $h) { Write-Host "摘要不符: $rel"; $bad++ }
        }
    }
    if ($bad -gt 0) { throw "解包复核失败：$bad 项" }
    foreach ($f in $Forbidden) {
        if (Test-Path -LiteralPath (Join-Path $tmp $f)) { throw "解包后发现禁止项：$f" }
    }
} finally {
    Remove-Item -LiteralPath $tmp -Recurse -Force -ErrorAction SilentlyContinue
}

$zipLen = (Get-Item -LiteralPath $Zip).Length
$exeLen = (Get-Item -LiteralPath $exe).Length
Write-Host ''
Write-Host '=========== 出包完成 ==========='
Write-Host "版本      : $Version（$buildTimeText）"
Write-Host "包目录    : $Stage"
Write-Host "压缩包    : $Zip"
Write-Host "文件数    : $fileCount"
Write-Host "zip 字节  : $zipLen"
Write-Host "exe 字节  : $exeLen"
Write-Host "exe SHA256: " ((Get-FileHash -LiteralPath $exe -Algorithm SHA256).Hash.ToLower())
