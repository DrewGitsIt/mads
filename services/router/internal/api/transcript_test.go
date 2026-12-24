package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/childsock"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/credstore"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

// newTestServerWithFake wires a Router over a *held* fake.Fake instance,
// rather than a fresh one from testProviders, so a test can drive a real
// conversation through it and then assert the Router reads that same
// history back via GET /sessions/{id}/transcript.
func newTestServerWithFake(t *testing.T, fp *fake.Fake) (*httptest.Server, string) {
	t.Helper()
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	reg := provider.NewRegistry()
	if err := reg.Register(fp); err != nil {
		t.Fatal(err)
	}
	opts := testOptions(t, data, sup)
	opts.Providers = reg
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	return srv, base
}

// driveConversation starts a fake session, sends "echo hi", and drains
// events until the turn ends, so both the user and agent messages land in
// fp's history (fake.go's Send records the user message synchronously but
// the agent reply only at turn end).
func driveConversation(t *testing.T, fp *fake.Fake) string {
	t.Helper()
	ctx := context.Background()
	sess, err := fp.Start(ctx, provider.StartOptions{Mode: provider.ModeACP})
	if err != nil {
		t.Fatal(err)
	}
	if err := sess.Send(ctx, "echo hi"); err != nil {
		t.Fatal(err)
	}
	for ev := range sess.Events() {
		if ev.Kind == provider.EventTurnEnd {
			break
		}
	}
	return sess.Ref()
}

// createSessionDirect writes sess straight to the Data Service (bypassing
// POST /sessions, which would try to spawn a real child through the
// supervisor — this endpoint doesn't need one) and returns the assigned ID.
func createSessionDirect(t *testing.T, base string, sess contracts.Session) string {
	t.Helper()
	data := dataclient.New(base, "router")
	if err := data.CreateSession(context.Background(), &sess); err != nil {
		t.Fatal(err)
	}
	return sess.ID
}

