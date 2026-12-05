package mesh

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/devicekey"
	"github.com/drewkidwell/mads/pkg/meshnet"
)

// --- Peer lanes on GET /events ----------------------------------------------
//
// A window keeps ONE control-plane connection, GET /events (the UI's
// live-only bus, ui/src/router/events.ts). Peer lanes let other devices'
// events ride it: the session rail's working, approval and delegate state
// for the sessions it lists from peers (docs/MESH-MODE-DESIGN.md, "Peer
// lanes").
//
//	GET /events?types=<local>&since=<seq>&peers=<name>:<seq>,...&peer_types=<types>
//
// Without `peers` the request never comes here: its wire is the Router's
// own stream, byte for byte. With it, the local stream is served exactly as
// without (its frames untouched, the connection's lifetime its), and each
// named peer's log is followed from its seq through the same pinned
// connection forward relays /peers/{peer}/events over, its frames re-framed
// as
//
//	event: peer-lane.event
//	data: {"peer":"<name>","envelope":{...}}
//
// with no id: line (the connection's Last-Event-ID is the local log's, and
// a lane's cursor is the client's to keep per lane), plus a lane's state:
//
//	event: peer-lane.status
//	data: {"peer":"<name>","state":"live"|"reconnecting"|"unavailable"|"refused","code":"..."}
//
// The frame names have a hyphen, which no event type can (a type is
// domain.name in [a-z0-9_], services/data's eventTypeShape; writes are
// checked against the registry), so a lane frame is never mistaken for an
// event of any type, now or later.
//
// Nothing a peer does reaches the local stream: a lane that drops retries
// on its own, from the last seq it forwarded; a lane that is refused or
// can't be followed says so once and stops; and only the local stream
// ending ends the response. A relayed request (a peer's Mesh Service
// calling this Router) never fans out: Handler strips both params.

const (
	lanesParam     = "peers"
	laneTypesParam = "peer_types"
	// maxLanes caps one request's lanes: each is a stream to a peer held as
	// long as the window's connection.
	maxLanes        = 16
	laneEventFrame  = "peer-lane.event"
	laneStatusFrame = "peer-lane.status"
	// maxLaneFrame bounds one peer frame (a line of the peer's stream): a
	// peer can't make this Router buffer without limit.
	maxLaneFrame = 8 << 20
)

// A lane's reconnect backoff: jittered, from Min doubling to Max (the UI's
// PEER_BACKOFF_MAX_MS, the same 30 s), reset by a stream that delivered or
// lasted HealthyAfter. Vars so a test can shrink them.
var (
	laneBackoffMin   = time.Second
	laneBackoffMax   = 30 * time.Second
	laneHealthyAfter = 5 * time.Second
)

// activeLanes counts running lane goroutines: a test's leak check.
var activeLanes atomic.Int64

// Lane states, the status frame's "state".
const (
	laneLive         = "live"
	laneReconnecting = "reconnecting"
	laneUnavailable  = "unavailable"
	laneRefused      = "refused"
)

// isLaneStream is a GET /events stream asking for peer lanes.
func isLaneStream(r *http.Request) bool {
	return r.URL.Path == "/events" && r.Method == http.MethodGet &&
		strings.Contains(r.Header.Get("Accept"), "text/event-stream") && r.URL.Query().Has(lanesParam)
}

// stripLanes drops the lane params from a relayed GET /events: this node's
// own stream only, never a hop on to its peers.
func stripLanes(r *http.Request) {
	if r.URL.Path != "/events" {
		return
	}
	q := r.URL.Query()
	if !q.Has(lanesParam) && !q.Has(laneTypesParam) {
		return
	}
	q.Del(lanesParam)
	q.Del(laneTypesParam)
	r.URL.RawQuery = q.Encode()
}

type laneSpec struct {
	peer  string
	since int64
}

// eventTypeShape is services/data's read filter rule (parseFilter): a
// well-formed type matches, registered or not (an unregistered one matches
// nothing), as does a domain wildcard. peer_types is held to the same rule
// here because it is sent to every peer: a malformed one is this request's
// 400, not a lane each peer refuses.
var eventTypeShape = regexp.MustCompile(`^[a-z][a-z0-9_]*\.[a-z][a-z0-9_]*$`)

func validTypeFilter(p string) bool {
	if contracts.EventType(p).Valid() || eventTypeShape.MatchString(p) {
		return true
	}
	dom, ok := strings.CutSuffix(p, ".*")
	return ok && dom != "" && !strings.Contains(dom, ".")
}

