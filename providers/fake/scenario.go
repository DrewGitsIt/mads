package fake

import (
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/drewkidwell/mads/providers/provider"
)

// Scenario scripts the fake agent. Rules are matched in order against each
// incoming prompt; the first match runs. Prompts no rule matches fall through
// to the built-in dialect (echo/slow/recall/crash/ratelimit), so a fake with
// any scenario still passes conformance.
type Scenario struct {
	Name   string           `yaml:"name"`
	Models []provider.Model `yaml:"models,omitempty"` // replaces the default list when set
	Rules  []Rule           `yaml:"rules,omitempty"`
	// RefAnnounce selects when a fresh session's ref becomes knowable —
	// models the timing variance across real providers (BehaviorRefAnnounce)
	// for conformance and runner tests. The zero value, RefAnnounceOnFirstTurn,
	// matches the fake's long-standing default behavior.
	RefAnnounce RefAnnounceTiming `yaml:"ref_announce,omitempty"`
	// LocateRef scripts provider.SessionLocator support (see LocatingFake):
	// the ref LocateSession returns once LocateDelay elapses. Empty models a
	// locate attempt that never finds a match — a scenario that wants "no
	// SessionLocator at all" should use plain Fake (NewWithScenario) instead
	// of LocatingFake, since Go interface satisfaction can't be toggled at
	// runtime on a single type.
	LocateRef string `yaml:"locate_ref,omitempty"`
	// LocateDelay simulates the latency of a real locate scan (history.jsonl
	// / transcript polling) before LocateSession resolves.
	LocateDelay time.Duration `yaml:"locate_delay,omitempty"`
	// AnnounceOneShotRef, when true, makes OneShot announce
	// provider.EventSessionRef (via req.OnEvent, as soon as the ref is known)
	// and back that ref with a Transcript(ref) history — modeling a provider
	// whose one-shot invocations also leave an inspectable transcript (e.g.
	// claude-code's session_id riding the stream-json wire). The zero value
	// (false) is the fake's original OneShot behavior: no ref, no transcript,
	// exactly "a provider with no announcement mechanism" — the case the
	// drill-in's raw-log fallback exists for.
	AnnounceOneShotRef bool `yaml:"announce_one_shot_ref,omitempty"`
	// BackgroundShapes replaces or adds to the built-in BackgroundShapes,
	// by name, for this scenario's Background steps.
	BackgroundShapes map[string]BackgroundShape `yaml:"background_shapes,omitempty"`
}

// RefAnnounceTiming selects when a fake session's ref becomes knowable.
type RefAnnounceTiming string

const (
	// RefAnnounceOnFirstTurn announces only once the first turn begins (the
	// fake's original modeling of providers/claudecode's stream-json: a
	// fresh session's real id is learned late, off the wire).
	RefAnnounceOnFirstTurn RefAnnounceTiming = ""
	// RefAnnounceOnConnect announces immediately at Start, before any turn —
	// models a provider whose ref is known at connect time.
	RefAnnounceOnConnect RefAnnounceTiming = "on_connect"
	// RefAnnounceNever never announces — models a transport with no
	// announcement mechanism at all (e.g. claude-code PTY with no
	// discoverable transcript).
	RefAnnounceNever RefAnnounceTiming = "never"
)

