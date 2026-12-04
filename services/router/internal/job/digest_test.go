package job_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	"github.com/drewkidwell/mads/services/router/internal/job"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
)

func enableLinkedSessions(t *testing.T, data *dataclient.Client) {
	t.Helper()
	cfg, err := data.Config(context.Background())
	if err != nil {
		t.Fatalf("Config: %v", err)
	}
	cfg.FeatureFlags.LinkedSessions = true
	if err := data.UpdateConfig(context.Background(), &cfg); err != nil {
		t.Fatalf("UpdateConfig: %v", err)
	}
}

func mustCreateLink(t *testing.T, c *dataclient.Client, req contracts.LinkRequest) contracts.Link {
	t.Helper()
	l, err := c.CreateLink(context.Background(), req)
	if err != nil {
		t.Fatalf("create link: %v", err)
	}
	return l
}

// captureServer stands in for a monitor session's child process, recording
// every /inject delivery it receives.
type captureServer struct {
	srv *httptest.Server

	mu   sync.Mutex
	reqs []contracts.InjectRequest
}

func newCaptureServer(t *testing.T, status int) *captureServer {
	t.Helper()
	c := &captureServer{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body contracts.InjectRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		c.mu.Lock()
		c.reqs = append(c.reqs, body)
		c.mu.Unlock()
		w.WriteHeader(status)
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

func (c *captureServer) requests() []contracts.InjectRequest {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]contracts.InjectRequest, len(c.reqs))
	copy(out, c.reqs)
	return out
}

// stubResolver maps session IDs to fixed addresses, standing in for the
// Supervisor's live child tracking.
type stubResolver map[string]string

func (s stubResolver) SessionAddr(sessionID string) (string, bool) {
	addr, ok := s[sessionID]
	return addr, ok
}

// longDelta is a turn too long for turndigest's short-verbatim path, so
// a digest of it reaches the (fake) Fast Model.
var longDelta = "user: hi\nassistant: " + strings.Repeat("did stuff ", 70) + "\n"

// countingBackend is a fastmodel.Backend that counts calls, so tests can
// assert the compression step was (or wasn't) reached.
type countingBackend struct {
	reply string

	mu      sync.Mutex
	calls   int
	systems []string
	prompts []string
}

func (b *countingBackend) Complete(ctx context.Context, system, prompt, model string) (string, provider.Usage, error) {
	b.mu.Lock()
	b.calls++
	b.systems = append(b.systems, system)
	b.prompts = append(b.prompts, prompt)
	b.mu.Unlock()
	return b.reply, provider.Usage{}, nil
}

func (b *countingBackend) count() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.calls
}

// endTurns appends one session.turn_ended per delta on subject, as its
// runner does, and returns their seqs.
func endTurns(t *testing.T, data *dataclient.Client, subject string, deltas ...string) []int64 {
	t.Helper()
	var seqs []int64
	for _, d := range deltas {
		payload, _ := json.Marshal(map[string]string{"delta": d})
		env := &contracts.Envelope{Type: contracts.TurnEnded, SessionID: subject, Payload: payload}
		if err := data.Append(context.Background(), env); err != nil {
			t.Fatalf("append turn_ended: %v", err)
		}
		seqs = append(seqs, env.Seq)
	}
	return seqs
}

// reconcileDigests reconciles every digest key on subject once, in turn,
// with one reactor (so they share one compression, as the Engine's
// near-simultaneous reconciles do), and returns each link's outcome.
func reconcileDigests(t *testing.T, data *dataclient.Client, r *job.DigestReactor, subject string) map[string]reaction.Outcome {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	keys, err := r.Keys(ctx, contracts.Envelope{SessionID: subject})
	if err != nil {
		t.Fatalf("Keys: %v", err)
	}
	out := map[string]reaction.Outcome{}
	for _, k := range keys {
		out[k] = reaction.ReconcileOnce(ctx, data, r, k)
	}
	return out
}

