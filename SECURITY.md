# Security

remotino-mcp gives an AI agent **full remote control of a Windows PC**: shell,
files, screen, keyboard and mouse. Treat the token like an admin password.

## Threat model

| Asset / risk | Mitigation |
|---|---|
| Token guessed or brute-forced | 128-bit random per-session token by default. Lab tokens must be ≥ 16 chars. Constant-time comparison. 10 failures per minute lock out the source IP. Failed attempts are shown in the agent console. |
| Token sniffed on the network | **Not mitigated: traffic is plain HTTP.** Use only on trusted LANs or inside an encrypted overlay (Tailscale/WireGuard). |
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

## Reporting a vulnerability

Please use GitHub's **private vulnerability reporting** ("Security" tab →
"Report a vulnerability") instead of opening a public issue.
