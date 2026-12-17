# End-to-end test of automatic updates on Windows.
# Builds an "old" Beam (1.2.9) and a "new" one (1.3.0) signed with a throwaway test key,
# serves the new one from a local test server, and checks that the old one refuses bad
# updates and replaces itself with the good one.
# Usage: .\test\update-e2e.ps1 [-Go C:\path\go.exe] [-Work C:\short\dir]
param([string]$Go = 'go', [string]$Work = '')
$ErrorActionPreference = 'Stop'
$repo = Split-Path -Parent (Split-Path -Parent $MyInvocation.MyCommand.Path)
Set-Location $repo
$W = if ($Work) { $Work } else { Join-Path $repo 'test\work\update' }
$app = Join-Path $W 'app'; $srv = Join-Path $W 'srv'; $home_ = Join-Path $W 'home'
$exe = Join-Path $app 'beam.exe'
$port = 47930

function Stop-TestProcs {
  Get-CimInstance Win32_Process -Filter "Name='beam.exe' or Name='relsrv.exe' or Name='beam.exe.old'" |
    Where-Object { $_.ExecutablePath -and $_.ExecutablePath.StartsWith($W, [StringComparison]::OrdinalIgnoreCase) } |
    ForEach-Object { Stop-Process -Id $_.ProcessId -Force -ErrorAction SilentlyContinue }
}
function Api($path, $body) {
  $h = @{ 'X-Beam-Local' = '1' }
  if ($null -eq $body) { return Invoke-RestMethod -Uri "http://127.0.0.1:$port$path" -Headers $h -TimeoutSec 5 }
  return Invoke-RestMethod -Uri "http://127.0.0.1:$port$path" -Headers $h -Method Post -ContentType 'application/json' -Body ($body | ConvertTo-Json) -TimeoutSec 5
}
function WaitFor($what, [scriptblock]$cond, $secs = 30) {
  $sw = [Diagnostics.Stopwatch]::StartNew()
  while ($sw.Elapsed.TotalSeconds -lt $secs) { if (& $cond) { Write-Host ("OK   {0} ({1:N1}s)" -f $what, $sw.Elapsed.TotalSeconds); return }; Start-Sleep -Milliseconds 250 }
  throw "TIMEOUT: $what"
}
function Up { try { (Api '/api/local/state').update } catch { $null } }
function Ver { try { (Api '/api/local/ping').version } catch { '' } }
function Hash($p) { (Get-FileHash $p -Algorithm SHA256).Hash }
function Procs { @(Get-CimInstance Win32_Process -Filter "Name='beam.exe'" | Where-Object { $_.ExecutablePath -eq $exe }) }

Stop-TestProcs
Remove-Item -Recurse -Force $W -ErrorAction SilentlyContinue
New-Item -ItemType Directory -Force $app, $srv, $home_ | Out-Null

# ---- build: two versions with a test key, the signing tool, the test server ----
$key = Join-Path $W 'test.key'; $otherKey = Join-Path $W 'other.key'
& $Go build -o (Join-Path $W 'relsrv.exe') ./tools/release; if ($LASTEXITCODE) { throw 'build release tool' }
$rel = Join-Path $W 'relsrv.exe'
$pub = & $rel keygen $key
& $rel keygen $otherKey | Out-Null
$env:CGO_ENABLED = '0'
& $Go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=1.2.9 -X main.updatePubKey=$pub" -o $exe .; if ($LASTEXITCODE) { throw 'build old' }
& $Go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=1.3.0 -X main.updatePubKey=$pub" -o (Join-Path $srv 'beam.exe') .; if ($LASTEXITCODE) { throw 'build new' }
$newHash = Hash (Join-Path $srv 'beam.exe'); $oldHash = Hash $exe
Write-Host 'OK   built 1.2.9 (installed) and 1.3.0 (on the update server)'

