package installdir

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

const stampPkg = "github.com/drewkidwell/mads/pkg/buildinfo.version="

var (
	fixtureOnce sync.Once
	fixtureDir  string
	fixtureErr  error
)

// fixture builds one tiny Go program per stamp and returns its path, so
// debug/buildinfo has real binaries to read.
func fixtureBinary(t *testing.T, stamp string) string {
	t.Helper()
	fixtureOnce.Do(func() {
		fixtureDir, fixtureErr = os.MkdirTemp("", "installdir-fixture")
		if fixtureErr != nil {
			return
		}
		_ = os.WriteFile(filepath.Join(fixtureDir, "go.mod"), []byte("module fixture\n\ngo 1.21\n"), 0o644)
		fixtureErr = os.WriteFile(filepath.Join(fixtureDir, "main.go"), []byte("package main\n\nfunc main() {}\n"), 0o644)
	})
	if fixtureErr != nil {
		t.Fatal(fixtureErr)
	}
	out := filepath.Join(fixtureDir, "bin-"+strings.NewReplacer("/", "_", " ", "_").Replace(stamp))
	if _, err := os.Stat(out); err == nil {
		return out
	}
	args := []string{"build", "-o", out}
	if stamp != "" {
		args = append(args, "-ldflags", "-X "+stampPkg+stamp)
	}
	cmd := exec.Command("go", args...)
	cmd.Dir = fixtureDir
	if b, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build fixture: %v\n%s", err, b)
	}
	return out
}

