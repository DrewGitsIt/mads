#!/bin/sh
# mac-keychain.sh prepares a macOS CI runner for signing (docs/RELEASES-DESIGN.md,
# R2c), from secrets passed in the environment:
#
#   sh scripts/mac-keychain.sh setup      import the Developer ID certificate into a
#                                         throwaway keychain; write the notarization key file
#   sh scripts/mac-keychain.sh teardown   delete them
#
#   MAC_CERT_P12_BASE64, MAC_CERT_PASSWORD     the Developer ID Application certificate (.p12, base64)
#   APPLE_API_KEY_P8, APPLE_API_KEY_ID, APPLE_API_ISSUER   or
#   APPLE_ID, APPLE_APP_SPECIFIC_PASSWORD, APPLE_TEAM_ID   the notarization credentials
#
# It exports MADS_MAC_IDENTITY, CSC_KEYCHAIN and, for the API key, APPLE_API_KEY
# (a file path) through $GITHUB_ENV for the later steps. With no certificate it
# says so and does nothing, so a dry run or a fork builds ad hoc.
set -eu

KC="${RUNNER_TEMP:-/tmp}/mads-signing.keychain-db"
log() { printf 'mac-keychain: %s\n' "$*" >&2; }
genv() { if [ -n "${GITHUB_ENV:-}" ]; then printf '%s=%s\n' "$1" "$2" >> "$GITHUB_ENV"; else printf 'export %s=%s\n' "$1" "$2"; fi; }

case "${1:-}" in
setup)
    if [ -z "${MAC_CERT_P12_BASE64:-}" ]; then
        log "SKIPPED: no MAC_CERT_P12_BASE64; the macOS build will be ad-hoc signed and not notarized"
        exit 0
    fi
    [ -n "${MAC_CERT_PASSWORD:-}" ] || { log "MAC_CERT_P12_BASE64 is set but MAC_CERT_PASSWORD is not"; exit 1; }
    pw="$(openssl rand -hex 24)"
    printf '%s' "$MAC_CERT_P12_BASE64" | base64 -D > "${RUNNER_TEMP:-/tmp}/mads-cert.p12"
    security create-keychain -p "$pw" "$KC"
    security set-keychain-settings -lut 21600 "$KC"
    security unlock-keychain -p "$pw" "$KC"
    security import "${RUNNER_TEMP:-/tmp}/mads-cert.p12" -P "$MAC_CERT_PASSWORD" -A -t cert -f pkcs12 -k "$KC"
    rm -f "${RUNNER_TEMP:-/tmp}/mads-cert.p12"
    security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$pw" "$KC" >/dev/null
    # Keep the login keychain searchable next to ours.
    security list-keychains -d user -s "$KC" $(security list-keychains -d user | tr -d '"')
    name="$(security find-identity -v -p codesigning "$KC" | sed -n 's/.*"\(Developer ID Application: .*\)"$/\1/p' | head -n 1)"
    [ -n "$name" ] || { log "the certificate holds no Developer ID Application identity"; exit 1; }
    log "imported: $name"
    genv MADS_MAC_IDENTITY "$name"
    genv CSC_KEYCHAIN "$KC"
    if [ -n "${APPLE_API_KEY_P8:-}" ]; then
        key="${RUNNER_TEMP:-/tmp}/AuthKey_${APPLE_API_KEY_ID:-key}.p8"
        printf '%s\n' "$APPLE_API_KEY_P8" > "$key"
        chmod 600 "$key"
        genv APPLE_API_KEY "$key"
    fi
    ;;
teardown)
    security delete-keychain "$KC" 2>/dev/null || true
    rm -f "${RUNNER_TEMP:-/tmp}"/mads-cert.p12 "${RUNNER_TEMP:-/tmp}"/AuthKey_*.p8
    ;;
*) echo "usage: mac-keychain.sh setup|teardown" >&2; exit 2 ;;
esac
