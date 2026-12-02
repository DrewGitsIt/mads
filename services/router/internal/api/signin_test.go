package api_test

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/providers/claudecode"
	"github.com/drewkidwell/mads/providers/fake"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/data/datatest"
	"github.com/drewkidwell/mads/services/router/internal/api"
	"github.com/drewkidwell/mads/services/router/internal/supervisor"
)

const signInAccount = "claude-code:/home/me/.claude-work"

// newSignInServer is a Router whose claude-code is the stand-in sign-in CLI
// (never the real claude), behind what its mesh layer does for a relayed
// request, plus a claude-code session on signInAccount, signed out.
func newSignInServer(t *testing.T) (srvURL string, data *dataclient.Client, sessionID string) {
	t.Helper()
	base := datatest.Start(t)
	data = dataclient.New(base, "router")
	sup := supervisor.New(data, []string{testChildBin}, []string{testChildBin}, nil)
	t.Cleanup(func() { sup.Shutdown(context.Background()) })
	reg := provider.NewRegistry()
	for _, p := range []provider.Provider{fake.New(), claudecode.New(claudecode.Config{Bin: signInCLI})} {
		if err := reg.Register(p); err != nil {
			t.Fatal(err)
		}
	}
	opts := testOptions(t, data, sup)
	opts.Providers = reg
	opts.SignIns = api.NewSignIns(data, filepath.Join(t.TempDir(), "run", "signin"))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		opts.SignIns.Close(ctx)
	})
	inner := api.New(opts)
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

	ctx := context.Background()
	sess := contracts.Session{Name: "signed out", Provider: "claude-code", Activity: contracts.SessionInactive}
	if err := data.CreateSession(ctx, &sess); err != nil {
		t.Fatal(err)
	}
	if err := data.AccountAuthFailed(ctx, contracts.AccountAuthFailed{Account: signInAccount, Provider: "claude-code", SessionID: sess.ID}); err != nil {
		t.Fatal(err)
	}
	return srv.URL, data, sess.ID
}

// A device, as the Mesh Service stamps what it relays.
type device struct{ name, fp string }

var (
	local    = device{}
	thinkpad = device{"thinkpad", "FP-THINKPAD"}
	phone    = device{"phone", "FP-PHONE"}
)