func TestSessionTranscriptActiveWithMessages(t *testing.T) {
	fp := fake.New()
	srv, base := newTestServerWithFake(t, fp)
	ref := driveConversation(t, fp)
	id := createSessionDirect(t, base, contracts.Session{
		Name: "active-with-messages", Provider: "fake", ProviderRef: ref, Activity: contracts.SessionActive,
	})

	resp, err := http.Get(srv.URL + "/sessions/" + id + "/transcript")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	msgs := decodeJSON[[]contracts.TranscriptMessage](t, resp)
	if len(msgs) != 2 {
		t.Fatalf("len(msgs) = %d, want 2: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[0].Text != "echo hi" {
		t.Errorf("msgs[0] = %+v, want {role: user, text: echo hi}", msgs[0])
	}
	if msgs[1].Role != "agent" || msgs[1].Text != "you said hi" {
		t.Errorf("msgs[1] = %+v, want {role: agent, text: you said hi}", msgs[1])
	}
}

func TestSessionTranscriptInactive(t *testing.T) {
	fp := fake.New()
	srv, base := newTestServerWithFake(t, fp)
	ref := driveConversation(t, fp)
	id := createSessionDirect(t, base, contracts.Session{
		Name: "inactive-with-messages", Provider: "fake", ProviderRef: ref, Activity: contracts.SessionInactive,
	})

	resp, err := http.Get(srv.URL + "/sessions/" + id + "/transcript")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	msgs := decodeJSON[[]contracts.TranscriptMessage](t, resp)
	if len(msgs) != 2 {
		t.Fatalf("len(msgs) = %d, want 2 (Activity must not be consulted): %+v", len(msgs), msgs)
	}
}

func TestSessionTranscriptNoConversation(t *testing.T) {
	srv := newTestServer(t)
	resp := postJSON(t, srv.URL+"/sessions", map[string]string{"name": "no-conversation", "provider": "fake"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d, want 201", resp.StatusCode)
	}
	created := decodeJSON[struct {
		Session contracts.Session `json:"session"`
	}](t, resp)

	tresp, err := http.Get(srv.URL + "/sessions/" + created.Session.ID + "/transcript")
	if err != nil {
		t.Fatal(err)
	}
	if tresp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", tresp.StatusCode)
	}
	defer func() { _ = tresp.Body.Close() }()
	body, err := io.ReadAll(tresp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "[]\n" {
		t.Errorf("body = %q, want literal empty array, not null", body)
	}
	var msgs []contracts.TranscriptMessage
	if err := json.Unmarshal(body, &msgs); err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 0 {
		t.Fatalf("len(msgs) = %d, want 0", len(msgs))
	}
}

// newTestServerWithRealSession wires a Router whose session argv spawns the
// real Session Service binary (not testchild), so a test can exercise the
// Router->child transcript proxy end to end against a genuine child process.
func newTestServerWithRealSession(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{sessionBin, "-data-url", base}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	srv := httptest.NewServer(api.New(testOptions(t, data, sup)))
	t.Cleanup(srv.Close)
	return srv, base
}

// TestProxiedRoutesTakeTheAppsBrowserRequests: routes the Router passes
// through to a session child (proxyTo) must not carry the browser's Origin
// on — the child's localguard allows no browser origin, so it refused the
// app's own messages (a page's same-origin POST always sends Origin).
func TestProxiedRoutesTakeTheAppsBrowserRequests(t *testing.T) {
	srv, _ := newTestServerWithRealSession(t)

	resp := postJSON(t, srv.URL+"/sessions", map[string]string{"name": "browser-proxy", "provider": "fake"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d, want 201", resp.StatusCode)
	}
	id := decodeJSON[struct {
		Session contracts.Session `json:"session"`
	}](t, resp).Session.ID

	browser := func(method, path, body string) int {
		req, err := http.NewRequest(method, srv.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		// What the UI dev server's page sends (testOptions allows its origin).
		req.Header.Set("Origin", "http://localhost:5173")
		req.Header.Set("Sec-Fetch-Site", "same-site")
		req.Header.Set("Sec-Fetch-Mode", "cors")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		return res.StatusCode
	}
	if code := browser(http.MethodPost, "/sessions/"+id+"/messages", `{"text":"hi"}`); code != http.StatusAccepted {
		t.Fatalf("send from a browser page = %d, want 202", code)
	}
	if code := browser(http.MethodGet, "/sessions/"+id+"/transcript", ""); code != http.StatusOK {
		t.Fatalf("transcript from a browser page = %d, want 200", code)
	}
}

// TestSessionTranscriptProxiesLiveChild is the topology test for the
// Router->child transcript proxy: it spawns a real Session Service child
// (provider=fake), sends a message through the Router, and confirms the
// reply becomes visible through GET /sessions/{id}/transcript — the process
// boundary this whole fix is about (see transcript.go's handleSessionTranscript).
func TestSessionTranscriptProxiesLiveChild(t *testing.T) {
	srv, _ := newTestServerWithRealSession(t)

	resp := postJSON(t, srv.URL+"/sessions", map[string]string{"name": "live-proxy", "provider": "fake"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("create status = %d, want 201", resp.StatusCode)
	}
	created := decodeJSON[struct {
		Session contracts.Session `json:"session"`
	}](t, resp)

	mresp := postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/messages", map[string]string{"text": "echo hi"})
	if mresp.StatusCode != http.StatusAccepted {
		t.Fatalf("send message status = %d, want 202", mresp.StatusCode)
	}

	var msgs []contracts.TranscriptMessage
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tresp, err := http.Get(srv.URL + "/sessions/" + created.Session.ID + "/transcript")
		if err != nil {
			t.Fatal(err)
		}
		msgs = decodeJSON[[]contracts.TranscriptMessage](t, tresp)
		if len(msgs) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(msgs) != 2 {
		t.Fatalf("len(msgs) = %d, want 2: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[0].Text != "echo hi" {
		t.Errorf("msgs[0] = %+v, want {role: user, text: echo hi}", msgs[0])
	}
	if msgs[1].Role != "agent" || msgs[1].Text != "you said hi" {
		t.Errorf("msgs[1] = %+v, want {role: agent, text: you said hi}", msgs[1])
	}

	if tresp := postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/terminate", nil); tresp.StatusCode != http.StatusNoContent {
		t.Fatalf("terminate status = %d, want 204", tresp.StatusCode)
	}
}

// TestMessagesWakesChildlessSession is the topology test for wake-on-send:
// a session with no tracked child (createSessionDirect bypasses Router's
// spawn-on-create) gets a message via POST /messages, which must wake it
// (spawn a real child) and then deliver, all within one request.
func TestMessagesWakesChildlessSession(t *testing.T) {
	srv, base := newTestServerWithRealSession(t)
	id := createSessionDirect(t, base, contracts.Session{Name: "wake-me", Provider: "fake"})

	mresp := postJSON(t, srv.URL+"/sessions/"+id+"/messages", map[string]string{"text": "echo hi"})
	if mresp.StatusCode != http.StatusAccepted {
		t.Fatalf("send message status = %d, want 202", mresp.StatusCode)
	}

	var msgs []contracts.TranscriptMessage
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		tresp, err := http.Get(srv.URL + "/sessions/" + id + "/transcript")
		if err != nil {
			t.Fatal(err)
		}
		msgs = decodeJSON[[]contracts.TranscriptMessage](t, tresp)
		if len(msgs) >= 2 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if len(msgs) != 2 {
		t.Fatalf("len(msgs) = %d, want 2: %+v", len(msgs), msgs)
	}
	if msgs[0].Role != "user" || msgs[0].Text != "echo hi" {
		t.Errorf("msgs[0] = %+v, want {role: user, text: echo hi}", msgs[0])
	}
	if msgs[1].Role != "agent" || msgs[1].Text != "you said hi" {
		t.Errorf("msgs[1] = %+v, want {role: agent, text: you said hi}", msgs[1])
	}
}

func TestMessagesWakeUnknownProviderReturnsStructuredError(t *testing.T) {
	srv, base := newTestServerWithRealSession(t)
	id := createSessionDirect(t, base, contracts.Session{Name: "wake-bad-provider", Provider: "nonexistent"})

	resp := postJSON(t, srv.URL+"/sessions/"+id+"/messages", map[string]string{"text": "hi"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", resp.StatusCode)
	}
	body := decodeJSON[map[string]any](t, resp)
	if body["code"] != "provider_missing" {
		t.Fatalf("code = %v, want provider_missing: %+v", body["code"], body)
	}
}

// newTestServerWithBrokenSessionSpawn wires a Supervisor whose session argv
// points at a nonexistent binary, so SpawnSession always fails — used to
// exercise wakeSession's spawn-failure path.
func newTestServerWithBrokenSessionSpawn(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{filepath.Join(t.TempDir(), "no-such-binary")}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	srv := httptest.NewServer(api.New(testOptions(t, data, sup)))
	t.Cleanup(srv.Close)
	return srv, base
}

func TestMessagesWakeSpawnFailureReturnsStructuredError(t *testing.T) {
	srv, base := newTestServerWithBrokenSessionSpawn(t)
	id := createSessionDirect(t, base, contracts.Session{Name: "wake-spawn-fail", Provider: "fake"})

	resp := postJSON(t, srv.URL+"/sessions/"+id+"/messages", map[string]string{"text": "hi"})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	body := decodeJSON[map[string]any](t, resp)
	if body["code"] != "spawn_failed" {
		t.Fatalf("code = %v, want spawn_failed: %+v", body["code"], body)
	}
}

// newTestServerWithLockedKeyring wires a Supervisor holding one stored
// credential behind an OS keyring that never answers — a locked keyring
// whose unlock prompt waits on a screen nobody is at — with callers waiting
// at most 200ms. The device is called "pop-os".
func newTestServerWithLockedKeyring(t *testing.T) (*httptest.Server, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "credentials.json")
	seed, err := credstore.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := seed.Set("GITHUB_WRITE_KEY", "secret"); err != nil {
		t.Fatal(err)
	}
	never := make(chan struct{})
	restore := credstore.SetKeyringForTesting(
		func(service, user string) (string, error) { <-never; return "", errors.New("never answered") },
		func(service, user, password string) error { <-never; return errors.New("never answered") },
		200*time.Millisecond,
	)
	t.Cleanup(func() { close(never); restore() })
	creds, err := credstore.Open(path) // opened after the swap: uses the locked keyring
	if err != nil {
		t.Fatal(err)
	}

	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	sup.SetCreds(creds)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	opts := testOptions(t, data, sup)
	opts.DeviceName = "pop-os"
	srv := httptest.NewServer(api.New(opts))
	t.Cleanup(srv.Close)
	return srv, base
}

// A send to a sleeping session on a device whose keyring is locked fails
// quickly, says so, names the device, and doesn't hold the session's wake
// lock: the next send fails just as quickly rather than queueing behind it.
func TestMessagesWakeLockedKeyringFailsFastWithReason(t *testing.T) {
	srv, base := newTestServerWithLockedKeyring(t)
	id := createSessionDirect(t, base, contracts.Session{Name: "wake-locked-keyring", Provider: "fake"})

	for i := range 2 {
		start := time.Now()
		resp := postJSON(t, srv.URL+"/sessions/"+id+"/messages", map[string]string{"text": "hi"})
		if took := time.Since(start); took > 3*time.Second {
			t.Fatalf("send %d took %s on a locked keyring, want about 200ms", i+1, took)
		}
		if resp.StatusCode != http.StatusServiceUnavailable {
			t.Fatalf("send %d: status = %d, want 503", i+1, resp.StatusCode)
		}
		body := decodeJSON[map[string]any](t, resp)
		if body["code"] != "keyring_locked" || body["retryable"] != true {
			t.Fatalf("send %d: body = %+v, want code keyring_locked, retryable", i+1, body)
		}
		if msg, _ := body["error"].(string); !strings.Contains(msg, "pop-os's keyring is locked") || !strings.Contains(msg, "Unlock it on pop-os") {
			t.Errorf("send %d: error = %q, want it to name pop-os and say to unlock it there", i+1, msg)
		}
	}

	// Resume answers the same way, not a bare 502.
	resp := postJSON(t, srv.URL+"/sessions/"+id+"/resume", map[string]string{})
	if resp.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("resume: status = %d, want 503", resp.StatusCode)
	}
	if body := decodeJSON[map[string]any](t, resp); body["code"] != "keyring_locked" {
		t.Errorf("resume: body = %+v, want code keyring_locked", body)
	}
}

// TestMessagesWakeSignInRequired: a child that exits
// childsock.ExitSignInRequired (its harness refused the signed-out login at
// Start) fails the waking send as sign_in_required, not spawn_failed.
func TestMessagesWakeSignInRequired(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	argv := []string{"/bin/sh", "-c", "exit " + strconv.Itoa(childsock.ExitSignInRequired)}
	sup := supervisor.New(data, argv, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	srv := httptest.NewServer(api.New(testOptions(t, data, sup)))
	t.Cleanup(srv.Close)
	id := createSessionDirect(t, base, contracts.Session{Name: "wake-signed-out", Provider: "fake"})

	resp := postJSON(t, srv.URL+"/sessions/"+id+"/messages", map[string]string{"text": "hi"})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	body := decodeJSON[map[string]any](t, resp)
	if body["code"] != "sign_in_required" || body["retryable"] != true {
		t.Fatalf("body = %+v, want code sign_in_required, retryable", body)
	}
}

// TestCreateSessionSignInRequiredKeepsSession: a create whose first start
// the harness refuses signed out keeps the session, asleep, as another
// provider's would start signed out — its opening send then wakes it and
// fails for auth (docs/AUTH-SIGNIN-DESIGN.md "Refused at start").
func TestCreateSessionSignInRequiredKeepsSession(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	argv := []string{"/bin/sh", "-c", "exit " + strconv.Itoa(childsock.ExitSignInRequired)}
	sup := supervisor.New(data, argv, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	srv := httptest.NewServer(api.New(testOptions(t, data, sup)))
	t.Cleanup(srv.Close)

	before := countSessions(t, srv.URL)
	resp := postJSON(t, srv.URL+"/sessions", map[string]any{"name": "signed-out", "provider": "fake"})
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}
	created := decodeJSON[struct {
		Session contracts.Session `json:"session"`
		Addr    string            `json:"addr"`
	}](t, resp)
	if created.Session.ID == "" || created.Addr != "" {
		t.Fatalf("created = %+v, want a session and no addr", created)
	}
	if created.Session.Activity != contracts.SessionInactive {
		t.Errorf("response activity = %q, want inactive", created.Session.Activity)
	}
	if after := countSessions(t, srv.URL); after != before+1 {
		t.Fatalf("session count %d, want %d: the record must be kept", after, before+1)
	}
	stored, err := data.Session(context.Background(), created.Session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.Activity != contracts.SessionInactive {
		t.Errorf("stored activity = %q, want inactive", stored.Activity)
	}

	// The opening send takes the wake path and fails for auth there.
	resp = postJSON(t, srv.URL+"/sessions/"+created.Session.ID+"/messages", map[string]string{"text": "hi"})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("send status = %d, want 502", resp.StatusCode)
	}
	if body := decodeJSON[map[string]any](t, resp); body["code"] != "sign_in_required" {
		t.Fatalf("send body = %+v, want code sign_in_required", body)
	}
}

// TestRetroFollowUpSessionSignInRequiredKeepsSession: a retro follow-up
// session whose first start is refused for sign-in is kept asleep, as a
// plain create is, with its tasks linked.
func TestRetroFollowUpSessionSignInRequiredKeepsSession(t *testing.T) {
	base := datatest.Start(t)
	data := dataclient.New(base, "router")
	argv := []string{"/bin/sh", "-c", "exit " + strconv.Itoa(childsock.ExitSignInRequired)}
	sup := supervisor.New(data, argv, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	srv := httptest.NewServer(api.New(testOptions(t, data, sup)))
	t.Cleanup(srv.Close)
	setDefaultProvider(t, srv.URL, "fake")

	retro := contracts.Retro{ID: "rto_signedout", DPAs: []contracts.DPA{{
		ID: "dpa_1", Problem: "p", Evidence: "e", RootCause: "r",
		RemediationLayer: contracts.RemediationToolConfig, SuggestedAction: "a", Status: contracts.DPAAccepted,
	}}}
	if err := data.CreateRetro(context.Background(), &retro); err != nil {
		t.Fatal(err)
	}
	before := countSessions(t, srv.URL)
	resp := postJSON(t, srv.URL+"/retros/"+retro.ID+"/follow-up-session", nil)
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("status = %d, want 201", resp.StatusCode)
	}
	created := decodeJSON[struct {
		Session contracts.Session `json:"session"`
		Addr    string            `json:"addr"`
		Tasks   []contracts.Task  `json:"tasks"`
	}](t, resp)
	if created.Session.ID == "" || created.Addr != "" {
		t.Fatalf("created = %+v, want a session and no addr", created)
	}
	if created.Session.Activity != contracts.SessionInactive {
		t.Errorf("activity = %q, want inactive", created.Session.Activity)
	}
	if len(created.Tasks) != 1 || created.Tasks[0].SessionID != created.Session.ID {
		t.Errorf("tasks = %+v, want one linked to the kept session", created.Tasks)
	}
	if after := countSessions(t, srv.URL); after != before+1 {
		t.Fatalf("session count %d, want %d: the record must be kept", after, before+1)
	}
}

// TestCreateSessionSpawnFailureRollsBack: any other failed first start
// still rolls the create back.
func TestCreateSessionSpawnFailureRollsBack(t *testing.T) {
	srv, _ := newTestServerWithBrokenSessionSpawn(t)
	before := countSessions(t, srv.URL)
	resp := postJSON(t, srv.URL+"/sessions", map[string]any{"name": "doomed", "provider": "fake"})
	if resp.StatusCode != http.StatusBadGateway {
		t.Fatalf("status = %d, want 502", resp.StatusCode)
	}
	if after := countSessions(t, srv.URL); after != before {
		t.Errorf("session count %d, want %d: a failed spawn must roll back", after, before)
	}
}

func TestSessionTranscriptUnknownID(t *testing.T) {
	srv := newTestServer(t)
	resp, err := http.Get(srv.URL + "/sessions/nonexistent/transcript")
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d, want 404", resp.StatusCode)
	}
	body := decodeJSON[map[string]string](t, resp)
	if body["error"] == "" {
		t.Errorf("expected non-empty error field, got %+v", body)
	}
}
