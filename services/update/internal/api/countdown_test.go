package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/update/internal/api"
)

// The window answers a countdown through POST /update/countdown: proceed names
// the pending request (so a stale answer releases nothing), cancel withdraws it.
func TestCountdownProceedAndCancel(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)

	// Nothing waiting: nothing to proceed with.
	if resp := postJSON(t, e.url+"/update/countdown", map[string]string{"action": "proceed"}); resp.StatusCode != http.StatusConflict {
		t.Errorf("proceed with no request = %d, want 409", resp.StatusCode)
	}
	if resp := postJSON(t, e.url+"/update/countdown", map[string]string{"action": "later"}); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("unknown action = %d, want 400", resp.StatusCode)
	}

	at := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	if err := upctl.WriteRequest(e.home, upctl.Request{Name: "v1.1.0", Mode: upctl.ModeWhenIdle, RequestedAt: at}); err != nil {
		t.Fatal(err)
	}
	if resp := postJSON(t, e.url+"/update/countdown", map[string]string{"action": "proceed"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("proceed = %d", resp.StatusCode)
	}
	if !upctl.ProceedFor(e.home, at) || upctl.ProceedFor(e.home, at.Add(time.Second)) {
		t.Error("proceed was not recorded against exactly that request")
	}
	if r, _ := upctl.ReadRequest(e.home); r == nil {
		t.Error("proceed withdrew the request")
	}

	if resp := postJSON(t, e.url+"/update/countdown", map[string]string{"action": "cancel"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("cancel = %d", resp.StatusCode)
	}
	if r, _ := upctl.ReadRequest(e.home); r != nil {
		t.Errorf("cancel left the request: %+v", r)
	}
}

// The status the window polls carries the countdown and its deadline.
func TestStatusCarriesTheCountdown(t *testing.T) {
	t.Parallel()
	e := newReleaseEnv(t, "v1.0.0", updatetest.Serve(t, "v1.1.0", updatetest.Options{}))
	dl := time.Now().Add(7 * time.Second).UTC().Truncate(time.Second)
	writeSwitch(t, e.home, upctl.SwitchState{Phase: upctl.PhaseCountdown, From: "v1.0.0", To: "v1.1.0", Deadline: dl, CountdownSeconds: 3})
	sw := e.status(t).Supervisor.Switch
	if sw == nil || sw.Phase != upctl.PhaseCountdown || !sw.Deadline.Equal(dl) || sw.CountdownSeconds != 3 {
		t.Fatalf("switch = %+v", sw)
	}
}

// A flush writes the finished switch's milestone at once and says it is in
// the log; the watcher and any number of flushes together still write it once.
func TestFlushMilestoneWritesOnceAmongRacingWriters(t *testing.T) {
	t.Parallel()
	base := datatest.Start(t)
	home := t.TempDir()
	asked := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	srv := api.New(api.Options{
		Data: dataclient.New(base, "update"), Home: home, Version: "v1.1.0",
		Busy: func(context.Context) (upctl.Busy, error) { return upctl.Busy{}, nil },
	})
	ts := httptest.NewServer(srv.Handler(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	t.Cleanup(ts.Close)

	// No switch: nothing to record (the caller keeps asking).
	if resp := postJSON(t, ts.URL+"/update/milestones/flush", nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("flush with no switch = %d, want 503", resp.StatusCode)
	}
	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseDone, From: "v1.0.0", To: "v1.1.0", RequestedAt: asked, At: time.Now()})

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if i%2 == 0 {
				srv.WatchOnce(context.Background())
				return
			}
			resp := postJSON(t, ts.URL+"/update/milestones/flush", nil)
			if resp.StatusCode != http.StatusOK {
				t.Errorf("flush = %d, want 200", resp.StatusCode)
			}
			_ = resp.Body.Close()
		}()
	}
	wg.Wait()
	wantTypes(t, base, "update.switched")
	if resp := postJSON(t, ts.URL+"/update/milestones/flush", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("flush after it was written = %d, want 200", resp.StatusCode)
	}
	wantTypes(t, base, "update.switched")
}

// With the Data Service down the milestone is not in the log, so the flush says
// so (503) and `mads up` does not mark the outcome recorded.
func TestFlushMilestoneIsNotRecordedWhileDataIsDown(t *testing.T) {
	t.Parallel()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	t.Cleanup(down.Close)
	home := t.TempDir()
	srv := api.New(api.Options{
		Data: dataclient.New(down.URL, "update"), Home: home, Version: "v1.1.0",
		Busy: func(context.Context) (upctl.Busy, error) { return upctl.Busy{}, nil },
	})
	ts := httptest.NewServer(srv.Handler(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("{}")) }))
	t.Cleanup(ts.Close)
	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseDone, From: "v1.0.0", To: "v1.1.0", RequestedAt: time.Now(), At: time.Now()})
	if resp := postJSON(t, ts.URL+"/update/milestones/flush", nil); resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("flush with the log down = %d, want 503", resp.StatusCode)
	}
}
