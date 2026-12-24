// Package agycli is the Antigravity provider adapter (spec §11): Google's
// Antigravity CLI, `agy`, driven only through its ACP server `agy acp` on
// the generic engine at providers/acprpc. Like goosecli and hermescli, this
// binding owns the knob values — every one cites a capture under
// testdata/captures/ (agy 1.6.3) or a probe recorded in README.md
// (docs/ANTIGRAVITY-ADAPTER-DESIGN.md "Knob table") — while every wire
// behavior stays in the engine.
//
// Compliance (Antigravity Additional Terms §6; design doc "Compliance") is
// a code rule here, not a convention:
//   - agy runs as the stock binary with exactly `agy acp`: there is no
//     ExtraArgs knob, so no --app-data-dir/--gemini-dir/--cli_dir_name and
//     no --dangerously-skip-permissions can ever reach the spawn;
//   - nothing under ~/.gemini/antigravity-cli/ (agy's login) is read,
//     opened, copied or moved — the adapter only speaks ACP to agy;
//   - `/usage` is never sent and _meta.antigravity.tier (session/new) is
//     never read: the engine decodes no _meta off session results.
//
// What the binding adds over the bare engine: the knob values,
// Start/Resume/Fork/OneShot/Models, and two agy error codes made typed —
// -32000 on the opening request (signed out, provider.ErrSignInRequired)
// and -32002 (session not found, provider.ErrTranscriptMissing)
// (increment 3 of the design doc's plan); the tool-intent resolver, the
// persona and orchestrate-server gate, the auto_review fallback for a
// restricted persona and the MCP unwrap (increment 4, tools.go); the
// TranscriptReader over agy's own session/load replay, with the
// conversation keys and settle points that make it the chat's store
// (increment 5, transcript.go); the login's account key and sign-in flow
// (increment 6, signin.go).
package agycli

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/drewkidwell/mads/pkg/agentenv"
	"github.com/drewkidwell/mads/pkg/binlocate"
	"github.com/drewkidwell/mads/providers/acprpc"
	"github.com/drewkidwell/mads/providers/provider"
)

// Name is the registry key.
const Name = "antigravity"

// Config adapts the binary to its surroundings. The zero value targets the
// stock install, signed in as the user.
type Config struct {
	// Bin is the agy executable. Empty resolves it per invocation via
	// pkg/binlocate — PATH, then the harness catalog's install locations
	// (~/.local/bin, where agy's installer puts it on both hosts, once the
	// increment-2 catalog entry lands) — so preflight's verdict matches what
	// gets spawned.
	// Tests point this at a scripted stand-in.
	Bin string
	// Env carries mads-injected KEY=VALUE pairs added on top of the base
	// environment for every spawn.
	Env []string
	// EnvMode controls how much of the process environment agy sees
	// (pkg/agentenv). Empty behaves as inherit. HOME must be the user's
	// real HOME — an empty HOME is signed out (mac-auth-required.jsonl
	// line 4) — and it is on the isolated base allowlist.
	EnvMode agentenv.Mode
	// EnvPassthrough lists parent env var NAMES let through in isolated mode.
	EnvPassthrough []string
	// StateDir is where the binding keeps its mads-side state — the Fast
	// Model completion ledger (complete.go). Empty: $MADS_HOME/providers/
	// antigravity. Tests point it at a temp dir.
	StateDir string
}

// Provider is the Antigravity adapter. Registry name "antigravity".
type Provider struct {
	cfg Config
	// live is the sessions Start made that still run, so the
	// TranscriptReader can hold back a turn in flight (transcript.go).
	live liveSessions
}

func New(cfg Config) *Provider { return &Provider{cfg: cfg} }

func (p *Provider) Name() string { return Name }

// bin is the executable every spawn runs: Config.Bin if set, else
// binlocate.Resolve's answer (which honours $MADS_AGENT_BIN_DIR).
func (p *Provider) bin() string {
	if p.cfg.Bin != "" {
		return p.cfg.Bin
	}
	return binlocate.Resolve("agy")
}

// ACP JSON-RPC error codes agy answers with.
const (
	// codeAuthRequired is ACP's reserved auth error; agy sends it on
	// session/new when signed out (mac-auth-required.jsonl line 4).
	codeAuthRequired = -32000
	// codeSessionNotFound: agy's answer to session/load and session/fork
	// of an id it doesn't hold, "Session not found: <id>" (probe
	// 2026-12-23, README "Wire facts probed").
	codeSessionNotFound = -32002
)

