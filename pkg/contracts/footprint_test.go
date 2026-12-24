package contracts_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/golden"
)

var fpNow = time.Date(2026, 11, 9, 15, 0, 0, 0, time.UTC)

func fpTime(d time.Duration) *time.Time {
	t := fpNow.Add(d)
	return &t
}

// fpChecks is a full ladder with the given rung passing (and the rest na
// after it, fail before it); "" fails every rung.
func fpChecks(pass string, details map[string]string) []contracts.FootprintCheck {
	out := make([]contracts.FootprintCheck, 0, len(contracts.FootprintChecks))
	passed := false
	for _, id := range contracts.FootprintChecks {
		c := contracts.FootprintCheck{ID: id, Status: contracts.CheckFail, Detail: details[id]}
		switch {
		case passed:
			c.Status = contracts.CheckNA
		case id == pass:
			c.Status = contracts.CheckPass
			passed = true
		case id == contracts.CheckLanded:
			c.Status = contracts.CheckNA // input unavailable
		}
		out = append(out, c)
	}
	return out
}

// sampleFootprint is one repo of every interesting kind: a checkout, a safe
// session worktree, a branch kept by another, a diverged subagent folder
// from before a rewrite, an unlanded branch with uncommitted work, and a
// branch without a folder — plus a repo that couldn't be read.
func sampleFootprint() contracts.Footprint {
	const repo = "/Users/me/repo/mads"
	id := func(b string) string { return repo + "#" + b }
	return contracts.Footprint{
		ScannedAt: fpNow,
		Notes:     []string{"fetch failed for goose-trace: could not resolve host"},
		Totals: contracts.FootprintTotals{
			Safe:     contracts.FootprintTotal{Bytes: 412_000_000, Items: 2, Folders: 1},
			Review:   contracts.FootprintTotal{Bytes: 96_000_000, Items: 1, Folders: 1},
			Keep:     contracts.FootprintTotal{Bytes: 210_000_000, Items: 1, Folders: 1},
			Checkout: contracts.FootprintTotal{Bytes: 1_800_000_000, Items: 1, Folders: 1},
		},
		Repos: []contracts.FootprintRepo{
			{
				Path: repo,
				Name: "mads",
				Central: contracts.FootprintCentral{
					Ref: "origin/main", Local: "main", Source: contracts.CentralOriginHead,
					Ahead: 0, Behind: 3, FetchedAt: fpTime(-2 * time.Minute),
				},
				CheckedOut: "footprint",
				History: contracts.FootprintRepoHistory{
					MainStart:     fpNow.Add(-18 * 24 * time.Hour),
					BeforeRewrite: &contracts.FootprintSpan{Start: fpNow.Add(-120 * 24 * time.Hour), End: fpNow.Add(-18 * 24 * time.Hour)},
				},
				Items: []contracts.FootprintItem{
					{
						ID: id("footprint"), Branch: "footprint",
						Tip: "fb23e3630000000000000000000000000000beef", TipAt: fpNow.Add(-time.Hour), MovedAt: fpNow.Add(-time.Hour), Subject: "footprint: shared artifact and rebuildable rules",
						Folder:  &contracts.FootprintFolder{Path: repo, Primary: true, Bytes: 1_800_000_000, RebuildableBytes: 900_000_000, Dirty: 2},
						Owner:   contracts.FootprintOwner{Kind: contracts.OwnerUnknown},
						Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictNotInMain, Checks: fpChecks("", nil), Ahead: 2},
						Safety:  contracts.SafetyCheckout,
						Artifacts: []contracts.FootprintArtifact{
							{Path: "ui/test-results", Kind: contracts.ArtifactTestOutput, Bytes: 48_000_000},
							{Path: "router.log", Kind: contracts.ArtifactLog, Bytes: 1_200_000},
						},
						History: contracts.FootprintHistory{Host: contracts.HostCentral, ForkAt: fpNow.Add(-26 * time.Hour)},
					},
					{
						ID: id("mads/session/ses_a1"), Branch: "mads/session/ses_a1",
						Tip: "a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1a1", TipAt: fpNow.Add(-50 * time.Hour), MovedAt: fpNow.Add(-50 * time.Hour), Subject: "router: proxy changeset",
						Folder:  &contracts.FootprintFolder{Path: "/Users/me/.mads/session-worktrees/ses_a1", Bytes: 412_000_000, RebuildableBytes: 380_000_000, LastWriteAt: fpTime(-8 * 24 * time.Hour)},
						Owner:   contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: "ses_a1", SessionName: "Changeset proxy"},
						Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictEquivalent, Checks: fpChecks(contracts.CheckSquash, map[string]string{contracts.CheckAncestor: "not an ancestor of origin/main", contracts.CheckPatchID: "3 of 4 commits have no match in origin/main"}), Ahead: 4},
						Safety:  contracts.SafetySafe,
						History: contracts.FootprintHistory{Host: contracts.HostCentral, ForkAt: fpNow.Add(-60 * time.Hour), RejoinAt: fpTime(-40 * time.Hour)},
					},
					{
						ID: id("c1-acp-keys-wip"), Branch: "c1-acp-keys-wip",
						Tip: "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1", TipAt: fpNow.Add(-72 * time.Hour), MovedAt: fpNow.Add(-72 * time.Hour), Subject: "wip",
						Owner: contracts.FootprintOwner{Kind: contracts.OwnerNone},
						Verdict: contracts.FootprintVerdict{
							Kind: contracts.VerdictKept, Checks: fpChecks(contracts.CheckContained, map[string]string{contracts.CheckContained: "kept by c1-acp-keys"}),
							KeptBy: "c1-acp-keys", KeptByEnd: "c1-acp-keys", Ahead: 1,
						},
						Safety:  contracts.SafetySafe,
						History: contracts.FootprintHistory{Host: "c1-acp-keys", ForkAt: fpNow.Add(-80 * time.Hour), FastForward: true},
					},
					{
						ID: id("worktree-agent-7f3"), Branch: "worktree-agent-7f3",
						Tip: "7f37f37f37f37f37f37f37f37f37f37f37f37f3a", TipAt: fpNow.Add(-30 * 24 * time.Hour), MovedAt: fpNow.Add(-30 * 24 * time.Hour), Subject: "tests: playwright smoke",
						Folder:  &contracts.FootprintFolder{Path: repo + "/.claude/worktrees/agent-7f3", Bytes: 96_000_000, RebuildableBytes: -1},
						Owner:   contracts.FootprintOwner{Kind: contracts.OwnerSubagent, SessionID: "ses_b2", SessionName: "UI smoke", Active: false},
						Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictDiverged, Checks: fpChecks("", map[string]string{contracts.CheckPatchID: "no shared history: main was rewritten", contracts.CheckMergeTree: "conflicts in 2 files"}), Ahead: 9, Conflicts: []string{"ui/e2e/smoke.spec.ts", "Makefile"}},
						Safety:  contracts.SafetyReview,
						Reasons: []string{contracts.ReasonDiverged},
						History: contracts.FootprintHistory{Host: contracts.HostBeforeRewrite, ForkAt: fpNow.Add(-40 * 24 * time.Hour)},
					},
					{
						ID: id("ios-port"), Branch: "ios-port",
						Tip: "10510510510510510510510510510510510510a5", TipAt: fpNow.Add(-3 * time.Hour), MovedAt: fpNow.Add(-3 * time.Hour), Subject: "ios: tab bar",
						Folder:  &contracts.FootprintFolder{Path: "/Users/me/repo/mads-ios", Bytes: 210_000_000, RebuildableBytes: 150_000_000, Dirty: 7, Locked: true},
						Owner:   contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: "ses_c3", SessionName: "iOS port", Active: true},
						Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictNotInMain, Checks: fpChecks("", nil), Ahead: 31},
						Safety:  contracts.SafetyKeep,
						Reasons: []string{contracts.ReasonUncommitted, contracts.ReasonLocked, contracts.ReasonLiveSession, contracts.ReasonUnlanded},
						History: contracts.FootprintHistory{Host: contracts.HostCentral, ForkAt: fpNow.Add(-9 * 24 * time.Hour), SameAs: "ios-port-backup"},
					},
				},
			},
			{
				Path: "/Users/me/repo/old-clone", Name: "old-clone", Shallow: true,
				Central: contracts.FootprintCentral{Ref: "origin/main", Local: "main", Source: contracts.CentralOriginHead},
				Items: []contracts.FootprintItem{
					{
						ID: "/Users/me/repo/old-clone#fresh", Branch: "fresh",
						Tip: "f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0f0", TipAt: fpNow.Add(-5 * 24 * time.Hour), MovedAt: fpNow.Add(-time.Hour), Subject: "rebased",
						Owner:   contracts.FootprintOwner{Kind: contracts.OwnerNone},
						Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictUnknown, Checks: fpChecks("", map[string]string{contracts.CheckPatchID: "shallow clone", contracts.CheckSquash: "shallow clone", contracts.CheckMergeTree: "shallow clone"}), Ahead: 1},
						Safety:  contracts.SafetyKeep,
						Reasons: []string{contracts.ReasonShallow, contracts.ReasonTooNew},
						History: contracts.FootprintHistory{Host: contracts.HostCentral, ForkAt: fpNow.Add(-5 * 24 * time.Hour)},
					},
				},
			},
			{
				Path: "/Users/me/repo/goose-trace", Name: "goose-trace",
				Central: contracts.FootprintCentral{Ref: "main", Local: "main", Source: contracts.CentralGuessed, FetchError: "could not resolve host"},
				Items:   []contracts.FootprintItem{},
				Error:   "git: not a git repository",
			},
		},
	}
}

