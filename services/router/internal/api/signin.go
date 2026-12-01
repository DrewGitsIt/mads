package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"slices"
	"strconv"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/router/internal/signin"
)

// Signing in to a session's login from any device
// (docs/SIGNIN-ANYWHERE-DESIGN.md): the provider's CLI runs here, headless
// (internal/signin), and these routes carry its prompts to the device that
// started it. They are session-scoped, so a remote session's are routed to
// its host like any other route, and bound to their starter: anyone else
// gets 404.

// signInStarter is who is asking: the paired device whose request the Mesh
// Service relayed (it names the device), or this device's user. A relayed
// request that names no device is refused.
func signInStarter(r *http.Request) (signin.Starter, bool) {
	node, relayed := dataclient.MeshRelay(r.Context())
	if !relayed {
		return signin.Starter{}, true
	}
	fp, ok := dataclient.MeshDevice(r.Context())
	if !ok {
		return signin.Starter{}, false
	}
	return signin.Starter{Device: fp, Name: node}, true
}

// signInFlow is the provider's headless sign-in for account; false when it
// has none (provider.SignInFlow) or can't build one.
func (s *server) signInFlow(name, account string) (provider.SignIn, bool) {
	if s.providers == nil || name == "" || account == "" {
		return provider.SignIn{}, false
	}
	p, err := s.providers.Get(name)
	if err != nil {
		return provider.SignIn{}, false
	}
	f, ok := p.(provider.SignInFlow)
	if !ok {
		return provider.SignIn{}, false
	}
	return f.SignIn(account)
}

// signInRequest is the starter and runner of a request to an existing
// sign-in's routes, or false once it has answered.
func (s *server) signInRequest(w http.ResponseWriter, r *http.Request) (signin.Starter, bool) {
	if s.signIns == nil {
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "sign_in_unavailable", "error": "this Router runs no sign-ins"})
		return signin.Starter{}, false
	}
	st, ok := signInStarter(r)
	if !ok {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "no_device", "error": "a relayed sign-in must name its device"})
		return signin.Starter{}, false
	}
	return st, true
}

// handleStartSignIn answers POST /sessions/{id}/auth/sign-in: run the
// session's login headless. 201 with the sign-in; 409 not_signed_out unless
// the login reads signed out (a failed send was reported against it, and
// nothing has worked since); 409 when another device is signing the same
// login in; 404 when the provider has no headless flow.
func (s *server) handleStartSignIn(w http.ResponseWriter, r *http.Request) {
	st, ok := s.signInRequest(w, r)
	if !ok {
		return
	}
	sess, err := s.data.Session(r.Context(), r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}
	rows, err := s.data.AccountAuths(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}
	account := sessionAccount(sess, rows, s.defaultAccount)
	flow, ok := s.signInFlow(sess.Provider, account)
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "no_sign_in", "error": "this session's provider has no sign-in mads can run"})
		return
	}
	// Only a signed-out login is signed in again: a healthy one (or one
	// never seen failing) can't be switched to another account by any
	// device that may chat. Checked at start; a running sign-in carries on.
	signedOut := false
	for _, a := range rows {
		if a.Account == account && account != "" {
			signedOut = a.SignedOut
			break
		}
	}
	if !signedOut {
		writeJSON(w, http.StatusConflict, map[string]string{"code": "not_signed_out", "error": "this session's login is already signed in"})
		return
	}
	v, err := s.signIns.Start(signin.Request{
		SessionID: sess.ID, Account: account, Provider: sess.Provider, Flow: flow, Starter: st, Context: r.Context(),
	})
	if err != nil {
		writeSignInError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, v)
}

// handleGetSignIn answers GET /sessions/{id}/auth/sign-in/{sid}?after=v:
// the sign-in once its version is past v, waiting up to the long-poll for
// it.
func (s *server) handleGetSignIn(w http.ResponseWriter, r *http.Request) {
	st, ok := s.signInRequest(w, r)
	if !ok {
		return
	}
	var after int64
	if raw := r.URL.Query().Get("after"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || n < 0 {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "after must be a version"})
			return
		}
		after = n
	}
	v, err := s.signIns.Wait(r.Context(), r.PathValue("sid"), r.PathValue("id"), st, after)
	if err != nil {
		writeSignInError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, v)
}