// typed maps the agy error codes the engine passes through onto mads's
// typed errors, keeping the engine's text. account is the login the call
// ran on (accountKey of its environment).
//
// -32000 "Authentication required" is agy refusing a signed-out login
// (mac-auth-required.jsonl line 4: HOME pointed at an empty dir): a
// provider.SignInRequiredError, which the runner reads as a signed-out
// login. Sign in through agy itself (`agy login`, SignIn); mads never
// touches agy's login.
func typed(err error, account string) error {
	var rpcErr *acprpc.RPCError
	if !errors.As(err, &rpcErr) {
		return err
	}
	switch rpcErr.Code {
	case codeAuthRequired:
		return fmt.Errorf("antigravity: agy is signed out (sign in with `agy login`): %w",
			&provider.SignInRequiredError{Account: account, Err: err})
	case codeSessionNotFound:
		return fmt.Errorf("%w: %w", err, provider.ErrTranscriptMissing)
	}
	return err
}

// engineConfig materializes the knob values (design doc "Knob table").
// Capture citations are to testdata/captures/<name>.jsonl, agy 1.6.3.
func (p *Provider) engineConfig() acprpc.Config {
	return acprpc.Config{
		Bin: p.bin(),
		// `agy acp`, and nothing else: no --process-per-session (one
		// process per mads session already isolates), and never a flag that
		// moves agy's data dir or skips its permissions (package doc).
		SpawnArgs: []string{"acp"},
		BaseEnv:   p.baseEnv(),
		Env:       append([]string(nil), p.cfg.Env...),
		// default asks before every edit and command (mac-trust-default-
		// allow.jsonl: write_file then run_command each asked), so
		// read_only, limited and full all run there and the engine's gate
		// answers each ask; accept-edits and auto approve workspace edits
		// unasked, so only auto_review may leave default — for auto, agy's
		// own reviewer (mac-trust-auto-*.jsonl). plan is not read-only
		// (linux-plan-mode.jsonl) and is never mapped. Full stays in default
		// rather than --dangerously-skip-permissions, which mads never
		// passes.
		TrustModes: map[provider.Trust]string{
			provider.TrustFull:       "default",
			provider.TrustLimited:    "default",
			provider.TrustReadOnly:   "default",
			provider.TrustAutoReview: "auto",
		},
		// agy keeps a session's mode across reload (changelog:939), so the
		// mode is set explicitly on every open. The session result carries
		// a category-"mode" configOption (linux-full.jsonl line 4), so the
		// engine sends it as session/set_config_option configId "mode" —
		// which agy accepts, answering current_mode_update (probe
		// 2026-12-23; the captures' driver used session/set_mode).
		SendModeAtSessionNew: true,
		// The models selector's ids carry family and effort
		// ("gemini-4-hydrogen-low"); session/set_model takes them
		// (mac-config.jsonl line 7). The "model" configOption holds only the
		// family, so it is not the model surface.
		ModelConfigOptionID: "",
		// _meta.antigravity.systemPrompt.append on session/new is honored
		// and the generic _meta.systemPrompt.append is not (mac-persona);
		// agy keeps it across a bare load and a load's own replaces it
		// (mac-persona-load-*); session/fork honors it too (probe
		// 2026-12-23).
		SystemPrompt: acprpc.SystemPromptStrategy{
			Mode: acprpc.SystemPromptSessionMeta,
			Meta: personaMeta,
		},
		// Every tool_call sets the spec kind — edit, execute, read, other
		// (linux-full.jsonl line 10, mac-trust-default-allow.jsonl lines
		// 12/19, linux-subagent.jsonl).
		ToolIdentity: acprpc.ToolIdentity{Mode: acprpc.ToolIdentityKindBased},
		// The MCP unwrap (call_mcp_tool and eager mcp_<server>_<tool> →
		// mcp__<server>__<tool>) and the gate for mads's own server, the
		// persona's tool intents and its path scope (tools.go).
		Tools: sessionTools,
		// mads's own link tools load eagerly (AlwaysLoad →
		// _meta.antigravity.eagerMcpServers; mac-mcp-links-eager.jsonl).
		MCPMeta: mcpMeta,
		// default asks for edits and commands only; workspace reads never
		// ask (mac-trust-default-allow.jsonl), so every ask is forwarded.
		PermissionAsksEveryCall: false,
		// "/compact <focus>" compacts and follows the focus
		// (mac-compact-focus.jsonl lines 12-17: "Context compacted. Created
		// files: …", used 13092 → 11687).
		CompactCommand: "/compact",
		CompactFocus:   true,
		// `agy acp` is one process with an embedded server, not attached
		// to agy's shared CLI server; shell tasks and MCP servers are its
		// children, and a killed agy must not leave them.
		OwnProcessTree: true,
		// Text and thinking chunks carry messageId "step-N" — agy's step
		// index, unique within a conversation (steps 1, 4, 7 over three
		// turns, mac-persona-load-3-replace.jsonl; 3, 5, 8, 10 across a
		// /compact, probe 2026-12-23) — and tool calls call_<digits> ids,
		// the same live and replayed on load (mac-subagent-watch.jsonl lines
		// 13-28 vs mac-load-subagent-parent.jsonl lines 5-8; linux-full
		// vs linux-load). No created stamp: the ids don't repeat. A
		// thought and the reply after it can share one step (step-7,
		// mac-persona-load-3-replace.jsonl lines 13-14), and the replay
		// keeps that order, so the run count (thinking 0, text 1) agrees
		// on both sides without ThinkingApart.
		Keys: acprpc.KeyStrategy{Mode: acprpc.KeyModeMessageRun},
		// agy's store holds a turn the moment its prompt answers: a load
		// right after the response replays all of it (probe 2026-12-23).
		// Mid-turn it holds the in-flight items too, cut short, so the
		// reader holds the running turn back (transcript.go holdBack) and
		// a settle read mid-turn finds nothing new; every read is a whole
		// session/load in a fresh agy (~1.5 s), so the prompt response is
		// the one settle point.
		Settle: acprpc.SettlePoints{PromptResponse: true},
		// Fork+Resume is session/fork of the stored ref: the fork inherits
		// the history and diverges (mac-fork.jsonl), and a fresh process
		// forks without loading (probe 2026-12-23).
		Fork: true,
		// The prompt result's usage bills cache reads apart from
		// inputTokens: 2302 + 19 + 9200 = totalTokens 11521
		// (mac-fork.jsonl line 22).
		UsageCacheTokens: true,
		// Fast Model completions (complete.go); its cleanup command also
		// removes the conversation each model discovery leaves.
		Complete: p.completeConfig(),
	}
}

