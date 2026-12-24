package notify

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/services/router/internal/mesh"
)

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// fakeData is the Data Service as the notifier reads it: sessions, config,
// and a log with a head and a live stream.
type fakeData struct {
	mu       sync.Mutex
	sessions map[string]contracts.Session
	cfg      contracts.Config
	log      []contracts.Envelope
	streams  []chan contracts.Envelope
	closed   map[chan contracts.Envelope]bool
	sinces   []int64
	headErr  error
}

func newFakeData() *fakeData {
	return &fakeData{sessions: map[string]contracts.Session{}, cfg: contracts.DefaultConfig()}
}

func (d *fakeData) EventsHead(context.Context) (int64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.headErr != nil {
		return 0, d.headErr
	}
	if len(d.log) == 0 {
		return 0, nil
	}
	return d.log[len(d.log)-1].Seq, nil
}

// closeStream ends a stream, as the client does when its ctx is done or the
// Data Service goes away.
func (d *fakeData) closeStream(ch chan contracts.Envelope) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed == nil {
		d.closed = map[chan contracts.Envelope]bool{}
	}
	if !d.closed[ch] {
		d.closed[ch] = true
		close(ch)
	}
}

func (d *fakeData) Stream(ctx context.Context, since int64, _ string, _ []string) (<-chan contracts.Envelope, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	ch := make(chan contracts.Envelope, 16)
	for _, e := range d.log {
		if e.Seq > since {
			ch <- e
		}
	}
	d.streams = append(d.streams, ch)
	d.sinces = append(d.sinces, since)
	go func() {
		<-ctx.Done()
		d.closeStream(ch)
	}()
	return ch, nil
}

func (d *fakeData) Session(_ context.Context, id string) (contracts.Session, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s, ok := d.sessions[id]
	if !ok {
		return contracts.Session{}, errors.New("not found")
	}
	return s, nil
}

func (d *fakeData) Config(context.Context) (contracts.Config, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cfg, nil
}

// emit appends to the log and to every open stream.
func (d *fakeData) emit(e contracts.Envelope) {
	d.mu.Lock()
	defer d.mu.Unlock()
	e.Seq = int64(len(d.log) + 1)
	d.log = append(d.log, e)
	for _, ch := range d.streams {
		if !d.closed[ch] {
			ch <- e
		}
	}
}

func (d *fakeData) streamCount() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return len(d.streams)
}

type fakePresence struct {
	mu     sync.Mutex
	local  *mesh.LocalPresenceState
	remote []mesh.RemotePresenceState
}

func (p *fakePresence) LocalPresence(time.Time) (mesh.LocalPresenceState, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.local == nil {
		return mesh.LocalPresenceState{}, false
	}
	return *p.local, true
}

func (p *fakePresence) RemotePresence(time.Time) []mesh.RemotePresenceState {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]mesh.RemotePresenceState(nil), p.remote...)
}

func (p *fakePresence) set(l *mesh.LocalPresenceState, r ...mesh.RemotePresenceState) {
	p.mu.Lock()
	p.local, p.remote = l, r
	p.mu.Unlock()
}

type rig struct {
	n     *Notifier
	hub   *Hub
	data  *fakeData
	pres  *fakePresence
	clock *fakeClock
	self  chan Frame
}

const (
	sess = "ses_1"
	// The Router has been up long enough for crashes to count.
	upFor = 10 * time.Minute
)

