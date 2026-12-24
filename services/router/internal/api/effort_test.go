package api_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/drewkidwell/mads/pkg/childsock"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
)

// createdSession is POST /sessions' answer, as these tests read it.
type createdSession struct {
	Session contracts.Session `json:"session"`
	Addr    string            `json:"addr"`
}

func createFakeSession(t *testing.T, url string, body map[string]string) createdSession {
	t.Helper()
	resp := postJSON(t, url+"/sessions", body)
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated {
		t.Fatalf("create session status = %d", resp.StatusCode)
	}
	return decodeJSON[createdSession](t, resp)
}

// childEffort reads testchild's record of the last effort it was sent.
func childEffort(t *testing.T, addr string) (effort string, set bool) {
	t.Helper()
	resp, err := childsock.Client.Get(childsock.URL(addr, "/effort"))
	if err != nil {
		t.Fatal(err)
	}
	out := decodeJSON[struct {
		Effort string `json:"effort"`
		Set    bool   `json:"set"`
	}](t, resp)
	return out.Effort, out.Set
}

func errorBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	return decodeJSON[struct {
		Error string `json:"error"`
	}](t, resp).Error
}

// TestSetSessionEffort: the level is persisted (what the next cold start
// reads) and forwarded to the running child, like a model switch.
func TestSetSessionEffort(t *testing.T) {
	srv := newTestServer(t)
	created := createFakeSession(t, srv.URL, map[string]string{"name": "effort", "provider": "fake", "model": "fake-smart"})

	resp := postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/effort", contracts.SetSessionEffortRequest{Effort: " max "})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set effort status = %d (%s), want 200", resp.StatusCode, errorBody(t, resp))
	}
	out := decodeJSON[contracts.SetSessionEffortResponse](t, resp)
	if out.Session.Effort != "max" || out.Queued {
		t.Fatalf("response effort/queued = %q/%v, want max/false", out.Session.Effort, out.Queued)
	}

	getResp, err := http.Get(srv.URL + "/sessions/" + created.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fetched := decodeJSON[contracts.Session](t, getResp); fetched.Effort != "max" {
		t.Fatalf("fetched effort = %q, want max", fetched.Effort)
	}
	if got, set := childEffort(t, created.Addr); !set || got != "max" {
		t.Fatalf("child effort = %q (set %v), want max — the change never reached the agent", got, set)
	}

	// Empty clears back to the harness default.
	resp = postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/effort", contracts.SetSessionEffortRequest{Effort: ""})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear effort status = %d, want 200", resp.StatusCode)
	}
	if out := decodeJSON[contracts.SetSessionEffortResponse](t, resp); out.Session.Effort != "" {
		t.Fatalf("cleared effort = %q, want empty", out.Session.Effort)
	}
	if got, set := childEffort(t, created.Addr); !set || got != "" {
		t.Fatalf("child effort after clear = %q (set %v), want \"\"", got, set)
	}
}

// TestSetSessionEffortRejectsUnlistedLevel: a level the session's model
// doesn't list is refused, naming the levels it does take.
func TestSetSessionEffortRejectsUnlistedLevel(t *testing.T) {
	srv := newTestServer(t)
	// fake-fast lists low/medium/high, not max.
	created := createFakeSession(t, srv.URL, map[string]string{"name": "effort", "provider": "fake", "model": "fake-fast"})

	resp := postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/effort", contracts.SetSessionEffortRequest{Effort: "max"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unlisted level status = %d, want 400", resp.StatusCode)
	}
	if msg := errorBody(t, resp); !strings.Contains(msg, `fake-fast doesn't accept effort "max"`) || !strings.Contains(msg, "low, medium, high") {
		t.Fatalf("error = %q, want it to name the model, the level and the levels it takes", msg)
	}
	if _, set := childEffort(t, created.Addr); set {
		t.Fatal("a refused level reached the child")
	}
}

// TestSetSessionEffortUnknownModelAccepts: a model the catalog doesn't know
// is no reason to block — the harness judges the level. Also the queued and
// child-failure paths (testchild's "queued"/"not_ready" cues).
func TestSetSessionEffortUnknownModelAccepts(t *testing.T) {
	srv := newTestServer(t)
	created := createFakeSession(t, srv.URL, map[string]string{"name": "effort", "provider": "fake", "model": "not-in-catalog"})

	resp := postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/effort", contracts.SetSessionEffortRequest{Effort: "queued"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("unknown-model status = %d, want 200", resp.StatusCode)
	}
	if out := decodeJSON[contracts.SetSessionEffortResponse](t, resp); !out.Queued || out.Session.Effort != "queued" {
		t.Fatalf("queued/effort = %v/%q, want true/queued", out.Queued, out.Session.Effort)
	}

	resp = postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/effort", contracts.SetSessionEffortRequest{Effort: "not_ready"})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("child-refused status = %d, want 502", resp.StatusCode)
	}
	if msg := errorBody(t, resp); !strings.Contains(msg, "saved, but applying it to the running agent failed") {
		t.Fatalf("error = %q, want the saved-but-not-applied message", msg)
	}
}

