# Antigravity adapter — design

A sixth provider adapter (spec §11, after claude-code, kiro-cli, goose, hermes and codex): Google's **Antigravity CLI** (`agy`),
driven **only** through its ACP server `agy acp` (JSON-RPC 2.0 over
newline-delimited stdio) on the generic engine at `providers/acprpc`.
Registry name `antigravity`, package `providers/agycli`, display name
"Antigravity (Gemini)" (Drew, 2026-12-23; the codex precedent is
"Codex (ChatGPT)").

**Every claim here is verified against a live binary**: agy **1.6.3** on
macOS 27.2 (arm64, the Mac) and Pop!_OS (x86-64, pop-os), 2026-12-23. The
evidence is 27 sanitized ACP captures under
`providers/agycli/testdata/captures/` (see its README) plus agy's own
release notes (`agy changelog`, cited as `changelog:<line>` against the
1.6.3 output) and Google's published docs (cited by URL). Captures were
driven by `providers/acprpc/testdata/captures/tools/capture_acp_agent.py`
and the probes in `providers/agycli/testdata/captures/tools/`.

## Decisions taken before design (Drew, 2026-12-23)

1. **The bar is all-native.** agy ships only when every row is Native,
   except rows Drew has ruled on case by case (below). Rows that are
   Unsupported today because agy's wire doesn't carry the facts stay
   Unsupported; we ask Google for the facts (§"Request to Google").
2. **ACP for everything.** No PTY transport, no headless `agy -p`
   stream-json, no reading agy's private SQLite store.
3. **One-shot is Emulated** (case 3): ACP has no one-shot, so OneShot is
   session/new → prompt → close, the same row every ACP provider has.
4. **Delegates: Unsupported now, ask Google** (case 1, option C).
5. **Background output: Unsupported now, ask Google** (case 2, option B).
6. **The emulation rule** (from case 2): reading a harness's own files is
   fine — the claude-code background reader already does it — but an
   emulation must be keyed by **structured data the harness emits**, never
   by prose or ordering.
7. **No Fast Model question to Google.** Every agy call runs agy's whole
   harness (its ~11k-token system prompt, its tools, its loop); mads hands
   it tasks. That is the "calling it as a tool or subagent from another
   harness" case the terms name as allowed, not a raw model proxy.
8. **The Gemini CLI catalog entry is dropped** (`pkg/harnesscatalog/
   harnesses/gemini.yaml`): Gemini CLI stopped serving consumer accounts
   on 2026-06-18.

## Compliance (Antigravity Additional Terms §6, read 2026-12-23)

Allowed by name: wrapping the unmodified harness with a third-party UI
over ACP, calling it as a subagent from another harness, headless mode.
Banned: using agy's credentials or entitlements outside its runtime,
modifying or bypassing the runtime, a raw model proxy, pooling one
person's entitlements across users. These become code rules:

- **Never read, copy, move or strip agy's login.** The adapter never opens
  anything under `~/.gemini/antigravity-cli/` that holds credentials, and
  never points agy at a different `--app-data-dir`/`--gemini-dir` (its
  login lives there). The vendored nanolize runner
  (`_vendor-nanolize/.../_agy_login.py`) copies the OAuth token file into
  temp homes — **that pattern must not be lifted.**
