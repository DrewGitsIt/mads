package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/hostupdate"
)

// stubUpdateService answers the few Update Service routes a remote request
// uses: a check that offers v1.1.0 (or says dev build), a stage that is
// done at once, and an apply it records. The real one is exercised through
// the mesh gate in internal/mesh's remote update test.
type stubUpdateService struct {
	mu      sync.Mutex
	dev     bool
	bare    bool // no `mads up`
	applied []map[string]any
}

func (s *stubUpdateService) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	check := map[string]any{"latest_version": "v1.1.0", "update_available": !s.dev, "dev_build": s.dev, "checked_at": time.Now()}
	switch r.Method + " " + r.URL.Path {
	case "GET /update/status":
		_ = json.NewEncoder(w).Encode(map[string]any{"check": check, "stage": map[string]any{"phase": "staged", "version": "v1.1.0"}, "supervisor": map[string]any{"present": !s.bare}})
	case "POST /update/check":
		_ = json.NewEncoder(w).Encode(check)
	case "POST /update/stage":
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("{}"))
	case "POST /update/apply":
		var b map[string]any
		_ = json.NewDecoder(r.Body).Decode(&b)
		s.applied = append(s.applied, b)
		_, _ = w.Write([]byte("{}"))
	default:
		http.NotFound(w, r)
	}
}

type remoteUpdateEnv struct {
	url  string
	base string // Data Service
	stub *stubUpdateService
	runs *hostupdate.Runner
}

func newRemoteUpdateEnv(t *testing.T) *remoteUpdateEnv {
	t.Helper()
	e := &remoteUpdateEnv{stub: &stubUpdateService{}, base: datatest.Start(t)}
	up := httptest.NewServer(e.stub)
	t.Cleanup(up.Close)
	data := dataclient.New(e.base, "router")
	e.runs = api.NewRemoteUpdates(data, up.URL, nil)
	t.Cleanup(func() { e.runs.Close(context.Background()) })
	opts := api.Options{Data: data, UpdateURL: up.URL, RemoteUpdates: e.runs}
	inner := api.New(opts)
	// What the Router's mesh layer does for a relayed request.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if node, ok := r.Header[contracts.MeshRelayHeader]; ok {
			ctx := dataclient.WithMeshRelay(r.Context(), node[0])
			ctx = dataclient.WithMeshActor(ctx, r.Header.Get("X-Mads-Actor"))
			if fp := r.Header.Get(contracts.MeshDeviceHeader); fp != "" {
				ctx = dataclient.WithMeshDevice(ctx, fp)
			}
			r = r.WithContext(ctx)
		}
		inner.ServeHTTP(w, r)
	}))
	t.Cleanup(srv.Close)
	e.url = srv.URL
	return e
}

