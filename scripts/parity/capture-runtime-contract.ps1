param(
  [string]$Exe = "$PSScriptRoot\..\..\src-tauri\binaries\admAgent-x86_64-pc-windows-gnu.exe",
  [string]$Out = ''
)

# 运行时契约取证：隔离的原版实例 + 假 LLM（scripts/parity/fake-llm-server.js）。
# 差分基座只能比 HTTP 响应；原版发给模型的请求体（system 提示词、content 数组形状、<system_info> 注入、
# 标题生成请求）必须靠假模型服务抓取。流程：写隔离配置（provider 指向假 LLM，主模型 supports_images=false，
# 视觉模型也指向假 LLM）→ 起假 LLM → 起原版 → 建工作区并 agent/init → 跑两个会话 →
#   A：文本附件 + 二进制附件
#   B：图片附件 + 文本附件
# → 等轮次结束 → 读会话标题与消息 → 停。隔离方式同 capture-parity.ps1（私有 LOCALAPPDATA/HOME/
# ADMAGENT_GLOBAL_DATA、独立端口、禁用遥测），不读用户配置。
# 产物：<Out>\fake-llm-<时间戳>.jsonl（原版发给模型的每个请求）、<Out>\summary.json（标题与消息旁证）。

$ErrorActionPreference = 'Stop'
$repo = (Resolve-Path "$PSScriptRoot\..\..\").Path
$Out = if ($Out) { $Out } else { Join-Path ([System.IO.Path]::GetTempPath()) ('admx-contract-' + [Guid]::NewGuid().ToString('N')) }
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

# 隔离配置：主模型纯文本（supports_images=false 才会走 <system_info> 注入），视觉模型指向同一个假 LLM
$cfg = [ordered]@{
  model              = @{ model = 'fake-model'; provider = 'fake' }
  agent_vision_model = @{ provider = 'fake'; model = 'fake-model' }
  providers          = @{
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

$keys = 'LOCALAPPDATA', 'HOME', 'ADMAGENT_GLOBAL_DATA', 'ADMAGENT_DISABLE_METRICS', 'FAKE_LLM_PORT', 'FAKE_LLM_LOG', 'FAKE_LLM_REPLY'
$saved = @{}
foreach ($k in $keys) { $saved[$k] = [Environment]::GetEnvironmentVariable($k, 'Process') }
$llmProc = $null; $origProc = $null
try {
  $env:FAKE_LLM_PORT = "$llmPort"; $env:FAKE_LLM_LOG = $log; $env:FAKE_LLM_REPLY = 'ok'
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

function ConvertTo-B64Text([string]$Text) { [Convert]::ToBase64String([System.Text.Encoding]::UTF8.GetBytes($Text)) }

function Invoke-Turn([string]$Ws, [string]$Prompt, $Attachments) {
  $s = Invoke-Json POST "/v1/workspaces/$Ws/sessions" @{}
  if (-not $s.Json -or -not $s.Json.id) { throw "create session failed: $($s.Status) $($s.Body)" }
  $sid = $s.Json.id
  $body = [ordered]@{ session_id = $sid; prompt = $Prompt }
  if ($Attachments) { $body.attachments = $Attachments }
  $send = Invoke-Json POST "/v1/workspaces/$Ws/agent" $body
  # 先等轮次真正开始，再等它结束；标题生成在首轮之后触发，末尾再留一点时间
  Start-Sleep -Milliseconds 1500
  $deadline = (Get-Date).AddSeconds(90)
  do {
    Start-Sleep -Milliseconds 500
    $st = Invoke-Json GET "/v1/workspaces/$Ws/agent/sessions/$sid" $null
  } while ($st.Json -and $st.Json.is_busy -eq $true -and (Get-Date) -lt $deadline)
  Start-Sleep -Seconds 4
  $sess = Invoke-Json GET "/v1/workspaces/$Ws/sessions/$sid" $null
  $msgs = Invoke-Json GET "/v1/workspaces/$Ws/sessions/$sid/messages" $null
  [ordered]@{
    session_id = $sid; send_status = $send.Status; send_body = $send.Body
    busy_at_end = $st.Json.is_busy; title = $sess.Json.title; session = $sess.Json; messages = $msgs.Json
  }
}

try {
  Wait-Endpoint "http://127.0.0.1:$llmPort/healthz" '假 LLM'
  Wait-Endpoint "$base/v1/health" '原版'
  Write-Output "[contract] original pid=$($origProc.Id) port=$origPort  fake-llm pid=$($llmProc.Id) port=$llmPort"

  $wsr = Invoke-Json POST '/v1/workspaces' @{ path = "$work\ws"; client_id = '6f1c9f9e-2a5b-4c31-9d0a-3f5f8f0a1b2c' }
  if (-not $wsr.Json -or -not $wsr.Json.id) { throw "create workspace failed: $($wsr.Status) $($wsr.Body)" }
  $ws = $wsr.Json.id
  $init = Invoke-Json POST "/v1/workspaces/$ws/agent/init" @{}
  Write-Output "[contract] workspace=$ws agent/init=$($init.Status)"

  $txt = @{ file_path = ''; file_name = 'notes.txt'; mime_type = 'text/plain'; content = (ConvertTo-B64Text "hello attachment`n") }
  $bin = @{ file_path = ''; file_name = 'data.bin'; mime_type = 'application/octet-stream'; content = [Convert]::ToBase64String([byte[]](1, 2, 3, 4, 5, 6, 7, 8)) }
  $png = @{ file_path = ''; file_name = 'dot.png'; mime_type = 'image/png'; content = 'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==' }

  $a = Invoke-Turn $ws '看一下这两个附件' @($txt, $bin)
  Write-Output "[contract] A text+binary: send=$($a.send_status) title=[$($a.title)]"
  $b = Invoke-Turn $ws '这张图和这个文本说了什么' @($png, $txt)
  Write-Output "[contract] B image+text : send=$($b.send_status) title=[$($b.title)]"

  [ordered]@{ generatedAt = (Get-Date).ToString('o'); log = $log; workspace = $ws; sessions = @(
    [ordered]@{ label = 'A_text_and_binary'; result = $a }, [ordered]@{ label = 'B_image_and_text'; result = $b }) } |
    ConvertTo-Json -Depth 40 | Set-Content -LiteralPath (Join-Path $Out 'summary.json') -Encoding utf8
  Write-Output "[contract] out=$Out"
} finally {
  $hc.Dispose()
  foreach ($p in @($origProc, $llmProc)) { if ($p -and -not $p.HasExited) { Stop-Process -Id $p.Id -Force -ErrorAction SilentlyContinue } }
}
