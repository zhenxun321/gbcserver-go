#requires -Version 7.0
# 一体启动 Web/API 与统一插件 listener（默认 18094）；插件 JAR 仍由 Spigot/Paper/Purpur/Leaves/Folia 加载。
$ErrorActionPreference = 'Stop'
$executable = Join-Path $PSScriptRoot 'gbcserver.exe'
if (-not (Test-Path -LiteralPath $executable -PathType Leaf)) {
    $executable = Join-Path $PSScriptRoot 'bin/gbcserver.exe'
}
$dataDirectory = Join-Path $PSScriptRoot 'gbcserver'
$arguments = @('start', '--tray', '--data-dir', $dataDirectory)
& $executable @arguments @args
exit $LASTEXITCODE
