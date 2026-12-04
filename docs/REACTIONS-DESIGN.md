# Router reactions — design (agreed 2026-12-04)

Scope: the four Router watchers that turn events into effects — link digests,
link signals, folder-change notices, task synthesis. The event log, the Data
Service's `/events` semantics and every other consumer stay as they are.

## Problem

Each watcher reacts to an event *having happened*, and every Router start
reads the whole log again (`consumeForever` starts at `since = 0`,
`services/router/internal/digestwatch/watcher.go`,
`services/router/internal/synthwatch/watcher.go`). So every effect fires
again on every boot, whatever has happened since.

Measured on the live database (Router starts on 2026-12-03 20:48 and 20:51
UTC):

| Per Router start | Count | Effect |
|---|---|---|
| `session.turn_ended` replayed | 3,657 | every turn ever, oldest first |
| session title jobs | 3,657 | cheap no-ops, but 3,657 of them |
| digest jobs | 112 | one per session, covering its **whole** history ("Over 218 prior turns…") |
| digest rows written | 15 | one per reading link, including ones Drew had **discarded** |
| signal jobs | 2 | the 2026-11-25 crash of "Mads mobile app", replayed |
| leader wakes | 1 | `ses_71729a99` woken for a full turn: 12-01 ×2, 12-03 ×2, 12-04 ×1 |

Two user-facing failures follow:

- **Zombie digests.** Discard marks a row. The replay writes a new row from
  the same turns, so a discarded digest comes back after the next restart.
  Drew discarded 9 on 12-03 17:49; the 20:51 start rewrote them as 586, 592
  and 598. Nothing could de-duplicate them: `from_turn` and `to_turn` are 0
  on every row.
- **Wakes for things that are no longer true.** A crash nine days old, whose
  session has restarted many times since, wakes its leader on every Router
  start, and that wake also flushes the stale mailbox into the leader's
  context.

## The rule (agreed with Drew)

> A digest or signal is owed once. Once it is delivered or discarded, it is
> no longer relevant. The event that caused it is still valid, but it must
> never cause it again.

## Pattern: level-triggered reactions

Today the reactions are **edge-triggered**: "an event arrived, so act". The
fix makes them **level-triggered**: an event is only a hint to check
whether anything is owed. What happens is decided from current state.

```
OLD   event ─────────────────────────────► effect
      (replay = the effect again; discard and recovery are ignored)

NEW   event ──► hint ──► reconcile(reactor, key)
      boot ────────────► │  owed = events past this reader's marker
      reconnect ───────► │         that are still true
                         ├─ nothing owed ──► move the marker, do nothing
                         └─ owed ──────────► create the effect and move the marker,
                                             in one step
```

