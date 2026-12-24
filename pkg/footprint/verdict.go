package footprint

import (
	"context"
	"fmt"
	"math/bits"
	"strconv"
	"strings"
	"sync"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// maxAhead caps Verdict.Ahead (contract).
const maxAhead = 10000

// maxConflicts caps Verdict.Conflicts (contract).
const maxConflicts = 20

// The verdict ladder (docs/FOOTPRINT-DESIGN.md, Vocabulary) runs in two
// halves. The cheap, structural facts — is the tip in central, does it share
// history with central, how many commits ahead, which other branches contain
// it — come from one rev-list of every branch tip minus central (the
// "outside graph"), so they cost one git call per repo per scan no matter how
// many branches there are. The expensive content rungs (patch_id:
// git cherry; merge_tree: git merge-tree) depend only on the branch tip and
// central's tip, so they're cached by those and a rescan with nothing new
// runs neither.

// verdictKey is what a branch's content rungs depend on.
type verdictKey struct {
	Repo, Branch, Tip, Central string
}

// contentVerdict is the cached content rungs. Values are replaced, never
// mutated, so concurrent scans can share them.
type contentVerdict struct {
	PatchDone  bool
	Patch      contracts.FootprintCheck
	MergeDone  bool
	Merge      contracts.FootprintCheck
	SquashDone bool
	Squash     contracts.FootprintCheck
	Shallow    bool // content rungs skipped: the repo is a shallow clone
	Conflicted bool
	Conflicts  []string // up to maxConflicts
}

// commitSet is a set of outside-graph commit indices (the scan's own; the
// history walk has its int32-indexed bitset).
type commitSet []uint64

func newCommitSet(n int) commitSet { return make(commitSet, (n+63)/64) }
func (b commitSet) set(i int)      { b[i/64] |= 1 << (uint(i) % 64) }
func (b commitSet) has(i int) bool { return b[i/64]&(1<<(uint(i)%64)) != 0 }
func (b commitSet) count() (n int) {
	for _, w := range b {
		n += bits.OnesCount64(w)
	}
	return n
}

// outsideGraph is every commit reachable from some branch tip but not from
// central, with parent links restricted to the graph.
type outsideGraph struct {
	idx      map[string]int
	parents  [][]int32
	boundary []bool   // has a parent in central
	rawFirst []string // first parent SHA ("" for a root commit)
}

// buildOutsideGraph runs `rev-list --parents <tips> ^<central>`.
func (s *scanner) buildOutsideGraph(ctx context.Context, repo, centralTip string, tips []string) (*outsideGraph, error) {
	g := &outsideGraph{idx: map[string]int{}}
	if len(tips) == 0 {
		return g, nil
	}
	args := append([]string{"rev-list", "--parents"}, tips...)
	args = append(args, "^"+centralTip, "--")
	out, err := s.git(ctx, repo, args...)
	if err != nil {
		return nil, err
	}
	ls := lines(out)
	raw := make([][]string, len(ls))
	for i, l := range ls {
		f := strings.Fields(l)
		g.idx[f[0]] = i
		raw[i] = f[1:]
	}
	g.parents = make([][]int32, len(ls))
	g.boundary = make([]bool, len(ls))
	g.rawFirst = make([]string, len(ls))
	for i, ps := range raw {
		if len(ps) > 0 {
			g.rawFirst[i] = ps[0]
		}
		for _, p := range ps {
			if j, ok := g.idx[p]; ok {
				g.parents[i] = append(g.parents[i], int32(j))
			} else {
				g.boundary[i] = true
			}
		}
	}
	return g, nil
}

// branchFacts are a tip's structural facts from the outside graph.
type branchFacts struct {
	InCentral bool
	Related   bool // shares history with central
	Ahead     int
	Index     int       // in the outside graph; -1 when InCentral
	Parent    string    // tip's first parent ("" for a root commit)
	Reach     commitSet // outside commits reachable from the tip
}

// facts walks the graph from tip.
func (g *outsideGraph) facts(tip string) branchFacts {
	i, ok := g.idx[tip]
	if !ok {
		return branchFacts{InCentral: true, Related: true, Index: -1}
	}
	f := branchFacts{Index: i, Parent: g.rawFirst[i], Reach: newCommitSet(len(g.parents))}
	stack := []int32{int32(i)}
	f.Reach.set(i)
	for len(stack) > 0 {
		c := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if g.boundary[c] {
			f.Related = true
		}
		for _, p := range g.parents[c] {
			if !f.Reach.has(int(p)) {
				f.Reach.set(int(p))
				stack = append(stack, p)
			}
		}
	}
	f.Ahead = min(f.Reach.count(), maxAhead)
	return f
}

// contentRungs returns the patch_id and merge_tree rungs for one branch,
// from cache or by running git. needPatch is false when an earlier rung
// already passed (then nothing runs).
func (s *scanner) contentRungs(ctx context.Context, repo string, c central, centralTree func() string, branch, tip string, f branchFacts, need bool) contentVerdict {
	if !need {
		return contentVerdict{}
	}
	key := verdictKey{Repo: repo, Branch: branch, Tip: tip, Central: c.Tip}
	s.mu.Lock()
	cv := s.verdicts[key]
	s.mu.Unlock()
	changed := false
	if !cv.PatchDone {
		cv.Patch, cv.PatchDone = s.patchRung(ctx, repo, c, tip, f)
		changed = changed || cv.PatchDone
	}
	if cv.Patch.Status != contracts.CheckPass && !cv.SquashDone {
		cv.Squash, cv.SquashDone = s.squashRung(ctx, repo, c, tip, f)
		changed = changed || cv.SquashDone
	}
	if cv.Patch.Status != contracts.CheckPass && cv.Squash.Status != contracts.CheckPass && !cv.MergeDone {
		var conflicts []string
		cv.Merge, cv.Conflicted, conflicts, cv.MergeDone = s.mergeRung(ctx, repo, c, centralTree, tip, f)
		cv.Conflicts = conflicts
		changed = changed || cv.MergeDone
	}
	if changed {
		s.mu.Lock()
		s.verdicts[key] = cv
		s.mu.Unlock()
	}
	return cv
}

// shallowVerdict is the content rungs of a shallow clone: none can be
// trusted, so none runs.
func shallowVerdict() contentVerdict {
	na := func(id string) contracts.FootprintCheck {
		return contracts.FootprintCheck{ID: id, Status: contracts.CheckNA, Detail: "shallow clone"}
	}
	return contentVerdict{
		Shallow: true,
		Patch:   na(contracts.CheckPatchID), Squash: na(contracts.CheckSquash), Merge: na(contracts.CheckMergeTree),
	}
}

// pruneVerdicts drops repo's cached verdicts that no current branch tip
// (against the current central tip) can use, so a long-running Router's
// cache tracks the live branches instead of every tip it ever saw.
func (s *scanner) pruneVerdicts(repo, centralTip string, items []contracts.FootprintItem) {
	live := make(map[verdictKey]bool, len(items))
	for _, it := range items {
		live[verdictKey{Repo: repo, Branch: it.Branch, Tip: it.Tip, Central: centralTip}] = true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for k := range s.verdicts {
		if k.Repo == repo && !live[k] {
			delete(s.verdicts, k)
		}
	}
}

// patchRung: every commit not in central has a patch-id match in central.
// Only meaningful with shared history. done is false on a git failure, so
// it's retried next scan.
func (s *scanner) patchRung(ctx context.Context, repo string, c central, tip string, f branchFacts) (contracts.FootprintCheck, bool) {
	ck := contracts.FootprintCheck{ID: contracts.CheckPatchID}
	if !f.Related {
		ck.Status, ck.Detail = contracts.CheckNA, "no shared history with "+c.Ref
		return ck, true
	}
	out, err := s.git(ctx, repo, "cherry", c.Tip, tip)
	if err != nil {
		ck.Status, ck.Detail = contracts.CheckNA, "git cherry failed"
		return ck, false
	}
	plus, minus := 0, 0
	for _, l := range lines(out) {
		switch l[0] {
		case '+':
			plus++
		case '-':
			minus++
		}
	}
	switch {
	case plus == 0 && minus > 0:
		ck.Status, ck.Detail = contracts.CheckPass, fmt.Sprintf("all %s have a match in %s", plural(minus, "commit"), c.Ref)
	case plus == 0:
		ck.Status, ck.Detail = contracts.CheckFail, "no commits to compare"
	default:
		ck.Status, ck.Detail = contracts.CheckFail, fmt.Sprintf("%d of %s have no match in %s", plus, plural(plus+minus, "commit"), c.Ref)
	}
	return ck, true
}

// Squash rung bounds: central commits compared per branch (newest first),
// and the patch-id cache size.
const (
	maxSquashCandidates = 5000
	patchIDCap          = 200000
)

// stableGit pins every diff-shaping setting a user's git config could
// change, so the branch diff and central's per-commit diffs are comparable.
var stableGit = []string{
	"-c", "diff.noprefix=false", "-c", "diff.mnemonicPrefix=false", "-c", "core.quotePath=true",
	"-c", "diff.renames=false", "-c", "diff.context=3", "-c", "diff.interHunkContext=0",
}

// squashRung: the patch-id of the whole branch diff (merge base to tip)
// equals the patch-id of one single commit on central since the merge base,
// i.e. the branch was squash-merged. done is false on a git failure.
func (s *scanner) squashRung(ctx context.Context, repo string, c central, tip string, f branchFacts) (contracts.FootprintCheck, bool) {
	ck := contracts.FootprintCheck{ID: contracts.CheckSquash}
	na := func(why string, done bool) (contracts.FootprintCheck, bool) {
		ck.Status, ck.Detail = contracts.CheckNA, why
		return ck, done
	}
	if !f.Related {
		return na("no shared history with "+c.Ref, true)
	}
	base, err := s.git(ctx, repo, "merge-base", c.Tip, tip)
	if err != nil || base == "" {
		return na("no merge base with "+c.Ref, exitCode(err) == 1)
	}
	diff, err := s.git(ctx, repo, append(append([]string{}, stableGit...), "diff", "--binary", "--no-ext-diff", "--no-textconv", "--no-color", base, tip)...)
	if err != nil {
		return na("git diff failed", false)
	}
	want, err := s.patchIDOf(ctx, repo, diff)
	if err != nil {
		return na("git patch-id failed", false)
	}
	if want == "" {
		ck.Status, ck.Detail = contracts.CheckFail, "branch changes nothing since its merge base"
		return ck, true
	}
	out, err := s.git(ctx, repo, "rev-list", "--no-merges", "-n", strconv.Itoa(maxSquashCandidates+1), base+".."+c.Tip)
	if err != nil {
		return na("git rev-list failed", false)
	}
	cands := lines(out)
	truncated := len(cands) > maxSquashCandidates
	if truncated {
		cands = cands[:maxSquashCandidates]
	}
	ids, err := s.centralPatchIDs(ctx, repo, cands)
	if err != nil {
		return na("git patch-id failed", false)
	}
	for _, sha := range cands {
		if ids[sha] == want {
			ck.Status, ck.Detail = contracts.CheckPass, "one commit in "+c.Ref+" ("+sha[:min(8, len(sha))]+") has the whole branch's patch"
			return ck, true
		}
	}
	ck.Status = contracts.CheckFail
	ck.Detail = "no single commit in " + c.Ref + " matches the whole branch"
	if truncated {
		ck.Detail += fmt.Sprintf(" (looked at the newest %d)", maxSquashCandidates)
	}
	return ck, true
}

// patchIDOf is `git patch-id --stable` of one patch text; "" when it has no
// patch.
func (s *scanner) patchIDOf(ctx context.Context, repo, patch string) (string, error) {
	if strings.TrimSpace(patch) == "" {
		return "", nil
	}
	out, err := s.gitIn(ctx, repo, strings.NewReader(patch+"\n"), "patch-id", "--stable")
	if err != nil {
		return "", err
	}
	if f := strings.Fields(out); len(f) > 0 {
		return f[0], nil
	}
	return "", nil
}

// centralPatchIDs returns the patch-id of each commit (cache, then one
// diff-tree | patch-id pipeline for the misses). A commit with no patch maps
// to "".
func (s *scanner) centralPatchIDs(ctx context.Context, repo string, shas []string) (map[string]string, error) {
	res := make(map[string]string, len(shas))
	var miss []string
	s.mu.Lock()
	for _, sha := range shas {
		if id, ok := s.patchIDs[sha]; ok {
			res[sha] = id
		} else {
			miss = append(miss, sha)
		}
	}
	s.mu.Unlock()
	if len(miss) == 0 {
		return res, nil
	}
	patches, err := s.gitIn(ctx, repo, strings.NewReader(strings.Join(miss, "\n")+"\n"), append(append([]string{}, stableGit...), "diff-tree", "-p", "-r", "--binary", "--no-ext-diff", "--no-textconv", "--no-color", "--stdin")...)
	if err != nil {
		return nil, err
	}
	out, err := s.gitIn(ctx, repo, strings.NewReader(patches+"\n"), "patch-id", "--stable")
	if err != nil {
		return nil, err
	}
	got := map[string]string{}
	for _, l := range lines(out) {
		if f := strings.Fields(l); len(f) == 2 {
			got[f[1]] = f[0]
		}
	}
	s.mu.Lock()
	if len(s.patchIDs)+len(miss) > patchIDCap {
		s.patchIDs = map[string]string{}
	}
	for _, sha := range miss {
		s.patchIDs[sha] = got[sha]
		res[sha] = got[sha]
	}
	s.mu.Unlock()
	return res, nil
}

// mergeRung: merging the branch into central adds nothing. With no shared
// history (central was rewritten) only the tip commit's own change is
// merged (--merge-base=<tip>~1); a root tip merges as unrelated histories.
func (s *scanner) mergeRung(ctx context.Context, repo string, c central, centralTree func() string, tip string, f branchFacts) (ck contracts.FootprintCheck, conflicted bool, conflicts []string, done bool) {
	ck.ID = contracts.CheckMergeTree
	args := []string{"merge-tree", "--write-tree", "--name-only", "--no-messages"}
	what := "merging"
	if !f.Related {
		what = "its last commit"
		if f.Parent != "" {
			args = append(args, "--merge-base="+f.Parent)
		} else {
			args = append(args, "--allow-unrelated-histories")
		}
	}
	args = append(args, c.Tip, tip)
	out, err := s.git(ctx, repo, args...)
	switch code := exitCode(err); {
	case err == nil:
		ls := lines(out)
		ct := centralTree()
		if len(ls) == 0 || ct == "" {
			ck.Status, ck.Detail = contracts.CheckNA, "couldn't read the merge result"
			return ck, false, nil, false
		}
		if ls[0] == ct {
			ck.Status, ck.Detail = contracts.CheckPass, what+" adds nothing to "+c.Ref
		} else {
			ck.Status, ck.Detail = contracts.CheckFail, what+" would change "+c.Ref
		}
		return ck, false, nil, true
	case code == 1:
		seen := map[string]bool{}
		var paths []string
		for _, p := range lines(out)[1:] {
			if !seen[p] {
				seen[p] = true
				paths = append(paths, p)
			}
		}
		ck.Status, ck.Detail = contracts.CheckFail, "conflicts in "+plural(len(paths), "file")
		if len(paths) > maxConflicts {
			paths = paths[:maxConflicts]
		}
		return ck, true, paths, true
	case code == 129:
		ck.Status, ck.Detail = contracts.CheckNA, "needs git 2.38+"
		return ck, false, nil, true
	default:
		ck.Status, ck.Detail = contracts.CheckNA, "git merge-tree failed"
		return ck, false, nil, false
	}
}

// lazyTree returns a func that reads central's tree once, on first use, so
// a fully cached rescan never asks.
func (s *scanner) lazyTree(ctx context.Context, repo, tip string) func() string {
	var once sync.Once
	var tree string
	return func() string {
		once.Do(func() {
			tree, _ = s.git(ctx, repo, "rev-parse", tip+"^{tree}")
		})
		return tree
	}
}

// verdictInput is one item's inputs to the ladder.
type verdictInput struct {
	Branch string
	Tip    string
	Facts  branchFacts
	CV     contentVerdict
}

// ladder assembles every rung but contained, which needs the other
// branches. pending is true when no rung passed (contained decides).
func ladder(c central, landed map[string]bool, in verdictInput) (v contracts.FootprintVerdict, pending bool) {
	v.Ahead = in.Facts.Ahead
	checks := make([]contracts.FootprintCheck, 0, len(contracts.FootprintChecks))
	passed := false
	notRun := func(id string) contracts.FootprintCheck {
		return contracts.FootprintCheck{ID: id, Status: contracts.CheckNA, Detail: "not needed"}
	}

	anc := contracts.FootprintCheck{ID: contracts.CheckAncestor}
	switch {
	case in.Facts.InCentral:
		anc.Status, anc.Detail = contracts.CheckPass, "in "+c.Ref
		passed, v.Kind = true, contracts.VerdictInMain
	case in.Facts.Related:
		anc.Status, anc.Detail = contracts.CheckFail, plural(in.Facts.Ahead, "commit")+" not in "+c.Ref
	default:
		anc.Status, anc.Detail = contracts.CheckFail, "no shared history: "+c.Ref+" was rewritten"
	}
	checks = append(checks, anc)

	lc := contracts.FootprintCheck{ID: contracts.CheckLanded}
	switch {
	case landed == nil:
		lc.Status, lc.Detail = contracts.CheckNA, "unavailable"
	case passed:
		lc = notRun(contracts.CheckLanded)
	case landed[in.Tip]:
		lc.Status, lc.Detail = contracts.CheckPass, "landed by mads"
		passed, v.Kind = true, contracts.VerdictInMain
	default:
		lc.Status, lc.Detail = contracts.CheckFail, "no Land recorded"
	}
	checks = append(checks, lc)

	for _, rung := range []struct {
		id string
		ck contracts.FootprintCheck
	}{
		{contracts.CheckPatchID, in.CV.Patch},
		{contracts.CheckSquash, in.CV.Squash},
		{contracts.CheckMergeTree, in.CV.Merge},
	} {
		switch {
		case passed:
			checks = append(checks, notRun(rung.id))
		case rung.ck.Status == "":
			checks = append(checks, contracts.FootprintCheck{ID: rung.id, Status: contracts.CheckNA, Detail: "not run"})
		default:
			checks = append(checks, rung.ck)
			if rung.ck.Status == contracts.CheckPass {
				passed, v.Kind = true, contracts.VerdictEquivalent
			}
		}
	}

	if passed {
		checks = append(checks, notRun(contracts.CheckContained))
	} else {
		checks = append(checks, contracts.FootprintCheck{ID: contracts.CheckContained, Status: contracts.CheckFail, Detail: "not in another branch"})
	}
	v.Checks = checks
	return v, !passed
}

// finishVerdict sets kind for a ladder whose first five rungs all failed:
// unknown for a shallow clone, else kept when a container was found, else
// diverged on conflicts, else not_in_main.
func finishVerdict(v *contracts.FootprintVerdict, cv contentVerdict, keptBy string) {
	last := &v.Checks[len(v.Checks)-1]
	switch {
	case cv.Shallow:
		last.Status, last.Detail = contracts.CheckNA, "shallow clone"
		v.Kind = contracts.VerdictUnknown
	case keptBy != "":
		last.Status, last.Detail = contracts.CheckPass, "kept by "+keptBy
		v.Kind, v.KeptBy = contracts.VerdictKept, keptBy
	case cv.Conflicted:
		v.Kind, v.Conflicts = contracts.VerdictDiverged, cv.Conflicts
	default:
		v.Kind = contracts.VerdictNotInMain
	}
}

// noisyBranch is a name nobody chose (harness agent branches, backups): a
// worse keeper than a named branch.
func noisyBranch(name string) bool {
	base := name[strings.LastIndex(name, "/")+1:]
	for _, p := range []string{"worktree-agent", "backup"} {
		if strings.HasPrefix(name, p) || strings.HasPrefix(base, p) {
			return true
		}
	}
	return false
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
