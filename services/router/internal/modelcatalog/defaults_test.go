package modelcatalog

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// defaulterProvider adds phase 2 to fakeProvider.
type defaulterProvider struct {
	*fakeProvider
	dcalls atomic.Int32
	// dfn answers one EffortDefaults call; nil means {"a": "high"}.
	dfn func(call int, models []provider.Model) (map[string]string, error)
	// dblock, when non-nil, gates every EffortDefaults call.
	dblock chan struct{}
	// gate, when set, holds every Models call until closed; unlike
	// fakeProvider.block it may be swapped while calls run.
	gate atomic.Pointer[chan struct{}]
	// models answers phase 1 (behind gate); nil means a and b with levels.
	models func() []provider.Model
}

func (d *defaulterProvider) hold() chan struct{} {
	ch := make(chan struct{})
	d.gate.Store(&ch)
	return ch
}

func (d *defaulterProvider) EffortDefaults(ctx context.Context, models []provider.Model) (map[string]string, error) {
	n := int(d.dcalls.Add(1))
	if d.dblock != nil {
		select {
		case <-d.dblock:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	if d.dfn != nil {
		return d.dfn(n, models)
	}
	return map[string]string{"a": "high"}, nil
}

var levels = []provider.Effort{{ID: "low"}, {ID: "medium"}, {ID: "high"}}

func newDefaulter() *defaulterProvider {
	d := &defaulterProvider{}
	d.fakeProvider = &fakeProvider{name: "p", discovery: provider.Native, fn: func(ctx context.Context, _ int) ([]provider.Model, error) {
		if g := d.gate.Load(); g != nil {
			select {
			case <-*g:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
		if d.models != nil {
			return d.models(), nil
		}
		return []provider.Model{{ID: "a", Efforts: levels}, {ID: "b", Efforts: levels}}, nil
	}}
	return d
}

func newDefaulterCatalog(t *testing.T, p *defaulterProvider, opts Options) (*Catalog, *clock) {
	t.Helper()
	reg := provider.NewRegistry()
	if err := reg.Register(p); err != nil {
		t.Fatal(err)
	}
	cl := newClock()
	opts.Now = cl.Now
	opts.Logf = func(string, ...any) {}
	c := New(reg, opts)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		c.Wait(ctx)
	})
	return c, cl
}

func defaultOf(e Entry, id string) string {
	for _, m := range e.Models {
		if m.ID == id {
			return m.DefaultEffort
		}
	}
	return "<missing>"
}

// Phase 1 is served the moment it lands; phase 2 fills defaults in later.
func TestPhaseOneServedBeforePhaseTwo(t *testing.T) {
	p := newDefaulter()
	p.dblock = make(chan struct{})
	c, _ := newDefaulterCatalog(t, p, Options{})

	e := c.Get(context.Background(), "p")
	if e.State != StateReady || len(e.Models) != 2 || defaultOf(e, "a") != "" {
		t.Fatalf("Get = %+v, want ready models with no defaults yet", e)
	}
	waitFor(t, func() bool { return p.dcalls.Load() == 1 })
	if d := defaultOf(c.Lookup("p"), "a"); d != "" {
		t.Fatalf("default %q before phase 2 answered", d)
	}
	close(p.dblock)
	waitFor(t, func() bool { return defaultOf(c.Lookup("p"), "a") == "high" })
	if d := defaultOf(c.Lookup("p"), "b"); d != "" {
		t.Errorf("b default = %q, want none (phase 2 did not name it)", d)
	}
}

// A level the model does not list is not applied; a model phase 2 does not
// name keeps the provider's own default.
func TestMergeKeepsProviderDefaultAndRejectsUnknownLevel(t *testing.T) {
	p := newDefaulter()
	p.models = func() []provider.Model {
		return []provider.Model{{ID: "a", Efforts: levels}, {ID: "b", Efforts: levels, DefaultEffort: "low"}, {ID: "c"}}
	}
	p.dfn = func(int, []provider.Model) (map[string]string, error) {
		return map[string]string{"a": "ultra", "c": "high"}, nil
	}
	c, _ := newDefaulterCatalog(t, p, Options{})
	c.Get(context.Background(), "p")
	waitFor(t, func() bool { return p.dcalls.Load() == 1 && !c.entries["p"].defaultsInflightLocked(c) })
	e := c.Lookup("p")
	if defaultOf(e, "a") != "" || defaultOf(e, "b") != "low" || defaultOf(e, "c") != "" {
		t.Errorf("models = %+v", e.Models)
	}
}

// A phase 1 refresh never blanks a known default, nor does a phase 2 that
// fails or that cannot ask a model this time.
func TestPreviousDefaultsKeptAcrossRefreshes(t *testing.T) {
	p := newDefaulter()
	p.dfn = func(n int, _ []provider.Model) (map[string]string, error) {
		switch n {
		case 1:
			return map[string]string{"a": "high", "b": "low"}, nil
		case 2:
			return nil, fmt.Errorf("probe broke: %w", provider.ErrDiscoveryUnavailable)
		default:
			return map[string]string{"b": "medium"}, nil // a failed this time
		}
	}
	c, cl := newDefaulterCatalog(t, p, Options{})
	c.Get(context.Background(), "p")
	waitFor(t, func() bool { return defaultOf(c.Lookup("p"), "b") == "low" })

	// Phase 1 refresh past its 10m TTL: defaults present while it runs and
	// after it lands, and phase 2 is not re-run inside its hour.
	block := p.hold()
	cl.advance(11 * time.Minute)
	if e := c.Get(context.Background(), "p"); defaultOf(e, "a") != "high" {
		t.Fatalf("stale Get lost defaults: %+v", e.Models)
	}
	waitFor(t, func() bool { return p.calls.Load() == 2 })
	if e := c.Lookup("p"); defaultOf(e, "a") != "high" {
		t.Fatalf("defaults blanked during phase 1 refresh: %+v", e.Models)
	}
	close(block)
	waitFor(t, func() bool { return c.Lookup("p").FetchedAt.Equal(cl.Now()) })
	if e := c.Lookup("p"); defaultOf(e, "a") != "high" || defaultOf(e, "b") != "low" {
		t.Fatalf("defaults after phase 1 refresh = %+v", e.Models)
	}
	time.Sleep(20 * time.Millisecond)
	if n := p.dcalls.Load(); n != 1 {
		t.Fatalf("phase 2 ran %d times inside its TTL, want 1", n)
	}

	// Phase 2 due (1h) and failing: defaults kept.
	p.gate.Store(nil)
	cl.advance(time.Hour)
	c.Get(context.Background(), "p")
	waitFor(t, func() bool { return p.dcalls.Load() == 2 && c.Lookup("p").FetchedAt.Equal(cl.Now()) })
	waitFor(t, func() bool { return !c.entries["p"].defaultsInflightLocked(c) })
	if e := c.Lookup("p"); defaultOf(e, "a") != "high" || defaultOf(e, "b") != "low" {
		t.Fatalf("defaults after failed phase 2 = %+v", e.Models)
	}

	// Failure backs off on FailureTTL (30s), then a partial answer merges.
	cl.advance(10 * time.Second)
	c.Get(context.Background(), "p")
	time.Sleep(20 * time.Millisecond)
	if n := p.dcalls.Load(); n != 2 {
		t.Fatalf("phase 2 retried inside the backoff: %d calls", n)
	}
	cl.advance(25 * time.Second)
	c.Get(context.Background(), "p")
	waitFor(t, func() bool { return defaultOf(c.Lookup("p"), "b") == "medium" })
	if d := defaultOf(c.Lookup("p"), "a"); d != "high" {
		t.Errorf("a default = %q after a run that could not ask it, want the earlier high", d)
	}
}

// Phase 2's TTL is its own hour and it is lazy: time passing spawns
// nothing; the next read past the hour does.
func TestDefaultsTTLIndependentAndLazy(t *testing.T) {
	p := newDefaulter()
	c, cl := newDefaulterCatalog(t, p, Options{})
	c.Get(context.Background(), "p")
	waitFor(t, func() bool { return defaultOf(c.Lookup("p"), "a") == "high" })

	// Phase 1 alone at 11m.
	cl.advance(11 * time.Minute)
	c.Get(context.Background(), "p")
	waitFor(t, func() bool { return p.calls.Load() == 2 })
	time.Sleep(20 * time.Millisecond)
	if n := p.dcalls.Load(); n != 1 {
		t.Fatalf("phase 2 ran %d times at 11m, want 1", n)
	}

	// Past the hour with no reads: nothing spawns.
	cl.advance(2 * time.Hour)
	time.Sleep(30 * time.Millisecond)
	if n, d := p.calls.Load(), p.dcalls.Load(); n != 2 || d != 1 {
		t.Fatalf("idle catalog spawned: phase 1 %d, phase 2 %d", n, d)
	}
	// Lookup never spawns either.
	c.Lookup("p")
	time.Sleep(20 * time.Millisecond)
	if d := p.dcalls.Load(); d != 1 {
		t.Fatalf("Lookup started phase 2")
	}
	// A read renews both.
	c.Get(context.Background(), "p")
	waitFor(t, func() bool { return p.calls.Load() == 3 && p.dcalls.Load() == 2 })
}

// Concurrent reads of a stale phase 2 start it once.
func TestDefaultsSingleFlight(t *testing.T) {
	p := newDefaulter()
	p.dblock = make(chan struct{})
	c, _ := newDefaulterCatalog(t, p, Options{})
	for i := 0; i < 10; i++ {
		c.Get(context.Background(), "p")
	}
	waitFor(t, func() bool { return p.dcalls.Load() == 1 })
	for i := 0; i < 10; i++ {
		c.Get(context.Background(), "p")
	}
	close(p.dblock)
	waitFor(t, func() bool { return defaultOf(c.Lookup("p"), "a") == "high" })
	if n := p.dcalls.Load(); n != 1 {
		t.Errorf("phase 2 ran %d times, want 1", n)
	}
}

// A provider without phase 2 is never asked for defaults (and the fake
// plain provider has no EffortDefaults to ask).
func TestNoDefaulterNoPhaseTwo(t *testing.T) {
	p := &fakeProvider{name: "p", discovery: provider.Native}
	c, _ := newTestCatalog(t, p, Options{})
	c.Get(context.Background(), "p")
	if st := c.entries["p"]; st.defaultsInflightLocked(c) || !st.defaultsAt.IsZero() {
		t.Error("phase 2 state touched for a provider without EffortDefaults")
	}
}

// A harness change re-reads both phases in the background, even ones that
// are fresh, and even when the change lands mid-call.
func TestInvalidateRefreshesBothPhases(t *testing.T) {
	p := newDefaulter()
	n := atomic.Int32{}
	p.dfn = func(int, []provider.Model) (map[string]string, error) {
		return map[string]string{"a": []string{"low", "medium", "high"}[min(int(n.Add(1))-1, 2)]}, nil
	}
	c, _ := newDefaulterCatalog(t, p, Options{})
	c.Start(context.Background())
	waitFor(t, func() bool { return defaultOf(c.Lookup("p"), "a") == "low" })

	c.Invalidate("p")
	waitFor(t, func() bool { return p.calls.Load() == 2 && defaultOf(c.Lookup("p"), "a") == "medium" })

	// Mid-call: the in-flight phase 1 answers, then runs once more.
	release := p.hold()
	c.Invalidate("p")
	waitFor(t, func() bool { return p.calls.Load() == 3 })
	c.Invalidate("p")
	p.gate.Store(nil)
	close(release)
	waitFor(t, func() bool { return p.calls.Load() == 4 && defaultOf(c.Lookup("p"), "a") == "high" })
}

// Before Start, Invalidate only marks: the boot warm does the reading.
func TestInvalidateBeforeStartDoesNotSpawn(t *testing.T) {
	p := newDefaulter()
	c, _ := newDefaulterCatalog(t, p, Options{})
	c.Invalidate("p")
	time.Sleep(20 * time.Millisecond)
	if n := p.calls.Load(); n != 0 {
		t.Fatalf("Invalidate before Start spawned %d", n)
	}
}

func TestSnapshotRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "home", SnapshotFile)
	p := newDefaulter()
	c, _ := newDefaulterCatalog(t, p, Options{SnapshotPath: path})
	c.Get(context.Background(), "p")
	waitFor(t, func() bool { return defaultOf(c.Lookup("p"), "a") == "high" })
	waitFor(t, func() bool {
		raw, err := os.ReadFile(path)
		return err == nil && len(raw) > 0 && containsAll(string(raw), `"default_effort": "high"`, `"effort_defaults"`)
	})
	fi, err := os.Stat(path)
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("snapshot mode = %v, %v; want 0600", fi.Mode(), err)
	}

	// A new catalog (a restarted Router) answers at once from the file,
	// before any discovery — its provider is blocked to prove it.
	q := newDefaulter()
	qgate := q.hold()
	q.dblock = make(chan struct{})
	c2, _ := newDefaulterCatalog(t, q, Options{SnapshotPath: path})
	e := c2.Lookup("p")
	if e.State != StateReady || defaultOf(e, "a") != "high" {
		t.Fatalf("Lookup after restart = %+v", e)
	}
	if e := c2.Get(context.Background(), "p"); e.State != StateReady || defaultOf(e, "a") != "high" {
		t.Fatalf("Get after restart = %+v", e)
	}
	// ...re-reads the model list in the background, but keeps defaults that
	// are younger than DefaultsTTL: a restart doesn't re-probe them.
	waitFor(t, func() bool { return q.calls.Load() == 1 })
	close(qgate)
	c2.Wait(context.Background())
	time.Sleep(20 * time.Millisecond)
	if n := q.dcalls.Load(); n != 0 {
		t.Fatalf("fresh snapshot defaults re-probed %d times after restart", n)
	}
	if e := c2.Lookup("p"); defaultOf(e, "a") != "high" {
		t.Fatalf("defaults lost after the model list refresh: %+v", e.Models)
	}
	close(q.dblock)
}

