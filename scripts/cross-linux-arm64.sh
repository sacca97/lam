#!/usr/bin/env bash
# Build lam (the command line tool, without the window) for Linux arm64 from a
# Linux x86_64 machine, using only the Zig toolchain that
# scripts/build-libghostty.sh already downloads.
#
#   scripts/cross-linux-arm64.sh [output]        (default: ./lam-linux-arm64)
#   GO_TAGS=gui scripts/cross-linux-arm64.sh lam-linux-arm64-desktop
#
# Zig cross-compiles libghostty-vt and acts as the C compiler and linker for
# cgo. It links against glibc 2.28 (Debian 10, Ubuntu 20.04, RHEL 8 and later),
# so the binary runs on any current arm64 distribution, Raspberry Pi OS included.
#
# With GO_TAGS=gui it builds the window too, which links Wayland, EGL, X11,
# xkbcommon and freetype: their arm64 builds are taken from Debian 12 into a
# sysroot (scripts/linux-arm64-sysroot.py), and linked with the arm64 GCC
# (Fedora: gcc-aarch64-linux-gnu). That build needs glibc 2.34, like the
# x86_64 one.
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
TAGS="${GO_TAGS:-}"
VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"

if [ ! -f "$PREFIX/lib/libghostty-vt.a" ] || [ "$(cat "$PREFIX/commit" 2>/dev/null)" != "$COMMIT" ]; then
    echo "  Building libghostty-vt for Linux arm64..."
    (cd "$DEPS/ghostty-src" && "$ZIG" build -Demit-lib-vt -Dtarget="$TARGET" -Doptimize=ReleaseFast --prefix "$PREFIX")
    echo "$COMMIT" > "$PREFIX/commit"
fi

SERVER_HASH="$({ ls -1 go.mod go.sum cmd/lam/*.go internal/app/*.go 2>/dev/null | grep -vE '(_test\.go|/gui[^/]*\.go)$' | sort | xargs cat; } | sha256sum | awk '{print $1}')"
if [ -z "$TAGS" ]; then
    CC_WRAP="$DEPS/zig-cc-linux-arm64"
    printf '#!/bin/sh\nexec "%s" cc -target %s "$@"\n' "$ZIG" "$TARGET" > "$CC_WRAP"
    chmod +x "$CC_WRAP"
    export PKG_CONFIG_PATH="$PREFIX/share/pkgconfig" CC="$CC_WRAP"
else
    unset PKG_CONFIG_PATH # this machine's libraries, searched before the sysroot's
    command -v aarch64-linux-gnu-gcc >/dev/null || { echo "the window build needs aarch64-linux-gnu-gcc (Fedora: dnf install gcc-aarch64-linux-gnu)" >&2; exit 1; }
    SYS="$DEPS/sysroot-linux-arm64"
    if [ ! -f "$SYS/.done" ]; then
        rm -rf "$SYS"
        python3 -I scripts/linux-arm64-sysroot.py "$SYS"
        touch "$SYS/.done"
    fi
    # libghostty-vt goes into the sysroot too, so pkg-config's sysroot prefix
    # finds it like the rest.
    rm -rf "$SYS/opt/ghostty"
    mkdir -p "$SYS/opt/ghostty/pc"
    cp -r "$PREFIX/include" "$SYS/opt/ghostty/"
    mkdir -p "$SYS/opt/ghostty/lib"
    cp "$PREFIX/lib/libghostty-vt.a" "$SYS/opt/ghostty/lib/"
    for f in "$PREFIX"/share/pkgconfig/*.pc; do
        sed 's|^prefix=.*|prefix=/opt/ghostty|' "$f" > "$SYS/opt/ghostty/pc/$(basename "$f")"
    done
    # Newer GCCs link -latomic_asneeded, which Debian 12 has no file for;
    # nothing lam links needs libatomic.
    mkdir -p "$SYS/opt/stub"
    [ -f "$SYS/opt/stub/libatomic_asneeded.a" ] || ar rcs "$SYS/opt/stub/libatomic_asneeded.a"
    ML="$SYS/usr/lib/aarch64-linux-gnu"
    export PKG_CONFIG_SYSROOT_DIR="$SYS" PKG_CONFIG_SYSTEM_LIBRARY_PATH="$ML" \
        PKG_CONFIG_LIBDIR="$ML/pkgconfig:$SYS/usr/share/pkgconfig:$SYS/opt/ghostty/pc"
    export CC="aarch64-linux-gnu-gcc --sysroot=$SYS -isystem $SYS/usr/include/aarch64-linux-gnu -B$ML -L$ML -L$SYS/lib/aarch64-linux-gnu -L$SYS/opt/stub -Wl,-rpath-link,$ML -Wl,-rpath-link,$SYS/lib/aarch64-linux-gnu"
fi
GOOS=linux GOARCH=arm64 CGO_ENABLED=1 \
    go build ${TAGS:+-tags "$TAGS"} -trimpath -ldflags "-s -w -extldflags=-s -X github.com/sacca97/lam/internal/app.version=$VERSION -X github.com/sacca97/lam/internal/app.serverBuildHash=$SERVER_HASH" -o "$OUT" ./cmd/lam
echo "  built $OUT ($VERSION)"
