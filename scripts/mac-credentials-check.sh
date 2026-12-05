#!/bin/sh
# mac-credentials-check.sh checks the macOS signing and notarization secrets
# one at a time before a release builds anything with them
# (docs/RELEASES-DESIGN.md, R2c). It runs on a macOS runner in the release
# workflow's mac-credentials job and reports every check, then fails if any
# did, so one run says everything that is wrong.
#
#   MAC_CERT_P12_BASE64, MAC_CERT_PASSWORD               the Developer ID certificate
#   APPLE_ID, APPLE_APP_SPECIFIC_PASSWORD, APPLE_TEAM_ID  notarization, Apple ID route, or
#   APPLE_API_KEY_P8, APPLE_API_KEY_ID, APPLE_API_ISSUER  notarization, API key route
#
# It prints only what is not secret: the certificate's name, team and expiry,
# which notarization route is set, and the notary's answers. With no
# certificate at all it says so and passes (a repository that doesn't sign).
set -u

failed=0
say() { printf '%s\n' "$*"; }
ok() { say "  PASS  $*"; }
bad() { say "  FAIL  $*"; failed=1; }
skip() { say "  SKIP  $*"; }
warn() { say "  WARN  $*"; }

# Days of notice before the Developer ID certificate's expiry becomes a warning.
WARN_DAYS="${MADS_CREDCHECK_WARN_DAYS:-60}"

. "$(dirname -- "$0")/mac-apple-errors.sh"

# b64decode reads base64 on stdin: macOS's base64 takes -D (newer ones -d too),
# GNU's only -d.
b64decode() { base64 -D 2>/dev/null || base64 -d; }

work="$(mktemp -d "${RUNNER_TEMP:-/tmp}/mads-credcheck.XXXXXX")"
kc="$work/check.keychain-db"
orig_list=""
cleanup() {
    # Put the user keychain search list back as it was, then drop ours.
    [ -z "$orig_list" ] || eval "security list-keychains -d user -s $orig_list" 2>/dev/null
    security delete-keychain "$kc" 2>/dev/null
    rm -rf "$work"
}
trap cleanup EXIT

say "1. The Developer ID certificate (MAC_CERT_P12_BASE64, MAC_CERT_PASSWORD)"
identity=""
cert_team=""
if [ -z "${MAC_CERT_P12_BASE64:-}" ]; then
    skip "no MAC_CERT_P12_BASE64: releases will be ad-hoc signed and not notarized"
    say "nothing to check"
    exit 0
fi
if ! printf '%s' "$MAC_CERT_P12_BASE64" | b64decode > "$work/cert.p12" 2>/dev/null || [ ! -s "$work/cert.p12" ]; then
    bad "MAC_CERT_P12_BASE64 is not base64 (make it with: base64 -i cert.p12)"
elif [ -z "${MAC_CERT_PASSWORD:-}" ]; then
    bad "MAC_CERT_PASSWORD is empty"
else
    pw="$(openssl rand -hex 24)"
    security create-keychain -p "$pw" "$kc" >/dev/null 2>&1
    security unlock-keychain -p "$pw" "$kc" >/dev/null 2>&1
    if ! out="$(security import "$work/cert.p12" -P "$MAC_CERT_PASSWORD" -A -t cert -f pkcs12 -k "$kc" 2>&1)"; then
        bad "the certificate didn't import: a wrong MAC_CERT_PASSWORD, or not a .p12 ($out)"
    else
        security set-key-partition-list -S apple-tool:,apple:,codesign: -s -k "$pw" "$kc" >/dev/null 2>&1
        # codesign finds identities only in keychains on the search list, as
        # mac-keychain.sh arranges for the build; keep the others searchable.
        orig_list="$(security list-keychains -d user | tr '\n' ' ')"
        eval "security list-keychains -d user -s \"$kc\" $orig_list"
        ids="$(security find-identity -v -p codesigning "$kc")"
        identity="$(printf '%s\n' "$ids" | sed -n 's/.*"\(Developer ID Application: .*\)"$/\1/p' | head -n 1)"
        if [ -z "$identity" ]; then
            names="$(printf '%s\n' "$ids" | sed -n 's/.*"\(.*\)"$/\1/p' | tr '\n' ';')"
            bad "no 'Developer ID Application' identity with its private key in the .p12 (found: ${names:-none}); export the certificate together with its key"
        else
            cert_team="$(printf '%s' "$identity" | sed -n 's/.*(\([A-Z0-9]\{10\}\))$/\1/p')"
            certpem="$(security find-certificate -c "$identity" -p "$kc")"
            end="$(printf '%s\n' "$certpem" | openssl x509 -noout -enddate 2>/dev/null | sed 's/notAfter=//')"
            renew="renew at developer.apple.com > Certificates > Developer ID Application, then re-export the .p12 and update MAC_CERT_P12_BASE64/MAC_CERT_PASSWORD with: gh secret set --env release"
            if ! printf '%s\n' "$certpem" | openssl x509 -noout -checkend 0 >/dev/null 2>&1; then
                bad "the Developer ID certificate expired on ${end:-?}; $renew"
            else
                ok "identity: $identity (team ${cert_team:-?}, expires ${end:-?})"
                if ! printf '%s\n' "$certpem" | openssl x509 -noout -checkend $((WARN_DAYS * 86400)) >/dev/null 2>&1; then
                    msg="The Developer ID certificate expires on ${end:-?}, within $WARN_DAYS days; $renew"
                    warn "$msg"
                    say "::warning title=Developer ID certificate expires soon::$msg"
                fi
            fi
        fi
    fi
