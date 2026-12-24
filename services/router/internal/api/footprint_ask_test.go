package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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
	"github.com/drewkidwell/mads/pkg/linkwrap"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// fakeSender is the fake supervisor/session: it records the question and
// the tool refresh, and fails on demand. Nothing is ever woken.
type fakeSender struct {
	mu        sync.Mutex
	delivered []contracts.InjectRequest
	to        []string
	refreshed []string
	err       error
}

func (f *fakeSender) Deliver(_ context.Context, id string, req contracts.InjectRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return f.err
	}
	f.to, f.delivered = append(f.to, id), append(f.delivered, req)
	return nil
}

func (f *fakeSender) RefreshTools(id string) {
	f.mu.Lock()
	f.refreshed = append(f.refreshed, id)
	f.mu.Unlock()
}

func (f *fakeSender) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.delivered)
}

// fakeClassifier is the fake FastModel for the fallback.
type fakeClassifier struct {
	mu    sync.Mutex
	got   []string
	reply func(text string) (answer, reason string, err error)
}

func (c *fakeClassifier) Classify(_ context.Context, work, text string) (string, string, error) {
	c.mu.Lock()
	c.got = append(c.got, work+"|"+text)
	c.mu.Unlock()
	return c.reply(text)
}

type askEnv struct {
	srv    *httptest.Server
	data   *dataclient.Client
	fp     *api.Footprint
	sender *fakeSender
	asked  string // the session that owns the "stale" work
	other  string // an unrelated session
	clock  *atomic.Int64
}

type askOpts struct {
	classifier api.FootprintAskClassifier
	expired    bool
	// calls, when set, counts the Data Service requests the ask sweep makes
	// (the asks table and the event log).
	calls *atomic.Int64
	// before runs once the sessions exist and before Footprint boots: it
	// seeds what a previous Router left behind.
	before func(t *testing.T, data *dataclient.Client, asked string)
	// at is the starting clock (zero: 2026-12-20 12:00 UTC).
	at time.Time
}

func newAskEnv(t *testing.T, o askOpts) *askEnv {
	t.Helper()
	base := datatest.Start(t)
	if o.calls != nil {
		target, _ := url.Parse(base)
		proxy := httputil.NewSingleHostReverseProxy(target)
		counter := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if strings.HasPrefix(r.URL.Path, "/footprint/asks") || r.URL.Path == "/events" {
				o.calls.Add(1)
			}
			proxy.ServeHTTP(w, r)
		}))
		t.Cleanup(counter.Close)
		base = counter.URL
	}
	data := dataclient.New(base, "router")
	ctx := context.Background()
	mkSession := func(name string) string {
		s := &contracts.Session{Name: name, Provider: "fake", ProviderRef: "ref-" + name, Dir: t.TempDir()}
		if err := data.CreateSession(ctx, s); err != nil {
			t.Fatal(err)
		}
		if err := data.SetSessionActivity(ctx, s.ID, contracts.SessionInactive); err != nil {
			t.Fatal(err)
		}
		return s.ID
	}
	asked, other := mkSession("Asleep"), mkSession("Other")

	t0 := o.at
	if t0.IsZero() {
		t0 = time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	}
	clock := &atomic.Int64{}
	clock.Store(t0.UnixNano())
	now := func() time.Time { return time.Unix(0, clock.Load()).UTC() }

	sha := strings.Repeat("a", 40)
	old := t0.Add(-30 * 24 * time.Hour)
	mk := func(branch, verdict string, owner contracts.FootprintOwner) contracts.FootprintItem {
		return contracts.FootprintItem{
			ID: fpRepo + "#" + branch, Branch: branch, Tip: sha, TipAt: old, MovedAt: old, Subject: "Add " + branch,
			Owner: owner, Verdict: contracts.FootprintVerdict{Kind: verdict}, Safety: contracts.SafetyKeep,
		}
	}
	fk := newFakeFootprint()
	fk.repos = []contracts.FootprintRepo{{
		Path: fpRepo, Name: "mads",
		Items: []contracts.FootprintItem{
			mk("landed", contracts.VerdictInMain, contracts.FootprintOwner{Kind: contracts.OwnerNone}),
			mk("stale", contracts.VerdictNotInMain, contracts.FootprintOwner{Kind: contracts.OwnerSession, SessionID: asked, SessionName: "Asleep"}),
			mk("nobody", contracts.VerdictNotInMain, contracts.FootprintOwner{Kind: contracts.OwnerNone}),
		},
	}}

	if o.before != nil {
		o.before(t, data, asked)
	}
	var prov provider.Provider = fake.New()
	if o.expired {
		prov = expiredProvider{Provider: prov, at: time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)}
	}
	reg := provider.NewRegistry()
	if err := reg.Register(prov); err != nil {
		t.Fatal(err)
	}
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	fo := api.FootprintOptions{Data: data, Sup: sup, MadsHome: t.TempDir(), Backend: fk, Providers: reg, Now: now, AskPoll: askPollForTest}
	if o.classifier != nil {
		fo.AskClassifier = o.classifier
	}
	fp := api.NewFootprint(fo)
	t.Cleanup(fp.Close)
	opts := testOptions(t, data, sup)
	opts.Footprint = fp
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	sender := &fakeSender{}
	fp.BindAskSender(sender) // after api.New, which binds the real one
	e := &askEnv{srv: srv, data: data, fp: fp, sender: sender, asked: asked, other: other, clock: clock}
	fpEnv{srv: srv, data: data, fake: fk, fp: fp}.waitIdle(t)
	return e
}

