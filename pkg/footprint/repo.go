package footprint

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// scanLoc scans one resolved repo: inventory, central branch, folder facts,
// verdicts, owners, safety, history.
func (s *scanner) scanLoc(ctx context.Context, loc repoLoc, in Inputs) repoResult {
	now := in.now()
	repo := contracts.FootprintRepo{Path: loc.Main, Name: filepath.Base(loc.Main), Items: []contracts.FootprintItem{}}
	res := repoResult{}
	fail := func(err error) repoResult {
		repo.Error = err.Error()
		res.repo = repo
		return res
	}

	var (
		refs    []ref
		wts     []worktree
		remotes string
		errs    [3]error
	)
	forEach(3, 3, func(i int) {
		switch i {
		case 0:
			refs, errs[0] = s.listRefs(ctx, loc.Main)
		case 1:
			wts, errs[1] = s.listWorktrees(ctx, loc.Main)
		case 2:
			remotes, errs[2] = s.git(ctx, loc.Main, "remote")
		}
	})
	for _, err := range errs {
		if err != nil {
			return fail(err)
		}
	}
	c, ok := resolveCentral(refs, len(lines(remotes)) > 0)
	if !ok {
		if c.Source == contracts.CentralLocalOnly {
			return fail(fmt.Errorf("no central branch: no remote, and no local main or master"))
		}
		return fail(fmt.Errorf("no central branch: no origin/HEAD, and no local main or master"))
	}

	// Worktrees by branch. Detached linked worktrees have no branch to
	// judge; they're skipped with a note.
	byBranch := map[string]*worktree{}
	var main *worktree
	detached := 0
	var folders []string
	for i := range wts {
		w := &wts[i]
		if w.Main && !w.Bare {
			main = w
		}
		if !w.Missing && !w.Bare {
			folders = append(folders, w.Path)
		}
		switch {
		case w.Bare:
		case w.Branch != "":
			if _, dup := byBranch[w.Branch]; !dup {
				byBranch[w.Branch] = w
			}
		case !w.Main:
			detached++
		}
	}
	if detached > 0 {
		res.notes = append(res.notes, fmt.Sprintf("%s: skipped %s with a detached HEAD", repo.Name, plural(detached, "worktree")))
	}
	if main != nil {
		repo.CheckedOut = main.Branch
	}

	localTip := ""
	for _, r := range refs {
		if r.Name == "refs/heads/"+c.Local {
			localTip = r.Tip
		}
	}
	s.fillCentral(ctx, loc.Main, loc.CommonDir, &c, localTip)
	repo.Central = c.FootprintCentral
	repo.Central.SHA = c.Tip

	// Items: every local branch but central's local counterpart — except
	// when the counterpart is what the main folder has checked out: the main
	// folder is always shown (as a checkout, never removable) so its disk
	// use and artifacts are visible.
	var items []contracts.FootprintItem
	var checkout []bool
	for _, r := range refs {
		name, isHead := strings.CutPrefix(r.Name, "refs/heads/")
		if !isHead {
			continue
		}
		inMain := main != nil && main.Branch == name
		if name == c.Local && !inMain {
			continue
		}
		it := contracts.FootprintItem{
			ID: loc.Main + "#" + name, Branch: name, Tip: r.Tip, TipAt: r.At, Subject: r.Subject,
		}
		if w := byBranch[name]; w != nil {
			it.Folder = &contracts.FootprintFolder{Path: w.Path, Primary: w.Main, Locked: w.Locked, Missing: w.Missing, Bytes: -1, RebuildableBytes: -1}
		}
		items = append(items, it)
		checkout = append(checkout, inMain)
	}

	s.folderFacts(ctx, items, folders, now, &res)
	if fileExists(filepath.Join(loc.CommonDir, "shallow")) {
		repo.Shallow = true
		res.notes = append(res.notes, fmt.Sprintf("%s is a shallow clone: verdicts beyond ancestry are unreliable until it's unshallowed", repo.Name))
	}
	s.movedAt(ctx, loc.Main, loc.CommonDir, byBranch, items)
	if err := s.judge(ctx, loc.Main, c, in.Landed, repo.Shallow, items); err != nil {
		return fail(err)
	}

	ow := newOwners(in, folders)
	minAge := in.MinAge
	if minAge == 0 {
		minAge = DefaultMinAge
	}
	safetyIn := make([]safetyInput, len(items))
	for i := range items {
		var live bool
		items[i].Owner, live = ow.owner(items[i].Folder, items[i].Branch, items[i].Tip)
		safetyIn[i] = safetyInput{
			Checkout: checkout[i], Live: live, Shallow: repo.Shallow,
			TooNew: minAge > 0 && now.Sub(items[i].MovedAt) < minAge,
		}
	}
	assignSafety(items, safetyIn)

	repo.History = s.history(ctx, loc.Main, c, items, &res)
	repo.Items = items
	if repo.Items == nil {
		repo.Items = []contracts.FootprintItem{}
	}
	res.repo = repo
	return res
}

