package notify

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/dataclient"
)

// Notification is one thing to tell the person: what happened to a session.
type Notification struct {
	ID        string    `json:"id"`
	SessionID string    `json:"session_id"`
	Kind      string    `json:"kind"` // done, approval, crashed, pipeline
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	At        time.Time `json:"at"`
}

// Notification kinds.
const (
	KindDone     = "done"
	KindApproval = "approval"
	KindCrashed  = "crashed"
	KindPipeline = "pipeline"
)

// Frame types.
const (
	FrameShow  = "show"
	FrameClear = "clear"
	// FrameSynced follows a stream's catch-up: everything outstanding has
	// been sent, so anything a viewer holds from this host and wasn't sent
	// was cleared while it was away.
	FrameSynced = "synced"
)

// Frame is one line of the notify stream: a show (every field) or a clear
// (type, id and session_id).
type Frame struct {
	Type      string    `json:"type"`
	ID        string    `json:"id"`
	SessionID string    `json:"session_id"`
	Kind      string    `json:"kind,omitempty"`
	Title     string    `json:"title,omitempty"`
	Body      string    `json:"body,omitempty"`
	At        time.Time `json:"at,omitzero"`
	// Host is the name of the device that hosts the session.
	Host string `json:"host,omitempty"`
	// Remote: the session is on another device, which this one views; Host
	// is that device's name here.
	Remote bool `json:"remote,omitempty"`
}

func showFrame(n Notification, host string) Frame {
	return Frame{Type: FrameShow, ID: n.ID, SessionID: n.SessionID, Kind: n.Kind, Title: n.Title, Body: n.Body, At: n.At, Host: host}
}

func clearFrame(n Notification) Frame {
	return Frame{Type: FrameClear, ID: n.ID, SessionID: n.SessionID}
}

// subBuffer is how many frames a subscriber may fall behind before it is
// dropped (and, reconnecting, caught up from what the hub holds).
const subBuffer = 64

// keepaliveEvery is how often an idle stream writes a comment line.
const keepaliveEvery = 30 * time.Second

// Hub is the delivery side: in-memory subscribers keyed by target, and the
// shows each target has not yet been cleared of, so a subscriber that
// connects late is caught up. Nothing is stored.
type Hub struct {
	host string
	// Keepalive overrides keepaliveEvery (tests).
	Keepalive time.Duration

	mu   sync.Mutex
	held map[Target]map[string]Frame // by notification id
	subs map[Target]map[chan Frame]struct{}
	// remote is what this device's streams from the hosts it views have
	// told it, by peer id.
	remote map[string]*remoteHost
}

// remoteHost is one viewed host's notifications this hub holds for Self.
type remoteHost struct {
	ids map[string]bool
	// replay is the ids the host's stream has sent since it (re)connected,
	// until its synced; nil when it is not catching up.
	replay map[string]bool
}

// NewHub returns a hub whose shows say they are from host, this device's
// name ("" when unknown).
func NewHub(host string) *Hub {
	return &Hub{host: host, held: map[Target]map[string]Frame{}, subs: map[Target]map[chan Frame]struct{}{}, remote: map[string]*remoteHost{}}
}

// Show delivers n to the target and holds it until cleared.
func (h *Hub) Show(t Target, n Notification) { h.publish(t, showFrame(n, h.host)) }

// Clear takes n back from the target.
func (h *Hub) Clear(t Target, n Notification) { h.publish(t, clearFrame(n)) }

// RemoteConnected says peer's stream just (re)connected: what it sends up to
// its synced is the host's outstanding notifications, which are not news
// when this device already holds them.
func (h *Hub) RemoteConnected(peer string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.remoteLocked(peer).replay = map[string]bool{}
}