func (e *askEnv) post(t *testing.T, path string, body any) (int, map[string]any) {
	t.Helper()
	raw, _ := json.Marshal(body)
	resp, err := http.Post(e.srv.URL+path, "application/json", bytes.NewReader(raw)) //nolint:gosec,noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func (e *askEnv) ask(t *testing.T, key string) (int, map[string]any) {
	t.Helper()
	return e.post(t, "/footprint/ask", map[string]string{"repo": fpRepo, "bag_key": key})
}

func (e *askEnv) reply(t *testing.T, session string, body contracts.FootprintAskReply) (int, map[string]any) {
	t.Helper()
	return e.post(t, "/sessions/"+session+"/footprint/reply", body)
}

func (e *askEnv) plan(t *testing.T) map[string]contracts.FootprintBag {
	t.Helper()
	resp, err := http.Get(e.srv.URL + "/footprint/plan") //nolint:gosec,noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	p := decodeJSON[contracts.FootprintPlan](t, resp)
	out := map[string]contracts.FootprintBag{}
	for _, b := range p.Bags {
		out[b.Key] = b
	}
	return out
}

func (e *askEnv) state(t *testing.T) *contracts.FootprintAskState {
	t.Helper()
	b := e.plan(t)["stale"]
	if b.Card == nil {
		t.Fatalf("stale isn't a card: %+v", b)
	}
	return b.Card.AskState
}

