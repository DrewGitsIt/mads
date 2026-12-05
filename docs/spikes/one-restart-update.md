# Spike: one restart for services and app (decisions 27-32)

Branch `spike-one-restart` (from `prod/main` 0277d2e1), 2026-12-05. Linux only.
Spike code is not in the tree; it is kept as patches and scripts under
`docs/spikes/` (see "Reproducing").

Question: how does ONE restart cover both layers?

- **A. Switch, then relaunch.** `mads up` does today's in-place switch (stop,
  backup, flip `current`, exec, health check, rollback). When it reports done,
  the shell relaunches itself once.
- **B. Relaunch, then switch at start.** The shell swaps its file and quits.
  The new app's start does backup + flip `current` before starting services;
  health check and rollback move to startup.

## Recommendation (short)

**Take A, with four fixes. Add B's mechanism only as a startup safety net.**

1. The time difference is small. With the local mesh gate fixed (below), the
   whole flow measures **A about 2.9 s, B about 2.2 s** from "go" to a rendered
   window, both far under the 10 s target. Without that fix A is 13 s and B is
   11 s: the target is decided by the mesh gate, not by A versus B.
2. A keeps one engine for every host. A host with no shell (headless, or a
   remote update to a device nobody has the app open on) must still switch in
   place, so B would be a second code path, not a replacement.
3. A fails safe. If the new services fail health, the old window and old
   services are still there (measured: old services answering again 0.7 s after
   the switch began, old window alive), and nothing was relaunched or swapped.
   In B the window is already gone, and the user lands in the new app on old
   services.
4. B's one real gain is one fewer services stop/start, about 0.65 s measured.

Required with A: (a) fix the mesh gate; (b) do not relaunch until
`update.switched` is in the event log (A as described loses it: 0 of 3 runs
wrote it); (c) run every prompt before the countdown; (d) an app-start
watchdog in the relaunch helper (nothing detects "new app never opens" today).
Details below.

## 1. Timing

Where: this machine (pop-os, 16 cores, NVMe, page cache warm), everything in a
temp HOME and MADS_HOME on random high ports. Two builds of the worktree
stamped `v9.0.1` and `v9.0.2`, installed with `mads versions install`
(`scripts/build.sh`). Tiny database. No peers. These are floors: a real home
has real sessions to stop, a bigger DB and peers.

How: `docs/spikes/one-restart-scripts/measure.py` writes a switch request
(`mads versions install DIR --apply --now`), polls the Router `/health` and
`run/up.json` every 20 ms, and reads millisecond stamps I added to `mads up`'s
log (`one-restart-instrumentation.patch`, not committed to the tree).
`electron-e2e.mjs` drives the real dev Electron shell (`ui/`, Electron 44.5,
**window hidden**, see limits) over CDP and stamps "React root rendered".

### 1a. Components (seconds, n = 5 unless noted)

| Step | Measured | Notes |
|---|---|---|
| Request pick-up by `mads up` | 0 to 2 (avg 1) | 2 s poll of the request file (`upPollEvery`); 0.86 to 0.98 in my runs. Avoidable: the shell can kick it |
| Services stop (mesh, router, update, data) | 0.08 to 0.10 | idle, no sessions |
| DB backup (copy + fsync) | 0.18 to 0.21 | near-empty DB. `cp`+`sync` of a 50 MB file 0.30 s, 200 MB 0.53 s (about 2 s per GB) |
| `store.Switch` + exec | under 1 ms | "SPIKE exec" and "cmdUp entered" stamp the same ms |
| New `mads up`: start to router healthy | 0.60 to 0.61 | data, router, mesh, each waited on a 200 ms poll (`waitHealth`, `waitMesh`): about 0.2 s of quantisation |
| Local Mesh Service gate, no mesh network chosen | 0 | `meshBefore.Answering` false: no gate |
| **Local Mesh Service gate, mesh chosen (Tailscale)** | **10.04** (5 of 5) | see 1c. Real machine measured about 20 s |
| Same gate, router cache fix + mesh debounce fix | 1.0 (5 of 6; 6th ran with 0.0) | patches below |
| Same gate, router cache fix only | 5.02 (3 of 4; 1 ran with 0.0) | the mesh's own 5 s debounce shows |
| Down to done, no mesh | 0.87 to 0.92 | one switch, end to end |
| Down to done, mesh chosen, unpatched | 10.91 to 10.96 | |
| Down to done, mesh chosen, both fixes | 1.89 (typ.) | |
| Electron process, bare (mini app): spawn to `did-finish-load` | 0.05 to 0.08 after ready; 0.31 whole run incl. exit | |
| Dev shell: spawn to bundled install checked (`versions list` + `install` no-op) | 0.25 to 0.29 | `versions list+install` alone: 0.05 (0.16 first) |
| Dev shell: spawn to React root rendered, cold services | 1.18 | includes `mads up` 0.7 |
| AppImage mount (v0.1.0 file, `--appimage-mount`, n = 3) | 0.021 | the mount is not the cost; the file just written is in page cache |