// The boot warm re-reads a loaded snapshot's model list, and its effort
// defaults only once they're older than DefaultsTTL.
func TestSnapshotWarmRefreshes(t *testing.T) {
	path := filepath.Join(t.TempDir(), SnapshotFile)
	p := newDefaulter()
	c, _ := newDefaulterCatalog(t, p, Options{SnapshotPath: path})
	c.Get(context.Background(), "p")
	waitFor(t, func() bool { _, err := os.Stat(path); return err == nil && defaultOf(c.Lookup("p"), "a") == "high" })
	c.Wait(context.Background())

	fresh := newDefaulter()
	c2, _ := newDefaulterCatalog(t, fresh, Options{SnapshotPath: path})
	c2.Start(context.Background())
	waitFor(t, func() bool { return fresh.calls.Load() == 1 })
	c2.Wait(context.Background())
	time.Sleep(20 * time.Millisecond)
	if n := fresh.dcalls.Load(); n != 0 {
		t.Fatalf("boot re-probed fresh defaults %d times", n)
	}

	// Every test clock starts at the same instant; two hours on, the saved
	// defaults are past DefaultsTTL and the boot warm re-probes them.
	old := newDefaulter()
	c3, cl3 := newDefaulterCatalog(t, old, Options{SnapshotPath: path})
	cl3.advance(2 * time.Hour)
	c3.Start(context.Background())
	waitFor(t, func() bool { return old.calls.Load() == 1 && old.dcalls.Load() == 1 })
}

