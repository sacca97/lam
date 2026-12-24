#!/usr/bin/env bash
# Build lam for macOS arm64 from a Linux x86_64 machine, using only the Zig
# toolchain that scripts/build-libghostty.sh already downloads.
#
#   scripts/cross-darwin.sh [output]        (default: ./lam-darwin-arm64)
#
# Zig cross-compiles libghostty-vt and acts as the C compiler and linker for
# cgo. The one thing it lacks is Apple's SDK: Go links the CoreFoundation and
# Security frameworks and libresolv, and the linker wants a .tbd stub for each
# to check the symbols. Those stubs are generated here from the symbols the
# installed Go toolchain imports, so they track Go upgrades. They only satisfy
# the linker: at run time the Mac binds to its own frameworks.
#
# With MACOS_SDK set to a macOS SDK directory (MacOSX.sdk, from Xcode or the
# Command Line Tools), the real frameworks are used instead of the stubs, and
# GO_TAGS=gui builds the Gio GUI: see scripts/cross-darwin-gui.sh.
set -euo pipefail

[ "$(uname -s)-$(uname -m)" = Linux-x86_64 ] || { echo "run this on Linux x86_64" >&2; exit 1; }
cd "$(dirname "$0")/.."
scripts/build-libghostty.sh

DEPS="${LAM_DEPS:-$HOME/.cache/lam}"
ZIG="$DEPS/zig-x86_64-linux-0.17.0/zig"
TARGET="aarch64-macos.12.0"
PREFIX="$DEPS/libghostty-darwin-arm64"
COMMIT="$(cat "$DEPS/libghostty.commit")"
STUBS="$DEPS/darwin-stubs"
OUT="${1:-lam-darwin-arm64}"
SDK="${MACOS_SDK:-}"
TAGS="${GO_TAGS:-}"
if [ -n "$SDK" ] && [ ! -d "$SDK/System/Library/Frameworks" ]; then
    echo "MACOS_SDK=$SDK has no System/Library/Frameworks: point it at MacOSX.sdk" >&2
    exit 1
fi
VERSION="${VERSION:-$(git describe --tags --always --dirty 2>/dev/null || echo dev)}"

if [ ! -f "$PREFIX/lib/libghostty-vt.a" ] || [ "$(cat "$PREFIX/commit" 2>/dev/null)" != "$COMMIT" ]; then
    echo "  Building libghostty-vt for macOS arm64..."
    (cd "$DEPS/ghostty-src" && "$ZIG" build -Demit-lib-vt -Demit-xcframework=false -Dtarget="$TARGET" -Doptimize=ReleaseFast --prefix "$PREFIX")
    echo "$COMMIT" > "$PREFIX/commit"
fi

rm -rf "$STUBS"
mkdir -p "$STUBS"
[ -n "$SDK" ] || python3 - "$STUBS" "$(go env GOROOT)" <<'PY'
import re, subprocess, sys
out, goroot = sys.argv[1], sys.argv[2]
src = subprocess.run("grep -rh cgo_import_dynamic crypto/x509/internal/macos net internal",
                     shell=True, capture_output=True, text=True, cwd=goroot + "/src").stdout
libs = {}
for m in re.finditer(r'cgo_import_dynamic \S+ (\S+) "([^"]+)"', src):
    libs.setdefault(m.group(2), set()).add("_" + m.group(1))
import os
for lib, syms in libs.items():
    if "/System/Library/Frameworks/" in lib:
        name = lib.split("/")[-1]
        os.makedirs(f"{out}/{name}.framework", exist_ok=True)
        path = f"{out}/{name}.framework/{name}.tbd"
    elif lib.startswith("/usr/lib/libresolv"):
        path = f"{out}/libresolv.tbd"
    else:
        continue  # libSystem is provided by Zig
    with open(path, "w") as f:
        f.write("--- !tapi-tbd\ntbd-version:     4\ntargets:         [ arm64-macos ]\n"
                f"install-name:    '{lib}'\ncurrent-version: 1\nexports:\n"
                "  - targets:         [ arm64-macos ]\n"
                f"    symbols:         [ {', '.join(sorted(syms))} ]\n...\n")
