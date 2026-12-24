package contracts_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/golden"
)

// samplePlan has one bag of every tier and card kind: a stacked t2, a t1, an
// in_main card, a still_going card whose session expired, a nobody_claims
// card, and an absent bag.
func samplePlan() contracts.FootprintPlan {
	const repo = "/Users/me/repo/mads"
	sha := func(c string) string {
		s := ""
		for i := 0; i < 40; i++ {
			s += c
		}
		return s
	}
	owner := contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: "s-remote", SessionName: "Remote mads access research"}
	return contracts.FootprintPlan{
		ScannedAt: fpNow,
		Notes:     []string{"mads is a shallow clone: verdicts beyond ancestry are unreliable until it's unshallowed"},
		Bags: []contracts.FootprintBag{
			{
				Key: "peer-lanes", Repo: repo,
				Members: []string{repo + "#peer-lanes", repo + "#peer-lanes-a", repo + "#peer-lanes-b"},
				Owner:   owner, Bytes: 640_000_000,
				Tips:           map[string]string{"peer-lanes": sha("a"), "peer-lanes-a": sha("b"), "peer-lanes-b": sha("c")},
				UntouchedSince: fpNow.Add(-9 * 24 * time.Hour),
				Tier:           contracts.TierT2, Action: contracts.CleanupRemove,
			},
			{
				Key: "t1:/Users/me/.mads/session-worktrees/s-remote", Repo: repo,
				Members: []string{repo + "#mads/session/s-remote"},
				Owner:   owner, Bytes: 410_000_000,
				Tips:           map[string]string{"mads/session/s-remote": sha("d")},
				UntouchedSince: fpNow.Add(-8 * 24 * time.Hour),
				Tier:           contracts.TierT1, Action: contracts.CleanupClearRebuildables,
			},
			{
				Key: "synth-stream", Repo: repo,
				Members:        []string{repo + "#synth-stream", repo + "#synth-1"},
				Owner:          contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: "s-synth", SessionName: "Synthesis"},
				Bytes:          120_000_000,
				Tips:           map[string]string{"synth-stream": sha("e"), "synth-1": sha("f")},
				UntouchedSince: fpNow.Add(-24 * 24 * time.Hour),
				Tier:           contracts.TierCard,
				Card:           &contracts.FootprintCard{Kind: contracts.CardInMain, NeedsCheck: true, Primary: contracts.PrimaryKeep, Ask: contracts.FootprintAsk{Available: true}},
				Warnings:       []string{"2 uncommitted changes: Clean up discards them"},
			},
			{
				Key: "ios-port", Repo: repo,
				Members:        []string{repo + "#ios-port"},
				Owner:          contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: "s-ios", SessionName: "iOS port"},
				Bytes:          210_000_000,
				Tips:           map[string]string{"ios-port": sha("1")},
				UntouchedSince: fpNow.Add(-24 * 24 * time.Hour),
				Tier:           contracts.TierCard,
				Card: &contracts.FootprintCard{
					Kind: contracts.CardStillGoing, Primary: contracts.PrimaryKeep,
					Evidence: "Not in main, untouched 24 days. iOS port is asleep.",
					Ask:      contracts.FootprintAsk{Reason: "Its conversation expired Nov 17"},
				},
			},
			{
				Key: "mads-bgreveal", Repo: repo,
				Members:        []string{repo + "#mads-bgreveal"},
				Owner:          contracts.FootprintOwner{Kind: contracts.OwnerUnknown},
				Bytes:          88_000_000,
				Tips:           map[string]string{"mads-bgreveal": sha("2")},
				UntouchedSince: fpNow.Add(-25 * 24 * time.Hour),
				Tier:           contracts.TierCard,
				Card: &contracts.FootprintCard{
					Kind: contracts.CardNobodyClaims, Primary: contracts.PrimaryKeep,
					Evidence: "Not in main, untouched 25 days. No session made it.",
					Ask:      contracts.FootprintAsk{Reason: "No session made this"},
				},
			},
			{
				Key: "footprint", Repo: repo,
				Members: []string{repo + "#footprint"},
				Owner:   contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: "s-fp", SessionName: "Footprint", Active: true},
				Tips:    map[string]string{"footprint": sha("3")},
				Tier:    contracts.TierAbsent, AbsentReason: "Footprint is running",
			},
		},
	}
}

func TestFootprintPlanProducerMatchesGolden(t *testing.T) {
	got, err := json.MarshalIndent(samplePlan(), "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	golden.Assert(t, "footprint_plan_bags.json", append(got, '\n'))
}

func TestFootprintPlanConsumerParsesGolden(t *testing.T) {
	var got contracts.FootprintPlan
	if err := json.Unmarshal(golden.Read(t, "footprint_plan_bags.json"), &got); err != nil {
		t.Fatalf("consumer failed to parse golden: %v", err)
	}
	if compact(t, mustMarshal(t, got)) != compact(t, mustMarshal(t, samplePlan())) {
		t.Errorf("parsed plan differs:\n got %+v\nwant %+v", got, samplePlan())
	}
	for _, b := range got.Bags {
		if (b.Tier == contracts.TierCard) != (b.Card != nil) {
			t.Errorf("bag %s: tier %q with card %v", b.Key, b.Tier, b.Card)
		}
		if (b.Tier == contracts.TierAbsent) != (b.AbsentReason != "") {
			t.Errorf("bag %s: tier %q with reason %q", b.Key, b.Tier, b.AbsentReason)
		}
	}
}