// digestTurnsEnded is endTurns then reconcileDigests with a fresh reactor
// over runner.
func digestTurnsEnded(t *testing.T, data *dataclient.Client, runner *job.Runner, subject string, deltas ...string) map[string]reaction.Outcome {
	t.Helper()
	endTurns(t, data, subject, deltas...)
	return reconcileDigests(t, data, job.NewDigestReactor(runner), subject)
}

func marker(t *testing.T, data *dataclient.Client, linkID string) int64 {
	t.Helper()
	cur, err := data.ReactorCursor(context.Background(), contracts.ReactorDigest, linkID)
	if err != nil {
		t.Fatalf("ReactorCursor: %v", err)
	}
	return cur.ThroughSeq
}

func heldCount(t *testing.T, data *dataclient.Client, sessionID string) int {
	t.Helper()
	held, err := data.HeldUpdates(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("HeldUpdates: %v", err)
	}
	return len(held.Held)
}

// A watched turn's digest reaches every per_turn read link's monitor
// exactly once, with correct attribution, and skips manual-only and
// non-read links entirely — whose markers still move past the turn.
func TestDigestDeliversToPerTurnReadersOnly(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	enableLinkedSessions(t, data)

	watched := mustCreateSession(t, data, contracts.Session{Name: "watched session"})
	monitorPerTurn := mustCreateSession(t, data, contracts.Session{Name: "per-turn monitor"})
	monitorManual := mustCreateSession(t, data, contracts.Session{Name: "manual-only monitor"})
	injectOnly := mustCreateSession(t, data, contracts.Session{Name: "inject-only link"})

	linkPerTurn := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: monitorPerTurn.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadencePerTurn,
	})
	linkManual := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: monitorManual.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadenceManualOnly,
	})
	linkInject := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: injectOnly.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantInject},
	})

	perTurnServer := newCaptureServer(t, http.StatusAccepted)
	manualServer := newCaptureServer(t, http.StatusAccepted)
	injectOnlyServer := newCaptureServer(t, http.StatusAccepted)

	backend := &countingBackend{reply: "DIGEST: compressed digest"}
	fm := fastmodel.NewWithBackend(backend, fastmodel.Config{})

	runner := job.New(data, fm, registryclient.New(""))
	runner.SetResolver(stubResolver{
		monitorPerTurn.ID: perTurnServer.addr(),
		monitorManual.ID:  manualServer.addr(),
		injectOnly.ID:     injectOnlyServer.addr(),
	})

	seqs := endTurns(t, data, watched.ID, longDelta)
	reconcileDigests(t, data, job.NewDigestReactor(runner), watched.ID)

	if got := perTurnServer.count(); got != 1 {
		t.Fatalf("per-turn monitor received %d deliveries, want 1", got)
	}
	if got := manualServer.count(); got != 0 {
		t.Fatalf("manual-only monitor received %d deliveries, want 0", got)
	}
	if got := injectOnlyServer.count(); got != 0 {
		t.Fatalf("inject-only link's session received %d deliveries, want 0", got)
	}
	if got := backend.count(); got != 1 {
		t.Fatalf("fast model called %d times, want 1", got)
	}
	for _, l := range []contracts.Link{linkPerTurn, linkManual, linkInject} {
		if got := marker(t, data, l.ID); got != seqs[0] {
			t.Errorf("link %s marker = %d, want %d (past the turn, delivered or not)", l.ID, got, seqs[0])
		}
	}
	// The awake leader's inject landed, so its held row is gone again.
	if n := heldCount(t, data, monitorPerTurn.ID); n != 0 {
		t.Errorf("per-turn monitor still holds %d updates after a delivered inject", n)
	}

	reqs := perTurnServer.requests()
	if !strings.HasPrefix(reqs[0].Text, "compressed digest") {
		t.Errorf("delivered text = %q, want it to open with the compressed digest", reqs[0].Text)
	}
	if !strings.Contains(reqs[0].Text, "reply with exactly NOOP") {
		t.Errorf("delivered text = %q, want the noop instruction framing", reqs[0].Text)
	}
	if reqs[0].Attribution.LinkID != linkPerTurn.ID {
		t.Errorf("attribution link id = %q, want %q", reqs[0].Attribution.LinkID, linkPerTurn.ID)
	}
	if reqs[0].Attribution.SourceName != watched.Name {
		t.Errorf("attribution source name = %q, want %q (the watched session's name)", reqs[0].Attribution.SourceName, watched.Name)
	}

	// Reconciling again owes nothing: no second call, no second delivery.
	reconcileDigests(t, data, job.NewDigestReactor(runner), watched.ID)
	if backend.count() != 1 || perTurnServer.count() != 1 {
		t.Fatalf("a second reconcile re-digested: %d calls, %d deliveries", backend.count(), perTurnServer.count())
	}
}

