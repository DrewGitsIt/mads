// Package footprintdata turns the Data Service's records into
// pkg/footprint's Inputs (docs/FOOTPRINT-DESIGN.md, "Which repos"): the
// Router's Footprint snapshot and `mads footprint` gather the same facts
// the same way. pkg/footprint itself never calls the Data Service.
package footprintdata

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/footprint"
)

// Source is the slice of pkg/dataclient.Client the gathering reads.
type Source interface {
	Workspaces(ctx context.Context) ([]contracts.Workspace, error)
	Sessions(ctx context.Context, activity string) ([]contracts.Session, error)
	Delegates(ctx context.Context, state contracts.DelegateState) ([]contracts.Delegate, error)
}

// FolderOwnerSource is the optional part of Source that names each folder's
// dominant session from the touch ledger (dataclient.Client has it). Gather
// skips ledger ownership when src doesn't implement it.
type FolderOwnerSource interface {
	FolderOwners(ctx context.Context, folders []string) ([]contracts.FolderOwner, error)
}

// CommitOwnerSource is the optional part of Source that names the session
// that recorded each commit (dataclient.Client has it). Gather skips commit
// tracing when src doesn't implement it.
type CommitOwnerSource interface {
	CommitOwners(ctx context.Context, hashes []string) ([]contracts.CommitOwner, error)
}

// KeepSource is the optional part of Source that lists the user's Keep
// decisions (dataclient.Client has it). Gather leaves Inputs.Keeps empty when
// src doesn't implement it.
type KeepSource interface {
	FootprintKeeps(ctx context.Context, repo string) ([]contracts.FootprintKeep, error)
}

// CheckSource is the optional part of Source that lists the T3 job's cached
// checks (dataclient.Client has it). Gather leaves Inputs.Checks empty when
// src doesn't implement it.
type CheckSource interface {
	FootprintChecks(ctx context.Context, repo string) ([]contracts.FootprintBagCheck, error)
}

// Gather lists workspaces, sessions and delegates from src and builds
// Inputs from them (FromRecords). A listing that fails is left out and
// reported in notes — the scan then covers what the others named — so one
// Data Service hiccup never empties the footprint. Landed stays nil
// ("unavailable"): the Data Service records Land's merge commit, not the
// branch tip the landed check keys on.
func Gather(ctx context.Context, src Source, madsHome string) (in footprint.Inputs, notes []string) {
	return GatherRepos(ctx, src, madsHome, nil)
}

// GatherRepos is Gather for a fixed repo list: the sessions' and delegates'
// hints are read as usual, but the ledger and commit records are asked about
// repos (not the repos the records name) and Inputs.Repos is repos. The
// validation harness uses it to score a scratch clone with real session data
// without ever scanning the live repos. A nil repos means Gather.
func GatherRepos(ctx context.Context, src Source, madsHome string, repos []string) (in footprint.Inputs, notes []string) {
	ws, err := src.Workspaces(ctx)
	if err != nil {
		notes = append(notes, fmt.Sprintf("couldn't list workspaces: %v", err))
	}
	sessions, err := src.Sessions(ctx, "")
	if err != nil {
		notes = append(notes, fmt.Sprintf("couldn't list sessions: %v", err))
	}
	delegates, err := src.Delegates(ctx, "")
	if err != nil {
		notes = append(notes, fmt.Sprintf("couldn't list subagents: %v", err))
	}
	in = FromRecords(ws, sessions, delegates, madsHome)
	if repos != nil {
		in.Repos = repos
	}
	if fo, ok := src.(FolderOwnerSource); ok {
		owners, err := fetchFolderOwners(ctx, fo, in.Repos)
		if err != nil {
			notes = append(notes, fmt.Sprintf("couldn't read the touch ledger: %v", err))
		}
		in.FolderOwners = owners
	}
	if co, ok := src.(CommitOwnerSource); ok {
		owners, err := fetchCommitOwners(ctx, co, in.Repos)
		if err != nil {
			notes = append(notes, fmt.Sprintf("couldn't read commit records: %v", err))
		}
		in.CommitOwners = owners
	}
	if ks, ok := src.(KeepSource); ok {
		keeps, err := ks.FootprintKeeps(ctx, "")
		if err != nil {
			notes = append(notes, fmt.Sprintf("couldn't read Keep decisions: %v", err))
		}
		in.Keeps = keeps
	}
	if cs, ok := src.(CheckSource); ok {
		checks, err := cs.FootprintChecks(ctx, "")
		if err != nil {
			notes = append(notes, fmt.Sprintf("couldn't read cached work checks: %v", err))
		}
		in.Checks = checks
	}
	return in, notes
}

// ResumeFunc answers "can this session still resume?" for a provider's
// session handle (a thin adapter over providers/provider.Registry.CanResume;
// this package stays free of providers). A nil func, or an error, means
// "unknown".
type ResumeFunc func(ctx context.Context, providerName, ref string) (footprint.ResumeState, error)

// resumeChecks bounds how many sessions one ResumeStates call asks about, and
// resumeTimeout how long it spends in all: the check reads a local store
// (milliseconds), so this only guards a pathological machine.
const (
	resumeChecks  = 200
	resumeTimeout = 10 * time.Second
)

