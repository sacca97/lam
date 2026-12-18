#!/usr/bin/env bash
# Build lam (the command line tool, without the window) for Linux arm64 from a
# Linux x86_64 machine, using only the Zig toolchain that
# scripts/build-libghostty.sh already downloads.
#
#   scripts/cross-linux-arm64.sh [output]        (default: ./lam-linux-arm64)
#
# Zig cross-compiles libghostty-vt and acts as the C compiler and linker for
# cgo. It links against glibc 2.28 (Debian 10, Ubuntu 20.04, RHEL 8 and later),
# so the binary runs on any current arm64 distribution, Raspberry Pi OS included.
set -euo pipefail

[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ] || { echo "run this on Linux x86_64" >&2; exit 1; }
cd "$(dirname "$0")/.."
scripts/build-libghostty.sh

DEPS="${LAM_DEPS:-$HOME/.cache/lam}"
ZIG="$DEPS/zig-x86_64-linux-0.17.0/zig"
TARGET="aarch64-linux-gnu.2.28"
PREFIX="$DEPS/libghostty-linux-arm64"
COMMIT="$(cat "$DEPS/libghostty.commit")"
OUT="${1:-lam-linux-arm64}"
VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"

if [ ! -f "$PREFIX/lib/libghostty-vt.a" ] || [ "$(cat "$PREFIX/commit" 2>/dev/null)" != "$COMMIT" ]; then
    echo "  Building libghostty-vt for Linux arm64..."
    (cd "$DEPS/ghostty-src" && "$ZIG" build -Demit-lib-vt -Dtarget="$TARGET" -Doptimize=ReleaseFast --prefix "$PREFIX")
    echo "$COMMIT" > "$PREFIX/commit"
fi

CC_WRAP="$DEPS/zig-cc-linux-arm64"
printf '#!/bin/sh\nexec "%s" cc -target %s "$@"\n' "$ZIG" "$TARGET" > "$CC_WRAP"
chmod +x "$CC_WRAP"

SERVER_HASH="$({ ls -1 go.mod go.sum cmd/lam/*.go internal/app/*.go 2>/dev/null | grep -vE '(_test\.go|/gui[^/]*\.go)$' | sort | xargs cat; } | sha256sum | awk '{print $1}')"
PKG_CONFIG_PATH="$PREFIX/share/pkgconfig" GOOS=linux GOARCH=arm64 CGO_ENABLED=1 CC="$CC_WRAP" \
    go build -trimpath -ldflags "-s -w -extldflags=-s -X github.com/sacca97/lam/internal/app.version=$VERSION -X github.com/sacca97/lam/internal/app.serverBuildHash=$SERVER_HASH" -o "$OUT" ./cmd/lam
echo "  built $OUT ($VERSION)"