// personaMeta is agy's system-prompt _meta for the opening request.
func personaMeta(text string) any {
	return map[string]any{"antigravity": map[string]any{"systemPrompt": map[string]any{"append": text}}}
}

func (p *Provider) engine() *acprpc.Engine { return acprpc.New(p.engineConfig()) }

// baseEnv is the environment every spawn starts from, before Config.Env.
func (p *Provider) baseEnv() []string {
	return agentenv.Build(p.cfg.EnvMode, os.Environ(), nil, p.cfg.EnvPassthrough, nil)
}

// spawnEnv is the environment a spawn with extra on top runs in, as the
// engine composes it (base, Config.Env, then the session's own): what
// accountKey reads the login from.
func (p *Provider) spawnEnv(extra []string) []string {
	env := append(p.baseEnv(), p.cfg.Env...)
	return append(env, extra...)
}

// Matrix declares what the binding implements and proves; per-row evidence
// is in README.md. Rows a later increment owns say which.
func (p *Provider) Matrix() provider.Matrix {
	return provider.Matrix{
		provider.BehaviorInteractive: provider.Native,
		provider.BehaviorACP:         provider.Native,
		// ACP for everything (ruling 2): no PTY transport.
		provider.BehaviorPTY: provider.Unsupported,
		// session/cancel resolves stopReason "cancelled"
		// (linux-full.jsonl line 19).
		provider.BehaviorInterrupt: provider.Native,
		// session/load replays and keeps the conversation
		// (linux-load.jsonl, mac-persona-load-2-bare.jsonl).
		provider.BehaviorResume: provider.Native,
		// The engine's ACP one-shot (ruling 3).
		provider.BehaviorOneShot:       provider.Emulated,
		provider.BehaviorOneShotStream: provider.Emulated,
		provider.BehaviorOneShotResume: provider.Emulated,
		// The models selector on session/new — no model call.
		provider.BehaviorModelDiscovery: provider.Native,
		// Per-turn prompt-result usage (input, output with thoughts,
		// cache read/write) plus usage_update used/size for occupancy.
		provider.BehaviorCostReporting: provider.Native,
		// default + the engine's answer to each ask, after the binding's
		// gate (tools.go: mads's own MCP server allowed at every level,
		// persona restrictions refused); auto_review rides agy's own
		// reviewer mode, auto — as limited for a persona restricting what
		// auto approves unasked (PersonaRestrictionsHoldAtAutoReview).
		provider.BehaviorTrustLimited:    provider.Native,
		provider.BehaviorTrustReadOnly:   provider.Native,
		provider.BehaviorTrustAutoReview: provider.Native,
		// session/new returns the sessionId synchronously.
		provider.BehaviorRefAnnounce: provider.Native,
		// The engine threads mcpServers into session/new and session/load,
		// and agy registers and calls them (mac-mcp-stdio.jsonl,
		// mac-mcp-links-*.jsonl); both call shapes unwrap to
		// mcp__<server>__<tool> (tools.go).
		provider.BehaviorMCPServers: provider.Native,
		// "/compact <focus>" (mac-compact-focus.jsonl).
		provider.BehaviorCompaction:      provider.Native,
		provider.BehaviorCompactionFocus: provider.Native,
		// session/new's configOptions carry a category-"thought_level"
		// option (id thought_level: low, medium, high, xhigh — linux-full
		// line 4), which the engine sets after session/new|load and changes
		// live (provider.EffortSetter); set_config_option thought_level is
		// accepted mid-session (mac-config.jsonl).
		provider.BehaviorEffort: provider.Native,
		// session/fork (mac-fork.jsonl; Config.Fork).
		provider.BehaviorBranching: provider.Native,
		// agy can reroot by reload (mac-reroot-*), but mads has no reroot
		// operation.
		provider.BehaviorCwdReroot: provider.Unsupported,
		// session/load replay in a short-lived agy acp (transcript.go).
		provider.BehaviorTranscript: provider.Native,
		// The keys are agy's own ids, the same live and replayed.
		provider.BehaviorStableKeys: provider.Native,
		// agent_thought_chunk replays under its live step
		// (mac-load-subagent-parent.jsonl line 5).
		provider.BehaviorStoredThinking: provider.Native,
		// A replayed tool_call carries every field of the call's live
		// terminal update — kind, title, rawInput, rawOutput, content
		// (linux-full line 11 vs linux-load line 5; mac-trust-default-allow
		// lines 17, 24 vs mac-compact-focus lines 5-6); the engine re-shows
		// a keyed call whose title moved since its announcement. A "File …"
		// title is rendered against the reading process's folder, so the
		// reader runs agy in the conversation's (transcript.go readReplay).
		provider.BehaviorStoredToolDisplay: provider.Native,
		// Nothing about a subagent reaches the wire but prose
		// (mac-subagent-watch.jsonl) — ruling 4.
		provider.BehaviorDelegateLifecycle:  provider.Unsupported,
		provider.BehaviorDelegateTranscript: provider.Unsupported,
		provider.BehaviorDelegateSteer:      provider.Unsupported,
		provider.BehaviorDelegateStop:       provider.Unsupported,
		// A background run_command reports nothing until it ends
		// (linux-background.jsonl) — ruling 5.
		provider.BehaviorBackgroundOutput: provider.Unsupported,
	}
}

