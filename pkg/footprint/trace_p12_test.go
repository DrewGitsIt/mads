package footprint

import (
	"testing"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// shipped makes branch with one commit and merges it into main (pushed), so
// it is in main. It returns the branch tip.
func (k *planKit) shipped(branch string) string {
	k.t.Helper()
	gitT(k.t, k.repo, "checkout", "-q", "-b", branch, "main")
	tip := commitT(k.t, k.repo, branch+".txt", branch+"\n", branch)
	gitT(k.t, k.repo, "checkout", "-q", "main")
	gitT(k.t, k.repo, "merge", "-q", "--ff-only", branch)
	gitT(k.t, k.repo, "push", "-q", "origin", "main")
	return tip
}

func (k *planKit) commitOwner(tip, id, name string) {
	if k.in.CommitOwners == nil {
		k.in.CommitOwners = map[string]CommitOwner{}
	}
	k.in.CommitOwners[tip] = CommitOwner{SessionID: id, SessionName: name}
}

func TestPlanUntracedInMainIsNobodyClaims(t *testing.T) {
	k := newPlanKit(t)
	k.raw = true
	k.shipped("loose")
	b := bagKey(t, k.plan(2*day), "loose")
	wantTier(t, b, contracts.TierCard)
	c := b.Card
	if c.Kind != contracts.CardNobodyClaims || !c.InMain || c.Primary != contracts.PrimaryCleanUp || c.NeedsCheck {
		t.Errorf("card = %+v", c)
	}
	if c.Ask.Available || c.Ask.Reason != "No session made this" {
		t.Errorf("ask = %+v", c.Ask)
	}
	if b.Tier == contracts.TierT2 || b.Action != "" {
		t.Errorf("untraced work must never be removed passively: %+v", b)
	}
	// No 14-day wait: it is a card at 2 days and still one at 40.
	wantTier(t, bagKey(t, k.plan(40*day), "loose"), contracts.TierCard)
}

func TestPlanTracedInMainIsT2(t *testing.T) {
	k := newPlanKit(t)
	k.raw = true
	tip := k.shipped("made")
	k.commitOwner(tip, "s1", "Made by")
	b := bagKey(t, k.plan(2*day), "made")
	wantTier(t, b, contracts.TierT2)
	if b.Owner.SessionID != "s1" || b.Owner.TracedBy != contracts.TracedCommit {
		t.Errorf("owner = %+v", b.Owner)
	}
}

func TestPlanBookmarkIsNeverT2(t *testing.T) {
	k := newPlanKit(t)
	k.raw = true
	// A branch made at main's tip and never committed to, then main moves on.
	tip := gitT(t, k.repo, "rev-parse", "main")
	gitT(t, k.repo, "branch", "bookmark", "main")
	commitT(t, k.repo, "later.txt", "x\n", "main moves")
	gitT(t, k.repo, "branch", worktreeAgent, "main")
	commitT(t, k.repo, "later2.txt", "x\n", "main moves again")
	gitT(t, k.repo, "push", "-q", "origin", "main")
	// Its tip is recorded under a session: the session made main's commit,
	// not the bookmark.
	k.commitOwner(tip, "s1", "Main committer")
	p := k.plan(2 * day)

	bm := bagKey(t, p, "bookmark")
	wantTier(t, bm, contracts.TierCard)
	if bm.Card.Kind != contracts.CardNobodyClaims || !bm.Card.InMain || bm.Card.Primary != contracts.PrimaryCleanUp {
		t.Errorf("bookmark card = %+v", bm.Card)
	}
	if bm.Owner.SessionID != "" || bm.Owner.TracedBy != "" {
		t.Errorf("bookmark owner = %+v, want nobody", bm.Owner)
	}
	// A harness-named pointer is traced by its name: t2.
	h := bagKey(t, p, worktreeAgent)
	wantTier(t, h, contracts.TierT2)
	if h.Owner.Kind != contracts.OwnerSubagent || h.Owner.TracedBy != contracts.TracedHarnessName || h.Owner.SessionID != "" {
		t.Errorf("harness owner = %+v", h.Owner)
	}
}

const worktreeAgent = "worktree-agent-a4cd9635ce9643fcf"

func TestPlanUntracedNotInMainUnchanged(t *testing.T) {
	k := newPlanKit(t)
	k.raw = true
	gitT(t, k.repo, "checkout", "-q", "-b", "wip", "main")
	commitT(t, k.repo, "wip.txt", "x\n", "wip")
	gitT(t, k.repo, "checkout", "-q", "main")
	wantAbsent(t, bagKey(t, k.plan(5*day), "wip"), "not forgotten")
	b := bagKey(t, k.plan(20*day), "wip")
	wantTier(t, b, contracts.TierCard)
	if b.Card.Kind != contracts.CardNobodyClaims || b.Card.InMain || b.Card.Primary != contracts.PrimaryKeep {
		t.Errorf("card = %+v", b.Card)
	}
}

func TestPlanMixedStackWaitsForEveryMember(t *testing.T) {
	k := newPlanKit(t)
	k.raw = true
	gitT(t, k.repo, "checkout", "-q", "-b", "stk-a", "main")
	a := commitT(t, k.repo, "a.txt", "a\n", "a")
	gitT(t, k.repo, "checkout", "-q", "-b", "stk-b")
	commitT(t, k.repo, "b.txt", "b\n", "b")
	gitT(t, k.repo, "checkout", "-q", "main")
	gitT(t, k.repo, "merge", "-q", "--ff-only", "stk-b")
	gitT(t, k.repo, "push", "-q", "origin", "main")
	k.commitOwner(a, "s1", "A") // only the lower branch's tip is recorded
	wantTier(t, bagKey(t, k.plan(2*day), "stk-b"), contracts.TierCard)
}

func TestScanMarksBookmarks(t *testing.T) {
	k := newPlanKit(t)
	gitT(t, k.repo, "branch", "pointer", "main")
	gitT(t, k.repo, "checkout", "-q", "-b", "worked", "main")
	commitT(t, k.repo, "w.txt", "w\n", "w")
	gitT(t, k.repo, "checkout", "-q", "main")
	in := k.in
	in.Repos = []string{k.repo}
	snap := NewScanner().Scan(t.Context(), in)
	got := map[string]bool{}
	for _, it := range snap.Repos[0].Items {
		got[it.Branch] = it.Bookmark
	}
	if !got["pointer"] || got["worked"] {
		t.Errorf("bookmark flags = %v, want pointer only", got)
	}
}
