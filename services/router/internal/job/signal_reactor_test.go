package job_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/registryclient"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
)

// signalFixture is a watched session with one on_signal leader, asleep:
// a wake goes through the waker, which "starts" it at the capture server.
type signalFixture struct {
	data    *dataclient.Client
	watched contracts.Session
	leader  contracts.Session
	link    contracts.Link
	server  *captureServer
	waker   *stubWaker
	runner  *job.Runner
}

func newSignalFixture(t *testing.T) signalFixture {
	t.Helper()
	data := dataclient.New(datatest.Start(t), "router")
	enableLinkedSessions(t, data)
	f := signalFixture{data: data}
	f.watched = mustCreateSession(t, data, contracts.Session{Name: "watched session"})
	f.leader = mustCreateSession(t, data, contracts.Session{Name: "leader"})
	f.link = mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: f.leader.ID, SubjectSessionID: f.watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadenceOnSignal,
	})
	f.server = newCaptureServer(t, http.StatusAccepted)
	f.waker = &stubWaker{addrs: map[string]string{f.leader.ID: f.server.addr()}}
	f.runner = job.New(data, fastmodel.NewWithBackend(&countingBackend{}, fastmodel.Config{}), registryclient.New(""))
	f.runner.SetResolver(stubResolver{})
	f.runner.SetWaker(f.waker)
	return f
}

// reconcile reconciles the link once, as a boot sweep does.
func (f signalFixture) reconcile(t *testing.T) reaction.Outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return reaction.ReconcileOnce(ctx, f.data, job.NewSignalReactor(f.runner), f.link.ID)
}

func (f signalFixture) marker(t *testing.T) int64 {
	t.Helper()
	return reactorMarker(t, f.data, contracts.ReactorSignal, f.link.ID)
}

func (f signalFixture) appendEvent(t *testing.T, typ contracts.EventType, payload any) int64 {
	t.Helper()
	raw, _ := json.Marshal(payload)
	env := &contracts.Envelope{Type: typ, SessionID: f.watched.ID, Payload: raw}
	if err := f.data.Append(context.Background(), env); err != nil {
		t.Fatalf("append %s: %v", typ, err)
	}
	return env.Seq
}

// The 2026-11-25 shape: a crash followed by a session start is owed
// nothing — no notice, no wake — and is consumed. A crash with no start
// since is owed exactly once.
func TestSignalCrashOwedOnlyUntilTheSessionStarts(t *testing.T) {
	f := newSignalFixture(t)
	crashed := f.appendEvent(t, contracts.SessionCrashed, map[string]string{"reason": "exit status 1"})
	startAgent(t, f.data, f.watched.ID)
	f.reconcile(t)
	if f.server.count() != 0 || len(f.waker.wokenIDs()) != 0 {
		t.Fatalf("a recovered crash: %d deliveries, woken %v; want nothing", f.server.count(), f.waker.wokenIDs())
	}
	if got := f.marker(t); got != crashed {
		t.Fatalf("marker = %d, want %d (the recovered crash consumed)", got, crashed)
	}

	seq := f.appendEvent(t, contracts.SessionCrashed, map[string]string{"reason": "exit status 2"})
	f.reconcile(t)
	f.reconcile(t) // a restart's sweep
	if f.server.count() != 1 || len(f.waker.wokenIDs()) != 1 {
		t.Fatalf("an unrecovered crash: %d deliveries, %d wakes; want exactly 1 each", f.server.count(), len(f.waker.wokenIDs()))
	}
	if text := f.server.requests()[0].Text; !strings.Contains(text, "The session crashed: exit status 2") || strings.Contains(text, "exit status 1") {
		t.Errorf("notice %q, want only the unrecovered crash", text)
	}
	if got := f.marker(t); got != seq {
		t.Fatalf("marker = %d, want %d", got, seq)
	}
}

// A permission request from a run that has since been replaced (the
// session started again) is owed nothing: no answer will ever come for it.
// One asked after that start is still owed.
func TestSignalPermissionBeforeAStartNotOwed(t *testing.T) {
	f := newSignalFixture(t)
	f.appendEvent(t, contracts.SessionPermissionRequested, map[string]string{"request_id": "req_old", "tool": "Bash"})
	startAgent(t, f.data, f.watched.ID)
	f.reconcile(t)
	if f.server.count() != 0 || len(f.waker.wokenIDs()) != 0 {
		t.Fatalf("a permission from a replaced run: %d deliveries, woken %v; want nothing", f.server.count(), f.waker.wokenIDs())
	}

	seq := f.appendEvent(t, contracts.SessionPermissionRequested, map[string]string{"request_id": "req_new", "tool": "Write"})
	f.reconcile(t)
	if f.server.count() != 1 || !strings.HasPrefix(f.server.requests()[0].Text, "Waiting on permission to use Write.") {
		t.Fatalf("a permission asked after the start: %d deliveries; want 1 for Write", f.server.count())
	}
	if got := f.marker(t); got != seq {
		t.Fatalf("marker = %d, want %d", got, seq)
	}
}

