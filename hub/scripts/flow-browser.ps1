<#
.SYNOPSIS
    管理本机托管的 Google Flow 视频积分隔离浏览器目录（无扩展、非常驻）。

.DESCRIPTION
    本脚本配合 GeminiUsage Go 总端内部的原生 CDP 引擎（internal/flowcdp）使用：
      - 每个账号独占一个隔离的 Chrome 用户目录（默认 hub\dist\data\flow-profiles\<id>），
        与日常使用的 Chrome Profile 完全隔离，无需安装任何浏览器扩展，也无需常驻多窗口。
      - login <id>：弹出正规 Chrome 窗口打开 https://labs.google/fx/tools/flow，
        完成对应 Google 账号登录并看到积分后直接关闭窗口即可；
        之后总端会在需要时按需无头拉起 5 秒读取积分并立刻退出。

.EXAMPLE
    .\hub\scripts\flow-browser.ps1 status
    .\hub\scripts\flow-browser.ps1 login leo
    .\hub\scripts\flow-browser.ps1 login bob
    .\hub\scripts\flow-browser.ps1 login evan
    .\hub\scripts\flow-browser.ps1 test leo
    .\hub\scripts\flow-browser.ps1 test all
#>
param(
    [Parameter(Position = 0)]
    [ValidateSet("status", "login", "test")]
    [string]$Action = "status",

    [Parameter(Position = 1)]
    [string]$Profile = "",

    [string]$HubUrl = "http://127.0.0.1:8787",
    [string]$ChromePath = "",
    [string]$ProfilesDir = ""
)

$ErrorActionPreference = "Stop"

$HubDir = Split-Path -Parent $PSScriptRoot
if ([string]::IsNullOrWhiteSpace($ProfilesDir)) {
    $ProfilesDir = Join-Path $HubDir "dist\data\flow-profiles"
}

function Resolve-ChromeExe {
    if (-not [string]::IsNullOrWhiteSpace($ChromePath) -and (Test-Path $ChromePath)) {
        return $ChromePath
    }
    $candidates = @(
        (Join-Path $env:ProgramFiles "Google\Chrome\Application\chrome.exe"),
        (Join-Path ${env:ProgramFiles(x86)} "Google\Chrome\Application\chrome.exe"),
        (Join-Path $env:LocalAppData "Google\Chrome\Application\chrome.exe"),
        (Join-Path ${env:ProgramFiles(x86)} "Microsoft\Edge\Application\msedge.exe"),
        (Join-Path $env:ProgramFiles "Microsoft\Edge\Application\msedge.exe")
    )
    foreach ($c in $candidates) {
        if ($c -and (Test-Path $c)) { return $c }
    }
    throw "未在本机检测到 Chrome 或 Edge，请通过 -ChromePath 指定浏览器路径。"
}

function Assert-ProfileId {
    if ([string]::IsNullOrWhiteSpace($Profile)) {
        throw "请指定账号实例 ID，例如：.\hub\scripts\flow-browser.ps1 $Action leo"
    }
    if ($Profile -notmatch '^[a-zA-Z0-9_-]+$') {
        throw "账号实例 ID 只能包含字母、数字、下划线或连字符：$Profile"
    }
}

switch ($Action) {
    "status" {
        $exe = Resolve-ChromeExe
        Write-Host "=== 本机浏览器：$exe ===" -ForegroundColor Cyan
        Write-Host "=== 隔离目录：$ProfilesDir ===" -ForegroundColor Cyan
        try {
            $resp = Invoke-RestMethod -Uri "$HubUrl/api/flow/status" -TimeoutSec 5
            foreach ($p in $resp.status.profiles) {
                if ($p.hasProfile) {
                    Write-Host ("  [已初始化] {0,-10} ({1}) -> {2}" -f $p.id, $p.email, $p.profileDir) -ForegroundColor Green
                } else {
                    Write-Host ("  [待登录]   {0,-10} ({1}) -> {2}" -f $p.id, $p.email, $p.profileDir) -ForegroundColor Yellow
                }
            }
        } catch {
            Write-Host "（总端未运行，改为直接检查本地目录）" -ForegroundColor DarkGray
            if (Test-Path $ProfilesDir) {
                Get-ChildItem -Directory $ProfilesDir | ForEach-Object {
                    $hasPref = Test-Path (Join-Path $_.FullName "Default\Preferences")
                    $tag = if ($hasPref) { "[已初始化]" } else { "[空目录]  " }
                    Write-Host ("  {0} {1,-10} -> {2}" -f $tag, $_.Name, $_.FullName)
                }
            } else {
                Write-Host "  尚未初始化任何 Flow 登录目录。"
            }
        }
    }

    "login" {
        Assert-ProfileId
        $exe = Resolve-ChromeExe
        $id = $Profile.ToLower()
        $dir = Join-Path $ProfilesDir $id
        New-Item -ItemType Directory -Force -Path $dir | Out-Null
        Write-Host "正在为账号 [$id] 弹出独立 Chrome 窗口登录 Google Flow..." -ForegroundColor Cyan
        Write-Host "操作步骤：在弹出的窗口中登录对应 Google 账号，确认页面显示 Google Flow 点数后，直接关闭该窗口即可。" -ForegroundColor Yellow
        Start-Process -FilePath $exe -ArgumentList @(
            "--user-data-dir=$dir",
            "--no-first-run",
            "--no-default-browser-check",
            "https://labs.google/fx/tools/flow"
        ) -Wait
        Write-Host "[OK] 独立登录窗口已关闭，正在触发一次验证采集..." -ForegroundColor Green
        try {
            $res = Invoke-RestMethod -Method Post -Uri "$HubUrl/api/flow/refresh" -ContentType "application/json" -Body (@{ targetId = $id } | ConvertTo-Json -Compress) -TimeoutSec 45
            $res.results | ForEach-Object {
                Write-Host ("  [{0}] ok={1} {2}" -f $_.Profile.id, $_.OK, $_.Message)
            }
        } catch {
            Write-Warning "验证调用总端失败（总端可能未启动或尚未完成登录）：$_"
        }
    }

    "test" {
        $target = if ([string]::IsNullOrWhiteSpace($Profile)) { "all" } else { $Profile.ToLower() }
        Write-Host "正在通过总端触发无头 Chrome CDP 采集 Flow 积分（target=$target）..." -ForegroundColor Cyan
        $res = Invoke-RestMethod -Method Post -Uri "$HubUrl/api/flow/refresh" -ContentType "application/json" -Body (@{ targetId = $target } | ConvertTo-Json -Compress) -TimeoutSec 90
        Write-Host ("汇总：成功 {0} / {1}" -f $res.okCount, $res.total) -ForegroundColor Cyan
        foreach ($r in $res.results) {
            $color = if ($r.OK) { "Green" } else { "Yellow" }
            Write-Host ("  [{0}] {1}" -f $r.Profile.id, $r.Message) -ForegroundColor $color
        }
    }
}
