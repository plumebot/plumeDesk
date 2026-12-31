param(
    [string]$Version = "dev",
    [switch]$SkipNative,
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

# 1. Native capture DLL
$DllPath = Join-Path $BuildDir "plume-capture.dll"
if (-not $SkipNative) {
    Write-Host "[1/3] Building native plume-capture.dll ..."
    & powershell -ExecutionPolicy Bypass -File (Join-Path $Root "host\native\build.ps1")
    if ($LASTEXITCODE -ne 0) {
        throw "native DLL build failed"
    }
} elseif (-not (Test-Path $DllPath)) {
    throw "plume-capture.dll not found at $DllPath; omit -SkipNative to build it"
} else {
    Write-Host "[1/3] Reusing existing $DllPath"
}

# 2. Go binaries (CGO_ENABLED=0)
$origCGO = $env:CGO_ENABLED
$origGOOS = $env:GOOS
$origGOARCH = $env:GOARCH

try {
    $env:CGO_ENABLED = "0"
    Push-Location $Root
    try {
        Write-Host "[2/3] Building Go binaries (windows/amd64, linux/amd64, linux/arm64) ..."

        $env:GOOS = "windows"; $env:GOARCH = "amd64"
        go build -trimpath -ldflags="-s -w" -o (Join-Path $BuildDir "plume-host.exe") .\cmd\plume-host
        if ($LASTEXITCODE -ne 0) { throw "build plume-host.exe failed" }

        go build -trimpath -ldflags="-s -w" -o (Join-Path $BuildDir "plume-server.exe") .\cmd\plume-server
        if ($LASTEXITCODE -ne 0) { throw "build plume-server.exe failed" }

        $env:GOOS = "linux"; $env:GOARCH = "amd64"
        go build -trimpath -ldflags="-s -w" -o (Join-Path $BuildDir "plume-server-linux-amd64") .\cmd\plume-server
        if ($LASTEXITCODE -ne 0) { throw "build plume-server-linux-amd64 failed" }

        $env:GOOS = "linux"; $env:GOARCH = "arm64"
        go build -trimpath -ldflags="-s -w" -o (Join-Path $BuildDir "plume-server-linux-arm64") .\cmd\plume-server
        if ($LASTEXITCODE -ne 0) { throw "build plume-server-linux-arm64 failed" }
    } finally {
        Pop-Location
    }
} finally {
    $env:CGO_ENABLED = $origCGO
    $env:GOOS = $origGOOS
    $env:GOARCH = $origGOARCH
}

# 3. Package release archives
if (-not $NoZip) {
    Write-Host "[3/3] Packaging release archives under $ReleaseDir ..."
    if (-not (Test-Path $ReleaseDir)) {
        New-Item -ItemType Directory -Path $ReleaseDir | Out-Null
    }

    $archives = @()

    function New-StageZip {
        param(
            [string]$Name,
            [hashtable]$Files
        )
        $stage = Join-Path $ReleaseDir ("_stage_" + $Name)
        if (Test-Path $stage) { Remove-Item -Recurse -Force $stage }
        New-Item -ItemType Directory -Path $stage | Out-Null
        try {
            foreach ($destName in $Files.Keys) {
                Copy-Item -LiteralPath $Files[$destName] -Destination (Join-Path $stage $destName) -Force
            }
            $zipPath = Join-Path $ReleaseDir ("$Name.zip")
            if (Test-Path $zipPath) { Remove-Item -Force $zipPath }
            Compress-Archive -Path (Join-Path $stage "*") -DestinationPath $zipPath -CompressionLevel Optimal
            return $zipPath
        } finally {
            if (Test-Path $stage) { Remove-Item -Recurse -Force $stage }
        }
    }

    $archives += New-StageZip -Name "plumedesk-windows-amd64-$Version" -Files @{
        "plume-host.exe"      = Join-Path $BuildDir "plume-host.exe"
        "plume-capture.dll"   = $DllPath
        "plume-server.exe"    = Join-Path $BuildDir "plume-server.exe"
        "config.example.json" = Join-Path $DeployDir "config.example.json"
    }

    $archives += New-StageZip -Name "plumedesk-server-linux-amd64-$Version" -Files @{
        "plume-server"         = Join-Path $BuildDir "plume-server-linux-amd64"
        "plume-server.service" = Join-Path $DeployDir "plume-server.service"
        "config.example.json"  = Join-Path $DeployDir "config.example.json"
    }

    $archives += New-StageZip -Name "plumedesk-server-linux-arm64-$Version" -Files @{
        "plume-server"         = Join-Path $BuildDir "plume-server-linux-arm64"
        "plume-server.service" = Join-Path $DeployDir "plume-server.service"
        "config.example.json"  = Join-Path $DeployDir "config.example.json"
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
    Set-Content -Path $sumFile -Value ($sumLines -join "`n") -Encoding ascii
    Write-Host "Wrote $sumFile"
} else {
    Write-Host "[3/3] Skipped zip packaging (-NoZip)"
}