// Links on one subject at the same marker share one Fast Model call.
func TestDigestLinksShareOneCompression(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	enableLinkedSessions(t, data)

	watched := mustCreateSession(t, data, contracts.Session{Name: "watched"})
	var addrs = stubResolver{}
	var servers []*captureServer
	for i := range 3 {
		m := mustCreateSession(t, data, contracts.Session{Name: fmt.Sprintf("monitor %d", i)})
		mustCreateLink(t, data, contracts.LinkRequest{
			GrantingSessionID: m.ID, SubjectSessionID: watched.ID,
			Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadencePerTurn,
		})
		srv := newCaptureServer(t, http.StatusAccepted)
		addrs[m.ID] = srv.addr()
		servers = append(servers, srv)
	}
	backend := &countingBackend{reply: "DIGEST: shared"}
	runner := job.New(data, fastmodel.NewWithBackend(backend, fastmodel.Config{}), registryclient.New(""))
	runner.SetResolver(addrs)

	endTurns(t, data, watched.ID, longDelta)
	r := job.NewDigestReactor(runner)
	keys, _ := r.Keys(context.Background(), contracts.Envelope{SessionID: watched.ID})
	var wg sync.WaitGroup
	for _, k := range keys {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reaction.ReconcileOnce(context.Background(), data, r, k)
		}()
	}
	wg.Wait()
	if got := backend.count(); got != 1 {
		t.Fatalf("fast model called %d times for 3 links at one marker, want 1", got)
	}
	for i, srv := range servers {
		if srv.count() != 1 {
			t.Errorf("monitor %d received %d deliveries, want 1", i, srv.count())
		}
	}
}

// A subject with only a manual-only read link gets no digest pushed, and —
// the cheap early exit — the fast model is never even called; the marker
// still moves.
func TestDigestManualOnlySkipsCompressionEntirely(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	enableLinkedSessions(t, data)

	watched := mustCreateSession(t, data, contracts.Session{Name: "watched session"})
	monitor := mustCreateSession(t, data, contracts.Session{Name: "manual-only monitor"})
	link := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: monitor.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadenceManualOnly,
	})

	monitorServer := newCaptureServer(t, http.StatusAccepted)
	backend := &countingBackend{reply: "should never be produced"}
	fm := fastmodel.NewWithBackend(backend, fastmodel.Config{})

	runner := job.New(data, fm, registryclient.New(""))
	runner.SetResolver(stubResolver{monitor.ID: monitorServer.addr()})

	seqs := endTurns(t, data, watched.ID, "user: hi\n")
	reconcileDigests(t, data, job.NewDigestReactor(runner), watched.ID)

	if got := monitorServer.count(); got != 0 {
		t.Fatalf("manual-only monitor received %d deliveries, want 0", got)
	}
	if got := backend.count(); got != 0 {
		t.Fatalf("fast model called %d times, want 0 (manual-only should skip compression entirely)", got)
	}
	if got := marker(t, data, link.ID); got != seqs[0] {
		t.Fatalf("manual-only marker = %d, want %d", got, seqs[0])
	}
}

