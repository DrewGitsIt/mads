package footprint

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/sessionwt"
)

// Cleanup deletes user data, so it is built as two passes with the same
// rules (docs/FOOTPRINT-DESIGN.md, "Cleanup modes" and "Never:"):
//
//   - Plan is pure over a fresh scan: it decides, per requested item, what
//     would happen or why it won't. It only reads (listIgnored for
//     rebuildable dirs).
//   - Execute runs Plan again, then, per repo, takes the repo lock
//     (<git-common-dir>/mads-land.lock, so it never races Land or the
//     pipeline engine) and re-checks every item against the live repo
//     immediately before acting on it. Anything that changed since the scan
//     is skipped, never "fixed up".
//
// Refusals hold in both passes: never the central branch's local
// counterpart, never the branch checked out in the main folder, never the
// main folder itself (except clearing its logs / test output), never a
// folder with uncommitted files (unless the request says DiscardUncommitted), a lock, a live mads session or a live
// process, never a folder holding another repo or worktree, and never a path
// outside the repo's folders. Clearing only ever deletes paths git reports
// as ignored right now and rules.go classifies into the requested class.

// ExecOptions are the facts cleanup needs at execution time.
type ExecOptions struct {
	// Now stamps archive refs; nil means time.Now.
	Now func() time.Time
	// LiveFolder reports whether a mads session is active in the folder.
	// nil means none are. (Live processes are detected inside the package.)
	LiveFolder func(folder string) bool
	// FolderLiveness makes liveness per folder, not per owning session
	// (docs/FOOTPRINT-DESIGN.md, "B-live"): an item whose only live reason
	// is that its owner's session is running is judged by whether anything
	// is working in *its folder* right now (LiveFolder, the process table),
	// which every removal checks anyway. Only the automation sets it, and
	// only after BuildPlan judged the folder idle; the default (a manual
	// cleanup) keeps the stricter session-wide refusal.
	FolderLiveness bool
}

// Skip reasons shared by Plan and Execute (human sentences, shown as is).
const (
	skipGone        = "no longer exists"
	skipUnknownMode = "unknown mode"
	skipConfirm     = "needs a look — confirm to remove"
	skipChanged     = "changed since you looked"
	skipCheckout    = "is checked out in the main folder"
	skipNoFolder    = "has no folder"
	skipFolderGone  = "its folder is gone"
	skipLocked      = "its folder is locked"
	skipLiveSession = "a session is working in it"
	skipLiveProcess = "a program is running in its folder"
	skipLiveUnknown = "couldn't check for running processes"
	skipNested      = "has another repo or worktree inside it"
	skipCancelled   = "cancelled before it ran"
	skipDirtyMoved  = "changed since you looked: new uncommitted changes"
)

// planned is one action Plan decided on, with the scanned facts Execute
// re-verifies.
type planned struct {
	step contracts.FootprintCleanupStep
	repo *contracts.FootprintRepo
	item contracts.FootprintItem
}

// Plan says what req would do against repos (a fresh scan of every repo the
// requested items belong to). Items not found, not allowed in this mode, or
// review items without ConfirmReview land in Skipped with a reason.
//
// Dependents carries two kinds of kept-by relationship, told apart by
// whether Keeper is itself one of the plan's removed branches (in the same
// repo):
//
//   - Keeper not removed: Count removed "kept" items rely on Keeper staying
//     (their work survives only there) — "kept by c1-acp-keys ×35".
//   - Keeper removed: Count items that are not being removed name Keeper as
//     their keeper; they lose it, and the next scan judges them afresh.
//
// A remove step's ArchiveRef is the unsuffixed name for today (UTC);
// Execute's Done step carries the ref actually written, which may have a -N
// date suffix (archive.go).
//
// Removed items whose keeper is removed too get no entry: the keeper's own
// verdict (and Discards) already covers that work. Keeper is a keeper's
// Verdict.KeptByEnd, or KeptBy when there's no end recorded.
func Plan(ctx context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest) contracts.FootprintCleanupPlan {
	p, _ := plan(ctx, repos, req, time.Now(), false)
	return p
}

