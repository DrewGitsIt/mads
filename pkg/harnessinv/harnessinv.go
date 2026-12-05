// Package harnessinv is the device's harness inventory
// (docs/HARNESS-DETECTION-DESIGN.md D3): for every pkg/harnesscatalog
// entry, every copy installed on this device, each with its install
// channel, fingerprint, version and whether it's a desktop app, plus the
// one copy mads drives, the harness's config home and its sign-in markers.
//
// The chosen copy is pkg/binlocate.Find's answer (pin, then PATH, then
// known locations), reported, never recomputed: the inventory and the
// adapters can't disagree about which binary mads runs.
//
// Versions are probed only when a copy's fingerprint (realpath, size,
// mtime) is new. Self-updating harnesses swap their binary in place (codex's
// daemon hourly; claude, goose and others on their own schedules), which
// changes the fingerprint, so a re-scan is a stat per copy plus a probe
// per changed one. Results persist in $MADS_HOME/harness-versions.json.
//
// Scan reads the process environment. Services run pkg/shellenv.Apply at
// start, so PATH and the config-home variables are the user's shell's.
package harnessinv

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/harnesscatalog"
	"github.com/drewkidwell/mads/pkg/harnesspin"
	"github.com/drewkidwell/mads/pkg/hermesinstall"
)

// VersionCacheFile is the probe cache's name under $MADS_HOME.
const VersionCacheFile = "harness-versions.json"

// Source says how a copy was found.
type Source string

const (
	SourcePATH     Source = "path"     // a PATH directory
	SourceLocation Source = "location" // a catalog install location
	SourceCopy     Source = "copy"     // a catalog copy: reported, never chosen
	SourcePin      Source = "pin"      // only the user's pin points here
	SourceBinDir   Source = "bin_dir"  // $MADS_AGENT_BIN_DIR (hermetic runs)
)

// Inventory is one scan's result.
type Inventory struct {
	ScannedAt time.Time `json:"scanned_at"`
	Harnesses []Harness `json:"harnesses"`
}

// Harness is one catalog entry as found on this device. Detect-only
// entries (Adapter == "") appear only when something was found.
type Harness struct {
	ID          string `json:"id"`
	DisplayName string `json:"display_name"`
	// Adapter is the provider name mads drives this harness through; empty
	// for a harness mads can only detect.
	Adapter string `json:"adapter,omitempty"`
	Bin     string `json:"bin"`
	Copies  []Copy `json:"copies"`
	// Chosen is the path mads runs (binlocate.Find), "" when none is
	// usable; ChosenBy says why: "pin", "path" or "location".
	Chosen   string `json:"chosen,omitempty"`
	ChosenBy string `json:"chosen_by,omitempty"`
	// Pin is the user's pinned path, set even when it no longer resolves.
	Pin         string       `json:"pin,omitempty"`
	ConfigHome  string       `json:"config_home,omitempty"`
	ConfigFound bool         `json:"config_found"`
	Auth        []AuthMarker `json:"auth,omitempty"`
	Notices     []Notice     `json:"notices,omitempty"`
	// Update is how the chosen copy is updated, for harnesses mads drives
	// whose catalog entry says: a command (an explicit Update button) or a
	// note. Absent when nothing is chosen or the catalog has no update data.
	Update *UpdatePlan `json:"update,omitempty"`
}

// Copy is one install on disk.
type Copy struct {
	Path     string   `json:"path"`
	Realpath string   `json:"realpath"`
	AlsoAt   []string `json:"also_at,omitempty"`
	Source   Source   `json:"source"`
	// Role names a catalog copy's role ("claude-desktop", "vscode-extension").
	Role    string `json:"role,omitempty"`
	Channel string `json:"channel,omitempty"`
	// DesktopApp marks a GUI app's executable: never probed, never chosen.
	DesktopApp bool      `json:"desktop_app,omitempty"`
	Size       int64     `json:"size"`
	ModTime    time.Time `json:"mod_time"`
	// Version is the parsed version, VersionOutput the probe's first line.
	Version       string `json:"version,omitempty"`
	VersionOutput string `json:"version_output,omitempty"`
	VersionError  string `json:"version_error,omitempty"`
	// Unusable is set when a ReadyCheck refused the copy: running it at
	// all would do harm (hermes without a dependency install), so it
	// wasn't probed and mads won't start it.
	Unusable string `json:"unusable,omitempty"`
	Chosen   bool   `json:"chosen,omitempty"`
}

// AuthMarker is one catalog sign-in marker and whether it was found.
type AuthMarker struct {
	File  string `json:"file"`
	Means string `json:"means"`
	Found bool   `json:"found"`
	Note  string `json:"note,omitempty"`
}

