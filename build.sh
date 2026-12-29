#!/usr/bin/env bash
# Build the Windows release packages (from Linux, macOS or WSL).
# Usage: ./build.sh 2.0.3
set -euo pipefail
VERSION="${1:-dev}"
DIST="dist"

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

export CGO_ENABLED=0 GOOS=windows
GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o "$DIST/agent/remotino-agent.exe"       ./cmd/remotino-agent
GOARCH=arm64 go build -trimpath -ldflags "$LDFLAGS" -o "$DIST/agent/remotino-agent-arm64.exe" ./cmd/remotino-agent
GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o "$DIST/bridge/remotino-bridge.exe"     ./cmd/remotino-bridge
GOARCH=amd64 go build -trimpath -ldflags "$LDFLAGS" -o "$DIST/bridge/probe.exe"         ./cmd/probe


cp scripts/avvia-remotino-agent.cmd "$DIST/agent/"
cp scripts/installa-remotino-bridge.cmd scripts/installa-remotino-bridge.ps1 "$DIST/bridge/"
cp LICENSE "$DIST/agent/" && cp LICENSE "$DIST/bridge/"

(cd "$DIST/agent"  && zip -qr "../remotino-agent_${VERSION}_windows.zip" .)
(cd "$DIST/bridge" && zip -qr "../remotino-bridge_${VERSION}_windows.zip" .)
(cd "$DIST" && sha256sum ./*.zip agent/*.exe bridge/*.exe > SHA256SUMS.txt)
echo "Packages in $DIST/:"; ls -la "$DIST"
