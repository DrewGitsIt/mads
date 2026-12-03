//go:build updatetest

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

func TestTestTagTrustsTestKeysEnv(t *testing.T) {
	embedded, err := update.TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	key := updatetest.Key(t)
	der, err := x509.MarshalPKIXPublicKey(key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "extra.pem")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(update.TestKeysEnv, path)
	got, err := update.TrustedKeys()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(embedded)+1 || !got[len(got)-1].Equal(key) {
		t.Fatalf("update.TrustedKeys() = %d keys, want the %d embedded plus the test key", len(got), len(embedded))
	}
	t.Setenv(update.TestKeysEnv, filepath.Join(t.TempDir(), "missing.pem"))
	if _, err := update.TrustedKeys(); err == nil {
		t.Error("a missing key file was ignored")
	}
}
