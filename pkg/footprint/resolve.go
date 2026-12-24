package footprint

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// repoLoc is a resolved repo: its main folder and its shared git dir.
type repoLoc struct {
	Main      string // main folder (primary worktree), or the git dir of a bare repo
	CommonDir string // --git-common-dir, absolute
	Bare      bool
}

// canonPath makes paths comparable: absolute, clean, symlinks resolved
// (macOS temp dirs and many home setups go through a symlink, and git
// reports whichever spelling it was given). A path that doesn't exist is
// just cleaned.
func canonPath(p string) string {
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

// resolveRepo maps any path inside a repo (main folder, linked worktree,
// subdirectory, .git dir) to the repo's main folder via --git-common-dir,
// which every worktree of a repo shares.
func resolveRepo(ctx context.Context, path string) (repoLoc, error) {
	dir := canonPath(path)
	fi, err := os.Stat(dir)
	if err != nil {
		return repoLoc{}, err
	}
	if !fi.IsDir() {
		dir = filepath.Dir(dir)
	}
	out, err := git(ctx, dir, "rev-parse", "--path-format=absolute", "--git-common-dir", "--is-bare-repository")
	if err != nil {
		return repoLoc{}, fmt.Errorf("not a git repo: %w", err)
	}
	ls := lines(out)
	if len(ls) < 2 {
		return repoLoc{}, fmt.Errorf("rev-parse: unexpected output %q", out)
	}
	loc := repoLoc{CommonDir: canonPath(ls[0]), Bare: ls[1] == "true"}
	switch {
	case loc.Bare:
		loc.Main = loc.CommonDir
	case filepath.Base(loc.CommonDir) == ".git":
		loc.Main = filepath.Dir(loc.CommonDir)
	default:
		// A separate git dir (or a linked worktree of a bare repo): the
		// first worktree listed is the main one.
		wt, err := git(ctx, dir, "worktree", "list", "--porcelain")
		if err != nil {
			return repoLoc{}, err
		}
		for _, l := range lines(wt) {
			if p, ok := strings.CutPrefix(l, "worktree "); ok {
				loc.Main = canonPath(p)
				break
			}
		}
		if loc.Main == "" {
			return repoLoc{}, fmt.Errorf("no main worktree for %s", loc.CommonDir)
		}
		loc.Bare = loc.Main == loc.CommonDir
	}
	return loc, nil
}

// resolveLocs resolves paths to repos, de-duplicated by main folder, sorted
// by path; paths outside any repo are dropped.
func resolveLocs(ctx context.Context, paths []string) []repoLoc {
	res := make([]*repoLoc, len(paths))
	forEach(len(paths), gitWorkers, func(i int) {
		if strings.TrimSpace(paths[i]) == "" {
			return
		}
		if loc, err := resolveRepo(ctx, paths[i]); err == nil {
			res[i] = &loc
		}
	})
	seen := map[string]bool{}
	var out []repoLoc
	for _, l := range res {
		if l == nil || seen[l.Main] {
			continue
		}
		seen[l.Main] = true
		out = append(out, *l)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Main < out[j].Main })
	return out
}

func resolveRepos(ctx context.Context, paths []string) []string {
	locs := resolveLocs(ctx, paths)
	out := make([]string, len(locs))
	for i, l := range locs {
		out[i] = l.Main
	}
	return out
}
