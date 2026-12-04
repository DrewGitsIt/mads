// Package shellenv gives a mads service the environment the user's own
// terminal has. A desktop-launched mads (launchd, systemd, a .desktop
// launcher, the app) starts with a minimal PATH. Every directory a harness
// installer uses (~/.local/bin, nvm's npm globals, Homebrew) is added by
// the user's shell rc files, so without this mads can't find the harness
// the user runs, and an npm-installed one can't find `node` when spawned
// (docs/HARNESS-DETECTION-DESIGN.md, D1).
//
// Apply runs the user's login shell once (the technique VS Code uses),
// keeps PATH and the supported harnesses' config-home variables
// (agentenv.HarnessHomeVars), and applies them to this process's
// environment before the provider registry is built. Lookup (binlocate),
// preflight and every adapter's child env (agentenv.Build over
// os.Environ()) then see them with no per-call plumbing. The result is
// cached in $MADS_HOME/shellenv.json, keyed by the shell and its rc files.
//
// Never adopted: anything outside that allowlist. rc files export secrets
// and session junk; agentenv's isolation rules still govern spawns.
package shellenv

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/agentenv"
	"github.com/drewkidwell/mads/pkg/binlocate"
)

// EnvDisable, set to "off", skips capture entirely.
const EnvDisable = "MADS_SHELL_ENV"

// CacheFile is the cache's name under $MADS_HOME.
const CacheFile = "shellenv.json"

const (
	defaultTimeout = 10 * time.Second
	defaultMaxAge  = 24 * time.Hour
	beginMarker    = "__MADS_SHELLENV_BEGIN__"
	endMarker      = "__MADS_SHELLENV_END__"
)

// rcFiles are the startup files whose change invalidates the cache, for
// the shells people actually use. Missing files count too: creating one
// changes the key.
var rcFiles = []string{
	".profile", ".bash_profile", ".bash_login", ".bashrc",
	".zshenv", ".zprofile", ".zshrc", ".zlogin",
	".config/fish/config.fish",
}

// Snapshot is what a capture keeps, and what the cache file holds.
type Snapshot struct {
	Shell      string            `json:"shell"`
	PATH       string            `json:"path"`
	Vars       map[string]string `json:"vars,omitempty"`
	CapturedAt time.Time         `json:"captured_at"`
	Key        string            `json:"key"`
}

// Source says where Apply's answer came from.
type Source string

const (
	SourceCaptured Source = "captured" // ran the shell just now
	SourceCache    Source = "cache"    // a fresh cache entry
	SourceSkipped  Source = "skipped"  // hermetic or disabled: nothing applied
	SourceFailed   Source = "failed"   // capture failed: process env unchanged
)

// Result reports what Apply did, for logs and the preflight row.
type Result struct {
	Snapshot
	Source Source
	// Err is set for SourceFailed (why), and for SourceSkipped (the reason,
	// not a failure).
	Err error
	// AddedPATH lists the directories the shell's PATH added to this
	// process's; Adopted names the variables Apply set.
	AddedPATH []string
	Adopted   []string
}

// Options configures Apply. The zero value is production behaviour except
// MadsHome, which, when empty, disables the cache.
type Options struct {
	MadsHome string
	// Shell overrides LoginShell.
	Shell   string
	Timeout time.Duration
	MaxAge  time.Duration
	Now     func() time.Time
	// Force skips the cache and runs the shell (Settings' Rescan).
	Force bool
	// Getenv and Setenv default to os.Getenv and os.Setenv.
	Getenv func(string) string
	Setenv func(string, string) error
}