### 1b. End to end with the real shell (n = 3 each, seconds)

"Go" is the instant the request is written (A) or the old shell is told to
quit (B). "Back" is a rendered React root in the new window.

| Case | Window up, services switching | Window gone | Go to back | Raw |
|---|---|---|---|---|
| A, no mesh | 1.81 to 1.89 (incl. 0.93 to 0.98 pick-up lag) | 0.98 to 1.01 (quit to rendered) | **2.82 to 2.88** (1.87 after pick-up) | done 1851/1814/1865 ms, relaunch 979/1009/979 ms |
| B, no mesh | 0 | 0.98 to 1.00 total (old shell exit 0.124, then new shell) | **0.98 to 1.00 + backup 0.2 = about 1.2** | window back 999/991/982 ms |
| A, mesh chosen, unpatched | 11.8 | 0.99 to 1.14 | **12.8 to 13.0** | done 11834/11795 ms |
| B, mesh chosen, unpatched | 0 | whole | **11.07 to 11.09** | |
| A, mesh chosen, both fixes | 2.77 to 2.80 | 1.0 | **3.78 to 3.80** (2.9 without the pick-up lag) | |
| B, mesh chosen, both fixes | 0 | whole | **2.01 to 2.16, + 0.2 backup** | |

How B was emulated: quit the old shell (SIGTERM, which stops the services
through `stopUp`), start a new shell whose bundled version is newer. Its
existing start path (`installBundled` then `decideSwitch`, `ui/electron/services.ts`)
flips `current` and starts `mads up`; I set `MADS_UP_SWITCHED_FROM` and
`MADS_UP_MESH_BEFORE` by hand so the post-switch health gate and rollback run.
The 0.2 s backup is added from 1a: today that path takes none.

A's window-gone time is only the relaunch (about 1 s). B's whole span is
window-gone. In A the window is open but disconnected for the switch itself
(0.9 s without the gate).

Read this as: A costs one extra services stop/start (0.09 + 0.6) and the 0 to 2 s
pick-up; B does not. The gap is 0.65 to 0.8 s.

### 1c. The mesh gate is the 10 to 20 s, and it is not the peer hello

The design doc attributes the 27 s switch to `upPeerHelloWait` (10 s) and
`upMeshAnswerWait` (20 s). Reading the code and measuring:

