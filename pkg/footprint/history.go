package footprint

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// historyParallel bounds concurrent git calls History makes for the
// questions the subgraph can't answer alone (fork points inside central).
const historyParallel = 8

// BranchRef is one local branch as the history computation needs it.
type BranchRef struct {
	Name string
	Tip  string // full SHA
	// CheckedOut is true when the branch is checked out in any folder of
	// the repo (main or linked) — a preference signal for host choice.
	CheckedOut bool
}

// History places every branch in its repo's family tree
// (docs/FOOTPRINT-DESIGN.md, "History (ancestry) algorithm"). central is
// the ref verdicts compare against (e.g. "origin/main"); branches excludes
// the central's local counterpart. The returned map is keyed by branch name
// and has an entry for every input branch.
//
// It walks the repo once (every tip, minus central, with the boundary) and
// answers containment, sharing and most merge bases in Go; git is asked
// only where the answer lies inside central: where a branch left it, and
// where a branch already in central rejoined it.
func History(ctx context.Context, repo, central string, branches []BranchRef) (map[string]contracts.FootprintHistory, contracts.FootprintRepoHistory, error) {
	out := make(map[string]contracts.FootprintHistory, len(branches))
	var rh contracts.FootprintRepoHistory
	centralSHA, err := resolveCommit(ctx, repo, central)
	if err != nil {
		return out, rh, err
	}
	h := &historyRun{ctx: ctx, repo: repo, centralSHA: centralSHA, times: map[string]int64{}}
	if rh.MainStart, err = h.rootTime(centralSHA); err != nil {
		return out, rh, err
	}
	if len(branches) == 0 {
		return out, rh, nil
	}
	if err := h.load(branches); err != nil {
		return out, rh, err
	}
	h.placeCanon()
	if err := h.findRewrite(&rh); err != nil {
		return out, rh, err
	}
	h.placeHosts()
	h.breakCycles()
	h.hangRewrite()
	if err := h.placeForks(); err != nil {
		return out, rh, err
	}
	if err := h.resolveTimes(); err != nil {
		return out, rh, err
	}
	for _, b := range h.br {
		out[b.ref.Name] = h.result(b)
	}
	return out, rh, ctx.Err()
}

// hostNone marks a branch with no branch host (central, or the old trunk).
const hostNone = -1

// historyBranch is one input branch while History works on it.
type historyBranch struct {
	ref  BranchRef
	node int32    // subgraph index of the tip; -1 when the tip is in central
	r    reachSet // what the tip reaches (zero when node < 0)
	n    int      // commits not in central
	// canon is the index of the branch that stands for this tip.
	canon int
	host  int // branch index, or hostNone
	// contained is set when host contains the tip (else they share).
	contained bool
	unrelated bool // no merge base with central
	family    bool // unrelated, and in the old trunk's family
	rewrite   bool // hangs off the old trunk (HostBeforeRewrite)

	forkSHA     string
	forkUnix    int64 // used when forkSHA is ""
	rejoinSHA   string
	fastForward bool
}

// historyRun is one History call's working state.
type historyRun struct {
	ctx        context.Context
	repo       string
	centralSHA string
	g          *subgraph
	br         []*historyBranch
	// times are committer times of commits outside the subgraph.
	times map[string]int64
	// trunk is the old trunk's tip (-1 without a rewrite); notShared is
	// what sharing doesn't count: central's boundary and the old trunk,
	// which every pre-rewrite branch shares.
	trunk     int32
	notShared bitset
}

// resolveCommit resolves rev to a full commit SHA.
func resolveCommit(ctx context.Context, repo, rev string) (string, error) {
	if rev == "" {
		return "", errors.New("footprint: empty revision")
	}
	sha, err := git(ctx, repo, "rev-parse", "--verify", "--quiet", "--end-of-options", rev+"^{commit}")
	if err != nil {
		return "", fmt.Errorf("footprint: resolve %q: %w", rev, err)
	}
	return sha, nil
}

// rootTime is the committer time of the oldest root commit reachable from
// sha.
func (h *historyRun) rootTime(sha string) (time.Time, error) {
	o, err := git(h.ctx, h.repo, "log", "--max-parents=0", "--format=%ct", "--end-of-options", sha)
	if err != nil {
		return time.Time{}, err
	}
	var best int64
	found := false
	for _, l := range lines(o) {
		t, err := strconv.ParseInt(strings.TrimSpace(l), 10, 64)
		if err == nil && (!found || t < best) {
			best, found = t, true
		}
	}
	if !found {
		return time.Time{}, nil
	}
	return time.Unix(best, 0).UTC(), nil
}

