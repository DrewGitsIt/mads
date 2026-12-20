// Package notify is the host's notifier (docs/NOTIFICATIONS-DESIGN.md): it
// follows this device's event log, decides which of the person's devices to
// tell about a session's news (policy.go), delivers to them (hub.go), and
// takes the notification back everywhere once it has been seen anywhere.
//
// It follows the log live only, from its head: a restart is never news, so
// nothing from before the Router started is replayed.
package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/services/router/internal/mesh"
)

const (
	initialBackoff = 1 * time.Second
	maxBackoff     = 30 * time.Second

	// minUptime: a crash on a Router younger than this is a restart's.
	minUptime = 2 * time.Minute
	// crashWindow: a crash with another death this close, before or after,
	// is several things dying together: a restart, not news.
	crashWindow = 10 * time.Second
	// seenEvery is how often outstanding notifications are checked against
	// presence.
	seenEvery = time.Second
)

// Data is the part of the Data Service the notifier reads;
// *dataclient.Client is one.
type Data interface {
	EventsHead(ctx context.Context) (int64, error)
	Stream(ctx context.Context, since int64, sessionID string, types []string) (<-chan contracts.Envelope, error)
	Session(ctx context.Context, id string) (contracts.Session, error)
	Config(ctx context.Context) (contracts.Config, error)
}

// Presence is where the notifier reads presence: *mesh.Manager.
type Presence interface {
	LocalPresence(now time.Time) (mesh.LocalPresenceState, bool)
	RemotePresence(now time.Time) []mesh.RemotePresenceState
}

// Options configures a Notifier.
type Options struct {
	Data     Data
	Presence Presence // nil: no presence is ever heard
	Hub      *Hub
	// StartedAt is when this Router started.
	StartedAt time.Time
	// Now is the clock; nil is time.Now.
	Now func() time.Time
}

// outstanding is a notification that has been shown and not yet cleared.
type outstanding struct {
	n         Notification
	targets   []Target
	requestID string // approvals: the request it is for
}

// candidate is a crash held for crashWindow before it is decided.
type candidate struct {
	env    contracts.Envelope
	title  string
	heldAt time.Time
}

// death is a session.crashed or a non-lost pipeline.failed, kept for
// crashWindow so a crash can tell it wasn't alone.
type death struct {
	at   time.Time
	cand *candidate // the crash held for this death, if still held
}

// Notifier decides and delivers. Build it with New and run it with Run.
type Notifier struct {
	opts Options
	wake chan struct{}

	mu     sync.Mutex
	out    map[string]*outstanding // by session
	held   []*candidate
	deaths []*death
}

// New returns a Notifier.
func New(opts Options) *Notifier {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	return &Notifier{opts: opts, wake: make(chan struct{}, 1), out: map[string]*outstanding{}}
}

var followed = []string{
	string(contracts.TurnEnded),
	string(contracts.SessionPermissionRequested),
	string(contracts.SessionPermissionResolved),
	string(contracts.PipelineCompleted),
	string(contracts.PipelineFailed),
	string(contracts.SessionCrashed),
}

// Run follows the log from its head until ctx is done, resubscribing from
// the last seq it saw when the stream ends.
func (n *Notifier) Run(ctx context.Context) {
	go n.timers(ctx)
	consumeForever(ctx, func() (int64, error) {
		return n.opts.Data.EventsHead(ctx)
	}, func(since int64) (<-chan contracts.Envelope, error) {
		return n.opts.Data.Stream(ctx, since, "", followed)
	}, func(env contracts.Envelope) { n.handle(ctx, env) })
}

// timers calls tick when something is due: a held crash to decide, or,
// while anything is outstanding, the next presence check. With nothing
// outstanding or held it waits for an event.
func (n *Notifier) timers(ctx context.Context) {
	for {
		var due <-chan time.Time
		var timer *time.Timer
		if d := n.tick(ctx); d > 0 {
			timer = time.NewTimer(d)
			due = timer.C
		}
		select {
		case <-ctx.Done():
			return
		case <-n.wake:
		case <-due:
		}
		if timer != nil {
			timer.Stop()
		}
	}
}

func (n *Notifier) poke() {
	select {
	case n.wake <- struct{}{}:
	default:
	}
}