// One monitor's inject failing must not affect delivery to the other: the
// failed one's digest stays a held update for its next turn, the delivered
// one's row is removed.
func TestDigestObserverFailureDoesNotAffectOthers(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	enableLinkedSessions(t, data)

	watched := mustCreateSession(t, data, contracts.Session{Name: "watched session"})
	goodMonitor := mustCreateSession(t, data, contracts.Session{Name: "good monitor"})
	badMonitor := mustCreateSession(t, data, contracts.Session{Name: "bad monitor"})

	mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: goodMonitor.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadencePerTurn,
	})
	badLink := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: badMonitor.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadencePerTurn,
	})

	goodServer := newCaptureServer(t, http.StatusAccepted)
	badServer := newCaptureServer(t, http.StatusInternalServerError)

	backend := &countingBackend{reply: "DIGEST: compressed digest"}
	fm := fastmodel.NewWithBackend(backend, fastmodel.Config{})

	runner := job.New(data, fm, registryclient.New(""))
	runner.SetResolver(stubResolver{
		goodMonitor.ID: goodServer.addr(),
		badMonitor.ID:  badServer.addr(),
	})

	seqs := endTurns(t, data, watched.ID, "user: hi\n")
	outcomes := reconcileDigests(t, data, job.NewDigestReactor(runner), watched.ID)

	if got := goodServer.count(); got != 1 {
		t.Fatalf("good monitor received %d deliveries, want 1 (the other observer's failure must not affect it)", got)
	}
	if n := heldCount(t, data, goodMonitor.ID); n != 0 {
		t.Errorf("good monitor holds %d updates, want 0 (its inject landed)", n)
	}
	held, err := data.HeldUpdates(context.Background(), badMonitor.ID)
	if err != nil || len(held.Held) != 1 || held.Held[0].Text != "user: hi\n" {
		t.Fatalf("bad monitor held = %+v, %v; want the digest held for its next turn", held, err)
	}
	if c, ok := outcomes[badLink.ID].(reaction.Consumed); !ok || !c.Moved {
		t.Fatalf("failed inject outcome = %#v, want consumed: the held row is the delivery", outcomes[badLink.ID])
	}
	if got := marker(t, data, badLink.ID); got != seqs[0] {
		t.Fatalf("bad link marker = %d, want %d", got, seqs[0])
	}
}

// A digest covers at most the 20 most recent owed turns; the older owed
// turns are consumed with it (docs/REACTIONS-DESIGN.md decision 5), and
// digest_only turns are left out silently.
func TestDigestCapsAtTwentyRecentTurns(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	enableLinkedSessions(t, data)

	watched := mustCreateSession(t, data, contracts.Session{Name: "watched"})
	monitor := mustCreateSession(t, data, contracts.Session{Name: "monitor"})
	link := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: monitor.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadenceOnSignal,
	})
	backend := &countingBackend{reply: "DIGEST: caught up"}
	runner := job.New(data, fastmodel.NewWithBackend(backend, fastmodel.Config{}), registryclient.New(""))

	var deltas []string
	for i := 1; i <= 25; i++ {
		deltas = append(deltas, fmt.Sprintf("user: question-%02d\nassistant: answer-%02d\n", i, i))
	}
	seqs := endTurns(t, data, watched.ID, deltas...)
	// A monitor's own forced turn, last: owed, but never digested.
	payload, _ := json.Marshal(map[string]any{"delta": "user: forced-turn\n", "digest_only": true})
	forced := &contracts.Envelope{Type: contracts.TurnEnded, SessionID: watched.ID, Payload: payload}
	if err := data.Append(context.Background(), forced); err != nil {
		t.Fatal(err)
	}
	reconcileDigests(t, data, job.NewDigestReactor(runner), watched.ID)

	backend.mu.Lock()
	prompt := strings.Join(backend.prompts, "\n")
	backend.mu.Unlock()
	if backend.count() != 1 {
		t.Fatalf("fast model called %d times, want 1", backend.count())
	}
	for i := 1; i <= 5; i++ {
		if strings.Contains(prompt, fmt.Sprintf("question-%02d", i)) {
			t.Errorf("turn %d is past the cap but was digested", i)
		}
	}
	for i := 6; i <= 25; i++ {
		if !strings.Contains(prompt, fmt.Sprintf("question-%02d", i)) {
			t.Errorf("turn %d is within the cap but missing from the digest", i)
		}
	}
	if strings.Contains(prompt, "forced-turn") {
		t.Error("a digest_only turn was digested")
	}
	rows, err := data.DrainLinkDigests(context.Background(), link.ID)
	if err != nil || len(rows) != 1 || rows[0].FromSeq != seqs[5] || rows[0].ToSeq != seqs[24] {
		t.Fatalf("rows = %+v, %v; want one covering seqs %d..%d", rows, err, seqs[5], seqs[24])
	}
	if got := marker(t, data, link.ID); got != forced.Seq {
		t.Fatalf("marker = %d, want %d (every owed turn consumed, the forced one too)", got, forced.Seq)
	}
}

