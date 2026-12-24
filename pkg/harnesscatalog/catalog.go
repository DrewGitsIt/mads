// Package harnesscatalog is mads's built-in knowledge of agent harnesses:
// for each one, how to find it (binary name and install locations), how
// to version it, where its config and sign-in live, and how to tell its
// install channels apart. It covers the harnesses mads has an adapter for
// and, as detect-only entries, the ones it can only find and report
// (docs/HARNESS-DETECTION-DESIGN.md D2, decision 3).
//
// The data is one YAML file per harness under harnesses/, embedded in the
// binary and validated at load. Every fact there traces to
// docs/research/harness-install-landscape.md or a capture; a file's
// comments say which. These are the `detect` fields of the descriptor in
// docs/DECLARATIVE-PROVIDERS-DESIGN.md, landed first: when providers/load
// is built they move into it unchanged.
//
// This package is a leaf. It reads files and environment variables only:
// it never execs anything and never imports binlocate or preflight, which
// both read it.
package harnesscatalog

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"
)

// SchemaVersion is the schema the embedded files are written against. A
// file declaring a higher one is refused ("mads too old"), the stance
// DECLARATIVE-PROVIDERS-DESIGN.md takes for descriptors.
const SchemaVersion = 1

// Harness is one catalog entry.
type Harness struct {
	Schema int `yaml:"schema"`
	// ID is the catalog's key: [a-z0-9-], unique.
	ID          string `yaml:"id"`
	DisplayName string `yaml:"display_name"`
	// RegistryID links the ACP registry entry (github.com/
	// agentclientprotocol/registry) for latest-version and ACP launch
	// data. It can't seed detection: it has no binary names or paths.
	RegistryID string `yaml:"registry_id,omitempty"`
	// Adapter is the provider.Registry name of the mads adapter that
	// drives this harness; empty for a detect-only entry.
	Adapter string `yaml:"adapter,omitempty"`
	// Bin is the executable name looked up on PATH.
	Bin string `yaml:"bin"`
	// Locations are tried, in order, after PATH: vendor install paths a
	// desktop-launched process usually doesn't have on PATH. Each is a Path
	// (see Expand). Only add one a vendor documents or ships: a guessed
	// path that holds some other program would be exec'd as the harness.
	Locations []string `yaml:"locations,omitempty"`
	// Copies are other installs worth reporting (a desktop app's own copy
	// with a separate sign-in, a daemon's private copy) that are never
	// chosen as the harness. Glob patterns allowed.
	Copies  []Copy  `yaml:"copies,omitempty"`
	Version Version `yaml:"version"`
	Config  Config  `yaml:"config,omitempty"`
	// Auth markers are files, relative to the config home unless they are
	// a Path, whose presence suggests a sign-in. Never a network call.
	Auth []AuthMarker `yaml:"auth,omitempty"`
	// Channels map a realpath substring to an install channel name, first
	// match wins. The channel decides who owns updates (next increment).
	Channels []Channel `yaml:"channels,omitempty"`
	Install  Install   `yaml:"install,omitempty"`
	// Updates says where to read the latest version and how to update a
	// copy, per install channel (docs/HARNESS-DETECTION-DESIGN.md,
	// increment 3). Absent: mads neither checks nor updates this harness.
	Updates Updates `yaml:"updates,omitempty"`
}

// Updates is a harness's update knowledge.
type Updates struct {
	Latest Latest `yaml:"latest,omitempty"`
	// Tracks are other places a newest version is read, by name: a package
	// manager or release channel that runs behind Latest. A copy that
	// follows one is judged against it, never against a release its own
	// update command wouldn't install.
	Tracks map[string]Latest `yaml:"tracks,omitempty"`
	// Setting names the harness's own setting that puts a copy on a track.
	Setting *TrackSetting `yaml:"setting,omitempty"`
	// Channels maps an install channel (a Channels[].Channel value) to how
	// a copy installed that way is updated. "*" covers a copy whose channel
	// mads didn't recognise; without it such a copy gets a generic note.
	Channels map[string]UpdateAction `yaml:"channels,omitempty"`
}