// movedAt sets every item's MovedAt: the newest reflog entry of its branch,
// else its worktree's admin dir mtime, else the tip's commit time.
func (s *scanner) movedAt(ctx context.Context, repo, commonDir string, byBranch map[string]*worktree, items []contracts.FootprintItem) {
	forEach(len(items), gitWorkers, func(i int) {
		it := &items[i]
		it.MovedAt = it.TipAt
		it.Bookmark = reflogBookmark(commonDir, it.Branch)
		if t, ok := reflogTime(commonDir, it.Branch); ok {
			it.MovedAt = t
			return
		}
		if out, err := s.git(ctx, repo, "reflog", "show", "--format=%ct", "-n", "1", "refs/heads/"+it.Branch, "--"); err == nil {
			if sec, err := strconv.ParseInt(strings.TrimSpace(out), 10, 64); err == nil && sec > 0 {
				it.MovedAt = time.Unix(sec, 0)
				return
			}
		}
		if w := byBranch[it.Branch]; w != nil && !w.Main {
			if t, ok := adminDirMTime(commonDir, w.Path); ok {
				it.MovedAt = t
			}
		}
	})
}

// reflogBookmark reports a branch nobody committed to: its reflog is exactly
// the creation entry ("branch: Created from <start>"). Anything else (more
// entries, a rename, no reflog) is not known to be a bookmark.
func reflogBookmark(commonDir, branch string) bool {
	b, err := os.ReadFile(filepath.Join(commonDir, "logs", "refs", "heads", filepath.FromSlash(branch)))
	if err != nil {
		return false
	}
	ls := lines(strings.TrimRight(string(b), "\n"))
	if len(ls) != 1 {
		return false
	}
	_, msg, _ := strings.Cut(ls[0], "\t")
	return strings.HasPrefix(msg, "branch: Created from")
}

// reflogTime reads the newest entry's timestamp straight from
// <common dir>/logs/refs/heads/<branch> (last line: "<old> <new> <name>
// <email> <unix> <tz>\t<message>").
func reflogTime(commonDir, branch string) (time.Time, bool) {
	b, err := os.ReadFile(filepath.Join(commonDir, "logs", "refs", "heads", filepath.FromSlash(branch)))
	if err != nil {
		return time.Time{}, false
	}
	ls := lines(strings.TrimRight(string(b), "\n"))
	if len(ls) == 0 {
		return time.Time{}, false
	}
	head, _, _ := strings.Cut(ls[len(ls)-1], "\t")
	head = strings.TrimSpace(head)
	end := strings.LastIndex(head, " ")
	if end < 0 {
		return time.Time{}, false
	}
	start := strings.LastIndex(head[:end], " ")
	sec, err := strconv.ParseInt(head[start+1:end], 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}, false
	}
	return time.Unix(sec, 0), true
}

// adminDirMTime is the mtime of a linked worktree's admin dir
// (<common dir>/worktrees/<name>), found from the folder's .git file.
func adminDirMTime(commonDir, folder string) (time.Time, bool) {
	b, err := os.ReadFile(filepath.Join(folder, ".git"))
	if err != nil {
		return time.Time{}, false
	}
	dir, ok := strings.CutPrefix(strings.TrimSpace(string(b)), "gitdir:")
	if !ok {
		return time.Time{}, false
	}
	dir = strings.TrimSpace(dir)
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(folder, dir)
	}
	if !within(commonDir, dir) {
		return time.Time{}, false
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return time.Time{}, false
	}
	return fi.ModTime(), true
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// folderFacts fills Dirty, Bytes, RebuildableBytes and Artifacts for every
// item with a present folder, concurrently. Dirty is read every scan; sizes
// come from the scanner's cache when fresh.
func (s *scanner) folderFacts(ctx context.Context, items []contracts.FootprintItem, folders []string, now time.Time, res *repoResult) {
	var mu sync.Mutex
	failed := 0
	forEach(len(items), gitWorkers, func(i int) {
		f := items[i].Folder
		if f == nil || f.Missing {
			if f != nil {
				f.Bytes, f.RebuildableBytes = 0, 0
			}
			return
		}
		if out, err := s.git(ctx, f.Path, "status", "--porcelain"); err == nil {
			f.Dirty = len(lines(out))
			if f.Dirty > 0 {
				// "" when unreadable: such a folder can never be discarded.
				f.DirtyFingerprint, _ = UncommittedFingerprint(ctx, f.Path)
			}
		} else {
			// Unknown state must not read as clean.
			f.Dirty = 1
		}
		skip := map[string]bool{}
		for _, o := range folders {
			if o != f.Path && within(o, f.Path) {
				skip[o] = true
			}
		}
		e, err := s.folderSize(ctx, f.Path, skip, now)
		if err != nil {
			mu.Lock()
			failed++
			mu.Unlock()
			return
		}
		f.Bytes, f.RebuildableBytes = e.Bytes, e.Rebuildable
		if !e.Newest.IsZero() {
			t := e.Newest
			f.LastWriteAt = &t
		}
		if len(e.Artifacts) > 0 {
			items[i].Artifacts = append([]contracts.FootprintArtifact(nil), e.Artifacts...)
		}
	})
	if failed > 0 {
		res.notes = append(res.notes, fmt.Sprintf("couldn't measure %s", plural(failed, "folder")))
	}
}