// IntentMatrix declares the permission intents, all enforced by the
// engine's gate on the asks agy's default mode makes before every edit and
// command (read_only, limited and full all run there):
//
//   - deny_commands: a persona's denied shell intent refuses every
//     execute-kind ask (tools.go sessionTools);
//   - path_scope: an edit-kind ask whose locations leave the persona's
//     allowlist is refused (file tools only, as claude-code's hook);
//   - read_only: the engine's read-only class gate (edit, execute, other
//     refused — mac-trust-default-reject.jsonl);
//   - require_approval: limited forwards every ask to the user.
//
// auto_review runs agy's auto mode, which asks about neither routine edits,
// sandboxed commands nor read-only MCP tools, so a session whose persona
// sets a path scope or restricts the write/edit, shell or mcp intents runs
// at limited instead (PersonaRestrictionsHoldAtAutoReview, design doc
// decision A). Leaks no level closes, stated in README: a denied read
// intent can't be enforced (agy never asks before workspace reads), nor a
// denied fetch against web search (search_web never asks), and writes in
// system temp dirs may run unasked where agy's sandbox allows them
// (linux-readonly-tmp-reject.jsonl), so neither path_scope nor read_only
// confines them.
func (p *Provider) IntentMatrix() provider.IntentMatrix {
	return provider.IntentMatrix{
		provider.IntentDenyCommands:    provider.Native,
		provider.IntentPathScope:       provider.Native,
		provider.IntentReadOnly:        provider.Native,
		provider.IntentRequireApproval: provider.Native,
	}
}

