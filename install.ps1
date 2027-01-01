# GBC Server (gbcserver-go) interactive & unattended installer for Windows (PowerShell 5.1 & 7+).
# Interactive (default in an interactive terminal):
#   irm https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.ps1 | iex
# Unattended (local script):
#   .\install.ps1 -Yes -Version v1.2.6 -HttpPort 8080 -Start
# Unattended (via irm | iex using environment variables):
#   $env:GBC_NONINTERACTIVE='1'; $env:GBC_HTTP_PORT='8080'; $env:GBC_START='1'; irm https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.ps1 | iex

param(
    [string]$Version = $env:GBC_VERSION,
    [string]$Repo = $(if ($env:GBC_REPO) { $env:GBC_REPO } else { 'zhenxun321/gbcserver-go' }),
    [string]$Mirror = $env:GBC_MIRROR,
    [string]$InstallDir = $(if ($env:GBC_INSTALL_DIR) { $env:GBC_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'gbcserver' }),
    [string]$DataDir = $env:GBC_DATA_DIR,
    [string]$HttpPort = $env:GBC_HTTP_PORT,
    [string]$Lang = $env:GBC_LANG,
    [switch]$Start,
    [switch]$Autostart,
    [switch]$NoPath,
    [switch]$Interactive,
    [switch]$Yes,
    [switch]$NonInteractive,
    [switch]$Uninstall,
    [switch]$Purge,
    [switch]$SkipChecksum,
    [switch]$Help
)

$ErrorActionPreference = 'Stop'

if (-not $Start -and $env:GBC_START -eq '1') { $Start = $true }
if (-not $Autostart -and $env:GBC_AUTOSTART -eq '1') { $Autostart = $true }
if (-not $NoPath -and $env:GBC_NO_PATH -eq '1') { $NoPath = $true }
if (-not $SkipChecksum -and $env:GBC_SKIP_CHECKSUM -eq '1') { $SkipChecksum = $true }
if (-not $NonInteractive -and ($Yes -or $env:GBC_NONINTERACTIVE -eq '1' -or $env:CI -eq 'true')) {
    $NonInteractive = $true
}
if ($Interactive) {
    $NonInteractive = $false
}

function Resolve-UiLang([string]$ExplicitLang) {
    if (-not [string]::IsNullOrWhiteSpace($ExplicitLang)) {
        if ($ExplicitLang.Trim().ToLowerInvariant().StartsWith('zh')) { return 'zh' }
        return 'en'
    }

    # Note: Windows PowerShell 5.1 may downgrade CurrentUICulture to en-US under UTF-8 console (CP65001)
    # even on Chinese Windows, while CurrentCulture still reflects the user's regional/language setting.
    $primaryCultures = @()
    try {
        $uiCulture = [System.Globalization.CultureInfo]::CurrentUICulture.Name
        if (-not [string]::IsNullOrWhiteSpace($uiCulture)) { $primaryCultures += $uiCulture }
    } catch {}
    try {
        $curCulture = [System.Globalization.CultureInfo]::CurrentCulture.Name
        if (-not [string]::IsNullOrWhiteSpace($curCulture)) { $primaryCultures += $curCulture }
    } catch {}
    foreach ($c in $primaryCultures) {
        if ($c.Trim().ToLowerInvariant().StartsWith('zh')) { return 'zh' }
    }
    if ($primaryCultures.Count -gt 0) {
        foreach ($envLoc in @($env:LC_ALL, $env:LC_MESSAGES, $env:LANG, $env:LANGUAGE)) {
            if (-not [string]::IsNullOrWhiteSpace($envLoc) -and $envLoc.Trim().ToLowerInvariant().StartsWith('zh')) { return 'zh' }
        }
        return 'en'
    }

    $candidates = @()
    try {
        $instUi = [System.Globalization.CultureInfo]::InstalledUICulture.Name
        if (-not [string]::IsNullOrWhiteSpace($instUi)) { $candidates += $instUi }
    } catch {}
    try {
        $winLocale = (Get-WinSystemLocale).Name
        if (-not [string]::IsNullOrWhiteSpace($winLocale)) { $candidates += $winLocale }
    } catch {}
    foreach ($envLoc in @($env:LC_ALL, $env:LC_MESSAGES, $env:LANG, $env:LANGUAGE)) {
        if (-not [string]::IsNullOrWhiteSpace($envLoc)) { $candidates += $envLoc }
    }

    foreach ($cand in $candidates) {
        $norm = $cand.Trim().ToLowerInvariant()
        if ([string]::IsNullOrWhiteSpace($norm) -or $norm -eq 'c' -or $norm.StartsWith('c.') -or $norm -eq 'posix' -or $norm.StartsWith('posix.')) {
            continue
        }
        if ($norm.StartsWith('zh')) {
            return 'zh'
        }
        return 'en'
    }

    return 'en'
}

