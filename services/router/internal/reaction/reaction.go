// Package reaction is the Router's shared reconcile helper
// (docs/REACTIONS-DESIGN.md, "The reconcile helper"). A reaction turns
// events into effects — a digest, a signal notice — and is owed once per
// event: each reader (a Reactor's key) keeps a "handled through" marker in
// the Data Service, and an event past it is owed until a reconcile creates
// its effect, or consumes it, and moves the marker.
//
// Reactions are level-triggered: an event is only a hint to reconcile the
// keys it concerns, and what happens is decided from the log past the
// marker. So a Router restart or a dropped stream never replays anything:
//
//   - Live: the Engine follows the log from its head (as FollowGrants does)
//     and schedules reconcile(reactor, key) after the reactor's debounce.
//   - Boot and reconnect: subscribe first, then sweep every key, so nothing
//     falls between the sweep and the stream.
//   - Retry: a timer after a Retry outcome, honouring its After; otherwise
//     30 s doubling to 10 min. The next live trigger also retries, except
//     inside a Retry's After (a 429 asked for that wait): it waits it out.
//
// At most one reconcile runs per (reactor, key); a trigger mid-run sets a
// rerun flag. The marker's compare-and-set is the backstop if two Routers
// ever overlap.
package reaction

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
)

// Data is what the Engine reads from the Data Service; *dataclient.Client
// satisfies it.
type Data interface {
	EventsHead(ctx context.Context) (int64, error)
	Stream(ctx context.Context, since int64, sessionID string, types []string) (<-chan contracts.Envelope, error)
	Events(ctx context.Context, since int64, sessionID string, types []string) ([]contracts.Envelope, error)
	ReactorCursor(ctx context.Context, reactor contracts.Reactor, key string) (contracts.ReactorCursor, error)
	ReactorCursors(ctx context.Context, reactor contracts.Reactor) ([]contracts.ReactorCursor, error)
	AdvanceReactorCursor(ctx context.Context, reactor contracts.Reactor, key string, expect, to int64) (contracts.ReactorCursor, error)
}

// Reactor is one reaction plugged into the Engine.
type Reactor interface {
	// Name is the reactor's marker namespace ("digest", "signal", ...).
	Name() contracts.Reactor
	// Types are its trigger events, and the events read as owed.
	Types() []contracts.EventType
	// Debounce is how long a live trigger waits for more of a burst,
	// read per trigger so a Settings change applies to the next one.
	Debounce(ctx context.Context) time.Duration
	// Keys are the readers env concerns. An error schedules a sweep of
	// this reactor, so a failed lookup can't lose the trigger.
	Keys(ctx context.Context, env contracts.Envelope) ([]string, error)
	// Subject is the session whose events key reads (the link's subject,
	// or the session itself). "" means key reads nothing (not a reader:
	// its marker stays put); dataclient.ErrNotFound means it is gone.
	Subject(ctx context.Context, key string) (string, error)
	// Reconcile decides what owed calls for and does it.
	Reconcile(ctx context.Context, key string, owed Owed) Outcome
}

// Owed is the input to one reconcile: the key's marker as read, and every
// event of the reactor's Types on its subject past it, oldest first (never
// empty). A write that moves the marker itself expects it at Marker.
type Owed struct {
	Marker int64
	Events []contracts.Envelope
}

// Through is the seq of the last owed event: where the marker goes once
// all of them are handled.
func (o Owed) Through() int64 {
	return o.Events[len(o.Events)-1].Seq
}

// Outcome is a reconcile's result: Consumed or Retry.
type Outcome interface{ outcome() }

// Consumed says the owed events through Through are handled. With Moved,
// the reactor's own write already moved the marker (a digest row and its
// marker go in one call), or another reconcile won it
// (dataclient.ErrCursorMoved), or the key is gone; otherwise the Engine
// moves it from Owed.Marker to Through, compare-and-set.
type Consumed struct {
	Through int64
	Moved   bool
}

// Retry says the events stay owed: the marker hasn't moved. After is the
// wait the cause asked for (a 429's RetryAfter); 0 = the Engine's backoff.
type Retry struct {
	After time.Duration
	Err   error
}