- **Sign-in only through agy itself**: `agy login` (as built; ACP
  `authenticate` and `agy acp --login` are agy's too); signed-in state
  from an existence-only file marker and from run-time `-32000`
  (§Sign-in).
- **No plan-quota display.** Never send `/usage` (its reply carries account
  quota — mac-compact-focus.jsonl line 19, redacted), never surface
  `_meta.antigravity.tier` (session/new result). Token counts agy emits
  per turn are fine. (Google asked T3 Code to remove quota display,
  2026-11-25.) A user typing `/usage` themselves just sees agy's reply.
- **Stock binary, one user per login.** The phone/mesh path is the same
  user on their own host; a second person driving one host's agy would be
  pooling.

## Shape of the work

| Piece | Where | Notes |
|---|---|---|
| Transport | acprpc engine | knob values in `engineConfig`, each cited |
| System prompt | **engine extension** | new `SystemPromptSessionMeta` mode: `_meta` on session/new and session/load |
| Session wrapper | `session.go` | MCP tool identity unwrapping, auto-review metadata (compaction needs none: the engine's `EventCompact` pair plus the prompt-response settle hint) |
| Trust | engine permission gate + `TrustModes` | §Trust |
| TranscriptReader | `transcript.go` + engine `LoadTranscript` | `session/load` replay in a short-lived `agy acp`, projected by the live stream's code |
| Sign-in | `signin.go` | `provider.SignInFlow` over ACP `authenticate` |
| One-shot | `OneShot` | the engine's ACP one-shot, through this binding's Start |
| Catalog / preflight | `pkg/harnesscatalog/harnesses/agy.yaml`, `pkg/preflight` | catalog entry, existence-only sign-in marker |

No SessionLocator: no PTY, and session/new returns the ref synchronously.

## Verified wire surface

`initialize` (linux-full.jsonl line 2):

- `agentCapabilities`: `loadSession`; `promptCapabilities` image, audio,
  embeddedContext; `sessionCapabilities` resume, close, load, list,
  additionalDirectories, fork; `mcpCapabilities.http`; `auth.logout`.
  agy sends most keys twice (camelCase and snake_case); read camelCase.
- `_meta.antigravity`: `tier`, `systemPrompt.append`, `autoReview`,
  `turnUsage` — all `true`, each used below.
- `authMethods`: `oauth-personal`, `gemini-api-key`, `agent-platform`
  (`terminal-login` is offered only to clients advertising ACP terminal
  auth — docs, "Authentication").

`session/new` result (linux-full.jsonl line 4): `sessionId` (UUID),
`models` (selector: `availableModels` of `<family>-<effort>` ids,
`currentModelId`), `modes` (`default`, `accept-edits`, `auto`, `plan`),
`configOptions` (`model` family, `thought_level`, `mode`),
`_meta.antigravity.tier` (account data — ignored).

Updates seen: `agent_message_chunk` and `agent_thought_chunk` (with
`messageId: "step-N"`), `user_message_chunk` (replay), `tool_call` /
`tool_call_update` (`toolCallId`, `kind`, `title`, `rawInput`,
`rawOutput`, `content` incl. `diff`), `usage_update` (`used`, `size`,
`_meta.antigravity.turnUsage`), `session_info_update` (title),
`current_mode_update`, `config_option_update`,
`available_commands_update`. Server→client requests: only
`session/request_permission` (options `allow`/`deny`, kinds
`allow_once`/`reject_once` — linux-perm-default.jsonl line 14).

## Knob table

| Knob | Value | Evidence |
|---|---|---|
| `Bin` | `agy` via binlocate (PATH, then `~/.local/bin`) | installer puts it at `~/.local/bin/agy` on both hosts |
| `SpawnArgs` | `acp` | docs "Connect your editor"; no `--process-per-session` (one process per mads session already isolates) |
| `BaseEnv`/`Env` | agentenv; **HOME must be the user's real HOME** in isolated mode | an empty HOME is signed out: session/new → `-32000 Authentication required` (mac-auth-required.jsonl line 4) |
| `TrustModes` | full → `default`, limited → `default`, read_only → `default`, auto_review → `auto` | §Trust |
| `SendModeAtSessionNew` | true | mode survives reload (changelog:939); set it explicitly every start |
| `ModelConfigOptionID` | `""` (use the `models` selector) | the selector's ids carry family+effort; §Models |
| `SystemPrompt` | `SystemPromptSessionMeta` → `{"antigravity":{"systemPrompt":{"append":…}}}` | §Persona |
| `ToolIdentity` | kind-based | every tool_call sets `kind` (edit/execute/read/other) |
| `Tools` (engine knob added in increment 4) | the MCP unwrap and the gate for mads's own server, persona tool intents and path scope (`agycli/tools.go`) | §Trust "Permission intents", §MCP servers |
| `MCPMeta` (engine knob added in increment 4) | `AlwaysLoad` servers → `_meta.antigravity.eagerMcpServers` | §MCP servers; mac-mcp-links-eager.jsonl |
| `PermissionAsksEveryCall` | false | `default` asks for edits and commands only; workspace reads never ask (mac-trust-default-allow.jsonl) |
| `CompactCommand` / `CompactFocus` | `/compact` / true | §Compaction |
| `OwnProcessTree` | true | `agy acp` is one process with an embedded server — it does not attach to agy's shared CLI server (`agy server status` inactive throughout a session, 2026-12-23) — so its tree is its own; shell tasks and MCP servers are its children, and a killed agy must not leave them (cancel/close already stop subagents and background tasks, changelog:830) |
| `Keys` | `KeyModeMessageRun`, no created namespace (set in increment 5 with the reader: conformance requires a provider declaring stable_keys Unsupported to emit no keys) | §Conversation keys |
| `Settle` | `PromptResponse` | §Transcript |
| `Fork` | true | session/fork for Fork+Resume, gated on `sessionCapabilities.fork` (engine knob added in increment 3) |
| `UsageCacheTokens` | true | maps `cachedReadTokens`/`cachedWriteTokens` onto Usage; opt-in because hermes also sends the fields (engine knob added in increment 3). `thoughtTokens` is already inside `outputTokens` (11398 in + 24 out = 11422 total, 22 of the 24 thought), so it is not added again |

## Trust

Trust is enforced by the engine's permission-reply gate (as for every ACP
provider): agy asks, mads answers by option **kind**, never by id.

| mads level | agy mode | gate | Evidence |
|---|---|---|---|
| read_only | `default` | the engine's read-only class gate, as for every ACP provider: allow read/search/think/fetch; reject edit, execute (incl. `call_mcp_tool`), delete, move | default asks before every edit and command; with reject nothing was created (mac-trust-default-reject.jsonl: one `write_file` request, rejected, no files) |
| limited | `default` | forward each ask to the user (StartOptions.Permissions) | mac-trust-default-allow.jsonl: `write_file` then `run_command` each asked |
| auto_review | `auto` | forward what agy escalates | agy's reviewer approves routine calls and escalates the rest; each `tool_call` and request carries `_meta.antigravity.autoReview {decision, mode, trigger}` (mac-trust-accept-edits-reject.jsonl lines for `write_file` approved, `run_command` escalated `default_fallback`; changelog:508) |
| full | `default` | allow every ask | no `--dangerously-skip-permissions`: one process serves one session, but keeping full in `default` means a later trust change needs no respawn |

Facts the UI and docs must state:

- **Read-only leaves system temp dirs writable.** agy's Request Review
  preset allows writes in "workspace + temp dirs" without asking when its
  sandbox is available. On Linux a `write_file` in `/tmp` ran unasked
  (linux-readonly-tmp-reject.jsonl), while in a home-dir workspace it
  asked and the rejection held (linux-readonly-home-reject.jsonl). On the
  Mac, `/tmp` (`/private/tmp`) asked. The project is never written; scratch
  space can be. Settings says so in the trust description.
- **Workspace writes ask only in `default`.** `accept-edits` and `auto`
  approve them without a request, so read_only and limited must stay on
  `default`.
- **auto_review is genuinely permissive.** In `auto`, after the sandbox
  refused `touch ~/…`, agy's reviewer re-ran the command outside the
  sandbox without asking (mac-outside-auto.jsonl). That is agy's reviewer
  doing its job; the trust description must not promise more.
- **`plan` is not read-only** — it ran `ls` and wrote a plan file into
  `~/.gemini/…/brain/` (linux-plan-mode.jsonl). Never map a level to it.
- Subagents' permission requests are forwarded to the client and their
  answers routed back (changelog:712), so trust holds inside delegated
  work too.

Permission intents (personas). IntentMatrix is one declaration per
provider, independent of trust (`providers/provider/intent.go`; the router
renders it in Settings, `services/router/internal/api/reads.go:117`).
Personas reach a provider two ways: path_scope as
`StartOptions.PersonaAllowedPaths` (`services/session/internal/runner/
runner.go:569-573`), and allowed/denied tool intents (read, write, edit,
shell, search, fetch, skill, mcp) as `StartOptions.ToolIntents`, resolved
through `provider.ToolIntentResolver` — claude-code's deny_commands is a
persona's denied `shell` intent (`providers/claudecode/claudecode.go:192`).
claude-code is today the only provider that enforces either. agy's
binding implements `ToolIntentResolver` over agy's tools and enforces
denials in the gate by the ACP `kind` each call carries. agy's own tool
names (from `agy -p --output-format stream-json`'s init event, 1.6.3) differ
from the names ACP shows (`write_to_file` arrives as `write_file`,
`view_file` as `read_file`), so the gate keys on `kind` and the resolver
lists both: write/edit → `write_to_file`, `replace_file_content`,
`multi_replace_file_content`, `sed_file`, `notebook_edit` (kind `edit`);
shell → `run_command`, `send_command_input`, `notebook_execution` (kind
`execute`); read → `view_file`, `list_dir`; search → `grep_search`,
`find_by_name`; fetch → `read_url_content`, `search_web`, `open_browser_url`
and the `browser_*` tools; mcp → `call_mcp_tool`; skill → none (skills are
prompt text, not a tool). Kinds seen on the wire are `edit`, `execute`,
`read` and `other` (`invoke_subagent`, `send_message`); a call whose kind
is `other` and whose name isn't in the resolver's table is denied at
read_only and forwarded to the user at limited (the engine's existing
behavior for every ACP provider). agy's web tools are the exception to
classifying by kind: `search_web` arrives as kind `search`
(mac-default-search-web.jsonl; ACP shows it under agy's own name), so the
gate classifies `search_web`, `read_url_content`, `open_browser_url` and
the browser family (`browser_*`, `*_browser_*`) as fetch by name first,
then falls back to kind; `grep_search` and `find_by_name` stay search.
A denied `read` intent can't be enforced: agy never asks before workspace
reads. A denied `fetch` intent can't stop web search either: `search_web`
ran without a permission request in both `default` and `auto`
(mac-default-search-web.jsonl, mac-auto-search-web.jsonl), so no request
reaches the gate at any level. Whether agy asks before `read_url_content`
is unobserved (the model never called it in four attempts; Google's
permissions doc says it defaults to Ask).
Because full also runs agy in `default` (above), agy asks before every
edit and command at read_only, limited **and** full, and every request
carries the target (`locations` for edits, `CommandLine` for commands) —
so the engine gate can refuse an out-of-scope edit or any command at those
three levels. (As built, increment 4: path_scope covers edits only, as
claude-code's hook covers only its file tools; commands are refused by a
denied `shell` intent, not by path. The gate is the engine's `Tools` knob,
run before the trust rules at every level, full included.) auto_review is the exception: `auto` approves workspace
edits, sandboxed commands and MCP tools whose server advertises
`readOnlyHint: true` without asking. See "path_scope at auto_review"
(decided: run such sessions at limited). Declared matrix: path_scope Native,
deny_commands Native, read_only Native, require_approval Native — each
under the auto_review rule below. One leak is shared by every level:
temp-dir writes don't ask (above), so path_scope cannot confine writes to
system temp directories.

## Persona (system prompt)

`session/new` `_meta.antigravity.systemPrompt.append` is honored; the
generic `_meta.systemPrompt.append` is ignored (mac-persona.jsonl: the
"agy" session ended its reply with the appended token, the "std" session
did not). agy **keeps** the appended prompt with the conversation: a
fresh process that `session/load`s without `_meta` still follows it, and a
`session/load` carrying a different append **replaces** it
(mac-persona-load-{1-new,2-bare,3-replace}.jsonl: TOKEN-ONE, TOKEN-ONE,
then TOKEN-TWO). So the adapter sends the persona's current text on every
session/new and session/load: a changed persona takes effect on resume,
an unchanged one is a no-op.

This needs one new engine mode, `SystemPromptSessionMeta` (a closure
building `_meta` for session/new and session/load), because no existing
mode puts the prompt on session/new. It is Native: nothing is written to
the repo or to `~/.gemini`, and the prompt never shows in the transcript
as a user turn.

## Models and effort

The `models` selector lists `<family>-<effort>` ids (`gemini-helium-high`,
`gemini-4-hydrogen-low`, …); `configOptions` splits them into `model`
(family) and `thought_level` (`low`…`xhigh`; docs add `None` and `Max`
where a model offers them). `session/set_model` with a selector id and
`session/set_config_option thought_level` both work (mac-config.jsonl).
Model discovery reads the selector from session/new (no model call);
mads's effort pill maps to `thought_level`. Both accounts listed only two
families (Helium, Hydrogen) where Google's headless docs list a dozen —
the list depends on plan and rollout, so it is always discovered, never
hardcoded.

## Session lifecycle

- **Start**: initialize → session/new (cwd, mcpServers, `_meta`) →
  set_mode. The ref is the `sessionId`, synchronous (RefAnnounce Native).
- **Resume**: session/load replays user, thought, tool and agent updates
  under the live keys (mac-load-subagent-parent.jsonl: `step-1`, the call
  id, `step-3`, `step-5` — identical to the live run).
  `session/resume` reopens without replay. A session loaded with a
  different `cwd` runs commands and writes there (mac-reroot-2-load-
  elsewhere.jsonl: `pwd` → the new folder, `here.txt` created there).
  agy can therefore reroot by reload; mads has no reroot operation yet
  (no interface method, no conformance probe — `providers/conformance/
  conformance.go:210`; no provider declares it), so the row stays
  Unsupported until one exists, and agy needs no new facts for it.
- **Interrupt**: `session/cancel` → `stopReason: "cancelled"`
  (linux-full.jsonl line 19); cancel also stops the session's subagents
  and background tasks (changelog:830).
- **Steering (mid-turn send)**: agy steers a running turn when a second
  `session/prompt` arrives; both requests resolve `end_turn` and the reply
  folds in (mac-steer.jsonl). mads can't use it yet: the acprpc engine
  allows one prompt in flight and refuses a second with
  `ErrTurnInFlight`, as for every ACP provider, and no matrix row covers
  mid-turn sends. Recorded here for a later engine change, not part of
  this adapter.
- **Turn length**: a turn stays open until non-daemon background tasks and
  subagents finish (changelog:732; linux-background.jsonl: the turn ended
  only after the 30 s command). Daemon tasks (dev servers) let it end.
  mads shows Working for the whole span — correct, not a stall.
- **Fork**: `session/fork` returns a new session that inherits the
  history and diverges from it: the fork recalled ALPHA and BETA, the
  original still only ALPHA (mac-fork.jsonl). mads's Branching is
  fork-on-resume (`StartOptions.Fork` + `Resume`): load is not needed —
  `session/fork` of the ref, then prompts go to the new id. Native.
  (`_meta.jetbrains.air.fork` messageId forks at a turn, changelog:408 —
  not used.)
- **Close**: `session/close` (advertised), then process exit.

## Conversation keys

agy's keys are stable across live and replay: text and thinking chunks
carry `messageId: "step-N"` (the step index in agy's trajectory, unique in
a conversation and continuing across `/compact`), tool calls carry
`call_<digits>` `toolCallId`s. `KeyModeMessageRun` with no created
namespace fits; a thought and its reply may share a step (thinking run 0,
text run 1), in the same order on replay. User messages carry no
messageId and agy stores no caller id, so there is no `KeyedSender`: the
reader keys user rows by position (`user:turn-<n>`) and the session child
matches mads's sends to them on settle, as for goose and hermes. Proven on
agy's own bytes (three live/load capture pairs replayed through the
adapter) and once end to end against real agy (the conformance
stable_keys probe, 2026-12-23). StableKeys, StoredThinking and
StoredToolDisplay are Native.

One display wrinkle: agy can announce a call in its permission phase as
"File a.txt" and finish it as "File ../../../../tmp/…/a.txt" (rendered
against the workspace's real path — macOS `/tmp`; mac-trust-default-
reject), and the replay keeps the finished title. So on a Keyed session
the engine re-shows a call whose terminal `tool_call_update` changed its
title or kind (a repeat `tool_use` is an update — docs/CHAT-STREAM-DESIGN.md
§2); the plain stream is unchanged.

## Transcript

TranscriptReader runs a short-lived `agy acp` in the conversation's own
folder: initialize, a bare `session/load` of the ref (no `_meta`: the kept persona
is untouched; no mode, model or config option: a read writes nothing),
collect the replayed updates until the load response, `session/close`,
exit — `acprpc.Engine.LoadTranscript`, which projects the replay through
the live stream's own update handling, so the projection is one code path.
Not read: agy's `conversations/<id>.db` (protobuf blobs) or `brain/<id>/
.system_generated/logs/transcript.jsonl` (private, no ACP call ids).
Retention: agy prunes with `agy conversations clean`; the transcript-missing
notice covers a pruned ref (`-32002` → `ErrTranscriptMissing`).
`session/list` hides subagent conversations (linux-list.jsonl) — expected.

**Which folder.** agy renders a file call's title (`File <path>`)
relative to its process's working directory, live and on every replay;
the load's `cwd` param doesn't affect it (probe 2026-12-23: process cwd W
→ `File t.txt` as live whatever the load's cwd; process cwd scratch →
`File ../ws/deep/er/t.txt`). So the reader spawns agy in the folder the
live session's agy ran in: the cwd this provider started the session with
(the adapter's live-session tracker, kept after the session ends), else
`session/list`'s `cwd` for the ref (engine `ListSessions`, same spawn
rules, remembered), else a scratch dir — folder unknown or gone (a
removed worktree) — where the read still works and a path-naming title
may differ from the live one. The engine's one directory serves as both
the process cwd and the load's `cwd`; the latter only decides where later
commands would run, and the reader runs none.

Probed 2026-12-23 (agycli README "Wire facts probed" 7–10):

- **A second process is safe.** A reader loading a conversation another
  `agy acp` holds open — right after a turn, mid-turn, held open across
  that process's `/compact` — sees a consistent history, and the live
  process's later turns are all there afterwards. So the read never needs
  the live session's own process (which could only re-load its own open
  session). An unprompted load leaves the conversation's folder as it was
  (`session/list` still reports the original `cwd`). (This probe also
  concluded titles are stored, not re-rendered — wrong, see "Which
  folder" above.)
- **The store is written as items stream**: mid-turn, a load replays the
  in-flight reply cut short under its final key. A stored row settles the
  live item with its key, so while a session the provider started has a
  prompt in flight on the ref and the last stored user row is that prompt,
  the reader holds that turn back. It is whole by the prompt response, the
  one settle point (`Settle.PromptResponse`).
- **No incremental reader**: every load replays everything and ACP has no
  cursor; a read is ~1.5 s (spawn, load, close).

## Compaction

`/compact` with trailing focus text compacts and follows the focus
("Context compacted. Created files: a.txt, b.txt" for "keep only the names
of files that were created" — mac-compact-focus.jsonl). There is no
compaction event: the signal is the turn's end plus `usage_update.used`
dropping (13092 → 11687; not always — linux-compact's only update rose,
11997 → 14004, the next turn's corrects it). Compaction and CompactionFocus
are Native; the engine's existing compaction turn covers it with no
wrapper: `EventCompact` start at the first update, done (success unless
the prompt errored or was cancelled) at the prompt response, then the
settle hint and the turn end carrying the latest `used`.

Compaction doesn't rewrite the history agy replays: every earlier turn
still loads, then `"/compact"` and `" <focus>"` as two user chunks and the
pass's reply under its own step (probe 2026-12-23). The reader joins the
command back together and folds the turn into one `compact` row
(`Trigger: manual`, Text = agy's reply), matching the live stream, which
reports the pass as an `EventCompact` pair and never streams the reply.
`AGY_CLI_AUTO_COMPACT_OVERRIDE` controls agy's auto-compaction
(changelog:257); mads leaves it alone.

## MCP servers

Client-configured stdio and HTTP servers work (mac-mcp-stdio.jsonl:
marker token returned). Three facts shape the adapter:

1. agy **renames** servers to identifier-safe names (`mads probe` →
   `mads_probe`) but **keeps hyphens**: mads's own server, `mads-links`
   (services/session/internal/runner/capability.go:123), stays
   `mads-links` (mac-mcp-links-*.jsonl, increment 4). The binding maps
   agy's names back to mads's (non-`[A-Za-z0-9_-]` → `_`).
2. Tools load **lazily**: the model first `read_file`s agy's cached schema
   (`~/.gemini/antigravity-cli/mcp/<server>/<tool>.json`), then calls
   `call_mcp_tool {ServerName, ToolName, Arguments}` (kind `execute`).
   `_meta.antigravity.eagerMcpServers` (changelog:486) loads schemas
   eagerly; then the call is a tool of its own, `mcp_<server>_<tool>`,
   kind **`other`**, rawInput the arguments plus agy's `toolSummary`, with
   no schema read first (mac-mcp-links-eager.jsonl). The binding sends it
   for every `MCPServerRef.AlwaysLoad` server (mads's link tools) and
   unwraps both shapes (engine `Tools` knob) into the
   `mcp__<server>__<tool>` identity mads's tool display expects.
3. MCP calls **ask** in `default`, in both shapes. mads's own server
   (`MCPServerRef.Builtin`, a field added in increment 4) is allowed by
   the gate at every level (link tools must work at read_only) and is not
   governed by the persona's `mcp` intent; other servers follow the
   level's rules, and a persona refusing `mcp` denies them.

## Delegates — Unsupported (ruling 4)

`invoke_subagent` appears as a parent tool call (`Role`, `Prompt`,
`Model`, `TypeName`) that completes immediately; the subagent runs
asynchronously and **nothing about it reaches the wire**: no child
session updates, no start or finish event (mac-subagent-watch.jsonl — all
30 lines are the parent's). The child's id appears only as a
`conversation://<id>` link in the parent's prose; its finish only as more
parent prose. The child's own transcript loads natively by id
(linux-load-subagent-child.jsonl). By ruling 6, prose is not a key, so
DelegateLifecycle, DelegateTranscript, DelegateSteer and DelegateStop are
Unsupported until agy emits structured subagent events.

## Background output — Unsupported (ruling 5)

A backgrounded `run_command` stays `in_progress` and reports its whole
output on completion (linux-background.jsonl line 17); nothing streams.
agy writes a live log at `brain/<conv>/.system_generated/tasks/task-N.log`
(N = agy's step index), but the call → task link exists only as prose in
agy's private `transcript.jsonl` ("running as a background task with task
id: <conv>/task-2"), which carries no ACP call id, and the log has no end
trailer. Mapping by position breaks on parallel calls (ruling 6). The
claude-code seam (`provider.BackgroundOutputReader`,
`providers/claudecode/background_output.go`) needs exactly one structured
fact — a task id or log path on the call — and the shared tailing, file
checks (`pkg/ownedfile`) and dock streaming then work unchanged. Until agy
sends it, BackgroundOutput is Unsupported; the completed call still shows
the full output.

## One-shot — Emulated (ruling 3)

The engine's ACP one-shot: session/new (persona via `_meta`, mode per
trust) → prompt → collect → session/close. OneShotStream and
OneShotResume are Emulated the same way.

**Fast Model is not this path (corrected 2026-12-23, sign-off journey 7).**
Fast Model's "use my provider" mode needs `provider.Completer` — a
hermetic completion: no session left behind, no tools, no conversation
(`providers/provider/provider.go`, `providers/fastmodel/dynamic.go`; no
silent fallback). Only claude-code (and fake) implement it; no ACP
provider does, so Fast Model has never run on hermes, goose, codex or
kiro either, and agy fails the same way (`no Fast Model backend
available`). A hermetic, tool-less agy completion is also the shape the
terms ban ("a raw model proxy for … an inference backend"). Pending
Drew's decision between: no Fast Model on agy (as every other non-Claude
provider), a non-hermetic Completer over the ACP one-shot, or a Gemini
API-key endpoint through the existing OpenAI-compatible Fast Model
setting.

## Sign-in

- Detection at inventory time follows the claude-code catalog precedent:
  an **existence-only** marker (never opened) on agy's login file,
  `antigravity-oauth-token-unified` under the config home — present on
  Linux; macOS keeps the login in the Keychain, so the marker is absent
  there, exactly as for claude-code's `.credentials.json`. Not `agy login
  --status`: it verifies the token against `oauth2.googleapis.com` (with
  a dead proxy it failed "could not verify saved credentials"), and the
  catalog's markers are never network calls. The authoritative signal is
  run time: `-32000 Authentication required` on session/new or prompt
  (mac-auth-required).
- Signed out at Start (increment 6): agy refuses at `session/new`, before
  any turn, so no auth `EventError` ever comes. The adapter returns
  `provider.ErrSignInRequired` (a `*provider.SignInRequiredError` naming
  the login) from Start, OneShot and Models, and the session runner signs
  that login out on it, as on an auth-refused turn, without counting the
  start as a failed harness start for learned compatibility. Provider-
  neutral: any adapter whose harness refuses a signed-out login at start
  can return it. (Rejected: a session that pretends to start and fails its
  first turn instead, which would lie about Start and leave OneShot and
  Models with nothing to defer to.) The send that woke the session then
  reads as failed for auth, with Sign in (docs/AUTH-SIGNIN-DESIGN.md
  "Refused at start"). A session created signed out is kept, asleep, not
  rolled back (`POST /sessions` answers 201), so its opening message is
  that send, as a claude-code or codex session's first turn would fail.
- Account key: `antigravity:<HOME>/.gemini/antigravity-cli`, a path from
  the spawn's HOME, never opened (`AccountKeyer`). Not `agy login
  --status` (a network call).
- Flow, as built: `provider.SignInFlow` over **`agy login --no-browser`**,
  not ACP `authenticate`. SignIn is a command and its output, which
  `authenticate` (a JSON-RPC exchange, agy opening the browser on the
  host) isn't. `--no-browser` prints a Google authorize URL redirecting to
  `https://antigravity.google/oauth-callback` and reads the code (or the
  callback URL) from stdin: one OpenURL + AskCode, the same on every
  device, phone included, no listener. agy's browser flow (`open` on PATH,
  a random-port localhost listener) prints no paste fallback, so a taken
  port or a phone would have no way to finish; codex's precedent is the
  one flow that works everywhere. Recorded output and the comparison:
  `providers/agycli/README.md` "Sign-in". `agy login` (browser flow) is
  the terminal fallback (`Authenticator`). `terminal-login` is offered
  only if mads advertises ACP terminal auth; it doesn't.
