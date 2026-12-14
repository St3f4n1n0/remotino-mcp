#!/usr/bin/env bash
# Build dei pacchetti di rilascio per Windows (da Linux, macOS o WSL).
# Uso: ./build.sh 1.0.0
set -euo pipefail
VERSION="${1:-dev}"
DIST="dist"
LDFLAGS="-s -w -X main.version=${VERSION}"
rm -rf "$DIST" && mkdir -p "$DIST/agent" "$DIST/bridge"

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
echo "Pacchetti in $DIST/:"; ls -la "$DIST"
