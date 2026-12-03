<#
.SYNOPSIS
采集 ADMX 源码服务端构建与已安装实例的身份快照。

.DESCRIPTION
脚本不读取 adm-binaries、不启动服务、不读取配置内容。快照分别记录：
1. Tauri 当前构建的源码 sidecar（src-tauri/binaries/admxAgent-<triple>）。
2. server/ Go 源码树与 parity harness 指纹。
3. 若有已安装 ADMX，记录安装版主程序及同目录 sidecar 的 SHA-256。
历史 0.8.4 官方二进制证据保留在仓库旧快照中，不由本脚本重写成新版本证据。
#>
param(
  [string]$OutFile = '',
  [string]$AppRoot = '',
  [string]$ServerRoot = '',
  [string]$TargetTriple = 'x86_64-pc-windows-gnu'
)

$ErrorActionPreference = 'Stop'
$repoRoot = if ($AppRoot) { (Resolve-Path -LiteralPath $AppRoot).Path } else { Split-Path -Parent $PSScriptRoot }
$serverDir = if ($ServerRoot) { (Resolve-Path -LiteralPath $ServerRoot).Path } else { Join-Path $repoRoot 'server' }

function Get-Sha256([string]$Path) {
  if (-not $Path -or -not (Test-Path -LiteralPath $Path)) { return $null }
  (Get-FileHash -LiteralPath $Path -Algorithm SHA256).Hash
}