func (Consumed) outcome() {}
func (Retry) outcome()    {}

const (
	// retryInitial/retryMax bound the backoff after a Retry with no After.
	retryInitial = 30 * time.Second
	retryMax     = 10 * time.Minute
	// reconcileTimeout bounds one reconcile, as a job's run is bounded.
	reconcileTimeout = 2 * time.Minute
	// advanceTimeout/advanceAttempts bound the marker move after an
	// effect, which runs detached from the reconcile's context.
	advanceTimeout  = 5 * time.Second
	advanceAttempts = 3
	// keysTimeout bounds a live trigger's key lookup.
	keysTimeout = 30 * time.Second
	// eventsPage is the Data Service's one-shot batch cap: a full page
	// means there may be more.
	eventsPage = 500
	// sweepWorkers bounds how many keys a sweep reconciles at once.
	sweepWorkers = 4
	// connectInitialBackoff/connectMaxBackoff bound the wait between
	// failed connects (head, stream, probe).
	connectInitialBackoff = 1 * time.Second
	connectMaxBackoff     = 30 * time.Second
)

// advanceRetryWait is the pause between marker-move attempts (a var so
// tests needn't wait it out).
var advanceRetryWait = 250 * time.Millisecond

// timer is the part of *time.Timer the Engine uses.
type timer interface{ Stop() bool }

// Engine runs reactors: one live subscription for all of them, sweeps on
// boot and reconnect, and the per-key scheduling.
type Engine struct {
	data     Data
	reactors []Reactor
	// afterFunc is time.AfterFunc; tests swap it to see and fire timers.
	afterFunc func(time.Duration, func()) timer

	mu      sync.Mutex
	ctx     context.Context
	slots   map[slotKey]*slot
	enabled bool
	// gen numbers armed slot timers, so one that fired just as it was
	// replaced (Stop too late) can tell it is stale.
	gen uint64
	// sweepTimers are the pending fallback sweeps after failed key lookups
	// (one per reactor at most).
	sweepTimers map[contracts.Reactor]timer
}

type slotKey struct {
	reactor contracts.Reactor
	key     string
}

// slot is one (reactor, key)'s scheduling state. timer is the pending
// debounce or retry, gen its number; backoff is the last no-After retry
// wait (0 = none); notBefore is the end of a Retry's After, before which
// no trigger reconciles.
type slot struct {
	running   bool
	rerun     bool
	timer     timer
	gen       uint64
	backoff   time.Duration
	notBefore time.Time
}

// New builds an Engine over data for reactors.
func New(data Data, reactors ...Reactor) *Engine {
	return &Engine{
		data:     data,
		reactors: reactors,
		afterFunc: func(d time.Duration, f func()) timer {
			return time.AfterFunc(d, f)
		},
		slots:       map[slotKey]*slot{},
		sweepTimers: map[contracts.Reactor]timer{},
	}
}

