# Router

The always-running coordinator and the UI's single entry point (spec §15). Spawns and
supervises Session Service and Pipeline Engine child processes (supervision is the primary
liveness signal — on child exit it releases leases and emits the failure event), proxies
control-plane event subscriptions to the Data Service, and forwards ephemeral data-plane
agent-output streams to the UI. It does NOT persist anything and holds no business logic
about what sessions or pipelines do — all state access goes through `pkg/dataclient`
against the Data Service; it never calls a sibling service peer-to-peer. The one state it
holds is derived and recomputable: an in-memory cache of each session's git state
(`internal/gitstate`, see "Git state" below), lost on restart and rebuilt from git.

**Status: W4.1, W4.2, W4.6, W5.3, W5.4, W5.5, and W7.5 complete.** Child process supervision
(`internal/child`, `internal/supervisor`), the lifecycle HTTP API, and stream fan-out
(`internal/api`) are built and tested against real spawned processes, real SSE
connections, and a real Data Service. `internal/job` adds the spawn-run-exit pattern for
transient Fast Model work (see below); `POST /agents/generate` (W5.3, spec §9.5–9.6) is
its first caller, spawning `pkg/agentgen` draft generation (task-context or NL-description
driven) and delivering the result as an `agent.draft_generated` event. `internal/supervisor`
also spawns a `session_summary` job (W5.4, spec §16) on every session-child exit, deriving
the session's compressed narrative from task data and writing it to `session.summary`.
`POST /retros` (W5.5, spec §7) spawns the retro engine — a cancellable job that generates
DPAs (Durable Preventative Actions) over user-selected sessions via `pkg/retro`, persisted
by the Data Service; `POST /jobs/{id}/cancel` cancels any running job generically, and
`POST /retros/{id}/follow-up-session` turns a retro's accepted DPAs into a new session's
tasks.

## Run it alone

```sh
make run        # listens on localhost:17373 (-addr to change)
curl localhost:17373/health        # open: service and status only
mads api GET /sessions             # every API route needs the install token
```

Flags: `-data-url` (default `http://localhost:17374`) points at the Data Service;
`-session-cmd`/`-pipeline-cmd` are the commands used to spawn children, defaulting to a
same-directory sibling binary (`session`/`pipeline`) of the running router executable if
one exists — the layout `make build` produces — else falling back to `go run
./services/session` / `go run ./services/pipeline` for the dev loop. `-ui-dist` points at
the built UI (see "Serving the UI" below), defaulting to the cwd-relative `ui/dist` —
unlike `-session-cmd`/`-pipeline-cmd` this is not resolved relative to the router
executable, so it's only correct when launched from the repo root (`scripts/app.sh` and
`make run` both do this). See "Critical paths" below.

## Test it

```sh
make test       # -race always
```

`internal/child` and `internal/supervisor` spawn a real OS process — a throwaway
`internal/testchild` binary that follows the same `-socket`/"listening on `<addr>`"
readiness contract as the real services, built once in `TestMain` — and kill it directly
(bypassing `Terminate`) to prove supervision, not just the code path a graceful shutdown
would take. `internal/api` runs the full HTTP surface against a real Data Service via
`services/data/datatest`. Nothing here is mocked.

Every test-constructed `Supervisor`/`child.Process` registers a `t.Cleanup` that
calls `Shutdown`/`Terminate` as a backstop, so a test that returns early still
reaps its spawned `testchild`. `TestMain` in `internal/child`, `internal/supervisor`,
and `internal/api` then fails the package if any spawned `testchild` process is
still alive after the run (via `internal/testleakcheck`), turning a silent leak
into a test failure.

## API contract

Wire types live in `pkg/contracts`. Counterparties: the UI (HTTP, and eventually SSE) and
the Data Service (via `pkg/dataclient`); children (Session/Pipeline) are spawned processes,
never called peer-to-peer.

### Children on Unix sockets (docs/LOCAL-FRONT-DOOR-DESIGN.md D9)

The Supervisor spawns every session and pipeline child with `-socket
$MADS_HOME/run/<id>.sock` (`run/` is 0700, the socket 0600; `pkg/childsock`). When that
path is over the OS limit (104 bytes on macOS, 108 on Linux, less the NUL) it uses
`/tmp/mads-<uid>-<hash of $MADS_HOME>/<id>.sock` instead (0700, refused if it's a
symlink or another user's), and a path that still won't fit is a clear error. A child
spawned this way opens no TCP port, and on every connection it accepts checks the peer is
its own uid (`SO_PEERCRED` on Linux, `LOCAL_PEERCRED` — what `getpeereid(3)` reads — on
macOS), closing anything else. The Router reaches children through
`childsock.Transport`, which dials the socket behind `childsock.URL(addr, path)`;
`proxyTo` (SSE and upgrades included) and `forwardToChild` use it. To poke a child by
hand: `mads ps` lists them (id, pid, socket, state, uptime — including orphans a dead
Router left), and `mads api --session <id> GET /status` talks to one.

### The local front door (docs/LOCAL-FRONT-DOOR-DESIGN.md)

Every API route needs the **install token** — the contents of `$MADS_HOME/local.token`
(`-mads-home`, default `~/.mads`; created 0600 by whichever of the Router and Data
Service starts first, `pkg/localauth`) — presented as `Authorization: Bearer <token>`
(programs: `pkg/dataclient`, the `mads` CLI, `mads api`; and the app, whose Electron
main process adds the header to the window's requests to the Router's origin with
`webRequest`, below the page — H7). The bearer is the only way a credential is
presented: there is no cookie, no sign-in route and no plain-browser access. Two
credential kinds exist: the install token and session-scoped tokens. `internal/api/frontdoor.go` holds the tables;
`localauth.Door` sits inside localguard and classifies each request with the mux's own
pattern lookup.

- **Exempt:** the static UI (`/`), `GET /health` (anonymous callers get only
  `service`/`status`).
- **Refusal:** `401 {"code":"unauthorized","error":"…use mads api, … local.token"}`,
  logged with method and path, never the presented value.
- **Session-scoped tokens (D4, H4):** each Session Service child is spawned with
  `-token-file <path>` — it reads the install token itself and follows rotations; the
  token is never in a child's env, argv or a pipe — and `MADS_ROUTER_TOKEN` (minted per
  spawn, held in memory) in its env. The child removes that from its own environment
  and hands it only to the orchestrate MCP server. A scoped
  token reaches only `api.ScopedRoutes` — `GET/POST /sessions/{own id}/orchestrate/*` and
  `POST /links/{id}/orchestrate/message` for a link its session granted — anything else is
  `403 {"code":"forbidden"}`. The Router sets `X-Mads-Actor: session-<id>` from the token,
  ignoring the caller's. Scoped tokens are revoked when the child exits (session end or
  delete), on rotation, and by a Router restart.
- **Rotation:** `mads token rotate` rewrites the file; the next request re-reads it, which
  revokes every scoped token. Install-token users
  (the services, the CLI, children through their token file) carry on; **running
  sessions' orchestrate tools stop until each session restarts** (H6: the scoped tokens
  aren't re-issued), and `mads token rotate` says so. The Router's background followers
  resubscribe when a rotation ends their stream, never replaying history: the
  reactions Engine (digests, signals, folder notices, synthesis;
  docs/REACTIONS-DESIGN.md) resubscribes from the head and sweeps each reader's
  marker; gitstate and the title watcher place themselves at the log head first.
- **Open streams end with their credential:** every authenticated request is watched;
  a rotation cancels them all at once (only those whose credential it killed), and a
  revoked scoped token ends its streams within a second (`localauth.Door`).