// plan is Plan with the archive date pinned, also returning the actions
// with the facts behind them for Execute.
//
// perFolder is ExecOptions.FolderLiveness.
func plan(ctx context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest, now time.Time, perFolder bool) (contracts.FootprintCleanupPlan, []planned) {
	out := contracts.FootprintCleanupPlan{
		Mode:    req.Mode,
		Actions: []contracts.FootprintCleanupStep{},
		Skipped: []contracts.FootprintSkip{},
	}
	type loc struct{ repo, item int }
	index := map[string]loc{}
	for ri := range repos {
		for ii := range repos[ri].Items {
			index[repos[ri].Items[ii].ID] = loc{ri, ii}
		}
	}
	var acts []planned
	seen := map[string]bool{}
	for _, id := range req.Items {
		if seen[id] {
			continue
		}
		seen[id] = true
		skip := func(reason string) {
			out.Skipped = append(out.Skipped, contracts.FootprintSkip{ID: id, Reason: reason})
		}
		l, ok := index[id]
		if !ok {
			skip(skipGone)
			continue
		}
		repo := &repos[l.repo]
		it := repo.Items[l.item]
		step := contracts.FootprintCleanupStep{ID: id, Repo: repo.Path, Branch: it.Branch, Safety: it.Safety}
		switch req.Mode {
		case contracts.CleanupRemove:
			if reason := removeRefusal(repo, it, req, perFolder); reason != "" {
				skip(reason)
				continue
			}
			if it.Folder != nil {
				step.Folder = it.Folder.Path
				if !it.Folder.Missing && it.Folder.Bytes > 0 {
					step.Bytes = it.Folder.Bytes
				}
			}
			step.ArchiveRef = archiveRefName(now, 1, it.Branch)
			if req.DiscardUncommitted && it.Folder != nil && !it.Folder.Missing && it.Folder.Dirty > 0 {
				if !approvedUncommitted(req, id, it.Folder.DirtyFingerprint) {
					skip(skipDirtyMoved)
					continue
				}
				step.DiscardsUncommitted = it.Folder.Dirty
			}
		case contracts.CleanupClearArtifacts:
			if reason := folderRefusal(it); reason != "" {
				skip(reason)
				continue
			}
			for _, a := range it.Artifacts {
				step.Paths = append(step.Paths, a.Path)
				if a.Bytes > 0 {
					step.Bytes += a.Bytes
				}
			}
			if len(step.Paths) == 0 {
				skip("has no logs or test output to clear")
				continue
			}
			step.Folder = it.Folder.Path
		case contracts.CleanupClearRebuildables:
			if reason := folderRefusal(it); reason != "" {
				skip(reason)
				continue
			}
			if it.Folder.Primary || it.Safety == contracts.SafetyCheckout {
				skip("is the repo's main folder — rebuildables are only cleared in extra folders")
				continue
			}
			ign, err := listIgnored(ctx, it.Folder.Path)
			if err != nil {
				skip("couldn't list its folder: " + err.Error())
				continue
			}
			_, rebuild := classifyIgnored(ign)
			if len(rebuild) == 0 {
				skip("has nothing rebuildable to clear")
				continue
			}
			step.Paths = rebuild
			step.Folder = it.Folder.Path
			if it.Folder.RebuildableBytes > 0 {
				step.Bytes = it.Folder.RebuildableBytes
			}
		default:
			skip(skipUnknownMode)
			continue
		}
		acts = append(acts, planned{step: step, repo: repo, item: it})
	}

	repoSet := map[string]bool{}
	removing := map[string]bool{} // repo + "\x00" + branch
	for _, a := range acts {
		out.Actions = append(out.Actions, a.step)
		out.Bytes += a.step.Bytes
		out.DiscardsUncommitted += a.step.DiscardsUncommitted
		repoSet[a.step.Repo] = true
		if a.step.Folder != "" && (a.item.Folder == nil || !a.item.Folder.Missing) {
			out.Folders++
		}
		if req.Mode == contracts.CleanupRemove {
			out.Branches++
			removing[a.step.Repo+"\x00"+a.step.Branch] = true
			if a.item.Safety == contracts.SafetyReview && a.item.Verdict.Kind != contracts.VerdictKept {
				out.Discards += a.item.Verdict.Ahead
			}
		}
	}
	out.Repos = len(repoSet)
	if req.Mode == contracts.CleanupRemove {
		out.Dependents = dependents(repos, acts, removing)
	}
	return out, acts
}

