package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/drewkidwell/mads/pkg/contracts"
	"github.com/drewkidwell/mads/pkg/dataclient"
	"github.com/drewkidwell/mads/pkg/linkwrap"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
)

// Signal kinds — which attention-worthy event fired on the subject session.
const (
	SignalPermission   = "permission_requested"
	SignalCrash        = "crashed"
	SignalTaskTerminal = "task_terminal"
)

// Signal is one attention-worthy event on a watched session, normalized by
// signalFor from the envelope that carried it.
type Signal struct {
	// Kind selects the notice wording: one of the Signal* constants.
	Kind string
	// Tool is the parked tool's name, and RequestID the request that
	// parked it (SignalPermission only).
	Tool      string
	RequestID string
	// Reason is the crash reason (SignalCrash only).
	Reason string
	// TaskID and ToStatus identify the terminal task (SignalTaskTerminal
	// only).
	TaskID   string
	ToStatus string
	// Seq is the event that carried it.
	Seq int64
}

// signalFor normalizes one signal envelope into a Signal. ok=false means
// the envelope carries no signal (a non-terminal task transition, or an
// undecodable payload).
func signalFor(env contracts.Envelope) (Signal, bool) {
	switch env.Type {
	case contracts.SessionPermissionRequested:
		var p struct {
			RequestID string `json:"request_id"`
			Tool      string `json:"tool"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			log.Printf("signal: decode permission_requested payload for %s (seq %d): %v", env.SessionID, env.Seq, err)
			return Signal{}, false
		}
		return Signal{Kind: SignalPermission, Tool: p.Tool, RequestID: p.RequestID, Seq: env.Seq}, true
	case contracts.SessionCrashed:
		var p struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			log.Printf("signal: decode crashed payload for %s (seq %d): %v", env.SessionID, env.Seq, err)
			return Signal{}, false
		}
		return Signal{Kind: SignalCrash, Reason: p.Reason, Seq: env.Seq}, true
	case contracts.TaskStatusChanged:
		var p struct {
			To string `json:"to"`
		}
		if err := json.Unmarshal(env.Payload, &p); err != nil {
			log.Printf("signal: decode task.status_changed payload for %s (seq %d): %v", env.SessionID, env.Seq, err)
			return Signal{}, false
		}
		// done, blocked, wont_do (the agent may give up early) and
		// needs_review each hand the leader something to act on;
		// ready/in_progress are ordinary motion.
		switch contracts.TaskStatus(p.To) {
		case contracts.StatusDone, contracts.StatusBlocked, contracts.StatusWontDo, contracts.StatusNeedsReview:
		default:
			return Signal{}, false
		}
		return Signal{Kind: SignalTaskTerminal, TaskID: env.TaskID, ToStatus: p.To, Seq: env.Seq}, true
	}
	return Signal{}, false
}

// SignalReactor is the signal reaction (docs/REACTIONS-DESIGN.md,
// "Signals"; the on_signal cadence's push half,
// docs/LINKED-SESSIONS-DESIGN.md decision 4), keyed by link: the subject's
// attention signals past the link's marker are owed to the link's granting
// session once, and only while they are still true:
//
//   - a crash, until the subject starts again (session.provisioning step
//     agent_starting after it);
//   - a permission request, until a session.permission_resolved with its
//     request_id;
//   - a task reaching done, blocked, wont_do or needs_review, while the
//     task exists and its status is still that.
//
// A signal no longer true is consumed silently. Every owed signal for one
// link in one reconcile goes out as ONE notice (decision 6): at most one
// wake, which wakes if any included signal wakes (signalWakes), and closes
// with the NOOP offer only if every included signal would (signalClosing).
// The notice is composed deterministically — no Fast Model call, a signal
// is already one line — and the marker moves once it is delivered or held.
// If neither works (pushFailed) the signals stay owed: a Retry.
//
// per_turn links receive signals too, not just on_signal ones: a
// permission request parks the subject mid-turn, so the turn digest that
// would have reported it may never fire. manual_only links, links without
// the read grant, and the linked_sessions flag off consume. A session's
// implicit hand-raiser over its own pipeline run (decision 6) receives task
// terminals only, attributed to "your pipeline run": that is how the agent
// that launched a run hears its tasks finish or block, and its child is
// woken if dormant (see targetAddr), because a blocked task nobody hears
// about stalls the run. A session can't usefully be told about its own
// parked permission or its own crash, so those are consumed on that link.
type SignalReactor struct {
	jobs *Runner
}

// NewSignalReactor builds the signal reaction over jobs' Deps (the Data
// Service, the session resolver and waker).
func NewSignalReactor(jobs *Runner) *SignalReactor {
	return &SignalReactor{jobs: jobs}
}

func (r *SignalReactor) Name() contracts.Reactor { return contracts.ReactorSignal }

func (r *SignalReactor) Types() []contracts.EventType {
	return []contracts.EventType{contracts.SessionPermissionRequested, contracts.SessionCrashed, contracts.TaskStatusChanged}
}

// Debounce is none: a signal goes out as soon as it fires.
func (r *SignalReactor) Debounce(context.Context) time.Duration { return 0 }

// Keys are every link on env's session as subject, the implicit
// hand-raiser included, for an envelope that carries a signal. Readers
// that receive nothing (no read grant, manual_only) are keys too, so their
// markers keep up. A task terminal no link would hear, on a session with a
// pipeline run in flight, is logged here (warnUnheardTaskTerminal): with
// no reader there is no reconcile to log it.
func (r *SignalReactor) Keys(ctx context.Context, env contracts.Envelope) ([]string, error) {
	sig, ok := signalFor(env)
	if !ok || env.SessionID == "" {
		return nil, nil
	}
	links, err := r.jobs.data.LinksForSession(ctx, env.SessionID)
	if err != nil {
		return nil, err
	}
	var keys []string
	heard := false
	for _, l := range links {
		if l.SubjectSessionID != env.SessionID {
			continue
		}
		keys = append(keys, l.ID)
		if receivesSignals(l) {
			heard = true
		}
	}
	if !heard && sig.Kind == SignalTaskTerminal {
		_ = r.jobs.Run(ctx, func(ctx context.Context, deps Deps) error {
			warnUnheardTaskTerminal(ctx, deps, env.SessionID, sig, "no reader")
			return nil
		})
	}
	return keys, nil
}

// receivesSignals reports whether l is pushed signals at all: a read link
// that isn't manual_only.
func receivesSignals(l contracts.Link) bool {
	return l.HasGrant(contracts.GrantRead) && l.Cadence != contracts.CadenceManualOnly
}

// Subject is the link's subject session (the implicit hand-raiser's is its
// own session).
func (r *SignalReactor) Subject(ctx context.Context, key string) (string, error) {
	l, err := r.jobs.data.Link(ctx, key)
	if err != nil {
		return "", err
	}
	return l.SubjectSessionID, nil
}

// Reconcile sends link key's still-true owed signals as one notice.
func (r *SignalReactor) Reconcile(ctx context.Context, key string, owed reaction.Owed) reaction.Outcome {
	var out reaction.Outcome
	if err := r.jobs.Run(ctx, func(ctx context.Context, deps Deps) error {
		out = r.reconcile(ctx, deps, key, owed)
		return nil
	}); err != nil {
		return reaction.Retry{Err: err}
	}
	return out
}

func (r *SignalReactor) reconcile(ctx context.Context, deps Deps, key string, owed reaction.Owed) reaction.Outcome {
	through := owed.Through()
	consume := reaction.Consumed{Through: through}

	link, err := deps.Data.Link(ctx, key)
	if errors.Is(err, dataclient.ErrNotFound) {
		return reaction.Consumed{Through: through, Moved: true} // deleted: its marker went with it
	}
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("signal: load link: %w", err)}
	}
	cfg, err := deps.Data.Config(ctx)
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("signal: load config: %w", err)}
	}
	if !cfg.FeatureFlags.LinkedSessions || !receivesSignals(link) {
		return consume
	}
	subject := link.SubjectSessionID

	var sigs []Signal
	for _, env := range owed.Events {
		sig, ok := signalFor(env)
		if !ok || (link.Implicit && sig.Kind != SignalTaskTerminal) {
			continue
		}
		sigs = append(sigs, sig)
	}
	if len(sigs) == 0 {
		return consume
	}
	sigs, tasks, err := stillTrue(ctx, deps, subject, sigs)
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("signal: check what is still true: %w", err)}
	}
	if len(sigs) == 0 {
		return consume // all of them resolved since: nothing to say
	}
	if deps.Resolver == nil {
		warnUnheard(ctx, deps, subject, sigs, "no session resolver")
		return consume
	}
	sess, err := deps.Data.Session(ctx, subject)
	if errors.Is(err, dataclient.ErrNotFound) {
		return consume // the subject was deleted mid-flight
	}
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("signal: load session: %w", err)}
	}

	lines := make([]string, len(sigs))
	wake, closing := false, noopInstruction
	for i, sig := range sigs {
		lines[i] = signalNotice(sig, tasks[sig.TaskID])
		wake = wake || signalWakes(sig)
		if signalClosing(sig, link.Implicit) == "" {
			closing = ""
		}
	}
	source := sess.Name
	if link.Implicit {
		// Granting == subject for an implicit hand-raiser, so the session's
		// own name would read as a message from itself; name the source
		// what it actually is.
		source = implicitSourceName
	}
	switch wakeMonitor(ctx, deps, link, source, strings.Join(lines, "\n\n"), closing, wake) {
	case pushFailed:
		warnUnheard(ctx, deps, subject, sigs, fmt.Sprintf("reader link %s unreachable", link.ID))
		return reaction.Retry{Err: fmt.Errorf("signal: link %s: neither delivered nor held", link.ID)}
	case pushDeferred:
		// Held for a start is heard for an informational notice; one that
		// needed a wake and couldn't get it is still unheard.
		if wake {
			warnUnheard(ctx, deps, subject, sigs, fmt.Sprintf("reader link %s not woken; held for its next start", link.ID))
		}
	}
	return consume
}

// stillTrue keeps the signals that are still true now, in order, and
// returns the terminal tasks they name (for the notice). A task with
// several owed terminals keeps only its latest still-true one. Costs at
// most one events read for starts (crashes and permissions), one for
// permission answers, and one task
// read per distinct task, each only when such a signal is owed.
func stillTrue(ctx context.Context, deps Deps, subject string, sigs []Signal) ([]Signal, map[string]contracts.Task, error) {
	var firstCrash, firstPermission int64
	latestTerminal := map[string]int64{} // task id -> seq of its latest owed terminal
	for _, s := range sigs {
		switch s.Kind {
		case SignalCrash:
			if firstCrash == 0 {
				firstCrash = s.Seq
			}
		case SignalPermission:
			if firstPermission == 0 {
				firstPermission = s.Seq
			}
		case SignalTaskTerminal:
			latestTerminal[s.TaskID] = s.Seq
		}
	}

	// A start since a crash means it recovered; a start since a permission
	// request means the request died with the run that asked it (a new
	// run never answers an old run's prompt), so it is resolved too.
	var lastStart int64
	if since := minPositive(firstCrash, firstPermission); since > 0 {
		var err error
		if lastStart, err = lastAgentStart(ctx, deps.Data, subject, since); err != nil {
			return nil, nil, err
		}
	}
	resolved := map[string]bool{}
	if firstPermission > 0 {
		err := eachEvent(ctx, deps.Data, firstPermission, subject, contracts.SessionPermissionResolved, func(env contracts.Envelope) {
			var p struct {
				RequestID string `json:"request_id"`
			}
			if json.Unmarshal(env.Payload, &p) == nil && p.RequestID != "" {
				resolved[p.RequestID] = true
			}
		})
		if err != nil {
			return nil, nil, err
		}
	}
	tasks := map[string]contracts.Task{}
	for id := range latestTerminal {
		task, err := deps.Data.Task(ctx, id)
		if errors.Is(err, dataclient.ErrNotFound) {
			continue // deleted: nothing to report
		}
		if err != nil {
			return nil, nil, fmt.Errorf("load task %s: %w", id, err)
		}
		tasks[id] = task
	}

	var out []Signal
	for _, s := range sigs {
		switch s.Kind {
		case SignalCrash:
			if s.Seq < lastStart {
				continue // started since: recovered
			}
		case SignalPermission:
			if resolved[s.RequestID] || s.Seq < lastStart {
				continue // answered, or its run is gone
			}
		case SignalTaskTerminal:
			task, ok := tasks[s.TaskID]
			if !ok || latestTerminal[s.TaskID] != s.Seq || string(task.Status) != s.ToStatus {
				continue
			}
		}
		out = append(out, s)
	}
	return out, tasks, nil
}

// minPositive is the smaller of a and b that is above 0, or 0.
func minPositive(a, b int64) int64 {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	}
	return min(a, b)
}

// lastAgentStart is the seq of sessionID's latest start past since — a
// session.provisioning event with step agent_starting, which the session's
// runner appends once its harness has started — or 0 if it hasn't started
// since. Reads every provisioning event past since (a handful per start).
func lastAgentStart(ctx context.Context, data *dataclient.Client, sessionID string, since int64) (int64, error) {
	var last int64
	err := eachEvent(ctx, data, since, sessionID, contracts.SessionProvisioning, func(env contracts.Envelope) {
		var p contracts.SessionProvisioningPayload
		if json.Unmarshal(env.Payload, &p) == nil && p.Step == "agent_starting" {
			last = env.Seq
		}
	})
	return last, err
}

// eventsBatch is the Data Service's one-shot events batch cap: a full page
// means there may be more.
const eventsBatch = 500

// eachEvent hands fn every sessionID event of type t past since, oldest
// first, paging past the Data Service's batch cap.
func eachEvent(ctx context.Context, data *dataclient.Client, since int64, sessionID string, t contracts.EventType, fn func(contracts.Envelope)) error {
	for {
		page, err := data.Events(ctx, since, sessionID, []string{string(t)})
		if err != nil {
			return err
		}
		for _, env := range page {
			fn(env)
		}
		if len(page) < eventsBatch {
			return nil
		}
		since = page[len(page)-1].Seq
	}
}

// warnUnheard logs each task terminal in sigs that reached no one
// (warnUnheardTaskTerminal).
func warnUnheard(ctx context.Context, deps Deps, sessionID string, sigs []Signal, why string) {
	for _, s := range sigs {
		warnUnheardTaskTerminal(ctx, deps, sessionID, s, why)
	}
}

// signalWakes reports whether sig needs the recipient's action and so wakes
// a sleeping one: a permission request, a crash, or a task that is blocked,
// won't-do or waiting on review. A done task is informational and defers
// until the recipient next starts (docs/LINKED-SESSIONS-DESIGN.md, "Delivery
// to sleeping sessions").
func signalWakes(sig Signal) bool {
	return sig.Kind != SignalTaskTerminal || sig.ToStatus != string(contracts.StatusDone)
}

// signalClosing is the NOOP offer (or none) that ends sig's notice on one
// link. For a leader's link only a done task is plausibly "nothing to do";
// every other terminal asks the leader for a decision, so offering NOOP
// there would invite the exact dismissal it exists to prevent. An implicit
// hand-raiser is the pipeline-running session hearing about its own run's
// tasks: review, won't-do and done mostly move along without it, so only a
// blocked task, which stalls the run, withholds NOOP (2026-10-19).
func signalClosing(sig Signal, implicit bool) string {
	if sig.Kind != SignalTaskTerminal {
		return noopInstruction
	}
	if implicit {
		if sig.ToStatus == string(contracts.StatusBlocked) {
			return ""
		}
		return noopInstruction
	}
	if sig.ToStatus == string(contracts.StatusDone) {
		return noopInstruction
	}
	return ""
}

// warnUnheardTaskTerminal logs, loudly, a task terminal that reached no one
// on a session with a pipeline run in flight. That combination is how a
// blocked task stalls a run unnoticed, and before this log it completed as
// an ordinary, silent job. A terminal on a session with no running pipeline
// (an interactive session finishing its own task, nobody watching) is
// normal and stays quiet.
func warnUnheardTaskTerminal(ctx context.Context, deps Deps, sessionID string, sig Signal, why string) {
	if sig.Kind != SignalTaskTerminal || !pipelineRunning(ctx, deps, sessionID) {
		return
	}
	log.Printf("signal: no reader for terminal task %s (now %s) on session %s, which has an active pipeline run (%s) — %s task will go unnoticed",
		sig.TaskID, sig.ToStatus, sessionID, why, sig.ToStatus)
}

// pipelineRunning reports whether sessionID has a pipeline run in flight:
// one the Router supervises (deps.Resolver as a PipelineTracker), or an
// external engine such as a CLI `mads run`, seen through a live task lease.
func pipelineRunning(ctx context.Context, deps Deps, sessionID string) bool {
	if pt, ok := deps.Resolver.(PipelineTracker); ok && pt.HasPipeline(sessionID) {
		return true
	}
	live, err := deps.Data.SessionActiveLease(ctx, sessionID)
	if err != nil {
		log.Printf("signal: check active lease for %s: %v", sessionID, err)
		return false
	}
	return live
}

// implicitSourceName is the attribution source for pushes over a session's
// implicit hand-raiser: the run, not the session's own name.
const implicitSourceName = "your pipeline run"

// noopInstruction closes monitor-facing pushes that may need no action
// (per-turn digests, permission and crash wakes, done-task wakes) so a monitor with nothing to do can answer in one cheap,
// recognizable token — the UI collapses digest-attributed turns answered
// with exactly NOOP into a quiet-check chip instead of transcript clutter.
const noopInstruction = NoopInstruction

// NoopInstruction is noopInstruction for callers outside this package.
const NoopInstruction = "\n\n(If nothing here needs your action, reply with exactly NOOP.)"

// wakeMonitor delivers text to link l's granting session as a forced,
// digest-attributed turn. A wake carries the link's whole on_signal mailbox
// backlog as context — the monitor catches up on what accumulated between
// wakes in the same forced turn the wake itself pays for (deferred pushes
// are not part of it: they replay when the session starts, FlushDeferred).
// The backlog is drained only once delivery is possible (address resolved);
// on delivery failure it is re-queued so it isn't lost, at the cost of a
// possible interleave with digests appended meanwhile. wake says a dormant
// recipient must be started for this push (targetAddr); without it, or when
// it can't be started, the push is deferred to the recipient's next start
// instead of dropped. Returns what happened to the push.
// closing is appended last (noopInstruction, or "" for a wake that must be
// acted on, not dismissed). Best-effort: one monitor's failure must not
// affect the others.
func wakeMonitor(ctx context.Context, deps Deps, l contracts.Link, sourceName, text, closing string, wake bool) pushOutcome {
	attribution := contracts.Attribution{
		LinkID: l.ID, SourceName: sourceName, DigestAttributed: true,
		Kind: linkwrap.KindSignal, Relation: linkwrap.ToGranting(l),
	}
	addr, ok := targetAddr(ctx, deps, l, wake)
	if !ok {
		if deferPush(ctx, deps, l, text, closing != "", attribution) {
			return pushDeferred
		}
		return pushFailed
	}
	body := text
	backlog, err := deps.Data.DrainLinkDigests(ctx, l.ID)
	if err != nil {
		log.Printf("wake: drain mailbox for link %s: %v", l.ID, err)
		backlog = nil
	}
	if len(backlog) > 0 {
		body = text + "\n\n" + renderBacklog(backlog)
	}
	body += closing
	if err := deliverDigest(ctx, addr, body, attribution); err != nil {
		log.Printf("wake: deliver to %s via link %s: %v", l.GrantingSessionID, l.ID, err)
		for _, d := range backlog {
			if err := deps.Data.AppendLinkDigest(ctx, l.ID, d); err != nil {
				log.Printf("wake: requeue mailbox digest for link %s: %v", l.ID, err)
			}
		}
		return pushFailed
	}
	return pushDelivered
}

// pushOutcome is what wakeMonitor did with a push.
type pushOutcome int

const (
	pushFailed    pushOutcome = iota // neither delivered nor stored
	pushDeferred                     // stored for the recipient's next start
	pushDelivered                    // injected into a live child
)

// targetAddr resolves the live child address of link l's granting session.
// A recipient that isn't running is woken through deps.Waker (the same wake
// a composer send gets) when wake is set, or when l is the implicit
// hand-raiser: the run's own session is the one agent that has to hear about
// its own run. The forced turn stays digest-attributed, so the UI treats it
// as a push rather than the user's own message. Otherwise, or when the wake
// fails, the caller defers the push (deferPush) rather than dropping it.
func targetAddr(ctx context.Context, deps Deps, l contracts.Link, wake bool) (string, bool) {
	if addr, ok := deps.Resolver.SessionAddr(l.GrantingSessionID); ok {
		return addr, true
	}
	if !wake && !l.Implicit || deps.Waker == nil {
		return "", false
	}
	addr, err := deps.Waker.WakeSession(ctx, l.GrantingSessionID)
	if err != nil {
		log.Printf("wake: start %s for link %s: %v", l.GrantingSessionID, l.ID, err)
		return "", false
	}
	return addr, true
}

// renderBacklog renders a drained mailbox as the catch-up section of a
// signal wake, oldest first, each entry prefixed with its turn anchors
// when known.
func renderBacklog(digests []contracts.LinkDigest) string {
	var b strings.Builder
	b.WriteString("Activity since your last update:")
	for _, d := range digests {
		b.WriteString("\n\n")
		b.WriteString(anchorPrefix(d))
		b.WriteString(d.Text)
	}
	return b.String()
}

// anchorPrefix is d's turn anchors as a "[turns a-b] " lead-in, or "" when
// none are known.
func anchorPrefix(d contracts.LinkDigest) string {
	switch {
	case d.FromTurn > 0 && d.ToTurn > d.FromTurn:
		return fmt.Sprintf("[turns %d-%d] ", d.FromTurn, d.ToTurn)
	case d.FromTurn > 0:
		return fmt.Sprintf("[turn %d] ", d.FromTurn)
	}
	return ""
}

// signalNotice renders sig as the one line (plus an optional blocker line
// and request) a reader receives. task is the terminal task, as loaded by
// stillTrue (SignalTaskTerminal only).
func signalNotice(sig Signal, task contracts.Task) string {
	switch sig.Kind {
	case SignalPermission:
		return fmt.Sprintf("Waiting on permission to use %s.", sig.Tool)
	case SignalCrash:
		return fmt.Sprintf("The session crashed: %s", sig.Reason)
	}
	text := fmt.Sprintf("Task %q is now %s.", task.Title, sig.ToStatus)
	switch contracts.TaskStatus(sig.ToStatus) {
	case contracts.StatusBlocked:
		for i := len(task.Notes) - 1; i >= 0; i-- {
			if task.Notes[i].Type == contracts.NoteBlocker {
				text += fmt.Sprintf("\nBlocker: %s", task.Notes[i].Content)
				break
			}
		}
		text += "\n\nThis needs you: unblock it, or decide what should change."
	case contracts.StatusWontDo:
		text += "\n\nThe agent gave up on it. Decide whether that was right, and reopen or redirect it if not."
	case contracts.StatusNeedsReview:
		text += "\n\nIt is waiting on your review."
	}
	return text
}
