package engine

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/template"
	"github.com/drewkidwell/mads/providers/fake"
)

const oneSecondTemplate = `name: one-second
stages:
  - name: build
    command: sleep 1
`

// When the task-list read fails while a task is still running, the
// scheduler used to `continue` straight back into the same read: no wait, no
// look at the results channel. Against a data service whose listener had
// gone away that was a hot loop of dial goroutines, and the finished task's
// result sender sat on the unbuffered channel for good (the CI hang in
// TestStageTimeoutUsesWallClock: httptest's Close stops the listener, then
// waits on the engine's open event stream, which the engine never closes
// because it never leaves the loop).
//
// A proxy in front of the real data service fails only GET /tasks on
// command, and counts those reads. The scheduler must back off to its poll
// interval while the read fails, collect the running task's result, and
// return the read error once nothing is left running.
func TestSchedulerBacksOffWhenTaskReadFailsWhileRunning(t *testing.T) {
	h := newHarness(t)
	target, err := url.Parse(h.base)
	if err != nil {
		t.Fatal(err)
	}
	var failReads atomic.Bool
	var failedReads atomic.Int64
	proxy := httputil.NewSingleHostReverseProxy(target)
	front := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failReads.Load() && r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/tasks") {
			failedReads.Add(1)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	defer front.Close()

	parsed, verr := template.Check([]byte(oneSecondTemplate), func(string) bool { return true })
	if verr != nil {
		t.Fatal(verr)
	}
	seeded := h.seed(contracts.Task{Title: "reads fail mid-run"})

	type outcome struct {
		sum *Summary
		err error
	}
	done := make(chan outcome, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		sum, err := Run(ctx, Config{
			Data: dataclient.New(front.URL, "pipeline"), Provider: fake.New(), SessionID: h.sess.ID,
			Template: parsed, Cwd: h.cwd, Concurrency: 1,
			StageTimeout: time.Minute, LeaseTTL: time.Minute,
		})
		done <- outcome{sum, err}
	}()

	// Wait until the stage is running, then fail every task-list read.
	for deadline := time.Now().Add(10 * time.Second); h.task(t, seeded[0].ID).Status != contracts.StatusInProgress; {
		if time.Now().After(deadline) {
			t.Fatal("the task never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	failReads.Store(true)
	time.Sleep(500 * time.Millisecond)
	// One read per poll interval is expected; a hot loop makes thousands.
	if n := failedReads.Load(); n > 20 {
		failReads.Store(false) // let the run end so the test can clean up
		t.Fatalf("%d failed task-list reads in 500ms: the scheduler is spinning on the error instead of waiting", n)
	}

	select {
	case o := <-done:
		if o.err == nil {
			t.Errorf("Run returned no error although every task-list read failed: %+v", o.sum)
		}
	case <-time.After(8 * time.Second):
		cancel()
		t.Fatal("Run did not return after the running task finished: its result was never collected")
	}
}

// runUntilCleanup starts Run in the background and registers a cleanup that
// cancels it and waits (bounded) for it to return. Cleanups run last-in
// first-out, so this one runs before the data service's own: a test that
// fails early can't leave the engine running against a service that is
// closing, which blocks that close on the engine's open event stream.
func runUntilCleanup(t *testing.T, cfg Config) <-chan *Summary {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan *Summary, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		sum, err := Run(ctx, cfg)
		if err != nil && ctx.Err() == nil {
			t.Error(err)
		}
		done <- sum
	}()
	t.Cleanup(func() {
		cancel()
		select {
		case <-returned:
		case <-time.After(10 * time.Second):
			t.Error("Run did not return within 10s of being cancelled")
		}
	})
	return done
}
