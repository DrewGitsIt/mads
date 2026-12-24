# providers/agycli

The Antigravity adapter: Google's Antigravity CLI, `agy`, driven only
through its ACP server `agy acp` on the generic engine at
`providers/acprpc`. Registry name `antigravity`, display name "Antigravity
(Gemini)". Design and decisions:
[`docs/ANTIGRAVITY-ADAPTER-DESIGN.md`](../../docs/ANTIGRAVITY-ADAPTER-DESIGN.md).
Evidence: [`testdata/captures/`](testdata/captures/README.md) (agy 1.6.3)
plus the probes under "Wire facts probed" below.

The adapter core and knob values (increment 3 of the design doc's plan);
the tool-intent resolver, path scope, the auto_review fallback for a
restricted persona, and the MCP unwrap with mads's own server's allowance
(increment 4); the TranscriptReader over `session/load` replay, the
conversation keys and settle point (increment 5); sign-in (increment 6).
Increment 7 registers it in the Router, session and pipeline registries
and `mads run -provider antigravity` (no `-agy-args`: the spawn takes
none). Isolated env mode needs no agy-specific passthrough: agy has no
home variable, and HOME — where it finds its login, and on macOS the
Keychain — is on agentenv's base allowlist. The UI is increment 8. Increment 9: the real-binary smoke and the hermetic
test setup (below).

| File | What |
|---|---|
| `agycli.go` | Provider, Config, knob values, Matrix, IntentMatrix, Start/OneShot/Models, the typed agy error codes |
| `tools.go` | ToolIntentMap, the engine's `Tools` hooks (MCP unwrap; the gate for mads's own server, persona tool intents and path scope) and `MCPMeta` (eager MCP servers) |
| `transcript.go` | Transcript / KeyedTranscript over `session/load` replay (`acprpc.Engine.LoadTranscript`), user and compaction rows, the in-flight hold-back |
| `signin.go` | the login's account key (`AccountKeyer`), `agy login` (`Authenticator`), and the headless sign-in (`SignInFlow`) |
| `signin_test.go` | the sign-in's Watch and Paste against the recorded `agy login` output in `testdata/login/` |
| `fakeagy_test.go` | the scripted stand-in `agy acp`, serving the captures' initialize and session/new bodies verbatim and replaying its history in agy's replay shape |
| `capturereplay_test.go` | the stand-in's capture mode: a committed capture served byte for byte, and the live-vs-load key test on three capture pairs |
| `agycli_test.go`, `tools_test.go`, `transcript_test.go` | the conformance run and the binding's own wire, gate and reader tests |
| `smoke_test.go` | the real-binary smoke, `MADS_AGY_SMOKE=1` (below), and its stdio MCP stand-in |

## Compliance

Hard rules from Google's Antigravity Additional Terms §6 (design doc
"Compliance"), enforced in code:

- **Stock binary, `agy acp` only.** `Config` has no `ExtraArgs`: the spawn
  is exactly `[acp]` (the fake fails on anything else), so
  `--app-data-dir`/`--gemini-dir`/`--cli_dir_name` and
  `--dangerously-skip-permissions` can never be passed.
- **agy's login is never touched.** Nothing here opens, reads, copies or
  moves anything under `~/.gemini/antigravity-cli/` (the account key is
  that path as a string); the adapter only speaks ACP to agy, and signing
  in is agy's own `agy login`. HOME must be the user's real one (an empty HOME is signed
  out, `mac-auth-required.jsonl`).
- **No plan-quota display.** `/usage` is never sent (the fake fails if it
  is), and `_meta.antigravity.tier` on session results is never read — the
  engine decodes no `_meta` off them. Per-turn token counts are fine.

## Matrix, row by row

