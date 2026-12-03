package hostaction

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
)

// DefaultLongPoll is the longest Wait holds a request for a change.
const DefaultLongPoll = 25 * time.Second

// DefaultKeepEnded is how long an ended action can still be read, so its
// starter's next poll sees how it ended.
const DefaultKeepEnded = 5 * time.Minute

var (
	// ErrNotFound is an action that doesn't exist, has another scope, or was
	// started by someone else: all one answer, so a device can't probe.
	ErrNotFound = errors.New("no such action")
	// ErrClosed is a start after the Router began stopping.
	ErrClosed = errors.New("host actions are shutting down")
)

// Starter is who started an action: a paired device, by the fingerprint the
// Mesh Service stamps on what it relays, or this device's user (the install
// token), Device "".
type Starter struct {
	Device string
	// Name is the device's name as the Mesh Service gave it; "" for this
	// device.
	Name string
}

// Local reports whether s is this device's own user.
func (s Starter) Local() bool { return s.Device == "" }

// String names s for a log line.
func (s Starter) String() string {
	if s.Local() {
		return "this device"
	}
	return "device " + s.Name
}

// BusyError is a start for a key whose action another starter holds.
type BusyError struct{ Holder Starter }

func (e *BusyError) Error() string { return "an action is in progress from " + e.Holder.String() }

// Kind is what one type of action supplies to a Runner. Both methods are
// called with the Runner's lock held and must not block or call Runner
// methods that lock.
//
// Beyond these, a kind decides its own start (Runner.Start's begin func:
// what the work is), its conflict key and scope (StartRequest), its states
// and which of them are terminal (it calls Action.Finish when one is
// reached), and its HTTP shape (the runner has none).
type Kind interface {
	// Name labels the kind in logs, e.g. "sign-in".
	Name() string
	// Level is the least grant level a relayed device needs to use the
	// kind (the Mesh Service's route class enforces it per request;
	// FollowGrants cancels a device's live actions when its grant falls
	// below it). Admin-only kinds return contracts.GrantAdmin.
	Level() contracts.GrantLevel
	// Cancel ends a live action now for reason: stop its work, set the
	// kind's final (cancelled) state, and call a.Finish. It may decline
	// (do nothing) for an action past the point of cancelling, such as
	// one whose work already succeeded and is being settled. It is called
	// for a replaced action, a device whose grant dropped, and shutdown.
	Cancel(a *Action, reason string)
	// Milestone is what to write to the device activity log for a
	// device-started action as it is now, or false to write nothing. It is
	// called when the action starts, when it finishes, and on each
	// Runner.Record. Never put a secret in its payload.
	Milestone(a *Action) (Milestone, bool)
}

// Options configures a Runner.
type Options struct {
	// LongPoll is DefaultLongPoll when zero.
	LongPoll time.Duration
	// KeepEnded is DefaultKeepEnded when zero.
	KeepEnded time.Duration
	// Record is the milestone sink: given the start request's context
	// (values only; never cancelled), called in order per action from one
	// goroutine. Nil writes nothing. AppendTo is the Router's.
	Record func(ctx context.Context, m Milestone)
}

// Runner holds the live actions of one kind.
type Runner struct {
	kind Kind
	opts Options

	mu     sync.Mutex
	byID   map[string]*Action
	live   map[string]*Action // by key, while not ended
	closed bool
	wg     sync.WaitGroup
}

// New returns a Runner for kind.
func New(kind Kind, opts Options) *Runner {
	if opts.LongPoll <= 0 {
		opts.LongPoll = DefaultLongPoll
	}
	if opts.KeepEnded <= 0 {
		opts.KeepEnded = DefaultKeepEnded
	}
	return &Runner{kind: kind, opts: opts, byID: map[string]*Action{}, live: map[string]*Action{}}
}

// Kind is the kind r runs.
func (r *Runner) Kind() Kind { return r.kind }

// Lock and Unlock guard every Action's Data and version.
func (r *Runner) Lock()   { r.mu.Lock() }
func (r *Runner) Unlock() { r.mu.Unlock() }

// Action is one started action. ID, Scope, Key and Starter never change;
// Data is the kind's state, and its fields, like the version, are read and
// written only under Runner.Lock.
type Action struct {
	ID      string
	Scope   string
	Key     string
	Starter Starter
	Data    any

	r         *Runner
	version   int64
	changed   chan struct{} // closed and replaced on every Bump
	ended     bool
	endedAt   time.Time
	recordCtx context.Context
	rec       *recorder // nil: nothing recorded
}

// Version is how many times a changed, counting its start. Under the lock.
func (a *Action) Version() int64 { return a.version }

// Ended reports whether Finish was called. Under the lock.
func (a *Action) Ended() bool { return a.ended }

// Bump records a change and wakes the long-polls. Under the lock.
func (a *Action) Bump() {
	a.version++
	close(a.changed)
	a.changed = make(chan struct{})
}

// Finish is the action reaching a final state (the kind has set it): it
// frees the key for the next start, records the end milestone, and bumps.
// Under the lock; a second call does nothing.
func (a *Action) Finish() {
	if a.ended {
		return
	}
	a.ended, a.endedAt = true, time.Now()
	if a.r.live[a.Key] == a {
		delete(a.r.live, a.Key)
	}
	a.Bump()
	a.r.recordLocked(a)
	a.rec.close()
}

