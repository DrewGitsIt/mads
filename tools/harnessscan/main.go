//go:build perf

// Command harnessscan is a SPIKE (not product code): it inventories every
// agent harness install on this device and compares three answers per
// harness —
//
//   - every install that exists (all PATH dirs from both this process and
//     the user's login shell, plus vendor install locations), deduped by
//     realpath, each with its install channel, version, and a GUI-app guard;
//   - which one the user actually runs (first hit on the login shell's
//     PATH, plus any alias/function the interactive shell wraps it in);
//   - which one mads drives today (pkg/binlocate.Find under this
//     process's environment).
//
// plus the config/auth home each one reads. A mismatch between "user runs"
// and "mads drives" is the bug class this spike exists to surface.
//
//	go run -tags perf ./tools/harnessscan            # table
//	go run -tags perf ./tools/harnessscan -json      # machine-readable
package main

import (
	"bytes"
	"context"
	"debug/elf"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/harnesscatalog"
	"github.com/drewkidwell/mads/pkg/harnessinv"
	"github.com/drewkidwell/mads/pkg/shellenv"
)

// install is one concrete binary on disk.
type install struct {
	Path     string   `json:"path"`     // first path it was found at
	Aliases  []string `json:"aliases"`  // other paths resolving to the same file
	Realpath string   `json:"realpath"` // symlinks resolved
	Channel  string   `json:"channel"`  // inferred install channel
	GUI      bool     `json:"gui"`      // an Electron/desktop app, not a CLI — never exec'd
	Version  string   `json:"version"`  // first line of --version
	OnShell  bool     `json:"on_shell"` // reachable via the login shell's PATH
	OnProc   bool     `json:"on_proc"`  // reachable via this process's PATH
	Source   string   `json:"source"`   // shell-path | proc-path | known-location
	Err      string   `json:"err,omitempty"`
}

type result struct {
	ID          string    `json:"id"`
	Display     string    `json:"display"`
	Supported   bool      `json:"supported"`
	Installs    []install `json:"installs"`
	UserRuns    string    `json:"user_runs,omitempty"`   // realpath of the login shell's first hit
	ShellWrap   string    `json:"shell_wrap,omitempty"`  // alias/function wrapping the name
	MadsDrives  string    `json:"mads_drives,omitempty"` // realpath binlocate.Find picks
	ConfigHome  string    `json:"config_home,omitempty"`
	ConfigFound bool      `json:"config_found"`
	AuthFound   []string  `json:"auth_found,omitempty"`
	AuthNote    string    `json:"auth_note,omitempty"`
	Findings    []string  `json:"findings,omitempty"`
}

func main() {
	asJSON := flag.Bool("json", false, "emit JSON")
	applyShellEnv := flag.Bool("shellenv", false, "first apply pkg/shellenv as the router does at start (cache under a temp MADS_HOME), so 'mads drives' shows post-D1 behaviour")
	inventory := flag.Bool("inventory", false, "print pkg/harnessinv's inventory (what the product reports) instead of the spike's comparison")
	flag.Parse()
	ctx := context.Background()
	if *applyShellEnv {
		home, _ := os.MkdirTemp("", "harnessscan")
		defer os.RemoveAll(home)
		r := shellenv.Apply(ctx, shellenv.Options{MadsHome: home})
		fmt.Fprintln(os.Stderr, "shellenv:", r.Summary())
	}
	if *inventory {
		printInventory(ctx, *asJSON)
		return
	}

	shell := loginShell()
	shellPath, shellErr := loginShellPATH(ctx, shell)
	procPath := os.Getenv("PATH")
	wraps := shellWraps(ctx, shell)

	var results []result
	for _, h := range harnesscatalog.All() {
		r := scan(ctx, h, splitPath(shellPath), splitPath(procPath))
		if w := wraps[h.Bin]; w != "" {
			r.ShellWrap = w
		}
		if len(r.Installs) == 0 && !r.ConfigFound {
			continue
		}
		r.Findings = findings(r)
		results = append(results, r)
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(map[string]any{"shell": shell, "shell_path_err": errString(shellErr),
			"shell_path": shellPath, "proc_path": procPath, "harnesses": results})
		return
	}
	printTable(shell, shellPath, shellErr, procPath, results)
}

