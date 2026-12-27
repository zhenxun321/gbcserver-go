#requires -Version 7.0
param(
    [string]$Version = '1.1.0',
    [switch]$UpdateChecksums
)

$ErrorActionPreference = 'Stop'
$repoRoot = [IO.Path]::GetFullPath((Join-Path $PSScriptRoot '..'))
$distDir = Join-Path $repoRoot '目标文件\plugins\gbc-plugin\dist'

$targets = @(
    @{ Name = "GBCPlugin-$Version-bukkit-1.13-26.4.1.jar";        Class = 'com/gbc/plugin/GBCPlugin.class';                             Major = 52; Meta = 'plugin.yml';               NoModuleInfo = $false }
    @{ Name = "GBCPlugin-$Version-bukkit-legacy-1.8.8-1.12.2.jar"; Class = 'com/gbc/plugin/GBCPlugin.class';                             Major = 52; Meta = 'plugin.yml';               NoModuleInfo = $false }
    @{ Name = "GBCPlugin-$Version-sponge-api7-1.12.2.jar";        Class = 'com/gbc/plugin/sponge7/GBCSponge7Plugin.class';              Major = 52; Meta = 'mcmod.info';               NoModuleInfo = $true  }
    @{ Name = "GBCPlugin-$Version-sponge-api8-1.16.5.jar";        Class = 'com/gbc/plugin/sponge8/GBCSponge8Plugin.class';              Major = 52; Meta = 'META-INF/sponge_plugins.json'; NoModuleInfo = $true }
    @{ Name = "GBCPlugin-$Version-sponge-api14-1.21.4.jar";       Class = 'com/gbc/plugin/sponge14/GBCSponge14Plugin.class';            Major = 65; Meta = 'META-INF/sponge_plugins.json'; NoModuleInfo = $true }
    @{ Name = "GBCPlugin-$Version-fabric-1.20.1.jar";             Class = 'com/gbc/plugin/fabric1201/GBCFabric1201Mod.class';           Major = 61; Meta = 'fabric.mod.json';          NoModuleInfo = $true  }
    @{ Name = "GBCPlugin-$Version-fabric-1.21.1.jar";             Class = 'com/gbc/plugin/fabric1211/GBCFabric1211Mod.class';           Major = 65; Meta = 'fabric.mod.json';          NoModuleInfo = $true  }
    @{ Name = "GBCPlugin-$Version-forge-1.20.1.jar";              Class = 'com/gbc/plugin/forge1201/GBCForge1201Mod.class';             Major = 61; Meta = 'META-INF/mods.toml';       NoModuleInfo = $true  }
    @{ Name = "GBCPlugin-$Version-neoforge-1.21.1.jar";           Class = 'com/gbc/plugin/neoforge1211/GBCNeoForge1211Mod.class';       Major = 65; Meta = 'META-INF/neoforge.mods.toml'; NoModuleInfo = $true }
)

Add-Type -AssemblyName System.IO.Compression.FileSystem
$failed = 0

foreach ($t in $targets) {
    $jarPath = Join-Path $distDir $t.Name
    if (-not (Test-Path -LiteralPath $jarPath -PathType Leaf)) {
        Write-Host "[FAIL] Missing: $($t.Name)" -ForegroundColor Red
        $failed++
        continue
    }
    $sizeKB = [Math]::Round((Get-Item -LiteralPath $jarPath).Length / 1024.0, 1)
    $zip = [System.IO.Compression.ZipFile]::OpenRead($jarPath)
    try {
        $entries = $zip.Entries | ForEach-Object { $_.FullName }
        $entrySet = [System.Collections.Generic.HashSet[string]]::new([string[]]$entries)

        $errors = New-Object System.Collections.Generic.List[string]
        if (-not $entrySet.Contains($t.Meta)) { $errors.Add("missing metadata $($t.Meta)") }
        if (-not ($entries | Where-Object { $_ -like 'com/gbc/plugin/libs/org/json/*' } | Select-Object -First 1)) { $errors.Add('missing relocated org.json') }
        if ($entries | Where-Object { $_ -like 'org/json/*' } | Select-Object -First 1) { $errors.Add('unrelocated org/json leak') }
        if ($entries | Where-Object { $_ -like 'org/slf4j/*' } | Select-Object -First 1) { $errors.Add('unexpected org/slf4j bundled') }

        if ($t.NoModuleInfo) {
            $modInfo = $entries | Where-Object { $_ -eq 'module-info.class' -or $_ -like 'META-INF/versions/*/module-info.class' }
            if ($modInfo) { $errors.Add("found module-info.class: $($modInfo -join ', ')") }
        }
        if ($t.Name -like '*-fabric-*') {
            if (-not $entrySet.Contains('gbcplugin.mixins.json')) { $errors.Add('missing gbcplugin.mixins.json') }
            if (-not ($entries | Where-Object { $_ -like '*refmap.json' } | Select-Object -First 1)) { $errors.Add('missing mixin refmap.json') }
        }

        $clsEntry = $zip.GetEntry($t.Class)
        $major = -1
        if ($null -eq $clsEntry) {
            $errors.Add("missing main class $($t.Class)")
        } else {
            $s = $clsEntry.Open()
            try {
                $buf = New-Object byte[] 8
                $null = $s.Read($buf, 0, 8)
                $major = ([int]$buf[6] -shl 8) -bor [int]$buf[7]
                if ($major -ne $t.Major) {
                    $errors.Add("bytecode major=$major expected=$($t.Major)")
                }
            } finally {
                $s.Dispose()
            }
        }

        if ($errors.Count -eq 0) {
            Write-Host "[PASS] $($t.Name) (${sizeKB} KB, major=$major, meta=$($t.Meta))" -ForegroundColor Green
        } else {
            Write-Host "[FAIL] $($t.Name): $($errors -join '; ')" -ForegroundColor Red
            $failed++
        }
    } finally {
        $zip.Dispose()
    }
}

if ($failed -gt 0) {
    throw "Dist verification failed for $failed JAR(s)."
}

if ($UpdateChecksums) {
    $sumLines = New-Object System.Collections.Generic.List[string]
    foreach ($t in $targets) {
        $jarPath = Join-Path $distDir $t.Name
        $hash = (Get-FileHash -LiteralPath $jarPath -Algorithm SHA256).Hash.ToLowerInvariant()
        $sumLines.Add("$hash  $($t.Name)")
    }
    $sumPath = Join-Path $distDir 'SHA256SUMS.txt'
    [IO.File]::WriteAllText($sumPath, ($sumLines -join "`n") + "`n", [Text.UTF8Encoding]::new($false))
    Write-Host "Updated $sumPath (9 JARs)."
}

Write-Host "`nAll 9 GBCPlugin edition JARs verified successfully!"