// noEffortFake is the fake with BehaviorEffort unsupported, under its own
// name.
type noEffortFake struct{ *fake.Fake }

func (noEffortFake) Name() string { return "noeffort" }

func (f noEffortFake) Matrix() provider.Matrix {
	m := f.Fake.Matrix()
	m[provider.BehaviorEffort] = provider.Unsupported
	return m
}

// TestSetSessionEffortUnsupportedProvider: a harness without an effort
// setting refuses a level outright (never emulated), but a clear is still
// accepted so a stale level can be dropped.
func TestSetSessionEffortUnsupportedProvider(t *testing.T) {
	srv := newTestServerWithProvider(t, noEffortFake{fake.New()})
	created := createFakeSession(t, srv.URL, map[string]string{"name": "effort", "provider": "noeffort"})

	resp := postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/effort", contracts.SetSessionEffortRequest{Effort: "high"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unsupported provider status = %d, want 400", resp.StatusCode)
	}
	if msg := errorBody(t, resp); !strings.Contains(msg, "noeffort doesn't support effort levels") {
		t.Fatalf("error = %q", msg)
	}
	resp = postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/effort", contracts.SetSessionEffortRequest{Effort: ""})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("clear on unsupported provider status = %d, want 200", resp.StatusCode)
	}
}

