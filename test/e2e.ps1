# Usage: .\test\e2e.ps1 -Exe C:\full\path\beam.exe [-Work C:\short\dir]
# Pass a short -Work path if the repo lives deep in the filesystem: Windows PowerShell 5.1
# cannot list paths over 260 characters.
param([string]$Exe, [string]$Work = '')
$ErrorActionPreference = 'Stop'
$root = Split-Path -Parent $MyInvocation.MyCommand.Path
$work = if ($Work) { $Work } else { Join-Path $root 'work' }
Get-Process beam -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $Exe } | Stop-Process -Force
Remove-Item -Recurse -Force $work -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force $work | Out-Null

function Start-Agent($name, $port, $disc) {
  $home_ = Join-Path $work $name
  New-Item -ItemType Directory -Force $home_ | Out-Null
  if (-not (Test-Path (Join-Path $home_ 'config.json'))) {
    @{ name = $name; download_dir = (Join-Path $home_ 'Downloads') } | ConvertTo-Json | Set-Content -Encoding ascii (Join-Path $home_ 'config.json')
  }
  $psi = New-Object System.Diagnostics.ProcessStartInfo $Exe, 'run'
  $psi.UseShellExecute = $false
  foreach ($kv in @{ BEAM_HOME = $home_; BEAM_PORT = "$port"; BEAM_DISC_PORT = "$disc"; BEAM_BIND = '127.0.0.1';
                     BEAM_BEACON_TO = '47901,47911,47921'; BEAM_NO_SWEEP = '1'; BEAM_NO_INTEGRATION = '1'; BEAM_NO_TAILSCALE = '1';
                     BEAM_NO_CLIPBOARD = '1' }.GetEnumerator()) {
    $psi.EnvironmentVariables[$kv.Key] = $kv.Value
  }
  [System.Diagnostics.Process]::Start($psi) | Out-Null
}
function Api($port, $path, $body) {
  $h = @{ 'X-Beam-Local' = '1' }
  if ($null -eq $body) { return Invoke-RestMethod -Uri "http://127.0.0.1:$port$path" -Headers $h }
  return Invoke-RestMethod -Uri "http://127.0.0.1:$port$path" -Headers $h -Method Post -ContentType 'application/json' -Body ($body | ConvertTo-Json -Depth 5)
}
function WaitFor($what, [scriptblock]$cond, $secs = 20) {
  $sw = [Diagnostics.Stopwatch]::StartNew()
  while ($sw.Elapsed.TotalSeconds -lt $secs) { if (& $cond) { Write-Host ("OK   {0} ({1:N1}s)" -f $what, $sw.Elapsed.TotalSeconds); return } ; Start-Sleep -Milliseconds 200 }
  throw "TIMEOUT: $what"
}

Start-Agent 'Alpha' 47900 47901
Start-Agent 'Bravo' 47910 47911
WaitFor 'both agents up' { try { (Api 47900 '/api/local/ping') -and (Api 47910 '/api/local/ping') } catch { $false } }

WaitFor 'unpaired device visible via beacons' { (Api 47900 '/api/local/state').peers | Where-Object { $_.name -eq 'Bravo' -and -not $_.paired -and $_.online } }

# ---- one-click pairing: decline first, then accept ----
function PeerId($port, $name) { ((Api $port '/api/local/state').peers | Where-Object { $_.name -eq $name }).id }
function PairIn($port) { @((Api $port '/api/local/state').pair_in) | Where-Object { $_ } | Select-Object -First 1 }
$bravoId = PeerId 47900 'Bravo'
Api 47900 '/api/local/pair/start' @{ id = $bravoId } | Out-Null
WaitFor 'Bravo shows the pairing request' { PairIn 47910 }
Api 47910 '/api/local/pair/respond' @{ rid = (PairIn 47910).rid; accept = $false } | Out-Null
WaitFor 'Alpha sees "declined"' { (Api 47900 '/api/local/state').pair_out.state -eq 'declined' }
if ((Api 47900 '/api/local/state').peers | Where-Object { $_.paired }) { throw 'declined pairing paired anyway' }
Api 47900 '/api/local/pair/cancel' @{} | Out-Null