// A permission request that has been resolved is owed nothing; one still
// waiting is.
func TestSignalResolvedPermissionNotOwed(t *testing.T) {
	f := newSignalFixture(t)
	f.appendEvent(t, contracts.SessionPermissionRequested, map[string]string{"request_id": "req_1", "tool": "Bash"})
	f.appendEvent(t, contracts.SessionPermissionResolved, map[string]string{"request_id": "req_1", "status": "allowed"})
	f.reconcile(t)
	if f.server.count() != 0 || len(f.waker.wokenIDs()) != 0 {
		t.Fatalf("a resolved permission: %d deliveries, woken %v; want nothing", f.server.count(), f.waker.wokenIDs())
	}

	f.appendEvent(t, contracts.SessionPermissionRequested, map[string]string{"request_id": "req_2", "tool": "Write"})
	f.reconcile(t)
	if f.server.count() != 1 || !strings.HasPrefix(f.server.requests()[0].Text, "Waiting on permission to use Write.") {
		t.Fatalf("a waiting permission: deliveries %+v, want its notice once", f.server.requests())
	}
}

// A task that is no longer blocked is owed nothing, nor is a deleted one;
// a task blocked twice is told once.
func TestSignalTaskNoLongerBlockedNotOwed(t *testing.T) {
	f := newSignalFixture(t)
	task := seedBlockedTask(t, f.data, f.watched.ID, "wire the adapter", "missing credentials")
	setTaskStatus(t, f.data, task.ID, contracts.StatusBlocked)
	setTaskStatus(t, f.data, task.ID, contracts.StatusInProgress)
	f.reconcile(t)
	if f.server.count() != 0 || len(f.waker.wokenIDs()) != 0 {
		t.Fatalf("an unblocked task: %d deliveries, woken %v; want nothing", f.server.count(), f.waker.wokenIDs())
	}

	setTaskStatus(t, f.data, task.ID, contracts.StatusBlocked)
	setTaskStatus(t, f.data, task.ID, contracts.StatusInProgress)
	setTaskStatus(t, f.data, task.ID, contracts.StatusBlocked)
	f.reconcile(t)
	if f.server.count() != 1 {
		t.Fatalf("blocked again: %d deliveries, want 1", f.server.count())
	}
	if n := strings.Count(f.server.requests()[0].Text, `"wire the adapter" is now blocked`); n != 1 {
		t.Errorf("notice names the block %d times, want once: %q", n, f.server.requests()[0].Text)
	}
}

// Several owed signals for one link go out as one notice, with one wake:
// it wakes because some signal does, and offers NOOP only if every one
// would (here a done task would, a blocked one wouldn't).
func TestSignalSeveralOwedAreOneNoticeOneWake(t *testing.T) {
	f := newSignalFixture(t)
	blocked := seedBlockedTask(t, f.data, f.watched.ID, "wire the adapter", "missing credentials")
	done := seedBlockedTask(t, f.data, f.watched.ID, "write the docs", "n/a")
	f.appendEvent(t, contracts.SessionPermissionRequested, map[string]string{"request_id": "req_1", "tool": "Bash"})
	setTaskStatus(t, f.data, done.ID, contracts.StatusDone)
	setTaskStatus(t, f.data, blocked.ID, contracts.StatusBlocked)
	f.appendEvent(t, contracts.SessionCrashed, map[string]string{"reason": "exit status 2"})

	if _, ok := f.reconcile(t).(reaction.Consumed); !ok {
		t.Fatal("not consumed")
	}
	if f.server.count() != 1 || len(f.waker.wokenIDs()) != 1 {
		t.Fatalf("%d deliveries, %d wakes; want one notice and one wake", f.server.count(), len(f.waker.wokenIDs()))
	}
	text := f.server.requests()[0].Text
	for _, want := range []string{"Waiting on permission to use Bash.", `"write the docs" is now done`, `"wire the adapter" is now blocked`, "Blocker: missing credentials", "The session crashed: exit status 2"} {
		if !strings.Contains(text, want) {
			t.Errorf("combined notice missing %q:\n%s", want, text)
		}
	}
	if strings.Index(text, "permission") > strings.Index(text, "crashed") {
		t.Errorf("combined notice out of order:\n%s", text)
	}
	if strings.Contains(text, "NOOP") {
		t.Errorf("combined notice offers NOOP though a blocked task needs a decision:\n%s", text)
	}

	// Only done and a permission: every signal offers NOOP, so the notice does.
	other := seedBlockedTask(t, f.data, f.watched.ID, "ship it", "n/a")
	setTaskStatus(t, f.data, other.ID, contracts.StatusDone)
	f.appendEvent(t, contracts.SessionPermissionRequested, map[string]string{"request_id": "req_2", "tool": "Write"})
	f.reconcile(t)
	if f.server.count() != 2 || !strings.Contains(f.server.requests()[1].Text, "NOOP") {
		t.Fatalf("second notice = %+v, want one offering NOOP", f.server.requests())
	}
}