// sampleCleanupPlan is a remove of two safe items and one review item.
func sampleCleanupPlan() contracts.FootprintCleanupPlan {
	const repo = "/Users/me/repo/mads"
	return contracts.FootprintCleanupPlan{
		Mode: contracts.CleanupRemove,
		Actions: []contracts.FootprintCleanupStep{
			{ID: repo + "#mads/session/ses_a1", Repo: repo, Branch: "mads/session/ses_a1", Folder: "/Users/me/.mads/session-worktrees/ses_a1", Bytes: 412_000_000, ArchiveRef: "refs/mads/archive/2026-11-09/mads/session/ses_a1", Safety: contracts.SafetySafe},
			{ID: repo + "#c1-acp-keys-wip", Repo: repo, Branch: "c1-acp-keys-wip", ArchiveRef: "refs/mads/archive/2026-11-09/c1-acp-keys-wip", Safety: contracts.SafetySafe},
			{ID: repo + "#worktree-agent-7f3", Repo: repo, Branch: "worktree-agent-7f3", Folder: repo + "/.claude/worktrees/agent-7f3", Bytes: 96_000_000, ArchiveRef: "refs/mads/archive/2026-11-09/worktree-agent-7f3", Safety: contracts.SafetyReview},
		},
		Skipped:    []contracts.FootprintSkip{{ID: repo + "#ios-port", Reason: "a mads session is working in this folder"}},
		Bytes:      508_000_000,
		Folders:    2,
		Branches:   3,
		Discards:   9,
		Dependents: []contracts.FootprintDependent{{Keeper: "c1-acp-keys", Count: 1}},
		Repos:      1,
	}
}