function Sign-With($k) { & $rel sign -key $k -version 1.3.0 -dir $srv | Out-Null; if ($LASTEXITCODE) { throw 'sign' } }
Start-Process -FilePath $rel -ArgumentList 'serve', '-dir', "`"$srv`"", '-addr', '127.0.0.1:47990' -WindowStyle Hidden

# ---- start the old version, supervised, as autostart would ----
@{ name = 'Updater Test'; download_dir = (Join-Path $home_ 'Downloads') } | ConvertTo-Json | Set-Content -Encoding ascii (Join-Path $home_ 'config.json')
$psi = New-Object System.Diagnostics.ProcessStartInfo $exe, 'run'
$psi.UseShellExecute = $false
foreach ($kv in @{ BEAM_HOME = $home_; BEAM_PORT = "$port"; BEAM_DISC_PORT = '47931'; BEAM_BIND = '127.0.0.1'; BEAM_BEACON_TO = '47931';
                   BEAM_NO_SWEEP = '1'; BEAM_NO_INTEGRATION = '1'; BEAM_NO_TAILSCALE = '1'; BEAM_NO_CLIPBOARD = '1';
                   BEAM_UPDATE_URL = 'http://127.0.0.1:47990/' }.GetEnumerator()) { $psi.EnvironmentVariables[$kv.Key] = $kv.Value }
[System.Diagnostics.Process]::Start($psi) | Out-Null
WaitFor 'old version 1.2.9 running' { (Ver) -eq '1.2.9' }

# ---- 1. signed with the wrong key: refused ----
Sign-With $otherKey
Api '/api/local/update/check' @{ force = $true } | Out-Null
WaitFor 'update signed with another key refused' { $u = Up; $u.status -eq 'error' -and $u.error -match 'signature' }
if ((Ver) -ne '1.2.9' -or (Hash $exe) -ne $oldHash) { throw 'a wrongly signed update was installed' }

# ---- 2. correct signature but the file was changed afterwards: refused ----
Sign-With $key
Add-Content -Path (Join-Path $srv 'beam.exe') -Value 'x' -Encoding ascii
Api '/api/local/update/check' @{ force = $true } | Out-Null
WaitFor 'tampered download refused' { $u = Up; $u.status -eq 'error' -and $u.error -match 'size|checksum' }
if ((Ver) -ne '1.2.9' -or (Hash $exe) -ne $oldHash) { throw 'a tampered update was installed' }
if (Test-Path (Join-Path $app 'beam-update.exe')) { throw 'tampered download left behind' }

# ---- 3. good update, automatic updates off: offered, not installed ----
& $Go build -trimpath -ldflags "-s -w -H windowsgui -X main.version=1.3.0 -X main.updatePubKey=$pub" -o (Join-Path $srv 'beam.exe') .
$newHash = Hash (Join-Path $srv 'beam.exe')
Sign-With $key
Api '/api/local/settings' @{ auto_update = $false } | Out-Null
Api '/api/local/update/check' @{ force = $true } | Out-Null
WaitFor 'update offered when automatic updates are off' { $u = Up; $u.status -eq 'available' -and $u.latest -eq '1.3.0' -and -not $u.auto }
Start-Sleep 2
if ((Ver) -ne '1.2.9') { throw 'installed although automatic updates are off' }

# ---- 4. automatic updates on: installs and restarts by itself ----
$before = Procs | ForEach-Object ProcessId
Api '/api/local/settings' @{ auto_update = $true } | Out-Null
WaitFor 'updated to 1.3.0 and running again' { (Ver) -eq '1.3.0' } 60
if ((Hash $exe) -ne $newHash) { throw 'beam.exe is not the new version' }
$u = Up
if ($u.updated_from -ne '1.2.9') { throw "updated_from is '$($u.updated_from)'" }
Write-Host 'OK   the window is told "updated from 1.2.9"'
WaitFor 'old processes gone, new supervisor + agent running from beam.exe' {
  $p = Procs; ($p.Count -eq 2) -and -not ($p | Where-Object { $before -contains $_.ProcessId })
}
WaitFor 'beam.exe.old cleaned up' { -not (Test-Path "$exe.old") } 40
$cfg = Get-Content -Raw (Join-Path $home_ 'config.json') | ConvertFrom-Json
if ($cfg.name -ne 'Updater Test') { throw 'settings lost in the update' }
Write-Host 'OK   settings kept'

# ---- 5. the same version again: nothing to do ----
Api '/api/local/update/check' @{ force = $true } | Out-Null
WaitFor 'reports up to date afterwards' { $u = Up; $u.status -eq 'current' }

# ---- 6. still supervised after the update ----
$child = Get-CimInstance Win32_Process -Filter "Name='beam.exe'" | Where-Object { $_.ExecutablePath -eq $exe -and (Get-CimInstance Win32_Process -Filter "ProcessId=$($_.ParentProcessId)").ExecutablePath -eq $exe }
Stop-Process -Id $child.ProcessId -Force
WaitFor 'agent restarted after a crash (supervisor survived the update)' { (Ver) -eq '1.3.0' -and -not (Get-Process -Id $child.ProcessId -ErrorAction SilentlyContinue) }

# ---- done ----
Api '/api/local/quit' @{} | Out-Null
WaitFor 'Quit stops everything' { (Procs).Count -eq 0 } 20
Stop-TestProcs
Write-Host 'ALL UPDATE TESTS PASSED'