- Retry after sign-in: agy shares cached credentials across processes and
  retries Keychain contention itself (changelog:142); the existing
  bounce+resend (signin-retry precedent) applies unchanged — the restart
  is a fresh `agy acp`.
- `auth.logout` exists; mads never calls it.

## Capability matrix

| Behavior | Level | Support | Basis |
|---|---|---|---|
| interactive | required | Native | §Session lifecycle |
| interrupt | required | Native | session/cancel |
| one_shot | required | Emulated | ruling 3 |
| one_shot_stream / one_shot_resume | optional | Emulated | ruling 3 |
| resume | expected | Native | session/load |
| transcript | expected | Native | session/load replay |
| model_discovery | expected | Native | models selector |
| cost_reporting | expected | Native | per-turn usage incl. thought + cache |
| acp | expected | Native | the transport |
| pty | expected | Unsupported | ruling 2 (ACP satisfies the one-of rule) |
| trust_limited / trust_read_only / trust_auto_review | expected / expected / optional | Native | §Trust |
| ref_announce | expected | Native | synchronous sessionId |
| mcp_servers | optional | Native | §MCP |
| compaction / compaction_focus | optional | Native | §Compaction |
| stable_keys / stored_thinking / stored_tool_display | optional | Native | §Conversation keys |
| branching | optional | Native | session/fork (mac-fork) |
| cwd_reroot | optional | Unsupported | mads has no reroot operation; agy can (mac-reroot) |
| delegate_lifecycle / _transcript / _steer / _stop | optional | Unsupported | ruling 4 |
| background_output | optional | Unsupported | ruling 5 |

