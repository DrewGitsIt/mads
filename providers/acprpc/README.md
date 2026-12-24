# providers/acprpc

The generic ACP v1 client engine (proposed W7.9,
`docs/DECLARATIVE-PROVIDERS-DESIGN.md` §"providers/acprpc"): a JSON-RPC 2.0
stdio client any spec-conforming ACP agent rides, parameterized by the
small enumerated knob set in `Config` (acprpc.go). This README makes the
package's doc-comment facts navigable; the doc comments themselves remain
the source of truth closest to the code.

## What it is / isn't

- The **ACP v1 spec is normative** (agentclientprotocol.com, pinned by the
  official `agent-client-protocol-schema` crate): `wire.go`'s types derive
  from the spec schema, never from any one agent's output.
- The committed captures are **evidence of individual agents' behavior
  within the spec, never shapes to bake in**: goose 1.50.1 (plus a kept
  1.48.0 transcript) under `providers/goosecli/testdata/captures/`,
  claude-agent-acp 0.75.1 /
  codex-acp 1.10.0 / hermes 0.21.1 under `testdata/captures/` here. Each
  directory has a provenance README with capture commands and
  sanitization notes.
- The engine is **not a `provider.Provider`** — it has no Name, Matrix, or
  registration. Bindings wrap it and own those: `providers/goosecli` is
  the first instantiation, and `providers/kirocli` was migrated onto it
  (deleting its hand-rolled ~430-line ACP layer); `providers/hermescli`
  is the third, kind-based binding, and `providers/agycli` (Antigravity)
  the fourth.

## Engine invariants

Spec obligations, deliberately NOT knobs — a binding cannot opt out of any
of these:

