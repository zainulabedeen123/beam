# Builds Beam into .\dist:
#   beam.exe, beam-mac-arm64, beam-mac-amd64   (always)
#   BeamSetup-<version>.exe                     (when Inno Setup 6 is installed)
# The Mac app (Beam-mac.zip) is built on a Mac by .github/workflows/mac.yml; put it in
# dist\ before running this and the installer includes it (so this PC can set up Macs).
# Usage:  .\build.ps1  [-Go C:\path\to\go.exe]  [-Iscc C:\path\to\ISCC.exe]
param([string]$Go = 'go', [string]$Iscc = '')
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot
New-Item -ItemType Directory -Force dist | Out-Null

$version = [regex]::Match((Get-Content -Raw main.go), 'var version = "([^"]+)"').Groups[1].Value
Write-Host "Beam $version"

$env:CGO_ENABLED = '0'
$targets = @(
  @{ os = 'windows'; arch = 'amd64'; out = 'dist/beam.exe';       ld = '-s -w -H windowsgui' },
  @{ os = 'darwin';  arch = 'arm64'; out = 'dist/beam-mac-arm64'; ld = '-s -w' },
  @{ os = 'darwin';  arch = 'amd64'; out = 'dist/beam-mac-amd64'; ld = '-s -w' }
)
foreach ($t in $targets) {
  $env:GOOS = $t.os; $env:GOARCH = $t.arch
  & $Go build -trimpath -ldflags $t.ld -o $t.out .
  if ($LASTEXITCODE -ne 0) { throw "build failed for $($t.os)/$($t.arch)" }
  Write-Host "built $($t.out)"
}
Remove-Item Env:GOOS, Env:GOARCH

if (-not (Test-Path installer/beam.ico)) {
  & $Go run ./tools/mkicon installer/beam.ico
  if ($LASTEXITCODE -ne 0) { throw 'icon generation failed' }
}

if (-not $Iscc) {
  $Iscc = @("$env:LOCALAPPDATA\Programs\Inno Setup 6\ISCC.exe",
            "${env:ProgramFiles(x86)}\Inno Setup 6\ISCC.exe",
            "$env:ProgramFiles\Inno Setup 6\ISCC.exe") | Where-Object { Test-Path $_ } | Select-Object -First 1
}
if ($Iscc) {
  & $Iscc /Q "/DAppVersion=$version" installer/beam.iss
  if ($LASTEXITCODE -ne 0) { throw 'installer build failed' }
  Write-Host "built dist/BeamSetup-$version.exe"
} else {
  Write-Host 'Inno Setup 6 not found: skipped the installer (winget install JRSoftware.InnoSetup)'
}

# Sign the release for automatic updates (beam-update.json + .sig) with the release key.
$key = if ($env:BEAM_SIGNING_KEY) { $env:BEAM_SIGNING_KEY } else { "$env:USERPROFILE\.beam-release\signing.key" }
if (Test-Path $key) {
  & $Go run ./tools/release sign -key $key -version $version -dir dist
  if ($LASTEXITCODE -ne 0) { throw 'signing failed' }
} else {
  Write-Host "No signing key at ${key}: skipped beam-update.json (installed copies won't update to this build)"
}