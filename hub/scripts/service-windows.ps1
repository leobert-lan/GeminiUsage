<#
.SYNOPSIS
    Windows 本机运维脚本：管理 GeminiUsage Hub 的开机自启、后台静默启停与状态巡检。

.DESCRIPTION
    本脚本面向 Windows 单机非管理员场景，统一管理以下运行产物（均位于 hub\dist\，已被 .gitignore 忽略）：
      - 二进制：hub\dist\gemini-usage-hub-windows-amd64.exe
      - 持久化状态：hub\dist\data\hub-state.json（保留既有配置与 QQ 绑定）
      - 静默启动包装器：hub\dist\run-hub-hidden.vbs（无黑框后台拉起 + 单实例保护 + 日志滚存）
      - 运行日志：hub\dist\logs\hub.log（超过 5MB 时自动滚存为 hub.log.old）

    开机自启策略：
      1. 优先注册当前用户的 Windows 计划任务（GeminiUsageHub，登录触发、禁用电池限制、禁用 72h 超时强杀）。
      2. 若本机策略限制非管理员注册计划任务，自动降级为当前用户注册表自启项（HKCU:\Software\Microsoft\Windows\CurrentVersion\Run）。

.EXAMPLE
    .\hub\scripts\service-windows.ps1 install
    .\hub\scripts\service-windows.ps1 status
    .\hub\scripts\service-windows.ps1 restart
    .\hub\scripts\service-windows.ps1 logs
    .\hub\scripts\service-windows.ps1 uninstall
#>
param(
    [Parameter(Position = 0)]
    [ValidateSet("install", "uninstall", "start", "stop", "restart", "status", "logs")]
    [string]$Action = "status",

    [int]$Tail = 40
)

$ErrorActionPreference = "Stop"

$TaskName    = "GeminiUsageHub"
$RegRunPath  = "HKCU:\Software\Microsoft\Windows\CurrentVersion\Run"
$ProcessName = "gemini-usage-hub-windows-amd64"
$HubPort     = 8787
$HealthUrl   = "http://127.0.0.1:$HubPort/"

$HubDir   = Split-Path -Parent $PSScriptRoot
$DistDir  = Join-Path $HubDir "dist"
$ExePath  = Join-Path $DistDir "$ProcessName.exe"
$DataPath = Join-Path $DistDir "data\hub-state.json"
$LogDir   = Join-Path $DistDir "logs"
$LogPath  = Join-Path $LogDir "hub.log"
$VbsPath  = Join-Path $DistDir "run-hub-hidden.vbs"

function Assert-BinaryExists {
    if (-not (Test-Path $ExePath)) {
        throw "未找到可执行文件：$ExePath。请先执行 .\hub\scripts\build-jetson.ps1 编译。"
    }
}

function Write-HiddenLauncher {
    New-Item -ItemType Directory -Force -Path $LogDir | Out-Null
    New-Item -ItemType Directory -Force -Path (Split-Path -Parent $DataPath) | Out-Null

    # 使用 WScript.Shell 以窗口样式 0（隐藏）运行，彻底避免 Windows 登录时弹出控制台黑框。
    # 同步检查同名进程防止重复拉起；日志超过 5MB 时在启动前滚存为 hub.log.old。
    $vbsContent = @"
Option Explicit

Dim fso, shell, wmi, procs, logFile, oldLog, cmd
Set fso = CreateObject("Scripting.FileSystemObject")
Set shell = CreateObject("WScript.Shell")

' 单实例保护：若 Hub 已在运行则直接退出，避免 8787 端口冲突
Set wmi = GetObject("winmgmts:\\.\root\cimv2")
Set procs = wmi.ExecQuery("SELECT ProcessId FROM Win32_Process WHERE Name = '$ProcessName.exe'")
If procs.Count > 0 Then
    WScript.Quit 0
End If

If Not fso.FolderExists("$LogDir") Then
    fso.CreateFolder("$LogDir")
End If

logFile = "$LogPath"
oldLog = "$LogPath.old"
If fso.FileExists(logFile) Then
    If fso.GetFile(logFile).Size > 5242880 Then
        If fso.FileExists(oldLog) Then fso.DeleteFile oldLog, True
        fso.MoveFile logFile, oldLog
    End If
End If

shell.CurrentDirectory = "$DistDir"
cmd = "cmd.exe /c """"$ExePath"" -data ""$DataPath"" >> ""$LogPath"" 2>&1"""
shell.Run cmd, 0, False
"@

    # WSH 对 UTF-8 BOM 敏感，ASCII/本地编码写入最稳妥；路径若含非 ASCII 字符则使用 UTF-16LE (Unicode)。
    $vbsContent | Set-Content -Path $VbsPath -Encoding Unicode
}