function Get-TreeSha256([string]$Dir, [string[]]$Include) {
  if (-not (Test-Path -LiteralPath $Dir)) { return $null }
  $root = (Resolve-Path -LiteralPath $Dir).Path.TrimEnd('\', '/')
  $files = Get-ChildItem -LiteralPath $root -Recurse -File -Include $Include | Sort-Object FullName
  if (-not $files) { return $null }
  $lines = foreach ($file in $files) {
    $relative = $file.FullName.Substring($root.Length).TrimStart('\', '/') -replace '\\', '/'
    "$relative`:$(Get-Sha256 $file.FullName)"
  }
  $bytes = [System.Text.Encoding]::UTF8.GetBytes(($lines -join "`n"))
  $sha = [System.Security.Cryptography.SHA256]::Create()
  try { ($sha.ComputeHash($bytes) | ForEach-Object { $_.ToString('x2') }) -join '' } finally { $sha.Dispose() }
}

function Get-GoModuleInfo([string]$Path) {
  if (-not $Path -or -not (Test-Path -LiteralPath $Path) -or -not (Get-Command go -ErrorAction SilentlyContinue)) { return $null }
  $output = & go version -m $Path 2>$null
  if ($LASTEXITCODE -ne 0 -or -not $output) { return $null }
  $info = @{ goVersion = $null; entryPath = $null; modulePath = $null; moduleVersion = $null }
  foreach ($line in $output) {
    $trimmed = $line.Trim()
    if (-not $info.goVersion -and $trimmed -match ':\s*(go[\w.]+)\s*$') { $info.goVersion = $Matches[1] }
    elseif (-not $info.entryPath -and $trimmed -match '^path\s+(\S+)$') { $info.entryPath = $Matches[1] }
    elseif (-not $info.modulePath -and $trimmed -match '^mod\s+(\S+)\s+(\S+)') {
      $info.modulePath = $Matches[1]
      $info.moduleVersion = $Matches[2]
    }
  }
  [pscustomobject]$info
}

$tauriConfigPath = Join-Path $repoRoot 'src-tauri/tauri.conf.json'
if (-not (Test-Path -LiteralPath $tauriConfigPath)) { throw "未找到 $tauriConfigPath" }
$tauriConfig = Get-Content -LiteralPath $tauriConfigPath -Raw | ConvertFrom-Json
$productName = $tauriConfig.productName
$extension = if ($TargetTriple -like '*windows*') { '.exe' } else { '' }
$sidecarPath = Join-Path $repoRoot "src-tauri/binaries/admxAgent-$TargetTriple$extension"
$sidecarInfo = Get-GoModuleInfo $sidecarPath

$gitHead = $null
$gitHeadSubject = $null
$gitDirty = @()
if (Get-Command git -ErrorAction SilentlyContinue) {
  $gitHead = (& git -C $repoRoot rev-parse HEAD 2>$null)
  if ($LASTEXITCODE -ne 0) { $gitHead = $null }
  $gitHeadSubject = (& git -C $repoRoot log -1 --format='%ci %s' 2>$null)
  $gitDirty = @(& git -C $repoRoot status --porcelain 2>$null)
}

$installDir = if ($env:LOCALAPPDATA) { Join-Path $env:LOCALAPPDATA $productName } else { $null }
$installedExe = if ($installDir) { Join-Path $installDir ($productName + '.exe') } else { $null }
$installedSidecar = if ($installDir) { Join-Path $installDir 'admxAgent.exe' } else { $null }
$installedVersion = $null
if ($installedExe -and (Test-Path -LiteralPath $installedExe)) { $installedVersion = (Get-Item -LiteralPath $installedExe).VersionInfo.ProductVersion }
$moduleFile = Join-Path $serverDir 'go.mod'
$sumFile = Join-Path $serverDir 'go.sum'
$sourceInclude = @('*.go', '*.json', '*.md', '*.css', '*.js', '*.html', '*.png', 'go.mod', 'go.sum')
$sourceFiles = @(Get-ChildItem -LiteralPath $serverDir -Recurse -File -Include $sourceInclude -ErrorAction SilentlyContinue)
$sourceTreeHash = Get-TreeSha256 $serverDir $sourceInclude
$requiredSourceFiles = @('go.mod', 'go.sum', 'cmd/admAgent/main.go', 'toolcatalogue.go', 'toolcatalogue.json', 'swagger.go', 'swagger/doc.json', 'swagger-ui/index.html')
$sourceComplete = $sourceFiles.Count -gt 0 -and [bool]$sourceTreeHash
foreach ($required in $requiredSourceFiles) { if (-not (Test-Path -LiteralPath (Join-Path $serverDir $required))) { $sourceComplete = $false } }
$buildSidecarHash = Get-Sha256 $sidecarPath
$installedSidecarHash = Get-Sha256 $installedSidecar

$snapshot = [ordered]@{
  capturedAt = (Get-Date).ToString('yyyy-MM-ddTHH:mm:sszzz')
  app = [ordered]@{ productName = $productName; version = $tauriConfig.version; identifier = $tauriConfig.identifier; gitHead = $gitHead; gitHeadInfo = $gitHeadSubject; gitDirty = $gitDirty }
  sourceAgent = [ordered]@{
    targetTriple = $TargetTriple
    entryPath = if ($sidecarInfo) { $sidecarInfo.entryPath } else { $null }
    modulePath = if ($sidecarInfo) { $sidecarInfo.modulePath } else { $null }
    moduleVersion = if ($sidecarInfo) { $sidecarInfo.moduleVersion } else { $null }
    goVersion = if ($sidecarInfo) { $sidecarInfo.goVersion } else { $null }
    binaryPath = "src-tauri/binaries/admxAgent-$TargetTriple$extension"
    binaryBytes = if (Test-Path -LiteralPath $sidecarPath) { (Get-Item -LiteralPath $sidecarPath).Length } else { $null }
    binarySha256 = $buildSidecarHash
    sourceDir = if ($ServerRoot) { $ServerRoot } else { 'server' }
    sourceFileCount = $sourceFiles.Count
    sourceTreeSha256 = $sourceTreeHash
    goModSha256 = Get-Sha256 $moduleFile
    goSumSha256 = Get-Sha256 $sumFile
    sourceManifestComplete = [bool]$sourceComplete
  }
  installed = [ordered]@{
    dir = $installDir
    productVersion = $installedVersion
    exeBytes = if ($installedExe -and (Test-Path -LiteralPath $installedExe)) { (Get-Item -LiteralPath $installedExe).Length } else { $null }
    exeSha256 = Get-Sha256 $installedExe
    sidecarSha256 = $installedSidecarHash
    sidecarMatchesBuild = [bool]($installedSidecarHash -and $buildSidecarHash -and ($installedSidecarHash -eq $buildSidecarHash))
  }
  parity = [ordered]@{
    harnessScript = 'scripts/parity/capture-parity.ps1'
    harnessSha256 = Get-Sha256 (Join-Path $repoRoot 'scripts/parity/capture-parity.ps1')
    testSha256 = Get-Sha256 (Join-Path $serverDir 'parity_test.go')
  }
  historicalBinaryBaseline = 'doc/admx-server-baseline.json (ADMX 0.8.4; historical official sidecar only)'
}

$json = $snapshot | ConvertTo-Json -Depth 6
if ($OutFile) {
  $outPath = if ([System.IO.Path]::IsPathRooted($OutFile)) { $OutFile } else { Join-Path $repoRoot $OutFile }
  $outDir = Split-Path -Parent $outPath
  if ($outDir -and -not (Test-Path -LiteralPath $outDir)) { New-Item -ItemType Directory -Path $outDir -Force | Out-Null }
  Set-Content -LiteralPath $outPath -Value $json -Encoding utf8NoBOM
  Write-Output "源码服务端基准快照已写入 $outPath"
} else {
  $json
}
