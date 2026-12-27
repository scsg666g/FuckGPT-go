@echo off
rem Build and run FuckGPT Go backend using the conda "kafa" environment toolchain.
setlocal
cd /d "%~dp0"
conda run -n kafa go build -o fuckgpt-go.exe . || exit /b 1
conda run -n kafa .\fuckgpt-go.exe --host 0.0.0.0 --port 8000