// ResumeStates fills in.ResumeStates for the sessions that own work in snap
// and aren't running (only those can get an Ask the session button): each
// one's provider is asked whether its conversation still exists. A session
// without a provider handle, or whose check fails, gets no entry, which
// BuildPlan reads as available. With fn nil it leaves in untouched.
func ResumeStates(ctx context.Context, snap contracts.Footprint, in *footprint.Inputs, fn ResumeFunc) {
	if fn == nil {
		return
	}
	hints := map[string]footprint.SessionHint{}
	for _, h := range in.Sessions {
		hints[h.ID] = h
	}
	ctx, cancel := context.WithTimeout(ctx, resumeTimeout)
	defer cancel()
	out := map[string]footprint.ResumeState{}
	for _, r := range snap.Repos {
		for _, it := range r.Items {
			id := it.Owner.SessionID
			h, ok := hints[id]
			if id == "" || !ok || h.Active || h.Provider == "" || h.ProviderRef == "" {
				continue
			}
			if _, done := out[id]; done || len(out) >= resumeChecks {
				continue
			}
			st, err := fn(ctx, h.Provider, h.ProviderRef)
			if err != nil {
				continue
			}
			out[id] = st
		}
	}
	in.ResumeStates = out
}

// fetchFolderOwners asks the ledger about every worktree folder of the
// repos (main folder and linked worktrees, via `git worktree list`).
func fetchFolderOwners(ctx context.Context, src FolderOwnerSource, repos []string) (map[string]footprint.FolderOwner, error) {
	var folders []string
	seen := map[string]bool{}
	for _, repo := range footprint.ResolveRepos(ctx, repos) {
		for _, f := range worktreeFolders(ctx, repo) {
			if !seen[f] {
				seen[f] = true
				folders = append(folders, f)
			}
		}
	}
	if len(folders) == 0 {
		return nil, nil
	}
	list, err := src.FolderOwners(ctx, folders)
	if err != nil {
		return nil, err
	}
	out := map[string]footprint.FolderOwner{}
	for _, o := range list {
		out[o.Folder] = footprint.FolderOwner{SessionID: o.SessionID, SessionName: o.SessionName, Rows: o.Rows, LastAt: o.LastAt}
	}
	return out, nil
}

// fetchCommitOwners asks which session recorded each local branch's tip
// commit, across the repos. Only tips are asked about (docs: for work already
// in main a branch's other commits are indistinguishable from main's own).
func fetchCommitOwners(ctx context.Context, src CommitOwnerSource, repos []string) (map[string]footprint.CommitOwner, error) {
	var tips []string
	seen := map[string]bool{}
	for _, repo := range footprint.ResolveRepos(ctx, repos) {
		for _, tip := range branchTips(ctx, repo) {
			if !seen[tip] {
				seen[tip] = true
				tips = append(tips, tip)
			}
		}
	}
	if len(tips) == 0 {
		return nil, nil
	}
	list, err := src.CommitOwners(ctx, tips)
	if err != nil {
		return nil, err
	}
	out := map[string]footprint.CommitOwner{}
	for _, o := range list {
		out[o.Hash] = footprint.CommitOwner{SessionID: o.SessionID, SessionName: o.SessionName}
	}
	return out, nil
}

// branchTips lists the tip SHAs of repo's local branches.
func branchTips(ctx context.Context, repo string) []string {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "for-each-ref", "--format=%(objectname)", "refs/heads/")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}
	var tips []string
	for _, l := range strings.Split(string(out), "\n") {
		if l = strings.TrimSpace(l); l != "" {
			tips = append(tips, l)
		}
	}
	return tips
}

// worktreeFolders lists a repo's worktree folders (the main one first),
// canonicalised like the scanner's folder paths.
func worktreeFolders(ctx context.Context, repo string) []string {
	cmd := exec.CommandContext(ctx, "git", "-C", repo, "worktree", "list", "--porcelain")
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return []string{repo}
	}
	var folders []string
	for _, l := range strings.Split(string(out), "\n") {
		if p, ok := strings.CutPrefix(l, "worktree "); ok && p != "" {
			if r, err := filepath.EvalSymlinks(p); err == nil {
				p = r
			}
			folders = append(folders, filepath.Clean(p))
		}
	}
	return folders
}

// FromRecords builds Inputs: Repos is every workspace repo, every session's
// dir / cwd / worktree_dir and every delegate's worktree_path, unresolved
// (footprint.Scan resolves each to its main folder and de-duplicates);
// Sessions and Delegates carry ownership and liveness.
func FromRecords(ws []contracts.Workspace, sessions []contracts.Session, delegates []contracts.Delegate, madsHome string) footprint.Inputs {
	in := footprint.Inputs{MadsHome: madsHome}
	seen := map[string]bool{}
	add := func(p string) {
		if p == "" || !filepath.IsAbs(p) {
			return
		}
		p = filepath.Clean(p)
		if !seen[p] {
			seen[p] = true
			in.Repos = append(in.Repos, p)
		}
	}
	for _, w := range ws {
		for _, r := range w.Repos {
			add(r.AbsPath())
		}
	}
	for _, s := range sessions {
		h := footprint.SessionHint{ID: s.ID, Name: s.Name, Active: s.Activity == contracts.SessionActive, Branch: s.WorktreeBranch, Provider: s.Provider, ProviderRef: s.ProviderRef}
		for _, d := range []string{s.Dir, s.Cwd, s.WorktreeDir} {
			if d != "" {
				h.Dirs = append(h.Dirs, d)
			}
			add(d)
		}
		in.Sessions = append(in.Sessions, h)
	}
	for _, d := range delegates {
		if d.WorktreePath == "" {
			continue
		}
		in.Delegates = append(in.Delegates, footprint.DelegateHint{SessionID: d.SessionID, WorktreePath: d.WorktreePath, Branch: d.Branch})
		add(d.WorktreePath)
	}
	return in
}

// DefaultMadsHome is $MADS_HOME, else ~/.mads (services' own default).
func DefaultMadsHome() string {
	if dir := os.Getenv("MADS_HOME"); dir != "" {
		return dir
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ".mads"
	}
	return filepath.Join(home, ".mads")
}
