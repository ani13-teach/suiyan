@echo off
setlocal EnableExtensions
set "SUIYAN_UPDATE_SCRIPT=%~f0"
powershell.exe -NoLogo -NoProfile -ExecutionPolicy Bypass -Command "$source = [IO.File]::ReadAllText($env:SUIYAN_UPDATE_SCRIPT); & ([scriptblock]::Create(($source -split '(?m)^# POWERSHELL\r?$', 2)[1]))"
set "RESULT=%ERRORLEVEL%"
echo.
if /i not "%~1"=="--no-pause" pause
exit /b %RESULT%
# POWERSHELL
$ErrorActionPreference = 'Stop'
$root = Split-Path -LiteralPath $env:SUIYAN_UPDATE_SCRIPT
$target = Join-Path $root 'suiyan.exe'
$candidate = Join-Path $root 'suiyan.candidate.exe'
$backup = Join-Path $root ('suiyan-update-' + [guid]::NewGuid().ToString('N') + '.tmp')
$mutex = $null
$locked = $false
$replaced = $false
$hadOriginal = $false
$stopped = $false
$started = $null
$result = 1

function Stop-App($app) {
    if ($app.HasExited) { return }
    if ($app.CloseMainWindow()) {
        if ($app.WaitForExit(3000)) { return }
    }
    if (-not $app.HasExited) { $app.Kill() }
    if (-not $app.WaitForExit(10000)) {
        throw "Process $($app.Id) did not exit."
    }
}

try {
    $sha = [Security.Cryptography.SHA256]::Create()
    try {
        $key = [BitConverter]::ToString($sha.ComputeHash([Text.Encoding]::UTF8.GetBytes($root.ToLowerInvariant()))).Replace('-', '')
    } finally {
        $sha.Dispose()
    }
    $mutex = New-Object Threading.Mutex($false, "Local\Suiyan.Update.$key")
    try { $locked = $mutex.WaitOne(0) }
    catch [Threading.AbandonedMutexException] { $locked = $true }
    if (-not $locked) { throw 'Another update is already running for this folder.' }

    Set-Location -LiteralPath $root
    Write-Host '[1/4] Building and testing. The running app stays open until the build succeeds.'
    & $env:ComSpec /d /c 'call build.bat'
    if ($LASTEXITCODE -ne 0) { throw "Build failed (exit $LASTEXITCODE). The installed app was not changed." }
    if (-not (Test-Path -LiteralPath $candidate -PathType Leaf)) { throw 'Build produced no suiyan.candidate.exe.' }
    if ((Get-Item -LiteralPath $candidate).Length -eq 0) { throw 'Build produced an empty executable.' }

    Write-Host '[2/4] Closing the app in this folder.'
    $apps = @(Get-Process -Name 'suiyan', 'suiyan.candidate' -ErrorAction SilentlyContinue)
    foreach ($app in $apps) {
        $appPath = $app.Path
        if (-not $appPath) { throw "Cannot identify process $($app.Id). Close it manually and retry." }
        if ($appPath -ine $target -and $appPath -ine $candidate) {
            throw "Suiyan is running from another folder: $appPath. Close it and retry."
        }
    }
    $hadOriginal = Test-Path -LiteralPath $target -PathType Leaf
    foreach ($app in $apps) {
        Stop-App $app
        $stopped = $true
    }

    Write-Host '[3/4] Replacing suiyan.exe. Configuration files are kept.'
    if ($hadOriginal) {
        [IO.File]::Replace($candidate, $target, $backup)
    } else {
        [IO.File]::Move($candidate, $target)
    }
    $replaced = $true

    Write-Host '[4/4] Starting the updated app.'
    $started = Start-Process -FilePath $target -WorkingDirectory $root -PassThru
    Start-Sleep -Seconds 3
    if ($started.HasExited) { throw "The updated app exited during startup (exit $($started.ExitCode))." }
    if (Test-Path -LiteralPath $backup) { Remove-Item -LiteralPath $backup -Force }
    $result = 0
    Write-Host "[OK] Updated and started: $target"
} catch {
    Write-Host "[ERROR] $($_.Exception.Message)" -ForegroundColor Red
    try {
        if ($replaced) {
            if ($null -ne $started) { Stop-App $started }
            if ($hadOriginal) {
                # Preserve a true null path when calling the .NET string overload.
                [IO.File]::Replace($backup, $target, [System.Management.Automation.Language.NullString]::Value)
                Write-Host '[RESTORED] The previous executable has been restored.'
            } else {
                Remove-Item -LiteralPath $target -Force
                Write-Host '[RESTORED] The failed executable has been removed.'
            }
        }
        if ($stopped -and $hadOriginal) {
            $null = Start-Process -FilePath $target -WorkingDirectory $root -PassThru
            Write-Host '[RESTORED] The previous app has been restarted.'
        }
    } catch {
        Write-Host "[ERROR] Recovery failed: $($_.Exception.Message)" -ForegroundColor Red
        if (Test-Path -LiteralPath $backup) { Write-Host "Previous executable saved at: $backup" }
    }
} finally {
    if ($locked) { $mutex.ReleaseMutex() }
    if ($null -ne $mutex) { $mutex.Dispose() }
}
exit $result
