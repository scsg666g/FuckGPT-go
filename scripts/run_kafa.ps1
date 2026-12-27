# Build and run the Go port with the conda "kafa" environment.
$ErrorActionPreference = "Stop"
Set-Location (Split-Path -Parent $PSScriptRoot)
conda run -n kafa go build -o fuckgpt-go.exe .
if ($LASTEXITCODE -ne 0) { exit $LASTEXITCODE }
conda run -n kafa .\fuckgpt-go.exe --host 0.0.0.0 --port 8000
