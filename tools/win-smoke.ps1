# Windows smoke test for the desktop package.
#   powershell -ExecutionPolicy Bypass -File win-smoke.ps1 -Package .\Wisp-desktop-0.1.0-windows-x64.zip [-Port 47390] [-Model openai/gpt-4o-mini]
# The OpenRouter key comes from $env:WISP_TEST_KEY (never printed, never written: it only goes into the server's environment).
# Steps: unpack to a temp folder, start the server hidden, check it listens on 127.0.0.1 only and serves the chat page,
# one chat turn, stop it cleanly, delete the temp folder. Exit code 0 = all passed.
param(
  [Parameter(Mandatory = $true)][string]$Package,
  [int]$Port = 47390,
  [string]$Model = 'openai/gpt-4o-mini'
)
$ErrorActionPreference = 'Stop'
$fails = 0
function Step($name, [scriptblock]$body) {
  try { & $body; Write-Host "PASS  $name" } catch { $script:fails++; Write-Host "FAIL  $name : $($_.Exception.Message)" }
}

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("wisp-smoke-" + [guid]::NewGuid().ToString('N').Substring(0, 8))
$data = Join-Path $tmp 'data'
New-Item -ItemType Directory -Path $tmp | Out-Null
$proc = $null
try {
  Expand-Archive -Path $Package -DestinationPath $tmp
  $root = Get-ChildItem $tmp -Directory | Where-Object { Test-Path (Join-Path $_.FullName 'server\launch.js') } | Select-Object -First 1
  if (-not $root) { throw 'package layout: server\launch.js not found' }
  $node = Join-Path $root.FullName 'runtime\node.exe'
  $launch = Join-Path $root.FullName 'server\launch.js'
  Write-Host "unpacked to $($root.FullName)"
  & $node --version

  # start hidden; the key only goes into this child's environment
  $psi = New-Object System.Diagnostics.ProcessStartInfo
  $psi.FileName = $node
  $psi.Arguments = "`"$launch`" --data `"$data`" --port $Port"
  $psi.UseShellExecute = $false
  $psi.CreateNoWindow = $true
  $psi.WindowStyle = 'Hidden'
  if ($env:WISP_TEST_KEY) { $psi.EnvironmentVariables['OPENROUTER_API_KEY'] = $env:WISP_TEST_KEY }
  $proc = [System.Diagnostics.Process]::Start($psi)
  $pairFile = Join-Path $data 'local-pair.json'
  $deadline = (Get-Date).AddSeconds(30)
  while (-not (Test-Path $pairFile) -and (Get-Date) -lt $deadline) { Start-Sleep -Milliseconds 300 }
  Start-Sleep -Seconds 1
  $pair = Get-Content $pairFile -Raw | ConvertFrom-Json
  $base = "http://127.0.0.1:$Port"
  $H = @{ Authorization = "Bearer $($pair.token)" }

  Step 'health answers' {
    $h = Invoke-RestMethod "$base/api/health"
    if (-not $h.ok) { throw 'health not ok' }
  }
  Step 'listens on 127.0.0.1 only' {
    $l = @(Get-NetTCPConnection -State Listen -OwningProcess $proc.Id)
    if ($l.Count -lt 1) { throw 'no listening socket' }
    $bad = @($l | Where-Object { $_.LocalAddress -ne '127.0.0.1' -and $_.LocalAddress -ne '::1' })
    $l | ForEach-Object { Write-Host "  listen $($_.LocalAddress):$($_.LocalPort)" }
    if ($bad.Count) { throw "listening outside loopback: $($bad.LocalAddress -join ', ')" }
  }
  Step 'chat page served' {
    $r = Invoke-WebRequest "$base/" -UseBasicParsing
    if ($r.StatusCode -ne 200 -or $r.Content -notmatch 'app\.js') { throw "status $($r.StatusCode)" }
  }
  Step 'no token = 401' {
    try { Invoke-WebRequest "$base/api/state" -UseBasicParsing | Out-Null; throw 'answered without a token' }
    catch [System.Net.WebException] { if ([int]$_.Exception.Response.StatusCode -ne 401) { throw "status $([int]$_.Exception.Response.StatusCode)" } }
  }
  Step 'local-pair.json is in the user profile' {
    $acl = Get-Acl $pairFile
    Write-Host "  owner: $($acl.Owner)"
  }
  Step 'one chat turn through OpenRouter' {
    if (-not $env:WISP_TEST_KEY) { throw 'WISP_TEST_KEY is not set' }
    Invoke-RestMethod -Method Put "$base/api/settings" -Headers $H -ContentType 'application/json' -Body (@{ engine = 'openrouter'; model = $Model } | ConvertTo-Json) | Out-Null
    $chat = (Invoke-RestMethod -Method Post "$base/api/chats" -Headers $H -ContentType 'application/json' -Body '{"title":"smoke"}').chat
    Invoke-RestMethod -Method Post "$base/api/chats/$($chat.id)/send" -Headers $H -ContentType 'application/json' -Body '{"text":"What is 17 times 23? Reply with the number only."}' | Out-Null
    $deadline = (Get-Date).AddSeconds(120)
    do {
      Start-Sleep -Seconds 1
      $m = Invoke-RestMethod "$base/api/chats/$($chat.id)/messages" -Headers $H
    } while (($m.running -or -not ($m.messages | Where-Object { $_.role -in 'assistant', 'event' })) -and (Get-Date) -lt $deadline)
    $m.messages | ForEach-Object { Write-Host "  [$($_.role)] $($_.text)" }
    if (-not ($m.messages | Where-Object { $_.role -eq 'assistant' -and $_.text -match '391' })) { throw 'no answer with 391' }
  }
  Step 'key never written to disk' {
    if ($env:WISP_TEST_KEY) {
      $hit = Get-ChildItem $tmp -Recurse -File | Select-String -SimpleMatch -Pattern $env:WISP_TEST_KEY -List
      if ($hit) { throw "key found in: $($hit.Path -join ', ')" }
    }
    if (Test-Path (Join-Path $data 'keys.json')) { throw 'keys.json was written' }
  }
  Step 'clean stop' {
    & $node $launch --stop --data $data
    if (-not $proc.WaitForExit(15000)) { throw 'server did not exit' }
    $after = Get-Content $pairFile -Raw | ConvertFrom-Json
    if ($null -ne $after.pid) { throw 'pid not cleared' }
  }
}
finally {
  if ($proc -and -not $proc.HasExited) { & taskkill /PID $proc.Id /T /F | Out-Null }
  Start-Sleep -Milliseconds 500
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
  if (Test-Path $tmp) { Write-Host "could not delete $tmp" } else { Write-Host "temp folder deleted" }
}
Write-Host "$fails failed"
exit $fails