// parseLanes reads peers= (name:seq pairs, each name URL-escaped) and
// peer_types=.
func parseLanes(q url.Values) ([]laneSpec, string, error) {
	raw := q.Get(lanesParam)
	if raw == "" {
		return nil, "", errors.New("peers is empty: list name:seq pairs, or leave it out")
	}
	parts := strings.Split(raw, ",")
	if len(parts) > maxLanes {
		return nil, "", fmt.Errorf("peers names %d devices; at most %d", len(parts), maxLanes)
	}
	seen := map[string]bool{}
	lanes := make([]laneSpec, 0, len(parts))
	for _, part := range parts {
		esc, seqText, ok := strings.Cut(part, ":")
		if !ok {
			return nil, "", fmt.Errorf("peers: %q isn't name:seq", part)
		}
		name, err := url.PathUnescape(esc)
		if err != nil || name == "" {
			return nil, "", fmt.Errorf("peers: %q isn't an escaped device name", esc)
		}
		seq, err := strconv.ParseInt(seqText, 10, 64)
		if err != nil || seq < 0 {
			return nil, "", fmt.Errorf("peers: %q's seq must be a non-negative integer", name)
		}
		if seen[name] {
			return nil, "", fmt.Errorf("peers names %q twice", name)
		}
		seen[name] = true
		lanes = append(lanes, laneSpec{peer: name, since: seq})
	}
	var types []string
	for _, t := range strings.Split(q.Get(laneTypesParam), ",") {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		if !validTypeFilter(t) {
			return nil, "", fmt.Errorf("peer_types: %q is neither an event type like %q nor a domain wildcard like %q", t, "task.created", "task.*")
		}
		types = append(types, t)
	}
	// Required: no filter would follow every event of every peer.
	if len(types) == 0 {
		return nil, "", errors.New("peer_types is required with peers")
	}
	return lanes, strings.Join(types, ","), nil
}

// serveLanes is GET /events with peers=: the local stream (next, with the
// lane params removed) and a lane per peer, on one response.
func (m *Manager) serveLanes(w http.ResponseWriter, r *http.Request, next http.Handler) {
	lanes, types, err := parseLanes(r.URL.Query())
	if err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", err.Error())
		return
	}
	local := r.Clone(r.Context())
	q := local.URL.Query()
	q.Del(lanesParam)
	q.Del(laneTypesParam)
	local.URL.RawQuery = q.Encode()
	local.RequestURI = ""

	ctx, cancel := context.WithCancel(r.Context())
	var wg sync.WaitGroup
	// The local stream ended (or the client went, or the local chain
	// panicked: http.ErrAbortHandler): so does every lane, before the
	// handler returns and the response with it.
	defer func() {
		cancel()
		wg.Wait()
	}()
	out := &laneStream{ResponseWriter: w}
	// Lanes start once the local stream has answered 200: an error there
	// (the Data Service down) is the response, as without lanes.
	out.start = func() {
		for _, spec := range lanes {
			wg.Add(1)
			activeLanes.Add(1)
			go func() {
				defer wg.Done()
				defer activeLanes.Add(-1)
				m.runLane(ctx, out, spec, types)
			}()
		}
	}
	next.ServeHTTP(out, local)
}

// laneStream is the response both the local stream and the lanes write.
// Every write is whole frames under one lock, so frames never interleave:
// the local handler's bytes are held until they end a frame (it writes one
// per Fprintf, but nothing here depends on that).
type laneStream struct {
	http.ResponseWriter
	start func()

	mu      sync.Mutex
	wrote   bool
	sse     bool   // the local stream answered 200: lanes may write
	pending []byte // local bytes not yet ending a frame
	broken  bool   // a write failed: the client is gone
	once    sync.Once
}

func (s *laneStream) WriteHeader(status int) {
	s.mu.Lock()
	if s.wrote {
		s.mu.Unlock()
		return
	}
	s.wrote = true
	s.sse = status == http.StatusOK && strings.HasPrefix(s.Header().Get("Content-Type"), "text/event-stream")
	s.ResponseWriter.WriteHeader(status)
	sse := s.sse
	s.mu.Unlock()
	if sse {
		s.once.Do(s.start)
	}
}

func (s *laneStream) Write(b []byte) (int, error) {
	s.mu.Lock()
	wrote := s.wrote
	s.mu.Unlock()
	if !wrote {
		s.WriteHeader(http.StatusOK)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.sse {
		return s.ResponseWriter.Write(b)
	}
	s.pending = append(s.pending, b...)
	end := bytes.LastIndex(s.pending, []byte("\n\n"))
	if end < 0 {
		return len(b), nil
	}
	whole := s.pending[:end+2]
	if _, err := s.ResponseWriter.Write(whole); err != nil {
		s.broken = true
		return 0, err
	}
	s.pending = append(s.pending[:0], s.pending[end+2:]...)
	return len(b), nil
}

func (s *laneStream) Flush() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *laneStream) Unwrap() http.ResponseWriter { return s.ResponseWriter }

