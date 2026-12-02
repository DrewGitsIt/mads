// Package binlocate resolves an agent harness's executable the same way for
// every caller — the provider adapter that spawns it and pkg/preflight that
// reports on it — so the two can never disagree about whether a harness is
// installed. PATH wins; after that, the harness's known install locations
// from pkg/harnesscatalog, which deliberately aren't on PATH. The motivating case: goose Desktop on
// macOS ships the full goose CLI inside its app bundle
// (Goose.app/Contents/Resources/bin/goose, per goose's own
// remote-goose-server docs) and never links it onto PATH.
//
// A desktop GUI app is never an answer, even when it is the PATH hit:
// Goose Desktop's Linux package installs /usr/bin/goose as its Electron
// binary, and exec'ing that opens a window (isDesktopApp,
// docs/HARNESS-DETECTION-DESIGN.md).
//
// $MADS_AGENT_BIN_DIR (EnvAgentBinDir) confines every agent-binary lookup
// to one directory, so hermetic tests and smoke harnesses can never start a
// real harness: see Find and Resolve.
package binlocate

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/drewkidwell/mads/pkg/harnesscatalog"
	"github.com/drewkidwell/mads/pkg/harnesspin"
)

// knownLocations is the fallback list for binaries that aren't agent
// harnesses, tried in order after PATH. Harnesses' own install locations
// live in pkg/harnesscatalog (locations, below). A leading "~/" expands to
// the user's home directory. Only add a location a vendor actually
// documents or ships: a guessed path that happens to hold some other
// program would be exec'd.
var knownLocations = map[string][]string{
	// mergiraf (pkg/mergedriver): Homebrew's documented prefixes (Apple
	// silicon, Intel macOS, Linuxbrew) and cargo's install directory. An
	// app launched from the desktop often has none of them on PATH.
	"mergiraf": {
		"/opt/homebrew/bin/mergiraf",
		"/usr/local/bin/mergiraf",
		"/home/linuxbrew/.linuxbrew/bin/mergiraf",
		"~/.cargo/bin/mergiraf",
	},
}

// locations returns name's fallback paths, resolved: knownLocations' when
// it has an entry (non-harness tools, and tests' stand-ins), else the
// harness catalog's for the harness whose binary is name, its ${VAR}
// expansions read from the current environment.
func locations(name string) []string {
	if locs, ok := knownLocations[name]; ok {
		var out []string
		for _, loc := range locs {
			if p, ok := harnesscatalog.Expand(loc, nil); ok {
				out = append(out, p)
			}
		}
		return out
	}
	if h, ok := harnesscatalog.ByBin(name); ok {
		return h.ExpandedLocations(nil)
	}
	return nil
}

// EnvAgentBinDir names the environment variable that, when non-empty,
// confines agent-binary lookups to that one directory: Find answers only
// $MADS_AGENT_BIN_DIR/<name>, and only if it is an executable file — never a
// PATH hit, never a known install location. Hermetic test and smoke
// harnesses (ui/e2e/lib/topology.ts, scripts/e2esmoke, the router boot test)
// point it at a stand-in directory, empty unless a test drops a script in,
// so a service they boot can't reach a real claude, goose or kiro-cli
// through model discovery, preflight or a session spawn. It is
// pkg/mergedriver's $MADS_MERGIRAF idea applied to every agent harness.
//
// Scope: it governs every name except the ones in notAgent (today just
// mergiraf, which has its own $MADS_MERGIRAF override and isn't a harness).
// Governing by exclusion rather than an allowlist of harness names means a
// newly added adapter is hermetic by default — forgetting to register its
// binary name can't open a leak.
const EnvAgentBinDir = "MADS_AGENT_BIN_DIR"

// notAgent lists the binlocate names that are not agent harnesses and so
// are untouched by $MADS_AGENT_BIN_DIR.
var notAgent = map[string]bool{"mergiraf": true}

// agentBinDir returns $MADS_AGENT_BIN_DIR when it governs name, else "".
func agentBinDir(name string) string {
	if notAgent[name] {
		return ""
	}
	return os.Getenv(EnvAgentBinDir)
}

