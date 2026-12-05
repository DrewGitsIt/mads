#!/bin/sh
# build-app-mac.sh packages the Electron app for macOS (docs/RELEASES-DESIGN.md,
# R2c): a dmg and a zip around one services tarball, and the tarball itself
# with its Go programs signed.
#
#   sh scripts/build-app-mac.sh -s mads-services_<v>_darwin_<arch>.tar.gz [-o OUTDIR]
#
# OUTDIR (default dist/app-out) ends up holding
#   mads-services_<v>_darwin_<arch>.tar.gz   the input, repacked with signed bin/*
#   mads-app_<v>_darwin_<arch>.{dmg,zip}
# which is what tools/release manifest then hashes: the tarball in the
# manifest must be this one, not the unsigned one scripts/build-release.sh made.
#
# Signing is by environment, so a dry run or a fork that has no Apple
# account still works:
#   MADS_MAC_IDENTITY   the "Developer ID Application: ..." identity (scripts/mac-keychain.sh
#                       sets it); with it everything is signed with the hardened
#                       runtime and a timestamp. Without it, ad hoc (-), hardened
#                       runtime off: launches on this Mac, not on others.
#   APPLE_API_KEY, APPLE_API_KEY_ID, APPLE_API_ISSUER   or
#   APPLE_ID, APPLE_APP_SPECIFIC_PASSWORD, APPLE_TEAM_ID
#                       notarize (needs MADS_MAC_IDENTITY): the Go programs as a
#                       zip here, the app inside electron-builder.
#
# Builds natively only (node-pty is rebuilt for Electron's ABI): the
# tarball's arch must be this Mac's. Needs ui/node_modules and Go.
set -eu

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"
cd "$ROOT"

log() { printf 'build-app-mac: %s\n' "$*" >&2; }
die() { log "$*"; exit 1; }
. "$ROOT/scripts/mac-apple-errors.sh"

OUT="$ROOT/dist/app-out"
TARBALL=""
while [ $# -gt 0 ]; do
    case "$1" in
        -s) [ $# -ge 2 ] || die "-s needs a file"; TARBALL="$2"; shift 2 ;;
        -o) [ $# -ge 2 ] || die "-o needs a directory"; OUT="$2"; shift 2 ;;
        *) die "usage: build-app-mac.sh -s SERVICES.tar.gz [-o OUTDIR]" ;;
    esac
done
[ -f "$TARBALL" ] || die "need -s mads-services_<v>_darwin_<arch>.tar.gz"
[ "$(uname -s)" = Darwin ] || die "this needs macOS (codesign, hdiutil, ditto)"

base="$(basename "$TARBALL")"
case "$base" in
    mads-services_*_darwin_amd64.tar.gz) arch=amd64; flag=--x64; host=x86_64 ;;
    mads-services_*_darwin_arm64.tar.gz) arch=arm64; flag=--arm64; host=arm64 ;;
    *) die "$base is not a darwin services tarball (amd64 or arm64)" ;;
esac
[ "$(uname -m)" = "$host" ] || die "$base is for $arch but this Mac is $(uname -m); the app builds natively"
[ -d ui/node_modules ] || die "ui/node_modules missing (npm --prefix ui ci)"

version="${base#mads-services_}"
version="${version%_darwin_"$arch".tar.gz}"

mkdir -p "$OUT"
OUT="$(CDPATH= cd -- "$OUT" && pwd)"
TARBALL="$(CDPATH= cd -- "$(dirname -- "$TARBALL")" && pwd)/$base"

IDENTITY="${MADS_MAC_IDENTITY:-}"
NOTARY=""
if [ -n "${APPLE_API_KEY:-}" ] && [ -n "${APPLE_API_KEY_ID:-}" ] && [ -n "${APPLE_API_ISSUER:-}" ]; then
    NOTARY=api
