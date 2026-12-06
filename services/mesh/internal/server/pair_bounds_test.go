package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/devicekey"
	"github.com/drewkidwell/mads/pkg/paircode"
)

// abandonRig is a host with its setup window open and a clock the test
// moves, for counting abandoned pairings at their threshold.
type abandonRig struct {
	f       *fixture
	advance func(time.Duration)
}

func newAbandonRig(t *testing.T) *abandonRig {
	t.Helper()
	f, _, _ := newPairFixture(t)
	f.srv.SetRequireTailnet(false)
	var mu sync.Mutex
	now := time.Now()
	f.srv.opts.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	opened := f.srv.opts.Now()
	f.srv.SetWindow(contracts.Discoverable{OpenedAt: opened, Until: opened.Add(20 * time.Minute)})
	return &abandonRig{f: f, advance: func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }}
}

func (r *abandonRig) key(t *testing.T) *devicekey.Identity {
	t.Helper()
	id, err := devicekey.Generate()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// commit is a discovered joiner's first step; it answers the status and the
// commit id.
func (r *abandonRig) commit(t *testing.T, as *devicekey.Identity, from string) (int, string) {
	t.Helper()
	r.f.srv.pairLimits = newPairLimits(time.Now)
	nonce, _ := paircode.NewNonce()
	w := r.f.serve(t, req{from: from, as: as, method: "POST", target: "/mesh/pair", body: commitBody(t, as, r.f.ids.host, nonce, false)})
	var c PairCommitted
	_ = json.Unmarshal(w.Body.Bytes(), &c)
	return w.Code, c.CommitID
}

// revealWrong reveals a commitment with a nonce it wasn't made for.
func (r *abandonRig) revealWrong(t *testing.T, as *devicekey.Identity, from, id string) int {
	t.Helper()
	r.f.srv.pairLimits = newPairLimits(time.Now)
	nonce, _ := paircode.NewNonce()
	return r.f.serve(t, req{from: from, as: as, method: "POST", target: "/mesh/pair", body: revealBody(id, nonce)}).Code
}

func (r *abandonRig) open() bool { return r.f.srv.DiscoverableNow() }

// The window closes itself when maxAbandoned pairings were started and
// never finished: one fewer leaves it open, and the maxAbandoned-th closes
// it. Three ways a commitment is abandoned, each at that edge.
func TestAbandonedThresholdClosesTheWindowExactlyAtMax(t *testing.T) {
	t.Run("revealed with the wrong nonce", func(t *testing.T) {
		r := newAbandonRig(t)
		for i := 1; i <= maxAbandoned; i++ {
			k, from := r.key(t), "100.0.0."+strconv.Itoa(i)
			code, id := r.commit(t, k, from)
			if code != http.StatusOK || id == "" {
				t.Fatalf("commit %d: %d", i, code)
			}
			if got := r.revealWrong(t, k, from, id); got != http.StatusUnprocessableEntity {
				t.Fatalf("wrong reveal %d: %d", i, got)
			}
			if want := i < maxAbandoned; r.open() != want {
				t.Fatalf("after %d of %d abandoned: window open = %v, want %v", i, maxAbandoned, r.open(), want)
			}
		}
	})

	t.Run("replaced by another key from the same address", func(t *testing.T) {
		r := newAbandonRig(t)
		// The first commitment abandons nothing yet; each key that
		// replaces another from this address abandons one.
		if code, _ := r.commit(t, r.key(t), "100.0.0.1"); code != http.StatusOK {
			t.Fatalf("first commit: %d", code)
		}
		for i := 1; i <= maxAbandoned; i++ {
			code, _ := r.commit(t, r.key(t), "100.0.0.1")
			if want := i < maxAbandoned; r.open() != want {
				t.Fatalf("after %d of %d abandoned: window open = %v, want %v", i, maxAbandoned, r.open(), want)
			}
			if i < maxAbandoned && code != http.StatusOK {
				t.Fatalf("commit %d under the threshold: %d", i, code)
			}
			if i == maxAbandoned && code != http.StatusTooManyRequests {
				t.Fatalf("commit that hit the threshold: %d, want 429", code)
			}
		}
	})

	t.Run("left to expire", func(t *testing.T) {
		r := newAbandonRig(t)
		sweep := func() {
			r.f.serve(t, req{from: "100.0.0.99", as: r.key(t), method: "GET", target: "/mesh/discover"})
		}
		for i := 1; i <= maxAbandoned; i++ {
			if code, _ := r.commit(t, r.key(t), "100.0.0."+strconv.Itoa(i)); code != http.StatusOK {
				t.Fatalf("commit %d: %d", i, code)
			}
			r.advance(commitTTL + time.Second)
			sweep()
			if want := i < maxAbandoned; r.open() != want {
				t.Fatalf("after %d of %d expired: window open = %v, want %v", i, maxAbandoned, r.open(), want)
			}
		}
	})
}

// A joiner that asks again with the same key, from the same address,
// abandons nothing, however often.
func TestRetryingWithTheSameKeyAbandonsNothing(t *testing.T) {
	r := newAbandonRig(t)
	k := r.key(t)
	for i := 0; i < maxCommitsPerWindow; i++ {
		if code, _ := r.commit(t, k, "100.0.0.1"); code != http.StatusOK {
			t.Fatalf("retry %d: %d", i, code)
		}
	}
	if !r.open() {
		t.Fatal("retries closed the window")
	}
}

// Only a joiner's own key may say the codes differed, and only by POST: a
// GET at the same path is no route, and undoes nothing.
func TestPairMismatchIsPostOnly(t *testing.T) {
	f, fp, _ := newPairFixture(t)
	fp.mu.Lock()
	fp.requests["pr_m"] = contracts.PairRequest{ID: "pr_m", Fingerprint: string(f.ids.stranger.Fingerprint()), State: contracts.PairPending}
	fp.mu.Unlock()
	state := func() contracts.PairState {
		fp.mu.Lock()
		defer fp.mu.Unlock()
		return fp.requests["pr_m"].State
	}

	w := f.serve(t, req{from: "100.0.0.1", as: f.ids.stranger, method: "GET", target: "/mesh/pair/pr_m/mismatch"})
	if w.Code != http.StatusNotFound || errorCode(t, w) != "not_found" {
		t.Fatalf("GET mismatch: %d %s", w.Code, w.Body)
	}
	if got := state(); got != contracts.PairPending {
		t.Fatalf("a GET changed the request to %s", got)
	}

	w = f.serve(t, req{from: "100.0.0.1", as: f.ids.idle, method: "POST", target: "/mesh/pair/pr_m/mismatch"})
	if w.Code != http.StatusNotFound || state() != contracts.PairPending {
		t.Fatalf("another key's mismatch: %d, request now %s", w.Code, state())
	}

	w = f.serve(t, req{from: "100.0.0.1", as: f.ids.stranger, method: "POST", target: "/mesh/pair/pr_m/mismatch"})
	if w.Code != http.StatusOK || state() != contracts.PairDeclined {
		t.Fatalf("POST mismatch: %d %s, request now %s", w.Code, w.Body, state())
	}
}

// A joiner may list MaxPeerAddresses addresses; one more is refused before
// the code is touched.
func TestPairJoinAddressCountBoundary(t *testing.T) {
	f, fp, secret := newPairFixture(t)
	join := func(n int) *httptest.ResponseRecorder {
		f.srv.pairLimits = newPairLimits(time.Now)
		addrs := make([]contracts.NetAddress, n)
		for i := range addrs {
			addrs[i] = contracts.NetAddress{Via: "direct", Addr: "10.0.0." + strconv.Itoa(i+1) + ":17380", Kind: "lan"}
		}
		raw, _ := json.Marshal(PairJoin{Secret: base64.RawURLEncoding.EncodeToString(secret), Name: "spark", Addresses: addrs})
		return f.serve(t, req{from: "100.0.0.1", as: f.ids.stranger, method: "POST", target: "/mesh/pair", body: string(raw)})
	}
	if w := join(contracts.MaxPeerAddresses + 1); w.Code != http.StatusUnprocessableEntity || errorCode(t, w) != "bad_address" {
		t.Fatalf("%d addresses: %d %s", contracts.MaxPeerAddresses+1, w.Code, w.Body)
	}
	if fp.calls() != 0 {
		t.Fatal("too many addresses reached the pairing store")
	}
	if w := join(contracts.MaxPeerAddresses); w.Code != http.StatusCreated {
		t.Fatalf("%d addresses: %d %s", contracts.MaxPeerAddresses, w.Code, w.Body)
	}
}

// The per-address limit tables are bounded: they hold pairMemory addresses,
// and the next new one starts them over.
func TestPairLimitMemoryIsBoundedAtPairMemory(t *testing.T) {
	l := newPairLimits(time.Now)
	now := time.Now()
	add := func(i int) { l.perAddr(l.join, "addr-"+strconv.Itoa(i), pairJoinPerAddr, now) }
	for i := 0; i < pairMemory; i++ {
		add(i)
	}
	if len(l.join) != pairMemory {
		t.Fatalf("after %d addresses the table holds %d, want all of them", pairMemory, len(l.join))
	}
	// A known address doesn't start it over.
	add(0)
	if len(l.join) != pairMemory {
		t.Fatalf("a known address changed the table to %d", len(l.join))
	}
	add(pairMemory)
	if len(l.join) != 1 {
		t.Fatalf("one past the bound the table holds %d, want a fresh start of 1", len(l.join))
	}
}

// The commitments kept are bounded at maxCommits: all of them fit, and one
// more drops the one that would expire first.
func TestCommitStoreEvictsTheOldestOnlyPastMaxCommits(t *testing.T) {
	c := &commitStore{}
	now := time.Now()
	put := func(i int) string {
		c.mu.Lock()
		c.started = 0 // the per-window cap is another rule
		c.mu.Unlock()
		id, _, ok := c.put(commitEntry{source: "s" + strconv.Itoa(i), expires: now.Add(time.Duration(i+1) * time.Second)}, now)
		if !ok {
			t.Fatalf("put %d refused", i)
		}
		return id
	}
	ids := make([]string, 0, maxCommits+1)
	for i := 0; i < maxCommits; i++ {
		ids = append(ids, put(i))
	}
	if len(c.m) != maxCommits {
		t.Fatalf("holds %d, want all %d", len(c.m), maxCommits)
	}
	ids = append(ids, put(maxCommits))
	if len(c.m) != maxCommits {
		t.Fatalf("past the bound it holds %d, want %d", len(c.m), maxCommits)
	}
	if _, ok := c.m[ids[0]]; ok {
		t.Error("the oldest commitment was kept")
	}
	if _, ok := c.m[ids[1]]; !ok {
		t.Error("a newer commitment was dropped")
	}
	if _, ok := c.m[ids[maxCommits]]; !ok {
		t.Error("the newest commitment was dropped")
	}
}
