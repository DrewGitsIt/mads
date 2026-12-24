package footprint

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// histRepo is a real git repo in a temp dir whose commits get one
// deterministic committer time each, an hour apart, so fork and rejoin
// times can be asserted exactly.
type histRepo struct {
	t     *testing.T
	dir   string
	clock int
}

var histEpoch = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

func newHistRepo(t *testing.T) *histRepo {
	t.Helper()
	r := &histRepo{t: t, dir: t.TempDir()}
	r.git("init", "-q", "-b", "main")
	r.git("config", "user.email", "t@example.com")
	r.git("config", "user.name", "t")
	r.git("config", "commit.gpgsign", "false")
	return r
}

// git runs one command at the current clock and returns trimmed stdout.
func (r *histRepo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	date := histEpoch.Add(time.Duration(r.clock) * time.Hour).Format(time.RFC3339)
	cmd.Env = append(os.Environ(), "GIT_COMMITTER_DATE="+date, "GIT_AUTHOR_DATE="+date)
	out, err := cmd.CombinedOutput()
	if err != nil {
		r.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// tick advances the clock and returns the new time.
func (r *histRepo) tick() time.Time {
	r.clock++
	return histEpoch.Add(time.Duration(r.clock) * time.Hour)
}

// commit makes an empty commit on HEAD and returns its time.
func (r *histRepo) commit(msg string) time.Time {
	r.t.Helper()
	at := r.tick()
	r.git("commit", "-q", "--allow-empty", "-m", msg)
	return at
}

// merge merges branches into HEAD with a merge commit and returns its time.
func (r *histRepo) merge(branches ...string) time.Time {
	r.t.Helper()
	at := r.tick()
	r.git(append([]string{"merge", "-q", "--no-ff", "-m", "merge " + strings.Join(branches, " ")}, branches...)...)
	return at
}

func (r *histRepo) checkout(args ...string) {
	r.t.Helper()
	r.git(append([]string{"checkout", "-q"}, args...)...)
}

// refs lists the given branches as BranchRefs; names ending in "*" are
// checked out.
func (r *histRepo) refs(names ...string) []BranchRef {
	r.t.Helper()
	var out []BranchRef
	for _, n := range names {
		co := strings.HasSuffix(n, "*")
		n = strings.TrimSuffix(n, "*")
		out = append(out, BranchRef{Name: n, Tip: r.git("rev-parse", "refs/heads/"+n), CheckedOut: co})
	}
	return out
}

func (r *histRepo) history(central string, refs []BranchRef) (map[string]contracts.FootprintHistory, contracts.FootprintRepoHistory) {
	r.t.Helper()
	got, rh, err := History(context.Background(), r.dir, central, refs)
	if err != nil {
		r.t.Fatalf("History: %v", err)
	}
	if len(got) != len(refs) {
		r.t.Fatalf("History returned %d entries for %d branches: %+v", len(got), len(refs), got)
	}
	assertHostForest(r.t, got)
	return got, rh
}

// assertHostForest fails when following hosts from any branch loops.
func assertHostForest(t *testing.T, got map[string]contracts.FootprintHistory) {
	t.Helper()
	for name := range got {
		seen := map[string]bool{}
		for h := name; ; {
			if seen[h] {
				t.Fatalf("host cycle through %q: %+v", name, got)
			}
			seen[h] = true
			e, ok := got[h]
			if !ok {
				break // central, before-rewrite
			}
			h = e.Host
		}
	}
}

// want is one expected history entry; zero RejoinAt means none.
type want struct {
	host   string
	fork   time.Time
	rejoin time.Time
	ff     bool
	same   string
}

func checkHistory(t *testing.T, got map[string]contracts.FootprintHistory, name string, w want) {
	t.Helper()
	g, ok := got[name]
	if !ok {
		t.Fatalf("%s: missing", name)
	}
	var rejoin time.Time
	if g.RejoinAt != nil {
		rejoin = *g.RejoinAt
	}
	if g.Host != w.host || !g.ForkAt.Equal(w.fork) || !rejoin.Equal(w.rejoin) || g.FastForward != w.ff || g.SameAs != w.same {
		t.Errorf("%s = host %q fork %s rejoin %s ff %v same %q; want host %q fork %s rejoin %s ff %v same %q",
			name, g.Host, g.ForkAt.Format(time.RFC3339), rejoin.Format(time.RFC3339), g.FastForward, g.SameAs,
			w.host, w.fork.Format(time.RFC3339), w.rejoin.Format(time.RFC3339), w.ff, w.same)
	}
}

func TestHistoryNoFFIntoLongLived(t *testing.T) {
	r := newHistRepo(t)
	m0 := r.commit("m0")
	r.checkout("-b", "long")
	l1 := r.commit("l1")
	r.checkout("-b", "feat")
	r.commit("f1")
	r.commit("f2")
	r.checkout("long")
	r.commit("l2")
	mf := r.merge("feat")
	r.commit("l3")
	r.checkout("main")
	r.commit("m1")

	got, rh := r.history("main", r.refs("feat", "long"))
	checkHistory(t, got, "feat", want{host: "long", fork: l1, rejoin: mf})
	checkHistory(t, got, "long", want{host: contracts.HostCentral, fork: m0})
	if !rh.MainStart.Equal(m0) || rh.BeforeRewrite != nil {
		t.Errorf("repo history = %+v, want main_start %s and no rewrite", rh, m0)
	}
}

func TestHistoryOctopus(t *testing.T) {
	r := newHistRepo(t)
	r.commit("m0")
	r.checkout("-b", "long")
	l1 := r.commit("l1")
	r.checkout("-b", "a")
	r.commit("a1")
	r.checkout("long")
	r.checkout("-b", "b")
	r.commit("b1")
	r.checkout("long")
	r.commit("l2")
	oct := r.merge("a", "b")

	got, _ := r.history("main", r.refs("a", "b", "long"))
	checkHistory(t, got, "a", want{host: "long", fork: l1, rejoin: oct})
	checkHistory(t, got, "b", want{host: "long", fork: l1, rejoin: oct})
}

func TestHistoryFastForward(t *testing.T) {
	r := newHistRepo(t)
	m0 := r.commit("m0")
	r.checkout("-b", "long")
	r.commit("l1")
	r.checkout("-b", "feat")
	r.commit("f1")
	f2 := r.commit("f2")
	r.checkout("long")
	r.git("merge", "-q", "--ff-only", "feat")
	r.commit("l2")

	got, _ := r.history("main", r.refs("feat", "long"))
	checkHistory(t, got, "feat", want{host: "long", fork: f2, ff: true})
	checkHistory(t, got, "long", want{host: contracts.HostCentral, fork: m0})
}

func TestHistorySameTip(t *testing.T) {
	r := newHistRepo(t)
	m0 := r.commit("m0")
	r.checkout("-b", "feat")
	f1 := r.commit("f1")
	r.git("branch", "worktree-agent-abc")
	r.git("branch", "backup-feat")
	r.git("branch", "zz-feat-longer")
	r.checkout("main")
	r.checkout("-b", "x")
	x1 := r.commit("x1")
	r.git("branch", "yyyy")

	got, _ := r.history("main", r.refs("worktree-agent-abc", "backup-feat", "zz-feat-longer", "feat", "x", "yyyy*"))
	checkHistory(t, got, "feat", want{host: contracts.HostCentral, fork: m0})
	for _, n := range []string{"worktree-agent-abc", "backup-feat", "zz-feat-longer"} {
		checkHistory(t, got, n, want{host: "feat", fork: f1, same: "feat"})
	}
	// Checked out beats the shorter name.
	checkHistory(t, got, "yyyy", want{host: contracts.HostCentral, fork: m0})
	checkHistory(t, got, "x", want{host: "yyyy", fork: x1, same: "yyyy"})
}

func TestHistoryStacked(t *testing.T) {
	// b forked off a, then a moved on: neither contains the other, and
	// they share a's first two commits.
	r := newHistRepo(t)
	m0 := r.commit("m0")
	r.checkout("-b", "a")
	r.commit("a1")
	a2 := r.commit("a2")
	r.checkout("-b", "b")
	r.commit("b1")
	r.commit("b2")
	r.checkout("a")
	r.commit("a3")

	got, _ := r.history("main", r.refs("a", "b"))
	checkHistory(t, got, "a", want{host: contracts.HostCentral, fork: m0})
	checkHistory(t, got, "b", want{host: "a", fork: a2})
}

func TestHistoryStackedUnmoved(t *testing.T) {
	// a hasn't moved since b forked off it: a's tip is on b's line, so a is
	// a dot on b (the same answer the verdict gives: a is kept by b).
	r := newHistRepo(t)
	m0 := r.commit("m0")
	r.checkout("-b", "a")
	a1 := r.commit("a1")
	r.checkout("-b", "b")
	r.commit("b1")

	got, _ := r.history("main", r.refs("a", "b"))
	checkHistory(t, got, "a", want{host: "b", fork: a1, ff: true})
	checkHistory(t, got, "b", want{host: contracts.HostCentral, fork: m0})
}

func TestHistoryMergedIntoCentral(t *testing.T) {
	r := newHistRepo(t)
	m0 := r.commit("m0")
	r.checkout("-b", "ff")
	g1 := r.commit("g1")
	r.checkout("main")
	r.git("merge", "-q", "--ff-only", "ff")
	r.checkout("-b", "feat")
	r.commit("f1")
	r.checkout("main")
	r.commit("m1")
	mf := r.merge("feat")
	r.git("branch", "same")
	r.checkout("-b", "firstparent")
	r.checkout("main")
	// firstparent's tip (mf) becomes the first parent of a merge on main.
	r.checkout("-b", "side")
	r.commit("s1")
	r.checkout("main")
	ms := r.merge("side")

	got, rh := r.history("main", r.refs("ff", "feat", "same", "firstparent", "side"))
	checkHistory(t, got, "ff", want{host: contracts.HostCentral, fork: g1, ff: true})
	checkHistory(t, got, "feat", want{host: contracts.HostCentral, fork: g1, rejoin: mf})
	checkHistory(t, got, "side", want{host: contracts.HostCentral, fork: mf, rejoin: ms})
	// same and firstparent share a tip; same (shorter) is canonical and
	// sits on main's own line.
	checkHistory(t, got, "same", want{host: contracts.HostCentral, fork: mf, ff: true})
	checkHistory(t, got, "firstparent", want{host: "same", fork: mf, same: "same"})
	if !rh.MainStart.Equal(m0) {
		t.Errorf("main_start = %s, want %s", rh.MainStart, m0)
	}
}

func TestHistoryIdenticalToCentral(t *testing.T) {
	r := newHistRepo(t)
	r.commit("m0")
	m1 := r.commit("m1")
	r.git("branch", "copy")
	got, _ := r.history("main", r.refs("copy"))
	checkHistory(t, got, "copy", want{host: contracts.HostCentral, fork: m1, ff: true})
}

func TestHistoryRewrite(t *testing.T) {
	r := newHistRepo(t)
	o0 := r.commit("o0")
	o1 := r.commit("o1")
	r.checkout("-b", "z")
	r.commit("z1")
	r.checkout("main")
	o2 := r.commit("o2")
	r.checkout("-b", "x")
	r.commit("x1")
	r.checkout("main")
	r.checkout("-b", "y")
	r.commit("y1")
	// Rewrite: main starts over from an orphan commit.
	r.checkout("--orphan", "fresh")
	n0 := r.commit("n0")
	n1 := r.commit("n1")
	r.git("branch", "-M", "fresh", "main")
	r.checkout("-b", "related")
	r.commit("r1")
	r.checkout("main")
	r.commit("n2")

	got, rh := r.history("main", r.refs("x", "y", "z", "related"))
	if rh.BeforeRewrite == nil || !rh.BeforeRewrite.Start.Equal(o0) || !rh.BeforeRewrite.End.Equal(o1) {
		t.Fatalf("before_rewrite = %+v, want %s..%s", rh.BeforeRewrite, o0, o1)
	}
	if !rh.MainStart.Equal(n0) {
		t.Errorf("main_start = %s, want %s", rh.MainStart, n0)
	}
	// x and y share o2 beyond the old trunk (a cycle, broken by name: x
	// is the root); z shares only the trunk, so it hangs off it too.
	checkHistory(t, got, "x", want{host: contracts.HostBeforeRewrite, fork: o1})
	checkHistory(t, got, "y", want{host: "x", fork: o2})
	checkHistory(t, got, "z", want{host: contracts.HostBeforeRewrite, fork: o1})
	checkHistory(t, got, "related", want{host: contracts.HostCentral, fork: n1})
}

func TestHistoryLoneOrphan(t *testing.T) {
	// A branch with no parent and nothing in common with anyone.
	r := newHistRepo(t)
	r.commit("m0")
	r.checkout("--orphan", "pages")
	p0 := r.commit("p0")
	p1 := r.commit("p1")
	got, rh := r.history("main", r.refs("pages"))
	checkHistory(t, got, "pages", want{host: contracts.HostBeforeRewrite, fork: p1})
	if rh.BeforeRewrite == nil || !rh.BeforeRewrite.Start.Equal(p0) || !rh.BeforeRewrite.End.Equal(p1) {
		t.Errorf("before_rewrite = %+v, want %s..%s", rh.BeforeRewrite, p0, p1)
	}
}

func TestHistoryCheckedOutHost(t *testing.T) {
	// feat is merged into both l1 and l2. l1 would win on commit count and
	// name; l2 is checked out, so it hosts.
	r := newHistRepo(t)
	r.commit("m0")
	r.checkout("-b", "feat")
	r.commit("f1")
	r.checkout("main")
	r.checkout("-b", "l1")
	m1 := r.merge("feat")
	r.checkout("main")
	r.checkout("-b", "l2")
	r.commit("l2a")
	m2 := r.merge("feat")

	got, _ := r.history("main", r.refs("feat", "l1", "l2*"))
	checkHistory(t, got, "feat", want{host: "l2", fork: histEpoch.Add(time.Hour), rejoin: m2})
	got, _ = r.history("main", r.refs("feat", "l1", "l2"))
	checkHistory(t, got, "feat", want{host: "l1", fork: histEpoch.Add(time.Hour), rejoin: m1})
}

func TestHistoryAuxContainerLoses(t *testing.T) {
	// The real branch beats a subagent branch that also contains feat.
	r := newHistRepo(t)
	r.commit("m0")
	r.checkout("-b", "feat")
	r.commit("f1")
	r.checkout("main")
	r.checkout("-b", "worktree-agent-1")
	r.merge("feat")
	r.checkout("main")
	r.checkout("-b", "port")
	r.commit("p1")
	r.commit("p2")
	mp := r.merge("feat")
	got, _ := r.history("main", r.refs("feat", "worktree-agent-1", "port"))
	checkHistory(t, got, "feat", want{host: "port", fork: histEpoch.Add(time.Hour), rejoin: mp})
}

func TestHistoryCycleSafety(t *testing.T) {
	// a, b, c all fork from k1 (not a branch): every one shares k1 with the
	// others, so the shared rule alone would make a cycle.
	r := newHistRepo(t)
	m0 := r.commit("m0")
	r.checkout("-b", "k")
	k1 := r.commit("k1")
	for _, n := range []string{"a", "b", "c"} {
		r.checkout("-b", n, "k")
		r.commit(n + "1")
	}
	r.checkout("main")
	r.git("branch", "-D", "k")

	got, _ := r.history("main", r.refs("a", "b", "c"))
	checkHistory(t, got, "a", want{host: contracts.HostCentral, fork: m0})
	checkHistory(t, got, "b", want{host: "a", fork: k1})
	checkHistory(t, got, "c", want{host: "a", fork: k1})
}

func TestHistoryEmptyAndErrors(t *testing.T) {
	r := newHistRepo(t)
	m0 := r.commit("m0")
	got, rh, err := History(context.Background(), r.dir, "main", nil)
	if err != nil || len(got) != 0 || !rh.MainStart.Equal(m0) {
		t.Errorf("empty = %v %+v %v, want no entries, main_start %s", got, rh, err, m0)
	}
	if _, _, err := History(context.Background(), r.dir, "nope", nil); err == nil {
		t.Error("unknown central: want error")
	}
	if _, _, err := History(context.Background(), r.dir, "--output=/tmp/x", nil); err == nil {
		t.Error("option-like central: want error")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	r.checkout("-b", "f")
	r.commit("f1")
	if _, _, err := History(ctx, r.dir, "main", r.refs("f")); err == nil || !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "canceled") {
		t.Errorf("cancelled: err = %v, want context canceled", err)
	}
}

// TestHistorySmoke runs History read-only on real repos (FOOTPRINT_SMOKE=1).
func TestHistorySmoke(t *testing.T) {
	if os.Getenv("FOOTPRINT_SMOKE") != "1" {
		t.Skip("set FOOTPRINT_SMOKE=1 to run on real repos")
	}
	for _, repo := range []string{"/Users/drew/repo/learnanywhere", "/Users/drew/repo/mads"} {
		t.Run(repo, func(t *testing.T) {
			if _, err := os.Stat(repo); err != nil {
				t.Skip(err)
			}
			read := func(args ...string) string {
				cmd := exec.Command("git", args...)
				cmd.Dir = repo
				cmd.Env = append(os.Environ(), "GIT_OPTIONAL_LOCKS=0")
				out, err := cmd.Output()
				if err != nil {
					t.Fatalf("git %v: %v", args, err)
				}
				return string(out)
			}
			checked := map[string]bool{}
			for _, l := range strings.Split(read("worktree", "list", "--porcelain"), "\n") {
				if b, ok := strings.CutPrefix(l, "branch refs/heads/"); ok {
					checked[b] = true
				}
			}
			var refs []BranchRef
			for _, l := range strings.Split(strings.TrimSpace(read("for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads")), "\n") {
				f := strings.Fields(l)
				if len(f) != 2 || f[0] == "main" {
					continue
				}
				refs = append(refs, BranchRef{Name: f[0], Tip: f[1], CheckedOut: checked[f[0]]})
			}
			start := time.Now()
			got, rh, err := History(context.Background(), repo, "origin/main", refs)
			el := time.Since(start)
			if err != nil {
				t.Fatal(err)
			}
			assertHostForest(t, got)
			hosts := map[string]int{}
			var ff, rejoin, same, underRewrite int
			for name, h := range got {
				for h := name; ; {
					e, ok := got[h]
					if !ok {
						if h == contracts.HostBeforeRewrite {
							underRewrite++
						}
						break
					}
					h = e.Host
				}
				hosts[h.Host]++
				if h.FastForward {
					ff++
				}
				if h.RejoinAt != nil {
					rejoin++
				}
				if h.SameAs != "" {
					same++
				}
			}
			type kv struct {
				k string
				v int
			}
			var dist []kv
			for k, v := range hosts {
				dist = append(dist, kv{k, v})
			}
			sort.Slice(dist, func(i, j int) bool { return dist[i].v > dist[j].v || dist[i].v == dist[j].v && dist[i].k < dist[j].k })
			var sb strings.Builder
			for i, d := range dist {
				if i == 12 {
					fmt.Fprintf(&sb, " …+%d", len(dist)-i)
					break
				}
				k := d.k
				if k == "" {
					k = "(central)"
				}
				sb.WriteString(" " + k + "=" + strconv.Itoa(d.v))
			}
			t.Logf("%s: %d branches in %s; ff=%d rejoin=%d same_as=%d under_before_rewrite=%d; main_start=%s before_rewrite=%+v",
				repo, len(refs), el, ff, rejoin, same, underRewrite, rh.MainStart.Format(time.DateOnly), rh.BeforeRewrite)
			t.Logf("hosts:%s", sb.String())
		})
	}
}

func TestHistoryTruncatedWalk(t *testing.T) {
	// With a tiny walk cap the subgraph is cut off; boundary marks are
	// unreliable and git answers the central questions instead. The
	// placement must not change.
	r := newHistRepo(t)
	r.commit("o0")
	o1 := r.commit("o1")
	r.checkout("-b", "x")
	r.commit("x1")
	r.checkout("main")
	r.checkout("-b", "y")
	r.commit("y1")
	r.commit("y2")
	r.checkout("--orphan", "fresh")
	r.commit("n0")
	n1 := r.commit("n1")
	r.git("branch", "-M", "fresh", "main")
	r.checkout("-b", "long")
	l1 := r.commit("l1")
	r.checkout("-b", "feat")
	r.commit("f1")
	r.checkout("long")
	r.commit("l2")
	mf := r.merge("feat")
	r.checkout("main")
	r.commit("n2")

	refs := r.refs("x", "y", "long", "feat")
	full, fullRH := r.history("main", refs)
	defer func(w, c int) { historyWalkCap, historyTipCap = w, c }(historyWalkCap, historyTipCap)
	historyWalkCap, historyTipCap = 2, 3
	cut, cutRH := r.history("main", refs)
	checkHistory(t, full, "feat", want{host: "long", fork: l1, rejoin: mf})
	checkHistory(t, full, "long", want{host: contracts.HostCentral, fork: n1})
	checkHistory(t, full, "x", want{host: contracts.HostBeforeRewrite, fork: o1})
	checkHistory(t, full, "y", want{host: contracts.HostBeforeRewrite, fork: o1})
	for _, n := range []string{"long", "feat", "x", "y"} {
		if f, c := full[n], cut[n]; f.Host != c.Host || !f.ForkAt.Equal(c.ForkAt) {
			t.Errorf("%s: truncated %+v, full %+v", n, c, f)
		}
	}
	if fullRH.BeforeRewrite == nil || cutRH.BeforeRewrite == nil {
		t.Errorf("before_rewrite full %+v truncated %+v, want both set", fullRH.BeforeRewrite, cutRH.BeforeRewrite)
	}
}