// handleSignInCode answers POST /sessions/{id}/auth/sign-in/{sid}/code
// {code}: the code the provider's page showed, for the CLI's stdin.
func (s *server) handleSignInCode(w http.ResponseWriter, r *http.Request) {
	st, ok := s.signInRequest(w, r)
	if !ok {
		return
	}
	var body struct {
		Code string `json:"code"`
	}
	if !decode(w, r, &body) {
		return
	}
	if err := s.signIns.Paste(r.PathValue("sid"), r.PathValue("id"), st, body.Code); err != nil {
		writeSignInError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// SignInCallback is POST /sessions/{id}/auth/sign-in/{sid}/callback's
// body: the browser's request to the loopback a viewer's forward caught
// (POST /sign-in-forwards), by the port it listened on.
type SignInCallback struct {
	Port  int    `json:"port"`
	Path  string `json:"path"`
	Query string `json:"query"`
}

// handleSignInCallback hands a forwarded callback to the CLI's own
// listener (signin.Runner.Callback says when it may) and answers with the
// CLI's response.
func (s *server) handleSignInCallback(w http.ResponseWriter, r *http.Request) {
	st, ok := s.signInRequest(w, r)
	if !ok {
		return
	}
	var body SignInCallback
	if !decode(w, r, &body) {
		return
	}
	ans, err := s.signIns.Callback(r.Context(), r.PathValue("sid"), r.PathValue("id"), st, body.Port, body.Path, body.Query)
	if err != nil {
		writeSignInError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, ans)
}

// handleCancelSignIn answers DELETE /sessions/{id}/auth/sign-in/{sid}.
func (s *server) handleCancelSignIn(w http.ResponseWriter, r *http.Request) {
	st, ok := s.signInRequest(w, r)
	if !ok {
		return
	}
	if err := s.signIns.Cancel(r.PathValue("sid"), r.PathValue("id"), st); err != nil {
		writeSignInError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeSignInError(w http.ResponseWriter, err error) {
	var busy *signin.BusyError
	var refused *signin.RefusedError
	switch {
	case errors.As(err, &busy):
		writeJSON(w, http.StatusConflict, map[string]any{
			"code": "sign_in_in_progress", "error": busy.Error(),
			"holder": busy.Holder.Name, "holder_is_host": busy.Holder.Device == "",
		})
	case errors.As(err, &refused):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "callback_refused", "error": refused.Reason})
	case errors.Is(err, signin.ErrNotFound):
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "sign_in_not_found", "error": err.Error()})
	case errors.Is(err, signin.ErrNoPaste):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "no_paste", "error": err.Error()})
	case errors.Is(err, signin.ErrBadCode):
		writeJSON(w, http.StatusBadRequest, map[string]string{"code": "bad_code", "error": err.Error()})
	case errors.Is(err, signin.ErrEnded):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "sign_in_ended", "error": err.Error()})
	case errors.Is(err, signin.ErrClosed):
		writeJSON(w, http.StatusServiceUnavailable, map[string]string{"code": "sign_in_unavailable", "error": err.Error()})
	case errors.Is(err, signin.ErrNoAnswer):
		writeJSON(w, http.StatusBadGateway, map[string]string{"code": "no_answer", "error": err.Error()})
	default:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	}
}

// NewSignIns is the Router's sign-in runner, helpers under dir
// ($MADS_HOME/run/signin): a CLI that exits 0 marks its login signed in
// through the Data Service, as POST /accounts/signed-in does, and a paired
// device's sign-ins go in the device activity log as it.
func NewSignIns(data *dataclient.Client, dir string) *signin.Runner {
	return signin.New(signin.Options{
		Dir: dir,
		MarkSignedIn: func(ctx context.Context, account string) error {
			return data.AccountAuthOK(ctx, contracts.AccountAuthOK{Account: account, At: time.Now().UTC()})
		},
		Record: func(ctx context.Context, v signin.View) {
			payload, _ := json.Marshal(contracts.DeviceSignIn{Provider: v.Provider, State: string(v.State)})
			if err := data.Append(ctx, &contracts.Envelope{Type: contracts.SessionDeviceSignIn, SessionID: v.SessionID, Payload: payload}); err != nil {
				log.Printf("router: record a device's sign-in to %s: %v", v.SessionID, err)
			}
		},
	})
}

