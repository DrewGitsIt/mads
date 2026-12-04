package digestwatch_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/registryclient"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/digestwatch"
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
)

func eventually(t *testing.T, budget time.Duration, fn func() bool) {
	t.Helper()
	deadline := time.Now().Add(budget)
	for time.Now().Before(deadline) {
		if fn() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !fn() {
		t.Fatalf("condition not met within %s", budget)
	}
}

func mustCreateSession(t *testing.T, c *dataclient.Client, s contracts.Session) contracts.Session {
	t.Helper()
	if err := c.CreateSession(context.Background(), &s); err != nil {
		t.Fatalf("create session: %v", err)
	}
	return s
}

type captureServer struct {
	srv *httptest.Server

	mu   sync.Mutex
	reqs []contracts.InjectRequest
}

func newCaptureServer(t *testing.T) *captureServer {
	t.Helper()
	c := &captureServer{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body contracts.InjectRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		c.reqs = append(c.reqs, body)
		c.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *captureServer) addr() string {
	return strings.TrimPrefix(c.srv.URL, "http://")
}

func (c *captureServer) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.reqs)
}

type stubResolver map[string]string

func (s stubResolver) SessionAddr(sessionID string) (string, bool) {
	addr, ok := s[sessionID]
	return addr, ok
}

// stubBackend is a Fast Model backend that counts its digest calls
// (turndigest wraps the turns in <transcript>; title jobs don't) and its
// synthesis calls, which it answers with one create_task proposal.
type stubBackend struct {
	reply string

	mu         sync.Mutex
	calls      int
	synthCalls int
}

func (b *stubBackend) Complete(ctx context.Context, system, prompt, model string) (string, provider.Usage, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case strings.HasPrefix(prompt, "<transcript>"):
		b.calls++
	case strings.Contains(system, "background task synthesizer"):
		b.synthCalls++
		return `{"create_tasks":[{"title":"Add rate limiting"}]}`, provider.Usage{}, nil
	}
	return b.reply, provider.Usage{}, nil
}

func (b *stubBackend) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

func (b *stubBackend) synthCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.synthCalls
}

func setDigestDebounce(t *testing.T, data *dataclient.Client, ms int) {
	t.Helper()
	cfg, err := data.Config(context.Background())
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	cfg.DigestDebounceMS = ms
	cfg.FeatureFlags.LinkedSessions = true
	if err := data.UpdateConfig(context.Background(), &cfg); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
}

func jobQueuedCount(t *testing.T, data *dataclient.Client, sessionID, kind string) int {
	t.Helper()
	evs, err := data.Events(context.Background(), 0, sessionID, []string{"job.queued"})
	if err != nil {
		t.Fatalf("Events: %v", err)
	}
	n := 0
	for _, ev := range evs {
		var payload struct {
			Kind string `json:"kind"`
		}
		if err := json.Unmarshal(ev.Payload, &payload); err == nil && payload.Kind == kind {
			n++
		}
	}
	return n
}

// logTail captures the standard logger for one test.
type logTail struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *logTail) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(p)
}

func (l *logTail) count(s string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Count(l.buf.String(), s)
}

func captureLog(t *testing.T) *logTail {
	t.Helper()
	l := &logTail{}
	prev := log.Writer()
	log.SetOutput(l)
	t.Cleanup(func() { log.SetOutput(prev) })
	return l
}

// router is the event-driven half of a Router as main.go wires it: the
// title Watcher and the reactions Engine with every reactor.
type router struct {
	backend *stubBackend
	cancel  context.CancelFunc
	done    sync.WaitGroup
}

// startRouter boots one, waiting until both have subscribed (and the
// Engine has swept), so a turn appended next is a live one.
func startRouter(t *testing.T, data *dataclient.Client, logs *logTail, resolver stubResolver, reply string) *router {
	t.Helper()
	return startRouterWaking(t, data, logs, resolver, nil, reply)
}

