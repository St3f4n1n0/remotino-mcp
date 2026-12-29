# Security

remotino-mcp gives an AI agent **full remote control of a Windows PC**: shell,
files, screen, keyboard and mouse. Treat the token like an admin password.

## Threat model

| Asset / risk | Mitigation |
|---|---|
| Token guessed or brute-forced | 128-bit random per-session token by default. Lab tokens must be ≥ 16 chars. Constant-time comparison. 10 failures per minute lock out the source IP. Failed attempts are shown in the agent console. |
| Token sniffed on the network | **LAN mode: not mitigated, traffic is plain HTTP.** Use only on trusted LANs or inside an encrypted overlay (Tailscale/WireGuard). Remote mode: HTTPS to Cloudflare, then the encrypted tunnel; Cloudflare terminates TLS. |
| Agent exposed on the internet (remote mode) | Listens on 127.0.0.1 only behind the quick tunnel. Always a one-time 128-bit token (a lab token from the environment is ignored, an explicit `-token` needs ≥ 32 chars). Lockout and `-allow` use the real caller IP from `Cf-Connecting-Ip`, trusted only on loopback connections. The URL changes on every start and dies with the agent. |
| Tampered cloudflared download | The latest release is fetched from GitHub at every start into a fresh private folder under `%TEMP%` and checked against the SHA-256 in the release notes. When the agent is elevated, the folder is restricted to SYSTEM and Administrators. Right before it runs, the file is hashed again through a handle that denies write and delete sharing, kept open until the process has started. It is removed on exit. |
| Elevated restart abused to kill processes or delete folders | The tunnel handed over to the elevated instance is accepted only if its folder is a `remotino-cf-*` folder directly under `%TEMP%` and the PID really belongs to that folder's `cloudflared.exe`. |
| Rogue host on the LAN harvesting the token through discovery | The discovery query carries a random nonce. Replies carry `HMAC-SHA256(token, nonce, host, port, ips)`, and the bridge sends the token only to replies that verify **and** come from a signed IP. The token itself is never broadcast. |
| Malicious web page attacking the agent (DNS rebinding, CSRF) | Any request with an `Origin` header is rejected, and the token is never accepted in the URL. |
| Token leaking to another host through HTTP redirects | The bridge never follows redirects. |
| Unwanted access from other subnets | `-allow` CIDR list, applied to both HTTP and discovery. |
| Abuse of discovery as a UDP amplifier | Replies are rate-limited per source and globally. |
| AI acting while the user is working | `-control shared` (the default) pauses input tools for 10 s after real user input. |
| Too much power for the job | `-deny` disables individual tools, and `-screen=false` disables all GUI tools. |
| Persistence | None: no service, no registry, no autostart. The process exits when its window closes or after `-idle` (default 4h). Firewall rules are removed on exit. |
| Accountability | Audit log at `%TEMP%\remotino-agent-audit.log`. For typed text only the length is logged, and password fields are never read. |
| Prompt injection through data coming from the PC (window titles, files, discovery host names) | Discovery fields are sanitized and length-limited. The AI client should still treat everything read from the PC as untrusted data. |

Elevation (`request_elevation`) only shows the standard UAC prompt: the user at
the PC must approve it. The elevated instance receives the session token on
its command line, which non-elevated processes can't read.

## Verifying a release

Every release is built by GitHub Actions from the tagged commit, with pinned
actions, after tests and a `govulncheck` scan. Each zip and executable has a
signed [build provenance attestation](https://docs.github.com/actions/security-for-github-actions/using-artifact-attestations):

```bash
gh attestation verify remotino-agent_<version>_windows.zip --repo St3f4n1n0/remotino-mcp
sha256sum -c SHA256SUMS.txt --ignore-missing
```

## Repository hardening

- GitHub Actions pinned to full commit SHAs, least-privilege `permissions`,
  `persist-credentials: false`.
- CodeQL (`security-extended`) on Go code and workflows, weekly and on every push/PR.
- `govulncheck` on the built binaries in CI and before every release.
- Dependabot version updates for Go modules and GitHub Actions.

## Reporting a vulnerability

Please use GitHub's **private vulnerability reporting** ("Security" tab →
"Report a vulnerability") instead of opening a public issue.
