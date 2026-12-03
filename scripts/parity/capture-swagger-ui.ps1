param(
  [string]$Exe = "$PSScriptRoot\..\..\src-tauri\binaries\admAgent-x86_64-pc-windows-gnu.exe",
  [string]$ServerRoot = '',
  [string]$WorkDir = ''
)

# 从原版 admAgent.exe 的隔离实例抓取 Swagger 文档与 UI 静态资源，落盘到服务端源码目录供 go:embed：
#   <ServerRoot>/swagger/doc.json   <- GET /v1/docs/doc.json（逐字节）
#   <ServerRoot>/swagger-ui/<file>  <- GET /v1/docs/ 与其 index.html 引用的 css / js / png（另含 oauth2-redirect.html）
# 隔离方式与 capture-parity.ps1 相同：私有 LOCALAPPDATA/HOME/ADMAGENT_GLOBAL_DATA + 独立端口 + 禁用遥测，
# 不读用户配置，抓完即停。adm-binaries 换包后重跑本脚本刷新内嵌资源，再跑差分确认。
#
# 不引入 swaggo 依赖：原版把 UI 资源 go:embed 在依赖里，这里用抓取结果原样内嵌，既不新增依赖，
# 又能与原版响应逐字节一致（差分场景 docs_* 守门）。

$ErrorActionPreference = 'Stop'
$repo = (Resolve-Path "$PSScriptRoot\..\..\").Path
$serverRoot = if ($ServerRoot) { (Resolve-Path -LiteralPath $ServerRoot).Path } else { Join-Path $repo 'server' }
$docDir = Join-Path $serverRoot 'swagger'
$uiDir = Join-Path $serverRoot 'swagger-ui'
if (-not $WorkDir) { $WorkDir = Join-Path ([System.IO.Path]::GetTempPath()) ('admx-swagger-' + [Guid]::NewGuid().ToString('N')) }
New-Item -ItemType Directory -Force -Path $WorkDir, "$WorkDir\global", "$WorkDir\ws", $docDir, $uiDir | Out-Null

function New-FreePort {
  $l = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
  $l.Start(); $p = $l.LocalEndpoint.Port; $l.Stop(); return $p
}

function Get-Raw([string]$Path) {
  $resp = $hc.GetAsync($base + $Path).GetAwaiter().GetResult()
  try {
    $status = [int]$resp.StatusCode
    $bytes = $resp.Content.ReadAsByteArrayAsync().GetAwaiter().GetResult()
    $type = if ($resp.Content.Headers.ContentType) { $resp.Content.Headers.ContentType.ToString() } else { '' }
    [pscustomobject]@{ Status = $status; Type = $type; Bytes = $bytes }
  } finally { $resp.Dispose() }
}

Add-Type -AssemblyName System.Net.Http
$hc = [System.Net.Http.HttpClient]::new()
$hc.Timeout = [TimeSpan]::FromSeconds(30)
$port = New-FreePort
$base = "http://127.0.0.1:$port"
$proc = $null

$ol = $env:LOCALAPPDATA; $oh = $env:HOME; $og = $env:ADMAGENT_GLOBAL_DATA; $om = $env:ADMAGENT_DISABLE_METRICS
try {
  $env:LOCALAPPDATA = $WorkDir; $env:HOME = $WorkDir; $env:ADMAGENT_GLOBAL_DATA = "$WorkDir\global"
  $env:ADMAGENT_DISABLE_METRICS = '1'
  $proc = Start-Process -FilePath (Resolve-Path -LiteralPath $Exe).Path -ArgumentList @('server', '--host', "tcp://127.0.0.1:$port", '--cwd', "$WorkDir\ws", '--data-dir', "$WorkDir\global") -PassThru -WindowStyle Hidden
} finally {
  $env:LOCALAPPDATA = $ol; $env:HOME = $oh; $env:ADMAGENT_GLOBAL_DATA = $og
  if ($null -eq $om) { Remove-Item Env:ADMAGENT_DISABLE_METRICS -ErrorAction SilentlyContinue } else { $env:ADMAGENT_DISABLE_METRICS = $om }
}

try {
  $ready = $false
  for ($i = 0; $i -lt 150; $i++) {
    try {
      $r = $hc.GetAsync("$base/v1/health").GetAwaiter().GetResult()
      $ok = ([int]$r.StatusCode -eq 200)
      $r.Dispose()
      if ($ok) { $ready = $true; break }
    } catch { }
    Start-Sleep -Milliseconds 100
  }
  if (-not $ready) { throw "原版未就绪：$base/v1/health" }
  Write-Output "[swagger] original pid=$($proc.Id) port=$port"

  $doc = Get-Raw '/v1/docs/doc.json'
  if ($doc.Status -ne 200) { throw "GET /v1/docs/doc.json => $($doc.Status)" }
  [System.IO.File]::WriteAllBytes((Join-Path $docDir 'doc.json'), $doc.Bytes)
  Write-Output ("{0,-34} {1,9}  {2}" -f 'swagger/doc.json', $doc.Bytes.Length, $doc.Type)

  $index = Get-Raw '/v1/docs/'
  if ($index.Status -ne 200) { throw "GET /v1/docs/ => $($index.Status)" }
  $html = [System.Text.Encoding]::UTF8.GetString($index.Bytes)
  [System.IO.File]::WriteAllBytes((Join-Path $uiDir 'index.html'), $index.Bytes)
  Write-Output ("{0,-34} {1,9}  {2}" -f 'swagger-ui/index.html', $index.Bytes.Length, $index.Type)

  $refs = @([regex]::Matches($html, '[\x22\x27]\./([A-Za-z0-9_.\-]+)[\x22\x27]') | ForEach-Object { $_.Groups[1].Value } | Sort-Object -Unique)
  foreach ($name in @($refs + 'oauth2-redirect.html' | Sort-Object -Unique)) {
    $f = Get-Raw "/v1/docs/$name"
    if ($f.Status -ne 200) {
      Write-Output ("{0,-34} {1,9}  (HTTP {2}，跳过)" -f "swagger-ui/$name", 0, $f.Status)
      continue
    }
    [System.IO.File]::WriteAllBytes((Join-Path $uiDir $name), $f.Bytes)
    Write-Output ("{0,-34} {1,9}  {2}" -f "swagger-ui/$name", $f.Bytes.Length, $f.Type)
  }

  # 未知路径的原始行为（只探测不落盘）：差分场景 docs_unknown 据此判定
  foreach ($p in '/v1/docs/does-not-exist.txt', '/v1/docs') {
    $u = Get-Raw $p
    $text = [System.Text.Encoding]::UTF8.GetString($u.Bytes)
    if ($text.Length -gt 60) { $text = $text.Substring(0, 60) + '…' }
    Write-Output ("probe {0,-30} HTTP {1}  {2}  {3}" -f $p, $u.Status, $u.Type, ($text -replace '\s+', ' '))
  }
} finally {
  $hc.Dispose()
  if ($proc -and -not $proc.HasExited) { Stop-Process -Id $proc.Id -Force -ErrorAction SilentlyContinue }
}
