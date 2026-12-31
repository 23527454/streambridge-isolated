#!/usr/bin/env sh
# Build release-style raw binaries for all supported desktop/server targets.
# Usage: sh scripts/build_all.sh
# Optional env: GO=/path/to/go VERSION=v1.0.0-isolated COMMIT=abcdef1 BUILD_DATE=...
set -eu

ROOT=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)
cd "$ROOT"

GO_BIN=${GO:-go}
if ! command -v "$GO_BIN" >/dev/null 2>&1; then
  echo "Go toolchain not found: $GO_BIN (set GO=/path/to/go)" >&2
  exit 1
fi

VERSION=${VERSION:-v1.0.0-isolated}
COMMIT=${COMMIT:-unknown}
BUILD_DATE=${BUILD_DATE:-$(date -u +%Y-%m-%dT%H:%M:%SZ)}
LDFLAGS="-s -w -X main.version=${VERSION} -X main.commit=${COMMIT} -X main.date=${BUILD_DATE}"

export CGO_ENABLED=0
mkdir -p dist

build() {
  os=$1
  arch=$2
  output=$3
  echo "[build] ${os}/${arch} -> dist/${output}"
  GOOS="$os" GOARCH="$arch" "$GO_BIN" build -mod=readonly -trimpath \
    -ldflags "$LDFLAGS" -o "dist/${output}" ./cmd/streambridge
  "$GO_BIN" version -m "dist/${output}" >/dev/null
}

# Official README/Release naming is reused. Windows arm64 is an extra requested target.
build linux amd64 streambridge-linux-amd64
build linux arm64 streambridge-linux-arm64
build windows amd64 streambridge-windows-amd64.exe
build windows arm64 streambridge-windows-arm64.exe
build darwin amd64 streambridge-darwin-amd64
build darwin arm64 streambridge-darwin-arm64

SUMS="dist/SHA256SUMS.txt"
: > "$SUMS"
for name in \
  streambridge-linux-amd64 \
  streambridge-linux-arm64 \
  streambridge-windows-amd64.exe \
  streambridge-windows-arm64.exe \
  streambridge-darwin-amd64 \
  streambridge-darwin-arm64
do
  if command -v sha256sum >/dev/null 2>&1; then
    # Normalize Windows/Git-Bash binary marker output to the portable "hash  name" format.
    hash=$(cd dist && sha256sum "$name" | awk '{print $1}')
    printf '%s  %s\n' "$hash" "$name" >> "$SUMS"
  elif command -v shasum >/dev/null 2>&1; then
    hash=$(shasum -a 256 "dist/$name" | awk '{print $1}')
    printf '%s  %s\n' "$hash" "$name" >> "$SUMS"
  else
    echo "Neither sha256sum nor shasum is available" >&2
    exit 1
  fi
done

echo "[done] binaries and dist/SHA256SUMS.txt are ready"