// TrackSetting is a string setting in a JSON file under the config home
// whose value chooses a track (Claude Code's autoUpdatesChannel). It
// applies to channels whose action names no track of its own.
type TrackSetting struct {
	File string `yaml:"file"`
	Key  string `yaml:"key"`
	// Tracks maps a value of the setting to a track; any other value, or
	// none, is Latest.
	Tracks map[string]string `yaml:"tracks"`
}

// Latest is where the newest released version is read. At most one source.
type Latest struct {
	// NPM is a package name: the registry's dist-tags.latest, or the
	// dist-tag NPMTag names.
	NPM    string `yaml:"npm,omitempty"`
	NPMTag string `yaml:"npm_tag,omitempty"`
	// Cask and Formula are Homebrew names (formulae.brew.sh).
	Cask    string `yaml:"cask,omitempty"`
	Formula string `yaml:"formula,omitempty"`
	// GitHub is "owner/repo": the highest non-prerelease vN.N.N release tag.
	GitHub string `yaml:"github,omitempty"`
}

// UpdateAction is how one install channel's copy is updated: exactly one of
// Run (the copy's own binary, or its sibling Bin, with these args),
// Command (another program, looked up on PATH), or Manual (words, no
// command: an app that updates itself, a system package).
type UpdateAction struct {
	Run     []string `yaml:"run,omitempty"`
	Bin     string   `yaml:"bin,omitempty"`
	Command []string `yaml:"command,omitempty"`
	Manual  string   `yaml:"manual,omitempty"`
	// Track names the Updates.Tracks entry a copy on this channel follows.
	Track string `yaml:"track,omitempty"`
	// RemovesOld marks an update that deletes the version it replaces, even
	// while sessions run it (Homebrew does; the vendors' installers keep it).
	RemovesOld bool `yaml:"removes_old,omitempty"`
}

// sources counts the sources l names.
func (l Latest) sources() int {
	n := 0
	for _, s := range []string{l.NPM, l.GitHub, l.Cask, l.Formula} {
		if s != "" {
			n++
		}
	}
	return n
}

// Empty reports whether l names no source.
func (l Latest) Empty() bool { return l.sources() == 0 }

// TrackFor names the track a copy on channel follows ("" is Latest): the
// channel action's own, else the one the harness's setting chooses.
// readSetting returns the setting's value, "" when unset.
func (u Updates) TrackFor(a UpdateAction, readSetting func(file, key string) string) string {
	if a.Track != "" || u.Setting == nil {
		return a.Track
	}
	return u.Setting.Tracks[readSetting(u.Setting.File, u.Setting.Key)]
}

// Copy is a reported, never-chosen install.
type Copy struct {
	Glob string `yaml:"glob"`
	Role string `yaml:"role"`
	Note string `yaml:"note,omitempty"`
}

// Version says how to read a binary's version.
type Version struct {
	Args []string `yaml:"args"`
	// Parse is "semverish" (the first N.N.N, tolerating a leading v,
	// prefixes and suffixes) or "raw" (the first line as it is: Cursor's
	// date-based versions).
	Parse string `yaml:"parse"`
	// Avoid documents a version command that must not be used, and why.
	Avoid string `yaml:"avoid,omitempty"`
}

// Config is where a harness keeps its settings and sign-in.
type Config struct {
	// Home is a Path, typically "${VAR:-~/.default}".
	Home string `yaml:"home,omitempty"`
}

// AuthMarker is one offline sign-in signal.
type AuthMarker struct {
	File  string `yaml:"file"`
	Means string `yaml:"means"`
	Note  string `yaml:"note,omitempty"`
}

// Channel maps a realpath substring to an install channel.
type Channel struct {
	Match   string `yaml:"match"`
	Channel string `yaml:"channel"`
}

// Install is the vendor's own install guidance, verbatim.
type Install struct {
	URL     string `yaml:"url,omitempty"`
	Command string `yaml:"command,omitempty"`
	Hint    string `yaml:"hint,omitempty"`
}

//go:embed harnesses/*.yaml
var files embed.FS

var (
	loadOnce sync.Once
	all      []Harness
	loadErr  error
)

// All returns every catalog entry, sorted by ID. The embedded files are
// validated by this package's tests, so a load error here is a build that
// shipped a broken file; it panics rather than run with a partial catalog.
func All() []Harness {
	loadOnce.Do(func() { all, loadErr = Load(files) })
	if loadErr != nil {
		panic("harnesscatalog: " + loadErr.Error())
	}
	return all
}

