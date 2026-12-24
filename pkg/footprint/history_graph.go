package footprint

import (
	"context"
	"fmt"
	"math/bits"
	"strconv"
	"strings"
	"sync"
)

// historyWalkCap bounds the one `git log` walk History does per repo. The
// walk covers only commits not in central, so a normal repo is far below
// it. Past it, tips the walk didn't reach get a walk of their own, capped at
// historyTipCap, and git answers the questions about central. Vars so tests
// can force the truncated path.
var (
	historyWalkCap = 100000
	historyTipCap  = 5000
)

// subgraph is every commit reachable from some branch tip but not from
// central, plus the boundary: central commits that are parents of those.
// Reachability, containment and merge bases are computed in Go over it, so
// History needs one walk instead of a git call per branch pair.
type subgraph struct {
	sha  []string
	time []int64 // committer time, Unix seconds
	// parents are indices into the graph; -1 for a parent a capped walk
	// cut off. Boundary nodes have no parents recorded.
	parents  [][]int32
	psha     [][]string // parent SHAs, parallel to parents
	boundary bitset
	idx      map[string]int32
	// truncated means a walk hit its cap. Its boundary marks are dropped
	// (git marks cut-off parents as boundary too), so the boundary may be
	// incomplete: callers ask git about central instead.
	truncated bool
	children  [][]int32 // lazily built
	reachMemo map[int32]reachSet
}

// reachSet is what one commit reaches inside the subgraph.
type reachSet struct {
	bits bitset // non-boundary and boundary nodes reached, itself included
	// cut is true when the walk below it was cut off by a cap.
	cut bool
}

// logRow is one line of the subgraph walk.
type logRow struct {
	boundary bool
	sha      string
	ct       int64
	parents  []string
}

// walkRows runs one capped `git log --boundary <revs> ^<central>`. When the
// cap is hit it drops the boundary rows, which are then unreliable.
func walkRows(ctx context.Context, repo, centralSHA string, revs []string, limit int) ([]logRow, bool, error) {
	args := []string{"log", "--boundary", "--format=%m %H %ct %P", "--max-count=" + strconv.Itoa(limit), "--end-of-options"}
	args = append(args, revs...)
	args = append(args, "^"+centralSHA)
	out, err := gitTimed(ctx, 2*gitTimeout, repo, args...)
	if err != nil {
		return nil, false, err
	}
	var rows []logRow
	commits := 0
	for _, l := range lines(out) {
		f := strings.Fields(l)
		if len(f) < 3 {
			continue
		}
		ct, err := strconv.ParseInt(f[2], 10, 64)
		if err != nil {
			return nil, false, fmt.Errorf("footprint: bad log line %q", l)
		}
		r := logRow{boundary: f[0] == "-", sha: f[1], ct: ct}
		if !r.boundary {
			commits++
			r.parents = f[3:]
		}
		rows = append(rows, r)
	}
	if commits < limit {
		return rows, false, nil
	}
	n := 0
	for _, r := range rows {
		if !r.boundary {
			rows[n] = r
			n++
		}
	}
	return rows[:n], true, nil
}

// loadSubgraph walks `<tips> ^<central>` once with --boundary, plus one
// capped walk per tip the first walk's cap left out (and that isn't in
// central).
func loadSubgraph(ctx context.Context, repo, centralSHA string, tips []string) (*subgraph, error) {
	g := &subgraph{idx: map[string]int32{}, reachMemo: map[int32]reachSet{}}
	if len(tips) == 0 {
		g.boundary = newBitset(0)
		return g, nil
	}
	rows, truncated, err := walkRows(ctx, repo, centralSHA, tips, historyWalkCap)
	if err != nil {
		return nil, err
	}
	g.truncated = truncated
	if truncated {
		have := make(map[string]bool, len(rows))
		for _, r := range rows {
			have[r.sha] = true
		}
		var (
			mu   sync.Mutex
			jobs []func(context.Context) error
		)
		for _, tip := range tips {
			if have[tip] {
				continue
			}
			jobs = append(jobs, func(ctx context.Context) error {
				_, err := git(ctx, repo, "merge-base", "--is-ancestor", "--end-of-options", tip, centralSHA)
				if err == nil {
					return nil // in central
				}
				if exitCode(err) != 1 {
					return err
				}
				more, _, err := walkRows(ctx, repo, centralSHA, []string{tip}, historyTipCap)
				mu.Lock()
				rows = append(rows, more...)
				mu.Unlock()
				return err
			})
		}
		if err := runParallel(ctx, jobs); err != nil {
			return nil, err
		}
	}
	// A commit seen as a real commit in any walk beats a boundary row.
	var isBoundary []bool
	for _, r := range rows {
		if i, dup := g.idx[r.sha]; dup {
			if isBoundary[i] && !r.boundary {
				isBoundary[i], g.psha[i] = false, r.parents
			}
			continue
		}
		g.idx[r.sha] = int32(len(g.sha))
		g.sha = append(g.sha, r.sha)
		g.time = append(g.time, r.ct)
		g.psha = append(g.psha, r.parents)
		isBoundary = append(isBoundary, r.boundary)
	}
	g.boundary = newBitset(len(g.sha))
	g.parents = make([][]int32, len(g.sha))
	for i, b := range isBoundary {
		if b {
			g.boundary.set(int32(i))
			continue
		}
		ps := make([]int32, len(g.psha[i]))
		for j, p := range g.psha[i] {
			if k, ok := g.idx[p]; ok {
				ps[j] = k
			} else {
				ps[j] = -1
			}
		}
		g.parents[i] = ps
	}
	return g, nil
}

