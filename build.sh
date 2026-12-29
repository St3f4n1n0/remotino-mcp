#!/usr/bin/env bash
# Build the Windows release packages (from Linux, macOS or WSL).
# Usage: ./build.sh 2.0.3
set -euo pipefail
VERSION="${1:-dev}"
DIST="dist"

# cloudflared bundled in the agent package for remote mode (pinned release).
# To update: change both values, taking the checksum from the release notes.
CLOUDFLARED_VERSION="2026.12.2"
CLOUDFLARED_SHA256="6957105acaf646bd45a85f651057bde93738a7124dc41d6324f8abfe530a7264"
CF_BASE="https://github.com/cloudflare/cloudflared"

rm -rf "$DIST" && mkdir -p "$DIST/agent" "$DIST/bridge"

# Windows version info + manifest (product, company, description, asInvoker).
NUMVER="$(echo "$VERSION" | grep -Eo '^[0-9]+(\.[0-9]+){0,3}' || true)"
NUMVER="${NUMVER:-0.0.0}"
for c in remotino-agent remotino-bridge; do
  (cd "cmd/$c" && go run github.com/tc-hib/go-winres@v0.3.3 make --arch amd64,arm64 \
     --product-version "$NUMVER" --file-version "$NUMVER")
done
trap 'rm -f cmd/*/rsrc_windows_*.syso' EXIT

LDFLAGS="-s -w -X main.version=${VERSION}"
AGENT_LDFLAGS="$LDFLAGS -X main.cloudflaredVersion=${CLOUDFLARED_VERSION} -X main.cloudflaredSHA256=${CLOUDFLARED_SHA256}"

export CGO_ENABLED=0 GOOS=windows
GOARCH=amd64 go build -trimpath -ldflags "$AGENT_LDFLAGS" -o "$DIST/agent/remotino-agent.exe"       ./cmd/remotino-agent
GOARCH=arm64 go build -trimpath -ldflags "$AGENT_LDFLAGS" -o "$DIST/agent/remotino-agent-arm64.exe" ./cmd/remotino-agent
GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o "$DIST/bridge/remotino-bridge.exe"     ./cmd/remotino-bridge
GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o "$DIST/bridge/probe.exe"         ./cmd/probe

# cloudflared (x64: it also runs on Windows ARM64 under emulation) + its license.
curl -fsSL -o "$DIST/agent/cloudflared.exe" "$CF_BASE/releases/download/$CLOUDFLARED_VERSION/cloudflared-windows-amd64.exe"
echo "$CLOUDFLARED_SHA256  $DIST/agent/cloudflared.exe" | sha256sum -c -
curl -fsSL -o "$DIST/agent/cloudflared-LICENSE.txt" "https://raw.githubusercontent.com/cloudflare/cloudflared/$CLOUDFLARED_VERSION/LICENSE"

cp scripts/avvia-remotino-agent.cmd "$DIST/agent/"
cp scripts/installa-remotino-bridge.cmd scripts/installa-remotino-bridge.ps1 "$DIST/bridge/"
cp LICENSE "$DIST/agent/" && cp LICENSE "$DIST/bridge/"

(cd "$DIST/agent"  && zip -qr "../remotino-agent_${VERSION}_windows.zip" .)
(cd "$DIST/bridge" && zip -qr "../remotino-bridge_${VERSION}_windows.zip" .)
(cd "$DIST" && sha256sum ./*.zip agent/*.exe bridge/*.exe > SHA256SUMS.txt)
echo "Packages in $DIST/:"; ls -la "$DIST"
