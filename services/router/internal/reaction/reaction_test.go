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

// fakeTimers records each scheduled wait instead of sleeping.
type fakeTimers struct {
	mu    sync.Mutex
	waits []time.Duration
}

type fakeTimer struct{}

func (fakeTimer) Stop() bool { return true }

func (f *fakeTimers) afterFunc(d time.Duration, _ func()) timer {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waits = append(f.waits, d)
	return fakeTimer{}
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
