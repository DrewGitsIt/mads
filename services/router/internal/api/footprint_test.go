package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/footprint"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// fakeFootprint stands in for pkg/footprint: Scan returns repos (blocking
// on gate when set), ScanRepo returns rescanned[repo] (else the repo from
// repos), and every call is recorded.
type fakeFootprint struct {
	mu        sync.Mutex
	repos     []contracts.FootprintRepo
	rescanned map[string]contracts.FootprintRepo
	gate      chan struct{} // Scan waits on it when non-nil
	started   chan struct{} // Scan signals each start when non-nil
	fetchErr  map[string]error

	scans      int
	fetched    []string
	lastIn     footprint.Inputs
	scanRepos  []string
	planRepos  []contracts.FootprintRepo
	execReq    contracts.FootprintCleanupRequest
	execOpts   footprint.ExecOptions
	cmpArgs    []string
	restoreErr error
	restored   []string
	swept      chan []string
}

func (f *fakeFootprint) Scan(_ context.Context, in footprint.Inputs) contracts.Footprint {
	f.mu.Lock()
	f.scans++
	f.lastIn = in
	gate, started := f.gate, f.started
	repos := append([]contracts.FootprintRepo(nil), f.repos...)
	f.mu.Unlock()
	if started != nil {
		started <- struct{}{}
	}
	if gate != nil {
		<-gate
	}
	return contracts.Footprint{Repos: repos, Totals: f.Totals(repos), ScannedAt: time.Now().UTC()}
}

func (f *fakeFootprint) ScanRepo(_ context.Context, repo string, in footprint.Inputs) contracts.FootprintRepo {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.scanRepos = append(f.scanRepos, repo)
	f.lastIn = in
	if r, ok := f.rescanned[repo]; ok {
		return r
	}
	for _, r := range f.repos {
		if r.Path == repo {
			return r
		}
	}
	return contracts.FootprintRepo{Path: repo, Error: "unknown"}
}

func (f *fakeFootprint) ResolveRepos(_ context.Context, _ []string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, r := range f.repos {
		out = append(out, r.Path)
	}
	return out
}

func (f *fakeFootprint) Fetch(_ context.Context, repo string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fetched = append(f.fetched, repo)
	return f.fetchErr[repo]
}

// Totals counts items per safety (bytes from folders), enough to see a
// recompute.
func (f *fakeFootprint) Totals(repos []contracts.FootprintRepo) contracts.FootprintTotals {
	var t contracts.FootprintTotals
	for _, r := range repos {
		for _, it := range r.Items {
			var tot *contracts.FootprintTotal
			switch it.Safety {
			case contracts.SafetySafe:
				tot = &t.Safe
			case contracts.SafetyReview:
				tot = &t.Review
			case contracts.SafetyKeep:
				tot = &t.Keep
			default:
				tot = &t.Checkout
			}
			tot.Items++
			if it.Folder != nil {
				tot.Folders++
				tot.Bytes += it.Folder.Bytes
			}
		}
	}
	return t
}

func (f *fakeFootprint) Plan(_ context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest) contracts.FootprintCleanupPlan {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.planRepos = repos
	return contracts.FootprintCleanupPlan{Mode: req.Mode, Repos: len(repos), Branches: len(req.Items)}
}

func (f *fakeFootprint) Execute(_ context.Context, repos []contracts.FootprintRepo, req contracts.FootprintCleanupRequest, opts footprint.ExecOptions) contracts.FootprintCleanupResult {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.planRepos, f.execReq, f.execOpts = repos, req, opts
	var res contracts.FootprintCleanupResult
	for _, id := range req.Items {
		res.Done = append(res.Done, contracts.FootprintCleanupStep{ID: id})
	}
	return res
}

func (f *fakeFootprint) Compare(_ context.Context, repo, central, a, b string) (contracts.FootprintCompare, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.cmpArgs = []string{repo, central, a, b}
	return contracts.FootprintCompare{A: a, B: b, OnlyA: 2, OnlyB: 1, Shared: 3}, nil
}