elif [ -n "${APPLE_ID:-}" ] && [ -n "${APPLE_APP_SPECIFIC_PASSWORD:-}" ] && [ -n "${APPLE_TEAM_ID:-}" ]; then
    NOTARY=appleid
fi
if [ -z "$IDENTITY" ]; then
    log "SKIPPED: no MADS_MAC_IDENTITY, so nothing is signed with a Developer ID; ad-hoc signing only (this build will not pass Gatekeeper on another Mac)"
    [ -z "$NOTARY" ] || log "SKIPPED: notarization needs a Developer ID identity"
    NOTARY=""
elif [ -z "$NOTARY" ]; then
    log "SKIPPED: no APPLE_API_KEY* or APPLE_ID* credentials, so signed but not notarized"
fi

STAGE="$ROOT/dist/app-services"
rm -rf "$STAGE" "$ROOT/dist/app"
mkdir -p "$STAGE"
tar -xzf "$TARBALL" -C "$STAGE"
[ -f "$STAGE/bin/mads" ] && [ -f "$STAGE/VERSION.json" ] || die "$base does not hold bin/mads and VERSION.json"

# ---- the Go programs ----
# Signed before the tarball is repacked and before the app copies them, so
# the CLI path (a tarball a browser downloaded gets quarantined) and the app
# carry the same signed bytes. No entitlements: Go needs none.
if [ -n "$IDENTITY" ]; then
    log "signing bin/* with the hardened runtime and a timestamp"
    for f in "$STAGE"/bin/*; do
        codesign --force --options runtime --timestamp --sign "$IDENTITY" "$f"
    done
else
    for f in "$STAGE"/bin/*; do codesign --force --sign - "$f"; done
fi
for f in "$STAGE"/bin/*; do codesign --verify --strict "$f" || die "$f does not verify after signing"; done

notary() { # notary <notarytool subcommand and args>: with the credentials appended
    case "$NOTARY" in
        api) set -- "$@" --key "$APPLE_API_KEY" --key-id "$APPLE_API_KEY_ID" --issuer "$APPLE_API_ISSUER" ;;
        *) set -- "$@" --apple-id "$APPLE_ID" --password "$APPLE_APP_SPECIFIC_PASSWORD" --team-id "$APPLE_TEAM_ID" ;;
    esac
    xcrun notarytool "$@"
}
BIN_SUBMISSION=""
if [ -n "$NOTARY" ]; then
    # A bare Mach-O can't be stapled; Gatekeeper finds its ticket online.
    # Submitted now and collected after the app is built, so Apple works on
    # it while electron-builder packages, signs and notarizes the app.
    log "submitting bin/* for notarization (collected after the app)"
    NZ="$(mktemp -d)"
    ditto -c -k --keepParent "$STAGE/bin" "$NZ/bin.zip"
    res="$(notary submit "$NZ/bin.zip" --output-format json 2>&1)" || { printf '%s\n' "$res" >&2; apple_explain "$res" >&2 || true; die "notarytool submit failed"; }
    BIN_SUBMISSION="$(printf '%s' "$res" | sed -n 's/.*"id" *: *"\([0-9a-f-]*\)".*/\1/p' | head -n 1)"
    [ -n "$BIN_SUBMISSION" ] || { printf '%s\n' "$res" >&2; die "notarytool gave no submission id"; }
    log "bin/* submission $BIN_SUBMISSION"
    rm -rf "$NZ"
fi

# Signing appends to each Mach-O; the build info the version check reads
# must survive it.
go run ./tools/release versionjson -expect "$version" -o "$STAGE/VERSION.check.json" "$STAGE/bin"
cmp "$STAGE/VERSION.json" "$STAGE/VERSION.check.json" || die "VERSION.json differs after signing"
rm -f "$STAGE/VERSION.check.json"

