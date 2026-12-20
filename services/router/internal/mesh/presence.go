package mesh

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/presence"
)

// Presence (docs/NOTIFICATIONS-DESIGN.md, "Presence rides the check"): this
// device's own report rides each viewed device's reachability check as one
// request header, and the reports of paired devices, which their hellos to
// this host's Mesh Service carried, are kept here for the notifier. Neither
// may change how a check goes: the prober reads a snapshot with no lock and
// does no I/O for it, and a missing, stale or unreadable report is just no
// header.

// maxRemotePresence bounds the reports kept from paired devices.
const maxRemotePresence = 256

// presenceState is the Manager's presence: this device's own report, and
// the paired devices'.
type presenceState struct {
	// localReport is the app's last PUT /presence; nil before the first.
	localReport atomic.Pointer[localSnap]

	remoteMu      sync.Mutex
	remoteReports map[string]remoteReport // by fingerprint
}

// localSnap is one PUT /presence, as stored. Immutable once published.
type localSnap struct {
	lastInputAt time.Time
	focus       contracts.PresenceFocus // Session "": none
	off         bool
	receivedAt  time.Time
}

type remoteReport struct {
	contracts.PeerPresence
	receivedAt time.Time
}

// viewedKey marks a context as a viewed device's check (check), the only
// probe that carries presence.
type viewedKey struct{}

// LocalPresenceState is this device's own report, as the notifier reads it.
type LocalPresenceState struct {
	LastInputAt time.Time
	// Focus is the session focused in a mads window here (Peer: the device
	// hosting it, by name; empty when this one). Session is empty when none.
	Focus contracts.PresenceFocus
	// Off: notifications are off here, or the app is going away.
	Off        bool
	ReceivedAt time.Time
}

// RemotePresenceState is a paired device's report, as the notifier reads
// it. PeerID and PeerName are empty when no row matches the fingerprint.
type RemotePresenceState struct {
	Fingerprint string
	PeerID      string
	PeerName    string
	Kind        string
	// LastInputAt is zero when the device reported no idle time.
	LastInputAt time.Time
	Focus       string
	ReceivedAt  time.Time
}

// LocalPresence is this device's own report, false when there is none or it
// is older than PeerPresenceTTL.
func (m *Manager) LocalPresence(now time.Time) (LocalPresenceState, bool) {
	s := m.localReport.Load()
	if s == nil || now.Sub(s.receivedAt) > contracts.PeerPresenceTTL {
		return LocalPresenceState{}, false
	}
	return LocalPresenceState{LastInputAt: s.lastInputAt, Focus: s.focus, Off: s.off, ReceivedAt: s.receivedAt}, true
}

// RemotePresence is the live reports of paired devices (none older than
// PeerPresenceTTL), in no particular order.
func (m *Manager) RemotePresence(now time.Time) []RemotePresenceState {
	m.remoteMu.Lock()
	out := make([]RemotePresenceState, 0, len(m.remoteReports))
	for fp, r := range m.remoteReports {
		if now.Sub(r.receivedAt) > contracts.PeerPresenceTTL {
			continue
		}
		out = append(out, RemotePresenceState{Fingerprint: fp, Kind: r.Kind, LastInputAt: r.LastInputAt, Focus: r.Focus, ReceivedAt: r.receivedAt})
	}
	m.remoteMu.Unlock()
	if len(out) == 0 {
		return out
	}
	m.mu.Lock()
	for i := range out {
		for _, p := range m.all {
			if p.Fingerprint == out[i].Fingerprint {
				out[i].PeerID, out[i].PeerName = p.ID, p.Name
				break
			}
		}
	}
	m.mu.Unlock()
	return out
}

// presenceHeader is the X-Mads-Presence value for the check of the device
// named peerName, or "" for none. It reads the local snapshot only: no
// lock, no I/O.
func (m *Manager) presenceHeader(peerName string, now time.Time) string {
	s := m.localReport.Load()
	if s == nil || now.Sub(s.receivedAt) > contracts.PeerPresenceTTL {
		return ""
	}
	p := presence.Presence{Kind: presence.Desktop, HasIdle: true, Idle: int(now.Sub(s.lastInputAt) / time.Second)}
	if s.off {
		p = presence.Presence{Gone: true}
	} else if s.focus.Session != "" && s.focus.Peer == peerName {
		p.Focus = s.focus.Session
	}
	h := presence.Format(p)
	if len(h) > presence.MaxLen {
		return ""
	}
	return h
}