// node returns the index of a non-boundary commit, or -1 when sha is in
// central (a boundary node) or outside the walk.
func (g *subgraph) node(sha string) int32 {
	i, ok := g.idx[sha]
	if !ok || g.boundary.has(i) {
		return -1
	}
	return i
}

// reach returns the nodes i reaches (memoized).
func (g *subgraph) reach(i int32) reachSet {
	if r, ok := g.reachMemo[i]; ok {
		return r
	}
	r := reachSet{bits: newBitset(len(g.sha))}
	stack := []int32{i}
	r.bits.set(i)
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, p := range g.parents[n] {
			if p < 0 {
				r.cut = true
				continue
			}
			if !r.bits.has(p) {
				r.bits.set(p)
				stack = append(stack, p)
			}
		}
	}
	g.reachMemo[i] = r
	return r
}

// commits counts the non-central commits in r.
func (g *subgraph) commits(r reachSet) int { return r.bits.countAndNot(g.boundary) }

// boundaries lists the central commits r reaches.
func (g *subgraph) boundaries(r reachSet) []int32 {
	var out []int32
	r.bits.and(g.boundary).each(func(i int32) { out = append(out, i) })
	return out
}

// newestMaximal returns the newest commit of an ancestor-closed set that no
// other non-boundary member has as a parent (the set's "heads"), ignoring
// boundary nodes; -1 when the set has no non-boundary member.
func (g *subgraph) newestMaximal(set bitset) int32 {
	heads := set.andNot(g.boundary)
	set.andNot(g.boundary).each(func(i int32) {
		for _, p := range g.parents[i] {
			if p >= 0 {
				heads.clear(p)
			}
		}
	})
	best := int32(-1)
	heads.each(func(i int32) {
		if best < 0 || g.time[i] > g.time[best] || (g.time[i] == g.time[best] && g.sha[i] < g.sha[best]) {
			best = i
		}
	})
	return best
}

// mergeBase is a best common ancestor of a and b when one is outside
// central: any head of their shared non-central commits is one (a
// non-central commit is never an ancestor of a central one). ok is false
// when they share no non-central commit; the caller then asks git.
func (g *subgraph) mergeBase(a, b int32) (int32, bool) {
	m := g.newestMaximal(g.reach(a).bits.and(g.reach(b).bits))
	return m, m >= 0
}

// descendants returns the nodes of within that reach tip (tip included).
func (g *subgraph) descendants(tip int32, within bitset) bitset {
	if g.children == nil {
		g.children = make([][]int32, len(g.sha))
		for i, ps := range g.parents {
			for _, p := range ps {
				if p >= 0 {
					g.children[p] = append(g.children[p], int32(i))
				}
			}
		}
	}
	d := newBitset(len(g.sha))
	d.set(tip)
	stack := []int32{tip}
	for len(stack) > 0 {
		n := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		for _, c := range g.children[n] {
			if within.has(c) && !d.has(c) {
				d.set(c)
				stack = append(stack, c)
			}
		}
	}
	return d
}

// oldestRoot returns the time of the oldest parentless commit r reaches;
// ok is false when there is none in the graph (cut off, or r reaches
// central).
func (g *subgraph) oldestRoot(r reachSet) (int64, bool) {
	var t int64
	ok := false
	r.bits.andNot(g.boundary).each(func(i int32) {
		if len(g.parents[i]) == 0 && (!ok || g.time[i] < t) {
			t, ok = g.time[i], true
		}
	})
	return t, ok
}

// bitset is a fixed-size set of node indices.
type bitset []uint64

func newBitset(n int) bitset { return make(bitset, (n+63)/64) }

func (b bitset) set(i int32)      { b[i>>6] |= 1 << (uint(i) & 63) }
func (b bitset) clear(i int32)    { b[i>>6] &^= 1 << (uint(i) & 63) }
func (b bitset) has(i int32) bool { return b[i>>6]&(1<<(uint(i)&63)) != 0 }

func (b bitset) and(o bitset) bitset {
	out := make(bitset, len(b))
	for i := range b {
		out[i] = b[i] & o[i]
	}
	return out
}

func (b bitset) or(o bitset) bitset {
	out := make(bitset, len(b))
	for i := range b {
		out[i] = b[i] | o[i]
	}
	return out
}

func (b bitset) andNot(o bitset) bitset {
	out := make(bitset, len(b))
	for i := range b {
		out[i] = b[i] &^ o[i]
	}
	return out
}

// countAndNot is popcount(b &^ o) without allocating.
func (b bitset) countAndNot(o bitset) int {
	n := 0
	for i, w := range b {
		n += bits.OnesCount64(w &^ o[i])
	}
	return n
}

// countAndAndNot is popcount(b & o &^ x) without allocating.
func (b bitset) countAndAndNot(o, x bitset) int {
	n := 0
	for i, w := range b {
		n += bits.OnesCount64(w & o[i] &^ x[i])
	}
	return n
}

func (b bitset) each(f func(int32)) {
	for wi, w := range b {
		for w != 0 {
			t := bits.TrailingZeros64(w)
			f(int32(wi*64 + t))
			w &^= 1 << uint(t)
		}
	}
}