// Rule is one scripted response.
type Rule struct {
	// Match is a substring the prompt must contain. Empty matches every
	// prompt — put catch-alls last.
	Match string `yaml:"match"`
	// Reply is the streamed response text. When Chunks is set, Reply is
	// ignored and the chunks stream one by one instead.
	Reply  string   `yaml:"reply,omitempty"`
	Chunks []string `yaml:"chunks,omitempty"`
	// DelayMs waits between chunks — the delay-on-cue lever for tests that
	// need an observable in-flight window.
	DelayMs int `yaml:"delay_ms,omitempty"`
	// Tools are emitted (and executed — a Content+Path tool writes the file
	// under the session cwd) before the reply streams.
	Tools []ToolStep `yaml:"tools,omitempty"`
	// Crash kills the fake agent mid-turn: any chunks emitted so far, then
	// the event stream closes with no turn end — the process-died signal
	// downstream supervision consumes.
	Crash bool `yaml:"crash,omitempty"`
	// RateLimit makes every matching turn fail with *provider.RateLimitError
	// instead of running (§11.9 inform-and-wait paths). Mutually exclusive
	// with RateLimitTimes and Crash.
	RateLimit bool `yaml:"rate_limit,omitempty"`
	// RateLimitTimes makes the first N matching turns fail with
	// *provider.RateLimitError; the (N+1)th and later turns run normally
	// (Reply/Chunks/Tools as scripted). Lets a test script "rate-limited
	// twice, then succeeds". Mutually exclusive with RateLimit and Crash.
	RateLimitTimes int `yaml:"rate_limit_times,omitempty"`
	// Usage pins exact token/cost accounting for one-shots and session
	// turns matching this rule, overriding the deterministic length-based
	// default — metrics tests need exact numbers to assert against, not
	// computed guesses.
	Usage *UsageOverride `yaml:"usage,omitempty"`
	// Resumed restricts the rule to one-shots that continue a session
	// (OneShotRequest.Resume set), so a scenario can script a resumed
	// attempt differently from a fresh one with the same prompt. Put it
	// before the unrestricted rule it overrides. An empty-match Resumed
	// rule catches resumed one-shots only, so it may sit before fresh
	// rules (it still shadows any Resumed rule after it).
	Resumed bool `yaml:"resumed,omitempty"`
	// AnnounceRef is Scenario.AnnounceOneShotRef for one-shots matching
	// this rule only, so one suite-wide scenario can give a single task's
	// stage a resumable session without changing every other one-shot.
	AnnounceRef bool `yaml:"announce_ref,omitempty"`
	// Blocks streams the reply as separate text items, one per block: each
	// block's chunks stream back to back (DelayMs between chunks), each
	// block gets its own key and its own stored row, recorded as its last
	// chunk streams (claude stores each finished message; codex each
	// completed item). Replaces Reply/Chunks. With Tools, the tools run
	// between the first block and the rest — the "text, tool, text" shape.
	Blocks [][]string `yaml:"blocks,omitempty"`
	// UserLagMs records the user's message that long after the send
	// (claude writes it ~1 s after a cold start).
	UserLagMs int `yaml:"user_lag_ms,omitempty"`
	// HoldUntilToolDone stores the text block before a tool, and the tool
	// call itself, only once the tool's result is in — goose writes a
	// message only after its tools have run.
	HoldUntilToolDone bool `yaml:"hold_until_tool_done,omitempty"`
	// Thinking streams as one keyed EventThinking before the reply (and
	// before any tools) and is stored as a keyed Role "thinking" row under
	// the same key — the stored thinking KeyedTranscript returns (plain
	// Transcript never does). Session turns only; one-shots ignore it.
	Thinking string `yaml:"thinking,omitempty"`
}

