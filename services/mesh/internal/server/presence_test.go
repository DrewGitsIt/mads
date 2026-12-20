package server

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/presence"
	"github.com/drewkidwell/mads/services/mesh/internal/authz"
)

// presenceFixture is a fixture whose clock the test moves, and whose
// presence sender runs.
type presenceFixture struct {
	*fixture
	clk sync.Mutex
	now time.Time
}

func newPresenceFixture(t testing.TB, send bool) *presenceFixture {
	t.Helper()
	pf := &presenceFixture{fixture: newFixture(t), now: time.Unix(2_000_000, 0)}
	pf.srv.opts.Now = func() time.Time { pf.clk.Lock(); defer pf.clk.Unlock(); return pf.now }
	if send {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { pf.srv.RunPresence(ctx); close(done) }()
		t.Cleanup(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Error("the presence sender didn't stop with its context")
			}
		})
	}
	return pf
}

func (pf *presenceFixture) advance(d time.Duration) {
	pf.clk.Lock()
	pf.now = pf.now.Add(d)
	pf.clk.Unlock()
}

func (pf *presenceFixture) clock() time.Time {
	pf.clk.Lock()
	defer pf.clk.Unlock()
	return pf.now
}

// hello is the mac's hello (from 100.0.0.1), carrying value when it isn't "".
func (pf *presenceFixture) hello(t testing.TB, value string) *httptest.ResponseRecorder {
	t.Helper()
	var h map[string]string
	if value != "" {
		h = map[string]string{presence.Header: value}
	}
	return pf.do(t, "100.0.0.1", "GET", "/mesh/hello", h)
}

func (f *fixture) reports() []contracts.PeerPresence {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.presence)
}

// waitReports waits for n reports at the Router.
func (f *fixture) waitReports(t *testing.T, n int) []contracts.PeerPresence {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for len(f.reports()) < n {
		if time.Now().After(deadline) {
			t.Fatalf("reports = %+v, want %d", f.reports(), n)
		}
		time.Sleep(5 * time.Millisecond)
	}
	return f.reports()
}

// settle gives a stray forward time to land.
func settle() { time.Sleep(50 * time.Millisecond) }

func TestHelloForwardsPresence(t *testing.T) {
	pf := newPresenceFixture(t, true)
	if w := pf.hello(t, "v1;kind=desktop;idle=42;focus=ses_abc"); w.Code != 200 {
		t.Fatalf("hello: %d %s", w.Code, w.Body)
	}
	got := pf.waitReports(t, 1)
	want := contracts.PeerPresence{
		Fingerprint: string(pf.ids.mac.Fingerprint()), Kind: "desktop", Focus: "ses_abc",
		LastInputAt: pf.clock().Add(-42 * time.Second),
	}
	if len(got) != 1 || got[0].Fingerprint != want.Fingerprint || got[0].Kind != want.Kind || got[0].Focus != want.Focus ||
		!got[0].LastInputAt.Equal(want.LastInputAt) || got[0].Gone {
		t.Fatalf("report = %+v, want %+v", got, want)
	}
	// A phone's report has no idle: no last input.
	pf.hello(t, "v1;kind=phone")
	pf.advance(time.Second)
	got = pf.waitReports(t, 2)
	if got[1].Kind != "phone" || !got[1].LastInputAt.IsZero() {
		t.Fatalf("phone report = %+v", got[1])
	}
}

// The header never changes what a hello answers, readable or not.
func TestPresenceHeaderLeavesTheHelloAlone(t *testing.T) {
	pf := newPresenceFixture(t, true)
	pf.hello(t, "") // the doorbell's first-hello ring is not a difference to chase
	base := pf.hello(t, "")
	for _, v := range []string{"v1;kind=desktop;idle=3;focus=ses_x", "v1;kind=toaster", "v2;idle=1", "garbage", "v1;gone"} {
		w := pf.hello(t, v)
		if w.Code != base.Code || w.Body.String() != base.Body.String() || w.Header().Get("Content-Type") != base.Header().Get("Content-Type") {
			t.Errorf("hello with %q: %d %q, want %d %q", v, w.Code, w.Body, base.Code, base.Body)
		}
	}
}

func TestMalformedPresenceIsCountedNotForwarded(t *testing.T) {
	pf := newPresenceFixture(t, true)
	long := "v1;kind=desktop;focus=" + stringOf('a', presence.MaxLen)
	bad := []string{"garbage", "v1;idle=-1", "v1;idle=x", "v1;kind=toaster", "v1;focus=a b", "v2;idle=1", long}
	for _, v := range bad {
		if w := pf.hello(t, v); w.Code != 200 {
			t.Fatalf("hello with %q: %d", v, w.Code)
		}
	}
	settle()
	if n := pf.srv.pres.malformed.Load(); n != int64(len(bad)) {
		t.Fatalf("malformed = %d, want %d", n, len(bad))
	}
	if got := pf.reports(); len(got) != 0 {
		t.Fatalf("forwarded %+v", got)
	}
}

