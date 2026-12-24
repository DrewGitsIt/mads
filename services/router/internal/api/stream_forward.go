package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"

	"github.com/drewkidwell/mads/pkg/childsock"
	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/services/router/internal/job"
)

// handleSessionOutput and handlePipelineOutput forward the UI's data-plane
// subscription (spec §15) to a running child's live agent-output stream.
// This traffic is never persisted: it is byte-transparent reverse-proxied
// straight from the child's /output to the UI connection and never touches
// s.data (the Data Service is not on this path at all).
//
// The keyed v2 stream (?v=2, docs/CHAT-STREAM-DESIGN.md §2) needs nothing
// more: the query (?v=, ?after=) and the Last-Event-ID header pass through,
// and httputil.ReverseProxy flushes a text/event-stream response frame by
// frame (TestSessionOutputV2ResumesThroughProxy holds it to that).
func (s *server) handleSessionOutput(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not running"})
		return
	}
	s.proxyTo(w, r, addr, "/output")
}

func (s *server) handlePipelineOutput(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.PipelineAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "pipeline not running"})
		return
	}
	s.proxyTo(w, r, addr, "/output")
}

// handleSessionMessages and handleSessionInterrupt forward a conversation
// turn's control plane (send / interrupt) to the running session child's own
// POST /messages and POST /interrupt — the child already implements both
// (services/session/internal/api/api.go); the Router previously had no
// route for either, a documented gap (route_manifest_test.go's
// knownGapRoutes). Request and response bodies pass through unmodified once
// a child is addressed — the child owns turn semantics (busy/409,
// not-ready/503), the Router is just the address lookup in front of it.
// handleSessionMessages differs from handleSessionInterrupt in one respect:
// if no child is tracked, it first wakes the session (see ensureSession,
// sessions.go) rather than 404ing — a composer send should never surface
// "session not running" to the UI.
//
// A send that wakes the session carries the updates held for it while it
// slept (docs/HELD-UPDATES-DESIGN.md decisions 5-8): sendWaking drains them
// before the wake, so the start hook's FlushDeferred finds nothing, and
// forwards them as the body's "attached" parts. A send to an awake session
// carries no link updates, but does carry system notes (mads-system-*
// senders, docs/FOOTPRINT-DESIGN.md "Notes from cleanup"), which attach to
// the next message whether the session is asleep or awake. Either way the
// Router alone decides what is attached: a client's own "attached" field is
// dropped.
func (s *server) handleSessionMessages(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	// Before the wake: a send naming a missing attachment fails fast
	// rather than starting a child for a message that can't go out.
	if !s.resolveMessageAttachments(w, r, id) {
		return
	}
	body, ok := s.messageBody(w, r)
	if !ok {
		return
	}
	// A device's message over the mesh is recorded as that device's: the
	// session child records the turn itself, under the session's name.
	rec := &sendRecorder{ResponseWriter: w}
	w = rec
	defer s.recordDeviceMessage(r, id, rec)
	unlock := s.lockWake(id)
	addr, tracked := s.sup.SessionAddr(id)
	if !tracked {
		// Held across the drain, the wake and the forward, so a concurrent
		// wake (a signal job) can neither spawn a second child nor slip its
		// own turn in ahead of this one.
		defer unlock()
		s.sendWaking(w, r, id, body)
		return
	}
	unlock()
	// An awake session's send carries no link updates (they only pile up
	// while it sleeps), but it does carry system notes: they ride with the
	// next message anyone sends, awake or not.
	var notes *job.Held
	if body != nil {
		notes = job.DrainSystemNotes(r.Context(), s.data, id)
	}
	requeue := func() { notes.Requeue(context.WithoutCancel(r.Context()), s.data) }
	forged := deleteFold(body, "attached")
	parts := notes.Parts(false)
	if len(parts) > 0 {
		body["attached"] = mustJSON(parts)
	}
	if (forged || len(parts) > 0) && !setMessageBody(w, r, body) {
		requeue()
		return
	}
	s.clearAsideOnSend(r.Context(), id)
	if len(parts) == 0 {
		s.proxyTo(w, r, addr, "/messages")
		return
	}
	sr := &statusRecorder{ResponseWriter: w}
	s.proxyTo(sr, r, addr, "/messages")
	if sr.status < 200 || sr.status > 299 {
		requeue()
	}
}

// sendRecorder notes a send's status and the start of its answer.
type sendRecorder struct {
	http.ResponseWriter
	status int
	head   []byte
}

func (s *sendRecorder) WriteHeader(code int) {
	if s.status == 0 {
		s.status = code
	}
	s.ResponseWriter.WriteHeader(code)
}