// call makes a request as device d holding level (a relayed one), or as this
// device's user when d is local.
func (e *remoteUpdateEnv) call(t *testing.T, d device, level contracts.GrantLevel, method, path string, body any) (int, map[string]any) {
	t.Helper()
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req, _ := http.NewRequest(method, e.url+path, rd)
	req.Header.Set("Content-Type", "application/json")
	if d.fp != "" || d.name != "" {
		req.Header.Set(contracts.MeshRelayHeader, d.name)
		req.Header.Set("X-Mads-Actor", "device:"+d.name+"/"+d.fp)
		req.Header.Set(contracts.MeshLevelHeader, string(level))
		if d.fp != "" {
			req.Header.Set(contracts.MeshDeviceHeader, d.fp)
		}
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestRemoteUpdateNeedsAdminAndADevice(t *testing.T) {
	e := newRemoteUpdateEnv(t)
	for _, lvl := range []contracts.GrantLevel{contracts.GrantNone, contracts.GrantView, contracts.GrantChat, contracts.GrantControl, ""} {
		code, v := e.call(t, thinkpad, lvl, "POST", "/update/remote", map[string]string{"version": "v1.1.0"})
		if code != http.StatusForbidden || v["code"] != "not_admin" {
			t.Errorf("start at %q = %d %v, want 403 not_admin", lvl, code, v)
		}
	}
	// A relayed request that names no device is no one's.
	if code, v := e.call(t, device{name: "ghost"}, contracts.GrantAdmin, "POST", "/update/remote", map[string]string{"version": "v1.1.0"}); code != http.StatusForbidden || v["code"] != "no_device" {
		t.Errorf("start without a device = %d %v", code, v)
	}
	e.stub.mu.Lock()
	n := len(e.stub.applied)
	e.stub.mu.Unlock()
	if n != 0 {
		t.Fatalf("a refused request reached the Update Service")
	}
}

func TestRemoteUpdateRoutes(t *testing.T) {
	e := newRemoteUpdateEnv(t)
	code, v := e.call(t, thinkpad, contracts.GrantAdmin, "POST", "/update/remote", map[string]string{"version": "v1.1.0"})
	if code != http.StatusCreated || v["target"] != "v1.1.0" || len(v["id"].(string)) != 32 {
		t.Fatalf("start = %d %v", code, v)
	}
	id := v["id"].(string)
	path := "/update/remote/" + id

	// Read to the end, as its starter.
	deadline := time.Now().Add(10 * time.Second)
	for v["state"] != "switch_requested" {
		if time.Now().After(deadline) {
			t.Fatalf("stuck at %v", v)
		}
		code, v = e.call(t, thinkpad, contracts.GrantAdmin, "GET", path+"?after="+jsonNum(v["version"]), nil)
		if code != 200 {
			t.Fatalf("poll = %d %v", code, v)
		}
	}
	e.stub.mu.Lock()
	applied := append([]map[string]any(nil), e.stub.applied...)
	e.stub.mu.Unlock()
	if len(applied) != 1 || applied[0]["mode"] != "when_idle" || applied[0]["by"].(map[string]any)["device"] != "FP-THINKPAD" {
		t.Fatalf("apply = %v", applied)
	}

	// Anyone else (another admin device, this device's own user): 404.
	for _, d := range []device{phone, local} {
		for _, m := range []string{"GET", "DELETE"} {
			if code, _ := e.call(t, d, contracts.GrantAdmin, m, path, nil); code != http.StatusNotFound {
				t.Errorf("%s by %q = %d, want 404", m, d.name, code)
			}
		}
	}
	// Below admin, the starter can't read it either (a lowered grant).
	if code, _ := e.call(t, thinkpad, contracts.GrantControl, "GET", path, nil); code != http.StatusForbidden {
		t.Errorf("read after being lowered to control = %d, want 403", code)
	}
	if code, _ := e.call(t, thinkpad, contracts.GrantAdmin, "DELETE", path, nil); code != http.StatusNoContent {
		t.Errorf("starter's cancel = %d, want 204 (a no-op after the request)", code)
	}
	if code, _ := e.call(t, thinkpad, contracts.GrantAdmin, "GET", path+"?after=x", nil); code != http.StatusBadRequest {
		t.Errorf("bad after = %d, want 400", code)
	}
}

func TestRemoteUpdateConflicts(t *testing.T) {
	e := newRemoteUpdateEnv(t)
	code, v := e.call(t, thinkpad, contracts.GrantAdmin, "POST", "/update/remote", map[string]string{"version": "v9.9.9"})
	if code != http.StatusConflict || v["code"] != "not_offered" || !strings.Contains(v["error"].(string), "v1.1.0") {
		t.Errorf("a version the host doesn't offer = %d %v", code, v)
	}
	e.stub.mu.Lock()
	e.stub.dev = true
	e.stub.mu.Unlock()
	code, v = e.call(t, thinkpad, contracts.GrantAdmin, "POST", "/update/remote", map[string]string{"version": "v1.1.0"})
	if code != http.StatusConflict || v["code"] != "dev_build" {
		t.Errorf("a dev host = %d %v", code, v)
	}
	e.stub.mu.Lock()
	e.stub.dev, e.stub.bare = false, true
	e.stub.mu.Unlock()
	code, v = e.call(t, thinkpad, contracts.GrantAdmin, "POST", "/update/remote", map[string]string{"version": "v1.1.0"})
	if code != http.StatusConflict || v["code"] != "not_supervised" {
		t.Errorf("a host mads up didn't start = %d %v", code, v)
	}
}

// The unconfigured Router (no Update Service) answers 503, not a panic.
func TestRemoteUpdateUnavailableWithoutAnUpdateService(t *testing.T) {
	data := dataclient.New(datatest.Start(t), "router")
	srv := httptest.NewServer(api.New(api.Options{Data: data}))
	t.Cleanup(srv.Close)
	resp, err := http.Post(srv.URL+"/update/remote", "application/json", strings.NewReader(`{"version":"v1.1.0"}`)) //nolint:noctx // local httptest server
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", resp.StatusCode)
	}
}

// update.* events are visible to anyone who can view this host, but who asked
// is the device registry's: only an admin device reads it.
func TestUpdateEventsHideWhoAskedBelowAdmin(t *testing.T) {
	e := newRemoteUpdateEnv(t)
	data := dataclient.New(e.base, "update")
	payload, _ := json.Marshal(contracts.UpdateStagedPayload{Version: "v1.1.0", By: &contracts.UpdateBy{Device: "FP-MAC", Name: "mac"}})
	if err := data.Append(context.Background(), &contracts.Envelope{Type: contracts.UpdateStaged, Payload: payload}); err != nil {
		t.Fatal(err)
	}
	read := func(d device, lvl contracts.GrantLevel) string {
		req, _ := http.NewRequest("GET", e.url+"/events?types=update.*", nil)
		req.Header.Set(contracts.MeshRelayHeader, d.name)
		req.Header.Set(contracts.MeshLevelHeader, string(lvl))
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		var buf bytes.Buffer
		_, _ = buf.ReadFrom(resp.Body)
		return buf.String()
	}
	for _, lvl := range []contracts.GrantLevel{contracts.GrantView, contracts.GrantControl} {
		body := read(phone, lvl)
		if !strings.Contains(body, "update.staged") || !strings.Contains(body, "v1.1.0") {
			t.Fatalf("a %s device doesn't see the milestone: %s", lvl, body)
		}
		if strings.Contains(body, "FP-MAC") || strings.Contains(body, `"by"`) || strings.Contains(body, "mac") {
			t.Errorf("a %s device learns who asked: %s", lvl, body)
		}
	}
	if body := read(thinkpad, contracts.GrantAdmin); !strings.Contains(body, "FP-MAC") {
		t.Errorf("an admin device doesn't see who asked: %s", body)
	}
}