// handle reacts to one envelope.
func (n *Notifier) handle(ctx context.Context, env contracts.Envelope) {
	defer n.poke()
	now := n.opts.Now()
	var p struct {
		Origin    string `json:"origin"`
		Tool      string `json:"tool"`
		RequestID string `json:"request_id"`
		Reason    string `json:"reason"`
	}
	if len(env.Payload) > 0 {
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			log.Printf("notify: decode %s payload for %s: %v", env.Type, env.SessionID, err)
			return
		}
	}
	switch env.Type {
	case contracts.TurnEnded:
		// An older session child sends no origin: it was the user's.
		if p.Origin == "" || p.Origin == "user" {
			n.notify(ctx, env.SessionID, KindDone, "Done · your turn", "", now)
		}
	case contracts.SessionPermissionRequested:
		n.notify(ctx, env.SessionID, KindApproval, "Needs approval · "+p.Tool, p.RequestID, now)
	case contracts.SessionPermissionResolved:
		n.resolved(env.SessionID, p.RequestID)
	case contracts.PipelineCompleted:
		n.notify(ctx, env.SessionID, KindPipeline, "Pipeline finished", "", now)
	case contracts.PipelineFailed:
		if p.Reason == "lost" {
			return // a restart's doing
		}
		n.died(nil, now)
		n.notify(ctx, env.SessionID, KindPipeline, "Pipeline failed", "", now)
	case contracts.SessionCrashed:
		n.crashed(ctx, env, now)
	}
}

// died records a death at now. Any crash still held that is within
// crashWindow of it was not alone: it is dropped. c, when set, is the
// crash this death is, held unless one is near.
func (n *Notifier) died(c *candidate, now time.Time) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.pruneDeathsLocked(now)
	alone := c != nil
	for _, d := range n.deaths {
		alone = false
		if d.cand != nil {
			n.held = slices.DeleteFunc(n.held, func(h *candidate) bool { return h == d.cand })
			d.cand = nil
		}
	}
	d := &death{at: now}
	if alone {
		d.cand = c
		n.held = append(n.held, c)
	}
	n.deaths = append(n.deaths, d)
}

func (n *Notifier) pruneDeathsLocked(now time.Time) {
	n.deaths = slices.DeleteFunc(n.deaths, func(d *death) bool { return now.Sub(d.at) >= crashWindow })
}

// crashed handles session.crashed. Whether it notifies is decided
// crashWindow later (tick), once nothing else has died around it.
func (n *Notifier) crashed(ctx context.Context, env contracts.Envelope, now time.Time) {
	var c *candidate
	// Only a crash on a Router that has been up a while, in a session that
	// was mid-turn, can be news; any crash still counts as a death.
	if now.Sub(n.opts.StartedAt) >= minUptime {
		if s, err := n.opts.Data.Session(ctx, env.SessionID); err != nil {
			log.Printf("notify: read session %s: %v", env.SessionID, err)
		} else if s.AgentState != nil && s.AgentState.State == contracts.AgentWorking {
			c = &candidate{env: env, title: s.Name, heldAt: now}
		}
	}
	n.died(c, now)
}

// notify shows a notification for a session (body, and for approvals the
// request id), replacing the session's older one.
func (n *Notifier) notify(ctx context.Context, sessionID, kind, body, requestID string, now time.Time) {
	s, err := n.opts.Data.Session(ctx, sessionID)
	if err != nil {
		log.Printf("notify: read session %s: %v", sessionID, err)
		return
	}
	n.show(ctx, Notification{ID: newID(), SessionID: sessionID, Kind: kind, Title: s.Name, Body: body, At: now}, requestID)
}

func (n *Notifier) show(ctx context.Context, note Notification, requestID string) {
	now := n.opts.Now()
	selfEnabled := true
	if cfg, err := n.opts.Data.Config(ctx); err == nil {
		selfEnabled = cfg.NotificationsOn()
	}
	targets := Targets(note.SessionID, now, n.inputs(now, selfEnabled))

	n.mu.Lock()
	defer n.mu.Unlock()
	n.clearLocked(note.SessionID)
	if len(targets) == 0 {
		return
	}
	n.out[note.SessionID] = &outstanding{n: note, targets: targets, requestID: requestID}
	for _, t := range targets {
		n.opts.Hub.Show(t, note)
	}
}

// resolved clears a session's approval notification once its request is
// resolved.
func (n *Notifier) resolved(sessionID, requestID string) {
	n.mu.Lock()
	defer n.mu.Unlock()
	if o := n.out[sessionID]; o != nil && o.n.Kind == KindApproval && o.requestID == requestID {
		n.clearLocked(sessionID)
	}
}

