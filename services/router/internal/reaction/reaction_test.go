package reaction

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
)

const testReactor contracts.Reactor = "digest"

// fakeData is an in-memory Data Service: a log, one reactor's markers, and
// streams that receive what is appended live.
type fakeData struct {
	mu          sync.Mutex
	events      []contracts.Envelope
	cursors     map[string]int64
	unsupported bool
	streams     []chan contracts.Envelope
	calls       []string
}

func newFakeData() *fakeData { return &fakeData{cursors: map[string]int64{}} }

func (d *fakeData) record(call string) {
	d.calls = append(d.calls, call)
}

func (d *fakeData) callLog() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.calls)
}

// appendEvent adds one event to the log; live says open streams see it.
func (d *fakeData) appendEvent(session string, live bool) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	env := contracts.Envelope{Seq: int64(len(d.events) + 1), Type: contracts.TurnEnded, SessionID: session}
	d.events = append(d.events, env)
	if live {
		for _, ch := range d.streams {
			ch <- env
		}
	}
	return env.Seq
}

// endStreams closes every open stream, as a Data Service restart does.
func (d *fakeData) endStreams() {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, ch := range d.streams {
		close(ch)
	}
	d.streams = nil
}

func (d *fakeData) streamCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	n := 0
	for _, c := range d.calls {
		if c == "stream" {
			n++
		}
	}
	return n
}

func (d *fakeData) cursor(key string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cursors[key]
}

func (d *fakeData) EventsHead(ctx context.Context) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("head")
	return int64(len(d.events)), nil
}