func newRig(t *testing.T) *rig {
	t.Helper()
	clock := &fakeClock{t: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	r := &rig{hub: NewHub("mac"), data: newFakeData(), pres: &fakePresence{}, clock: clock}
	r.data.sessions[sess] = contracts.Session{ID: sess, Name: "Fix the login"}
	r.n = New(Options{Data: r.data, Presence: r.pres, Hub: r.hub, StartedAt: clock.Now().Add(-upFor), Now: clock.Now})
	r.pres.set(&mesh.LocalPresenceState{LastInputAt: clock.Now()})
	var cancel func()
	r.self, _, cancel = r.hub.subscribe(Self)
	t.Cleanup(cancel)
	return r
}

func ev(typ contracts.EventType, session string, payload string) contracts.Envelope {
	e := contracts.Envelope{Type: typ, SessionID: session}
	if payload != "" {
		e.Payload = json.RawMessage(payload)
	}
	return e
}

func (r *rig) send(e contracts.Envelope) { r.n.handle(context.Background(), e) }
func (r *rig) tick()                     { r.n.tick(context.Background()) }

func (r *rig) setWorking(working bool) {
	s := r.data.sessions[sess]
	st := contracts.AgentIdle
	if working {
		st = contracts.AgentWorking
	}
	s.AgentState = &contracts.AgentState{State: st}
	r.data.sessions[sess] = s
}

// drain is the frames waiting for Self.
func (r *rig) drain() []Frame {
	var out []Frame
	for {
		select {
		case f := <-r.self:
			out = append(out, f)
		default:
			return out
		}
	}
}

func (r *rig) wantOne(t *testing.T, typ, kind, body string) Frame {
	t.Helper()
	fs := r.drain()
	if len(fs) != 1 {
		t.Fatalf("frames = %+v, want one %s %q", fs, typ, body)
	}
	f := fs[0]
	if f.Type != typ || f.Kind != kind || f.Body != body {
		t.Fatalf("frame = %+v, want %s %s %q", f, typ, kind, body)
	}
	return f
}

func (r *rig) wantNone(t *testing.T) {
	t.Helper()
	if fs := r.drain(); len(fs) != 0 {
		t.Fatalf("frames = %+v, want none", fs)
	}
}

func TestTurnEnded(t *testing.T) {
	for origin, notifies := range map[string]bool{"user": true, "": true, "link": false, "signal": false, "inbound": false, "digest": false} {
		r := newRig(t)
		payload := `{"delta":"x"}`
		if origin != "" {
			payload = `{"delta":"x","origin":"` + origin + `"}`
		}
		r.send(ev(contracts.TurnEnded, sess, payload))
		if !notifies {
			r.wantNone(t)
			continue
		}
		f := r.wantOne(t, FrameShow, KindDone, "Done · your turn")
		if f.Title != "Fix the login" || f.SessionID != sess || f.Host != "mac" || f.ID == "" || f.At.IsZero() {
			t.Errorf("origin %q: frame = %+v", origin, f)
		}
	}
}

func TestPermissions(t *testing.T) {
	r := newRig(t)
	r.send(ev(contracts.SessionPermissionRequested, sess, `{"request_id":"r1","tool":"Bash"}`))
	shown := r.wantOne(t, FrameShow, KindApproval, "Needs approval · Bash")

	r.send(ev(contracts.SessionPermissionResolved, sess, `{"request_id":"other","status":"allowed"}`))
	r.wantNone(t)

	r.send(ev(contracts.SessionPermissionResolved, sess, `{"request_id":"r1","status":"allowed"}`))
	f := r.wantOne(t, FrameClear, "", "")
	if f.ID != shown.ID || f.SessionID != sess {
		t.Errorf("clear = %+v, want id %s", f, shown.ID)
	}
	// Nothing outstanding any more: a second resolve is nothing.
	r.send(ev(contracts.SessionPermissionResolved, sess, `{"request_id":"r1","status":"allowed"}`))
	r.wantNone(t)
}

func TestResolveDoesNotClearADoneNotification(t *testing.T) {
	r := newRig(t)
	r.send(ev(contracts.TurnEnded, sess, `{"origin":"user"}`))
	r.drain()
	r.send(ev(contracts.SessionPermissionResolved, sess, `{"request_id":"r1"}`))
	r.wantNone(t)
}

func TestPipelines(t *testing.T) {
	r := newRig(t)
	r.send(ev(contracts.PipelineCompleted, sess, `{"run_id":"run_1"}`))
	r.wantOne(t, FrameShow, KindPipeline, "Pipeline finished")
	r.send(ev(contracts.PipelineFailed, sess, `{"run_id":"run_1","reason":"engine exited"}`))
	// Replaces the finished one: a clear, then the new show.
	fs := r.drain()
	if len(fs) != 2 || fs[0].Type != FrameClear || fs[1].Type != FrameShow || fs[1].Body != "Pipeline failed" {
		t.Fatalf("frames = %+v", fs)
	}

	r = newRig(t)
	r.send(ev(contracts.PipelineFailed, sess, `{"run_id":"run_1","reason":"lost"}`))
	r.send(ev(contracts.PipelineCancelled, sess, `{"run_id":"run_1"}`))
	r.wantNone(t)
}

func TestOneOutstandingPerSession(t *testing.T) {
	r := newRig(t)
	r.data.sessions["ses_2"] = contracts.Session{ID: "ses_2", Name: "Other"}
	r.send(ev(contracts.TurnEnded, sess, `{}`))
	first := r.wantOne(t, FrameShow, KindDone, "Done · your turn")
	r.send(ev(contracts.TurnEnded, "ses_2", `{}`))
	r.wantOne(t, FrameShow, KindDone, "Done · your turn") // another session: no replacement

	r.send(ev(contracts.SessionPermissionRequested, sess, `{"request_id":"r1","tool":"Edit"}`))
	fs := r.drain()
	if len(fs) != 2 || fs[0].Type != FrameClear || fs[0].ID != first.ID || fs[1].Type != FrameShow || fs[1].ID == first.ID {
		t.Fatalf("frames = %+v, want clear of %s then a new show", fs, first.ID)
	}
}

func TestNotificationsOffInConfig(t *testing.T) {
	r := newRig(t)
	off := false
	r.data.cfg.NotificationsEnabled = &off
	r.send(ev(contracts.TurnEnded, sess, `{}`))
	r.wantNone(t)
}

func TestFocusedSessionDoesNotNotify(t *testing.T) {
	r := newRig(t)
	r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now(), Focus: contracts.PresenceFocus{Session: sess}})
	r.send(ev(contracts.TurnEnded, sess, `{}`))
	r.wantNone(t)
	// A session on another device with the same id is not this one's focus.
	r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now(), Focus: contracts.PresenceFocus{Peer: "spark", Session: sess}})
	r.send(ev(contracts.TurnEnded, sess, `{}`))
	r.wantOne(t, FrameShow, KindDone, "Done · your turn")
}

