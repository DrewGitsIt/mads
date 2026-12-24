// Package modelcatalog caches every registered provider's discovered model
// list for the Router.
//
// Discovery is not cheap: each native path spawns the harness binary
// (claude ~1s, goose ~2s over a full ACP initialize + session/new, hermes
// ~9s because it fetches a live catalog). Those were being paid on the
// request path — GET /providers/{name}/models on every mount of the model
// picker, and worse, GET /sessions/defaults spawned an agent inline while
// resolving a session's default model. This package moves that cost to a
// background warm at boot and keeps the answer.
//
// It deliberately lives above the provider layer rather than decorating
// Provider or Registry. Two reasons, both structural: the registry's
// consumers type-assert a long list of optional strategy interfaces off
// provider values, and a decorator embedding the Provider interface
// silently swallows every assertion it does not explicitly forward; and a
// cache installed at registration would let a provider declaring
// model_discovery: native satisfy the conformance suite from a warm entry
// even with its binary deleted, inverting the matrix-honesty contract that
// Registry.Register exists to protect. Keeping the cache here makes that
// impossible rather than something a test has to catch.
//
// Discovery has two phases. Phase 1 is the provider's Models call, served
// as soon as it returns (TTL 10m). Phase 2 runs only for a provider that
// also implements provider.EffortDefaulter (claude-code, whose per-model
// default effort costs one process per model): it starts in the
// background after phase 1 lands and merges each model's DefaultEffort
// into the entry when it finishes. It keeps its own, longer freshness
// (1h) and is just as lazy — renewed on a read past that age, never by a
// timer, so an idle mads spawns nothing. Until a phase 2 answers, the
// last known defaults stay on every model that still exists, so a label
// the picker has shown is never blanked by a refresh.
//
// The last good entries are kept in a snapshot file (Options.SnapshotPath)
// so a restarted Router answers at once from what the previous one knew;
// a loaded entry counts as stale, so the boot warm re-reads it behind the
// answer.
package modelcatalog