func (d *fakeData) Stream(ctx context.Context, since int64, sessionID string, types []string) (<-chan contracts.Envelope, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("stream")
	ch := make(chan contracts.Envelope, 64)
	for _, e := range d.events[since:] {
		ch <- e
	}
	d.streams = append(d.streams, ch)
	// Like dataclient's, the returned channel closes when ctx ends or the
	// stream does.
	out := make(chan contracts.Envelope)
	go func() {
		defer close(out)
		for {
			select {
			case <-ctx.Done():
				return
			case env, ok := <-ch:
				if !ok {
					return
				}
				select {
				case out <- env:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}

func (d *fakeData) Events(ctx context.Context, since int64, sessionID string, types []string) ([]contracts.Envelope, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("events")
	var out []contracts.Envelope
	for _, e := range d.events {
		if e.Seq > since && e.SessionID == sessionID && slices.Contains(types, string(e.Type)) {
			out = append(out, e)
			if len(out) == eventsPage {
				break
			}
		}
	}
	return out, nil
}

func (d *fakeData) ReactorCursor(ctx context.Context, r contracts.Reactor, key string) (contracts.ReactorCursor, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	at, ok := d.cursors[key]
	if !ok {
		return contracts.ReactorCursor{}, dataclient.ErrNotFound
	}
	return contracts.ReactorCursor{Reactor: r, Key: key, ThroughSeq: at}, nil
}

func (d *fakeData) ReactorCursors(ctx context.Context, r contracts.Reactor) ([]contracts.ReactorCursor, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.record("list")
	if d.unsupported {
		return nil, fmt.Errorf("%w: %w", dataclient.ErrReactorsUnsupported, dataclient.ErrNotFound)
	}
	var out []contracts.ReactorCursor
	for k, at := range d.cursors {
		out = append(out, contracts.ReactorCursor{Reactor: r, Key: k, ThroughSeq: at})
	}
	return out, nil
}

func (d *fakeData) AdvanceReactorCursor(ctx context.Context, r contracts.Reactor, key string, expect, to int64) (contracts.ReactorCursor, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cursors[key] != expect {
		return contracts.ReactorCursor{}, dataclient.ErrCursorMoved
	}
	d.cursors[key] = to
	return contracts.ReactorCursor{Reactor: r, Key: key, ThroughSeq: to}, nil
}

// fakeReactor keys one link per subject ("k:<subject>") and records every
// reconcile; reconcile decides the outcome (default: consume all).
type fakeReactor struct {
	debounce  time.Duration
	reconcile func(key string, owed Owed) Outcome

	mu         sync.Mutex
	owed       [][]int64
	running    int
	maxRunning int
}

func (r *fakeReactor) Name() contracts.Reactor { return testReactor }
func (r *fakeReactor) Types() []contracts.EventType {
	return []contracts.EventType{contracts.TurnEnded}
}
func (r *fakeReactor) Debounce(context.Context) time.Duration { return r.debounce }

func (r *fakeReactor) Keys(_ context.Context, env contracts.Envelope) ([]string, error) {
	return []string{"k:" + env.SessionID}, nil
}

func (r *fakeReactor) Subject(_ context.Context, key string) (string, error) {
	return strings.TrimPrefix(key, "k:"), nil
}

func (r *fakeReactor) Reconcile(_ context.Context, key string, owed Owed) Outcome {
	r.mu.Lock()
	r.running++
	r.maxRunning = max(r.maxRunning, r.running)
	var seqs []int64
	for _, e := range owed.Events {
		seqs = append(seqs, e.Seq)
	}
	r.owed = append(r.owed, seqs)
	r.mu.Unlock()
	defer func() {
		r.mu.Lock()
		r.running--
		r.mu.Unlock()
	}()
	if r.reconcile != nil {
		return r.reconcile(key, owed)
	}
	return Consumed{Through: owed.Through()}
}

func (r *fakeReactor) calls() [][]int64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.owed)
}

func eventually(t *testing.T, budget time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !fn() {
		t.Fatalf("condition not met within %s", budget)
	}
}

func runEngine(t *testing.T, e *Engine) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
}

// Boot subscribes first, then sweeps: a turn that ended while the Router
// was down is reconciled once, the marker moves past it, and a key with
// nothing owed costs no reconcile.
func TestBootSubscribesThenSweeps(t *testing.T) {
	d := newFakeData()
	d.appendEvent("s", false) // seq 1: handled before the restart
	d.cursors["k:s"] = 1
	d.cursors["k:quiet"] = 1
	d.appendEvent("s", false) // seq 2: ended while the Router was down
	r := &fakeReactor{}
	runEngine(t, New(d, r))

	eventually(t, 2*time.Second, func() bool { return d.cursor("k:s") == 2 })
	if got := r.calls(); len(got) != 1 || !slices.Equal(got[0], []int64{2}) {
		t.Fatalf("reconciles = %v, want one, owing seq 2", got)
	}
	calls := d.callLog()
	stream, list := slices.Index(calls, "stream"), slices.Index(calls, "list")
	if stream < 0 || list < stream {
		t.Fatalf("calls = %v: the sweep must list keys after subscribing", calls)
	}
}

// A burst of live triggers is debounced into one reconcile; one arriving
// mid-run reruns once afterwards, never alongside.
func TestLiveTriggersDebounceAndRunOneAtATime(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	release := make(chan struct{})
	r := &fakeReactor{debounce: 30 * time.Millisecond}
	first := true
	r.reconcile = func(key string, owed Owed) Outcome {
		if first {
			first = false
			<-release
		}
		return Consumed{Through: owed.Through()}
	}
	runEngine(t, New(d, r))
	eventually(t, time.Second, func() bool { return d.streamCount() == 1 })

	for range 3 {
		d.appendEvent("s", true)
	}
	eventually(t, time.Second, func() bool { return len(r.calls()) == 1 })
	if got := r.calls()[0]; !slices.Equal(got, []int64{1, 2, 3}) {
		t.Fatalf("first reconcile owed %v, want the whole burst", got)
	}
	d.appendEvent("s", true) // arrives mid-run
	time.Sleep(100 * time.Millisecond)
	if n := len(r.calls()); n != 1 {
		t.Fatalf("%d reconciles while one was running, want 1", n)
	}
	close(release)
	eventually(t, time.Second, func() bool { return d.cursor("k:s") == 4 })
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.maxRunning != 1 || len(r.owed) != 2 || !slices.Equal(r.owed[1], []int64{4}) {
		t.Fatalf("max running %d, reconciles %v; want one at a time, the rerun owing seq 4", r.maxRunning, r.owed)
	}
}

// fakeTimers records each scheduled wait and callback instead of
// sleeping; a test fires a callback by hand (even a stopped one, as a
// timer that fired just as it was stopped).
type fakeTimers struct {
	mu      sync.Mutex
	waits   []time.Duration
	funcs   []func()
	stopped []bool
}

type fakeTimer struct {
	f *fakeTimers
	i int
}

func (t fakeTimer) Stop() bool {
	t.f.mu.Lock()
	defer t.f.mu.Unlock()
	t.f.stopped[t.i] = true
	return true
}

func (f *fakeTimers) afterFunc(d time.Duration, fn func()) timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waits = append(f.waits, d)
	f.funcs = append(f.funcs, fn)
	f.stopped = append(f.stopped, false)
	return fakeTimer{f, len(f.waits) - 1}
}

