# Data Service

The sole owner of persistent state (spec §15): tasks, sessions, file tracking, registries
(agents, capabilities, workspaces, templates), and the **event log** — the append-only
`events` table that is the system's control plane and its metrics store (§8). Every state
mutation commits together with its event in one SQLite transaction (transactional outbox).
It does NOT talk to providers, spawn processes, or hold business logic about pipelines or
sessions — it stores, validates, and announces.

**Status: Wave 1 COMPLETE (W1.1–W1.7)**, plus **W5.7 (metrics query views)**, the
retro store (W5.5), and **W7.5's boot-time schema compatibility gate** — SQLite store + migrations, event log + transactional outbox + SSE
subscriptions, task store, write leases, registries (six system agents seeded), pipeline
templates (launch-equivalent validation via `pkg/template`, system default seeded),
session records with §5 file-change attribution and the commit-linkage chain, `GET
/metrics/*` dashboard views computed as pure queries over the event log, and `/retros`
CRUD plus per-DPA accept/reject/edit and follow-up-session linkage (spec §7) for the
Router's retro engine (`services/router`'s `job.GenerateRetro`).

## Run it alone

```sh
make run        # listens on localhost:17374 (-addr to change)
curl localhost:17374/health
mads api --data GET /sessions      # every other route needs the install token
```

Data lives in `$MADS_HOME/mads.db` (default `~/.mads/mads.db`), next to
everything else in the mads home; `-data-dir` overrides just the database. Migrations apply automatically at startup. The install token
lives in `$MADS_HOME/local.token` (`-mads-home`, default `~/.mads`); the
service creates it on first start if neither it nor the Router has
(docs/LOCAL-FRONT-DOOR-DESIGN.md).

## Test it

```sh
make test       # -race always; no external dependencies, temp-dir databases
```

`internal/store` covers open pragmas (WAL, foreign keys), migration up/down
round-trips, atomic failure rollback, and that the production migration set
always round-trips. `internal/api` covers `/health` including the unreachable-
database path (503).

## API contract

**Authentication (the local front door, docs/LOCAL-FRONT-DOOR-DESIGN.md D3):**
every route except `GET /health` requires the install token as
`Authorization: Bearer <token>`, the token being the contents of
`$MADS_HOME/local.token` (`pkg/localauth`; `pkg/dataclient`'s `WithToken` /
`WithTokenSource`). Without it: `401
{"code":"unauthorized","error":"…use mads api, … local.token"}`. Refusals are
logged with method and path, never the presented value. A token file other
users can read, or another user owns, is refused at startup. Rotation
(`mads token rotate`) is picked up on the next request. Session and pipeline
children read the token from the file the Router names (`-token-file`), never from
env, argv or a pipe (H4). Every open request (an event stream) ends when its
credential is revoked, at once on rotation.
`-insecure-no-auth` exists only for `go test` builds and is refused otherwise.

Wire types live in `pkg/contracts` (Envelope, Task, ValidationError) with golden fixtures
in `pkg/contracts/testdata/`. Counterparties: the Router (reads/subscribes on behalf of
the UI) and the other services (writes via lease, event append via outbox).

- `GET /health` — open to all, but anonymous callers get only
  `{"service":"data","status":"ok"}`; with the token it adds
  `"root":"/abs/checkout","started_at":"<RFC 3339>"`. 503 when the db is
  unreachable. `root` is the cwd the service was launched from —
  `scripts/app.sh` (which sends the token) refuses to reuse a Data Service
  started from a different checkout.
- `POST /events` — append a standalone event (envelope minus seq/timestamp); 201 with
  the assigned seq; 422 `ValidationError` listing every problem at once.
- `GET /events?since=<seq>&session_id=<id>&types=task.*,note.created` — filtered,
  seq-ordered. Plain request: one JSON batch (capped at 500; page with `since`).
  With `Accept: text/event-stream`: history replay from the cursor, then live pushes;
  each SSE message's `id` is the event seq, so clients resume with `since=<last id>`.
- `GET /events/head` — `{"seq": N}`, the log's current max seq (0 when empty). A client
  that seeds its state over REST streams with `since=<head>` from then on, so the stream
  never replays history to it.

Task routes (spec §3–§4; mutations carry `X-Mads-Actor`, defaulting to `user`):

- `POST /tasks`, `GET /tasks?session_id=&status=&draft=`, `GET /tasks/{id}`,
  `PUT /tasks/{id}` (full replace — every field is mutable)
- `POST /tasks/{id}/confirm` / `discard` — draft lifecycle; discard is drafts-only
  (cancel real tasks with status `wont_do`)
