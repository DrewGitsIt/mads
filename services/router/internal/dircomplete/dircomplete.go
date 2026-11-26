// Package dircomplete answers GET /fs/dirs: folder completions for what the
// user has typed into the Launchpad's folder pill, like Finder's ⌘⇧G.
//
// An absolute or "~/…" prefix lists its parent folder and keeps the
// entries whose names start with the last segment. A relative name ("mads",
// "mads/ui") has no folder of its own, so it is looked up under a ranked
// list of roots the caller supplies (the parents of recent session
// folders, workspace repos, the default folder). Directories only, capped.
//
// Listing a folder must never cost the user something they didn't ask
// for: on macOS, reading a TCC-protected folder (~/Documents, …) raises a
// permission prompt, and a hung network mount blocks a ReadDir for as long
// as it likes. So a relative lookup never reads a protected folder or a
// slow mount (an explicitly typed path still may), and every read runs
// under a deadline; a folder that misses it is skipped from then on.
package dircomplete

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// Completion is one suggested folder: its name, and the absolute path the
// UI fills in when it's accepted.
type Completion struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Response is the GET /fs/dirs body.
type Response struct {
	Completions []Completion `json:"completions"`
}

// Defaults for a zero Completer.
const (
	DefaultMax     = 20
	DefaultTimeout = 300 * time.Millisecond
)

// Completer lists folder completions. The zero value is ready to use with
// the host's home folder and platform rules; tests set the fields.
type Completer struct {
	// Home is the user's home folder ("~", and the mesh boundary). Empty:
	// os.UserHomeDir at each call.
	Home string
	// Protected reports a folder a relative lookup must not read (macOS
	// TCC). Nil: the host platform's list (DefaultProtected).
	Protected func(home, dir string) bool
	// Slow reports a folder a relative lookup must not read because it may
	// be a slow mount. Nil: the host platform's rule (DefaultSlow). Runs
	// under the read deadline, since asking a hung mount can hang too.
	Slow func(dir string) bool
	// ReadDir lists a folder. Nil: os.ReadDir.
	ReadDir func(dir string) ([]os.DirEntry, error)
	// Timeout bounds each folder read. Zero: DefaultTimeout.
	Timeout time.Duration
	// Max caps the completions returned. Zero: DefaultMax.
	Max int

	mu      sync.Mutex
	skipped map[string]bool // folders that timed out, and so everything under them
}

// Request is one lookup.
type Request struct {
	// Prefix is what's typed: "/abs/pa", "~/re", or a relative "mad".
	Prefix string
	// Roots are where a relative Prefix is looked up, best first. Ignored
	// for an absolute one.
	Roots []string
	// WithinHome confines the lookup to Home after resolving symlinks — a
	// request relayed from another device over the mesh, held to what the
	// Mesh Service's own folder browser allows (/mesh/fs/list).
	WithinHome bool
}

// IsRelative reports whether prefix names no folder of its own and so is
// looked up under Request.Roots.
func IsRelative(prefix string) bool {
	return prefix != "" && !strings.HasPrefix(prefix, "/") && !strings.HasPrefix(prefix, "~")
}

var errTimeout = errors.New("folder read timed out")
var errRefused = errors.New("folder not read")

// Complete returns the completions for r, best first. Never an error: a
// folder that can't be read just contributes nothing.
func (c *Completer) Complete(ctx context.Context, r Request) []Completion {
	home := c.home()
	if r.Prefix == "" {
		return []Completion{}
	}
	if !IsRelative(r.Prefix) {
		full, ok := expand(r.Prefix, home)
		if !ok {
			return []Completion{}
		}
		dir, base := split(full)
		found := c.list(ctx, dir, base, false, r.WithinHome, home)
		return c.rank([][]match{found})
	}

	// Relative: "mads/u" is "u" under <root>/mads for every root.
	sub, base := split(r.Prefix)
	var dirs []string
	seen := map[string]bool{}
	for _, root := range r.Roots {
		if root == "" || !filepath.IsAbs(root) {
			continue
		}
		dir := filepath.Clean(filepath.Join(root, sub))
		if !seen[dir] {
			seen[dir] = true
			dirs = append(dirs, dir)
		}
	}
	// Read every root at once: each is bounded by the deadline, but one at
	// a time a few slow ones would add up.
	groups := make([][]match, len(dirs))
	var wg sync.WaitGroup
	for i, dir := range dirs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			groups[i] = c.list(ctx, dir, base, true, r.WithinHome, home)
		}()
	}
	wg.Wait()
	return c.rank(groups)
}

// match is a listed folder that matches the typed segment.
type match struct {
	Completion
	exactCase bool
}

// rank flattens groups (one per root, best root first): exact-case matches
// before case-insensitive ones within a root, then by name; each path
// once; capped.
func (c *Completer) rank(groups [][]match) []Completion {
	max := c.Max
	if max <= 0 {
		max = DefaultMax
	}
	out := []Completion{}
	seen := map[string]bool{}
	for _, g := range groups {
		sort.SliceStable(g, func(i, j int) bool {
			if g[i].exactCase != g[j].exactCase {
				return g[i].exactCase
			}
			li, lj := strings.ToLower(g[i].Name), strings.ToLower(g[j].Name)
			if li != lj {
				return li < lj
			}
			return g[i].Name < g[j].Name
		})
		for _, m := range g {
			if seen[m.Path] {
				continue
			}
			seen[m.Path] = true
			out = append(out, m.Completion)
			if len(out) == max {
				return out
			}
		}
	}
	return out
}