// load resolves tips, walks the subgraph and computes each tip's reach.
func (h *historyRun) load(branches []BranchRef) error {
	seen := map[string]bool{}
	var tips []string
	for _, ref := range branches {
		if ref.Tip == "" {
			if sha, err := resolveCommit(h.ctx, h.repo, "refs/heads/"+ref.Name); err == nil {
				ref.Tip = sha
			}
		}
		h.br = append(h.br, &historyBranch{ref: ref, node: -1, host: hostNone})
		if ref.Tip != "" && !seen[ref.Tip] {
			seen[ref.Tip] = true
			tips = append(tips, ref.Tip)
		}
	}
	g, err := loadSubgraph(h.ctx, h.repo, h.centralSHA, tips)
	if err != nil {
		return err
	}
	h.g = g
	for _, b := range h.br {
		if b.node = g.node(b.ref.Tip); b.node >= 0 {
			b.r = g.reach(b.node)
			b.n = g.commits(b.r)
		}
	}
	return h.ctx.Err()
}

// auxName reports a name that is a poor representative: a harness
// subagent's worktree branch or a backup.
func auxName(name string) bool {
	return strings.HasPrefix(name, "worktree-agent") || strings.HasPrefix(name, "backup")
}

// placeCanon picks the branch that stands for each tip.
func (h *historyRun) placeCanon() {
	byTip := map[string]int{}
	for i, b := range h.br {
		b.canon = i
		if b.ref.Tip == "" {
			continue
		}
		j, ok := byTip[b.ref.Tip]
		if !ok || canonBetter(b, h.br[j]) {
			byTip[b.ref.Tip] = i
		}
	}
	for _, b := range h.br {
		if b.ref.Tip != "" {
			b.canon = byTip[b.ref.Tip]
		}
	}
}

// placeHosts picks every canonical branch's host, before cycles are
// broken.
func (h *historyRun) placeHosts() {
	// contains[o] counts branches at other tips inside o.
	contains := make([]int, len(h.br))
	for oi, o := range h.br {
		if o.node < 0 {
			continue
		}
		for _, x := range h.br {
			if x.node >= 0 && x.ref.Tip != o.ref.Tip && o.r.bits.has(x.node) {
				contains[oi]++
			}
		}
	}
	for bi, b := range h.br {
		if b.canon != bi || b.node < 0 {
			continue
		}
		best := hostNone
		for oi, o := range h.br {
			if o.canon != oi || o.node < 0 || o.ref.Tip == b.ref.Tip || !o.r.bits.has(b.node) {
				continue
			}
			if best == hostNone || containerBetter(o, contains[oi], h.br[best], contains[best]) {
				best = oi
			}
		}
		if best != hostNone {
			b.host, b.contained = best, true
			continue
		}
		// Not contained: the branch sharing the most non-central history,
		// leaving out branches that hang off this one (their tip is inside
		// it) — they share with it, not it with them.
		bestShared := 0
		for oi, o := range h.br {
			if o.canon != oi || o.node < 0 || o.ref.Tip == b.ref.Tip || b.r.bits.has(o.node) {
				continue
			}
			s := b.r.bits.countAndAndNot(o.r.bits, h.notShared)
			if s == 0 {
				continue
			}
			if s > bestShared || (s == bestShared && containerBetter(o, contains[oi], h.br[best], contains[best])) {
				best, bestShared = oi, s
			}
		}
		b.host = best
	}
}

// canonBetter: checked out, then not auxiliary, then the shorter name,
// then the name.
func canonBetter(a, b *historyBranch) bool {
	if a.ref.CheckedOut != b.ref.CheckedOut {
		return a.ref.CheckedOut
	}
	if auxName(a.ref.Name) != auxName(b.ref.Name) {
		return !auxName(a.ref.Name)
	}
	if len(a.ref.Name) != len(b.ref.Name) {
		return len(a.ref.Name) < len(b.ref.Name)
	}
	return a.ref.Name < b.ref.Name
}

// containerBetter: checked out, then not auxiliary, then contains more
// branches, then fewer commits, then the name.
func containerBetter(a *historyBranch, ac int, b *historyBranch, bc int) bool {
	if a.ref.CheckedOut != b.ref.CheckedOut {
		return a.ref.CheckedOut
	}
	if auxName(a.ref.Name) != auxName(b.ref.Name) {
		return !auxName(a.ref.Name)
	}
	if ac != bc {
		return ac > bc
	}
	if a.n != b.n {
		return a.n < b.n
	}
	return a.ref.Name < b.ref.Name
}

