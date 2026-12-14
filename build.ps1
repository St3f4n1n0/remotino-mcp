# Build dei pacchetti di rilascio da Windows.
# Uso: .\build.ps1 -Version 1.0.0
param([string]$Version = "dev")
$ErrorActionPreference = 'Stop'
$dist = Join-Path $PSScriptRoot 'dist'
if (Test-Path $dist) { Remove-Item -Recurse -Force $dist }
New-Item -ItemType Directory -Force -Path "$dist\agent", "$dist\bridge" | Out-Null
$ld = "-s -w -X main.version=$Version"
$env:CGO_ENABLED = '0'; $env:GOOS = 'windows'

$env:GOARCH = 'amd64'
go build -trimpath -ldflags $ld -o "$dist\agent\remotino-agent.exe" ./cmd/remotino-agent
go build -trimpath -ldflags $ld -o "$dist\bridge\remotino-bridge.exe" ./cmd/remotino-bridge
go build -trimpath -ldflags $ld -o "$dist\bridge\probe.exe" ./cmd/probe
$env:GOARCH = 'arm64'
go build -trimpath -ldflags $ld -o "$dist\agent\remotino-agent-arm64.exe" ./cmd/remotino-agent
Remove-Item Env:GOARCH, Env:GOOS

Copy-Item scripts\avvia-remotino-agent.cmd, LICENSE "$dist\agent\"
Copy-Item scripts\installa-remotino-bridge.cmd, scripts\installa-remotino-bridge.ps1, LICENSE "$dist\bridge\"
Compress-Archive -Path "$dist\agent\*"  -DestinationPath "$dist\remotino-agent_${Version}_windows.zip"
Compress-Archive -Path "$dist\bridge\*" -DestinationPath "$dist\remotino-bridge_${Version}_windows.zip"
Get-FileHash "$dist\*.zip", "$dist\agent\*.exe", "$dist\bridge\*.exe" -Algorithm SHA256 |
  ForEach-Object { "{0}  {1}" -f $_.Hash.ToLower(), (Resolve-Path -Relative $_.Path) } |
  Set-Content "$dist\SHA256SUMS.txt"
Get-ChildItem $dist
