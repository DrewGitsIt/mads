package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// gatedChecker is a fake T3 job: it counts sweeps, can hold one open, and
// records the plan it was given.
type gatedChecker struct {
	mu      sync.Mutex
	runs    int
	running int
	maxRun  int
	plans   []contracts.FootprintPlan
	gate    chan struct{}
	started chan struct{}
}

func (g *gatedChecker) Run(_ context.Context, plan contracts.FootprintPlan, _ contracts.Footprint) (job.FootprintCheckResult, error) {
	g.mu.Lock()
	g.runs++
	g.running++
	g.maxRun = max(g.maxRun, g.running)
	g.plans = append(g.plans, plan)
	g.mu.Unlock()
	g.started <- struct{}{}
	<-g.gate
	g.mu.Lock()
	g.running--
	g.mu.Unlock()
	return job.FootprintCheckResult{}, nil
}

// A completed refresh starts the T3 job in the background: the refresh
// finishes (and announces) while the job is still running, a refresh during
// a sweep queues exactly one more, and two sweeps never overlap.
func TestFootprintRefreshKicksChecksInBackground(t *testing.T) {
	fk := newFakeFootprint()
	data := dataclient.New(datatest.Start(t), "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	gc := &gatedChecker{gate: make(chan struct{}), started: make(chan struct{}, 8)}
	fp := api.NewFootprint(api.FootprintOptions{Data: data, Sup: sup, Backend: fk, Checker: gc})
	t.Cleanup(fp.Close)
	opts := testOptions(t, data, sup)
	opts.Footprint = fp
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	e := fpEnv{srv: srv, data: data, fake: fk, fp: fp}

	fp.Refresh(false)
	select {
	case <-gc.started:
	case <-time.After(10 * time.Second):
		t.Fatal("the T3 job never started after a refresh")
	}
	// The refresh is done even though the sweep is held open.
	if snap := e.waitIdle(t); snap.Scanning {
		t.Fatal("refresh blocked on the T3 job")
	}
	fp.Refresh(false) // finishes during the sweep
	fp.Refresh(false)
	deadline := time.Now().Add(5 * time.Second)
	for len(e.updatedEvents(t)) < 3 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	gc.gate <- struct{}{} // first sweep ends
	select {
	case <-gc.started: // exactly one follow-up
	case <-time.After(10 * time.Second):
		t.Fatal("a refresh during a sweep must queue one more")
	}
	gc.gate <- struct{}{}
	time.Sleep(200 * time.Millisecond)
	gc.mu.Lock()
	defer gc.mu.Unlock()
	if gc.runs != 2 || gc.maxRun != 1 {
		t.Errorf("runs = %d, overlapping = %d; want 2 sweeps, never concurrent", gc.runs, gc.maxRun)
	}
	if len(gc.plans) == 0 || gc.plans[0].Bags == nil {
		t.Errorf("the sweep must be given the plan: %+v", gc.plans)
	}
}

// GET /footprint/plan applies the Data Service's cached checks: name, answer,
// evidence and primary button for an in_main card; a check made against
// another central tip keeps its name but not its answer.
func TestFootprintPlanAppliesCachedChecks(t *testing.T) {
	now := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	old := now.Add(-3 * 24 * time.Hour)
	sha, central := strings.Repeat("a", 40), strings.Repeat("c", 40)
	fk := newFakeFootprint()
	fk.repos = []contracts.FootprintRepo{{
		Path: fpRepo, Name: "mads", Central: contracts.FootprintCentral{Ref: "main", SHA: central},
		Items: []contracts.FootprintItem{{
			ID: fpRepo + "#diverged", Branch: "diverged", Tip: sha, TipAt: old, MovedAt: old,
			Owner: contracts.FootprintOwner{Kind: contracts.OwnerNone}, Verdict: contracts.FootprintVerdict{Kind: contracts.VerdictDiverged}, Safety: contracts.SafetyKeep,
		}},
	}}
	data := dataclient.New(datatest.Start(t), "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	fp := api.NewFootprint(api.FootprintOptions{Data: data, Sup: sup, Backend: fk, Now: func() time.Time { return now }})
	t.Cleanup(fp.Close)
	opts := testOptions(t, data, sup)
	opts.Footprint = fp
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	fpEnv{srv: srv, data: data, fake: fk, fp: fp}.waitIdle(t)

	plan := func() contracts.FootprintBag {
		t.Helper()
		resp, err := http.Get(srv.URL + "/footprint/plan") //nolint:gosec,noctx // local httptest server
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range decodeJSON[contracts.FootprintPlan](t, resp).Bags {
			if b.Key == "diverged" {
				return b
			}
		}
		t.Fatal("no diverged bag")
		return contracts.FootprintBag{}
	}
	if b := plan(); b.Name != "" || b.Card == nil || !b.Card.NeedsCheck {
		t.Fatalf("before any check: %+v %+v", b, b.Card)
	}
	put := func(centralSHA string) {
		t.Helper()
		_, err := data.PutFootprintCheck(context.Background(), contracts.FootprintBagCheck{
			Repo: fpRepo, BagKey: "diverged", TipsHash: contracts.TipsHash(map[string]string{"diverged": sha}), CentralSHA: centralSHA,
			Name: "Ask one question per card", Answer: contracts.AnswerPartly, Evidence: "Main has the question but not the answers.",
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	put(strings.Repeat("d", 40))
	if b := plan(); b.Name != "Ask one question per card" || !b.Card.NeedsCheck || b.Card.Answer != "" {
		t.Fatalf("another central tip: want the name kept and the answer ignored: %+v %+v", b, b.Card)
	}
	put(central)
	b := plan()
	if b.Name != "Ask one question per card" || b.Card.NeedsCheck || b.Card.Answer != contracts.AnswerPartly ||
		b.Card.Evidence != "Main has the question but not the answers." || b.Card.Primary != contracts.PrimaryKeep {
		t.Fatalf("cached check not applied: %+v %+v", b, b.Card)
	}
}
