package hostaction

import (
	"context"
	"encoding/json"
	"log"
	"sync"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
)

// Milestone is one durable event about an action, as its kind maps it.
type Milestone struct {
	// Type is a registered event type (pkg/contracts) outside the device,
	// peer and mesh domains, which the Data Service writes only itself.
	Type contracts.EventType
	// SessionID is the session the event is about; "" for a host-level
	// action (the event then has none).
	SessionID string
	// Payload is marshalled to the event's payload.
	Payload any
	// Detail is the kind's own snapshot for in-process observers; never
	// written.
	Detail any
	// Ended is set by the runner on the action's last milestone.
	Ended bool
}

// AppendTo is the Record sink that appends each milestone to the Data
// Service. Under the start request's context the client stamps the relayed
// device as the event's actor.
func AppendTo(data *dataclient.Client) func(ctx context.Context, m Milestone) {
	return func(ctx context.Context, m Milestone) {
		payload, err := json.Marshal(m.Payload)
		if err != nil {
			log.Printf("hostaction: record %s: %v", m.Type, err)
			return
		}
		env := &contracts.Envelope{Type: m.Type, SessionID: m.SessionID, Payload: payload}
		if err := data.Append(ctx, env); err != nil {
			log.Printf("hostaction: record %s: %v", m.Type, err)
		}
	}
}

// recorder hands one action's milestones to the sink, in order, from one
// goroutine, so the log never shows an end before its start and the runner
// never waits on the Data Service.
type recorder struct {
	ctx  context.Context
	sink func(context.Context, Milestone)

	mu     sync.Mutex
	queue  []Milestone
	closed bool
	wake   chan struct{}
}

func newRecorder(ctx context.Context, sink func(context.Context, Milestone)) *recorder {
	rc := &recorder{ctx: ctx, sink: sink, wake: make(chan struct{}, 1)}
	go rc.run()
	return rc
}

func (rc *recorder) push(m Milestone) {
	rc.mu.Lock()
	if !rc.closed {
		rc.queue = append(rc.queue, m)
	}
	rc.mu.Unlock()
	rc.signal()
}

// close ends the goroutine once it has handed over what is queued.
func (rc *recorder) close() {
	if rc == nil {
		return
	}
	rc.mu.Lock()
	rc.closed = true
	rc.mu.Unlock()
	rc.signal()
}

func (rc *recorder) signal() {
	select {
	case rc.wake <- struct{}{}:
	default:
	}
}

func (rc *recorder) run() {
	for {
		rc.mu.Lock()
		q, closed := rc.queue, rc.closed
		rc.queue = nil
		rc.mu.Unlock()
		for _, m := range q {
			rc.sink(rc.ctx, m)
		}
		if closed && len(q) == 0 {
			return
		}
		if len(q) == 0 {
			<-rc.wake
		}
	}
}

// recordLocked queues a's milestone as it is now. A device's action only.
func (r *Runner) recordLocked(a *Action) {
	if a.rec == nil {
		return
	}
	m, ok := r.kind.Milestone(a)
	if !ok {
		return
	}
	m.Ended = a.ended
	a.rec.push(m)
}