// source writes a dist-like directory with every program stamped, except
// those in skip, plus ui/index.html (unless noUI). extra is appended to the
// mads binary so two builds of one stamp differ.
func source(t *testing.T, stamp, extra string, noUI bool, skip ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	base, err := os.ReadFile(fixtureBinary(t, stamp))
	if err != nil {
		t.Fatal(err)
	}
next:
	for _, p := range Programs {
		for _, s := range skip {
			if s == p {
				continue next
			}
		}
		b := base
		if p == "mads" {
			b = append(append([]byte{}, base...), extra...)
		}
		if err := os.WriteFile(filepath.Join(dir, "bin", p), b, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if !noUI {
		_ = os.MkdirAll(filepath.Join(dir, "ui", "assets"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, "ui", "index.html"), []byte("<html>"+stamp+"</html>"), 0o644)
		_ = os.WriteFile(filepath.Join(dir, "ui", "assets", "a.js"), []byte("x"), 0o644)
	}
	return dir
}

func newStore(t *testing.T) *Store {
	t.Helper()
	s := New(t.TempDir())
	s.Running = func() ([]string, error) { return nil, nil }
	return s
}

func mustInstall(t *testing.T, s *Store, from string, opt InstallOptions) InstallResult {
	t.Helper()
	r, err := s.Install(from, opt)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestInstallCleanLayoutAndVersionJSON(t *testing.T) {
	s := newStore(t)
	r := mustInstall(t, s, source(t, "v1.2.3", "", false), InstallOptions{})
	if r.Name != "v1.2.3" || r.AlreadyInstalled {
		t.Fatalf("result = %+v", r)
	}
	dir := s.Dir("v1.2.3")
	for _, p := range Programs {
		st, err := os.Stat(filepath.Join(dir, "bin", p))
		if err != nil || st.Mode().Perm()&0o111 == 0 {
			t.Errorf("bin/%s: %v mode %v", p, err, st)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "ui", "assets", "a.js")); string(b) != "x" {
		t.Errorf("ui not copied")
	}
	var in Info
	b, _ := os.ReadFile(filepath.Join(dir, "VERSION.json"))
	if err := json.Unmarshal(b, &in); err != nil {
		t.Fatal(err)
	}
	if in.Version != "v1.2.3" || in.Dirty || in.InstalledAt.IsZero() {
		t.Errorf("VERSION.json = %+v", in)
	}
	for _, p := range Programs {
		if in.Services[p] != "v1.2.3" {
			t.Errorf("services[%s] = %q", p, in.Services[p])
		}
	}
	ents, _ := os.ReadDir(filepath.Join(s.Home, "versions"))
	if len(ents) != 1 {
		t.Errorf("leftover entries in versions/: %v", ents)
	}
}

func TestCleanReinstallIsNoopUnlessForced(t *testing.T) {
	s := newStore(t)
	mustInstall(t, s, source(t, "v1.0.0", "", false), InstallOptions{})
	marker := filepath.Join(s.Dir("v1.0.0"), "marker")
	_ = os.WriteFile(marker, nil, 0o644)
	r := mustInstall(t, s, source(t, "v1.0.0", "other", false), InstallOptions{})
	if !r.AlreadyInstalled {
		t.Fatal("want already installed")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatal("no-op touched the directory")
	}
	r = mustInstall(t, s, source(t, "v1.0.0", "other", false), InstallOptions{Force: true})
	if r.AlreadyInstalled {
		t.Fatal("force should reinstall")
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("force kept the old directory's contents")
	}
	ents, _ := os.ReadDir(filepath.Join(s.Home, "versions"))
	if len(ents) != 1 {
		t.Errorf("leftovers: %v", ents)
	}
}

func TestDirtyVersionsGetContentHash(t *testing.T) {
	s := newStore(t)
	a := mustInstall(t, s, source(t, "v1.0.0-2-gabc-dirty", "one", false), InstallOptions{})
	b := mustInstall(t, s, source(t, "v1.0.0-2-gabc-dirty", "two", false), InstallOptions{})
	if a.Name == b.Name {
		t.Fatalf("two dirty builds share %q", a.Name)
	}
	if !strings.HasPrefix(a.Name, "v1.0.0-2-gabc-dirty+") || len(a.Name) != len("v1.0.0-2-gabc-dirty+")+8 {
		t.Errorf("name %q", a.Name)
	}
	if !a.Info.Dirty {
		t.Error("dirty flag not set")
	}
	again := mustInstall(t, s, source(t, "v1.0.0-2-gabc-dirty", "one", false), InstallOptions{})
	if again.Name != a.Name || !again.AlreadyInstalled {
		t.Errorf("identical dirty content should be already installed: %+v", again)
	}
}

func TestUnstampedGetsHash(t *testing.T) {
	s := newStore(t)
	r := mustInstall(t, s, source(t, "", "", false), InstallOptions{})
	if !strings.HasPrefix(r.Name, "unstamped+") {
		t.Errorf("name %q", r.Name)
	}
}

func TestPerServiceVersionsAndComposition(t *testing.T) {
	s := newStore(t)
	if _, err := s.Install(source(t, "v1.0.0", "", false, "router"), InstallOptions{}); err == nil {
		t.Fatal("incomplete source with no current should fail")
	}
	if ents, _ := os.ReadDir(filepath.Join(s.Home, "versions")); len(ents) != 0 {
		t.Errorf("failed install left %v", ents)
	}
	mustInstall(t, s, source(t, "v1.0.0", "", false), InstallOptions{})
	if err := s.Switch("v1.0.0"); err != nil {
		t.Fatal(err)
	}
	// A debugging build of router only: mads is the top-level version.
	dbg := source(t, "v1.0.0-1-gdead-dirty", "", true, "mads", "data", "session", "pipeline", "mesh")
	r, err := s.Install(dbg, InstallOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(r.Name, "v1.0.0+") || r.Info.Version != "v1.0.0" {
		t.Errorf("top-level version = %q, want the mads binary's (v1.0.0)", r.Info.Version)
	}
	if r.Info.Services["router"] != "v1.0.0-1-gdead-dirty" || r.Info.Services["data"] != "v1.0.0" {
		t.Errorf("services = %v", r.Info.Services)
	}
	// Filled files are hard links to current's.
	a, _ := os.Stat(filepath.Join(s.Dir("v1.0.0"), "bin", "data"))
	b, _ := os.Stat(filepath.Join(s.Dir(r.Name), "bin", "data"))
	if !os.SameFile(a, b) {
		t.Log("data was copied rather than hard-linked (filesystem without links?)")
	}
	if _, err := os.Stat(filepath.Join(s.Dir(r.Name), "ui", "index.html")); err != nil {
		t.Errorf("ui not filled from current: %v", err)
	}
	st, _ := os.Stat(filepath.Join(s.Dir(r.Name), "bin", "data"))
	if st.Mode().Perm()&0o111 == 0 {
		t.Error("exec bit lost")
	}
}

func TestSwitchPointers(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks")
	}
	s := newStore(t)
	if _, err := s.Current(); err != ErrNoCurrent {
		t.Fatalf("Current with nothing = %v", err)
	}
	mustInstall(t, s, source(t, "v1.0.0", "", false), InstallOptions{})
	mustInstall(t, s, source(t, "v2.0.0", "", false), InstallOptions{})
	if err := s.Switch("v1.0.0"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Readlink(filepath.Join(s.Home, "previous")); err == nil {
		t.Error("previous set with nothing to be previous")
	}
	if err := s.Switch("v2.0.0"); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.Readlink(filepath.Join(s.Home, "current")); got != filepath.Join("versions", "v2.0.0") {
		t.Errorf("current -> %q (want relative)", got)
	}
	if got, _ := os.Readlink(filepath.Join(s.Home, "previous")); got != filepath.Join("versions", "v1.0.0") {
		t.Errorf("previous -> %q", got)
	}
	if err := s.Switch("v2.0.0"); err != nil { // no-op keeps previous
		t.Fatal(err)
	}
	if p := s.pointerName("previous"); p != "v1.0.0" {
		t.Errorf("no-op switch moved previous to %q", p)
	}
	for _, bad := range []string{"nope", "../x", "", ".staging-x"} {
		if err := s.Switch(bad); err == nil {
			t.Errorf("Switch(%q) succeeded", bad)
		}
	}
	cur, err := s.Current()
	if err != nil || cur.Name != "v2.0.0" || !cur.Current {
		t.Errorf("Current = %+v %v", cur, err)
	}
	vs, _ := s.List()
	if len(vs) != 2 {
		t.Fatalf("list = %+v", vs)
	}
	for _, v := range vs {
		if v.Current != (v.Name == "v2.0.0") || v.Previous != (v.Name == "v1.0.0") {
			t.Errorf("flags wrong: %+v", v)
		}
	}
}

func TestGC(t *testing.T) {
	s := newStore(t)
	names := []string{}
	for i, v := range []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.3.0", "v1.4.0"} {
		mustInstall(t, s, source(t, v, "", false), InstallOptions{})
		names = append(names, v)
		// distinct, increasing install times
		in, _ := ReadInfo(s.Dir(v))
		in.InstalledAt = time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC)
		b, _ := json.Marshal(in)
		_ = os.WriteFile(filepath.Join(s.Dir(v), "VERSION.json"), b, 0o644)
	}
	_ = os.MkdirAll(s.Dir("foreign"), 0o755) // no VERSION.json: not ours to judge
	_ = s.Switch("v1.0.0")
	_ = s.Switch("v1.1.0") // current v1.1.0, previous v1.0.0
	s.Running = func() ([]string, error) {
		return []string{filepath.Join(s.Dir("v1.2.0"), "bin", "router"), "/usr/bin/sleep"}, nil
	}
	res, err := s.GC(1)
	if err != nil {
		t.Fatal(err)
	}
	// kept: current v1.1.0, previous v1.0.0, in use v1.2.0, newest v1.4.0, foreign. removed: v1.3.0
	if len(res.Removed) != 1 || res.Removed[0] != "v1.3.0" {
		t.Errorf("removed %v kept %v", res.Removed, res.Kept)
	}
	if res.Kept["v1.2.0"] != "in use by a running process" {
		t.Errorf("kept = %v", res.Kept)
	}
	for _, n := range []string{"v1.0.0", "v1.1.0", "v1.2.0", "v1.4.0", "foreign"} {
		if _, err := os.Stat(s.Dir(n)); err != nil {
			t.Errorf("%s was deleted", n)
		}
	}
	_ = names
}

func TestGCDeletesNothingWhenDetectionFails(t *testing.T) {
	s := newStore(t)
	mustInstall(t, s, source(t, "v1.0.0", "", false), InstallOptions{})
	mustInstall(t, s, source(t, "v2.0.0", "", false), InstallOptions{})
	mustInstall(t, s, source(t, "v3.0.0", "", false), InstallOptions{})
	_ = s.Switch("v3.0.0")
	s.Running = func() ([]string, error) { return nil, os.ErrPermission }
	res, err := s.GC(0)
	if err == nil || !strings.Contains(err.Error(), "deleted nothing") || len(res.Removed) != 0 {
		t.Fatalf("res %+v err %v", res, err)
	}
	if vs, _ := s.List(); len(vs) != 3 {
		t.Errorf("versions left: %d", len(vs))
	}
}

// A real process running out of a version's directory marks it in use.
func TestInUseFindsRealProcess(t *testing.T) {
	if _, err := os.Stat("/proc/self/exe"); err != nil {
		t.Skip("needs /proc")
	}
	sleep, err := exec.LookPath("sleep")
	if err != nil {
		t.Skip("no sleep")
	}
	s := New(t.TempDir())
	mustInstall(t, s, source(t, "v1.0.0", "", false), InstallOptions{})
	mustInstall(t, s, source(t, "v2.0.0", "", false), InstallOptions{})
	bin := filepath.Join(s.Dir("v1.0.0"), "bin", "mesh")
	b, _ := os.ReadFile(sleep)
	_ = os.Remove(bin)
	if err := os.WriteFile(bin, b, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, "30")
	if err := cmd.Start(); err != nil {
		t.Skipf("can't run copied sleep: %v", err)
	}
	defer func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() }()
	got, err := s.InUse()
	if err != nil {
		t.Fatal(err)
	}
	if !got["v1.0.0"] || got["v2.0.0"] {
		t.Errorf("in use = %v", got)
	}
}
