#!/bin/sh
# build-app.sh packages the Electron app for Linux (docs/RELEASES-DESIGN.md,
# R2b): an AppImage and a deb around one services tarball.
#
#   sh scripts/build-app.sh -s mads-services_<v>_linux_<arch>.tar.gz [-o OUTDIR]
#
# The tarball (from scripts/build-release.sh) is extracted to
# dist/app-services, which electron-builder copies into the app's resources
# as services/. The packages are written to OUTDIR (default dist/app-out) as
# mads-app_<v>_linux_<arch>.{AppImage,deb}, where tools/release manifest
# finds them.
#
# Builds natively only: node-pty is rebuilt for Electron's ABI on this
# machine, so the tarball's arch must be this machine's. Needs
# ui/node_modules (npm --prefix ui ci) and a C++ toolchain for node-pty.
set -eu

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
cd "$ROOT"

log() { printf 'build-app: %s\n' "$*" >&2; }
die() { log "$*"; exit 1; }

OUT="$ROOT/dist/app-out"
TARBALL=""
while [ $# -gt 0 ]; do
    case "$1" in
        -s) [ $# -ge 2 ] || die "-s needs a file"; TARBALL="$2"; shift 2 ;;
        -o) [ $# -ge 2 ] || die "-o needs a directory"; OUT="$2"; shift 2 ;;
        *) die "usage: build-app.sh -s SERVICES.tar.gz [-o OUTDIR]" ;;
    esac
done
[ -f "$TARBALL" ] || die "need -s mads-services_<v>_linux_<arch>.tar.gz"

base="$(basename "$TARBALL")"
case "$base" in
    mads-services_*_linux_amd64.tar.gz) arch=amd64; flag=--x64; host=x86_64 ;;
    mads-services_*_linux_arm64.tar.gz) arch=arm64; flag=--arm64; host=aarch64 ;;
    *) die "$base is not a linux services tarball (amd64 or arm64)" ;;
esac
case "$(uname -m)" in "$host") ;; *) false ;; esac \
    || die "$base is for $arch but this machine is $(uname -m); the app builds natively"
[ -d ui/node_modules ] || die "ui/node_modules missing (npm --prefix ui ci)"

version="${base#mads-services_}"
version="${version%_linux_"$arch".tar.gz}"

mkdir -p "$OUT"
OUT="$(CDPATH= cd -- "$OUT" && pwd)"

STAGE="$ROOT/dist/app-services"
rm -rf "$STAGE" "$ROOT/dist/app"
mkdir -p "$STAGE"
tar -xzf "$TARBALL" -C "$STAGE"
[ -x "$STAGE/bin/mads" ] && [ -f "$STAGE/VERSION.json" ] || die "$base does not hold bin/mads and VERSION.json"

# The deb ships these two outside /opt, as root: fpm keeps the source modes,
# and a checkout under umask 002 would leave them group-writable, which the
# app's update install (helperTrusted) rightly refuses. Fix the modes first.
chmod 755 ui/packaging/deb/mads-install-update
chmod 644 ui/packaging/deb/com.drewkidwell.mads.install-update.policy

log "packaging $version ($arch)"
# The tag's v goes: electron-builder wants plain semver for the package version.
MADS_APP_ARCH="$arch" npm --prefix ui run dist:linux -- "$flag" "-c.extraMetadata.version=${version#v}"

# A module main needs but the asar lacks only fails at runtime (the shell
# host dies when the first terminal opens), so check before shipping.
asar="$(ls "$ROOT"/dist/app/linux-*unpacked/resources/app.asar 2>/dev/null | head -n 1)"
[ -n "$asar" ] || die "no linux-*unpacked/resources/app.asar under dist/app"
node scripts/check-app-modules.mjs "$asar" || die "the packed app is missing modules"

# Native modules (node-pty) are compiled on the build machine and link its
# glibc. v0.1.0's amd64 app was built on an ubuntu-latest with glibc 2.42, so
# its terminals failed on Ubuntu 24.04 / Pop!_OS (2.39): "node-pty is
# unavailable on this machine". Electron itself needs far less; hold every
# .node file to the oldest glibc we support.
GLIBC_FLOOR="${MADS_GLIBC_FLOOR:-2.35}"
for so in $(find "$(dirname "$asar")/app.asar.unpacked" -name '*.node' 2>/dev/null); do
    need="$(objdump -T "$so" | grep -o 'GLIBC_2\.[0-9]*' | sed 's/GLIBC_//' | sort -uV | tail -n 1)"
    [ -z "$need" ] && continue
    newest="$(printf '%s\n%s\n' "$need" "$GLIBC_FLOOR" | sort -V | tail -n 1)"
    [ "$newest" = "$GLIBC_FLOOR" ] || die "${so#"$ROOT"/} needs glibc $need, newer than the $GLIBC_FLOOR we support: build on an older runner"
    log "${so##*/node_modules/}: glibc $need (floor $GLIBC_FLOOR)"
done

# The update helper and its polkit action must land root-owned, helper 0755
# and policy 0644; a deb without them still installs but its update prompt
# would name /bin/sh again.
debfile="$ROOT/dist/app/mads-app_${version#v}_linux_${arch}.deb"
[ -f "$debfile" ] || die "no deb at $debfile"
if command -v dpkg-deb >/dev/null 2>&1; then
    listing="$(dpkg-deb -c "$debfile")"
    printf '%s\n' "$listing" | grep -q '^-rwxr-xr-x 0/0 .* \./usr/lib/mads/install-update$' \
        || die "the deb lacks a root-owned 0755 /usr/lib/mads/install-update"
    printf '%s\n' "$listing" | grep -q '^-rw-r--r-- 0/0 .* \./usr/share/polkit-1/actions/com\.drewkidwell\.mads\.install-update\.policy$' \
        || die "the deb lacks a root-owned 0644 polkit policy for the update helper"
fi

rm -f "$OUT"/mads-app_*
for ext in AppImage deb; do
    f="$ROOT/dist/app/mads-app_${version#v}_linux_${arch}.$ext"
    [ -f "$f" ] || die "electron-builder did not write $f"
    cp "$f" "$OUT/mads-app_${version}_linux_${arch}.$ext"
done
log "wrote $OUT"
ls -l "$OUT" >&2