func (f *fakeTimers) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.waits)
}

func (f *fakeTimers) last() (time.Duration, func(), bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	i := len(f.waits) - 1
	return f.waits[i], f.funcs[i], f.stopped[i]
}

func (f *fakeTimers) fn(i int) func() {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.funcs[i]
}

// fakeEngine is an Engine over d and r with hand-fired timers, enabled
// as Run would leave it.
func fakeEngine(d *fakeData, r Reactor) (*Engine, *fakeTimers) {
	timers := &fakeTimers{}
	e := New(d, r)
	e.afterFunc = timers.afterFunc
	e.ctx, e.enabled = context.Background(), true
	return e, timers
}

// A debounce timer that fired just as a newer trigger replaced it is
// stale: it neither reconciles early nor cancels its successor, which
// still reconciles when it fires.
func TestStaleTimerDoesNotCancelItsSuccessor(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	d.appendEvent("s", false)
	r := &fakeReactor{}
	e, timers := fakeEngine(d, r)

	e.schedule(r, "k:s", time.Second)
	first := timers.fn(0)
	e.schedule(r, "k:s", time.Second) // stops the first, too late
	first()
	if n := len(r.calls()); n != 0 {
		t.Fatalf("the stale timer reconciled (%d), want its successor to wait", n)
	}
	if _, _, stopped := timers.last(); stopped {
		t.Fatal("the stale timer stopped its successor")
	}
	timers.fn(1)()
	if n := len(r.calls()); n != 1 || d.cursor("k:s") != 1 {
		t.Fatalf("after the successor fired: %d reconciles, marker %d; want 1 and 1", n, d.cursor("k:s"))
	}
}

// A trigger that arrives mid-run doesn't rerun at once after a Retry: the
// rerun waits for the retry (a 429's RetryAfter here), and so does a
// later trigger inside that wait.
func TestRerunAfterRetryWaitsForRetryAfter(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	d.appendEvent("s", false)
	release := make(chan struct{})
	r := &fakeReactor{reconcile: func(string, Owed) Outcome {
		<-release
		return Retry{After: 7 * time.Second, Err: errors.New("429")}
	}}
	e, timers := fakeEngine(d, r)

	e.schedule(r, "k:s", 0)
	done := make(chan struct{})
	go func() { defer close(done); timers.fn(0)() }()
	eventually(t, time.Second, func() bool { return len(r.calls()) == 1 })
	e.schedule(r, "k:s", 0) // a trigger mid-run
	timers.fn(1)()          // its debounce fires while the run is going
	close(release)
	<-done
	time.Sleep(50 * time.Millisecond)
	if n := len(r.calls()); n != 1 {
		t.Fatalf("%d reconciles: the rerun didn't wait for RetryAfter", n)
	}
	if wait, _, _ := timers.last(); wait != 7*time.Second {
		t.Fatalf("next attempt in %s, want 7s", wait)
	}

	e.schedule(r, "k:s", 0) // a live trigger inside the 429's wait
	if wait, _, _ := timers.last(); wait < 6*time.Second {
		t.Fatalf("a trigger inside RetryAfter was scheduled in %s, want the rest of 7s", wait)
	}
}

// Failed key lookups arm one fallback sweep per reactor, not one per
// event, and Run's end stops it.
func TestFailedKeysArmOneSweep(t *testing.T) {
	d := newFakeData()
	r := &failingKeys{}
	e, timers := fakeEngine(d, r)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	for range 5 {
		e.dispatch(ctx, contracts.Envelope{Type: contracts.TurnEnded, SessionID: "s"})
	}
	if n := timers.count(); n != 1 {
		t.Fatalf("%d sweeps armed for 5 failed lookups, want 1", n)
	}
	e.stopAll()
	if _, _, stopped := timers.last(); !stopped {
		t.Fatal("stopAll left the fallback sweep armed")
	}
	timers.fn(0)() // the sweep runs (and clears itself)...
	e.dispatch(ctx, contracts.Envelope{Type: contracts.TurnEnded, SessionID: "s"})
	if n := timers.count(); n != 2 {
		t.Fatalf("after the sweep ran, a failed lookup armed %d more, want 1", n-1)
	}
}

