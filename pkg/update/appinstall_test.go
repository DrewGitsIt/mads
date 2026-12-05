package update

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestInstallAppImage(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "mads.AppImage")
	src := filepath.Join(t.TempDir(), "new")
	oldB, newB := []byte("old app"), []byte("the new app")
	if err := os.WriteFile(dest, oldB, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(src, newB, 0o600); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(newB)
	want := hex.EncodeToString(sum[:])

	// A wrong checksum touches nothing.
	if err := InstallAppImage(src, dest, "00"+want[2:]); !errors.Is(err, ErrAppDamaged) {
		t.Fatalf("bad sum: %v", err)
	}
	if b, _ := os.ReadFile(dest); !bytes.Equal(b, oldB) {
		t.Fatal("dest changed on a bad checksum")
	}

	if err := InstallAppImage(src, dest, want); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest); !bytes.Equal(b, newB) {
		t.Errorf("dest = %q", b)
	}
	if b, _ := os.ReadFile(dest + ".previous"); !bytes.Equal(b, oldB) {
		t.Errorf("previous = %q", b)
	}
	if fi, _ := os.Stat(dest); fi.Mode().Perm() != 0o755 {
		t.Errorf("mode = %v", fi.Mode())
	}
	// Nothing else is left beside it.
	ents, _ := os.ReadDir(dir)
	if len(ents) != 2 {
		t.Errorf("%d entries in the app folder, want the app and its .previous", len(ents))
	}
}

func TestInstallAppImageKeepsOnePrevious(t *testing.T) {
	dir := t.TempDir()
	dest := filepath.Join(dir, "a.AppImage")
	src := filepath.Join(t.TempDir(), "n")
	_ = os.WriteFile(dest, []byte("v2"), 0o755)
	_ = os.WriteFile(dest+".previous", []byte("v1"), 0o755)
	_ = os.WriteFile(src, []byte("v3"), 0o600)
	sum := sha256.Sum256([]byte("v3"))
	if err := InstallAppImage(src, dest, hex.EncodeToString(sum[:])); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dest + ".previous"); string(b) != "v2" {
		t.Errorf("previous = %q, want v2", b)
	}
}
