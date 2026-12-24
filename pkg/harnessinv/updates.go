package harnessinv

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/pkg/harnesscatalog"
)

// UpdatePlan is how the chosen copy of a harness is updated: a command to
// run (Argv), or a note for the user (Manual), never both
// (docs/HARNESS-DETECTION-DESIGN.md, increment 3).
type UpdatePlan struct {
	Argv   []string `json:"argv,omitempty"`
	Manual string   `json:"manual,omitempty"`
	// Track is which of the harness's Latest.Tracks this copy follows: the
	// newest version its update can install. "" is the newest release.
	Track string `json:"track,omitempty"`
	// RemovesOld: the update deletes the version it replaces, so a session
	// still running it can lose tools until it restarts.
	RemovesOld bool `json:"removes_old,omitempty"`
}

// unknownChannelNote is the plan for a copy whose install channel the
// catalog has no action for.
const unknownChannelNote = "mads doesn't know how this copy was installed: update it the way you installed it."

// planFor resolves the catalog's action for the chosen copy c of entry.
func planFor(entry harnesscatalog.Harness, c Copy) *UpdatePlan {
	if len(entry.Updates.Channels) == 0 {
		return nil
	}
	a, ok := entry.UpdateFor(c.Channel)
	if !ok {
		return &UpdatePlan{Manual: unknownChannelNote}
	}
	plan := actionPlan(a, c)
	if plan != nil {
		plan.Track = entry.Updates.TrackFor(a, func(file, key string) string {
			return stringSetting(filepath.Join(entry.ConfigHome(nil), file), key)
		})
		plan.RemovesOld = a.RemovesOld
	}
	return plan
}

// stringSetting reads a top-level string from a JSON settings file, ""
// when the file or key isn't there or isn't one.
func stringSetting(path, key string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var m map[string]any
	if json.Unmarshal(data, &m) != nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}

// findProgram resolves a command's program: the one beside the copy it
// updates (Homebrew links brew and what it installs into one bin, and a
// Mac can have two Homebrews), else PATH.
func findProgram(name string, c Copy) (string, error) {
	if p := filepath.Join(filepath.Dir(c.Path), name); isExecutable(p) {
		return p, nil
	}
	return exec.LookPath(name)
}

func actionPlan(a harnesscatalog.UpdateAction, c Copy) *UpdatePlan {
	switch {
	case a.Manual != "":
		return &UpdatePlan{Manual: a.Manual}
	case len(a.Run) > 0:
		bin := c.Path
		if a.Bin != "" {
			bin = filepath.Join(filepath.Dir(c.Path), a.Bin)
		}
		return &UpdatePlan{Argv: append([]string{bin}, a.Run...)}
	case len(a.Command) > 0:
		prog, err := findProgram(a.Command[0], c)
		if err != nil {
			return &UpdatePlan{Manual: fmt.Sprintf("Run `%s` (mads couldn't find %s on PATH).", strings.Join(a.Command, " "), a.Command[0])}
		}
		return &UpdatePlan{Argv: append([]string{prog}, a.Command[1:]...)}
	}
	return nil
}

// --- Latest versions ---

// Latest is one harness's newest released version, as last checked.
type Latest struct {
	Version   string    `json:"version,omitempty"`
	CheckedAt time.Time `json:"checked_at,omitempty"`
	Error     string    `json:"error,omitempty"`
	// Source names where it was read, e.g. "npm @openai/codex".
	Source string `json:"source,omitempty"`
	// Tracks are the newest versions on the harness's other tracks, which
	// a copy whose UpdatePlan names one is judged against.
	Tracks map[string]Latest `json:"tracks,omitempty"`
}

// LatestOptions configures a LatestChecker. Zero values are production.
type LatestOptions struct {
	HTTP       *http.Client
	NPMBase    string // default https://registry.npmjs.org
	GitHubBase string // default https://api.github.com
	BrewBase   string // default https://formulae.brew.sh/api
	TTL        time.Duration
	Now        func() time.Time
	// stub: the bases came from EnvLatestURL, so hermetic runs may check.
	stub bool
}

// LatestChecker reads latest released versions from each harness's catalog
// source, caching each answer for TTL (default an hour). Requests are
// anonymous and carry nothing about the device. Under $MADS_AGENT_BIN_DIR
// (hermetic runs) it never touches the network.
type LatestChecker struct {
	opts  LatestOptions
	mu    sync.Mutex
	cache map[string]Latest
}

// EnvLatestURL, when set, is where every latest-version check goes (npm and
// GitHub shapes both answered there), and checks run even in hermetic runs:
// an e2e stack's stand-in registry. Never set in production.
const EnvLatestURL = "MADS_HARNESS_LATEST_URL"

