package server

import (
	"testing"
	"time"
)

// The pairing limiter refills one token per `every`, not all at once: after
// the burst is spent, half a period later is still refused (and says how long
// is left), a full period later lets one more through.
func TestBucketRefillsOneTokenPerPeriod(t *testing.T) {
	r := rate{burst: 5, every: 12 * time.Second}
	var b bucket
	t0 := time.Unix(1_700_000_000, 0)
	for i := range r.burst {
		if _, ok := b.take(r, t0); !ok {
			t.Fatalf("take %d of the burst refused", i+1)
		}
	}
	wait, ok := b.take(r, t0.Add(6*time.Second))
	if ok {
		t.Fatal("half a period after the burst: allowed, want refused")
	}
	if wait != 6*time.Second {
		t.Fatalf("half a period after the burst: wait %v, want 6s", wait)
	}
	if _, ok := b.take(r, t0.Add(12*time.Second)); !ok {
		t.Fatal("a full period after the burst: refused, want one more")
	}
	if _, ok := b.take(r, t0.Add(12*time.Second)); ok {
		t.Fatal("a second take in the same instant: allowed, want refused")
	}
}