func (o *Options) defaults() {
	if o.Timeout == 0 {
		o.Timeout = defaultTimeout
	}
	if o.MaxAge == 0 {
		o.MaxAge = defaultMaxAge
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.Setenv == nil {
		o.Setenv = os.Setenv
	}
	if o.Shell == "" {
		o.Shell = LoginShell()
	}
}

// Apply captures (or loads) the user's shell environment and applies it to
// this process: PATH becomes the shell's directories followed by any of the
// process's own it didn't have, and each harness config-home variable the
// shell sets is adopted unless the process already sets it (an explicit
// value wins). Call it once, at service start, before anything resolves a
// harness binary. It never fails the caller: a failed capture leaves the
// environment as it was and says why in Result.
func Apply(ctx context.Context, opts Options) Result {
	opts.defaults()
	if dir := opts.Getenv(binlocate.EnvAgentBinDir); dir != "" {
		return Result{Source: SourceSkipped, Err: fmt.Errorf("$%s is set (hermetic run)", binlocate.EnvAgentBinDir)}
	}
	if opts.Getenv(EnvDisable) == "off" {
		return Result{Source: SourceSkipped, Err: fmt.Errorf("$%s=off", EnvDisable)}
	}

	key := cacheKey(opts.Shell, opts.Getenv("HOME"))
	cachePath := ""
	if opts.MadsHome != "" {
		cachePath = filepath.Join(opts.MadsHome, CacheFile)
	}
	snap, source := Snapshot{}, SourceCaptured
	if cached, ok := readCache(cachePath); !opts.Force && ok && cached.Key == key && opts.Now().Sub(cached.CapturedAt) < opts.MaxAge {
		snap, source = cached, SourceCache
	} else {
		path, vars, err := Capture(ctx, opts.Shell, opts.Timeout)
		if err != nil {
			return Result{Snapshot: Snapshot{Shell: opts.Shell}, Source: SourceFailed, Err: err}
		}
		snap = Snapshot{Shell: opts.Shell, PATH: path, Vars: vars, CapturedAt: opts.Now(), Key: key}
		writeCache(cachePath, snap) // best effort: no cache just means capturing next start
	}

	res := Result{Snapshot: snap, Source: source}
	merged, added := MergePATH(snap.PATH, opts.Getenv("PATH"))
	if len(added) > 0 || merged != opts.Getenv("PATH") {
		if err := opts.Setenv("PATH", merged); err != nil {
			return Result{Snapshot: snap, Source: SourceFailed, Err: fmt.Errorf("set PATH: %w", err)}
		}
	}
	res.AddedPATH = added
	for _, name := range agentenv.HarnessHomeVars {
		v, ok := snap.Vars[name]
		if !ok || v == "" || opts.Getenv(name) != "" {
			continue
		}
		if err := opts.Setenv(name, v); err == nil {
			res.Adopted = append(res.Adopted, name)
		}
	}
	return res
}

// Summary is a one-line description for logs and the preflight row.
func (r Result) Summary() string {
	switch r.Source {
	case SourceSkipped:
		return "shell environment not read: " + r.Err.Error()
	case SourceFailed:
		return fmt.Sprintf("couldn't read %s's environment (%v): using mads's own PATH", r.Shell, r.Err)
	}
	s := fmt.Sprintf("PATH from %s login shell", r.Shell)
	if r.Source == SourceCache {
		s += fmt.Sprintf(" (cached %s)", r.CapturedAt.Format(time.RFC3339))
	}
	if len(r.AddedPATH) > 0 {
		s += fmt.Sprintf("; added %d dirs", len(r.AddedPATH))
	}
	if len(r.Adopted) > 0 {
		s += "; adopted " + strings.Join(r.Adopted, ", ")
	}
	return s
}

// LoginShell is $SHELL, else the user's passwd entry (a GUI launch can
// leave $SHELL unset), else /bin/sh.
func LoginShell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	if u, err := user.Current(); err == nil {
		if s := passwdShell(u.Username); s != "" {
			return s
		}
	}
	return "/bin/sh"
}

func passwdShell(username string) string {
	data, err := os.ReadFile("/etc/passwd")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(data), "\n") {
		f := strings.Split(line, ":")
		if len(f) == 7 && f[0] == username {
			return f[6]
		}
	}
	return ""
}