// Notice codes.
const (
	NoticeVersionsDiffer = "versions_differ" // several usable copies at different versions
	NoticePinMissing     = "pin_missing"     // the pinned copy is gone or unusable
	NoticeOnlyDesktopApp = "only_desktop_app"
	NoticeConfigNoBinary = "config_without_binary"
)

// Notice is something the UI should tell the user about a harness.
type Notice struct {
	Code string `json:"code"`
	Text string `json:"text"`
}

// ReadyChecks are run before a copy is version-probed: a non-nil error
// means running the binary at all would do harm, so it isn't probed and
// the error is reported as its version error. hermes: launching hermes-acp
// under a home with no dependency install starts a ~600 MB one
// (pkg/hermesinstall).
var ReadyChecks = map[string]func(path string) error{
	"hermes": func(path string) error { return hermesinstall.Check(path, os.Environ()) },
}

// NoVersionInOutput is a copy's VersionError when the probe ran fine but
// printed nothing the catalog's parser recognizes.
const NoVersionInOutput = "version not found in output"

// ProbeFunc runs a binary's version command and returns its output.
type ProbeFunc func(ctx context.Context, path string, args []string) (string, error)

// Options configures a Scanner. Zero values are production behaviour.
type Options struct {
	// MadsHome holds the version cache; "" keeps it in memory only.
	MadsHome string
	// Catalog defaults to harnesscatalog.All().
	Catalog []harnesscatalog.Harness
	Probe   ProbeFunc
	// ProbeTimeout bounds one version probe (default 5 s).
	ProbeTimeout time.Duration
	// Parallel bounds concurrent probes (default 4).
	Parallel int
	Now      func() time.Time
	// Latest configures the Service's latest-version checker.
	Latest LatestOptions
}

// Scanner scans the device, remembering probe results by fingerprint.
type Scanner struct {
	opts  Options
	mu    sync.Mutex
	cache map[string]probeResult
}

type probeResult struct {
	Version  string `json:"version,omitempty"`
	Output   string `json:"output,omitempty"`
	Error    string `json:"error,omitempty"`
	Unusable string `json:"unusable,omitempty"`
}

