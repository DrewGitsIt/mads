package footprint

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// planKit is one temp repo with a scan helper that pins the clock: git and
// the disk walk stamp real times, so "N days later" is the plan's clock
// moved forward from base.
type planKit struct {
	t    *testing.T
	repo string
	base time.Time
	in   Inputs
	// raw leaves owners as the scan found them. By default, work that is in
	// main and untraced is given a traced owner after the scan, so the
	// classic t2 tests keep testing t2 (passive cleanup needs a traced owner).
	raw bool
}

func newPlanKit(t *testing.T) *planKit {
	t.Helper()
	t.Parallel()
	return &planKit{t: t, repo: newRepo(t, true), base: time.Now()}
}

// wt adds a worktree folder for a new branch off main and returns its path.
func (k *planKit) wt(branch string) string {
	k.t.Helper()
	p := filepath.Join(filepath.Dir(k.repo), "wts", strings.ReplaceAll(branch, "/", "_"))
	gitT(k.t, k.repo, "worktree", "add", "-q", "-b", branch, p, "main")
	return canonPath(p)
}

// work commits a new file on branch in dir (a folder checked out on it).
func (k *planKit) work(dir, file string) {
	k.t.Helper()
	commitT(k.t, dir, file, file+"\n", "add "+file)
}

// owned makes folder owned by an inactive/active session through the ledger.
func (k *planKit) owned(folder, id string, active bool) {
	if k.in.FolderOwners == nil {
		k.in.FolderOwners = map[string]FolderOwner{}
	}
	k.in.FolderOwners[folder] = FolderOwner{SessionID: id, SessionName: "Session " + id}
	for _, s := range k.in.Sessions {
		if s.ID == id {
			return
		}
	}
	k.in.Sessions = append(k.in.Sessions, SessionHint{ID: id, Name: "Session " + id, Active: active, Dirs: []string{k.repo}})
}

// plan scans and plans with the clock at base+after.
func (k *planKit) plan(after time.Duration) contracts.FootprintPlan {
	k.t.Helper()
	in := k.in
	in.Repos = []string{k.repo}
	at := k.base.Add(after)
	in.Now = func() time.Time { return at }
	snap := NewScanner().Scan(context.Background(), in)
	if len(snap.Repos) != 1 || snap.Repos[0].Error != "" {
		k.t.Fatalf("scan: %+v", snap)
	}
	if !k.raw {
		for ri := range snap.Repos {
			for ii := range snap.Repos[ri].Items {
				it := &snap.Repos[ri].Items[ii]
				switch it.Verdict.Kind {
				case contracts.VerdictInMain, contracts.VerdictEquivalent, contracts.VerdictKept:
					if !traced(it.Owner) {
						it.Owner = contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: "tracer", SessionName: "Tracer", TracedBy: contracts.TracedHint}
					}
					it.Bookmark = false
				}
			}
		}
	}
	return BuildPlan(context.Background(), snap, in)
}

func bagKey(t *testing.T, p contracts.FootprintPlan, key string) contracts.FootprintBag {
	t.Helper()
	for _, b := range p.Bags {
		if b.Key == key {
			return b
		}
	}
	var keys []string
	for _, b := range p.Bags {
		keys = append(keys, b.Key)
	}
	t.Fatalf("no bag %q in %v", key, keys)
	return contracts.FootprintBag{}
}

func wantTier(t *testing.T, b contracts.FootprintBag, tier string) {
	t.Helper()
	if b.Tier != tier {
		t.Fatalf("bag %s: tier %q (absent: %q, card %+v), want %q", b.Key, b.Tier, b.AbsentReason, b.Card, tier)
	}
}

func wantAbsent(t *testing.T, b contracts.FootprintBag, contains string) {
	t.Helper()
	wantTier(t, b, contracts.TierAbsent)
	if !strings.Contains(b.AbsentReason, contains) {
		t.Errorf("bag %s: absent reason %q, want it to contain %q", b.Key, b.AbsentReason, contains)
	}
	if b.Card != nil || b.Action != "" {
		t.Errorf("absent bag %s has card/action: %+v", b.Key, b)
	}
}

const day = 24 * time.Hour