// judge runs the ladder for every item: structural facts from the
// outside graph, content rungs from cache or git, then contained from the
// graph's reachability.
func (s *scanner) judge(ctx context.Context, repo string, c central, landed map[string]bool, shallow bool, items []contracts.FootprintItem) error {
	tips := make([]string, 0, len(items))
	seen := map[string]bool{}
	for _, it := range items {
		if !seen[it.Tip] {
			seen[it.Tip] = true
			tips = append(tips, it.Tip)
		}
	}
	g, err := s.buildOutsideGraph(ctx, repo, c.Tip, tips)
	if err != nil {
		return err
	}
	facts := make([]branchFacts, len(items))
	for i := range items {
		facts[i] = g.facts(items[i].Tip)
	}
	tree := s.lazyTree(ctx, repo, c.Tip)
	cvs := make([]contentVerdict, len(items))
	forEach(len(items), gitWorkers, func(i int) {
		need := !facts[i].InCentral && !landed[items[i].Tip]
		if need && shallow {
			cvs[i] = shallowVerdict()
			return
		}
		cvs[i] = s.contentRungs(ctx, repo, c, tree, items[i].Branch, items[i].Tip, facts[i], need)
	})
	s.pruneVerdicts(repo, c.Tip, items)
	pending := make([]bool, len(items))
	for i := range items {
		items[i].Verdict, pending[i] = ladder(c, landed, verdictInput{Branch: items[i].Branch, Tip: items[i].Tip, Facts: facts[i], CV: cvs[i]})
	}
	for i := range items {
		if pending[i] {
			finishVerdict(&items[i].Verdict, cvs[i], bestContainer(items, facts, c.Local, i))
		}
	}
	return nil
}

// bestContainer picks the branch that keeps item i's tip: another local
// branch (not central's counterpart) whose history contains it. A branch
// at the very same tip only counts when it ranks better, so two branches
// on one commit never keep each other. Preference: checked out in the main
// folder, then a chosen name (not worktree-agent*/backup*), then fewest
// commits outside central, then name.
func bestContainer(items []contracts.FootprintItem, facts []branchFacts, local string, i int) string {
	self := facts[i].Index
	if self < 0 {
		return ""
	}
	type rank struct {
		notMain, noisy, ahead int
		name                  string
	}
	rankOf := func(j int) rank {
		r := rank{notMain: 1, ahead: facts[j].Ahead, name: items[j].Branch}
		if f := items[j].Folder; f != nil && f.Primary {
			r.notMain = 0
		}
		if noisyBranch(items[j].Branch) {
			r.noisy = 1
		}
		return r
	}
	less := func(a, b rank) bool {
		if a.notMain != b.notMain {
			return a.notMain < b.notMain
		}
		if a.noisy != b.noisy {
			return a.noisy < b.noisy
		}
		if a.ahead != b.ahead {
			return a.ahead < b.ahead
		}
		return a.name < b.name
	}
	selfRank := rankOf(i)
	best, bestRank := -1, rank{}
	for j := range items {
		if j == i || items[j].Branch == local || facts[j].InCentral || !facts[j].Reach.has(self) {
			continue
		}
		r := rankOf(j)
		if items[j].Tip == items[i].Tip && !less(r, selfRank) {
			continue
		}
		if best < 0 || less(r, bestRank) {
			best, bestRank = j, r
		}
	}
	if best < 0 {
		return ""
	}
	return items[best].Branch
}

// history asks History for every item's place in the family tree, falling
// back to "forked from central at its tip" (with one note) when it can't.
func (s *scanner) history(ctx context.Context, repo string, c central, items []contracts.FootprintItem, res *repoResult) contracts.FootprintRepoHistory {
	inFolder := map[string]bool{}
	refs := make([]BranchRef, 0, len(items))
	for _, it := range items {
		if it.Branch == c.Local {
			continue
		}
		inFolder[it.Branch] = it.Folder != nil && !it.Folder.Missing
		refs = append(refs, BranchRef{Name: it.Branch, Tip: it.Tip, CheckedOut: inFolder[it.Branch]})
	}
	hist, rh, err := History(ctx, repo, c.Ref, refs)
	noted := false
	note := func(why string) {
		if !noted {
			noted = true
			res.notes = append(res.notes, fmt.Sprintf("%s: history %s", filepath.Base(repo), why))
		}
	}
	if err != nil {
		note("unavailable: " + err.Error())
		hist = nil
		rh = contracts.FootprintRepoHistory{}
	}
	for i := range items {
		h, ok := hist[items[i].Branch]
		if !ok {
			if err == nil && items[i].Branch != c.Local {
				note("incomplete")
			}
			h = contracts.FootprintHistory{Host: contracts.HostCentral, ForkAt: items[i].TipAt}
		}
		items[i].History = h
	}
	if rh.MainStart.IsZero() {
		rh.MainStart = s.rootTime(ctx, repo, c.Tip)
	}
	return rh
}