$out = Api 47900 '/api/local/pair/start' @{ id = $bravoId }
WaitFor 'Bravo shows the pairing request again' { PairIn 47910 }
$pin = PairIn 47910
if ($pin.sas -ne $out.sas -or $pin.sas -notmatch '^\d{3} \d{3}$') { throw "codes differ: $($pin.sas) vs $($out.sas)" }
Write-Host "OK   both computers show the same code ($($pin.sas))"
Api 47910 '/api/local/pair/respond' @{ rid = $pin.rid; accept = $true } | Out-Null
WaitFor 'paired on both sides after Accept' {
  ((Api 47900 '/api/local/state').peers | Where-Object { $_.name -eq 'Bravo' -and $_.paired -and $_.online }) -and
  ((Api 47910 '/api/local/state').peers | Where-Object { $_.name -eq 'Alpha' -and $_.paired -and $_.online })
}
if ((Api 47900 '/api/local/state').pair_out.state -ne 'accepted') { throw 'requester state not accepted' }

# ---- folder send (native path, as used by right-click > Send to) ----
$src = Join-Path $work 'src\Project X'
New-Item -ItemType Directory -Force "$src\sub\deeper", "$src\empty dir" | Out-Null
$rng = [Random]::new(7)
foreach ($i in 1..40) { $b = New-Object byte[] ($rng.Next(0, 300000)); $rng.NextBytes($b); [IO.File]::WriteAllBytes("$src\sub\file$i.bin", $b) }
[IO.File]::WriteAllBytes("$src\sub\deeper\zero.txt", @())
Set-Content "$src\readme (copy).txt" 'hello from Alpha'
$big = Join-Path $work 'src\big.bin'
$fs = [IO.File]::Create($big); $buf = New-Object byte[] (8MB); $rng.NextBytes($buf); foreach ($i in 1..128) { $fs.Write($buf, 0, $buf.Length) }; $fs.Close()  # 1 GiB

$bravoDl = Join-Path $work 'Bravo\Downloads'
function Last($port) { @((Api $port '/api/local/state').transfers)[0] }

$r = Api 47900 '/api/local/send' @{ peer = 'Bravo'; paths = @($src) }
WaitFor 'folder transfer done' { (Last 47910).status -eq 'done' }
$srcFiles = Get-ChildItem -Recurse -File $src
$bad = 0
foreach ($f in $srcFiles) {
  $rel = $f.FullName.Substring((Split-Path $src).Length + 1)
  $dst = Join-Path $bravoDl $rel
  if (-not (Test-Path -LiteralPath $dst) -or (Get-FileHash -LiteralPath $f.FullName).Hash -ne (Get-FileHash -LiteralPath $dst).Hash) { $bad++; Write-Host "MISMATCH $rel" }
}
if ($bad) { throw "$bad files differ" }
if (-not (Test-Path "$bravoDl\Project X\empty dir")) { throw 'empty dir missing' }
Write-Host "OK   all $($srcFiles.Count) files identical (SHA-256), empty folder kept"

# ---- same folder again -> must not overwrite ----
Api 47900 '/api/local/send' @{ peer = 'Bravo'; paths = @($src) } | Out-Null
WaitFor 'second copy lands as "Project X (1)"' { Test-Path "$bravoDl\Project X (1)\sub\file40.bin" }

# ---- browser relay path (what drag & drop in the window uses) ----
$relay = Api 47910 '/api/local/relay/start' @{ peer = 'Alpha'; title = 'drop.txt'; entries = @(@{ path = 'drop.txt'; size = 11 }) }
Invoke-RestMethod -Uri "http://127.0.0.1:47910/api/local/relay/file/$($relay.id)/0" -Method Put -Headers @{ 'X-Beam-Local' = '1' } -Body ([Text.Encoding]::ASCII.GetBytes('dropped it!')) | Out-Null
Api 47910 "/api/local/relay/finish/$($relay.id)" @{} | Out-Null
if ((Get-Content (Join-Path $work 'Alpha\Downloads\drop.txt')) -ne 'dropped it!') { throw 'relay content wrong' }
Write-Host 'OK   window (relay) send Bravo -> Alpha'