func (f *fakeFootprint) ListArchive(_ context.Context, repos []string) []contracts.FootprintArchived {
	var out []contracts.FootprintArchived
	for _, r := range repos {
		out = append(out, contracts.FootprintArchived{Repo: r, Branch: "old", Ref: contracts.FootprintArchivePrefix + "2026-11-01/old"})
	}
	return out
}

func (f *fakeFootprint) Restore(_ context.Context, repo, ref string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.restoreErr != nil {
		return "", f.restoreErr
	}
	f.restored = append(f.restored, repo+" "+ref)
	return ref[strings.LastIndex(ref, "/")+1:], nil
}

func (f *fakeFootprint) SweepArchive(_ context.Context, repos []string, _ time.Time) (int, error) {
	if f.swept != nil {
		f.swept <- repos
	}
	return 1, nil
}

func (f *fakeFootprint) get(fn func(f *fakeFootprint)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

const fpRepo = "/repos/mads"

func fpItem(branch, safety string, bytes int64) contracts.FootprintItem {
	it := contracts.FootprintItem{ID: fpRepo + "#" + branch, Branch: branch, Safety: safety}
	if bytes > 0 {
		it.Folder = &contracts.FootprintFolder{Path: "/wt/" + branch, Bytes: bytes}
	}
	return it
}

func newFakeFootprint() *fakeFootprint {
	return &fakeFootprint{repos: []contracts.FootprintRepo{
		{
			Path: fpRepo, Name: "mads", Central: contracts.FootprintCentral{Ref: "origin/main", Local: "main", Source: contracts.CentralOriginHead},
			Items: []contracts.FootprintItem{
				fpItem("main-work", contracts.SafetyCheckout, 100),
				fpItem("old#1", contracts.SafetySafe, 40),
				fpItem("ios-port", contracts.SafetyKeep, 10),
			},
		},
		{Path: "/repos/goose", Name: "goose", Central: contracts.FootprintCentral{Ref: "main", Local: "main", Source: contracts.CentralLocalOnly}, Items: []contracts.FootprintItem{}},
	}}
}

type fpEnv struct {
	srv  *httptest.Server
	data *dataclient.Client
	fake *fakeFootprint
	fp   *api.Footprint
	home string
	base string
}

func newFootprintEnv(t *testing.T, fake *fakeFootprint, home string) fpEnv {
	t.Helper()
	base := datatest.Start(t)
	return newFootprintEnvOn(t, base, fake, home)
}

func newFootprintEnvOn(t *testing.T, base string, fake *fakeFootprint, home string) fpEnv {
	t.Helper()
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	fp := api.NewFootprint(api.FootprintOptions{Data: data, Sup: sup, MadsHome: home, Backend: fake, SweepDelay: 10 * time.Millisecond})
	t.Cleanup(fp.Close)
	opts := testOptions(t, data, sup)
	opts.Footprint = fp
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	return fpEnv{srv: srv, data: data, fake: fake, fp: fp, home: home, base: base}
}

func (e fpEnv) get(t *testing.T) contracts.Footprint {
	t.Helper()
	resp, err := http.Get(e.srv.URL + "/footprint") //nolint:gosec,noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET /footprint = %d", resp.StatusCode)
	}
	return decodeJSON[contracts.Footprint](t, resp)
}