// Run blocks until ctx is done: subscribe from the head, probe the Data
// Service for reactor markers, sweep every key, then follow the stream;
// when the stream ends, the same again. A Data Service without markers
// (version skew) runs no reactions — logged loudly, never a replay — and
// is probed again on the next reconnect (an upgrade restarts it).
func (e *Engine) Run(ctx context.Context) {
	e.mu.Lock()
	e.ctx = ctx
	e.mu.Unlock()
	defer e.stopAll()

	var types []string
	for _, r := range e.reactors {
		for _, t := range r.Types() {
			if !slices.Contains(types, string(t)) {
				types = append(types, string(t))
			}
		}
	}
	backoff := connectInitialBackoff
	retry := func(what string, err error) {
		log.Printf("reactions: %s: %v (retrying in %s)", what, err, backoff)
		sleepCtx(ctx, backoff)
		backoff = min(backoff*2, connectMaxBackoff)
	}
	for ctx.Err() == nil {
		head, err := e.data.EventsHead(ctx)
		if err != nil {
			retry("read the log's head", err)
			continue
		}
		streamCtx, cancel := context.WithCancel(ctx)
		ch, err := e.data.Stream(streamCtx, head, "", types)
		if err != nil {
			cancel()
			retry("subscribe", err)
			continue
		}
		keys, err := e.probe(ctx)
		if errors.Is(err, dataclient.ErrReactorsUnsupported) {
			e.setEnabled(false)
			log.Printf("reactions: OFF — the Data Service has no reactor markers (older than this Router?): " +
				"no digests are delivered until it is upgraded; nothing is replayed")
			for range ch {
				// Wait for the stream to end (a Data Service restart),
				// then probe again.
			}
			cancel()
			sleepCtx(ctx, backoff)
			continue
		}
		if err != nil {
			cancel()
			retry("list reactor markers", err)
			continue
		}
		backoff = connectInitialBackoff
		e.setEnabled(true)
		log.Printf("reactions: subscribed from seq %d; sweeping", head)
		go e.sweep(ctx, keys)
		for env := range ch {
			e.dispatch(ctx, env)
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
		log.Printf("reactions: stream ended; resubscribing from the head and sweeping")
		sleepCtx(ctx, connectInitialBackoff)
	}
}

func (e *Engine) setEnabled(on bool) {
	e.mu.Lock()
	e.enabled = on
	e.mu.Unlock()
}

// probe lists every reactor's markers: the sweep's keys, and the version
// check (dataclient.ErrReactorsUnsupported from an older Data Service).
func (e *Engine) probe(ctx context.Context) (map[contracts.Reactor][]string, error) {
	out := map[contracts.Reactor][]string{}
	for _, r := range e.reactors {
		list, err := e.data.ReactorCursors(ctx, r.Name())
		if err != nil {
			return nil, err
		}
		keys := make([]string, len(list))
		for i, c := range list {
			keys[i] = c.Key
		}
		out[r.Name()] = keys
	}
	return out, nil
}

// sweep reconciles every key of every reactor, a few at a time. A key with
// nothing owed costs its reads and nothing else.
func (e *Engine) sweep(ctx context.Context, keys map[contracts.Reactor][]string) {
	type item struct {
		r   Reactor
		key string
	}
	work := make(chan item)
	var wg sync.WaitGroup
	for range sweepWorkers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range work {
				e.fire(it.r, it.key)
			}
		}()
	}
	for _, r := range e.reactors {
		for _, k := range keys[r.Name()] {
			select {
			case work <- item{r, k}:
			case <-ctx.Done():
			}
		}
	}
	close(work)
	wg.Wait()
}

// sweepReactor re-lists one reactor's keys and sweeps them: the fallback
// when a live trigger's key lookup failed.
func (e *Engine) sweepReactor(ctx context.Context, r Reactor) {
	list, err := e.data.ReactorCursors(ctx, r.Name())
	if err != nil {
		log.Printf("reactions: %s: list markers for a sweep: %v", r.Name(), err)
		return
	}
	keys := make([]string, len(list))
	for i, c := range list {
		keys[i] = c.Key
	}
	e.sweep(ctx, map[contracts.Reactor][]string{r.Name(): keys})
}

// dispatch turns one live event into debounced reconciles of the keys it
// concerns, for every reactor it triggers.
func (e *Engine) dispatch(ctx context.Context, env contracts.Envelope) {
	for _, r := range e.reactors {
		if !slices.Contains(r.Types(), env.Type) {
			continue
		}
		kctx, cancel := context.WithTimeout(ctx, keysTimeout)
		keys, err := r.Keys(kctx, env)
		var delay time.Duration
		if err == nil && len(keys) > 0 {
			delay = r.Debounce(kctx)
		}
		cancel()
		if err != nil {
			log.Printf("reactions: %s: keys for %s seq %d: %v (sweeping in %s)", r.Name(), env.Type, env.Seq, err, retryInitial)
			e.scheduleSweep(ctx, r)
			continue
		}
		for _, k := range keys {
			e.schedule(r, k, delay)
		}
	}
}