// NewLatestChecker returns a checker.
func NewLatestChecker(opts LatestOptions) *LatestChecker {
	if u := os.Getenv(EnvLatestURL); u != "" {
		if opts.NPMBase == "" {
			opts.NPMBase = u
		}
		if opts.GitHubBase == "" {
			opts.GitHubBase = u
		}
		if opts.BrewBase == "" {
			opts.BrewBase = u
		}
		opts.stub = true
	}
	if opts.HTTP == nil {
		opts.HTTP = &http.Client{Timeout: 10 * time.Second}
	}
	if opts.NPMBase == "" {
		opts.NPMBase = "https://registry.npmjs.org"
	}
	if opts.GitHubBase == "" {
		opts.GitHubBase = "https://api.github.com"
	}
	if opts.BrewBase == "" {
		opts.BrewBase = "https://formulae.brew.sh/api"
	}
	if opts.TTL == 0 {
		opts.TTL = time.Hour
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &LatestChecker{opts: opts, cache: map[string]Latest{}}
}

// Check returns the latest version of every catalog entry with a source,
// and of each of its tracks, fetching (in parallel) those not cached
// within TTL, or all when force.
func (l *LatestChecker) Check(ctx context.Context, entries []harnesscatalog.Harness, force bool) map[string]Latest {
	out := map[string]Latest{}
	var wg sync.WaitGroup
	var mu sync.Mutex
	check := func(id, track string, src harnesscatalog.Latest) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := l.one(ctx, id+"/"+track, src, force)
			mu.Lock()
			defer mu.Unlock()
			e := out[id]
			if track == "" {
				r.Tracks = e.Tracks
				e = r
			} else {
				if e.Tracks == nil {
					e.Tracks = map[string]Latest{}
				}
				e.Tracks[track] = r
			}
			out[id] = e
		}()
	}
	for _, e := range entries {
		if !e.Updates.Latest.Empty() {
			check(e.ID, "", e.Updates.Latest)
		}
		for track, src := range e.Updates.Tracks {
			check(e.ID, track, src)
		}
	}
	wg.Wait()
	return out
}

// one answers a single source from the cache or the network.
func (l *LatestChecker) one(ctx context.Context, key string, src harnesscatalog.Latest, force bool) Latest {
	l.mu.Lock()
	cached, ok := l.cache[key]
	l.mu.Unlock()
	if ok && !force && l.opts.Now().Sub(cached.CheckedAt) < l.opts.TTL {
		return cached
	}
	if os.Getenv(binlocate.EnvAgentBinDir) != "" && !l.opts.stub {
		return Latest{Error: "update checks are off in hermetic runs"}
	}
	r := l.fetch(ctx, src)
	r.CheckedAt = l.opts.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	if prev := l.cache[key]; r.Error != "" && prev.Version != "" {
		// Keep the last good answer; note the failed refresh.
		prev.Error, prev.CheckedAt = r.Error, r.CheckedAt
		r = prev
	}
	l.cache[key] = r
	return r
}

func (l *LatestChecker) fetch(ctx context.Context, src harnesscatalog.Latest) Latest {
	if src.NPM != "" {
		r := Latest{Source: "npm " + src.NPM}
		var body struct {
			Version string `json:"version"`
		}
		tag := src.NPMTag
		if tag == "" {
			tag = "latest"
		} else {
			r.Source += "@" + tag
		}
		if err := l.getJSON(ctx, l.opts.NPMBase+"/"+npmPath(src.NPM)+"/"+tag, &body); err != nil {
			r.Error = err.Error()
		} else if body.Version == "" {
			r.Error = "no version in the registry's answer"
		} else {
			r.Version = body.Version
		}
		return r
	}
	if src.Cask != "" || src.Formula != "" {
		return l.fetchBrew(ctx, src)
	}
	r := Latest{Source: "GitHub " + src.GitHub}
	var releases []struct {
		Tag        string `json:"tag_name"`
		Prerelease bool   `json:"prerelease"`
		Draft      bool   `json:"draft"`
	}
	if err := l.getJSON(ctx, l.opts.GitHubBase+"/repos/"+src.GitHub+"/releases?per_page=30", &releases); err != nil {
		r.Error = err.Error()
		return r
	}
	for _, rel := range releases {
		if rel.Prerelease || rel.Draft {
			continue
		}
		v, ok := strings.CutPrefix(rel.Tag, "v")
		if !ok || !releaseTagRe.MatchString(v) {
			continue
		}
		if r.Version == "" || CompareVersions(v, r.Version) > 0 {
			r.Version = v
		}
	}
	if r.Version == "" {
		r.Error = "no vN.N.N release found"
	}
	return r
}