import (
	"context"
	"errors"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// State is what the cache knows about one provider, which is more than
// "has models or not" — the UI renders "discovering…", "no models" and
// "couldn't ask" differently, and collapsing them is what made a missing
// binary look like a provider with an empty catalog.
type State string

const (
	// StatePending — never attempted.
	StatePending State = "pending"
	// StateRefreshing — an attempt is in flight and there is no prior data.
	StateRefreshing State = "refreshing"
	// StateReady — a real answer. The list may legitimately be empty.
	StateReady State = "ready"
	// StateUnavailable — the last attempt failed the expected way
	// (provider.ErrDiscoveryUnavailable): binary absent, agent not logged
	// in, harness too old.
	StateUnavailable State = "unavailable"
)

// Entry is one provider's cached catalog.
type Entry struct {
	Models    []provider.Model
	Detail    string // human-readable cause; set only when Unavailable
	State     State
	FetchedAt time.Time
	// Err is set only for an UNEXPECTED discovery failure — one that does
	// not wrap provider.ErrDiscoveryUnavailable, e.g. a malformed response
	// the adapter could not parse. The handler still 500s on these so a
	// genuine bug stays visible instead of degrading into an empty picker.
	Err error
}

// Options tunes the cache. The zero value is usable; New fills defaults.
type Options struct {
	TTL           time.Duration // phase 1 success freshness (default 10m)
	FailureTTL    time.Duration // first retry delay after a failure (default 30s)
	FailureTTLMax time.Duration // backoff ceiling (default 5m)
	CallTimeout   time.Duration // per-discovery bound (default 20s)
	JoinWait      time.Duration // max a request waits on an in-flight call (default 1.5s)
	Concurrency   int           // warm fan-out cap (default 4)
	// DefaultsTTL is phase 2's (effort defaults) success freshness
	// (default 1h); its failures back off on FailureTTL/FailureTTLMax.
	DefaultsTTL time.Duration
	// DefaultsTimeout bounds one phase 2 run (default 60s).
	DefaultsTimeout time.Duration
	// SnapshotPath, when set, is where the last good entries are kept
	// across restarts (snapshot.go). Empty: memory only.
	SnapshotPath string
	Now          func() time.Time
	Logf         func(format string, v ...any)
}

func (o *Options) applyDefaults() {
	if o.TTL == 0 {
		o.TTL = 10 * time.Minute
	}
	if o.FailureTTL == 0 {
		o.FailureTTL = 30 * time.Second
	}
	if o.FailureTTLMax == 0 {
		o.FailureTTLMax = 5 * time.Minute
	}
	if o.CallTimeout == 0 {
		o.CallTimeout = 20 * time.Second
	}
	if o.JoinWait == 0 {
		o.JoinWait = 1500 * time.Millisecond
	}
	if o.Concurrency == 0 {
		o.Concurrency = 4
	}
	if o.DefaultsTTL == 0 {
		o.DefaultsTTL = time.Hour
	}
	if o.DefaultsTimeout == 0 {
		o.DefaultsTimeout = 60 * time.Second
	}
	if o.Now == nil {
		o.Now = time.Now
	}
	if o.Logf == nil {
		o.Logf = log.Printf
	}
}

// call is one in-flight discovery, so N concurrent readers of a cold entry
// produce one spawn rather than N.
type call struct {
	done chan struct{}
}

type entryState struct {
	Entry
	failures int
	inflight *call
	// stale forces phase 1 due regardless of FetchedAt: set for an entry
	// loaded from the snapshot and by Invalidate/Refresh. again, set when
	// that happens while a call is in flight, makes the call run once more
	// when it lands — its answer may predate the change that forced it.
	stale bool
	again bool

	// Phase 2. defaults is the last good EffortDefaults answer per model
	// ID, merged into Models; it survives phase 1 refreshes and phase 2
	// failures so a known default is never blanked.
	defaults         map[string]string
	defaultsAt       time.Time
	defaultsFailures int
	defaultsInflight bool
	defaultsStale    bool
	defaultsAgain    bool
}

// Catalog caches discovered models per provider name.
type Catalog struct {
	reg  *provider.Registry
	opts Options

	mu      sync.Mutex
	entries map[string]*entryState
	// base is the long-lived context discovery runs on, captured by Start.
	// Discovery must NOT run on an HTTP request's context: a user
	// navigating away would kill a half-finished spawn and poison the
	// entry for everyone. A request context bounds only how long that
	// request is willing to WAIT.
	base    context.Context
	started bool
	// running counts discoveries in flight; stopping, set by Wait, refuses
	// new ones.
	running  sync.WaitGroup
	stopping bool

	// saveMu serialises snapshot writes; each writes the state current
	// when it takes the lock, so the last write is never older than the
	// state that prompted it.
	saveMu sync.Mutex
}

// New builds the catalog and, when Options.SnapshotPath is set, loads the
// previous Router's entries so Lookup and Get answer before any discovery
// has run.
func New(reg *provider.Registry, opts Options) *Catalog {
	opts.applyDefaults()
	c := &Catalog{reg: reg, opts: opts, entries: map[string]*entryState{}, base: context.Background()}
	c.loadSnapshot()
	return c
}

// Start records the base context and kicks the initial warm. It never
// blocks: boot must not be gated on spawning every harness, and a machine
// with a broken agent binary must still serve immediately.
func (c *Catalog) Start(ctx context.Context) {
	c.mu.Lock()
	c.base = ctx
	c.started = true
	c.mu.Unlock()
	go c.warm(ctx)
}

// warm discovers every provider that declares working model discovery,
// capped at Concurrency. Providers whose matrix says the behavior does not
// work are skipped entirely — no entry, no spawn. Phase 2 follows each
// phase 1 on its own, outside the cap.
func (c *Catalog) warm(ctx context.Context) {
	var wg sync.WaitGroup
	sem := make(chan struct{}, c.opts.Concurrency)
	for _, name := range c.reg.Names() {
		if _, ok := c.discoverer(name); !ok {
			continue
		}
		wg.Add(1)
		go func(name string) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
			case <-ctx.Done():
				return
			}
			defer func() { <-sem }()
			started := c.opts.Now()
			select {
			case <-c.startRefresh(name):
			case <-ctx.Done():
				return
			}
			e := c.Lookup(name)
			if e.State == StateUnavailable {
				if e.Err != nil {
					c.opts.Logf("router: model discovery %s failed: %v", name, e.Err)
				} else {
					c.opts.Logf("router: model discovery %s unavailable: %s", name, e.Detail)
				}
				return
			}
			c.opts.Logf("router: model discovery %s: %d models in %s", name, len(e.Models), c.opts.Now().Sub(started).Round(time.Millisecond))
		}(name)
	}
	wg.Wait()
}

