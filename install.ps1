# GBC Server (gbcserver-go) interactive & unattended installer for Windows (PowerShell 5.1 & 7+).
# Interactive (default in an interactive terminal):
#   irm https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.ps1 | iex
# Unattended (local script):
#   .\install.ps1 -Yes -Version v1.1.0 -HttpPort 8080 -Start
# Unattended (via irm | iex using environment variables):
#   $env:GBC_NONINTERACTIVE='1'; $env:GBC_HTTP_PORT='8080'; $env:GBC_START='1'; irm https://raw.githubusercontent.com/zhenxun321/gbcserver-go/main/install.ps1 | iex

param(
    [string]$Version = $env:GBC_VERSION,
    [string]$Repo = $(if ($env:GBC_REPO) { $env:GBC_REPO } else { 'zhenxun321/gbcserver-go' }),
    [string]$Mirror = $env:GBC_MIRROR,
    [string]$InstallDir = $(if ($env:GBC_INSTALL_DIR) { $env:GBC_INSTALL_DIR } else { Join-Path $env:LOCALAPPDATA 'gbcserver' }),
    [string]$DataDir = $env:GBC_DATA_DIR,
    [string]$HttpPort = $env:GBC_HTTP_PORT,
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

function Write-Info([string]$Message) {
    Write-Host "[gbcserver] $Message" -ForegroundColor Cyan
}

function Write-Warn([string]$Message) {
    Write-Host "[gbcserver] WARNING: $Message" -ForegroundColor Yellow
}

function Show-Usage {
    @'
GBC Server (gbcserver-go) Windows Interactive & Unattended Installer

Usage:
  install.ps1 [options]

Options:
  -Interactive        Force interactive installation wizard.
  -Yes                Non-interactive mode; accept defaults / passed options without prompts.
  -NonInteractive     Alias for -Yes.
  -Version <tag>      Install a specific release tag (e.g. v1.1.0). Default: latest release.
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
  GBC_HTTP_PORT, GBC_START=1, GBC_AUTOSTART=1, GBC_NO_PATH=1, GBC_SKIP_CHECKSUM=1, GBC_NONINTERACTIVE=1
'@ | Write-Host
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
            'n'   { return $false }
            'no'  { return $false }
            default { Write-Host 'Please enter y or n.' -ForegroundColor Yellow }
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
            default { throw "Unsupported Windows architecture: $raw" }
        }
    }

    switch ($arch) {
        'x64'   { return 'windows-amd64' }
        'arm64' { return 'windows-arm64' }
        'x86'   { return 'windows-386' }
        default { throw "Unsupported Windows architecture: $arch" }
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

    Write-Info "Querying latest release from GitHub ($Repo)..."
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
        Write-Warn "GitHub API request failed ($($_.Exception.Message)); falling back to releases/latest redirect..."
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

    throw 'Failed to determine latest release tag. Pass -Version vX.Y.Z explicitly.'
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
    Write-Info "Added $Dir to User PATH."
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
    Write-Info 'Stopping running gbcserver instance (if any)...'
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
    Write-Host '  GBC Server Interactive Installer' -ForegroundColor Cyan
    Write-Host '========================================' -ForegroundColor Cyan
    Write-Host "Detected platform: $target"
    Write-Host ''

    $checkDir = [System.IO.Path]::GetFullPath($InstallDir)
    $checkExe = Join-Path $checkDir 'gbcserver.exe'
    if (Test-Path -LiteralPath $checkExe -PathType Leaf) {
        Write-Host "Existing installation detected: $checkDir" -ForegroundColor Yellow
        Write-Host '  1) Upgrade / Reinstall (preserves runtime data)'
        Write-Host '  2) Uninstall GBC Server'
        Write-Host '  3) Cancel'
        while ($true) {
            $choice = Read-InputWithDefault -Prompt 'Choose an action' -DefaultValue '1'
            if ($choice -eq '1') {
                $Uninstall = $false
                break
            } elseif ($choice -eq '2') {
                $Uninstall = $true
                $Purge = Read-Confirm -Prompt 'Also delete runtime data directory (database & backups)?' -DefaultYes $false
                if (-not (Read-Confirm -Prompt 'Proceed with uninstall?' -DefaultYes $false)) {
                    Write-Host 'Cancelled.'
                    return
                }
                break
            } elseif ($choice -eq '3') {
                Write-Host 'Cancelled.'
                return
            } else {
                Write-Host 'Please enter 1, 2, or 3.' -ForegroundColor Yellow
            }
        }
        Write-Host ''
    }

    if (-not $Uninstall) {
        $verDef = if ([string]::IsNullOrWhiteSpace($Version)) { 'latest' } else { $Version }
        $verIn = Read-InputWithDefault -Prompt 'Release version (latest or tag like v1.1.0)' -DefaultValue $verDef
        $Version = if ($verIn -eq 'latest') { '' } else { $verIn }

        $mirrorDef = if ([string]::IsNullOrWhiteSpace($Mirror)) { 'none' } else { $Mirror }
        $mirrorIn = Read-InputWithDefault -Prompt 'GitHub mirror prefix (keep none for direct, e.g. https://gh-proxy.com/)' -DefaultValue $mirrorDef
        $Mirror = if ($mirrorIn -eq 'none') { '' } else { $mirrorIn }

        $InstallDir = Read-InputWithDefault -Prompt 'Install directory (binary, docs, and GBCPlugin)' -DefaultValue $InstallDir

        $dataDef = if ([string]::IsNullOrWhiteSpace($DataDir)) { 'default' } else { $DataDir }
        $dataIn = Read-InputWithDefault -Prompt 'Custom runtime data directory (keep default for <InstallDir>\gbcserver)' -DefaultValue $dataDef
        $DataDir = if ($dataIn -eq 'default') { '' } else { $dataIn }

        $portDef = if ([string]::IsNullOrWhiteSpace($HttpPort)) { 'default' } else { $HttpPort }
        while ($true) {
            $portIn = Read-InputWithDefault -Prompt 'HTTP port (keep default unchanged, or enter 1-65535 e.g. 8080)' -DefaultValue $portDef
            if ($portIn -eq 'default') {
                $HttpPort = ''
                break
            } elseif (Test-ValidPort $portIn) {
                $HttpPort = $portIn
                break
            } else {
                Write-Host 'Invalid port. Enter a number between 1 and 65535, or default.' -ForegroundColor Yellow
            }
        }

        $addPath = Read-Confirm -Prompt 'Add install directory to User PATH?' -DefaultYes (-not $NoPath)
        $NoPath = -not $addPath

        $Autostart = Read-Confirm -Prompt 'Enable current-user autostart on Windows login?' -DefaultYes ([bool]$Autostart)
        $Start = Read-Confirm -Prompt 'Start gbcserver in system tray right after install?' -DefaultYes $true

        Write-Host ''
        Write-Host '----------------------------------------' -ForegroundColor Cyan
        Write-Host 'Installation Summary:' -ForegroundColor Cyan
        Write-Host "  Target:      $target"
        Write-Host "  Version:     $(if ($Version) { $Version } else { 'latest' })"
        Write-Host "  Mirror:      $(if ($Mirror) { $Mirror } else { 'none' })"
        Write-Host "  Install dir: $([System.IO.Path]::GetFullPath($InstallDir))"
        Write-Host "  Data dir:    $(if ($DataDir) { $DataDir } else { 'default (<InstallDir>\gbcserver)' })"
        Write-Host "  HTTP port:   $(if ($HttpPort) { $HttpPort } else { 'default (unchanged)' })"
        Write-Host "  Add to PATH: $(if ($NoPath) { 'No' } else { 'Yes' })"
        Write-Host "  Autostart:   $(if ($Autostart) { 'Yes' } else { 'No' })"
        Write-Host "  Start tray:  $(if ($Start) { 'Yes' } else { 'No' })"
        Write-Host '----------------------------------------' -ForegroundColor Cyan

        if (-not (Read-Confirm -Prompt 'Proceed with installation?' -DefaultYes $true)) {
            Write-Host 'Installation cancelled.'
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
            Write-Info "Removed installation directory: $resolvedInstallDir"
            if (-not [string]::IsNullOrWhiteSpace($DataDir) -and (Test-Path -LiteralPath $DataDir)) {
                Remove-Item -LiteralPath $DataDir -Recurse -Force
                Write-Info "Purged custom data directory: $DataDir"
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
            Write-Info "Removed gbcserver program files from $resolvedInstallDir (runtime data preserved; pass -Purge to delete data)."
        }
    }
    Write-Info 'Uninstall complete.'
    return
}

if (-not [string]::IsNullOrWhiteSpace($HttpPort) -and -not (Test-ValidPort $HttpPort)) {
    throw "Invalid HTTP port: $HttpPort (must be 1-65535)"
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
    Write-Info "Target:  $target"
    Write-Info "Version: $resolvedVersion"
    Write-Info "Downloading $downloadUrl ..."
    Invoke-WebRequest -Uri $downloadUrl -OutFile $zipPath -UseBasicParsing -TimeoutSec 120

    if ($SkipChecksum) {
        Write-Warn 'Skipping SHA-256 verification (-SkipChecksum).'
    } else {
        $sumsRawUrl = "https://github.com/$Repo/releases/download/$resolvedVersion/SHA256SUMS.txt"
        $sumsUrl = Apply-Mirror $sumsRawUrl
        $sumsPath = Join-Path $tempDir 'SHA256SUMS.txt'
        Write-Info 'Downloading and verifying SHA256SUMS.txt ...'
        try {
            Invoke-WebRequest -Uri $sumsUrl -OutFile $sumsPath -UseBasicParsing -TimeoutSec 60
        } catch {
            throw "Failed to download SHA256SUMS.txt (pass -SkipChecksum explicitly only for legacy releases without checksums): $($_.Exception.Message)"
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
            throw "No checksum entry found for $assetName in SHA256SUMS.txt."
        }
        $actualHash = (Get-FileHash -LiteralPath $zipPath -Algorithm SHA256).Hash.ToLowerInvariant()
        if ($actualHash -ne $expectedHash) {
            throw "SHA-256 mismatch: expected $expectedHash, got $actualHash"
        }
        Write-Info "SHA-256 verified: $actualHash"
    }

    Write-Info 'Extracting package...'
    Expand-Archive -LiteralPath $zipPath -DestinationPath $extractDir -Force

    $extractedExe = Join-Path $extractDir 'gbcserver.exe'
    if (-not (Test-Path -LiteralPath $extractedExe -PathType Leaf)) {
        throw 'Archive is missing gbcserver.exe.'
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
        Write-Info "Setting HTTP port to $HttpPort..."
        if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
            & $exePath httpport $HttpPort --data-dir $DataDir
        } else {
            & $exePath httpport $HttpPort
        }
        if ($LASTEXITCODE -ne 0) {
            throw "Failed to set HTTP port (exit code $LASTEXITCODE)."
        }
    }

    if ($Autostart) {
        Write-Info 'Installing current-user autostart...'
        if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
            & $exePath install-autostart --data-dir $DataDir
        } else {
            & $exePath install-autostart
        }
        if ($LASTEXITCODE -ne 0) {
            throw "Failed to install autostart (exit code $LASTEXITCODE)."
        }
    }

    if ($Start) {
        Write-Info 'Starting gbcserver in tray mode...'
        $startArgs = @('start', '--tray')
        if (-not [string]::IsNullOrWhiteSpace($DataDir)) {
            $startArgs += @('--data-dir', $DataDir)
        }
        Start-Process -FilePath $exePath -ArgumentList $startArgs -WorkingDirectory $resolvedInstallDir
    }

    Write-Info "Installed GBC Server $resolvedVersion ($target)!"
    Write-Info "  Binary: $exePath"
    $pluginDir = Join-Path $resolvedInstallDir 'plugins\gbc-plugin'
    if (Test-Path -LiteralPath $pluginDir -PathType Container) {
        Write-Info "  Plugin: $pluginDir"
    }
    if (-not $Start) {
        Write-Info 'Next steps (open a new terminal if PATH was just updated):'
        Write-Host '  gbcserver.exe httpport 8080   # optional if port 80 is busy'
        Write-Host '  gbcserver.exe start --tray'
    }
} finally {
    if (Test-Path -LiteralPath $tempDir) {
        Remove-Item -LiteralPath $tempDir -Recurse -Force -ErrorAction SilentlyContinue
    }
}
