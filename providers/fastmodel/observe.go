package fastmodel

import (
	"context"
	"errors"
	"time"

	"github.com/drewkidwell/mads/providers/provider"
)

// UnlabeledKind is the Job.Kind a call reports when its caller set none.
const UnlabeledKind = "unlabeled"

// EndpointProvider is the CallRecord.Provider of a call that went to the
// OpenAI-compatible endpoint rather than a registered provider.
const EndpointProvider = "endpoint"

// Outcome is how one Do/DoText call ended.
type Outcome string

const (
	// OutcomeOK: the call returned usable output (possibly after retries).
	OutcomeOK Outcome = "ok"
	// OutcomeUnusableOutput: every attempt's reply was unparseable or
	// failed validation (ErrUnusableOutput).
	OutcomeUnusableOutput Outcome = "unusable_output"
	// OutcomeToolUse: attempts ran out and the last one was a completion
	// the provider stopped because the model reached for a tool
	// (provider.CompleteToolUseError) — also ErrUnusableOutput to callers.
	OutcomeToolUse Outcome = "tool_use"
	// OutcomeTransportError: the backend failed (process exit, HTTP error,
	// rate limit, cancellation) — never retried.
	OutcomeTransportError Outcome = "transport_error"
	// OutcomeUnconfigured: no backend was selected (ErrBackendUnconfigured).
	OutcomeUnconfigured Outcome = "unconfigured"
)

// ToolUseStop is one attempt the provider stopped because the model reached
// for a tool.
type ToolUseStop struct {
	Tool string
	// Refused: the provider refused the call; false means the harness ran
	// it without asking.
	Refused bool
}

// CallRecord is what one Do/DoText call reports to an Observer: enough to
// tell, from the event log, when a provider proves bad at Fast Model jobs.
type CallRecord struct {
	// Kind is Job.Kind, or UnlabeledKind.
	Kind string
	// Provider is the registered provider that served the call, or
	// EndpointProvider; empty when nothing resolved (off, unconfigured
	// with no provider) or the transport doesn't say (NewWithBackend).
	Provider string
	// Model is the model the backend reported, else the one requested
	// (empty = the backend's default).
	Model string
	// SessionID and JobID come from the call's context (WithScope).
	SessionID string
	JobID     string
	Outcome   Outcome
	// Attempts is how many backend calls the job made.
	Attempts int
	// ToolUses lists every attempt stopped for a tool call, in order —
	// including ones a later attempt recovered from.
	ToolUses []ToolUseStop
	Latency  time.Duration
	// InputTokens/OutputTokens sum every attempt.
	InputTokens  int
	OutputTokens int
	// CacheCreationInputTokens/CacheReadInputTokens are the prompt-cache
	// halves a provider bills apart from InputTokens (claude-code): without
	// them a cached call's real context is understated.
	CacheCreationInputTokens int
	CacheReadInputTokens     int
	// Error is the final error's text for any outcome but OK.
	Error string
}

// Observer receives one CallRecord per Do/DoText call, after it ends, on
// the caller's goroutine. It must not block for long; ctx is the call's
// own (possibly already cancelled) context.
type Observer func(ctx context.Context, rec CallRecord)

// SetObserver installs o (nil removes it). Call it before the Runner is
// shared: it isn't synchronized with in-flight calls.
func (r *Runner) SetObserver(o Observer) { r.observer = o }

// Scope is the session and job a Fast Model call runs on behalf of.
type Scope struct {
	SessionID string
	JobID     string
}

type scopeKey struct{}

// WithScope attaches s to ctx; CallRecords made under it carry s. A field
// left empty in s keeps the value of any scope ctx already has.
func WithScope(ctx context.Context, s Scope) context.Context {
	prev := ScopeFrom(ctx)
	if s.SessionID == "" {
		s.SessionID = prev.SessionID
	}
	if s.JobID == "" {
		s.JobID = prev.JobID
	}
	return context.WithValue(ctx, scopeKey{}, s)
}

// ScopeFrom returns the Scope attached to ctx, if any.
func ScopeFrom(ctx context.Context) Scope {
	s, _ := ctx.Value(scopeKey{}).(Scope)
	return s
}

// target is which provider and model served one backend call.
type target struct {
	provider string
	model    string
}

// targetBackend is a Backend that can say what served each call. The
// package's own transports implement it; a Backend passed to NewWithBackend
// that doesn't reports an empty Provider.
type targetBackend interface {
	completeTarget(ctx context.Context, system, prompt, model string) (string, provider.Usage, target, error)
}

// call is one in-flight Do/DoText's accounting.
type call struct {
	r     *Runner
	ctx   context.Context
	start time.Time
	rec   CallRecord
}

func (r *Runner) begin(ctx context.Context, job Job) *call {
	kind := job.Kind
	if kind == "" {
		kind = UnlabeledKind
	}
	s := ScopeFrom(ctx)
	return &call{r: r, ctx: ctx, start: time.Now(), rec: CallRecord{Kind: kind, SessionID: s.SessionID, JobID: s.JobID}}
}

// attempt runs one backend call and accounts for it.
func (c *call) attempt(system, prompt, model string) (string, provider.Usage, error) {
	c.rec.Attempts++
	var (
		text  string
		usage provider.Usage
		tgt   = target{model: model}
		err   error
	)
	if tb, ok := c.r.backend.(targetBackend); ok {
		text, usage, tgt, err = tb.completeTarget(c.ctx, system, prompt, model)
	} else {
		text, usage, err = c.r.backend.Complete(c.ctx, system, prompt, model)
	}
	c.rec.InputTokens += usage.InputTokens
	c.rec.OutputTokens += usage.OutputTokens
	c.rec.CacheCreationInputTokens += usage.CacheCreationInputTokens
	c.rec.CacheReadInputTokens += usage.CacheReadInputTokens
	if tgt.provider != "" {
		c.rec.Provider = tgt.provider
	}
	switch {
	case usage.Model != "":
		c.rec.Model = usage.Model
	case c.rec.Model == "":
		c.rec.Model = tgt.model
	}
	var toolUse *provider.CompleteToolUseError
	if errors.As(err, &toolUse) {
		c.rec.ToolUses = append(c.rec.ToolUses, ToolUseStop{Tool: toolUse.Tool, Refused: toolUse.Refused})
	}
	return text, usage, err
}

// end classifies the call's final error, reports it, and returns err.
// lastToolUse says whether the final attempt was a tool-use stop.
func (c *call) end(err error, lastToolUse bool) error {
	c.rec.Latency = time.Since(c.start)
	switch {
	case err == nil:
		c.rec.Outcome = OutcomeOK
	case errors.Is(err, ErrBackendUnconfigured):
		c.rec.Outcome = OutcomeUnconfigured
	case errors.Is(err, ErrUnusableOutput) && lastToolUse:
		c.rec.Outcome = OutcomeToolUse
	case errors.Is(err, ErrUnusableOutput):
		c.rec.Outcome = OutcomeUnusableOutput
	default:
		c.rec.Outcome = OutcomeTransportError
	}
	if err != nil {
		c.rec.Error = err.Error()
	}
	if c.r.observer != nil {
		c.r.observer(c.ctx, c.rec)
	}
	return err
}