// frame writes one lane frame and flushes it. An error is the client gone.
func (s *laneStream) frame(event string, data []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return errors.New("client gone")
	}
	if _, err := fmt.Fprintf(s.ResponseWriter, "event: %s\ndata: %s\n\n", event, data); err != nil {
		s.broken = true
		return err
	}
	if f, ok := s.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
	return nil
}

type laneStatus struct {
	Peer  string `json:"peer"`
	State string `json:"state"`
	Code  string `json:"code,omitempty"`
}

type laneEvent struct {
	Peer     string          `json:"peer"`
	Envelope json.RawMessage `json:"envelope"`
}

func (s *laneStream) status(peer, state, code string) error {
	data, _ := json.Marshal(laneStatus{Peer: peer, State: state, Code: code})
	return s.frame(laneStatusFrame, data)
}

// laneOutcome is how one attempt at a lane's stream ended.
type laneOutcome struct {
	stop    bool   // unavailable or refused: say so, never retry
	state   string // with stop: the state to say
	code    string
	healthy bool // it delivered, or lasted: retry soon
	gone    bool // the request ended (or its client): just return
	// moved: the peer was removed or changed here meanwhile; look it up
	// again at once.
	moved bool
}

// runLane follows one peer's log for the life of the request: retried on a
// drop from the last seq it forwarded, stopped (and said so) when the peer
// can't be followed or refuses this device. A refusal is never retried
// here: the host audits every refused try, and the client rechecks by head
// read alone, at its own slow pace.
func (m *Manager) runLane(ctx context.Context, out *laneStream, spec laneSpec, types string) {
	since := spec.since
	attempt := 0
	said := ""
	say := func(state, code string) bool {
		if state == said {
			return true
		}
		said = state
		return out.status(spec.peer, state, code) == nil
	}
	for ctx.Err() == nil {
		// Taken before the lookup: a Reload landing between the two is
		// still seen by the attempt.
		reload := m.reloads()
		p, ok := m.peer(spec.peer)
		if !ok {
			_ = say(laneUnavailable, "peer_not_found")
			return
		}
		back := m.cameBack(p.ID)
		res := m.followLane(ctx, out, p, reload, spec.peer, types, &since, say)
		if res.gone || ctx.Err() != nil {
			return
		}
		if res.stop {
			_ = say(res.state, res.code)
			return
		}
		// Removed here meanwhile (its connection closed with it): say so,
		// not reconnecting.
		if _, ok := m.peer(spec.peer); res.moved || !ok {
			continue
		}
		if res.healthy {
			attempt = 0
		}
		if !say(laneReconnecting, res.code) {
			return
		}
		delay := time.Duration(rand.Float64() * float64(min(laneBackoffMax, laneBackoffMin<<min(attempt, 20))))
		attempt++
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-back:
			// The device is back: no reason left to wait.
			t.Stop()
		case <-t.C:
		}
	}
}

// followLane is one attempt: open p's stream from *since and forward its
// frames until it ends.
func (m *Manager) followLane(ctx context.Context, out *laneStream, p contracts.Peer, reload <-chan struct{}, name, types string, since *int64, say func(state, code string) bool) laneOutcome {
	// A peer removed from this list (or moved, or re-pinned) is no longer
	// one to follow: its stream ends at the next Reload, and runLane finds
	// it gone, or follows it where it is now.
	outer := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	// ended is how this attempt ended once its context did: the request
	// gone, or the peer changed under it.
	ended := func() laneOutcome {
		if outer.Err() != nil {
			return laneOutcome{gone: true}
		}
		return laneOutcome{moved: true}
	}
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-reload:
				// The next signal first, then the check, for the same reason.
				reload = m.reloads()
				if now, ok := m.peer(p.ID); !ok || now.MeshURL != p.MeshURL || now.Fingerprint != p.Fingerprint {
					cancel()
					return
				}
			}
		}
	}()
	c, err := m.conn(ctx, p)
	if err != nil {
		if ctx.Err() != nil {
			return ended()
		}
		return laneDialFailure(p, err)
	}
	q := url.Values{"types": {types}, "since": {strconv.FormatInt(*since, 10)}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+c.host+"/events?"+q.Encode(), nil)
	if err != nil {
		return laneOutcome{stop: true, state: laneUnavailable, code: "bad_request"}
	}
	req.Header.Set("Accept", "text/event-stream")
	// The relay forward uses: p's pinned transport, and its answer
	// sanitized as every relayed answer is (a redirect is peer_redirect).
	resp, err := c.rt.RoundTrip(req)
	if err != nil {
		if ctx.Err() != nil {
			return ended()
		}
		return laneDialFailure(p, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_ = sanitizePeerResponse(p.Name)(resp)
	if resp.StatusCode != http.StatusOK {
		return laneRefusal(resp)
	}
	if !say(laneLive, "") {
		return laneOutcome{gone: true}
	}
	patterns := strings.Split(types, ",")
	started := time.Now()
	delivered := false
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 64<<10), maxLaneFrame)
	var id int64 = -1
	var data []byte
	for sc.Scan() {
		line := sc.Bytes()
		switch {
		case len(line) == 0:
			if data != nil {
				var head struct {
					Seq  int64               `json:"seq"`
					Type contracts.EventType `json:"type"`
				}
				parsed := json.Unmarshal(data, &head) == nil
				seq := id
				if seq < 0 {
					seq = head.Seq
				}
				// Never forward what this lane already did (a peer that
				// resumes inclusively), nor what the client can't parse,
				// nor a type outside peer_types: a peer that ignores its
				// types filter can't push its whole log down the window's
				// one connection. Skipped ones still move the cursor.
				if seq > *since && parsed && matchesAny(head.Type, patterns) {
					frame, _ := json.Marshal(laneEvent{Peer: name, Envelope: data})
					if out.frame(laneEventFrame, frame) != nil {
						return laneOutcome{gone: true}
					}
					delivered = true
				}
				if seq > *since && parsed {
					*since = seq
				}
			}
			id, data = -1, nil
		case bytes.HasPrefix(line, []byte("id:")):
			if n, err := strconv.ParseInt(strings.TrimSpace(string(line[3:])), 10, 64); err == nil {
				id = n
			}
		case bytes.HasPrefix(line, []byte("data:")):
			d := bytes.TrimPrefix(line[5:], []byte(" "))
			data = append(data[:0:0], d...)
		}
	}
	if ctx.Err() != nil {
		return ended()
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		// Retrying would only meet the same frame again.
		return laneOutcome{stop: true, state: laneUnavailable, code: "frame_too_large"}
	}
	return laneOutcome{code: "stream_ended", healthy: delivered || time.Since(started) >= laneHealthyAfter}
}