# ---- sharing text and links ----
$msg = "Meeting notes`nline two with unicode: caf$([char]0xE9) $([char]0x2713) $([char]0x65E5)$([char]0x672C)"
$r = Invoke-RestMethod -Uri 'http://127.0.0.1:47900/api/local/text' -Headers @{ 'X-Beam-Local' = '1' } -Method Post -ContentType 'application/json; charset=utf-8' -Body ([Text.Encoding]::UTF8.GetBytes((@{ peer = 'Bravo'; text = $msg } | ConvertTo-Json)))
if ($r.status -ne 'sent') { throw "text not sent: $($r | ConvertTo-Json)" }
$got = @((Api 47910 '/api/local/state').texts)[0]
if ($got.dir -ne 'in' -or $got.peer_name -ne 'Alpha' -or $got.text -ne $msg -or $got.link) { throw "text arrived wrong: $($got | ConvertTo-Json)" }
Write-Host 'OK   text arrives intact (multi-line, unicode)'
Api 47910 '/api/local/text' @{ peer = 'Alpha'; text = 'https://github.com/zainulabedeen123/beam' } | Out-Null
$got = @((Api 47900 '/api/local/state').texts)[0]
if (-not $got.link -or $got.dir -ne 'in') { throw 'link not recognised' }
Write-Host 'OK   link sent back and recognised as a link'
try { Api 47900 '/api/local/text' @{ peer = 'Bravo'; text = '   ' } | Out-Null; throw 'empty text accepted' } catch { if ($_.Exception.Response.StatusCode.value__ -ne 400) { throw } }
try { Api 47900 '/api/local/text' @{ peer = 'Bravo'; text = ('x' * 300KB) } | Out-Null; throw 'huge text accepted' } catch { if ($_.Exception.Response.StatusCode.value__ -ne 400) { throw } }
try { Invoke-RestMethod -Uri 'http://127.0.0.1:47910/api/peer/text' -Method Post -Body '{"text":"spoof"}' -Headers @{ 'X-Beam-Id' = 'evil'; 'X-Beam-Sig' = 'x'; 'X-Beam-Ts' = '1' } | Out-Null; throw 'unsigned text accepted' } catch { if ($_.Exception.Response.StatusCode.value__ -ne 403) { throw } }
if (@((Api 47910 '/api/local/state').texts | Where-Object { $_.text -eq 'spoof' }).Count) { throw 'spoofed text stored' }
Write-Host 'OK   empty, oversized and unsigned text refused'

# ---- security: wrong key must be refused, other sites can't use local API ----
$code2 = 'AAAA-BBBB-CCCC-DDDD'
try { Invoke-RestMethod -Uri 'http://127.0.0.1:47900/api/local/state' | Out-Null; throw 'local API answered without header' } catch { if ($_.Exception.Response.StatusCode.value__ -ne 403) { throw } }
try { Invoke-RestMethod -Uri 'http://127.0.0.1:47900/api/peer/start' -Method Post -Body '{}' -Headers @{ 'X-Beam-Id' = 'evil'; 'X-Beam-Sig' = 'x'; 'X-Beam-Ts' = '1' } | Out-Null; throw 'unsigned peer request accepted' } catch { if ($_.Exception.Response.StatusCode.value__ -ne 403) { throw } }
Write-Host 'OK   unauthenticated requests refused (403)'

# ---- speed: 1 GiB file ----
$sw = [Diagnostics.Stopwatch]::StartNew()
Api 47900 '/api/local/send' @{ peer = 'Bravo'; paths = @($big) } | Out-Null
WaitFor '1 GiB transfer done' { (Last 47910).title -eq 'big.bin' -and (Last 47910).status -eq 'done' } 120
$t = Last 47900
Write-Host ("SPEED 1 GiB in {0:N2}s = {1:N0} MB/s (loopback; real limit is your network)" -f $t.elapsed, (1024 / $t.elapsed))
if ((Get-FileHash $big).Hash -ne (Get-FileHash "$bravoDl\big.bin").Hash) { throw 'big file differs' }
Write-Host 'OK   1 GiB file identical'

# ---- cancel mid-transfer: no partial files left ----
Api 47900 '/api/local/send' @{ peer = 'Bravo'; paths = @($big) } | Out-Null
Start-Sleep -Milliseconds 150
$id = (Last 47900).id
Api 47900 "/api/local/cancel/$id" @{} | Out-Null
WaitFor 'receiver sees cancel' { (Last 47910).status -eq 'canceled' }
Start-Sleep -Milliseconds 500
if (Get-ChildItem $bravoDl -Filter '*.beampart' -Recurse) { throw 'partial file left behind' }
Write-Host 'OK   cancel cleans up partial files'

# ---- restart: pairing remembered, devices reconnect ----
Api 47910 '/api/local/quit' @{} | Out-Null
Start-Sleep 1
WaitFor 'Alpha marks Bravo offline' { -not ((Api 47900 '/api/local/state').peers | Where-Object { $_.name -eq 'Bravo' }).online } 20
Start-Agent 'Bravo' 47910 47911
WaitFor 'Bravo back online & still paired after restart' { (Api 47900 '/api/local/state').peers | Where-Object { $_.name -eq 'Bravo' -and $_.paired -and $_.online } }

