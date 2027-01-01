param(
    [string]$Version = "dev",
    [switch]$SkipNative,
    [switch]$SkipFrontend,
    [switch]$NoZip
)

$ErrorActionPreference = "Stop"
$ProgressPreference = "SilentlyContinue"

$Root = Split-Path -Parent $PSScriptRoot
$BuildDir = Join-Path $Root "build"
$ReleaseDir = Join-Path $BuildDir "release"
$DeployDir = Join-Path $Root "deploy"

if (-not (Test-Path $BuildDir)) {
    New-Item -ItemType Directory -Path $BuildDir | Out-Null
}

# 0. Shared Frontend build
if (-not $SkipFrontend) {
    Write-Host "[0/4] Building shared frontend (web/dist) ..."
    Push-Location (Join-Path $Root "frontend")
    try {
        node node_modules\vue-tsc\bin\vue-tsc.js --noEmit
        if ($LASTEXITCODE -ne 0) { throw "frontend typecheck failed" }
        node node_modules\vite\bin\vite.js build
        if ($LASTEXITCODE -ne 0) { throw "frontend build failed" }
    } finally {
        Pop-Location
    }
    foreach ($assetDest in @(
        (Join-Path $Root "clients\pc\assets"),
        (Join-Path $Root "clients\android\app\src\main\assets\www")
    )) {
        New-Item -ItemType Directory -Force -Path $assetDest | Out-Null
        Get-ChildItem -Path $assetDest -Force | Where-Object { $_.Name -ne ".gitkeep" } | Remove-Item -Recurse -Force
        Copy-Item -Recurse -Force (Join-Path $Root "web\dist\*") $assetDest
    }
}

# 1. Native capture DLL
$DllPath = Join-Path $BuildDir "plume-capture.dll"
if (-not $SkipNative) {
    Write-Host "[1/4] Building native plume-capture.dll ..."
    & powershell -ExecutionPolicy Bypass -File (Join-Path $Root "host\native\build.ps1")
    if ($LASTEXITCODE -ne 0) { throw "native DLL build failed" }
} elseif (-not (Test-Path $DllPath)) {
    throw "plume-capture.dll not found at $DllPath; omit -SkipNative to build it"
} else {
    Write-Host "[1/4] Reusing existing $DllPath"
}

# 2. Go binaries (CGO_ENABLED=0)
$origCGO = $env:CGO_ENABLED
$origGOOS = $env:GOOS
$origGOARCH = $env:GOARCH

try {
    $env:CGO_ENABLED = "0"
    Push-Location $Root
    try {
        Write-Host "[2/4] Building Go binaries (PC client, host, servers) ..."
        $env:GOOS = "windows"; $env:GOARCH = "amd64"
        go build -trimpath -ldflags="-s -w" -o (Join-Path $BuildDir "plume-host.exe") .\cmd\plume-host
        if ($LASTEXITCODE -ne 0) { throw "build plume-host.exe failed" }

        go build -trimpath -ldflags="-s -w -X main.Version=$Version" -o (Join-Path $BuildDir "plume-server.exe") .\cmd\plume-server
        if ($LASTEXITCODE -ne 0) { throw "build plume-server.exe failed" }

        Push-Location (Join-Path $Root "clients\pc")
        try {
            go build -tags desktop,production -trimpath -ldflags="-H windowsgui -s -w -X main.Version=$Version" -o (Join-Path $BuildDir "PlumeDesk.exe") .
            if ($LASTEXITCODE -ne 0) { throw "build PlumeDesk.exe failed" }
        } finally {
            Pop-Location
        }

        $env:GOOS = "linux"; $env:GOARCH = "amd64"
        go build -trimpath -ldflags="-s -w -X main.Version=$Version" -o (Join-Path $BuildDir "plume-server-linux-amd64") .\cmd\plume-server
        if ($LASTEXITCODE -ne 0) { throw "build plume-server-linux-amd64 failed" }

        $env:GOOS = "linux"; $env:GOARCH = "arm64"
        go build -trimpath -ldflags="-s -w -X main.Version=$Version" -o (Join-Path $BuildDir "plume-server-linux-arm64") .\cmd\plume-server
        if ($LASTEXITCODE -ne 0) { throw "build plume-server-linux-arm64 failed" }
    } finally {
        Pop-Location
    }
} finally {
    $env:CGO_ENABLED = $origCGO
    $env:GOOS = $origGOOS
    $env:GOARCH = $origGOARCH
}

