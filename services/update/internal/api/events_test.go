package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/pkg/update/updatetest"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/update/internal/api"
)

// updateEvents are the log's update.* events, oldest first.
func updateEvents(t *testing.T, base string) []contracts.Envelope {
	t.Helper()
	evs, err := dataclient.New(base, "test").Events(context.Background(), 0, "", []string{"update.*"})
	if err != nil {
		t.Fatal(err)
	}
	return evs
}

func eventTypes(evs []contracts.Envelope) []string {
	out := []string{}
	for _, e := range evs {
		out = append(out, string(e.Type))
	}
	return out
}

func wantTypes(t *testing.T, base string, want ...string) []contracts.Envelope {
	t.Helper()
	evs := updateEvents(t, base)
	got := eventTypes(evs)
	if len(got) != len(want) {
		t.Fatalf("update events = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("update events = %v, want %v", got, want)
		}
	}
	return evs
}

// A service over a Data Service, for the watcher's own passes (no goroutine).
func newWatchedServer(t *testing.T, version, base, home string) *api.Server {
	t.Helper()
	return api.New(api.Options{
		Data: dataclient.New(base, "update"), Home: home, Version: version,
		Busy: func(context.Context) (upctl.Busy, error) { return upctl.Busy{}, nil },
	})
}

// A local update writes the same milestones a remote one does, with no `by`:
// staged when the release is installed (the download is automatic or a click,
// before anyone asks for the switch), requested when the user asks for it.
func TestLocalUpdateWritesStagedThenRequested(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	e := newReleaseEnv(t, "v1.0.0", rel)
	e.check(t)
	e.stage(t)
	wantTypes(t, e.base, "update.staged")
	// Staging again (already staged) is nothing new for a local user.
	if resp := postJSON(t, e.url+"/update/stage", nil); resp.StatusCode != http.StatusOK {
		t.Fatalf("second stage = %d", resp.StatusCode)
	}
	wantTypes(t, e.base, "update.staged")

	if resp := postJSON(t, e.url+"/update/apply", map[string]string{"mode": "when_idle"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("apply = %d", resp.StatusCode)
	}
	evs := wantTypes(t, e.base, "update.staged", "update.requested")
	var req contracts.UpdateRequestedPayload
	if err := json.Unmarshal(evs[1].Payload, &req); err != nil || req.Version != "v1.1.0" || req.By != nil {
		t.Fatalf("requested = %+v, %v", req, err)
	}
	if evs[1].SessionID != "" || evs[1].Actor != "update" {
		t.Errorf("requested envelope = %+v, want session-less, actor update", evs[1])
	}
	// The same pending request again says nothing new; withdrawn and asked
	// again is a new request, and says so.
	if resp := postJSON(t, e.url+"/update/apply", map[string]string{"mode": "when_idle"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("second apply = %d", resp.StatusCode)
	}
	wantTypes(t, e.base, "update.staged", "update.requested")
	if err := upctl.ClearRequest(e.home); err != nil {
		t.Fatal(err)
	}
	if resp := postJSON(t, e.url+"/update/apply", map[string]string{"mode": "when_idle"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("third apply = %d", resp.StatusCode)
	}
	wantTypes(t, e.base, "update.staged", "update.requested", "update.requested")
}

// A paired device's request names the version, and must be what the host's
// own verified check offers; its By lands in the staged event, the apply
// request file and the status.
func TestStageNamedVersionAndBy(t *testing.T) {
	t.Parallel()
	rel := updatetest.Serve(t, "v1.1.0", updatetest.Options{})
	by := &upctl.By{Device: "FP-MAC", Name: "mac"}

	t.Run("wrong version", func(t *testing.T) {
		e := newReleaseEnv(t, "v1.0.0", rel)
		e.check(t)
		for _, v := range []string{"v1.2.0", "v1.0.0", "v9.9.9"} {
			resp := postJSON(t, e.url+"/update/stage", map[string]any{"version": v, "by": by})
			if resp.StatusCode != http.StatusConflict {
				t.Errorf("stage %s = %d, want 409", v, resp.StatusCode)
			}
			_ = resp.Body.Close()
		}
		wantTypes(t, e.base) // nothing written
		if st := e.status(t); st.Stage.Phase != "idle" {
			t.Errorf("stage = %+v after refusals", st.Stage)
		}
	})
	t.Run("no check yet", func(t *testing.T) {
		e := newReleaseEnv(t, "v1.0.0", rel)
		if resp := postJSON(t, e.url+"/update/stage", map[string]any{"version": "v1.1.0", "by": by}); resp.StatusCode != http.StatusConflict {
			t.Errorf("stage without a check = %d, want 409", resp.StatusCode)
		}
	})
	t.Run("dev host refuses", func(t *testing.T) {
		for _, v := range []string{"test", "unstamped", "v1.0.0-dirty"} {
			e := newReleaseEnv(t, v, rel)
			e.check(t)
			resp := postJSON(t, e.url+"/update/stage", map[string]any{"version": "v1.1.0", "by": by})
			if resp.StatusCode != http.StatusConflict {
				t.Errorf("dev host %q: stage = %d, want 409", v, resp.StatusCode)
			}
		}
	})
	t.Run("offered version", func(t *testing.T) {
		e := newReleaseEnv(t, "v1.0.0", rel)
		e.check(t)
		resp := postJSON(t, e.url+"/update/stage", map[string]any{"version": "v1.1.0", "by": by})
		if resp.StatusCode != http.StatusAccepted {
			t.Fatalf("stage = %d, want 202", resp.StatusCode)
		}
		deadline := time.Now().Add(30 * time.Second)
		for e.status(t).Stage.Phase != "staged" && time.Now().Before(deadline) {
			time.Sleep(20 * time.Millisecond)
		}
		// requested is the Router runner's for a paired device: not written here.
		evs := wantTypes(t, e.base, "update.staged")
		var p contracts.UpdateStagedPayload
		_ = json.Unmarshal(evs[0].Payload, &p)
		if p.Version != "v1.1.0" || p.By == nil || p.By.Device != "FP-MAC" || p.By.Name != "mac" {
			t.Fatalf("staged = %+v", p)
		}

		// Apply must name the staged release when it names one.
		if resp := postJSON(t, e.url+"/update/apply", map[string]any{"mode": "when_idle", "version": "v1.2.0", "by": by}); resp.StatusCode != http.StatusConflict {
			t.Errorf("apply of another version = %d, want 409", resp.StatusCode)
		}
		if r, _ := upctl.ReadRequest(e.home); r != nil {
			t.Fatalf("request written for the wrong version: %+v", r)
		}
		resp = postJSON(t, e.url+"/update/apply", map[string]any{"mode": "when_idle", "version": "v1.1.0", "by": by})
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("apply = %d", resp.StatusCode)
		}
		got := decodeJSON[statusJSON](t, resp)
		if got.PendingRequest == nil || got.PendingRequest.By == nil || got.PendingRequest.By.Name != "mac" {
			t.Fatalf("status pending request = %+v", got.PendingRequest)
		}
		r, err := upctl.ReadRequest(e.home)
		if err != nil || r == nil || r.By == nil || *r.By != *by || r.Mode != upctl.ModeWhenIdle {
			t.Fatalf("request file = %+v, %v", r, err)
		}
	})
}

// A request file written before By existed reads, and has none.
func TestRequestWithoutByReads(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "run"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "run", "update-request.json"), []byte(`{"name":"v1.1.0","mode":"when_idle","requested_at":"2026-12-03T10:00:00Z"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r, err := upctl.ReadRequest(home)
	if err != nil || r == nil || r.By != nil || r.Name != "v1.1.0" {
		t.Fatalf("old request = %+v, %v", r, err)
	}
}

func writeSwitch(t *testing.T, home string, sw upctl.SwitchState) {
	t.Helper()
	if err := upctl.WriteState(home, upctl.State{PID: os.Getpid(), Version: "v1.1.0", StartedAt: time.Now(), Switch: &sw}); err != nil {
		t.Fatal(err)
	}
}

// The switch happens across a restart of every service, so its milestone is
// written from `mads up`'s state, once: not again by a later pass, a restart
// of the Update Service, or the state being rewritten (a warning added
// stamps a new time) , but again for a new request.
func TestSwitchedIsWrittenExactlyOnce(t *testing.T) {
	t.Parallel()
	base := datatest.Start(t)
	home := t.TempDir()
	ctx := context.Background()
	asked := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	by := &upctl.By{Device: "FP-MAC", Name: "mac"}

	srv := newWatchedServer(t, "v1.1.0", base, home)
	if srv.WatchOnce(ctx) {
		t.Fatal("wrote a milestone with no state")
	}
	// A switch under way is not an outcome.
	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseSwitching, From: "v1.0.0", To: "v1.1.0", By: by, RequestedAt: asked})
	if srv.WatchOnce(ctx) {
		t.Fatal("wrote a milestone for a switch in progress")
	}
	wantTypes(t, base)

	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseDone, From: "v1.0.0", To: "v1.1.0", By: by, RequestedAt: asked, At: time.Now()})
	if !srv.WatchOnce(ctx) {
		t.Fatal("did not write the switched milestone")
	}
	if srv.WatchOnce(ctx) {
		t.Fatal("wrote it twice")
	}
	// The Update Service restarting (a new process over the same home).
	again := newWatchedServer(t, "v1.1.0", base, home)
	if again.WatchOnce(ctx) {
		t.Fatal("a restarted Update Service wrote it again")
	}
	// `mads up` rewrites the state with a warning and a new time.
	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseDone, From: "v1.0.0", To: "v1.1.0", By: by, RequestedAt: asked, At: time.Now().Add(time.Minute), Warnings: []string{"peer x didn't answer"}})
	if again.WatchOnce(ctx) {
		t.Fatal("a rewritten state wrote it again")
	}
	evs := wantTypes(t, base, "update.switched")
	var p contracts.UpdateSwitchedPayload
	_ = json.Unmarshal(evs[0].Payload, &p)
	if p.From != "v1.0.0" || p.To != "v1.1.0" || p.By == nil || p.By.Name != "mac" {
		t.Fatalf("switched = %+v", p)
	}

	// The same versions asked for again later (a rollback in between, say)
	// is a new request and a new milestone.
	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseDone, From: "v1.0.0", To: "v1.1.0", RequestedAt: asked.Add(time.Hour), At: time.Now()})
	if !again.WatchOnce(ctx) {
		t.Fatal("a new request's switch wasn't written")
	}
	evs = wantTypes(t, base, "update.switched", "update.switched")
	var local contracts.UpdateSwitchedPayload
	_ = json.Unmarshal(evs[1].Payload, &local)
	if local.By != nil {
		t.Errorf("a local switch names %+v", local.By)
	}
}

func TestRolledBackAndFailedAreWrittenOnce(t *testing.T) {
	t.Parallel()
	base := datatest.Start(t)
	home := t.TempDir()
	ctx := context.Background()
	asked := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	srv := newWatchedServer(t, "v1.0.0", base, home)

	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseRolledBack, From: "v1.0.0", To: "v1.1.0", Detail: "v1.1.0 did not come up: data exited", RequestedAt: asked, At: time.Now(),
		By: &upctl.By{Device: "FP-MAC", Name: "mac"}})
	if !srv.WatchOnce(ctx) || srv.WatchOnce(ctx) {
		t.Fatal("rolled back must be written exactly once")
	}
	evs := wantTypes(t, base, "update.rolled_back")
	var p contracts.UpdateRolledBackPayload
	_ = json.Unmarshal(evs[0].Payload, &p)
	if p.From != "v1.0.0" || p.To != "v1.1.0" || p.Reason != "v1.1.0 did not come up: data exited" || p.By == nil {
		t.Fatalf("rolled back = %+v", p)
	}

	// A switch mads up refused ends the asker's wait as a rollback does.
	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseFailed, From: "v1.0.0", To: "v1.2.0", Detail: "database backup failed", RequestedAt: asked.Add(time.Hour), At: time.Now()})
	if !srv.WatchOnce(ctx) {
		t.Fatal("failed switch not written")
	}
	wantTypes(t, base, "update.rolled_back", "update.rolled_back")
}

// Waiting is once per episode (a request), not per busy count or poll.
func TestWaitingIsWrittenOncePerEpisode(t *testing.T) {
	t.Parallel()
	base := datatest.Start(t)
	home := t.TempDir()
	ctx := context.Background()
	asked := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	srv := newWatchedServer(t, "v1.0.0", base, home)

	wait := func(at time.Time, turns int) upctl.SwitchState {
		return upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, From: "v1.0.0", To: "v1.1.0", RequestedAt: at, At: time.Now(), Busy: &upctl.Busy{Turns: turns}}
	}
	// No busy count (mads up couldn't ask the Router): nothing to say yet.
	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseWaitingIdle, From: "v1.0.0", To: "v1.1.0", RequestedAt: asked, Detail: "can't ask the Router"})
	if srv.WatchOnce(ctx) {
		t.Fatal("waiting written without a busy count")
	}
	writeSwitch(t, home, wait(asked, 2))
	if !srv.WatchOnce(ctx) {
		t.Fatal("waiting not written")
	}
	for _, turns := range []int{2, 1, 3} {
		writeSwitch(t, home, wait(asked, turns))
		if srv.WatchOnce(ctx) {
			t.Fatalf("waiting written again at %d busy", turns)
		}
	}
	evs := wantTypes(t, base, "update.waiting")
	var p contracts.UpdateWaitingPayload
	_ = json.Unmarshal(evs[0].Payload, &p)
	if p.Version != "v1.1.0" || p.Busy.Turns != 2 {
		t.Fatalf("waiting = %+v", p)
	}
	// Later, then asked again: a new episode.
	writeSwitch(t, home, wait(asked.Add(time.Minute), 1))
	if !srv.WatchOnce(ctx) {
		t.Fatal("a new request's waiting wasn't written")
	}
	wantTypes(t, base, "update.waiting", "update.waiting")
}

// A Data Service that is down leaves the milestone to be written on the
// next pass, not lost and not remembered as written.
func TestMilestoneRetriesWhenDataIsDown(t *testing.T) {
	t.Parallel()
	base := datatest.Start(t)
	home := t.TempDir()
	ctx := context.Background()
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusBadGateway) }))
	srv := api.New(api.Options{Data: dataclient.New(down.URL, "update"), Home: home, Version: "v1.1.0",
		Busy: func(context.Context) (upctl.Busy, error) { return upctl.Busy{}, nil }})
	writeSwitch(t, home, upctl.SwitchState{Phase: upctl.PhaseDone, From: "v1.0.0", To: "v1.1.0", RequestedAt: time.Now(), At: time.Now()})
	if srv.WatchOnce(ctx) {
		t.Fatal("reported a write that failed")
	}
	down.Close()
	if !newWatchedServer(t, "v1.1.0", base, home).WatchOnce(ctx) {
		t.Fatal("the milestone was lost with the failed write")
	}
	wantTypes(t, base, "update.switched")
}
