# Builds Beam for Windows and both kinds of Mac into .\dist
# Usage:  .\build.ps1            (uses 'go' from PATH)
#         .\build.ps1 -Go C:\path\to\go.exe
param([string]$Go = 'go')
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot
New-Item -ItemType Directory -Force dist | Out-Null
$env:CGO_ENABLED = '0'

$targets = @(
  @{ os = 'windows'; arch = 'amd64'; out = 'dist/beam.exe';        ld = '-s -w -H windowsgui' },
  @{ os = 'darwin';  arch = 'arm64'; out = 'dist/beam-mac-arm64';  ld = '-s -w' },
  @{ os = 'darwin';  arch = 'amd64'; out = 'dist/beam-mac-amd64';  ld = '-s -w' }
)
foreach ($t in $targets) {
  $env:GOOS = $t.os; $env:GOARCH = $t.arch
  & $Go build -trimpath -ldflags $t.ld -o $t.out .
  if ($LASTEXITCODE -ne 0) { throw "build failed for $($t.os)/$($t.arch)" }
  Write-Host "built $($t.out)"
}
Remove-Item Env:GOOS, Env:GOARCH