| Behavior | Support | Why |
|---|---|---|
| interactive, acp | Native | `agy acp` is an ACP v1 server |
| pty | Unsupported | ruling 2: ACP for everything |
| interrupt | Native | `session/cancel` → `stopReason: "cancelled"` (linux-full line 19) |
| resume | Native | `session/load` replays and keeps context (linux-load, mac-persona-load-2-bare) |
| one_shot, one_shot_stream, one_shot_resume | Emulated | ruling 3: the engine's ACP one-shot (new or load → prompt → close) |
| model_discovery | Native | the `models` selector on session/new — no model call |
| cost_reporting | Native | per-turn prompt-result usage; usage_update for occupancy (below) |
| ref_announce | Native | session/new returns the `sessionId` synchronously |
| trust_limited, trust_read_only | Native | agy's `default` mode asks before every edit and command; the engine's gate answers by kind (below) |
| trust_auto_review | Native | agy's `auto` mode, its own reviewer (mac-trust-auto-*) |
| mcp_servers | Native | the engine threads `mcpServers` into new/load; agy registers and calls them (mac-mcp-stdio, mac-mcp-links-*); calls unwrap to `mcp__<server>__<tool>` (below) |
| compaction, compaction_focus | Native | `/compact <focus>` compacts and follows the focus (mac-compact-focus) |
| branching | Native | `session/fork` of the stored ref (mac-fork; probe below) |
| cwd_reroot | Unsupported | agy can reroot by reload (mac-reroot-*), but mads has no reroot operation |
| transcript | Native | `session/load` replay in a short-lived `agy acp` (below, "Transcript") |
| stable_keys | Native | text/thinking `step-N:<run>` and tool `call_<digits>` keys are agy's own ids, identical live and replayed (three capture pairs, `TestCapturedLiveKeysEqualCapturedLoad`; the conformance probe against the stand-in and once against real agy, below) |
| stored_thinking | Native | `agent_thought_chunk` replays under its live step with the same text (mac-subagent-watch line 13 / mac-load-subagent-parent line 5) |
| stored_tool_display | Native | a replayed `tool_call` carries every field of the call's live terminal update (kind, title, rawInput, rawOutput, content); a keyed live stream re-shows a call whose title moved after its announcement (below) |
| delegate_lifecycle, _transcript, _steer, _stop | Unsupported | ruling 4: nothing about a subagent reaches the wire but prose (mac-subagent-watch) |
| background_output | Unsupported | ruling 5: a background `run_command` reports nothing until it ends (linux-background) |

IntentMatrix: deny_commands, path_scope, read_only and require_approval
all Native — see "Persona restrictions" below.

The conformance suite (`TestConformanceAgainstScriptedBinary`) passes every
row against the stand-in with no agy installed.

## Knobs

Every value cites its evidence in `engineConfig`; the short form:

| Knob | Value |
|---|---|
| `Bin` | `agy` via `binlocate.Resolve` (PATH, then the catalog's `~/.local/bin` once increment 2's `agy.yaml` lands; honours `$MADS_AGENT_BIN_DIR`) |
| `SpawnArgs` | `[acp]` |
| `TrustModes` | full, limited, read_only → `default`; auto_review → `auto` (`plan` is never mapped — it is not read-only) |
| `SendModeAtSessionNew` | true — sent as `session/set_config_option` configId `mode`, agy's category-"mode" option |
| `ModelConfigOptionID` | `""` — the `models` selector (`<family>-<effort>` ids, `session/set_model`) |
| `SystemPrompt` | `SystemPromptSessionMeta` → `{"antigravity":{"systemPrompt":{"append":…}}}` on new, load and fork |
| `ToolIdentity` | kind-based |
| `PermissionAsksEveryCall` | false — agy never asks for workspace reads |
| `CompactCommand` / `CompactFocus` | `/compact` / true |
| `OwnProcessTree` | true |
| `Keys` | `KeyModeMessageRun`, no created namespace, thinking counted with text |
| `Settle` | `PromptResponse` only (below, "Settling") |
| `Fork` | true |
| `UsageCacheTokens` | true |
| `Tools` | `sessionTools` (tools.go): the MCP unwrap and the persona/orchestrate gate |
| `MCPMeta` | `mcpMeta` (tools.go): `AlwaysLoad` servers → `_meta.antigravity.eagerMcpServers` |

## Trust

Every level but auto_review runs agy in `default`, which asks before every
edit and command (mac-trust-default-allow: `write_file` then `run_command`
each asked) and never before workspace reads. The engine answers each
`session/request_permission` by option **kind** — agy's options are
`allow`/`deny` with kinds `allow_once`/`reject_once`:

- read_only: the gate alone — edit and execute denied (mac-trust-default-
  reject: the rejected `write_file` failed and wrote nothing);
