//go:build !updatetest

package update

import "crypto/ed25519"

// extraTrustedKeys is none: a release binary trusts only the keys embedded
// from keys/. (The updatetest build tag swaps in keys_testtag.go.)
func extraTrustedKeys() ([]ed25519.PublicKey, error) { return nil, nil }
