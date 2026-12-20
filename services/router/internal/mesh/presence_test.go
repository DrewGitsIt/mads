package mesh

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/presence"
)

// helloLog is what a fake peer saw of its hellos: how many, and the
// presence header of each.
type helloLog struct {
	mu      sync.Mutex
	headers []string
}

func (l *helloLog) count() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.headers)
}

func (l *helloLog) last() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.headers) == 0 {
		return "<none>"
	}
	return l.headers[len(l.headers)-1]
}

// recordHellos makes p answer its hello as usual and log each one.
func recordHellos(p *fakePeer) *helloLog {
	l := &helloLog{}
	p.mu.Lock()
	hello := p.hello
	p.answer = func(w http.ResponseWriter, r *http.Request) {
		l.mu.Lock()
		l.headers = append(l.headers, r.Header.Get(presence.Header))
		l.mu.Unlock()
		writeJSON(w, http.StatusOK, hello)
	}
	p.mu.Unlock()
	return l
}

func (h *harness) put(t *testing.T, body string, relayed bool) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPut, h.srv.URL+"/presence", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if relayed {
		req.Header.Set(contracts.MeshRelayHeader, "spark")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func (h *harness) postPresence(t *testing.T, body string, relayed bool) int {
	t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.srv.URL+"/peers/presence", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if relayed {
		req.Header.Set(contracts.MeshRelayHeader, "spark")
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	return resp.StatusCode
}

func TestPutPresenceValidation(t *testing.T) {
	h := newHarness(t)
	if code := h.put(t, `{"idle_seconds":5}`, true); code != http.StatusForbidden {
		t.Fatalf("relayed: %d", code)
	}
	if _, ok := h.mgr.LocalPresence(h.clk.Now()); ok {
		t.Fatal("a refused request was stored")
	}
	if code := h.put(t, `{nope`, false); code != http.StatusBadRequest {
		t.Fatalf("bad JSON: %d", code)
	}
	if code := h.put(t, `{"idle_seconds":42,"focus":{"peer":"pop-os","session":"ses_1"}}`, false); code != http.StatusNoContent {
		t.Fatalf("put: %d", code)
	}
	got, ok := h.mgr.LocalPresence(h.clk.Now())
	if !ok || got.Off || got.Focus != (contracts.PresenceFocus{Peer: "pop-os", Session: "ses_1"}) || !got.LastInputAt.Equal(h.clk.Now().Add(-42*time.Second)) {
		t.Fatalf("stored: %+v %v", got, ok)
	}
	if _, ok := h.mgr.LocalPresence(h.clk.Now().Add(contracts.PeerPresenceTTL + time.Second)); ok {
		t.Fatal("an expired report is still read")
	}
	resp, err := http.Get(h.srv.URL + "/presence")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("GET: %d", resp.StatusCode)
	}
}

// The header: absent without a fresh report, the idle age and (to its
// owner only) the focus with one, gone when off; and only on a viewed
// device's check.
func TestProbeCarriesPresence(t *testing.T) {
	h := newHarness(t)
	p := newFakePeer(t, "pop-os")
	log := recordHellos(p)
	pop, spark := *p.row("pop-os"), *p.row("spark")
	ctx := viewedCtx(context.Background())
	want := func(row contracts.Peer, header string) {
		t.Helper()
		if got := h.mgr.ProbePeer(ctx, row); got.State != contracts.PeerConnected {
			t.Fatalf("probe: %+v", got)
		}
		if got := log.last(); got != header {
			t.Fatalf("%s's check carried %q, want %q", row.Name, got, header)
		}
	}

	want(pop, "")
	if code := h.put(t, `{"idle_seconds":42,"focus":{"peer":"pop-os","session":"ses_1"}}`, false); code != http.StatusNoContent {
		t.Fatal(code)
	}
	want(pop, "v1;kind=desktop;idle=42;focus=ses_1")
	want(spark, "v1;kind=desktop;idle=42")
	h.clk.Add(10 * time.Second)
	want(pop, "v1;kind=desktop;idle=52;focus=ses_1")
	// A paired-only probe, or a vetting one, carries nothing.
	h.mgr.ProbePeer(context.Background(), pop)
	if got := log.last(); got != "" {
		t.Fatalf("an unviewed probe carried %q", got)
	}
	// This device hosting the focused session: no peer is told.
	h.put(t, `{"idle_seconds":1,"focus":{"session":"ses_local"}}`, false)
	want(pop, "v1;kind=desktop;idle=1")
	// Off is gone, focus or not.
	h.put(t, `{"idle_seconds":1,"off":true,"focus":{"peer":"pop-os","session":"ses_1"}}`, false)
	want(pop, "v1;gone")
	// A report not repeated within the TTL is forgotten, not repeated.
	h.clk.Add(contracts.PeerPresenceTTL + time.Second)
	want(pop, "")
}

// Presence is never part of how a probe is classified.
func TestPresenceDoesNotChangeClassification(t *testing.T) {
	h := newHarness(t)
	p := newFakePeer(t, "pop-os")
	row := *p.row("pop-os")
	ctx := viewedCtx(context.Background())
	for _, c := range []struct {
		name  string
		setup func()
	}{
		{"healthy", func() {}},
		{"denied", func() { p.mu.Lock(); p.status = http.StatusForbidden; p.mu.Unlock() }},
		{"version mismatch", func() { p.mu.Lock(); p.status = 0; p.hello.MeshAPI = MeshAPI + 1; p.mu.Unlock() }},
	} {
		c.setup()
		without := h.mgr.ProbePeer(ctx, row)
		h.put(t, `{"idle_seconds":3,"focus":{"peer":"pop-os","session":"ses_1"}}`, false)
		with := h.mgr.ProbePeer(ctx, row)
		without.RTT, with.RTT = 0, 0
		if with.State != without.State || with.Reason != without.Reason || with.Status != without.Status || with.Code != without.Code {
			t.Fatalf("%s: presence changed the probe: %+v vs %+v", c.name, with, without)
		}
		h.mgr.localReport.Store(nil)
	}
}

// A focus change is checked at once, even on a device settled connected,
// and at most once a second; Off is every viewed device's news.
func TestPresenceChangeChecksNow(t *testing.T) {
	h := newHarness(t)
	a, b := newFakePeer(t, "pop-os"), newFakePeer(t, "spark")
	logA, logB := recordHellos(a), recordHellos(b)
	sa, sb := h.addPeer(t, a), h.addPeer(t, b)
	ctx := context.Background()
	h.mgr.observe(ctx, sa.ID, Probe{State: contracts.PeerConnected})
	h.mgr.observe(ctx, sb.ID, Probe{State: contracts.PeerConnected})
	// The adds' own probes, and the settle, are over before we count.
	na, nb := logA.count(), logB.count()
	h.clk.Add(time.Minute)

	// No previous report: focus on a's session is news to a only.
	h.put(t, `{"idle_seconds":1,"focus":{"peer":"`+sa.Name+`","session":"ses_a"}}`, false)
	eventually(t, func() bool { return logA.count() == na+1 }, "the focused session's host is checked")
	if got := logA.last(); got != "v1;kind=desktop;idle=1;focus=ses_a" {
		t.Fatalf("carried %q", got)
	}
	// The same again: a refresh, not a change.
	h.put(t, `{"idle_seconds":2,"focus":{"peer":"`+sa.Name+`","session":"ses_a"}}`, false)
	// Moving to b's session within the second: a's check (to clear it) is
	// held to the second's end; b's is its first and goes now.
	h.put(t, `{"idle_seconds":2,"focus":{"peer":"`+sb.Name+`","session":"ses_b"}}`, false)
	eventually(t, func() bool { return logB.count() == nb+1 }, "the new focus's host is checked")
	if got := logB.last(); got != "v1;kind=desktop;idle=2;focus=ses_b" {
		t.Fatalf("b carried %q", got)
	}
	if logA.count() != na+1 {
		t.Fatalf("a was checked twice inside a second: %d", logA.count()-na)
	}
	eventually(t, func() bool { return logA.count() == na+2 }, "the held check goes at the second's end")
	if got := logA.last(); got != "v1;kind=desktop;idle=2" {
		t.Fatalf("a still carried %q", got)
	}
	time.Sleep(1200 * time.Millisecond)
	if logA.count() != na+2 || logB.count() != nb+1 {
		t.Fatalf("stray checks: a %d, b %d", logA.count()-na, logB.count()-nb)
	}

	// Off flips every viewed device's check.
	h.clk.Add(time.Minute)
	h.put(t, `{"idle_seconds":2,"off":true}`, false)
	eventually(t, func() bool { return logA.count() == na+3 && logB.count() == nb+2 }, "off is every host's news")
	if logA.last() != "v1;gone" || logB.last() != "v1;gone" {
		t.Fatalf("carried %q, %q", logA.last(), logB.last())
	}
	// Staying off is not a flip.
	h.put(t, `{"idle_seconds":9,"off":true}`, false)
	time.Sleep(200 * time.Millisecond)
	if logA.count() != na+3 || logB.count() != nb+2 {
		t.Fatal("a refresh checked")
	}
}

func TestChangeSkipsHeldOffAndUnknown(t *testing.T) {
	h := newHarness(t)
	p := newFakePeer(t, "pop-os")
	log := recordHellos(p)
	st := h.addPeer(t, p)
	n := log.count()
	h.mgr.mu.Lock()
	h.mgr.approvedAt = map[string]time.Time{p.fp: h.clk.Now()}
	h.mgr.mu.Unlock()
	h.put(t, `{"focus":{"peer":"`+st.Name+`","session":"ses_a"}}`, false)
	h.put(t, `{"focus":{"peer":"nobody","session":"ses_a"}}`, false)
	time.Sleep(200 * time.Millisecond)
	if log.count() != n {
		t.Fatal("a held-off device was checked")
	}
}

func TestPeerPresenceStore(t *testing.T) {
	h := newHarness(t)
	p := newFakePeer(t, "pop-os")
	st := h.addPeer(t, p)
	now := func() time.Time { return h.clk.Now() }

	if code := h.postPresence(t, `{"fingerprint":"x"}`, true); code != http.StatusForbidden {
		t.Fatalf("relayed: %d", code)
	}
	if code := h.postPresence(t, `{"kind":"desktop"}`, false); code != http.StatusBadRequest {
		t.Fatalf("no fingerprint: %d", code)
	}
	if code := h.postPresence(t, `{`, false); code != http.StatusBadRequest {
		t.Fatalf("bad JSON: %d", code)
	}
	last := now().Add(-5 * time.Second)
	body := `{"fingerprint":"` + p.fp + `","kind":"desktop","last_input_at":"` + last.UTC().Format(time.RFC3339Nano) + `","focus":"ses_9"}`
	if code := h.postPresence(t, body, false); code != http.StatusNoContent {
		t.Fatalf("post: %d", code)
	}
	if code := h.postPresence(t, `{"fingerprint":"stranger","kind":"phone"}`, false); code != http.StatusNoContent {
		t.Fatal(code)
	}
	got := h.mgr.RemotePresence(now())
	if len(got) != 2 {
		t.Fatalf("got %+v", got)
	}
	for _, r := range got {
		switch r.Fingerprint {
		case p.fp:
			if r.PeerID != st.ID || r.PeerName != st.Name || r.Kind != "desktop" || r.Focus != "ses_9" || !r.LastInputAt.Equal(last) || !r.ReceivedAt.Equal(now()) {
				t.Fatalf("known: %+v", r)
			}
		default:
			if r.PeerID != "" || r.PeerName != "" || r.Kind != "phone" {
				t.Fatalf("stranger: %+v", r)
			}
		}
	}
	// Gone drops it now.
	h.postPresence(t, `{"fingerprint":"stranger","gone":true}`, false)
	if got := h.mgr.RemotePresence(now()); len(got) != 1 || got[0].Fingerprint != p.fp {
		t.Fatalf("after gone: %+v", got)
	}
	// A report not renewed is read as absent, and the next write prunes it.
	h.clk.Add(contracts.PeerPresenceTTL + time.Second)
	if got := h.mgr.RemotePresence(now()); len(got) != 0 {
		t.Fatalf("expired: %+v", got)
	}
	h.postPresence(t, `{"fingerprint":"other","kind":"phone"}`, false)
	h.mgr.remoteMu.Lock()
	n := len(h.mgr.remoteReports)
	h.mgr.remoteMu.Unlock()
	if n != 1 {
		t.Fatalf("not pruned: %d", n)
	}
}

func TestPeerPresenceIsBounded(t *testing.T) {
	h := newHarness(t)
	for i := range maxRemotePresence + 10 {
		h.postPresence(t, `{"fingerprint":"fp`+string(rune('A'+i/26))+string(rune('a'+i%26))+`","kind":"phone"}`, false)
	}
	if n := len(h.mgr.RemotePresence(h.clk.Now())); n != maxRemotePresence {
		t.Fatalf("kept %d", n)
	}
}

// The cost of the header on a check's path: one atomic load, one format.
func BenchmarkPresenceHeader(b *testing.B) {
	now := time.Unix(1_000_000, 0)
	m := &Manager{opts: Options{Now: func() time.Time { return now }}}
	m.localReport.Store(&localSnap{lastInputAt: now.Add(-42 * time.Second), focus: contracts.PresenceFocus{Peer: "pop-os", Session: "ses_0123abcd"}, receivedAt: now})
	req, _ := http.NewRequest(http.MethodGet, "https://x/mesh/hello", nil)
	b.ReportAllocs()
	for b.Loop() {
		if h := m.presenceHeader("pop-os", now); h != "" {
			req.Header.Set(presence.Header, h)
		}
	}
}