func TestPlanStackedBag(t *testing.T) {
	k := newPlanKit(t)
	// c is two commits past b, which is one past a: a <- b <- c.
	gitT(t, k.repo, "checkout", "-q", "-b", "stack-a", "main")
	commitT(t, k.repo, "a.txt", "a\n", "a")
	gitT(t, k.repo, "checkout", "-q", "-b", "stack-b")
	commitT(t, k.repo, "b.txt", "b\n", "b")
	gitT(t, k.repo, "checkout", "-q", "-b", "stack-c")
	commitT(t, k.repo, "c.txt", "c\n", "c")
	gitT(t, k.repo, "checkout", "-q", "main")
	gitT(t, k.repo, "branch", "solo", "main")
	commitT(t, k.repo, "solo-only.txt", "x\n", "main moves")
	gitT(t, k.repo, "push", "-q", "origin", "main")
	// A stack member with a folder: its bytes count.
	gitT(t, k.repo, "worktree", "add", "-q", filepath.Join(filepath.Dir(k.repo), "wts-b"), "stack-b")

	p := k.plan(20 * day)
	b := bagKey(t, p, "stack-c")
	want := []string{k.repo + "#stack-c", k.repo + "#stack-a", k.repo + "#stack-b"}
	if strings.Join(b.Members, ",") != strings.Join(want, ",") {
		t.Errorf("members = %v, want %v (root first, rest sorted)", b.Members, want)
	}
	if len(b.Tips) != 3 || b.Tips["stack-a"] == "" || b.Tips["stack-c"] == "" {
		t.Errorf("tips = %v", b.Tips)
	}
	if b.Bytes <= 0 {
		t.Errorf("bytes = %d, want the stack-b folder counted", b.Bytes)
	}
	for _, other := range []string{"stack-a", "stack-b"} {
		for _, x := range p.Bags {
			if x.Key == other {
				t.Errorf("%s is its own bag; it belongs to stack-c", other)
			}
		}
	}
	// solo is behind main and in it (an ancestor): its own t2 bag of one.
	solo := bagKey(t, p, "solo")
	if len(solo.Members) != 1 {
		t.Errorf("solo = %+v", solo)
	}
	wantTier(t, solo, contracts.TierT2)
	// The plan is deterministic.
	p2 := k.plan(20 * day)
	a, _ := json.Marshal(p.Bags)
	c, _ := json.Marshal(p2.Bags)
	if string(a) != string(c) {
		t.Errorf("plan differs between runs:\n%s\n%s", a, c)
	}
}

func TestPlanT2SquashMerged(t *testing.T) {
	k := newPlanKit(t)
	gitT(t, k.repo, "checkout", "-q", "-b", "sq", "main")
	commitT(t, k.repo, "s1.txt", "1\n", "s1")
	commitT(t, k.repo, "s2.txt", "2\n", "s2")
	gitT(t, k.repo, "checkout", "-q", "main")
	gitT(t, k.repo, "merge", "-q", "--squash", "sq")
	gitT(t, k.repo, "commit", "-q", "-m", "squash sq")
	gitT(t, k.repo, "push", "-q", "origin", "main")
	b := bagKey(t, k.plan(2*day), "sq")
	wantTier(t, b, contracts.TierT2)
	if b.Action != contracts.CleanupRemove {
		t.Errorf("action = %q", b.Action)
	}
	if b.UntouchedSince.IsZero() {
		t.Error("untouched_since not set")
	}
}

func TestPlanAgeGuard(t *testing.T) {
	k := newPlanKit(t)
	gitT(t, k.repo, "branch", "fresh", "main")
	wantAbsent(t, bagKey(t, k.plan(time.Hour), "fresh"), "age guard")
	wantTier(t, bagKey(t, k.plan(2*day), "fresh"), contracts.TierT2)
}

func TestPlanShallowIsAbsent(t *testing.T) {
	k := newPlanKit(t)
	gitT(t, k.repo, "branch", "inmain", "main")
	in := k.in
	in.Repos = []string{k.repo}
	in.Now = func() time.Time { return k.base.Add(5 * day) }
	snap := NewScanner().Scan(context.Background(), in)
	snap.Repos[0].Shallow = true
	wantAbsent(t, bagKey(t, BuildPlan(context.Background(), snap, in), "inmain"), "shallow")
}