// SetForTesting replaces the catalog All, ByID, ByAdapter and ByBin
// answer from until restore is called, so tests in packages that read the
// catalog (binlocate, harnessinv) can keep a scan off the host's real
// install paths. Not for production use.
func SetForTesting(hs []Harness) (restore func()) {
	All() // settle the real catalog first so restore has it
	saved := all
	all = hs
	return func() { all = saved }
}

// Hermetic returns a copy of the catalog keeping only home-relative
// paths ("~/…", "${VAR…}"): the real entries' data, minus the absolute
// install paths (/usr/lib/…, /Applications/…, /opt/homebrew/…) a test
// can't control on the host it runs on.
func Hermetic(hs []Harness) []Harness {
	out := make([]Harness, len(hs))
	for i, h := range hs {
		h.Locations = slicesFilter(h.Locations, func(p string) bool { return !strings.HasPrefix(p, "/") })
		var copies []Copy
		for _, c := range h.Copies {
			if !strings.HasPrefix(c.Glob, "/") {
				copies = append(copies, c)
			}
		}
		h.Copies = copies
		out[i] = h
	}
	return out
}

func slicesFilter(xs []string, keep func(string) bool) []string {
	var out []string
	for _, x := range xs {
		if keep(x) {
			out = append(out, x)
		}
	}
	return out
}

// ByID returns the entry with id.
func ByID(id string) (Harness, bool) {
	for _, h := range All() {
		if h.ID == id {
			return h, true
		}
	}
	return Harness{}, false
}

// ByAdapter returns the entry driven by the provider registered as name.
func ByAdapter(name string) (Harness, bool) {
	for _, h := range All() {
		if h.Adapter != "" && h.Adapter == name {
			return h, true
		}
	}
	return Harness{}, false
}

// ByBin returns the entry whose executable is bin.
func ByBin(bin string) (Harness, bool) {
	for _, h := range All() {
		if h.Bin == bin {
			return h, true
		}
	}
	return Harness{}, false
}