// trunkBetter picks which member of a host cycle becomes the root (moves
// to central): checked out, then not auxiliary, then fewer commits (the
// base of a stack is the smaller one), then the name.
func trunkBetter(a, b *historyBranch) bool {
	if a.ref.CheckedOut != b.ref.CheckedOut {
		return a.ref.CheckedOut
	}
	if auxName(a.ref.Name) != auxName(b.ref.Name) {
		return !auxName(a.ref.Name)
	}
	if a.n != b.n {
		return a.n < b.n
	}
	return a.ref.Name < b.ref.Name
}

// breakCycles makes the host relation a forest. Containment never cycles
// (it is strict ancestry), but sharing is symmetric, so two branches off a
// common base can name each other; the cycle's trunkBetter member becomes
// a root.
func (h *historyRun) breakCycles() {
	const (
		unseen = iota
		onPath
		done
	)
	state := make([]int, len(h.br))
	for start := range h.br {
		var path []int
		i := start
		for i != hostNone && state[i] == unseen {
			state[i] = onPath
			path = append(path, i)
			i = h.br[i].host
		}
		if i != hostNone && state[i] == onPath {
			// path[k:] from the first occurrence of i is the cycle.
			k := 0
			for path[k] != i {
				k++
			}
			root := path[k]
			for _, j := range path[k+1:] {
				if trunkBetter(h.br[j], h.br[root]) {
					root = j
				}
			}
			h.br[root].host, h.br[root].contained = hostNone, false
		}
		for _, j := range path {
			state[j] = done
		}
	}
}

// findRewrite finds branches with no merge base with central and the old
// trunk they share: the newest commit common to all of them. Sharing that
// trunk is like sharing central, so it doesn't make one branch another's
// host.
func (h *historyRun) findRewrite(rh *contracts.FootprintRepoHistory) error {
	h.trunk, h.notShared = -1, h.g.boundary
	var unrel []int
	var check []int // truncated walk: ask git
	for i, b := range h.br {
		if b.canon != i || b.node < 0 {
			continue
		}
		if h.g.truncated {
			check = append(check, i)
		} else if len(h.g.boundaries(b.r)) == 0 {
			unrel = append(unrel, i)
		}
	}
	if len(check) > 0 {
		none := make([]bool, len(check))
		jobs := make([]func(context.Context) error, len(check))
		for k, i := range check {
			jobs[k] = func(ctx context.Context) error {
				mb, err := mergeBaseGit(ctx, h.repo, h.br[i].ref.Tip, h.centralSHA)
				none[k] = mb == ""
				return err
			}
		}
		if err := runParallel(h.ctx, jobs); err != nil {
			return err
		}
		for k, i := range check {
			if none[k] {
				unrel = append(unrel, i)
			}
		}
	}
	if len(unrel) == 0 {
		return nil
	}
	for _, i := range unrel {
		h.br[i].unrelated = true
	}
	// Families: unrelated branches sharing any commit. The largest one (by
	// branch count, same tips included) is "main before the rewrite".
	parent := make(map[int]int, len(unrel))
	find := func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	for _, i := range unrel {
		parent[i] = i
	}
	for a := 0; a < len(unrel); a++ {
		for b := a + 1; b < len(unrel); b++ {
			ia, ib := unrel[a], unrel[b]
			if find(ia) != find(ib) && h.br[ia].r.bits.countAndAndNot(h.br[ib].r.bits, h.g.boundary) > 0 {
				parent[find(ia)] = find(ib)
			}
		}
	}
	weight := map[int]int{}
	for _, b := range h.br {
		if b.node >= 0 && h.br[b.canon].unrelated {
			weight[find(b.canon)]++
		}
	}
	family := -1
	for _, i := range unrel {
		r := find(i)
		if family < 0 || weight[r] > weight[family] || (weight[r] == weight[family] && h.br[r].ref.Name < h.br[family].ref.Name) {
			family = r
		}
	}
	var common bitset
	for _, i := range unrel {
		if find(i) != family {
			continue
		}
		if common == nil {
			common = h.br[i].r.bits.and(h.br[i].r.bits)
		} else {
			common = common.and(h.br[i].r.bits)
		}
	}
	for _, i := range unrel {
		h.br[i].family = find(i) == family
	}
	trunk := h.g.newestMaximal(common)
	if trunk < 0 {
		return nil
	}
	h.trunk = trunk
	h.notShared = h.g.boundary.or(h.g.reach(trunk).bits)
	start, ok := h.g.oldestRoot(h.g.reach(trunk))
	if ok {
		rh.BeforeRewrite = &contracts.FootprintSpan{Start: time.Unix(start, 0).UTC()}
	} else {
		st, err := h.rootTime(h.g.sha[trunk])
		if err != nil {
			return err
		}
		rh.BeforeRewrite = &contracts.FootprintSpan{Start: st}
	}
	rh.BeforeRewrite.End = time.Unix(h.g.time[trunk], 0).UTC()
	return nil
}