// startRouterWaking is startRouter with a waker for dormant sessions.
func startRouterWaking(t *testing.T, data *dataclient.Client, logs *logTail, resolver stubResolver, waker job.SessionWaker, reply string) *router {
	t.Helper()
	r := &router{backend: &stubBackend{reply: reply}}
	jobs := job.New(data, fastmodel.NewWithBackend(r.backend, fastmodel.Config{}), registryclient.New(""))
	jobs.SetResolver(resolver)
	if waker != nil {
		jobs.SetWaker(waker)
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	titles, reactions := logs.count("digestwatch: subscribed to session.turn_ended"), logs.count("reactions: subscribed")
	r.done.Add(2)
	go func() { defer r.done.Done(); digestwatch.NewWatcher(data, jobs).Run(ctx) }()
	go func() { defer r.done.Done(); reaction.New(data, job.Reactors(jobs, endpointFastModel)...).Run(ctx) }()
	eventually(t, 5*time.Second, func() bool {
		return logs.count("digestwatch: subscribed to session.turn_ended") > titles &&
			(logs.count("reactions: subscribed") > reactions || logs.count("reactions: OFF") > 0)
	})
	time.Sleep(100 * time.Millisecond) // let the boot sweep finish
	t.Cleanup(r.stop)
	return r
}

// endpointFastModel resolves the Fast Model to an endpoint, so synthesis
// runs (the stub backend answers it).
func endpointFastModel(context.Context) (fastmodel.DynamicConfig, error) {
	return fastmodel.DynamicConfig{BaseURL: "http://fast-model.test"}, nil
}

func (r *router) stop() {
	r.cancel()
	r.done.Wait()
}

func endTurn(t *testing.T, data *dataclient.Client, sessionID, payload string) int64 {
	t.Helper()
	env := &contracts.Envelope{Type: contracts.TurnEnded, SessionID: sessionID, Payload: json.RawMessage(payload)}
	if err := data.Append(context.Background(), env); err != nil {
		t.Fatalf("Append: %v", err)
	}
	return env.Seq
}

const turnPayload = `{"delta":"user: hi\nassistant: did stuff\n"}`

type linkedPair struct {
	watched, leader contracts.Session
	link            contracts.Link
}

func newLinkedPair(t *testing.T, data *dataclient.Client, cadence contracts.LinkCadence) linkedPair {
	t.Helper()
	p := linkedPair{
		watched: mustCreateSession(t, data, contracts.Session{Name: "watched session"}),
		leader:  mustCreateSession(t, data, contracts.Session{Name: "leader session"}),
	}
	var err error
	p.link, err = data.CreateLink(context.Background(), contracts.LinkRequest{
		GrantingSessionID: p.leader.ID, SubjectSessionID: p.watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: cadence,
	})
	if err != nil {
		t.Fatalf("CreateLink: %v", err)
	}
	return p
}

func heldAndDiscarded(t *testing.T, data *dataclient.Client, sessionID string) (held, discarded []contracts.HeldUpdate) {
	t.Helper()
	h, err := data.HeldUpdates(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("HeldUpdates: %v", err)
	}
	return h.Held, h.Discarded
}

// A live turn end reaches the reading link's leader as a digest (the
// reaction) and spawns a title job (the Watcher) — the full seam from event
// append to delivery, wired the way main.go wires it.
func TestLiveTurnIsDigestedAndTitled(t *testing.T) {
	logs := captureLog(t)
	data := dataclient.New(datatest.Start(t), "router")
	setDigestDebounce(t, data, 0)
	p := newLinkedPair(t, data, contracts.CadencePerTurn)
	leader := newCaptureServer(t)
	startRouter(t, data, logs, stubResolver{p.leader.ID: leader.addr()}, "unused")

	endTurn(t, data, p.watched.ID, turnPayload)
	eventually(t, 5*time.Second, func() bool { return leader.count() == 1 })
	eventually(t, 5*time.Second, func() bool { return jobQueuedCount(t, data, p.watched.ID, job.SessionTitleKind) == 1 })
}

// A burst of a subject's turn ends inside the debounce window collapses
// into exactly one digest and delivery.
func TestBurstIsDebouncedIntoOneDigest(t *testing.T) {
	logs := captureLog(t)
	data := dataclient.New(datatest.Start(t), "router")
	setDigestDebounce(t, data, 150)
	p := newLinkedPair(t, data, contracts.CadencePerTurn)
	leader := newCaptureServer(t)
	r := startRouter(t, data, logs, stubResolver{p.leader.ID: leader.addr()}, "DIGEST: burst")

	for range 5 {
		endTurn(t, data, p.watched.ID, `{"delta":"user: hi\nassistant: `+strings.Repeat("did stuff ", 70)+`\n"}`)
		time.Sleep(20 * time.Millisecond)
	}
	eventually(t, 5*time.Second, func() bool { return leader.count() == 1 })
	time.Sleep(300 * time.Millisecond)
	if got := r.backend.count(); got != 1 {
		t.Fatalf("fast model calls = %d, want exactly 1", got)
	}
	if got := leader.count(); got != 1 {
		t.Fatalf("leader deliveries = %d, want exactly 1", got)
	}
}

// A turn whose entries were solely digest-attributed injections
// (digest_only) is never digested — a monitor's own forced turn must not
// self-amplify a monitor chain — but it is consumed: the marker moves.
func TestDigestOnlyTurnIsConsumedSilently(t *testing.T) {
	logs := captureLog(t)
	data := dataclient.New(datatest.Start(t), "router")
	setDigestDebounce(t, data, 0)
	p := newLinkedPair(t, data, contracts.CadencePerTurn)
	leader := newCaptureServer(t)
	r := startRouter(t, data, logs, stubResolver{p.leader.ID: leader.addr()}, "should not be called")

	seq := endTurn(t, data, p.watched.ID, `{"delta":"user: [digest from subject] did stuff\n","digest_only":true}`)
	eventually(t, 5*time.Second, func() bool {
		cur, err := data.ReactorCursor(context.Background(), contracts.ReactorDigest, p.link.ID)
		return err == nil && cur.ThroughSeq == seq
	})
	time.Sleep(200 * time.Millisecond)
	if r.backend.count() != 0 || leader.count() != 0 {
		t.Fatalf("digest_only turn: %d fast model calls, %d deliveries; want none", r.backend.count(), leader.count())
	}
}

// An unrelated event type spawns no job.
func TestWatcherIgnoresOtherEventTypes(t *testing.T) {
	logs := captureLog(t)
	data := dataclient.New(datatest.Start(t), "router")
	watched := mustCreateSession(t, data, contracts.Session{Name: "watched session"})
	startRouter(t, data, logs, stubResolver{}, "should not be called")

	if err := data.Append(context.Background(), &contracts.Envelope{
		Type: contracts.SessionActivityChanged, SessionID: watched.ID, Payload: json.RawMessage(`{}`),
	}); err != nil {
		t.Fatalf("Append: %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if n := jobQueuedCount(t, data, watched.ID, job.SessionTitleKind); n != 0 {
		t.Fatalf("title jobs for an unrelated envelope: %d, want none", n)
	}
}

// A Router start on a seeded log does nothing: no title jobs, no Fast Model
// calls, no digest rows — neither for history from before the links
// existed (their markers start at the head) nor for turns an earlier
// Router already digested.
func TestRestartOnSeededLogDoesNothing(t *testing.T) {
	logs := captureLog(t)
	data := dataclient.New(datatest.Start(t), "router")
	setDigestDebounce(t, data, 0)
	watched := mustCreateSession(t, data, contracts.Session{Name: "watched session"})
	for range 30 {
		endTurn(t, data, watched.ID, turnPayload)
	}
	sleeper := mustCreateSession(t, data, contracts.Session{Name: "sleeping leader"})
	onSignal := mustCreateSession(t, data, contracts.Session{Name: "on-signal leader"})
	for _, l := range []struct {
		leader  contracts.Session
		cadence contracts.LinkCadence
	}{{sleeper, contracts.CadencePerTurn}, {onSignal, contracts.CadenceOnSignal}} {
		if _, err := data.CreateLink(context.Background(), contracts.LinkRequest{
			GrantingSessionID: l.leader.ID, SubjectSessionID: watched.ID,
			Grants: []contracts.Grant{contracts.GrantRead}, Cadence: l.cadence,
		}); err != nil {
			t.Fatal(err)
		}
	}

	first := startRouter(t, data, logs, stubResolver{}, "DIGEST: once")
	time.Sleep(300 * time.Millisecond)
	if n := first.backend.count(); n != 0 {
		t.Fatalf("history from before the links was digested: %d calls", n)
	}
	endTurn(t, data, watched.ID, turnPayload) // one live turn, digested once
	eventually(t, 5*time.Second, func() bool {
		held, _ := heldAndDiscarded(t, data, sleeper.ID)
		return len(held) == 1
	})
	first.stop()
	titles := jobQueuedCount(t, data, watched.ID, job.SessionTitleKind)
	head, _ := data.EventsHead(context.Background())

	second := startRouter(t, data, logs, stubResolver{}, "DIGEST: again")
	time.Sleep(300 * time.Millisecond)
	if n := second.backend.count(); n != 0 {
		t.Fatalf("restart made %d fast model calls, want 0", n)
	}
	if n := jobQueuedCount(t, data, watched.ID, job.SessionTitleKind); n != titles {
		t.Fatalf("restart spawned %d title jobs, want 0", n-titles)
	}
	if held, _ := heldAndDiscarded(t, data, sleeper.ID); len(held) != 1 {
		t.Fatalf("held after restart = %d, want still 1", len(held))
	}
	evs, _ := data.Events(context.Background(), head, "", []string{"job.queued", "session.updated"})
	if len(evs) != 0 {
		t.Fatalf("restart appended %d job/mailbox events: %+v", len(evs), evs)
	}
}

// A discarded digest is never proposed again by a restart, discarded in any
// order; a restored one stays the one row, and no restart adds another.
func TestDiscardThenRestartNeverReproposes(t *testing.T) {
	logs := captureLog(t)
	data := dataclient.New(datatest.Start(t), "router")
	setDigestDebounce(t, data, 0)
	p := newLinkedPair(t, data, contracts.CadencePerTurn) // leader asleep: rows are held

	r := startRouter(t, data, logs, stubResolver{}, "unused")
	for i := 1; i <= 3; i++ {
		endTurn(t, data, p.watched.ID, turnPayload)
		eventually(t, 5*time.Second, func() bool {
			held, _ := heldAndDiscarded(t, data, p.leader.ID)
			return len(held) == i
		})
	}
	r.stop()
	held, _ := heldAndDiscarded(t, data, p.leader.ID)
	ids := []int64{held[0].ID, held[1].ID, held[2].ID}

	for _, order := range [][]int64{{ids[2]}, {ids[0]}, {ids[1]}} { // out of order
		if _, err := data.DiscardLinkDigests(context.Background(), order); err != nil {
			t.Fatal(err)
		}
		startRouter(t, data, logs, stubResolver{}, "unused").stop()
		held, discarded := heldAndDiscarded(t, data, p.leader.ID)
		if len(held)+len(discarded) != 3 {
			t.Fatalf("after discarding %v and a restart: %d held + %d discarded, want 3 rows in all", order, len(held), len(discarded))
		}
	}
	if _, err := data.RestoreLinkDigests(context.Background(), []int64{ids[1]}); err != nil {
		t.Fatal(err)
	}
	startRouter(t, data, logs, stubResolver{}, "unused").stop()
	held, discarded := heldAndDiscarded(t, data, p.leader.ID)
	if len(held) != 1 || held[0].ID != ids[1] || len(discarded) != 2 {
		t.Fatalf("after restore and a restart: held %+v, discarded %d; want only the restored row", held, len(discarded))
	}
}

// A turn that ends while the Router is down is digested once, on boot; a
// further restart doesn't digest it again.
func TestTurnEndedWhileDownIsDigestedOnceOnBoot(t *testing.T) {
	logs := captureLog(t)
	data := dataclient.New(datatest.Start(t), "router")
	setDigestDebounce(t, data, 0)
	p := newLinkedPair(t, data, contracts.CadenceOnSignal)

	seq := endTurn(t, data, p.watched.ID, turnPayload) // no Router running
	r := startRouter(t, data, logs, stubResolver{}, "unused")
	eventually(t, 5*time.Second, func() bool {
		cur, err := data.ReactorCursor(context.Background(), contracts.ReactorDigest, p.link.ID)
		return err == nil && cur.ThroughSeq == seq
	})
	r.stop()
	startRouter(t, data, logs, stubResolver{}, "unused").stop()
	rows, err := data.DrainLinkDigests(context.Background(), p.link.ID)
	if err != nil || len(rows) != 1 {
		t.Fatalf("mailbox = %+v, %v; want the turn digested exactly once", rows, err)
	}
}

// Version skew: against a Data Service without reactor markers the Router
// logs it and runs no reactions — no digest, no replay — while titles
// still work.
func TestOldDataServiceRunsNoReactions(t *testing.T) {
	logs := captureLog(t)
	base := datatest.Start(t)
	target, _ := url.Parse(base)
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.FlushInterval = -1 // stream events through
	old := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/reactor-cursors") {
			http.NotFound(w, r)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(old.Close)
	data := dataclient.New(old.URL, "router")
	setDigestDebounce(t, data, 0)
	p := newLinkedPair(t, data, contracts.CadenceOnSignal)

	r := startRouter(t, data, logs, stubResolver{}, "DIGEST: should not happen")
	if logs.count("reactions: OFF") == 0 {
		t.Fatal("skew not logged")
	}
	endTurn(t, data, p.watched.ID, turnPayload)
	eventually(t, 5*time.Second, func() bool { return jobQueuedCount(t, data, p.watched.ID, job.SessionTitleKind) == 1 })
	time.Sleep(200 * time.Millisecond)
	if r.backend.count() != 0 {
		t.Fatalf("fast model called %d times against an old Data Service", r.backend.count())
	}
	if rows, _ := data.DrainLinkDigests(context.Background(), p.link.ID); len(rows) != 0 {
		t.Fatalf("digest rows written against an old Data Service: %+v", rows)
	}
}
