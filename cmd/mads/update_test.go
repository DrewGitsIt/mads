package main

import (
	"bytes"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

// stubRouter answers /update/* with canned JSON and records each request.
type stubRouter struct {
	*httptest.Server
	mu     sync.Mutex
	calls  []string
	bodies []string
}

func newStubRouter(t *testing.T, reply map[string]string) *stubRouter {
	t.Helper()
	s := &stubRouter{}
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.calls = append(s.calls, r.Method+" "+r.URL.Path)
		s.bodies = append(s.bodies, string(b))
		s.mu.Unlock()
		body, ok := reply[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		if strings.HasPrefix(body, "!") { // "!409 message": a refusal
			w.WriteHeader(409)
			_, _ = w.Write([]byte(body[5:]))
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(s.Close)
	return s
}

func runUpdate(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	err := cmdUpdate(args, &out)
	return out.String(), err
}

func TestUpdateCheckPrintsResult(t *testing.T) {
	r := newStubRouter(t, map[string]string{"POST /update/check": `{"current_version":"v1.0.0","latest_version":"v2.0.0","update_available":true,"notes":"release notes here","app_update_available":true,"app_release_url":"https://example.test/r"}`})
	out, err := runUpdate(t, "check", "-router", r.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"current version: v1.0.0", "update available: v2.0.0", "release notes here", "mads update stage", "new mads app is available: https://example.test/r"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestUpdateCheckDetailIsNotAFailure(t *testing.T) {
	r := newStubRouter(t, map[string]string{"POST /update/check": `{"current_version":"dev","update_available":false,"detail":"This is a dev build; updates are for releases."}`})
	out, err := runUpdate(t, "check", "-router", r.URL)
	if err != nil || !strings.Contains(out, "dev build") {
		t.Fatalf("out %q, err %v", out, err)
	}
}

func TestUpdateTransportErrorFails(t *testing.T) {
	for _, sub := range []string{"check", "stage", "apply", "cancel", "status"} {
		if _, err := runUpdate(t, sub, "-router", "http://127.0.0.1:1"); err == nil {
			t.Errorf("%s: expected an error when the router is unreachable", sub)
		}
	}
}

func TestUpdateStageFollowsDownload(t *testing.T) {
	r := newStubRouter(t, map[string]string{
		"POST /update/stage": `{"stage":{"phase":"downloading","version":"v2.0.0","done":10,"total":100}}`,
		"GET /update/status": `{"stage":{"phase":"staged","version":"v2.0.0"}}`,
	})
	out, err := runUpdate(t, "stage", "-router", r.URL)
	if err != nil || !strings.Contains(out, "staged v2.0.0") || !strings.Contains(out, "downloading v2.0.0: 10%") {
		t.Fatalf("out %q, err %v", out, err)
	}
}

func TestUpdateStageFailureAndRefusal(t *testing.T) {
	r := newStubRouter(t, map[string]string{"POST /update/stage": `{"stage":{"phase":"failed","detail":"sha256 mismatch"}}`})
	if _, err := runUpdate(t, "stage", "-router", r.URL); err == nil || !strings.Contains(err.Error(), "sha256 mismatch") {
		t.Errorf("err = %v, want the failure detail", err)
	}
	r = newStubRouter(t, map[string]string{"POST /update/stage": "!409 check for updates first"})
	if _, err := runUpdate(t, "stage", "-router", r.URL); err == nil || !strings.Contains(err.Error(), "check for updates first") {
		t.Errorf("err = %v, want the Router's reason", err)
	}
}

func TestUpdateApplyModes(t *testing.T) {
	waiting := `{"supervisor":{"present":true},"pending_request":{"name":"v2.0.0","mode":"when_idle"},"busy":{"turns":2,"pipeline_tasks":1}}`
	r := newStubRouter(t, map[string]string{"POST /update/apply": waiting})
	out, err := runUpdate(t, "apply", "-router", r.URL)
	if err != nil || !strings.Contains(out, "when nothing is working") || !strings.Contains(out, "2 working") {
		t.Fatalf("out %q, err %v", out, err)
	}
	if got := r.bodies[0]; !strings.Contains(got, `"when_idle"`) {
		t.Errorf("body = %s", got)
	}

	if out, err = runUpdate(t, "apply", "--now", "-router", r.URL); err != nil || !strings.Contains(out, "switching to v2.0.0 now") {
		t.Fatalf("out %q, err %v", out, err)
	}
	if got := r.bodies[1]; !strings.Contains(got, `"now"`) {
		t.Errorf("body = %s", got)
	}

	noUp := newStubRouter(t, map[string]string{"POST /update/apply": `{"supervisor":{"present":false},"pending_request":{"name":"v2.0.0","mode":"when_idle"}}`})
	if out, err = runUpdate(t, "apply", "-router", noUp.URL); err != nil || !strings.Contains(out, "Restart mads to finish") {
		t.Fatalf("out %q, err %v", out, err)
	}
}

func TestUpdateCancelAndStatus(t *testing.T) {
	r := newStubRouter(t, map[string]string{
		"DELETE /update/apply": `{}`,
		"GET /update/status": `{"current_version":"v1.0.0","manifest_url":"https://example.test/m.json","check":{"update_available":true,"latest_version":"v2.0.0"},
"stage":{"phase":"staged","version":"v2.0.0"},"supervisor":{"present":true,"version":"v1.0.0","switch":{"phase":"rolled_back","to":"v2.0.0","detail":"health failed"}},
"pending_request":{"name":"v2.0.0","mode":"now"},"busy":{"turns":1,"pipeline_tasks":0}}`,
	})
	if out, err := runUpdate(t, "cancel", "-router", r.URL); err != nil || !strings.Contains(out, "no switch pending") {
		t.Fatalf("cancel: %q, %v", out, err)
	}
	out, err := runUpdate(t, "status", "-router", r.URL)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"v2.0.0 is available", "download: staged v2.0.0", "mads up: running v1.0.0", "pending: switch to v2.0.0 (now)", "switch: rolled_back to v2.0.0: health failed", "1 working"} {
		if !strings.Contains(out, want) {
			t.Errorf("status lacks %q:\n%s", want, out)
		}
	}
}

func TestUpdateUnknownSubcommand(t *testing.T) {
	if _, err := runUpdate(t, "explode"); err == nil {
		t.Fatal("expected an error")
	}
	if _, err := runUpdate(t); err == nil {
		t.Fatal("expected an error with no subcommand")
	}
}
