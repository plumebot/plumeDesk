param(
    [string]$Alias = "plumedesk",
    [string]$Password = "",
    [string]$DName = "CN=PlumeDesk, O=PlumeDesk, C=CN",
    [int]$ValidityDays = 9125,
    [switch]$Force
)

$ErrorActionPreference = "Stop"

$Root = Split-Path -Parent $PSScriptRoot
$AndroidDir = Join-Path $Root "clients\android"
$KeystorePath = Join-Path $AndroidDir "release.keystore"
$PropsPath = Join-Path $AndroidDir "keystore.properties"

if ((Test-Path $KeystorePath) -and (-not $Force)) {
    throw "Keystore already exists at $KeystorePath. Refusing to overwrite (pass -Force only if you understand existing installs will need uninstalling)."
}

# Locate keytool
$Keytool = Get-Command keytool -ErrorAction SilentlyContinue | Select-Object -ExpandProperty Source
if (-not $Keytool -and $env:JAVA_HOME) {
    $Candidate = Join-Path $env:JAVA_HOME "bin\keytool.exe"
    if (Test-Path $Candidate) { $Keytool = $Candidate }
}
if (-not $Keytool) {
    throw "keytool not found. Install JDK 17+ or set JAVA_HOME."
}

if ([string]::IsNullOrWhiteSpace($Password)) {
    $Bytes = New-Object byte[] 24
    [System.Security.Cryptography.RandomNumberGenerator]::Create().GetBytes($Bytes)
    $Password = [Convert]::ToBase64String($Bytes) -replace '[^a-zA-Z0-9]', ''
    if ($Password.Length -lt 20) {
        $Password = $Password + "PlumeDesk2027"
    }
}

New-Item -ItemType Directory -Force -Path $AndroidDir | Out-Null
if (Test-Path $KeystorePath) {
    Remove-Item -Force $KeystorePath
}

Write-Host "Generating persistent PKCS12 release keystore at $KeystorePath ..."
& $Keytool -genkeypair `
    -v `
    -storetype PKCS12 `
    -keystore $KeystorePath `
    -alias $Alias `
    -keyalg RSA `
    -keysize 2048 `
    -validity $ValidityDays `
    -storepass $Password `
    -keypass $Password `
    -dname $DName

if ($LASTEXITCODE -ne 0) {
    throw "keytool failed with exit code $LASTEXITCODE"
}

$PropsContent = @(
    "storeFile=release.keystore",
    "storePassword=$Password",
    "keyAlias=$Alias",
    "keyPassword=$Password"
) -join "`r`n"
[System.IO.File]::WriteAllText($PropsPath, $PropsContent + "`r`n", [System.Text.UTF8Encoding]::new($false))

$B64 = [Convert]::ToBase64String([System.IO.File]::ReadAllBytes($KeystorePath))

Write-Host ""
Write-Host "Done! Local Gradle signing configured via:" -ForegroundColor Green
Write-Host "  - $KeystorePath (gitignored - BACK THIS UP SAFELY!)"
Write-Host "  - $PropsPath (gitignored)"
Write-Host ""
Write-Host "Add these 4 GitHub Repository Secrets (Settings -> Secrets and variables -> Actions):" -ForegroundColor Cyan
Write-Host "----------------------------------------------------------------"
Write-Host "ANDROID_KEY_ALIAS=$Alias"
Write-Host "ANDROID_KEYSTORE_PASSWORD=$Password"
Write-Host "ANDROID_KEY_PASSWORD=$Password"
Write-Host "ANDROID_KEYSTORE_BASE64=$B64"
Write-Host "----------------------------------------------------------------"
Write-Host "Note: After setting these Secrets, all future CI and local APKs will share the same signature and support seamless overwrite updates."