// list reads dir and keeps the folders whose names start with base.
// relative marks a lookup the user didn't point at this folder, which
// must not read a protected folder or a slow mount.
func (c *Completer) list(ctx context.Context, dir, base string, relative, withinHome bool, home string) []match {
	if relative && c.protected(home, dir) {
		return nil
	}
	realHome := ""
	if withinHome {
		if home == "" {
			return nil
		}
		var err error
		if realHome, err = filepath.EvalSymlinks(home); err != nil {
			return nil
		}
		// As /mesh/fs/list: the folder itself, after its links, is under
		// home — and is then listed by that resolved path, so every
		// completion is too.
		real, err := filepath.EvalSymlinks(dir)
		if err != nil || !within(realHome, real) {
			return nil
		}
		dir = real
		if relative && c.protected(realHome, dir) {
			return nil
		}
	}
	if c.isSkipped(dir) {
		return nil
	}
	entries, err := c.read(ctx, dir, relative)
	if err != nil {
		return nil
	}

	hidden := strings.HasPrefix(base, ".")
	lower := strings.ToLower(base)
	var out []match
	for _, e := range entries {
		name := e.Name()
		if strings.HasPrefix(name, ".") && !hidden {
			continue
		}
		if !strings.HasPrefix(strings.ToLower(name), lower) {
			continue
		}
		full := filepath.Join(dir, name)
		if e.Type()&fs.ModeSymlink != 0 {
			// A link counts if it lands on a folder; over the mesh, only
			// one inside home, and under its resolved path (as fs.go).
			real, err := filepath.EvalSymlinks(full)
			if err != nil {
				continue
			}
			if withinHome {
				if !within(realHome, real) {
					continue
				}
				full = real
			}
			if info, err := os.Stat(real); err != nil || !info.IsDir() {
				continue
			}
		} else if !e.IsDir() {
			continue
		}
		out = append(out, match{Completion{Name: name, Path: full}, strings.HasPrefix(name, base)})
	}
	return out
}

// read lists dir under the deadline. On a timeout the read is left to
// finish on its own and dir joins the skip set, so a hung mount costs one
// stuck goroutine, not one per keystroke.
func (c *Completer) read(ctx context.Context, dir string, relative bool) ([]os.DirEntry, error) {
	timeout := c.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	type result struct {
		entries []os.DirEntry
		err     error
	}
	done := make(chan result, 1)
	go func() {
		if relative && c.slow(dir) {
			done <- result{err: errRefused}
			return
		}
		readDir := c.ReadDir
		if readDir == nil {
			readDir = os.ReadDir
		}
		entries, err := readDir(dir)
		done <- result{entries, err}
	}()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case res := <-done:
		return res.entries, res.err
	case <-timer.C:
		c.skip(dir)
		return nil, errTimeout
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (c *Completer) skip(dir string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.skipped == nil {
		c.skipped = map[string]bool{}
	}
	c.skipped[dir] = true
}

// isSkipped: dir, or a folder above it, timed out before.
func (c *Completer) isSkipped(dir string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for d := dir; ; d = filepath.Dir(d) {
		if c.skipped[d] {
			return true
		}
		if parent := filepath.Dir(d); parent == d {
			return false
		}
	}
}

func (c *Completer) home() string {
	if c.Home != "" {
		return c.Home
	}
	h, _ := os.UserHomeDir()
	return h
}

func (c *Completer) protected(home, dir string) bool {
	if c.Protected != nil {
		return c.Protected(home, dir)
	}
	return DefaultProtected(home, dir)
}

func (c *Completer) slow(dir string) bool {
	if c.Slow != nil {
		return c.Slow(dir)
	}
	return DefaultSlow(dir)
}

// expand turns an absolute or "~/…" prefix into an absolute one, keeping a
// trailing "/" (it means "everything in here"). "~user" isn't supported.
func expand(prefix, home string) (string, bool) {
	switch {
	case strings.HasPrefix(prefix, "/"):
		return prefix, true
	case prefix == "~" || strings.HasPrefix(prefix, "~/"):
		if home == "" {
			return "", false
		}
		if prefix == "~" {
			// "~" alone completes to nothing beside it; "~/" lists home.
			return "", false
		}
		return home + prefix[1:], true
	}
	return "", false
}

// split cuts at the last "/": the folder to list and the segment typed
// after it. A relative prefix with no "/" has folder "".
func split(p string) (dir, base string) {
	i := strings.LastIndex(p, "/")
	if i < 0 {
		return "", p
	}
	dir = p[:i+1]
	if strings.HasPrefix(p, "/") {
		dir = filepath.Clean(dir)
	}
	return dir, p[i+1:]
}

// within reports whether p is root or under it.
func within(root, p string) bool {
	return p == root || strings.HasPrefix(p, root+string(filepath.Separator)) || root == "/"
}