func TestCorruptSnapshotIgnored(t *testing.T) {
	for name, body := range map[string]string{
		"garbage": "{not json",
		"version": `{"version": 99, "providers": {"p": {"models": [{"id": "x"}]}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), SnapshotFile)
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			p := newDefaulter()
			c, _ := newDefaulterCatalog(t, p, Options{SnapshotPath: path})
			if e := c.Lookup("p"); e.State != StatePending {
				t.Fatalf("Lookup = %+v, want pending (snapshot ignored)", e)
			}
			// Discovery still works and replaces the bad file.
			if e := c.Get(context.Background(), "p"); e.State != StateReady {
				t.Fatalf("Get = %+v", e)
			}
			waitFor(t, func() bool {
				raw, _ := os.ReadFile(path)
				return containsAll(string(raw), `"version": 1`)
			})
		})
	}
}

// A provider in the file that is no longer registered is not resurrected.
func TestSnapshotSkipsUnknownProvider(t *testing.T) {
	path := filepath.Join(t.TempDir(), SnapshotFile)
	body := `{"version": 1, "providers": {"gone": {"models": [{"id": "x"}], "fetched_at": "2026-01-01T00:00:00Z"}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, _ := newDefaulterCatalog(t, newDefaulter(), Options{SnapshotPath: path})
	if e := c.Lookup("gone"); e.State != StatePending {
		t.Fatalf("Lookup(gone) = %+v", e)
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		found := false
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// defaultsInflightLocked reads the flag under the catalog's lock.
func (st *entryState) defaultsInflightLocked(c *Catalog) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return st.defaultsInflight
}
