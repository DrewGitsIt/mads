package binlocate

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/drewkidwell/mads/pkg/harnesspin"
)

func writeExe(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
}

func withLocations(t *testing.T, name string, locs ...string) {
	t.Helper()
	saved := knownLocations
	knownLocations = map[string][]string{name: locs}
	t.Cleanup(func() { knownLocations = saved })
}

func TestFindPrefersPATH(t *testing.T) {
	onPath, bundled := t.TempDir(), t.TempDir()
	writeExe(t, filepath.Join(onPath, "harness"))
	writeExe(t, filepath.Join(bundled, "harness"))
	withLocations(t, "harness", filepath.Join(bundled, "harness"))
	t.Setenv("PATH", onPath)

	got, err := Find("harness")
	if err != nil || got != filepath.Join(onPath, "harness") {
		t.Errorf("Find = %q, %v; want the PATH copy", got, err)
	}
}

func TestFindFallsBackToKnownLocationUnderHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	want := filepath.Join(home, "Applications", "Harness.app", "bin", "harness")
	writeExe(t, want)
	withLocations(t, "harness", "/nonexistent/harness", "~/Applications/Harness.app/bin/harness")

	got, err := Find("harness")
	if err != nil || got != want {
		t.Errorf("Find = %q, %v; want %q", got, err, want)
	}
}

func TestFindSkipsNonExecutable(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	plain := filepath.Join(dir, "harness")
	if err := os.WriteFile(plain, []byte("not a program"), 0o644); err != nil {
		t.Fatal(err)
	}
	withLocations(t, "harness", plain, dir)

	if got, err := Find("harness"); err == nil {
		t.Errorf("Find = %q; want an error for a non-executable file and a directory", got)
	}
}

// agentDirFixture puts an executable "harness" both on PATH and in a known
// location, so a test can prove $MADS_AGENT_BIN_DIR reaches neither.
func agentDirFixture(t *testing.T) (onPath, known string) {
	t.Helper()
	pathDir := t.TempDir()
	onPath = filepath.Join(pathDir, "harness")
	known = filepath.Join(t.TempDir(), "Harness.app", "bin", "harness")
	writeExe(t, onPath)
	writeExe(t, known)
	withLocations(t, "harness", known)
	t.Setenv("PATH", pathDir)
	return onPath, known
}

func TestFindWithAgentBinDirIgnoresPATHAndKnownLocations(t *testing.T) {
	agentDirFixture(t)
	dir := t.TempDir()
	t.Setenv(EnvAgentBinDir, dir)

	if got, err := Find("harness"); err == nil {
		t.Errorf("Find = %q; want not-found: the knob must hide PATH and known locations", got)
	}
	if got := Resolve("harness"); got != filepath.Join(dir, "harness") {
		t.Errorf("Resolve = %q; want the missing %q, never a PATH or bare-name answer", got, filepath.Join(dir, "harness"))
	}
}

func TestFindWithAgentBinDirFindsStandIn(t *testing.T) {
	agentDirFixture(t)
	dir := t.TempDir()
	want := filepath.Join(dir, "harness")
	writeExe(t, want)
	t.Setenv(EnvAgentBinDir, dir)

	if got, err := Find("harness"); err != nil || got != want {
		t.Errorf("Find = %q, %v; want the stand-in %q", got, err, want)
	}
	if got := Resolve("harness"); got != want {
		t.Errorf("Resolve = %q; want %q", got, want)
	}
}