func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// loginShell is $SHELL, else the passwd entry's shell (a GUI launch can
// leave $SHELL unset), else /bin/sh.
func loginShell() string {
	if s := os.Getenv("SHELL"); s != "" {
		return s
	}
	if u, err := user.Current(); err == nil {
		if data, err := os.ReadFile("/etc/passwd"); err == nil {
			for _, line := range strings.Split(string(data), "\n") {
				f := strings.Split(line, ":")
				if len(f) == 7 && f[0] == u.Username && f[6] != "" {
					return f[6]
				}
			}
		}
	}
	return "/bin/sh"
}

const marker = "__MADS_SCAN__"

// loginShellPATH asks the user's login+interactive shell for its PATH —
// the PATH their terminal has, which a desktop-launched mads does not
// (nvm, Homebrew, ~/.local/bin are all added by shell rc files). Same
// technique VS Code uses. Markers fence the value off from rc-file noise.
func loginShellPATH(ctx context.Context, shell string) (string, error) {
	out, err := runShell(ctx, shell, []string{"-ilc"}, `printf '\n`+marker+`%s`+marker+`\n' "$PATH"`)
	if err != nil {
		return "", err
	}
	re := regexp.MustCompile(marker + `(.*?)` + marker)
	m := re.FindStringSubmatch(out)
	if m == nil {
		return "", fmt.Errorf("no PATH marker in shell output")
	}
	return m[1], nil
}

// shellWraps reports aliases/functions the interactive shell puts in front
// of each catalog binary name — e.g. `alias claude='claude --flag'` means
// the user's "claude" is not the bare binary.
func shellWraps(ctx context.Context, shell string) map[string]string {
	var b strings.Builder
	for _, h := range harnesscatalog.All() {
		fmt.Fprintf(&b, "printf '%s%s\\t'; type %s 2>/dev/null | head -1; ", marker, h.Bin, h.Bin)
	}
	out, err := runShell(ctx, shell, []string{"-ic"}, b.String())
	wraps := map[string]string{}
	if err != nil {
		return wraps
	}
	for _, line := range strings.Split(out, "\n") {
		rest, ok := strings.CutPrefix(strings.TrimSpace(line), marker)
		if !ok {
			continue
		}
		name, desc, _ := strings.Cut(rest, "\t")
		if strings.Contains(desc, "alias") || strings.Contains(desc, "function") {
			wraps[name] = strings.TrimSpace(desc)
		}
	}
	return wraps
}

func runShell(ctx context.Context, shell string, flags []string, script string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, shell, append(flags, script)...)
	cmd.Stdin = nil
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

func splitPath(p string) []string {
	var dirs []string
	for _, d := range filepath.SplitList(p) {
		if d != "" {
			dirs = append(dirs, d)
		}
	}
	return dirs
}

func expand(p string) string {
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home, _ := os.UserHomeDir()
		return filepath.Join(home, rest)
	}
	if p == "~" {
		home, _ := os.UserHomeDir()
		return home
	}
	return p
}

func isExec(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0
}

func realpath(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		if abs, err := filepath.Abs(r); err == nil {
			return abs
		}
		return r
	}
	return p
}