- **Children never see credentials:** `proxyTo` strips `Cookie` and `Authorization` (and
  the browser's `Origin`/`Sec-Fetch-*`) before a request goes to a child.
- `-insecure-no-auth` exists only for `go test` builds; a real binary refuses it.

- `GET /health` — open; anonymous: `{"service":"router","status":"ok"}`. With the
  install token: `{"service":"router","status":"ok","root":"/abs/checkout","ui_dist":"/abs/checkout/ui/dist","started_at":"<RFC 3339>"}`.
  `root` is the cwd the Router was launched from and `ui_dist` the absolute `-ui-dist` it
  serves; `scripts/app.sh` (sending the token) reads them to refuse reusing a Router
  started from a different checkout (it would serve that checkout's UI and backend).
  Builds before these fields existed report only `service`/`status`.
- `GET /version` — `{"version": "..."}`, the linker-set build version (`-ldflags
  -X main.version=...`, `"dev"` in local builds). The Settings panel reads it to show the running version without a network call.
- `POST /update/check` — the only place the release manifest is ever contacted (spec §14.3,
  decision 15): no polling, no auto-phone-home; it runs when the UI (Settings opening, the
  button) or `mads update check` calls it. Fetches the signed `manifest.json` (URL:
  `Config.UpdateFeedURL`, else the latest release's) and verifies it against the built-in
  release keys. A failure never becomes an HTTP error: it comes back 200 with a `detail`. A dev,
  unstamped or dirty Router gets `dev_build` and a "dev build" detail. Success:
  `{current_version, latest_version, update_available, notes, app_update_available,
  app_release_url, checked_at}`.
- `GET /update/status` — the last check, the download (`stage`: idle, downloading, staged,
  failed), the live `mads up` and its switch state, the pending request and `busy`
  (`{turns, pipeline_tasks}`: agents mid-turn and running pipelines; open idle sessions don't
  count). `mads up` polls it to decide when a when-idle switch may happen. `POST /update/stage`
  downloads the checked release in the background (409 while one runs); `POST /update/apply
  {"mode":"when_idle"}` (an update always waits for running work; "now" is refused) and `DELETE /update/apply` write and clear the request `mads up`
  acts on (`pkg/upctl`). The Router never switches versions itself.
- `POST /update/remote {version}`, `GET /update/remote/{id}?after=<version>`, `DELETE
  /update/remote/{id}` — a paired **admin** device updating this host (docs/RELEASES-DESIGN.md
  decisions 25 and 26), through `/peers/{name}/update/remote` from the asking device. One request
  does "stage this version, then switch when idle" (always when idle: there is no remote Restart
  now). The version must be the release this host's own verified check offers (the Router runs
  the check when the last one is over 10 minutes old or doesn't offer it): otherwise 409
  `not_offered`; a dev, dirty or unstamped host answers 409 `dev_build`; another device's request
  in progress is 409 `update_in_progress`. 201/200 carry `{id, target, state, version, done?,
  total?, reason?}` with `state` one of `checking`, `downloading`, `staged`, `switch_requested`,
  `failed`, `cancelled`; the GET long-polls up to 25 s for a change (download progress lives only
  here). The request is bound to the device that made it (anyone else, 404), is cancelled by a
  grant drop below admin or an unpair until the switch is requested, and ends once it is
  (`DELETE` afterwards is a no-op: the host's user postpones it with *Later*). Built on
  `internal/hostaction` (`internal/hostupdate`). The milestones are events in this host's log:
  `update.requested` (written here, as the asking device), then the Update Service's
  `update.staged`, `update.waiting`, `update.switched` and `update.rolled_back`. `GET /events`
  hides `by` (who asked) from a device below admin.
- `GET /preflight` — per-check environment health (git, Data Service reachability, disk
  space, registered provider binaries + versions against `pkg/preflight`'s compatibility
  matrix), each with `{name, healthy, detail?, fix_hint?}` (spec §14.8-9); no request body,
  always 200 unless the checker itself errors (never does, today).
- `GET /harnesses` — the device's harness inventory (`pkg/harnessinv`): every
  installed copy of every catalog harness (path, install channel, version,
  desktop-app flag), the copy mads drives and why, config home, sign-in
  markers and notices. Scanned per request; versions are probed only when a
  binary changes, so a read is a stat per copy.
- `POST /harnesses/rescan` — re-read the login shell's environment
  (`pkg/shellenv`), then rescan.
- `PUT /harnesses/{id}/pin` `{"path": …}` / `DELETE /harnesses/{id}/pin` —
  drive a specific found copy on this device (`pkg/harnesspin`); only a copy
  the scan found that isn't a desktop app is accepted.
- `GET /harnesses/updates[?refresh=1]` — the newest released version of each
  harness mads drives (npm registry / GitHub releases per the catalog),
  cached an hour; never contacted in hermetic runs.
- `POST /harnesses/{id}/update` (202: a host action), `GET
  /harnesses/{id}/update?action=&after=` (the starter's long-poll, with the
  command's output), `DELETE …?action=` (cancel): run the chosen copy's
  update command for its install channel. Pins and updates run on
  `internal/hostaction` (kinds in `internal/harnessaction`): a paired device
  needs admin, and its actions land in its activity log as `harness.*`
  milestones.
- `GET /children` — the live session and pipeline children this Router supervises:
  `[{"id","kind":"session"|"pipeline","session_id","pid","socket","started_at"}]`. What
  `mads ps` reads.
- `POST /sessions` — create a session (proxies `dataclient.CreateSession`) and spawn its
  Session Service child; 201 with `{"session": ..., "addr": ...}`. `addr` (here and on
  bounce, resume, retros and pipelines) is the child's Unix socket path — see "Children
  on Unix sockets" below. On spawn failure, the
  session record is rolled back (best-effort delete) so a failed create doesn't leave an
  orphaned record with nothing backing it, except a spawn refused because the harness's
  login is signed out (`provider.ErrSignInRequired`): that session is kept, asleep, and
  201 returns it inactive with an empty `addr`, so its first send wakes it and fails for
  auth with Sign in (docs/AUTH-SIGNIN-DESIGN.md "Refused at start"). Before either step, an empty
  provider/model/agent/isolation/trust is resolved (spec §10's inheritance chain: session
  → named workspace's `Defaults` → global `Config`) and the resolved values are what gets
  persisted and spawned with — the UI sees what actually ran, not what it left blank. An
  unknown/still-empty provider after resolution is rejected with 400 naming it, before any
  session record exists or any child is spawned — never a spawned-then-crashed child
  surfaced as a bare 502. `POST /retros/{id}/follow-up-session` resolves and validates the
  same way for the same reason.
- `POST /sessions/{id}/messages` — deliver a conversation turn to the
  session's child. If no child is tracked, this first **wakes** the
  session (spawns one via the same path `POST /sessions/{id}/resume`
  uses) and then delivers, transparently — the UI never sees a bare 404
  "session not running" from the composer. Pre-checks the resolved
  provider before spawning (400 `{"code": "provider_missing"}` if it's
  gone); a spawn failure itself is 502 `{"code": "spawn_failed"}`, or
  502 `{"code": "sign_in_required"}` when the harness refused to start
  because its login is signed out (the child exits
  `childsock.ExitSignInRequired` after signing the login out; the UI shows
  the send as failed for auth, with Sign in), and a
  device whose OS keyring is locked or not answering while it holds
  stored credentials is 503 `{"code": "keyring_locked", "retryable":
  true}` within about 5 s, naming the device ("pop-os's keyring is
  locked…"). Create, resume, retro follow-ups and pipeline starts answer
  a locked keyring the same way (pkg/credstore never waits on the
  keyring longer than that, and caches the data key for reads once it
  answers). A
  session that never had an interactive child (empty `ProviderRef`,
  e.g. a pipeline-grouping session) starts a fresh conversation on
  wake — expected, not an error. Once a child is tracked, this is a
  pure reverse proxy to the child's own `POST /messages`, same as
  `/interrupt`.
- `GET /sessions/{id}/queue`, `DELETE /sessions/{id}/queue/{qid}` — reverse proxies to the
  child's message queue (see services/session's `POST /messages` `queue` flag). With no
  child tracked the list is `{"queued": []}` (the queue lives in the child's memory) and
  a cancel is 404.
- `POST /sessions/{id}/terminate` — stop the child (SIGTERM, grace, SIGKILL); 204. The
  session record survives, left inactive, with a summary generated shortly after (session
  summaries are triggered by the child-exit hook — see "Critical paths" below). This is
  what the UI calls "Close" ("I'm done for now"). If no child is tracked under the session
  (e.g. it was orphaned by a prior Router restart — Supervisor state is in-memory only),
  this is truth-enforcement, not a no-op: a still-`active` record is flipped to `inactive`
  and the same summary job spawned, so Close always resolves an orphaned-active session
  instead of hanging forever waiting for an SSE event that will never come — see "Critical
  paths" below.
- `POST /sessions/{id}/resume` — spawn a fresh child bound to an existing, inactive session
  record; 200 with `{"addr": ...}`. Provider continuity (`--resume`-style) comes from the
  record's `ProviderRef`, handled entirely inside the Session Service child on startup, not
  by this handler. 409 if the session is already active or still has a tracked child.
- `POST /sessions/{id}/bounce` — terminate and respawn under the same session ID/lease
  holder; 200 with the new `{"addr": ...}`.
- `DELETE /sessions/{id}` — hard-delete a session record and its orchestration
  artifacts (tasks and their deps/handoffs/notes, file-change history, commit records —
  see `store.Sessions.Delete`'s doc comment for the exact cascade; provider transcripts and
  the event log are not session-scoped and survive). 204. Never refused for being active:
  the handler terminates first via `Supervisor.TerminateSessionForDelete`, which is correct
  in every state — it stops a tracked child with the standard grace, and with no child
  tracked it reconciles a record still stuck at `active`, the case that used to be
  undeletable. Still failable, though: a terminate that errors is a 502 with the record
  intact, since its child may well still be alive. The `active -> inactive` flip's
  session-summary job is suppressed on this path, so no summary outlives the session it
  summarises — see "Critical paths" below.
- `POST /pipelines` — body `{"session_id", "template_id"}`, mints a `run_<hex>` ID, spawns
  a Pipeline Engine child; 201 with `{"run_id", "addr"}`. A session with no ready task
  can still start a run if it has an Interrupted one (the run picks it up); otherwise 400
  "session has no ready or interrupted tasks".
- `POST /pipelines/{id}/cancel` — stop the child and append `pipeline.cancelled`; 204.
  The Tasks tab calls this **Stop**: tasks keep their state, and in-flight ones become
  Interrupted.
- `GET /sessions/{id}/pipeline/pickup?template=<id>` — the session's Interrupted tasks
  (in_progress, moved there by the pipeline, no live pipeline or session lease) and where a
  run of that template picks each up: `{"shared_directory", "tasks": [{"task_id", "mode":
  "resume"|"restart", "from_stage", "last_run_seq", "last_run_id", "template_name",
  "template_version"}]}`. Computed with the engine's own functions (`pkg/pipelineprogress`),
  so the Plan says what the run will do. 400 without `template` or for a template that
  fails launch checks.
- `GET /events` — the UI's single control-plane subscription point (spec §15). SSE only
  (`Accept: text/event-stream`, no batch/JSON mode — the Data Service already serves that
  directly for one-shot fetches). Query params `since`/`session_id`/`types` are passed
  straight through to `dataclient.Stream`; each envelope is re-emitted with the same
  `id:`/`event:`/`data:` framing the Data Service uses, so a reconnecting client's
  `since=<last id>` resumes without gaps whether it's talking to the Data Service directly
  or through Router.
  **Peer lanes** (mesh mode, `internal/mesh/lanes.go`): `&peers=<name>:<seq>,...` (each
  name URL-escaped, at most 16) with `&peer_types=<types>` (required with `peers`, the
  `types` rules, applied to every lane) adds each named peer's log to the same response,
  followed from its `seq` over that peer's pinned connection, and filtered by
  `peer_types` here as well as there. Without `peers` the request
  isn't touched: the stream and its bytes are exactly as above. With it the local frames
  are unchanged, and each lane adds frames with no `id:` line (the connection's id is the
  local log's; a lane's cursor is the client's, per lane):
  `event: peer-lane.event` / `data: {"peer":"<name>","envelope":{...}}`, and
  `event: peer-lane.status` / `data: {"peer":"<name>","state":"live|reconnecting|unavailable|refused","code":"..."}`.
  The hyphen keeps both names out of the event-type namespace (`domain.name` in
  `[a-z0-9_]`). A lane that drops is retried on its own from the last seq it forwarded
  (jittered backoff to 30 s, `reconnecting` then `live`); a peer answering 404/405, 403
  `not_exposed`, 400/422 or a redirect, one whose key isn't pinned or doesn't match
  (`peer_unpaired`, `peer_pin_mismatch`), or not registered here (`peer_not_found`, also when it's removed
  mid-stream), is `unavailable`, and any other 403 `refused`: that lane stops and is
  never retried by the Router (the host audits refusals). Nothing a lane does closes,
  delays or errors the local stream, whose end ends the response. Bad `peers` or
  `peer_types` is 400 `bad_request`; a relayed request's `peers`/`peer_types` are
  dropped (no fan-out).
- `GET /events/head` — proxies the Data Service's `GET /events/head`: `{"seq": N}`, the
  log's current max seq. The UI's event bus reads it before its first connect and streams
  with `since=N`, so it never replays history (`ui/src/router/events.ts`).
- `GET /permission-requests` — every live session child's still-pending permission
  requests in one response, each tagged with its `session_id` and without its tool `input`
  (the per-session `GET /sessions/{id}/permission-requests` still carries it). The rail
  seeds "Needs approval" from this once on mount. Children are asked concurrently, each
  within 2 s; one that fails or times out contributes nothing, and its live events still
  carry its next request.
- `GET /sessions/{id}/output`, `GET /pipelines/{id}/output` — the UI's data-plane
  subscription point: a byte-transparent reverse proxy to the running child's own
  `GET /output` SSE endpoint. 404 if the session/pipeline isn't currently running.
- `POST /sessions/{id}/transport`, `POST /sessions/{id}/input`, `POST /sessions/{id}/resize`
  — chat/terminal transport handoff for a session's single provider conversation (Chat and
  Terminal are two transports over one ref, not simultaneous mirrors). Pure reverse proxies
  to the running child's own `POST /transport`, `POST /input`, `POST /resize`, same pattern
  as `/interrupt`: 404 if the session isn't running, otherwise the child's
  response passes through untouched, including its 409 (switch refused mid-turn) and 502
  (resume failed after the old transport closed) — the Router does no status-code
  special-casing on this path. `/transport` body is `{"mode": "chat"|"terminal"}`; `/input`
  body is the raw bytes to write to the terminal, not JSON-wrapped; `/resize` body is
  `{"cols", "rows"}`.
- `POST /agents/generate` — body `{"session_id", "task_id", "title", "description",
  "labels", "required_tools", "required_mcp_servers", "required_skills"}`; `title` set
  drives task-context generation (the auto-select-found-no-match fallback), `description`
  alone drives NL-description generation (the Library editor's "describe what you want"
  path) — 400 if neither is set. Spawns a `job.Runner` job and returns 202 with
  `{"job_id": ...}` immediately; the draft (plus a near-duplicate warning, if any) is
  delivered asynchronously as an `agent.draft_generated` event, observed via `GET /events`
  like any other job.
- `GET /agents/{id}`, `POST /agents`, `PUT /agents/{id}`, `DELETE /agents/{id}` — pure
  proxies over `pkg/dataclient`'s agent CRUD (W6.8, MADS-UX §3.5, the Library's Agents
  shelf). `id` resolves as ID first, then name, mirroring the Data Service's own `lookup`.
- `POST /agents/describe`, `POST /agents/suggest-capabilities`, `POST /agents/refine` —
  the Library editor's enrichment actions (W6.8, spec §9.5), bodies `{"prompt"}` /
  `{"prompt"}` / `{"prompt", "instruction"}`. Unlike `/agents/generate`, these are
  synchronous request/response — fast, side-effect-free, single Fast Model calls with no
  job/event plumbing, calling `pkg/agentgen.Generator` (built over `s.jobs.FastModel()`)
  directly and returning the result in the response body (`{"result": ...}` for
  describe/refine, the raw `AgentCapabilities` shape for suggest-capabilities).
- `GET /capabilities`, `GET /capabilities/{id}`, `POST /capabilities`, `PUT
  /capabilities/{id}`, `DELETE /capabilities/{id}` — pure proxies over
  `pkg/dataclient`'s capability CRUD (W6.8, the Library's Capabilities shelf). `GET
  /capabilities` incidentally fixes a pre-existing gap: `RouterClient.getSkillCapabilities`
  (the Conversation tab) has called this route since an earlier task even though it didn't
  exist on the Router until now.
- `POST /capabilities/{id}/diagnose` — one-off health check plus troubleshooting
  suggestions (spec §12.7), proxying a new Data Service endpoint of the same shape; 200
  with `{"healthy", "reason", "suggestions"}`. Local-command MCP capabilities always
  diagnose "not running" here — no session context to ask a live `MCPRegistry`, documented
  limitation, not a bug.
- `GET /workspaces/{id}`, `POST /workspaces`, `PUT /workspaces/{id}`, `DELETE
  /workspaces/{id}` — pure proxies over `pkg/dataclient`'s workspace CRUD (W6.8, the
  Library's Workspaces shelf); `GET /workspaces` (list) already existed.
- `GET /templates`, `GET /templates/{id}`, `POST /templates`, `PUT /templates/{id}`,
  `DELETE /templates/{id}`, `POST /templates/validate` — pure proxies over
  `pkg/dataclient`'s template CRUD (W6.8, the Library's Templates shelf, M9). `GET
  /templates/{id}` returns `{"template", "used_by"}` — the workspaces bound to it.
  `POST /templates/validate` runs the same `pkg/template.Check` the Pipeline Engine uses at
  launch, so "Validate" in the editor is literally the launch judge; a 400
  `*contracts.ValidationError` carries every failing check's `{field, message}` together
  (`stages[0].name`, `stages[1].on_fail.loop_back`, etc.), not just the first.
- `POST /retros` — body `{"session_ids", "user_observations"?}`; 400 if `session_ids` is
  empty. Mints the retro ID before spawning (so it can be handed back immediately and so
  every `retro.*` event the job emits carries it for correlation), spawns a
  `job.RetroKind` job, returns 202 with `{"job_id", "retro_id"}`. Progress
  (`retro.started`/`retro.progress`/`retro.completed`/`retro.failed`/`retro.cancelled`) and
  the final DPA set are observed via `GET /events` and `dataclient.Retro`, like any other
  job.
- `POST /jobs/{id}/cancel` — cancels any running job generically (not retro-specific, so
  any future cancellable job kind gets it for free); 204, or 404 if the job isn't running
  (already finished or never existed).
- `POST /retros/{id}/follow-up-session` — turns a retro's non-rejected DPAs into a new
  session's tasks (spec §7): one task per DPA, `Source: "retro"` and `DPAID` set for
  traceability; the new session is tagged `Tags: ["retro"]` with `RetroID` set (this is
  also how "retro-of-retros" works — it's not a separate mode, just selecting a
  retro-tagged session as an input to another `POST /retros` call). 400 if every DPA is
  rejected (nothing to create). Mirrors `POST /sessions`' spawn-then-rollback-on-failure
  pattern; 201 with `{"session", "addr", "tasks"}`.

- `POST /tasks`, `POST /tasks/import`, `GET /tasks` (`session_id`/`status` query params),
  `GET /tasks/cycles` (`session_id` query param), `GET /tasks/{id}`, `PUT /tasks/{id}`
  (full-replace, no partial PATCH), `POST /tasks/{id}/confirm`, `POST /tasks/{id}/discard`,
  `POST /tasks/{id}/notes`, `POST /tasks/{id}/notes/{noteId}/confirm`, `POST
  /tasks/{id}/notes/{noteId}/discard` — pure proxies over `pkg/dataclient`'s task/note
  methods (W6.4, MADS-UX §3.3). No new business logic or persistence lives here.
- `GET /sessions/{id}/files` — proxies `dataclient.FileChanges` (W6.4, Context Rail's
  Changes tab). Recording a file change (`POST .../files`) is not proxied — that's
  `pkg/githook`/the watcher talking to the Data Service directly, never through the
  Router.
- `GET /sessions/{id}` — the session record (proxies `dataclient.Session`); 404 if unknown.
- `POST /links`, `GET/PUT/DELETE /links/{id}`, `GET /sessions/{id}/links`, and the
  bulk `GET /links?session_ids=a,b,c` (comma-separated, trimmed, deduped; none or
  more than `contracts.MaxLinkSessionIDs` is a 400 `ValidationError`) — thin
  proxies over `pkg/dataclient`'s link methods (`docs/LINKED-SESSIONS-DESIGN.md`).
  All six routes 404 unless `Config.FeatureFlags.LinkedSessions` is set — checked
  per-request (`requireLinkedSessions`), not baked into the mux at startup, so
  toggling the flag takes effect without a restart.
- `GET /sessions/{id}/transcript` — the session's conversation history. Proxied through the
  running child, like `/output`, whenever one exists (`s.sup.SessionAddr`): a live turn's
  history only ever exists in the child's own provider instance, not the Router's own
  `provider.Registry`, so this is the only way a live session's transcript reflects its
  actual conversation. Falls back to a direct read from the bound provider via the
  persisted `ProviderRef` (`Session.ProviderRef`'s documented "transcript pointer") only for
  sessions with no running child. With no query parameters: always 200 with a JSON array
  (`[]` for a session with no interactive conversation, e.g. a pipeline-only run, or a
  provider that doesn't implement transcript reading); 404 only for an unknown session id.
  Every row carries its provider `key` (and `notice` on a synthetic row the agent wrote).
  `?before=<key>&limit=<n>` pages it instead, answering `{rows, has_more}`: the query is
  proxied to the child as is, and the fallback pages its rows through the same
  `pkg/transcriptpage.Respond`, so both paths agree. Cursor rules, the `<key>#<i>`
  sub-keys of a split user row, and the 400/410 errors are `contracts.TranscriptPage`'s
  (and the session service README's `/transcript`).

- **Footprint** (`internal/api/footprint.go`, `docs/FOOTPRINT-DESIGN.md`) — what agents
  left in the repos: branches, worktree folders, in-repo test output, whether each
  branch's work is in the repo's central branch, and what is safe to clean up. Verdicts,
  safety and every git mutation are `pkg/footprint`'s; the Router gathers its `Inputs`
  from the Data Service (`pkg/footprintdata`: workspace repos ∪ session
  `dir`/`cwd`/`worktree_dir` ∪ delegate `worktree_path`; sessions and delegates for
  ownership; a session with a running pipeline counts as active; `Landed` is left nil,
  i.e. "unavailable"), holds the last snapshot in memory and in
  `$MADS_HOME/footprint.json` (atomic write; loaded at boot so the page opens instantly
  after a restart — the Router's one on-disk cache, rebuildable by any scan), and
  appends `footprint.updated` `{"scanned_at"}` (system-level, actor `router`) to the
  event log whenever the snapshot changes, so the UI hears it on `GET /events`.
  - `GET /footprint` — the snapshot (`contracts.Footprint`), instantly; `scanning` is true
    while a refresh runs. A Router that has never scanned starts one (no fetch) and
    answers `scanning: true` with `repos: []`.
  - `POST /footprint/refresh` `{fetch}` — 202 `{"scanning": true}`; the refresh runs in
    the background: optionally `git fetch` every repo in parallel (each bounded by
    `pkg/footprint.Fetch`'s timeout; failures land in `central.fetch_error` and `notes`;
    a refresh without a fetch keeps the last one's error), then a full scan, then
    persist + `footprint.updated`. Concurrent calls coalesce into the running job; the
    one exception is a fetch asked for while a no-fetch job runs, which queues exactly
    one more run, with a fetch.
  - `GET /footprint/compare?repo&a&b` — `contracts.FootprintCompare` against the repo's
    central ref. `repo` must be a snapshot repo and `a`/`b` its branches (else 400).
  - `POST /footprint/cleanup/plan`, `POST /footprint/cleanup` —
    `contracts.FootprintCleanupRequest` → `FootprintCleanupPlan` / `FootprintCleanupResult`.
    400 for an unknown mode, no items, or an item ID (`<repo>#<branch>`) whose repo isn't
    in the snapshot. Both rescan the affected repos fresh first, so they judge current
    state; execute passes `LiveFolder` = an active (or pipeline-running) session's
    dir/cwd/worktree_dir is inside the folder, or the folder is that pipeline's task
    worktree (`$MADS_HOME/worktrees/<session>/…`); a failed session listing makes every
    folder live. After execute the affected repos are rescanned into the snapshot
    (totals recomputed), persisted, and `footprint.updated` fires. Cleanups (and
    restores) are serialized; one finishing during a refresh makes that refresh run once
    more.
  - `GET /footprint/archive` — `[]contracts.FootprintArchived` over the snapshot's repos.
  - `POST /footprint/archive/restore` `{repo, ref}` → `{"branch"}`; `repo` must be known
    and `ref` under `refs/mads/archive/` (400), a refused restore (branch exists, ref
    gone) is 409. The repo is rescanned and `footprint.updated` fires.
  - Archive retention: `main.go` runs `(*api.Footprint).RunRetention` — 2 minutes after
    boot, then every 24 h, `pkg/footprint.SweepArchive` over the snapshot's repos, logged;
    it never blocks boot or shutdown (`Close` waits at most 5 s for a running refresh).
- `GET /sessions/{id}/auth` — the session's login and whether it is signed out
  (docs/AUTH-SIGNIN-DESIGN.md): `{provider, account, signed_out, failed_at?,
  signed_in_at?, login?: {argv, env}, sign_in?}`. `sign_in` is true when the provider runs
  its login headless (`provider.SignInFlow`) and this Router runs sign-ins.
  `POST /accounts/signed-in {account}` marks a login signed in (Deny over the mesh).

### Signing in from any device (docs/SIGNIN-ANYWHERE-DESIGN.md)

The provider's login CLI runs on this host with pipes, no pty (`internal/signin`), for at
most 2 minutes; its prompts are carried to whoever started it. All five routes are Chat
over the mesh and session-routed, so a remote session's go to its host. Each sign-in is
bound to its starter (the relayed device's fingerprint, or this device for the install
token): anyone else gets 404. Prompts (URLs with OAuth state, device codes) are never in
the event log or the Router's log; a paired device's start and end are recorded as
`session.device_sign_in {provider, state}` under its actor (the device activity log).

- `POST /sessions/{id}/auth/sign-in` — start for the session's login: 201 with the
  sign-in `{id, session_id, provider, account, state, version, prompts[], reason?,
  expires_at, paste}`. Only a login that reads signed out (its `account_auth` row; no
  row counts as signed in) may start one: otherwise 409 `not_signed_out`, so no device
  can switch a healthy login to another account. Checked at start only. `state` is starting, waiting, finishing, signed_in, failed,
  timed_out or cancelled; a prompt is `{kind: open_url|show_code|ask_code, url?, code?,
  loopback?: {port, path}}`. 409 `sign_in_in_progress {holder, holder_is_host}` when
  another starter holds the login (the same starter's start replaces its own); 404
  `no_sign_in` when the provider has no headless flow; 503 without a runner.
- `GET /sessions/{id}/auth/sign-in/{sid}?after=<version>` — the sign-in, long-polled up to
  25 s for a version after `after`.
- `POST /sessions/{id}/auth/sign-in/{sid}/code {code}` — a code the page showed, to the
  CLI's stdin (claude: `code#state`); 204. 400 `no_paste` / `bad_code`; 409
  `sign_in_ended`.
- `POST /sessions/{id}/auth/sign-in/{sid}/callback {port, path, query}` — a browser
  redirect a viewer's forward caught: sent on as a bare GET to
  `http://127.0.0.1:<port><path>?<query>` only while the sign-in waits with its CLI
  running, only to the port and path of the loopback its own CLI's URL named, only once;
  no redirects followed. 200 `{status, location?, content_type, body ≤ 64 KiB}`; 409
  `callback_refused` otherwise; 502 `no_answer` (never the URL, which holds the code and
  state) when the CLI doesn't answer.
- `DELETE /sessions/{id}/auth/sign-in/{sid}` — cancel: the CLI is killed; 204.

- `POST /sign-in-forwards {session_id, sign_in_id, port, path}` — the viewer side, for a
  remote session's sign-in whose prompt has a loopback: listen on this device's
  `127.0.0.1:<port>` and `[::1]:<port>` (no IPv6 loopback: v4 alone), take exactly one
  `GET <path>?<query>` carrying `state` and `code` (or `error`, an OAuth denial, so the
  CLI fails at once) (query ≤ 8 KiB, Host a loopback name)
  and hand it to the host through the session-routed `.../callback`, writing the host
  CLI's answer back to the browser as inert text (`text/plain`, `Content-Security-Policy:
  sandbox`, `nosniff`; `Location` only on a 3xx). Anything else is 404 and changes nothing. Checked first against the sign-in
  (waiting, and its own loopback); closed after the one request, when the sign-in ends,
  or at 2 minutes. 201 `{port, expires_at}`; 409 `port_in_use` (the dialog pastes the
  code instead) or `no_loopback`; 403 for a relayed caller. Deny over the mesh.

A CLI that exits 0 marks the login signed in (the call `POST /accounts/signed-in` makes,
so `account.auth_changed` reaches every viewer); any other exit is `failed` with its last
stderr line; either way whatever it left in its process group is killed. The CLI's
environment never carries a mads token. A sign-in is also cancelled when its device's grant drops below chat or the
device is unpaired, and on Router stop.

### Git state (docs/GIT-STATE-DESIGN.md)

The Router keeps each session's git-derived state (the repos' branch facts, the change
set, the header counts) in `internal/gitstate`, recomputes it in the background when a
trigger arrives (`file.changed`, turn end, `commit.*`, `merge.completed`, the repo ref
watcher, a refresh), and announces each finished batch. These reads answer from that
cache and never run git in the request:

- `GET /sessions/{id}/repos` — still a bare array of the session's repos with branch
  facts. Headers: `X-Mads-Updating: 1|0` (1 while a recompute is queued or running) and
  `X-Mads-Computed-At: <RFC 3339>` (absent before a first compute). Cold: `[]` with
  `X-Mads-Updating: 1`, which readers take as "loading", not "no repos". Mesh relays both
  headers; a missing `X-Mads-Updating` reads as not updating.
- `GET /sessions/{id}/changeset?vs=start|base|main` — the change set plus `updating`
  (and `computed_at`). Cold: `files`, `turns`, `commits` empty, `computed_at` `""`,
  `updating: true`, the compute started behind it. An unknown or unavailable baseline is
  400. `base`/`main` are computed on demand and kept 5 min.
- `POST /sessions/{id}/worktree/refresh` — `202` at once, no body (was `204` after the
  recount); new counts arrive on `session.updated`. Without a body (or without `parts`):
  counts, plus repos and the `start` change set when the kept ones are older than 30 s.
  Optional body `{"parts": ["repos"|"changeset"|"counts"…], "vs": "start"|"base"|"main",
  "max_age_ms": n}`: recompute the named parts (`vs` picks the change set's baseline,
  default `start`), leaving any whose kept answer is good and younger than `max_age_ms`
  (0 or absent: recompute regardless). Invalid JSON, an unknown part or baseline, or a
  negative age is `400`. Asks recompute a part at most once per 5 s, for every caller.

`session.git_state_updated` (payload `{session_id, parts, generation, changed,
baseline?}`) is appended when a triggered recompute batch finishes, changed or not:
`parts` is what was recomputed, `changed` the subset that differs, `generation` monotonic
per session. `baseline` is set only for a `base`/`main` change set, announced alone;
absent, `changeset` means `start`. Readers refetch the cached `GET` only for parts in
`changed`.

**The "updating" indicator** (`data-testid="git-updating"`, label "Updating git state")
shows for the open session while any part is marked: set by a `GET` saying updating, a
trigger event for the session, or a refresh `POST`; cleared by a
`session.git_state_updated` with a newer generation for every marked part, or a `GET`
saying not updating; after 30 s it clears and re-reads the part.

Stay fresh, computed on demand (user actions and their previews, not served from the
cache): `GET /sessions/{id}/commit-plan`, the Push and Land previews (`GET .../push`,
`GET .../land`), Commit, Land and Push themselves, the `GET /sessions/{id}/changes` diff
(its "is this file changed in the session" gate computes the change set), and `POST
/sessions/{id}/changeset/delete-scratch`.

Errors: `dataclient.ErrNotFound` → 404, `dataclient.ErrConflict` → 409,
`*contracts.ValidationError` → 400 (this is a deliberate divergence from the Data
Service's own 422-for-validation convention — the Router treats a rejected request the
same whether the rejection came from its own decoding or a proxied dataclient call).

## CORS

The Router serves the UI's HTTP surface, but the Vite dev server runs on its own
origin (`localhost:5173`) and calling the Router (`localhost:17373`) cross-origin
would otherwise be blocked by the browser (Electron isn't affected — it doesn't
enforce Origin). `internal/api/cors.go` wraps the whole mux with a default-on,
localhost-only CORS policy — no flag/env to toggle it off:

- Matches `http://` or `https://`, host `localhost` or `127.0.0.1`, any port.
  Echoes the specific origin back via `Access-Control-Allow-Origin: <origin>` —
  never a wildcard.
- Non-localhost origins get zero CORS headers.
- Allowed methods: `GET, POST, PUT, DELETE` (plus `OPTIONS` for preflight).
  Allowed headers: `Content-Type`, `X-Mads-Actor`. A cross-origin page sends no
  credential, so behind the front door it only ever gets `401`s: UI development
  goes through the Vite dev server's same-origin proxy instead (`ui/vite.config.ts`),
  which adds the bearer.
- `OPTIONS` is answered directly by the middleware (204, no body) for every
  request, matching origin or not — the mux has no route registered for it.
- `GET /events` (SSE) works cross-origin the same way: the middleware sets
  headers before `next.ServeHTTP` runs, so they're on the wire before
  `handleStreamEvents` starts flushing.

## Serving the UI

The Router serves the built UI (`ui/dist`, or wherever `-ui-dist` points) directly at `/`
(`internal/static`), so the packaged app is same-origin with its own API — Electron loads
`http://localhost:17373` via `win.loadURL`, not `file://`, and no longer needs
`webSecurity: false` (`file://` sends `Origin: null`, which the CORS policy above would
otherwise refuse). `internal/static` is a separate package from `internal/api` on purpose —
it's pure file-serving with no JSON/dataclient dependency — and the UI itself is not
embedded into the Go binary: it rebuilds independently (`npm --prefix ui run build`), and
the Router picks up a new build without a restart.

- `main.go` constructs `static.New(*uiDist)` and passes the resulting `http.Handler` into
  `api.New`, which registers it as a catch-all `"/"` pattern on the same `http.ServeMux` as
  every API route. `net/http`'s enhanced routing always ranks a method+path pattern (e.g.
  `GET /health`) above a bare `"/"`, so API routes take priority with no explicit ordering
  required — `internal/api`'s `TestStaticDoesNotShadowAPIRoutes` pins this. A nil
  `staticHandler` (every pre-existing `internal/api` test call site) defaults to
  `http.NotFoundHandler()`, matching the pre-W7.5 behavior of having no `"/"` route at all.
- The fallback only serves `index.html` for a *navigation-shaped* request — GET/HEAD, no
  file extension, and an `Accept` header that prefers `text/html` — so a real browser
  navigating to a client-side SPA route (e.g. `/deep/link`) gets the SPA shell
  (`internal/static`'s `TestUnknownPathFallsBackToIndex`). Everything else that reaches the
  fallback (a bare `fetch()`, whose default `Accept` is `*/*`; an extensioned path with no
  matching file; a non-GET/HEAD method) gets a JSON 404
  (`{"error":"not found","path":...}`) instead of silently 200'ing as HTML — this is what
  stops a missing/typo'd API route from being masked as an SPA page and poisoning JSON
  parsing on the caller side (`TestNonHTMLAcceptGetsJSON404`,
  `TestBareFetchDefaultAcceptGetsJSON404`, `internal/api`'s
  `TestAPIShapedUnregisteredPathGetsJSON404`). `internal/api/route_manifest_test.go`
  separately cross-checks every route `ui/src/router/client.ts` calls against the mux's
  registered patterns, so a missing API route fails a test instead of silently falling back
  to this handler.
- Whether the UI is built is checked on every request, not cached once at construction:
  `scripts/app.sh` starts the Router before running `npm --prefix ui start` (which builds
  `ui/dist`), so a handler that only checked once at construction would keep serving a
  stale placeholder forever once the build actually landed
  (`internal/static`'s `TestPicksUpBuildThatLandsAfterConstruction`).
- A missing/unbuilt dist directory degrades to a plain "UI not built" page instead of
  failing Router startup (`TestPlaceholderWhenDistMissing`, `TestPlaceholderWhenDistPathEmpty`).
- The Vite dev-server loop (`npm run dev`, `localhost:5173`) is unaffected — that's what
  the CORS policy above is for — and Electron's own dev fallback still points at
  `VITE_DEV_SERVER_URL` when set (`ui/electron/main.ts`).

### Mesh mode (viewer side)

`internal/mesh` wraps the API inside `localguard` and the front door
([docs/MESH-MODE-DESIGN.md](../../docs/MESH-MODE-DESIGN.md) D3/D4). The stack,
outermost first, is localguard → front door → CORS → mesh → API (`meshLayer` in
`main.go`). Every `/peers…` path and every forwarded session path needs the
install token, because `mesh.Claims` keeps them from being taken for the exempt
static UI. A session-scoped token is refused. With no peer registered, mesh
passes everything through. Peers are the Data Service's `/peers` registry;
only the rows this node views (`contracts.Peer.IsViewed`) are listed, probed
or routed to. A paired-only device (`mads pair`, docs/MESH-AUTH-DESIGN.md A3)
isn't one.

**Peer list:**
- `GET /peers`: every peer plus its live `reachability`, `reason`, `rtt_ms`,
  `mads_commit` and `access` (`contracts.PeerStatus`).
- `POST /peers {dns_name | mesh_url, fingerprint?, name?}`: pins the device's
  key (`fingerprint`, from `mads device` on it) and probes its `/mesh/hello`
  over that pinned TLS connection first. Answers 422 unless it's
  `connected`: `peer_unpaired` with no fingerprint (and no paired row of
  that `name` to take one from), `peer_denied` if the key it proves isn't
  the pinned one. A new row is stored pinned (`pairing.how` accept) with no
  grant: viewing a device lets it do nothing here. `mesh_url` is stored as
  `http://host:port` (the form the Data Service validates) and always
  dialled with TLS.
- `PUT /peers/{peer} {name?, hidden?}`, `DELETE /peers/{peer}`. `DELETE` stops
  viewing the device: a device that is also paired keeps its row and pairing,
  marked not viewed (`mads pair --revoke` unpairs). Both edit the Data
  Service's current row with a conditional write (`If-Match`), retried once,
  never this Router's cached copy. `POST /peers` naming a paired device that
  isn't viewed gives that row its viewed side, when the device proves the
  key that row pins in the TLS handshake; otherwise it's refused (another
  key) or the usual name clash.
- A request carrying `X-Mads-Mesh-Peer` (relayed by this node's Mesh
  Service, present even if empty) is answered by this node alone: no
  `/peers…` (403 `relayed`), no implicit `/sessions/{id}/…` forwarding, no
  `scope=all` fan-out (the scope is dropped), no `/links` fan-out, no peer
  lanes on `GET /events` (`peers` and `peer_types` are dropped). So two
  nodes that view each other never bounce a request, and a device paired
  here never reaches this node's peers through it. It also marks the
  request's context (`dataclient.WithMeshRelay`), so every Data Service
  write made with that context carries the mark and is never granted
  admin, and carries the device's authenticated `X-Mads-Actor`
  (`dataclient.WithMeshActor`): the actor of those writes and of the events
  appended for them. Work detached onto a fresh context doesn't carry
  either; none of it writes peers.
- `GET /events` for a relayed request below admin (`X-Mads-Mesh-Level`, set
  by the Mesh Service) leaves out `peer.*` and `device.*`: the device
  registry isn't a viewing device's to read.
- `GET /peers/candidates`: tailnet devices from `tailscale status --json`,
  already-added ones marked with their live state. Others aren't probed
  (nothing is dialled before its key is pinned) and read `unpaired`.

**Routing:**
- Every connection to a peer is mutual TLS 1.3 (`internal/mesh/dial.go`):
  this Router presents its device key (`$MADS_HOME/device.key`) as its
  client certificate and accepts the peer only if its key is the row's
  `fingerprint`. A row without one is never dialled (`unpaired`); there is
  no plaintext fallback (a plain-HTTP Mesh Service reads `unreachable`).
  One keep-alive transport per pinned key and address, HTTP/2 when offered,
  so probes, the index, links and forwarded requests share a connection.
  It sends only https to that peer's address, and a peer's redirect is
  never followed.
- Bytes the Router doesn't control — attachments (a paired chat device can
  attach), exports, the orchestrate turns text, and every peer answer — go
  out under `internal/safeserve`: nosniff, CSP `sandbox; default-src 'none'`,
  and any type but JSON, an event stream, text or a raster image as an
  `application/octet-stream` attachment, so none can run as a page on this
  origin.
- Every peer answer relayed to the UI (forwards, `/peers/{peer}/…`, streams,
  downloads) is sanitized: a redirect becomes `502 peer_redirect` (never a
  `Location` for the browser to follow on this origin); only headers that
  describe the body survive; every answer is `nosniff` and CSP-sandboxed,
  and any type but JSON, an event stream, text or a raster image is served
  as an `application/octet-stream` attachment.
- `/peers/{peer}/<path>` is forwarded to that peer's Mesh Service. Origin,
  Referer, Cookie, `Sec-Fetch-*`, `Authorization` and `Proxy-Authorization` are
  stripped. Streams are flushed per write. This machine's install token never
  goes to a peer. The peer's Mesh Service identifies this node by its device
  certificate (and, by default, tailnet identity too) and sends its own
  node's token to its own Router.
- `/sessions/{id}[/...]` for a session that lives on a peer goes to that
  peer. The id comes from the session index, refreshed every 15 s, or from
  asking connected peers on a miss. A session this node's Data Service knows
  always stays local.
- `GET /sessions?scope=all` merges this node's list with every non-hidden
  peer's, adding `host` (`contracts.SessionHost`) to each row. An unreadable
  peer contributes its last-known rows with `host.reachable: false`.
- `GET /links?session_ids=` naming peer sessions (indexed on a peer and
  unknown to the local Data Service: local wins, as for implicit routing;
  the check is remembered, re-checked in the background after a minute,
  and dropped when the session is deleted through this Router): the local
  API answers for every id, each owning peer's part comes from its
  last-known links, and the union comes back deduped by link id, ordered
  by creation then id (rows with an unreadable `created_at` last). Links
  never span hosts. Each request also asks for the peer's ids to be read
  again: one refresh per peer at a time, later requests joining it or the
  next one. A request waits up to 3 s for it; a dark peer is never
  dialled. A peer that answers 404 has linked sessions off: its sessions
  have no links. Any other failure leaves last-known standing. With no peer ids, or on a request a peer's Mesh
  Service relayed (`X-Mads-Mesh-Peer`, even empty), the API answers alone.

**Reachability:**
- Each peer is probed every 5 s.
- A new state must hold 10 s before it's appended as
  `peer.reachability_changed`. The first connect, and a first `unpaired`,
  are logged at once.
- States: `connected`, `unreachable`, `denied` (it refused this device, or
  proved a key other than the pinned one), `version_mismatch` (another
  `mesh_api`), `unpaired` (no key pinned).

## Critical paths

- **Model-tier mapping is a documented simplification, not real tier selection.**
  `resolveSessionDefaults` (`internal/api/sessiondefaults.go`) derives an empty `Model`
  from the *resolved* provider's discovered default (`ModelDiscoverer.Models`, the
  `Default: true` entry) — `Config.DefaultModelTier` (cheapest/balanced/best) is not
  consulted at all yet. Every tier currently maps to "the default provider's default
  model." A real tier→model mapping is future work.
- **Resolve provider before model, always.** Model derivation in
  `resolveSessionDefaults` depends on the already-resolved provider (to look it up in the
  registry and ask what it discovers) — resolving in the other order would derive from an
  unresolved/empty provider.
- **The provider pre-check is trustworthy because it's the same registry the child uses.**
  `handleCreateSession`/`handleRetroFollowUpSession` call `s.providers.Get` — the identical
  `*provider.Registry` instance `services/session`'s own binary populates (mirrored
  construction, `main.go` in both services) — so a 400 here means the real child would
  have failed the same lookup, not a guess.
- **`handleBounceSession` re-spawns an existing record without re-running resolution or
  the provider pre-check** — deliberately: bounce restarts a session that already has
  whatever provider/model it was created with, there is nothing new to resolve. If that
  stored provider has since gone bad (e.g. an operator deregistered it), bounce still
  surfaces the Session Service's crash as a 502, not a 400 — this is a known, accepted gap
  (see the task's HANDOFF for the considered, not-implemented sentinel-propagation
  approach), left for a future change if it proves to matter in practice.
- **`handleSessionMessages`'s wake-on-send reuses `TerminateSession`'s
  no-child reconcile branch and `SpawnSession`, not a forked spawn path.**
  `wakeSession` (`internal/api/sessions.go`) calls `s.sup.TerminateSession`
  before spawning specifically because it's already confirmed (via
  `SessionAddr`) that no child is tracked — in that state
  `TerminateSession` only runs `reconcileInactiveSession` (truth-enforces
  a stale "active" record), never kills a live child. This is the same
  machinery `POST /resume` already relies on.

- **Task/note/file-change proxying is a pure pass-through, zero Router-side state** —
  same framing as the rest of this doc's "holds no business logic" claim. `internal/api/tasks.go`
  has no logic of its own: every handler decodes the request, calls straight through to
  `s.data`, and maps the error with the Router's own `writeError` (never the Data
  Service's `writeStoreError`/422 convention). `tasks_test.go` exercises these against a
  real `datatest` Data Service, including the full-replace `PUT` gotcha (a partial update
  would null out unset fields) and the dependency-cycle detector (`GET /tasks/cycles`).

- **Supervision beats the lease TTL backstop, not just a graceful path** —
  `TestExternalKillReleasesLeasesAndEmitsCrashEvent` (`internal/supervisor`) spawns a real
  child, claims a task's lease with a 30s TTL, kills the child's OS process directly (not
  via `Terminate`), and asserts the lease is gone (the task's status untouched: losing a
  lease never changes status) and a `session.crashed` event lands — in well under a
  second, proving it's supervision catching the exit and not the TTL expiring underneath
  it. `TestPipelineExternalKillReleasesLeasesAndEmitsFailedEvent` covers the same for
  Pipeline Engine children and `pipeline.failed`: a run's engine claims under the holder
  `pipeline:<runID>` (`supervisor.PipelineLeaseHolder`), so `onPipelineExit`'s
  `ReleaseAll` frees exactly that run's leases, another run's survive, and the run's
  in-flight tasks stay in_progress (Interrupted; docs/PIPELINE-LEASES-DESIGN.md).
- **Orphaned-active sessions are reconciled, not left to rot.** Supervisor state
  (`sessions`/`pipelines` maps) is in-memory only, so every Router restart forgets every
  tracked child while `Session.Activity` in the Data Service still says `active` — nothing
  ever told it otherwise. `reconcileInactiveSession` is the shared fix, called from two
  places: `TerminateSession`'s no-child branch (unconditional — an explicit "Close" click is
  authoritative and always wins, even against a live external `mads run`) and
  `Supervisor.ReconcileOrphanedSessions`, a boot-time sweep `main.go` runs once, synchronously,
  before the server starts accepting connections. The sweep must never fight a genuinely live
  pipeline engine — a session can be legitimately active under a CLI `mads run` that the
  Router never spawned or tracks — so, unlike `TerminateSession`, it gates each orphan on
  `dataclient.SessionActiveLease` (`GET /sessions/{id}/lease-active`, backed by
  `Leases.ActiveForSession`): an unexpired task write-lease under the session is treated as
  proof a live engine is working, and the sweep leaves it active and logs instead of flipping
  it. Task write-leases were chosen over "recent pipeline events" as the liveness signal
  because the pipeline engine heartbeats its lease independently of task writes (see
  `services/pipeline/engine/engine.go`'s `LeaseTTL` comment) — an agent stage can run silently
  for a task's full duration with zero intermediate writes, so absence of recent events does
  not mean absence of a live engine. `TestTerminateReconcilesOrphanedActiveSession` and
  `TestTerminateOrphanedActiveSessionTriggersSessionSummary` prove the Terminate path end to
  end (activity flip, event, summary job); `TestBootSweepReconcilesOrphanedActiveSession`
  proves the sweep heals a true orphan while leaving both a lease-active session and a
  tracked-child session untouched; `TestTerminateOrphanThenResumeEndToEnd`
  (`internal/api`) proves Resume, unmodified, starts working again once Terminate stops
  being a no-op — Resume's existing `Activity == active` / tracked-child 409 guards were the
  reason it looked broken on an orphan, not a bug in Resume itself.
- **Expected exits don't cry wolf** — `Terminate` (and its callers, `TerminateSession` /
  `TerminatePipeline` / `BounceSession`) marks the exit expected *before* signaling, so the
  crash-detection path is skipped: `TestTerminateDoesNotEmitCrashEvent`,
  `TestPipelineCancelDoesNotEmitFailedEvent`.
- **A child's exit handling — including its lease release — fully completes before
  `Terminate` returns.** This matters specifically for `BounceSession`, which respawns a
  new child under the same holder ID immediately after terminating the old one; if the old
  child's `ReleaseAll` ran late, it could release leases the *new* child had just claimed.
  `child.go`'s exit goroutine runs `onExit` before closing the "done" channel `Terminate`
  waits on, deliberately ahead of the ordering implied by a naive read of the exit-handling
  pseudocode.
- **A dead-before-ready child doesn't zombie or leak.** `cmd.Wait()` starts unconditionally
  right after `cmd.Start()` in `internal/child`, not after address discovery, so a child
  that crashes before ever logging "listening on \<addr\>" is still reaped and still fires
  `onExit` — the `exitedCh` branch of `Spawn`'s ready-select.
- **Terminate kills the whole process group, not just the immediate child.** `Spawn` sets
  `Setpgid: true`, making every spawned child its own process group leader; anything it
  forks without calling `setpgid` itself — a `go run` wrapper's compiled binary, a `sh -c`
  chain — inherits that same pgid. `Terminate` (and `Spawn`'s own early-kill paths on
  timeout/context-cancel) signal `-pid` (`internal/child`'s `killGroup`), reaching the
  whole tree. Without this, the default dev `-session-cmd "go run ./services/session"`
  orphaned the compiled grandchild on every termination — the immediate child (`go run`)
  died, but its forked binary kept its listener open. `TestTerminateKillsGrandchildProcessGroup`
  (`internal/child`) proves this against a real wrapper-script-spawned grandchild pid, not
  just `testleakcheck`'s backstop scan. `-session-cmd`/`-pipeline-cmd` default to a
  same-directory sibling binary of the running router executable (`defaultChildCmd`,
  keyed off `os.Executable()` rather than cwd, which is ambiguous across invocation
  styles) if `make build`'s `bin/` layout is present, else the unchanged `go run` dev
  default — so a built install execs the compiled binary directly (no wrapper, no
  grandchild) while the dev loop's behavior is untouched.
- **Control plane: per-subscriber proxy, not a shared multiplexer.** `GET /events` opens
  one independent upstream `dataclient.Stream` call per UI connection — there is no
  Router-side fan-out logic and no shared upstream state between subscribers. Filtering is
  entirely the Data Service's job; Router just passes `since`/`session_id`/`types` through.
  `TestStreamEventsFanoutFilters` (`internal/api`) proves two concurrent subscribers with
  different `session_id` filters each see exactly their own events, in order, and nothing
  else. `TestStreamEventsReconnectWithCursorNoGaps` proves a subscriber that disconnects,
  misses events appended while it's gone, and reconnects with `since=<lastSeq>` resumes
  with exactly the missed events — no gap, no duplicate.
- **Data plane: forwarded, never persisted.** `handleSessionOutput`/`handlePipelineOutput`
  reverse-proxy straight to the child's `GET /output`; the handler never touches `s.data`
  or any dataclient call on this path. `TestSessionOutputForwarding` (`internal/api`)
  spawns a real session child, streams its `/output` through Router, and then asserts the
  Data Service's event log is byte-for-byte unchanged — proving the forwarded tokens never
  reached the Data Service. Multi-viewer fan-out on this plane (two tabs watching the same
  session) is out of scope here: each UI connection gets its own upstream proxy connection
  to the child, so N viewers means N upstream connections, not one shared one. The child
  contract — any Session Service / Pipeline Engine process must expose `GET /output` (SSE)
  on its supervised address once it starts emitting live agent output — is relevant to
  W4.3+.
- **Transient jobs: goroutine-hosted, not a spawned process.** `internal/job` runs Fast
  Model work (spec §15) as an in-process goroutine, not a `child.Spawn`'d binary — nothing
  calls into a job over HTTP the way the UI dials a session's `/output`, so there's no
  readiness contract for `child` to supervise. `Runner.Spawn(ctx, kind, sessionID, fn)`
  mints a job ID, appends `job.queued` synchronously, then runs `fn` on its own goroutine
  and returns immediately; callers observe progress via the event log
  (`job.started`/`job.completed`/`job.failed`), not via `Spawn`'s return. A recovered panic
  in the job body becomes a `job.failed` event — the goroutine equivalent of a crashed
  child being contained and reported rather than taking the process down. A job body's
  only two ways to reach the outside world are `Deps.Data` (`*dataclient.Client`) and
  `Deps.FastModel` (`*providers/fastmodel.Runner`) — never raw storage, never a live
  provider API directly. `job.Noop` is the sample job proving the contract end to end: it
  round-trips both legs (a `Deps.Data.Events` call and a `Deps.FastModel.DoText` call) so
  the test proves the wiring, not just the runner's own bookkeeping. `GET /events` already
  proxies every event type transparently (see above), so job lifecycle events are
  observable over the existing SSE stream with zero Router API changes. `main.go`
  constructs the `job.Runner` over a `providers/fastmodel.Runner`; `-fastmodel-base-url`
  selects an OpenAI-compatible backend, and an unset (default empty) value falls back to
  `providers/fake` with a log message, so the binary still starts and answers requests
  without a real Fast Model endpoint configured.
- **Agent generation is spawn-then-observe, and drafts are never silently persisted.**
  `POST /agents/generate` (`internal/api/agents.go`) is the first caller of
  `job.Runner.Spawn`: it builds a `job.Func` from `pkg/agentgen` (task-context or
  NL-description generation, per spec §9.5–9.6), spawns it under
  `job.AgentGenerationKind`, and returns 202 immediately. The job body calls
  `agentgen.Generator`, which drafts via the Fast Model and then checks the draft against
  every existing agent with `agentselect.FindSimilar` (Jaccard text/capability overlap
  plus a quadrant bonus, thresholded) before delivering `{"draft": ..., "similar": ...}`
  as a single `agent.draft_generated` event — `similar` is populated (not silently
  dropped) when a near-duplicate exists, so a caller can warn instead of minting a
  redundant agent. The draft itself is never written to the agent registry; only an
  explicit later `POST /agents` against the Data Service persists it.
- **Session summaries are triggered by a child-exit hook, not an event subscription.**
  `contracts.Session.Activity` only ever flips to `Inactive` in three places: the Session
  Service child's own graceful `Shutdown` (before it exits), `onSessionExit`'s
  unexpected-exit branch (the child crashed before it could do that itself), and
  `reconcileInactiveSession` (the orphan-reconciliation path above, reached from
  `TerminateSession`'s no-child branch and the boot sweep). Since every session-child exit —
  expected or crash — leaves `Activity == Inactive` by the time `onSessionExit` runs, that
  callback is the trigger point (spec §16: "generated on session deactivation"): it
  spawns a `job.SessionSummaryKind` job via `spawnSessionSummary` — the one exception being
  a delete in flight for that session (`TerminateSessionForDelete`), which suppresses the
  spawn at both sites so a summary can't be written back onto a row the delete just removed.
  The job runs `job.GenerateSessionSummary`, whose body (`pkg/sessionsummary`) derives the
  three-section narrative from the session's task data — titles, statuses, handoffs, and confirmed
  `decision`-type notes, never transcripts — and overwrites `session.summary` via
  `dataclient.UpdateSession`. Watching `session.activity_changed` over SSE instead would
  need a replay/cursor strategy across Router restarts; the exit hook sidesteps that for
  free. `Supervisor.jobs` may be `nil` (existing tests that don't exercise summaries keep
  passing `nil`); production (`main.go`) always constructs a real one.
  `TestTerminateSessionTriggersSessionSummary` (`internal/supervisor`) proves the graceful
  path end to end against a real `job.Runner`; `job.GenerateSessionSummary`'s own tests
  (`internal/job`) prove the write and, explicitly, that a second run overwrites the first
  rather than appending.
- **Cancelling a retro mid-generation leaves no partial state.** `job.GenerateRetro`
  (`internal/job/retro.go`) makes exactly one Data Service write —
  `deps.Data.CreateRetro` — and only after `pkg/retro.Generator.Generate` (which is
  read-only) fully succeeds, so a cancel at any earlier point guarantees nothing was
  persisted. `Runner.Cancel(jobID)` cancels that job's own `context.CancelFunc`;
  `Runner.run` distinguishes a cancelled job from a genuinely failed one via
  `errors.Is(err, context.Canceled)` and reports terminal events on a fresh
  `context.Background()`-derived context (the job's own ctx is already cancelled and
  can't carry its own cancellation report).
  `TestRetroJobCancelLeavesNoPartialState` (`internal/job`) gates the Fast Model's HTTP
  backend on a channel, waits for a `retro.progress{step:"generating"}` event (proving
  generation reached the model call), cancels, and then inspects the Data Service
  directly: no `Retro` row exists (`dataclient.ErrNotFound`), and no
  `retro.completed`/`job.completed` events were ever emitted.
