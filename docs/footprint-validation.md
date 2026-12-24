# Footprint plan validation (P7, re-run in P12)

The first run (P7) is kept below as it was. The P12 re-run, with session data and the new trace rules, follows it.

## Hypothesis

`mads footprint plan` (P6's `BuildPlan`) agrees with Drew's 2026-11-25
branch-audit decisions (docs/FOOTPRINT-DESIGN.md, "Validation (development
only)"): the 90 branches he dropped as already in main come out t2; the
branches he wanted shipped, dropped on purpose, left alone, kept live or
pinned come out as the design's table says (cards, absent, never
automatic). Two design questions are still open and are scored both ways:

- **A (as built)**: t2 needs no traced owner, so untraced work already in
  main is cleaned up automatically. **B (strict)**: untraced work already in
  main becomes a `nobody_claims` card instead.
- `in_main` cards appear immediately (as built), or only after 14 days
  untouched like the other cards.

## Methods

- **Ground truth** is the audit's own record: `/Users/drew/repo/.mads-branch-drop-2026-11-25.txt`
  (98 lines of `<branch> <sha>`) plus the triage decisions. 90 of the 98 are
  "already in main"; the other 8 are `delegate-runs`, `vitest-orphan-guard`
  (merge) and `local-front-door`, `nested-delegates`, `mesh-net-ui`,
  `backup/delegates-record-pre-rebase`, `backup/delegates-ux-pre-rebase`,
  `mesh-mode-pre-rebase` (drop). Live local branches are grouped by name:
  `footprint`; `synth-*` and `mesh-shell-*` (left as-is); other `mesh-*` and
  `f6-*` (another session's); `launchpad-pills`, `background-reveal` (pinned).
- **Scratch clone** under `/private/tmp`: `git clone --shared` of the live
  repo (objects are read through alternates, including unreachable ones from
  the dropped branches; nothing is written to the live repo). `origin` is
  pointed at the live repo's origin URL and `refs/remotes/origin/*` is copied
  from the live repo (no fetch), so `origin/HEAD` resolves as it does live.
  Every dropped branch whose commit object still exists is recreated at its
  recorded tip, along with every live local branch. `core.logAllRefUpdates`
  is off in the clone so recreated branches have no reflog and "last moved"
  is the tip's commit time, not "now". No worktrees are recreated: the
  dropped ones had their folders removed, and the live ones' folders are not
  reproduced, so every branch is folderless and no folder-liveness (B-live)
  rule fires.
- **Plan**: `footprint.Scanner.Scan` then `BuildPlan` over the scratch clone,
  with no Data Service: no sessions, ledger, Keeps, Landed set or resume
  states. Every owner is therefore `none`. Each ground-truth branch is mapped
  to the bag that contains it, and scored:
  - in_main: pass iff t2.
  - merge: pass iff a card with Ask the session available, or absent while a
    live owner is the reason.
  - drop: pass iff t2 or a card answered Yes/Mostly; an unanswered in_main
    card is *pending* (the T3 job, P8, would answer it).
  - footprint: pass iff absent.
  - as_is: pass iff not t2 (card or absent).
  - mesh: pass iff not t2, unless the work is already in main (a kept branch
    takes its keeper's verdict); absent is the ideal and is counted.
  - pinned: pass iff a card.
  Agreement is pass over the branches that exist in the clone; branches
  whose objects are gone are reported as missing and left out.
- **Variant B** re-classifies A's plan in the harness (`validate.Strict`):
  a t2 bag with no traced owner becomes a `nobody_claims` card. `BuildPlan`'s
  rules are unchanged.
- **Reproduce**: `go run ./cmd/footprint-validate -out docs/footprint-validation.md`
  from the repo root (flags: `-live`, `-scratch`, `-drops`, `-now`). It
  rebuilds the scratch clone from scratch each time, refuses a scratch path
  that is not under `/private/tmp` or that is, holds or sits inside the live
  repo, refuses to delete a directory without its marker, only runs
  read-only git commands on the live repo, and prints the live repo's ref
  hash and `count-objects -v` before and after. Only the block between the
  `footprint-validate:results` markers is rewritten.

## Results (P7 run: 2026-12-20, no session data, t2 without a traced owner)

Run at 2026-12-20 02:14 PST; plan clock 2026-12-20 02:14.

### Scratch clone

- Path `/private/tmp/footprint-validate/mads` (shared clone of the live repo; origin `git@github.com:DrewGitsIt/mads.git`).
- 80 of 98 dropped branches restored; 55 live local branches recreated; no worktrees (the dropped ones had their folders removed, and the live ones are not recreated), so every branch is folderless and every owner is `none`.
- Missing objects (commit no longer in the live object store):
  - `backup/subagent-delegates-pre-rebase` ba7b09f72c61dff51846f3d5e55c11ea1edc4e4e
  - `worktree-agent-a0fe16715644e2961` f03194c07ca8ad43e31fb3cc3fad2f4bcacf8423
  - `worktree-agent-a3025016fd9469943` 953018b86fe487d82e311e238fa5af4068a69ff2
  - `worktree-agent-a38294f28341a9b9e` 40be33b71b70785a79cdb2c2db0c871bd783a07c
  - `worktree-agent-a91557d3d151abab3` ff5bad634c0b1ad7003b8ad842bdb63c819c9862
  - `worktree-agent-a979debe233ec8f16` 00036c447d305b33e3045fa20d46db924b4b5423
  - `worktree-agent-a990ba4098fce5786` 598941c261b731a1648ba620cd8385c1e8253d0d
  - `worktree-agent-aa810a31d83191d0f` c9c2371b52b27ea069f6eda49b46b0700e8c50b1
  - `worktree-agent-aaece5d53d4a870e5` 3d7fdddca60296aa1eaeb65fcea9ba3bace6d632
  - `worktree-agent-ab99a3e0d79a9d7cc` 7dad87446d0cc9453c57748488ee382b15cf39b7
  - `worktree-agent-ad412b75aab57317b` 05f4028b6d1f1a2e4cdbf8d61f98d83e3066f413
  - `worktree-agent-ad5819678ade927f2` 313bf81114c91f607d8f88397ed52d48c2387e46
  - `worktree-agent-ae7f2589f00fd46f2` 0260059ac7f48e82f6ebc59637b2628679bbb074
  - `local-front-door` 28985ae441708b30cdc94ec8c7280811f22478dd
  - `nested-delegates` 015fd473e4438b395e07434bafe9d8091a13211f
  - `mesh-net-ui` de98aeb2d62e911c2d109eb2d412641ca339e28c
  - `backup/delegates-record-pre-rebase` e3133613f4eb6f7f826eea419212787e9fa57bf0
  - `backup/delegates-ux-pre-rebase` a45882c6e255c2303af2fa1547af5d3465038a12
- Live repo untouched: ref hash `e02d62535344ace7` and `count-objects -v` identical before and after.
- Plan: 100 bags (t2 89, card 10, absent 1, t1 0).

### Variant A (as built): t2 needs no traced owner

| Group | Expected | Branches | Pass | Pending | Fail | Missing | Agreement |
|---|---|---|---|---|---|---|---|
| in_main | t2 (cleaned up automatically) | 90 | 77 | 0 | 0 | 13 | 100.0% |
| merge | card with Ask the session available, or absent while its owner is live | 2 | 0 | 0 | 2 | 0 | 0.0% |
| drop | t2, or a card answered Yes/Mostly | 6 | 0 | 1 | 0 | 5 | 0.0% |
| footprint | absent (live owner) | 1 | 0 | 0 | 1 | 0 | 0.0% |
| as_is | Keep-able card, or absent; never automatic | 13 | 13 | 0 | 0 | 0 | 100.0% |
| mesh | never automatic unless already in main; ideally absent | 11 | 11 | 0 | 0 | 0 | 100.0% |
| pinned | a card that stays until Drew decides | 2 | 1 | 0 | 1 | 0 | 50.0% |
| **all** |  | 125 | 102 | 1 | 4 | 18 | **95.3%** |

Pending counted as agreement: 96.3%.

Where each group landed (A): in_main: t2 77; merge: t2 2; drop: card 1; footprint: card 1; as_is: card 13; mesh: t2 4, card 7; pinned: t2 1, card 1.

Mesh/F6 branches that are absent (the ideal): 0 of 11.

### Mismatches (A)

| Branch | Group | Expected | Actual | Status | Verdict | Plan's reason |
|---|---|---|---|---|---|---|
| `delegate-runs` | merge | card with Ask the session available, or absent while its owner is live | t2 | fail | in_main |  |
| `vitest-orphan-guard` | merge | card with Ask the session available, or absent while its owner is live | t2 | fail | in_main |  |
| `mesh-mode-pre-rebase` | drop | t2, or a card answered Yes/Mostly | card in_main (needs check) | pending | diverged | Ask: No session made this. |
| `footprint` | footprint | absent (live owner) | card in_main (needs check) | fail | diverged | Ask: No session made this. |
| `launchpad-pills` | pinned | a card that stays until Drew decides | t2 | fail | in_main |  |

### Variant B (strict): untraced work already in main becomes a nobody_claims card

| Group | Expected | Branches | Pass | Pending | Fail | Missing | Agreement |
|---|---|---|---|---|---|---|---|
| in_main | t2 (cleaned up automatically) | 90 | 0 | 0 | 77 | 13 | 0.0% |
| merge | card with Ask the session available, or absent while its owner is live | 2 | 0 | 0 | 2 | 0 | 0.0% |
| drop | t2, or a card answered Yes/Mostly | 6 | 0 | 1 | 0 | 5 | 0.0% |
| footprint | absent (live owner) | 1 | 0 | 0 | 1 | 0 | 0.0% |
| as_is | Keep-able card, or absent; never automatic | 13 | 13 | 0 | 0 | 0 | 100.0% |
| mesh | never automatic unless already in main; ideally absent | 11 | 11 | 0 | 0 | 0 | 100.0% |
| pinned | a card that stays until Drew decides | 2 | 2 | 0 | 0 | 0 | 100.0% |
| **all** |  | 125 | 26 | 1 | 80 | 18 | **24.3%** |

Pending counted as agreement: 25.2%.

Branches that pass in A and not in B: 77. `auth-signin`, `bg-idle`, `bg-output`, `c1-acp-keys`, `c1-claude-keys`, `c1-codex-keys`, `c1-provider-keys`, `changes-tab`, `chat-find`, `commit-multirepo`, `dangling-leader`, `delegate-dock`, `delegates-record`, `delegates-ux`, `find-perf`, `fix/mcp-hotset-launch-server`, `follower-placeholder`, `held-merge`, `held-updates`, `links-bulk`, `links-delivery`, `links-handraiser-noop`, `links-inbound-backend`, `links-inbound-ui`, `links-int4`, `links-on-signal`, `links-pills`, `links-tools-redesign`, `links-tools-ui`, `links-turns-transcript`, `links-wrapper`, `menu-fixes`, `nested-merge`, `p2-integration`, `p2a-goose-150`, `p2b-claude-queued-prompt`, `p2c-hermes-adapter`, `p2d-codex-adapter`, `p2e-hermetic-agent-bins`, `palettes`, `palettes-vivid`, `pinned-stack`, `rail-delegates-gutter`, `repo-state`, `session-commands`, `sessions-fetch-store`, `settings-ux`, `subagent-delegates`, `usage-account-limits`, `ux-jumps`, `ux-pins`, `working-label`, `worktree-agent-a110cb1f0ce14a3bd`, `worktree-agent-a118310b60adca76a`, `worktree-agent-a18621a4e85d49e57`, `worktree-agent-a1ef641e85d192707`, `worktree-agent-a23849a04d1fac354`, `worktree-agent-a27cdc6bb64bc251d`, `worktree-agent-a2c0abd0b71447db8`, `worktree-agent-a34065d74408312af`, `worktree-agent-a3f1a27045cd38c05`, `worktree-agent-a4a324ca3cc5a1402`, `worktree-agent-a7cb5377553e35742`, `worktree-agent-a93514eebe1158b8f`, `worktree-agent-a94fa3a47b7323611`, `worktree-agent-a9578b46ed99d0a66`, `worktree-agent-a9d8a940805feaac8`, `worktree-agent-a9e3d738de2658f5d`, `worktree-agent-aa07fc0d85dd32a7a`, `worktree-agent-aa20571e3a18320fc`, `worktree-agent-aa6d5f859b2b443e7`, `worktree-agent-ab034f975701de7e8`, `worktree-agent-ab7970b26e8d87112`, `worktree-agent-abaa3b77f17f6fabf`, `worktree-agent-ae9cbb4250956561f`, `worktree-agent-aebdc1cf52795d021`, `worktree-agent-af7c0f3ce072868ef`.

This data has no Data Service, so every owner is untraced and B turns every t2 bag into a card. With real session data some of those bags would have a traced owner and stay t2, so B's cost here is an upper bound.

### Second open question: in_main cards immediately, or after 14 days untouched

| | Cards | of which in_main |
|---|---|---|
| Immediately (as built) | 10 | 10 |
| After 14 days untouched | 9 | 9 |

9 in_main cards are untouched 14+ days and would still appear; 1 are newer and would stay absent until they age.

Scored with the 14-day rule (A otherwise): 96.3% agreement (A: 95.3%); pass 103, pending 1, fail 3.

in_main cards in A: `background-reveal` (untouched since 2026-10-24), `bg-reveal2` (untouched since 2026-11-26), `footprint` (untouched since 2026-12-20), `mesh-mode-pre-rebase` (untouched since 2026-11-16), `mesh-settings-mock` (untouched since 2026-11-19), `mesh-shell-tests` (untouched since 2026-11-14), `mesh-shell-tests2` (untouched since 2026-11-14), `pair-alarms` (untouched since 2026-11-25), `synth-stream` (untouched since 2026-10-18), `ux-polish` (untouched since 2026-11-25).

## Conclusions (P7)

The hypothesis holds where the data can test it, with caveats. Variant A
agrees on 102 of 107 scoreable branches (95.3%; 96.3% if the one pending
card is counted). 77 of 77 present "already in main" branches come out t2,
all 13 `synth-*`/`mesh-shell-*` branches stay out of t2 (all are `in_main`
cards awaiting the T3 check), and no mesh/F6 branch is cleaned up unless
its work is in main (4 are, through `mesh-a8`). 18 of the 98 dropped tips
(13 of the 90, 5 of the 6 "drop" branches) are gone from the live object
store, so those cannot be scored.

**Mismatches, diagnosed**

1. `delegate-runs`, `vitest-orphan-guard` (expected card/absent, got t2):
   expected-value drift, not a rule bug. Both were merged after the audit
   (`Merge branch 'vitest-orphan-guard' into land-two` and its twin are in
   `origin/main`), so t2 is right today. The harness scores against today's
   main, not main as of 2026-11-25.
2. `launchpad-pills` (expected a card, got t2): same cause. It is an
   ancestor of main now (`Merge launchpad-autocomplete into launchpad-pills`
   was followed by a merge to main). `background-reveal` is the one pinned
   branch still unshipped, and it is a card.
3. `footprint` (expected absent, got an `in_main` card): data limit plus a
   rule gap. Without a Data Service its owner is `none`, so the live-owner
   rule can't fire. But its tip is from today, and the card is the
   immediate-`in_main` rule asking "is it already in main?" about work
   touched an hour ago. Requiring 14 days idle for `in_main` cards removes
   it (see below).
4. `mesh-mode-pre-rebase` (expected t2 or a Yes/Mostly card, pending):
   diverged from main, so it is an `in_main` card waiting on P8. Not a
   mismatch until the T3 job answers; if it answers No, Drew's "drop" and
   the plan disagree.

**Open questions**

- A vs B: B scores 24.3%. With no traced owners (every dropped
  `worktree-agent-*` and feature branch is untraced here), B turns all 89 t2
  bags into cards, so it contradicts "the 90 are cleaned up automatically".
  B is an upper bound on cost (a real Data Service would trace some owners),
  but the audit's own branches show most already-in-main work has no
  session. Recommend A.
- `in_main` cards immediately or after 14 days: immediately gives 10
  cards, 14 days gives 9 (only `footprint` is younger than 14 days). The
  14-day rule scores 96.3% (one more pass) and costs nothing here.
  Recommend 14 days, applied to the check card only; t2 stays immediate.

**Suggested rule changes** (not made; the reviewer decides)

- Require 14 days untouched before an `in_main` card, as above.
- t2 (rule 3) currently beats a live owner (rule 5). The four `mesh-a8`
  chain branches are another session's work and would be removed while that
  session runs. Consider checking owner liveness before t2 when the owner
  is traced, or accept it because in-main work is safe to remove.
- Score against main as of the audit date (restore `origin/main` to the
  commit before 2026-11-25) so merged-since branches stop reading as
  mismatches, and re-run with sessions/ledger data once a Data Service
  snapshot can be loaded, to exercise Ask-the-session, B-live and
  traced-owner behaviour, none of which this run reaches.

## P12 re-run: session data, commit records, harness names

### Hypothesis

With the Data Service's sessions and commit records, plus the harness branch
names, most of the 90 dropped "already in main" branches have a traced owner,
so t2 (which now requires one) still covers them. Untraced work already in
main is asked about (`nobody_claims`, `in_main`, Clean up emphasised) and is
never removed passively, as Drew decided. The plan's agreement with the audit
stays at or above P7's 95.3%, and the 3 or so untraced branches are the only
ones that need a click.

### Methods

- Same ground truth, scratch clone and scoring as P7, with these changes.
- **Owners** come from a Data Service built from this branch, serving a
  `sqlite3 .backup` copy of `~/.mads/mads.db` (migrated 39 to 46 on the copy)
  under `/private/tmp/p12`, on port 17999, with its own `MADS_HOME` for the
  install token. The harness takes `-data-url` and `-mads-home`, reads
  sessions, delegates and commit records through `footprintdata.GatherRepos`
  (which asks about the scratch clone only, never the repos the sessions
  name), and scans only the scratch clone. The clone's branches have the live
  repo's SHAs, so the commit records match. It has no matching folders, so
  the touch ledger and folder hints don't fire: this run exercises commit
  records, session branch hints and harness names.
- **Trace order**: hints, folder ledger, commit record of the branch's tip,
  harness branch name (`worktree-agent-*`, `mads/session/<id>`, `mads/tsk_*`).
- **Scoring**: the plan's own rules (an in-main `nobody_claims` card counts as
  handled for the in_main and drop groups, since asking is what Drew chose)
  and, separately, "automatic only" (P7's metric: only t2 passes there). P7's
  variant B is gone: it is now how the plan behaves.
- Reproduce: `go run ./cmd/footprint-validate -data-url http://localhost:17999
  -mads-home <home> -out docs/footprint-validation.md` against a Data Service
  started with `-addr localhost:17999 -data-dir <home> -mads-home <home>`.

### Results

<!-- footprint-validate:results:begin -->

Run at 2026-12-23 20:32 PST; plan clock 2026-12-23 12:00.

### Scratch clone

- Path `/private/tmp/footprint-validate/mads` (shared clone of the live repo; origin `git@github.com:DrewGitsIt/mads.git`).
- 80 of 98 dropped branches restored; 62 live local branches recreated; no worktrees (the dropped ones had their folders removed, and the live ones are not recreated), so every branch is folderless.
- Owners: sessions, hints and commit records from a Data Service (102 sessions listed) serving a copy of the live database; the touch ledger is keyed on folder paths and the clone has no matching folders, so it contributes nothing here.
- Missing objects (commit no longer in the live object store):
  - `backup/subagent-delegates-pre-rebase` ba7b09f72c61dff51846f3d5e55c11ea1edc4e4e
  - `worktree-agent-a0fe16715644e2961` f03194c07ca8ad43e31fb3cc3fad2f4bcacf8423
  - `worktree-agent-a3025016fd9469943` 953018b86fe487d82e311e238fa5af4068a69ff2
  - `worktree-agent-a38294f28341a9b9e` 40be33b71b70785a79cdb2c2db0c871bd783a07c
  - `worktree-agent-a91557d3d151abab3` ff5bad634c0b1ad7003b8ad842bdb63c819c9862
  - `worktree-agent-a979debe233ec8f16` 00036c447d305b33e3045fa20d46db924b4b5423
  - `worktree-agent-a990ba4098fce5786` 598941c261b731a1648ba620cd8385c1e8253d0d
  - `worktree-agent-aa810a31d83191d0f` c9c2371b52b27ea069f6eda49b46b0700e8c50b1
  - `worktree-agent-aaece5d53d4a870e5` 3d7fdddca60296aa1eaeb65fcea9ba3bace6d632
  - `worktree-agent-ab99a3e0d79a9d7cc` 7dad87446d0cc9453c57748488ee382b15cf39b7
  - `worktree-agent-ad412b75aab57317b` 05f4028b6d1f1a2e4cdbf8d61f98d83e3066f413
  - `worktree-agent-ad5819678ade927f2` 313bf81114c91f607d8f88397ed52d48c2387e46
  - `worktree-agent-ae7f2589f00fd46f2` 0260059ac7f48e82f6ebc59637b2628679bbb074
  - `local-front-door` 28985ae441708b30cdc94ec8c7280811f22478dd
  - `nested-delegates` 015fd473e4438b395e07434bafe9d8091a13211f
  - `mesh-net-ui` de98aeb2d62e911c2d109eb2d412641ca339e28c
  - `backup/delegates-record-pre-rebase` e3133613f4eb6f7f826eea419212787e9fa57bf0
  - `backup/delegates-ux-pre-rebase` a45882c6e255c2303af2fa1547af5d3465038a12
- Live repo untouched: ref hash `d12b63ceab3a3de5` and `count-objects -v` identical before and after.
- Plan: 113 bags (t2 82, card 25, absent 6, t1 0).

### Plan's own rules (A): t2 needs a traced owner; untraced work in main is asked about

| Group | Expected | Branches | Pass | Pending | Fail | Missing | Agreement |
|---|---|---|---|---|---|---|---|
| in_main | t2 (cleaned up automatically) | 90 | 77 | 0 | 0 | 13 | 100.0% |
| merge | card with Ask the session available, or absent while its owner is live | 2 | 0 | 0 | 2 | 0 | 0.0% |
| drop | t2, or a card answered Yes/Mostly | 6 | 0 | 1 | 0 | 5 | 0.0% |
| footprint | absent (live owner) | 1 | 0 | 0 | 1 | 0 | 0.0% |
| as_is | Keep-able card, or absent; never automatic | 13 | 13 | 0 | 0 | 0 | 100.0% |
| mesh | never automatic unless already in main; ideally absent | 11 | 11 | 0 | 0 | 0 | 100.0% |
| pinned | a card that stays until Drew decides | 2 | 2 | 0 | 0 | 0 | 100.0% |
| **all** |  | 125 | 103 | 1 | 3 | 18 | **96.3%** |

Pending counted as agreement: 97.2%.

Where each group landed: in_main: t2 74, card 3; merge: t2 2; drop: card 1; footprint: card 1; as_is: card 13; mesh: t2 4, card 2, absent 5; pinned: card 2.

Mesh/F6 branches that are absent (the ideal): 5 of 11.

### Automatic only: what passive cleanup does without a click

Same plan, but the in_main and drop groups pass only when the branch is t2 (P7's metric); an in-main nobody_claims card counts as a miss.

| Group | Expected | Branches | Pass | Pending | Fail | Missing | Agreement |
|---|---|---|---|---|---|---|---|
| in_main | t2 (cleaned up automatically) | 90 | 74 | 0 | 3 | 13 | 96.1% |
| merge | card with Ask the session available, or absent while its owner is live | 2 | 0 | 0 | 2 | 0 | 0.0% |
| drop | t2, or a card answered Yes/Mostly | 6 | 0 | 1 | 0 | 5 | 0.0% |
| footprint | absent (live owner) | 1 | 0 | 0 | 1 | 0 | 0.0% |
| as_is | Keep-able card, or absent; never automatic | 13 | 13 | 0 | 0 | 0 | 100.0% |
| mesh | never automatic unless already in main; ideally absent | 11 | 11 | 0 | 0 | 0 | 100.0% |
| pinned | a card that stays until Drew decides | 2 | 2 | 0 | 0 | 0 | 100.0% |
| **all** |  | 125 | 100 | 1 | 6 | 18 | **93.5%** |

Pending counted as agreement: 94.4%.

### Who made the dropped branches

Of the 77 dropped-as-in-main branches that exist in the clone:

| Traced by | Branches | t2 | card | other |
|---|---|---|---|---|
| commit | 74 | 74 | 0 | 0 |
| untraced | 3 | 0 | 3 | 0 |

74 of 77 are traced to a session or a harness. Commit records are tried before names, so a branch like `worktree-agent-*` whose tip was recorded shows as commit-traced: 25 of the commit-traced also carry a harness name. 12 of the branches missing from the clone are `worktree-agent-*` and would be traced by name alone. Untraced: `bg-output`, `p2-integration`, `subagent-delegates`.

### Mismatches

| Branch | Group | Expected | Actual | Status | Verdict | Plan's reason |
|---|---|---|---|---|---|---|
| `delegate-runs` | merge | card with Ask the session available, or absent while its owner is live | t2 | fail | in_main |  |
| `vitest-orphan-guard` | merge | card with Ask the session available, or absent while its owner is live | t2 | fail | in_main |  |
| `mesh-mode-pre-rebase` | drop | t2, or a card answered Yes/Mostly | card in_main (needs check), Ask ok | pending | diverged |  |
| `footprint` | footprint | absent (live owner) | card in_main (needs check) | fail | diverged | Ask: No session made this. |

Branches that pass by being asked about (an in-main nobody_claims card, Clean up emphasised, never automatic): 4. `bg-output`, `launchpad-pills`, `p2-integration`, `subagent-delegates`.

### Second open question: in_main cards immediately, or after 14 days untouched

| | Cards | of which in_main |
|---|---|---|
| Immediately (as built) | 25 | 14 |
| After 14 days untouched | 18 | 7 |

7 in_main cards are untouched 14+ days and would still appear; 7 are newer and would stay absent until they age.

Scored with the 14-day rule (A otherwise): 97.2% agreement (A: 96.3%); pass 104, pending 1, fail 2.

in_main cards in A: `agy/inc10` (untouched since 2026-12-23), `agy/inc4` (untouched since 2026-12-23), `agy/inc6` (untouched since 2026-12-23), `agy/inc6b` (untouched since 2026-12-23), `agy/inc6c` (untouched since 2026-12-23), `agy/inc9` (untouched since 2026-12-23), `background-reveal` (untouched since 2026-10-24), `bg-reveal2` (untouched since 2026-11-26), `footprint` (untouched since 2026-12-20), `mesh-mode-pre-rebase` (untouched since 2026-11-16), `mesh-settings-mock` (untouched since 2026-11-19), `mesh-shell-tests` (untouched since 2026-11-14), `mesh-shell-tests2` (untouched since 2026-11-14), `synth-stream` (untouched since 2026-10-18).

<!-- footprint-validate:results:end -->

### Old versus new

| | P7 (no session data, A as built) | P7 variant B (strict) | P12 plan's rules | P12 automatic only |
|---|---|---|---|---|
| Agreement | 95.3% | 24.3% | **96.3%** | 93.5% |
| in_main group passing | 77 t2 | 0 | 74 t2 + 3 asked | 74 t2 |
| Branches traced | 0 | 0 | 74 of 77 (commit records) | same |
| t2 bags in the plan | 89 | 0 | 82 | 82 |
| Mesh/F6 branches absent (ideal) | 0 of 11 | 0 of 11 | 5 of 11 | 5 of 11 |

### Conclusions

The hypothesis holds. With session data, 74 of the 77 present "already in
main" branches are traced by their tip commit's record and stay t2; the other
3 (`bg-output`, `p2-integration`, `subagent-delegates`) become `nobody_claims`
cards with Clean up emphasised and are never removed passively. Their tips are
hand-made `Merge branch ...` commits that no session recorded. Strict B's
collapse to 24.3% came from having no session data at all: with commit
records the rule costs 3 clicks, not 77. The "automatic only" score (93.5%)
is the honest price of Drew's decision: 3 branches that P7 counted as passes
now wait for a click. 12 of the 13 branches missing from the clone are
`worktree-agent-*`; had their objects survived, the name rule would trace
them even without a commit record.

**Mismatches, diagnosed** (same four as P7, now 3 fail and 1 pending)

1. `delegate-runs`, `vitest-orphan-guard` (expected a card or absent, got t2):
   unchanged expected-value drift. Both are in main now and their tips are
   recorded under a session, so t2 is right today.
2. `footprint` (expected absent, got an `in_main` card needing a check): the
   scratch clone has no worktree folder, so B-live can't see its live
   session. Not a trace problem. The 14-day wait for `in_main` cards would
   remove it, as P7 recommended.
3. `mesh-mode-pre-rebase` (pending): diverged from main, waits on the T3 job.
   Its Ask is now available (the tip is recorded under a session).
4. `launchpad-pills` (pinned) was a P7 fail and now passes: its tip is in
   main and no session recorded it, so it is an in-main `nobody_claims` card
   (which the pinned group accepts) instead of t2.

**Gaps**: the touch ledger and folder hints don't fire in a folderless clone,
so those two sources are tested by unit tests and the live plan below, not
here. The clone has no reflogs (`core.logAllRefUpdates` is off), so the
bookmark rule can't fire in it either; it is covered by unit tests and, live,
by no branch today.

### Live plan with the same Data Service

`mads footprint plan --json --data http://localhost:17999` over all watched
repos (4 repos with bags): 50 bags: t2 13, card 10 (in_main 5, still_going 4,
nobody_claims 1), absent 20, t1 7. The 13 t2 bags are traced by ledger 7,
commit 4, harness name 2 (the two twinctl `worktree-agent-*` pointers). The
one `nobody_claims` with `in_main` is twinctl `migrate-twincore`.
