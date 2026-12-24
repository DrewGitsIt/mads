package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"sync"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/linkwrap"
	"github.com/drewkidwell/mads/pkg/turndigest"
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/providers/provider"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
)

// digestTurnCap bounds one digest (docs/REACTIONS-DESIGN.md decision 5): it
// covers at most this many of the most recent owed turns, and older owed
// turns are consumed, so catch-up after a long outage stays one bounded
// Fast Model call.
const digestTurnCap = 20

// sharedDigestTTL is how long a finished compression stays shareable with
// the subject's other links still reconciling from the same marker.
const sharedDigestTTL = 2 * time.Minute

// DigestReactor is the digest reaction (docs/REACTIONS-DESIGN.md,
// "Digests"; the `read` grant's push half, docs/LINKED-SESSIONS-DESIGN.md
// decision 4), keyed by link: the subject's session.turn_ended events past
// the link's marker are owed to the link's granting (leader) session, once.
// Each digest is written with its marker move in one Data Service call, so
// a Router restart or a discard never brings it back.
//
// Delivery by cadence:
//   - per_turn, leader awake: written as a held update, then injected; the
//     row is removed once the inject lands, and stays held if it doesn't.
//   - per_turn, leader asleep: a held update, replayed when it next starts
//     (FlushDeferred). A digest never wakes anyone.
//   - on_signal: queued on the mailbox, flushed by the next signal wake or
//     check_mailbox.
//   - manual_only, or no read grant: nothing pushed, but the marker still
//     moves, so a later cadence change doesn't dump history.
//
// A self-link (the implicit hand-raiser) reads nothing: a session
// re-reading a summary of its own turn is a forced turn of pure noise.
type DigestReactor struct {
	jobs *Runner

	mu     sync.Mutex
	shared map[string]*sharedDigest
}

// sharedDigest is one compression the links digesting the same turns of a
// subject share: the first reconcile runs it, the others wait for its
// result.
type sharedDigest struct {
	done chan struct{}
	res  turndigest.Result
	err  error
	at   time.Time
}

// NewDigestReactor builds the digest reaction over jobs' Deps (the Data
// Service, the Fast Model, the session resolver).
func NewDigestReactor(jobs *Runner) *DigestReactor {
	return &DigestReactor{jobs: jobs, shared: map[string]*sharedDigest{}}
}

func (r *DigestReactor) Name() contracts.Reactor { return contracts.ReactorDigest }

func (r *DigestReactor) Types() []contracts.EventType {
	return []contracts.EventType{contracts.TurnEnded}
}

// Debounce collapses a burst of one subject's turns into one digest
// (Config.DigestDebounceMS, read live).
func (r *DigestReactor) Debounce(ctx context.Context) time.Duration {
	cfg, err := r.jobs.data.Config(ctx)
	if err != nil {
		log.Printf("digest: load config for the debounce: %v", err)
		return 0
	}
	return time.Duration(cfg.DigestDebounceMS) * time.Millisecond
}

// Keys are the links on env's session as subject, self-links aside.
// Readers without the read grant or with manual_only cadence are keys
// too: their reconcile consumes, so their markers keep up.
func (r *DigestReactor) Keys(ctx context.Context, env contracts.Envelope) ([]string, error) {
	if env.SessionID == "" {
		return nil, nil
	}
	links, err := r.jobs.data.LinksForSession(ctx, env.SessionID)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, l := range links {
		if l.SubjectSessionID == env.SessionID && l.GrantingSessionID != l.SubjectSessionID {
			keys = append(keys, l.ID)
		}
	}
	return keys, nil
}

// Subject is the link's subject session; "" for a self-link.
func (r *DigestReactor) Subject(ctx context.Context, key string) (string, error) {
	l, err := r.jobs.data.Link(ctx, key)
	if err != nil {
		return "", err
	}
	if l.GrantingSessionID == l.SubjectSessionID {
		return "", nil
	}
	return l.SubjectSessionID, nil
}

// Reconcile digests the owed turns for link key and delivers by cadence.
// Failures are classified (docs/REACTIONS-DESIGN.md decision 4): a
// permanent one (no Fast Model backend, unusable or rejected output, an
// empty digest) consumes the owed turns with nothing delivered; a
// temporary one (a rate limit, the network, a 5xx, a timeout, the Data
// Service) is a Retry with the marker where it was.
func (r *DigestReactor) Reconcile(ctx context.Context, key string, owed reaction.Owed) reaction.Outcome {
	var out reaction.Outcome
	if err := r.jobs.Run(ctx, func(ctx context.Context, deps Deps) error {
		out = r.reconcile(ctx, deps, key, owed)
		return nil
	}); err != nil {
		return reaction.Retry{Err: err}
	}
	return out
}