// scriptedBackend answers each call with err (if set) or reply.
type scriptedBackend struct {
	reply string
	err   error
	calls int
	mu    sync.Mutex
}

func (b *scriptedBackend) Complete(ctx context.Context, system, prompt, model string) (string, provider.Usage, error) {
	b.mu.Lock()
	b.calls++
	b.mu.Unlock()
	return b.reply, provider.Usage{}, b.err
}

// Permanent failures — no Fast Model backend, a reply without the digest
// marker — consume the owed turns: the marker moves and nothing is
// delivered or stored (docs/REACTIONS-DESIGN.md decision 4). Short turns
// never needed the model and still go verbatim.
func TestDigestPermanentFailuresConsume(t *testing.T) {
	for _, tc := range []struct {
		name string
		fm   *fastmodel.Runner
	}{
		{"unconfigured", unconfiguredFastModel()},
		{"rejected", fastmodel.NewWithBackend(&scriptedBackend{reply: "Could you share the transcript?"}, fastmodel.Config{})},
		{"empty", fastmodel.NewWithBackend(&scriptedBackend{reply: "DIGEST:   "}, fastmodel.Config{})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := datatest.Start(t)
			data := dataclient.New(base, "router")
			enableLinkedSessions(t, data)
			watched := mustCreateSession(t, data, contracts.Session{Name: "watched"})
			monitor := mustCreateSession(t, data, contracts.Session{Name: "monitor"})
			link := mustCreateLink(t, data, contracts.LinkRequest{
				GrantingSessionID: monitor.ID, SubjectSessionID: watched.ID,
				Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadencePerTurn,
			})
			server := newCaptureServer(t, http.StatusAccepted)
			runner := job.New(data, tc.fm, registryclient.New(""))
			runner.SetResolver(stubResolver{monitor.ID: server.addr()})

			seqs := endTurns(t, data, watched.ID, longDelta)
			out := reconcileDigests(t, data, job.NewDigestReactor(runner), watched.ID)[link.ID]
			if _, ok := out.(reaction.Consumed); !ok {
				t.Fatalf("outcome = %#v, want Consumed", out)
			}
			if got := marker(t, data, link.ID); got != seqs[0] {
				t.Fatalf("marker = %d, want %d", got, seqs[0])
			}
			if server.count() != 0 || heldCount(t, data, monitor.ID) != 0 {
				t.Fatalf("delivered %d, held %d; want nothing", server.count(), heldCount(t, data, monitor.ID))
			}

			// A short turn never needs the model: verbatim, whatever the backend.
			endTurns(t, data, watched.ID, "user: hi\nassistant: done\n")
			reconcileDigests(t, data, job.NewDigestReactor(runner), watched.ID)
			if server.count() != 1 || !strings.HasPrefix(server.requests()[0].Text, "user: hi") {
				t.Fatalf("short turn deliveries = %+v, want it verbatim", server.requests())
			}
		})
	}
}

