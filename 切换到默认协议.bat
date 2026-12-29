@echo off
setlocal EnableExtensions
title FuckGPT Go 8088 - Default Protocol (Browser Sentinel)
cd /d "%~dp0"

rem Explicitly disable pure HTTP mode even if the parent shell has it set.
set "CHATGPT_PROTOCOL_PURE_HTTP=0"
set "CHATGPT_PROTOCOL_BROWSER_FIRST=1"
set "PORT=8088"

echo [1/3] Stopping existing server on port 8088...
powershell -NoProfile -ExecutionPolicy Bypass -Command "$c = Get-NetTCPConnection -LocalPort 8088 -State Listen -ErrorAction SilentlyContinue; if ($c) { $c | Select-Object -ExpandProperty OwningProcess -Unique | ForEach-Object { Stop-Process -Id $_ -Force -ErrorAction SilentlyContinue } }; for ($i = 0; $i -lt 40; $i++) { if (-not (Get-NetTCPConnection -LocalPort 8088 -State Listen -ErrorAction SilentlyContinue)) { exit 0 }; Start-Sleep -Milliseconds 200 }; exit 1"
if errorlevel 1 (
    echo [ERROR] Port 8088 is still in use. Stop the process manually and retry.
    pause
    exit /b 1
)

if not exist "fuckgpt-go.exe" (
    echo [2/3] fuckgpt-go.exe not found, building with conda env kafa...
    conda run -n kafa go build -o fuckgpt-go.exe .
    if errorlevel 1 (
        echo [ERROR] Build failed.
        pause
        exit /b 1
    )
) else (
    echo [2/3] Using existing fuckgpt-go.exe
)

echo [3/3] Starting server on http://127.0.0.1:8088
echo       Mode: default protocol ^(browser-context Sentinel first^)
conda run -n kafa "%~dp0fuckgpt-go.exe" --host 0.0.0.0 --port 8088
set "RC=%ERRORLEVEL%"
echo.
echo Server exited with code %RC%.
pause
exit /b %RC%
