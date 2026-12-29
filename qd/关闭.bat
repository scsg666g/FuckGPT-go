@echo off
setlocal
cd /d "%~dp0.."
set "PORT=8088"

powershell -NoProfile -ExecutionPolicy Bypass -Command "$procs = Get-Process -Name 'fuckgpt-go' -ErrorAction SilentlyContinue; if ($procs) { $procs | Stop-Process -Force; Write-Host '[OK] Stopped fuckgpt-go.' } else { Write-Host '[INFO] fuckgpt-go is not running.' }"
powershell -NoProfile -ExecutionPolicy Bypass -Command "Start-Sleep -Milliseconds 1000"

powershell -NoProfile -ExecutionPolicy Bypass -Command "if (Get-NetTCPConnection -LocalPort %PORT% -State Listen -ErrorAction SilentlyContinue) { Write-Host '[WARN] Port %PORT% is still in use.' } else { Write-Host '[OK] Port %PORT% is free.' }"
if /i not "%~1"=="--no-pause" pause
endlocal
exit /b 0