- limited: forwarded to the user (`StartOptions.Permissions`), else the
  gate (execute denied);
- full: allowed. Full stays in `default` rather than skipping agy's
  permissions, so a later trust change needs no respawn;
- auto_review: agy's `auto` mode; whatever its reviewer escalates is
  forwarded unfiltered.

Before any of that, the binding's gate (tools.go, the engine's `Tools`
knob) answers at every level: mads's own MCP server is allowed, a
persona's refused intents and out-of-scope edits are denied (below).

Left as every ACP binding has them: read_only allows the `fetch` class
(the design doc's table allows it too — an earlier note here said
otherwise), and an `other` call the gate doesn't know (`invoke_subagent`,
`send_message`) is denied at read_only and forwarded at limited. Temp-dir
writes don't ask where agy's sandbox allows them
(linux-readonly-tmp-reject), so read_only leaves system temp dirs
writable.

## Persona restrictions

A persona reaches agy as `StartOptions.ToolIntents` (allow/deny over the
portable intents) and `StartOptions.PersonaAllowedPaths`. Both are
enforced by the gate on the asks agy's `default` mode makes before every
edit and command, at read_only, limited **and** full:

- **Tool intents**, by the ACP kind every call carries (agy's internal
  names differ from ACP's — `write_to_file` shows as `write_file` — so
  the gate keys on the kind; `ToolIntentMap` lists both): edit →
  write and edit (the kind can't tell them apart, so denying either
  refuses every edit), execute → shell, search → search, fetch → fetch,
  MCP calls → mcp. The one exception is agy's web tools, classified by
  name: `search_web`, `read_url_content`, `open_browser_url` and the
  browser family (`browser_*`, `*_browser_*`) are fetch whatever their
  kind — `search_web` arrives as kind `search` (mac-default-search-web).
  `grep_search` and `find_by_name` stay search. A denied intent, or an
  allowlist naming none of the call's intents, is refused.
  **A denied `read` can't be enforced**: agy never asks before workspace
  reads. **Nor can a denied `fetch` stop web search**: `search_web` ran
  without a permission request in both `default` and `auto`
  (mac-default-search-web, mac-auto-search-web), so no request reaches
  the gate at any level. Whether agy asks before `read_url_content` is
  unobserved (the model never called it in four attempts; Google's
  permissions doc says it defaults to Ask); where it asks, the gate
  refuses it for a fetch-denying persona.
- **path_scope**, edits only (claude-code's precedent: its hook matches
  the file tools; commands are the shell intent's business): every
  target — the request's `locations` and the rawInput `Path` — must be
  inside an allowlisted root, compared as real paths (agy announces
  `/tmp/x` and asks with `/private/tmp/x`; a symlink inside a root that
  points out is refused). An edit with no target is refused.

**auto_review** runs agy's `auto` mode, which approves workspace edits,
sandboxed commands and MCP tools whose server advertises
`readOnlyHint: true` without asking (mac-trust-auto-allow,
mac-auto-mcp-readonly; the same MCP call asks in `default` and the
rejection holds, mac-default-mcp-readonly), so a path scope or a write,
edit, shell or mcp restriction can't hold there. The design doc's decision A: such
a session runs at limited instead. The provider implements
`PersonaRestrictionsHoldAtAutoReview(allowedPaths, intents)`, and
`provider.EffectiveTrustFor` — called by the Session runner for
`StartOptions.Trust`, by the Router for `Session.EffectiveTrust`, and by
`Start` itself for a caller that hands one over anyway — turns that
persona's auto_review into limited, visibly. The restrictions hold (auto
stays) when the persona sets no path scope and the gate's own `blocks`
refuses none of the edit class (write, edit), the execute class (shell)
and mcp: a deny naming one, or an allowlist naming none of a class,
downgrades. mads's own MCP server is allowed by the gate at every level
and isn't governed by the mcp intent, so the mcp check concerns other
servers. Reads and web search never ask at any level, so a read or fetch
restriction is no reason to downgrade — limited wouldn't make it hold.
An allowlist keeps auto_review only if it names write or edit, shell
and mcp; one without mcp (e.g. `[shell, read, write]`) runs at limited.

## MCP