// keeperOf is the branch an item's work survives on, "" when not kept.
func keeperOf(it contracts.FootprintItem) string {
	if it.Verdict.Kind != contracts.VerdictKept {
		return ""
	}
	if it.Verdict.KeptByEnd != "" {
		return it.Verdict.KeptByEnd
	}
	return it.Verdict.KeptBy
}

// dependents builds Plan's Dependents (see Plan for the two kinds), in
// first-seen order.
func dependents(repos []contracts.FootprintRepo, acts []planned, removing map[string]bool) []contracts.FootprintDependent {
	var order []string
	counts := map[string]int{}
	keeper := map[string]string{}
	add := func(repo, k string) {
		key := repo + "\x00" + k
		if _, ok := counts[key]; !ok {
			order = append(order, key)
			keeper[key] = k
		}
		counts[key]++
	}
	for _, a := range acts {
		if k := keeperOf(a.item); k != "" && !removing[a.step.Repo+"\x00"+k] {
			add(a.step.Repo, k)
		}
	}
	for _, r := range repos {
		for _, it := range r.Items {
			if removing[r.Path+"\x00"+it.Branch] {
				continue
			}
			if k := keeperOf(it); k != "" && removing[r.Path+"\x00"+k] {
				add(r.Path, k)
			}
		}
	}
	var out []contracts.FootprintDependent
	for _, key := range order {
		out = append(out, contracts.FootprintDependent{Keeper: keeper[key], Count: counts[key]})
	}
	return out
}

// removeRefusal is why it may not be removed ("" when it may).
func removeRefusal(repo *contracts.FootprintRepo, it contracts.FootprintItem, req contracts.FootprintCleanupRequest, perFolder bool) string {
	switch {
	case it.Branch == "":
		return "has no branch"
	case it.Branch == repo.Central.Local:
		return fmt.Sprintf("is %s, the repo's main branch", it.Branch)
	case it.Branch == repo.CheckedOut, it.Safety == contracts.SafetyCheckout,
		it.Folder != nil && it.Folder.Primary:
		return skipCheckout
	case it.Safety == contracts.SafetyKeep:
		return keepReason(it, req, perFolder)
	case it.Safety == contracts.SafetyReview:
		if !req.ConfirmReview {
			return skipConfirm
		}
		return ""
	case it.Safety == contracts.SafetySafe:
		return ""
	}
	return fmt.Sprintf("can't be removed (safety %q)", it.Safety)
}

// folderRefusal is why its folder can't be cleared ("" when it can).
func folderRefusal(it contracts.FootprintItem) string {
	switch {
	case it.Folder == nil:
		return skipNoFolder
	case it.Folder.Missing:
		return skipFolderGone
	}
	return ""
}