// discoverer resolves a provider that both implements ModelDiscoverer and
// declares the behavior as working. The matrix check is what keeps the
// cache from creating entries for providers that honestly said they can't.
func (c *Catalog) discoverer(name string) (provider.ModelDiscoverer, bool) {
	p, err := c.reg.Get(name)
	if err != nil {
		return nil, false
	}
	if !p.Matrix()[provider.BehaviorModelDiscovery].Works() {
		return nil, false
	}
	md, ok := p.(provider.ModelDiscoverer)
	return md, ok
}

// defaulter resolves a discovering provider that also has phase 2.
func (c *Catalog) defaulter(name string) (provider.EffortDefaulter, bool) {
	md, ok := c.discoverer(name)
	if !ok {
		return nil, false
	}
	d, ok := md.(provider.EffortDefaulter)
	return d, ok
}

// Lookup returns whatever is cached right now. It never spawns and never
// blocks — the contract session-defaults resolution needs, where a stale
// or missing answer is a tolerated degradation but a 2s agent spawn on the
// create-session path is not.
func (c *Catalog) Lookup(name string) Entry {
	c.mu.Lock()
	defer c.mu.Unlock()
	if st, ok := c.entries[name]; ok {
		return st.Entry
	}
	return Entry{State: StatePending}
}

// Get serves a fresh entry. A stale one is returned immediately while a
// refresh runs behind it (stale-while-revalidate), so a request pays the
// spawn cost only when nothing is cached at all — and even then waits at
// most JoinWait before answering with whatever it has. The same read is
// what renews a stale phase 2, in the background.
func (c *Catalog) Get(ctx context.Context, name string) Entry {
	c.mu.Lock()
	st, known := c.entries[name]
	if known && !c.staleLocked(st) {
		e := st.Entry
		c.mu.Unlock()
		c.startDefaults(name)
		return e
	}
	hasData := known && st.State == StateReady
	var stale Entry
	if hasData {
		stale = st.Entry
	}
	c.mu.Unlock()

	if _, ok := c.discoverer(name); !ok {
		return Entry{State: StatePending}
	}

	done := c.startRefresh(name)
	if hasData {
		// Stale but usable: answer now, let the refresh land for the next
		// caller rather than making this one wait on a subprocess. The
		// entry read before the refresh started, not a fresh Lookup: a
		// refresh that finished in between would otherwise make this
		// answer depend on whose goroutine got there first.
		return stale
	}
	select {
	case <-done:
	case <-time.After(c.opts.JoinWait):
	case <-ctx.Done():
	}
	e := c.Lookup(name)
	if e.State == StatePending {
		// The join window expired before the first answer landed.
		e.State = StateRefreshing
	}
	return e
}

// Refresh forces a discovery regardless of TTL and waits for it, bounded
// only by ctx. This is the explicit "I just upgraded the CLI / just logged
// in" affordance — the honest answer to catalogs that change for reasons
// no heuristic can observe (goose's list is scoped to its currently
// configured provider and changes under `goose configure`). Phase 2 is
// forced too, and follows in the background.
func (c *Catalog) Refresh(ctx context.Context, name string) Entry {
	if _, ok := c.discoverer(name); !ok {
		return Entry{State: StatePending}
	}
	c.markStale(name)
	done := c.startRefresh(name)
	select {
	case <-done:
	case <-ctx.Done():
	}
	return c.Lookup(name)
}

// Invalidate forces both phases of name due and, once the catalog has
// started, re-reads them in the background without waiting — the hook for
// a harness install, update or switch (pkg/harnessinv OnChange), after
// which the old catalog and defaults describe a binary no longer run.
// Before Start it only marks the entry; the boot warm does the reading.
func (c *Catalog) Invalidate(name string) {
	if _, ok := c.discoverer(name); !ok {
		return
	}
	c.markStale(name)
	c.mu.Lock()
	started := c.started
	c.mu.Unlock()
	if started {
		c.startRefresh(name)
	}
}

