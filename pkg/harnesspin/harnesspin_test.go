package harnesspin

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSetLookupClear(t *testing.T) {
	home := t.TempDir()
	if got := Lookup(home, "goose"); got != "" {
		t.Fatalf("no file: Lookup = %q", got)
	}
	if err := Set(home, "goose", "/usr/lib/goose/resources/bin/goose"); err != nil {
		t.Fatal(err)
	}
	if err := Set(home, "codex", "/home/u/.local/bin/codex"); err != nil {
		t.Fatal(err)
	}
	if got := Lookup(home, "goose"); got != "/usr/lib/goose/resources/bin/goose" {
		t.Errorf("Lookup(goose) = %q", got)
	}
	if err := Set(home, "goose", ""); err != nil {
		t.Fatal(err)
	}
	if got := Lookup(home, "goose"); got != "" {
		t.Errorf("after clearing: Lookup(goose) = %q", got)
	}
	if got := Lookup(home, "codex"); got == "" {
		t.Error("clearing one pin removed another")
	}
}

func TestSetRefusesRelativePath(t *testing.T) {
	if err := Set(t.TempDir(), "goose", "bin/goose"); err == nil {
		t.Error("a relative pin was accepted")
	}
}

func TestCorruptFileMeansNoPins(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, File), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := Lookup(home, "goose"); got != "" {
		t.Errorf("Lookup on a corrupt file = %q; want none", got)
	}
	if _, err := Load(home); err == nil {
		t.Error("Load of a corrupt file returned no error")
	}
}

func TestHomeFollowsEnv(t *testing.T) {
	t.Setenv("MADS_HOME", "/tmp/somewhere")
	if Home() != "/tmp/somewhere" {
		t.Errorf("Home = %q", Home())
	}
}