func TestPlanLiveFolders(t *testing.T) {
	// Session active, folder written moments ago: live.
	t.Run("recent write", func(t *testing.T) {
		k := newPlanKit(t)
		f := k.wt("live-recent")
		k.owned(f, "s1", true)
		wantAbsent(t, bagKey(t, k.plan(time.Hour), "live-recent"), "in use")
	})
	// Session active, folder idle 8 days, a process inside: live.
	t.Run("process inside", func(t *testing.T) {
		if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
			t.Skip("no process scan on this OS")
		}
		k := newPlanKit(t)
		f := k.wt("live-proc")
		k.owned(f, "s1", true)
		cmd := exec.Command("sleep", "60")
		cmd.Dir = f
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		wantAbsent(t, bagKey(t, k.plan(8*day), "live-proc"), "in use")
	})
	// The session's own dir, however idle: live.
	t.Run("own dir", func(t *testing.T) {
		k := newPlanKit(t)
		f := k.wt("live-own")
		k.in.Sessions = []SessionHint{{ID: "s1", Name: "Session s1", Active: true, Dirs: []string{f}}}
		wantAbsent(t, bagKey(t, k.plan(30*day), "live-own"), "in use")
	})
	// Session active but the folder idle 8 days and nothing in it: finished
	// work is cleaned up like anyone's.
	t.Run("idle folder of a live session", func(t *testing.T) {
		k := newPlanKit(t)
		f := k.wt("live-idle")
		k.owned(f, "s1", true)
		b := bagKey(t, k.plan(8*day), "live-idle")
		wantTier(t, b, contracts.TierT2)
	})
	// Session asleep, folder just written: not live (age guard aside).
	t.Run("inactive session", func(t *testing.T) {
		k := newPlanKit(t)
		f := k.wt("asleep")
		k.owned(f, "s1", false)
		wantTier(t, bagKey(t, k.plan(2*day), "asleep"), contracts.TierT2)
	})
	// A bag is live when any member folder is.
	t.Run("any member", func(t *testing.T) {
		k := newPlanKit(t)
		a := k.wt("m-base")
		k.work(a, "r.txt")
		// m-leaf is one commit past m-base, so m-base is kept by it.
		b := filepath.Join(filepath.Dir(k.repo), "wts", "m-leaf")
		gitT(t, k.repo, "worktree", "add", "-q", "-b", "m-leaf", b, "m-base")
		k.work(b, "l.txt")
		// Only the root's folder is in use.
		k.in.Sessions = []SessionHint{{ID: "s1", Name: "S", Active: true, Dirs: []string{a}}}
		bag := bagKey(t, k.plan(30*day), "m-leaf")
		wantAbsent(t, bag, "in use")
		if len(bag.Members) != 2 {
			t.Errorf("members = %v", bag.Members)
		}
	})
}

func TestPlanCardInMain(t *testing.T) {
	setup := func(t *testing.T) (*planKit, string) {
		k := newPlanKit(t)
		f := k.wt("diverged")
		writeT(t, filepath.Join(f, "README.md"), "ONE\ntwo\nthree\n")
		gitT(t, f, "commit", "-q", "-am", "branch edit")
		commitT(t, k.repo, "README.md", "uno\ntwo\nthree\n", "main edit")
		gitT(t, k.repo, "push", "-q", "origin", "main")
		return k, f
	}
	t.Run("inactive owner", func(t *testing.T) {
		k, f := setup(t)
		k.owned(f, "s1", false)
		b := bagKey(t, k.plan(3*day), "diverged")
		wantTier(t, b, contracts.TierCard)
		c := b.Card
		if c.Kind != contracts.CardInMain || !c.NeedsCheck || c.Answer != "" || c.Primary != contracts.PrimaryKeep || !c.Ask.Available {
			t.Errorf("card = %+v", c)
		}
		if b.Owner.SessionID != "s1" {
			t.Errorf("owner = %+v", b.Owner)
		}
	})
	t.Run("live owner shows no card", func(t *testing.T) {
		k, f := setup(t)
		k.owned(f, "s1", true)
		// Folder idle, nothing in it: not a live folder, but a live owner.
		wantAbsent(t, bagKey(t, k.plan(10*day), "diverged"), "is running")
	})
	t.Run("untraced", func(t *testing.T) {
		k, _ := setup(t)
		c := bagKey(t, k.plan(3*day), "diverged").Card
		if c == nil || c.Kind != contracts.CardInMain || c.Ask.Available || c.Ask.Reason != "No session made this" {
			t.Errorf("card = %+v", c)
		}
	})
}