// Capture runs shell as an interactive login shell (rc files that set up
// nvm and friends often only run interactively) with stdin closed, in its
// own process group killed whole on timeout, and returns its PATH and the
// harness config-home variables it sets. Markers fence `env`'s output off
// from whatever the rc files print. `echo` works in sh, bash, zsh and fish
// alike; env is named by absolute path (the one every `#!/usr/bin/env`
// shebang relies on) so a PATH the rc files mangled, or a shell function
// named env, can't break the capture.
func Capture(ctx context.Context, shell string, timeout time.Duration) (path string, vars map[string]string, err error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	script := "echo " + beginMarker + "; /usr/bin/env; echo " + endMarker
	cmd := exec.CommandContext(ctx, shell, "-i", "-l", "-c", script)
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	runErr := cmd.Run()
	if ctx.Err() != nil {
		return "", nil, fmt.Errorf("%s timed out after %s", shell, timeout)
	}
	env, ok := parseEnvBlock(out.Bytes())
	if !ok {
		if runErr != nil {
			return "", nil, fmt.Errorf("%s: %w", shell, runErr)
		}
		return "", nil, errors.New(shell + " printed no environment")
	}
	// A non-zero exit after a complete block (an rc file's last command
	// failing) still gave us the environment; use it.
	path, ok = env["PATH"]
	if !ok || path == "" {
		return "", nil, errors.New(shell + " has no PATH")
	}
	vars = map[string]string{}
	for _, name := range agentenv.HarnessHomeVars {
		if v, ok := env[name]; ok {
			vars[name] = v
		}
	}
	return path, vars, nil
}

// parseEnvBlock reads the KEY=VALUE lines between the markers. A
// multi-line value's continuation lines don't parse as names and are
// skipped; only the first occurrence of a name counts.
func parseEnvBlock(out []byte) (map[string]string, bool) {
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	in, done := false, false
	env := map[string]string{}
	for sc.Scan() {
		line := strings.TrimRight(sc.Text(), "\r")
		switch {
		case line == beginMarker:
			in = true
			continue
		case line == endMarker && in:
			done = true
		}
		if done {
			break
		}
		if !in {
			continue
		}
		name, value, ok := strings.Cut(line, "=")
		if !ok || !validName(name) {
			continue
		}
		if _, seen := env[name]; !seen {
			env[name] = value
		}
	}
	return env, done
}

func validName(s string) bool {
	if s == "" {
		return false
	}
	for i, r := range s {
		if r == '_' || (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (i > 0 && r >= '0' && r <= '9') {
			continue
		}
		return false
	}
	return true
}

// MergePATH puts the shell's directories first (they are what the user's
// terminal searches, in its order), then the process's own that the shell
// lacks. Empty and relative entries are dropped from both: exec.LookPath
// never searches them. added lists the shell directories the process
// didn't have.
func MergePATH(shellPATH, procPATH string) (merged string, added []string) {
	proc := absDirs(procPATH)
	var out []string
	for _, d := range absDirs(shellPATH) {
		if slices.Contains(out, d) {
			continue
		}
		out = append(out, d)
		if !slices.Contains(proc, d) {
			added = append(added, d)
		}
	}
	for _, d := range proc {
		if !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return strings.Join(out, string(os.PathListSeparator)), added
}

func absDirs(p string) []string {
	var out []string
	for _, d := range filepath.SplitList(p) {
		if d != "" && filepath.IsAbs(d) {
			out = append(out, d)
		}
	}
	return out
}

// cacheKey hashes the shell and each rc file's size and mtime (or its
// absence), so editing, creating or deleting one invalidates the cache.
func cacheKey(shell, home string) string {
	h := sha256.New()
	_, _ = fmt.Fprintf(h, "shell=%s\n", shell)
	for _, rc := range rcFiles {
		info, err := os.Stat(filepath.Join(home, rc))
		if err != nil {
			_, _ = fmt.Fprintf(h, "%s=-\n", rc)
			continue
		}
		_, _ = fmt.Fprintf(h, "%s=%d/%d\n", rc, info.Size(), info.ModTime().UnixNano())
	}
	return hex.EncodeToString(h.Sum(nil))[:32]
}

func readCache(path string) (Snapshot, bool) {
	if path == "" {
		return Snapshot{}, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Snapshot{}, false
	}
	var s Snapshot
	if json.Unmarshal(data, &s) != nil || s.PATH == "" {
		return Snapshot{}, false
	}
	return s, true
}

func writeCache(path string, s Snapshot) {
	if path == "" {
		return
	}
	data, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, path)
	}
}
