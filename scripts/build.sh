#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."
mkdir -p dist

for target in \
  "windows/amd64/carrox-ssh-mcp-windows-amd64.exe" \
  "linux/amd64/carrox-ssh-mcp-linux-amd64" \
  "linux/arm64/carrox-ssh-mcp-linux-arm64" \
  "darwin/amd64/carrox-ssh-mcp-darwin-amd64" \
  "darwin/arm64/carrox-ssh-mcp-darwin-arm64"
do
  IFS="/" read -r goos goarch out <<< "$target"
  echo "Building dist/$out..."
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build -trimpath -ldflags="-s -w" -o "dist/$out" ./cmd/carrox-ssh-mcp
done
echo "All 5 platform binaries built in dist/."
