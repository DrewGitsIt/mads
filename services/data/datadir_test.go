package main

import (
	"path/filepath"
	"testing"
)

// The database follows the mads home: a scratch $MADS_HOME must never leave
// mads.db behind in the user's real ~/.mads (a test install did exactly that,
// and its Router's boot sweep marked the live install's sessions inactive).
func TestDefaultDataDirFollowsMadsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("MADS_HOME", home)
	// The retired variable no longer moves the database on its own.
	t.Setenv("MADS_DATA_DIR", filepath.Join(t.TempDir(), "elsewhere"))
	if got := defaultDataDir(); got != home {
		t.Fatalf("defaultDataDir() = %q, want $MADS_HOME %q", got, home)
	}
}

func TestDefaultDataDirDefaultsToDotMads(t *testing.T) {
	user := t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("MADS_HOME", "")
	if got, want := defaultDataDir(), filepath.Join(user, ".mads"); got != want {
		t.Fatalf("defaultDataDir() = %q, want %q", got, want)
	}
}