func TestPlanStillGoingAndNobodyClaims(t *testing.T) {
	k := newPlanKit(t)
	f := k.wt("going")
	k.work(f, "going.txt")
	k.owned(f, "s1", false)
	k.work(k.wt("orphan"), "orphan.txt")
	gitT(t, k.repo, "branch", "nofolder", "main")
	k.work(k.repo, "main-moves.txt") // keeps the branch above merely behind
	gitT(t, k.repo, "reset", "-q", "--hard", "HEAD~1")

	p10 := k.plan(10 * day)
	wantAbsent(t, bagKey(t, p10, "going"), "not forgotten yet")
	wantAbsent(t, bagKey(t, p10, "orphan"), "not forgotten yet")

	p15 := k.plan(16 * day)
	g := bagKey(t, p15, "going")
	wantTier(t, g, contracts.TierCard)
	if g.Card.Kind != contracts.CardStillGoing || g.Card.NeedsCheck || g.Card.Primary != contracts.PrimaryKeep || !g.Card.Ask.Available {
		t.Errorf("going card = %+v", g.Card)
	}
	if !strings.Contains(g.Card.Evidence, "untouched 15 days") || !strings.Contains(g.Card.Evidence, "Session s1 is asleep") {
		t.Errorf("evidence = %q", g.Card.Evidence)
	}
	o := bagKey(t, p15, "orphan")
	wantTier(t, o, contracts.TierCard)
	if o.Card.Kind != contracts.CardNobodyClaims || o.Card.Ask.Available || o.Card.Ask.Reason != "No session made this" || o.Card.Primary != contracts.PrimaryKeep {
		t.Errorf("orphan card = %+v", o.Card)
	}
}

func TestPlanKeepSuppressesCardsNotT2(t *testing.T) {
	k := newPlanKit(t)
	f := k.wt("kept")
	k.work(f, "kept.txt")
	k.owned(f, "s1", false)
	gitT(t, k.repo, "branch", "landed", "main")

	first := k.plan(20 * day)
	card := bagKey(t, first, "kept")
	wantTier(t, card, contracts.TierCard)
	landed := bagKey(t, first, "landed")
	wantTier(t, landed, contracts.TierT2)

	k.in.Keeps = []contracts.FootprintKeep{
		{Repo: k.repo, BagKey: "kept", Tips: card.Tips, DecidedAt: k.base},
		{Repo: k.repo, BagKey: "landed", Tips: landed.Tips, DecidedAt: k.base},
	}
	second := k.plan(20 * day)
	wantAbsent(t, bagKey(t, second, "kept"), "kept by you")
	wantTier(t, bagKey(t, second, "landed"), contracts.TierT2) // Keep never stops t2

	// A tip moves: the Keep is stale and the card returns.
	k.work(f, "more.txt")
	third := k.plan(20 * day)
	wantTier(t, bagKey(t, third, "kept"), contracts.TierCard)
}