// waitState polls the plan until the stale card's ask is in status.
func (e *askEnv) waitState(t *testing.T, status string) contracts.FootprintAskState {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		if st := e.state(t); st != nil && st.Status == status {
			return *st
		}
		if time.Now().After(deadline) {
			t.Fatalf("ask never reached %q; now %+v", status, e.state(t))
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func (e *askEnv) turnEnded(t *testing.T, session, delta string) {
	t.Helper()
	raw, _ := json.Marshal(map[string]string{"delta": delta})
	if err := e.data.Append(context.Background(), &contracts.Envelope{Type: contracts.TurnEnded, SessionID: session, Actor: "session-" + session, Payload: raw}); err != nil {
		t.Fatal(err)
	}
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// ask -> waiting -> the session calls the tool -> replied.
func TestAskThenToolReply(t *testing.T) {
	e := newAskEnv(t, askOpts{})
	if b := e.plan(t)["stale"]; b.Card == nil || !b.Card.Ask.Available || b.Card.AskState != nil {
		t.Fatalf("before asking: %+v", b.Card)
	}
	code, body := e.ask(t, "stale")
	if code != http.StatusAccepted || body["status"] != "waiting" || body["session_id"] != e.asked {
		t.Fatalf("ask = %d %v, want 202 waiting for the owner", code, body)
	}
	if st := e.state(t); st == nil || st.Status != contracts.AskWaiting {
		t.Fatalf("plan state = %+v", st)
	}
	waitFor(t, "the question", func() bool { return e.sender.count() == 1 })
	if e.sender.to[0] != e.asked || len(e.sender.refreshed) == 0 || e.sender.refreshed[0] != e.asked {
		t.Fatalf("delivered to %v, refreshed %v: want the owner woken once and its tools refreshed", e.sender.to, e.sender.refreshed)
	}
	if c, _ := e.ask(t, "stale"); c != http.StatusConflict {
		t.Errorf("asking again while waiting = %d, want 409", c)
	}

	long := strings.Repeat("because ", 60)
	code, body = e.reply(t, e.asked, contracts.FootprintAskReply{Work: "STALE", Answer: "ship", Reason: long})
	if code != http.StatusOK || body["status"] != "recorded" {
		t.Fatalf("reply = %d %v", code, body)
	}
	st := e.state(t)
	if st.Status != contracts.AskReplied || st.ReplyAnswer != contracts.ReplyShip || len(st.ReplyText) == 0 || len([]rune(st.ReplyText)) > contracts.AskReplyMax {
		t.Fatalf("state = %+v, want replied/ship with reply_text at most 280", st)
	}
	// A late second answer loses; the first stands.
	if c, _ := e.reply(t, e.asked, contracts.FootprintAskReply{Work: "stale", Answer: "drop", Reason: "changed my mind"}); c != http.StatusConflict {
		t.Errorf("second reply = %d, want 409", c)
	}
	if st := e.state(t); st.ReplyAnswer != contracts.ReplyShip {
		t.Errorf("second reply changed the answer: %+v", st)
	}
	// Asking again replaces the old answer.
	if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
		t.Errorf("ask after a reply = %d, want 202", c)
	}
	if st := e.state(t); st.Status != contracts.AskWaiting || st.ReplyAnswer != "" {
		t.Errorf("re-ask state = %+v", st)
	}
}

// The question names the work, tells the agent to use the tool, and never
// passes itself off as the user.
func TestAskMessageText(t *testing.T) {
	e := newAskEnv(t, askOpts{})
	if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
		t.Fatal(c)
	}
	waitFor(t, "the question", func() bool { return e.sender.count() == 1 })
	req := e.sender.delivered[0]
	text := req.Text
	for _, want := range []string{`"stale"`, "root branch stale", "footprint_reply", `"ship"`, `"drop"`, `"keep"`, "mads Footprint",
		"not a message from the user", "- stale: not in main", `last commit "Add stale"`, "If you don't have that tool, answer in plain text"} {
		if !strings.Contains(text, want) {
			t.Errorf("question lacks %q:\n%s", want, text)
		}
	}
	for _, bad := range []string{"the user asked", "the user wants", "I am the user", "user says"} {
		if strings.Contains(strings.ToLower(text), bad) {
			t.Errorf("question claims to be the user (%q):\n%s", bad, text)
		}
	}
	if req.Attribution.SourceName != "mads-system-footprint" || req.Attribution.Kind != "question" {
		t.Errorf("attribution = %+v", req.Attribution)
	}
	wrapped := linkwrap.Wrap(text, req.Attribution)
	if !strings.HasPrefix(wrapped, `<mads-message kind="question" from="mads-system-footprint">`) {
		t.Errorf("wrapped = %q", wrapped[:80])
	}
	if segs, ok := linkwrap.Parse(wrapped); !ok || segs[0].Block.Attribution.Kind != "question" || segs[0].Block.Body != text {
		t.Errorf("wrapper doesn't round trip: %+v %v", segs, ok)
	}
	t.Log("\n" + wrapped)
}

// The turn ended without the tool: FastModel reads the reply.
func TestAskFallbackClassifies(t *testing.T) {
	cls := &fakeClassifier{reply: func(text string) (string, string, error) {
		switch {
		case strings.Contains(text, "landed"):
			return "ship", "It landed in PR 12.", nil
		case strings.Contains(text, "abandon"):
			return "drop", "Superseded by the new flow.", nil
		case strings.Contains(text, "still"):
			return "keep", "Still wanted next week.", nil
		case strings.Contains(text, "broken"):
			return "", "", errors.New("model backend down")
		case strings.Contains(text, "half"):
			return "ship", "", nil // no reason: unusable
		}
		return "unclear", "", nil
	}}
	for _, tc := range []struct {
		name, delta, status, answer string
	}{
		{"ship", "I checked: it landed last week.", contracts.AskReplied, "ship"},
		{"drop", "Honestly I abandoned this branch.", contracts.AskReplied, "drop"},
		{"keep", "We still need it.", contracts.AskReplied, "keep"},
		{"unclear text", "Let me look at the repo first...", contracts.AskUnclear, ""},
		{"model error", "something broken", contracts.AskUnclear, ""},
		{"answer without reason", "half an answer", contracts.AskUnclear, ""},
		{"empty turn", "   \n ", contracts.AskUnclear, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newAskEnv(t, askOpts{classifier: cls})
			if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
				t.Fatal(c)
			}
			e.turnEnded(t, e.other, "landed (another session's turn must be ignored)")
			e.turnEnded(t, e.asked, tc.delta)
			st := e.waitState(t, tc.status)
			if st.ReplyAnswer != tc.answer {
				t.Errorf("answer = %q, want %q (%+v)", st.ReplyAnswer, tc.answer, st)
			}
			if tc.status == contracts.AskReplied && st.ReplyText == "" {
				t.Errorf("a classified reply needs its reason: %+v", st)
			}
		})
	}
	t.Run("no FastModel", func(t *testing.T) {
		e := newAskEnv(t, askOpts{})
		if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
			t.Fatal(c)
		}
		e.turnEnded(t, e.asked, "it landed")
		e.waitState(t, contracts.AskUnclear)
	})
	t.Run("the tool wins over the turn", func(t *testing.T) {
		cls := &fakeClassifier{reply: func(string) (string, string, error) { return "ship", "landed", nil }}
		e := newAskEnv(t, askOpts{classifier: cls})
		if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
			t.Fatal(c)
		}
		if c, _ := e.reply(t, e.asked, contracts.FootprintAskReply{Work: "stale", Answer: "keep", Reason: "in progress"}); c != http.StatusOK {
			t.Fatal(c)
		}
		e.turnEnded(t, e.asked, "it landed")
		time.Sleep(150 * time.Millisecond) // several sweeps
		if st := e.state(t); st.ReplyAnswer != "keep" {
			t.Errorf("state = %+v, want the tool's answer", st)
		}
		cls.mu.Lock()
		defer cls.mu.Unlock()
		if len(cls.got) != 0 {
			t.Errorf("classified a turn that the tool had already answered: %v", cls.got)
		}
	})
}