- `POST /tasks/{id}/handoffs`, `POST /tasks/{id}/notes`
- `POST /tasks/{id}/notes/{noteId}/confirm` / `discard` — same draft lifecycle,
  note-scoped (the synthesis engine's drafted notes, spec §4); discard is
  drafts-only, same rule as tasks
- `POST /tasks/import` — atomic bulk create; intra-batch dependencies allowed
- `GET /tasks/cycles?session_id=` — dependency cycles (legal at rest, block pipeline
  launch, spec §3.6)

Lease routes (spec §15, docs/PIPELINE-LEASES-DESIGN.md). The holder is the
`X-Mads-Actor` or `<actor>:<suffix>` (a pipeline run holds `pipeline:<runID>`); the
`<actor>` part is its kind. Proof of possession is a token, sent as `X-Mads-Lease`:

- `POST /tasks/{id}/claim` `{holder?, ttl_seconds?, identity?}` (default 600) — take a
  free lease and get its token (the store keeps only its hash); 409 with the current
  holder when live-leased by anyone, the same holder included
- `POST /tasks/{id}/lease/renew` — extend a live lease for its token; otherwise 409
  `lease_lost`. Never creates a lease
- `POST /tasks/{id}/release` — for the token; a free task is a no-op
- `POST /leases/release-all` `{holder, reason?}` — the Router's supervision call,
  tokenless: frees everything a dead child held. Task status is untouched
- `GET /leases[?kind=k]` — the caller's own leases, or every live lease of kind `k`
  (`k` must be the caller's actor); `POST /tasks/{id}/reclaim` deletes a lease of the
  caller's kind whose holder process is proven dead (reap-on-launch)
- `GET /sessions/{id}/lease-active` — `{"active": bool}`, read-only, no actor/attribution:
  whether any task under the session currently has an unexpired write-lease (any holder) —
  the Router boot sweep's signal that a live engine (e.g. a CLI `mads run`) is still
  genuinely working under a session it has no other way to see
- Enforcement: while a task is live-leased, every task mutation without its token
  returns 409; each write with the token renews the meter. Unleased tasks are writable
  by anyone. The sweep (2s ticker in main) deletes expired leases and changes no status
  (an in_progress task with no lease is Interrupted, a pipeline concept).

Registry routes (spec §9, §12, §17) — uniform CRUD on `/agents`, `/capabilities`,
`/workspaces`: `POST /<base>`, `GET /<base>`, `GET|PUT|DELETE /<base>/{id-or-name}`
(name resolution is how pipeline `agent:` references and workspace bindings find
their targets). System agents are editable but not deletable. Every mutation emits
its `agent.*`/`capability.*`/`workspace.*` event. `GET /agents` backs
`pkg/agentselect`'s candidate pool (spec §9); its selection decisions and stage
outcomes are recorded as `agent.selected` / `agent.outcome_recorded` events through
the general event log, not through this registry CRUD surface.

`/peers` (mesh mode) rides the same routes. A row is a device this node views
(`mesh_url`), a device paired with this host (`fingerprint`, `grant`,
`pairing`; docs/MESH-AUTH-DESIGN.md A3), or both, all in the row's JSON
(migration `0035` unchanged; a row from before pairing reads as viewed,
unpaired). The store keeps a fingerprint on one row (checked in the write
transaction), validates the grant level and ceilings, owns the `pairing`
record, and appends `device.paired` / `device.unpaired` /
`device.grant_changed` beside the `peer.*` event. Granting `admin`
(including loosening an admin's ceilings) needs the install token presented
directly, with no `X-Mads-Mesh-Peer` mark from a mesh-relayed request: 403
otherwise (Q2), checked in the write transaction against the stored row.
A write relayed for a mesh device also names it (`X-Mads-Mesh-Device`, its
fingerprint): the device must be paired here at admin, and may only remove a
device, introduce one (paired-only, `pairing.how` introduction, logged as
`device.introduced`) or change a device's level (403 otherwise, D5).
Names may not be `candidates` or start with `per_`. Every registry's `PUT` and
`DELETE` take `If-Match: <updated_at as read>` for a conditional write: 409
`stale` if the row changed since (`updated_at` only moves forward per row).
If-Match must echo `updated_at` exactly as read, as nanosecond RFC 3339: a
value rounded on the way (a JavaScript `Date` keeps milliseconds) never
matches and always gets 409. After the clock steps back, a row's
`updated_at` can be ahead of the clock until the clock catches up.
`POST` with an id already in use is 422, never a replace.

- `POST /capabilities/{id-or-name}/health` `{healthy, reason?}` — records a capability's
  last-known health (spec §12.6), called by the Session Service's capability runtime
  (`services/session/internal/runner`) on every session start and guided-diagnostics check.
  Emits `capability.health_changed` **only when `healthy` actually flips** from the
  capability's current stored value — same-status repeats (the common case) update `Reason`/
  `CheckedAt` silently, so the event log isn't flooded by every session start reporting the
  same steady state. `reason` is caller-supplied free text; by convention it never carries a
  credential value (spec §13) — this handler stores and forwards whatever it's given, so that
  discipline is enforced entirely by the caller, not here.

Session routes (spec §1, §5): `POST/GET /sessions` (`?activity=` filter),
`GET/PUT/DELETE /sessions/{id}` — updates emit the specific event
(`session.renamed` / `session.activity_changed` / `session.updated`); delete
hard-cascades tasks, file changes, commits, and leases while the event log keeps
history (spec §8). `POST/GET /sessions/{id}/files` — attribution computed by the
§5 rule (`contracts.AttributedChange`: worktree → everything; non-isolated →
tool-use + commits only, observed changes recorded unattributed).
`POST/GET /sessions/{id}/commits` — linkage resolved through the chain: trailer →
session's active task → heuristic candidates → orphan flag; `commit.created`
always, `commit.linked` when a rung resolves.

Link routes (`docs/LINKED-SESSIONS-DESIGN.md`, W1.7): `POST/GET/PUT/DELETE
/links(/{id})`, `GET /sessions/{id}/links`, and the bulk `GET
/links?session_ids=a,b,c` (each link once; 1 to `contracts.MaxLinkSessionIDs`
ids, else 422). A `Link` is directed (granting
session → subject session) and always stores a grant *set* from
`{read, inject, orchestrate}` — presets (`monitor`, `hand_raiser`, `leader`) are
just named shorthands resolved to a grant set before storage, so new grant
combinations never need a schema change. Validation, collected into one
`ValidationError`: both sessions must exist; no self-links; only one link per
directed pair; the two sessions can't be different worktrees of the same repo;
`orchestrate` is refused against a subject that's currently a live pipeline-run
session, and at most one link on a given subject may carry `orchestrate` (one
boss at a time). Session deletion never cascades to links — a link outliving a
deleted endpoint is a dangling reference by design (spec §1.12 unchanged),
exercised by `TestSessionDeleteDoesNotCascadeToLinks` alongside the cascade
tests it deliberately doesn't join. The Router gates all five routes behind the
`linked-sessions` feature flag and refuses to resolve the `hand_raiser` preset
from the user-facing create route (system-only, for a future implicit-link
path).

Template routes (spec §6, M9): same CRUD shape on `/templates`, plus
`POST /templates/validate` `{source}`. Both validate and save run
`pkg/template.Check` — the identical parse + launch checks the Pipeline Engine
uses (unknown agents, missing/forward loop targets, stage shape), reported all at
once. `GET /templates/{id}` includes `used_by` (workspaces bound via defaults);
deletion refuses while bound or for the system default.

Metrics routes (spec §8, W5.7) — the dashboard's data, computed as pure queries over
the event log plus the task and capability tables; no separate metrics store (§15):

- `GET /metrics/cost?session_id=` — usage.recorded events sliced by day×model, by
  session, and by reconstructed pipeline run
- `GET /metrics/agents` — agent leaderboard: usage count, successes/failures,
  success rate, retries, from `agent.selected` / `agent.outcome_recorded` events
- `GET /metrics/tasks?session_id=` — confirmed-task status distribution and
  completion rate (draft tasks excluded)
- `GET /metrics/capabilities` — every registered capability's invocation count,
  including capabilities with zero `capability.invoked` events
- `GET /metrics/pipelines?session_id=` — reconstructed pipeline run history (span
  between `pipeline.started` and its next terminal event)

`usage.recorded` and `capability.invoked` are registered event types with no
production emitter yet (future wiring: `services/session`'s runner and the
capability runtime's injection paths) — same pattern as `agent.outcome_recorded`.

Retro routes (spec §7, W5.5) — a `Retro`'s DPAs live inside its own JSON blob, not a
separate SQL table, so per-DPA mutations are read-modify-write inside `store.Log.WithTx`:

- `POST /retros`, `GET /retros`, `GET /retros/{id}` — create/list/get; `Create` emits
  `retro.completed` in the same transaction as the row write (one write, one event — the
  Router's job body makes no completion emit of its own).
- `POST /retros/{id}/dpas/{dpaId}/accept` / `reject` — flips a DPA's status, emits
  `retro.dpa_accepted` / `retro.dpa_rejected`.
- `PATCH /retros/{id}/dpas/{dpaId}` — edits any non-empty field, sets status to `edited`,
  emits `retro.dpa_edited`.
- `POST /retros/{id}/follow-up` — links a retro to the session created from its accepted
  DPAs, emits `retro.follow_up_created`. Called by the Router's
  `handleRetroFollowUpSession` after it creates the session and imports the tasks.

Internally, every mutating route runs inside `store.Log.WithTx` — the transactional
outbox. State change and events commit atomically (`task.created|updated|
status_changed|confirmed|discarded`, `note.created|confirmed|discarded`);
subscribers are woken post-commit.

## Critical paths

- **Migrations are atomic** — a failing migration leaves no partial schema and records
  no version: `internal/store/migrate_test.go` (TestMigrateFailureRollsBackAtomically).
- **The production migration set always round-trips** — up → down → up must stay clean
  forever, or the update lifecycle (§14) breaks: TestProductionMigrations.
- **Refuses to start against a newer schema than it knows** (W7.5, §14.5): on boot, after
  applying every migration it does know (`store.Migrate`), `checkSchemaCompatible`
  (`compat.go`) compares the on-disk schema version against `store.MaxVersion` (the highest
  migration compiled into the binary) and `log.Fatal`s if the disk is ahead — an older
  binary pointed at a newer data directory (a rolled-back update, or a downgrade) refuses
  to run instead of silently misreading rows it doesn't understand. This is a version-gate,
  not an automatic down-migration: `Migrations()`'s down.sql files are destructive (they
  drop columns/tables), so nothing here runs one on your behalf — the fix is installing a
  binary that knows the schema, not rolling the data back. `compat_test.go` covers both the
  compatible and refuses-newer-schema paths.
- **Outbox atomicity** — a state mutation and its events commit or roll back together:
  `internal/store/log_test.go` (TestOutboxAtomicity).
- **Cursor resume is exact** — a reader resuming by cursor sees every matching event
  once, in order, no gaps, no duplicates: TestCursorResumeProperty (store) and
  TestSSEStreamAndCursorResume (api, across a real disconnect).
- **Subscribers wake only after commit** — TestWaitWakesOnCommit; the SSE loop arms its
  wait before querying so no event can land unseen between the two.
- **Capability health is transition-only** — `SetCapabilityHealth` compares against the
  capability's currently stored `Healthy` flag inside the same transaction as the update,
  emitting `capability.health_changed` only on a genuine flip. The sharpest case: the very
  first unhealthy report matches the zero-value default and emits nothing.
  `internal/store/capability_health_test.go` (TestSetCapabilityHealthTransitionOnly) and
  `internal/api/registries_test.go` (TestCapabilityHealthRouteOverHTTP) both pin this.

- **Single-connection discipline** — the pool holds one connection (`store.Open`), so
  no query may run while another cursor is still open; `List`/`Get` close before
  hydrating. Violations deadlock instantly under test, which is the guard.
- **Failed writes leave nothing** — a create/import that fails validation mid-
  transaction leaves no rows and no events: TestDependencyValidation,
  TestImportAtomicity.

- **Losing a lease changes no status** — the sweep, ReleaseAll and Reclaim only
  delete leases (and log): TestExpireStaleLeavesStatusAlone,
  TestReleaseAllForCrashedHolder, TestReclaimMatchesHolderKind.
- **A token is the only proof of possession** — renew never re-takes a lost lease, and
  writes and release need the token: TestRenew, TestReleaseRequiresToken,
  TestWritesToLeasedTaskNeedTheToken, TestClaimHolderPrefixRule.
- **Exactly one claimant wins** — racing claims produce one lease and clean
  LeaseHeldError losses: TestClaimContention (under -race).
- **Pipeline run reconstruction never drops an unterminated run** — a
  `pipeline.started` with no closing event yet still comes back from
  `GET /metrics/pipelines`, with `outcome: "running"` and no `ended_at`, rather than
  being silently excluded: `internal/store/metrics_test.go`
  (TestPipelineRunsUnterminatedStaysRunning). Cancelled/failed runs report
  `tasks_done/blocked/skipped = 0` — that data isn't in those terminal events'
  payloads; this is a documented limitation, not a bug to route around.
- **Never-used capabilities are zero-filled, not omitted** — `GET
  /metrics/capabilities` lists every registered capability, so ones with no
  `capability.invoked` events are visible as removal candidates instead of
  disappearing from the view: `pkg/dataclient/metrics_test.go`
  (TestMetricsCapabilityUsage).
- **DPA transitions never lose the rest of the retro.** Accept/reject/edit each
  read-modify-write the whole `Retro` row inside one `WithTx`, so a DPA mutation can never
  partially apply or clobber sibling DPAs: `internal/store/retros_test.go`
  (TestDPATransitions, TestDPANotFound).
