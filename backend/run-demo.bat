@echo off
REM ============================================================
REM oob-m1 本地演示启动器（Windows）
REM ------------------------------------------------------------
REM 用途：双击本文件即可在本机启动 oob-m1 演示服务，并自动打开浏览器
REM       到 http://127.0.0.1:8080 。
REM 安全：使用「独立空库 + 临时内存密钥」，仅用于本地演示；
REM       重启即失效，且不会触碰你已有的 oob-m1.db（真实凭据库）。
REM       请勿在含有真实 BMC 凭据的库上用演示模式。
REM ============================================================
setlocal
set OOB_ALLOW_EPHEMERAL_KEY=1
set OOB_DB_PATH=%~dp0oob-m1-demo.db

"%~dp0dist\oob-m1-windows-amd64.exe"
if errorlevel 1 (
    echo.
    echo [oob-m1] 启动失败。失败原因已写入 exe 同目录的 oob-m1.startup.log
    pause
)
endlocal