function Get-HubProcess {
    Get-Process -Name $ProcessName -ErrorAction SilentlyContinue
}

function Get-AutostartState {
    $task = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    $regVal = (Get-ItemProperty -Path $RegRunPath -Name $TaskName -ErrorAction SilentlyContinue).$TaskName

    [PSCustomObject]@{
        TaskExists = ($null -ne $task)
        TaskState  = if ($task) { $task.State.ToString() } else { "None" }
        RegExists  = ($null -ne $regVal)
        RegValue   = $regVal
    }
}

function Start-HubService {
    Assert-BinaryExists
    Write-HiddenLauncher

    $existing = Get-HubProcess
    if ($existing) {
        Write-Host "[OK] GeminiUsage Hub 已在运行 (PID: $($existing.Id -join ', '))。"
        return
    }

    # 优先通过计划任务拉起：由系统 Schedule 服务直接派生，完全脱离当前终端生命周期/Job Object，
    # 同时直接验证开机自启的同一条执行链路；未注册计划任务时回退至 wscript 直接启动。
    $task = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    if ($task) {
        Start-ScheduledTask -TaskName $TaskName
    } else {
        Start-Process -FilePath "wscript.exe" -ArgumentList "`"$VbsPath`"" -WindowStyle Hidden
    }

    # 等待进程与 8787 端口就绪（最多 5 秒）
    for ($i = 0; $i -lt 25; $i++) {
        Start-Sleep -Milliseconds 200
        $proc = Get-HubProcess
        $conn = Get-NetTCPConnection -LocalPort $HubPort -State Listen -ErrorAction SilentlyContinue
        if ($proc -and $conn) {
            Write-Host "[OK] GeminiUsage Hub 已后台启动 (PID: $($proc.Id -join ', '), 端口: $HubPort)。"
            return
        }
    }

    $proc = Get-HubProcess
    if ($proc) {
        Write-Warning "进程已启动 (PID: $($proc.Id -join ', '))，但 5 秒内未检测到 $HubPort 监听，请运行 logs 查看日志。"
    } else {
        throw "启动失败：未检测到 $ProcessName 进程。请查看日志：$LogPath"
    }
}

function Stop-HubService {
    $procs = Get-HubProcess
    if (-not $procs) {
        Write-Host "[OK] GeminiUsage Hub 当前未运行。"
        return
    }

    Write-Host "正在停止 GeminiUsage Hub (PID: $($procs.Id -join ', '))..."
    $procs | Stop-Process -Force
    Start-Sleep -Milliseconds 400

    if (Get-HubProcess) {
        throw "停止进程失败，请手动检查 $ProcessName.exe。"
    }
    Write-Host "[OK] GeminiUsage Hub 已停止。"
}

function Install-Autostart {
    Assert-BinaryExists
    Write-HiddenLauncher

    $wscriptPath = Join-Path $env:SystemRoot "System32\wscript.exe"
    $installedViaTask = $false

    # 尝试注册当前用户计划任务（无管理员权限时部分系统策略可能拒绝，失败则自动降级至 HKCU Run）
    try {
        $action = New-ScheduledTaskAction -Execute $wscriptPath -Argument "`"$VbsPath`"" -WorkingDirectory $DistDir
        $trigger = New-ScheduledTaskTrigger -AtLogOn -User $env:USERNAME
        $settings = New-ScheduledTaskSettingsSet `
            -AllowStartIfOnBatteries `
            -DontStopIfGoingOnBatteries `
            -StartWhenAvailable `
            -ExecutionTimeLimit ([TimeSpan]::Zero) `
            -MultipleInstances IgnoreNew
        $principal = New-ScheduledTaskPrincipal -UserId $env:USERNAME -LogonType Interactive -RunLevel Limited

        Register-ScheduledTask `
            -TaskName $TaskName `
            -Action $action `
            -Trigger $trigger `
            -Settings $settings `
            -Principal $principal `
            -Description "GeminiUsage Hub 本机多账号额度总端（登录自动后台启动）" `
            -Force | Out-Null

        # 若此前存在注册表降级项，一并清理避免双触发
        if ((Get-ItemProperty -Path $RegRunPath -Name $TaskName -ErrorAction SilentlyContinue).$TaskName) {
            Remove-ItemProperty -Path $RegRunPath -Name $TaskName -ErrorAction SilentlyContinue
        }
        $installedViaTask = $true
        Write-Host "[OK] 已注册 Windows 计划任务开机自启：$TaskName（当前用户登录触发，无黑框后台运行）。"
    } catch {
        Write-Host "[INFO] 计划任务注册受当前权限策略限制（$($_.Exception.Message)），切换为当前用户注册表自启（HKCU\Run）。"
    }

    if (-not $installedViaTask) {
        $runCmd = "`"$wscriptPath`" `"$VbsPath`""
        Set-ItemProperty -Path $RegRunPath -Name $TaskName -Value $runCmd
        Write-Host "[OK] 已写入当前用户开机自启项：HKCU\...\Run\$TaskName -> $runCmd"
    }

    Start-HubService
}