Mads already works this way elsewhere: `gitstate` (an event means
"recompute"), the pipeline engine ("the stream is an optimization —
rescans and the poll fallback keep the run correct"), `FollowGrants`
(starts at the head), the UI event bus (snapshot plus live updates since
2026-11-21), and the stranded-delegates boot sweep. These four watchers are
the holdouts.

## Decisions (agreed 2026-12-03)

1. **One design for all four reactions.** A shared reconcile helper, not
   four bespoke fixes.
2. **Per-reader markers, moved at creation (option A).** Each reader has a
   "handled through" event seq. The marker moves when a digest or signal is
   *created*, not when it is delivered or discarded. Delivering or
   discarding just removes the row, so any digest can be discarded in any
   order and is never proposed again. The held-updates UI and discard API
   are unchanged.
3. **A crash that has recovered is owed nothing.** A crash is owed only if
   the session hasn't started since.
4. **The handler classifies failures.**
   - *Permanent* (no Fast Model configured, unusable output, a rejected reply): the
     owed events are consumed. The marker moves, nothing is delivered, and the
     work is never expected again. This replaces today's truncated-verbatim
     fallback for an unconfigured backend. Short turns that never needed the
     model are still delivered verbatim.
   - *Temporary* (a 429 `provider.RateLimitError`, a network error, a 5xx, a
     timeout, a Data Service error): the marker stays where it is, and the
     events stay owed for a later retry.
   - *A Fast Model 4xx other than 429 and 408* (agreed 2026-12-04; 408 is a
     timeout, so temporary), e.g. a 401 bad
     key or a 400 for a prompt past the context length, is permanent: the
     same call fails the same way every time.
   - *Retry budget* (agreed 2026-12-04): once a (reactor, key) has had at
     least 6 consecutive temporary failures and at least 15 minutes have
     passed since the first of them, its next temporary failure consumes
     the owed events (the marker moves to the last owed seq, nothing is
     delivered), logged loudly. Any success or consume resets the count.
     The same for every reaction.
5. **Digest size cap (agreed 2026-12-04).** A digest covers at most the 20
   most recent owed turns; older owed turns are consumed. This bounds catch-up
   after a long temporary outage.
6. **Combined signal notices (agreed 2026-12-04).** All owed signals for one
   link in one reconcile go out as one notice: at most one wake.

## Design

### Markers

New table (migration 0039):

```sql
CREATE TABLE reactor_cursors (
  reactor     TEXT NOT NULL,   -- digest | signal | folder_notice | synthesis
  key         TEXT NOT NULL,   -- link id (digest, signal) or session id
  through_seq INTEGER NOT NULL,
  updated_at  TEXT NOT NULL,
  PRIMARY KEY (reactor, key)
);
```

- **Seeding.** The migration inserts a marker at `MAX(events.seq)` for every
  existing link (`digest`, `signal`) and session (`folder_notice`,
  `synthesis`). Nothing in history is owed after the upgrade. Existing held
  and mailbox rows are left alone.
- **New links and sessions** get their markers at the head in the same
  transaction that creates them. This matches today's behaviour: a new link
  only hears about future turns.
- **Moving a marker** is compare-and-set: `advance(reactor, key, expect, to)`
  fails if the marker isn't at `expect`. For digests, the row insert and the
  marker move are one Data Service call
  (`POST /links/{id}/digests` with `expect_through` and `through`), so a
  digest is never written without its marker moving, and vice versa.
- **Source anchors.** `link_digests` gains `from_seq` and `to_seq`: the
  `turn_ended` events a digest covers. The existing `from_turn` and
  `to_turn` stay as display turn numbers.
- **A missing marker** shouldn't happen. If it does, it is created at the head
  and logged, rather than treated as 0.

### The reconcile helper (`services/router/internal/reaction`)

One small package that the four reactions plug into:

```go
type Reactor interface {
    Name() string                                  // "digest", "signal", ...
    Types() []contracts.EventType                  // its trigger events
    Keys(ctx, env) []string                        // which readers an event concerns
    Reconcile(ctx, key string, owed []contracts.Envelope) Outcome
}
// Outcome: Consumed{through} | Retry{after}
```

- **Triggers.**
  - *Live:* subscribe from the head (`EventsHead`, as `FollowGrants` does);
    each event schedules `reconcile(reactor, key)` after the reactor's
    debounce (digests `DigestDebounceMS`, synthesis
    `SynthesisDebounceMS`, signals and notices immediately).
  - *Boot:* subscribe first, then sweep every key, so nothing falls between
    the sweep and the stream.
  - *Reconnect:* the same sweep.
  - *Retry:* a timer after a `Retry` outcome, honouring `RetryAfter`;
    otherwise 30 s doubling to 10 min. The next live trigger also retries.
    The retry budget (decision 4) bounds how long events stay owed.
- **Owed events** are read from the log: `Events(since = marker, subject,
  types)`, paged at the 500-row batch limit.
- **One run per key.** At most one reconcile runs per (reactor, key). A
  trigger that arrives mid-run sets a rerun flag. The compare-and-set is the
  backstop if two Routers ever overlap.
- A sweep where nothing is owed costs one indexed read per key (dozens of
  links), not 3,657 jobs.

### Digests (key: link)

- **Readers:** read links that aren't self-links. `manual_only` links have
  nothing pushed, but their marker still moves, so switching cadence later
  doesn't dump history on them.
- **Owed:** the subject's `session.turn_ended` events past the marker.
  `digest_only` turns (a monitor's own forced turns) are consumed silently,
  as they are excluded today.
- **Batching:** links on the same subject with the same marker share one
  Fast Model call. In practice that's all of them.
- **Result:**
  - *awake per_turn leader:* write the row and move the marker, then inject;
    if the inject fails, the row stays as a held update instead of being lost;
  - *sleeping per_turn leader:* a held row, as today;
  - *on_signal:* a mailbox row, as today.
- **Failures** follow decision 4.

### Signals (key: link)

Owed: the subject's signal events past the marker that are **still true**:

| Signal | Still true when |
|---|---|
| `session.crashed` | the subject hasn't started since (no `session.provisioning` `agent_starting` after it) |
| `session.permission_requested` | no `session.permission_resolved` with the same `request_id` after it |
| `task.status_changed` → done, blocked, wont_do or needs_review | the task still exists and its status is still that |

- Signals that are no longer true are consumed silently.
- All owed signals for one link in one reconcile go out as **one** notice:
  at most one wake, which wakes if any of the signals wakes. Today there is
  one wake per signal.
- The marker moves once the notice is delivered or held.
- If both the wake and the hold fail (`pushFailed`), it's a `Retry`.
- Implicit hand-raiser links behave as today: task terminals only.

### Folder-change notices (key: session)

- **Owed:** `merge.completed` with `waited_out` (and not `land`), past the
  marker, whose session is **live and hasn't restarted since the merge**.
  The agent that was working when the merge landed is the only one the
  notice is for.
- **Otherwise** the notice is consumed. Today a notice for a session that
  isn't running is already dropped; a replay just sends it to a later run
  instead.

### Synthesis (key: session)

- **Owed:** substantive `turn_ended` events past the marker.
- **No backend configured** is permanent: the events are consumed, which
  replaces today's "stay dormant, and replay everything on the first boot
  that has a backend".
- **Write order:** the proposals are written before the marker moves. A
  Router crash between the two can produce one duplicate proposal batch.
  That is accepted, and noted as the one known at-least-once gap.

### Not changing

- `/events` semantics (`since = 0` still means "from the start"), the UI
  bus, `gitstate`, `FollowGrants`, mesh, the pipeline engine.
- The session title job. It is already level-triggered (a no-op once a
  session is named); it simply stops being fed 3,657 replayed events when
  the turn watcher subscribes from the head.
- The held-updates UI, Discard and Restore, and mailbox caps.

### Version skew

- **New Router, old Data Service** (no `reactor_cursors`): the reactions stay
  off and the Router logs it loudly, matching the event bus's "skew fails
  loudly" decision. It never falls back to replaying.
- **Old Router, new Data Service:** behaves as today.

## Cost per Router start

| | Now | After |
|---|---|---|
| events re-read | 3,657 turn_ended + every signal | 0 (sweep: one read per key) |
| title jobs | 3,657 | 0 |
| Fast Model calls | up to 112 | 0, unless a turn was really missed |
| digest rows | ~15 (zombies) | 0 |
| leader wakes | 1+ (stale crash) | 0 |

### Measured (2026-12-04, a copy of the live database)

558,119 events, 18 links, 89 sessions; the same copy for both. Per Router
start, in-process, with fake agents, Fast Model and waker (overview with
charts: `docs/reactions-owed-once.html`).

| Per Router start | main | this branch |
|---|---|---|
| title jobs | 3,677 | 0 |
| digest jobs | 111 | 0 |
| Fast Model digest calls | 15 | 0 |
| new digest rows | 15 | 0 |
| leader wakes | 1 (`ses_71729a99`, the 2026-11-25 crash) | 0 |
| events appended | 11,370 | 0 |
| Data Service requests | 18,686 | 472 |
| boot until quiet | 3.1–3.4 s | 21–33 ms |

Migration 0039 on that copy: 1.3 ms up, 2.9 ms down; existing digest rows
unchanged.

## Tests

- A Router restart on a seeded log produces zero digest, signal, notice,
  synthesis and title jobs.
- A digest discarded, then a Router restart: it is not proposed again. The
  same holds for discarding several digests in any order, and for Restore
  followed by a restart.
- The 2026-11-25 shape: a crash followed by a session start is not owed.
  A crash with no start since is owed exactly once.
- A permission request that has been resolved is not owed. A task that is
  no longer blocked is not owed.
- Failures: unconfigured, unusable or rejected output moves the marker with
  nothing delivered, and so does an endpoint's 4xx other than 429 and 408.
  A 429 or 408 leaves the marker in place and retries after `RetryAfter`. A network
  error retries. The retry budget consumes only with both its count and
  its span, once, at the last owed seq; a success resets it.
- A turn that ends while the Router is down is digested once on boot.
- Two reconciles racing on one link produce exactly one row.
- Migration seeding: after upgrade, no history is owed, and existing held
  rows are untouched.
- Skew: a new Router against an old Data Service logs, and runs no
  reactions.

## As built (increment 2: the helper and digests, 2026-12-04)

Points the design left open, as built:

- **Reactor interface.** Beyond the sketch: `Debounce(ctx)` (read per
  trigger, so a Settings change applies to the next one), `Subject(ctx,
  key)` (the session whose events a key reads; `""` = reads nothing, e.g. a
  self-link), and `Keys` also returns an error (a failed lookup schedules a
  sweep of that reactor 30 s later, so the trigger isn't lost).
  `Reconcile` gets `Owed{Marker, Events}`; the outcome is
  `Consumed{Through, Moved}` (Moved: the reactor's own write already moved
  the marker, or another reconcile won it) or `Retry{After, Err}`.
- **Version probe.** `GET /reactor-cursors/{reactor}` (new) lists one
  reactor's markers: the sweep's keys, and the skew check. An older Data
  Service 404s the route itself, which `dataclient` reports as
  `ErrReactorsUnsupported`; a deleted link stays a plain `ErrNotFound` from
  the per-key routes. Under skew the Engine still subscribes, and probes
  again on every reconnect, so the Data Service's upgrade (a restart)
  turns reactions on without a Router restart.
- **Reconnect** resubscribes from the new head, not the last seq seen: the
  sweep covers the gap. A sweep runs up to 4 keys at once; a key with
  nothing owed costs three small reads (link, marker, events).
- **Digest keys** are every link on the subject except self-links, not
  only read links: links without the read grant consume like
  `manual_only`, so granting read later doesn't dump history either. With
  the `linked_sessions` flag off, owed turns are consumed.
- **Shared Fast Model call** is keyed by the turns digested (first and
  last seq), not the marker: links made at different times have different
  markers but owe the same turns. A result is reused for 2 minutes.
- **Awake leader.** The row is written held, injected, then removed by id
  (`DELETE /link-digests/{id}`, new). Two known duplicates: a send that
  drains held updates between the write and the inject delivers it with
  the send too; a failed removal after a landed inject replays the row at
  the leader's next start (logged). The removal runs detached from the
  reconcile's cancel and deadline (5 s of its own), so a shutdown just
  after the inject doesn't leave the row to be replayed.
- **Unclassified Fast Model errors** are temporary: retried, at most
  every 10 minutes, within the retry budget (increment 4 made a non-429
  4xx from an endpoint permanent).
- **No job events for digests.** A reconcile runs synchronously in the
  Engine (bounded at 2 minutes, a panic is a Retry), not as a spawned job,
  so there are no `job.queued` / `job.completed` events of kind `digest`.
- **Title watcher** follows from the head at boot; after a dropped stream it
  resumes from the last seq it saw (a catch-up, not a replay).

## As built (increment 3: signals, folder notices, synthesis, 2026-12-04)

All four reactions now run on the one Engine (`job.Reactors`, wired in
`services/router/main.go`). `digestwatch.SignalWatcher`,
`digestwatch.MergeWatcher` and the whole `synthwatch` package are gone,
with the `signal`, `folder_notice` and `synthesis` job kinds: like digests,
these reconciles run synchronously in the Engine, so they append no
`job.*` events. What is left of `digestwatch` is the title watcher, which
follows from the head. `consumeForever` no longer has a from-the-start
mode, and a scan test (`services/router/stream_guard_test.go`) fails on any
Router subscription to the log that isn't a listed follower, or that
passes a literal 0.

Points the design left open, as built:

- **The start marker** is `session.provisioning` with step
  `agent_starting`: the session runner appends it once the harness has
  started (`services/session/internal/runner/runner.go`), so a start that
  fails earlier doesn't count as a recovery. Signals and folder notices
  share one helper for it.
- **Still-true checks cost**, per reconcile and only when that kind of
  signal is owed: one paged read of the subject's `session.provisioning`
  past the earliest owed crash or permission request; one paged read of
  `session.permission_resolved` past the earliest owed request; one task
  read per distinct task with an owed terminal. A permission request is
  resolved by its `session.permission_resolved`, or by a later start (the
  run that asked is gone, so no answer will come). A permission event
  without a `request_id` (older rows) counts as unresolved until a start.
- **A task with several owed terminals** is told once, for its latest one,
  and only if the task's status still matches it (blocked, unblocked,
  blocked again is one notice).
- **The combined notice** is the signals' lines in log order, separated by
  blank lines. A single signal reads exactly as before. The NOOP offer
  closes it only if every included signal would offer it on that link.
- **Unheard task terminals.** A terminal no link would hear is logged from
  the live trigger's key lookup (there is no reconcile without a reader); a
  reader whose push was held without the wake it needed, or failed, is
  logged from its reconcile, per link rather than "none of N reachable".
- **Signal keys** are every link on the subject, the implicit hand-raiser
  included. Links that receive nothing (no read grant, `manual_only`, the
  `linked_sessions` flag off) consume.
- **Folder notices** stay one message per merge. If a later one of several
  fails to deliver, the marker is moved past the ones delivered (a
  compare-and-set by the reactor itself) before the Retry, so a retry
  doesn't repeat them. A merge with no files is not a notice.
- **Synthesis keys** only on substantive turns, so an ordinary turn neither
  triggers a reconcile nor restarts a pending debounce; it is consumed by
  the next one. **Synthesis runs only with a Fast Model endpoint** (a
  resolved `BaseURL`), as `synthwatch` did: "no endpoint" is not "no
  backend", since provider mode runs `claude -p` (or similar) for titles
  and digests, and synthesis would spend tokens on every substantive turn.
  Without an endpoint the owed turns are consumed with no call, so an
  endpoint configured later doesn't synthesize them; a failed config read
  is a Retry. With an endpoint that the dynamic Fast Model still reports as
  `ErrBackendUnconfigured`, the shared classifier (`fastModelRetry`, also
  the digest's) treats it as permanent.
- **A proposal write that fails** after some proposals of the batch landed
  consumes rather than retries (logged), so a retry can't duplicate them;
  a failure before any landed is a Retry. The crash gap stays the only
  known duplicate.
- **The marker move after an effect** (the Engine's compare-and-set for a
  `Consumed` the reactor didn't move itself) runs detached from the
  reconcile's cancel and deadline, 5 s per attempt, up to 3 attempts over
  a Data Service blip, so a shutdown or blip just after a delivery doesn't
  make the next reconcile repeat it (re-wake, duplicate proposals).
  `ErrCursorMoved` still means another run won. If all attempts fail it
  is logged loudly (`MARKER NOT MOVED`) and the outcome is a Retry.
- **Retry waits hold.** A trigger that arrived mid-run doesn't rerun at
  once after a `Retry`: it waits for the retry (the `After`, or the
  backoff). Inside a `Retry`'s `After` (a 429's `RetryAfter`) a live
  trigger waits it out too; after a backoff-only `Retry` a live trigger
  still retries early. Slot timers are numbered, so one that fired just
  as a newer trigger replaced it is dropped rather than cancelling its
  successor's debounce.
- **Fallback sweeps** after failed key lookups: at most one is pending
  per reactor (a burst of failures is one sweep 30 s later, not one per
  event), and Run's end stops it with the slot timers.
- **No synthesis cap.** Decision 5 caps digests only. The synthesis prompt
  is already bounded by `BuildSynthesisPrompt`'s own size cap, so a long
  outage can't make one call unbounded.
- **Sweep cost.** Folder notices and synthesis are keyed by session, so a
  boot sweep visits every session twice (two small reads each: the marker
  and the owed events), next to one visit per link for digests and
  signals. That is hundreds of indexed reads at boot, run four at a time,
  and no effects.

## As built (increment 4: the retry budget, 2026-12-04)

- **Typed endpoint status.** `fastmodel`'s OpenAI-compatible backend
  returns a `*fastmodel.StatusError{BaseURL, Status, Body}` for a non-200,
  non-429 reply (a 429 is still a `provider.RateLimitError`). Its message
  reads exactly as the old `fmt.Errorf` did, so other callers and logs are
  unchanged. `fastModelRetry` (digests and synthesis) treats a
  `StatusError` with a 4xx other than 429 and 408 as permanent; a 408
  (a timeout, decision 4) and a 5xx stay temporary.
- **Provider mode** (`claude -p` and the other CLIs' one-shots) has no
  typed status: a failure there is an exit error with the CLI's text,
  which differs per provider. Only its rate limit is typed (already a
  `RateLimitError`); everything else stays temporary and is bounded by the
  retry budget rather than classified by parsing text.
- **The budget lives in the Engine's slot** for (reactor, key): the count
  of consecutive `Retry` outcomes and when the first came, read from the
  Engine's clock (`SetClock`, for tests). A Router restart resets it, so
  an outage spanning restarts retries for at least another 15 minutes
  after each one; accepted. A slot is dropped once nothing is pending for
  it, which is after a success or a consume, so it never outlives its
  failures.
- **What counts.** Every `Retry` counts, whatever the cause and whatever
  triggered the reconcile (a backoff timer, a live trigger retrying early,
  a sweep), a 429's included. A `Retry` before the owed events were read
  (the Data Service failing the subject, marker or events read) counts but
  can't consume: there is no known last owed seq. The next failure that
  did read them consumes.
- **The consume** reads the marker and moves it from where it is now to
  the last owed seq, compare-and-set, with the same detached retries as a
  marker move after an effect. So a reactor that moved the marker past
  part of its work before its `Retry` (folder notices) has only the rest
  consumed. A marker already there, moved by another run, or a key that is
  gone is nothing to do. If the move fails the outcome stays a `Retry`
  (logged) and the next failure tries again. The log line names reactor,
  key, failure count, first-failure time, the seq consumed through and
  the last error, and says `RETRY BUDGET SPENT`.
