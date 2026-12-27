# Run the Go backend directly from source via `go run` in the kafa env.
$ErrorActionPreference = "Stop"
Set-Location (Split-Path -Parent $PSScriptRoot)
conda run -n kafa go run . --host 0.0.0.0 --port 8000