// PublishRemote delivers one frame (a JSON line) of the stream from the host
// peer, a device this one views, to this device's own subscribers, as Self,
// saying it is from host (the peer's name here) and remote. A show is held
// for catch-up until its clear, and is not published again while held (a
// reconnect replays it). The host's synced clears what it held from peer and
// the reconnect didn't replay.
func (h *Hub) PublishRemote(peer, host string, line []byte) {
	var f Frame
	if json.Unmarshal(line, &f) != nil {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	rh := h.remoteLocked(peer)
	switch f.Type {
	case FrameShow:
		if f.ID == "" {
			return
		}
		if rh.replay != nil {
			rh.replay[f.ID] = true
		}
		if rh.ids[f.ID] {
			return
		}
		rh.ids[f.ID] = true
		f.Host, f.Remote = host, true
		h.publishLocked(Self, f)
	case FrameClear:
		if rh.ids[f.ID] {
			h.clearRemoteLocked(rh, f.ID)
		}
	case FrameSynced:
		for id := range rh.ids {
			if rh.replay != nil && !rh.replay[id] {
				h.clearRemoteLocked(rh, id)
			}
		}
		rh.replay = nil
	}
}

// ClearRemote clears everything held from peer: it is no longer viewed.
func (h *Hub) ClearRemote(peer string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	rh := h.remote[peer]
	if rh == nil {
		return
	}
	for id := range rh.ids {
		h.clearRemoteLocked(rh, id)
	}
	delete(h.remote, peer)
}

func (h *Hub) remoteLocked(peer string) *remoteHost {
	rh := h.remote[peer]
	if rh == nil {
		rh = &remoteHost{ids: map[string]bool{}}
		h.remote[peer] = rh
	}
	return rh
}

// clearRemoteLocked clears a remote notification held for Self, as the show
// it was held as says.
func (h *Hub) clearRemoteLocked(rh *remoteHost, id string) {
	delete(rh.ids, id)
	shown := h.held[Self][id]
	h.publishLocked(Self, Frame{Type: FrameClear, ID: id, SessionID: shown.SessionID, Host: shown.Host, Remote: true})
}

func (h *Hub) publish(t Target, f Frame) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.publishLocked(t, f)
}

func (h *Hub) publishLocked(t Target, f Frame) {
	switch f.Type {
	case FrameShow:
		if h.held[t] == nil {
			h.held[t] = map[string]Frame{}
		}
		h.held[t][f.ID] = f
	case FrameClear:
		delete(h.held[t], f.ID)
		if len(h.held[t]) == 0 {
			delete(h.held, t)
		}
	default:
		return
	}
	for ch := range h.subs[t] {
		select {
		case ch <- f:
		default:
			// Too far behind: end its stream; it reconnects and is caught up.
			h.dropLocked(t, ch)
		}
	}
}

func (h *Hub) dropLocked(t Target, ch chan Frame) {
	if _, ok := h.subs[t][ch]; !ok {
		return
	}
	delete(h.subs[t], ch)
	if len(h.subs[t]) == 0 {
		delete(h.subs, t)
	}
	close(ch)
}

// subscribe registers a subscriber for t and returns the shows it is
// owed, taken in the same step so none is missed or doubled.
func (h *Hub) subscribe(t Target) (ch chan Frame, catchUp []Frame, cancel func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	ch = make(chan Frame, subBuffer)
	if h.subs[t] == nil {
		h.subs[t] = map[chan Frame]struct{}{}
	}
	h.subs[t][ch] = struct{}{}
	for _, f := range h.held[t] {
		catchUp = append(catchUp, f)
	}
	slices.SortFunc(catchUp, func(a, b Frame) int { return a.At.Compare(b.At) })
	return ch, catchUp, func() {
		h.mu.Lock()
		h.dropLocked(t, ch)
		h.mu.Unlock()
	}
}

// ServeHTTP is GET /notifications/stream: server-sent events, one JSON
// frame per event. A local caller is this device (Self); a request relayed
// over the mesh is the paired device that made it, and only ever gets that
// device's frames. Each connection starts with a show for every
// notification outstanding for it, then a synced.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	target := Self
	if _, relayed := dataclient.MeshRelay(r.Context()); relayed {
		fp, ok := dataclient.MeshDevice(r.Context())
		if !ok {
			http.Error(w, `{"code":"forbidden","error":"the relayed device is unknown"}`, http.StatusForbidden)
			return
		}
		target = Device(fp)
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, `{"error":"streaming unsupported"}`, http.StatusInternalServerError)
		return
	}
	ch, catchUp, cancel := h.subscribe(target)
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	write := func(f Frame) bool {
		b, err := json.Marshal(f)
		if err != nil {
			return true
		}
		if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	for _, f := range catchUp {
		if !write(f) {
			return
		}
	}
	// Everything outstanding is sent: a viewer drops what it held and wasn't.
	if _, err := fmt.Fprintf(w, "data: {\"type\":%q}\n\n", FrameSynced); err != nil {
		return
	}
	flusher.Flush()
	every := h.Keepalive
	if every <= 0 {
		every = keepaliveEvery
	}
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		select {
		case f, ok := <-ch:
			if !ok || !write(f) {
				return
			}
		case <-tick.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case <-r.Context().Done():
			return
		}
	}
}

// newID is a random notification id.
func newID() string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return "ntf_" + hex.EncodeToString(b[:])
}