Every Required and Expected row is Native or ruled. The Unsupported rows
are the two Google requests, the PTY ruling, and cwd_reroot (no mads
operation exists).

## Registration and plumbing

Following the hermes (`fc9a1832`, `05eb1d1a`) and codex (`3dd6a301`,
`97e4d785`) commits:

- `cmd/mads` (run.go `-provider antigravity`, main.go, seed.go),
  `services/router`, `services/session`, `services/pipeline`
  registrations; `pkg/preflight` (providers.go; compatibility is learned
  at run time, not a declared range — providers.go:168);
  `pkg/binlocate`; `pkg/harnesscatalog/harnesses/agy.yaml` (home
  `~/.gemini/antigravity-cli`, existence-only auth marker — §Sign-in;
  install `curl -fsSL https://antigravity.google/cli/install.sh | bash`
  to `~/.local/bin/agy`, verbatim from the getting-started page; agy
  updates itself, `agy update` by hand); `gemini.yaml` deleted.
- UI: `providerBehaviors.ts`, `HarnessMark.tsx` (a mark of its own),
  `ModelPill.tsx`/`modelDisplay.ts` (family + effort), `trustLevels.ts`
  (the temp-dir and auto-review wording), `ModelsSection.tsx`,
  `paired/model.ts`, `HarnessesCard.tsx`, `WorkspaceStep.tsx`,
  `router/fixtures.ts`; `ui/e2e/settings.spec.ts`.