// markStale makes both phases of name due, including ones in flight.
func (c *Catalog) markStale(name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	st, ok := c.entries[name]
	if !ok {
		return // never read: the next read discovers anyway
	}
	st.stale, st.defaultsStale = true, true
	if st.inflight != nil {
		st.again = true
	}
	if st.defaultsInflight {
		st.defaultsAgain = true
	}
}

// Wait waits, bounded by ctx, for every discovery in flight to return, and
// refuses new ones. A shutdown that cancels Start's context calls it before
// the process exits: a discovery spawns the harness, and one cut off
// mid-spawn left that child running (ppid 1) with its home still open.
func (c *Catalog) Wait(ctx context.Context) {
	c.mu.Lock()
	c.stopping = true
	c.mu.Unlock()
	idle := make(chan struct{})
	go func() { c.running.Wait(); close(idle) }()
	select {
	case <-idle:
	case <-ctx.Done():
	}
}

// startRefresh joins the in-flight phase 1 for name, or begins one. When
// it lands, phase 2 follows if due.
func (c *Catalog) startRefresh(name string) <-chan struct{} {
	c.mu.Lock()
	st, ok := c.entries[name]
	if !ok {
		st = &entryState{Entry: Entry{State: StatePending}}
		c.entries[name] = st
	}
	if st.inflight != nil {
		ch := st.inflight.done
		c.mu.Unlock()
		return ch
	}
	if ok && !c.staleLocked(st) {
		// A call landed between the caller's staleness check and here:
		// its answer is the one asked for.
		c.mu.Unlock()
		done := make(chan struct{})
		close(done)
		return done
	}
	cl := &call{done: make(chan struct{})}
	st.inflight = cl
	if st.State == StatePending {
		st.State = StateRefreshing
	}
	base := c.base
	c.mu.Unlock()

	go func() {
		defer close(cl.done)
		for {
			c.refresh(base, name)
			c.mu.Lock()
			st := c.entries[name]
			again := st.again && !c.stopping
			st.again = false
			if !again {
				st.inflight = nil
			}
			c.mu.Unlock()
			if !again {
				break
			}
		}
		c.startDefaults(name)
	}()
	return cl.done
}

// refresh performs one phase 1 discovery and stores the outcome, merged
// with the defaults phase 2 last learned. Only startRefresh calls it, so
// it is always single-flight.
func (c *Catalog) refresh(ctx context.Context, name string) Entry {
	md, ok := c.discoverer(name)
	if !ok {
		return Entry{State: StatePending}
	}
	c.mu.Lock()
	if c.stopping {
		c.mu.Unlock()
		return c.Lookup(name)
	}
	c.running.Add(1)
	c.mu.Unlock()
	defer c.running.Done()
	callCtx, cancel := context.WithTimeout(ctx, c.opts.CallTimeout)
	defer cancel()
	models, err := md.Models(callCtx)

	c.mu.Lock()
	st, exists := c.entries[name]
	if !exists {
		st = &entryState{}
		c.entries[name] = st
	}
	st.FetchedAt = c.opts.Now()
	st.stale = false

	switch {
	case err == nil:
		if models == nil {
			models = []provider.Model{}
		}
		st.Models, st.Detail, st.Err, st.State, st.failures = mergeDefaults(models, st.defaults), "", nil, StateReady, 0
	case errors.Is(err, provider.ErrDiscoveryUnavailable):
		// Expected: not installed, not logged in, too old. Empty picker
		// plus a reason, and back off before trying again.
		st.Models, st.Detail, st.Err, st.State = []provider.Model{}, err.Error(), nil, StateUnavailable
		st.failures++
	default:
		// Unexpected: keep it a hard error so the bug stays visible, but
		// back off all the same so it cannot become an unbounded spawn
		// loop driven by page refreshes.
		st.Models, st.Detail, st.Err, st.State = []provider.Model{}, "", err, StateUnavailable
		st.failures++
	}
	e := st.Entry
	c.mu.Unlock()
	if err == nil {
		c.saveSnapshot()
	}
	return e
}

