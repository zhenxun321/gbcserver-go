#requires -Version 7.0
# 与 Web 进程共用规范化数据库，默认使用统一内网插件端口（18094）。
$ErrorActionPreference = 'Stop'
$executable = Join-Path $PSScriptRoot 'gbcserver.exe'
if (-not (Test-Path -LiteralPath $executable -PathType Leaf)) {
    $executable = Join-Path $PSScriptRoot 'bin/gbcserver.exe'
}
$dataDirectory = Join-Path $PSScriptRoot 'gbcserver'
& $executable plugin-serve --data-dir $dataDirectory @args
exit $LASTEXITCODE