func (s *sendRecorder) Write(b []byte) (int, error) {
	if s.status == 0 {
		s.status = http.StatusOK
	}
	if room := 4096 - len(s.head); room > 0 {
		s.head = append(s.head, b[:min(room, len(b))]...)
	}
	return s.ResponseWriter.Write(b)
}

func (s *sendRecorder) Flush() {
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// recordDeviceMessage appends session.device_message for a message a
// paired device sent over the mesh (the relay mark, with the device actor
// the Mesh Service set) that the session took, sent or queued. The
// dataclient writes it as that device (docs/MESH-AUTH-DESIGN.md D8). A
// local send records nothing new.
func (s *server) recordDeviceMessage(r *http.Request, id string, rec *sendRecorder) {
	if _, relayed := dataclient.MeshRelay(r.Context()); !relayed || !strings.HasPrefix(r.Header.Get("X-Mads-Actor"), "device:") {
		return
	}
	if rec.status < 200 || rec.status > 299 {
		return
	}
	var answer struct {
		Status string `json:"status"`
	}
	_ = json.Unmarshal(rec.head, &answer)
	payload, _ := json.Marshal(contracts.DeviceMessage{Queued: answer.Status == "queued"})
	// The send succeeded whatever the caller does next.
	ctx := context.WithoutCancel(r.Context())
	if err := s.data.Append(ctx, &contracts.Envelope{Type: contracts.SessionDeviceMessage, SessionID: id, Payload: payload}); err != nil {
		log.Printf("router: record %s's message to %s: %v", r.Header.Get("X-Mads-Actor"), id, err)
	}
}

// clearAsideOnSend retires the user's "set aside" judgement because the user
// just contradicted it.
//
// Set aside means "I am done with this for now" (contracts.SessionTagAside),
// and the rail folds the card away on the strength of that. Sending the
// session a message is the user saying the opposite, so the tag goes — the
// card is not merely surfaced for the duration of the turn. Surfacing would
// have been the smaller change and it is the wrong one twice over: the card
// would drop back into the fold the moment the turn ended, taking the answer
// with it, and the ✓ would keep reading pressed on a session sitting in the
// main list. A judgement the user has revised should not survive as view
// state the system keeps re-applying.
//
// This is the one place in the system that can tell the difference. A user
// message arrives at POST /messages; everything the system starts on its own
// — a linked session's push, a digest, a task-terminal notice — arrives at
// the child's POST /inject with an attribution attached (runner.Inject). So
// an unprompted turn leaves a set-aside session exactly where it is, which
// is the whole point of the fold.
//
// Placed after the wake, so a send to a session that cannot start leaves the
// record alone; and best-effort, because a tag is never worth failing the
// user's message over. The store no-ops when the tag isn't there, so the
// common send writes nothing.
func (s *server) clearAsideOnSend(ctx context.Context, id string) {
	if err := s.data.SetSessionAside(ctx, id, false); err != nil {
		log.Printf("router: clear aside on send for %s: %v", id, err)
	}
}

// handleSessionQueue and handleSessionCancelQueued forward the composer's
// queued-message list and its per-message remove to the running child's own
// GET /queue and DELETE /queue/{id}. The queue is the child's in-memory
// state, so a session with no tracked child has nothing queued by
// construction — an empty list, not a 404, like the permission-request list
// below; cancelling against one is still a 404.
func (s *server) handleSessionQueue(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusOK, map[string]any{"queued": []any{}})
		return
	}
	s.proxyTo(w, r, addr, "/queue")
}

func (s *server) handleSessionCancelQueued(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not running"})
		return
	}
	s.proxyTo(w, r, addr, "/queue/"+r.PathValue("qid"))
}

// handleSessionCompact forwards the UI's "Compact now" action to the running
// session child's own POST /compact. It wakes a dormant session first, like
// handleSessionMessages rather than handleSessionInterrupt: the action's
// whole point is trimming a large conversation before the next turn, which
// applies at least as much to a session that isn't currently running. The
// optional body ({"instructions": "..."}, /compact's focus text) passes
// through to the child untouched.
func (s *server) handleSessionCompact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	addr, err := s.ensureSession(r.Context(), id)
	if err != nil {
		writeWakeError(w, err)
		return
	}
	s.proxyTo(w, r, addr, "/compact")
}

func (s *server) handleSessionInterrupt(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not running"})
		return
	}
	s.proxyTo(w, r, addr, "/interrupt")
}

// handleSessionTransport, handleSessionInput, and handleSessionResize
// forward the chat/terminal transport-switch control plane to the running
// session child's own POST /transport, POST /input, and POST /resize
// (services/session/internal/api/api.go). Pure reverse-proxies, same as
// /messages and /interrupt above — no status-code special-casing, so the
// child's 409 (mid-turn switch refused) and 502 (resume failed) responses
// pass through untouched.
func (s *server) handleSessionTransport(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not running"})
		return
	}
	s.proxyTo(w, r, addr, "/transport")
}

