package mesh

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"math/rand/v2"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// --- Viewing a device's notifications -----------------------------------------
//
// Each device tells the ones that view it about its own sessions over its
// GET /notifications/stream (docs/NOTIFICATIONS-DESIGN.md, "Delivery"). For
// every device this node views, one background follower holds that stream
// open over the peer's pinned connection and hands its frames to the sink
// (the Router's notification hub), which shows them to this device's own
// app. Idle, a follower is one open stream and nothing else: no timers, no
// polling.
//
// A follower is retried on a drop like a lane (the same backoff, woken when
// its device comes back); a refusal or a peer that can't serve the stream
// parks it until the device is next seen coming back, since the host audits
// every refused try. A device that stops being viewed, or is moved or
// re-pinned, ends its follower at the next Reload.

// NotificationSink is where a viewed device's notification frames go. The
// Router's notify.Hub is one; it holds what it has shown per peer.
type NotificationSink interface {
	// RemoteConnected says peer's stream just (re)opened: its replay up to
	// the host's synced is the host's outstanding set.
	RemoteConnected(peer string)
	// PublishRemote is one JSON frame of peer's stream; host is peer's name
	// here, not whatever the host calls itself.
	PublishRemote(peer, host string, frame []byte)
	// ClearRemote takes back everything shown from peer: it isn't viewed.
	ClearRemote(peer string)
}

// maxNoteFrame bounds one line of a peer's notification stream.
const maxNoteFrame = 1 << 20

// activeNoteFollowers counts running follower goroutines: a test's leak
// check.
var activeNoteFollowers atomic.Int64

// noteFollower is a running follower, and the pin it was started for.
type noteFollower struct {
	cancel  context.CancelFunc
	meshURL string
	fp      string
}

// syncNoteFollowersLocked starts a follower for each viewed device that has
// none, and stops those of devices no longer viewed or now elsewhere. m.mu
// must be held.
func (m *Manager) syncNoteFollowersLocked() {
	sink := m.opts.Notifications
	if sink == nil {
		return
	}
	for id, nf := range m.noteFollowers {
		st, ok := m.peers[id]
		if !ok || st.peer.MeshURL != nf.meshURL || st.peer.Fingerprint != nf.fp {
			nf.cancel()
			delete(m.noteFollowers, id)
		}
	}
	for id, st := range m.peers {
		if _, ok := m.noteFollowers[id]; ok {
			continue
		}
		if m.noteFollowers == nil {
			m.noteFollowers = map[string]*noteFollower{}
		}
		// bgCtx, inline: m.mu is held.
		parent := context.Background()
		if m.runCtx != nil {
			parent = m.runCtx
		}
		ctx, cancel := context.WithCancel(parent)
		m.noteFollowers[id] = &noteFollower{cancel: cancel, meshURL: st.peer.MeshURL, fp: st.peer.Fingerprint}
		activeNoteFollowers.Add(1)
		go m.runNoteFollower(ctx, id, sink)
	}
}

// stopNoteFollowers ends every follower.
func (m *Manager) stopNoteFollowers() {
	m.mu.Lock()
	defer m.mu.Unlock()
	for id, nf := range m.noteFollowers {
		nf.cancel()
		delete(m.noteFollowers, id)
	}
}

// runNoteFollower follows one viewed device's stream until ctx ends. Its
// last act, when the device is no longer viewed, is to clear what it showed.
func (m *Manager) runNoteFollower(ctx context.Context, id string, sink NotificationSink) {
	defer activeNoteFollowers.Add(-1)
	defer func() {
		if _, ok := m.peer(id); !ok {
			sink.ClearRemote(id)
		}
	}()
	attempt := 0
	for ctx.Err() == nil {
		p, ok := m.peer(id)
		if !ok {
			return
		}
		back := m.cameBack(p.ID)
		m.mu.Lock()
		heldOff := m.heldOffLocked(p)
		m.mu.Unlock()
		res := laneOutcome{code: "held_off"}
		if !heldOff {
			res = m.followNotes(ctx, p, sink)
		}
		if ctx.Err() != nil {
			return
		}
		if res.stop {
			select {
			case <-ctx.Done():
				return
			case <-back:
			}
			continue
		}
		if res.healthy {
			attempt = 0
		}
		delay := time.Duration(rand.Float64() * float64(min(laneBackoffMax, laneBackoffMin<<min(attempt, 20))))
		attempt++
		t := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			t.Stop()
			return
		case <-back:
			t.Stop()
		case <-t.C:
		}
	}
}

// followNotes is one attempt: open p's notification stream and pass its
// frames on until it ends.
func (m *Manager) followNotes(ctx context.Context, p contracts.Peer, sink NotificationSink) laneOutcome {
	c, err := m.conn(ctx, p)
	if err != nil {
		return laneDialFailure(p, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://"+c.host+"/notifications/stream", nil)
	if err != nil {
		return laneOutcome{stop: true, state: laneUnavailable, code: "bad_request"}
	}
	req.Header.Set("Accept", "text/event-stream")
	// Not c.client, which gives up after 10 s: this is held open. The pinned
	// transport the relay forwards over, and its answer sanitized the same.
	resp, err := c.rt.RoundTrip(req)
	if err != nil {
		return laneDialFailure(p, err)
	}
	defer func() { _ = resp.Body.Close() }()
	_ = sanitizePeerResponse(p.Name)(resp)
	if resp.StatusCode != http.StatusOK {
		return laneRefusal(resp)
	}
	sink.RemoteConnected(p.ID)
	started := time.Now()
	delivered := false
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 0, 4<<10), maxNoteFrame)
	var data []byte
	for sc.Scan() {
		line := sc.Bytes()
		switch {
		case len(line) == 0:
			if data != nil {
				// Named at the frame: a rename doesn't restart the stream.
				name := p.Name
				if now, ok := m.peer(p.ID); ok {
					name = now.Name
				}
				sink.PublishRemote(p.ID, name, data)
				delivered = true
			}
			data = nil
		case bytes.HasPrefix(line, []byte("data:")):
			data = append(data[:0:0], bytes.TrimPrefix(line[5:], []byte(" "))...)
		}
	}
	if errors.Is(sc.Err(), bufio.ErrTooLong) {
		// Retrying would only meet the same frame again.
		return laneOutcome{stop: true, state: laneUnavailable, code: "frame_too_large"}
	}
	return laneOutcome{code: "stream_ended", healthy: delivered || time.Since(started) >= laneHealthyAfter}
}