// PersonaRestrictionsHoldAtAutoReview: the persona's path scope and tool
// intents ride agy's permission asks, and auto mode approves workspace
// edits and sandboxed commands (mac-trust-auto-allow.jsonl) and MCP tools
// whose server advertises readOnlyHint (mac-auto-mcp-readonly.jsonl; the
// same call asks in default, mac-default-mcp-readonly.jsonl) without one,
// so the gate never sees them. They hold only when the persona sets no
// path scope and blocks none of write/edit, shell and mcp — judged by the
// gate's own blocks over the same intents, so enforcement and downgrade
// can't drift. mads's own MCP server is allowed by the gate at every level
// and isn't governed by the mcp intent, so the mcp check concerns other
// servers. Reads and web search never ask at any level
// (mac-default-search-web.jsonl, mac-auto-search-web.jsonl), so a read or
// fetch denial can't be enforced against them anywhere and downgrading
// wouldn't help. A persona whose restrictions don't hold runs its
// auto_review session at limited (provider.EffectiveTrustFor), which the
// Router reports.
func (p *Provider) PersonaRestrictionsHoldAtAutoReview(allowedPaths []string, intents provider.ToolIntents) bool {
	return len(allowedPaths) == 0 &&
		!blocks(intents, classIntents("edit")) &&
		!blocks(intents, classIntents("execute")) &&
		!blocks(intents, []provider.ToolIntent{provider.ToolIntentMCP})
}

// Start launches (or with opts.Resume, reattaches to; with Fork too,
// forks) an agy acp session. auto_review runs agy's auto mode (as limited
// when the persona restricts edits, commands or paths); every other level
// runs default with the engine answering each ask.
func (p *Provider) Start(ctx context.Context, opts provider.StartOptions) (provider.Session, error) {
	// The runner already starts such a persona's auto_review session at
	// limited; a caller handing one over anyway gets the same fallback,
	// never auto mode with an unenforced restriction.
	opts.Trust = provider.EffectiveTrustFor(opts.Trust, p, opts.PersonaAllowedPaths, opts.ToolIntents)
	sess, err := p.engine().Start(ctx, opts)
	if err != nil {
		return nil, typed(err, accountKey(p.spawnEnv(opts.Env)))
	}
	p.live.add(sess, opts.Cwd)
	return sess, nil
}

// OneShot is the engine's ACP emulation: session/new (persona via _meta,
// default mode) or session/load of req.Resume, one prompt, close.
func (p *Provider) OneShot(ctx context.Context, req provider.OneShotRequest) (*provider.OneShotResult, error) {
	res, err := p.engine().OneShot(ctx, req)
	if err != nil {
		return nil, typed(err, p.DefaultAccount())
	}
	if res != nil {
		if rle := quotaReached(res.Text); rle != nil {
			return nil, rle
		}
	}
	return res, nil
}

// Models reads the live agent's models selector through the engine (spawn,
// initialize, session/new in a temp dir, read availableModels, close). The
// list depends on the account's plan and rollout, so it is always
// discovered, never hardcoded. Failures wrap provider.ErrDiscoveryUnavailable.
func (p *Provider) Models(ctx context.Context) ([]provider.Model, error) {
	models, err := p.engine().DiscoverModels(ctx)
	if err != nil {
		return nil, fmt.Errorf("agy acp: %w", typed(err, p.DefaultAccount()))
	}
	return models, nil
}