// hangRewrite places the unrelated branches left without a branch host:
// the old trunk's family hangs off HostBeforeRewrite, forking at the trunk
// tip (common to the whole family, so each root's merge base with it);
// any other unrelated history sits on central from its own root.
func (h *historyRun) hangRewrite() {
	for _, b := range h.br {
		if !b.unrelated || b.host != hostNone {
			continue
		}
		if b.family && h.trunk >= 0 {
			b.rewrite, b.forkSHA = true, h.g.sha[h.trunk]
		} else if t, ok := h.g.oldestRoot(b.r); ok {
			b.forkUnix = t
		}
	}
}

// placeForks sets every branch's fork, rejoin and fast-forward, asking git
// (in parallel) only about commits inside central.
func (h *historyRun) placeForks() error {
	var jobs []func(context.Context) error
	for i, b := range h.br {
		switch {
		case b.ref.Tip == "":
			// Unresolvable tip: left on central with a zero fork.
		case b.canon != i:
			b.forkSHA = b.ref.Tip
		case b.node < 0:
			jobs = append(jobs, func(ctx context.Context) error { return h.rejoinCentral(ctx, b) })
		case b.host != hostNone && b.contained:
			if job := h.rejoinBranch(b); job != nil {
				jobs = append(jobs, job)
			}
		case b.host != hostNone:
			if mb, ok := h.g.mergeBase(b.node, h.br[b.host].node); ok {
				b.forkSHA = h.g.sha[mb]
			} else {
				host := h.br[b.host].ref.Tip
				jobs = append(jobs, func(ctx context.Context) error { return h.forkGit(ctx, b, host) })
			}
		case b.unrelated:
			// Placed by hangRewrite.
		default:
			bnds := h.g.boundaries(b.r)
			if !h.g.truncated && len(bnds) == 1 {
				b.forkSHA = h.g.sha[bnds[0]]
			} else {
				jobs = append(jobs, func(ctx context.Context) error { return h.forkGit(ctx, b, h.centralSHA) })
			}
		}
	}
	return runParallel(h.ctx, jobs)
}

// forkGit sets b's fork to its merge base with other, via git.
func (h *historyRun) forkGit(ctx context.Context, b *historyBranch, other string) error {
	mb, err := mergeBaseGit(ctx, h.repo, b.ref.Tip, other)
	b.forkSHA = mb
	return err
}

// rejoinBranch places a branch contained in its host: the first commit on
// the host's first-parent line that contains the tip. It returns a git job
// when the fork point lies in central.
func (h *historyRun) rejoinBranch(b *historyBranch) func(context.Context) error {
	g := h.g
	host := h.br[b.host].node
	d := g.descendants(b.node, g.reach(host).bits)
	m := host
	for {
		ps := g.parents[m]
		if len(ps) == 0 {
			break
		}
		if ps[0] == b.node {
			// The tip is on the host's own line.
			b.fastForward, b.forkSHA = true, b.ref.Tip
			return nil
		}
		if ps[0] < 0 || !d.has(ps[0]) {
			break
		}
		m = ps[0]
	}
	if len(g.parents[m]) < 2 {
		b.fastForward, b.forkSHA = true, b.ref.Tip
		return nil
	}
	b.rejoinSHA = g.sha[m]
	if p := g.parents[m][0]; p >= 0 && !g.boundary.has(p) {
		if mb, ok := g.mergeBase(b.node, p); ok {
			b.forkSHA = g.sha[mb]
			return nil
		}
	}
	first := g.psha[m][0]
	return func(ctx context.Context) error { return h.forkGit(ctx, b, first) }
}

