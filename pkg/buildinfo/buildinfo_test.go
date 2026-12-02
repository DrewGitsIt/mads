package buildinfo

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSameAndCompare(t *testing.T) {
	const clean, other, dirty = "v0.4.0", "v0.4.1", "v0.4.0-3-g561a23b-dirty"
	for _, c := range []struct {
		a, b string
		same bool
		cmp  string
	}{
		{clean, clean, true, CompareSame},
		{clean, other, false, CompareDifferent},
		{clean, dirty, false, ComparePeerActiveWork},
		{dirty, clean, false, CompareLocalActiveWork},
		{dirty, dirty, false, ComparePeerActiveWork}, // two dirty builds of one commit never match
		{clean, "", false, CompareUnknown},           // an older peer sends no version
		{clean, Unstamped, false, CompareUnknown},
		{Unstamped, clean, false, CompareUnknown},
	} {
		if got := Same(c.a, c.b); got != c.same {
			t.Errorf("Same(%q, %q) = %v, want %v", c.a, c.b, got, c.same)
		}
		if got := Compare(c.a, c.b); got != c.cmp {
			t.Errorf("Compare(%q, %q) = %q, want %q", c.a, c.b, got, c.cmp)
		}
	}
}

func TestGetUnstamped(t *testing.T) {
	old := version
	t.Cleanup(func() { version = old })
	version = ""
	if got := Get(); got.Version != Unstamped || got.Stamped || got.Dirty {
		t.Fatalf("unstamped: %+v", got)
	}
	version = "v0.4.0-3-g561a23b-dirty"
	if got := Get(); !got.Stamped || !got.Dirty || got.Version != version {
		t.Fatalf("stamped dirty: %+v", got)
	}
}

// scripts/version.sh: a tag, commits past it, a tracked edit, an untracked
// file (which isn't active work), and no tag at all.
func TestVersionScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh script")
	}
	_, self, _, _ := runtime.Caller(0)
	script := filepath.Join(filepath.Dir(self), "..", "..", "scripts", "version.sh")
	repo := t.TempDir()
	// The script cds to its own ../..; run a copy placed in the scratch repo.
	if err := os.MkdirAll(filepath.Join(repo, "scripts"), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "scripts", "version.sh"), b, 0o755); err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.email=t@t", "-c", "user.name=t"}, args...)...)
		cmd.Dir = repo
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	run := func() string {
		t.Helper()
		out, err := exec.Command("sh", filepath.Join(repo, "scripts", "version.sh")).Output()
		if err != nil {
			t.Fatalf("version.sh: %v", err)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q", "-b", "main")
	git("add", ".")
	git("commit", "-q", "-m", "one")

	if got := run(); !strings.HasPrefix(got, "v0.0.0-1-g") || IsDirty(got) {
		t.Errorf("no tag: %q", got)
	}
	if err := os.WriteFile(filepath.Join(repo, "notes.md"), []byte("draft"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := run(); IsDirty(got) {
		t.Errorf("an untracked file counted as active work: %q", got)
	}
	if err := os.WriteFile(filepath.Join(repo, "scripts", "version.sh"), append(b, '\n'), 0o755); err != nil {
		t.Fatal(err)
	}
	if got := run(); !strings.HasPrefix(got, "v0.0.0-1-g") || !IsDirty(got) {
		t.Errorf("no tag, tracked edit: %q", got)
	}
	git("checkout", "-q", "--", "scripts/version.sh")
	git("tag", "v0.4.0")
	if got := run(); got != "v0.4.0" {
		t.Errorf("on the tag: %q", got)
	}
	git("commit", "-q", "--allow-empty", "-m", "two")
	if got := run(); !strings.HasPrefix(got, "v0.4.0-1-g") || IsDirty(got) {
		t.Errorf("past the tag: %q", got)
	}
}
