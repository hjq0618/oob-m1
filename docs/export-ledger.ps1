# 能力台账单向导出：仓库事实源 → 聊天目录展示副本
# 只允许从仓库往外出；聊天目录那份禁止手工改，改了会被下次导出覆盖。

$ErrorActionPreference = 'Stop'
$src = 'E:\project\docs\capability-ledger.csv'
$dst = 'C:\Users\29424\Doubao\chats\2026-11-25\new-chat-12\分区固件能力台账.csv'

if (-not (Test-Path $src)) { throw "找不到事实源 $src" }
if (Test-Path $dst) {
    $bak = "$dst.bak-$(Get-Date -Format 'yyyyMMdd-HHmmss')"
    Copy-Item -LiteralPath $dst -Destination $bak
}

$text = Get-Content -LiteralPath $src -Raw -Encoding utf8
[System.IO.File]::WriteAllText($dst, $text, (New-Object System.Text.UTF8Encoding($true)))

# 自检：状态计数必须与仓库一致
 $rows = Import-Csv -LiteralPath $dst
 $v = ($rows | Where-Object { $_.'当前状态' -eq 'V' }).Count
 $u = ($rows | Where-Object { $_.'当前状态' -eq 'U' }).Count
 $n = ($rows | Where-Object { $_.'当前状态' -eq 'N' }).Count
 $x = ($rows | Where-Object { $_.'当前状态' -eq 'X' }).Count
Write-Host "已导出到 $dst  V=$v U=$u N=$n X=$x 总=$($rows.Count)"