// keepReason is the human sentence for a keep item's most important reason
// the request doesn't cover ("" when it covers them all): ConfirmReview
// covers the "look first" reasons (work not in main, diverged, kept only by a
// review item), DiscardUncommitted covers uncommitted files. A live session or
// process, a lock and the age and shallow guards are never covered (with
// perFolder, a running owner alone is not a live session: the folder's own
// liveness is checked at execution).
func keepReason(it contracts.FootprintItem, req contracts.FootprintCleanupRequest, perFolder bool) string {
	for _, r := range it.Reasons {
		switch r {
		case contracts.ReasonUncommitted:
			if req.DiscardUncommitted {
				continue
			}
			n := 0
			if it.Folder != nil {
				n = it.Folder.Dirty
			}
			return uncommittedReason(n)
		case contracts.ReasonLocked:
			return skipLocked
		case contracts.ReasonLiveSession:
			if perFolder {
				continue // the folder's own liveness is checked at execution (folderBusy)
			}
			return skipLiveSession
		case contracts.ReasonLiveProcess:
			return skipLiveProcess
		case contracts.ReasonUnlanded:
			if req.ConfirmReview {
				continue
			}
			return "has work that isn't in main yet"
		case contracts.ReasonDiverged, contracts.ReasonKeptByReview:
			if req.ConfirmReview {
				continue
			}
			return skipConfirm
		case contracts.ReasonTooNew:
			return "moved in the last day"
		case contracts.ReasonShallow:
			return "its repo is a shallow clone, so it can't be checked"
		}
	}
	if len(it.Reasons) > 0 {
		return ""
	}
	return "is marked keep"
}

func uncommittedReason(n int) string {
	switch {
	case n == 1:
		return "has 1 uncommitted file"
	case n > 1:
		return fmt.Sprintf("has %d uncommitted files", n)
	}
	return "has uncommitted files"
}

// Execute performs req against repos (a fresh scan), re-checking each item
// under the repo's mads-land.lock immediately before acting on it.
//
// A branch is deleted only after its tip is saved under
// refs/mads/archive/ and its folder (if any) is gone; if the folder can't be
// removed the branch stays and the step is skipped with git's error (the
// archive ref stays too — it is harmless and swept after the retention). The
// context is checked between steps; a cancelled run reports the rest as
// skipped.
func Execute(ctx context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest, opts ExecOptions) contracts.FootprintCleanupResult {
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()
	p, acts := plan(ctx, repos, req, now, opts.FolderLiveness)
	res := contracts.FootprintCleanupResult{
		Done:    []contracts.FootprintCleanupStep{},
		Skipped: append([]contracts.FootprintSkip{}, p.Skipped...),
	}
	var order []string
	groups := map[string][]planned{}
	for _, a := range acts {
		if _, ok := groups[a.step.Repo]; !ok {
			order = append(order, a.step.Repo)
		}
		groups[a.step.Repo] = append(groups[a.step.Repo], a)
	}
	for _, repo := range order {
		steps := groups[repo]
		ran := 0
		err := sessionwt.WithLock(ctx, repo, func() error {
			for _, a := range steps {
				ran++
				if ctx.Err() != nil {
					res.Skipped = append(res.Skipped, contracts.FootprintSkip{ID: a.step.ID, Reason: skipCancelled})
					continue
				}
				var done contracts.FootprintCleanupStep
				var reason string
				if req.Mode == contracts.CleanupRemove {
					done, reason = execRemove(ctx, a, req, opts, now)
				} else {
					done, reason = execClear(ctx, a, req.Mode, opts)
				}
				if reason != "" {
					res.Skipped = append(res.Skipped, contracts.FootprintSkip{ID: a.step.ID, Reason: reason})
					continue
				}
				res.Done = append(res.Done, done)
				res.Bytes += done.Bytes
			}
			return nil
		})
		if err != nil {
			reason := "couldn't lock the repo: " + err.Error()
			if ctx.Err() != nil {
				reason = skipCancelled
			}
			for _, a := range steps[ran:] {
				res.Skipped = append(res.Skipped, contracts.FootprintSkip{ID: a.step.ID, Reason: reason})
			}
		}
	}
	return res
}