func TestStartupWithNoPresenceNotifiesSelf(t *testing.T) {
	r := newRig(t)
	r.n.opts.StartedAt = r.clock.Now().Add(-5 * time.Second)
	r.pres.set(nil)
	r.send(ev(contracts.TurnEnded, sess, `{}`))
	r.wantOne(t, FrameShow, KindDone, "Done · your turn")
}

func TestRemoteTargetsOnlyGetTheirFrames(t *testing.T) {
	r := newRig(t)
	r.pres.set(nil,
		mesh.RemotePresenceState{Fingerprint: "fp-mac", Kind: "desktop", LastInputAt: r.clock.Now()},
		mesh.RemotePresenceState{Fingerprint: "fp-old", Kind: "desktop", LastInputAt: r.clock.Now().Add(-time.Hour)})
	mac, _, cancel := r.hub.subscribe(Device("fp-mac"))
	defer cancel()
	r.send(ev(contracts.TurnEnded, sess, `{}`))
	r.wantNone(t)
	if len(mac) != 1 {
		t.Fatalf("mac frames = %d, want 1", len(mac))
	}
}

func TestCrash(t *testing.T) {
	crash := ev(contracts.SessionCrashed, sess, `{"reason":"exit 1"}`)

	t.Run("lone mid-turn crash after two minutes notifies, after ten seconds", func(t *testing.T) {
		r := newRig(t)
		r.setWorking(true)
		r.send(crash)
		r.wantNone(t)
		r.clock.advance(9 * time.Second)
		r.tick()
		r.wantNone(t)
		r.clock.advance(time.Second)
		r.tick()
		f := r.wantOne(t, FrameShow, KindCrashed, "Crashed")
		if f.Title != "Fix the login" {
			t.Errorf("title = %q", f.Title)
		}
		r.clock.advance(time.Minute)
		r.tick()
		r.wantNone(t)
	})
	t.Run("router up under two minutes", func(t *testing.T) {
		r := newRig(t)
		r.n.opts.StartedAt = r.clock.Now().Add(-119 * time.Second)
		r.setWorking(true)
		r.send(crash)
		r.clock.advance(time.Minute)
		r.tick()
		r.wantNone(t)
	})
	t.Run("idle at the crash", func(t *testing.T) {
		r := newRig(t)
		r.setWorking(false)
		r.send(crash)
		r.clock.advance(time.Minute)
		r.tick()
		r.wantNone(t)
	})
	t.Run("no agent state at all", func(t *testing.T) {
		r := newRig(t)
		r.send(crash)
		r.clock.advance(time.Minute)
		r.tick()
		r.wantNone(t)
	})
	t.Run("a second crash within ten seconds cancels both", func(t *testing.T) {
		r := newRig(t)
		r.data.sessions["ses_2"] = contracts.Session{ID: "ses_2", Name: "Other", AgentState: &contracts.AgentState{State: contracts.AgentWorking}}
		r.setWorking(true)
		r.send(crash)
		r.clock.advance(5 * time.Second)
		r.send(ev(contracts.SessionCrashed, "ses_2", `{}`))
		r.clock.advance(time.Minute)
		r.tick()
		r.wantNone(t)
	})
	t.Run("a second crash of an idle session still cancels", func(t *testing.T) {
		r := newRig(t)
		r.data.sessions["ses_2"] = contracts.Session{ID: "ses_2", Name: "Other"}
		r.setWorking(true)
		r.send(crash)
		r.clock.advance(5 * time.Second)
		r.send(ev(contracts.SessionCrashed, "ses_2", `{}`))
		r.clock.advance(time.Minute)
		r.tick()
		r.wantNone(t)
	})
	t.Run("a pipeline failure just after cancels", func(t *testing.T) {
		r := newRig(t)
		r.setWorking(true)
		r.send(crash)
		r.clock.advance(4 * time.Second)
		r.send(ev(contracts.PipelineFailed, "ses_2", `{"reason":"engine exited"}`))
		r.clock.advance(time.Minute)
		r.tick()
		r.wantNone(t)
	})
	t.Run("a pipeline failure just before cancels", func(t *testing.T) {
		r := newRig(t)
		r.setWorking(true)
		r.send(ev(contracts.PipelineFailed, "ses_2", `{"reason":"engine exited"}`))
		r.clock.advance(4 * time.Second)
		r.send(crash)
		r.clock.advance(time.Minute)
		r.tick()
		r.wantNone(t)
	})
	t.Run("a lost pipeline run is not a death", func(t *testing.T) {
		r := newRig(t)
		r.setWorking(true)
		r.send(ev(contracts.PipelineFailed, "ses_2", `{"reason":"lost"}`))
		r.send(crash)
		r.clock.advance(10 * time.Second)
		r.tick()
		r.wantOne(t, FrameShow, KindCrashed, "Crashed")
	})
	t.Run("crashes more than ten seconds apart are each alone", func(t *testing.T) {
		r := newRig(t)
		r.data.sessions["ses_2"] = contracts.Session{ID: "ses_2", Name: "Other", AgentState: &contracts.AgentState{State: contracts.AgentWorking}}
		r.setWorking(true)
		r.send(crash)
		r.clock.advance(10 * time.Second)
		r.tick()
		r.wantOne(t, FrameShow, KindCrashed, "Crashed")
		r.send(ev(contracts.SessionCrashed, "ses_2", `{}`))
		r.clock.advance(10 * time.Second)
		r.tick()
		r.wantOne(t, FrameShow, KindCrashed, "Crashed")
	})
}