// FollowSignInGrants cancels a paired device's sign-ins once its grant here
// drops below chat or it is unpaired, following the log from its head
// until ctx ends.
func FollowSignInGrants(ctx context.Context, data *dataclient.Client, signIns *signin.Runner) {
	types := []string{string(contracts.DeviceGrantChanged), string(contracts.DeviceUnpaired)}
	chat := slices.Index(contracts.GrantLevels, contracts.GrantChat)
	var since int64 = -1
	for ctx.Err() == nil {
		if since < 0 {
			head, err := data.EventsHead(ctx)
			if err != nil {
				sleepCtx(ctx, time.Second)
				continue
			}
			since = head
		}
		ch, err := data.Stream(ctx, since, "", types)
		if err != nil {
			sleepCtx(ctx, time.Second)
			continue
		}
		for env := range ch {
			since = env.Seq
			var c contracts.DeviceChange
			if json.Unmarshal(env.Payload, &c) != nil {
				continue
			}
			if env.Type == contracts.DeviceUnpaired || slices.Index(contracts.GrantLevels, c.Level) < chat {
				signIns.DropDevice(c.Fingerprint)
			}
		}
		sleepCtx(ctx, time.Second)
	}
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}

// selfHandler is the Router's stack below the front door (Options.self).
type selfHandler struct{ h http.Handler }

// relay makes a request to this Router's own routes as its user (the
// install token's holder), session-routed like the UI's: a callback
// forward reaching a remote session's sign-in (signin.Relay).
func (s *server) relay(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, nil, err
		}
		rd = bytes.NewReader(b)
	}
	ctx = localauth.WithPrincipal(ctx, localauth.Principal{Kind: localauth.Install})
	req, err := http.NewRequestWithContext(ctx, method, path, rd)
	if err != nil {
		return 0, nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.RemoteAddr = "127.0.0.1:0"
	rec := &relayRecorder{header: http.Header{}, status: http.StatusOK}
	s.self.h.ServeHTTP(rec, req)
	return rec.status, rec.body.Bytes(), nil
}

// relayRecorder keeps a relayed answer's status and its first 1 MiB.
type relayRecorder struct {
	header http.Header
	status int
	wrote  bool
	body   bytes.Buffer
}

func (r *relayRecorder) Header() http.Header { return r.header }

func (r *relayRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
}

func (r *relayRecorder) Write(p []byte) (int, error) {
	r.wrote = true
	if room := 1<<20 - r.body.Len(); room > 0 {
		r.body.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (r *relayRecorder) Flush() {}

// handleSignInForward answers POST /sign-in-forwards {session_id,
// sign_in_id, port, path}: listen on this device's loopback for a remote
// session's sign-in, whose redirect sends the browser here
// (signin.Forwards). This device's own: never over the mesh. 201
// {port, expires_at}; 409 port_in_use (the dialog falls back to pasting
// the code) or no_loopback.
func (s *server) handleSignInForward(w http.ResponseWriter, r *http.Request) {
	if _, relayed := dataclient.MeshRelay(r.Context()); relayed {
		writeJSON(w, http.StatusForbidden, map[string]string{"code": "relayed", "error": "a forward listens on this device's own loopback, for its own user"})
		return
	}
	var req signin.ForwardRequest
	if !decode(w, r, &req) {
		return
	}
	f, err := s.forwards.Open(r.Context(), req)
	var nl *signin.NoLoopbackError
	switch {
	case errors.Is(err, signin.ErrPortInUse):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "port_in_use", "error": err.Error()})
	case errors.As(err, &nl):
		writeJSON(w, http.StatusConflict, map[string]string{"code": "no_loopback", "error": nl.Error()})
	case err != nil:
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
	default:
		writeJSON(w, http.StatusCreated, f)
	}
}