func (r *DigestReactor) reconcile(ctx context.Context, deps Deps, key string, owed reaction.Owed) reaction.Outcome {
	through := owed.Through()
	consume := reaction.Consumed{Through: through}
	moved := reaction.Consumed{Through: through, Moved: true}

	link, err := deps.Data.Link(ctx, key)
	if errors.Is(err, dataclient.ErrNotFound) {
		return moved // deleted mid-flight: its marker went with it
	}
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("digest: load link: %w", err)}
	}
	cfg, err := deps.Data.Config(ctx)
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("digest: load config: %w", err)}
	}
	if !cfg.FeatureFlags.LinkedSessions || !link.HasGrant(contracts.GrantRead) ||
		link.GrantingSessionID == link.SubjectSessionID {
		return consume
	}
	if link.Cadence != contracts.CadencePerTurn && link.Cadence != contracts.CadenceOnSignal {
		return consume // manual_only: nothing pushed, the marker keeps up
	}
	turns := digestTurns(link.SubjectSessionID, owed.Events)
	if len(turns) == 0 {
		return consume // only digest_only turns (a monitor's own forced turns)
	}

	res, err := r.compress(ctx, deps, link.SubjectSessionID, turns)
	if err != nil {
		if retry, temporary := fastModelRetry(fmt.Errorf("digest: compress: %w", err)); temporary {
			return retry
		}
		log.Printf("digest: link %s: %v; turns through seq %d consumed, nothing delivered", link.ID, err, through)
		return consume
	}
	if res.Rejected || res.Text == "" {
		// No backend (turndigest's degraded fallback is empty at a zero
		// budget), a reply without the digest marker, or nothing to say.
		log.Printf("digest: link %s: no usable digest (rejected=%v); turns through seq %d consumed, nothing delivered", link.ID, res.Rejected, through)
		return consume
	}

	sess, err := deps.Data.Session(ctx, link.SubjectSessionID)
	if errors.Is(err, dataclient.ErrNotFound) {
		return consume
	}
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("digest: load session: %w", err)}
	}

	row := contracts.LinkDigest{
		Text: res.Text, FromTurn: res.FromTurn, ToTurn: res.ToTurn,
		FromSeq: turns[0].seq, ToSeq: turns[len(turns)-1].seq,
		ExpectThrough: &owed.Marker, Through: &through,
	}
	if link.Cadence == contracts.CadenceOnSignal {
		// on_signal digests ALWAYS queue; nothing here wakes the monitor.
		// The Fast Model used to triage while it compressed and wake on an
		// "actionable" verdict, but it false-alarmed ("blocked waiting on
		// its own subagents/runs"), so the wake-on-turn decision is off
		// (2026-10-19). It is meant to return as an intent-based
		// classifier, developed separately (not a frontier/fast LLM
		// call); that is where a wake would be re-added. Until then the
		// deterministic signals (SignalReactor) are the only wakes.
		_, err := deps.Data.AppendLinkDigestRow(ctx, link.ID, row)
		return written(link, through, err)
	}

	var addr string
	awake := false
	if deps.Resolver != nil {
		addr, awake = deps.Resolver.SessionAddr(link.GrantingSessionID)
	}
	attribution := contracts.Attribution{
		LinkID: link.ID, SourceName: sess.Name, DigestAttributed: true,
		Kind: linkwrap.KindDigest, Relation: linkwrap.ToGranting(link),
		Turn: subjectTurn(ctx, deps, link.SubjectSessionID, true),
	}
	// Written as a held update first, whether the leader is awake or not:
	// the row and the marker move together, and a failed inject leaves the
	// digest held instead of lost.
	row.Deferred, row.Noop, row.Attribution = true, true, &attribution
	id, err := deps.Data.AppendLinkDigestRow(ctx, link.ID, row)
	if out := written(link, through, err); err != nil {
		return out
	}
	if !awake {
		return moved // asleep: it replays when the leader next starts
	}
	if err := deliverDigest(ctx, addr, res.Text+noopInstruction, attribution); err != nil {
		log.Printf("digest: deliver to %s via link %s: %v (held for its next turn)", link.GrantingSessionID, link.ID, err)
		return moved
	}
	// The inject landed: removing the held row must not be cut off by a
	// shutdown or the reconcile's deadline, or the leader gets it twice.
	dctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deliveredRowRemoveTimeout)
	defer cancel()
	if _, err := deps.Data.DeleteLinkDigest(dctx, id); err != nil {
		log.Printf("digest: remove delivered row %d on link %s: %v (it may be delivered again)", id, link.ID, err)
	}
	return moved
}

// deliveredRowRemoveTimeout bounds removing a delivered digest's held row,
// which runs detached from the reconcile's context.
const deliveredRowRemoveTimeout = 5 * time.Second

// written turns a digest row's append result into the reconcile outcome:
// written (or the marker moved by another reconcile, or the link gone) is
// done; anything else is a Data Service failure, retried.
func written(link contracts.Link, through int64, err error) reaction.Outcome {
	switch {
	case err == nil:
	case errors.Is(err, dataclient.ErrCursorMoved):
		log.Printf("digest: link %s: another reconcile moved the marker first; dropping this one", link.ID)
	case errors.Is(err, dataclient.ErrNotFound):
	default:
		return reaction.Retry{Err: fmt.Errorf("digest: write row for link %s: %w", link.ID, err)}
	}
	return reaction.Consumed{Through: through, Moved: true}
}