// rejoinCentral places a branch whose tip is already in central: the first
// commit on central's first-parent line that contains it.
func (h *historyRun) rejoinCentral(ctx context.Context, b *historyBranch) error {
	b.forkSHA = b.ref.Tip
	if b.ref.Tip == h.centralSHA {
		b.fastForward = true
		return nil
	}
	o, err := git(ctx, h.repo, "rev-list", "--parents", "--ancestry-path", "--first-parent", "--end-of-options", b.ref.Tip+".."+h.centralSHA)
	if err != nil {
		return err
	}
	rows := lines(o)
	if len(rows) == 0 {
		// Not in central after all: a truncated walk marked a cut-off
		// commit as boundary. Place it by its merge base instead.
		return h.forkGit(ctx, b, h.centralSHA)
	}
	f := strings.Fields(rows[len(rows)-1])
	if len(f) < 3 || f[1] == b.ref.Tip {
		// Not a merge, or the tip is the merge's first parent: it sits on
		// central's own line.
		b.fastForward = true
		return nil
	}
	b.rejoinSHA = f[0]
	mb, err := mergeBaseGit(ctx, h.repo, b.ref.Tip, f[1])
	if mb != "" {
		b.forkSHA = mb
	}
	return err
}

// mergeBaseGit is `git merge-base a b`; "" (and no error) when they share
// no history.
func mergeBaseGit(ctx context.Context, repo, a, b string) (string, error) {
	o, err := git(ctx, repo, "merge-base", "--end-of-options", a, b)
	if err != nil {
		if exitCode(err) == 1 {
			return "", nil
		}
		return "", err
	}
	return strings.TrimSpace(o), nil
}

// resolveTimes fetches committer times for fork/rejoin commits outside the
// subgraph in one git call.
func (h *historyRun) resolveTimes() error {
	want := map[string]bool{}
	for _, b := range h.br {
		for _, s := range []string{b.forkSHA, b.rejoinSHA} {
			if _, in := h.g.idx[s]; s != "" && !in {
				want[s] = true
			}
		}
	}
	if len(want) == 0 {
		return nil
	}
	shas := make([]string, 0, len(want))
	for s := range want {
		shas = append(shas, s)
	}
	sort.Strings(shas)
	o, err := git(h.ctx, h.repo, append([]string{"log", "--no-walk=unsorted", "--format=%H %ct", "--end-of-options"}, shas...)...)
	if err != nil {
		return err
	}
	for _, l := range lines(o) {
		f := strings.Fields(l)
		if len(f) != 2 {
			continue
		}
		if t, err := strconv.ParseInt(f[1], 10, 64); err == nil {
			h.times[f[0]] = t
		}
	}
	return nil
}

// at is the committer time of sha (zero when unknown).
func (h *historyRun) at(sha string) time.Time {
	if i, ok := h.g.idx[sha]; ok {
		return time.Unix(h.g.time[i], 0).UTC()
	}
	if t, ok := h.times[sha]; ok {
		return time.Unix(t, 0).UTC()
	}
	return time.Time{}
}

// result renders b's contract entry.
func (h *historyRun) result(b *historyBranch) contracts.FootprintHistory {
	var fh contracts.FootprintHistory
	switch {
	case b.ref.Tip != "" && h.br[b.canon] != b:
		c := h.br[b.canon].ref.Name
		fh.Host, fh.SameAs = c, c
	case b.host != hostNone:
		fh.Host = h.br[b.host].ref.Name
	case b.rewrite:
		fh.Host = contracts.HostBeforeRewrite
	default:
		fh.Host = contracts.HostCentral
	}
	if b.forkSHA != "" {
		fh.ForkAt = h.at(b.forkSHA)
	} else if b.forkUnix != 0 {
		fh.ForkAt = time.Unix(b.forkUnix, 0).UTC()
	}
	if b.rejoinSHA != "" {
		t := h.at(b.rejoinSHA)
		fh.RejoinAt = &t
	}
	fh.FastForward = b.fastForward
	return fh
}

// runParallel runs jobs with at most historyParallel at once and returns
// the first error; the others see a cancelled context.
func runParallel(ctx context.Context, jobs []func(context.Context) error) error {
	if len(jobs) == 0 {
		return ctx.Err()
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var (
		wg    sync.WaitGroup
		once  sync.Once
		first error
	)
	sem := make(chan struct{}, historyParallel)
	for _, job := range jobs {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
		}
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			if err := job(ctx); err != nil {
				once.Do(func() { first = err; cancel() })
			}
		}()
	}
	wg.Wait()
	if first != nil {
		return first
	}
	return ctx.Err()
}
