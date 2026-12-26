#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/.."
export GOWORK=off
GOTOOLCHAIN=$(awk '$1 == "toolchain" { print $2 }' go.mod)
: "${GOTOOLCHAIN:?missing release toolchain in go.mod}"
export GOTOOLCHAIN
out=${1:-dist}
mkdir -p "$out"

for arch in amd64 arm64; do
  binary="$out/board-linux-$arch"
  CGO_ENABLED=0 GOOS=linux GOARCH="$arch" go build -mod=readonly -trimpath -ldflags="-s -w" -o "$binary" .
  info=$(go version -m "$binary")
  grep -Fq "GOARCH=$arch" <<<"$info"
  grep -Fq 'GOOS=linux' <<<"$info"
  grep -Fq 'CGO_ENABLED=0' <<<"$info"
done

cd "$out"
sha256sum board-linux-amd64 board-linux-arm64 > SHA256SUMS
sha256sum -c SHA256SUMS