// startDefaults begins phase 2 for name when it is due: the provider has
// it, phase 1 has a ready answer and is not mid-refresh (its landing
// starts phase 2 itself), none is already running, and the last answer is
// older than DefaultsTTL or was forced stale.
func (c *Catalog) startDefaults(name string) {
	d, ok := c.defaulter(name)
	if !ok {
		return
	}
	c.mu.Lock()
	st, ok := c.entries[name]
	if !ok || st.State != StateReady || st.inflight != nil || st.defaultsInflight || c.stopping || !c.defaultsStaleLocked(st) {
		c.mu.Unlock()
		return
	}
	st.defaultsInflight = true
	models := st.Models
	base := c.base
	c.running.Add(1)
	c.mu.Unlock()

	go func() {
		defer c.running.Done()
		c.runDefaults(base, name, d, models)
	}()
}

// runDefaults is one phase 2 run. Success merges over the previous answer
// (a model this run could not ask keeps what an earlier one learned) and
// drops models no longer listed; failure keeps everything and backs off.
func (c *Catalog) runDefaults(base context.Context, name string, d provider.EffortDefaulter, models []provider.Model) {
	started := c.opts.Now()
	ctx, cancel := context.WithTimeout(base, c.opts.DefaultsTimeout)
	got, err := d.EffortDefaults(ctx, models)
	cancel()

	c.mu.Lock()
	st := c.entries[name]
	st.defaultsInflight = false
	st.defaultsAt = c.opts.Now()
	st.defaultsStale = false
	if err != nil {
		st.defaultsFailures++
	} else {
		st.defaultsFailures = 0
		merged := map[string]string{}
		for _, m := range st.Models {
			if v, ok := st.defaults[m.ID]; ok {
				merged[m.ID] = v
			}
		}
		for id, v := range got {
			merged[id] = v
		}
		st.defaults = merged
		if st.State == StateReady {
			st.Models = mergeDefaults(st.Models, merged)
		}
	}
	again := st.defaultsAgain && !c.stopping
	st.defaultsAgain = false
	if again {
		st.defaultsStale = true
	}
	c.mu.Unlock()

	if err != nil {
		c.opts.Logf("router: effort defaults %s failed: %v", name, err)
	} else {
		c.opts.Logf("router: effort defaults %s: %d models in %s", name, len(got), c.opts.Now().Sub(started).Round(time.Millisecond))
		c.saveSnapshot()
	}
	if again {
		c.startDefaults(name)
	}
}

// mergeDefaults returns models with DefaultEffort taken from defaults
// where it names one of that model's own levels; a level the model does
// not list would label a choice the picker cannot offer. Where defaults
// has nothing usable, the provider's own value stands. It copies rather
// than writing through: the slice it is given may be one a reader holds.
func mergeDefaults(models []provider.Model, defaults map[string]string) []provider.Model {
	out := make([]provider.Model, len(models))
	copy(out, models)
	if len(defaults) == 0 {
		return out
	}
	for i := range out {
		v, ok := defaults[out[i].ID]
		if !ok || !slices.ContainsFunc(out[i].Efforts, func(e provider.Effort) bool { return e.ID == v }) {
			continue
		}
		out[i].DefaultEffort = v
	}
	return out
}

// staleLocked reports whether st's phase 1 is due. Failures use their own
// doubling backoff so the common install — one harness present, two
// absent — does not re-pay two failed spawns on every picker mount.
func (c *Catalog) staleLocked(st *entryState) bool {
	if st.stale {
		return true
	}
	return c.dueLocked(st.FetchedAt, st.failures, c.opts.TTL)
}

// defaultsStaleLocked is staleLocked for phase 2, on DefaultsTTL.
func (c *Catalog) defaultsStaleLocked(st *entryState) bool {
	if st.defaultsStale {
		return true
	}
	return c.dueLocked(st.defaultsAt, st.defaultsFailures, c.opts.DefaultsTTL)
}

func (c *Catalog) dueLocked(at time.Time, failures int, ttl time.Duration) bool {
	if at.IsZero() {
		return true
	}
	if failures > 0 {
		ttl = c.opts.FailureTTL << (failures - 1)
		if ttl > c.opts.FailureTTLMax || ttl <= 0 {
			ttl = c.opts.FailureTTLMax
		}
	}
	return c.opts.Now().Sub(at) >= ttl
}