// failingKeys is a reactor whose key lookups fail.
type failingKeys struct{ fakeReactor }

func (*failingKeys) Keys(context.Context, contracts.Envelope) ([]string, error) {
	return nil, errors.New("data service down")
}

// A Retry leaves the marker where it is and schedules the next try: after
// RetryAfter when the cause gave one, else 30 s doubling to 10 min; a
// success resets the backoff.
func TestRetryBackoff(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	d.appendEvent("s", false)
	var next Outcome
	r := &fakeReactor{reconcile: func(string, Owed) Outcome { return next }}
	timers := &fakeTimers{}
	e := New(d, r)
	e.afterFunc = timers.afterFunc
	e.ctx, e.enabled = context.Background(), true

	next = Retry{Err: errors.New("503")}
	for range 7 {
		e.fire(r, "k:s")
	}
	next = Retry{After: 7 * time.Second, Err: errors.New("429")}
	e.fire(r, "k:s")
	want := []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute, 7 * time.Second}
	if !slices.Equal(timers.waits, want) {
		t.Fatalf("waits = %v, want %v", timers.waits, want)
	}
	if d.cursor("k:s") != 0 {
		t.Fatalf("a Retry moved the marker to %d", d.cursor("k:s"))
	}

	next = Consumed{Through: 1}
	e.fire(r, "k:s")
	if d.cursor("k:s") != 1 || len(e.slots) != 0 {
		t.Fatalf("after success: marker %d, slots %v", d.cursor("k:s"), e.slots)
	}
	d.appendEvent("s", false)
	next = Retry{}
	e.fire(r, "k:s")
	if got := timers.waits[len(timers.waits)-1]; got != 30*time.Second {
		t.Fatalf("backoff after a success restarted at %s, want 30s", got)
	}
}

// When the stream ends, the Engine subscribes again from the new head and
// sweeps: a turn that ended in the gap is reconciled once.
func TestReconnectSweepsAgain(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	r := &fakeReactor{}
	runEngine(t, New(d, r))
	eventually(t, time.Second, func() bool { return d.streamCount() == 1 })

	d.endStreams()
	d.appendEvent("s", false) // while disconnected
	eventually(t, 5*time.Second, func() bool { return d.cursor("k:s") == 1 })
	if got := r.calls(); len(got) != 1 {
		t.Fatalf("reconciles = %v, want exactly one", got)
	}
}