PY

SDKFLAGS=""
[ -z "$SDK" ] || SDKFLAGS="-isysroot $SDK -isystem $SDK/usr/include -Wno-unguarded-availability-new -iframework $SDK/System/Library/Frameworks -L$SDK/usr/lib"
LDF="-F$STUBS -L$STUBS"
[ -z "$SDK" ] || LDF="-F$SDK/System/Library/Frameworks -L$SDK/usr/lib"

# Go passes "-framework CoreFoundation" and "-lobjc" once for every package
# that needs them, and Zig's linker records each one, which dyld rejects as a
# duplicate dylib. The wrapper keeps the first of each framework and library.
cat > "$STUBS/cc" <<EOF
#!/bin/sh
n=\$#
seen_fw=" "
seen_lib=" "
while [ \$n -gt 0 ]; do
    a="\$1"; shift; n=\$((n - 1))
    if [ "\$a" = -framework ] && [ \$n -gt 0 ]; then
        name="\$1"; shift; n=\$((n - 1))
        case "\$seen_fw" in *" \$name "*) continue ;; esac
        seen_fw="\$seen_fw\$name "
        set -- "\$@" -framework "\$name"
    elif [ "\$a" = -l ] && [ \$n -gt 0 ]; then
        name="\$1"; shift; n=\$((n - 1))
        case "\$seen_lib" in *" \$name "*) continue ;; esac
        seen_lib="\$seen_lib\$name "
        set -- "\$@" -l "\$name"
    elif [ "\${a#-l}" != "\$a" ]; then
        name="\${a#-l}"
        case "\$seen_lib" in *" \$name "*) continue ;; esac
        seen_lib="\$seen_lib\$name "
        set -- "\$@" "\$a"
    else
        set -- "\$@" "\$a"
    fi
done
exec "$ZIG" cc -target $TARGET $SDKFLAGS "\$@"
EOF
chmod +x "$STUBS/cc"

# The same server code as the running one needs no takeover (see Makefile).
SERVER_HASH="$({ ls -1 go.mod go.sum cmd/lam/*.go internal/app/*.go 2>/dev/null | grep -vE '(_test\.go|/gui[^/]*\.go)$' | sort | xargs cat; } | sha256sum | awk '{print $1}')"

PKG_CONFIG_PATH="$PREFIX/share/pkgconfig" GOOS=darwin GOARCH=arm64 CGO_ENABLED=1 CC="$STUBS/cc" \
    CGO_LDFLAGS="$LDF" \
    go build ${TAGS:+-tags "$TAGS"} -trimpath -ldflags "-s -w -X github.com/sacca97/lam/internal/app.version=$VERSION -X github.com/sacca97/lam/internal/app.serverBuildHash=$SERVER_HASH" -o "$OUT" ./cmd/lam

# Fail fast if the Mach-O header has any duplicate LC_LOAD_DYLIB entries (dyld aborts on launch).
python3 - "$OUT" <<'PY'
import struct, sys
with open(sys.argv[1], "rb") as f:
    data = f.read()
magic, _, _, _, ncmds, _, _, _ = struct.unpack_from("<IIIIIIII", data, 0)
if magic != 0xFEEDFACF:
    sys.exit(0)
off, seen, dups = 32, set(), []
for _ in range(ncmds):
    cmd, cmdsize = struct.unpack_from("<II", data, off)
    if cmd in (0xC, 0x80000018, 0x8000001F):
        name_off = struct.unpack_from("<I", data, off + 8)[0]
        end = data.find(b"\x00", off + name_off, off + cmdsize)
        name = data[off + name_off:end].decode()
        if name in seen:
            dups.append(name)
        seen.add(name)
    off += cmdsize
if dups:
    sys.exit(f"duplicate linked dylib(s) in {sys.argv[1]}: {', '.join(dups)}")
PY
echo "  built $OUT ($VERSION)"
