# Cross-compile GeminiUsage Hub for Jetson Orin Nano (Linux ARM64) and Windows AMD64
$ErrorActionPreference = "Stop"

$HubDir = Split-Path -Parent $PSScriptRoot
$DistDir = Join-Path $HubDir "dist"
New-Item -ItemType Directory -Force -Path $DistDir | Out-Null

Push-Location $HubDir
try {
    Write-Host "Building Linux ARM64 binary (Jetson Orin Nano)..."
    $env:GOOS = "linux"
    $env:GOARCH = "arm64"
    $env:CGO_ENABLED = "0"
    go build -trimpath -ldflags="-s -w" -o (Join-Path $DistDir "gemini-usage-hub-linux-arm64") .

    Write-Host "Building Windows AMD64 binary (local test)..."
    $env:GOOS = "windows"
    $env:GOARCH = "amd64"
    $env:CGO_ENABLED = "0"
    go build -trimpath -ldflags="-s -w" -o (Join-Path $DistDir "gemini-usage-hub-windows-amd64.exe") .

    Get-ChildItem $DistDir | Format-Table Name, Length, LastWriteTime
} finally {
    Remove-Item Env:GOOS -ErrorAction SilentlyContinue
    Remove-Item Env:GOARCH -ErrorAction SilentlyContinue
    Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue
    Pop-Location
}