# ---- history: kept across the restart; the main window shows only the latest few ----
$h = @((Api 47910 '/api/local/history').items)
foreach ($want in @(@('big.bin','in','done'), @('big (1).bin','in','canceled'), @('drop.txt','out','done'), @('Project X','in','done'))) {
  if (-not ($h | Where-Object { $_.title -eq $want[0] -and $_.dir -eq $want[1] -and $_.status -eq $want[2] })) { throw "history is missing $($want -join ' ')" }
}
$st = Api 47910 '/api/local/state'
if (@($st.transfers).Count -ne 3) { throw "main window should show 3 recent transfers, shows $(@($st.transfers).Count)" }
if ($st.history_count -ne $h.Count) { throw "history_count $($st.history_count) <> $($h.Count)" }
if (@($st.transfers)[0].status -ne 'canceled') { throw 'newest transfer is not first' }
Write-Host "OK   history kept after restart ($($h.Count) transfers); main window shows the latest 3"
Api 47910 '/api/local/clear' @{} | Out-Null
if (@((Api 47910 '/api/local/state').transfers).Count -ne 0) { throw 'Clear left transfers in the main window' }
if (@((Api 47910 '/api/local/history').items).Count -ne $h.Count) { throw 'Clear removed history' }
Write-Host 'OK   Clear empties the main list, History keeps everything'

# ---- group change while a member is offline ----
# Bravo is switched off; Alpha pairs with a new computer Charlie (Alpha joins Charlie's group).
# When Bravo comes back with the old group key, it must be moved along automatically.
Api 47910 '/api/local/quit' @{} | Out-Null
Start-Sleep 1
Start-Agent 'Charlie' 47920 47921
WaitFor 'Charlie up and visible' { try { (Api 47900 '/api/local/state').peers | Where-Object { $_.name -eq 'Charlie' -and $_.online } } catch { $false } }
Api 47900 '/api/local/pair/start' @{ id = (PeerId 47900 'Charlie') } | Out-Null
WaitFor 'Charlie shows the request' { PairIn 47920 }
Api 47920 '/api/local/pair/respond' @{ rid = (PairIn 47920).rid; accept = $true } | Out-Null
WaitFor 'Alpha and Charlie paired' { (Api 47900 '/api/local/state').peers | Where-Object { $_.name -eq 'Charlie' -and $_.paired -and $_.online } }
Start-Agent 'Bravo' 47910 47911
WaitFor 'returning Bravo moved to the new group (paired with Alpha and Charlie)' {
  ((Api 47910 '/api/local/state').peers | Where-Object { $_.name -eq 'Alpha' -and $_.paired -and $_.online }) -and
  ((Api 47910 '/api/local/state').peers | Where-Object { $_.name -eq 'Charlie' -and $_.paired -and $_.online }) -and
  ((Api 47920 '/api/local/state').peers | Where-Object { $_.name -eq 'Bravo' -and $_.paired -and $_.online })
} 30
$k = @(47900, 47910, 47920 | ForEach-Object { (Api $_ '/api/local/state').me.code } | Select-Object -Unique)
if ($k.Count -ne 1) { throw 'computers ended up with different group codes' }
Api 47920 '/api/local/send' @{ peer = 'Bravo'; paths = @("$src\readme (copy).txt") } | Out-Null
WaitFor 'Charlie -> Bravo send works' { Test-Path "$bravoDl\readme (copy).txt" }

# ---- stays running: if the agent dies, the supervisor brings it back ----
WaitFor 'known addresses remembered in config' { ((Get-Content (Join-Path $work 'Alpha\config.json') -Raw | ConvertFrom-Json).peers | Where-Object { $_.name -eq 'Charlie' }).known } 30
$agentPid = (Get-NetTCPConnection -LocalPort 47900 -State Listen).OwningProcess | Select-Object -First 1
Stop-Process -Id $agentPid -Force
WaitFor 'Alpha restarted by its supervisor after a crash' { try { $n = (Get-NetTCPConnection -LocalPort 47900 -State Listen -ErrorAction Stop).OwningProcess | Select-Object -First 1; $n -and $n -ne $agentPid -and (Api 47900 '/api/local/ping') } catch { $false } } 20
WaitFor 'Alpha reconnected to Bravo and Charlie' {
  $p = (Api 47900 '/api/local/state').peers
  ($p | Where-Object { $_.name -eq 'Bravo' -and $_.paired -and $_.online }) -and ($p | Where-Object { $_.name -eq 'Charlie' -and $_.paired -and $_.online })
}

Api 47900 '/api/local/quit' @{} | Out-Null
Api 47910 '/api/local/quit' @{} | Out-Null
Api 47920 '/api/local/quit' @{} | Out-Null
WaitFor 'Quit stops Beam for good (no restart)' { -not (Get-Process beam -ErrorAction SilentlyContinue | Where-Object { $_.Path -eq $Exe }) } 15
Write-Host 'ALL TESTS PASSED'
