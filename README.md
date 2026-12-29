# remotino-mcp

**Let Claude (or any MCP client) diagnose and fix a Windows PC on your bench, without installing anything on it.**

[🇮🇹 Leggi in italiano](README.it.md)

remotino-mcp has two small, dependency-free Go programs:

- **`remotino-agent.exe`** runs on the PC being serviced. It is a short-lived
  [MCP](https://modelcontextprotocol.io) server over HTTP on your LAN, protected
  by a one-time token. It doesn't install services or write to the registry,
  and it leaves no files behind except an audit log. It stops when you close its
  window.
- **`remotino-bridge.exe`** runs on the technician's workstation as a local
  (stdio) MCP server inside Claude Desktop, OpenCode or any MCP client. It finds
  agents on the LAN and forwards the AI's tool calls to them. You set it up
  once; after that you can connect to a new PC every time **without editing
  config files or restarting the client**.

```
Claude / OpenCode ⇄ remotino-bridge.exe (workstation) ──LAN: HTTP + token──▶ remotino-agent.exe (serviced PC)
                                 └──UDP 38712: authenticated discovery──▶
```

## What the AI can do on the PC

| Area | Tools |
|---|---|
| Diagnostics | `system_info`, `health_report` (disks, SMART/reliability counters, volumes, recent storage errors in the event log) |
| Shell & files | `shell_exec` (PowerShell, with timeout), `read_file`, `list_dir`, `write_file` |
| UI automation | `snapshot` (UI Automation tree with numbered elements and an optional annotated screenshot), `element` (click / type by ID), `wait_for` (window or text appears/disappears) |
| Screen & input | `screenshot` (DPI-aware, multi-monitor), `mouse`, `keyboard` (Unicode text and shortcuts) |
| Windows & apps | `window` (list, focus, minimize, maximize, close, move, launch `.msc`, `ms-settings:` …), `clipboard`, `notify` (toast for the user at the PC) |
| Privileges | `request_elevation`: asks the user for admin rights through UAC and restarts elevated **with the same token and port**, and the session resumes by itself |

On the bridge these tools appear as `pc_*`, plus `lab_discover`, `lab_connect`,
`lab_status`, `lab_use` and `lab_disconnect` to work with several PCs at once.

## Quick start

### 1. Workstation (once)

Download `remotino-bridge_<version>_windows.zip` from
[Releases](../../releases), extract it and run **`installa-remotino-bridge.cmd`** as
a normal user (not "Run as administrator"). It copies `remotino-bridge.exe` to
`%LOCALAPPDATA%\remotino-bridge` and registers it in Claude Desktop's config. Then
fully quit Claude Desktop, including the tray icon, and reopen it.

Manual configuration for Claude Desktop (`claude_desktop_config.json`):

```json
{
  "mcpServers": {
    "remotino-bridge": {
      "command": "C:\\Users\\<you>\\AppData\\Local\\remotino-bridge\\remotino-bridge.exe",
      "env": { "REMOTINO_BRIDGE_PORT": "38711" }
    }
  }
}
```

OpenCode (`~/.config/opencode/opencode.jsonc`):

```jsonc
"mcp": {
  "servers": {
    "remotino-bridge": {
      "type": "local",
      "command": ["C:\\Users\\<you>\\AppData\\Local\\remotino-bridge\\remotino-bridge.exe"],
      "environment": { "REMOTINO_BRIDGE_PORT": "38711" }
    }
  }
}
```

### 2. Each serviced PC

1. Copy the contents of `remotino-agent_<version>_windows.zip` to a USB stick
   or a UNC share.
2. Double-click **`avvia-remotino-agent.cmd`**. The agent asks for admin rights. If
   the user declines, it still starts with everything that doesn't need them,
   and the AI can ask again later with `request_elevation`.
3. The console shows a line to paste into the chat, for example
   `collegati a 192.168.1.50:38711 token 3f9c…`, which is Italian for
   "connect to … token …".
4. When you're done, close the console window. Temporary firewall rules are
   removed automatically.

## Agent options

```
remotino-agent.exe [-mode lan|remoto] [-port 38711] [-token T] [-idle 4h] [-elevate=true] [-fw=true]
             [-discovery=true] [-screen=true] [-awake=true]
             [-control shared|full] [-allow CIDR,...] [-deny tool,...] [-version]
```

| Option | Meaning |
|---|---|
| `-mode` | `lan` (default): LAN only, no download. `remoto` (or `remote`): at every start downloads the latest cloudflared into a private folder under %TEMP%, verifies it against the SHA-256 in Cloudflare's release notes and exposes a temporary public URL (Cloudflare quick tunnel, no account, no domain); removed on exit. The URL stays the same after `request_elevation`. Without `-mode` the agent asks at startup. |
| `-token` / `REMOTINO_TOKEN` | Fixed "lab token" (min. 16 chars) instead of a random one-time token. With `labtoken.txt` next to the launcher, you just say "connect to the PC". |
| `-elevate` | Ask for admin rights at startup. If refused, start anyway with reduced features. |
| `-fw` | When elevated, add temporary inbound firewall rules (private/domain profiles only) and remove them on exit. |
| `-awake` | Keep the PC awake, the screen on and the idle lock off while the agent runs. Nothing is changed permanently. |
| `-control shared` | If the user touches the mouse or keyboard, the AI pauses for 10 s. It can override (`force=true`) only with the operator's consent. `full` = never pause. |
| `-allow` | Only these IPs/networks may connect or see the PC in discovery. |
| `-deny` | Disable tools, for example `shell_exec,write_file` for GUI-only help, or `mouse,keyboard,element` for observe-only. |
| `-screen=false` | No screen, input, window or UI tools. |

## Security model

Please read [SECURITY.md](SECURITY.md). In short:

- Anyone holding the token can fully control the PC with the agent's
  privileges. The token is 128-bit random and per session by default.
- The traffic is **plain HTTP on the LAN**. Use it on networks you trust (your
  lab). For remote PCs use `-mode remoto` or a private overlay (e.g. Tailscale
  or WireGuard). Never port-forward the agent.
- In `-mode remoto` the traffic is HTTPS up to Cloudflare and then travels
  through the encrypted tunnel to the PC. Cloudflare terminates TLS, so it
  could see the traffic. The agent listens on 127.0.0.1 only, always uses a
  one-time token (`labtoken.txt` is ignored), and applies lockout and `-allow`
  to the caller's real IP. cloudflared is checked against the SHA-256
  published in its release notes, and hashed again right before it runs.
- Browser requests (any `Origin` header) are rejected, which blocks DNS
  rebinding and CSRF. After 10 failed token attempts an IP is locked out for
  one minute, and failed attempts are shown in the console.
- Discovery never sends the token. Agents prove they know it with an HMAC over
  a fresh nonce bound to host, port and IPs. The bridge only sends the token to
  agents that pass this check, so a LAN impostor can't harvest it.
- Every shell command, file write and input action is written to
  `%TEMP%\remotino-agent-audit.log` on the serviced PC. For typed text, only the
  length is logged. Password fields are never read by `snapshot`.

## Antivirus false positives

An unsigned binary that captures the screen, injects input and runs remote
commands looks like a RAT to heuristics. Since 2.0.3 the agent avoids the
patterns that behaviour engines (e.g. Kaspersky `PDM:Trojan.Win32.Generic`)
associate with malware: PowerShell is started with a plain, readable command
line and receives its script on standard input (no `-EncodedCommand`, no
`-ExecutionPolicy Bypass`), and the executables carry version information and
a manifest. Remote mode still downloads and runs cloudflared at every start:
if an engine flags that step, use LAN mode on that PC or allow the agent's
folder. If an antivirus
still flags it, restore it and report a false positive to the vendor, or sign
the binaries with a code-signing certificate.

## Building

Requires Go ≥ 1.27 (the toolchain is fetched automatically when needed).

```bash
./build.sh 2.0.0        # Linux / macOS / WSL
.\build.ps1 -Version 2.0.0   # Windows
```

Packages and `SHA256SUMS.txt` are written to `dist/`. Pushing a `v*` tag builds
and publishes a GitHub release.

## Repository layout

```
cmd/remotino-agent/     agent (Windows; stubs allow tests on other OSes)
cmd/remotino-bridge/    stdio MCP bridge for the workstation
cmd/probe/        tiny MCP test client
scripts/          launcher and installer scripts
```

## License

[MIT](LICENSE) © 2026 St3f4n1n0