// Temporary failures keep the turns owed: a 429 retries after its
// RetryAfter, a network error after the Engine's backoff; the marker stays
// put and nothing is written. The next reconcile, with the backend back,
// digests them once.
func TestDigestTemporaryFailuresRetry(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		after time.Duration
	}{
		{"rate limited", &provider.RateLimitError{RetryAfter: 7 * time.Second, Message: "slow down"}, 7 * time.Second},
		{"network", errors.New("post http://spark:11434/v1/chat/completions: dial tcp: connection refused"), 0},
		{"5xx", errors.New("endpoint http://spark: status 502: bad gateway"), 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := datatest.Start(t)
			data := dataclient.New(base, "router")
			enableLinkedSessions(t, data)
			watched := mustCreateSession(t, data, contracts.Session{Name: "watched"})
			monitor := mustCreateSession(t, data, contracts.Session{Name: "monitor"})
			link := mustCreateLink(t, data, contracts.LinkRequest{
				GrantingSessionID: monitor.ID, SubjectSessionID: watched.ID,
				Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadenceOnSignal,
			})
			backend := &scriptedBackend{err: tc.err}
			runner := job.New(data, fastmodel.NewWithBackend(backend, fastmodel.Config{}), registryclient.New(""))
			before := marker(t, data, link.ID)

			out := digestTurnsEnded(t, data, runner, watched.ID, longDelta)[link.ID]
			retry, ok := out.(reaction.Retry)
			if !ok || retry.After != tc.after {
				t.Fatalf("outcome = %#v, want Retry after %s", out, tc.after)
			}
			if got := marker(t, data, link.ID); got != before {
				t.Fatalf("marker moved to %d on a temporary failure", got)
			}
			if rows, _ := data.DrainLinkDigests(context.Background(), link.ID); len(rows) != 0 {
				t.Fatalf("rows written on a temporary failure: %+v", rows)
			}

			backend.mu.Lock()
			backend.err, backend.reply = nil, "DIGEST: recovered"
			backend.mu.Unlock()
			reconcileDigests(t, data, job.NewDigestReactor(runner), watched.ID)
			rows, _ := data.DrainLinkDigests(context.Background(), link.ID)
			if len(rows) != 1 || rows[0].Text != "recovered" {
				t.Fatalf("after recovery rows = %+v, want the digest once", rows)
			}
		})
	}
}

// statusEndpoint is an OpenAI-compatible endpoint that answers every call
// with status (and a Retry-After for a 429).
func statusEndpoint(t *testing.T, status int) *fastmodel.Runner {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "7")
		}
		http.Error(w, "nope", status)
	}))
	t.Cleanup(srv.Close)
	return fastmodel.New(nil, fastmodel.Config{BaseURL: srv.URL})
}

// An endpoint's 4xx other than 429 and 408 (a bad key, a prompt past the
// context length) is permanent: the owed turns are consumed at once,
// nothing delivered. A 429, a 408 and a 5xx from the same endpoint stay
// owed.
func TestDigestEndpointStatusClassified(t *testing.T) {
	for _, tc := range []struct {
		status  int
		consume bool
		after   time.Duration
	}{
		{http.StatusUnauthorized, true, 0},
		{http.StatusBadRequest, true, 0},
		{http.StatusNotFound, true, 0},
		{http.StatusTooManyRequests, false, 7 * time.Second},
		{http.StatusRequestTimeout, false, 0},
		{http.StatusBadGateway, false, 0},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			data := dataclient.New(datatest.Start(t), "router")
			enableLinkedSessions(t, data)
			watched := mustCreateSession(t, data, contracts.Session{Name: "watched"})
			monitor := mustCreateSession(t, data, contracts.Session{Name: "monitor"})
			link := mustCreateLink(t, data, contracts.LinkRequest{
				GrantingSessionID: monitor.ID, SubjectSessionID: watched.ID,
				Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadenceOnSignal,
			})
			runner := job.New(data, statusEndpoint(t, tc.status), registryclient.New(""))
			before := marker(t, data, link.ID)

			out := digestTurnsEnded(t, data, runner, watched.ID, longDelta)[link.ID]
			got := marker(t, data, link.ID)
			if tc.consume {
				if _, ok := out.(reaction.Consumed); !ok || got == before {
					t.Fatalf("outcome = %#v, marker %d -> %d; want Consumed past the turn", out, before, got)
				}
			} else if retry, ok := out.(reaction.Retry); !ok || retry.After != tc.after || got != before {
				t.Fatalf("outcome = %#v, marker %d -> %d; want Retry after %s, marker put", out, before, got, tc.after)
			}
			if n := heldCount(t, data, monitor.ID); n != 0 {
				t.Fatalf("held %d digests on a failed call, want none", n)
			}
		})
	}
}

// barrierBackend holds every call until n have arrived, so two reconciles
// are sure to overlap.
type barrierBackend struct {
	n       int
	mu      sync.Mutex
	arrived int
	all     chan struct{}
}