$script:UiLang = Resolve-UiLang -ExplicitLang $Lang

function T([string]$Zh, [string]$En) {
    if ($script:UiLang -eq 'zh') { return $Zh }
    return $En
}

function Write-Info([string]$Message) {
    Write-Host "[gbcserver] $Message" -ForegroundColor Cyan
}

function Write-Warn([string]$Message) {
    $prefix = T '警告：' 'WARNING: '
    Write-Host "[gbcserver] $prefix$Message" -ForegroundColor Yellow
}

function Show-Usage {
    if ($script:UiLang -eq 'zh') {
        @'
GBC Server (gbcserver-go) Windows 交互式与无人值守安装脚本

用法：
  install.ps1 [选项]

选项：
  -Interactive        强制进入交互式安装向导。
  -Yes                无人值守模式；直接使用默认值或已传入参数，不弹出交互提示。
  -NonInteractive     同 -Yes。
  -Lang <zh|en>       指定安装提示语言（默认自动检测 Windows 系统语言）。
  -Version <tag>      安装指定发布版本（如 v1.2.6）。默认安装最新正式版。
  -Mirror <url>       GitHub 下载代理前缀（如 https://gh-proxy.com/）。
  -InstallDir <dir>   程序安装目录。默认：%LOCALAPPDATA%\gbcserver
  -DataDir <dir>      自定义运行数据目录（用于 httpport/start/autostart）。
  -HttpPort <port>    安装后设置 HTTP 端口（执行 gbcserver.exe httpport <port>）。
  -Start              安装完成后以托盘模式启动（gbcserver.exe start --tray）。
  -Autostart          配置当前用户开机自启（gbcserver.exe install-autostart）。
  -NoPath             不将安装目录加入当前用户 PATH。
  -Uninstall          停止并卸载 gbcserver 主程序、文档、插件及 PATH 条目。
  -Purge              配合 -Uninstall 使用，同时删除运行数据目录。
  -SkipChecksum       跳过 SHA256SUMS.txt 校验（仅用于无校验清单的旧版发行版）。
  -Help               显示此帮助信息。

环境变量（适用于 irm ... | iex）：
  GBC_REPO, GBC_VERSION, GBC_MIRROR, GBC_INSTALL_DIR, GBC_DATA_DIR,
  GBC_HTTP_PORT, GBC_LANG, GBC_START=1, GBC_AUTOSTART=1, GBC_NO_PATH=1,
  GBC_SKIP_CHECKSUM=1, GBC_NONINTERACTIVE=1
'@ | Write-Host
    } else {
        @'
GBC Server (gbcserver-go) Windows Interactive & Unattended Installer

Usage:
  install.ps1 [options]

Options:
  -Interactive        Force interactive installation wizard.
  -Yes                Non-interactive mode; accept defaults / passed options without prompts.
  -NonInteractive     Alias for -Yes.
  -Lang <zh|en>       Set installer prompt language (auto-detected from Windows locale by default).
  -Version <tag>      Install a specific release tag (e.g. v1.2.6). Default: latest release.
  -Mirror <url>       GitHub download proxy prefix (e.g. https://gh-proxy.com/).
  -InstallDir <dir>   Target installation directory. Default: %LOCALAPPDATA%\gbcserver
  -DataDir <dir>      Custom runtime data directory (passed to httpport/start/autostart).
  -HttpPort <port>    Set HTTP port after install (runs: gbcserver.exe httpport <port>).
  -Start              Start gbcserver in tray mode after install (gbcserver.exe start --tray).
  -Autostart          Install current-user autostart entry (gbcserver.exe install-autostart).
  -NoPath             Do not add InstallDir to the current user's PATH.
  -Uninstall          Stop and remove gbcserver binary, docs, plugins, and PATH entry.
  -Purge              With -Uninstall, also remove the runtime data directory.
  -SkipChecksum       Skip SHA-256 verification against SHA256SUMS.txt (only for legacy releases).
  -Help               Show this help message.

Environment variables (for irm ... | iex):
  GBC_REPO, GBC_VERSION, GBC_MIRROR, GBC_INSTALL_DIR, GBC_DATA_DIR,
  GBC_HTTP_PORT, GBC_LANG, GBC_START=1, GBC_AUTOSTART=1, GBC_NO_PATH=1,
  GBC_SKIP_CHECKSUM=1, GBC_NONINTERACTIVE=1
'@ | Write-Host
    }
}

if ($Help) {
    Show-Usage
    return
}

try {
    [Net.ServicePointManager]::SecurityProtocol = [Net.ServicePointManager]::SecurityProtocol -bor [Net.SecurityProtocolType]::Tls12
} catch {
    # Ignore on newer .NET runtimes that manage TLS automatically.
}

function Test-InteractiveHost {
    if (-not [Environment]::UserInteractive) { return $false }
    try {
        if ([Console]::IsInputRedirected) { return $false }
    } catch {
        # Ignore if Console API is unavailable in some hosts.
    }
    return $true
}

function Read-InputWithDefault([string]$Prompt, [string]$DefaultValue) {
    $display = if ([string]::IsNullOrWhiteSpace($DefaultValue)) { $Prompt } else { "$Prompt [$DefaultValue]" }
    $raw = Read-Host -Prompt $display
    if ([string]::IsNullOrWhiteSpace($raw)) {
        return $DefaultValue
    }
    return $raw.Trim()
}

function Read-Confirm([string]$Prompt, [bool]$DefaultYes) {
    $hint = if ($DefaultYes) { 'Y/n' } else { 'y/N' }
    while ($true) {
        $raw = Read-Host -Prompt "$Prompt [$hint]"
        if ([string]::IsNullOrWhiteSpace($raw)) {
            return $DefaultYes
        }
        switch ($raw.Trim().ToLowerInvariant()) {
            'y'   { return $true }
            'yes' { return $true }
            '是'  { return $true }
            'n'   { return $false }
            'no'  { return $false }
            '否'  { return $false }
            default { Write-Host (T '请输入 y 或 n。' 'Please enter y or n.') -ForegroundColor Yellow }
        }
    }
}

function Test-ValidPort([string]$PortValue) {
    $parsed = 0
    if (-not [int]::TryParse($PortValue, [ref]$parsed)) { return $false }
    return ($parsed -ge 1 -and $parsed -le 65535)
}

function Get-WindowsTarget {
    $arch = $null
    try {
        $arch = [System.Runtime.InteropServices.RuntimeInformation]::OSArchitecture.ToString().ToLowerInvariant()
    } catch {
        $arch = $null
    }

    if ([string]::IsNullOrWhiteSpace($arch)) {
        $raw = if ($env:PROCESSOR_ARCHITEW6432) { $env:PROCESSOR_ARCHITEW6432 } else { $env:PROCESSOR_ARCHITECTURE }
        switch ($raw.ToUpperInvariant()) {
            'AMD64' { $arch = 'x64' }
            'ARM64' { $arch = 'arm64' }
            'X86'   { $arch = 'x86' }
            default { throw (T "不支持的 Windows 架构：$raw" "Unsupported Windows architecture: $raw") }
        }
    }

    switch ($arch) {
        'x64'   { return 'windows-amd64' }
        'arm64' { return 'windows-arm64' }
        'x86'   { return 'windows-386' }
        default { throw (T "不支持的 Windows 架构：$arch" "Unsupported Windows architecture: $arch") }
    }
}

function Apply-Mirror([string]$Url) {
    if ([string]::IsNullOrWhiteSpace($Mirror)) {
        return $Url
    }
    if ($Mirror.EndsWith('/')) {
        return "$Mirror$Url"
    }
    return "$Mirror/$Url"
}

function Resolve-ReleaseVersion([string]$InputVersion) {
    if (-not [string]::IsNullOrWhiteSpace($InputVersion)) {
        if ($InputVersion.StartsWith('v')) { return $InputVersion }
        return "v$InputVersion"
    }

    Write-Info (T "正在从 GitHub ($Repo) 查询最新版本..." "Querying latest release from GitHub ($Repo)...")
    $apiUrl = "https://api.github.com/repos/$Repo/releases/latest"
    $headers = @{
        'Accept'     = 'application/vnd.github+json'
        'User-Agent' = 'gbcserver-installer'
    }
    try {
        $release = Invoke-RestMethod -Uri $apiUrl -Headers $headers -TimeoutSec 20
        if ($release -and -not [string]::IsNullOrWhiteSpace($release.tag_name)) {
            return $release.tag_name
        }
    } catch {
        Write-Warn (T "GitHub API 请求失败（$($_.Exception.Message)），正在回退到 releases/latest 重定向解析..." "GitHub API request failed ($($_.Exception.Message)); falling back to releases/latest redirect...")
    }

    $latestUrl = Apply-Mirror "https://github.com/$Repo/releases/latest"
    $req = [System.Net.HttpWebRequest]::Create($latestUrl)
    $req.UserAgent = 'gbcserver-installer'
    $req.AllowAutoRedirect = $true
    $req.Timeout = 20000
    $resp = $req.GetResponse()
    try {
        $finalUri = $resp.ResponseUri.AbsoluteUri
        if ($finalUri -match '/releases/tag/([^/?#]+)') {
            return $Matches[1]
        }
    } finally {
        $resp.Close()
    }

    throw (T '无法确定最新发布版本，请显式传入 -Version vX.Y.Z。' 'Failed to determine latest release tag. Pass -Version vX.Y.Z explicitly.')
}

function Add-ToUserPath([string]$Dir) {
    $current = [Environment]::GetEnvironmentVariable('Path', 'User')
    $parts = @()
    if (-not [string]::IsNullOrWhiteSpace($current)) {
        $parts = @($current -split ';' | Where-Object { -not [string]::IsNullOrWhiteSpace($_) })
    }
    $normalizedTarget = $Dir.TrimEnd('\')
    foreach ($p in $parts) {
        if ($p.TrimEnd('\').Equals($normalizedTarget, [StringComparison]::OrdinalIgnoreCase)) {
            return
        }
    }
    $newPath = ($parts + $Dir) -join ';'
    [Environment]::SetEnvironmentVariable('Path', $newPath, 'User')
    if ($env:Path -notlike "*$Dir*") {
        $env:Path = "$env:Path;$Dir"
    }
    Write-Info (T "已将 $Dir 加入当前用户 PATH。" "Added $Dir to User PATH.")
}

function Remove-FromUserPath([string]$Dir) {
    $current = [Environment]::GetEnvironmentVariable('Path', 'User')
    if ([string]::IsNullOrWhiteSpace($current)) { return }
    $normalizedTarget = $Dir.TrimEnd('\')
    $kept = @($current -split ';' | Where-Object {
        -not [string]::IsNullOrWhiteSpace($_) -and
        -not $_.TrimEnd('\').Equals($normalizedTarget, [StringComparison]::OrdinalIgnoreCase)
    })
    [Environment]::SetEnvironmentVariable('Path', ($kept -join ';'), 'User')
}

function Stop-ExistingInstance([string]$ExePath, [string]$CustomDataDir) {
    if (-not (Test-Path -LiteralPath $ExePath -PathType Leaf)) {
        return
    }
    Write-Info (T '正在停止运行中的 gbcserver 实例（如有）...' 'Stopping running gbcserver instance (if any)...')
    try {
        if (-not [string]::IsNullOrWhiteSpace($CustomDataDir)) {
            & $ExePath stop --data-dir $CustomDataDir *> $null
        } else {
            & $ExePath stop *> $null
        }
    } catch {
        # Ignore if not running.
    }
    Start-Sleep -Milliseconds 600
}

$target = Get-WindowsTarget

if (-not $Uninstall -and -not $NonInteractive -and (Test-InteractiveHost)) {
    Write-Host ''
    Write-Host '========================================' -ForegroundColor Cyan
    Write-Host ("  " + (T 'GBC Server 交互式安装向导' 'GBC Server Interactive Installer')) -ForegroundColor Cyan
    Write-Host '========================================' -ForegroundColor Cyan
    Write-Host ((T '检测到目标平台：' 'Detected platform: ') + $target)
    Write-Host ''

    $checkDir = [System.IO.Path]::GetFullPath($InstallDir)
    $checkExe = Join-Path $checkDir 'gbcserver.exe'
    if (Test-Path -LiteralPath $checkExe -PathType Leaf) {
        Write-Host ((T '检测到已有安装：' 'Existing installation detected: ') + $checkDir) -ForegroundColor Yellow
        Write-Host ("  1) " + (T '升级 / 重新安装（保留运行数据）' 'Upgrade / Reinstall (preserves runtime data)'))
        Write-Host ("  2) " + (T '卸载 GBC Server' 'Uninstall GBC Server'))
        Write-Host ("  3) " + (T '取消退出' 'Cancel'))
        while ($true) {
            $choice = Read-InputWithDefault -Prompt (T '请选择操作' 'Choose an action') -DefaultValue '1'
            if ($choice -eq '1') {
                $Uninstall = $false
                break
            } elseif ($choice -eq '2') {
                $Uninstall = $true
                $Purge = Read-Confirm -Prompt (T '是否同时删除运行数据目录（包含数据库与备份）？' 'Also delete runtime data directory (database & backups)?') -DefaultYes $false
                if (-not (Read-Confirm -Prompt (T '确认执行卸载？' 'Proceed with uninstall?') -DefaultYes $false)) {
                    Write-Host (T '已取消。' 'Cancelled.')
                    return
                }
                break
            } elseif ($choice -eq '3') {
                Write-Host (T '已取消。' 'Cancelled.')
                return
            } else {
                Write-Host (T '请输入 1、2 或 3。' 'Please enter 1, 2, or 3.') -ForegroundColor Yellow
            }
        }
        Write-Host ''
    }

    if (-not $Uninstall) {
        $verDef = if ([string]::IsNullOrWhiteSpace($Version)) { 'latest' } else { $Version }
        $verIn = Read-InputWithDefault -Prompt (T '安装版本（留空或输入 latest 获取最新正式版，例如 v1.2.6）' 'Release version (latest or tag like v1.2.6)') -DefaultValue $verDef
        $Version = if ($verIn -eq 'latest') { '' } else { $verIn }

        $mirrorDef = if ([string]::IsNullOrWhiteSpace($Mirror)) { 'none' } else { $Mirror }
        $mirrorIn = Read-InputWithDefault -Prompt (T 'GitHub 下载代理前缀（直连请保持 none，例如 https://gh-proxy.com/）' 'GitHub mirror prefix (keep none for direct, e.g. https://gh-proxy.com/)') -DefaultValue $mirrorDef
        $Mirror = if ($mirrorIn -eq 'none') { '' } else { $mirrorIn }

        $InstallDir = Read-InputWithDefault -Prompt (T '程序安装目录（存放主程序、文档与 GBCPlugin 插件）' 'Install directory (binary, docs, and GBCPlugin)') -DefaultValue $InstallDir

        $dataDef = if ([string]::IsNullOrWhiteSpace($DataDir)) { 'default' } else { $DataDir }
        $dataIn = Read-InputWithDefault -Prompt (T '自定义运行数据目录（保持 default 使用 <安装目录>\gbcserver）' 'Custom runtime data directory (keep default for <InstallDir>\gbcserver)') -DefaultValue $dataDef
        $DataDir = if ($dataIn -eq 'default') { '' } else { $dataIn }

        $portDef = if ([string]::IsNullOrWhiteSpace($HttpPort)) { 'default' } else { $HttpPort }
        while ($true) {
            $portIn = Read-InputWithDefault -Prompt (T 'HTTP 监听端口（保持 default 不修改，或输入 1-65535，如 8080）' 'HTTP port (keep default unchanged, or enter 1-65535 e.g. 8080)') -DefaultValue $portDef
            if ($portIn -eq 'default') {
                $HttpPort = ''
                break
            } elseif (Test-ValidPort $portIn) {
                $HttpPort = $portIn
                break
            } else {
                Write-Host (T '端口无效，请输入 1-65535 之间的数字或输入 default。' 'Invalid port. Enter a number between 1 and 65535, or default.') -ForegroundColor Yellow
            }
        }

        $addPath = Read-Confirm -Prompt (T '是否将安装目录加入当前用户 PATH？' 'Add install directory to User PATH?') -DefaultYes (-not $NoPath)
        $NoPath = -not $addPath

        $Autostart = Read-Confirm -Prompt (T '是否启用当前用户 Windows 登录开机自启？' 'Enable current-user autostart on Windows login?') -DefaultYes ([bool]$Autostart)
        $Start = Read-Confirm -Prompt (T '安装完成后是否立即以系统托盘模式启动？' 'Start gbcserver in system tray right after install?') -DefaultYes $true

        $yesText = T '是' 'Yes'
        $noText = T '否' 'No'
        Write-Host ''
        Write-Host '----------------------------------------' -ForegroundColor Cyan
        Write-Host (T '请确认安装配置：' 'Installation Summary:') -ForegroundColor Cyan
        Write-Host ("  " + (T '目标平台：' 'Target:      ') + $target)
        Write-Host ("  " + (T '安装版本：' 'Version:     ') + $(if ($Version) { $Version } else { 'latest' }))
        Write-Host ("  " + (T '下载代理：' 'Mirror:      ') + $(if ($Mirror) { $Mirror } else { 'none' }))
        Write-Host ("  " + (T '安装目录：' 'Install dir: ') + [System.IO.Path]::GetFullPath($InstallDir))
        Write-Host ("  " + (T '数据目录：' 'Data dir:    ') + $(if ($DataDir) { $DataDir } else { T '默认（<安装目录>\gbcserver）' 'default (<InstallDir>\gbcserver)' }))
        Write-Host ("  " + (T 'HTTP 端口：' 'HTTP port:   ') + $(if ($HttpPort) { $HttpPort } else { T '保持默认' 'default (unchanged)' }))
        Write-Host ("  " + (T '加入 PATH：' 'Add to PATH: ') + $(if ($NoPath) { $noText } else { $yesText }))
        Write-Host ("  " + (T '开机自启：' 'Autostart:   ') + $(if ($Autostart) { $yesText } else { $noText }))
        Write-Host ("  " + (T '托盘启动：' 'Start tray:  ') + $(if ($Start) { $yesText } else { $noText }))
        Write-Host '----------------------------------------' -ForegroundColor Cyan

        if (-not (Read-Confirm -Prompt (T '确认开始安装？' 'Proceed with installation?') -DefaultYes $true)) {
            Write-Host (T '已取消安装。' 'Installation cancelled.')
            return
        }
        Write-Host ''
    }
}

$resolvedInstallDir = [System.IO.Path]::GetFullPath($InstallDir)
$exePath = Join-Path $resolvedInstallDir 'gbcserver.exe'

if ($Uninstall) {
    Stop-ExistingInstance -ExePath $exePath -CustomDataDir $DataDir
    if (Test-Path -LiteralPath $exePath -PathType Leaf) {
        try { & $exePath uninstall-autostart *> $null } catch {}
    }

    Remove-FromUserPath -Dir $resolvedInstallDir

    if (Test-Path -LiteralPath $resolvedInstallDir -PathType Container) {
        if ($Purge) {
            Remove-Item -LiteralPath $resolvedInstallDir -Recurse -Force
            Write-Info (T "已移除安装目录：$resolvedInstallDir" "Removed installation directory: $resolvedInstallDir")
            if (-not [string]::IsNullOrWhiteSpace($DataDir) -and (Test-Path -LiteralPath $DataDir)) {
                Remove-Item -LiteralPath $DataDir -Recurse -Force
                Write-Info (T "已清除自定义数据目录：$DataDir" "Purged custom data directory: $DataDir")
            }
        } else {
            # Remove program, docs, and plugins while preserving the runtime gbcserver\ data folder.
            $itemsToRemove = @('gbcserver.exe', 'plugins')
            foreach ($name in $itemsToRemove) {
                $targetPath = Join-Path $resolvedInstallDir $name
                if (Test-Path -LiteralPath $targetPath) {
                    Remove-Item -LiteralPath $targetPath -Recurse -Force
                }
            }
            Get-ChildItem -LiteralPath $resolvedInstallDir -Filter '*.md' -File -ErrorAction SilentlyContinue | Remove-Item -Force
            Write-Info (T "已从 $resolvedInstallDir 移除 gbcserver 程序文件（已保留运行数据；如需彻底删除请附加 -Purge）。" "Removed gbcserver program files from $resolvedInstallDir (runtime data preserved; pass -Purge to delete data).")
        }
    }
    Write-Info (T '卸载完成。' 'Uninstall complete.')
    return
}

if (-not [string]::IsNullOrWhiteSpace($HttpPort) -and -not (Test-ValidPort $HttpPort)) {
    throw (T "无效的 HTTP 端口：$HttpPort（必须在 1-65535 之间）" "Invalid HTTP port: $HttpPort (must be 1-65535)")
}

$resolvedVersion = Resolve-ReleaseVersion -InputVersion $Version
$assetName = "gbcserver-$target.zip"
$rawUrl = "https://github.com/$Repo/releases/download/$resolvedVersion/$assetName"
$downloadUrl = Apply-Mirror $rawUrl

$tempDir = Join-Path ([System.IO.Path]::GetTempPath()) ("gbcserver-install-" + [Guid]::NewGuid().ToString('N').Substring(0, 8))
$zipPath = Join-Path $tempDir $assetName
$extractDir = Join-Path $tempDir 'extracted'

New-Item -ItemType Directory -Path $extractDir -Force | Out-Null

try {
    Write-Info ((T '目标平台：' 'Target:  ') + $target)
    Write-Info ((T '安装版本：' 'Version: ') + $resolvedVersion)
    Write-Info ((T '正在下载：' 'Downloading ') + "$downloadUrl ...")
    Invoke-WebRequest -Uri $downloadUrl -OutFile $zipPath -UseBasicParsing -TimeoutSec 120

    if ($SkipChecksum) {
        Write-Warn (T '已按参数跳过 SHA-256 校验（-SkipChecksum）。' 'Skipping SHA-256 verification (-SkipChecksum).')
    } else {
        $sumsRawUrl = "https://github.com/$Repo/releases/download/$resolvedVersion/SHA256SUMS.txt"
        $sumsUrl = Apply-Mirror $sumsRawUrl
        $sumsPath = Join-Path $tempDir 'SHA256SUMS.txt'
        Write-Info (T '正在下载并校验 SHA256SUMS.txt ...' 'Downloading and verifying SHA256SUMS.txt ...')
        try {
            Invoke-WebRequest -Uri $sumsUrl -OutFile $sumsPath -UseBasicParsing -TimeoutSec 60
        } catch {
            throw (T "下载 SHA256SUMS.txt 失败（如安装旧版无校验清单的发行版，请显式传入 -SkipChecksum）：$($_.Exception.Message)" "Failed to download SHA256SUMS.txt (pass -SkipChecksum explicitly only for legacy releases without checksums): $($_.Exception.Message)")
        }
        $expectedHash = $null
        foreach ($line in (Get-Content -LiteralPath $sumsPath)) {
            if ($line -match '^\s*([0-9a-fA-F]{64})\s+\*?(.+?)\s*$') {
                if ($Matches[2] -eq $assetName) {
                    $expectedHash = $Matches[1].ToLowerInvariant()
                    break
                }
            }
        }
        if (-not $expectedHash) {
            throw (T "SHA256SUMS.txt 中未找到 $assetName 的校验记录。" "No checksum entry found for $assetName in SHA256SUMS.txt.")
        }
        $actualHash = (Get-FileHash -LiteralPath $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw (T "SHA-256 校验失败：期望 $expectedHash，实际 $actualHash" "SHA-256 mismatch: expected $expectedHash, got $actualHash")
        }
        Write-Info (T "SHA-256 校验通过：$actualHash" "SHA-256 verified: $actualHash")
    }

    Write-Info (T '正在解压安装包...' 'Extracting package...')
    Expand-Archive -LiteralPath $zipPath -DestinationPath $extractDir -Force

    $extractedExe = Join-Path $extractDir 'gbcserver.exe'
    if (-not (Test-Path -LiteralPath $extractedExe -PathType Leaf)) {
        throw (T '安装包中缺少 gbcserver.exe 主程序文件。' 'Archive is missing gbcserver.exe.')
    }

    Stop-ExistingInstance -ExePath $exePath -CustomDataDir $DataDir

    New-Item -ItemType Directory -Path $resolvedInstallDir -Force | Out-Null
    Copy-Item -LiteralPath $extractedExe -Destination $exePath -Force

    Get-ChildItem -LiteralPath $extractDir -Filter '*.md' -File -ErrorAction SilentlyContinue | ForEach-Object {
        Copy-Item -LiteralPath $_.FullName -Destination $resolvedInstallDir -Force
    }

    $extractedPlugins = Join-Path $extractDir 'plugins'
    if (Test-Path -LiteralPath $extractedPlugins -PathType Container) {
        $destPlugins = Join-Path $resolvedInstallDir 'plugins'
        if (Test-Path -LiteralPath $destPlugins) {
            Remove-Item -LiteralPath $destPlugins -Recurse -Force
        }
        Copy-Item -LiteralPath $extractedPlugins -Destination $destPlugins -Recurse -Force
    }

    if (-not $NoPath) {
        Add-ToUserPath -Dir $resolvedInstallDir
    }

    if (-not [string]::IsNullOrWhiteSpace($HttpPort)) {
        Write-Info (T "正在设置 HTTP 端口为 $HttpPort..." "Setting HTTP port to $HttpPort...")
        if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
            & $exePath httpport $HttpPort --data-dir $DataDir
        } else {
            & $exePath httpport $HttpPort
        }
        if ($LASTEXITCODE -ne 0) {
            throw (T "设置 HTTP 端口失败（退出码 $LASTEXITCODE）。" "Failed to set HTTP port (exit code $LASTEXITCODE).")
        }
    }

    if ($Autostart) {
        Write-Info (T '正在配置当前用户开机自启...' 'Installing current-user autostart...')
        if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
            & $exePath install-autostart --data-dir $DataDir
        } else {
            & $exePath install-autostart
        }
        if ($LASTEXITCODE -ne 0) {
            throw (T "配置开机自启失败（退出码 $LASTEXITCODE）。" "Failed to install autostart (exit code $LASTEXITCODE).")
        }
    }

    if ($Start) {
        Write-Info (T '正在以系统托盘模式启动 gbcserver...' 'Starting gbcserver in tray mode...')
        $startArgs = @('start', '--tray')
        if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
            $startArgs += @('--data-dir', $DataDir)
        }
        Start-Process -FilePath $exePath -ArgumentList $startArgs -WorkingDirectory $resolvedInstallDir
    }

    Write-Info (T "GBC Server $resolvedVersion ($target) 安装完成！" "Installed GBC Server $resolvedVersion ($target)!")
    Write-Info ("  " + (T '主程序：' 'Binary: ') + $exePath)
    $pluginDir = Join-Path $resolvedInstallDir 'plugins\gbc-plugin'
    if (Test-Path -LiteralPath $pluginDir -PathType Container) {
        Write-Info ("  " + (T '游戏插件：' 'Plugin: ') + $pluginDir)
    }
    if (-not $Start) {
        Write-Info (T '后续步骤（如刚更新 PATH，请重新打开终端）：' 'Next steps (open a new terminal if PATH was just updated):')
        Write-Host ("  gbcserver.exe httpport 8080   # " + (T '若 80 端口被占用可选' 'optional if port 80 is busy'))
        Write-Host '  gbcserver.exe start --tray'
    }
} finally {
    if (Test-Path -LiteralPath $tempDir) {
        Remove-Item -LiteralPath $tempDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