func scan(ctx context.Context, h harnesscatalog.Harness, shellDirs, procDirs []string) result {
	r := result{ID: h.ID, Display: h.DisplayName, Supported: h.Adapter != ""}
	for _, a := range h.Auth {
		if a.Note != "" {
			r.AuthNote = a.Note
		}
	}
	byReal := map[string]*install{}
	var order []string
	add := func(p, source string, onShell, onProc bool) {
		if !isExec(p) {
			return
		}
		rp := realpath(p)
		if in, ok := byReal[rp]; ok {
			if p != in.Path && !contains(in.Aliases, p) {
				in.Aliases = append(in.Aliases, p)
			}
			in.OnShell = in.OnShell || onShell
			in.OnProc = in.OnProc || onProc
			return
		}
		byReal[rp] = &install{Path: p, Realpath: rp, Source: source, OnShell: onShell, OnProc: onProc}
		order = append(order, rp)
	}
	for _, d := range shellDirs {
		p := filepath.Join(d, h.Bin)
		add(p, "shell-path", true, contains(procDirs, d))
		if r.UserRuns == "" && isExec(p) {
			r.UserRuns = realpath(p)
		}
	}
	for _, d := range procDirs {
		add(filepath.Join(d, h.Bin), "proc-path", contains(shellDirs, d), true)
	}
	for _, loc := range h.ExpandedLocations(nil) {
		add(loc, "known-location", false, false)
	}
	for _, c := range h.Copies {
		if g, ok := harnesscatalog.Expand(c.Glob, nil); ok {
			matches, _ := filepath.Glob(g)
			for _, m := range matches {
				add(m, "copy:"+c.Role, false, false)
			}
		}
	}
	if p, err := binlocate.Find(h.Bin); err == nil {
		r.MadsDrives = realpath(p)
	}
	for _, rp := range order {
		in := byReal[rp]
		if in.Channel = h.ChannelOf(rp); in.Channel == "" {
			in.Channel = channel(rp)
		}
		in.GUI = isGUIApp(rp)
		if in.GUI {
			in.Version = "(desktop app — not exec'd)"
		} else {
			in.Version, in.Err = version(ctx, rp)
		}
		r.Installs = append(r.Installs, *in)
	}

	if home := h.ConfigHome(nil); home != "" {
		r.ConfigHome = home
		if info, err := os.Stat(home); err == nil && info.IsDir() {
			r.ConfigFound = true
		}
		for _, a := range h.Auth {
			p := filepath.Join(home, a.File)
			if strings.HasPrefix(a.File, "/") || strings.HasPrefix(a.File, "~/") || strings.HasPrefix(a.File, "${") {
				if ap, ok := harnesscatalog.Expand(a.File, nil); ok {
					p = ap
				}
			}
			if _, err := os.Stat(p); err == nil {
				r.AuthFound = append(r.AuthFound, a.File+" ("+a.Means+")")
			}
		}
	}
	return r
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// channel infers how a binary was installed from where its realpath lives.
func channel(rp string) string {
	home, _ := os.UserHomeDir()
	rel := strings.TrimPrefix(rp, home)
	switch {
	case strings.Contains(rp, "/.nvm/versions/node/"):
		return "npm (nvm " + strings.Split(strings.Split(rp, "/.nvm/versions/node/")[1], "/")[0] + ")"
	case strings.Contains(rp, "/node_modules/"):
		return "npm global"
	case strings.Contains(rp, "/Cellar/") || strings.Contains(rp, "/Caskroom/") || strings.Contains(rp, "linuxbrew"):
		return "homebrew"
	case strings.Contains(rp, ".app/Contents/"):
		return "macOS app bundle (" + appName(rp) + ")"
	case strings.HasPrefix(rp, "/usr/lib/") || strings.HasPrefix(rp, "/opt/"):
		if pkg := dpkgOwner(rp); pkg != "" {
			return "system package (" + pkg + ")"
		}
		return "system dir"
	case strings.HasPrefix(rel, "/.local/share/claude/versions/"):
		return "claude native installer (self-updating)"
	case strings.HasPrefix(rel, "/.codex/packages/standalone/"):
		return "codex standalone installer"
	case strings.HasPrefix(rel, "/.cargo/bin/"):
		return "cargo"
	case strings.HasPrefix(rel, "/go/bin/"):
		return "go install"
	case strings.HasPrefix(rel, "/.local/"):
		return "user-local (installer script?)"
	case strings.HasPrefix(rp, "/usr/bin/") || strings.HasPrefix(rp, "/usr/local/bin/"):
		if pkg := dpkgOwner(rp); pkg != "" {
			return "system package (" + pkg + ")"
		}
		return "system dir"
	}
	return "unknown"
}

func appName(rp string) string {
	i := strings.Index(rp, ".app/")
	return filepath.Base(rp[:i+4])
}

func dpkgOwner(p string) string {
	if runtime.GOOS != "linux" {
		return ""
	}
	if _, err := exec.LookPath("dpkg-query"); err != nil {
		return ""
	}
	out, err := exec.Command("dpkg-query", "-S", p).Output()
	if err != nil {
		return ""
	}
	pkg, _, _ := strings.Cut(strings.TrimSpace(string(out)), ":")
	return pkg
}

// isGUIApp guards against exec'ing a desktop app that happens to share the
// CLI's name (Goose Desktop's deb installs /usr/bin/goose → the Electron
// binary). Electron/Chromium apps ship chrome-sandbox or resources/app.asar
// next to the executable; on Linux an ELF importing libgtk is also a tell.
func isGUIApp(rp string) bool {
	dir := filepath.Dir(rp)
	for _, tell := range []string{"chrome-sandbox", "resources/app.asar", "libffmpeg.so", "snapshot_blob.bin"} {
		if _, err := os.Stat(filepath.Join(dir, tell)); err == nil {
			return true
		}
	}
	if strings.Contains(rp, ".app/Contents/MacOS/") {
		return true
	}
	if f, err := elf.Open(rp); err == nil {
		defer f.Close()
		libs, _ := f.ImportedLibraries()
		for _, l := range libs {
			if strings.HasPrefix(l, "libgtk") {
				return true
			}
		}
	}
	return false
}

func version(ctx context.Context, bin string) (string, string) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "--version")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	line := strings.TrimSpace(strings.SplitN(strings.TrimSpace(string(out)), "\n", 2)[0])
	if err != nil {
		return line, err.Error()
	}
	return line, ""
}

