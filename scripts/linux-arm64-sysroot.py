#!/usr/bin/env python3
"""Fetch the arm64 libraries the Linux window links against into a sysroot.

    scripts/linux-arm64-sysroot.py DIR

Downloads Debian 12 (bookworm, glibc 2.36) arm64 packages straight from
deb.debian.org, checks each against the SHA-256 in Debian's package index, and
unpacks them into DIR: glibc, and the Wayland, EGL, X11, xkbcommon, Vulkan
headers and freetype that Gio and lam link. Nothing is installed or run; the
packages are only unpacked. scripts/cross-linux-arm64.sh uses it for
GO_TAGS=gui.
"""
import hashlib
import io
import lzma
import os
import subprocess
import sys
import tarfile
import urllib.request

MIRROR = "https://deb.debian.org/debian"
SUITE = "bookworm"
PACKAGES = """
libc6 libc6-dev linux-libc-dev libgcc-s1
libwayland-dev libwayland-client0 libwayland-cursor0 libwayland-egl1 libwayland-server0 libffi-dev libffi8
libegl-dev libegl1 libglvnd0 libgl-dev libgl1 libglx-dev libglx0 libgles-dev libgles2
libx11-dev libx11-6 libx11-xcb-dev libx11-xcb1 x11proto-dev
libxcb1-dev libxcb1 libxcb-xkb-dev libxcb-xkb1 libxau-dev libxau6 libxdmcp-dev libxdmcp6 libbsd0 libmd0
libxkbcommon-dev libxkbcommon0 libxkbcommon-x11-dev libxkbcommon-x11-0
libxcursor-dev libxcursor1 libxrender-dev libxrender1 libxfixes-dev libxfixes3
libvulkan-dev libvulkan1
libfreetype-dev libfreetype6 libpng-dev libpng16-16 zlib1g zlib1g-dev libbrotli-dev libbrotli1
""".split()


def get(url):
    with urllib.request.urlopen(url, timeout=120) as r:
        return r.read()


def index(arch):
    raw = lzma.decompress(get(f"{MIRROR}/dists/{SUITE}/main/binary-{arch}/Packages.xz")).decode()
    pkgs = {}
    for block in raw.split("\n\n"):
        f = {}
        for line in block.splitlines():
            if line and not line[0].isspace() and ":" in line:
                k, v = line.split(":", 1)
                f[k] = v.strip()
        if "Package" in f:
            pkgs[f["Package"]] = f
    return pkgs


def unpack(deb, dest):
    # A .deb is an ar archive; its data.tar.* holds the files.
    data = io.BytesIO(deb)
    assert data.read(8) == b"!<arch>\n"
    while True:
        head = data.read(60)
        if len(head) < 60:
            raise SystemExit("no data.tar in package")
        name, size = head[:16].decode().strip().rstrip("/"), int(head[48:58])
        body = data.read(size)
        data.read(size % 2)
        if name.startswith("data.tar"):
            if name.endswith(".zst"):
                body = subprocess.run(["zstd", "-dc"], input=body, capture_output=True, check=True).stdout
            with tarfile.open(fileobj=io.BytesIO(body)) as t:
                t.extractall(dest, filter="tar")
            return


def main():
    dest = os.path.abspath(sys.argv[1])
    os.makedirs(dest, exist_ok=True)
    arm, allarch = index("arm64"), None
    for name in PACKAGES:
        f = arm.get(name)
        if f is None or f.get("Architecture") == "all":
            allarch = allarch or index("all")
            f = allarch.get(name) or f
        if f is None:
            raise SystemExit(f"{name}: not in Debian {SUITE}")
        deb = get(f"{MIRROR}/{f['Filename']}")
        if hashlib.sha256(deb).hexdigest() != f["SHA256"]:
            raise SystemExit(f"{name}: SHA-256 mismatch")
        unpack(deb, dest)
    print(f"  sysroot for linux/arm64 in {dest} ({len(PACKAGES)} packages)")


main()
