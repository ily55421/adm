# Windows 自签名脚本：签署 Wails 主程序与 NSIS 安装器
$ErrorActionPreference = "Stop"

$AppPath = "desktop-go\build\bin\ADMX.exe"
$InstallerPath = "desktop-go\build\bin\ADMX-amd64-installer.exe"
$CertName = "ADMX Self-Signed Cert"

Write-Host "=== Windows 自签名脚本 ===" -ForegroundColor Cyan
$Targets = @($AppPath, $InstallerPath) | Where-Object { Test-Path $_ }
if ($Targets.Count -eq 0) {
    throw "找不到 ADMX.exe 或 NSIS 安装器；请先运行 pnpm desktop:build:windows"
}

$Cert = Get-ChildItem -Path Cert:\CurrentUser\My -CodeSigningCert | Where-Object { $_.Subject -eq "CN=$CertName" } | Select-Object -First 1
if (-not $Cert) {
    $Cert = New-SelfSignedCertificate -Type CodeSigningCert -Subject "CN=$CertName" -CertStoreLocation Cert:\CurrentUser\My -NotAfter (Get-Date).AddYears(10)
}
foreach ($Target in $Targets) {
    Write-Host "签署 $Target" -ForegroundColor Green
    Set-AuthenticodeSignature -FilePath $Target -Certificate $Cert -HashAlgorithm SHA256 | Format-List
}