// NewScanner returns a Scanner with its version cache loaded.
func NewScanner(opts Options) *Scanner {
	if opts.Catalog == nil {
		opts.Catalog = harnesscatalog.All()
	}
	if opts.Probe == nil {
		opts.Probe = runProbe
	}
	if opts.ProbeTimeout == 0 {
		opts.ProbeTimeout = 5 * time.Second
	}
	if opts.Parallel <= 0 {
		opts.Parallel = 4
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	s := &Scanner{opts: opts, cache: map[string]probeResult{}}
	s.loadCache()
	return s
}

// Scan inventories the device. It never fails as a whole: a copy that
// can't be probed carries the error.
func (s *Scanner) Scan(ctx context.Context) Inventory {
	inv := Inventory{ScannedAt: s.opts.Now(), Harnesses: []Harness{}}
	type job struct{ h, c int }
	var jobs []job
	for _, entry := range s.opts.Catalog {
		h := s.collect(entry)
		if h.Adapter == "" && len(h.Copies) == 0 && !h.ConfigFound {
			continue
		}
		hi := len(inv.Harnesses)
		for ci, c := range h.Copies {
			if !c.DesktopApp {
				jobs = append(jobs, job{hi, ci})
			}
		}
		inv.Harnesses = append(inv.Harnesses, h)
	}

	// Probe changed fingerprints, bounded.
	byID := map[string]harnesscatalog.Harness{}
	for _, e := range s.opts.Catalog {
		byID[e.ID] = e
	}
	sem := make(chan struct{}, s.opts.Parallel)
	var wg sync.WaitGroup
	seen := map[string]bool{}
	for _, j := range jobs {
		h := &inv.Harnesses[j.h]
		c := &h.Copies[j.c]
		entry := byID[h.ID]
		key := fingerprint(*c)
		seen[key] = true
		s.mu.Lock()
		cached, hit := s.cache[key]
		s.mu.Unlock()
		if hit {
			applyProbe(c, cached)
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			r := s.probe(ctx, h.Adapter, entry, c.Realpath)
			s.mu.Lock()
			s.cache[key] = r
			s.mu.Unlock()
			applyProbe(c, r)
		}()
	}
	wg.Wait()
	s.saveCache(seen)

	evidence := LoadEvidence(s.opts.MadsHome)
	for i := range inv.Harnesses {
		h := &inv.Harnesses[i]
		h.Notices = notices(*h)
		if h.Adapter == "" {
			continue
		}
		for _, c := range h.Copies {
			if c.Chosen {
				if n, ok := evidence.judge(h.ID, h.DisplayName, c.Version); ok {
					h.Notices = append(h.Notices, n)
				}
			}
		}
	}
	return inv
}

// collect finds every copy of one harness and the chosen one, without
// probing anything.
func (s *Scanner) collect(entry harnesscatalog.Harness) Harness {
	// Copies is never nil: an absent harness encodes as [], not null.
	h := Harness{ID: entry.ID, DisplayName: entry.DisplayName, Adapter: entry.Adapter, Bin: entry.Bin, Copies: []Copy{}}
	byReal := map[string]int{}
	add := func(p string, src Source, role string) {
		if !isExecutable(p) {
			return
		}
		rp := realpath(p)
		if i, ok := byReal[rp]; ok {
			if p != h.Copies[i].Path && !slices.Contains(h.Copies[i].AlsoAt, p) {
				h.Copies[i].AlsoAt = append(h.Copies[i].AlsoAt, p)
			}
			return
		}
		info, err := os.Stat(rp)
		if err != nil {
			return
		}
		c := Copy{Path: p, Realpath: rp, Source: src, Role: role, Size: info.Size(), ModTime: info.ModTime().UTC()}
		c.Channel = entry.ChannelOf(rp)
		c.DesktopApp = binlocate.IsDesktopApp(p)
		byReal[rp] = len(h.Copies)
		h.Copies = append(h.Copies, c)
	}

	if dir := os.Getenv(binlocate.EnvAgentBinDir); dir != "" {
		// Hermetic: exactly what binlocate would see, nothing else.
		add(filepath.Join(dir, entry.Bin), SourceBinDir, "")
	} else {
		for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
			if dir != "" && filepath.IsAbs(dir) {
				add(filepath.Join(dir, entry.Bin), SourcePATH, "")
			}
		}
		for _, loc := range entry.ExpandedLocations(nil) {
			add(loc, SourceLocation, "")
		}
		for _, c := range entry.Copies {
			if g, ok := harnesscatalog.Expand(c.Glob, nil); ok {
				matches, _ := filepath.Glob(g)
				for _, m := range matches {
					add(m, SourceCopy, c.Role)
				}
			}
		}
		h.Pin = harnesspin.Lookup(harnesspin.Home(), entry.ID)
		if h.Pin != "" {
			add(h.Pin, SourcePin, "")
		}
	}

	if chosen, err := binlocate.Find(entry.Bin); err == nil {
		rp := realpath(chosen)
		if i, ok := byReal[rp]; ok {
			h.Copies[i].Chosen = true
			h.Chosen = chosen
			if entry.Adapter != "" {
				h.Update = planFor(entry, h.Copies[i])
			}
			switch {
			case h.Pin != "" && realpath(h.Pin) == rp:
				h.ChosenBy = "pin"
			case h.Copies[i].Source == SourceLocation:
				h.ChosenBy = "location"
			default:
				h.ChosenBy = "path"
			}
		}
	}

	if home := entry.ConfigHome(nil); home != "" {
		h.ConfigHome = home
		if info, err := os.Stat(home); err == nil && info.IsDir() {
			h.ConfigFound = true
		}
		for _, a := range entry.Auth {
			p := filepath.Join(home, a.File)
			if strings.HasPrefix(a.File, "/") || strings.HasPrefix(a.File, "~/") || strings.HasPrefix(a.File, "${") {
				if ap, ok := harnesscatalog.Expand(a.File, nil); ok {
					p = ap
				}
			}
			_, err := os.Stat(p)
			h.Auth = append(h.Auth, AuthMarker{File: a.File, Means: a.Means, Found: err == nil, Note: a.Note})
		}
	}
	return h
}

func (s *Scanner) probe(ctx context.Context, adapter string, entry harnesscatalog.Harness, path string) probeResult {
	if ready := ReadyChecks[adapter]; ready != nil {
		if err := ready(path); err != nil {
			return probeResult{Error: "not probed: " + err.Error(), Unusable: err.Error()}
		}
	}
	ctx, cancel := context.WithTimeout(ctx, s.opts.ProbeTimeout)
	defer cancel()
	out, err := s.opts.Probe(ctx, path, entry.Version.Args)
	r := probeResult{Output: firstLine(out)}
	if v, ok := entry.Version.ParseVersion(out); ok {
		r.Version = v
	}
	if err != nil {
		r.Error = err.Error()
	} else if r.Version == "" {
		r.Error = NoVersionInOutput
	}
	return r
}

func applyProbe(c *Copy, r probeResult) {
	c.Version, c.VersionOutput, c.VersionError, c.Unusable = r.Version, r.Output, r.Error, r.Unusable
}