func stringOf(c byte, n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = c
	}
	return string(b)
}

// A device granted nothing isn't a presence source, and a bad header from
// it isn't counted either.
func TestPresenceNeedsViewAccess(t *testing.T) {
	pf := newPresenceFixture(t, true)
	if authz.Allows(contracts.GrantNone, authz.View) {
		t.Fatal("none allows view")
	}
	srv := pf.srv
	c := caller{peer: pf.dirs.byFP[string(pf.ids.idle.Fingerprint())], fp: pf.ids.idle.Fingerprint(), level: contracts.GrantNone}
	for _, v := range []string{"v1;kind=desktop;idle=1", "garbage"} {
		r := httptest.NewRequest("GET", "/mesh/hello", nil)
		r.Header.Set(presence.Header, v)
		srv.handleHello(httptest.NewRecorder(), r, c)
	}
	settle()
	if got := pf.reports(); len(got) != 0 {
		t.Fatalf("forwarded %+v", got)
	}
	if n := srv.pres.malformed.Load(); n != 0 {
		t.Fatalf("malformed = %d, want 0", n)
	}
	// A view-level device is.
	r := httptest.NewRequest("GET", "/mesh/hello", nil)
	r.Header.Set(presence.Header, "v1;kind=phone")
	c.level = contracts.GrantView
	srv.handleHello(httptest.NewRecorder(), r, c)
	pf.waitReports(t, 1)
}

func TestPresenceChangeDetection(t *testing.T) {
	pf := newPresenceFixture(t, true)
	n := 0
	expect := func(why string, want int) {
		t.Helper()
		if want > n {
			pf.waitReports(t, want)
		}
		settle()
		if got := len(pf.reports()); got != want {
			t.Fatalf("%s: %d reports, want %d", why, got, want)
		}
		n = want
	}
	pf.hello(t, "v1;kind=desktop;idle=10;focus=ses_a")
	expect("first", 1)
	// Five seconds on, the device's idle age is five seconds older: the
	// same last input.
	pf.advance(5 * time.Second)
	pf.hello(t, "v1;kind=desktop;idle=15;focus=ses_a")
	expect("steady", 1)
	// A little jitter is still the same.
	pf.advance(time.Second)
	pf.hello(t, "v1;kind=desktop;idle=20;focus=ses_a") // input 4 s later than first
	expect("drift", 1)
	// Input after all: last input moved well over 5 s.
	pf.advance(time.Second)
	pf.hello(t, "v1;kind=desktop;idle=0;focus=ses_a")
	expect("input", 2)
	pf.advance(time.Second)
	pf.hello(t, "v1;kind=desktop;idle=1;focus=ses_b")
	expect("focus", 3)
	pf.advance(time.Second)
	pf.hello(t, "v1;kind=desktop;idle=2;focus=ses_b")
	expect("steady again", 3)
	// Still steady, but the Router forgets a report after the TTL.
	pf.advance(contracts.PeerPresenceRefresh)
	pf.hello(t, "v1;kind=desktop;idle="+strconv.Itoa(int(contracts.PeerPresenceRefresh/time.Second)+2)+";focus=ses_b")
	expect("refresh", 4)
	pf.advance(time.Second)
	pf.hello(t, "v1;gone")
	expect("gone", 5)
	pf.hello(t, "v1;gone")
	expect("gone again", 6)
	if got := pf.reports(); !got[4].Gone || got[4].Fingerprint != string(pf.ids.mac.Fingerprint()) {
		t.Fatalf("gone report = %+v", got[4])
	}
	// Back after being gone is news.
	pf.advance(time.Second)
	pf.hello(t, "v1;kind=desktop;idle=1")
	expect("back", 7)
}

// A slow Router makes reports wait, one value per device, newest last; the
// hello never waits.
func TestPresenceLatestWins(t *testing.T) {
	pf := newPresenceFixture(t, true)
	hold := make(chan struct{})
	pf.fixture.mu.Lock()
	pf.presenceHold = hold
	pf.fixture.mu.Unlock()

	start := time.Now()
	for _, focus := range []string{"ses_1", "ses_2", "ses_3", "ses_4", "ses_5"} {
		pf.hello(t, "v1;kind=desktop;idle=1;focus="+focus)
		if focus == "ses_1" {
			time.Sleep(100 * time.Millisecond) // let the sender take the first and block on it
		}
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("hellos took %v behind a blocked Router", d)
	}
	close(hold)
	pf.waitReports(t, 2)
	settle()
	got := pf.reports()
	if len(got) != 2 || got[0].Focus != "ses_1" || got[1].Focus != "ses_5" {
		t.Fatalf("reports = %+v, want ses_1 then ses_5", got)
	}
}