// 30 minutes after asked_at it is "No reply yet", read straight off asked_at
// (no sweep needed) and then stored; Ask is available again.
func TestAskTimesOut(t *testing.T) {
	e := newAskEnv(t, askOpts{})
	if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
		t.Fatal(c)
	}
	e.clock.Add(int64(29 * time.Minute))
	if st := e.state(t); st.Status != contracts.AskWaiting {
		t.Fatalf("at 29 minutes: %+v", st)
	}
	e.clock.Add(int64(2 * time.Minute))
	// Stop the sweeper's help: the read alone says no_reply.
	if st := e.state(t); st.Status != contracts.AskNoReply {
		t.Fatalf("at 31 minutes: %+v, want no_reply", st)
	}
	// A late tool reply is refused: the question ran out.
	if c, _ := e.reply(t, e.asked, contracts.FootprintAskReply{Work: "stale", Answer: "ship", Reason: "late"}); c != http.StatusConflict {
		t.Errorf("late reply = %d, want 409", c)
	}
	// The sweep stores it.
	waitFor(t, "stored no_reply", func() bool {
		asks, _ := e.data.FootprintAsks(context.Background(), fpRepo, "", contracts.AskNoReply)
		return len(asks) == 1
	})
	if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
		t.Errorf("ask after no_reply = %d, want 202", c)
	}
}

// An expired conversation is a card state; nothing is woken.
func TestAskExpiredConversationFailsWithoutWaking(t *testing.T) {
	e := newAskEnv(t, askOpts{expired: true})
	b := e.plan(t)["stale"]
	if b.Card.Ask.Available {
		t.Fatalf("plan should already disable it: %+v", b.Card.Ask)
	}
	code, body := e.ask(t, "stale")
	if code != http.StatusAccepted || body["status"] != "failed" || body["reason"] != "its conversation expired" {
		t.Fatalf("ask = %d %v", code, body)
	}
	time.Sleep(60 * time.Millisecond)
	if e.sender.count() != 0 || len(e.sender.refreshed) != 0 {
		t.Errorf("an expired conversation was woken: %v / %v", e.sender.to, e.sender.refreshed)
	}
	if st := e.state(t); st.Status != contracts.AskFailed || st.Reason != "its conversation expired" {
		t.Errorf("state = %+v", st)
	}
}

