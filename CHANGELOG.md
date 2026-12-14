# Changelog

## 1.0.0 — 2026-12-14

First public release.

### Agent
- MCP server over Streamable HTTP with a one-time or lab token. It installs
  nothing and exits with its console or after an idle timeout.
- Diagnostics: `system_info`, `health_report` (disks, SMART/reliability
  counters, volumes, storage errors in the event log).
- Shell and files: `shell_exec`, `read_file`, `list_dir`, `write_file`, all
  logged to the audit log.
- UI automation: `snapshot` (UI Automation elements with IDs and an annotated
  screenshot), `element`, `wait_for`.
- Screen and input: `screenshot` (DPI-aware, multi-monitor), `mouse`,
  `keyboard`.
- Windows and apps: `window` (list, focus, minimize, maximize, restore, close,
  move, launch), `clipboard`, `notify`.
- Privileges: asks for UAC at startup and runs with reduced features if
  declined. `request_elevation` restarts elevated with the same token and port.
  Mapped network drives are resolved to UNC paths for the elevated instance.
- Temporary firewall rules (private/domain only), removed on exit.
- Keep-awake: no sleep, screen off or idle lock while running.
- Shared control (`-control shared`), IP allow-list (`-allow`), per-tool
  deny-list (`-deny`).
- Hardening: Origin check, no token in the URL, per-IP lockout after failed
  attempts, request size limits, server timeouts, input serialization across
  clients.
- Authenticated LAN discovery (HMAC proof over a nonce), rate-limited.

### Bridge
- Stdio MCP server for Claude Desktop, OpenCode and other clients.
- `lab_discover`, `lab_connect`, `lab_status`, `lab_use`, `lab_disconnect`, and
  `pc_*` forwarding for every agent tool.
- Sends the token only to discovery replies with a valid proof. Never follows
  redirects. Reconnects automatically and retries read-only calls.
- `installa-remotino-bridge.cmd` / `.ps1`: registers the bridge in Claude Desktop,
  including the newer `Claude-Data` config location.
