package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/installdir"
)

// distDir builds a stamped dist/ (bin/<every program>, ui/) from a tiny Go
// program; salt makes two builds of one stamp differ.
func distDir(t *testing.T, stamp, salt string) string {
	t.Helper()
	src := t.TempDir()
	_ = os.WriteFile(filepath.Join(src, "go.mod"), []byte("module fixture\n\ngo 1.21\n"), 0o644)
	_ = os.WriteFile(filepath.Join(src, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)
	dist := t.TempDir()
	_ = os.MkdirAll(filepath.Join(dist, "bin"), 0o755)
	cmd := exec.Command("go", "build", "-o", filepath.Join(dist, "bin", "mads"), "-ldflags", "-X github.com/drewkidwell/mads/pkg/buildinfo.version="+stamp)
	cmd.Dir = src
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, b)
	}
	b, _ := os.ReadFile(filepath.Join(dist, "bin", "mads"))
	for _, p := range installdir.Programs {
		if err := os.WriteFile(filepath.Join(dist, "bin", p), append(b, salt...), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(filepath.Join(dist, "ui"), 0o755)
	_ = os.WriteFile(filepath.Join(dist, "ui", "index.html"), []byte("ui"), 0o644)
	return dist
}

func runVersions(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := cmdVersions(args, &out)
	return out.String(), err
}

func TestVersionsLifecycle(t *testing.T) {
	t.Setenv("MADS_HOME", t.TempDir())
	if _, err := runVersions(t, "current"); err == nil || !strings.Contains(err.Error(), "make install-local") {
		t.Fatalf("current on empty home: %v", err)
	}
	if out, _ := runVersions(t, "list"); !strings.Contains(out, "no versions installed") {
		t.Errorf("empty list: %q", out)
	}
	out, err := runVersions(t, "install", distDir(t, "v1.0.0", ""), "--switch")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "installed v1.0.0") || !strings.Contains(out, "scripts/app.sh --installed --restart") {
		t.Errorf("install output: %q", out)
	}
	if out, _ = runVersions(t, "install", distDir(t, "v1.0.0", "x")); !strings.Contains(out, "already installed") {
		t.Errorf("reinstall: %q", out)
	}
	if _, err = runVersions(t, "install", "--force", distDir(t, "v1.0.0", "x")); err != nil {
		t.Fatal(err)
	}
	if _, err = runVersions(t, "install", distDir(t, "v2.0.0", "")); err != nil {
		t.Fatal(err)
	}
	if out, _ = runVersions(t, "current"); strings.TrimSpace(out) != "v1.0.0" {
		t.Errorf("current = %q", out)
	}
	if _, err = runVersions(t, "switch", "v2.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err = runVersions(t, "switch", "v9"); err == nil {
		t.Error("switch to a missing version succeeded")
	}
	out, _ = runVersions(t, "list", "--json")
	var vs []installdir.Version
	if err := json.Unmarshal([]byte(out), &vs); err != nil || len(vs) != 2 {
		t.Fatalf("json %q: %v", out, err)
	}
	for _, v := range vs {
		if v.Current != (v.Name == "v2.0.0") || v.Previous != (v.Name == "v1.0.0") {
			t.Errorf("flags: %+v", v)
		}
	}
	if out, _ = runVersions(t, "list"); !strings.Contains(out, "current") || !strings.Contains(out, "previous") {
		t.Errorf("list: %q", out)
	}
	// Both are current/previous: nothing to collect.
	if out, err = runVersions(t, "gc", "--keep", "0"); err != nil || !strings.Contains(out, "nothing to remove") {
		t.Errorf("gc: %q %v", out, err)
	}
}

func TestVersionsUsageErrors(t *testing.T) {
	t.Setenv("MADS_HOME", t.TempDir())
	for _, args := range [][]string{{}, {"bogus"}, {"install"}, {"switch"}, {"gc", "--keep", "-1"}, {"gc", "x"}} {
		if _, err := runVersions(t, args...); err == nil {
			t.Errorf("%v: want an error", args)
		}
	}
}
