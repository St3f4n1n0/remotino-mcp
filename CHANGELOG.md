# Changelog

## 2.0.3 — 2026-12-29

### Antivirus (Kaspersky `PDM:Trojan.Win32.Generic`)
The behaviour engine flagged the agent at run time. The agent no longer does
the things malware typically does:
- **PowerShell** is started with a fixed, readable command line and receives
  its script on standard input (UTF-8). No more `-EncodedCommand` and no more
  `-ExecutionPolicy Bypass` in a hidden window. Parameters travel as JSON in a
  literal here-string instead of base64. If a module is blocked by a Restricted
  policy, the call is retried once with `-ExecutionPolicy RemoteSigned`.
- **No download-and-execute at run time.** cloudflared (pinned to 2026.12.2,
  x64, Apache-2.0 license included) ships in the agent zip next to
  `remotino-agent.exe`. Before it runs, it is checked against the SHA-256
  embedded at build time, through a handle that denies writes until the process
  starts. The agent zip grows to about 27 MB.
- **Version information and manifest** in both executables: product, company,
  description, copyright, `asInvoker`, per-monitor DPI.

### Tests
- Every embedded PowerShell script is parsed in CI. The stdin launcher is
  tested with multi-line scripts, Unicode, quotes and errors.
- New test for the bundled cloudflared check (missing or tampered file).

## 2.0.2 — 2026-12-21

### Security
- Built with **Go 1.27.5**, which fixes six standard-library vulnerabilities
  found by `govulncheck` in the 2.0.1 binaries (net/http, net/http/httputil,
  mime/multipart, encoding/json). Indirect dependencies updated.
- Elevated agent: the cloudflared folder is restricted to SYSTEM and
  Administrators before the download, so a non-elevated process can't swap
  the binary that the elevated agent runs.
- Tunnel hand-over on elevation: the folder must be a `remotino-cf-*` folder
  directly under `%TEMP%`, and the PID must belong to its `cloudflared.exe`.
  On exit the process is killed only after the same check (PID reuse).
- The failed-attempt table is pruned when it grows, which bounds memory with
  many sources behind the tunnel.

### Repository
- GitHub Actions pinned to commit SHAs and updated (checkout v7, setup-go v7,
  action-gh-release v3), with least-privilege permissions and
  `persist-credentials: false`.
- New CodeQL workflow (Go and Actions, `security-extended`), `govulncheck`
  in CI and in the release, `go test -race`.
- Releases carry signed build provenance (`gh attestation verify`).
- Dependabot for Go modules and GitHub Actions.

## 2.0.1 — 2026-12-21

### Fixed
- **Remote mode: every request was rejected with 403 Forbidden** after the
  console showed "connected". Behind the tunnel requests reach 127.0.0.1 with
  the public Host (`xxx.trycloudflare.com`), which the MCP SDK's localhost
  DNS-rebinding check refused. In remote mode that check is replaced by an
  equivalent one that accepts only loopback hosts and the tunnel's own host.
- Release workflow: also runs for tags without the `v` prefix (`2.0.1`), so
  the zips and checksums are attached to the release.

## 2.0.0 — 2026-12-19

### Remote mode
- New `-mode remoto` (or interactive choice at startup): the agent downloads
  the latest cloudflared into %TEMP% at startup, exposes itself through a
  temporary Cloudflare quick tunnel and removes cloudflared on exit. No
  account, no domain, no permanent file; the public URL changes on every
  start. In remote mode the agent binds to 127.0.0.1 only.
- `-mode lan` keeps the previous behaviour (LAN, no download).
- `lab_connect` in the bridge accepts a full `https://...trycloudflare.com`
  URL for remote connections.
- cloudflared is verified against the SHA-256 published in its release notes
  and runs from a fresh private folder (no global `taskkill`). ARM64 PCs use
  the x64 build, since there is no native Windows ARM64 build.
- `request_elevation` hands the running tunnel over to the elevated instance:
  the public URL stays the same and the session resumes.
- Remote mode always uses a one-time token (`labtoken.txt` is ignored; an
  explicit `-token` needs ≥ 32 chars). Lockout and `-allow` apply to the
  caller's real IP (`Cf-Connecting-Ip`, trusted only from loopback).
- Responses are plain JSON in remote mode, since quick tunnels don't support
  Server-Sent Events.
- `-mode remote` is accepted as an alias of `remoto`.

### Internationalisation
- Console texts are bilingual (Italian/English) with automatic locale
  detection (user locale via `GetUserDefaultLocaleName`); `REMOTINO_LANG=it|en`
  forces the language.
- All code comments and AI-facing tool descriptions in English.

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