func TestAskWakeFailureAndCrash(t *testing.T) {
	t.Run("spawn failure", func(t *testing.T) {
		e := newAskEnv(t, askOpts{})
		e.sender.err = errors.New("it couldn't be woken: wake session: spawn_failed")
		if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
			t.Fatal(c)
		}
		st := e.waitState(t, contracts.AskFailed)
		if !strings.Contains(st.Reason, "couldn't be woken") {
			t.Errorf("reason = %q", st.Reason)
		}
	})
	t.Run("crash right after", func(t *testing.T) {
		e := newAskEnv(t, askOpts{})
		if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
			t.Fatal(c)
		}
		raw, _ := json.Marshal(map[string]string{"reason": "exit status 1"})
		if err := e.data.Append(context.Background(), &contracts.Envelope{Type: contracts.SessionCrashed, SessionID: e.asked, Actor: "router", Payload: raw}); err != nil {
			t.Fatal(err)
		}
		st := e.waitState(t, contracts.AskFailed)
		if !strings.Contains(st.Reason, "stopped unexpectedly") || !strings.Contains(st.Reason, "exit status 1") {
			t.Errorf("reason = %q", st.Reason)
		}
	})
}

func TestFootprintReplyRejections(t *testing.T) {
	e := newAskEnv(t, askOpts{})
	good := contracts.FootprintAskReply{Work: "stale", Answer: "drop", Reason: "abandoned"}
	if c, _ := e.reply(t, e.asked, good); c != http.StatusConflict {
		t.Errorf("reply with nothing asked = %d, want 409", c)
	}
	if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
		t.Fatal(c)
	}
	if c, _ := e.reply(t, e.other, good); c != http.StatusConflict {
		t.Errorf("reply from another session = %d, want 409", c)
	}
	for name, bad := range map[string]contracts.FootprintAskReply{
		"bad enum":     {Work: "stale", Answer: "delete", Reason: "x"},
		"empty answer": {Work: "stale", Reason: "x"},
		"no reason":    {Work: "stale", Answer: "keep"},
	} {
		if c, _ := e.reply(t, e.asked, bad); c != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", name, c)
		}
	}
	if c, body := e.reply(t, e.asked, contracts.FootprintAskReply{Work: "something else", Answer: "keep", Reason: "x"}); c != http.StatusConflict || !strings.Contains(body["error"].(string), `"stale"`) {
		t.Errorf("wrong work = %d %v, want 409 naming the work asked about", c, body)
	}
	if st := e.state(t); st.Status != contracts.AskWaiting {
		t.Fatalf("a rejected reply changed the ask: %+v", st)
	}
	if c, _ := e.reply(t, e.asked, good); c != http.StatusOK {
		t.Errorf("the real reply = %d", c)
	}
}

func TestAskRefusals(t *testing.T) {
	e := newAskEnv(t, askOpts{})
	if c, _ := e.ask(t, "landed"); c != http.StatusConflict {
		t.Errorf("a t2 bag (no card) = %d, want 409", c)
	}
	if c, body := e.ask(t, "nobody"); c != http.StatusConflict || body["error"] != "No session made this" {
		t.Errorf("no owner = %d %v", c, body)
	}
	if c, _ := e.ask(t, "nope"); c != http.StatusNotFound {
		t.Errorf("unknown work = %d, want 404", c)
	}
	if c, _ := e.post(t, "/footprint/ask", map[string]string{"repo": fpRepo}); c != http.StatusBadRequest {
		t.Errorf("missing bag_key = %d, want 400", c)
	}
	if e.sender.count() != 0 {
		t.Error("a refused ask woke someone")
	}
	// A deleted owner: the session is gone.
	if err := e.data.DeleteSession(context.Background(), e.asked); err != nil {
		t.Fatal(err)
	}
	if c, _ := e.ask(t, "stale"); c != http.StatusConflict {
		t.Errorf("deleted owner = %d, want 409", c)
	}
}

// The ask belongs to its bag key: once the work is no longer a card (here:
// kept), its stored answer is cleared, so it can't resurface later.
func TestAskClearedWhenCardDisappears(t *testing.T) {
	e := newAskEnv(t, askOpts{})
	if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
		t.Fatal(c)
	}
	if c, _ := e.reply(t, e.asked, contracts.FootprintAskReply{Work: "stale", Answer: "keep", Reason: "wanted"}); c != http.StatusOK {
		t.Fatal(c)
	}
	b := e.plan(t)["stale"]
	if _, err := e.data.PutFootprintKeep(context.Background(), contracts.FootprintKeep{Repo: fpRepo, BagKey: "stale", Tips: b.Tips}); err != nil {
		t.Fatal(err)
	}
	if got := e.plan(t)["stale"]; got.Card != nil {
		t.Fatalf("a kept bag must not be a card: %+v", got)
	}
	asks, err := e.data.FootprintAsks(context.Background(), fpRepo, "", "")
	if err != nil || len(asks) != 0 {
		t.Errorf("asks after the card went = %+v %v, want none", asks, err)
	}
}

const askPollForTest = 20 * time.Millisecond

