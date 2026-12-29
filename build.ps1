# Build the Windows release packages from Windows.
# Usage: .\build.ps1 -Version 2.0.3
param([string]$Version = "dev")
$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot


$dist = Join-Path $PSScriptRoot 'dist'
if (Test-Path $dist) { Remove-Item -Recurse -Force $dist }
New-Item -ItemType Directory -Force -Path "$dist\agent", "$dist\bridge" | Out-Null

$num = if ($Version -match '^\d+(\.\d+){0,3}') { $Matches[0] } else { '0.0.0' }
foreach ($c in 'remotino-agent', 'remotino-bridge') {
  Push-Location "cmd\$c"
  go run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64,arm64 --product-version $num --file-version $num
  Pop-Location
}
try {
  $ld = "-s -w -X main.version=$Version"
  $env:CGO_ENABLED = '0'; $env:GOOS = 'windows'
  $env:GOARCH = 'amd64'
  go build -trimpath -ldflags $ld -o "$dist\agent\remotino-agent.exe" ./cmd/remotino-agent
  go build -trimpath -ldflags $ld -o "$dist\bridge\remotino-bridge.exe" ./cmd/remotino-bridge
  go build -trimpath -ldflags $ld -o "$dist\bridge\probe.exe" ./cmd/probe
  $env:GOARCH = 'arm64'
  go build -trimpath -ldflags $ld -o "$dist\agent\remotino-agent-arm64.exe" ./cmd/remotino-agent
} finally {
  Remove-Item Env:GOARCH, Env:GOOS -ErrorAction SilentlyContinue
  Remove-Item cmd\*\rsrc_windows_*.syso -ErrorAction SilentlyContinue
}


Copy-Item scripts\avvia-remotino-agent.cmd, LICENSE "$dist\agent\"
Copy-Item scripts\installa-remotino-bridge.cmd, scripts\installa-remotino-bridge.ps1, LICENSE "$dist\bridge\"
Compress-Archive -Path "$dist\agent\*"  -DestinationPath "$dist\remotino-agent_${Version}_windows.zip"
Compress-Archive -Path "$dist\bridge\*" -DestinationPath "$dist\remotino-bridge_${Version}_windows.zip"
Get-FileHash "$dist\*.zip", "$dist\agent\*.exe", "$dist\bridge\*.exe" -Algorithm SHA256 |
  ForEach-Object { "{0}  {1}" -f $_.Hash.ToLower(), (Resolve-Path -Relative $_.Path) } |
  Set-Content "$dist\SHA256SUMS.txt"
Get-ChildItem $dist