// scheduleSweep arms one fallback sweep of r in retryInitial, unless one
// is pending already: a burst of failed key lookups is one sweep.
func (e *Engine) scheduleSweep(ctx context.Context, r Reactor) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if _, pending := e.sweepTimers[r.Name()]; pending {
		return
	}
	e.sweepTimers[r.Name()] = e.afterFunc(retryInitial, func() {
		e.mu.Lock()
		delete(e.sweepTimers, r.Name())
		e.mu.Unlock()
		e.sweepReactor(ctx, r)
	})
}

// schedule (re)arms key's timer to reconcile after delay, replacing a
// pending debounce or retry: a new trigger restarts the debounce and
// retries early, though never inside a Retry's After.
func (e *Engine) schedule(r Reactor, key string, delay time.Duration) {
	e.mu.Lock()
	defer e.mu.Unlock()
	s := e.slotLocked(r, key)
	if wait := time.Until(s.notBefore); wait > delay {
		delay = wait
	}
	e.armLocked(r, key, s, delay)
}

// armLocked replaces s's pending timer with one that reconciles key after
// delay. Holds e.mu.
func (e *Engine) armLocked(r Reactor, key string, s *slot, delay time.Duration) {
	if s.timer != nil {
		s.timer.Stop()
	}
	e.gen++
	gen := e.gen
	s.gen = gen
	s.timer = e.afterFunc(delay, func() { e.fireTimer(r, key, gen) })
}

// fireTimer is a slot timer firing: it reconciles key unless the timer
// was replaced after it fired (a stale one mustn't cancel its successor).
func (e *Engine) fireTimer(r Reactor, key string, gen uint64) {
	e.mu.Lock()
	s, ok := e.slots[slotKey{r.Name(), key}]
	if !ok || s.gen != gen {
		e.mu.Unlock()
		return
	}
	s.timer, s.gen = nil, 0
	e.mu.Unlock()
	e.fire(r, key)
}

func (e *Engine) slotLocked(r Reactor, key string) *slot {
	k := slotKey{r.Name(), key}
	s, ok := e.slots[k]
	if !ok {
		s = &slot{}
		e.slots[k] = s
	}
	return s
}

// fire runs one reconcile of key now, unless one is running, in which case
// it reruns once that finishes. Blocks for the reconcile.
func (e *Engine) fire(r Reactor, key string) {
	e.mu.Lock()
	ctx := e.ctx
	if ctx == nil || ctx.Err() != nil || !e.enabled {
		e.mu.Unlock()
		return
	}
	s := e.slotLocked(r, key)
	if s.running {
		s.rerun = true
		e.mu.Unlock()
		return
	}
	s.running = true
	if s.timer != nil {
		s.timer.Stop()
		s.timer, s.gen = nil, 0
	}
	e.mu.Unlock()

	rctx, cancel := context.WithTimeout(ctx, reconcileTimeout)
	out := ReconcileOnce(rctx, e.data, r, key)
	cancel()

	e.mu.Lock()
	s.running = false
	rerun := s.rerun
	s.rerun = false
	if retry, ok := out.(Retry); ok {
		wait := retry.After
		if wait > 0 {
			s.notBefore = time.Now().Add(wait)
		} else {
			s.backoff = min(max(s.backoff*2, retryInitial), retryMax)
			wait = s.backoff
		}
		// A rerun waits for the retry too: the cause asked for the wait,
		// or a failing service would be hit again at once. A pending
		// trigger's debounce still retries early, unless After forbids it.
		if (rerun || s.timer == nil || retry.After > 0) && ctx.Err() == nil {
			log.Printf("reactions: %s %s: retry in %s: %v", r.Name(), key, wait, retry.Err)
			e.armLocked(r, key, s, wait)
		}
		rerun = false
	} else {
		s.backoff = 0
		s.notBefore = time.Time{}
	}
	if !rerun && s.timer == nil && !s.running {
		delete(e.slots, slotKey{r.Name(), key})
	}
	e.mu.Unlock()
	if rerun {
		go e.fire(r, key)
	}
}

// stopAll stops every pending timer once Run returns.
func (e *Engine) stopAll() {
	e.mu.Lock()
	defer e.mu.Unlock()
	for name, t := range e.sweepTimers {
		t.Stop()
		delete(e.sweepTimers, name)
	}
	for k, s := range e.slots {
		if s.timer != nil {
			s.timer.Stop()
		}
		delete(e.slots, k)
	}
}