// clearLocked takes a session's outstanding notification back from every
// target it went to.
func (n *Notifier) clearLocked(sessionID string) {
	o := n.out[sessionID]
	if o == nil {
		return
	}
	delete(n.out, sessionID)
	for _, t := range o.targets {
		n.opts.Hub.Clear(t, o.n)
	}
}

// inputs is the presence the policy reads, as of now.
func (n *Notifier) inputs(now time.Time, selfEnabled bool) Inputs {
	in := Inputs{SelfEnabled: selfEnabled}
	if n.opts.Presence != nil {
		if l, ok := n.opts.Presence.LocalPresence(now); ok {
			in.Local = &Local{LastInputAt: l.LastInputAt, Off: l.Off}
			if l.Focus.Peer == "" {
				in.Local.FocusSession = l.Focus.Session
			}
		}
		for _, r := range n.opts.Presence.RemotePresence(now) {
			in.Remote = append(in.Remote, Remote{Fingerprint: r.Fingerprint, Kind: r.Kind, LastInputAt: r.LastInputAt, Focus: r.Focus})
		}
	}
	in.Startup = in.Local == nil && len(in.Remote) == 0 && now.Sub(n.opts.StartedAt) < StartupGrace
	return in
}

// tick decides the crashes whose hold is up, clears what has been seen,
// and returns when it next wants to run (0: not until an event).
func (n *Notifier) tick(ctx context.Context) time.Duration {
	now := n.opts.Now()
	n.mu.Lock()
	var due []*candidate
	var wait time.Duration
	keep := n.held[:0]
	for _, c := range n.held {
		if left := crashWindow - now.Sub(c.heldAt); left <= 0 {
			due = append(due, c)
		} else {
			keep = append(keep, c)
			if wait == 0 || left < wait {
				wait = left
			}
		}
	}
	n.held = keep
	n.pruneDeathsLocked(now)
	n.mu.Unlock()

	for _, c := range due {
		n.show(ctx, Notification{ID: newID(), SessionID: c.env.SessionID, Kind: KindCrashed, Title: c.title, Body: "Crashed", At: c.heldAt}, "")
	}

	n.mu.Lock()
	defer n.mu.Unlock()
	if len(n.out) > 0 {
		n.clearSeenLocked(now)
	}
	if len(n.out) > 0 && (wait == 0 || seenEvery < wait) {
		wait = seenEvery
	}
	return wait
}

// clearSeenLocked clears every outstanding notification whose session has
// been seen: focused here, or on another device, since it was shown.
func (n *Notifier) clearSeenLocked(now time.Time) {
	if n.opts.Presence == nil {
		return
	}
	local, haveLocal := n.opts.Presence.LocalPresence(now)
	remote := n.opts.Presence.RemotePresence(now)
	for id, o := range n.out {
		seen := haveLocal && !local.Off && local.Focus.Peer == "" && local.Focus.Session == id && local.LastInputAt.After(o.n.At)
		for _, r := range remote {
			if r.Focus != id {
				continue
			}
			// A phone reports only in the foreground, so its focus is a look.
			if r.Kind == kindPhone || r.LastInputAt.After(o.n.At) {
				seen = true
			}
		}
		if seen {
			n.clearLocked(id)
		}
	}
}

// consumeForever follows the log from its head and, when the stream ends
// with ctx still live, resubscribes from the last seq seen, backing off
// from initialBackoff to maxBackoff on failure (digestwatch's pattern).
func consumeForever(ctx context.Context, head func() (int64, error), subscribe func(since int64) (<-chan contracts.Envelope, error), handle func(contracts.Envelope)) {
	var since int64 = -1
	backoff := initialBackoff
	for {
		var ch <-chan contracts.Envelope
		var err error
		if since < 0 {
			var h int64
			if h, err = head(); err != nil {
				err = fmt.Errorf("read the log's head: %w", err)
			} else {
				since = h
			}
		}
		if err == nil {
			ch, err = subscribe(since)
		}
		if err != nil {
			log.Printf("notify: subscribe: %v (retrying in %s)", err, backoff)
			if !sleep(ctx, backoff) {
				return
			}
			backoff = min(backoff*2, maxBackoff)
			continue
		}
		backoff = initialBackoff
		for env := range ch {
			if env.Seq > since {
				since = env.Seq
			}
			handle(env)
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("notify: stream ended; resubscribing from seq %d", since)
		if !sleep(ctx, initialBackoff) {
			return
		}
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return true
	case <-ctx.Done():
		return false
	}
}
