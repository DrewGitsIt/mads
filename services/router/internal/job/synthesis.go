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
	"github.com/drewkidwell/mads/providers/fastmodel"
	"github.com/drewkidwell/mads/services/router/internal/reaction"
)

// writeToolKeywords/confirmationPhrases mirror
// services/session/internal/synth/engine.go's high-value trigger heuristics
// (spec §4): a write-tool use or a user confirmation phrase always fires,
// no debounce-tier distinction needed at this layer.
var writeToolKeywords = []string{"write", "edit", "bash", "apply_patch"}
var confirmationPhrases = []string{
	"looks good", "lgtm", "yes exactly", "yes, exactly", "ship it", "go ahead",
	"that works", "confirmed", "let's do that", "sounds good", "approved",
}

// mediumValueToolThreshold is the medium-value trigger (spec §4): several
// tool uses in one turn with no explicit write or confirmation, still worth
// synthesizing.
const mediumValueToolThreshold = 3

// substantive reports whether delta — one rendered turn, in
// services/session/internal/runner/digest.go's "user: "/"assistant: "/
// "tool: name path" line shape — is worth synthesizing. Cheap string/shape
// checks only, no model call to decide (spec's trigger heuristics).
func substantive(delta string) bool {
	toolCount := 0
	lower := strings.ToLower(delta)
	for _, line := range strings.Split(lower, "\n") {
		if !strings.HasPrefix(line, "tool: ") {
			continue
		}
		toolCount++
		fields := strings.Fields(strings.TrimPrefix(line, "tool: "))
		if len(fields) == 0 {
			continue
		}
		for _, kw := range writeToolKeywords {
			if strings.Contains(fields[0], kw) {
				return true
			}
		}
	}
	for _, phrase := range confirmationPhrases {
		if strings.Contains(lower, phrase) {
			return true
		}
	}
	return toolCount >= mediumValueToolThreshold
}

// turnDelta is a session.turn_ended envelope's rendered turn ("" if
// undecodable).
func turnDelta(env contracts.Envelope) string {
	var p struct {
		Delta string `json:"delta"`
	}
	if err := json.Unmarshal(env.Payload, &p); err != nil {
		log.Printf("synthesis: decode turn_ended payload for %s (seq %d): %v", env.SessionID, env.Seq, err)
	}
	return p.Delta
}

// SynthesisReactor is the task synthesis reaction (docs/REACTIONS-DESIGN.md,
// "Synthesis"; spec §4), keyed by session: the session's substantive
// turn_ended events past its marker are owed one synthesis, debounced by
// Config.SynthesisDebounceMS so a burst of turns is one Fast Model call.
// The Fast Model is prompted for create_task/add_note/update_task changes,
// each persisted as a Proposal — never a direct task/note write;
// auto_approve (a config-level power-user preference) applies each
// proposal immediately after creation.
//
// Synthesis runs only with a Fast Model endpoint configured (a resolved
// BaseURL), as before the Engine: provider mode (`claude -p` and the like)
// serves titles and digests but would spend tokens on every substantive
// turn, so without an endpoint the owed turns are consumed with no call.
//
// Failures follow decision 4: no Fast Model backend configured, or output
// that never parsed, consumes the owed turns with nothing proposed (it
// used to stay dormant and replay everything on the first boot that had a
// backend); a rate limit, the network or the Data Service is a Retry. The
// proposals are written before the marker moves, so a Router crash between
// the two can propose one batch twice — the one accepted at-least-once
// gap. A failed write after some proposals landed consumes rather than
// retries, so a retry can't duplicate those.
type SynthesisReactor struct {
	jobs    *Runner
	resolve FastModelResolver
}

// FastModelResolver resolves the Fast Model's current configuration, as
// main.go's resolveFastModel does for fastmodel.NewDynamic.
type FastModelResolver func(ctx context.Context) (fastmodel.DynamicConfig, error)