- Docs: `providers/README.md`, `providers/acprpc/README.md` (the new
  system-prompt mode), `providers/agycli/README.md`.

## Testing

- **Conformance** against a scripted fake ACP agent replaying the captures
  (the hermes/goose `fake*_test.go` pattern); no agy binary in CI.
- **Hermetic test binaries**: `MADS_AGENT_BIN_DIR` confines `agy` like
  every harness, so `make ui-smoke` and service tests never launch the
  real one (hermetic-agent-binaries precedent). As built (increment 9):
  e2e points it at an empty dir (the Settings journey asserts agy reads
  not installed) and ui-smoke drives the `fake` provider, so no fake
  `agy` there needs to speak ACP; the Router boot guard and the session
  argv audits put a logging `agy` stand-in in it and trap PATH. The ACP
  stand-in lives in the package's own tests. Never run e2e against a
  plain build.
- **Real-binary smoke**, opt-in `MADS_AGY_SMOKE=1`: start, tool turn,
  cancel, transcript keys vs live, resume, compaction with focus, fork,
  persona, read-only reject, MCP marker (`providers/agycli/README.md`).
  Run on the Mac's account: pop-os's is on the free tier. First run
  (2026-12-23): all pass but the transcript's tool titles, which agy
  renders relative to the reading process's folder; fixed by reading from
  the conversation's folder (§Transcript), rerun the same day: all pass.
