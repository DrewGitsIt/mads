# Footprint — what agents left on this machine (design, 2026-11-09)

Drew + Claude. **Status: v1 built on branch `footprint` (interactive Storage
and History views). Redesign agreed 2026-12-15: passive cleanup — see
[Passive cleanup](#passive-cleanup-agreed-2026-12-15), which supersedes the
v1 decisions it names. Its mockups are pending Drew's requirements review.**
v1 mockups:
`docs/mockups/footprint-visual.html` (V1 Blocks → the **Storage** view) and
`docs/mockups/footprint-ancestry.html` (learnanywhere Sequence diagram → the
**History** view). `footprint-options.html` is round 1, superseded.

## Why

mads runs many agent sessions at once, plus asynchronous pipelines, and every
harness spins up its own worktrees. Nothing answers, across repos:

1. **Where do I have changes?** (repos, folders, branches)
2. **What's in main?** (the repo's central branch)
3. **What can I safely clean up?** (folders, branches, in-repo test output)

On Drew's machine (2026-11-09): 9 repos, 143 branches, 68 extra worktrees,
~21 GB reclaimable. `git branch --merged` / `git cherry` called almost
everything unmerged.

> **Correction (2026-12-15).** This doc and the v1 mockups said mads' `main`
> "was rewritten on 2026-10-22". It wasn't: the clone was **shallow** that day
> (`scripts/check-migrations.sh` ran `git fetch --depth=1`, fixed in
> 7ff7c591), so `main` looked like a single root commit and old branches
> seemed to share no history with it. `origin/main` has its full history back
> to 2026-07-12. Ancestry-only checks still fail here for a real reason —
> mads merges are squash-heavy (the 2026-11-25 audit) — so the content checks
> stay. The scan now treats a shallow repo as unreliable instead of inferring
> a rewrite (see the verdict ladder changes below).

