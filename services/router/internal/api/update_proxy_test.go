package api_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/upctl"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// The self-update flow itself is the Update Service's (services/update);
// the Router owns GET /update/internal/busy and the proxy in front of the rest.

type busyEnv struct {
	url  string
	base string // Data Service
	sup  *supervisor.Supervisor
}

func newBusyEnv(t *testing.T) *busyEnv {
	t.Helper()
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	opts := testOptions(t, data, sup)
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	return &busyEnv{url: srv.URL, base: base, sup: sup}
}

func (e *busyEnv) busy(t *testing.T) upctl.Busy {
	t.Helper()
	resp, err := http.Get(e.url + "/update/internal/busy") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("busy status = %d", resp.StatusCode)
	}
	return decodeJSON[upctl.Busy](t, resp)
}

func TestUpdateBusyEndpoint(t *testing.T) {
	e := newBusyEnv(t)
	ctx := context.Background()
	data := dataclient.New(e.base, "session")

	resp := postJSON(t, e.url+"/sessions", map[string]string{"name": "busy", "provider": "fake"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session = %d", resp.StatusCode)
	}
	created := decodeJSON[struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}](t, resp)
	id := created.Session.ID

	// An open session that is idle doesn't count (decision 16).
	if b := e.busy(t); !b.Idle() {
		t.Fatalf("idle session counted: %+v", b)
	}
	set := func(state string) {
		t.Helper()
		if err := data.SetSessionAgentState(ctx, id, contracts.AgentState{State: state, Since: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	set(contracts.AgentWorking)
	if b := e.busy(t); b.Turns != 1 || b.PipelineTasks != 0 || b.Idle() {
		t.Fatalf("working session: %+v, want 1 turn", b)
	}
	// A record that says inactive while its child runs (another Router's
	// boot sweep on a shared database) still counts: the agent is working.
	sess, err := data.Session(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	sess.Activity = contracts.SessionInactive
	if err := data.UpdateSession(ctx, &sess); err != nil {
		t.Fatal(err)
	}
	if b := e.busy(t); b.Turns != 1 {
		t.Fatalf("working session recorded inactive: %+v, want 1 turn", b)
	}
	set(contracts.AgentIdle)
	if b := e.busy(t); !b.Idle() {
		t.Fatalf("after the turn ended: %+v", b)
	}

	// A running pipeline counts.
	if _, err := e.sup.SpawnPipeline(ctx, "run_busy", id, "tpl_test", nil); err != nil {
		t.Fatalf("SpawnPipeline: %v", err)
	}
	if b := e.busy(t); b.PipelineTasks != 1 || b.Turns != 0 {
		t.Fatalf("running pipeline: %+v, want 1 pipeline task", b)
	}
	if err := e.sup.TerminatePipeline(ctx, "run_busy"); err != nil {
		t.Fatal(err)
	}
	if b := e.busy(t); !b.Idle() {
		t.Fatalf("after the pipeline ended: %+v", b)
	}

	// A "working" record with no live child (the process died and the record
	// wasn't cleared) is not a turn in progress.
	if err := e.sup.TerminateSession(ctx, id); err != nil {
		t.Fatal(err)
	}
	set(contracts.AgentWorking)
	if b := e.busy(t); !b.Idle() {
		t.Fatalf("stale working record counted: %+v", b)
	}
}

func TestUpdateProxy(t *testing.T) {
	var gotPath, gotAuth, gotOrigin string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotAuth, gotOrigin = r.Method+" "+r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Origin")
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte(`{"from":"update"}`))
	}))
	defer up.Close()
	data := dataclient.New(datatest.Start(t), "router")
	opts := testOptions(t, data, nil)
	opts.UpdateURL = up.URL
	opts.Tokens = localauth.NewStatic("install-tok")
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)

	req, _ := http.NewRequest(http.MethodPost, srv.URL+"/update/stage", nil)
	req.Header.Set("Authorization", "Bearer browser-held")
	req.Header.Set("Origin", "http://evil.example")
	resp, err := http.DefaultClient.Do(req) //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeJSON[map[string]string](t, resp); resp.StatusCode != http.StatusAccepted || got["from"] != "update" {
		t.Fatalf("proxied response = %d %v", resp.StatusCode, got)
	}
	if gotPath != "POST /update/stage" || gotAuth != "Bearer install-tok" || gotOrigin != "" {
		t.Errorf("upstream saw %q auth=%q origin=%q", gotPath, gotAuth, gotOrigin)
	}

	// Update Service down: a 502 naming it, not a hang or a 500.
	up.Close()
	resp, err = http.Get(srv.URL + "/update/status") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusBadGateway {
		t.Errorf("update service down = %d, want 502", resp.StatusCode)
	}
}

func TestUpdateProxyUnconfigured(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	srv := httptest.NewServer(api.New(testOptions(t, data, nil)))
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL + "/update/status") //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Errorf("no update service = %d, want 503", resp.StatusCode)
	}
}