func TestPlanT1(t *testing.T) {
	k := newPlanKit(t)
	writeT(t, filepath.Join(k.repo, ".gitignore"), "node_modules/\n")
	gitT(t, k.repo, "add", "-A")
	gitT(t, k.repo, "commit", "-q", "-m", "ignore")
	gitT(t, k.repo, "push", "-q", "origin", "main")
	f := k.wt("deps")
	k.work(f, "deps.txt") // not in main: its work bag is not t2
	writeT(t, filepath.Join(f, "node_modules", "x", "index.js"), strings.Repeat("n", 30000))
	k.owned(f, "s1", true) // a live session's idle folder still gets T1

	recent := k.plan(time.Hour)
	for _, b := range recent.Bags {
		if b.Tier == contracts.TierT1 {
			t.Fatalf("t1 for a folder written an hour ago: %+v", b)
		}
	}
	idle := k.plan(8 * day)
	b := bagKey(t, idle, "t1:"+f)
	wantTier(t, b, contracts.TierT1)
	if b.Action != contracts.CleanupClearRebuildables || b.Bytes < 30000 || len(b.Members) != 1 || b.Members[0] != k.repo+"#deps" || b.Repo != k.repo {
		t.Errorf("t1 bag = %+v", b)
	}
	// Listed right after its work's bag.
	for i, x := range idle.Bags {
		if x.Key == "t1:"+f && (i == 0 || idle.Bags[i-1].Key != "deps") {
			t.Errorf("t1 not right after deps: %v", i)
		}
	}
	// node_modules writes don't count as the folder being written.
	writeT(t, filepath.Join(f, "node_modules", "x", "later.js"), "later")
	k.base = time.Now()
	_ = bagKey(t, k.plan(8*day), "t1:"+f)

	// A removed (t2) folder has no separate t1.
	g := k.wt("gone")
	writeT(t, filepath.Join(g, "node_modules", "y.js"), strings.Repeat("n", 30000))
	p := k.plan(9 * day)
	wantTier(t, bagKey(t, p, "gone"), contracts.TierT2)
	for _, x := range p.Bags {
		if x.Key == "t1:"+g {
			t.Errorf("t1 alongside t2: %+v", x)
		}
	}
}

func TestPlanWarnsAboutUncommitted(t *testing.T) {
	k := newPlanKit(t)
	f := k.wt("dirty")
	k.work(f, "d.txt")
	writeT(t, filepath.Join(f, "scratch.txt"), "wip")
	b := bagKey(t, k.plan(2*day), "dirty")
	if len(b.Warnings) != 1 || b.Warnings[0] != "1 uncommitted change: Clean up discards it" {
		t.Errorf("warnings = %v", b.Warnings)
	}
	writeT(t, filepath.Join(f, "scratch2.txt"), "wip")
	b = bagKey(t, k.plan(2*day), "dirty")
	if len(b.Warnings) != 1 || b.Warnings[0] != "2 uncommitted changes: Clean up discards them" {
		t.Errorf("warnings = %v", b.Warnings)
	}
	// A dirty folder whose commits are in main is never t2.
	g := k.wt("dirty-landed")
	writeT(t, filepath.Join(g, "wip.txt"), "wip")
	wantAbsent(t, bagKey(t, k.plan(2*day), "dirty-landed"), "uncommitted")
}

func TestPlanCheckoutRootedBagIsAbsent(t *testing.T) {
	k := newPlanKit(t)
	gitT(t, k.repo, "branch", "under", "main")
	gitT(t, k.repo, "checkout", "-q", "-b", "feat")
	commitT(t, k.repo, "f.txt", "f\n", "f")
	gitT(t, k.repo, "branch", "-f", "under", "feat")
	p := k.plan(30 * day)
	b := bagKey(t, p, "feat")
	wantAbsent(t, b, "checked out")
	if len(b.Members) != 1 || b.Members[0] != k.repo+"#under" {
		t.Errorf("members = %v, want the checkout left out", b.Members)
	}
	for _, x := range p.Bags {
		for _, m := range x.Members {
			if m == k.repo+"#feat" {
				t.Errorf("checkout is a member of %s", x.Key)
			}
		}
	}
}

func TestPlanAskReasons(t *testing.T) {
	exp := time.Date(2026, 11, 17, 3, 0, 0, 0, time.UTC)
	pe := &planEnv{in: Inputs{ResumeStates: map[string]ResumeState{
		"dead":    {Status: ResumeExpired, ExpiresAt: &exp},
		"dead2":   {Status: ResumeExpired},
		"soon":    {Status: ResumeExpiring, ExpiresAt: &exp},
		"unknown": {Status: ResumeUnknown},
	}}}
	sess := func(id string) contracts.FootprintOwner {
		return contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: id}
	}
	cases := []struct {
		name   string
		owner  contracts.FootprintOwner
		avail  bool
		reason string
	}{
		{"deleted", contracts.FootprintOwner{Kind: contracts.OwnerSession, Deleted: true, SessionName: "Old"}, false, "Session was deleted"},
		{"untraced", contracts.FootprintOwner{Kind: contracts.OwnerUnknown}, false, "No session made this"},
		{"none", contracts.FootprintOwner{Kind: contracts.OwnerNone}, false, "No session made this"},
		{"expired", sess("dead"), false, "Its conversation expired Nov 17"},
		{"expired no date", sess("dead2"), false, "Its conversation expired"},
		{"expiring", sess("soon"), true, ""},
		{"unknown", sess("unknown"), true, ""},
		{"no entry", sess("other"), true, ""},
	}
	for _, tc := range cases {
		got := pe.ask(tc.owner)
		if got.Available != tc.avail || got.Reason != tc.reason {
			t.Errorf("%s: ask = %+v, want available=%v reason=%q", tc.name, got, tc.avail, tc.reason)
		}
	}
}