func matchesAny(t contracts.EventType, patterns []string) bool {
	for _, p := range patterns {
		if t.MatchesFilter(p) {
			return true
		}
	}
	return false
}

// laneDialFailure is a lane's attempt that couldn't reach p. A peer whose
// key isn't pinned, or that answers with another key, won't get better by
// asking every 30 s: that lane stops, saying why. Anything else (offline,
// no shared network) is retried.
func laneDialFailure(p contracts.Peer, err error) laneOutcome {
	var pin *devicekey.PinError
	var race *meshnet.RaceError
	switch {
	case errors.Is(err, errUnpaired):
		return laneOutcome{stop: true, state: laneUnavailable, code: "peer_" + string(contracts.PeerUnpaired)}
	case errors.As(err, &pin):
		return laneOutcome{stop: true, state: laneUnavailable, code: "peer_pin_mismatch"}
	case errors.As(err, &race) && startedCount(race.Attempts) > 0 && allPinned(race.Attempts):
		return laneOutcome{stop: true, state: laneUnavailable, code: "peer_pin_mismatch"}
	}
	state, _ := dialFailure(p, err)
	return laneOutcome{code: "peer_" + string(state)}
}

// allPinned: every started attempt met a device with another key.
func allPinned(as []meshnet.Attempt) bool {
	for _, a := range as {
		var pin *devicekey.PinError
		if a.Started && !errors.As(a.Err, &pin) {
			return false
		}
	}
	return true
}

// laneRefusal classifies a peer's non-200 answer to a lane's stream, the
// way the UI's bus reads a peer's head (events.ts fetchHead): 404/405, or
// the Mesh Service's 403 not_exposed, is a peer whose mads can't serve it
// (unavailable); any other 403 is the host refusing this device (refused);
// a request the peer judged malformed, or a redirect, can't get better by
// asking again (unavailable); anything else is retried.
func laneRefusal(resp *http.Response) laneOutcome {
	var body struct {
		Code string `json:"code"`
	}
	_ = json.NewDecoder(io.LimitReader(resp.Body, 4<<10)).Decode(&body)
	code := body.Code
	if code == "" {
		code = "status_" + strconv.Itoa(resp.StatusCode)
	}
	switch {
	case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed:
		return laneOutcome{stop: true, state: laneUnavailable, code: code}
	case resp.StatusCode == http.StatusForbidden && body.Code == "not_exposed":
		return laneOutcome{stop: true, state: laneUnavailable, code: code}
	case resp.StatusCode == http.StatusForbidden:
		return laneOutcome{stop: true, state: laneRefused, code: code}
	case resp.StatusCode == http.StatusBadRequest || resp.StatusCode == http.StatusUnprocessableEntity || body.Code == "peer_redirect":
		return laneOutcome{stop: true, state: laneUnavailable, code: code}
	}
	return laneOutcome{code: code}
}
