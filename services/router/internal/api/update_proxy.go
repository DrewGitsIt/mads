package api

import (
	"context"
	"errors"
	"net/http"
	"net/http/httputil"
	"net/url"

	"github.com/drewkidwell/mads/pkg/localauth"
	"github.com/drewkidwell/mads/pkg/upctl"
)

// The self-update flow lives in the Update Service (services/update); the
// Router keeps the public /update/* routes (so the UI, the CLI and the mesh
// authz table don't change) and forwards them. GET /update/internal/busy is the one
// route that is the Router's own: only it knows which sessions have a live
// child.

// handleUpdateProxy forwards to the Update Service, as the install token's
// holder (the browser's own credentials and headers stop here).
func (s *server) handleUpdateProxy(w http.ResponseWriter, r *http.Request) {
	if s.updateURL == "" {
		writeErrMsg(w, http.StatusServiceUnavailable, "update: ", errors.New("the Update Service is not configured"))
		return
	}
	target, err := url.Parse(s.updateURL)
	if err != nil {
		writeErrMsg(w, http.StatusInternalServerError, "update: ", err)
		return
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ErrorHandler = func(w http.ResponseWriter, _ *http.Request, err error) {
		writeErrMsg(w, http.StatusBadGateway, "update: the Update Service is not answering: ", err)
	}
	r2 := r.Clone(r.Context())
	for _, h := range []string{"Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "Sec-Fetch-User", "Cookie", "Authorization"} {
		r2.Header.Del(h)
	}
	if s.tokens != nil {
		localauth.SetBearer(r2, s.tokens.Token())
	}
	proxy.ServeHTTP(w, r2)
}

// handleUpdateBusy is the Update Service's idle test (decision 16). Turns:
// sessions whose child is alive and whose record says the agent is working
// (one Data call per live child, no fan-out to the sessions). Pipeline tasks:
// live pipeline children, which exist only while a run is executing.
func (s *server) handleUpdateBusy(w http.ResponseWriter, r *http.Request) {
	b, err := s.busy(r.Context())
	if err != nil {
		writeErrMsg(w, http.StatusBadGateway, "update busy: ", err)
		return
	}
	writeJSON(w, http.StatusOK, b)
}

func (s *server) busy(ctx context.Context) (upctl.Busy, error) {
	var b upctl.Busy
	if s.sup == nil {
		return b, nil
	}
	// Every session this Router has a live child for, read one by one: not
	// a list of "active" sessions, because a record can say inactive while
	// its child runs (another Router's boot sweep on a shared database,
	// 2026-12-02), and missing a working agent here would switch under it.
	for id := range s.sup.SessionAddrs() {
		sess, err := s.data.Session(ctx, id)
		if err != nil {
			return b, err
		}
		if sess.AgentState != nil && sess.AgentState.State == "working" {
			b.Turns++
		}
	}
	for _, c := range s.sup.Children() {
		if c.Kind == "pipeline" {
			b.PipelineTasks++
		}
	}
	return b, nil
}
