package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// expiredProvider is the fake provider that says every conversation expired.
type expiredProvider struct {
	provider.Provider
	at time.Time
}

func (p expiredProvider) CanResume(context.Context, string) (provider.ResumeState, error) {
	return provider.ResumeState{Status: provider.ResumeExpired, ExpiresAt: &p.at}, nil
}

func TestFootprintPlanRoute(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	planRoute(t, data)
}

// The Router's own data client carries the install token, so behind the
// local front door the plan still sees sessions and Keeps: no "couldn't"
// notes, and the Keep still suppresses its card.
func TestFootprintPlanRouteBehindFrontDoor(t *testing.T) {
	g := datatest.StartGuarded(t)
	data := dataclient.New(g.URL, "router", dataclient.WithToken(g.Token))
	plan := planRoute(t, data)
	for _, n := range plan.Notes {
		if strings.Contains(n, "couldn't") {
			t.Errorf("note %q: the Router's data client was refused", n)
		}
	}
}

func planRoute(t *testing.T, data *dataclient.Client) contracts.FootprintPlan {
	t.Helper()
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	expired := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	sha := strings.Repeat("a", 40)
	old := now.Add(-30 * 24 * time.Hour)

	fk := newFakeFootprint()
	ctx := context.Background()
	idle := &contracts.Session{Name: "Asleep", Provider: "fake", ProviderRef: "r1", Dir: t.TempDir()}
	if err := data.CreateSession(ctx, idle); err != nil {
		t.Fatal(err)
	}
	if err := data.SetSessionActivity(ctx, idle.ID, contracts.SessionInactive); err != nil {
		t.Fatal(err)
	}
	mk := func(branch, verdict string, owner contracts.FootprintOwner) contracts.FootprintItem {
		return contracts.FootprintItem{
			ID: fpRepo + "#" + branch, Branch: branch, Tip: sha, TipAt: old, MovedAt: old,
			Owner: owner, Verdict: contracts.FootprintVerdict{Kind: verdict}, Safety: contracts.SafetyKeep,
		}
	}
	fk.repos = []contracts.FootprintRepo{{
		Path: fpRepo, Name: "mads",
		Items: []contracts.FootprintItem{
			mk("landed", contracts.VerdictInMain, contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: idle.ID, SessionName: "Asleep", TracedBy: contracts.TracedCommit}),
			mk("untraced-in-main", contracts.VerdictInMain, contracts.FootprintOwner{Kind: contracts.OwnerNone}),
			mk("stale", contracts.VerdictNotInMain, contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: idle.ID, SessionName: "Asleep"}),
			mk("kept-by-me", contracts.VerdictNotInMain, contracts.FootprintOwner{Kind: contracts.OwnerNone}),
			mk("nobody", contracts.VerdictNotInMain, contracts.FootprintOwner{Kind: contracts.OwnerNone}),
		},
	}}
	if _, err := data.PutFootprintKeep(ctx, contracts.FootprintKeep{Repo: fpRepo, BagKey: "kept-by-me", Tips: map[string]string{"kept-by-me": sha}}); err != nil {
		t.Fatal(err)
	}

	reg := provider.NewRegistry()
	if err := reg.Register(expiredProvider{Provider: fake.New(), at: expired}); err != nil {
		t.Fatal(err)
	}
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	fp := api.NewFootprint(api.FootprintOptions{Data: data, Sup: sup, MadsHome: t.TempDir(), Backend: fk, Providers: reg, Now: func() time.Time { return now }})
	t.Cleanup(fp.Close)
	opts := testOptions(t, data, sup)
	opts.Footprint = fp
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	e := fpEnv{srv: srv, data: data, fake: fk, fp: fp}
	e.waitIdle(t)

	resp, err := http.Get(srv.URL + "/footprint/plan") //nolint:gosec,noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /footprint/plan = %d", resp.StatusCode)
	}
	plan := decodeJSON[contracts.FootprintPlan](t, resp)
	byKey := map[string]contracts.FootprintBag{}
	for _, b := range plan.Bags {
		byKey[b.Key] = b
	}
	if b := byKey["landed"]; b.Tier != contracts.TierT2 || b.Action != contracts.CleanupRemove {
		t.Errorf("landed = %+v", b)
	}
	// In main but nobody made it: asked about, never removed.
	if b := byKey["untraced-in-main"]; b.Tier != contracts.TierCard || b.Action != "" || b.Card.Kind != contracts.CardNobodyClaims || !b.Card.InMain || b.Card.Primary != contracts.PrimaryCleanUp {
		t.Errorf("untraced-in-main = %+v", b)
	}
	stale := byKey["stale"]
	if stale.Tier != contracts.TierCard || stale.Card.Kind != contracts.CardStillGoing {
		t.Fatalf("stale = %+v", stale)
	}
	if got := stale.Card.Ask; got.Available || got.Reason != "Its conversation expired Nov 17" {
		t.Errorf("stale ask = %+v, want the provider's expiry", got)
	}
	if b := byKey["kept-by-me"]; b.Tier != contracts.TierAbsent || b.AbsentReason != "kept by you" {
		t.Errorf("kept-by-me = %+v", b)
	}
	if b := byKey["nobody"]; b.Tier != contracts.TierCard || b.Card.Kind != contracts.CardNobodyClaims {
		t.Errorf("nobody = %+v", b)
	}
	return plan
}