var semverRe = regexp.MustCompile(`\d+\.\d+\.\d+`)

func findings(r result) []string {
	var f []string
	if len(r.Installs) == 0 {
		f = append(f, "config home exists but no binary found — uninstalled, or installed somewhere the catalog doesn't know")
		return f
	}
	if r.MadsDrives == "" {
		f = append(f, "mads would not find this harness (binlocate.Find fails under this process's env)")
	} else if r.UserRuns != "" && r.MadsDrives != r.UserRuns {
		f = append(f, "MISMATCH: user's shell runs "+r.UserRuns+" but mads drives "+r.MadsDrives)
	}
	for _, in := range r.Installs {
		if in.Realpath == r.MadsDrives && in.GUI {
			f = append(f, "DANGER: mads would exec a desktop GUI app as the harness ("+in.Realpath+")")
		}
	}
	versions := map[string]bool{}
	cli := 0
	for _, in := range r.Installs {
		if !in.GUI && !strings.HasPrefix(in.Source, "copy:") {
			cli++
			if v := semverRe.FindString(in.Version); v != "" {
				versions[v] = true
			}
		}
	}
	if cli > 1 {
		vs := make([]string, 0, len(versions))
		for v := range versions {
			vs = append(vs, v)
		}
		sort.Strings(vs)
		f = append(f, fmt.Sprintf("%d CLI installs (versions %s) — which one is 'the' harness is ambiguous", cli, strings.Join(vs, ", ")))
	}
	for _, in := range r.Installs {
		if in.OnShell && !in.OnProc {
			f = append(f, "only reachable via the login shell's PATH: "+in.Path+" (a desktop-launched mads won't see it without shell-PATH capture)")
		}
		if strings.HasPrefix(in.Source, "copy:") {
			f = append(f, "reported, never chosen ("+strings.TrimPrefix(in.Source, "copy:")+"): "+in.Path)
			continue
		}
		if !in.OnShell && !in.OnProc && in.Source == "known-location" && !in.GUI {
			f = append(f, "off-PATH install only binlocate-style known locations find: "+in.Path)
		}
	}
	if r.ShellWrap != "" {
		f = append(f, "shell wraps the name: "+r.ShellWrap)
	}
	return f
}