- **Cross-system sign-off** (inline, not delegated): chat, links and
  leader reactions with agy as leader and as follower, a pipeline run,
  synthesis and retro through Fast Model, a phone send over mesh, Sign in
  and Retry.

## Increments

1. Captures README + this doc (this change).
2. Catalog and preflight: `agy.yaml`, binlocate, compat, `gemini.yaml`
   removed.
3. Engine: `SystemPromptSessionMeta`; adapter core in `providers/agycli`
   (knobs, Start/Resume/Interrupt/models/usage/ref, OwnProcessTree, fake,
   conformance).
4. ToolIntentResolver and path scope (plus the auto_review decision);
   MCP unwrap and the orchestrate-server allowance. (Trust levels and fork
   landed in increment 3 on the engine's existing gate.)
5. Transcript via session/load; keys, thinking, tool display; compaction
   settle. (Done: engine `LoadTranscript`, the in-flight hold-back, the
   keyed tool-display refresh; no session wrapper needed.)
6. Sign-in flow, and a provider-neutral sign-in-required error at Start:
   agy refuses at session/new (`-32000`), before any turn, so the runner
   must route a typed Start error into its existing signed-out path
   (`services/session/internal/runner/auth.go`) and not count it against
   learned compatibility.
7. Registration across services, `mads run`, agentenv HOME passthrough.
8. UI.
9. Hermetic fake binary, real-binary smoke, READMEs.
10. Cross-system sign-off; final matrix.

3 depends on 2; 4–6 run in parallel after 3; 7–8 follow a stable matrix.

## path_scope at auto_review (decided: A, Drew 2026-12-23)

At auto_review agy approves workspace edits without asking, so a persona's
path scope can't be checked there. Options:

- **A. Run such sessions at limited.** When `PersonaAllowedPaths` is set
  and trust is auto_review, the adapter starts agy in `default` and the
  gate enforces the scope; the trust pill shows the session as limited
  (the same shape as `provider.EffectiveTrust` mapping auto_review to
  limited on a provider without a reviewer). More approval cards, scope
  holds.
- **B. Keep `auto` and declare path_scope Emulated**: the gate still
  refuses the edits agy *does* escalate, and Settings says the scope is
  not enforced at auto_review.
- **C. Refuse the combination** at Start with an error naming both.

**Decided: A.** It's the only option where the persona's promise holds,
and it reuses an existing fallback shape.

As built (increment 4): the provider implements
`PersonaRestrictionsHoldAtAutoReview(allowedPaths, intents)`
(`provider.PersonaScopeAtAutoReview`, optional; not implementing it means
the restrictions hold at auto_review, claude-code's case, or that there
are none to lose, goose/kiro) and judges the persona's actual
restrictions; `provider.EffectiveTrustFor(trust, provider, allowedPaths,
intents)` turns auto_review into limited when it reports false. The
Session runner calls it for `StartOptions.Trust` after folding the
persona; the Router calls it in `decorateSession`, reading the session's
persona (`Session.Agent`) only for an auto_review session on a provider
implementing the interface (once per persona per list).

agy's rule: the restrictions hold at auto_review only when the persona
sets **no path scope** and blocks **none of workspace edits** (the
write/edit intents), **commands** (shell) **and MCP tools** (mcp) — a deny
naming one, or an allowlist naming none of a class. That is exactly what
`auto` approves without asking: workspace edits and sandboxed commands
(mac-trust-auto-allow.jsonl), and MCP tools whose server advertises
`readOnlyHint: true` (mac-auto-mcp-readonly.jsonl; agy's changelog says
the same; in `default` the same call asks and the rejection holds,
mac-default-mcp-readonly.jsonl) — so a scope or an edit, shell or mcp
restriction would leak there. mads's own MCP server is allowed by the
gate at every level and isn't governed by the persona's mcp intent, so
the mcp check concerns other servers. Fetch is not in the rule: web
search never asks at any level, so running at limited wouldn't make a
fetch denial hold. Reads never ask either, so a read restriction is
unenforceable everywhere and no reason to downgrade. The check runs the
gate's own `blocks` over the gate's own intents (`tools.go`), so
enforcement and downgrade can't drift. This matters because generated
personas nearly always carry an allowlist (`pkg/agentgen`): it keeps
auto_review only if it names write or edit, shell and mcp; one without
mcp (`pkg/agentgen`'s example `[shell, read, write]`) runs at limited.

## Request to Google

The two requests (subagent events, background task ids) plus a third
(a strict permission mode over ACP, which would close the temp-dir gap)
are written up for Drew to send in `~/Desktop/antigravity-acp-requests.md`.
When agy ships any of them, the matching Unsupported row is revisited.
