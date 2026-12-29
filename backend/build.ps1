# 构建脚本：先跑测试（含能力台账同步门禁），再编译，最后组装可运行目录。
# 台账与能力表不同步时 go test 直接失败，因此构建会被挡住。
# 组装步骤保证「编译完就能直接运行」：exe + gpl-assets + 两项入库资产。

$ErrorActionPreference = 'Stop'
$Go = 'E:\project\goroot\go\bin\go.exe'
$Root = $PSScriptRoot
Set-Location $Root

Write-Host '[1/4] 能力台账同步检查'
& $Go run ./cmd/gencap -ledger ../docs/capability-ledger.csv -out internal/pxe/capabilities_ledger.json
if ($LASTEXITCODE -ne 0) { throw '能力表生成失败' }

Write-Host '[2/4] 全量测试'
& $Go test ./...
if ($LASTEXITCODE -ne 0) { throw '测试未通过，禁止构建' }

Write-Host '[3/4] 编译'
$outDir = Join-Path $Root 'dist\bin'
if (-not (Test-Path -LiteralPath $outDir)) { New-Item -ItemType Directory -Path $outDir -Force | Out-Null }
$out = Join-Path $outDir 'oob-m1.exe'
& $Go build -o $out ./cmd/oob-m1
if ($LASTEXITCODE -ne 0) { throw '编译失败' }

Write-Host '[4/4] 组装可运行目录 dist\run'
$run = Join-Path $Root 'dist\run'
if (Test-Path -LiteralPath $run) { Remove-Item -LiteralPath $run -Recurse -Force }
New-Item -ItemType Directory -Force -Path $run | Out-Null

Copy-Item -LiteralPath $out -Destination (Join-Path $run 'oob-m1.exe') -Force

$gplSrc = Join-Path $Root 'gpl-assets'
if (-not (Test-Path -LiteralPath $gplSrc)) { throw 'gpl-assets 缺失（引导件来源）' }
Copy-Item -LiteralPath $gplSrc -Destination $run -Recurse -Force

# 两项只能手工获取、无法自动生成的资产：入库在 backend\assets\
$assets = Join-Path $Root 'assets'
if (-not (Test-Path -LiteralPath $assets)) { throw 'assets 目录缺失（应包含 debian-di-supplement 与 drivers\win\x64）' }
foreach ($rel in @('debian-di-supplement', 'drivers\win\x64')) {
    $src = Join-Path $assets $rel
    if (-not (Test-Path -LiteralPath $src)) { throw "入库资产缺失：assets\$rel" }
    $dst = Join-Path (Join-Path $run 'pxe-assets') $rel
    New-Item -ItemType Directory -Force -Path $dst | Out-Null
    Get-ChildItem -LiteralPath $src -Force | ForEach-Object {
        if ($_.Name -in @('.trash', '.verify.json')) { return }
        Copy-Item -LiteralPath $_.FullName -Destination $dst -Recurse -Force
    }
}
if (-not (Test-Path -LiteralPath (Join-Path $run 'pxe-assets\debian-di-supplement\manifest.json'))) {
    throw 'debian-di-supplement\manifest.json 缺失'
}

Write-Host "完成: $out"
Write-Host "可直接运行: $run"