// servePresence is PUT /presence, from this device's own mads app. Local
// only: the Handler refuses a relayed request before it gets here.
func (m *Manager) servePresence(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPut {
		writeError(w, http.StatusMethodNotAllowed, "method_not_allowed", r.Method+" "+r.URL.Path)
		return
	}
	var req contracts.LocalPresence
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, "bad_request", "invalid JSON: "+err.Error())
		return
	}
	now := m.opts.Now()
	s := &localSnap{lastInputAt: now.Add(-time.Duration(max(req.IdleSeconds, 0)) * time.Second), off: req.Off, receivedAt: now}
	if req.Focus != nil && req.Focus.Session != "" {
		s.focus = *req.Focus
	}
	prev := m.localReport.Swap(s)
	if prev != nil && now.Sub(prev.receivedAt) > contracts.PeerPresenceTTL {
		prev = nil // what a host has forgotten is what it was told: nothing
	}
	var oldFocus contracts.PresenceFocus
	var oldOff bool
	if prev != nil {
		oldFocus, oldOff = prev.focus, prev.off
	}
	// A change to what hosts are told goes out now, not at the next check:
	// the old focus's host to clear it, the new one's to hear it; a flip of
	// Off is every host's news.
	switch {
	case oldOff != s.off:
		m.checkAllNow()
	case oldFocus != s.focus:
		m.checkNamedNow(oldFocus.Peer, s.focus.Peer)
	}
	w.WriteHeader(http.StatusNoContent)
}

// checkAllNow checks every viewed device now (checkNow).
func (m *Manager) checkAllNow() {
	m.mu.Lock()
	ids := make([]string, 0, len(m.peers))
	for id := range m.peers {
		ids = append(ids, id)
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.checkNow(id)
	}
}

// checkNamedNow checks the viewed devices with these names now; an empty
// name (this device) is nobody.
func (m *Manager) checkNamedNow(names ...string) {
	m.mu.Lock()
	var ids []string
	for id, st := range m.peers {
		for _, n := range names {
			if n != "" && st.peer.Name == n {
				ids = append(ids, id)
				break
			}
		}
	}
	m.mu.Unlock()
	for _, id := range ids {
		m.checkNow(id)
	}
}

// checkNow is checkSoon without its skip of a device settled connected:
// presence changed, and the check is what carries it. A device unknown or
// held off is skipped. A device is checked this way at most once a second;
// a request inside that second is coalesced into one check when it's up,
// which sends whatever presence is then (the probe reads it when it runs).
func (m *Manager) checkNow(peerID string) {
	now := m.opts.Now()
	m.mu.Lock()
	st, ok := m.peers[peerID]
	if !ok || m.heldOffLocked(st.peer) {
		m.mu.Unlock()
		return
	}
	if wait := time.Second - now.Sub(st.checkedSoon); wait > 0 {
		due := st.checkDue
		st.checkDue = true
		m.mu.Unlock()
		if !due {
			time.AfterFunc(wait, func() { m.checkDueNow(peerID) })
		}
		return
	}
	st.checkedSoon = now
	p := st.peer
	m.mu.Unlock()
	go m.check(m.bgCtx(), p)
}

// checkDueNow is the check checkNow put off.
func (m *Manager) checkDueNow(peerID string) {
	m.mu.Lock()
	st, ok := m.peers[peerID]
	if !ok {
		m.mu.Unlock()
		return
	}
	st.checkDue = false
	if m.heldOffLocked(st.peer) {
		m.mu.Unlock()
		return
	}
	st.checkedSoon = m.opts.Now()
	p := st.peer
	m.mu.Unlock()
	m.check(m.bgCtx(), p)
}

// peerPresence is POST /peers/presence, from this host's Mesh Service: a
// paired device's report, as its hellos carried it. Local only (a relayed
// request never reaches /peers). Gone drops the device's report; any other
// replaces it, and is forgotten PeerPresenceTTL after the last.
func (m *Manager) peerPresence(w http.ResponseWriter, r *http.Request) {
	var req contracts.PeerPresence
	if err := json.NewDecoder(io.LimitReader(r.Body, 4<<10)).Decode(&req); err != nil || req.Fingerprint == "" {
		writeError(w, http.StatusBadRequest, "bad_request", "a fingerprint is required")
		return
	}
	now := m.opts.Now()
	m.remoteMu.Lock()
	defer m.remoteMu.Unlock()
	for fp, e := range m.remoteReports {
		if now.Sub(e.receivedAt) > contracts.PeerPresenceTTL {
			delete(m.remoteReports, fp)
		}
	}
	if req.Gone {
		delete(m.remoteReports, req.Fingerprint)
	} else if _, known := m.remoteReports[req.Fingerprint]; known || len(m.remoteReports) < maxRemotePresence {
		if m.remoteReports == nil {
			m.remoteReports = map[string]remoteReport{}
		}
		m.remoteReports[req.Fingerprint] = remoteReport{PeerPresence: req, receivedAt: now}
	}
	w.WriteHeader(http.StatusNoContent)
}

// viewedCtx marks ctx as a viewed device's check.
func viewedCtx(ctx context.Context) context.Context {
	return context.WithValue(ctx, viewedKey{}, true)
}
