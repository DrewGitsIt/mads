// Package digestwatch follows session.turn_ended (appended by a session's
// own runner on every completed turn) from the log's head and spawns a
// GenerateSessionTitle job (session auto-naming, undebounced) per
// envelope, which no-ops once the session's name is no longer Derived.
//
// It is level-triggered by construction — a title job is a no-op once the
// session is named — so it only ever follows the log, never replays it.
// Every other reaction to the log (turn digests, signal notices,
// folder-change notices, task synthesis) is an owed-once reactor run by
// internal/reaction (docs/REACTIONS-DESIGN.md), not a watcher here.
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
// exponential backoff.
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
// never silently stops. The first subscribe starts at head (the log's
// head: nothing before this Router start is handled) — never at the start
// of the log. Returns once ctx is done.
func consumeForever(ctx context.Context, name string, initialBackoff, maxBackoff time.Duration, head func() (int64, error), subscribe func(since int64) (<-chan contracts.Envelope, error), handle func(contracts.Envelope)) {
	var since int64 = -1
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
