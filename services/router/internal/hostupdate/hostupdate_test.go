package hostupdate_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/services/router/internal/hostaction"
	"github.com/drewkidwell/mads/services/router/internal/hostupdate"
)

var (
	mac    = hostaction.Starter{Device: "FP-MAC", Name: "mac"}
	laptop = hostaction.Starter{Device: "FP-LAPTOP", Name: "laptop"}
)

// fakeUpdate stands in for the Update Service: a check that offers
// `offer`, a download that takes `steps` status reads, and a record of what
// it was asked.
type fakeUpdate struct {
	mu      sync.Mutex
	offer   string // the release this host's check offers ("" none)
	dev     bool
	bare    bool // no `mads up` (supervisor.present false)
	steps   int  // status reads that say downloading before staged
	stageBy map[string]any
	applied []map[string]any
	checks  int
	reads   int
	staged  bool
	cleared int
	failure string // stage fails with this once downloading
	hold    chan struct{}
	checked time.Time
	haveChk bool
}

func (f *fakeUpdate) handler() http.Handler {
	mux := http.NewServeMux()
	check := func() map[string]any {
		return map[string]any{"current_version": "v1.0.0", "latest_version": f.offer, "update_available": f.offer != "" && !f.dev, "dev_build": f.dev, "checked_at": time.Now()}
	}
	mux.HandleFunc("GET /update/status", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.reads++
		st := map[string]any{"stage": map[string]any{"phase": "idle"}, "supervisor": map[string]any{"present": !f.bare}}
		if f.haveChk {
			c := check()
			c["checked_at"] = f.checked
			st["check"] = c
		}
		switch {
		case f.failure != "" && f.reads > 1:
			st["stage"] = map[string]any{"phase": "failed", "version": f.offer, "detail": f.failure}
		case f.staged && f.steps <= 0:
			st["stage"] = map[string]any{"phase": "staged", "version": f.offer}
		case f.staged && f.steps >= 1000: // stuck downloading, progress not moving
			st["stage"] = map[string]any{"phase": "downloading", "version": f.offer, "done": int64(100), "total": 500}
		case f.staged:
			f.steps--
			st["stage"] = map[string]any{"phase": "downloading", "version": f.offer, "done": int64(100 * (4 - f.steps)), "total": 500}
		}
		_ = json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("POST /update/check", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.checks++
		f.haveChk, f.checked = true, time.Now()
		_ = json.NewEncoder(w).Encode(check())
	})
	mux.HandleFunc("POST /update/stage", func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.stageBy = b
		f.staged = true
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("{}"))
	})
	mux.HandleFunc("POST /update/apply", func(w http.ResponseWriter, r *http.Request) {
		if f.hold != nil {
			<-f.hold
		}
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		f.mu.Lock()
		f.applied = append(f.applied, b)
		f.mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	})
	mux.HandleFunc("DELETE /update/apply", func(w http.ResponseWriter, _ *http.Request) {
		f.mu.Lock()
		f.cleared++
		f.mu.Unlock()
		_, _ = w.Write([]byte("{}"))
	})
	return mux
}

func (f *fakeUpdate) snapshot() (applied int, cleared int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.applied), f.cleared
}

type env struct {
	f  *fakeUpdate
	r  *hostupdate.Runner
	ms chan hostaction.Milestone
}

func newEnv(t *testing.T, f *fakeUpdate) *env {
	t.Helper()
	srv := httptest.NewServer(f.handler())
	t.Cleanup(srv.Close)
	e := &env{f: f, ms: make(chan hostaction.Milestone, 16)}
	e.r = hostupdate.New(hostupdate.Options{
		UpdateURL: srv.URL, PollEvery: 5 * time.Millisecond, LongPoll: 2 * time.Second,
		Milestones: func(_ context.Context, m hostaction.Milestone) { e.ms <- m },
	})
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		e.r.Close(ctx)
	})
	return e
}

