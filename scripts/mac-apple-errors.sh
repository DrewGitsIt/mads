# mac-apple-errors.sh is sourced (not run) by mac-credentials-check.sh and
# build-app-mac.sh. apple_explain TEXT prints a "what to do" for the Apple
# account failures notarytool reports as bare HTTP errors, and returns 0 if it
# recognized one, 1 if not. Matching is case-insensitive and deliberately
# conservative: a bare "403" is not matched.
#
# Sources for the strings:
#   403 "A required agreement is missing or has expired. This request requires an
#        in-effect agreement that has not been signed or has expired." :
#        https://developer.apple.com/forums/thread/758613 and /thread/790206
#        (an Apple DTS answer); seen from both `notarytool history` and `submit`.
#   401 "Invalid credentials. Username or password is incorrect. Use the
#        app-specific password generated at appleid.apple.com." (also "Invalid
#        session"): https://developer.apple.com/forums/thread/769882 and /759142.
#   A lapsed membership is not known to have its own notarytool string: forum
#   reports show the same 403 agreement text (the "Your Apple Developer Program
#   membership has expired" wording is from web banners), so the first message
#   covers both, plus a conservative match on membership wording in case it
#   ever appears in notarytool output.
apple_explain() {
    _ae_text="$*"
    if printf '%s' "$_ae_text" | grep -Eiq 'required agreement is missing|agreement .*(has expired|not been signed)|in-effect agreement'; then
        printf '        %s\n' \
            "Apple refused with 403 (a required agreement is missing or expired). This is an Apple account problem, not the build:" \
            "the Account Holder must sign in at developer.apple.com (and App Store Connect > Business) and accept the updated Program License Agreement," \
            "or renew the Apple Developer Program membership if it lapsed. Then re-run; if it persists after accepting, open Xcode once, or contact Apple Developer Support."
        return 0
    fi
    if printf '%s' "$_ae_text" | grep -Eiq 'membership.*(expired|lapsed|inactive|not active)|(expired|lapsed|inactive).*membership'; then
        printf '        %s\n' \
            "Apple says the Developer Program membership is not active: the Account Holder must renew it at developer.apple.com > Account > Membership, then re-run."
        return 0
    fi
    if printf '%s' "$_ae_text" | grep -Eiq 'status code: 401|invalid credentials|invalid session|username or password is incorrect'; then
        printf '        %s\n' \
            "Apple rejected the credentials (401). For APPLE_ID, APPLE_APP_SPECIFIC_PASSWORD must be an app-specific password (not the Apple ID password)," \
            "and changing the Apple ID password revokes ALL app-specific passwords: make a new one at appleid.apple.com > Sign-In and Security, then" \
            "update the secret with 'gh secret set APPLE_APP_SPECIFIC_PASSWORD --env release'. For an API key, check it was not revoked and the key ID and issuer match."
        return 0
    fi
    return 1
}