// When the wake and the hold both fail, the signals stay owed: a Retry with
// the marker where it was, and the retry delivers them.
func TestSignalPushFailedRetries(t *testing.T) {
	base := datatest.Start(t)
	target, _ := url.Parse(base)
	proxy := httputil.NewSingleHostReverseProxy(target)
	var failHolds atomic.Bool
	failHolds.Store(true)
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failHolds.Load() && r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/digests") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(flaky.Close)
	data := dataclient.New(base, "router")
	enableLinkedSessions(t, data)
	watched := mustCreateSession(t, data, contracts.Session{Name: "watched"})
	leader := mustCreateSession(t, data, contracts.Session{Name: "leader"})
	link := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: leader.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadenceOnSignal,
	})
	runner := job.New(dataclient.New(flaky.URL, "router"), fastmodel.NewWithBackend(&countingBackend{}, fastmodel.Config{}), registryclient.New(""))
	runner.SetResolver(stubResolver{}) // asleep, and no waker: the wake fails
	before := reactorMarker(t, data, contracts.ReactorSignal, link.ID)

	out := runSignal(t, data, runner, watched.ID, job.Signal{Kind: job.SignalCrash, Reason: "exit status 2"})[link.ID]
	if _, ok := out.(reaction.Retry); !ok {
		t.Fatalf("outcome = %#v, want a Retry", out)
	}
	if got := reactorMarker(t, data, contracts.ReactorSignal, link.ID); got != before {
		t.Fatalf("marker moved to %d with nothing delivered or held", got)
	}

	failHolds.Store(false)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	reaction.ReconcileOnce(ctx, data, job.NewSignalReactor(runner), link.ID)
	if c, _ := data.DeferredLinkCounts(ctx); c[leader.ID] != 1 {
		t.Fatalf("after the retry, held for the leader = %v, want 1", c)
	}
}

// handTimers is a clock and timers for an Engine, moved and fired by hand.
type handTimers struct {
	mu    sync.Mutex
	t     time.Time
	funcs []func()
}

func (h *handTimers) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.t
}

func (h *handTimers) afterFunc(_ time.Duration, f func()) reaction.Timer {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.funcs = append(h.funcs, f)
	return handTimer{}
}

func (h *handTimers) count() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.funcs)
}

// fireAt moves the clock to t and fires the latest timer.
func (h *handTimers) fireAt(t time.Time) {
	h.mu.Lock()
	h.t = t
	f := h.funcs[len(h.funcs)-1]
	h.mu.Unlock()
	f()
}

type handTimer struct{}

func (handTimer) Stop() bool { return true }

