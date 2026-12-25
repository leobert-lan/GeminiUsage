# Cross-compile GeminiUsage Hub for Jetson Orin Nano (Linux ARM64) and Windows AMD64
$ErrorActionPreference = "Stop"

$HubDir = Split-Path -Parent $PSScriptRoot
$DistDir = Join-Path $HubDir "dist"
New-Item -ItemType Directory -Force -Path $DistDir | Out-Null

# Release Windows executable lock if a local Hub instance is currently running.
$running = Get-Process -Name "gemini-usage-hub-windows-amd64" -ErrorAction SilentlyContinue
if ($running) {
    Write-Host "Stopping running local gemini-usage-hub-windows-amd64.exe (PID: $($running.Id -join ', '))..."
    $running | Stop-Process -Force
    Start-Sleep -Milliseconds 400
}

Push-Location $HubDir
try {
    $env:CGO_ENABLED = "0"
    $env:GOPROXY = "off"

    Write-Host "Building Linux ARM64 binary (Jetson Orin Nano)..."
    $env:GOOS = "linux"
    $env:GOARCH = "arm64"
    go build -trimpath -ldflags="-s -w" -o (Join-Path $DistDir "gemini-usage-hub-linux-arm64") .

    Write-Host "Building Windows AMD64 binary (local test)..."
    $env:GOOS = "windows"
    $env:GOARCH = "amd64"
    go build -trimpath -ldflags="-s -w" -o (Join-Path $DistDir "gemini-usage-hub-windows-amd64.exe") .

    Write-Host "Build completed."
    Get-ChildItem $DistDir | Format-Table Name, Length, LastWriteTime
} finally {
    Remove-Item Env:GOOS -ErrorAction SilentlyContinue
    Remove-Item Env:GOARCH -ErrorAction SilentlyContinue
    Remove-Item Env:CGO_ENABLED -ErrorAction SilentlyContinue
    Remove-Item Env:GOPROXY -ErrorAction SilentlyContinue
    Pop-Location
}