// No constant poller: with nothing waiting, the Router makes no Data
// Service calls for asks beyond the single pass at boot.
func TestAskSweepIdleMakesNoCalls(t *testing.T) {
	var calls atomic.Int64
	e := newAskEnv(t, askOpts{calls: &calls})
	_ = e
	waitFor(t, "the boot pass", func() bool { return calls.Load() >= 1 })
	time.Sleep(3 * askPollForTest)
	base := calls.Load()
	time.Sleep(12 * askPollForTest)
	if got := calls.Load(); got != base {
		t.Fatalf("%d ask-sweep calls over 12 idle poll intervals, want 0", got-base)
	}
}

// The sweep starts when an ask is recorded and stops once nothing waits.
func TestAskSweepRunsOnlyWhileWaiting(t *testing.T) {
	var calls atomic.Int64
	e := newAskEnv(t, askOpts{calls: &calls})
	time.Sleep(5 * askPollForTest)
	idle := calls.Load()
	time.Sleep(5 * askPollForTest)
	if calls.Load() != idle {
		t.Fatal("polling while idle")
	}
	if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
		t.Fatal(c)
	}
	time.Sleep(10 * askPollForTest)
	waiting := calls.Load()
	if waiting-idle < 5 {
		t.Fatalf("only %d calls over 10 intervals with an ask waiting: the sweep didn't start", waiting-idle)
	}
	if c, _ := e.reply(t, e.asked, contracts.FootprintAskReply{Work: "stale", Answer: "keep", Reason: "wanted"}); c != http.StatusOK {
		t.Fatal(c)
	}
	time.Sleep(6 * askPollForTest) // let the loop notice and exit
	stopped := calls.Load()
	time.Sleep(10 * askPollForTest)
	if calls.Load() != stopped {
		t.Fatalf("the sweep kept running after the ask was answered (%d more calls)", calls.Load()-stopped)
	}
	// A second ask wakes it again.
	if c, _ := e.ask(t, "stale"); c != http.StatusAccepted {
		t.Fatal(c)
	}
	e.turnEnded(t, e.asked, "")
	e.waitState(t, contracts.AskUnclear)
}

// A Router that boots with an ask still waiting resumes it: the turn that
// ended while it was down is read, and one past 30 minutes is no_reply.
func TestAskBootResumesWaitingAsks(t *testing.T) {
	t0 := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	seed := func(at time.Time, turn bool) func(*testing.T, *dataclient.Client, string) {
		return func(t *testing.T, data *dataclient.Client, asked string) {
			ctx := context.Background()
			head, err := data.EventsHead(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := data.PutFootprintAsk(ctx, contracts.FootprintAskRecord{Repo: fpRepo, BagKey: "stale", Work: "stale", TurnSeq: head,
				FootprintAskState: contracts.FootprintAskState{Status: contracts.AskWaiting, SessionID: asked, AskedAt: at}}); err != nil {
				t.Fatal(err)
			}
			if turn {
				raw, _ := json.Marshal(map[string]string{"delta": "Not sure, see the session."})
				if err := data.Append(ctx, &contracts.Envelope{Type: contracts.TurnEnded, SessionID: asked, Actor: "session-" + asked, Payload: raw}); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	t.Run("turn ended while down", func(t *testing.T) {
		e := newAskEnv(t, askOpts{at: t0, before: seed(t0.Add(-time.Minute), true)})
		e.waitState(t, contracts.AskUnclear)
	})
	t.Run("30 minutes old", func(t *testing.T) {
		e := newAskEnv(t, askOpts{at: t0, before: seed(t0.Add(-31*time.Minute), false)})
		e.waitState(t, contracts.AskNoReply)
		waitFor(t, "stored no_reply", func() bool {
			a, _ := e.data.FootprintAsks(context.Background(), fpRepo, "", contracts.AskNoReply)
			return len(a) == 1
		})
	})
	t.Run("young and quiet keeps waiting, and keeps sweeping", func(t *testing.T) {
		var calls atomic.Int64
		e := newAskEnv(t, askOpts{at: t0, calls: &calls, before: seed(t0.Add(-time.Minute), false)})
		time.Sleep(5 * askPollForTest)
		a := calls.Load()
		time.Sleep(5 * askPollForTest)
		if calls.Load() <= a {
			t.Error("a waiting ask at boot must keep the sweep alive")
		}
		if st := e.state(t); st.Status != contracts.AskWaiting {
			t.Errorf("state = %+v", st)
		}
	})
}