func fpCases() map[string]any {
	return map[string]any{
		"footprint.json":              sampleFootprint(),
		"footprint_cleanup_plan.json": sampleCleanupPlan(),
	}
}

// Producer side: the Router serves these shapes, pinned.
func TestFootprintProducerMatchesGolden(t *testing.T) {
	for name, v := range fpCases() {
		t.Run(name, func(t *testing.T) {
			got, err := json.MarshalIndent(v, "", "  ")
			if err != nil {
				t.Fatal(err)
			}
			golden.Assert(t, name, append(got, '\n'))
		})
	}
}

// Consumer side: each golden parses back into the same value.
func TestFootprintConsumerParsesGolden(t *testing.T) {
	t.Run("footprint.json", func(t *testing.T) {
		var got contracts.Footprint
		if err := json.Unmarshal(golden.Read(t, "footprint.json"), &got); err != nil {
			t.Fatalf("consumer failed to parse golden: %v", err)
		}
		if compact(t, mustMarshal(t, got)) != compact(t, mustMarshal(t, sampleFootprint())) {
			t.Errorf("parsed footprint differs:\n got %+v\nwant %+v", got, sampleFootprint())
		}
		if len(got.Repos[0].Items[0].Verdict.Checks) != len(contracts.FootprintChecks) {
			t.Errorf("checks = %+v, want the full ladder", got.Repos[0].Items[0].Verdict.Checks)
		}
	})
	t.Run("footprint_cleanup_plan.json", func(t *testing.T) {
		var got contracts.FootprintCleanupPlan
		if err := json.Unmarshal(golden.Read(t, "footprint_cleanup_plan.json"), &got); err != nil {
			t.Fatalf("consumer failed to parse golden: %v", err)
		}
		if compact(t, mustMarshal(t, got)) != compact(t, mustMarshal(t, sampleCleanupPlan())) {
			t.Errorf("parsed plan differs:\n got %+v\nwant %+v", got, sampleCleanupPlan())
		}
	})
}

// The footprint.updated payload is {"scanned_at": RFC 3339}.
func TestFootprintUpdatedPayload(t *testing.T) {
	if !contracts.FootprintUpdated.Valid() {
		t.Fatal("footprint.updated is not registered")
	}
	got := compact(t, mustMarshal(t, contracts.FootprintUpdatedPayload{ScannedAt: fpNow}))
	if want := `{"scanned_at":"2026-11-09T15:00:00Z"}`; got != want {
		t.Errorf("payload = %s, want %s", got, want)
	}
}