func TestSeenClears(t *testing.T) {
	t.Run("local focus after the notification", func(t *testing.T) {
		r := newRig(t)
		r.send(ev(contracts.TurnEnded, sess, `{}`))
		shown := r.wantOne(t, FrameShow, KindDone, "Done · your turn")
		r.tick()
		r.wantNone(t)

		r.clock.advance(5 * time.Second)
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now(), Focus: contracts.PresenceFocus{Session: sess}})
		r.tick()
		if f := r.wantOne(t, FrameClear, "", ""); f.ID != shown.ID {
			t.Errorf("cleared %s, want %s", f.ID, shown.ID)
		}
		r.tick()
		r.wantNone(t)
	})
	t.Run("local input from before the notification doesn't count", func(t *testing.T) {
		r := newRig(t)
		old := r.clock.Now().Add(-time.Hour)
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: old})
		r.send(ev(contracts.TurnEnded, sess, `{}`))
		r.wantOne(t, FrameShow, KindDone, "Done · your turn") // idle: it waits
		r.clock.advance(5 * time.Second)
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: old, Focus: contracts.PresenceFocus{Session: sess}})
		r.tick()
		r.wantNone(t)
	})
	t.Run("another session focused doesn't clear", func(t *testing.T) {
		r := newRig(t)
		r.send(ev(contracts.TurnEnded, sess, `{}`))
		r.drain()
		r.clock.advance(time.Second)
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now(), Focus: contracts.PresenceFocus{Session: "ses_2"}})
		r.tick()
		r.wantNone(t)
	})
	t.Run("local focus on a peer's session of the same id doesn't clear", func(t *testing.T) {
		r := newRig(t)
		r.send(ev(contracts.TurnEnded, sess, `{}`))
		r.drain()
		r.clock.advance(time.Second)
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now(), Focus: contracts.PresenceFocus{Peer: "spark", Session: sess}})
		r.tick()
		r.wantNone(t)
	})
	t.Run("local off doesn't clear", func(t *testing.T) {
		r := newRig(t)
		r.send(ev(contracts.TurnEnded, sess, `{}`))
		r.drain()
		r.clock.advance(time.Second)
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now(), Off: true, Focus: contracts.PresenceFocus{Session: sess}})
		r.tick()
		r.wantNone(t)
	})
	t.Run("a remote desktop's focus clears every copy", func(t *testing.T) {
		r := newRig(t)
		mac, _, cancel := r.hub.subscribe(Device("fp-mac"))
		defer cancel()
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now()},
			mesh.RemotePresenceState{Fingerprint: "fp-mac", Kind: "desktop", LastInputAt: r.clock.Now()})
		r.send(ev(contracts.TurnEnded, sess, `{}`))
		r.drain()
		if len(mac) != 1 {
			t.Fatalf("mac frames = %d, want 1", len(mac))
		}
		<-mac
		r.clock.advance(5 * time.Second)
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now().Add(-5 * time.Second)},
			mesh.RemotePresenceState{Fingerprint: "fp-mac", Kind: "desktop", LastInputAt: r.clock.Now(), Focus: sess})
		r.tick()
		r.wantOne(t, FrameClear, "", "")
		if f := <-mac; f.Type != FrameClear {
			t.Errorf("mac got %+v, want a clear", f)
		}
	})
	t.Run("a remote's input from before doesn't count", func(t *testing.T) {
		r := newRig(t)
		mac, _, cancel := r.hub.subscribe(Device("fp-mac"))
		defer cancel()
		old := r.clock.Now().Add(-time.Hour)
		r.pres.set(nil, mesh.RemotePresenceState{Fingerprint: "fp-mac", Kind: "desktop", LastInputAt: old})
		r.send(ev(contracts.TurnEnded, sess, `{}`))
		r.clock.advance(time.Second)
		r.pres.set(nil, mesh.RemotePresenceState{Fingerprint: "fp-mac", Kind: "desktop", LastInputAt: old, Focus: sess})
		r.tick()
		if len(mac) != 1 {
			t.Fatalf("mac frames = %d, want only the show", len(mac))
		}
	})
	t.Run("a phone in the foreground on it clears", func(t *testing.T) {
		r := newRig(t)
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now().Add(-time.Hour)})
		r.send(ev(contracts.TurnEnded, sess, `{}`))
		r.drain()
		r.clock.advance(time.Second)
		r.pres.set(&mesh.LocalPresenceState{LastInputAt: r.clock.Now().Add(-time.Hour)},
			mesh.RemotePresenceState{Fingerprint: "fp-phone", Kind: "phone", Focus: sess})
		r.tick()
		r.wantOne(t, FrameClear, "", "")
	})
}