func printTable(shell, shellPath string, shellErr error, procPath string, results []result) {
	fmt.Printf("login shell: %s\n", shell)
	if shellErr != nil {
		fmt.Printf("  shell PATH capture FAILED: %v\n", shellErr)
	}
	onlyShell := diffDirs(splitPath(shellPath), splitPath(procPath))
	onlyProc := diffDirs(splitPath(procPath), splitPath(shellPath))
	fmt.Printf("PATH dirs only in login shell: %v\nPATH dirs only in this process: %v\n\n", onlyShell, onlyProc)
	for _, r := range results {
		tag := "not supported by mads"
		if r.Supported {
			tag = "mads adapter"
		}
		fmt.Printf("== %s (%s) [%s]\n", r.Display, r.ID, tag)
		for _, in := range r.Installs {
			mark := "  "
			if in.Realpath == r.UserRuns && in.Realpath == r.MadsDrives {
				mark = "U*"
			} else if in.Realpath == r.UserRuns {
				mark = "U "
			} else if in.Realpath == r.MadsDrives {
				mark = " *"
			}
			fmt.Printf("  %s %-60s %-28s %s\n", mark, in.Path, truncate(in.Version, 28), in.Channel)
			if in.Realpath != in.Path {
				fmt.Printf("       → %s\n", in.Realpath)
			}
			if len(in.Aliases) > 0 {
				fmt.Printf("       also at %s\n", strings.Join(in.Aliases, ", "))
			}
		}
		auth := "none found"
		if len(r.AuthFound) > 0 {
			auth = strings.Join(r.AuthFound, ", ")
		}
		if r.ConfigHome != "" {
			fmt.Printf("     config %s (exists=%v) auth: %s", r.ConfigHome, r.ConfigFound, auth)
			if r.AuthNote != "" {
				fmt.Printf(" [%s]", r.AuthNote)
			}
			fmt.Println()
		}
		for _, f := range r.Findings {
			fmt.Printf("     ! %s\n", f)
		}
		fmt.Println()
	}
	fmt.Println("legend: U = user's login shell runs this, * = mads (binlocate) drives this")
}

func diffDirs(a, b []string) []string {
	var out []string
	for _, d := range a {
		if !contains(b, d) && !contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n-1] + "…"
}

func printInventory(ctx context.Context, asJSON bool) {
	home, _ := os.MkdirTemp("", "harnessinv")
	defer os.RemoveAll(home)
	start := time.Now()
	inv := harnessinv.NewScanner(harnessinv.Options{MadsHome: home}).Scan(ctx)
	if asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(inv)
		return
	}
	for _, h := range inv.Harnesses {
		kind := "detect-only"
		if h.Adapter != "" {
			kind = "adapter " + h.Adapter
		}
		fmt.Printf("== %s [%s]\n", h.DisplayName, kind)
		for _, c := range h.Copies {
			mark := "  "
			if c.Chosen {
				mark = "->"
			}
			v := c.Version
			if c.DesktopApp {
				v = "(desktop app)"
			} else if v == "" {
				v = "? " + c.VersionError
			}
			role := string(c.Source)
			if c.Role != "" {
				role += ":" + c.Role
			}
			fmt.Printf("  %s %-62s %-14s %-18s %s\n", mark, c.Path, truncate(v, 14), c.Channel, role)
		}
		if h.ChosenBy != "" {
			fmt.Printf("     chosen by %s\n", h.ChosenBy)
		}
		if h.ConfigHome != "" {
			var found []string
			for _, a := range h.Auth {
				if a.Found {
					found = append(found, a.File+" ("+a.Means+")")
				}
			}
			fmt.Printf("     config %s exists=%v auth=%v\n", h.ConfigHome, h.ConfigFound, found)
		}
		for _, n := range h.Notices {
			fmt.Printf("     ! [%s] %s\n", n.Code, n.Text)
		}
	}
	fmt.Printf("scanned in %s\n", time.Since(start).Round(time.Millisecond))
}
