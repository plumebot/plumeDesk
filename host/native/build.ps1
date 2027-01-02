$ErrorActionPreference = "Stop"

$Root = Split-Path -Parent (Split-Path -Parent $PSScriptRoot)
$BuildDir = Join-Path $Root "build"
if (-not (Test-Path $BuildDir)) {
    New-Item -ItemType Directory -Path $BuildDir | Out-Null
}

$OutDll = Join-Path $BuildDir "plume-capture.dll"
$Src = @(
    (Join-Path $PSScriptRoot "capture_api.cpp"),
    (Join-Path $PSScriptRoot "audio_wasapi.cpp"),
    (Join-Path $PSScriptRoot "dxgi_capture.cpp"),
    (Join-Path $PSScriptRoot "mf_encoder.cpp")
)

$ExtraFlags = @()
$ExtraLibs = @()
$OpusLib = Join-Path $BuildDir "opus\lib\libopus.a"
$OpusInc = Join-Path $BuildDir "opus\include"
if (Test-Path $OpusLib) {
    Write-Host "Linking static libopus: $OpusLib"
    $ExtraFlags += "-DPLUME_HAS_OPUS"
    $ExtraFlags += "-I$OpusInc"
    $ExtraLibs += $OpusLib
} else {
    Write-Warning "libopus.a not found at $OpusLib; building without Opus audio support"
}

Write-Host "Building $OutDll ..."
& g++ -O3 -std=c++17 -shared -DPLUME_BUILD_DLL -static -static-libgcc -static-libstdc++ "-Wl,--nxcompat" "-Wl,--dynamicbase" "-Wl,--high-entropy-va" @ExtraFlags @Src -o $OutDll @ExtraLibs -ld3d11 -ldxgi -lmfplat -lmfuuid -lmf -lole32 -loleaut32 -luuid -lgdi32 -luser32
if ($LASTEXITCODE -ne 0) {
    throw "g++ build failed with exit code $LASTEXITCODE"
}

$objdumpCmd = Get-Command objdump -ErrorAction SilentlyContinue
if (-not $objdumpCmd -and (Test-Path 'C:\msys64\mingw64\bin\objdump.exe')) {
    $objdumpCmd = Get-Item 'C:\msys64\mingw64\bin\objdump.exe'
}
if ($objdumpCmd) {
    $deps = & $objdumpCmd.Source -p $OutDll | Select-String 'DLL Name:'
    $bad = $deps | Where-Object { $_.Line -match 'libwinpthread|libgcc_s|libstdc\+\+' }
    if ($bad) {
        throw ("Unexpected non-static MinGW runtime dependency in {0}: {1}" -f $OutDll, ($bad -join '; '))
    }
}

$SizeKB = [math]::Round((Get-Item $OutDll).Length / 1KB, 1)
Write-Host "Built $OutDll ($SizeKB KB)"
