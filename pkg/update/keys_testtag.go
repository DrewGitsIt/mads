//go:build updatetest

package update

import (
	"crypto/ed25519"
	"fmt"
	"os"
)

// TestKeysEnv names a PEM file of extra trusted public keys. Honored only
// in a binary built with -tags updatetest, which no release build uses
// (scripts/release-gate.sh checks that no release binary carries the name).
const TestKeysEnv = "MADS_UPDATE_TEST_KEYS"

// extraTrustedKeys reads the keys from the file $MADS_UPDATE_TEST_KEYS names,
// so an end-to-end test can run the real Update Service against a release it
// signed itself.
func extraTrustedKeys() ([]ed25519.PublicKey, error) {
	path := os.Getenv(TestKeysEnv)
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", TestKeysEnv, err)
	}
	ks, err := ParsePublicKeys(b)
	if err != nil {
		return nil, fmt.Errorf("%s: %s: %w", TestKeysEnv, path, err)
	}
	return ks, nil
}