// fastModelRetry classifies a Fast Model failure for a reaction
// (docs/REACTIONS-DESIGN.md decision 4). Permanent is temporary=false: the
// caller consumes the owed events with nothing delivered. Permanent is no
// backend configured, output that never parsed (fastmodel.IsSkippable),
// or an endpoint's 4xx other than 429 and 408 (a bad key, a prompt past
// the context length: the same call would fail the same way). Anything
// else is temporary and retried: a 429 after its RetryAfter, a 408 (a
// timeout, decision 4), and every other
// error (the network, a 5xx, a timeout, the Data Service behind the
// backend's config) on the Engine's backoff, within its retry budget.
// Provider mode (claude -p and the like) has no typed status: its
// failures other than a rate limit stay temporary.
func fastModelRetry(err error) (retry reaction.Retry, temporary bool) {
	if fastmodel.IsSkippable(err) {
		return reaction.Retry{}, false
	}
	var rl *provider.RateLimitError
	if errors.As(err, &rl) {
		return reaction.Retry{After: rl.RetryAfter, Err: err}, true
	}
	var se *fastmodel.StatusError
	if errors.As(err, &se) && se.Status >= 400 && se.Status < 500 && se.Status != http.StatusTooManyRequests &&
		se.Status != http.StatusRequestTimeout {
		return reaction.Retry{}, false
	}
	return reaction.Retry{Err: err}, true
}

// digestTurn is one owed turn to digest: its turn_ended seq and delta.
type digestTurn struct {
	seq   int64
	delta string
}

// digestTurns picks the turns a digest covers from owed turn_ended events:
// digest_only turns (a monitor's own forced turns — digesting them could
// let monitor chains self-amplify) and undecodable ones are left out, and
// only the most recent digestTurnCap remain.
func digestTurns(sessionID string, events []contracts.Envelope) []digestTurn {
	var out []digestTurn
	for _, env := range events {
		var p struct {
			Delta      string `json:"delta"`
			DigestOnly bool   `json:"digest_only"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			log.Printf("digest: decode turn_ended payload for %s (seq %d): %v", sessionID, env.Seq, err)
			continue
		}
		if !p.DigestOnly {
			out = append(out, digestTurn{env.Seq, p.Delta})
		}
	}
	if len(out) > digestTurnCap {
		out = out[len(out)-digestTurnCap:]
	}
	return out
}

// compress runs one Fast Model digest of turns, shared by every link on
// subject digesting the same turns (links whose markers sit at the same
// place, or anywhere between the same two turns): the first runs it, the
// others wait for its result. turns are a contiguous run of the subject's
// turns, so their first and last seq name them. A failed compression is
// not kept for later callers.
func (r *DigestReactor) compress(ctx context.Context, deps Deps, subject string, turns []digestTurn) (turndigest.Result, error) {
	k := fmt.Sprintf("%s|%d|%d", subject, turns[0].seq, turns[len(turns)-1].seq)
	r.mu.Lock()
	for key, s := range r.shared {
		select {
		case <-s.done:
			if time.Since(s.at) > sharedDigestTTL {
				delete(r.shared, key)
			}
		default:
		}
	}
	if s, ok := r.shared[k]; ok {
		r.mu.Unlock()
		select {
		case <-s.done:
			return s.res, s.err
		case <-ctx.Done():
			return turndigest.Result{}, ctx.Err()
		}
	}
	s := &sharedDigest{done: make(chan struct{})}
	r.shared[k] = s
	r.mu.Unlock()

	req := turndigest.Request{
		Turns:    make([]turndigest.Turn, len(turns)),
		Audience: turndigest.MonitorPush,
		Kind:     "digest",
		// BudgetTokens deliberately 0: monitors always get a compressed
		// digest (short turns aside, which go verbatim with no model
		// call), and an unconfigured backend degrades to empty, which
		// consumes. Classify deliberately off: no digest content wakes
		// anyone.
	}
	for i, t := range turns {
		req.Turns[i] = turndigest.Turn{Entries: turndigest.Parse(t.delta)}
	}
	s.res, s.err = turndigest.New(deps.FastModel).Digest(fastmodel.WithScope(ctx, fastmodel.Scope{SessionID: subject}), req)
	s.at = time.Now()
	if s.err != nil {
		r.mu.Lock()
		delete(r.shared, k)
		r.mu.Unlock()
	}
	close(s.done)
	return s.res, s.err
}

// deliverDigest POSTs an attributed digest to a monitor child's /inject
// endpoint, retrying a still-starting child's 503 (PostInject). A standalone
// helper (not api.postJSONToChild) because this runs detached from any
// inbound request to proxy a response back to.
func deliverDigest(ctx context.Context, addr, text string, attribution contracts.Attribution) error {
	status, _, err := PostInject(ctx, addr, contracts.InjectRequest{Text: text, Attribution: attribution})
	if err != nil {
		return err
	}
	if status != http.StatusAccepted {
		return fmt.Errorf("status %d", status)
	}
	return nil
}