// TestSetSessionModelClearsUnacceptedEffort: switching to a model that
// doesn't list the session's level clears it on the record, names it in
// EffortCleared, and sends the clear to the child with the model (one
// cycle). A level the new model does take is kept and not resent.
func TestSetSessionModelClearsUnacceptedEffort(t *testing.T) {
	srv := newTestServer(t)
	created := createFakeSession(t, srv.URL, map[string]string{"name": "effort", "provider": "fake", "model": "fake-smart"})
	id := created.Session.ID

	if resp := postJSON(t, srv.URL+"/sessions/"+id+"/effort", contracts.SetSessionEffortRequest{Effort: "high"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("set effort status = %d", resp.StatusCode)
	}
	// high is on fake-fast too: kept.
	resp := postJSON(t, srv.URL+"/sessions/"+id+"/model", map[string]string{"model": "fake-fast"})
	out := decodeJSON[contracts.SetSessionModelResponse](t, resp)
	if out.EffortCleared != "" || out.Session.Effort != "high" {
		t.Fatalf("kept level: cleared = %q, effort = %q; want \"\", high", out.EffortCleared, out.Session.Effort)
	}

	// max is fake-smart's only.
	postJSON(t, srv.URL+"/sessions/"+id+"/model", map[string]string{"model": "fake-smart"})
	if resp := postJSON(t, srv.URL+"/sessions/"+id+"/effort", contracts.SetSessionEffortRequest{Effort: "max"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("set max status = %d", resp.StatusCode)
	}
	resp = postJSON(t, srv.URL+"/sessions/"+id+"/model", map[string]string{"model": "fake-fast"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("set model status = %d", resp.StatusCode)
	}
	out = decodeJSON[contracts.SetSessionModelResponse](t, resp)
	if out.EffortCleared != "max" || out.Session.Effort != "" || out.Session.Model != "fake-fast" {
		t.Fatalf("cleared = %q, effort = %q, model = %q; want max, \"\", fake-fast", out.EffortCleared, out.Session.Effort, out.Session.Model)
	}
	getResp, err := http.Get(srv.URL + "/sessions/" + id)
	if err != nil {
		t.Fatal(err)
	}
	if fetched := decodeJSON[contracts.Session](t, getResp); fetched.Effort != "" {
		t.Fatalf("persisted effort = %q, want cleared", fetched.Effort)
	}
	// testchild records a POST /model's effort as the last effort sent.
	if got, set := childEffort(t, created.Addr); !set || got != "" {
		t.Fatalf("child effort = %q (set %v), want the clear carried by the model switch", got, set)
	}
}

// TestListProviderModelsCarriesEfforts: GET /providers/{name}/models passes
// each model's levels and default through to the wire.
func TestListProviderModelsCarriesEfforts(t *testing.T) {
	srv := newTestServer(t)
	resp, err := http.Get(srv.URL + "/providers/fake/models")
	if err != nil {
		t.Fatal(err)
	}
	out := decodeJSON[contracts.ModelsResponse](t, resp)
	for _, m := range out.Models {
		if m.ID != "fake-smart" {
			continue
		}
		if len(m.Efforts) != 4 || m.Efforts[3].ID != "max" || m.DefaultEffort != "medium" {
			t.Fatalf("fake-smart efforts = %+v default %q, want low..max, medium", m.Efforts, m.DefaultEffort)
		}
		return
	}
	t.Fatalf("fake-smart missing from %+v", out.Models)
}

// TestCreateSessionEffort: a listed level is trimmed and persisted on the
// record at create (the runner reads it into StartOptions.Effort on start);
// an unlisted one is refused before anything is created; an unknown model
// list accepts; a provider without effort refuses; empty is fine.
func TestCreateSessionEffort(t *testing.T) {
	srv := newTestServer(t)
	created := createFakeSession(t, srv.URL, map[string]string{"name": "e", "provider": "fake", "model": "fake-smart", "effort": " max "})
	if created.Session.Effort != "max" {
		t.Fatalf("create effort = %q, want max", created.Session.Effort)
	}
	getResp, err := http.Get(srv.URL + "/sessions/" + created.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := decodeJSON[contracts.Session](t, getResp); got.Effort != "max" {
		t.Fatalf("stored effort = %q, want max", got.Effort)
	}

	// fake-fast lists low/medium/high, not max.
	resp := postJSON(t, srv.URL+"/sessions", map[string]string{"name": "e", "provider": "fake", "model": "fake-fast", "effort": "max"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unlisted status = %d, want 400", resp.StatusCode)
	}
	if msg := errorBody(t, resp); !strings.Contains(msg, `fake-fast doesn't accept effort "max"`) || !strings.Contains(msg, "low, medium, high") {
		t.Fatalf("error = %q", msg)
	}
	// Defaults resolve first: no model means the catalog default (fake-fast).
	resp = postJSON(t, srv.URL+"/sessions", map[string]string{"name": "e", "provider": "fake", "effort": "max"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("default-model unlisted status = %d, want 400", resp.StatusCode)
	}

	if s := createFakeSession(t, srv.URL, map[string]string{"name": "e", "provider": "fake", "model": "not-in-catalog", "effort": "whatever"}); s.Session.Effort != "whatever" {
		t.Fatalf("unknown-model effort = %q, want accepted", s.Session.Effort)
	}
	if s := createFakeSession(t, srv.URL, map[string]string{"name": "e", "provider": "fake"}); s.Session.Effort != "" {
		t.Fatalf("empty effort = %q", s.Session.Effort)
	}

	nsrv := newTestServerWithProvider(t, noEffortFake{fake.New()})
	resp = postJSON(t, nsrv.URL+"/sessions", map[string]string{"name": "e", "provider": "noeffort", "effort": "high"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("unsupported provider status = %d, want 400", resp.StatusCode)
	}
	if msg := errorBody(t, resp); !strings.Contains(msg, "noeffort doesn't support effort levels") {
		t.Fatalf("error = %q", msg)
	}
}

// TestValidateSessionEffort: the dry run reports the same refusals as a
// field error named "effort".
func TestValidateSessionEffort(t *testing.T) {
	srv := newTestServer(t)
	got := validateSession(t, srv.URL, map[string]any{"name": "e", "provider": "fake", "model": "fake-fast", "effort": "max"})
	if !hasErrorContaining(got, "effort", `fake-fast doesn't accept effort "max"`) {
		t.Fatalf("errors = %+v, want an effort error", got.Errors)
	}
	for _, body := range []map[string]any{
		{"name": "e", "provider": "fake", "model": "fake-smart", "effort": "max"},
		{"name": "e", "provider": "fake", "model": "not-in-catalog", "effort": "x"},
		{"name": "e", "provider": "fake"},
	} {
		if got := validateSession(t, srv.URL, body); hasErrorContaining(got, "effort", "") {
			t.Fatalf("%v: unexpected effort error %+v", body, got.Errors)
		}
	}
	nsrv := newTestServerWithProvider(t, noEffortFake{fake.New()})
	got = validateSession(t, nsrv.URL, map[string]any{"name": "e", "provider": "noeffort", "effort": "high"})
	if !hasErrorContaining(got, "effort", "noeffort doesn't support effort levels") {
		t.Fatalf("errors = %+v", got.Errors)
	}
}