- **Names.** agy renames a client server's non-identifier characters to
  `_` and keeps hyphens: `mads probe` → `mads_probe` (mac-mcp-stdio),
  `mads-links` stays `mads-links` (mac-mcp-links-*). The binding maps
  agy's names back to the ones mads gave.
- **Unwrap.** Lazy calls are `call_mcp_tool {ServerName, ToolName,
  Arguments}` (kind execute); eager ones are `mcp_<server>_<tool>` (kind
  other) with the arguments plus agy's own `toolSummary` as input. Both
  become `mcp__<server>__<tool>`, kind mcp, the server named, the tool's
  arguments as input — in the tool row and in a forwarded ask.
- **Eager.** Servers mads asks to load up front (`MCPServerRef.AlwaysLoad`
  — the link tools) go in `_meta.antigravity.eagerMcpServers` on every
  opening request, merged with the persona `_meta`: the tools are in the
  prompt, and the model calls them without first reading agy's cached
  schema (mac-mcp-links-eager vs -lazy).
- **Gate.** mads's own server (`MCPServerRef.Builtin`) is allowed at every
  level, read_only included, and whatever the persona's mcp intent — it is
  the user's linking, not a capability the persona reaches for. Other
  servers: a persona refusing mcp denies them; otherwise the level's rules
  (read_only denies, limited asks, full allows). A persona's denied shell
  does not touch MCP calls, though lazy ones are kind execute.

## Usage

The prompt result's `usage` is per turn and bills the cache apart:
`inputTokens + outputTokens + cachedReadTokens = totalTokens`
(mac-fork line 22: 2302 + 19 + 9200 = 11521). So `InputTokens` =
`inputTokens`, `CacheReadInputTokens` = `cachedReadTokens`,
`CacheCreationInputTokens` = `cachedWriteTokens` (the engine's
`UsageCacheTokens` knob). `thoughtTokens` is already inside
`outputTokens` (24 output of which 22 thought, 11398 + 24 = 11422 total —
mac-fork line 10), so `OutputTokens` = `outputTokens` and nothing is
added. The prompt result is a billing aggregate over the turn's model
calls (linux-full line 16: 23387 total for a two-call turn); occupancy is
`usage_update.used`/`size` (11730 of 1048576), which the engine puts on
the turn end as `ContextTokens`/`ContextWindow` like every ACP binding. A
cancelled turn carries no usage (line 19).

## Errors

- `-32000 Authentication required` on the opening request (signed out)
  → a `*provider.SignInRequiredError` (matches `provider.ErrSignInRequired`)
  naming the login the spawn ran on and wrapping the engine's error — from
  Start, OneShot and Models. The session runner signs that login out on
  it and doesn't count the start against learned compatibility. A prompt
  refused the same way is already an `EventError` with `ErrorKindAuth`
  (the engine's mapping), which the runner's sign-in state reads.
- `-32002 Session not found: <id>` on `session/load` or `session/fork` →
  `provider.ErrTranscriptMissing`.

Both reach the code through the engine's `*acprpc.RPCError`.

## Transcript

`Transcript` / `KeyedTranscript` run a short-lived `agy acp` in the
conversation's own folder: initialize → bare `session/load` (no `_meta`, so
the persona agy keeps is untouched) → collect the replay until the load
response → `session/close` → exit — `acprpc.Engine.LoadTranscript`, which
projects the replay through the same `handleUpdate` as the live stream.
Nothing under `~/.gemini/antigravity-cli/` is read.

The folder matters because agy renders a file call's title (`File <path>`)
relative to its **process's** working directory, live and again on every
replay; the load's `cwd` param doesn't enter into it (probe 2026-12-23,
below). The reader takes the folder from the cwd this provider started the
session with (kept after the session ends), else from `session/list`'s
`cwd` for the ref (`acprpc.Engine.ListSessions`, one more short-lived
`agy acp`, same argv; remembered), else — unknown, or gone like a removed
worktree — a scratch dir: the read still works, but a path-naming title
may then differ from the live one. The engine uses one directory for the
process and the load's `cwd`; the load's `cwd` only decides where later
commands run, and the reader runs none. Rows:

- assistant text `agent` and thinking `thinking` (keyed form only) under
  the engine's `step-N:<run>`; a tool call `tool` and its `tool_result`
  under the call id — a replayed call arrives once, in its final state, so a
  finished one yields both;