// until long-polls the request as st until ok accepts it.
func (e *env) until(t *testing.T, st hostaction.Starter, v hostupdate.View, ok func(hostupdate.View) bool) hostupdate.View {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !ok(v) {
		if time.Now().After(deadline) {
			t.Fatalf("stuck at %+v", v)
		}
		next, err := e.r.Get(context.Background(), st, v.ID, v.Version)
		if err != nil {
			t.Fatal(err)
		}
		v = next
	}
	return v
}

func ended(v hostupdate.View) bool { return v.State.Ended() }

func TestRequestStagesThenAsksForTheSwitchWhenIdle(t *testing.T) {
	f := &fakeUpdate{offer: "v1.1.0", steps: 3}
	e := newEnv(t, f)
	v, err := e.r.Start(context.Background(), mac, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	if v.Target != "v1.1.0" || v.State != hostupdate.Downloading {
		t.Fatalf("start = %+v", v)
	}
	// The download's progress is what the starter's long-poll carries.
	sawProgress := false
	v = e.until(t, mac, v, func(v hostupdate.View) bool {
		if v.State == hostupdate.Downloading && v.Total > 0 && v.Done > 0 {
			sawProgress = true
		}
		return ended(v)
	})
	if v.State != hostupdate.SwitchRequested || v.Reason != "" {
		t.Fatalf("ended as %+v", v)
	}
	if !sawProgress {
		t.Error("the long-poll never carried download progress")
	}
	if f.checks != 1 {
		t.Errorf("checks = %d, want the one the request needed", f.checks)
	}
	// The Update Service heard who asked, the version, and "when idle": no
	// remote Restart now.
	if f.stageBy["version"] != "v1.1.0" || f.stageBy["by"].(map[string]any)["device"] != "FP-MAC" || f.stageBy["by"].(map[string]any)["name"] != "mac" {
		t.Errorf("stage body = %v", f.stageBy)
	}
	if len(f.applied) != 1 || f.applied[0]["mode"] != "when_idle" || f.applied[0]["version"] != "v1.1.0" || f.applied[0]["by"].(map[string]any)["device"] != "FP-MAC" {
		t.Errorf("apply body = %v", f.applied)
	}
	// update.requested is the one milestone this kind writes, as the device.
	select {
	case m := <-e.ms:
		p, ok := m.Payload.(contracts.UpdateRequestedPayload)
		if m.Type != contracts.UpdateRequested || m.SessionID != "" || !ok || p.Version != "v1.1.0" || p.By == nil || p.By.Device != "FP-MAC" {
			t.Fatalf("milestone = %+v", m)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no update.requested milestone")
	}
	select {
	case m := <-e.ms:
		t.Fatalf("a second milestone: %+v", m)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestOnlyTheStarterReadsOrCancels(t *testing.T) {
	f := &fakeUpdate{offer: "v1.1.0", steps: 1000}
	e := newEnv(t, f)
	v, err := e.r.Start(context.Background(), mac, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	for name, st := range map[string]hostaction.Starter{"another device": laptop, "this device's user": {}} {
		if _, err := e.r.Get(context.Background(), st, v.ID, 0); !errors.Is(err, hostupdate.ErrNotFound) {
			t.Errorf("%s reads: %v, want not found", name, err)
		}
		if err := e.r.Cancel(st, v.ID); !errors.Is(err, hostupdate.ErrNotFound) {
			t.Errorf("%s cancels: %v, want not found", name, err)
		}
	}
	// One at a time: another device is told who holds the host.
	var busy *hostupdate.BusyError
	if _, err := e.r.Start(context.Background(), laptop, "v1.1.0"); !errors.As(err, &busy) || busy.Holder.Name != "mac" {
		t.Fatalf("second device's start = %v, want busy by mac", err)
	}
	// The starter's own cancel stops it before any switch is asked for.
	if err := e.r.Cancel(mac, v.ID); err != nil {
		t.Fatal(err)
	}
	v = e.until(t, mac, v, ended)
	if v.State != hostupdate.Cancelled {
		t.Fatalf("state = %s", v.State)
	}
	if n, _ := f.snapshot(); n != 0 {
		t.Errorf("a cancelled request asked for the switch")
	}
	// And frees the host for the next device.
	f.mu.Lock()
	f.steps = 0
	f.mu.Unlock()
	if _, err := e.r.Start(context.Background(), laptop, "v1.1.0"); err != nil {
		t.Fatalf("start after cancel: %v", err)
	}
}

func TestRefusals(t *testing.T) {
	t.Run("a version the host's own check doesn't offer", func(t *testing.T) {
		f := &fakeUpdate{offer: "v1.1.0"}
		e := newEnv(t, f)
		var no *hostupdate.NotOfferedError
		for _, want := range []string{"v1.2.0", "v1.0.0", "v0.9.0", "", "latest"} {
			if _, err := e.r.Start(context.Background(), mac, want); !errors.As(err, &no) {
				t.Errorf("start %q = %v, want not offered", want, err)
			}
		}
		if no.Offered != "" && no.Want == "v1.2.0" {
			t.Errorf("error = %+v", no)
		}
		if !f.stagedNothing() {
			t.Error("a refused request staged something")
		}
	})
	t.Run("a host with nothing newer", func(t *testing.T) {
		e := newEnv(t, &fakeUpdate{})
		var no *hostupdate.NotOfferedError
		if _, err := e.r.Start(context.Background(), mac, "v1.1.0"); !errors.As(err, &no) {
			t.Fatalf("start = %v, want not offered", err)
		}
	})
	t.Run("a host mads up didn't start", func(t *testing.T) {
		f := &fakeUpdate{offer: "v1.1.0", bare: true}
		e := newEnv(t, f)
		if _, err := e.r.Start(context.Background(), mac, "v1.1.0"); !errors.Is(err, hostupdate.ErrNotSupervised) {
			t.Fatalf("start = %v, want the not-supervised refusal", err)
		}
		if !f.stagedNothing() {
			t.Error("a host with nothing to switch it staged something")
		}
	})
	t.Run("a dev host", func(t *testing.T) {
		f := &fakeUpdate{offer: "v1.1.0", dev: true}
		e := newEnv(t, f)
		if _, err := e.r.Start(context.Background(), mac, "v1.1.0"); !errors.Is(err, hostupdate.ErrDevBuild) {
			t.Fatalf("start = %v, want the dev build refusal", err)
		}
		if !f.stagedNothing() {
			t.Error("a dev host staged something")
		}
	})
}

func (f *fakeUpdate) stagedNothing() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !f.staged && len(f.applied) == 0
}

// A check made a moment ago stands for the request's; a stale one, or one
// that doesn't offer the version, is made again.
func TestCheckIsRunWhenNeeded(t *testing.T) {
	f := &fakeUpdate{offer: "v1.1.0", haveChk: true, checked: time.Now().Add(-time.Minute)}
	e := newEnv(t, f)
	if _, err := e.r.Start(context.Background(), mac, "v1.1.0"); err != nil {
		t.Fatal(err)
	}
	if f.checks != 0 {
		t.Errorf("a minute-old check was repeated (%d)", f.checks)
	}
	g := &fakeUpdate{offer: "v1.1.0", haveChk: true, checked: time.Now().Add(-time.Hour)}
	e = newEnv(t, g)
	if _, err := e.r.Start(context.Background(), mac, "v1.1.0"); err != nil {
		t.Fatal(err)
	}
	if g.checks != 1 {
		t.Errorf("an hour-old check was trusted (%d checks)", g.checks)
	}
}

// Grant drop (or unpair) of the requester cancels a request that hasn't asked
// for the switch; one that has is the host's business.
func TestGrantDropCancelsBeforeTheSwitchIsRequested(t *testing.T) {
	f := &fakeUpdate{offer: "v1.1.0", steps: 1000}
	e := newEnv(t, f)
	v, err := e.r.Start(context.Background(), mac, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	// Another device's change, or one that keeps admin, changes nothing.
	e.r.Host().GrantChanged("FP-LAPTOP", contracts.GrantNone, false)
	e.r.Host().GrantChanged("FP-MAC", contracts.GrantAdmin, false)
	if got, _ := e.r.Get(context.Background(), mac, v.ID, v.Version+100); got.State.Ended() {
		t.Fatalf("ended by an unrelated change: %+v", got)
	}
	e.r.Host().GrantChanged("FP-MAC", contracts.GrantControl, false)
	v = e.until(t, mac, v, ended)
	if v.State != hostupdate.Cancelled || v.Reason == "" {
		t.Fatalf("after the grant dropped: %+v", v)
	}
	time.Sleep(50 * time.Millisecond)
	if n, _ := f.snapshot(); n != 0 {
		t.Fatalf("asked for the switch after the grant dropped")
	}

	// Once the switch is requested it stays requested.
	g := &fakeUpdate{offer: "v1.1.0"}
	e = newEnv(t, g)
	v, err = e.r.Start(context.Background(), mac, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	v = e.until(t, mac, v, ended)
	if v.State != hostupdate.SwitchRequested {
		t.Fatalf("state = %s", v.State)
	}
	e.r.Host().GrantChanged("FP-MAC", contracts.GrantNone, true)
	if got, err := e.r.Get(context.Background(), mac, v.ID, 0); err != nil || got.State != hostupdate.SwitchRequested {
		t.Fatalf("after unpair: %+v, %v", got, err)
	}
	if n, cleared := g.snapshot(); n != 1 || cleared != 0 {
		t.Fatalf("applied %d, withdrawn %d: the host's request must stand", n, cleared)
	}
}

// A grant that drops while the switch request is in flight withdraws it.
func TestGrantDropDuringTheApplyWithdrawsIt(t *testing.T) {
	f := &fakeUpdate{offer: "v1.1.0", hold: make(chan struct{})}
	e := newEnv(t, f)
	v, err := e.r.Start(context.Background(), mac, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	v = e.until(t, mac, v, func(v hostupdate.View) bool { return v.State == hostupdate.Staged })
	e.r.Host().GrantChanged("FP-MAC", contracts.GrantView, false)
	close(f.hold)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, cleared := f.snapshot(); cleared == 1 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, cleared := f.snapshot(); cleared != 1 {
		t.Fatalf("the request that raced the grant drop was not withdrawn")
	}
	if got, _ := e.r.Get(context.Background(), mac, v.ID, 0); got.State != hostupdate.Cancelled {
		t.Fatalf("state = %s", got.State)
	}
}

func TestStageFailureEndsTheRequest(t *testing.T) {
	f := &fakeUpdate{offer: "v1.1.0", steps: 5, failure: "download: sha256 mismatch"}
	e := newEnv(t, f)
	v, err := e.r.Start(context.Background(), mac, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	v = e.until(t, mac, v, ended)
	if v.State != hostupdate.Failed || v.Reason != "download: sha256 mismatch" {
		t.Fatalf("v = %+v", v)
	}
	if n, _ := f.snapshot(); n != 0 {
		t.Error("asked for the switch after a failed download")
	}
}

func TestLongPollHoldsUntilAChange(t *testing.T) {
	f := &fakeUpdate{offer: "v1.1.0", steps: 1000}
	e := newEnv(t, f)
	v, err := e.r.Start(context.Background(), mac, "v1.1.0")
	if err != nil {
		t.Fatal(err)
	}
	// The first read sees the download's first progress; with the progress
	// then standing still, the next read holds for the long-poll.
	v, err = e.r.Get(context.Background(), mac, v.ID, v.Version)
	if err != nil || v.Done == 0 {
		t.Fatalf("first read = %+v, %v", v, err)
	}
	start := time.Now()
	got, err := e.r.Get(context.Background(), mac, v.ID, v.Version)
	if err != nil {
		t.Fatal(err)
	}
	if time.Since(start) < 1500*time.Millisecond || got.State != hostupdate.Downloading {
		t.Fatalf("poll returned after %s as %+v", time.Since(start), got)
	}
}