// Version skew: a Data Service without reactor markers gets no reconciles
// at all, live or swept — logged loudly, never a replay.
func TestSkewRunsNoReactions(t *testing.T) {
	var buf bytes.Buffer
	var bufMu sync.Mutex
	prev := log.Writer()
	log.SetOutput(writerFunc(func(p []byte) (int, error) {
		bufMu.Lock()
		defer bufMu.Unlock()
		return buf.Write(p)
	}))
	t.Cleanup(func() { log.SetOutput(prev) })

	d := newFakeData()
	d.unsupported = true
	d.cursors["k:s"] = 0
	d.appendEvent("s", false)
	r := &fakeReactor{}
	runEngine(t, New(d, r))
	eventually(t, time.Second, func() bool { return d.streamCount() == 1 })
	d.appendEvent("s", true)
	time.Sleep(100 * time.Millisecond)

	if got := r.calls(); len(got) != 0 {
		t.Fatalf("reconciles against an old Data Service: %v", got)
	}
	bufMu.Lock()
	logged := buf.String()
	bufMu.Unlock()
	if !strings.Contains(logged, "reactions: OFF") {
		t.Fatalf("skew not logged:\n%s", logged)
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// Owed events page past the Data Service's 500-event batch cap.
func TestOwedPagesPastTheBatchCap(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	const n = 2*eventsPage + 3
	for range n {
		d.appendEvent("s", false)
	}
	r := &fakeReactor{}
	out := ReconcileOnce(context.Background(), d, r, "k:s")
	if c, ok := out.(Consumed); !ok || c.Through != n || !c.Moved {
		t.Fatalf("outcome = %#v", out)
	}
	if got := r.calls(); len(got) != 1 || len(got[0]) != n || got[0][n-1] != n {
		t.Fatalf("owed %d events, want %d", len(got[0]), n)
	}
	if d.cursor("k:s") != n {
		t.Fatalf("marker %d, want %d", d.cursor("k:s"), n)
	}
}

// ReconcileOnce moves the marker only for a Consumed the reactor didn't
// move itself; a marker another reconcile moved first is not an error.
func TestReconcileOnceMovesTheMarker(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	d.appendEvent("s", false)
	d.appendEvent("s", false)

	var next Outcome
	r := &fakeReactor{reconcile: func(string, Owed) Outcome { return next }}
	next = Consumed{Through: 2, Moved: true}
	ReconcileOnce(context.Background(), d, r, "k:s")
	if d.cursor("k:s") != 0 {
		t.Fatal("Moved: the Engine moved the marker anyway")
	}
	next = Retry{}
	if _, ok := ReconcileOnce(context.Background(), d, r, "k:s").(Retry); !ok || d.cursor("k:s") != 0 {
		t.Fatal("Retry moved the marker")
	}
	r.reconcile = func(string, Owed) Outcome {
		d.mu.Lock()
		d.cursors["k:s"] = 1 // another Router won
		d.mu.Unlock()
		return Consumed{Through: 2}
	}
	if c, ok := ReconcileOnce(context.Background(), d, r, "k:s").(Consumed); !ok || !c.Moved || d.cursor("k:s") != 1 {
		t.Fatalf("lost compare-and-set: %#v, marker %d", c, d.cursor("k:s"))
	}
	r.reconcile = func(string, Owed) Outcome { panic("boom") }
	if _, ok := ReconcileOnce(context.Background(), d, r, "k:s").(Retry); !ok {
		t.Fatal("a panicking reactor must come back as a Retry")
	}
	if _, ok := ReconcileOnce(context.Background(), d, r, "k:gone").(Consumed); !ok {
		t.Fatal("a key with no marker (gone) must be a quiet Consumed")
	}
}

// fakeClock is a settable clock for the retry budget.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// budgetEngine is fakeEngine with a fake clock at t0, and trigger, which
// reconciles key as a live trigger does at t0+at: schedule, then fire the
// timer it armed.
func budgetEngine(d *fakeData, r Reactor) (e *Engine, trigger func(key string, at time.Duration)) {
	t0 := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	clock := &fakeClock{t: t0}
	e, timers := fakeEngine(d, r)
	e.now = clock.now
	return e, func(key string, at time.Duration) {
		clock.set(t0.Add(at))
		e.schedule(r, key, 0)
		_, fire, _ := timers.last()
		fire()
	}
}

// Temporary failures spend the retry budget only with both its count and
// its span: many failures inside 15 minutes (live triggers retrying
// early) keep the events owed; the next failure once 15 minutes have
// passed consumes them, once, the marker at the last owed seq, nothing
// delivered. The consume resets the count.
func TestRetryBudgetConsumesAfterCountAndSpan(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	for range 3 {
		d.appendEvent("s", false)
	}
	r := &fakeReactor{reconcile: func(string, Owed) Outcome { return Retry{Err: errors.New("503")} }}
	e, trigger := budgetEngine(d, r)

	for i := range 10 {
		trigger("k:s", time.Duration(i)*time.Minute+30*time.Second) // 10 failures by 9m30s
	}
	trigger("k:s", 14*time.Minute+59*time.Second)
	if got := d.cursor("k:s"); got != 0 {
		t.Fatalf("11 failures inside 15 minutes moved the marker to %d", got)
	}
	trigger("k:s", 15*time.Minute+30*time.Second)
	if got := d.cursor("k:s"); got != 3 {
		t.Fatalf("after the budget was spent the marker is %d, want 3 (the last owed seq)", got)
	}
	if n := len(r.calls()); n != 12 {
		t.Fatalf("%d reconciles, want 12", n)
	}
	if len(e.slots) != 0 {
		t.Fatalf("after the consume, slots = %v; want none (no retry armed)", e.slots)
	}
	trigger("k:s", 16*time.Minute)
	if n := len(r.calls()); n != 12 {
		t.Fatalf("a trigger after the consume reconciled (%d calls): nothing should be owed", n)
	}

	d.appendEvent("s", false) // seq 4: the count starts again
	trigger("k:s", 40*time.Minute)
	if got := d.cursor("k:s"); got != 3 {
		t.Fatalf("one failure after a consume moved the marker to %d", got)
	}
}

// Six failures aren't enough on their own: two failures an hour apart and
// more up to six keep the events owed; the seventh consumes.
func TestRetryBudgetNeedsSixFailures(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	d.appendEvent("s", false)
	r := &fakeReactor{reconcile: func(string, Owed) Outcome { return Retry{Err: errors.New("timeout")} }}
	_, trigger := budgetEngine(d, r)

	for i, at := range []time.Duration{0, time.Hour, 61 * time.Minute, 62 * time.Minute, 63 * time.Minute, 64 * time.Minute} {
		trigger("k:s", at)
		if got := d.cursor("k:s"); got != 0 {
			t.Fatalf("failure %d moved the marker to %d", i+1, got)
		}
	}
	trigger("k:s", 65*time.Minute)
	if got := d.cursor("k:s"); got != 1 {
		t.Fatalf("the seventh failure left the marker at %d, want 1", got)
	}
}

// A success resets the budget: six failures over 20 minutes, then a
// success, then a failure 20 minutes later keeps its events owed.
func TestRetryBudgetResetBySuccess(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	d.appendEvent("s", false)
	fail := true
	r := &fakeReactor{reconcile: func(_ string, owed Owed) Outcome {
		if fail {
			return Retry{Err: errors.New("503")}
		}
		return Consumed{Through: owed.Through()}
	}}
	_, trigger := budgetEngine(d, r)

	for i := range 6 {
		trigger("k:s", time.Duration(i)*4*time.Minute) // 0..20m
	}
	fail = false
	trigger("k:s", 21*time.Minute)
	if got := d.cursor("k:s"); got != 1 {
		t.Fatalf("success: marker %d, want 1", got)
	}
	fail = true
	d.appendEvent("s", false)
	trigger("k:s", 41*time.Minute)
	if got := d.cursor("k:s"); got != 1 {
		t.Fatalf("one failure after a success consumed (marker %d)", got)
	}
}

// A reactor that moved the marker past part of its work before its Retry
// (folder notices do) still has the rest consumed: the budget moves the
// marker from where it is, not from the reconcile's Owed.Marker.
func TestRetryBudgetConsumesFromTheCurrentMarker(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	for range 3 {
		d.appendEvent("s", false)
	}
	r := &fakeReactor{reconcile: func(key string, owed Owed) Outcome {
		if owed.Marker == 0 {
			_, _ = d.AdvanceReactorCursor(context.Background(), testReactor, key, 0, 1) // first delivered
		}
		return Retry{Err: errors.New("deliver the second: connection refused")}
	}}
	_, trigger := budgetEngine(d, r)
	for i := range 7 {
		trigger("k:s", time.Duration(i)*3*time.Minute) // 0..18m
	}
	if got := d.cursor("k:s"); got != 3 {
		t.Fatalf("marker %d, want 3", got)
	}
}

// Shutdown waits for a running reconcile: Run returns only once it has
// finished, so the marker move after an effect isn't cut off and the next
// boot doesn't deliver the effect again. No reconcile starts after Run has
// begun to stop.
func TestRunWaitsForRunningReconcile(t *testing.T) {
	d := newFakeData()
	d.cursors["k:s"] = 0
	started, release := make(chan struct{}), make(chan struct{})
	r := &fakeReactor{}
	r.reconcile = func(key string, owed Owed) Outcome {
		close(started)
		<-release
		return Consumed{Through: owed.Through()}
	}
	e := New(d, r)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.Run(ctx) }()
	eventually(t, time.Second, func() bool { return d.streamCount() == 1 })

	d.appendEvent("s", true)
	<-started
	cancel()
	select {
	case <-done:
		t.Fatal("Run returned while a reconcile was still running")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run didn't return once the reconcile finished")
	}
	if got := d.cursor("k:s"); got != 1 {
		t.Fatalf("marker = %d after shutdown, want 1 (the reconcile's move kept)", got)
	}
	e.fire(r, "k:s")
	if n := len(r.calls()); n != 1 {
		t.Fatalf("%d reconciles, want none started after Run stopped", n)
	}
}
