package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/installdir"
	"github.com/drewkidwell/mads/pkg/upctl"
)

// statusServer is a Router that says idle, or busy, at /update/status.
func statusServer(t *testing.T, busy *atomic.Bool) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if busy.Load() {
			_, _ = w.Write([]byte(`{"busy":{"turns":1,"pipeline_tasks":0}}`))
			return
		}
		_, _ = w.Write([]byte(`{"busy":{"turns":0,"pipeline_tasks":0}}`))
	}))
	t.Cleanup(srv.Close)
	return strings.TrimPrefix(srv.URL, "http://")
}

func countdownRun(t *testing.T, busy *atomic.Bool, countdown, grace time.Duration) (*upRun, upctl.Request) {
	t.Helper()
	home := t.TempDir()
	u := &upRun{
		home: home, supervisor: true, stderr: io.Discard, name: "v1", info: installdir.Info{Version: "v1"},
		routerAddr: statusServer(t, busy), token: "tok",
		app:       &upctl.AppInfo{Kind: upctl.AppAppImage, Version: "1", ShellAPI: 1},
		countdown: countdown, countdownGrace: grace,
	}
	req := upctl.Request{Name: "v2", Mode: upctl.ModeWhenIdle, RequestedAt: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)}
	if err := upctl.WriteRequest(home, req); err != nil {
		t.Fatal(err)
	}
	r, _ := upctl.ReadRequest(home)
	return u, *r
}