// Load parses and validates every harnesses/*.yaml in fsys.
func Load(fsys fs.FS) ([]Harness, error) {
	names, err := fs.Glob(fsys, "harnesses/*.yaml")
	if err != nil {
		return nil, err
	}
	var out []Harness
	var errs []error
	seen := map[string]string{}
	for _, name := range names {
		data, err := fs.ReadFile(fsys, name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		h, err := parse(data)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", name, err))
			continue
		}
		if want := strings.TrimSuffix(path.Base(name), ".yaml"); h.ID != want {
			errs = append(errs, fmt.Errorf("%s: id %q must match the file name", name, h.ID))
		}
		for _, key := range []string{"id:" + h.ID, "bin:" + h.Bin, "adapter:" + h.Adapter} {
			if key == "adapter:" {
				continue
			}
			if prev, dup := seen[key]; dup {
				errs = append(errs, fmt.Errorf("%s: duplicate %s (also %s)", name, key, prev))
			}
			seen[key] = name
		}
		out = append(out, h)
	}
	if len(errs) > 0 {
		return nil, errors.Join(errs...)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out, nil
}

var (
	idRe     = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	binRe    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	parseSet = map[string]bool{"semverish": true, "raw": true}

	brewNameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._@+-]*$`)
	githubRepoRe = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
)

func parse(data []byte) (Harness, error) {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true) // a typo must not silently become a missing field
	var h Harness
	if err := dec.Decode(&h); err != nil {
		return h, err
	}
	return h, h.validate()
}

func (h Harness) validate() error {
	var errs []error
	bad := func(format string, args ...any) { errs = append(errs, fmt.Errorf(format, args...)) }
	switch {
	case h.Schema == 0:
		bad("schema is required")
	case h.Schema > SchemaVersion:
		bad("schema %d is newer than this mads understands (%d): update mads", h.Schema, SchemaVersion)
	}
	if !idRe.MatchString(h.ID) {
		bad("id %q must be [a-z0-9-]", h.ID)
	}
	if h.DisplayName == "" {
		bad("display_name is required")
	}
	if !binRe.MatchString(h.Bin) {
		bad("bin %q must be a bare executable name", h.Bin)
	}
	if len(h.Version.Args) == 0 {
		bad("version.args is required")
	}
	if !parseSet[h.Version.Parse] {
		bad("version.parse %q must be semverish or raw", h.Version.Parse)
	}
	for _, loc := range h.Locations {
		if err := checkPath(loc, false); err != nil {
			bad("location %q: %v", loc, err)
		}
		if path.Base(loc) != h.Bin {
			bad("location %q must end in the binary name %q", loc, h.Bin)
		}
	}
	for _, c := range h.Copies {
		if err := checkPath(c.Glob, true); err != nil {
			bad("copy %q: %v", c.Glob, err)
		}
		if _, err := path.Match(c.Glob, ""); err != nil {
			bad("copy %q: bad glob: %v", c.Glob, err)
		}
		if c.Role == "" {
			bad("copy %q needs a role", c.Glob)
		}
	}
	if h.Config.Home != "" {
		if err := checkPath(h.Config.Home, false); err != nil {
			bad("config.home %q: %v", h.Config.Home, err)
		}
	}
	for _, a := range h.Auth {
		if a.File == "" || a.Means == "" {
			bad("auth marker needs file and means")
		}
		if h.Config.Home == "" && !isPathLike(a.File) {
			bad("auth %q is relative but there is no config.home", a.File)
		}
	}
	for _, c := range h.Channels {
		if c.Match == "" || c.Channel == "" {
			bad("channel needs match and channel")
		}
	}
	checkLatest := func(at string, l Latest) {
		if l.sources() > 1 {
			bad("%s: one source, not several", at)
		}
		if l.GitHub != "" && !githubRepoRe.MatchString(l.GitHub) {
			bad("%s.github %q must be owner/repo", at, l.GitHub)
		}
		for _, name := range []string{l.Cask, l.Formula} {
			if name != "" && !brewNameRe.MatchString(name) {
				bad("%s: %q is not a Homebrew name", at, name)
			}
		}
		if l.NPMTag != "" && (l.NPM == "" || !idRe.MatchString(l.NPMTag)) {
			bad("%s: npm_tag is a dist-tag, with npm", at)
		}
	}
	checkLatest("updates.latest", h.Updates.Latest)
	for name, l := range h.Updates.Tracks {
		if l.Empty() {
			bad("updates.tracks.%s: needs a source", name)
		}
		checkLatest("updates.tracks."+name, l)
	}
	knownTrack := func(at, name string) {
		if _, ok := h.Updates.Tracks[name]; !ok {
			bad("%s: no track %q", at, name)
		}
	}
	if s := h.Updates.Setting; s != nil {
		if s.File == "" || s.Key == "" || len(s.Tracks) == 0 || h.Config.Home == "" {
			bad("updates.setting: needs file, key, tracks and a config.home")
		}
		for _, name := range s.Tracks {
			knownTrack("updates.setting", name)
		}
	}
	known := map[string]bool{"*": true}
	for _, c := range h.Channels {
		known[c.Channel] = true
	}
	for ch, a := range h.Updates.Channels {
		if !known[ch] {
			bad("updates.channels: %q is not one of this harness's channels", ch)
		}
		if a.Track != "" {
			knownTrack("updates.channels."+ch, a.Track)
		}
		n := 0
		for _, set := range []bool{len(a.Run) > 0, len(a.Command) > 0, a.Manual != ""} {
			if set {
				n++
			}
		}
		if n != 1 {
			bad("updates.channels.%s: exactly one of run, command or manual", ch)
		}
		if a.Bin != "" && (len(a.Run) == 0 || !binRe.MatchString(a.Bin)) {
			bad("updates.channels.%s: bin is a bare executable name, with run", ch)
		}
		if len(a.Command) > 0 && !binRe.MatchString(a.Command[0]) {
			bad("updates.channels.%s: command[0] must be a bare program name", ch)
		}
	}
	if h.Adapter != "" && h.Install.Hint == "" {
		bad("a harness with an adapter needs install.hint (preflight shows it)")
	}
	return errors.Join(errs...)
}

var expansionRe = regexp.MustCompile(`^\$\{([A-Z_][A-Z0-9_]*)(?::-([^}]*))?\}`)

func isPathLike(p string) bool {
	return strings.HasPrefix(p, "/") || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "${")
}

// checkPath accepts "/abs", "~/rel", or "${VAR}" / "${VAR:-default}"
// followed by "/…", where default is "/abs", "~/rel" or "~" (a variable
// that stands in for the home directory, like GEMINI_CLI_HOME).
func checkPath(p string, glob bool) error {
	if m := expansionRe.FindStringSubmatch(p); m != nil {
		rest := p[len(m[0]):]
		if rest != "" && !strings.HasPrefix(rest, "/") {
			return errors.New("an expansion must be followed by / or nothing")
		}
		if d := m[2]; d != "" && d != "~" && !strings.HasPrefix(d, "/") && !strings.HasPrefix(d, "~/") {
			return errors.New("an expansion's default must be absolute, ~ or ~/")
		}
		return nil
	}
	if strings.Contains(p, "$") {
		return errors.New("only a leading ${VAR} or ${VAR:-default} expansion is allowed")
	}
	if !strings.HasPrefix(p, "/") && !strings.HasPrefix(p, "~/") {
		return errors.New("must be absolute, ~/, or start with ${VAR}")
	}
	if !glob && strings.ContainsAny(p, "*?[") {
		return errors.New("globs are only allowed in copies")
	}
	return nil
}

// EnvVars returns the variables a Path expression reads.
func EnvVars(p string) []string {
	if m := expansionRe.FindStringSubmatch(p); m != nil {
		return []string{m[1]}
	}
	return nil
}

// Expand resolves a catalog Path: a leading "${VAR:-default}" is $VAR when
// set and non-empty, else default ("${VAR}" with no default yields ok=false
// when unset); then a leading "~/" is the home directory. getenv nil means
// os.Getenv. ok is false when the path can't be resolved.
func Expand(p string, getenv func(string) string) (string, bool) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if m := expansionRe.FindStringSubmatch(p); m != nil {
		rest := p[len(m[0]):]
		if v := getenv(m[1]); v != "" {
			return filepath.Clean(v + rest), true
		}
		if m[2] == "" {
			return "", false
		}
		p = m[2] + rest
	}
	if rest, ok := strings.CutPrefix(p, "~/"); ok {
		home := getenv("HOME")
		if home == "" {
			var err error
			if home, err = os.UserHomeDir(); err != nil {
				return "", false
			}
		}
		return filepath.Join(home, rest), true
	}
	return p, p != ""
}

// ExpandedLocations returns h's Locations resolved against getenv, in
// order, skipping any that can't be resolved.
func (h Harness) ExpandedLocations(getenv func(string) string) []string {
	var out []string
	for _, loc := range h.Locations {
		if p, ok := Expand(loc, getenv); ok {
			out = append(out, p)
		}
	}
	return out
}

// ConfigHome resolves h's config home ("" when it has none).
func (h Harness) ConfigHome(getenv func(string) string) string {
	if h.Config.Home == "" {
		return ""
	}
	p, _ := Expand(h.Config.Home, getenv)
	return p
}

// ChannelOf names the install channel of a binary at realpath, "" when no
// pattern matches.
func (h Harness) ChannelOf(realpath string) string {
	for _, c := range h.Channels {
		if strings.Contains(realpath, c.Match) {
			return c.Channel
		}
	}
	return ""
}

var semverishRe = regexp.MustCompile(`\d+(?:\.\d+){1,2}`)

// ParseVersion reads a version from the output of v.Args. "semverish"
// takes the first N.N or N.N.N, tolerating prefixes ("codex-cli "), a
// leading v, suffixes ("-alpha.13", " (Claude Code)") and a trailing
// period; it's the same rule pkg/preflight has always used. "raw" takes
// the first non-empty line as it is.
func (v Version) ParseVersion(output string) (string, bool) {
	if v.Parse == "raw" {
		for _, line := range strings.Split(output, "\n") {
			if line = strings.TrimSpace(line); line != "" {
				return line, true
			}
		}
		return "", false
	}
	m := semverishRe.FindString(output)
	return m, m != ""
}

// UpdateFor returns how a copy installed through channel is updated:
// its channel's action, else "*", else false.
func (h Harness) UpdateFor(channel string) (UpdateAction, bool) {
	if a, ok := h.Updates.Channels[channel]; ok && channel != "" {
		return a, true
	}
	a, ok := h.Updates.Channels["*"]
	return a, ok
}
