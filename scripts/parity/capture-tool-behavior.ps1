param(
  [string]$Exe = "$PSScriptRoot\..\..\src-tauri\binaries\admAgent-x86_64-pc-windows-gnu.exe",
  [string]$Out = '',
  [string]$ToolCall = '{"name":"bash","arguments":{"command":"sleep 30","auto_background_after":1}}',
  [string]$Prompt = '跑一下这条命令'
)

# 工具行为取证：隔离的原版实例 + 假 LLM（首条非标题请求返回一次 tool_calls），驱动原版真实执行工具，
# 抓「工具结果返回给模型的文本」。当前用于 bash 的 auto_background_after（自动转后台）。
# 产物：<Out>\fake-llm-<时间戳>.jsonl（全部请求）、<Out>\turn.json（消息与 tool_result 原文）。
# 隔离方式与 capture-runtime-contract.ps1 相同（私有 LOCALAPPDATA/HOME/ADMAGENT_GLOBAL_DATA、独立端口、禁用遥测）。

$ErrorActionPreference = 'Stop'
$Out = if ($Out) { $Out } else { Join-Path ([System.IO.Path]::GetTempPath()) ('admx-tool-' + [Guid]::NewGuid().ToString('N')) }
$work = Join-Path $Out 'work'
New-Item -ItemType Directory -Force -Path $Out, $work, "$work\global", "$work\ws" | Out-Null
$log = Join-Path $Out ('fake-llm-' + (Get-Date -Format 'yyyyMMddHHmmss') + '.jsonl')

function New-FreePort {
  $l = [System.Net.Sockets.TcpListener]::new([System.Net.IPAddress]::Loopback, 0)
  $l.Start(); $p = $l.LocalEndpoint.Port; $l.Stop(); return $p
}

Add-Type -AssemblyName System.Net.Http
$hc = [System.Net.Http.HttpClient]::new()
$hc.Timeout = [TimeSpan]::FromSeconds(60)
$origPort = New-FreePort
$llmPort = New-FreePort
$base = "http://127.0.0.1:$origPort"

function Invoke-Json([string]$Method, [string]$Path, $Body) {
  $req = [System.Net.Http.HttpRequestMessage]::new([System.Net.Http.HttpMethod]::new($Method), $base + $Path)
  if ($null -ne $Body) {
    $req.Content = [System.Net.Http.StringContent]::new(($Body | ConvertTo-Json -Depth 20 -Compress), [System.Text.Encoding]::UTF8, 'application/json')
  }
  $resp = $hc.SendAsync($req).GetAwaiter().GetResult()
  $text = $resp.Content.ReadAsStringAsync().GetAwaiter().GetResult()
  $json = $null
  try { $json = $text | ConvertFrom-Json -ErrorAction Stop } catch { $json = $null }
  $status = [int]$resp.StatusCode
  $resp.Dispose()
  [pscustomobject]@{ Status = $status; Body = $text; Json = $json }
}

$cfg = [ordered]@{
  model    = @{ model = 'fake-model'; provider = 'fake' }
  providers = @{
    fake = @{
      id = 'fake'; name = 'Fake'; type = 'openai-compat'; discover_models = $false
      base_url = "http://127.0.0.1:$llmPort/v1"; api_key = 'test'
      models   = @(@{
        id = 'fake-model'; name = 'Fake Model'; ctx_size = 128000; context_window = 128000
        provider_max_output_tokens = 4096; default_reasoning_effort = 'medium'
        reasoning_levels = @('low', 'medium', 'high'); supports_images = $false; can_reason = $false; options = @{}
      })
    }
  }
} | ConvertTo-Json -Depth 12
Set-Content -LiteralPath "$work\global\admAgent.json" -Value $cfg -Encoding utf8

$keys = 'LOCALAPPDATA', 'HOME', 'ADMAGENT_GLOBAL_DATA', 'ADMAGENT_DISABLE_METRICS', 'FAKE_LLM_PORT', 'FAKE_LLM_LOG', 'FAKE_LLM_REPLY', 'FAKE_LLM_TOOLCALL'
$saved = @{}
foreach ($k in $keys) { $saved[$k] = [Environment]::GetEnvironmentVariable($k, 'Process') }
$llmProc = $null; $origProc = $null
try {
  $env:FAKE_LLM_PORT = "$llmPort"; $env:FAKE_LLM_LOG = $log; $env:FAKE_LLM_REPLY = 'ok'; $env:FAKE_LLM_TOOLCALL = $ToolCall
  $llmProc = Start-Process -FilePath (Get-Command node).Source -ArgumentList @((Join-Path $PSScriptRoot 'fake-llm-server.js')) -PassThru -WindowStyle Hidden
  $env:LOCALAPPDATA = $work; $env:HOME = $work; $env:ADMAGENT_GLOBAL_DATA = "$work\global"
  $env:ADMAGENT_DISABLE_METRICS = '1'
  $origProc = Start-Process -FilePath (Resolve-Path -LiteralPath $Exe).Path -ArgumentList @('server', '--host', "tcp://127.0.0.1:$origPort", '--cwd', "$work\ws", '--data-dir', "$work\global") -PassThru -WindowStyle Hidden
} finally {
  foreach ($k in $keys) { [Environment]::SetEnvironmentVariable($k, $saved[$k], 'Process') }
}