// handleGetSessionTransport reports the session's current live transport
// mode, read straight from the running child (GET /transport,
// services/session's Runner.Mode() — the only writer of that state, via
// SwitchTransport). A session with no tracked child has no transport
// history to report at all, so this answers "chat" — the UI's own
// default — instead of 404ing; unlike every other proxy in this file, a
// missing child is not an error here.
func (s *server) handleGetSessionTransport(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusOK, map[string]string{"mode": "chat"})
		return
	}
	s.proxyTo(w, r, addr, "/transport")
}

func (s *server) handleSessionInput(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not running"})
		return
	}
	s.proxyTo(w, r, addr, "/input")
}

func (s *server) handleSessionResize(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not running"})
		return
	}
	s.proxyTo(w, r, addr, "/resize")
}

// handleSessionPermissionRequests and handleSessionResolvePermission forward
// the chat permission-card control plane to the running session child's own
// GET /permission-requests and POST /permission-requests/{id}/resolve
// (services/session/internal/api/api.go). A session with no tracked child
// has no pending requests to report by construction (the hook that would
// have created one only runs from a live provider process), so — unlike the
// plain proxies above — an absent child answers an empty list rather than
// 404ing; resolving against one is still an error, since there is nothing
// live to answer.
func (s *server) handleSessionPermissionRequests(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusOK, []any{})
		return
	}
	s.proxyTo(w, r, addr, "/permission-requests")
}

func (s *server) handleSessionResolvePermission(w http.ResponseWriter, r *http.Request) {
	addr, ok := s.sup.SessionAddr(r.PathValue("id"))
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "session not running"})
		return
	}
	s.proxyTo(w, r, addr, "/permission-requests/"+r.PathValue("reqId")+"/resolve")
}

// proxyTo reverse-proxies r to addr, rewriting the path to childPath —
// shared by the streaming /output forwarders above and the JSON /messages
// and /interrupt forwarders (httputil.ReverseProxy handles both request
// shapes identically; it isn't SSE-specific).
func (s *server) proxyTo(w http.ResponseWriter, r *http.Request, addr, childPath string) {
	// addr is the child's Unix socket (docs/LOCAL-FRONT-DOOR-DESIGN.md D9);
	// childsock's Transport dials it. SSE and upgrades pass as before.
	target := &url.URL{Scheme: "http", Host: childsock.Host(addr)}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.Transport = childsock.Transport
	r2 := r.Clone(r.Context())
	r2.URL.Path = childPath
	r2.URL.RawPath = ""
	// The browser's own headers stop here: localguard has already checked
	// them at the Router's door, and a child accepts no browser origin at
	// all — passing them on would refuse the app's own messages.
	// Nor do credentials: a child is reached over its own socket and never
	// needs a cookie or a bearer from the page.
	for _, h := range []string{"Origin", "Referer", "Sec-Fetch-Site", "Sec-Fetch-Mode", "Sec-Fetch-Dest", "Sec-Fetch-User", "Cookie", "Authorization"} {
		r2.Header.Del(h)
	}
	// Nor the mesh's stamps: what reaches a child is the actor alone, and
	// only the one the Mesh Service authenticated for a relayed request
	// (docs/MESH-AUTH-DESIGN.md D8); a local caller's X-Mads-Actor is its
	// own say-so, so it's dropped.
	actor := r2.Header.Get("X-Mads-Actor")
	for _, h := range []string{"X-Mads-Actor", contracts.MeshRelayHeader, contracts.MeshLevelHeader, contracts.MeshDeviceHeader} {
		r2.Header.Del(h)
	}
	if _, relayed := dataclient.MeshRelay(r.Context()); relayed && strings.HasPrefix(actor, "device:") {
		r2.Header.Set("X-Mads-Actor", actor)
	}
	proxy.ServeHTTP(w, r2)
}

// postJSONToChild sends body as a fresh JSON POST to addr+path, rather than
// byte-transparently proxying r — some routes (e.g. link inject) need the
// Router to transform the request server-side (resolving Attribution)
// before it reaches the child, which proxyTo's pass-through can't do.
//
//nolint:unused // no caller since links-land; orchestrate.go and job/digest.go still name it as the POST counterpart, so its owner removes or reuses it
func (s *server) postJSONToChild(w http.ResponseWriter, r *http.Request, addr, path string, body any) {
	raw, err := json.Marshal(body)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, childsock.URL(addr, path), bytes.NewReader(raw))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := childsock.Client.Do(req)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]string{"error": err.Error()})
		return
	}
	defer func() { _ = resp.Body.Close() }()
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}