function Uninstall-Autostart {
    Stop-HubService

    $task = Get-ScheduledTask -TaskName $TaskName -ErrorAction SilentlyContinue
    if ($task) {
        Unregister-ScheduledTask -TaskName $TaskName -Confirm:$false
        Write-Host "[OK] 已移除计划任务：$TaskName"
    }

    if ((Get-ItemProperty -Path $RegRunPath -Name $TaskName -ErrorAction SilentlyContinue).$TaskName) {
        Remove-ItemProperty -Path $RegRunPath -Name $TaskName
        Write-Host "[OK] 已移除注册表自启项：$TaskName"
    }

    if (Test-Path $VbsPath) {
        Remove-Item -Path $VbsPath -Force
        Write-Host "[OK] 已清理启动包装器：$VbsPath"
    }

    Write-Host "[OK] 卸载完成（数据文件 $DataPath 已保留）。"
}

function Show-Status {
    $auto = Get-AutostartState
    $procs = Get-HubProcess
    $listen = Get-NetTCPConnection -LocalPort $HubPort -State Listen -ErrorAction SilentlyContinue

    $httpOk = $false
    $httpCode = "-"
    try {
        $resp = Invoke-WebRequest -Uri $HealthUrl -UseBasicParsing -TimeoutSec 3
        $httpCode = $resp.StatusCode
        $httpOk = ($resp.StatusCode -eq 200)
    } catch {
        $httpCode = "Unreachable"
    }

    Write-Host "=== GeminiUsage Hub 本机服务状态 ==="
    Write-Host "二进制路径 : $ExePath"
    Write-Host "数据文件   : $DataPath (存在: $(Test-Path $DataPath))"
    Write-Host "日志文件   : $LogPath (存在: $(Test-Path $LogPath))"
    if ($auto.TaskExists) {
        Write-Host "开机自启   : 已启用（计划任务 $TaskName，状态: $($auto.TaskState)）"
    } elseif ($auto.RegExists) {
        Write-Host "开机自启   : 已启用（HKCU\Run\$TaskName -> $($auto.RegValue)）"
    } else {
        Write-Host "开机自启   : 未启用"
    }

    if ($procs) {
        Write-Host "运行进程   : 运行中 (PID: $($procs.Id -join ', '), 内存: $([math]::Round(($procs | Measure-Object WorkingSet64 -Sum).Sum / 1MB, 1)) MB)"
    } else {
        Write-Host "运行进程   : 未运行"
    }

    if ($listen) {
        $endpoints = ($listen | ForEach-Object { "$($_.LocalAddress):$($_.LocalPort)" } | Select-Object -Unique) -join ', '
        Write-Host "端口监听   : 已监听 ($endpoints)"
    } else {
        Write-Host "端口监听   : 未监听 ($HubPort)"
    }

    Write-Host "HTTP 健康  : $(if ($httpOk) { "正常 (HTTP $httpCode)" } else { "异常 ($httpCode)" }) [$HealthUrl]"
}

function Show-Logs {
    if (-not (Test-Path $LogPath)) {
        Write-Host "日志文件尚不存在：$LogPath"
        return
    }
    Get-Content -Path $LogPath -Tail $Tail -Encoding UTF8
}

switch ($Action) {
    "install"   { Install-Autostart }
    "uninstall" { Uninstall-Autostart }
    "start"     { Start-HubService }
    "stop"      { Stop-HubService }
    "restart"   { Stop-HubService; Start-HubService }
    "status"    { Show-Status }
    "logs"      { Show-Logs }
}