# Same entry times as build-release.sh: the commit's.
log "repacking $base"
rm -f "$OUT"/mads-services_*_darwin_"$arch".tar.gz "$OUT"/mads-app_*_darwin_"$arch".*
go run ./tools/release pack -mtime "$(git log -1 --format=%ct)" -o "$OUT/$base" "$STAGE"

# ---- the app ----
set -- --publish never
if [ -n "$IDENTITY" ]; then
    # electron-builder finds the identity in the keychain (the temporary one
    # scripts/mac-keychain.sh made, or the login keychain on a developer's Mac).
    [ -n "$NOTARY" ] || set -- "$@" -c.mac.notarize=false
else
    set -- "$@" -c.mac.identity=- -c.mac.hardenedRuntime=false -c.mac.notarize=false
fi
log "packaging $version ($arch)"
# The tag's v goes: electron-builder wants plain semver for the package version.
# Its output is kept as well as shown, so a notarization refusal that is an
# Apple account problem (an unsigned agreement, a revoked password) gets a
# plain explanation after the build's own error.
EB="$(mktemp -d)"
{ MADS_APP_ARCH="$arch" npm --prefix ui run dist:mac -- "$flag" "-c.extraMetadata.version=${version#v}" "$@"; echo $? > "$EB/rc"; } 2>&1 | tee "$EB/out"
if [ "$(cat "$EB/rc" 2>/dev/null || echo 1)" != 0 ]; then
    apple_explain "$(cat "$EB/out")" >&2 || true
    die "electron-builder failed"
fi
rm -rf "$EB"

app="$(ls -d "$ROOT"/dist/app/mac*/mads.app 2>/dev/null | head -n 1)"
[ -n "$app" ] || die "no mads.app under dist/app/mac*"

# A module main needs but the asar lacks only fails at runtime.
node scripts/check-app-modules.mjs "$app/Contents/Resources/app.asar" || die "the packed app is missing modules"

# ---- checks ----
codesign --verify --deep --strict --verbose=2 "$app" || die "the app does not verify"
for f in "$STAGE"/bin/*; do
    cmp "$f" "$app/Contents/Resources/services/bin/$(basename "$f")" \
        || die "$(basename "$f") in the app is not the signed program from the tarball"
done
if [ -n "$IDENTITY" ]; then
    for f in "$app" "$app/Contents/Resources/services/bin/mads"; do
        codesign -dvv "$f" 2>&1 | grep -q 'flags=0x[0-9a-f]*(.*runtime' || die "$f lacks the hardened runtime"
        codesign -dvv "$f" 2>&1 | grep -q '^Timestamp=' || die "$f has no secure timestamp"
    done
    log "signed and verified: $(codesign -dvv "$app" 2>&1 | grep '^Authority=Developer ID Application' | head -n 1)"
else
    log "ad-hoc signed; verified with codesign --deep --strict only"
fi
if [ -n "$NOTARY" ]; then
    xcrun stapler validate "$app" || die "the app has no stapled notarization ticket"
    spctl -a -vv -t exec "$app" || die "Gatekeeper rejects the app"
else
    log "SKIPPED: stapler and spctl checks (no notarization)"
fi

if [ -n "$BIN_SUBMISSION" ]; then
    log "waiting for bin/* notarization ($BIN_SUBMISSION)"
    res="$(notary wait "$BIN_SUBMISSION" --timeout 45m 2>&1)" || true
    printf '%s\n' "$res" >&2
    apple_explain "$res" >&2 || true
    if ! printf '%s\n' "$res" | grep -q 'status: Accepted'; then
        notary log "$BIN_SUBMISSION" >&2 || true
        die "notarization of bin/* was not accepted"
    fi
fi

for ext in dmg zip; do
    f="$ROOT/dist/app/mads-app_${version#v}_darwin_${arch}.$ext"
    [ -f "$f" ] || die "electron-builder did not write $f"
    cp "$f" "$OUT/mads-app_${version}_darwin_${arch}.$ext"
done
log "wrote $OUT"
ls -l "$OUT" >&2
