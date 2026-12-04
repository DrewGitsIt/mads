// Package digestwatch bridges Data Service events to the Router's job
// pipeline via its global event stream — the Router has no other way to
// observe any of them happening inside a live child, so all ride the existing
// generic stream rather than adding per-child watchers:
//
//   - Watcher: session.turn_ended (appended by a session's own runner on
//     every completed turn) — follows the log from its head and spawns a
//     GenerateSessionTitle job (session auto-naming, undebounced) per
//     envelope, which no-ops once the session's name is no longer Derived.
//     Turn digests for read links are the digest reaction's
//     (job.DigestReactor, run by internal/reaction), not this watcher's.
//   - SignalWatcher: attention signals (session.permission_requested,
//     session.crashed, task.status_changed reaching done or blocked) for a
//     session watched by read links — subscribes globally and spawns a
//     DeliverSignal job per envelope. The on_signal cadence's entire push
//     half (no per-turn digests, only these wakes), and also how a
//     session's implicit hand-raiser (decision 6) hears about its own
//     pipeline run's task terminals.
//   - MergeWatcher: merge.completed for a pipeline task that merged into an
//     isolated session's folder with its agent still working — spawns a
//     NotifyFolderChanged job telling the live agent what changed under it.
package digestwatch

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/services/router/internal/job"
)

// digestwatchInitialBackoff/digestwatchMaxBackoff bound subscribeRetry's
// exponential backoff for both watchers below.
const (
	digestwatchInitialBackoff = 1 * time.Second
	digestwatchMaxBackoff     = 30 * time.Second
)

// subscribeRetry calls subscribe until it succeeds or ctx is done, doubling
// backoff (capped at maxBackoff) between attempts and logging every failure
// and the eventual success. A subsystem that can't subscribe must keep
// retrying and keep logging, not die silently once at boot. Returns nil if
// ctx is done before subscribe ever succeeds.
func subscribeRetry(ctx context.Context, name string, initialBackoff, maxBackoff time.Duration, subscribe func() (<-chan contracts.Envelope, error)) <-chan contracts.Envelope {
	backoff := initialBackoff
	for {
		ch, err := subscribe()
		if err == nil {
			log.Printf("digestwatch: subscribed to %s", name)
			return ch
		}
		log.Printf("digestwatch: subscribe %s: %v (retrying in %s)", name, err, backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return nil
		}
		backoff *= 2
		if backoff > maxBackoff {
			backoff = maxBackoff
		}
	}
}

// consumeForever subscribes, hands every envelope to handle, and — when the
// stream ends while ctx is still live (the Data Service restarted, or a
// token rotation ended every open stream, docs/LOCAL-FRONT-DOOR-DESIGN.md
// round 2) — subscribes again from the last seq it saw, so the watcher
// never silently stops. head, when set, is where the first subscribe
// starts (the log's head: nothing before this Router start is handled);
// nil starts from the beginning of the log. Returns once ctx is done.
func consumeForever(ctx context.Context, name string, initialBackoff, maxBackoff time.Duration, head func() (int64, error), subscribe func(since int64) (<-chan contracts.Envelope, error), handle func(contracts.Envelope)) {
	var since int64
	if head != nil {
		since = -1
	}
	for {
		ch := subscribeRetry(ctx, name, initialBackoff, maxBackoff, func() (<-chan contracts.Envelope, error) {
			if since < 0 {
				h, err := head()
				if err != nil {
					return nil, fmt.Errorf("read the log's head: %w", err)
				}
				since = h
			}
			return subscribe(since)
		})
		if ch == nil {
			return
		}
		for env := range ch {
			if env.Seq > since {
				since = env.Seq
			}
			handle(env)
		}
		if ctx.Err() != nil {
			return
		}
		log.Printf("%s: %s stream ended; resubscribing from seq %d", "digestwatch", name, since)
		select {
		case <-time.After(initialBackoff):
		case <-ctx.Done():
			return
		}
	}
}

// Watcher subscribes to session.turn_ended envelopes from the log's head
// and spawns a session title job per envelope. It never replays: a Router
// start sees only turns that end from then on.
type Watcher struct {
	data *dataclient.Client
	jobs *job.Runner
}

func NewWatcher(data *dataclient.Client, jobs *job.Runner) *Watcher {
	return &Watcher{data: data, jobs: jobs}
}

