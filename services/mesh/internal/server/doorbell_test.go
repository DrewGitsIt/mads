package server

import (
	"slices"
	"sync"
	"testing"
	"time"
)

// A hello after a quiet spell rings the Router's doorbell once; hellos
// that keep coming don't (docs/MESH-MODE-DESIGN.md, "Reachability").
func TestHelloAfterQuietRingsTheRouter(t *testing.T) {
	f := newFixture(t)
	var mu sync.Mutex
	now := time.Unix(1_000_000, 0)
	f.srv.opts.Now = func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
	advance := func(d time.Duration) { mu.Lock(); now = now.Add(d); mu.Unlock() }
	heard := func() []string {
		f.mu.Lock()
		defer f.mu.Unlock()
		return slices.Clone(f.heard)
	}
	wait := func(n int) {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for len(heard()) < n {
			if time.Now().After(deadline) {
				t.Fatalf("rings = %v, want %d", heard(), n)
			}
			time.Sleep(5 * time.Millisecond)
		}
	}
	mac := string(f.ids.mac.Fingerprint())

	// The first hello since this service started is news.
	if w := f.do(t, "100.0.0.1", "GET", "/mesh/hello", nil); w.Code != 200 {
		t.Fatalf("hello: %d %s", w.Code, w.Body)
	}
	wait(1)
	// Steady hellos, 5 s apart, are not.
	for range 4 {
		advance(5 * time.Second)
		f.do(t, "100.0.0.1", "GET", "/mesh/hello", nil)
	}
	// Back after a quiet spell: news again.
	advance(quietSpell)
	f.do(t, "100.0.0.1", "GET", "/mesh/hello", nil)
	wait(2)
	// Another device's first hello is its own.
	f.do(t, "100.0.0.2", "GET", "/mesh/hello", nil)
	wait(3)
	time.Sleep(50 * time.Millisecond) // a stray ring would have landed by now
	if got, want := heard(), []string{mac, mac, string(f.ids.phone.Fingerprint())}; !slices.Equal(got, want) {
		t.Fatalf("rings = %v, want %v", got, want)
	}
}
