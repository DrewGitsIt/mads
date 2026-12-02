#!/bin/sh
# sign-release.sh signs OUTDIR/manifest.json into OUTDIR/manifest.json.sig
# (docs/RELEASES-DESIGN.md, R2 and decision 14): a raw Ed25519 signature
# over the manifest's exact bytes, which is what `openssl pkeyutl -sign
# -rawin` writes and pkg/update.Verify checks. It then verifies the result
# against the trusted public keys, so a wrong key fails here and not on a
# user's machine.
#
#   sh scripts/sign-release.sh OUTDIR
#
# The private key comes from one of:
#   MADS_RELEASE_SIGNING_KEY        base64 of the PEM file (the secret's form)
#   MADS_RELEASE_SIGNING_KEY_FILE   path to the PEM file
# MADS_RELEASE_PUBLIC_KEYS (a PEM file path) replaces the keys built into
# pkg/update/keys for the check; the dry run and the manual workflow use it
# with a throwaway key.
set -eu

ROOT="$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd)"

die() { printf 'sign-release: %s\n' "$*" >&2; exit 1; }

[ $# -eq 1 ] || die "usage: sign-release.sh OUTDIR"
OUT="$1"
[ -f "$OUT/manifest.json" ] || die "$OUT/manifest.json not found"

umask 077
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT INT TERM

if [ -n "${MADS_RELEASE_SIGNING_KEY:-}" ]; then
    # base64 -d on GNU, -D on older macOS; try both without echoing anything.
    printf '%s' "$MADS_RELEASE_SIGNING_KEY" | { base64 -d 2>/dev/null || base64 -D 2>/dev/null; } >"$TMP/key.pem" \
        || die "MADS_RELEASE_SIGNING_KEY is not valid base64"
elif [ -n "${MADS_RELEASE_SIGNING_KEY_FILE:-}" ]; then
    [ -f "$MADS_RELEASE_SIGNING_KEY_FILE" ] || die "MADS_RELEASE_SIGNING_KEY_FILE does not exist"
    cp "$MADS_RELEASE_SIGNING_KEY_FILE" "$TMP/key.pem"
else
    die "set MADS_RELEASE_SIGNING_KEY (base64 of the PEM) or MADS_RELEASE_SIGNING_KEY_FILE"
fi

openssl pkeyutl -sign -rawin -inkey "$TMP/key.pem" -in "$OUT/manifest.json" -out "$OUT/manifest.json.sig" \
    || die "signing failed (is the key an Ed25519 PEM?)"

cd "$ROOT"
set -- -artifacts "$OUT"
[ -z "${MADS_RELEASE_PUBLIC_KEYS:-}" ] || set -- -keys "$MADS_RELEASE_PUBLIC_KEYS" "$@"
if ! go run ./tools/release verify "$@" "$OUT/manifest.json" "$OUT/manifest.json.sig"; then
    rm -f "$OUT/manifest.json.sig" # never leave a signature that doesn't verify
    die "the signature does not verify against the trusted keys"
fi
