# agy ACP captures — Antigravity CLI 1.6.3, 2026-12-23

Sanitized ACP stdio transcripts from Google's Antigravity CLI (`agy acp`),
the evidence base for docs/ANTIGRAVITY-ADAPTER-DESIGN.md. Same log format
as providers/acprpc/testdata/captures/: every wire line, both directions,
as `{"dir":"c2s"|"s2c","msg":{...}}` JSONL. The client advertised
`protocolVersion: 1` with fs capabilities false (terminal false in the
mac-* runs); permission requests were answered by option **kind**
(`allow_once` or `reject_once`, per the file name), never by optionId.

Hosts: `linux-*` on Pop!_OS x86-64, `mac-*` on macOS
27.2 arm64. Both agy 1.6.3, each signed in with the owner's personal
Google account through agy itself.

## Drivers

- `linux-full`, `linux-load`, `linux-perm-default`, `linux-subagent`,
  `linux-plan-mode`'s sibling runs: `providers/acprpc/testdata/captures/
  tools/capture_acp_agent.py` (`full` / `load` scenarios).
- `linux-list`, `linux-load-subagent-child`, `linux-compact`,
  `linux-plan-mode`, `linux-background`: `tools/probe_more.py`.
- `mac-persona-load-*`, `mac-fork`, `mac-reroot-*`: `tools/probe3.py`.
- `mac-mcp-links-*`: `tools/probe_mcp_links.py <tools-dir> <abs-cwd> <out.jsonl> [eager-server]`
  (its `tiny_mcp.py` gained the `echo` tool).
- `mac-{default,auto}-search-web`, `mac-{auto,default}-mcp-readonly`:
  `tools/probe_auto.py <tools-dir> <abs-cwd> <out.jsonl> --mode auto|default --scenario fetch|mcp`
  (every permission request rejected; `tiny_mcp.py`'s `marker` advertises
  `readOnlyHint: true`).
- Every other `mac-*` file and `linux-readonly-*`: `tools/probe2.py`
  (`tools/tiny_mcp.py` is the stdio MCP server for `mac-mcp-stdio`).
- `tools/sanitize.py` produced every file here from the raw logs.

Probes import `capture_acp_agent.py`; pass its directory as the first
argument (`probe2.py <tools-dir> <scenario> …`).

## Sanitization

`tools/sanitize.py`: home directories → `/Users/user/`, `/home/user/`;
the account's plan tier object (`_meta.antigravity.tier` in session
results) → placeholders; quota lines from `/usage` → `<quota redacted>`;
e-mail addresses → `user@example.com`. Capability flags (including
`_meta.antigravity.tier: true` in initialize) are kept. stderr was not
kept (agy's ACP log goes to `~/.gemini/antigravity-cli/log/`).

## The files

| File | Scenario | What it pins |
|---|---|---|
| `linux-full` | new → write a file → second prompt cancelled → close | capabilities, authMethods, models/modes/configOptions, tool_call shape with diff content, usage_update + turnUsage, cancel → `cancelled` |
| `linux-load` | load of linux-full's session | replay: user, tool (completed, with diff), agent text; same messageId |
| `linux-perm-default` | default mode, shell command, allow | permission request shape: options `allow`/`deny`, kinds `allow_once`/`reject_once`; rawOutput `{output, exit_code}` |
| `linux-subagent` | auto mode, delegate a file write | `invoke_subagent` completes at once; child id only in prose |
| `linux-load-subagent-child` | load of that child's conversation | child transcript loads natively (write_file, send_message) |
| `linux-list` | session/list | subagent conversations are hidden |
| `linux-compact` | load + `/compact` | compaction runs as a prompt; no dedicated update |
| `linux-plan-mode` | plan mode, edit + command | plan is not read-only: asks for `ls`, writes into `~/.gemini/…/brain/` |
| `linux-background` | auto, background loop, then ask for output | call stays in_progress, full output on completion; turn held open ~30 s; log path only in prose |
| `linux-readonly-tmp-reject` | default, reject, cwd under /tmp | write_file in a temp dir ran **without** a request |
| `linux-readonly-home-reject` | default, reject, cwd under ~ | write_file asked; rejection held, nothing written |
| `mac-trust-{default,accept-edits,auto}-{allow,reject}` | edit then command, per mode × answer | default asks for both; accept-edits asks for commands only, `_meta.antigravity.autoReview` on calls and requests; auto asks for neither |
| `mac-outside-default` / `mac-outside-auto` | touch `~/…` + curl | default asks and runs on allow; auto: sandbox refuses, reviewer re-runs outside the sandbox unasked |
| `mac-persona` | two sessions, `_meta.systemPrompt.append` vs `_meta.antigravity.systemPrompt.append` | only the `antigravity` namespace is honored |
| `mac-config` | set_config_option thought_level, set_model | both accepted; config_option_update shape |
| `mac-steer` | second prompt mid-turn | steering: both prompts resolve `end_turn`, reply folds in |
| `mac-mcp-stdio` | client stdio MCP server, call its tool | server renamed `mads_probe`; lazy schema read then `call_mcp_tool`; asks in default |
| `mac-mcp-links-lazy` | server named `mads-links`, call `echo {text}` (increment 4) | hyphen kept: `ServerName "mads-links"`; schema read, then `call_mcp_tool` with `Arguments`; asks in default |
| `mac-mcp-links-eager` | the same with `_meta.antigravity.eagerMcpServers: ["mads-links"]` | no schema read; tool `mcp_mads-links_echo`, kind other, rawInput `{text, toolSummary}`; asks in default |
| `mac-subagent-watch` | auto, 15 s subagent | no child updates at all on the wire; turn stays open until the child reports |
| `mac-load-subagent-parent` | load of mac-subagent-watch | thoughts replay; keys match the live run |
| `mac-compact-focus` | load + `/compact <focus>` + `/usage` | focus followed; `used` drops; `/usage` reply carries quota (redacted) |
| `mac-auth-required` | HOME pointed at an empty dir | session/new → `-32000 Authentication required` |
| `mac-persona-load-1-new` / `-2-bare` / `-3-replace` | persona on new; fresh-process load without `_meta`; load with a different append | agy keeps the persona across load; a load's `_meta` replaces it |
| `mac-fork` | remember ALPHA, fork, remember BETA in the fork, ask the original | session/fork branches: the original still knows only ALPHA |
| `mac-reroot-1-new` / `-2-load-elsewhere` | `pwd` in folder a; fresh-process load in folder b, `pwd` + write | commands and writes follow the load's `cwd` |
| `mac-default-search-web` / `mac-auto-search-web` | default / auto, ask for a web search, reject every request | `search_web` (ACP name as agy's, kind `search`) runs with **no** request in either mode |
| `mac-default-mcp-readonly` | default, call tiny_mcp's `marker` (`readOnlyHint: true`), reject | `call_mcp_tool` (kind execute) asks; the rejection holds |
| `mac-auto-mcp-readonly` | the same in auto | the same call runs with **no** request: auto approves read-only MCP tools |