// UsageOverride pins one or more of a scripted turn's usage fields; unset
// (zero) fields fall back to the deterministic default, except CostUSD,
// which is always exactly what's scripted (the fake never invents a price).
type UsageOverride struct {
	Model                    string  `yaml:"model,omitempty"`
	InputTokens              int     `yaml:"input_tokens,omitempty"`
	OutputTokens             int     `yaml:"output_tokens,omitempty"`
	CacheReadInputTokens     int     `yaml:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens int     `yaml:"cache_creation_input_tokens,omitempty"`
	CostUSD                  float64 `yaml:"cost_usd,omitempty"`
	// ContextTokens, when set, replaces the turn's measured occupancy; an
	// explicit 0 drops it — the shape of claude-code's result line for a
	// turn ended by API errors, which carries only the billing aggregate.
	ContextTokens *int `yaml:"context_tokens,omitempty"`
}

// ToolStep is one scripted tool invocation.
type ToolStep struct {
	Name string `yaml:"name"`
	// Path marks the tool as touching a file (§5 attribution origin
	// tool_use). With Content set, the file is really written relative to
	// the session's cwd so downstream file-tracking tests see real changes.
	Path    string `yaml:"path,omitempty"`
	Content string `yaml:"content,omitempty"`
	Input   string `yaml:"input,omitempty"` // raw JSON for the event; defaults to {}
	// Command marks the tool as a command-execution call rather than a file
	// write — the trust matrix's BehaviorTrustLimited gates on this, distinct
	// from a Path+Content file write.
	Command bool `yaml:"command,omitempty"`
	// Result, when set, is the tool's output: an EventToolResult with this
	// text follows the call (after DurationMs), and a tool_result row is
	// stored. Without it the step emits only the call, as it always has.
	Result string `yaml:"result,omitempty"`
	// DurationMs is how long the tool runs before its result.
	DurationMs int `yaml:"duration_ms,omitempty"`
	// Background makes the step a background process (background.go): its
	// shape names the call and writes its result, so Name, Input and
	// Result are ignored. Trust treats it as a command.
	Background *BackgroundStep `yaml:"background,omitempty"`
}

// Validate reports every problem at once (§10.3 ethos).
func (sc Scenario) Validate() error {
	var probs []string
	for i, r := range sc.Rules {
		if r.Crash && (r.RateLimit || r.RateLimitTimes > 0) {
			probs = append(probs, fmt.Sprintf("rule %d: crash and rate_limit(_times) are mutually exclusive", i))
		}
		if r.RateLimit && r.RateLimitTimes > 0 {
			probs = append(probs, fmt.Sprintf("rule %d: rate_limit and rate_limit_times are mutually exclusive", i))
		}
		for j, ts := range r.Tools {
			if ts.Background != nil {
				if name := ts.Background.Shape; name != "" {
					if _, ok := sc.BackgroundShapes[name]; !ok {
						if _, ok := BackgroundShapes[name]; !ok {
							probs = append(probs, fmt.Sprintf("rule %d tool %d: background shape %q is not defined", i, j, name))
						}
					}
				}
				continue
			}
			if ts.Name == "" {
				probs = append(probs, fmt.Sprintf("rule %d tool %d: name is required", i, j))
			}
			if ts.Content != "" && ts.Path == "" {
				probs = append(probs, fmt.Sprintf("rule %d tool %d: content without a path", i, j))
			}
		}
		if len(r.Blocks) > 0 && (r.Reply != "" || len(r.Chunks) > 0) {
			probs = append(probs, fmt.Sprintf("rule %d: blocks replaces reply/chunks; set one", i))
		}
		if r.HoldUntilToolDone && len(r.Tools) == 0 {
			probs = append(probs, fmt.Sprintf("rule %d: hold_until_tool_done needs a tool", i))
		}
		if r.Match == "" && !r.Resumed && i != len(sc.Rules)-1 {
			probs = append(probs, fmt.Sprintf("rule %d: catch-all (empty match) shadows later rules", i))
		}
	}
	if len(probs) == 0 {
		return nil
	}
	return fmt.Errorf("invalid scenario %q: %s", sc.Name, strings.Join(probs, "; "))
}

// LoadScenario reads a scenario file (YAML).
func LoadScenario(path string) (Scenario, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return Scenario{}, err
	}
	var sc Scenario
	if err := yaml.Unmarshal(raw, &sc); err != nil {
		return Scenario{}, fmt.Errorf("scenario %s: %w", path, err)
	}
	if err := sc.Validate(); err != nil {
		return Scenario{}, err
	}
	return sc, nil
}

// match returns the first rule matching prompt, or nil for built-in handling.
// resumed says the prompt is a one-shot continuing a session
// (OneShotRequest.Resume); a Resumed rule matches nothing else.
func (sc Scenario) match(prompt string, resumed bool) *Rule {
	for i := range sc.Rules {
		if sc.Rules[i].Resumed && !resumed {
			continue
		}
		if sc.Rules[i].Match == "" || strings.Contains(prompt, sc.Rules[i].Match) {
			return &sc.Rules[i]
		}
	}
	return nil
}