// waitIdle polls GET /footprint until no refresh is running.
func (e fpEnv) waitIdle(t *testing.T) contracts.Footprint {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		snap := e.get(t)
		if !snap.Scanning {
			return snap
		}
		if time.Now().After(deadline) {
			t.Fatal("footprint still scanning after 10s")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (e fpEnv) updatedEvents(t *testing.T) []contracts.Envelope {
	t.Helper()
	evs, err := e.data.Events(context.Background(), 0, "", []string{string(contracts.FootprintUpdated)})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

// scanned runs the first scan to completion.
func (e fpEnv) scanned(t *testing.T) contracts.Footprint {
	t.Helper()
	e.get(t)
	return e.waitIdle(t)
}

func TestFootprintFirstGetScansAndPersists(t *testing.T) {
	home := t.TempDir()
	fake := newFakeFootprint()
	fake.gate = make(chan struct{})
	e := newFootprintEnv(t, fake, home)

	first := e.get(t)
	if !first.Scanning || first.Repos == nil || len(first.Repos) != 0 {
		t.Fatalf("first GET = scanning %v, repos %#v; want scanning with empty repos", first.Scanning, first.Repos)
	}
	close(fake.gate)
	snap := e.waitIdle(t)
	if len(snap.Repos) != 2 || snap.ScannedAt.IsZero() || snap.Totals.Safe.Items != 1 {
		t.Fatalf("snapshot = %+v", snap)
	}

	evs := e.updatedEvents(t)
	if len(evs) != 1 || evs[0].SessionID != "" || evs[0].Actor != "router" {
		t.Fatalf("footprint.updated events = %+v, want one system-level router event", evs)
	}
	var p contracts.FootprintUpdatedPayload
	if err := json.Unmarshal(evs[0].Payload, &p); err != nil || !p.ScannedAt.Equal(snap.ScannedAt) {
		t.Errorf("payload = %s (%v), want scanned_at %v", evs[0].Payload, err, snap.ScannedAt)
	}

	if _, err := os.Stat(filepath.Join(home, "footprint.json")); err != nil {
		t.Fatalf("snapshot not persisted: %v", err)
	}

	// A new Router over the same MADS_HOME answers from the file, no scan.
	fresh := newFakeFootprint()
	e2 := newFootprintEnvOn(t, e.base, fresh, home)
	got := e2.get(t)
	if got.Scanning || len(got.Repos) != 2 || !got.ScannedAt.Equal(snap.ScannedAt) {
		t.Fatalf("after restart = scanning %v, %d repos, at %v; want the persisted snapshot", got.Scanning, len(got.Repos), got.ScannedAt)
	}
	fresh.get(func(f *fakeFootprint) {
		if f.scans != 0 {
			t.Errorf("restart scanned %d times, want 0", f.scans)
		}
	})
}

func TestFootprintRefreshCoalesces(t *testing.T) {
	fake := newFakeFootprint()
	e := newFootprintEnv(t, fake, "")
	e.scanned(t)

	fake.get(func(f *fakeFootprint) {
		f.gate = make(chan struct{})
		f.started = make(chan struct{}, 8)
		f.scans = 0
	})
	refresh := func(fetch bool) {
		t.Helper()
		resp := postJSON(t, e.srv.URL+"/footprint/refresh", map[string]bool{"fetch": fetch})
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("refresh = %d, want 202", resp.StatusCode)
		}
	}
	refresh(false)
	<-fake.started
	refresh(false) // joins the running one
	refresh(true)  // wants a fetch the running one doesn't do: one more run
	refresh(true)  // already queued
	if !e.get(t).Scanning {
		t.Error("snapshot not scanning during a refresh")
	}
	fake.gate <- struct{}{}
	<-fake.started
	fake.gate <- struct{}{}
	e.waitIdle(t)
	fake.get(func(f *fakeFootprint) {
		if f.scans != 2 {
			t.Errorf("scans = %d, want 2 (one, plus one fetching re-run)", f.scans)
		}
		if len(f.fetched) != 2 {
			t.Errorf("fetched = %v, want each repo once", f.fetched)
		}
	})
	if n := len(e.updatedEvents(t)); n != 3 {
		t.Errorf("footprint.updated events = %d, want 3 (first scan + 2 runs)", n)
	}
}

func TestFootprintRefreshRecordsFetchErrors(t *testing.T) {
	fake := newFakeFootprint()
	fake.fetchErr = map[string]error{"/repos/goose": errors.New("could not resolve host")}
	e := newFootprintEnv(t, fake, "")
	e.scanned(t)

	resp := postJSON(t, e.srv.URL+"/footprint/refresh", map[string]bool{"fetch": true})
	_ = resp.Body.Close()
	snap := e.waitIdle(t)
	var goose contracts.FootprintRepo
	for _, r := range snap.Repos {
		if r.Path == "/repos/goose" {
			goose = r
		}
	}
	if goose.Central.FetchError != "could not resolve host" {
		t.Errorf("goose fetch error = %q", goose.Central.FetchError)
	}
	if len(snap.Notes) != 1 || !strings.Contains(snap.Notes[0], "fetch failed for goose") {
		t.Errorf("notes = %q", snap.Notes)
	}

	// A later refresh without a fetch keeps the last fetch's outcome.
	resp = postJSON(t, e.srv.URL+"/footprint/refresh", map[string]bool{"fetch": false})
	_ = resp.Body.Close()
	snap = e.waitIdle(t)
	for _, r := range snap.Repos {
		if r.Path == "/repos/goose" && r.Central.FetchError == "" {
			t.Error("a no-fetch refresh dropped the last fetch error")
		}
	}
}

func TestFootprintInputsFromDataService(t *testing.T) {
	fake := newFakeFootprint()
	e := newFootprintEnv(t, fake, "/mads-home")
	ctx := context.Background()
	wsRepo, sessDir := t.TempDir(), t.TempDir()
	ws := &contracts.Workspace{Name: "ws", Repos: []contracts.WorkspaceRepo{{Path: wsRepo, Primary: true}}}
	if err := e.data.CreateWorkspace(ctx, ws); err != nil {
		t.Fatal(err)
	}
	sess := &contracts.Session{Name: "worker", Provider: "fake", Dir: sessDir}
	if err := e.data.CreateSession(ctx, sess); err != nil {
		t.Fatal(err)
	}
	e.scanned(t)
	fake.get(func(f *fakeFootprint) {
		in := f.lastIn
		if !contains(in.Repos, wsRepo) || !contains(in.Repos, sessDir) {
			t.Errorf("inputs repos = %v, want the workspace repo and the session dir", in.Repos)
		}
		if in.MadsHome != "/mads-home" || in.Landed != nil {
			t.Errorf("madshome %q landed %v", in.MadsHome, in.Landed)
		}
		var hint *footprint.SessionHint
		for i := range in.Sessions {
			if in.Sessions[i].ID == sess.ID {
				hint = &in.Sessions[i]
			}
		}
		if hint == nil || hint.Name != "worker" || !hint.Active || !contains(hint.Dirs, sessDir) {
			t.Errorf("session hint = %+v", hint)
		}
	})
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestFootprintCompare(t *testing.T) {
	fake := newFakeFootprint()
	e := newFootprintEnv(t, fake, "")
	e.scanned(t)
	get := func(q url.Values) *http.Response {
		resp, err := http.Get(e.srv.URL + "/footprint/compare?" + q.Encode()) //nolint:gosec,noctx // local httptest server
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	for name, q := range map[string]url.Values{
		"missing b":      {"repo": {fpRepo}, "a": {"old#1"}},
		"unknown repo":   {"repo": {"/etc"}, "a": {"old#1"}, "b": {"ios-port"}},
		"unknown branch": {"repo": {fpRepo}, "a": {"old#1"}, "b": {"nope"}},
	} {
		resp := get(q)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, resp.StatusCode)
		}
	}
	resp := get(url.Values{"repo": {fpRepo}, "a": {"old#1"}, "b": {"ios-port"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("compare = %d", resp.StatusCode)
	}
	cmp := decodeJSON[contracts.FootprintCompare](t, resp)
	if cmp.OnlyA != 2 || cmp.A != "old#1" {
		t.Errorf("compare = %+v", cmp)
	}
	fake.get(func(f *fakeFootprint) {
		if strings.Join(f.cmpArgs, " ") != fpRepo+" origin/main old#1 ios-port" {
			t.Errorf("compare args = %v, want the repo's central ref", f.cmpArgs)
		}
	})
}

func TestFootprintCleanupValidation(t *testing.T) {
	e := newFootprintEnv(t, newFakeFootprint(), "")
	e.scanned(t)
	for _, path := range []string{"/footprint/cleanup/plan", "/footprint/cleanup"} {
		for name, req := range map[string]contracts.FootprintCleanupRequest{
			"bad mode":     {Mode: "shred", Items: []string{fpRepo + "#old#1"}},
			"no items":     {Mode: contracts.CleanupRemove},
			"unknown repo": {Mode: contracts.CleanupRemove, Items: []string{"/etc#passwd"}},
			"bare repo id": {Mode: contracts.CleanupRemove, Items: []string{fpRepo + "#"}},
		} {
			resp := postJSON(t, e.srv.URL+path, req)
			_ = resp.Body.Close()
			if resp.StatusCode != http.StatusBadRequest {
				t.Errorf("%s %s: status %d, want 400", path, name, resp.StatusCode)
			}
		}
	}
	e.fake.get(func(f *fakeFootprint) {
		if len(f.scanRepos) != 0 {
			t.Errorf("rejected requests scanned %v", f.scanRepos)
		}
	})
}

func TestFootprintCleanupPlanUsesFreshScan(t *testing.T) {
	fake := newFakeFootprint()
	e := newFootprintEnv(t, fake, "")
	e.scanned(t)
	resp := postJSON(t, e.srv.URL+"/footprint/cleanup/plan", contracts.FootprintCleanupRequest{Mode: contracts.CleanupRemove, Items: []string{fpRepo + "#old#1"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("plan = %d", resp.StatusCode)
	}
	plan := decodeJSON[contracts.FootprintCleanupPlan](t, resp)
	if plan.Mode != contracts.CleanupRemove || plan.Repos != 1 || plan.Actions == nil || plan.Skipped == nil {
		t.Errorf("plan = %+v", plan)
	}
	fake.get(func(f *fakeFootprint) {
		if len(f.scanRepos) != 1 || f.scanRepos[0] != fpRepo || len(f.planRepos) != 1 {
			t.Errorf("rescanned %v, planned over %d repos; want a fresh scan of %s only", f.scanRepos, len(f.planRepos), fpRepo)
		}
	})
	if n := len(e.updatedEvents(t)); n != 1 {
		t.Errorf("a plan emitted events: %d footprint.updated, want just the first scan's", n)
	}
}

func TestFootprintCleanupExecutesRescansAndEmits(t *testing.T) {
	fake := newFakeFootprint()
	e := newFootprintEnv(t, fake, t.TempDir())
	before := e.scanned(t)
	ctx := context.Background()

	liveDir, idleDir := t.TempDir(), t.TempDir()
	live := &contracts.Session{Name: "live", Provider: "fake", Dir: liveDir}
	if err := e.data.CreateSession(ctx, live); err != nil {
		t.Fatal(err)
	}
	idle := &contracts.Session{Name: "idle", Provider: "fake", Dir: idleDir}
	if err := e.data.CreateSession(ctx, idle); err != nil {
		t.Fatal(err)
	}
	if err := e.data.SetSessionActivity(ctx, idle.ID, contracts.SessionInactive); err != nil {
		t.Fatal(err)
	}

	// After the cleanup, the repo's rescan no longer has old#1.
	after := fake.repos[0]
	after.Items = []contracts.FootprintItem{after.Items[0], after.Items[2]}
	fake.get(func(f *fakeFootprint) { f.rescanned = map[string]contracts.FootprintRepo{fpRepo: after} })

	resp := postJSON(t, e.srv.URL+"/footprint/cleanup", contracts.FootprintCleanupRequest{Mode: contracts.CleanupRemove, Items: []string{fpRepo + "#old#1"}})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("cleanup = %d", resp.StatusCode)
	}
	res := decodeJSON[contracts.FootprintCleanupResult](t, resp)
	if len(res.Done) != 1 || res.Skipped == nil {
		t.Errorf("result = %+v", res)
	}

	fake.get(func(f *fakeFootprint) {
		if f.execReq.Items[0] != fpRepo+"#old#1" || f.execOpts.LiveFolder == nil {
			t.Fatalf("execute got %+v / %+v", f.execReq, f.execOpts)
		}
		lf := f.execOpts.LiveFolder
		if !lf(liveDir) {
			t.Error("an active session's dir is not live")
		}
		if !lf(filepath.Dir(liveDir)) {
			t.Error("a folder holding an active session's dir is not live")
		}
		if lf(idleDir) {
			t.Error("an inactive session's dir is live")
		}
		if lf(t.TempDir()) {
			t.Error("an unrelated folder is live")
		}
	})

	snap := e.get(t)
	if len(snap.Repos[0].Items) != 2 || snap.Totals.Safe.Items != 0 || before.Totals.Safe.Items != 1 {
		t.Errorf("snapshot after cleanup: %d items, totals %+v; want old#1 gone and totals recomputed", len(snap.Repos[0].Items), snap.Totals)
	}
	if !snap.ScannedAt.After(before.ScannedAt) {
		t.Errorf("scanned_at %v not after %v", snap.ScannedAt, before.ScannedAt)
	}
	if n := len(e.updatedEvents(t)); n != 2 {
		t.Errorf("footprint.updated events = %d, want 2 (scan + cleanup)", n)
	}
}

func TestFootprintArchiveAndRestore(t *testing.T) {
	fake := newFakeFootprint()
	e := newFootprintEnv(t, fake, "")
	e.scanned(t)

	resp, err := http.Get(e.srv.URL + "/footprint/archive") //nolint:gosec,noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	list := decodeJSON[[]contracts.FootprintArchived](t, resp)
	if len(list) != 2 {
		t.Errorf("archive = %+v, want one per snapshot repo", list)
	}

	ref := contracts.FootprintArchivePrefix + "2026-11-01/old"
	for name, body := range map[string]map[string]string{
		"unknown repo": {"repo": "/etc", "ref": ref},
		"no repo":      {"ref": ref},
		"bad ref":      {"repo": fpRepo, "ref": "refs/heads/main"},
	} {
		resp := postJSON(t, e.srv.URL+"/footprint/archive/restore", body)
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, resp.StatusCode)
		}
	}

	resp = postJSON(t, e.srv.URL+"/footprint/archive/restore", map[string]string{"repo": fpRepo, "ref": ref})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("restore = %d", resp.StatusCode)
	}
	if got := decodeJSON[map[string]string](t, resp); got["branch"] != "old" {
		t.Errorf("restore = %v", got)
	}
	if n := len(e.updatedEvents(t)); n != 2 {
		t.Errorf("footprint.updated events = %d, want 2 (scan + restore's rescan)", n)
	}

	fake.get(func(f *fakeFootprint) { f.restoreErr = errors.New("branch old already exists") })
	resp = postJSON(t, e.srv.URL+"/footprint/archive/restore", map[string]string{"repo": fpRepo, "ref": ref})
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusConflict {
		t.Errorf("refused restore = %d, want 409", resp.StatusCode)
	}
}

func TestFootprintRetentionSweep(t *testing.T) {
	fake := newFakeFootprint()
	fake.swept = make(chan []string, 4)
	e := newFootprintEnv(t, fake, "")
	e.scanned(t)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { e.fp.RunRetention(ctx); close(done) }()
	select {
	case repos := <-fake.swept:
		if len(repos) != 2 {
			t.Errorf("swept %v, want the snapshot's repos", repos)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no sweep after the boot delay")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("RunRetention didn't stop with its context")
	}
}