func TestTickIdlesWithNothingOutstanding(t *testing.T) {
	r := newRig(t)
	if d := r.n.tick(context.Background()); d != 0 {
		t.Errorf("tick with nothing outstanding wants %s, want none", d)
	}
	r.send(ev(contracts.TurnEnded, sess, `{}`))
	if d := r.n.tick(context.Background()); d != seenEvery {
		t.Errorf("tick with one outstanding wants %s, want %s", d, seenEvery)
	}
	r.setWorking(true)
	r.n.mu.Lock()
	r.n.out = map[string]*outstanding{}
	r.n.mu.Unlock()
	r.send(ev(contracts.SessionCrashed, sess, `{}`))
	if d := r.n.tick(context.Background()); d != crashWindow {
		t.Errorf("tick with a held crash wants %s, want %s", d, crashWindow)
	}
}

// Run follows the log from its head: what was logged before it started is
// never delivered, what comes after is; and it resubscribes from the last
// seq when the stream ends.
func TestRunFollowsFromHead(t *testing.T) {
	r := newRig(t)
	r.data.emit(ev(contracts.TurnEnded, sess, `{"origin":"user"}`)) // before start
	r.data.emit(ev(contracts.TurnEnded, sess, `{"origin":"user"}`))

	// The real clock here: Run's timers are real.
	n := New(Options{Data: r.data, Presence: r.pres, Hub: r.hub, StartedAt: time.Now().Add(-time.Hour)})
	r.pres.set(&mesh.LocalPresenceState{LastInputAt: time.Now()})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { n.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()

	waitFor(t, func() bool { return r.data.streamCount() == 1 })
	r.data.mu.Lock()
	since := r.data.sinces[0]
	r.data.mu.Unlock()
	if since != 2 {
		t.Fatalf("subscribed from seq %d, want the head, 2", since)
	}
	r.wantNone(t)

	r.data.emit(ev(contracts.TurnEnded, sess, `{"origin":"user"}`))
	waitFor(t, func() bool { return len(r.self) == 1 })
	r.wantOne(t, FrameShow, KindDone, "Done · your turn")

	// The stream ends (the Data Service restarted): resubscribe from seq 3,
	// missing nothing and replaying nothing.
	r.data.mu.Lock()
	first := r.data.streams[0]
	r.data.mu.Unlock()
	r.data.closeStream(first)
	waitFor(t, func() bool { return r.data.streamCount() == 2 })
	r.data.mu.Lock()
	since = r.data.sinces[1]
	r.data.mu.Unlock()
	if since != 3 {
		t.Fatalf("resubscribed from seq %d, want 3", since)
	}
	r.wantNone(t)
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// sse reads a stream's data frames.
type sse struct {
	resp *http.Response
	sc   *bufio.Scanner
}

func openStream(t *testing.T, url string) *sse {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("stream = %d %q", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	return &sse{resp: resp, sc: bufio.NewScanner(resp.Body)}
}

// next is the next data frame, skipping comments.
func (s *sse) next(t *testing.T) Frame {
	t.Helper()
	for s.sc.Scan() {
		line := s.sc.Text()
		if rest, ok := strings.CutPrefix(line, "data: "); ok {
			var f Frame
			if err := json.Unmarshal([]byte(rest), &f); err != nil {
				t.Fatal(err)
			}
			return f
		}
	}
	t.Fatalf("stream ended: %v", s.sc.Err())
	return Frame{}
}

// relayedAs serves h as a request the Mesh Service relayed for fp (fp ""
// is a local caller; "?" a relayed one with no device).
func relayedAs(h http.Handler, fp string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch fp {
		case "":
		case "?":
			r = r.WithContext(dataclient.WithMeshRelay(r.Context(), "mac"))
		default:
			r = r.WithContext(dataclient.WithMeshDevice(dataclient.WithMeshRelay(r.Context(), "mac"), fp))
		}
		h.ServeHTTP(w, r)
	})
}

func TestStream(t *testing.T) {
	hub := NewHub("mac")
	hub.Keepalive = 20 * time.Millisecond
	note := func(id string) Notification {
		return Notification{ID: id, SessionID: "s_" + id, Kind: KindDone, Title: "T" + id, Body: "Done · your turn", At: time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)}
	}
	// Outstanding before anyone connects: caught up on connect.
	hub.Show(Self, note("a"))
	hub.Show(Device("fp-1"), note("b"))
	hub.Show(Device("fp-2"), note("c"))

	local := httptest.NewServer(relayedAs(hub, ""))
	t.Cleanup(local.Close)
	one := httptest.NewServer(relayedAs(hub, "fp-1"))
	t.Cleanup(one.Close)

	self := openStream(t, local.URL)
	if f := self.next(t); f.Type != FrameShow || f.ID != "a" || f.Host != "mac" || f.Title != "Ta" {
		t.Fatalf("self catch-up = %+v", f)
	}
	if f := self.next(t); f.Type != FrameSynced {
		t.Fatalf("after the self catch-up = %+v", f)
	}
	rel := openStream(t, one.URL)
	if f := rel.next(t); f.Type != FrameShow || f.ID != "b" {
		t.Fatalf("relayed catch-up = %+v", f)
	}
	if f := rel.next(t); f.Type != FrameSynced {
		t.Fatalf("after the relayed catch-up = %+v", f)
	}

	// Live frames go to their own target only; the keepalive comments
	// don't disturb reading.
	hub.Show(Device("fp-2"), note("d"))
	hub.Show(Self, note("e"))
	hub.Show(Device("fp-1"), note("f"))
	hub.Clear(Device("fp-1"), note("b"))
	hub.Clear(Self, note("a"))
	if f := self.next(t); f.ID != "e" || f.Type != FrameShow {
		t.Fatalf("self next = %+v", f)
	}
	if f := self.next(t); f.ID != "a" || f.Type != FrameClear || f.SessionID != "s_a" {
		t.Fatalf("self clear = %+v", f)
	}
	if f := rel.next(t); f.ID != "f" || f.Type != FrameShow {
		t.Fatalf("relayed next = %+v", f)
	}
	if f := rel.next(t); f.ID != "b" || f.Type != FrameClear {
		t.Fatalf("relayed clear = %+v", f)
	}

	// A new connection after the clears is caught up on what's left only.
	again := openStream(t, local.URL)
	if f := again.next(t); f.ID != "e" {
		t.Fatalf("catch-up after clear = %+v", f)
	}
}