- Peer hellos already run in a goroutine after the ready line (`up.go`: "Not
  waited for: the window is on its way back up meanwhile"). They cannot delay
  done. I could not reproduce a peer delay; I had no paired peer, so a slow
  *peer* is not measured.
- What costs 10.04 s (5 of 5 unpatched runs) is `requireLocalMesh`, because the
  Router answers "not answering" for exactly one `selfCacheFor` (10 s,
  `services/router/internal/mesh/pairing.go`): the new Mesh Service's first report
  is "reachable at nowhere" (it reports before its settings load); the Router
  caches that for 10 s, and `requireLocalMesh` polls `/devices/self` against
  that cache. A second cost sits behind it: the Mesh Service's report debounce
  is 5 s (`netloop.Debounce`), so the real address report follows the "nowhere"
  one by up to 5 s. On a real machine with more addresses and a slower
  `serviceAnswers` dial, 20 s is two of these.
- Fix (spike patches, both tiny): cache a report with no addresses for 0.5 s
  instead of 10 s (`one-restart-router-selfcache.patch`, 4 lines), and lower the
  report debounce (`one-restart-mesh-debounce.patch`, 1 line; or send the first
  non-empty report at once). Result: 1.0 s gate instead of 10.04 s.
- Side finding: `waitHealth` and `waitMesh` poll every 200 ms. 50 ms would give
  back about 0.15 to 0.25 s of the 0.6 s start.

## 2. Rollback

Measured with a v9.0.3 whose `data` exits 1.

- **A, services fail health.** `mads up` of v9.0.3 exits during start; its
  `rollBack` flips `current` back and execs the old `mads up`. Phase
  `rolled_back` is written 1.43 to 1.45 s after the request; old services answer
  again at 1.64 to 1.66 s (about 0.7 s of rollback). The old window is still
  there and rendered (`root` has its child), services report v9.0.1.
  Nothing was relaunched. The app file was not yet swapped, if the swap is
  ordered after done (recommended).
- **B, services fail health.** Window back at 1.22 to 1.23 s, new app on old
  services (rolled back). Works, but: (i) the new app is up and stays; (ii)
  every later app start runs `installBundled`, `decideSwitch` sees "bundled
  newer than current" and tries the failed version again, because the shell
  keeps no "this version failed" memory (only `mads up` has `envRolledBack`, and
  only for that process); (iii) `up.json` is cleared by the old `mads up` at
  quit (measured: gone after quit), so the request's `By` and `RequestedAt`, the
  milestone key and the message "rolled back, because ..." all need persisting
  somewhere new.
- **New app never comes up** (AppImage swapped fine, window never appears). Same
  in A and B: no code notices. The relaunch helper (`relaunch.ts`) `exec`s the
  new app and is gone. Proposal: the helper stays alive as a watchdog; the new
  shell writes `run/shell-ready.json {version, pid}` after the first
  `did-finish-load`; if absent after N s (say 30), the helper restores the kept
  `<name>.previous` (the hard link `installAppImage` already keeps) and starts
  it. The old shell then finds `current` newer than its bundle and keeps it
  (`decideSwitch` never downgrades), which is fine because the service-side
  shell_api check still holds. Nothing here is measured, it is design.
- **Unplanned order is today's hole.** If a new app starts while `current` is
  older (app swapped first, user quits during the idle wait), `installBundled
  --switch` flips `current` with no DB backup and no rollback. That is
  existing behaviour, and it is the one place B's mechanism earns its keep.

## 3. Where the prompts go

What the shell knows before it has acted (`ui/electron/appUpdate.ts`):

| Platform | Known beforehand | Not knowable beforehand |
|---|---|---|
| AppImage | `fsp.access(dir, W_OK)`; no prompt ever | |
| deb | kind, `helperTrusted()` (root-owned helper), whether `pkexec` exists (ENOENT on spawn) | whether a polkit agent is running and whether the user will type the password |
| mac | `defaultMacDeps.writable(bundle)`: bundle and folder writable | whether the user will approve the `osascript` admin dialog |

Rule: nothing may prompt during or after the countdown. So:

- The *Update* click starts a **prepare** step that does everything that may
  prompt, **before** "waiting for N sessions" and before the countdown:
  - deb: run `pkexec /usr/lib/mads/install-update` right away (today's
    asynchronous install). 127 (no agent) or ENOENT: stop with the download
    link, nothing changed. 126 (cancelled): abort the whole update, nothing
    changed.
  - mac not writable: the admin dialog at click, same rule.
  - AppImage: no prompt; read-only folder shows "can't update here" on the
    button before the click.
- After the countdown only unprivileged steps remain: services switch, then the
  AppImage rename, then relaunch.
- Catch: for deb and for mac-with-admin the app is on disk new while the old
  app and old services run during the idle wait (hours). That is the unplanned
  order above, so the startup safety net (section 5) is required for these
  two.
- Catch 2: **remote updates cannot prompt**. A deb or non-writable-mac host has
  nobody at the keyboard; pkexec would wait out `DEB_INSTALL_TIMEOUT_MS` (15
  min). Remote updates there should switch services and leave the app update
  pending for the local user. This is a product call: say so in the About card.

## 4. Remote updates and the milestone events

The events are written by the Update Service's watcher from `run/up.json`
(`services/update/internal/api/events.go`, `DefaultWatchEvery` 2 s), once per
key `phase|requestedAt|from>to` in `run/update-events.json`.

- **A as described loses `update.switched`.** I relaunched right after phase
  done (20 ms after, as "as soon as it reports done" says) and queried the log:
  `update.switched` events = **0, 3 of 3**. Cause: the watcher polls every 2 s;
  the relaunch quits `mads up`, which clears `up.json` at exit (`ClearState`),
  and the new `mads up` is not a switch, so it writes none. Gate the relaunch:
  the shell waits until the Update Service reports the milestone (add
  `milestones` to `GET /update/status`, or let `mads up` post a tick to the
  Update Service the moment it writes done). Cost: up to 2 s today, about 50 ms
  with a kick. Without a kick that wait would double A's disadvantage.
- `update.requested`, `update.staged`, `update.waiting` are written before the
  switch and are unaffected.
- **B**: the state must survive the app quit (the old `mads up` clears
  `up.json`): persist the request until the new start reads it, with a mode the
  old supervisor ignores (otherwise its 2 s poll would act on it during the
  quit), and persist `meshBefore` too (it is taken from the running services,
  which are gone by then). Then `writeReadyState` carries it as now.
- **Decision 32's remote countdown**: needs a phase between waiting_idle and
  switching (say `countdown`, with a deadline), the shell acks or cancels, and
  `mads up` proceeds alone when no shell answers (headless host, or a window
  that is closed). `up.json.app` (present when a shell started `mads up`) says
  which. This is the same in A and B.

## 5. Code, roughly (A with fixes)

| Area | Change | Size |
|---|---|---|
| `services/router/.../pairing.go` | short cache for an empty report | about 5 lines |
| `services/mesh/.../netloop.go` | first non-empty report not debounced | about 5 lines |
| `cmd/mads/up.go` | 50 ms health polls | few lines |
| `pkg/upctl`, `cmd/mads/up_switch.go` | `countdown` phase + deadline + ack/cancel; switch right away when no shell | about 100 lines + tests |
| `cmd/mads/up.go` | startup safety net: record `run/last-start.json {version}`; if `current` differs and this is not a switch, backup first and treat the old version as the rollback target | about 60 lines + tests |
| `services/update/.../events.go`, `api.go` | kick on done; `milestones` in status; app-install split into prepare / commit | about 150 lines |
| `ui/electron/main.ts`, `appUpdate.ts`, `relaunch.ts` | prepare at click, countdown, ack, commit swap, gate on milestone, relaunch; watchdog helper and `shell-ready` file | about 250 lines |
| `ui/src` | countdown panel, About states, "Updated" notice; remove the multi-step banner | 300+ lines with tests |

About 800 lines plus tests. B would need most of the same plus: a pending
request with an ignore-me mode, persisted mesh snapshot, a startup-apply
path in every launch, a "failed version" memory in the shell, and still the
current in-place switch for headless hosts.

## 6. Other options considered

- **C: A with service adoption.** After the in-place switch, the old shell
  quits without stopping `mads up`, and the new shell's `mads up` reuses the
  running services (the reuse path exists: `upReuseDecision`). Saves the second
  stop/start (about 0.7 s). Not recommended: services would outlive the app
  that owns them, `mads up` does not stop what it reuses, and the old
  supervisor would linger. Not measured. Worth revisiting only if 2.9 s matters.
- **D: switch before the window closes, but swap the file only on success**
  (this is A, with the app swap ordered after done). It is the A I recommend.
- **E: always switch at app start (B), forget the in-place path.** Rejected:
  headless hosts and remote updates need the in-place path.

## 7. macOS: reasoned, not measured

From `appUpdate.ts`: `installMac` unzips with `ditto -x -k`, checks the new
bundle's version, then swaps by script (`ditto` to a temp name beside the
bundle, old to `<name>.previous`, new into place), directly when writable and
through `osascript ... with administrator privileges` otherwise. Relaunch is
`app.relaunch()` plus `app.quit()` (no helper: the bundle path is fixed and
writable, so Electron's relauncher can run).

What must be measured on a Mac (arm64 and x64):

1. Total from countdown end to window back, A and B, with the signed,
   notarized build. Expect the same shape as Linux.
2. First launch of a replaced, notarized bundle: Gatekeeper and XProtect
   assessment time. The zip comes from the Update Service (Go `http`, no
   quarantine attribute), so there should be no dialog; verify.
3. First exec of each newly signed Go binary (hardened runtime): amfid and
   syspolicyd add latency per binary; five or six of them are started on a
   switch.
4. `ditto` copy time for about 200 MB, and whether replacing a bundle under a
   running app is safe on APFS (the running process keeps its inodes, as Squirrel
   relies on).
5. App translocation: an app run from a read-only translocated path must not
   think it can swap (`writable` is false there; the prompt would also name the
   wrong path).
6. The admin dialog: whether it appears over a countdown, and whether the
   system allows two (one for prepare and one for commit). My plan is one
   prompt, at click, doing the whole swap.
7. `app.relaunch()` gap: how long the Dock icon shows no window.
8. Whether a windowless running app (macOS keeps it alive) can show the
   countdown at all; if not, the update waits or switches without one.

## 8. Limits of these numbers

- Dev shell (`electron .`), not the packaged AppImage; the window was
  **hidden** (`show: false` through a spike-only env var). Electron 44 crashed
  with SIGSEGV under `--ozone-platform=headless` here, and there is no Xvfb or
  Xvnc on this machine, so I did not open visible windows on the live desktop.
  "Rendered" is a populated React root over CDP, not a first paint. Add the
  compositor map time (tens of ms; unmeasured).
- Tiny DB, no running sessions, no peers, page cache warm.
- Real AppImage relaunch goes through the helper script (polls every 0.2 s) and
  the AppImage runtime; the helper adds 0 to 0.2 s. The runtime's mount is
  measured at 0.02 s only; a cold boot of a 165 MB image was not measured.
- Mesh gate measured against Tailscale on this machine (service answering on the
  tailnet address), one local Mesh Service, no peer.
- The design doc's real-machine figures (services back at 6 s, done at 27 s)
  include real sessions, a real DB and 2 peers. My floors (0.9 s, 10.9 s) say
  the 10 s gate is the cause of the gap, not the peers.

## 9. Open risks

- The mesh gate fix changes cache semantics in the Router; confirm nothing else
  reads `selfMesh` expecting 10 s stability. The one-line patch is the smallest
  thing that worked.
- A slow real peer was not measured; reading the code says it is off the
  critical path, but nothing here proves a peer cannot slow the Router.
- Services stop time with real idle sessions: `sweepChildren` signals every
  session and pipeline child; the stop grace is up to 5 s. Not measured.
- deb: replacing `/opt/mads` under a running Electron may break lazy loads in
  the old process during the idle wait (design says it works; not verified on a
  real deb).
- The prompt-first order leaves the app new and the services old for as long as
  the idle wait lasts. The startup safety net covers a quit in that window, and
  needs its own test.
- Remote update on a host that needs a prompt (decision 25 versus decision 21):
  needs a product answer.
- Exactly-once under a crash between event append and marker write is as
  before (repeats rather than loses); not changed by this.

## Reproducing

All under `docs/spikes/one-restart-scripts/` (paths are this machine's; edit
the first lines). `build.sh` builds `v9.0.1` and `v9.0.2` into
`/tmp/spike1/dist`; `build3.sh` makes the broken `v9.0.3`;
`measure.py N [MESH=1]` times the headless switch; `electron-cold.mjs` and
`electron-e2e.mjs A|B` drive the dev shell (they need `ui/node_modules` and
`ui/dist` built, and `ui/electron/main.ts` patched as in
`one-restart-instrumentation.patch`, which also holds the `mads up` stamps).
The two fix patches apply to a clean tree. Everything ran under temp HOME and
MADS_HOME on random ports; each run's work dir was removed; nothing touched
`~/.mads`, `~/.config/mads-ui`, ports 17373 to 17380, or the live app.