// NewSynthesisReactor builds the synthesis reaction over jobs' Deps (the
// Data Service, the Fast Model). resolve gates it on a configured
// endpoint; nil reads as no endpoint (synthesis off).
func NewSynthesisReactor(jobs *Runner, resolve FastModelResolver) *SynthesisReactor {
	return &SynthesisReactor{jobs: jobs, resolve: resolve}
}

// endpointConfigured reports whether the Fast Model resolves to an
// endpoint (a BaseURL): the only mode synthesis runs in.
func (r *SynthesisReactor) endpointConfigured(ctx context.Context) (bool, error) {
	if r.resolve == nil {
		return false, nil
	}
	cfg, err := r.resolve(ctx)
	if err != nil {
		return false, err
	}
	return cfg.BaseURL != "", nil
}

func (r *SynthesisReactor) Name() contracts.Reactor { return contracts.ReactorSynthesis }

func (r *SynthesisReactor) Types() []contracts.EventType {
	return []contracts.EventType{contracts.TurnEnded}
}

// Debounce collapses a burst of a session's turns into one synthesis
// (Config.SynthesisDebounceMS, read live).
func (r *SynthesisReactor) Debounce(ctx context.Context) time.Duration {
	cfg, err := r.jobs.data.Config(ctx)
	if err != nil {
		log.Printf("synthesis: load config for the debounce: %v", err)
		return 0
	}
	return time.Duration(cfg.SynthesisDebounceMS) * time.Millisecond
}

// Keys is env's session, for a substantive turn: an ordinary turn neither
// triggers a synthesis nor restarts a pending one's debounce (it is
// consumed by the next reconcile).
func (r *SynthesisReactor) Keys(_ context.Context, env contracts.Envelope) ([]string, error) {
	if env.SessionID == "" || !substantive(turnDelta(env)) {
		return nil, nil
	}
	return []string{env.SessionID}, nil
}

// Subject is the session itself.
func (r *SynthesisReactor) Subject(_ context.Context, key string) (string, error) {
	return key, nil
}

// Reconcile synthesizes session key's owed substantive turns into
// proposals.
func (r *SynthesisReactor) Reconcile(ctx context.Context, key string, owed reaction.Owed) reaction.Outcome {
	var out reaction.Outcome
	if err := r.jobs.Run(ctx, func(ctx context.Context, deps Deps) error {
		out = r.reconcile(ctx, deps, key, owed)
		return nil
	}); err != nil {
		return reaction.Retry{Err: err}
	}
	return out
}

func (r *SynthesisReactor) reconcile(ctx context.Context, deps Deps, sessionID string, owed reaction.Owed) reaction.Outcome {
	through := owed.Through()
	consume := reaction.Consumed{Through: through}
	var turns []string
	for _, env := range owed.Events {
		if d := turnDelta(env); substantive(d) {
			turns = append(turns, d)
		}
	}
	if len(turns) == 0 {
		return consume
	}
	switch on, err := r.endpointConfigured(ctx); {
	case err != nil:
		return reaction.Retry{Err: fmt.Errorf("synthesis: resolve the fast model: %w", err)}
	case !on:
		return consume // no endpoint: synthesis is off, the turns are not saved for later
	}
	if _, err := deps.Data.Session(ctx, sessionID); err != nil {
		if errors.Is(err, dataclient.ErrNotFound) {
			return reaction.Consumed{Through: through, Moved: true} // deleted: its marker went with it
		}
		return reaction.Retry{Err: fmt.Errorf("synthesis: load session: %w", err)}
	}
	tasks, err := deps.Data.Tasks(ctx, sessionID, "")
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("synthesis: load tasks: %w", err)}
	}
	activeTaskID := mostRecentInProgress(tasks)

	var draft SynthesisDraft
	prompt := BuildSynthesisPrompt(turns, tasks, activeTaskID)
	if _, err := deps.FastModel.Do(fastmodel.WithScope(ctx, fastmodel.Scope{SessionID: sessionID}), fastmodel.Job{System: synthesisSystemPrompt, Prompt: prompt, Kind: "synthesis"}, &draft); err != nil {
		if retry, temporary := fastModelRetry(fmt.Errorf("synthesis: fast model: %w", err)); temporary {
			return retry
		}
		log.Printf("synthesis: %s: %v; turns through seq %d consumed, nothing proposed", sessionID, err, through)
		return consume
	}
	cfg, err := deps.Data.Config(ctx)
	if err != nil {
		return reaction.Retry{Err: fmt.Errorf("synthesis: load config: %w", err)}
	}

	written := 0
	propose := func(p *contracts.Proposal) error {
		if err := proposeAndMaybeApprove(ctx, deps, p, cfg.SynthesisAutoApprove); err != nil {
			return err
		}
		written++
		return nil
	}
	if err := proposeDraft(draft, sessionID, activeTaskID, propose); err != nil {
		if written == 0 {
			return reaction.Retry{Err: err}
		}
		log.Printf("synthesis: %s: %v after %d proposal(s); turns through seq %d consumed, the rest dropped", sessionID, err, written, through)
	}
	return consume
}