func TestWantsCountdown(t *testing.T) {
	shell := &upctl.AppInfo{Kind: upctl.AppAppImage}
	cases := []struct {
		name string
		app  *upctl.AppInfo
		mode string
		want bool
	}{
		{"shell, when idle", shell, upctl.ModeWhenIdle, true},
		{"headless", nil, upctl.ModeWhenIdle, false},
		{"app kind none", &upctl.AppInfo{Kind: upctl.AppNone}, upctl.ModeWhenIdle, false},
		{"a developer's now", shell, upctl.ModeNow, false},
	}
	for _, c := range cases {
		u := &upRun{app: c.app}
		if got := u.wantsCountdown(upctl.Request{Mode: c.mode}); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// The window's proceed releases the switch long before the deadline, and the
// state file said "countdown" with that deadline while it waited.
func TestCountdownProceedReleasesEarly(t *testing.T) {
	var busy atomic.Bool
	u, req := countdownRun(t, &busy, 3*time.Second, 30*time.Second)
	go func() {
		// Wait until the countdown is up, as the window does, then answer it.
		for {
			if st, _ := upctl.ReadState(u.home); st != nil && st.Switch != nil && st.Switch.Phase == upctl.PhaseCountdown {
				if st.Switch.CountdownSeconds != 3 || st.Switch.Deadline.IsZero() || !st.Switch.RequestedAt.Equal(req.RequestedAt) {
					t.Errorf("countdown state = %+v", st.Switch)
				}
				_ = upctl.WriteProceed(u.home, req.RequestedAt)
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}()
	start := time.Now()
	if got := u.runCountdown(context.Background(), req); got != countdownGo {
		t.Fatalf("result = %v, want go", got)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("took %s: proceed did not release it", d)
	}
	if upctl.ProceedFor(u.home, req.RequestedAt) {
		t.Error("the answer was left behind for the next request")
	}
}

// Nobody answers (a host with no one at the window): it goes ahead at the deadline.
func TestCountdownGoesAheadAtTheDeadline(t *testing.T) {
	var busy atomic.Bool
	u, req := countdownRun(t, &busy, 50*time.Millisecond, 250*time.Millisecond)
	start := time.Now()
	if got := u.runCountdown(context.Background(), req); got != countdownGo {
		t.Fatalf("result = %v, want go", got)
	}
	if d := time.Since(start); d < 250*time.Millisecond || d > 5*time.Second {
		t.Errorf("went ahead after %s, want about the 300ms deadline", d)
	}
}

// A stale answer for an earlier request does not release this one.
func TestCountdownIgnoresAnotherRequestsAnswer(t *testing.T) {
	var busy atomic.Bool
	u, req := countdownRun(t, &busy, 50*time.Millisecond, 400*time.Millisecond)
	_ = upctl.WriteProceed(u.home, req.RequestedAt.Add(-time.Hour))
	start := time.Now()
	// runCountdown clears any answer first, then only an answer to this request counts.
	if got := u.runCountdown(context.Background(), req); got != countdownGo {
		t.Fatalf("result = %v", got)
	}
	if time.Since(start) < 400*time.Millisecond {
		t.Error("a stale answer released the switch early")
	}
}

// Cancel (the request withdrawn) stops the switch and clears the state.
func TestCountdownCancelWithdraws(t *testing.T) {
	var busy atomic.Bool
	u, req := countdownRun(t, &busy, 3*time.Second, 30*time.Second)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = upctl.ClearRequest(u.home)
	}()
	if got := u.runCountdown(context.Background(), req); got != countdownStopped {
		t.Fatalf("result = %v, want stopped", got)
	}
	if st, _ := upctl.ReadState(u.home); st == nil || st.Switch != nil {
		t.Errorf("state after cancel = %+v, want no switch", st)
	}
}

// A newer request replaces the one counting down: stop, and let the poll start it over.
func TestCountdownReplacedRequestStops(t *testing.T) {
	var busy atomic.Bool
	u, req := countdownRun(t, &busy, 3*time.Second, 30*time.Second)
	go func() {
		time.Sleep(200 * time.Millisecond)
		_ = upctl.WriteRequest(u.home, upctl.Request{Name: "v3", Mode: upctl.ModeWhenIdle, RequestedAt: req.RequestedAt.Add(time.Minute)})
	}()
	if got := u.runCountdown(context.Background(), req); got != countdownStopped {
		t.Fatalf("result = %v, want stopped", got)
	}
}

// Quitting during the countdown stops it.
func TestCountdownEndsWithTheProcess(t *testing.T) {
	var busy atomic.Bool
	u, req := countdownRun(t, &busy, 3*time.Second, 30*time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	go func() { time.Sleep(150 * time.Millisecond); cancel() }()
	if got := u.runCountdown(ctx, req); got != countdownStopped {
		t.Fatalf("result = %v, want stopped", got)
	}
}

// Work that started during the countdown puts the update back to waiting.
func TestCountdownBusyAgainWaits(t *testing.T) {
	var busy atomic.Bool
	u, req := countdownRun(t, &busy, 50*time.Millisecond, 100*time.Millisecond)
	busy.Store(true)
	if got := u.runCountdown(context.Background(), req); got != countdownBusy {
		t.Fatalf("result = %v, want busy", got)
	}
	st, _ := upctl.ReadState(u.home)
	if st == nil || st.Switch == nil || st.Switch.Phase != upctl.PhaseWaitingIdle || st.Switch.Busy == nil || st.Switch.Busy.Turns != 1 {
		t.Fatalf("state = %+v", st)
	}
	if u.pending == nil || u.pending.Name != "v2" {
		t.Errorf("pending = %+v, want the request kept", u.pending)
	}
}

// The outcome is marked recorded only after the Update Service says it is in the log.
func TestRecordOutcomeWaitsForTheUpdateService(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/update/milestones/flush" || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer tok" {
			http.Error(w, "no", http.StatusBadRequest)
			return
		}
		if calls.Add(1) < 3 {
			w.WriteHeader(http.StatusServiceUnavailable) // not up yet, or its log is down
			return
		}
		_, _ = w.Write([]byte(`{"recorded":true}`))
	}))
	t.Cleanup(srv.Close)

	home := t.TempDir()
	asked := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	u := &upRun{home: home, supervisor: true, stderr: io.Discard, name: "v2", info: installdir.Info{Version: "v2"},
		updateAddr: strings.TrimPrefix(srv.URL, "http://"), token: "tok", recorded: make(chan upctl.SwitchState, 1)}
	u.setSwitch(&upctl.SwitchState{Phase: upctl.PhaseDone, To: "v2", From: "v1", RequestedAt: asked})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go u.recordOutcome(ctx, *u.sw)
	select {
	case done := <-u.recorded:
		if calls.Load() < 3 {
			t.Errorf("recorded after %d asks, want it to keep asking until the service said yes", calls.Load())
		}
		u.markRecorded(done)
	case <-time.After(10 * time.Second):
		t.Fatal("never recorded")
	}
	if st, _ := upctl.ReadState(home); st == nil || st.Switch == nil || !st.Switch.Recorded || st.Switch.Phase != upctl.PhaseDone {
		t.Fatalf("state = %+v", st)
	}

	// A newer switch's state is not marked by an older switch's record.
	u.setSwitch(&upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, To: "v3", RequestedAt: asked.Add(time.Hour)})
	u.markRecorded(upctl.SwitchState{Phase: upctl.PhaseDone, To: "v2", RequestedAt: asked})
	if u.sw.Recorded {
		t.Error("marked a different switch recorded")
	}
}