func signInCall(t *testing.T, d device, method, u string, body any) (int, map[string]any) {
	t.Helper()
	var rd io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	}
	req, _ := http.NewRequest(method, u, rd)
	req.Header.Set("Content-Type", "application/json")
	if d.fp != "" || d.name != "" {
		req.Header.Set(contracts.MeshRelayHeader, d.name)
		req.Header.Set("X-Mads-Actor", "device:"+d.name+"/"+d.fp)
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

// pollUntil long-polls the sign-in until ok accepts it.
func pollUntil(t *testing.T, d device, u string, v map[string]any, ok func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	for !ok(v) {
		if time.Now().After(deadline) {
			t.Fatalf("sign-in stuck at %v", v)
		}
		code, next := signInCall(t, d, "GET", u+"?after="+jsonNum(v["version"]), nil)
		if code != 200 {
			t.Fatalf("poll = %d %v", code, next)
		}
		v = next
	}
	return v
}

func jsonNum(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func hasLoopback(v map[string]any) bool {
	ps, _ := v["prompts"].([]any)
	for _, p := range ps {
		if m := p.(map[string]any); m["loopback"] != nil {
			return true
		}
	}
	return v["state"] != "starting" && v["state"] != "waiting"
}

func loopbackOf(t *testing.T, v map[string]any) (port int, state string) {
	t.Helper()
	for _, p := range v["prompts"].([]any) {
		m := p.(map[string]any)
		if lb, ok := m["loopback"].(map[string]any); ok {
			u, _ := url.Parse(m["url"].(string))
			return int(lb["port"].(float64)), u.Query().Get("state")
		}
	}
	t.Fatalf("no loopback in %v", v)
	return 0, ""
}

// A device signs the host's login in through the routes: start, read the
// prompts, forward the browser's callback, and the login reads signed in.
// Only the starter ever sees it; the event log holds neither URLs nor state.
func TestSignInRoutes(t *testing.T) {
	srvURL, data, id := newSignInServer(t)
	base := srvURL + "/sessions/" + id + "/auth"

	got, _ := getSessionAuth(t, srvURL, id)
	if !got.SignIn || !got.SignedOut {
		t.Fatalf("auth = %+v, want signed out with a sign-in", got)
	}

	code, v := signInCall(t, thinkpad, "POST", base+"/sign-in", nil)
	if code != http.StatusCreated || v["state"] != "starting" || v["account"] != signInAccount || len(v["id"].(string)) != 32 {
		t.Fatalf("start = %d %v", code, v)
	}
	sid := v["id"].(string)
	u := base + "/sign-in/" + sid
	v = pollUntil(t, thinkpad, u, v, hasLoopback)
	if v["state"] != "waiting" || v["paste"] != true {
		t.Fatalf("view = %v", v)
	}
	port, state := loopbackOf(t, v)

	// Another device, or this device's own user: 404 on all of it, and a
	// start of their own is told who holds the login.
	for _, d := range []device{phone, local} {
		for _, c := range []struct{ method, path string }{{"GET", ""}, {"DELETE", ""}, {"POST", "/code"}, {"POST", "/callback"}} {
			if code, _ := signInCall(t, d, c.method, u+c.path, map[string]any{"code": "x#y", "port": port, "path": "/callback", "query": "code=good&state=" + state}); code != 404 {
				t.Errorf("%s %s%s by %q = %d, want 404", c.method, sid[:6], c.path, d.name, code)
			}
		}
	}
	code, busy := signInCall(t, phone, "POST", base+"/sign-in", nil)
	if code != 409 || busy["code"] != "sign_in_in_progress" || busy["holder"] != "thinkpad" || busy["error"] != "A sign-in is in progress from thinkpad" {
		t.Errorf("phone's start = %d %v", code, busy)
	}
	if code, busy := signInCall(t, local, "POST", base+"/sign-in", nil); code != 409 || busy["holder_is_host"] != false {
		t.Errorf("local start = %d %v", code, busy)
	}
	// A relayed request with no device is no one's.
	if code, _ := signInCall(t, device{name: "ghost"}, "GET", u, nil); code != 403 {
		t.Errorf("relayed without a device = %d, want 403", code)
	}

	// The callback, refused off its loopback, then forwarded once.
	if code, r := signInCall(t, thinkpad, "POST", u+"/callback", map[string]any{"port": port, "path": "/other", "query": "x=1"}); code != 409 || r["code"] != "callback_refused" {
		t.Errorf("wrong path = %d %v", code, r)
	}
	code, ans := signInCall(t, thinkpad, "POST", u+"/callback", map[string]any{"port": port, "path": "/callback", "query": "code=good&state=" + state})
	if code != 200 || ans["status"] != float64(302) || ans["location"] != "https://claude.example/oauth/code/success" {
		t.Fatalf("callback = %d %v", code, ans)
	}
	v = pollUntil(t, thinkpad, u, v, func(v map[string]any) bool { return v["state"] == "signed_in" || v["state"] == "failed" })
	if v["state"] != "signed_in" {
		t.Fatalf("ended %v", v)
	}
	if got, _ := getSessionAuth(t, srvURL, id); got.SignedOut {
		t.Errorf("auth after = %+v, want signed in", got)
	}
	if code, r := signInCall(t, thinkpad, "POST", u+"/callback", map[string]any{"port": port, "path": "/callback", "query": "code=good&state=" + state}); code != 409 {
		t.Errorf("second callback = %d %v", code, r)
	}

	// The device activity log has its start and end, as thinkpad; nothing
	// in the log carries the sign-in's URL or state.
	var evs []contracts.Envelope
	deadline := time.Now().Add(5 * time.Second)
	for len(evs) < 2 && time.Now().Before(deadline) {
		evs, _ = data.Events(context.Background(), 0, id, []string{string(contracts.SessionDeviceSignIn)})
		time.Sleep(20 * time.Millisecond)
	}
	if len(evs) != 2 || evs[0].Actor != "device:thinkpad/FP-THINKPAD" || !strings.Contains(string(evs[0].Payload), `"state":"starting"`) || !strings.Contains(string(evs[1].Payload), `"state":"signed_in"`) {
		t.Errorf("device sign-in events = %+v", evs)
	}
	all, err := data.Events(context.Background(), 0, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if b, _ := json.Marshal(e); strings.Contains(string(b), state) || strings.Contains(string(b), "oauth") {
			t.Errorf("event %s carries the sign-in's prompt: %s", e.Type, b)
		}
	}
}

func TestSignInRoutesPasteCancelAndNone(t *testing.T) {
	srvURL, data, id := newSignInServer(t)
	base := srvURL + "/sessions/" + id + "/auth"
	code, v := signInCall(t, local, "POST", base+"/sign-in", nil)
	if code != 201 {
		t.Fatalf("start = %d %v", code, v)
	}
	u := base + "/sign-in/" + v["id"].(string)
	v = pollUntil(t, local, u, v, hasLoopback)
	_, state := loopbackOf(t, v)
	if code, r := signInCall(t, local, "POST", u+"/code", map[string]any{"code": "no-state"}); code != 400 || r["code"] != "bad_code" {
		t.Errorf("bad code = %d %v", code, r)
	}
	if code, _ := signInCall(t, local, "POST", u+"/code", map[string]any{"code": "good#" + state}); code != 204 {
		t.Fatalf("paste = %d", code)
	}
	if v = pollUntil(t, local, u, v, func(v map[string]any) bool { return v["state"] == "signed_in" }); v["reason"] != nil {
		t.Errorf("ended %v", v)
	}

	// Signed out again, started again and cancelled: the login is free for
	// another device.
	if err := data.AccountAuthFailed(context.Background(), contracts.AccountAuthFailed{Account: signInAccount, Provider: "claude-code", SessionID: id}); err != nil {
		t.Fatal(err)
	}
	_, v = signInCall(t, local, "POST", base+"/sign-in", nil)
	u = base + "/sign-in/" + v["id"].(string)
	if code, _ := signInCall(t, local, "DELETE", u, nil); code != 204 {
		t.Fatalf("cancel = %d", code)
	}
	if _, v = signInCall(t, local, "GET", u, nil); v["state"] != "cancelled" {
		t.Errorf("after cancel %v", v)
	}
	if code, _ := signInCall(t, phone, "POST", base+"/sign-in", nil); code != 201 {
		t.Errorf("phone's start after the cancel = %d", code)
	}
	if code, _ := signInCall(t, local, "GET", base+"/sign-in/"+strings.Repeat("0", 32), nil); code != 404 {
		t.Errorf("an unknown sign-in = %d", code)
	}

	// A provider with no headless flow.
	resp := postJSON(t, srvURL+"/sessions", map[string]string{"name": "fake one", "provider": "fake"})
	created := decodeJSON[struct {
		Session struct {
			ID string `json:"id"`
		} `json:"session"`
	}](t, resp)
	if code, r := signInCall(t, local, "POST", srvURL+"/sessions/"+created.Session.ID+"/auth/sign-in", nil); code != 404 || r["code"] != "no_sign_in" {
		t.Errorf("fake's start = %d %v", code, r)
	}
}

// Without a runner the routes answer 503 and auth offers no sign-in.
func TestSignInRoutesWithoutARunner(t *testing.T) {
	srv, data := newAuthServer(t)
	sess := contracts.Session{Name: "x", Provider: "claude-code", Activity: contracts.SessionInactive}
	if err := data.CreateSession(context.Background(), &sess); err != nil {
		t.Fatal(err)
	}
	if code, _ := signInCall(t, local, "POST", srv.URL+"/sessions/"+sess.ID+"/auth/sign-in", nil); code != 503 {
		t.Errorf("start = %d, want 503", code)
	}
	if got, _ := getSessionAuth(t, srv.URL, sess.ID); got.SignIn {
		t.Error("auth offers a sign-in with no runner")
	}
}

// POST /sign-in-forwards listens only for a waiting sign-in's own loopback,
// never for a relayed caller. On one machine the CLI already holds the
// port, so it is in use: the dialog's paste fallback.
func TestSignInForwardRoute(t *testing.T) {
	srvURL, _, id := newSignInServer(t)
	base := srvURL + "/sessions/" + id + "/auth"
	_, v := signInCall(t, local, "POST", base+"/sign-in", nil)
	sid := v["id"].(string)
	v = pollUntil(t, local, base+"/sign-in/"+sid, v, hasLoopback)
	port, _ := loopbackOf(t, v)

	fwd := map[string]any{"session_id": id, "sign_in_id": sid, "port": port, "path": "/callback"}
	if code, r := signInCall(t, local, "POST", srvURL+"/sign-in-forwards", fwd); code != 409 || r["code"] != "port_in_use" {
		t.Errorf("forward = %d %v, want port_in_use", code, r)
	}
	if code, r := signInCall(t, thinkpad, "POST", srvURL+"/sign-in-forwards", fwd); code != 403 {
		t.Errorf("relayed forward = %d %v, want 403", code, r)
	}
	fwd["port"] = port + 1
	if code, r := signInCall(t, local, "POST", srvURL+"/sign-in-forwards", fwd); code != 409 || r["code"] != "no_loopback" {
		t.Errorf("another port = %d %v, want no_loopback", code, r)
	}
	fwd["port"], fwd["sign_in_id"] = port, strings.Repeat("0", 32)
	if code, r := signInCall(t, local, "POST", srvURL+"/sign-in-forwards", fwd); code != 409 || r["code"] != "no_loopback" {
		t.Errorf("another sign-in = %d %v, want no_loopback", code, r)
	}
}

// A sign-in starts only on a login that reads signed out: no device that
// may chat can switch a healthy login to another account. A running one,
// and its starter's replacement, carry on while it stays signed out.
func TestSignInStartsOnlyOnASignedOutLogin(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	srvURL, data, id := newSignInServer(t)
	ctx := context.Background()
	start := func(sessionID string) (int, map[string]any) {
		return signInCall(t, thinkpad, "POST", srvURL+"/sessions/"+sessionID+"/auth/sign-in", nil)
	}

	// No row for the login at all: never seen failing.
	fresh := contracts.Session{Name: "fresh", Provider: "claude-code", Activity: contracts.SessionInactive}
	if err := data.CreateSession(ctx, &fresh); err != nil {
		t.Fatal(err)
	}
	if code, r := start(fresh.ID); code != 409 || r["code"] != "not_signed_out" {
		t.Errorf("no row = %d %v, want 409 not_signed_out", code, r)
	}

	// Signed out: it starts, and its starter may replace it.
	code, first := start(id)
	if code != 201 {
		t.Fatalf("signed out = %d %v", code, first)
	}
	if code, r := start(id); code != 201 || r["id"] == first["id"] {
		t.Errorf("the starter's replacement = %d %v", code, r)
	}

	// Signed in since (signed_in_at past failed_at): refused, though the
	// row is there.
	time.Sleep(10 * time.Millisecond)
	if err := data.AccountAuthOK(ctx, contracts.AccountAuthOK{Account: signInAccount}); err != nil {
		t.Fatal(err)
	}
	if got, _ := getSessionAuth(t, srvURL, id); got.SignedOut {
		t.Fatalf("auth = %+v, want signed in", got)
	}
	if code, r := start(id); code != 409 || r["code"] != "not_signed_out" {
		t.Errorf("signed in = %d %v, want 409 not_signed_out", code, r)
	}
	if code, r := signInCall(t, local, "POST", srvURL+"/sessions/"+id+"/auth/sign-in", nil); code != 409 || r["code"] != "not_signed_out" {
		t.Errorf("signed in, this device = %d %v", code, r)
	}
}