// A Router that's down or refusing doesn't slow or break a hello.
func TestPresenceRouterDown(t *testing.T) {
	for _, tc := range []string{"refusing", "erroring", "closed"} {
		t.Run(tc, func(t *testing.T) {
			pf := newPresenceFixture(t, true)
			switch tc {
			case "refusing":
				pf.fixture.mu.Lock()
				pf.presenceStatus = http.StatusInternalServerError
				pf.fixture.mu.Unlock()
			case "erroring":
				dead := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
				pf.srv.opts.RouterURL, _ = pf.srv.opts.RouterURL.Parse(dead.URL)
				dead.Close()
			case "closed":
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					_, _ = io.Copy(io.Discard, r.Body)
					panic(http.ErrAbortHandler) // drops the connection mid-request
				}))
				defer srv.Close()
				pf.srv.opts.RouterURL, _ = pf.srv.opts.RouterURL.Parse(srv.URL)
			}
			for i := range 5 {
				start := time.Now()
				w := pf.hello(t, "v1;kind=desktop;idle=1;focus=ses_"+strconv.Itoa(i))
				if d := time.Since(start); w.Code != 200 || d > time.Second {
					t.Fatalf("hello %d: %d in %v", i, w.Code, d)
				}
			}
			settle()
		})
	}
}

// Serving a hello with an unchanged presence header allocates no more than
// serving one without. handleHello is called directly with a reused request
// and a recorder that keeps nothing, so the fixture's own overhead (the
// gate, TLS state, httptest) is out of the count.
func TestPresenceUnchangedHelloAllocatesNothingExtra(t *testing.T) {
	pf := newPresenceFixture(t, false)
	plain, with, c := helloCase(t, pf, "v1;kind=desktop;idle=42;focus=ses_abc")
	var w nopResponse
	w.h = http.Header{}
	// The least of several runs: under -race, pooled buffers make a run
	// now and then count one more or less, in either case.
	run := func(r *http.Request) float64 {
		best := testing.AllocsPerRun(200, func() { pf.srv.handleHello(&w, r, c) })
		for range 6 {
			best = min(best, testing.AllocsPerRun(200, func() { pf.srv.handleHello(&w, r, c) }))
		}
		return best
	}
	run(plain) // warm: the doorbell's first hello, the first forward
	run(with)
	base, got := run(plain), run(with)
	if got != base {
		t.Fatalf("allocs per hello: %v with an unchanged header, %v without", got, base)
	}
}

func helloCase(t testing.TB, pf *presenceFixture, value string) (plain, with *http.Request, c caller) {
	t.Helper()
	fp := pf.ids.mac.Fingerprint()
	c = caller{peer: pf.dirs.byFP[string(fp)], fp: fp, level: contracts.GrantControl}
	plain = httptest.NewRequest("GET", "/mesh/hello", nil)
	with = httptest.NewRequest("GET", "/mesh/hello", nil)
	with.Header.Set(presence.Header, value)
	return
}

// nopResponse is a ResponseWriter that keeps nothing.
type nopResponse struct{ h http.Header }

func (w *nopResponse) Header() http.Header         { return w.h }
func (w *nopResponse) Write(p []byte) (int, error) { return len(p), nil }
func (w *nopResponse) WriteHeader(int)             {}

func BenchmarkHello(b *testing.B) {
	pf := newPresenceFixture(b, false)
	plain, with, c := helloCase(b, pf, "v1;kind=desktop;idle=42;focus=ses_abc")
	var w nopResponse
	w.h = http.Header{}
	b.Run("no header", func(b *testing.B) {
		b.ReportAllocs()
		for range b.N {
			pf.srv.handleHello(&w, plain, c)
		}
	})
	b.Run("unchanged", func(b *testing.B) {
		pf.srv.handleHello(&w, with, c)
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			pf.srv.handleHello(&w, with, c)
		}
	})
	b.Run("changed", func(b *testing.B) {
		// Every hello is news (the focus flips); the sender isn't running,
		// so this is the hello's side alone: queueing the latest.
		a, z := with.Clone(context.Background()), with.Clone(context.Background())
		a.Header.Set(presence.Header, "v1;kind=desktop;idle=42;focus=ses_a")
		z.Header.Set(presence.Header, "v1;kind=desktop;idle=42;focus=ses_z")
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			if i&1 == 0 {
				pf.srv.handleHello(&w, a, c)
			} else {
				pf.srv.handleHello(&w, z, c)
			}
		}
	})
}

// A report the Router didn't take is re-sent by the very next hello, not
// held back until it changes or the refresh is due.
func TestPresenceUndeliveredIsResent(t *testing.T) {
	pf := newPresenceFixture(t, true)
	pf.fixture.mu.Lock()
	pf.presenceStatus = http.StatusInternalServerError
	pf.fixture.mu.Unlock()
	pf.hello(t, "v1;kind=desktop;idle=1;focus=ses_a")
	pf.waitReports(t, 1)
	settle()
	pf.fixture.mu.Lock()
	pf.presenceStatus = 0
	pf.fixture.mu.Unlock()
	pf.advance(time.Second)
	pf.hello(t, "v1;kind=desktop;idle=2;focus=ses_a")
	if got := pf.waitReports(t, 2); got[1].Focus != "ses_a" {
		t.Fatalf("resent report = %+v", got[1])
	}
}
