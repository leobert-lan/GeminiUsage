<#
.SYNOPSIS
    管理本机 WSL2（GeminiAgyWSL）中隔离的官方 Antigravity CLI (agy) 多账号受控实例。

.DESCRIPTION
    本脚本面向 GeminiUsage 架构 A：
      - 将 Antigravity 编程额度采集从脆弱的 Chrome 网页弹窗模拟迁移至本机无头 Debian WSL2；
      - 每个 Google 账号独占一个独立 Linux HOME 目录（/var/lib/agy-profiles/<id>），
        因发行版配置 systemd=false 且无桌面钥匙串服务，官方 agy CLI 自动将各账号 OAuth
        凭证隔离落盘到各自 $HOME/.gemini/ 下，与宿主 Windows Credential Manager 完全隔离。

.EXAMPLE
    .\hub\scripts\wsl-agy.ps1 status
    .\hub\scripts\wsl-agy.ps1 login leo
    .\hub\scripts\wsl-agy.ps1 usage leo
    .\hub\scripts\wsl-agy.ps1 usage leo -Json
    .\hub\scripts\wsl-agy.ps1 logout leo
    .\hub\scripts\wsl-agy.ps1 update
#>
param(
    [Parameter(Position = 0)]
    [ValidateSet("status", "login", "logout", "usage", "update")]
    [string]$Action = "status",

    [Parameter(Position = 1)]
    [string]$Profile = "",

    [string]$Distro = "GeminiAgyWSL",
    [string]$BinaryPath = "/usr/local/bin/agy",
    [string]$ProfilesRoot = "/var/lib/agy-profiles",
    [switch]$Json
)

$ErrorActionPreference = "Stop"

function Assert-DistroReady {
    & wsl.exe -d $Distro -- /bin/true 2>$null
    if ($LASTEXITCODE -ne 0) {
        throw "未找到或无法启动 WSL2 发行版 '$Distro'。请先完成发行版导入或指定 -Distro 参数。"
    }
}

function Assert-ProfileId {
    if ([string]::IsNullOrWhiteSpace($Profile)) {
        throw "请指定账号实例 ID，例如：.\hub\scripts\wsl-agy.ps1 $Action leo"
    }
    if ($Profile -notmatch '^[a-zA-Z0-9_-]+$') {
        throw "账号实例 ID 只能包含字母、数字、下划线或连字符：$Profile"
    }
}

function Get-ProfileEnvArgs([string]$id) {
    $homeDir = "$ProfilesRoot/$($id.ToLower())"
    return @(
        "HOME=$homeDir",
        "XDG_CONFIG_HOME=$homeDir/.config",
        "XDG_CACHE_HOME=$homeDir/.cache",
        "XDG_DATA_HOME=$homeDir/.local/share"
    )
}

Assert-DistroReady

switch ($Action) {
    "status" {
        Write-Host "=== WSL 发行版：$Distro ===" -ForegroundColor Cyan
        $ver = (& wsl.exe -d $Distro -- $BinaryPath --version 2>&1) -join " "
        Write-Host "agy 版本：$ver"
        Write-Host ""
        Write-Host "=== 隔离账号目录 ($ProfilesRoot) ===" -ForegroundColor Cyan
        & wsl.exe -d $Distro -- mkdir -p $ProfilesRoot
        $names = & wsl.exe -d $Distro -- ls -1 $ProfilesRoot 2>$null
        foreach ($rawName in $names) {
            $name = "$rawName".Trim()
            if ([string]::IsNullOrWhiteSpace($name)) { continue }
            $homeDir = "$ProfilesRoot/$name"
            $envArgs = Get-ProfileEnvArgs $name
            $prevEAP = $ErrorActionPreference
            $ErrorActionPreference = "Continue"
            $outLines = & wsl.exe -d $Distro -- /usr/bin/env @envArgs NO_COLOR=1 $BinaryPath login --status 2>&1
            $code = $LASTEXITCODE
            $ErrorActionPreference = $prevEAP
            $joined = ($outLines | ForEach-Object { "$_" }) -join " "
            if ($code -eq 0 -and $joined -notmatch '(?i)not signed in|please sign in|error:') {
                Write-Host ("  [已登录] {0,-12} ({1}) {2}" -f $name, $homeDir, $joined.Trim()) -ForegroundColor Green
            } else {
                Write-Host ("  [未登录] {0,-12} ({1})" -f $name, $homeDir) -ForegroundColor Yellow
            }
        }
    }

    "login" {
        Assert-ProfileId
        $id = $Profile.ToLower()
        $homeDir = "$ProfilesRoot/$id"
        wsl.exe -d $Distro -- mkdir -p "$homeDir/.config" "$homeDir/.cache" "$homeDir/.local/share"
        Write-Host "正在为隔离实例 [$id] 启动官方 agy 无浏览器登录流程（HOME=$homeDir）..." -ForegroundColor Cyan
        Write-Host "操作步骤：复制下方输出的 Google 授权链接，用该账号对应的 Chrome Profile 打开授权，再将授权码粘贴回终端即可。" -ForegroundColor Yellow
        $envArgs = Get-ProfileEnvArgs $id
        & wsl.exe -d $Distro -- /usr/bin/env @envArgs $BinaryPath login --no-browser
    }

    "logout" {
        Assert-ProfileId
        $id = $Profile.ToLower()
        $envArgs = Get-ProfileEnvArgs $id
        & wsl.exe -d $Distro -- /usr/bin/env @envArgs $BinaryPath logout
    }

    "usage" {
        Assert-ProfileId
        $id = $Profile.ToLower()
        $homeDir = "$ProfilesRoot/$id"
        wsl.exe -d $Distro -- mkdir -p "$homeDir/.config" "$homeDir/.cache" "$homeDir/.local/share"
        $envArgs = Get-ProfileEnvArgs $id
        if ($Json) {
            & wsl.exe -d $Distro -- /usr/bin/env @envArgs NO_COLOR=1 $BinaryPath usage --json
        } else {
            & wsl.exe -d $Distro -- /usr/bin/env @envArgs $BinaryPath usage
        }
    }

    "update" {
        Write-Host "正在更新 $Distro 中的官方 agy CLI..." -ForegroundColor Cyan
        & wsl.exe -d $Distro -- $BinaryPath update
    }
}
