package footprint

import (
	"context"
	"os"
	"strings"
	"time"
)

// ref is one row of for-each-ref.
type ref struct {
	Name    string // full refname
	Tip     string
	At      time.Time
	Symref  string // target, for symbolic refs (origin/HEAD)
	Subject string
}

// listRefs reads local branches and remote-tracking refs in one call.
func (s *scanner) listRefs(ctx context.Context, repo string) ([]ref, error) {
	out, err := s.git(ctx, repo, "for-each-ref",
		"--format=%(refname)%00%(objectname)%00%(committerdate:iso-strict)%00%(symref)%00%(subject)",
		"refs/heads", "refs/remotes")
	if err != nil {
		return nil, err
	}
	var refs []ref
	for _, l := range lines(out) {
		f := strings.SplitN(l, "\x00", 5)
		if len(f) < 5 {
			continue
		}
		at, _ := time.Parse(time.RFC3339, f[2])
		refs = append(refs, ref{Name: f[0], Tip: f[1], At: at, Symref: f[3], Subject: f[4]})
	}
	return refs, nil
}

// worktree is one record of `git worktree list --porcelain`.
type worktree struct {
	Path     string // canonical
	Branch   string // short name; "" when detached or bare
	Detached bool
	Bare     bool
	Locked   bool
	Missing  bool // prunable, or the folder is gone
	Main     bool // the first record: the repo's main folder
}

// listWorktrees reads the repo's worktrees; the first is the main folder.
func (s *scanner) listWorktrees(ctx context.Context, repo string) ([]worktree, error) {
	out, err := s.git(ctx, repo, "worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	var wts []worktree
	var cur *worktree
	for _, l := range strings.Split(out, "\n") {
		key, val, _ := strings.Cut(l, " ")
		switch key {
		case "worktree":
			wts = append(wts, worktree{Path: val, Main: len(wts) == 0})
			cur = &wts[len(wts)-1]
		case "branch":
			if cur != nil {
				cur.Branch = strings.TrimPrefix(val, "refs/heads/")
			}
		case "detached":
			if cur != nil {
				cur.Detached = true
			}
		case "bare":
			if cur != nil {
				cur.Bare = true
			}
		case "locked":
			if cur != nil {
				cur.Locked = true
			}
		case "prunable":
			if cur != nil {
				cur.Missing = true
			}
		}
	}
	for i := range wts {
		if _, err := os.Stat(wts[i].Path); err != nil {
			wts[i].Missing = true
		} else {
			wts[i].Path = canonPath(wts[i].Path)
		}
	}
	return wts, nil
}