// Find returns an absolute path to name: the copy the user pinned for this
// harness (pkg/harnesspin) if it still holds an executable that isn't a
// desktop app, else the first PATH entry holding one, else the first
// known location holding one. pkg/harnessinv reports this answer as the
// harness's chosen copy; there is no second choice algorithm. When neither resolves it returns an error naming why — an
// *exec.Error like exec.LookPath's, so callers' "not found on PATH"
// reporting is unchanged, and when the only PATH hit was a desktop app
// (Goose Desktop's deb installs /usr/bin/goose as its Electron binary) an
// error saying so. With $MADS_AGENT_BIN_DIR set it answers only from that
// directory (see EnvAgentBinDir).
func Find(name string) (string, error) {
	if dir := agentBinDir(name); dir != "" {
		p := filepath.Join(dir, name)
		if isExecutable(p) {
			return p, nil
		}
		return "", &exec.Error{Name: name, Err: fmt.Errorf("not in $%s (%s)", EnvAgentBinDir, dir)}
	}
	if pin := pinFor(name); pin != "" {
		return pin, nil
	}
	path, desktop, lookErr := lookPath(name)
	if lookErr == nil {
		return path, nil
	}
	for _, loc := range locations(name) {
		if isExecutable(loc) && !isDesktopApp(loc) {
			return loc, nil
		}
	}
	if desktop != "" {
		return "", &exec.Error{Name: name, Err: &DesktopAppError{Path: desktop}}
	}
	return "", lookErr
}

// DesktopAppError reports that the only executable named like a harness
// was a desktop GUI app, which must never be exec'd as one.
type DesktopAppError struct{ Path string }

func (e *DesktopAppError) Error() string {
	return e.Path + " is a desktop app, not the CLI"
}

// lookPath is exec.LookPath that walks past desktop apps: it returns the
// first executable on PATH that isn't one, and the first desktop app it
// skipped (for the error). An empty PATH entry means the current
// directory, which (as exec.LookPath since Go 1.19) is never searched.
func lookPath(name string) (path, desktop string, err error) {
	if strings.Contains(name, "/") {
		p, err := exec.LookPath(name)
		return p, "", err
	}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" || !filepath.IsAbs(dir) {
			continue
		}
		p := filepath.Join(dir, name)
		if !isExecutable(p) {
			continue
		}
		if isDesktopApp(p) {
			if desktop == "" {
				desktop = p
			}
			continue
		}
		return p, desktop, nil
	}
	return "", desktop, &exec.Error{Name: name, Err: exec.ErrNotFound}
}

// pinFor returns the pinned path for the harness whose binary is name,
// when the pin still holds a usable executable; "" otherwise.
func pinFor(name string) string {
	h, ok := harnesscatalog.ByBin(name)
	if !ok {
		return ""
	}
	pin := harnesspin.Lookup(harnesspin.Home(), h.ID)
	if pin == "" || !isExecutable(pin) || isDesktopApp(pin) {
		return ""
	}
	return pin
}

// IsDesktopApp reports whether path is a desktop GUI app's executable
// rather than a CLI (see isDesktopApp). Never exec one as a harness.
func IsDesktopApp(path string) bool { return isDesktopApp(path) }

// isDesktopApp reports whether path (after symlinks) is an Electron
// desktop app's executable rather than a CLI: on Linux the app's directory
// holds chrome-sandbox or resources/app.asar; on macOS the enclosing
// X.app/Contents/MacOS/ sits next to an Electron framework. Native CLIs
// that macOS packages as an .app (codex's CodexCLI.app) carry neither, so
// they stay eligible.
func isDesktopApp(path string) bool {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	dir := filepath.Dir(real)
	for _, tell := range []string{"chrome-sandbox", filepath.Join("resources", "app.asar")} {
		if _, err := os.Stat(filepath.Join(dir, tell)); err == nil {
			return true
		}
	}
	if contents, ok := strings.CutSuffix(dir, string(filepath.Separator)+"MacOS"); ok && strings.HasSuffix(contents, ".app"+string(filepath.Separator)+"Contents") {
		if _, err := os.Stat(filepath.Join(contents, "Frameworks", "Electron Framework.framework")); err == nil {
			return true
		}
	}
	return false
}

// Resolve returns the path an adapter should exec for name: Find's answer
// when it has one; else, with $MADS_AGENT_BIN_DIR set, $MADS_AGENT_BIN_DIR/
// <name> anyway (it doesn't exist, so exec fails fast with "no such file"
// and never consults PATH); else, when PATH's only hit is a desktop app, a
// path that can't exist and says so ("<app> (desktop app, not the CLI)"),
// so exec fails rather than opening the app's window; else the bare name,
// so exec's PATH lookup and its "not found" error read as they always have.
//
// Every provider adapter must default its binary through Resolve rather
// than a bare name or Find-then-bare-name: a bare name is resolved by exec
// against PATH, which would walk straight past $MADS_AGENT_BIN_DIR to a real
// harness in a hermetic test — and to a desktop app on PATH.
func Resolve(name string) string {
	p, err := Find(name)
	if err == nil {
		return p
	}
	if dir := agentBinDir(name); dir != "" {
		return filepath.Join(dir, name)
	}
	var d *DesktopAppError
	if errors.As(err, &d) {
		return d.Path + " (desktop app, not the CLI)"
	}
	return name
}

func isExecutable(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}