// Run blocks, following session.turn_ended across every session from the
// log's head and spawning a title job for each. Retries the subscribe with
// backoff on failure; returns only once ctx is done. Callers run it on its
// own goroutine for the life of the process.
func (w *Watcher) Run(ctx context.Context) {
	consumeForever(ctx, "session.turn_ended", digestwatchInitialBackoff, digestwatchMaxBackoff, func() (int64, error) {
		return w.data.EventsHead(ctx)
	}, func(since int64) (<-chan contracts.Envelope, error) {
		return w.data.Stream(ctx, since, "", []string{string(contracts.TurnEnded)})
	}, func(env contracts.Envelope) {
		var payload struct {
			Delta string `json:"delta"`
		}
		if err := json.Unmarshal(env.Payload, &payload); err != nil {
			log.Printf("digestwatch: decode turn_ended payload for %s: %v", env.SessionID, err)
			return
		}
		if _, err := w.jobs.Spawn(ctx, job.SessionTitleKind, env.SessionID, job.GenerateSessionTitle(env.SessionID, payload.Delta)); err != nil {
			log.Printf("digestwatch: spawn session title job for %s: %v", env.SessionID, err)
		}
	})
}

// SignalWatcher subscribes to the attention-signal envelopes and spawns a
// DeliverSignal job per envelope — the push half of the on_signal cadence
// (docs/LINKED-SESSIONS-DESIGN.md decision 4). Filtering to sessions that
// actually hold signal-receiving links happens inside the job, exactly as
// Watcher defers its link checks to the job body.
type SignalWatcher struct {
	data *dataclient.Client
	jobs *job.Runner
}

func NewSignalWatcher(data *dataclient.Client, jobs *job.Runner) *SignalWatcher {
	return &SignalWatcher{data: data, jobs: jobs}
}

// Run blocks, subscribing to the signal envelopes across every session and
// spawning a DeliverSignal job for each. Retries the subscribe with backoff
// on failure; returns only once ctx is done. Callers run it on its own
// goroutine for the life of the process.
func (w *SignalWatcher) Run(ctx context.Context) {
	consumeForever(ctx, "attention signals", digestwatchInitialBackoff, digestwatchMaxBackoff, nil, func(since int64) (<-chan contracts.Envelope, error) {
		return w.data.Stream(ctx, since, "", []string{
			string(contracts.SessionPermissionRequested),
			string(contracts.SessionCrashed),
			string(contracts.TaskStatusChanged),
		})
	}, func(env contracts.Envelope) {
		sig, ok := signalFor(env)
		if !ok {
			return
		}
		if _, err := w.jobs.Spawn(ctx, job.SignalKind, env.SessionID, job.DeliverSignal(env.SessionID, sig)); err != nil {
			log.Printf("digestwatch: spawn signal job for %s: %v", env.SessionID, err)
		}
	})
}

// signalFor normalizes one subscribed envelope into a job.Signal. ok=false
// means the envelope carries no signal (a non-terminal task transition, or
// an undecodable payload).
func signalFor(env contracts.Envelope) (job.Signal, bool) {
	switch env.Type {
	case contracts.SessionPermissionRequested:
		var p struct {
			Tool string `json:"tool"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			log.Printf("digestwatch: decode permission_requested payload for %s: %v", env.SessionID, err)
			return job.Signal{}, false
		}
		return job.Signal{Kind: job.SignalPermission, Tool: p.Tool}, true
	case contracts.SessionCrashed:
		var p struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			log.Printf("digestwatch: decode crashed payload for %s: %v", env.SessionID, err)
			return job.Signal{}, false
		}
		return job.Signal{Kind: job.SignalCrash, Reason: p.Reason}, true
	case contracts.TaskStatusChanged:
		var p struct {
			To string `json:"to"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			log.Printf("digestwatch: decode task.status_changed payload for %s: %v", env.SessionID, err)
			return job.Signal{}, false
		}
		// done, blocked, wont_do (the agent may give up early) and
		// needs_review each hand the leader something to act on;
		// ready/in_progress are ordinary motion.
		switch contracts.TaskStatus(p.To) {
		case contracts.StatusDone, contracts.StatusBlocked, contracts.StatusWontDo, contracts.StatusNeedsReview:
		default:
			return job.Signal{}, false
		}
		return job.Signal{Kind: job.SignalTaskTerminal, TaskID: env.TaskID, ToStatus: p.To}, true
	}
	return job.Signal{}, false
}