func TestPlanSkipsFailedRepos(t *testing.T) {
	snap := contracts.Footprint{Repos: []contracts.FootprintRepo{{Path: "/x", Name: "x", Error: "boom"}}, Notes: []string{"n"}}
	p := BuildPlan(context.Background(), snap, Inputs{})
	if p.Bags == nil || len(p.Bags) != 0 || len(p.Notes) != 1 {
		t.Errorf("plan = %+v", p)
	}
}

func TestPlanAppliesCachedChecks(t *testing.T) {
	k := newPlanKit(t)
	f := k.wt("diverged")
	writeT(t, filepath.Join(f, "README.md"), "ONE\ntwo\nthree\n")
	gitT(t, f, "commit", "-q", "-am", "branch edit")
	commitT(t, k.repo, "README.md", "uno\ntwo\nthree\n", "main edit")
	gitT(t, k.repo, "push", "-q", "origin", "main")
	k.owned(f, "s1", false)

	first := bagKey(t, k.plan(3*day), "diverged")
	central := gitT(t, k.repo, "rev-parse", "origin/main")
	mk := func(answer string) contracts.FootprintBagCheck {
		return contracts.FootprintBagCheck{
			Repo: k.repo, BagKey: "diverged", TipsHash: contracts.TipsHash(first.Tips), CentralSHA: central,
			Name: "Edit the readme", Answer: answer, Evidence: "main already says it",
		}
	}
	for answer, want := range map[string]string{
		contracts.AnswerYes: contracts.PrimaryCleanUp, contracts.AnswerMostly: contracts.PrimaryCleanUp,
		contracts.AnswerPartly: contracts.PrimaryKeep, contracts.AnswerNo: contracts.PrimaryKeep,
	} {
		k.in.Checks = []contracts.FootprintBagCheck{mk(answer)}
		b := bagKey(t, k.plan(3*day), "diverged")
		c := b.Card
		if b.Name != "Edit the readme" || c.NeedsCheck || c.Answer != answer || c.Evidence != "main already says it" || c.Primary != want {
			t.Errorf("%s: name %q card %+v", answer, b.Name, c)
		}
	}

	// Name only: named, still needs its answer.
	k.in.Checks = []contracts.FootprintBagCheck{mk("")}
	if b := bagKey(t, k.plan(3*day), "diverged"); b.Name != "Edit the readme" || !b.Card.NeedsCheck || b.Card.Answer != "" {
		t.Errorf("name-only: %q %+v", b.Name, b.Card)
	}

	// Central moved: the name stays, the answer goes stale at once.
	stale := mk(contracts.AnswerYes)
	stale.CentralSHA = strings.Repeat("0", 40)
	k.in.Checks = []contracts.FootprintBagCheck{stale}
	if b := bagKey(t, k.plan(3*day), "diverged"); b.Name != "Edit the readme" || !b.Card.NeedsCheck || b.Card.Answer != "" || b.Card.Evidence != "" || b.Card.Primary != contracts.PrimaryKeep {
		t.Errorf("central moved: name %q card %+v; want the name kept and the answer dropped", b.Name, b.Card)
	}

	// Tips moved: neither applies.
	other := mk(contracts.AnswerYes)
	other.TipsHash = contracts.TipsHash(map[string]string{"diverged": "x"})
	k.in.Checks = []contracts.FootprintBagCheck{other}
	if b := bagKey(t, k.plan(3*day), "diverged"); b.Name != "" || !b.Card.NeedsCheck || b.Card.Answer != "" {
		t.Errorf("tips moved: cache applied: %q %+v", b.Name, b.Card)
	}
}