function Wait-Endpoint([string]$Url, [string]$What) {
  for ($i = 0; $i -lt 150; $i++) {
    try {
      $r = $hc.GetAsync($Url).GetAwaiter().GetResult()
      $ok = ([int]$r.StatusCode -eq 200)
      $r.Dispose()
      if ($ok) { return }
    } catch { }
    Start-Sleep -Milliseconds 100
  }
  throw "$What 未就绪：$Url"
}

try {
  Wait-Endpoint "http://127.0.0.1:$llmPort/healthz" '假 LLM'
  Wait-Endpoint "$base/v1/health" '原版'
  Write-Output "[tool] original pid=$($origProc.Id) port=$origPort  fake-llm pid=$($llmProc.Id) port=$llmPort"

  $wsr = Invoke-Json POST '/v1/workspaces' @{ path = "$work\ws"; client_id = '6f1c9f9e-2a5b-4c31-9d0a-3f5f8f0a1b2c' }
  if (-not $wsr.Json -or -not $wsr.Json.id) { throw "create workspace failed: $($wsr.Status) $($wsr.Body)" }
  $ws = $wsr.Json.id
  [void](Invoke-Json POST "/v1/workspaces/$ws/agent/init" @{})
  $s = Invoke-Json POST "/v1/workspaces/$ws/sessions" @{}
  $sid = $s.Json.id
  $send = Invoke-Json POST "/v1/workspaces/$ws/agent" @{ session_id = $sid; prompt = $Prompt }
  Write-Output "[tool] send=$($send.Status)"
  # 轮询消息（而不是只看 is_busy）：工具结果一出现就缓存；原版可能在轮次结束后很快回收工作区，
  # 读不到时用缓存。见到 tool_call / tool_result 后再补读一次就停。
  $lastMsgs = $null
  $sawToolPart = $false
  $deadline = (Get-Date).AddSeconds(120)
  do {
    Start-Sleep -Milliseconds 400
    try {
      $msgs = Invoke-Json GET "/v1/workspaces/$ws/sessions/$sid/messages" $null
      $lastMsgs = $msgs.Json
    } catch { break }
    $sawToolPart = $false
    foreach ($m in @($lastMsgs)) {
      foreach ($p in @($m.parts)) {
        if ($p.type -eq 'tool_result') { $sawToolPart = $true }
      }
    }
  } while (-not $sawToolPart -and (Get-Date) -lt $deadline)
  if ($sawToolPart) {
    Start-Sleep -Milliseconds 800
    try { $msgs = Invoke-Json GET "/v1/workspaces/$ws/sessions/$sid/messages" $null; $lastMsgs = $msgs.Json } catch { }
  }
  $msgsJson = if ($lastMsgs) { $lastMsgs } else { @() }
  [ordered]@{ generatedAt = (Get-Date).ToString('o'); workspace = $ws; session = $sid; log = $log; messages = $msgsJson } |
    ConvertTo-Json -Depth 40 | Set-Content -LiteralPath (Join-Path $Out 'turn.json') -Encoding utf8

  # 打印每条消息的 role 与文本 / 工具结果，便于直接读契约
  foreach ($m in @($msgsJson)) {
    $label = "$($m.role)"
    foreach ($p in @($m.parts)) {
      if ($p.type -eq 'text') { "[$label text] " + (($p.data | ConvertTo-Json -Compress -Depth 5)) }
      elseif ($p.type -eq 'tool_call') { "[$label tool_call] " + ($p.data | ConvertTo-Json -Compress -Depth 8) }
      elseif ($p.type -eq 'tool_result') { "[$label tool_result] " + ($p.data | ConvertTo-Json -Compress -Depth 8) }
    }
  }
  Write-Output "[tool] out=$Out"
} finally {
  $hc.Dispose()
  foreach ($p in @($origProc, $llmProc)) { if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue } }
}