- `initialize` sends `protocolVersion: 1` and empty client capabilities
  (never advertise `fs`/`terminal` the engine can't serve).
- Runtime capability gating off the initialize result: resume without an
  advertised `loadSession` fails with typed `provider.ErrUnsupported`
  (never a silent fresh session); `sessionCapabilities` entries are
  presence-keyed empty objects, never bools (codex advertises
  `"close": {}`, hermes omits the key — the three `*-full.jsonl` line 2);
  http MCP entries ride only when `mcpCapabilities.http` was advertised,
  sse never.
- `mcpServers` is **always present** on both `session/new` and
  `session/load`, even when empty — goose (1.48.0, 1.50.1) rejects its
  absence on load with `-32602 missing field mcpServers`
  (`providers/goosecli/testdata/captures/acp-load-replay.jsonl` lines 3-4).
- One in-flight `session/prompt` per session, enforced at `Send`.
- All five `stopReason`s handled; all twelve `sessionUpdate` variants
  tolerated (unknown ones skipped silently, never an error); a prompt turn
  may resolve as a JSON-RPC *error* rather than a result (codex over its
  usage limit, `codex-acp-readonly.jsonl`) — surfaced as EventError + turn
  end.
- Permission replies are selected from the request's **offered options by
  kind, never by optionId** — optionIds are agent-chosen opaque strings:
  claude offers `allow-once`/`reject`, hermes only `allow_once`/`deny`
  (no `_always` pair — the same-polarity fallback ladder is real), and
  codex's source pairs `optionId:"allow_for_session"` with
  `kind:"allow_always"` (`testdata/captures/README.md`, "codex permission
  options").
- Interruption is tracked by the engine's own flag — **never rely on
  `stopReason:"cancelled"` alone**: goose 1.48.0 resolved `end_turn` in
  3/3 cancel attempts (`acp-transcript-1.48.0.jsonl` lines 86-105), codex
  likewise, while goose 1.50.1 (`acp-transcript.jsonl` lines 36-55) and
  claude/hermes resolve `cancelled`. Both wire styles are real.
- `session/load` replay updates are suppressed from the event stream
  (buffered as `ReplayMessages` for bindings' transcript use), so a resume
  never leaks history as live events.
- `LoadTranscript` (transcript.go) is a read, never a write: initialize,
  a bare `session/load` (no `_meta`), the replay collected until the load
  response, `session/close` — no config option, mode, model or system
  prompt. Its rows are the live projection of the replayed updates
  (`handleUpdate`), keyed by `Config.Keys` exactly as live events are, so a
  binding whose agent's only readable store is its replay (agy) has one
  code path for both sides. Its `cwd` is the agent process's directory and
  the load's `cwd` alike (one `spawn` for every session): agy renders file
  titles against the process's, so agycli passes the conversation's folder.
- `ListSessions` (transcript.go) is `session/list`, every page
  (`nextCursor`), from a process spawned by the same rules — initialize,
  list, exit; no session opened. Unadvertised
  `sessionCapabilities.list` → `ErrUnsupported`.
- A request the agent answers with a JSON-RPC error returns an
  `*acprpc.RPCError` (method, code, message) inside the caller's error, so
  a binding can map a code with `errors.As` — agycli turns agy's `-32000`
  on `session/new` into its signed-out error and `-32002` into
  `provider.ErrTranscriptMissing`. The text is the same `"<method>:
  <message>"` it always was.
- Unknown tool identity **fails closed** wherever the engine decides
  alone: an unclassifiable call denies under read_only, and under limited
  when no asker is wired — over-denying after an agent renames a tool is
  safe, under-enforcing is not. (With an asker, limited forwards it: the
  user sees what the agent asked about. See "Who answers a permission
  request".)
- A user's decision is answered with the **`_once` option only** — never
  `allow_always`/`reject_always`, which would persist a one-off answer
  agent-side (goose writes it to its permission config; claude-agent-acp's
  "allow all edits during this session") so later calls stop reaching
  mads. No `_once` option of the decided polarity → outcome `"cancelled"`.

## The knob table

One row per `Config` field; the provenance column is the evidence that
made it a knob. goose-as-client citations are to the `~/repo/goose`
September 2026 tree — goose's own generic ACP client drives five agents
(claude-agent-acp, codex-acp, copilot, amp, pi) through the nine-knob
`AcpProviderConfig` (`crates/goose/src/acp/provider.rs:61-76`) — and
capture citations are to committed files.

| Knob | Provenance |
|---|---|
| `Bin` | Trivially per-agent: `goose acp …`, `copilot --acp` (design-doc knob table). |
| `SpawnArgs` | Same evidence: `["acp", "--with-builtin", "developer"]` is the captured goose spawn (`goosecli/testdata/captures/README.md`, set 3). |
| `BaseEnv` | The seam for a binding's `agentenv.Build` composition — the base half of the env model goose-as-client's `env`/`env_remove` pair operates on (`provider.rs:61-76`). |
| `Env` | goose-as-client's per-agent env additions knob (`AcpProviderConfig.env`, `provider.rs:64`). |
| `EnvRemove` | claude-agent-acp misdetects a nested session unless `CLAUDECODE` is stripped (goose `claude_acp.rs:87-88`); verified live — the capture host was itself a Claude Code session and every `CLAUDE*` var was removed (`testdata/captures/README.md`). |
| `TrustModes` | Mode vocabularies are pure vendor invention: goose `auto`/`approve`, claude `bypassPermissions`/`default`/`acceptEdits`/`plan`, codex `agent-full-access`/`read-only`, copilot URL-shaped ids (goose per-agent `mode_mapping`, `provider.rs:74`; `testdata/captures/README.md` "Mode vocabularies"). The mode *transport* is never a knob: detected at runtime from the session result — a configOption with category `"mode"` means `session/set_config_option`, else `session/set_mode` (`provider.rs:718-747`). |
| `SendModeAtSessionNew` | goose-as-client's apply order (`provider.rs:1578-1589`); its per-agent `session_mode_id` is Some for claude/copilot/amp, None for codex/pi — both behaviors exist in the wild. |
| `ModelConfigOptionID` | Usually `"model"`, a flat string select (goose capture `acp-transcript.jsonl` lines 10-12; same shape on claude/codex). Empty is fine when the agent instead ships ACP's own `models` selector — hermes does, and the engine reads that (see "Two model surfaces"). Empty *and* no selector = honestly unsupported: amp exposes no picker (goose `amp_acp.rs:85`). |
| `PreseedConfigOptions` | goose-as-client's `session_config_options` (`provider.rs:69`): copilot/pi want the model pinned at session/new (`copilot_acp.rs:73`), claude sets it lazily after. |
| `SystemPrompt` | Most ACP agents have NO system-prompt surface — goose-as-client drops system prompts entirely (`provider.rs:820-826`); goose-as-agent has only `_goose/unstable/session/system-prompt/set` (works at 1.48.0, `acp-transcript.jsonl` lines 13-14). mads must never silently drop an agent persona, so the zero value is first-send prefixing and the extension strategy falls back to it on `-32601`. The fourth mode, `SystemPromptSessionMeta`, puts the prompt in the `_meta` of the request that opens the session — `session/new`, `session/load` and `session/fork` alike — built by the strategy's `Meta` closure: agy honors `_meta.antigravity.systemPrompt.append` there and ignores the generic `_meta.systemPrompt.append` (`agycli/testdata/captures/mac-persona.jsonl`), keeps the prompt across a bare load and replaces it with a load's own (`mac-persona-load-*.jsonl`), and honors it on fork (probe, `agycli/README.md`). No fallback: only a binding whose agent is capture-proven to honor its `_meta` may pick it. An empty prompt, and every other mode, sends no `_meta` at all (`sessionmeta_test.go`). |
| `ToolIdentity` | ACP gives clients no canonical tool name: claude sets `kind` + `_meta.claudeCode.toolName`, codex/hermes set `kind` only, goose sets neither and puts identity in `_meta.goose.toolCall` (`testdata/captures/README.md` "Tool identity varies"). All three strategies occur in the wild; TitleOnly (the zero value) means limited/read_only degrade to deny-all. |
| `PermissionAsksEveryCall` | goose's `approve` mode asks before EVERY tool call, reads included (`goose_mode.rs`: "Ask before every tool call"; `permission_inspector.rs` sends every call without a user grant to RequireApproval; `acp-transcript.jsonl` line 34 asks for `todo__todo_write`). Set, the engine answers read/search/think/fetch itself at limited trust instead of making each a card. Unset (kiro-cli, whose own policy trusts reads), every ask is forwarded. Never applied at auto_review, whose reviewer mode has already filtered. |
| `OwnProcessTree` | hermes's helpers outlive hermes-acp: its dependency bootstrap's PM worker runs in hermes-acp's own process group (`pm/client.py:77`) and survived as ppid-1 `uv sync` orphans when only hermes-acp was killed (integration run, 2026-10-20), and its tools detach into sessions of their own (`tools/process_registry.py:1246`, `tools/mcp_tool.py:594`, `tools/code_kernel.py:642`). Set, the agent starts with `Setpgid`, and Close (the funnel for Start failures, one-shot returns and cancels, discovery) kills the group while the agent is still unreaped, then reaps remembered descendants by pid + start time (`pkg/procreap`, codexcli's reaper). Off for goose and kiro-cli. |
| `Keys` | ACP names no item identity, so `Event.Key` (docs/CHAT-STREAM-DESIGN.md §1) comes from whatever ids an agent puts on the wire, and they differ: goose stamps every chunk with the model call's `messageId` and `_meta.goose.created`, both of which its store keeps, and its ollama ids repeat (`chatcmpl-0..999`; `goosecli/testdata/captures/keys/`); hermes stamps a UUID4 `messageId` per model call that it never stores (`hermescli/testdata/captures/runc1.*`); kiro-cli is uncaptured. `KeyModeMessageRun` keys text and thinking `<messageId>[@<created>]:<run>` (with `ThinkingApart`, goose's: text `:<n>` counting text runs only, thinking `:thinking:<n>`) and tools by `toolCallId`; the zero value emits no keys. |
| `Settle` | Where an agent's store catches up is per agent (`EventSettle`, only with `StartOptions.Keyed`): goose writes a tool call and the text before it only when the tool finishes (survey `lag.txt`: 6025 ms for `sleep 6`), so tool completion + prompt response; hermes writes the assistant row with its tool calls 3–15 ms after the `tool_call` frame, so the frame + prompt response. |
| `Fork` | Maps `StartOptions.Fork` + `Resume` onto ACP `session/fork` (unstable): the stored ref is forked with no load first, the fork's id is the ref from the fork result on, and the original is never written. Gated at run time on `sessionCapabilities.fork` (unadvertised → `ErrUnsupported`, the `loadSession` stance). agy: the fork inherits the history and diverges (`agycli/testdata/captures/mac-fork.jsonl`), and a fresh process forks a stored session without loading it (probe, `agycli/README.md`). Off everywhere else: Fork + Resume fails with `ErrUnsupported`, as before the knob. |
| `UsageCacheTokens` | Maps the prompt result usage's `cachedReadTokens`/`cachedWriteTokens` onto `Usage.CacheReadInputTokens`/`CacheCreationInputTokens`. Opt-in because whether `inputTokens` already includes the cached part is per agent: agy bills them apart (2302 + 19 + 9200 = `totalTokens` 11521, `mac-fork.jsonl` line 22); hermes sends the field but its counters are cumulative and its binding differences input and output only. Off leaves both zero. |
| `Tools` | A per-session `ToolHooks` pair built from the `StartOptions`: `Identify`, the binding's display identity for a call (the engine passes the decoded class, title, rawInput, spec `locations` and the raw `tool_call` object, so a binding reads its agent's non-spec fields without the engine naming any vendor key), and `Gate`, run on every `session/request_permission` before the trust table below at **every** level, full included — `VerdictAllow`/`VerdictDeny` answer at once with no card, `VerdictDefer` leaves the table in charge. agy needs both: its client MCP calls arrive wrapped as `call_mcp_tool {ServerName, ToolName, Arguments}` kind execute, or as `mcp_<server>_<tool>` kind other with eager schemas (`agycli/testdata/captures/mac-mcp-stdio.jsonl` line 15, `mac-mcp-links-lazy.jsonl`, `mac-mcp-links-eager.jsonl`), and a persona's tool intents and path scope ride the asks its default mode makes before every edit and command, each carrying the call's kind and, for edits, `locations` (`mac-trust-default-allow.jsonl`). Nil everywhere else. |
| `MCPMeta` | Builds `_meta` for the opening request from `StartOptions.MCPServers`, deep-merged with the `SystemPromptSessionMeta` object. agy loads client MCP tools lazily behind `call_mcp_tool` unless the client names the server in `_meta.antigravity.eagerMcpServers` (`agy changelog` 1.5.26; `mac-mcp-links-eager.jsonl`: the tool was called with no schema read first). Nil everywhere else. |
| `Complete` | The complete mode (`CompleteConfig`, `complete.go`; section "Complete mode" below): the binding's most-asking mode, completion-only spawn args and env, the tool classes it runs unasked, the `CancelAfterRefusals` knob, the timeout, the cleanup and the ledger path. Evidence: the Fast Model research of 2026-12-23 (`/tmp/fm-research-{agy-hermes,goose}/`, cited per binding in each `complete.go`). |
| `ToolClassTable` | goose's `tool_call` updates carry only the `_meta` name and no `kind` (`goosecli/testdata/captures/acp-transcript.jsonl` line 33), so classification must be supplied, not read off the wire. Unknown identities deny below full trust. |

## Keys, settle hints and the in-memory buffer

With `Config.Keys` set, every live text/thinking/tool event carries an
`Event.Key` the binding's TranscriptReader reproduces from the agent's own
store (`KeyModeMessageRun` in acprpc.go; the derivation is replay-tested
against the goose survey capture in `keys_test.go`, and the whole contract
by the conformance suite against the keyed fake, `conformance_test.go`).
A message is the chunks sharing one `messageId` with no tool call, tool
result or turn boundary between them, so a colliding id after a tool opens
a new message (`created` tells the two apart for goose). The engine never
matches live items to stored rows itself — an agent that stores different
ids (hermes) is the binding's to alias.

`Config.Settle` picks the points; `EventSettle` goes out only on a session
started with `Keyed`, so nothing changes for a consumer that didn't
ask.

Also only under `Keyed`: a terminal `tool_call_update` that changes the
call's title or kind re-emits `EventToolUse` under the same key with the
new display (a repeat tool_use is an update, docs/CHAT-STREAM-DESIGN.md
§2), because a store keeps the call as it finished — agy announces a call
it is about to ask about as "File a.txt" and finishes it as "File
../../../../tmp/…/a.txt" (`agycli/testdata/captures/mac-trust-default-
reject.jsonl` lines 12, 16). goose's and hermes's updates omit the title
and repeat the kind, so they never refresh.

`LoadTranscript` (above) gives keyed rows the same way: assistant text and
thinking (Role `thinking`) per message run, a replayed tool call (which
arrives once, in its final state) as its `tool` and `tool_result` rows
under the call id, user rows unkeyed for the binding to key. For a binding
whose agent stores items while they stream, the live session reports the
prompt still awaiting its response (`InFlightPrompt`) and when it has
ended (`Done`), reached by interface assertion like `ReplayMessages`.

The in-memory buffer (`Transcript()` / `ReplayMessages()`) is unchanged and
unkeyed: per docs/CHAT-STREAM-DESIGN.md it becomes the live tail only, read
by the session service from C2 on; history comes from each agent's own
store through its binding's TranscriptReader.

## Who answers a permission request

mads asks the user only when the agent itself asks ("follow the
harness" — `providers/provider` `PermissionAsker`). `handlePermission`
(session.go) routes each `session/request_permission` by trust:

| Trust | Asker wired (`StartOptions.Permissions`) | Who decides |
|---|---|---|
| `full` | either | the engine: allow (full modes never ask; nobody would answer) |
| `read_only` | either | the engine's class gate: read/search/think/fetch allow, the rest deny — a hard guarantee never waits on a click |
| `limited` | yes | **the user**, via the asker — except read/search/think/fetch when `PermissionAsksEveryCall` is set, which the engine allows itself |
| `limited` | no | the engine's class gate: read/edit/search/think/fetch allow; execute/other/unknown deny — never a stall on an ask nobody answers |
| `auto_review` | yes | **the user**, every ask unfiltered — the agent is in its reviewer mode (`TrustModes[auto_review]`, goose `smart_approve`), so an ask is already the reviewer's escalation; `PermissionAsksEveryCall` (a property of the *limited* mode) doesn't apply |
| `auto_review` | no | as `limited` without an asker |

A binding's `Tools` gate runs before this table at every level
(the knob table above): agy's allows mads's own MCP server even at
read_only and refuses a persona's denied intents and out-of-scope edits
even at full.

An agent with no reviewer mode never sees `auto_review`: its binding
declares `BehaviorTrustAutoReview` unsupported and the session runs as
`limited` (`provider.EffectiveTrust`, applied by the Runner and again by
the binding — kirocli's `Start`). A binding that declares it working but
maps no `TrustModes[auto_review]` fails `Start` loudly (`applyTrustMode`),
like any other unmapped restricted level.

The forwarded path runs the asker on its own goroutine — the read loop
keeps streaming `session/update`s (and a later cancel) while the user
decides — and fills `PermissionAsk` from the request: `ToolUseID` =
`toolCall.toolCallId` (the same id as the call's `EventToolUse`, so the
Runner's card and `pkg/toolstatus` pending/blocked land on the right row,
whether the agent announced the call first like goose or asks first like
kiro), `Tool` = the classified identity (`_meta` tool name or title),
`Input` = `rawInput` (the request's, else the announced call's).
`ParentToolUseID`, `AgentID` and `Reason` stay empty: none of the four
captured agents (goose, claude-agent-acp, codex, hermes) puts subagent identity or an ask reason on the wire
(claude-agent-acp's `_meta.permission` carries only a title). A deny's
`Message` has nowhere to go — ACP's response carries only the outcome —
so the agent reports the refused call itself (goose: a failed
`tool_call_update`), which the Runner keeps `blocked`.

Withdrawal, each cancelling the asker's ctx exactly once (the `asks` map
delete is the arbitration; a decision arriving later is discarded):

- **Interrupt** sends `session/cancel` and then answers every open ask
  with outcome `"cancelled"` — the spec's obligation once a client has
  cancelled.
- **`$/cancel_request`** from the agent (ACP's request-cancellation RFD,
  LSP-style `{requestId}`; no captured agent has sent one yet) answers
  that request with the `-32800` RequestCancelled error.
- **Process exit / `Close`** withdraws every ask without a reply — nobody
  is left to read one.

## Two model surfaces

ACP agents advertise their selectable models in one of two independent
ways, and an agent may ship either, both, or neither:

| Surface | Read from | Set with | Entry shape |
| --- | --- | --- | --- |
| `models` selector | `session/new` result `models.availableModels` / `currentModelId` | `session/set_model` | `{modelId, name, description}` |
| `model` configOption | `session/new` result `configOptions[ModelConfigOptionID]` | `session/set_config_option` | `{value, name, description}` |

Committed evidence: hermes has only the selector (70 models, no
`configOptions` at all), goose and claude-agent-acp have only the
configOption, codex has both.

`DiscoverModels` prefers the **selector** where both exist, and
`modelSetter` (session.go) resolves the setter in the same order — that
lockstep is what keeps a discovered id selectable. Codex shows why the
order matters: the two surfaces share no ids, the selector lists 15
entries (the `gpt-5.6-terra[low|medium|high]` reasoning-effort variants)
against the configOption's 3 coarse families, and only the selector can
name the live selection (`currentModelId` is `gpt-5.6-terra[medium]`
where the configOption flattens to `gpt-5.6-terra`). Sending an id to the
wrong setter is rejected by the agent.

An agent exposing **neither** surface gets `ErrUnsupported`, kept distinct
from a surface that exists and is empty (`nil, nil`). Collapsing the two
is what made hermes read as a model-less agent.

## Reasoning effort: the thought_level option

Not a knob: the surface is detected at runtime, like the mode transport.
ACP's configOption category `thought_level` is the effort select, and the
engine keys on the **category** because every agent picks its own id:

| Agent | id | Values (wire order) | Evidence |
| --- | --- | --- | --- |
| codex-acp 1.10.0 | `reasoning_effort` | low, medium, high, xhigh, max, ultra (each described) | `codex-acp-full.jsonl` line 5 |
| claude-agent-acp 0.75.1 | `effort` | default, low, medium, high, xhigh, max | `claude-agent-acp-full.jsonl` line 6 |
| goose 1.48.0/1.50.1 | `thinking_effort` | `off` only on the captured ollama models | `goose-acp-compact.jsonl`; goose `acp/response_builder.rs:322-358` |
| hermes-acp 0.22.2 | — | no configOptions at all | `hermescli/testdata/captures/effort-session-new.wire.jsonl` |

- **Start** sends `session/set_config_option {configId: <that id>, value:
  StartOptions.Effort}` after session/new or session/load and after the
  model, because the values are per model (claude-agent-acp: "Available
  effort levels for this model"; goose rebuilds the option on a model
  change). The value is the agent's own name, not checked against the
  list (which describes the session/new model); a rejection fails Start
  loudly, like a bad model. No thought_level option → Effort is ignored,
  per the StartOptions contract for a provider without the behavior.
- **SetEffort** (`provider.EffortSetter` on the engine session) is the
  same set, live. No option → `ErrUnsupported`; empty effort →
  `ErrUnsupported` too (a select has no unset — the runner's restart,
  which omits the set, restores the default).
- A `set_config_option` answer carrying a non-empty `configOptions` list
  replaces the retained one (the spec's full updated list; goose sends it,
  `acp/server/dispatch.rs:202-216`), so a later SetEffort sees the new
  model's option. An empty list is ignored — hermes answers `[]` to every
  set while advertising nothing. `config_option_update` notifications are
  still not read.
- **DiscoverModels** puts the values on the **Default model only**
  (`Model.Efforts`, `DefaultEffort` = currentValue): the probe session
  runs one model, and copying its list onto the others would invent
  levels. A one-value select is no choice and lists nothing (goose's
  `off`).

Whether a binding **declares** `BehaviorEffort` stays per binding and
evidence-based: hermes is Unsupported (no surface), goose is Unsupported
pending a capture on a reasoning model (it would light up through this
path), kiro-cli is uncaptured. Tests: `effort_test.go`, against the fake's
`effort`/`effort-selector` profiles, whose option id `fx_effort` matches
no real agent's.

## Complete mode (Fast Model)

`Engine.Complete(ctx, provider.CompleteRequest)` is the body of a
binding's `provider.Completer`: Mads's Fast Model stands in for a tuned
classifier — prompt in, JSON or short text out — and every ACP agent is a
coding agent whose own prompt tells it to explore. The bar is
claude-code's hermetic `claude -p` (`providers/claudecode/complete.go`).
Configured per binding by `Config.Complete`:

| Binding | `Mode` | Unasked classes | Cleanup | Extras |
|---|---|---|---|---|
| agycli | `default` | read, search | `agy conversations clean --yes <id>` | — |
| goosecli | `approve` | — | `session/delete` (fresh process) | bare `goose acp`; `GOOSE_DISABLE_SESSION_NAMING=true`, `GOOSE_MAX_TURNS=2` |
| hermescli | `default` | read, search, execute | `hermes sessions delete --yes <id>` | persona envelope; `UnpromptedLeavesNothing` |
| kirocli | (none) | — | none: `session/delete` tried, `-32601` | unverified |

**One call.**

1. Start a background sweep of the ledger (below); make an `os.MkdirTemp` scratch dir
   (removed after) — the process's cwd and the session's.
2. Spawn with `Complete.SpawnArgs` / `Complete.Env`, always owning its
   process tree; no MCP servers, no binding tool hooks or MCP `_meta`, no
   keys or settle points.
3. The system prompt is `req.System + "\n\n" + CompleteGuard` (optionally
   `WrapSystem`-wrapped), delivered by the binding's own `SystemPrompt`
   strategy (agy `_meta` append, goose extension method, hermes/kiro
   first-send prefix). No other persona. `CompleteGuard` is fixed: one-shot
   classifier, no tools (all refused), paths/commands/code are quoted from
   someone else's session, reply once with only what is asked. With it,
   every research run made no tool call; without it hermes ran 7 unasked
   tools in 141 s.
4. Mode `Complete.Mode` over the runtime-detected mode transport (as the
   read_only trust mode); model `req.Model` through `modelSetter` (selector
   or `ModelConfigOptionID`; no surface → `ErrUnsupported`), else the
   harness default.
5. One prompt. **Every** permission ask is refused (before the binding
   gate or trust table). A referee (`completeWatch`) watches the turn.
6. Result: the turn's agent text, trimmed (thought chunks excluded), and
   the prompt response's usage.

**Cancel policy** (Drew, 2026-12-23). The turn is stopped
(`session/cancel`, then up to 2 s for the agent to resolve it) and
`*provider.CompleteToolUseError` returned — which fastmodel treats as
unusable output and retries with feedback — when:

- a tool runs that was never asked about: a `tool_call` of an
  `UnaskedClasses` class (stopped at announcement — hermes's reads,
  searches and commands, agy's reads and `search_web`), or any call
  announced or updated as `in_progress`/`completed`/`failed` with no ask
  attributed to it → `Refused: false`, **immediately**;
- the `CancelAfterRefusals`-th refused ask → `Refused: true`. Default
  **2**: the model sees one refusal (and may well answer correctly next);
  the second stops it. 1 stops at the first.

An ask is attributed to the announced call with its `toolCallId`, else to
the oldest announced call not yet asked about or finished — hermes asks
under synthetic `edit-approval-N` ids, so its refused call's `failed`
update must not read as unasked.

**Timeout.** `Complete.Timeout` (default 30 s) bounds the whole call;
past it the turn is stopped and a plain error (not a tool-use error)
returned.

**Cleanup.** After the agent exits (Close), on every return path, the
session this call created — only that one — is removed, in the
background so the reply isn't held (hermes's CLI starts in ~5 s;
`WaitCompleteCleanups` waits for them):

- `Cleanup.Command(id)` when set (agy, hermes), run in the same
  environment as the agent; `Cleanup.Gone(output)` turns an already-gone
  failure into success. Ids are checked against `cleanupIDPattern` (no
  leading dash, whitespace, glob or path characters) before any command
  runs — `agy conversations clean --yes` with no id would match every
  conversation;
- else `session/delete` from a fresh agent process, by id, without a load
  (goose). It is sent **whether or not** `sessionCapabilities.delete` is
  advertised: goose 1.45.0 serves it unadvertised (1.64.0 advertises it),
  and gating on the advertisement leaked 487 discovery rows on pop-os. A
  knob declaring "delete available" would need per-version knowledge; the
  try needs none, and `-32601` is the honest "can't delete"
  (`errCleanupUnavailable`: the entry settles, the session stays — kiro);
- a session/new that fails or hangs after the agent persisted the session
  (goose wrote the row ~20 ms in, then stalled on an unreachable ollama)
  leaves no id: then every session `session/list` reports in the call's
  unique scratch cwd is removed the same way;
- `UnpromptedLeavesNothing` (hermes: no `state.db` row until the first
  prompt, probe-emptynew) skips the cleanup run for a never-prompted
  session.

**Ledger.** `Complete.LedgerPath` (`DefaultLedgerPath(name)` =
`$MADS_HOME/providers/<name>/complete-ledger.json`; each binding's
`Config.StateDir` overrides the dir) holds the created-but-not-cleaned
calls: an entry keyed by the scratch cwd is written as soon as initialize
answers and gains the id when session/new answers; it goes when the
cleanup succeeds (or the agent can't delete), and a failure counts an
attempt (dropped after 5). Every `Complete` and `SweepCompletions` (for a
binding to call at provider start — not yet wired into the router) retries,
in the background, the entries no live call owns: not claimed in this process, and not
written by another live pid in the last 10 minutes. Read-modify-write is
under an in-process mutex plus an `flock`; a corrupt file is set aside,
never guessed at. Nothing outside the ledger — an id this engine's
session/new returned, or a session in a scratch dir only it made — is
ever cleaned.

**Model discovery** uses the same machinery for its throwaway session:
`discard` sends `session/delete` regardless of the advertisement on a
fresh 2 s context (a probe ending near its deadline used to give the
delete up at once), logging a failure; a binding with a cleanup command
(agy: discovery left a 416 KB "(untitled)" conversation each time) runs it
after the probe exits; and a session/new failure after initialize gets the
list-by-scratch-cwd cleanup.

## The rule: enumerated knobs or a native adapter

A harness needing anything outside this enumerated set is the **signal it
needs its own adapter**, not a new knob. Every knob addition requires a
capture or goose-as-client citation — the design doc's knob-creep rule
(`docs/DECLARATIVE-PROVIDERS-DESIGN.md`: "Knob creep is how a 'generic'
engine becomes two harnesses' quirks in a trench coat"). The 2026-09
knob-fit exercise against three live agents beyond goose found every knob
covered and no gaps (`testdata/captures/README.md`, "Facts these captures
pin") — the set is considered closed until a citation-bearing counterexample
appears.

## Testing

- **Adversarial fake** (`fakeacp_test.go`): scripted stand-in profiles
  whose optionIds deliberately never mirror kinds and which withhold
  capabilities, so a client that hardcodes ids or skips gating fails.
- **Byte-replay of the committed goose captures** (`replay_test.go`): the
  fake serves each captured s2c line verbatim through the engine, proving
  it against real goose 1.48.0 output, not a hand-written approximation.
  The claude/codex/hermes captures pin `wire.go`'s types and the knob-fit
  verdict by citation (see wire.go's per-type comments).
- The `gooseConfig` fixture (`session_test.go`) **deliberately duplicates
  goosecli's production knob values**: an acprpc test cannot import
  `providers/goosecli` without a cycle, so the fixture pins the same facts
  independently (both cite the same captures).

Everything runs in CI with no agent installed; the bindings' own
conformance suites (goosecli, kirocli) exercise the engine end-to-end
through `providers/conformance`.