fi

say "2. Signing with it (hardened runtime, Apple's timestamp server)"
signed=0
if [ -z "$identity" ]; then
    skip "no usable identity"
else
    printf 'int main(void){return 0;}\n' > "$work/t.c"
    if ! cc -o "$work/mads-credcheck" "$work/t.c" 2>"$work/cc.err"; then
        bad "couldn't build a test binary: $(cat "$work/cc.err")"
    elif ! out="$(codesign --force --options runtime --timestamp --keychain "$kc" --sign "$identity" "$work/mads-credcheck" 2>&1)"; then
        bad "codesign failed: $out"
    elif ! out="$(codesign --verify --strict --verbose=2 "$work/mads-credcheck" 2>&1)"; then
        bad "the signature doesn't verify: $out"
    else
        signed=1
        ok "signed and verified a test binary"
    fi
fi

say "3. The notarization credentials"
route=""
api_n=0
for v in APPLE_API_KEY_P8 APPLE_API_KEY_ID APPLE_API_ISSUER; do eval "[ -n \"\${$v:-}\" ]" && api_n=$((api_n + 1)); done
id_n=0
for v in APPLE_ID APPLE_APP_SPECIFIC_PASSWORD APPLE_TEAM_ID; do eval "[ -n \"\${$v:-}\" ]" && id_n=$((id_n + 1)); done
if [ "$api_n" -eq 3 ]; then
    route=api
    printf '%s\n' "$APPLE_API_KEY_P8" > "$work/AuthKey.p8"
    set -- --key "$work/AuthKey.p8" --key-id "$APPLE_API_KEY_ID" --issuer "$APPLE_API_ISSUER"
    say "  route: API key (APPLE_API_KEY_P8, APPLE_API_KEY_ID, APPLE_API_ISSUER); this is the one the build will use"
    [ "$id_n" -eq 0 ] || say "  note: APPLE_ID secrets are set too; the build uses the API key while all three APPLE_API_* are set"
elif [ "$id_n" -eq 3 ]; then
    route=appleid
    set -- --apple-id "$APPLE_ID" --password "$APPLE_APP_SPECIFIC_PASSWORD" --team-id "$APPLE_TEAM_ID"
    say "  route: Apple ID (APPLE_ID, APPLE_APP_SPECIFIC_PASSWORD, APPLE_TEAM_ID)"
    [ "$api_n" -eq 0 ] || say "  note: some APPLE_API_* secrets are set but not all three; they are ignored"
else
    bad "no complete set: $api_n of APPLE_API_KEY_P8/APPLE_API_KEY_ID/APPLE_API_ISSUER and $id_n of APPLE_ID/APPLE_APP_SPECIFIC_PASSWORD/APPLE_TEAM_ID are set"
fi
if [ -n "$route" ]; then
    if out="$(xcrun notarytool history "$@" 2>&1)"; then
        ok "the notary service accepts these credentials"
    else
        bad "the notary service refused these credentials: $(printf '%s' "$out" | tail -n 3 | tr '\n' ' ')"
        apple_explain "$out" || true
        if [ "$route" = api ]; then
            say "        An individual API key has no issuer ID, and electron-builder's notarization requires one."
            say "        With an individual membership, delete the three APPLE_API_* secrets and set APPLE_ID,"
            say "        APPLE_APP_SPECIFIC_PASSWORD (appleid.apple.com > Sign-In and Security > App-Specific Passwords)"
            say "        and APPLE_TEAM_ID (developer.apple.com > Account > Membership details) instead."
        fi
        route=""
    fi
fi
if [ "$route" = appleid ] && [ -n "$cert_team" ] && [ "$APPLE_TEAM_ID" != "$cert_team" ]; then
    bad "APPLE_TEAM_ID is not the certificate's team ($cert_team)"
    route=""
fi

# Together: the certificate and the notary are proven against each other by
# the real build's notarization, which prints Apple's log when it refuses.
# A test submission here cost 1-20+ minutes on every release (Drew,
# 2026-12-04), so set MADS_CREDCHECK_NOTARIZE=1 only to debug the pairing.
if [ "${MADS_CREDCHECK_NOTARIZE:-}" = 1 ]; then
say "4. Together: notarize the test binary signed in step 2"
if [ "$signed" -ne 1 ] || [ -z "$route" ]; then
    skip "needs steps 1-3 to pass"
else
    ditto -c -k --keepParent "$work/mads-credcheck" "$work/credcheck.zip"
    out="$(xcrun notarytool submit "$work/credcheck.zip" "$@" --wait --timeout 20m 2>&1)"
    if printf '%s\n' "$out" | grep -q 'status: Accepted'; then
        ok "Apple notarized a binary signed with this certificate, using these credentials"
    else
        bad "notarization was not accepted: $(printf '%s' "$out" | tail -n 4 | tr '\n' ' ')"
        apple_explain "$out" || true
        sid="$(printf '%s\n' "$out" | sed -n 's/^ *id: \([0-9a-f-]*\)$/\1/p' | head -n 1)"
        [ -z "$sid" ] || xcrun notarytool log "$sid" "$@" 2>&1 | head -n 40
    fi
fi

fi

if [ "$failed" -ne 0 ]; then
    say "mac-credentials: some checks failed (above); fix the secrets in the release environment and re-run this job"
    exit 1
fi
say "mac-credentials: all checks passed"
