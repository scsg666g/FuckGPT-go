@echo off
setlocal
cd /d "%~dp0.."
set "PORT=8088"
set "EXE=%CD%\fuckgpt-go.exe"
set "NOPAUSE=0"
if /i "%~1"=="--no-pause" set "NOPAUSE=1"

echo Restarting FuckGPT Go ...

powershell -NoProfile -ExecutionPolicy Bypass -Command "$procs = Get-Process -Name 'fuckgpt-go' -ErrorAction SilentlyContinue; if ($procs) { $procs | Stop-Process -Force; Write-Host '[OK] Stopped fuckgpt-go.' } else { Write-Host '[INFO] fuckgpt-go is not running.' }"
powershell -NoProfile -ExecutionPolicy Bypass -Command "Start-Sleep -Milliseconds 1000"

if not exist "%EXE%" (
  echo [ERROR] fuckgpt-go.exe not found in project root.
  echo [ERROR] Build it first: go build -o fuckgpt-go.exe .
  if "%NOPAUSE%"=="0" pause
  exit /b 1
)

powershell -NoProfile -ExecutionPolicy Bypass -Command "if (Get-NetTCPConnection -LocalPort %PORT% -State Listen -ErrorAction SilentlyContinue) { exit 0 } else { exit 1 }"
if not errorlevel 1 (
  echo [ERROR] Port %PORT% is still in use.
  if "%NOPAUSE%"=="0" pause
  exit /b 1
)

echo Starting FuckGPT Go on port %PORT% ...
powershell -NoProfile -ExecutionPolicy Bypass -Command "Start-Process -FilePath '%EXE%' -ArgumentList '--host','0.0.0.0','--port','%PORT%' -RedirectStandardOutput '%CD%\server.log' -RedirectStandardError '%CD%\server.err.log' -WorkingDirectory '%CD%' -WindowStyle Hidden"
if errorlevel 1 (
  echo [ERROR] Failed to start fuckgpt-go.exe
  if "%NOPAUSE%"=="0" pause
  exit /b 1
)

powershell -NoProfile -ExecutionPolicy Bypass -Command "$ok = $false; for ($i = 0; $i -lt 10; $i++) { try { $r = Invoke-WebRequest -UseBasicParsing 'http://127.0.0.1:%PORT%/api/health' -TimeoutSec 2; if ($r.StatusCode -eq 200) { Write-Host $r.Content; $ok = $true; break } } catch {}; Start-Sleep -Milliseconds 500 }; if (-not $ok) { Write-Host '[WARN] Health check failed. Check server.err.log'; exit 1 }"
if errorlevel 1 (
  echo [ERROR] Server started but health check failed.
  echo [ERROR] Check server.err.log in project root.
  if "%NOPAUSE%"=="0" pause
  exit /b 1
)

echo.
echo [OK] FuckGPT Go is running: http://127.0.0.1:%PORT%
if "%NOPAUSE%"=="0" pause
endlocal
exit /b 0