# 3. Stage per-role dist directories and package release archives
if (-not $NoZip) {
    $DistDir = Join-Path $BuildDir "dist"
    Write-Host "[3/4] Organizing $DistDir and packaging $ReleaseDir ..."

    if (Test-Path $DistDir) {
        Remove-Item -Recurse -Force $DistDir
    }
    New-Item -ItemType Directory -Force -Path $DistDir | Out-Null

    New-Item -ItemType Directory -Force -Path $ReleaseDir | Out-Null
    Get-ChildItem -Path $ReleaseDir -Force | Where-Object {
        $_.Extension -eq ".zip" -or $_.Name -eq "SHA256SUMS.txt" -or $_.Name -like "_stage_*"
    } | Remove-Item -Recurse -Force

    function New-DistDirAndZip {
        param(
            [string]$DistName,
            [string]$ZipName,
            [hashtable]$Files
        )
        $targetDir = Join-Path $DistDir $DistName
        New-Item -ItemType Directory -Force -Path $targetDir | Out-Null
        foreach ($destName in $Files.Keys) {
            Copy-Item -LiteralPath $Files[$destName] -Destination (Join-Path $targetDir $destName) -Force
        }
        $zipPath = Join-Path $ReleaseDir "$ZipName.zip"
        if (Test-Path $zipPath) { Remove-Item -Force $zipPath }
        Compress-Archive -Path (Join-Path $targetDir "*") -DestinationPath $zipPath -CompressionLevel Optimal
        return $zipPath
    }

    $pcReadmeName = [regex]::Unescape("\u4f7f\u7528\u8bf4\u660e.txt")
    $pcReadmeText = [regex]::Unescape(
        "PlumeDesk Windows PC \u7aef\u4f7f\u7528\u8bf4\u660e`r`n" +
        "================================`r`n" +
        "1. \u672c\u76ee\u5f55\u7684 3 \u4e2a\u6587\u4ef6\u5fc5\u987b\u653e\u5728\u540c\u4e00\u4e2a\u6587\u4ef6\u5939\u5185\uff1a`r`n" +
        "   - PlumeDesk.exe      (\u684c\u9762\u5ba2\u6237\u7aef\u754c\u9762)`r`n" +
        "   - plume-host.exe     (\u88ab\u63a7\u7aef\u7a0b\u5e8f)`r`n" +
        "   - plume-capture.dll  (\u5c4f\u5e55\u91c7\u96c6/\u7f16\u7801/\u97f3\u9891\u5e93)`r`n" +
        "2. \u63a7\u5236\u7aef\u548c\u88ab\u63a7\u7aef\u90fd\u4f7f\u7528\u8fd9 3 \u4e2a\u6587\u4ef6\u3002`r`n" +
        "3. \u88ab\u63a7\u7aef\u66f4\u65b0\u65f6\uff0c\u82e5\u4e4b\u524d\u5b89\u88c5\u8fc7 PlumeDeskHost \u7cfb\u7edf\u670d\u52a1\uff0c\u8bf7\u5148\u505c\u6b62/\u5378\u8f7d\u65e7\u670d\u52a1\uff0c\u66ff\u6362\u8fd9 3 \u4e2a\u6587\u4ef6\u540e\u518d\u91cd\u65b0\u5b89\u88c5\u6216\u542f\u52a8\u3002`r`n" +
        "4. \u5982\u53ea\u90e8\u7f72\u4fe1\u4ee4/\u4e2d\u7ee7\u670d\u52a1\u7aef\uff0c\u8bf7\u4f7f\u7528 server-* \u76ee\u5f55\u6216\u5bf9\u5e94\u538b\u7f29\u5305\u3002`r`n"
    )
    $pcReadmePath = Join-Path $BuildDir "_pc_readme_tmp.txt"
    [System.IO.File]::WriteAllText($pcReadmePath, $pcReadmeText, [System.Text.UTF8Encoding]::new($false))

    $archives = @()
    try {
        $archives += New-DistDirAndZip -DistName "pc-windows" -ZipName "plumedesk-pc-windows-amd64-$Version" -Files @{
            "PlumeDesk.exe"     = Join-Path $BuildDir "PlumeDesk.exe"
            "plume-host.exe"    = Join-Path $BuildDir "plume-host.exe"
            "plume-capture.dll" = $DllPath
            $pcReadmeName       = $pcReadmePath
        }
    } finally {
        if (Test-Path $pcReadmePath) { Remove-Item -Force $pcReadmePath }
    }

    $archives += New-DistDirAndZip -DistName "server-windows" -ZipName "plumedesk-server-windows-amd64-$Version" -Files @{
        "plume-server.exe"    = Join-Path $BuildDir "plume-server.exe"
        "config.example.json" = Join-Path $DeployDir "config.example.json"
    }
    $archives += New-DistDirAndZip -DistName "server-linux-amd64" -ZipName "plumedesk-server-linux-amd64-$Version" -Files @{
        "plume-server"         = Join-Path $BuildDir "plume-server-linux-amd64"
        "plume-server.service" = Join-Path $DeployDir "plume-server.service"
        "config.example.json"  = Join-Path $DeployDir "config.example.json"
    }
    $archives += New-DistDirAndZip -DistName "server-linux-arm64" -ZipName "plumedesk-server-linux-arm64-$Version" -Files @{
        "plume-server"         = Join-Path $BuildDir "plume-server-linux-arm64"
        "plume-server.service" = Join-Path $DeployDir "plume-server.service"
        "config.example.json"  = Join-Path $DeployDir "config.example.json"
    }

    $androidApkSrc = Join-Path $Root "clients\android\app\build\outputs\apk\release\app-release.apk"
    $webIndex = Join-Path $Root "web\dist\index.html"
    if ((Test-Path $androidApkSrc) -and (Test-Path $webIndex)) {
        $apkItem = Get-Item -LiteralPath $androidApkSrc
        $webItem = Get-Item -LiteralPath $webIndex
        if ($apkItem.LastWriteTime -ge $webItem.LastWriteTime) {
            $androidDist = Join-Path $DistDir "android"
            New-Item -ItemType Directory -Force -Path $androidDist | Out-Null
            Copy-Item -LiteralPath $androidApkSrc -Destination (Join-Path $androidDist "plumedesk-android.apk") -Force
            Copy-Item -LiteralPath $androidApkSrc -Destination (Join-Path $BuildDir "plumedesk-android.apk") -Force
            Write-Host "  - Android APK synced to $androidDist\plumedesk-android.apk"
        } else {
            Write-Warning ("Android APK is older than web/dist/index.html ({0} < {1}). Please rebuild it in clients\android with: .\gradlew.bat assembleRelease" -f $apkItem.LastWriteTime, $webItem.LastWriteTime)
        }
    } else {
        Write-Warning "Android release APK not found at $androidApkSrc. Rebuild it in clients\android with: .\gradlew.bat assembleRelease"
    }

    $sumLines = @()
    foreach ($z in $archives) {
        $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $z).Hash.ToLower()
        $fname = Split-Path -Leaf $z
        $sizeMB = [math]::Round((Get-Item -LiteralPath $z).Length / 1MB, 2)
        $sumLines += "$hash  $fname"
        Write-Host ("  - {0} ({1} MB)" -f $fname, $sizeMB)
    }
    $sumFile = Join-Path $ReleaseDir "SHA256SUMS.txt"
    [System.IO.File]::WriteAllText($sumFile, ($sumLines -join "`n") + "`n", [System.Text.UTF8Encoding]::new($false))
    Write-Host "[4/4] Done. Staged directories under $DistDir and wrote $sumFile"
}