func TestAgentBinDirSkipsNonExecutableStandIn(t *testing.T) {
	agentDirFixture(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "harness"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(EnvAgentBinDir, dir)

	if got, err := Find("harness"); err == nil {
		t.Errorf("Find = %q; want not-found for a non-executable stand-in", got)
	}
}

func TestAgentBinDirLeavesNonAgentNamesAlone(t *testing.T) {
	pathDir := t.TempDir()
	want := filepath.Join(pathDir, "mergiraf")
	writeExe(t, want)
	t.Setenv("PATH", pathDir)
	t.Setenv(EnvAgentBinDir, t.TempDir())

	if got, err := Find("mergiraf"); err != nil || got != want {
		t.Errorf("Find(mergiraf) = %q, %v; want the PATH copy — mergiraf has its own $MADS_MERGIRAF", got, err)
	}
}

func TestAgentBinDirUnsetBehavesAsBefore(t *testing.T) {
	onPath, known := agentDirFixture(t)
	t.Setenv(EnvAgentBinDir, "")

	if got, err := Find("harness"); err != nil || got != onPath {
		t.Errorf("Find = %q, %v; want the PATH copy %q", got, err, onPath)
	}
	t.Setenv("PATH", t.TempDir())
	if got := Resolve("harness"); got != known {
		t.Errorf("Resolve = %q; want the known location %q", got, known)
	}
	withLocations(t, "harness")
	if got := Resolve("harness"); got != "harness" {
		t.Errorf("Resolve = %q; want the bare name when nothing resolves", got)
	}
}

// electronApp lays out a Linux Electron app (Goose Desktop's deb shape:
// <dir>/Goose next to chrome-sandbox) and links PATH's "harness" to it.
func electronApp(t *testing.T, pathDir string) (link string) {
	t.Helper()
	app := t.TempDir()
	writeExe(t, filepath.Join(app, "Goose"))
	writeExe(t, filepath.Join(app, "chrome-sandbox"))
	link = filepath.Join(pathDir, "harness")
	if err := os.Symlink(filepath.Join(app, "Goose"), link); err != nil {
		t.Fatal(err)
	}
	return link
}

func TestFindSkipsDesktopAppOnPATH(t *testing.T) {
	guiDir, cliDir := t.TempDir(), t.TempDir()
	electronApp(t, guiDir)
	writeExe(t, filepath.Join(cliDir, "harness"))
	withLocations(t, "harness")
	t.Setenv("PATH", guiDir+string(os.PathListSeparator)+cliDir)

	got, err := Find("harness")
	if err != nil || got != filepath.Join(cliDir, "harness") {
		t.Errorf("Find = %q, %v; want the CLI later on PATH, not the desktop app first on it", got, err)
	}
}

func TestFindFallsBackPastDesktopAppToBundledCLI(t *testing.T) {
	guiDir := t.TempDir()
	electronApp(t, guiDir)
	bundled := filepath.Join(t.TempDir(), "resources", "bin", "harness")
	writeExe(t, bundled)
	withLocations(t, "harness", bundled)
	t.Setenv("PATH", guiDir)

	got, err := Find("harness")
	if err != nil || got != bundled {
		t.Errorf("Find = %q, %v; want the app's bundled CLI %q", got, err, bundled)
	}
}

func TestDesktopAppOnlyIsNeverResolved(t *testing.T) {
	guiDir := t.TempDir()
	link := electronApp(t, guiDir)
	withLocations(t, "harness")
	t.Setenv("PATH", guiDir)

	_, err := Find("harness")
	var d *DesktopAppError
	if !errors.As(err, &d) || d.Path != link {
		t.Fatalf("Find err = %v; want a DesktopAppError for %q", err, link)
	}
	got := Resolve("harness")
	if got == link || got == "harness" {
		t.Fatalf("Resolve = %q; must be neither the app nor a bare name exec would find on PATH", got)
	}
	if _, err := exec.LookPath(got); err == nil {
		t.Errorf("Resolve = %q is executable; it must fail to exec", got)
	}
}

func TestMacElectronAppIsDesktopButNativeAppCLIIsNot(t *testing.T) {
	root := t.TempDir()
	gui := filepath.Join(root, "Goose.app", "Contents", "MacOS", "Goose")
	writeExe(t, gui)
	if err := os.MkdirAll(filepath.Join(root, "Goose.app", "Contents", "Frameworks", "Electron Framework.framework"), 0o755); err != nil {
		t.Fatal(err)
	}
	cli := filepath.Join(root, "CodexCLI.app", "Contents", "MacOS", "codex")
	writeExe(t, cli)

	if !isDesktopApp(gui) {
		t.Errorf("isDesktopApp(%q) = false; want true for an Electron app", gui)
	}
	if isDesktopApp(cli) {
		t.Errorf("isDesktopApp(%q) = true; a native CLI packaged as an .app must stay eligible", cli)
	}
}

func TestCodexHomeLocationHonoursEnv(t *testing.T) {
	home, codexHome := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("PATH", t.TempDir())
	loc := "${CODEX_HOME:-~/.codex}/packages/standalone/current/bin/harness"
	withLocations(t, "harness", loc)

	inDefault := filepath.Join(home, ".codex", "packages", "standalone", "current", "bin", "harness")
	writeExe(t, inDefault)
	if got, err := Find("harness"); err != nil || got != inDefault {
		t.Errorf("unset CODEX_HOME: Find = %q, %v; want %q", got, err, inDefault)
	}

	t.Setenv("CODEX_HOME", codexHome)
	if got, err := Find("harness"); err == nil {
		t.Errorf("CODEX_HOME set to an empty home: Find = %q; must not fall back to ~/.codex", got)
	}
	inRelocated := filepath.Join(codexHome, "packages", "standalone", "current", "bin", "harness")
	writeExe(t, inRelocated)
	if got, err := Find("harness"); err != nil || got != inRelocated {
		t.Errorf("CODEX_HOME set: Find = %q, %v; want %q", got, err, inRelocated)
	}
}

// Harness locations come from pkg/harnesscatalog: with nothing on PATH, a
// claude in the native installer's ~/.local/bin (a catalog location) is
// found, and CODEX_HOME relocates codex's.
func TestFindUsesCatalogLocations(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MADS_HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	claude := filepath.Join(home, ".local", "bin", "claude")
	writeExe(t, claude)
	if got, err := Find("claude"); err != nil || got != claude {
		t.Errorf("Find(claude) = %q, %v; want the catalog location %q", got, err, claude)
	}

	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	codex := filepath.Join(codexHome, "packages", "standalone", "current", "bin", "codex")
	writeExe(t, codex)
	if got, err := Find("codex"); err != nil || got != codex {
		t.Errorf("Find(codex) = %q, %v; want %q under $CODEX_HOME", got, err, codex)
	}
}

// A pin wins over PATH while it holds a usable executable; a pin to a
// removed copy, or to a desktop app, falls back to the normal choice.
func TestFindHonoursPin(t *testing.T) {
	home, madsHome, pathDir := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("MADS_HOME", madsHome)
	t.Setenv("PATH", pathDir)
	onPath := filepath.Join(pathDir, "goose")
	writeExe(t, onPath)
	pinned := filepath.Join(t.TempDir(), "resources", "bin", "goose")
	writeExe(t, pinned)

	if err := harnesspin.Set(madsHome, "goose", pinned); err != nil {
		t.Fatal(err)
	}
	if got, err := Find("goose"); err != nil || got != pinned {
		t.Errorf("pinned: Find = %q, %v; want %q", got, err, pinned)
	}

	if err := os.Remove(pinned); err != nil {
		t.Fatal(err)
	}
	if got, err := Find("goose"); err != nil || got != onPath {
		t.Errorf("pinned copy removed: Find = %q, %v; want the PATH copy %q", got, err, onPath)
	}

	gui := electronApp(t, t.TempDir())
	if err := harnesspin.Set(madsHome, "goose", gui); err != nil {
		t.Fatal(err)
	}
	if got, _ := Find("goose"); got == gui {
		t.Error("a pin to a desktop app was honoured")
	}
}

func TestPinIgnoredUnderAgentBinDir(t *testing.T) {
	madsHome, binDir := t.TempDir(), t.TempDir()
	t.Setenv("MADS_HOME", madsHome)
	t.Setenv(EnvAgentBinDir, binDir)
	pinned := filepath.Join(t.TempDir(), "goose")
	writeExe(t, pinned)
	if err := harnesspin.Set(madsHome, "goose", pinned); err != nil {
		t.Fatal(err)
	}
	if got, err := Find("goose"); err == nil {
		t.Errorf("hermetic run: Find = %q; a pin must not reach past $MADS_AGENT_BIN_DIR", got)
	}
}
