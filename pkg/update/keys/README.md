# Trusted release public keys

Put the release public key(s) here as `*.pem` files: PKIX, PEM type
`PUBLIC KEY`, Ed25519. `pkg/update` embeds every `.pem` in this directory
and trusts a manifest signed by any one of them.

Several keys may be here at once. To rotate: add the new key and ship a
release, sign with the new key from then on, and delete the old key in a
later release once nobody is expected to update from an older build.

There is no real key yet, so nothing verifies and updates fail closed.

Make a key pair (keep `release.key` secret; it goes in the `release`
environment's `MADS_RELEASE_SIGNING_KEY` secret as base64 of the PEM):

    openssl genpkey -algorithm ed25519 -out release.key
    openssl pkey -in release.key -pubout -out pkg/update/keys/release-2026.pem