// StartRequest is one start.
type StartRequest struct {
	Scope   string
	Key     string
	Starter Starter
	// Data is the kind's state for the action.
	Data any
	// Context's values go to Options.Record (the starter's identity).
	Context context.Context
	// ReplaceReason is given to Kind.Cancel when the same starter's live
	// action with this key is replaced by this one.
	ReplaceReason string
}

// Start registers a new action and runs begin under the lock to start its
// work; if begin fails nothing is registered. A key already held by another
// starter answers *BusyError; by the same starter, the old action is
// cancelled and this one replaces it.
func (r *Runner) Start(req StartRequest, begin func(a *Action) error) (*Action, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, ErrClosed
	}
	r.sweepLocked()
	if cur := r.live[req.Key]; cur != nil {
		if cur.Starter.Device != req.Starter.Device {
			return nil, &BusyError{Holder: cur.Starter}
		}
		// A kind may decline (an action about to succeed): the new one
		// then takes the key and the old one finishes on its own.
		r.kind.Cancel(cur, req.ReplaceReason)
	}
	id, err := newID()
	if err != nil {
		return nil, err
	}
	ctx := req.Context
	if ctx == nil {
		ctx = context.Background()
	}
	a := &Action{
		ID: id, Scope: req.Scope, Key: req.Key, Starter: req.Starter, Data: req.Data,
		r: r, version: 1, changed: make(chan struct{}), recordCtx: context.WithoutCancel(ctx),
	}
	if r.opts.Record != nil && !req.Starter.Local() {
		a.rec = newRecorder(a.recordCtx, r.opts.Record)
	}
	if err := begin(a); err != nil {
		a.rec.close()
		return nil, err
	}
	r.byID[id] = a
	r.live[req.Key] = a
	r.recordLocked(a)
	return a, nil
}

func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// sweepLocked forgets actions that ended long enough ago.
func (r *Runner) sweepLocked() {
	for id, a := range r.byID {
		if a.ended && time.Since(a.endedAt) > r.opts.KeepEnded {
			delete(r.byID, id)
		}
	}
}

// lookupLocked is the action id in scope that st started.
func (r *Runner) lookupLocked(id, scope string, st Starter) (*Action, error) {
	r.sweepLocked()
	a := r.byID[id]
	if a == nil || a.Scope != scope || a.Starter.Device != st.Device {
		return nil, ErrNotFound
	}
	return a, nil
}

// With runs fn, under the lock, on the action id in scope that st started;
// ErrNotFound when there is none. fn's error is returned.
func (r *Runner) With(id, scope string, st Starter, fn func(a *Action) error) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	a, err := r.lookupLocked(id, scope, st)
	if err != nil {
		return err
	}
	return fn(a)
}

// Wait calls read, under the lock, on the action once its version is past
// after, or as it is when LongPoll passes or ctx ends first.
func (r *Runner) Wait(ctx context.Context, id, scope string, st Starter, after int64, read func(a *Action)) error {
	r.mu.Lock()
	a, err := r.lookupLocked(id, scope, st)
	if err != nil {
		r.mu.Unlock()
		return err
	}
	if a.version > after {
		read(a)
		r.mu.Unlock()
		return nil
	}
	changed := a.changed
	r.mu.Unlock()
	t := time.NewTimer(r.opts.LongPoll)
	defer t.Stop()
	select {
	case <-changed:
	case <-t.C:
	case <-ctx.Done():
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	read(a)
	return nil
}

// Record writes the action's milestone as it is now (an intermediate one:
// the start and the end are recorded by Start and Finish). Under the lock.
func (r *Runner) Record(a *Action) { r.recordLocked(a) }

// Track runs fn on a goroutine that Close waits for: the kind's work (a
// process to reap, a download to stop).
func (r *Runner) Track(fn func()) {
	r.wg.Add(1)
	go func() { defer r.wg.Done(); fn() }()
}

// Cancel asks the kind to cancel a live action. Under the lock.
func (r *Runner) Cancel(a *Action, reason string) {
	if !a.ended {
		r.kind.Cancel(a, reason)
	}
}

// DropDevice cancels the live actions a device started.
func (r *Runner) DropDevice(fingerprint, reason string) {
	if fingerprint == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, a := range r.live {
		if a.Starter.Device == fingerprint {
			r.Cancel(a, reason)
		}
	}
}

// GrantChanged is the news that a device's level here is now level (""
// for none), or that it was unpaired: its live actions are cancelled when
// that is below the kind's Level.
func (r *Runner) GrantChanged(fingerprint string, level contracts.GrantLevel, unpaired bool) {
	if unpaired || levelRank(level) < levelRank(r.kind.Level()) {
		r.DropDevice(fingerprint, "This device's access here changed")
	}
}

// Close cancels every live action and waits (up to ctx) for tracked work to
// end: the Router is stopping. Later starts answer ErrClosed.
func (r *Runner) Close(ctx context.Context, reason string) {
	r.mu.Lock()
	r.closed = true
	for _, a := range r.live {
		r.Cancel(a, reason)
	}
	r.mu.Unlock()
	done := make(chan struct{})
	go func() { r.wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-ctx.Done():
	}
}