func (b *barrierBackend) Complete(ctx context.Context, system, prompt, model string) (string, provider.Usage, error) {
	b.mu.Lock()
	b.arrived++
	if b.arrived == b.n {
		close(b.all)
	}
	b.mu.Unlock()
	select {
	case <-b.all:
	case <-time.After(5 * time.Second):
	}
	return "DIGEST: raced", provider.Usage{}, nil
}

// Two reconciles racing on one link (two Routers overlapping, each with its
// own reactor) write exactly one row: the marker's compare-and-set lets one
// win, and the other drops its result.
func TestDigestRacingReconcilesWriteOneRow(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	enableLinkedSessions(t, data)
	watched := mustCreateSession(t, data, contracts.Session{Name: "watched"})
	monitor := mustCreateSession(t, data, contracts.Session{Name: "monitor"})
	link := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: monitor.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadencePerTurn,
	})
	seqs := endTurns(t, data, watched.ID, longDelta)

	backend := &barrierBackend{n: 2, all: make(chan struct{})}
	var wg sync.WaitGroup
	outs := make([]reaction.Outcome, 2)
	for i := range 2 {
		runner := job.New(data, fastmodel.NewWithBackend(backend, fastmodel.Config{}), registryclient.New(""))
		r := job.NewDigestReactor(runner)
		wg.Add(1)
		go func() {
			defer wg.Done()
			outs[i] = reaction.ReconcileOnce(context.Background(), data, r, link.ID)
		}()
	}
	wg.Wait()
	if n := heldCount(t, data, monitor.ID); n != 1 {
		t.Fatalf("held rows = %d, want exactly 1 from two racing reconciles", n)
	}
	if got := marker(t, data, link.ID); got != seqs[0] {
		t.Fatalf("marker = %d, want %d", got, seqs[0])
	}
	for i, o := range outs {
		if c, ok := o.(reaction.Consumed); !ok || !c.Moved {
			t.Errorf("reconcile %d outcome = %#v, want consumed", i, o)
		}
	}
}

// A delivered digest's held row is removed even when the reconcile's
// context is cancelled (a shutdown) just as the inject lands: otherwise
// the leader would get the digest again at its next start.
func TestDigestDeliveredRowRemovedDespiteCancel(t *testing.T) {
	base := datatest.Start(t)
	target, _ := url.Parse(base)
	proxy := httputil.NewSingleHostReverseProxy(target)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	shutdown := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodDelete && strings.HasPrefix(r.URL.Path, "/link-digests/") {
			cancel() // the Router shuts down as the removal starts
			select {
			case <-r.Context().Done():
				return // the caller gave up: the row stays
			case <-time.After(300 * time.Millisecond):
			}
		}
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(shutdown.Close)
	data := dataclient.New(base, "router")
	enableLinkedSessions(t, data)
	watched := mustCreateSession(t, data, contracts.Session{Name: "watched"})
	leader := mustCreateSession(t, data, contracts.Session{Name: "leader"})
	link := mustCreateLink(t, data, contracts.LinkRequest{
		GrantingSessionID: leader.ID, SubjectSessionID: watched.ID,
		Grants: []contracts.Grant{contracts.GrantRead}, Cadence: contracts.CadencePerTurn,
	})
	server := newCaptureServer(t, http.StatusAccepted)
	runner := job.New(dataclient.New(shutdown.URL, "router"), fastmodel.NewWithBackend(&countingBackend{reply: "DIGEST: d"}, fastmodel.Config{}), registryclient.New(""))
	runner.SetResolver(stubResolver{leader.ID: server.addr()})

	endTurns(t, data, watched.ID, longDelta)
	reaction.ReconcileOnce(ctx, data, job.NewDigestReactor(runner), link.ID)
	if server.count() != 1 {
		t.Fatalf("%d deliveries, want 1", server.count())
	}
	if n := heldCount(t, data, leader.ID); n != 0 {
		t.Fatalf("the leader still holds %d update(s) after a delivered inject: it would get the digest twice", n)
	}
}