- user rows keyed `user:turn-<n>`, by position (ACP gives a user message no
  id). agy replays the whole history on every load, compaction included, so
  the n-th stays the n-th; the session child matches mads's sends to them
  on settle (no `KeyedSender`), as for goose and hermes;
- a slash command's arguments replay as a chunk of their own (`"/compact"`
  then `" keep only the word ALPHA"`) and are joined back to one user row;
- a `/compact [focus]` turn is one `compact` row (`compact:turn-<n>`,
  `Trigger: manual`, Text = agy's reply to the pass), the turn's other rows
  dropped — live, the pass is an `EventCompact` pair and its reply is never
  streamed;
- **a turn in flight is held back.** agy's store holds a reply while it
  streams, cut short under its final key (probe 8), and a stored row
  settles the live item with its key. So while a session this provider
  started has a prompt in flight on the ref (`streamSession.InFlightPrompt`)
  and the last stored user row is that prompt, the reader drops that turn.
  A reader with no live session of the ref (the Router's fallback) serves
  the store as it stands.

No `IncrementalTranscriptReader`: every read replays everything and ACP
has no cursor. A read costs one agy spawn, ~1.5 s wall on the Mac
(spawn+initialize 0.2–0.5 s, load 1.1–1.5 s, close+exit 0.35 s — probes
7, 8).

### Settling

The prompt response is the only settle point. agy's store has the whole
turn by then (a load right after the response replayed it all, probe 7);
mid-turn the hold-back means a read settles nothing new, and each read is a
whole replay in a fresh process, so tool-call or tool-done points would
only spawn agy for nothing.

### A call's title after its announcement

agy can announce a call in its permission phase under one title and finish
it under another — "File a.txt" as the pending `tool_call`, then "File
../../../../tmp/…/a.txt" (rendered against the workspace's real path; on
macOS `/tmp` is `/private/tmp`) for the run and the result
(mac-trust-default-reject lines 12, 16; probe 8's allow flow shows the
long title first, then "File t.txt" while asking, then the long one). The
replay keeps the finished title. The engine therefore re-emits
`EventToolUse` (same key, the update's title and kind, name re-derived) when
a terminal `tool_call_update` changes them — on a `Keyed` session only, so
the plain stream is unchanged; goose and hermes updates never change them.
The conformance probe now takes a repeated tool_use's name as an update too
(docs/CHAT-STREAM-DESIGN.md §2: "a repeat for the same key is an update").

## Wire facts probed (2026-12-23, agy 1.6.3 on the Mac)

The captures don't cover these; each was settled against the real binary
with `/tmp` scratch probes (a Python ACP driver, cwd a scratch dir, model
`gemini-4-hydrogen-low` where a prompt was needed — four prompts for 1–6,
three for 7). No agy file was opened; nothing but `agy acp` was run, plus
`agy changelog` (release notes) for 7.

1. **Mode via config option.** `session/set_config_option {configId:
   "mode", value: "auto"}` then `"default"` → `{}` each, with
   `current_mode_update` and `config_option_update` following. (The
   engine sends mode this way because agy's session result has a
   category-"mode" option; the captures' driver used `session/set_mode`.)
2. **Unknown session.** `session/load` and `session/fork` of an unknown
   UUID, and `session/load` of `not-a-uuid`, each → `-32002 "Session not
   found: <id>"`.
3. **Fork honors `_meta`.** new → prompt "Remember the word ALPHA" →
   `session/fork` with `_meta.antigravity.systemPrompt.append` "…end every
   reply with TOKEN-FORK" → prompt in the fork → `"ALPHA TOKEN-FORK"`. The
   same-process fork kept the model set before it.
4. **Fresh-process fork, no load.** A new `agy acp` sent `session/fork` of
   that stored session with no `session/load` first → a new id, result
   keys `sessionId, models, modes, configOptions, _meta`, no replayed
   updates, model back to the default (`gemini-helium-high`), mode
   `default`; the fork answered "ALPHA".
5. **Empty append on load.** `session/load` of the TOKEN-FORK fork with
   `append: ""` → the reply still ended "TOKEN-FORK". Inconclusive (the
   history is full of that token), so the engine sends no `_meta` for an
   empty prompt and a persona removed between runs may linger (open
   question below).
6. **Discovery leaves nothing listed.** `session/list` showed only the
   three prompted probe sessions; the never-prompted one from probe 1 was
   absent, so a `DiscoverModels` probe (session/new, no prompt, close —
   agy has no `session/delete`) leaves no visible session behind.

7. **mads-links keeps its hyphen; eager loading works** (increment 4,
   three prompts with `tools/probe_mcp_links.py`; the two `echo` runs are
   kept as mac-mcp-links-{lazy,eager}.jsonl, the first — a no-argument
   call with eager loading, `mcp_mads-links_marker` — is not; the
   `_meta` key's name is from `agy changelog`, 1.5.26).
   A stdio server named `mads-links`, `gemini-4-hydrogen-low`, asked to
   call its `echo` tool: without `_meta` the model `read_file`d agy's
   cached schema and called `call_mcp_tool {ServerName: "mads-links",
   ToolName: "echo", Arguments: {text}}`, kind execute, asked; with
   `_meta.antigravity.eagerMcpServers: ["mads-links"]` it called
   `mcp_mads-links_echo` directly (rawInput `{text, toolSummary}`, kind
   other, asked) with no schema read. Both returned the tool's output.

Increment 5's probes (scratch Python ACP driver under `/tmp`, workspaces
under `/tmp`, `gemini-4-hydrogen-low`, default mode with each ask allowed;
six prompts across 8–10, one of them a `/compact`, and three in 11):

8. **A second process reads a conversation another holds open, safely.**
   P1: new → turn 1 (`echo` + "ALPHA"). P2 loads right after the response:
   the whole turn. P1 turn 2 (count to 60); P3 loads mid-turn. P4 loads and
   **stays open** while P1 runs `/compact keep only the word ALPHA`; P4
   closes after. P5 loads from another folder, then `session/list`. P1 turn
   4 ("GAMMA"), P1 closes; P6 loads: every turn is there, in order, each
   reply's text equal to the live chunks joined; P1 kept working
   throughout. Nothing a reader did (load, close, a load held across a
   compaction) clobbered P1's later turns. So the read needs no help from
   the live session's own process — which could only re-`session/load` its
   own open session, mid-turn at worst.
9. **Mid-stream the store holds the reply cut short.** A 600-line reply
   loaded after its second chunk replayed 455 of its final 2291 characters
   under `step-5`; the final load had all 2291, equal to the live text.
   (Its second finding, "tool titles are stored, not re-rendered", was
   wrong: the other folder was as deep as the first. agy re-renders a
   replayed title relative to the reading **process's** working directory
   — the smoke's first run, and the follow-up probe 2026-12-23, agy 1.6.3,
   `/tmp/agy-title/`: a session made with process cwd W, reloaded with
   process cwd scratch + load `cwd` W → `File ../ws/deep/er/t.txt`; process
   cwd W + load `cwd` scratch → `File t.txt`, as live; both scratch → `File
   ../ws/deep/er/t.txt`. So the reader runs agy in the conversation's
   folder — above, "Transcript".)
10. **Compaction keeps the history.** After `/compact`, loads replay every
   earlier turn unchanged, then `"/compact"` and `" keep only the word
   ALPHA"` as two `user_message_chunk`s, then the pass's reply under its
   own step (`step-8`); steps run on (3, 5, 8, 10). A load from another
   folder that never prompts leaves the conversation's folder alone
   (`session/list` still reports the original `cwd`).
11. **The whole chain against real agy.** `conformance.CheckStableKeys`
    (plain reply, text–tool–text, a reply interrupted mid-stream) through
    this adapter with the model pinned to `gemini-4-hydrogen-low`: pass —
    keys, text, stored thinking and tool display all agree (a throwaway
    test, not committed; the real-binary smoke is increment 9).

## Hermetic tests

No test or `make ui-smoke` run reaches the real `~/.local/bin/agy`:

- **Here**, every spawn goes to the scripted stand-in (`fakeagy_test.go`):
  `Config.Bin` is this package's own test binary, which `TestMain` turns
  into `agy acp` under `MADS_FAKE_AGY=1`.
- **Elsewhere**, `agy` is found only through `pkg/binlocate`
  (`bin()`, `signin.go`), so `$MADS_AGENT_BIN_DIR` confines it like every
  harness: the e2e topology and `scripts/e2esmoke` point it at an empty
  dir, and the Settings journey (`ui/e2e/settings.spec.ts`) asserts the
  agy row reads not installed on a Mac that has agy. The Router's boot
  guard (`services/router/boot_test.go`, `agentBinNames`) and the session
  argv audits (`services/session/provider_argv*_test.go`) put an `agy`
  stand-in there and fail if a lookup searches PATH instead. ui-smoke
  journeys drive the `fake` provider, so no agy stand-in has to speak ACP.

## Real-binary smoke (opt-in)

```sh
MADS_AGY_SMOKE=1 go test -count=1 -timeout 30m -run Smoke -v ./providers/agycli/
```

`TestRealAgySmoke` drives the real `agy acp` (found by `binlocate`) through
the adapter on the signed-in account, model pinned to
`gemini-4-hydrogen-low`, workspaces under `/tmp` (on the Mac agy's
`default` mode asks before writes there; on Linux a `/tmp` workspace
writes unasked, linux-readonly-tmp-reject, so the read-only case needs a
workspace under `~` there). About 50 s and eight short turns, one of them
a `/compact`. Run it on the Mac: pop-os's account is on the free tier.
Same compliance as the adapter: `agy acp` only, the real HOME, no
`/usage`, nothing under `~/.gemini/antigravity-cli/` read. The cases run
in order and share the first session's ref:

| Case | What it proves |
|---|---|
| `models` | discovery lists the pinned model |
| `start_tool_turn_cancel` | a keyed full-trust session writes `smoke.txt` (an edit call, the file's contents, per-turn usage); a second turn interrupted mid-reply ends `Interrupted` |
| `transcript_keys_match_live` | `KeyedTranscript` has both user rows, and the first turn's stored items (key, text, kind, title, name) equal the streamed ones |
| `resume_compact` | `session/load` resume recalls the file's contents; `/compact <focus>` gives `start,done`; the transcript then has a manual compact row |
| `fork` | a fork of the ref gets a new ref and recalls the file name |
| `persona` | `SystemPrompt` via `_meta.antigravity.systemPrompt`: the reply carries the persona's token |
| `read_only_rejects_edit` | at read_only an edit is attempted, its result is an error, no file is written |
| `mcp_marker` | an eager stdio MCP server (this test binary, `smokeMCPMain`) is called as `mcp__smoke-mcp__marker`, kind mcp, and its token comes back |

Run 2026-12-23, agy 1.6.3 on the Mac (the first run's resume and fork
failed on a test bug, the shared folder removed after the first case;
fixed, those cases rerun): every case passes but
`transcript_keys_match_live` (models 2.1 s, start/tool/cancel 13–20 s,
transcript 1.5–2 s, resume+compact 15.8 s, fork 5.2 s, persona 6.3 s,
read_only 5.7 s, MCP 12.8 s). Keys, text, kinds and the turn count
agree; **the tool title doesn't**: live `File
../../../tmp/mads-agy-smoke-…/smoke.txt` (relative to the session's
`/private/tmp/…` folder), stored `File
../../../../../../../tmp/mads-agy-smoke-…/smoke.txt` — relative to the
reader's scratch dir under `$TMPDIR`. agy renders a replayed call's title
against the reading process's folder, so the reader's scratch dir broke
`stored_tool_display` whenever the two folders sat at different depths.
Fixed: the reader now runs agy in the conversation's folder (above,
"Transcript"). Rerun 2026-12-23 after the fix: all eight cases pass
(models 1.9 s, start/tool/cancel 12.9 s, transcript 1.6 s, resume+compact
15.7 s, fork 5.6 s, persona 5.4 s, read_only 5.6 s, MCP 6.8 s; 55 s in
all). The smoke's reader is the provider that started the session, so it
takes the folder from the live-session tracker; the `session/list` path
is covered by the fake only (`TestTranscriptFolderFromSessionList`).

## Sign-in (increment 6)

- **Account key** `antigravity:<HOME>/.gemini/antigravity-cli`, from the
  spawn's HOME: agy keeps one login per home (in the macOS Keychain on the
  Mac; an empty HOME is signed out). A path, never opened. Not `agy login
  --status`: it names the e-mail but verifies the token over the network.
- **Login command** `agy login` (the terminal fallback), default login
  only: agy has no way to pick another login, and mads never moves its
  data dir. HOME goes in only when `Config.Env` moves it.
- **Headless sign-in** `agy login --no-browser`: one `open_url` and one
  `ask_code` on Google's authorize URL, and the pasted code (or callback
  URL) as one stdin line. Chosen over agy's browser flow and over ACP
  `authenticate` — reasons in `SignIn`'s doc comment.
- **Retry after sign-in** is the existing bounce+resend: the restart
  spawns a fresh `agy acp`, and agy shares its cached login across
  processes (changelog:142).

What `agy login` 1.6.3 prints (2026-12-23, the Mac; run with a scratch
`HOME` under `/tmp`, so the real login was never in play; killed or fed
EOF before any sign-in; state, code_challenge and client_id redacted in
`testdata/login/`):

| Run | stdout | stderr, exit |
|---|---|---|
| `--no-browser`, stdin at EOF | "Open this URL in a browser to sign in with Google:", the authorize URL indented (`redirect_uri=https://antigravity.google/oauth-callback`, PKCE S256, state), "Paste the authorization code (or full callback URL) and press Enter:" | "Error: login cancelled: no authorization code was entered", 1 |
| no flag, `BROWSER` and `open` on PATH both the helper, SIGTERM after 6 s | "Opening your browser to sign in with Google...", "If the browser doesn't open automatically, visit:", the same URL with `redirect_uri=http://localhost:<port>/auth/callback`, "Waiting for sign-in to complete..." | "Error: login cancelled", 1 |

In the browser run agy ran `open <url>` from PATH (not `$BROWSER`) and
listened on `127.0.0.1:<port>` and `[::1]:<port>`, a random port; it asked
for no pasted code and stdin at EOF didn't end it. The authorization
code's shape was not seen (no sign-in was completed); `Paste` accepts any
single printable token.

## Deviations from the design doc

- **Keys and the reader landed together in increment 5**, as planned;
  increment 3 kept keys off because the conformance suite holds a provider
  declaring `stable_keys` unsupported to emitting no keys.
- **User rows are keyed by position**, not "by mads at send": agy stores
  no caller id, so there is no `KeyedSender`; the session child matches
  sends to `user:turn-<n>` rows on settle.
- **No session wrapper for the transcript.** The reader is the engine's
  `LoadTranscript` (one projection with the live stream) plus the hold-back,
  which reads the engine session's `InFlightPrompt`; the compaction needs
  nothing beyond the engine's existing `EventCompact` pair and the settle
  hint at the prompt response.
- **Fork landed in increment 3, not 4.** The engine's `Fork` knob and
  the Native branching row came with the adapter core (the brief asked for
  it; mac-fork and probe 4 prove it).
- **Two engine knobs beyond the doc's table**: `Fork` and
  `UsageCacheTokens` (the doc's table predates them; each cites its
  capture in `providers/acprpc/README.md`), plus the exported
  `acprpc.RPCError` for the code mapping. Increment 5 adds engine surface
  but no knob: `Engine.LoadTranscript`, `streamSession.InFlightPrompt` /
  `Done`, and the keyed tool-display refresh; the title fix adds
  `Engine.ListSessions` (`session/list`, every page).

## Open questions

- **A conversation whose folder is gone** (a removed worktree) is read
  from a scratch dir, and its path-naming titles then differ from the live
  ones (above, "Transcript"). Rebuilding `File …` titles from a call's
  absolute `locations` on both sides would close that gap; not done.

- **A call's name follows its title** unless the binding named it:
  kind-based identity names a call by its title, so the refresh above
  changes the name too; a call increment 4's `Identify` named (an MCP call
  unwrapped to `mcp__<server>__<tool>`) keeps that name and kind, and only
  its title follows the update (`acprpc.applyToolUpdate`).
- **Replies with no messageId** (agy's `/usage` reply,
  mac-compact-focus line 19 — mads never sends `/usage`, a user may) get
  the engine's per-process anonymous key, which a replay can't reproduce;
  whether agy replays such a reply at all is unprobed.
- **Removing a persona on resume.** agy keeps the appended prompt with the
  conversation; whether `append: ""` clears it is unproven (probe 5).
