//go:build !updatetest

package update_test

import (
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"

	"github.com/drewkidwell/mads/pkg/update"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
)

// A release build must trust only its embedded keys, whatever the
// environment says: MADS_UPDATE_TEST_KEYS is read only under -tags updatetest.
func TestReleaseBuildIgnoresTestKeysEnv(t *testing.T) {
	embedded, err := update.TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.MarshalPKIXPublicKey(updatetest.Key(t))
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "extra.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MADS_UPDATE_TEST_KEYS", path)
	got, err := update.TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(embedded) {
		t.Fatalf("update.TrustedKeys() = %d keys with MADS_UPDATE_TEST_KEYS set, want the %d embedded ones", len(got), len(embedded))
	}
}
