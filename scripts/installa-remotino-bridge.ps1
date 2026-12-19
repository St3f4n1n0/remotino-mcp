<#
  Installs remotino-bridge on the lab workstation and registers it in
  Claude Desktop as a local MCP server.

  Usage (normal PowerShell, no admin needed):
    powershell -ExecutionPolicy Bypass -File .\installa-remotino-bridge.ps1
    powershell -ExecutionPolicy Bypass -File .\installa-remotino-bridge.ps1 -Token "LAB-TOKEN"

  What it does:
    1. copies remotino-bridge.exe to %LOCALAPPDATA%\remotino-bridge (not dependent on a network drive)
    2. adds/updates the "remotino-bridge" entry in claude_desktop_config.json,
       keeping the other MCP servers (backup of the file next to the original)
    3. opens the workstation firewall for the UDP discovery replies (optional, needs admin)
#>
param(
  [string]$Token = "",
  [int]$Port = 38711
)
$ErrorActionPreference = 'Stop'

$src = Join-Path $PSScriptRoot 'remotino-bridge.exe'
if (-not (Test-Path $src)) { throw "remotino-bridge.exe not found next to the script ($PSScriptRoot)" }

$dstDir = Join-Path $env:LOCALAPPDATA 'remotino-bridge'
New-Item -ItemType Directory -Force -Path $dstDir | Out-Null
$dst = Join-Path $dstDir 'remotino-bridge.exe'
try {
  Copy-Item -Force $src $dst
} catch {
  throw "Cannot overwrite $dst (probably Claude Desktop is using it): close Claude Desktop and retry."
}
Unblock-File -Path $dst -ErrorAction SilentlyContinue
Write-Host "remotino-bridge copied to $dst"

# Possible config file locations (classic installer and Microsoft Store version).
$candidates = @(Join-Path $env:APPDATA 'Claude\claude_desktop_config.json')
Get-ChildItem (Join-Path $env:LOCALAPPDATA 'Packages') -Directory -Filter 'Claude_*' -ErrorAction SilentlyContinue | ForEach-Object {
  $candidates += Join-Path $_.FullName 'LocalCache\Roaming\Claude\claude_desktop_config.json'
}
# Recent versions: %LOCALAPPDATA%\Claude-Data\claude_<id>\claude_desktop_config.json
Get-ChildItem (Join-Path $env:LOCALAPPDATA 'Claude-Data') -Directory -Filter 'claude_*' -ErrorAction SilentlyContinue | ForEach-Object {
  $candidates += Join-Path $_.FullName 'claude_desktop_config.json'
}
# Prefers existing config files; otherwise existing folders.
$targets = @($candidates | Where-Object { Test-Path $_ })
if ($targets.Count -eq 0) { $targets = @($candidates | Where-Object { Test-Path (Split-Path $_ -Parent) }) }
if ($targets.Count -eq 0) { $targets = @($candidates[0]) }

foreach ($cfgPath in $targets) {
  New-Item -ItemType Directory -Force -Path (Split-Path $cfgPath -Parent) | Out-Null

  $cfg = [pscustomobject]@{}
  if (Test-Path $cfgPath) {
    $raw = Get-Content -Raw -Path $cfgPath -Encoding UTF8
    if ($raw.Trim()) {
      Copy-Item -Force $cfgPath "$cfgPath.bak-$(Get-Date -Format yyyyMMdd-HHmmss)"
      $cfg = $raw | ConvertFrom-Json
    }
  }
  if (-not ($cfg.PSObject.Properties.Name -contains 'mcpServers')) {
    $cfg | Add-Member -NotePropertyName mcpServers -NotePropertyValue ([pscustomobject]@{})
  }

  $envVars = [ordered]@{ REMOTINO_BRIDGE_PORT = "$Port" }
  if ($Token) { $envVars.REMOTINO_BRIDGE_TOKEN = $Token }
  $entry = [pscustomobject]@{
    command = $dst
    args    = @()
    env     = [pscustomobject]$envVars
  }
  # Removes the dev-version entry (before the 1.0 release).
  $legacy = 'lab' + 'bridge'
  if ($legacy -ne 'remotino-bridge' -and ($cfg.mcpServers.PSObject.Properties.Name -contains $legacy)) {
    $cfg.mcpServers.PSObject.Properties.Remove($legacy)
    Write-Host "Removed old '$legacy' entry."
  }
  $key = 'remotino-bridge'
  if ($cfg.mcpServers.PSObject.Properties.Name -contains $key) {
    $cfg.mcpServers.$key = $entry
  } else {
    $cfg.mcpServers | Add-Member -NotePropertyName $key -NotePropertyValue $entry
  }

  $json = $cfg | ConvertTo-Json -Depth 20
  [System.IO.File]::WriteAllText($cfgPath, $json, (New-Object System.Text.UTF8Encoding($false)))
  Write-Host "Config updated: $cfgPath"
}

# Firewall: UDP discovery replies usually pass already (reply to broadcast),
# but on some networks an explicit rule is needed. Only if the script runs as admin.
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if ($isAdmin) {
  netsh advfirewall firewall delete rule name="remotino-bridge" | Out-Null
  netsh advfirewall firewall add rule name="remotino-bridge" dir=in action=allow program="$dst" profile=private,domain | Out-Null
  Write-Host "Firewall rule 'remotino-bridge' created (private/domain networks)."
}

Write-Host ""
Write-Host "Done. Fully quit Claude Desktop (also from the notification area) and reopen it."
Write-Host "Quick test of the LAN discovery:  & '$dst' -discover"