// ReconcileOnce is one reconcile of key, unscheduled: read the marker and
// the owed events past it, hand them to r, and move the marker for a
// Consumed that didn't move it itself. The Engine calls it per trigger;
// tests and one-off callers may call it directly (the marker's
// compare-and-set keeps concurrent calls safe).
func ReconcileOnce(ctx context.Context, data Data, r Reactor, key string) (out Outcome) {
	defer func() {
		if p := recover(); p != nil {
			out = Retry{Err: fmt.Errorf("panic: %v", p)}
		}
	}()
	subject, err := r.Subject(ctx, key)
	if errors.Is(err, dataclient.ErrNotFound) || (err == nil && subject == "") {
		return Consumed{Moved: true} // gone, or reads nothing
	}
	if err != nil {
		return Retry{Err: fmt.Errorf("subject: %w", err)}
	}
	cur, err := data.ReactorCursor(ctx, r.Name(), key)
	if errors.Is(err, dataclient.ErrNotFound) {
		return Consumed{Moved: true}
	}
	if err != nil {
		return Retry{Err: fmt.Errorf("read marker: %w", err)}
	}
	owed, err := readOwed(ctx, data, cur.ThroughSeq, subject, r.Types())
	if err != nil {
		return Retry{Err: fmt.Errorf("read owed events: %w", err)}
	}
	if len(owed) == 0 {
		return Consumed{Through: cur.ThroughSeq, Moved: true}
	}
	out = r.Reconcile(ctx, key, Owed{Marker: cur.ThroughSeq, Events: owed})
	c, ok := out.(Consumed)
	if !ok || c.Moved || c.Through <= cur.ThroughSeq {
		return out
	}
	err = advanceAfterEffect(ctx, data, r.Name(), key, cur.ThroughSeq, c.Through)
	switch {
	case errors.Is(err, dataclient.ErrCursorMoved), errors.Is(err, dataclient.ErrNotFound):
		// Another reconcile moved it first, or the key is gone.
	case err != nil:
		log.Printf("reactions: %s %s: MARKER NOT MOVED after the effect (%d -> %d): %v; "+
			"the retry may repeat the effect", r.Name(), key, cur.ThroughSeq, c.Through, err)
		return Retry{Err: fmt.Errorf("move marker: %w", err)}
	}
	return Consumed{Through: c.Through, Moved: true}
}

// advanceAfterEffect moves key's marker from expect to to once its effect
// has happened. The effect can't be undone, so the move isn't left to the
// reconcile's context: it runs detached from ctx's cancel and deadline
// (a shutdown or the 2-minute bound mid-delivery), each attempt with its
// own short timeout, retried a few times over a Data Service blip. A
// failure here would make the next reconcile repeat the effect.
// dataclient.ErrCursorMoved and ErrNotFound are returned at once (another
// run won, or the key is gone).
func advanceAfterEffect(ctx context.Context, data Data, reactor contracts.Reactor, key string, expect, to int64) error {
	detached := context.WithoutCancel(ctx)
	var err error
	for attempt := range advanceAttempts {
		if attempt > 0 {
			time.Sleep(advanceRetryWait)
		}
		actx, cancel := context.WithTimeout(detached, advanceTimeout)
		_, err = data.AdvanceReactorCursor(actx, reactor, key, expect, to)
		cancel()
		if err == nil || errors.Is(err, dataclient.ErrCursorMoved) || errors.Is(err, dataclient.ErrNotFound) {
			return err
		}
	}
	return err
}

// readOwed reads subject's events of types past since, paging past the
// Data Service's batch cap.
func readOwed(ctx context.Context, data Data, since int64, subject string, types []contracts.EventType) ([]contracts.Envelope, error) {
	names := make([]string, len(types))
	for i, t := range types {
		names[i] = string(t)
	}
	var out []contracts.Envelope
	for {
		page, err := data.Events(ctx, since, subject, names)
		if err != nil {
			return nil, err
		}
		out = append(out, page...)
		if len(page) < eventsPage {
			return out, nil
		}
		since = page[len(page)-1].Seq
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