// execRemove re-verifies one remove step against the live repo and performs
// it: archive the tip, remove the folder, delete the branch. Caller holds
// the repo lock. Returns the done step, or a skip reason.
func execRemove(ctx context.Context, a planned, req contracts.FootprintCleanupRequest, opts ExecOptions, now time.Time) (contracts.FootprintCleanupStep, string) {
	repo, it, step := a.step.Repo, a.item, a.step
	if reason := removeRefusal(a.repo, it, req, opts.FolderLiveness); reason != "" {
		return step, reason
	}
	tip, ok := branchTip(ctx, repo, it.Branch)
	if !ok || tip != it.Tip {
		return step, skipChanged
	}
	wts, err := cleanupWorktrees(ctx, repo)
	if err != nil {
		return step, "couldn't list the repo's folders: " + err.Error()
	}
	// Where the branch is checked out now must be exactly where the scan
	// saw it (or nowhere, for a branch without a folder).
	var at *cleanupWorktree
	for i := range wts {
		if wts[i].Branch == "refs/heads/"+it.Branch {
			at = &wts[i]
			break
		}
	}
	folder := ""
	if it.Folder != nil {
		folder = it.Folder.Path
	}
	switch {
	case at == nil && folder != "":
		return step, skipChanged
	case at != nil && folder == "":
		return step, skipChanged
	case at != nil && !samePath(at.Path, folder):
		return step, skipChanged
	case at != nil && at.Primary:
		return step, skipCheckout
	case at != nil && at.Locked:
		return step, skipLocked
	}
	present := false
	if folder != "" {
		if fi, err := os.Lstat(folder); err == nil && fi.IsDir() {
			present = true
		} else if err == nil || !errors.Is(err, fs.ErrNotExist) {
			// A file, a symlink, or unreadable: not a folder git made.
			return step, skipChanged
		}
	}
	if present {
		discards, reason := folderBusy(ctx, folder, wts, opts, req.DiscardUncommitted, req.UncommittedFingerprints[it.ID])
		if reason != "" {
			return step, reason
		}
		step.DiscardsUncommitted = discards
		if b, err := treeBytes(folder); err == nil {
			step.Bytes = b
		}
	} else {
		step.Bytes = 0
		step.DiscardsUncommitted = 0
	}

	ref, err := archiveTip(ctx, repo, now, it.Branch, tip)
	if err != nil {
		return step, "couldn't archive its tip, so nothing was removed: " + err.Error()
	}
	step.ArchiveRef = ref

	if folder != "" {
		// One --force: removes untracked/ignored content (node_modules) but
		// still refuses a folder locked since we looked.
		if _, err := git(ctx, repo, "worktree", "remove", "--force", folder); err != nil {
			if _, serr := os.Lstat(folder); serr == nil {
				return step, fmt.Sprintf("couldn't remove its folder, so the branch was kept (tip archived at %s): %v", ref, err)
			}
			if _, perr := git(ctx, repo, "worktree", "prune"); perr != nil {
				return step, fmt.Sprintf("couldn't prune its missing folder, so the branch was kept (tip archived at %s): %v", ref, perr)
			}
		}
	}
	// Last look: a branch moved while its folder was removed is kept.
	if cur, ok := branchTip(ctx, repo, it.Branch); !ok || cur != tip {
		return step, fmt.Sprintf("%s: its folder was removed but the branch was kept (tip archived at %s)", skipChanged, ref)
	}
	if _, err := git(ctx, repo, "branch", "-D", "--", it.Branch); err != nil {
		return step, fmt.Sprintf("couldn't delete the branch (tip archived at %s): %v", ref, err)
	}
	return step, ""
}

// approvedUncommitted reports whether the request carries the fingerprint of
// item id's uncommitted state as scanned (a missing or unreadable one never
// matches).
func approvedUncommitted(req contracts.FootprintCleanupRequest, id, scanned string) bool {
	a := req.UncommittedFingerprints[id]
	return a != "" && a == scanned
}