mads today knows a session's own worktree (`pkg/sessionwt`) and nothing
else: no worktree registry, no cross-session view, ancestry-only merge checks
(`docs/SESSION-WORKTREES-DESIGN.md` accepted "Disk: no parking or
reclaiming. Revisit if it bites." It bites.)

## Decisions (agreed)

- **One surface, "Footprint"**, a new icon-rail item. Two views of the same
  data: **Storage** (Blocks treemap, default) and **History** (per-repo
  family tree). Shared header: one number (bytes safe to clean up), one
  meter (safe / look first / keep by disk), legend.
- **Inventory = everything in the repos**, labelled by owner: a mads session,
  a pipeline task, a harness subagent (Claude Code `.claude/worktrees/*`,
  Hermes `.worktrees/subagent-*`, traced to its session through delegate
  records), something mads didn't make, or a branch with no folder.
- **Which repos**: every repo in a registered workspace, plus the git root of
  every session's `dir`/`cwd`/`worktree_dir` and every delegate's
  `worktree_path`, resolved to the primary checkout via
  `--git-common-dir`, de-duplicated.
- **"main" = the repo's central branch**: `refs/remotes/origin/HEAD`
  (typically `origin/main`). No `origin/HEAD` but a remote → local `main`,
  else `master` ("guessed"). No remote → local `main` ("local only"). The
  local counterpart of the central branch is **never** an item and never
  offered for cleanup.
- **Artifacts** = logs and test output *inside the repo's folders* only
  (ignored paths matching `test-results/`, `playwright-report/`,
  `blob-report/`, `coverage/`, `*.log`, `*.trace.zip`). Never `/tmp`.
- **Rebuildables** = ignored `node_modules/`, `build/`, `dist/`, `.next/`,
  `target/`, `.gradle/` dirs in a worktree folder. "Clear rebuildables" is
  offered for folders you keep (never for a repo's main checkout).
- **Cleanup is in scope; every delete asks** (existing precedent). Before a
  branch is deleted its tip is saved as
  `refs/mads/archive/<YYYY-MM-DD>/<branch>`; archives are **kept 30 days**,
  then swept. Restorable from the archive list.
- **Unrelated histories are supported but rare**: branches with no merge base
  with central (an orphan branch, a real rewrite) hang off a "before" trunk in
  History. *Corrected 2026-12-15:* the case that motivated this was a shallow
  clone, not a rewrite; a shallow repo is now reported, not drawn as one.
- **Fetch on open**: measured 0.9 s warm / 3.1 s with new data for 7 repos in
  parallel. The page shows the last snapshot instantly, fetches, rescans,
  and updates via the `footprint.updated` event. Verdicts are cached by
  `(branch tip, central tip)`; disk sizes refresh in the background.
- **History view**: default axis **Sequence** (events evenly spaced), toggle
  **Time**. Compare **two** branches by clicking two tips.
- A branch kept only by a branch that itself needs a look **needs a look too**
  (follow the chain).

## Passive cleanup (agreed 2026-12-15)

Drew + the "Audit unpushed branches" session, folded in by the Footprint
session. **Supersedes** v1's "every delete asks", the Storage view as the
default, and "Look first = probably replaced". Everything else in v1 (scan,
contract, verdict ladder, kept_by, History) stays and is built on.

### Why

On 2026-11-25 Drew and Claude audited mads' branches by hand: 134 branches,
66 worktrees. 90 branches already in main were dropped (74 by ancestry, 16
patch-equal; tips saved in `~/repo/.mads-branch-drop-2026-11-25.txt`), and
the rest were triaged. Almost all of it was mechanical. So mads should clean
up after its agents **by itself, wherever that can be undone**, and Footprint
stops being a dashboard you visit and becomes **where mads explains what it
did** and asks about the rest.

### The bag

**Internal term only.** A **bag** is one piece of work, possibly several
stacked branches. v1's `kept_by` chains already form them: a bag is a branch
that keeps others (the end of their chains) plus every branch whose chain
ends at it; a branch in no chain is a bag of one. (The synth stack — 16
branches — is one bag, `synth-stream`.) **The UI never says "bag"**: it says
**work**, named by what it does and grouped under the session that made it —
"Sign in from any device, from *Remote mads access research*" (Drew,
2026-12-20).

On screen a piece of work is never described by file names. Its **name** is
the behavior a user would notice ("Sign in from any device"). What you'd
**lose** is carried by the card's answer and evidence line, and what you'd
**gain** by its size in the meta line (see UI).

The **name** is written by FastModel from: the owning session's name or the
delegate's description (context only: names are group-level — "Remote mads
access research" owns 9 worktrees), the bag's commit subjects and its
diffstat; `pkg/sessionsummary` optionally. Cached by the bag's member tips,
so it's written once per bag state.

### Tiers

| tier | which bags | what mads does | told | undo |
|---|---|---|---|---|
| **T1** | rebuildable dirs (`node_modules/`, `build/`, …) in worktree folders **idle 7 days** (no writes, no live folder; A2, B-live) | clears them | silent | none needed (rebuilt on next install/build) |
| **T2** | every branch **in main** (ancestor, landed, patch-id, whole-branch squash, merge adds nothing), folders clean, **no live folder** (B-live), **past the age guard** | archives each tip, removes folders and branches | a receipt in *Cleaned up* | 30 days (archive restore) |
| **T3** | conflicts with main, or no clear verdict | a FastModel job checks by **content** and writes **one card per bag** with one narrow question; **at most 10 bags per sweep, oldest-idle first** (A6) | *Needs you*; Drew answers each card | approved drops act like T2 (archived, 30-day undo) |
| **T4** | uncommitted work, or unshipped work that merges cleanly | **never automatic, never archived** ("no attic") | a *Needs you* card only when it's **forgotten** (below); otherwise reachable from Storage/History | Keep; Clean up discards uncommitted changes, unrecoverably |

**Ask the session** (on any card whose work isn't in main) is a nudge to the
owning session to ship or drop the work. It always needs Drew's approval. The
owner is never live (live work is off limits), so this **wakes a sleeping
session**, and the button says so. Work whose owner was **deleted** can't be
nudged: its card has no Ask the session (A3).

A conflict now means **unknown — ask the T3 job**, not "probably replaced"
(v1's "Look first" wording goes).

### Scope and ownership

- Only what mads **created or can trace**. Untraced items are
  **suggestions only** (shown, never acted on).
- **Liveness is judged per folder, not per session** (Drew, 2026-12-20,
  "B-live"). A folder is **live** when its owning session is live **and**
  the folder was written in the last **7 days** (touch ledger or file
  mtimes), **or** any process has its working directory inside it, **or** it
  is the session's own `dir`/`cwd`/`worktree_dir`. Live folders are off
  limits. A live session's *other* folders are not: finished work there is
  cleaned up like anyone's (T1, T2: archived, with Undo), and mads
  **queues** the session a one-line note ("I cleaned up `mads-peer-lanes`;
  that work is in main"). The note never wakes the session or starts a turn
  (see *Notes from cleanup* below). Why: "live = off limits" exists so mads never pulls a folder out
  from under an agent using it, but a session that never sleeps would
  otherwise never be cleaned up after. *Remote mads access research* has run
  since Nov 13 across ~38 worktrees; 4 of its folders (2.4 GB) hold work in
  main since Nov 26–Dec 4 and were last written then.
- **Cards keep the session-wide rule**: forgotten-work cards never show work
  owned by a live session (so the mobile session's work stays out of Needs
  you while it runs). B-live covers only the automatic, undoable tiers.
- Owner resolution, in order: v1's hints (session dir/worktree, task path,
  delegate worktree) → the **`file_changes` touch ledger**: the folder's
  dominant `session_id` → untraced. Checked against the 12-15 scan: the
  ledger resolves 15 of the 16 unowned sibling folders; only `mads-bgreveal`
  has no rows. Nothing is stamped when work starts.
  - **Deleted sessions keep their ledger rows** (A3). Today
    `file_changes.session_id` is `NOT NULL … ON DELETE CASCADE`
    (`migrations/0007_sessions.up.sql`; foreign keys are enforced,
    `store.go:27`), so a deleted session's rows vanish and its leftovers,
    passive cleanup's main target, would become permanent suggestions. Change
    it to a nullable `session_id … ON DELETE SET NULL` plus a retained
    `session_name`. SQLite can't alter a foreign key in place, so this is a
    table-rebuild migration.
  - *Verified safe for existing reads* (2026-12-20): every query over
    `file_changes` skips rows with a NULL `session_id`. The Changes tab's
    `FileChanges` uses `WHERE session_id = ?` (`sessions.go:782`);
    `PathTouchers` inner-joins `sessions` (`:827`); `claimedByOthers` uses
    `session_id != ?` (`:758`), which is never true for NULL in SQL.

### Triggers

When work ends, plus a periodic sweep:

- a delegate finishes — `contracts.Delegate.State` / `EndedAt`, announced as
  `session.delegate_changed`;
- a session lands — `merge.completed`; or is deleted — `session.deleted`;
- a periodic sweep over every repo.

`pkg/repostate` (on main since 2026-11-15) already watches each repo's ref files
and announces settled changes; the sweep can key off it instead of polling.

#### Automation as built (P11)

Behind `feature_flags.footprint_auto_cleanup`, **on by default since
2026-12-23** (P12 validation passed; Settings > Experimental > Footprint
auto-cleanup turns it off). It is read from the Data Service's config before
every run and every piece of work; off, a run only logs what it would do. Triggers coalesce through one scheduler
(2-minute debounce from the first trigger of a burst; a trigger during a run
queues exactly one more): a delegate leaving `running`, `merge.completed`,
`session.deleted`, a sweep 10 minutes after boot and every 6 hours. Each run
scans (no fetch), then, per t2/t1 bag (at most 20 per run, t2 first, oldest
idle first), under the cleanup lock: rescans the repo, rebuilds the plan,
and acts only if the bag has the same tier, members and tips. The request is
always `remove` / `clear_rebuildables` over the bag's own members, never
`confirm_review` or `discard_uncommitted`; folders mads didn't make are left
alone. `ExecOptions.FolderLiveness` makes Execute judge liveness per folder
(a running owner alone no longer refuses). Each cleaned bag gets a row in
`footprint_receipts` (`found_in_main_at` is the commit time of the first
commit on the central first-parent line that contains the root tip; unknown
for squash or patch-equal landings). Undo (`POST /footprint/receipts/undo`)
restores every archived tip or none, and refuses an expired, already undone,
or name-colliding receipt. A removed bag of a live owner queues one note per
session per run.

### Verdict ladder changes

1. **Whole-branch squash rung** (after `patch_id`): the patch-id of
   `git diff <merge-base>..<tip>` compared with the patch-ids of single
   commits on central since the merge base. Central's per-commit patch-ids
   are immutable, so they're cached by SHA. Proven needed: `mesh-a8`
   (119 commits) is squash `170619e4` on `origin/main`; the per-commit rung
   reported "116 of 116 no match", so it — and `mesh-auth-b3-ui`,
   `mesh-auth-b3`, `mesh-mode` through `kept_by` — came out diverged.
   (Found by running worktrunk v0.85.1 beside `mads footprint`, read-only.)
2. **Minimum-age guard** (worktrunk's default: 1 day). A branch fresh off
   main looks merged. Measure: time since the branch **last moved** (newest
   reflog entry of `refs/heads/<b>`), falling back to the worktree's admin
   dir mtime, then the tip's commit time (A1). A rebase an hour ago puts it
   back inside the guard. T2 never acts inside the guard.
3. **Conflict = unknown** → T3, not review/"probably replaced".
4. **Shallow guard.** A repo with `.git/shallow` gets a note and its items no
   verdict beyond `ancestor`; nothing in it is tiered T2/T3 until it's
   unshallowed. Footprint **tells the user and offers a one-click
   unshallow**, never automatically (A8).

### UI (revised after Drew's review, 2026-12-20)

The overview has **two sections**: **Needs you**, then **Cleaned up**.
(Watching is gone. It mostly duplicated the session rail: live-session work,
work Drew chose to leave alone, Footprint itself. Its one useful job,
surfacing forgotten work, moved into Needs you as a question.) Everything
else stays out of the overview and is reachable from **Storage** and
**History**, which are also where manual cleanup happens: drilling into a
card (Q5). Footprint offers **no merge, push or land** actions.

**One question, one answer.** Every card asks one question and answers it in
the same words, in one style, with no unasked answers: no recommendation
element, no confidence pill.

| card | question | answer line | buttons (primary first) |
|---|---|---|---|
| **T3: conflicts with main** | "Is *work* already in main?" | **Yes / Mostly / Partly / No**, confidence carried by the wording, plus one line of evidence ("main's synthesis view asks one question per card; this stack is an earlier draft of it") | Yes, Mostly → **Clean up** primary · Partly, No → **Keep** primary |
| **Forgotten work** | "Is *work* still going?" | "Not in main, untouched 24 days. *Session* is asleep." | **Keep** primary |
| **Untraced work** | "Nobody claims *work*. Is it still needed?" | "Not in main, untouched 25 days. No session made it." | **Keep** primary |

**Every card has the same three buttons**, in fixed slots: **Clean up ·
Keep · Ask the session**. The answer only decides which one is primary.
When Ask the session can't work it stays in its slot, **disabled, with the
reason under it**: "No session made this" (untraced), "Session was deleted",
"Its conversation expired Nov 17" (see *Can the session still resume?*).
On Yes and Mostly cards, Ask means "is anything here still needed before I
clean it up?". (Drew, 2026-12-20: leaving the button out looked odd.)

- **Meta line** on every card: branch count · owning session · untouched N
  days · size. When the folder has uncommitted changes the meta line says so,
  and that Clean up **discards them** (they're never archived: no attic).
- **What a card's Clean up does** (`POST /footprint/cleanup`, mode remove, no
  extra confirmation: the card is the decision). It sends `confirm_review`,
  which for a card also covers the "look first" reasons a work that isn't in
  main carries (`unlanded`, `diverged`, `kept_by_review`): the user has just
  been asked whether the work is still needed, and every tip is archived with
  30-day Undo. Reasons that are about the folder right now are never covered:
  a live session or process, a lock, the checkout and central branch, a tip
  that moved since the scan, another repo or worktree inside the folder, the
  24-hour age guard and shallow clones.
- **Uncommitted changes are discarded only if the user saw them.** When the
  card's meta line warns "N uncommitted changes: Clean up discards them", the
  button sends `discard_uncommitted` plus `uncommitted_fingerprints` (item id
  to the fingerprint the plan carried in `bag.uncommitted`). The fingerprint
  (`footprint.UncommittedFingerprint`) is a SHA-256 over the sorted
  `git status --porcelain=v1 -uall` entries plus each path's state on disk (file
  contents up to 1 MiB, else size and mtime; symlink target; directory mtime),
  so any new, removed, re-staged or edited file changes it. Plan and Execute
  skip the item ("changed since you looked: new uncommitted changes") when the
  folder's current fingerprint differs, or when none was approved (a folder
  clean at the scan that got dirty since), after the liveness checks and
  immediately before removing under the repo lock. The tip is archived; the
  uncommitted files are deleted for good (no attic), and the toast says so:
  "1 uncommitted change discarded · Undo restores the branches". Work an agent
  starts after the card was drawn therefore never goes silently.
- **Forgotten** = not in main, untouched **14+ days**, and **not owned by a
  live session**. So the mobile session's work never appears while that
  session is live.
- **One card per piece of work.** If its in-main status is unknown
  (conflicts), the card asks "already in main?". If it's known not to be in
  main (clean unlanded, or the T3 job answered No) and it's forgotten, the
  card asks "still going?" instead.
- **Keep** means Drew disagrees or still wants the work. Footprint records it
  and **doesn't ask again until a member branch tip changes**. Keep doesn't
  stop T2: if the work later lands in main, it's cleaned up like any other.
- **No batches, no checkboxes** (Drew, 2026-12-20). Without "select all",
  ticking boxes then pressing a batch button took more clicks than pressing
  each card's own button, and the sweep's 10-card cap keeps the list short.
  If a first-run backlog ever needs it, group cards by answer ("4 found in
  main · Clean up all") rather than add select-all, because a group is
  uniform.
- **"Decide later"** is simply not answering: the card stays in Needs you
  until Drew decides. There is **no pin state**, because a pin that lasts
  forever is the attic again (Q4).

**Cleaned up** is a receipt. Each row says **what happened**, never "Lost
nothing":

- "Sign in from any device, from *Remote mads access research*. Found in main
  Dec 1 · cleaned up today 10:12 · **Undo**"
- "Build caches: folder unused 9 days · cleared Thu" (T1, nothing to undo)

### Asking the session (Drew, 2026-12-20)

1. **Click = approval, and it sends straight away.** No confirmation
   step. mads wakes the owning session and gives it the question with the
   work's branches. A short dialog then says what's happening:
   > I bumped the agent to check if this work has shipped. The reply will
   > show up here and you can jump to the agent's session if you want to see
   > it work.
   >
   > **[Stay here]** **[Go to session]**
2. **The button becomes "Waiting"** with a spinner, until the woken
   session's turn ends, **at most 30 minutes**; then the card says "No reply
   yet" and Ask is available again (no date: Drew just
   clicked it). The card stays in Needs you; Keep and Clean up still work.
3. **The reply comes back to the card**, with **Go to session** beside it:
   - *Structured:* the woken session gets a small tool to answer with (ship
     / drop / keep, plus a one-line reason). A session that ships can simply
     land its branch, and T2 cleans it up.
   - *Fallback when it answers in plain text instead* (the tool is only
     reliable if the agent chooses to use it): when the session's turn ends,
     FastModel reads that turn's reply (`session.turn_ended`'s delta, which
     mads keeps) and classifies it into the same ship / drop / keep + reason,
     or **unclear**. Unclear shows "*Session* replied: read it ›" and opens
     the session. A turn that ends with neither tool use nor reply text
     counts as unclear too.
4. **A wake that fails** is a card state, never a crash: "Couldn't reach
   *Session*: its conversation expired." Ask the session then becomes
   disabled with that reason.

#### How it is built (P10)

- **State** is one `footprint_asks` row per work (repo, bag key; a new ask
  replaces the old one): `waiting | replied | unclear | no_reply | failed`.
  Every exit from `waiting` is one compare-and-set on `asked_at`, so the tool,
  the turn-end fallback, the 30-minute rule and a failed wake race safely.
- **Wake**: `POST /footprint/ask` checks the plan's card, then the resume
  state (expired: `failed`, "its conversation expired", nobody woken), records
  `waiting`, and sends one message attributed to `mads-system-footprint`
  (`kind="question"`) the way a linked-session message is sent. It says it is
  an automated Footprint question, not the user.
- **Tool**: `footprint_reply(work, answer, reason)` lives in the `mads-links`
  MCP server. The Runner mounts it only while a question is waiting for the
  session (alone, without link tools, if the session holds no link).
- **Fallback**: a sweep, running only while an ask is waiting (started when an
  ask is recorded and once at boot, it stops when nothing waits; no idle
  polling), finds the asked session's first
  `session.turn_ended` after the ask and has FastModel classify its delta; a
  `session.crashed` first is `failed`; an empty delta or no FastModel is
  `unclear`.
- **Card**: the plan shows an ask while its work is a card; once the work is
  no longer a card (kept, cleaned up, gone) a finished ask is cleared.

### Not shipping

- **No dry-run feature.** Validation happens during development (below).
- **mads-only**: no standalone engine, no provider interface; it reads mads'
  own session, delegate, ledger and Land data directly.

### Validation (development only)

1. A read-only **plan command** (`mads footprint plan`): for each piece of
   work, its tier, name, the card it would get (question, answer, evidence)
   or the action mads would take.
2. Scored against Drew's 2026-11-25 decisions:
   - the 90 dropped branches → T2 (cleaned up automatically);
   - merge `delegate-runs` + `vitest-orphan-guard` → cards whose Ask the
     session is the right move (or absent if their owner is live);
   - drop `local-front-door`, `nested-delegates`, `mesh-net-ui`, `backup/*`,
     `mesh-mode-pre-rebase` → T2, or cards answered Yes / Mostly;
   - "left as-is" `synth-*`, `mesh-shell-*` → Keep-able cards (forgotten work,
     or T3), or **absent** when a live session owns them; never anything
     automatic;
   - `footprint` (ongoing, live owner) → absent from the overview;
   - pinned `launchpad-pills`, `background-reveal` → a card that stays until
     Drew decides (no pin state).
3. The 90 dropped tips are restored into a **scratch clone**, never the live
   repo.
4. Iterate until the plan matches Drew's decisions; then it runs
   automatically. After launch, the **Undo rate** is the health signal.

Nothing destructive runs against real repos until validation passes. The
mesh/F6/mobile branches are not touched.

### Mesh

Footprint's routes are **Deny over the mesh** (`services/mesh/internal/authz/routes.go`)
until this redesign settles what a paired device may see or trigger. Locally
they need the install token (agents' session-scoped tokens can't call them).

### Answered (leader session, 2026-12-15; Drew may override any)

From "Audit unpushed branches". Each follows from a decision Drew already
made; the body above is updated to match.

- **A1 Age guard:** time since the branch last moved (newest reflog entry,
  then admin dir mtime, then tip time). A rebase an hour ago puts it inside
  the guard: someone just acted on it, so waiting a day costs nothing.
- **A2 T1 idle:** 7 days with no live session and no writes, not 1 day.
  Clearing `node_modules` in a worktree that was idle overnight means a
  reinstall every morning: annoying, for little gain. Same reflog/mtime
  signals.
- **A3 Deleted sessions:** keep their ledger rows (FK → `SET NULL`, keep
  `session_name`). Deleted sessions are where leftovers come from; untraced,
  they'd be permanent suggestions and passive cleanup would miss its main
  target. A deleted owner can't be nudged, so their T4 bags go to Drew
  directly. Existing reads verified to ignore NULL `session_id` (see Scope
  and ownership).
- **A6 T3 cost:** cap each sweep at **10 bags, oldest-idle first**. The cap
  guards against the first-run backlog and against a bug that keeps
  rewriting cards. Results stay cached by bag tips, so steady-state cost is
  small.
- **A8 Shallow repos:** tell the user and offer a one-click unshallow; never
  automatic. It's a full-history network fetch, and a shallow clone may be
  intentional. (mads' own shallow came from a since-fixed
  `check-migrations.sh` bug.)
- **A-card:** T3 cards lead with the question (variant A). *Refined by
  Drew's review: one question, one answer.*
- ~~**A-order:** Needs you, then This week, then Watching.~~ *Superseded:*
  Needs you, then Cleaned up; no Watching.
- **A-batch:** never pre-check. Reliable high-confidence calls graduate to
  automatic; until then each approval is a real decision.
- **A-ask:** asking the owner, now **"Ask the session"**: Drew-approved; it
  wakes a sleeping session and shows that it does.
- ~~**A-watch:** Watching shows every ongoing bag…~~ *Superseded:* forgotten
  work (14+ days, owner not live) is a Needs you card.

### Answered by Drew (requirements review, 2026-12-20)

- **Q4 Pins: none.** "Decide later" is a Needs you card that stays until Drew
  decides. A pin that lasts forever is the attic again.
- **Q5 Manual cleanup:** already covered by drilling into a card, and Drew
  likes it. It stays as mocked.
- **Q7 Mesh:** Footprint's routes stay **Deny over the mesh** for now.
- **The overview's HCI** (the UI section above): one question, one answer
  (Yes / Mostly / Partly / No) in one style; two choices on every card
  (Clean up / Keep; batches dropped in revision 2); Keep isn't asked again until a tip
  changes; receipts state what happened; "bag" is not a UI word; Watching
  removed, forgotten and untraced work become cards.

### Answered by Drew (revision 2, 2026-12-20)

- **"Partly"** stays Keep-primary, as mocked.
- **Uncommitted changes:** the yellow warning in the meta line is enough;
  Clean up stays available.
- **Keep** is recorded in a Data Service table keyed by repo plus the work's
  member branch tips (survives restarts, expires when a tip moves).
- No checkboxes or batches; three fixed buttons on every card; the Ask flow
  above; resume check per provider first, a fresh session later (below).

### Can the session still resume? (per-provider check)

Asking a session means resuming its harness conversation, and harnesses
delete old ones: Claude Code after `cleanupPeriodDays` of inactivity
(default 30; **Drew's is set to 90**), hermes after `sessions.retention_days`
(default 90). Forgotten-work cards appear after 14 days untouched, so many
will be near or past the limit. Today mads only notices after the fact
(`provider.ErrTranscriptMissing`, read side only). Nothing checks before a
resume, and a failed Claude resume surfaces as a generic crash because the
child discards Claude's stderr. The "transcript expired" notice hard-codes
30 days, which is wrong for Drew.

**Experiment (2026-12-20): can the resume command itself be the check?**

- *Hypothesis:* running each CLI's resume with a session id gives a fast
  (ms-level), informative exit code for "this conversation no longer exists".
- *Methods:* each installed CLI resumed a random, nonexistent session id, 3–4
  runs each, every run in a fresh empty config home (`CLAUDE_CONFIG_DIR`,
  `CODEX_HOME`, `HERMES_HOME`; never the user's), with an empty cwd, closed
  stdin and a 30 s timeout. A follow-up planted a fake Claude transcript to
  tell "found" from "not found" without a model call, and repeated codex
  with a warm home. Scripts: `/private/tmp/fp-probe-scripts/`.
- *Results:*

  | CLI | not found | found | time | exit |
  |---|---|---|---|---|
  | Claude Code 2.1.332 | "No conversation found with session ID: …" | got past the lookup (failed later, "Not logged in", in the scratch home) | ~0.7 s | 1 either way |
  | codex 0.154.0 | "thread/resume failed: no rollout found for thread id … (code -32600)" | not tested | ~2.5 s warm | 1 |
  | hermes 0.22.2 | no result: a fresh data root makes hermes install a whole runtime first (>30 s) | — | — | — |
  | goose, kiro | not installed on this Mac: untested | | | |

  mads' own code adds that hermes answers a resume of an unknown id by
  starting a fresh conversation silently, which is why its adapter already
  checks hermes' `state.db` first.
- *Conclusions:* the exit code is **not** informative: every failure exits 1,
  including unrelated ones (not logged in). Only the stderr text tells them
  apart, and that text can change between versions. The check costs 0.7–2.5
  s per session and starts the harness, with side effects (Claude prunes
  old transcripts at startup; a new hermes data root installs a runtime).
  And a resume that doesn't error isn't proof the conversation exists:
  hermes silently starts a fresh one.

**Design.** Each provider answers "can this session still resume?" from its
own store, in milliseconds, with no process started: Claude, the transcript
file under its config dir (mads' `transcriptPath` already finds it), plus
the real `cleanupPeriodDays` so a file about to be pruned counts as expiring;
codex, its rollout file; hermes, the `state.db` row (the existing resume
guard). The **CLI probe above becomes a conformance test** for each
provider: in a scratch home, it runs the real CLI against a planted and an
absent session and asserts the store check agrees with what the CLI says.
That keeps the fast check honest as harnesses change. Providers that can't
answer report "unknown", and Ask stays enabled but its failure is handled
(step 4 above).

**Later (not now):** "Ask a new session" for expired conversations: a fresh
session in the work's folder, briefed with mads' own record of the old one
(`session.turn_ended` deltas: user and agent text plus tool names and paths)
and the branches' commits and diff. Drew: maybe more efficient sometimes. To
be designed after the check is right.

**Separate fix, not Footprint-specific:** a failed Claude resume should
report "conversation expired" (capture stderr, wait for the init line)
instead of a crash; it affects every wake.

### Notes from cleanup: queued, never sent (Drew, 2026-12-20)

Background cleanup must never wake a session or prompt it to act. So
Footprint's notes to sessions go through the **held-updates mailbox**
(`docs/HELD-UPDATES-DESIGN.md`), not `message_session`. That MCP tool
delivers through `deliverLinkMessage`, which calls `ensureSession` and so
wakes the recipient (`services/router/internal/api/orchestrate.go:380`).

- **Sender:** `mads-system-footprint`. The note reaches the agent as
  `<mads-message from="mads-system-footprint" …>` and is listed as such in
  the conversation's held-updates list (discard and Undo as for any held
  update).
- **Delivery:** attached to the **next message anyone sends the session**,
  whether that's the user or a linked session, and whether the session is
  asleep or awake. It is never a turn of its own.
- **Schema change (option A):** held updates today belong to a link
  (`link_digests.link_id NOT NULL`; the recipient is the link's granting
  session). Add a system sender: a nullable `link_id` plus a
  `recipient_session_id` and a `source` label. Drains, counts and the
  held-updates list include system rows for their recipient. Rejected
  alternative: a pseudo-link from a Footprint identity to every session (a
  fake link in every links rail).
- **Delivery change:** held updates currently ride only on a send that wakes
  a sleeping session (held-updates decision 8). System notes also attach to
  a send to an awake session, since B-live notes go to sessions still
  running.
- **Not affected:** **Ask the session** still wakes the session on purpose.
  That's what the user clicked it for, and its reply comes back to the card.

### Answered by Drew (revision 3 follow-ups, 2026-12-20)

- **"Already in main?" cards appear as soon as the owning session is asleep**
  (no 14-day wait; Drew, 2026-12-20). "Still going?" and "Nobody claims"
  keep their 14 days.

- **Finished work owned by a live session:** liveness per folder (B-live,
  under Scope and ownership): cleaned up when the folder is untouched 7 days
  and nothing runs in it, with a note to the session.
- **No reply:** Waiting lasts until the woken turn ends, at most 30 minutes.

### Build plan (2026-12-20)

**Status (2026-12-20): P1–P11 built, reviewed and merged on `footprint`.**
Migrations 0040–0045 verified on a copy of the live database (v39 → v45,
all rows kept). Automation (`feature_flags.footprint_auto_cleanup`) is
**off** by default and stays off until validation passes and the open
question on untraced work already in main is decided.

**Status (2026-12-23): P12 built, reviewed and merged.** Branches are now
traced by their tip's commit record and by harness branch names as well;
untraced work already in main is a "Nobody claims" card, never removed
passively (Drew, 2026-12-23). Migration 0046 verified on a copy of the live
database (v39 → v46: 2,042 commit records, 40,568 ledger rows, 103 sessions
kept; integrity and foreign keys clean). Re-validation with session data:
96.3% agreement (P7: 95.3%), mismatches explained in
`docs/footprint-validation.md`. With that, **automation is on by default**
(Drew: "I'd like the flag on"), with a Settings toggle to turn it off. It
takes effect wherever this branch runs; the live install runs main.

Testable increments, each on its own branch off `footprint`, built by a
subagent and reviewed before merge. A wave starts once the increments it
depends on are merged. **Nothing destructive runs against real repos**:
tests use temp dirs; automatic cleanup ships behind a flag that stays off
until validation (P7) passes.

| # | increment | depends on | done when |
|---|---|---|---|
| **P1** | Verdict ladder fixes in `pkg/footprint`: whole-branch squash rung, age guard (time since the branch last moved), shallow guard | — | real-git tests: squash-merged multi-commit branch → equivalent; fresh branch inside the guard; shallow repo reported |
| **P2** | Ownership from the touch ledger: migration (`file_changes` FK → `SET NULL` + `session_name`), a Data Service "dominant session per folder" query, wired into `pkg/footprintdata` | — | store + API tests incl. a deleted session's rows surviving; existing `file_changes` reads unchanged |
| **P3** | "Can it still resume?" per provider: a store lookup (Claude transcript + real `cleanupPeriodDays`, codex rollout, hermes `state.db`; others unknown) + the CLI probe as an env-gated conformance test; the missing-transcript notice reads the real setting | — | unit tests per provider; conformance probe passes locally for installed CLIs |
| **P4** | Held updates from a system sender (`mads-system-footprint`): migration (nullable `link_id`, `recipient_session_id`, `source`), API to queue a note, drains and the held list include them, attach on the next send even to an awake session | — | data + router + runner tests: a queued note never starts a turn, rides the next send, can be discarded/restored |
| **P5** | Keep decisions: Data Service table keyed by repo + member tips; API | — | store + API tests; a tip change makes a Keep stale |
| **P6** | Bags, per-folder liveness, tiers and cards, and the read-only `mads footprint plan` | P1, P2, P5 | real-git tests per tier/card type; `plan` on a fixture repo prints tier, card, action per bag |
| **P7** | Validation harness: scratch clone with the 90 dropped tips restored; `plan` scored against the 2026-11-25 decisions | P6 | a scored report; iterate P6 until it matches |
| **P8** | T3 FastModel job: content check → card (question, Yes/Mostly/Partly/No, evidence), work names; cached by tips; 10 per sweep | P6 | job tests with a fake FastModel; cap, cache, ordering |
| **P9** | UI overview: Needs you + Cleaned up, cards with three buttons, Ask flow states, receipts with Undo | P6 contract | vitest + Playwright against fixtures |
| **P10** | Ask the session backend: wake + question, the reply tool, FastModel fallback, 30-minute Waiting | P3, P8 | router/job tests with a fake session |
| **P11** | Automation: triggers (delegate end, `merge.completed`, `session.deleted`, sweep), T1/T2 executor, receipts, Undo, queued notes; flag default off | P4, P6, P7 | tests in temp repos; flag off by default |

## Vocabulary

**Safety** (`safety`): what the user can do.

| id | label | rule |
|---|---|---|
| `safe` | Safe | Work is kept elsewhere (in central, or in a kept branch), folder clean, nothing live in it. |
| `review` | Look first | Not kept anywhere, but diverged from central (merging conflicts) — probably replaced. Also: kept only by a `review` branch. |
| `keep` | Keep | Uncommitted files, locked folder, live session/process, or unlanded work that still applies cleanly. Never selectable for cleanup. |
| `checkout` | Checkout | The branch checked out in the repo's main folder. Never removed. |

**Verdict** (`verdict.kind`) — is the work in central? First passing check wins:

| check id | passes when |
|---|---|
| `ancestor` | `merge-base --is-ancestor <tip> <central>` |
| `landed` | mads recorded a Land / `merge.completed` for this branch (optional input; may be "unavailable") |
| `patch_id` | every commit not in central has a patch-id match in central (`git cherry`, related histories only) |
| `merge_tree` | merging adds nothing: `merge-tree --write-tree <central> <tip>` yields central's tree. Unrelated histories: `--merge-base=<tip>~1` (tip commit only) |
| `contained` | the tip is an ancestor of another local branch (not central) → `kept_by` |

Kinds: `in_main` (ancestor/landed), `equivalent` (patch_id/merge_tree),
`kept` (contained), `diverged` (merge conflicts), `not_in_main` (merges
cleanly and changes central). Safety from verdict + folder state:

```
checked out in main folder            → checkout
dirty | locked | live                  → keep (reasons)
in_main | equivalent                   → safe
kept: follow kept_by to the end of the chain:
   end is checkout | keep              → safe
   end is review                       → review (reason kept_by_review)
diverged                               → review
not_in_main                            → keep (reason unlanded)
```

**Owner** (`owner.kind`): `session` | `task` | `subagent` | `unknown` | `none`
(branch without a folder). `session_id`/`session_name` when known.

## Contract

Go: `pkg/contracts/footprint.go` (source of truth). TS mirror:
`ui/src/router/types.ts` (Footprint section). Goldens:
`pkg/contracts/testdata/footprint.json`.

Router endpoints (all JSON):

| method | path | what |
|---|---|---|
| GET | `/footprint` | Last snapshot (instant; `scanning` true while a refresh runs). First call ever triggers a scan and returns `scanning: true` with empty repos. |
| POST | `/footprint/refresh` | `{fetch: bool}` → 202. Fetch remotes (parallel, 20 s cap per repo) then rescan. Emits `footprint.updated` when done. Coalesces concurrent calls. |
| GET | `/footprint/compare?repo=<path>&a=<branch>&b=<branch>` | `FootprintCompare`: commits only in A / only in B / shared (all excluding central), where they part. |
| POST | `/footprint/cleanup/plan` | `FootprintCleanupRequest` → `FootprintCleanupPlan` (re-verified against a fresh scan of the affected repos; drives the confirmation dialog wording). |
| POST | `/footprint/cleanup` | `FootprintCleanupRequest` → `FootprintCleanupResult`. Re-verifies each item at execution time; anything no longer allowed is skipped with a reason. Emits `footprint.updated`. |
| GET | `/footprint/archive` | `[]FootprintArchived` (archived branch tips, newest first). |
| POST | `/footprint/archive/restore` | `{repo, ref}` → recreates the branch at the archived tip (no folder). |

Event: `footprint.updated` `{scanned_at}` on the Router's event stream.

Cleanup modes (`FootprintCleanupRequest.mode`):
- `remove` — items must be `safe` or `review`. Archive the tip, `git worktree
  remove --force` (if a folder), `git branch -D`. Missing ("prunable")
  folders are pruned. `review` items require `confirm_review: true`.
- `clear_artifacts` — delete the item's artifact paths (any safety,
  including checkouts).
- `clear_rebuildables` — delete rebuildable dirs in a non-checkout folder.

Never: touch the central branch or its local counterpart, a checked-out
primary branch, a folder with a live session or process, or anything outside
the repo's folders. All repo mutations take `<git-common-dir>/mads-land.lock`
(`pkg/sessionwt` lock) so they never race Land or the pipeline engine.

## Architecture

- **`pkg/footprint`** — domain package, no HTTP. Pure functions over git:
  `Scan(ctx, Inputs) (contracts.Footprint, error)`, `ScanRepo`, the verdict
  ladder, safety, disk + artifact measurement, history (ancestry), compare,
  cleanup plan/execute, archive list/restore/sweep. Tested against real git
  in temp dirs (the `pkg/sessionwt` pattern). Owner/liveness facts come in
  through `Inputs` (sessions, delegates, live folders); the package never
  calls the data service.
- **Router** (`services/router/internal/api/footprint.go`) — gathers
  `Inputs` from the data service, holds the snapshot + caches, runs fetch +
  scan as a background job (coalesced), serves the endpoints, emits
  `footprint.updated`, persists the last snapshot to
  `$MADS_HOME/footprint.json` for instant open after restart, and runs the
  archive retention sweep at boot and daily.
- **CLI** — `mads footprint [--json] [--fetch] [repo...]`: the same scan,
  read-only, for humans and agents without the UI.
- **UI** — `ui/src/footprint/`: `FootprintSurface` (header, view switch,
  selection pill, cleanup dialog, archive popover), `storage/` (Blocks
  treemap: repo → owner group → folder, area = bytes), `history/` (lanes:
  folded = V2 mini swarm, unfolded = family tree; Sequence default; compare
  strip), shared hover card with the evidence dots.

### History (ancestry) algorithm

Per repo, over local branches (minus the central's local counterpart):

- `commits` = `rev-list <tip> --not <central>` (capped).
- **Same tip**: branches pointing at one commit become one node; the
  canonical one is the checked-out / non-`worktree-agent*` / non-`backup*`
  name; the others get `same_as`.
- **Host** (the branch it lives on): if the tip is contained in other
  branches, the container with the best score — checked out in any folder,
  then not `worktree-agent*`/`backup*`, then most contained branches, then
  fewest commits. Else, if it shares non-central history with others, the one
  sharing the most. Else central (`""`). Branches with no merge-base with
  central hang off `"@before_rewrite"` (see below). Cycles fall back to
  central.
- **Rejoin**: when contained, the first commit on the host's first-parent
  line that contains the tip (`rev-list --ancestry-path --first-parent
  tip..host | tail -1`). If that commit is a merge, **fork** = merge-base of
  the tip and the merge's first parent; else the branch was fast-forwarded
  (`fast_forward: true`; drawn as a dot on the host's line).
- Not contained: **fork** = merge-base with the host.
- **Before the rewrite** (unrelated histories — an orphan or a real rewrite;
  not a shallow clone, which is reported instead): branches with no
  merge-base with central share an
  old trunk = the newest commit common to all of them;
  `repo.history.before_rewrite = {start, end}`; `main_start` = central's root
  commit time.

## UI notes

- Storage view = mockup V1: labels only where they fit; click a block to
  select it (safe/review only); click an owner group's label to select its
  safe blocks; branch-only items are a count beside the repo name; hover
  card = title, branch, safety, size, evidence dots (one per check), owner,
  date. Floating pill: "N selected · X · Clean up…" → plan → ConfirmDialog
  (wording from the plan) → result toast.
- History view = mockup "learnanywhere Sequence": each repo is a lane; one
  unfolded at a time (folded lanes are V2 mini swarms). Pre-rewrite subtree
  folded by default. Click two tips → compare strip (`/footprint/compare`).
- Safety colors (validated, dark surface `#1c1914`): safe `#3fa35a`, look
  first `#e8bb4d`, keep `#625b50` + 135° hatch (always with text/hatch; <3:1).
- Archive popover in the header: archived tips, expiry, Restore.

## Out of scope (v1)

"Ask an agent" triage of Look-first items (the delegate contract from round
1 §8) — next. GitHub PR state. `/tmp`. Hunk-level anything.