// fetchBrew reads the version Homebrew would install now.
func (l *LatestChecker) fetchBrew(ctx context.Context, src harnesscatalog.Latest) Latest {
	kind, name := "cask", src.Cask
	if name == "" {
		kind, name = "formula", src.Formula
	}
	r := Latest{Source: "Homebrew " + name}
	var body struct {
		Version  string `json:"version"` // a cask's
		Versions struct {
			Stable string `json:"stable"`
		} `json:"versions"` // a formula's
	}
	if err := l.getJSON(ctx, l.opts.BrewBase+"/"+kind+"/"+url.PathEscape(name)+".json", &body); err != nil {
		r.Error = err.Error()
		return r
	}
	// A cask version can carry a build after a comma ("1.2.3,456").
	r.Version, _, _ = strings.Cut(body.Version, ",")
	if kind == "formula" {
		r.Version = body.Versions.Stable
	}
	if r.Version == "" {
		r.Error = "no version in Homebrew's answer"
	}
	return r
}

var releaseTagRe = regexp.MustCompile(`^\d+\.\d+\.\d+$`)

// npmPath escapes a package name for the registry URL: "@scope/name" keeps
// its @ and encodes the slash, as the registry documents.
func npmPath(pkg string) string {
	if scope, name, ok := strings.Cut(pkg, "/"); ok && strings.HasPrefix(scope, "@") {
		return scope + "%2F" + url.PathEscape(name)
	}
	return url.PathEscape(pkg)
}

func (l *LatestChecker) getJSON(ctx context.Context, u string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "mads-harness-update-check")
	resp, err := l.opts.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s answered %d", req.URL.Host, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(v)
}

// CompareVersions compares dotted numeric versions (1.10.0 > 1.9.2),
// ignoring anything after a "-" or "+". Missing components count as 0.
func CompareVersions(a, b string) int {
	trim := func(s string) []string {
		s, _, _ = strings.Cut(s, "-")
		s, _, _ = strings.Cut(s, "+")
		return strings.Split(s, ".")
	}
	as, bs := trim(a), trim(b)
	for i := 0; i < len(as) || i < len(bs); i++ {
		var an, bn int
		if i < len(as) {
			an, _ = strconv.Atoi(as[i])
		}
		if i < len(bs) {
			bn, _ = strconv.Atoi(bs[i])
		}
		if an != bn {
			if an < bn {
				return -1
			}
			return 1
		}
	}
	return 0
}

// --- Running an update ---

// UpdateState is an update job's progress.
type UpdateState string

const (
	UpdateRunning   UpdateState = "running"
	UpdateSucceeded UpdateState = "succeeded"
	UpdateFailed    UpdateState = "failed"
)

// UpdateJob is one explicit update of a harness's chosen copy.
type UpdateJob struct {
	Harness     string      `json:"harness"`
	Argv        []string    `json:"argv"`
	State       UpdateState `json:"state"`
	StartedAt   time.Time   `json:"started_at"`
	FinishedAt  time.Time   `json:"finished_at,omitempty"`
	FromVersion string      `json:"from_version,omitempty"`
	ToVersion   string      `json:"to_version,omitempty"`
	// Output is the command's combined output, its last 16 KiB.
	Output string `json:"output,omitempty"`
	Error  string `json:"error,omitempty"`
}

const (
	updateTimeout   = 10 * time.Minute
	updateOutputCap = 16 << 10
)

// ErrNoUpdateCommand is returned when the chosen copy has no command to
// update it (a self-updating app, an unknown channel, nothing chosen).
var ErrNoUpdateCommand = errors.New("no update command for this copy")

// ErrUpdateRunning is returned when an update of the harness is already
// running.
var ErrUpdateRunning = errors.New("an update of this harness is already running")

// runUpdate runs argv the way an update must run: the user's environment
// (the service applied pkg/shellenv at start), stdin closed, in the home
// directory, its own process group killed whole at the deadline, never
// with elevated rights.
func runUpdate(ctx context.Context, argv []string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, updateTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if home, err := os.UserHomeDir(); err == nil {
		cmd.Dir = home
	}
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = 2 * time.Second
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	err := cmd.Run()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = fmt.Errorf("gave up after %s", updateTimeout)
	}
	b := out.Bytes()
	if len(b) > updateOutputCap {
		b = b[len(b)-updateOutputCap:]
	}
	return string(b), err
}