// folderBusy is why an existing folder can't be removed right now ("" when
// it can): uncommitted files (unless discard says to delete them, in which
// case their count comes back), a live session or process, or another repo or
// worktree nested inside (git worktree remove would delete it with the
// folder). Liveness is checked either way: discarding never overrides it.
func folderBusy(ctx context.Context, folder string, wts []cleanupWorktree, opts ExecOptions, discard bool, approved string) (int, string) {
	st, err := git(ctx, folder, "status", "--porcelain")
	if err != nil {
		return 0, "couldn't check for uncommitted files: " + err.Error()
	}
	n := len(lines(st))
	if n > 0 && !discard {
		return 0, uncommittedReason(n)
	}
	if reason := folderLive(ctx, folder, opts); reason != "" {
		return 0, reason
	}
	root := canonicalPath(folder)
	for _, w := range wts {
		if c := canonicalPath(w.Path); c != root && pathWithin(root, c) {
			return 0, skipNested
		}
	}
	nested, err := nestedRepoIn(ctx, folder)
	if err != nil {
		return 0, "couldn't check what's inside its folder: " + err.Error()
	}
	if nested {
		return 0, skipNested
	}
	if n > 0 {
		// Only what the user saw may be discarded: the state right now must
		// be the state the card was drawn from.
		if now, err := UncommittedFingerprint(ctx, folder); approved == "" || err != nil || now != approved {
			return 0, skipDirtyMoved
		}
	}
	return n, ""
}

// folderLive is why folder counts as live ("" when it doesn't): a mads
// session in it, a process with its cwd inside, or no way to tell.
func folderLive(ctx context.Context, folder string, opts ExecOptions) string {
	if opts.LiveFolder != nil && opts.LiveFolder(folder) {
		return skipLiveSession
	}
	live, err := liveProcessIn(ctx, folder)
	if err != nil {
		return skipLiveUnknown
	}
	if live {
		return skipLiveProcess
	}
	return ""
}

// execClear re-verifies one clear step and deletes its paths. Each path is
// deleted only if git lists it as ignored right now, rules.go puts it in the
// mode's class, and it resolves to inside the folder. Caller holds the repo
// lock.
func execClear(ctx context.Context, a planned, mode string, opts ExecOptions) (contracts.FootprintCleanupStep, string) {
	step, it := a.step, a.item
	if reason := folderRefusal(it); reason != "" {
		return step, reason
	}
	folder := it.Folder.Path
	if fi, err := os.Stat(folder); err != nil || !fi.IsDir() {
		return step, skipFolderGone
	}
	wts, err := cleanupWorktrees(ctx, a.step.Repo)
	if err != nil {
		return step, "couldn't list the repo's folders: " + err.Error()
	}
	root := canonicalPath(folder)
	registered := false
	for _, w := range wts {
		if canonicalPath(w.Path) == root {
			registered = true
			if mode == contracts.CleanupClearRebuildables && w.Primary {
				return step, "is the repo's main folder — rebuildables are only cleared in extra folders"
			}
		}
	}
	if !registered {
		return step, skipChanged
	}
	if reason := folderLive(ctx, folder, opts); reason != "" {
		return step, reason
	}
	ign, err := listIgnored(ctx, folder)
	if err != nil {
		return step, "couldn't list its folder: " + err.Error()
	}
	arts, rebuild := classifyIgnored(ign)
	allowed := map[string]bool{}
	if mode == contracts.CleanupClearArtifacts {
		for _, x := range arts {
			allowed[x.Path] = true
		}
	} else {
		for _, x := range rebuild {
			allowed[x] = true
		}
	}
	step.Paths = nil
	step.Bytes = 0
	for _, rel := range a.step.Paths {
		if ctx.Err() != nil {
			break
		}
		if !allowed[rel] {
			continue
		}
		abs, ok := pathInFolder(root, rel)
		if !ok || holdsWorktree(abs, wts) {
			continue
		}
		b, _ := treeBytes(abs)
		if err := os.RemoveAll(abs); err != nil {
			// Partly deleted at most; count nothing for it.
			continue
		}
		step.Paths = append(step.Paths, rel)
		step.Bytes += b
	}
	if len(step.Paths) == 0 {
		return step, "nothing left to clear — it " + skipChanged
	}
	return step, ""
}