// notices derives what the UI should flag. Copies (role-bearing reported
// installs) and desktop apps don't count toward "several versions": they
// are never candidates.
func notices(h Harness) []Notice {
	var out []Notice
	versions := map[string]bool{}
	candidates := 0
	for _, c := range h.Copies {
		if c.DesktopApp || c.Source == SourceCopy {
			continue
		}
		candidates++
		if c.Version != "" {
			versions[c.Version] = true
		}
	}
	if candidates > 1 && len(versions) > 1 {
		vs := make([]string, 0, len(versions))
		for v := range versions {
			vs = append(vs, v)
		}
		sort.Strings(vs)
		text := fmt.Sprintf("%d copies at different versions (%s)", candidates, strings.Join(vs, ", "))
		if h.Chosen != "" {
			text += "; mads uses " + h.Chosen
		}
		out = append(out, Notice{Code: NoticeVersionsDiffer, Text: text})
	}
	if h.Pin != "" && h.ChosenBy != "pin" {
		out = append(out, Notice{Code: NoticePinMissing, Text: "the pinned copy " + h.Pin + " is gone or isn't usable; mads is using another"})
	}
	if h.Chosen == "" {
		for _, c := range h.Copies {
			if c.DesktopApp {
				out = append(out, Notice{Code: NoticeOnlyDesktopApp, Text: c.Path + " is the desktop app, not the CLI mads runs"})
				break
			}
		}
	}
	if len(h.Copies) == 0 && h.ConfigFound {
		out = append(out, Notice{Code: NoticeConfigNoBinary, Text: h.ConfigHome + " exists but no " + h.Bin + " was found: uninstalled, or installed somewhere mads doesn't look"})
	}
	return out
}

func fingerprint(c Copy) string {
	return fmt.Sprintf("%s|%d|%d", c.Realpath, c.Size, c.ModTime.UnixNano())
}

func (s *Scanner) cachePath() string {
	if s.opts.MadsHome == "" {
		return ""
	}
	return filepath.Join(s.opts.MadsHome, VersionCacheFile)
}

func (s *Scanner) loadCache() {
	p := s.cachePath()
	if p == "" {
		return
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	var c map[string]probeResult
	if json.Unmarshal(data, &c) == nil {
		s.cache = c
	}
}

// saveCache writes the cache. A full scan passes the fingerprints it saw,
// so entries for replaced binaries don't accumulate; a partial lookup
// (Identify) passes nil and prunes nothing.
func (s *Scanner) saveCache(seen map[string]bool) {
	s.mu.Lock()
	if seen != nil {
		for k := range s.cache {
			if !seen[k] {
				delete(s.cache, k)
			}
		}
	}
	data, err := json.MarshalIndent(s.cache, "", "  ")
	s.mu.Unlock()
	p := s.cachePath()
	if p == "" || err != nil {
		return
	}
	if os.MkdirAll(filepath.Dir(p), 0o700) != nil {
		return
	}
	tmp := p + ".tmp"
	if os.WriteFile(tmp, data, 0o600) == nil {
		_ = os.Rename(tmp, p)
	}
}

// runProbe runs path args in its own process group, killed whole on
// timeout (a launcher's helpers must not outlive the probe), stdin closed.
func runProbe(ctx context.Context, path string, args []string) (string, error) {
	cmd := exec.CommandContext(ctx, path, args...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		return string(out), fmt.Errorf("timed out")
	}
	return string(out), err
}

func firstLine(s string) string {
	for _, line := range strings.Split(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

func isExecutable(p string) bool {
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

// Identity is the copy of a harness mads runs, as a session or a change
// event records it.
type Identity struct {
	Harness  string `json:"harness"`
	Path     string `json:"path"`
	Realpath string `json:"realpath"`
	Channel  string `json:"channel,omitempty"`
	Version  string `json:"version,omitempty"`
}

// Identify reports the copy mads runs for the provider registered as
// adapter (binlocate.Find's answer, the same one a spawn just used), with
// its version from the cache when its fingerprint is known, else from one
// probe. False for a provider with no catalog entry (fake) or no usable
// copy. Cheaper than Scan: one stat, usually no exec.
func (s *Scanner) Identify(ctx context.Context, adapter string) (Identity, bool) {
	var entry harnesscatalog.Harness
	found := false
	for _, e := range s.opts.Catalog {
		if e.Adapter != "" && e.Adapter == adapter {
			entry, found = e, true
		}
	}
	if !found {
		return Identity{}, false
	}
	path, err := binlocate.Find(entry.Bin)
	if err != nil {
		return Identity{}, false
	}
	rp := realpath(path)
	info, err := os.Stat(rp)
	if err != nil {
		return Identity{}, false
	}
	c := Copy{Realpath: rp, Size: info.Size(), ModTime: info.ModTime().UTC()}
	key := fingerprint(c)
	s.mu.Lock()
	r, hit := s.cache[key]
	s.mu.Unlock()
	if !hit {
		r = s.probe(ctx, adapter, entry, rp)
		s.mu.Lock()
		s.cache[key] = r
		s.mu.Unlock()
		s.saveCache(nil)
	}
	return Identity{Harness: entry.ID, Path: path, Realpath: rp, Channel: entry.ChannelOf(rp), Version: r.Version}, true
}
