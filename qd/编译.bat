@echo off
setlocal
cd /d "%~dp0.."
set "NOPAUSE=0"
if /i "%~1"=="--no-pause" set "NOPAUSE=1"

go version >nul 2>&1
if errorlevel 1 (
  echo [ERROR] Go toolchain not found in PATH.
  echo [ERROR] Activate the environment first, for example: conda activate kafa
  if "%NOPAUSE%"=="0" pause
  exit /b 1
)

echo Building fuckgpt-go.exe ...
go build -o fuckgpt-go.exe .
if errorlevel 1 (
  echo [ERROR] Build failed.
  if "%NOPAUSE%"=="0" pause
  exit /b 1
)
if exist "fuckgpt-go.exe~" del /f /q "fuckgpt-go.exe~" >nul 2>&1

echo.
echo [OK] Build succeeded: fuckgpt-go.exe
powershell -NoProfile -ExecutionPolicy Bypass -Command "if (Get-Process -Name 'fuckgpt-go' -ErrorAction SilentlyContinue) { Write-Host '[INFO] Server is running. Run the restart script to apply the new build.' } else { Write-Host '[INFO] Server is not running. Run the start script to launch it.' }"
if "%NOPAUSE%"=="0" pause
endlocal
exit /b 0