// pathInFolder joins rel onto root (canonical) and returns the path to
// delete, only when it stays inside root: rel must be relative with no "..",
// and its parent, with symlinks resolved, must still be root or below it.
// The last element itself is not resolved, so a symlink there is deleted as
// a link — os.RemoveAll never follows it.
func pathInFolder(root, rel string) (string, bool) {
	rel = strings.TrimSuffix(rel, "/")
	if rel == "" || filepath.IsAbs(rel) {
		return "", false
	}
	clean := filepath.Clean(filepath.FromSlash(rel))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", false
	}
	if filepath.Base(clean) == ".git" {
		return "", false
	}
	parent, err := filepath.EvalSymlinks(filepath.Join(root, filepath.Dir(clean)))
	if err != nil || !pathWithin(root, parent) {
		return "", false
	}
	abs := filepath.Join(parent, filepath.Base(clean))
	if abs == root || !pathWithin(root, abs) {
		return "", false
	}
	return abs, true
}

// holdsWorktree reports whether a registered worktree lives at or under p.
func holdsWorktree(p string, wts []cleanupWorktree) bool {
	for _, w := range wts {
		if pathWithin(p, canonicalPath(w.Path)) {
			return true
		}
	}
	return false
}

// nestedRepoIn reports whether folder holds another repo or linked worktree
// (a ".git" file or dir below its top level) — `git worktree remove`
// deletes those along with the folder. Rebuildable dirs aren't searched
// (a git dependency in node_modules is rebuilt too) so the walk stays fast;
// worktrees registered with this repo are caught from `worktree list`
// wherever they are. An unreadable directory is an error: can't verify.
func nestedRepoIn(ctx context.Context, folder string) (bool, error) {
	errFound := errors.New("found")
	err := filepath.WalkDir(folder, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if p == folder {
			return nil
		}
		name := d.Name()
		if name == ".git" {
			if filepath.Dir(p) == folder {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			return errFound
		}
		if d.IsDir() && rebuildableDirNames[name] {
			return filepath.SkipDir
		}
		return nil
	})
	if errors.Is(err, errFound) {
		return true, nil
	}
	return false, err
}

// treeBytes sums the sizes of regular files at or under p without following
// symlinks — what deleting p frees, near enough.
func treeBytes(p string) (int64, error) {
	var n int64
	err := filepath.WalkDir(p, func(_ string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n, err
}

// branchTip is refs/heads/<branch>'s commit, ok false when it doesn't exist.
func branchTip(ctx context.Context, repo, branch string) (string, bool) {
	out, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
	if err != nil || out == "" {
		return "", false
	}
	return out, true
}

// samePath compares two paths after resolving symlinks (git may report a
// folder as /private/var/… that the scan named /var/…).
func samePath(a, b string) bool {
	return canonicalPath(a) == canonicalPath(b)
}

// cleanupWorktree is one `git worktree list --porcelain` entry.
type cleanupWorktree struct {
	Path    string
	Branch  string // refs/heads/<name>, "" when detached
	Primary bool   // the first entry: the main folder
	Locked  bool
}

// cleanupWorktrees lists the repo's worktrees as git sees them now.
func cleanupWorktrees(ctx context.Context, repo string) ([]cleanupWorktree, error) {
	out, err := git(ctx, repo, "worktree", "list", "--porcelain", "-z")
	if err != nil {
		return nil, err
	}
	var res []cleanupWorktree
	var cur *cleanupWorktree
	for _, f := range strings.Split(out, "\x00") {
		switch {
		case f == "":
			cur = nil
		case strings.HasPrefix(f, "worktree "):
			res = append(res, cleanupWorktree{Path: strings.TrimPrefix(f, "worktree "), Primary: len(res) == 0})
			cur = &res[len(res)-1]
		case cur == nil:
		case strings.HasPrefix(f, "branch "):
			cur.Branch = strings.TrimPrefix(f, "branch ")
		case f == "locked" || strings.HasPrefix(f, "locked "):
			cur.Locked = true
		}
	}
	return res, nil
}