// proposeDraft hands each of draft's changes to write as a Proposal,
// stopping at the first error.
func proposeDraft(draft SynthesisDraft, sessionID, activeTaskID string, write func(*contracts.Proposal) error) error {
	for _, ct := range draft.CreateTasks {
		if err := write(&contracts.Proposal{
			SessionID: sessionID,
			Type:      contracts.ProposalCreateTask,
			Task: &contracts.ProposedTask{
				Title: ct.Title, Description: ct.Description,
				AcceptanceCriteria: ct.AcceptanceCriteria, Scope: ct.Scope,
			},
		}); err != nil {
			return err
		}
	}
	// add_notes/update_tasks both target the active task; with none, there
	// is nothing to attach them to, so they're dropped rather than guessed
	// onto an unrelated task.
	if activeTaskID == "" {
		return nil
	}
	for _, an := range draft.AddNotes {
		if err := write(&contracts.Proposal{
			SessionID: sessionID,
			Type:      contracts.ProposalAddNote,
			TaskID:    activeTaskID,
			Note:      &contracts.ProposedNote{Type: an.Type, Content: an.Content},
		}); err != nil {
			return err
		}
	}
	for _, ut := range draft.UpdateTasks {
		if err := write(&contracts.Proposal{
			SessionID: sessionID,
			Type:      contracts.ProposalUpdateTask,
			TaskID:    activeTaskID,
			Update: &contracts.ProposedTaskUpdate{
				Title: ut.Title, Description: ut.Description,
				AcceptanceCriteria: ut.AcceptanceCriteria, Scope: ut.Scope,
			},
		}); err != nil {
			return err
		}
	}
	return nil
}

// proposeAndMaybeApprove persists p and, when autoApprove is set, applies it
// immediately through the same Approve path a manual review would use.
func proposeAndMaybeApprove(ctx context.Context, deps Deps, p *contracts.Proposal, autoApprove bool) error {
	if err := deps.Data.CreateProposal(ctx, p); err != nil {
		return fmt.Errorf("synthesis: create proposal: %w", err)
	}
	if autoApprove {
		if _, err := deps.Data.ApproveProposal(ctx, p.ID); err != nil {
			return fmt.Errorf("synthesis: auto-approve proposal %s: %w", p.ID, err)
		}
	}
	return nil
}

// mostRecentInProgress returns the most recently touched in_progress task
// (spec §4's active-task definition), or "" when none is in progress.
func mostRecentInProgress(tasks []contracts.Task) string {
	var best contracts.Task
	found := false
	for _, t := range tasks {
		if t.Status != contracts.StatusInProgress {
			continue
		}
		if !found || t.UpdatedAt.After(best.UpdatedAt) {
			best, found = t, true
		}
	}
	if !found {
		return ""
	}
	return best.ID
}