// The retry budget covers signals too: a crash notice that can be neither
// delivered nor held (pushFailed) stays owed through six failures, and the
// next one, 15 minutes on, consumes it with nothing delivered.
func TestSignalPushFailedSpendsTheRetryBudget(t *testing.T) {
	base := datatest.Start(t)
	target, _ := url.Parse(base)
	proxy := httputil.NewSingleHostReverseProxy(target)
	flaky := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/digests") {
			http.Error(w, "boom", http.StatusInternalServerError)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(flaky.Close)
	data := dataclient.New(base, "router")
	enableLinkedSessions(t, data)
	watched := mustCreateSession(t, data, contracts.Session{Name: "watched"})
	leader := mustCreateSession(t, data, contracts.Session{Name: "leader"})
	link := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: leader.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadenceOnSignal,
	})
	runner := job.New(dataclient.New(flaky.URL, "router"), fastmodel.NewWithBackend(&countingBackend{}, fastmodel.Config{}), registryclient.New(""))
	runner.SetResolver(stubResolver{}) // asleep, and no waker: the wake fails
	before := reactorMarker(t, data, contracts.ReactorSignal, link.ID)
	crash := raiseSignal(t, data, watched.ID, job.Signal{Kind: job.SignalCrash, Reason: "exit status 2"})

	t0 := time.Date(2026, 12, 4, 9, 0, 0, 0, time.UTC)
	clock := &handTimers{t: t0}
	e := reaction.New(data, job.NewSignalReactor(runner))
	e.SetClock(clock.now, clock.afterFunc)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); e.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })

	// The boot sweep is the first failure; its retry timer is the next.
	deadline := time.Now().Add(10 * time.Second)
	for clock.count() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the boot sweep armed no retry")
		}
		time.Sleep(10 * time.Millisecond)
	}
	for i := 1; i < 6; i++ {
		clock.fireAt(t0.Add(time.Duration(i) * 3 * time.Minute)) // failures 2..6, to 15m
		if got := reactorMarker(t, data, contracts.ReactorSignal, link.ID); got != before {
			t.Fatalf("failure %d moved the marker to %d", i+1, got)
		}
	}
	clock.fireAt(t0.Add(18 * time.Minute))
	if got := reactorMarker(t, data, contracts.ReactorSignal, link.ID); got != crash.Seq {
		t.Fatalf("after the seventh failure the marker is %d, want %d (the crash)", got, crash.Seq)
	}
	if c, _ := data.DeferredLinkCounts(context.Background()); c[leader.ID] != 0 {
		t.Fatalf("held for the leader = %v, want nothing delivered", c)
	}
}

// flakyAdvance is the Data Service with a marker move that fails: the
// first failures calls return an error, and with cancelFirst the
// reconcile's own context is cancelled as the move starts (a shutdown,
// or the reconcile's deadline, landing just after the delivery).
type flakyAdvance struct {
	*dataclient.Client
	failures    int
	cancelFirst context.CancelFunc
	calls       atomic.Int32
}

func (d *flakyAdvance) AdvanceReactorCursor(ctx context.Context, reactor contracts.Reactor, key string, expect, to int64) (contracts.ReactorCursor, error) {
	n := int(d.calls.Add(1))
	if n == 1 && d.cancelFirst != nil {
		d.cancelFirst()
	}
	if n <= d.failures {
		return contracts.ReactorCursor{}, &url.Error{Op: "Post", URL: "http://data", Err: context.DeadlineExceeded}
	}
	return d.Client.AdvanceReactorCursor(ctx, reactor, key, expect, to)
}

// A delivered signal's marker move survives a cancelled reconcile and a
// Data Service blip: the next reconcile, once Data has recovered, finds
// nothing owed and doesn't wake the leader again.
func TestSignalMarkerMoveSurvivesCancelAndBlips(t *testing.T) {
	for name, setup := range map[string]func(d *flakyAdvance, cancel context.CancelFunc){
		"cancelled": func(d *flakyAdvance, cancel context.CancelFunc) { d.cancelFirst = cancel },
		"blip":      func(d *flakyAdvance, _ context.CancelFunc) { d.failures = 1 },
		"two blips": func(d *flakyAdvance, _ context.CancelFunc) { d.failures = 2 },
	} {
		t.Run(name, func(t *testing.T) {
			f := newSignalFixture(t)
			seq := f.appendEvent(t, contracts.SessionCrashed, map[string]string{"reason": "exit status 1"})

			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			flaky := &flakyAdvance{Client: f.data}
			setup(flaky, cancel)
			reaction.ReconcileOnce(ctx, flaky, job.NewSignalReactor(f.runner), f.link.ID)
			if len(f.waker.wokenIDs()) != 1 {
				t.Fatalf("woken %v, want the leader once", f.waker.wokenIDs())
			}

			f.reconcile(t) // Data recovered: the next trigger or sweep
			if f.server.count() != 1 || len(f.waker.wokenIDs()) != 1 {
				t.Fatalf("after recovery: %d deliveries, %d wakes; want 1 each", f.server.count(), len(f.waker.wokenIDs()))
			}
			if got := f.marker(t); got != seq {
				t.Fatalf("marker = %d, want %d", got, seq)
			}
		})
	}
}