func TestStreamKeepalive(t *testing.T) {
	hub := NewHub("mac")
	hub.Keepalive = 10 * time.Millisecond
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	s := openStream(t, srv.URL)
	for s.sc.Scan() {
		if strings.HasPrefix(s.sc.Text(), ": keepalive") {
			return
		}
	}
	t.Fatal("no keepalive")
}

func TestStreamRelayedWithoutADeviceIsRefused(t *testing.T) {
	hub := NewHub("mac")
	srv := httptest.NewServer(relayedAs(hub, "?"))
	t.Cleanup(srv.Close)
	resp, err := http.Get(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusForbidden {
		t.Errorf("status = %d, want 403", resp.StatusCode)
	}
}

// What the viewer side injects from another host goes to this device's own
// subscribers, saying which host it came from, and is held until cleared.
func TestPublishRemote(t *testing.T) {
	hub := NewHub("mac")
	srv := httptest.NewServer(relayedAs(hub, ""))
	t.Cleanup(srv.Close)
	other := httptest.NewServer(relayedAs(hub, "fp-1"))
	t.Cleanup(other.Close)

	s := openStream(t, srv.URL)
	if f := s.next(t); f.Type != FrameSynced {
		t.Fatalf("empty catch-up = %+v", f)
	}
	o := openStream(t, other.URL)
	_ = o
	hub.PublishRemote("p1", "spark", []byte(`{"type":"show","id":"x","session_id":"s","kind":"approval","title":"T","body":"Needs approval · Bash","host":"ignored","remote":false}`))
	if f := s.next(t); f.Type != FrameShow || f.ID != "x" || f.Host != "spark" || !f.Remote {
		t.Fatalf("remote show = %+v", f)
	}
	late := openStream(t, srv.URL)
	if f := late.next(t); f.ID != "x" || f.Host != "spark" || !f.Remote {
		t.Fatalf("catch-up of a remote show = %+v", f)
	}
	hub.PublishRemote("p1", "spark", []byte(`{"type":"clear","id":"x","session_id":"s"}`))
	if f := s.next(t); f.Type != FrameClear || f.ID != "x" || f.Host != "spark" || !f.Remote {
		t.Fatalf("remote clear = %+v", f)
	}
	if hub.held[Self] != nil {
		t.Error("a cleared remote show is still held")
	}
	if len(hub.held[Device("fp-1")]) != 0 {
		t.Error("a remote frame reached a paired device's lane")
	}
}

func remoteShow(id string) []byte {
	return []byte(`{"type":"show","id":"` + id + `","session_id":"s_` + id + `","kind":"done","title":"T"}`)
}

// A reconnect replays the host's outstanding shows: the ones already held
// are not shown again, and what the host cleared while away is cleared at
// its synced.
func TestRemoteReconnectReconcilesAtSynced(t *testing.T) {
	hub := NewHub("mac")
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	s := openStream(t, srv.URL)
	s.next(t) // synced

	hub.RemoteConnected("p1")
	hub.PublishRemote("p1", "spark", remoteShow("a"))
	hub.PublishRemote("p1", "spark", remoteShow("b"))
	hub.PublishRemote("p1", "spark", []byte(`{"type":"synced"}`))
	hub.PublishRemote("p2", "other", remoteShow("c"))
	for _, id := range []string{"a", "b", "c"} {
		if f := s.next(t); f.Type != FrameShow || f.ID != id {
			t.Fatalf("show %s = %+v", id, f)
		}
	}

	// The stream drops; b was cleared meanwhile, d is new. a is replayed.
	hub.RemoteConnected("p1")
	hub.PublishRemote("p1", "spark", remoteShow("a"))
	hub.PublishRemote("p1", "spark", remoteShow("d"))
	hub.PublishRemote("p1", "spark", []byte(`{"type":"synced"}`))
	if f := s.next(t); f.Type != FrameShow || f.ID != "d" {
		t.Fatalf("after the reconnect = %+v (a must not be shown twice)", f)
	}
	if f := s.next(t); f.Type != FrameClear || f.ID != "b" || f.SessionID != "s_b" || f.Host != "spark" || !f.Remote {
		t.Fatalf("missed clear = %+v", f)
	}
	// p2's c is not p1's to clear.
	if _, ok := hub.held[Self]["c"]; !ok {
		t.Error("another host's notification was cleared")
	}
}

// A host that is no longer viewed takes everything it showed with it.
func TestClearRemoteTakesBackAHost(t *testing.T) {
	hub := NewHub("mac")
	srv := httptest.NewServer(hub)
	t.Cleanup(srv.Close)
	s := openStream(t, srv.URL)
	s.next(t) // synced
	hub.Show(Self, Notification{ID: "own", SessionID: "s_own"})
	hub.RemoteConnected("p1")
	hub.PublishRemote("p1", "spark", remoteShow("a"))
	hub.PublishRemote("p1", "spark", remoteShow("b"))
	for range 3 {
		s.next(t)
	}
	hub.ClearRemote("p1")
	got := map[string]bool{}
	for range 2 {
		if f := s.next(t); f.Type == FrameClear {
			got[f.ID] = true
		}
	}
	if !got["a"] || !got["b"] {
		t.Fatalf("cleared %v", got)
	}
	if _, ok := hub.held[Self]["own"]; !ok || len(hub.held[Self]) != 1 {
		t.Errorf("held after = %v", hub.held[Self])
	}
	hub.ClearRemote("p1") // idempotent
}

func TestSlowSubscriberIsDropped(t *testing.T) {
	hub := NewHub("mac")
	ch, _, cancel := hub.subscribe(Self)
	defer cancel()
	for i := 0; i <= subBuffer; i++ {
		hub.Show(Self, Notification{ID: newID(), SessionID: "s"})
	}
	n := 0
	for range ch {
		n++
	}
	if n != subBuffer {
		t.Errorf("got %d frames before the drop, want %d", n, subBuffer)
	}
}
