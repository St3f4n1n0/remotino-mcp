<#
  Installa remotino-bridge sulla workstation del laboratorio e lo registra in
  Claude Desktop come server MCP locale.

  Uso (PowerShell normale, non serve amministratore):
    powershell -ExecutionPolicy Bypass -File .\installa-remotino-bridge.ps1
    powershell -ExecutionPolicy Bypass -File .\installa-remotino-bridge.ps1 -Token "TOKEN-DI-LABORATORIO"

  Cosa fa:
    1. copia remotino-bridge.exe in %LOCALAPPDATA%\remotino-bridge (non dipende da unita' di rete)
    2. aggiunge/aggiorna la voce "remotino-bridge" in claude_desktop_config.json,
       conservando gli altri server MCP (backup del file accanto all'originale)
    3. apre il firewall della workstation per le risposte UDP della ricerca (facoltativo, serve admin)
#>
param(
  [string]$Token = "",
  [int]$Port = 38711
)
$ErrorActionPreference = 'Stop'

$src = Join-Path $PSScriptRoot 'remotino-bridge.exe'
if (-not (Test-Path $src)) { throw "remotino-bridge.exe non trovato accanto allo script ($PSScriptRoot)" }

$dstDir = Join-Path $env:LOCALAPPDATA 'remotino-bridge'
New-Item -ItemType Directory -Force -Path $dstDir | Out-Null
$dst = Join-Path $dstDir 'remotino-bridge.exe'
try {
  Copy-Item -Force $src $dst
} catch {
  throw "Impossibile sovrascrivere $dst (probabilmente Claude Desktop lo sta usando): chiudi Claude Desktop e riprova."
}
Unblock-File -Path $dst -ErrorAction SilentlyContinue
Write-Host "remotino-bridge copiato in $dst"

# Percorsi possibili del file di config (installer classico e versione Microsoft Store).
$candidates = @(Join-Path $env:APPDATA 'Claude\claude_desktop_config.json')
Get-ChildItem (Join-Path $env:LOCALAPPDATA 'Packages') -Directory -Filter 'Claude_*' -ErrorAction SilentlyContinue | ForEach-Object {
  $candidates += Join-Path $_.FullName 'LocalCache\Roaming\Claude\claude_desktop_config.json'
}
# Versioni recenti: %LOCALAPPDATA%\Claude-Data\claude_<id>\claude_desktop_config.json
Get-ChildItem (Join-Path $env:LOCALAPPDATA 'Claude-Data') -Directory -Filter 'claude_*' -ErrorAction SilentlyContinue | ForEach-Object {
  $candidates += Join-Path $_.FullName 'claude_desktop_config.json'
}
# Preferisce i file di config gia' esistenti; altrimenti le cartelle esistenti.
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
  # Rimuove la voce della versione di sviluppo (prima del rilascio 1.0).
  $legacy = 'lab' + 'bridge'
  if ($legacy -ne 'remotino-bridge' -and ($cfg.mcpServers.PSObject.Properties.Name -contains $legacy)) {
    $cfg.mcpServers.PSObject.Properties.Remove($legacy)
    Write-Host "Rimossa la vecchia voce '$legacy'."
  }
  if ($cfg.mcpServers.PSObject.Properties.Name -contains 'remotino-bridge') {
    $cfg.mcpServers.remotino-bridge = $entry
  } else {
    $cfg.mcpServers | Add-Member -NotePropertyName remotino-bridge -NotePropertyValue $entry
  }

  $json = $cfg | ConvertTo-Json -Depth 20
  [System.IO.File]::WriteAllText($cfgPath, $json, (New-Object System.Text.UTF8Encoding($false)))
  Write-Host "Config aggiornata: $cfgPath"
}

# Firewall: le risposte alla ricerca UDP di norma passano gia' (risposta a broadcast),
# ma su alcune reti serve una regola esplicita. Solo se lo script gira come admin.
$isAdmin = ([Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()).IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)
if ($isAdmin) {
  netsh advfirewall firewall delete rule name="remotino-bridge" | Out-Null
  netsh advfirewall firewall add rule name="remotino-bridge" dir=in action=allow program="$dst" profile=private,domain | Out-Null
  Write-Host "Regola firewall 'remotino-bridge' creata (reti private/dominio)."
}

Write-Host ""
Write-Host "Fatto. Chiudi completamente Claude Desktop (anche dall'area di notifica) e riaprilo."
Write-Host "Test rapido della ricerca in LAN:  & '$dst' -discover"
