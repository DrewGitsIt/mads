#!/bin/sh
# Tests scripts/mac-credentials-check.sh and scripts/mac-apple-errors.sh on any
# OS: security, xcrun, codesign, cc and ditto are fakes on PATH; the
# certificates are real (made with openssl, one of them already expired).
#
#   sh scripts/mac-credentials-check_test.sh
set -u

here="$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fails=0
t() { printf '%s\n' "--- $*"; }
fail() { printf 'FAIL: %s\n' "$*"; fails=$((fails + 1)); }

# ---- fake tools ----
bin="$tmp/bin"
mkdir "$bin"
for c in codesign ditto; do printf '#!/bin/sh\nexit 0\n' > "$bin/$c"; done
cat > "$bin/cc" <<'EOF'
#!/bin/sh
while [ $# -gt 0 ]; do [ "$1" = -o ] && : > "$2"; shift; done
exit 0
EOF
cat > "$bin/security" <<'EOF'
#!/bin/sh
case "$1" in
    find-identity) printf '  1) ABCDEF "Developer ID Application: Test Co (ABCDE12345)"\n     1 valid identities found\n' ;;
    find-certificate) cat "$FAKE_CERT" ;;
    list-keychains) : ;;
esac
exit 0
EOF
cat > "$bin/xcrun" <<'EOF'
#!/bin/sh
if [ -n "${FAKE_NOTARY_OUT:-}" ]; then printf '%s\n' "$FAKE_NOTARY_OUT"; exit 1; fi
exit 0
EOF
chmod +x "$bin"/*

# ---- real certificates ----
mkcert() { # mkcert NAME DAYS
    openssl req -x509 -newkey rsa:2048 -nodes -keyout "$tmp/$1.key" -out "$tmp/$1.pem" \
        -days "$2" -subj "/CN=Developer ID Application: Test Co (ABCDE12345)" 2>/dev/null
}
mkcert valid 400
mkcert soon 30
# Already expired: openssl req can't backdate, openssl ca can.
mkdir "$tmp/ca"
: > "$tmp/ca/index.txt"
echo 01 > "$tmp/ca/serial"
cat > "$tmp/ca/ca.cnf" <<EOF
[ca]
default_ca = c
[c]
dir = $tmp/ca
database = \$dir/index.txt
new_certs_dir = \$dir
serial = \$dir/serial
default_md = sha256
policy = p
unique_subject = no
[p]
commonName = supplied
EOF
openssl req -new -key "$tmp/soon.key" -subj "/CN=Developer ID Application: Test Co (ABCDE12345)" -out "$tmp/old.csr" 2>/dev/null
openssl ca -batch -config "$tmp/ca/ca.cnf" -selfsign -keyfile "$tmp/soon.key" -in "$tmp/old.csr" \
    -startdate 20230101000000Z -enddate 20240101000000Z -out "$tmp/expired.pem" 2>/dev/null
[ -s "$tmp/expired.pem" ] || { echo "could not make an expired certificate"; exit 2; }

run() { # run CERTNAME [notary-output]: output in $tmp/out, status in $rc
    printf 'dummy' | base64 > "$tmp/p12b64"
    MAC_CERT_P12_BASE64="$(cat "$tmp/p12b64")" MAC_CERT_PASSWORD=x \
        APPLE_ID=a@example.com APPLE_APP_SPECIFIC_PASSWORD=p APPLE_TEAM_ID=ABCDE12345 \
        APPLE_API_KEY_P8= APPLE_API_KEY_ID= APPLE_API_ISSUER= \
        FAKE_CERT="$tmp/$1.pem" FAKE_NOTARY_OUT="${2:-}" RUNNER_TEMP="$tmp" PATH="$bin:$PATH" \
        sh "$here/mac-credentials-check.sh" > "$tmp/out" 2>&1
    rc=$?
}
has() { grep -q -- "$1" "$tmp/out" || { fail "$2: no '$1' in output"; sed 's/^/    | /' "$tmp/out"; }; }
hasnt() { ! grep -q -- "$1" "$tmp/out" || { fail "$2: unexpected '$1' in output"; sed 's/^/    | /' "$tmp/out"; }; }

t "certificate valid for 400 days passes with no warning"
run valid
[ "$rc" = 0 ] || fail "valid: rc=$rc"
has "PASS  identity: Developer ID Application" valid
hasnt "WARN" valid
hasnt "::warning" valid

t "certificate expiring in 30 days warns and still passes"
run soon
[ "$rc" = 0 ] || fail "soon: rc=$rc"
has "  WARN  The Developer ID certificate expires on" soon
has "^::warning title=Developer ID certificate expires soon::" soon
has "gh secret set --env release" soon

t "an expired certificate fails"
run expired
[ "$rc" = 1 ] || fail "expired: rc=$rc"
has "FAIL  the Developer ID certificate expired on" expired
hasnt "PASS  identity" expired

t "403 agreement text is explained"
run valid "Error: HTTP status code: 403. A required agreement is missing or has expired. This request requires an in-effect agreement that has not been signed or has expired."
[ "$rc" = 1 ] || fail "403: rc=$rc"
has "accept the updated Program License Agreement" 403

t "401 is explained as a bad or revoked app-specific password"
run valid "Error: HTTP status code: 401. Invalid credentials. Username or password is incorrect. Use the app-specific password generated at appleid.apple.com."
[ "$rc" = 1 ] || fail "401: rc=$rc"
has "revokes ALL app-specific passwords" 401

t "an unrecognized notary failure gets no explanation"
run valid "Error: something else entirely"
[ "$rc" = 1 ] || fail "other: rc=$rc"
hasnt "Apple account problem" other
hasnt "app-specific" other

t "apple_explain directly: membership wording, and a bare 403 is not matched"
. "$here/mac-apple-errors.sh"
apple_explain "Your Apple Developer Program membership has expired" > "$tmp/out" || fail "membership not matched"
has "renew it" membership
if apple_explain "HTTP status code: 403. Forbidden" > "$tmp/out"; then fail "bare 403 matched"; fi

if [ "$fails" -ne 0 ]; then printf '%s test failure(s)\n' "$fails"; exit 1; fi
echo "all mac-credentials tests passed"
