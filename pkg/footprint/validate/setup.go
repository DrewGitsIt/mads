package validate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// ScratchRoot is the only place a scratch clone may live.
const ScratchRoot = "/private/tmp"

// marker is written inside the scratch clone's .git; Setup only deletes a
// directory that has it.
const marker = "footprint-validate-scratch"

// resolve makes p absolute and resolves symlinks through its deepest
// existing ancestor (the path itself may not exist yet).
func resolve(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	abs = filepath.Clean(abs)
	rest := ""
	cur := abs
	for {
		real, err := filepath.EvalSymlinks(cur)
		if err == nil {
			return filepath.Join(real, rest), nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return abs, nil
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

func inside(p, dir string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// CheckScratchPath refuses a scratch path that isn't strictly under
// /private/tmp, or that is, contains or sits inside the live repo. It
// returns the resolved path.
func CheckScratchPath(scratch, live string) (string, error) {
	if scratch == "" || live == "" {
		return "", errors.New("scratch and live repo paths are required")
	}
	s, err := resolve(scratch)
	if err != nil {
		return "", err
	}
	l, err := resolve(live)
	if err != nil {
		return "", err
	}
	root, err := resolve(ScratchRoot)
	if err != nil {
		return "", err
	}
	if !inside(s, root) {
		return "", fmt.Errorf("refusing scratch path %s: must be under %s", s, ScratchRoot)
	}
	if s == l || inside(s, l) || inside(l, s) {
		return "", fmt.Errorf("refusing scratch path %s: it is, contains or is inside the live repo %s", s, l)
	}
	return s, nil
}

// liveReadOnly are the git subcommands the live repo may be asked; each only
// reads.
var liveReadOnly = map[string]bool{"for-each-ref": true, "rev-parse": true, "count-objects": true, "cat-file": true, "symbolic-ref": true, "config": true, "worktree": true}

func runGit(ctx context.Context, dir string, stdin string, args ...string) (string, error) {
	full := append([]string{"--no-optional-locks"}, args...)
	if dir != "" {
		full = append([]string{"--no-optional-locks", "-C", dir}, args...)
	}
	cmd := exec.CommandContext(ctx, "git", full...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0")
	if stdin != "" {
		cmd.Stdin = strings.NewReader(stdin)
	}
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(errb.String()))
	}
	return out.String(), nil
}

// LiveGit runs a read-only git command against the live repo. Anything that
// could write is refused.
func LiveGit(ctx context.Context, live string, args ...string) (string, error) {
	if len(args) == 0 || !liveReadOnly[args[0]] {
		return "", fmt.Errorf("refusing git %v on the live repo: not a read-only command", args)
	}
	switch args[0] {
	case "config":
		if len(args) < 2 || args[1] != "--get" {
			return "", errors.New("refusing git config on the live repo: only --get")
		}
	case "worktree":
		if len(args) < 2 || args[1] != "list" {
			return "", errors.New("refusing git worktree on the live repo: only list")
		}
	case "symbolic-ref":
		if len(args) != 2 {
			return "", errors.New("refusing git symbolic-ref on the live repo: read form only")
		}
	}
	return runGit(ctx, live, "", args...)
}

// LiveFingerprint is the proof the live repo was untouched: a hash of every
// ref and the object counts.
func LiveFingerprint(ctx context.Context, live string) (refsSHA, counts string, err error) {
	refs, err := LiveGit(ctx, live, "for-each-ref")
	if err != nil {
		return "", "", err
	}
	counts, err = LiveGit(ctx, live, "count-objects", "-v")
	if err != nil {
		return "", "", err
	}
	return sha256Hex(refs), strings.TrimSpace(counts), nil
}

// SetupResult says what the scratch clone holds.
type SetupResult struct {
	Scratch string
	// Restored are the dropped branches recreated at their recorded tips;
	// Missing the ones whose commit object is gone from the live store.
	Restored []string
	Missing  []DropEntry
	// Live are the live local branches recreated.
	Live []string
	// Clashes are dropped names that also exist live (the live tip wins).
	Clashes []string
	Origin  string
}

// Setup (re)builds the scratch clone: a shared clone of the live repo (its
// object store is read through alternates, nothing is written to it), origin
// pointed at the live repo's origin URL, refs/remotes/origin/* copied from
// the live repo (no fetch), then every dropped branch whose commit still
// exists and every live local branch recreated. Rerunning replaces a
// previous scratch clone, and only one that carries the marker.
func Setup(ctx context.Context, scratch, live string, dropped []DropEntry) (SetupResult, error) {
	res := SetupResult{}
	s, err := CheckScratchPath(scratch, live)
	if err != nil {
		return res, err
	}
	res.Scratch = s
	if fi, err := os.Stat(s); err == nil {
		if !fi.IsDir() {
			return res, fmt.Errorf("%s exists and is not a directory", s)
		}
		if _, err := os.Stat(filepath.Join(s, ".git", marker)); err != nil {
			return res, fmt.Errorf("%s exists and is not a footprint-validate scratch clone; refusing to remove it", s)
		}
		if err := os.RemoveAll(s); err != nil {
			return res, err
		}
	}
	if err := os.MkdirAll(filepath.Dir(s), 0o755); err != nil {
		return res, err
	}
	// Read everything from the live repo first, so a failure leaves no clone.
	origin, err := LiveGit(ctx, live, "config", "--get", "remote.origin.url")
	if err != nil {
		return res, err
	}
	res.Origin = strings.TrimSpace(origin)
	remoteRefs, err := LiveGit(ctx, live, "for-each-ref", "--format=%(refname) %(objectname) %(symref)", "refs/remotes/origin")
	if err != nil {
		return res, err
	}
	headRefs, err := LiveGit(ctx, live, "for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads")
	if err != nil {
		return res, err
	}

	// core.logAllRefUpdates=false: the recreated branches get no reflog, so
	// the scan's "last moved" falls back to each tip's commit time instead
	// of "just now" (which the age guard would read as brand new).
	if _, err := runGit(ctx, "", "", "clone", "--shared", "--quiet", "-c", "core.logAllRefUpdates=false", live, s); err != nil {
		return res, err
	}
	if err := os.WriteFile(filepath.Join(s, ".git", marker), []byte("scratch clone for footprint-validate; safe to delete\n"), 0o644); err != nil {
		return res, err
	}
	g := func(stdin string, args ...string) (string, error) { return runGit(ctx, s, stdin, args...) }
	if _, err := g("", "remote", "set-url", "origin", res.Origin); err != nil {
		return res, err
	}
	if _, err := g("", "remote", "set-url", "--push", "origin", res.Origin); err != nil {
		return res, err
	}

	// refs/remotes/origin/*: make them exactly the live repo's.
	var tx strings.Builder
	want := map[string]bool{}
	var symrefs [][2]string
	for _, line := range strings.Split(strings.TrimSpace(remoteRefs), "\n") {
		f := strings.Fields(line)
		switch {
		case len(f) == 3:
			symrefs = append(symrefs, [2]string{f[0], f[2]})
			want[f[0]] = true
		case len(f) == 2:
			fmt.Fprintf(&tx, "update %s %s\n", f[0], f[1])
			want[f[0]] = true
		}
	}
	have, err := g("", "for-each-ref", "--format=%(refname)", "refs/remotes/origin")
	if err != nil {
		return res, err
	}
	for _, r := range strings.Fields(have) {
		if !want[r] {
			fmt.Fprintf(&tx, "delete %s\n", r)
		}
	}
	// A symref the clone made (origin/HEAD) is replaced below; drop it first
	// so the update of its target doesn't write through it.
	for _, sr := range symrefs {
		if _, err := g("", "update-ref", "-d", sr[0]); err != nil {
			return res, err
		}
	}
	if tx.Len() > 0 {
		if _, err := g("start\n"+tx.String()+"prepare\ncommit\n", "update-ref", "--stdin"); err != nil {
			return res, err
		}
	}
	for _, sr := range symrefs {
		if _, err := g("", "symbolic-ref", sr[0], sr[1]); err != nil {
			return res, err
		}
	}

	// Branches: live tips win over dropped ones.
	live2 := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(headRefs), "\n") {
		if f := strings.Fields(line); len(f) == 2 {
			live2[f[0]] = f[1]
			res.Live = append(res.Live, f[0])
		}
	}
	sort.Strings(res.Live)
	var br strings.Builder
	for _, d := range dropped {
		if _, clash := live2[d.Branch]; clash {
			res.Clashes = append(res.Clashes, d.Branch)
			continue
		}
		if _, err := g("", "cat-file", "-e", d.SHA+"^{commit}"); err != nil {
			res.Missing = append(res.Missing, d)
			continue
		}
		fmt.Fprintf(&br, "update refs/heads/%s %s\n", d.Branch, d.SHA)
		res.Restored = append(res.Restored, d.Branch)
	}
	for _, n := range res.Live {
		fmt.Fprintf(&br, "update refs/heads/%s %s\n", n, live2[n])
	}
	if br.Len() > 0 {
		if _, err := g("start\n"+br.String()+"prepare\ncommit\n", "update-ref", "--stdin"); err != nil {
			return res, err
		}
	}
	return res, nil
}
