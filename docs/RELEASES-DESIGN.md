# Releases, version stamping, self-update and version checks across the mesh

**Status:** R0 (CI green, 891f4da3), R1 (version stamping and reporting),
R2a (the Go release pipeline: tarballs, manifest, signing, workflow), R2b
(Linux AppImage and deb, shell bootstrap), R3a (install layout), R4 (self-
update of the services layer), R4b (the app updates itself), R5 (versions
across the mesh) and R6 (remote updates on the host-action runner) built; the rest is the agreed design. The
packaged AppImage was launched end to end on 2026-12-02 (see R2b's "Launch
test"), and R4 updated v0.1.0-rc.2 to rc.3 from published releases (see
R4's "Release test").
**Date:** 2026-12-01.
**Driver:** Drew.
**Builds on:** `docs/REBUILD-SPEC.md` §14 (installation and updates),
`docs/MADS-WORK-ITEMS.md` W7.2 / W7.5 / W7.7, `docs/MACOS-PORT-DESIGN.md`,
`docs/MESH-AUTH-DESIGN.md` (grants), `docs/SIGNIN-ANYWHERE-DESIGN.md` (the
host-runner pattern R6 reuses).
**Out of scope:** agent harness versions and updates. Those are a separate
workstream with its own design. This doc gives it one thing: a real mads
version to send as `clientInfo` (see R1).

## Decisions so far (Drew, 2026-12-01)

1. **Distribution:** a packaged Electron app (electron-builder) with the Go
   services shipped inside it.
2. **Hosting:** GitHub Releases on the public `DrewGitsIt/mads` repo.
3. **Versions:** standard semver tags (`vMAJOR.MINOR.PATCH`).
4. **Dev checkouts use the same versioned layout** as a release install, so
   syncing your own devices uses the same machinery.
5. **A version mismatch between peers only warns.** `mesh_api` stays the
   hard compatibility gate.
6. **Apple Developer ID:** leaning yes. One $99/yr Apple Developer Program
   membership covers iOS App Store distribution and Developer ID signing plus
   notarization for macOS. The certificates differ per platform; the
   membership doesn't.
7. **Uncommitted changes mean active work (O2, settled 2026-12-01).**
   - A build with edits to tracked files is stamped `-dirty`, from
     `git describe --tags --dirty`.
   - It is never treated as matching a clean build, or another dirty build of
     the same commit, because nothing says their code is the same.
   - On the mesh it reads as a neutral "active work" state, separate from
     the version-mismatch warning.
   - It is never offered as an update target, used as a rollback target, or
     switched automatically.
   - Untracked files don't count: `git describe --dirty` ignores them, but
     Go's `vcs.modified` doesn't, so Go's flag is not used for this. Every
     binary on Drew's workstation is `vcs.modified=true` only because of
     untracked mockups under `docs/`.
   - This follows standard practice: GoReleaser refuses to release from a
     tree with uncommitted changes, and semver ignores build metadata when
     ordering versions, so `+dirty` doesn't make a build newer or older.

8. **Services update independently by capability, together by convention
   (O1, 2026-12-01).**
   - Each service must stay backwards-compatible with its neighbours'
     previous release, so updating one service or all of them is a
     non-event.
   - A debugging build of one service must not force any other service to
     update.
   - A release still ships and installs all services together.
9. **Rollback across a schema migration is the operator's call (O4).**
   mads warns that the database was migrated, and doesn't block. Some
   migrations, such as new columns with no data in them yet, roll back
   cleanly.
10. **Remote updates install published releases only (O5).** No remote
    builds from source, so every device runs something identifiable.
11. **Apple Developer Program: individual membership (O6).** The signer
    shown to users is Drew's own name.

12. **Release tooling: shell scripts, not GoReleaser (O3).**
    - `scripts/release-gate.sh` stays the gate.
    - One or more new scripts build the release, with the gate as their
      first step.
    - An audit on 2026-12-01 found the gate mature as a check but
      producing nothing a release needs: no version stamping, only native
      builds of 5 of the 6 programs (others build `cmd/mads` to
      `/dev/null`), no `mesh` or `ui/dist`, no archives, checksums,
      signing, upload or Electron packaging.
    - GoReleaser would have covered only that generic half. Electron
      packaging, signing nested macOS binaries and `pkg/update`'s manifest
      are custom either way.
13. **Linux ships AppImage + .deb + a CLI services tarball (O7).**
    - **AppImage:** for any distro. It needs `libfuse.so.2`: stock Ubuntu
      24.04 users must `apt install libfuse2t64`, and it runs without the
      window sandbox on Ubuntu 24.04. electron-updater replaces it in place.
    - **.deb:** for Debian/Ubuntu/Pop. It declares its dependencies,
      installs the sandbox fix and a menu entry, and electron-updater
      updates it through `pkexec`/apt (needs the root password). Linux
      packages aren't signed, so the update must be verified against the
      signed manifest.
    - **CLI services tarball:** for headless machines such as the Spark.
14. **Release signing: plain Ed25519, plus attestations and an approval
    step (2026-12-02).**
    - **One key format for both layers.** electron-builder signs its own
      `latest*.yml` update manifests with Ed25519 keys (PEM, PKCS#8), and
      electron-updater rejects a manifest that doesn't verify against the
      keys built into the app. mads's own `manifest.json` is signed with
      the same kind of key, using `openssl pkeyutl -sign -rawin`, and
      verified with Go's standard library (`crypto/x509` +
      `crypto/ed25519`), so `pkg/update` adds no dependency. A local test
      on 2026-12-02 confirmed an openssl signature verifies in Go and a
      one-byte change fails.
    - **Not minisign.** Minisign (Tauri, Zig) would be a second key format
      next to electron-builder's, and verifying it in Go needs BLAKE2b
      from outside the standard library.
    - **Several trusted keys** are built in, so a key can be rotated: sign
      with the new key while the old one is still trusted, then drop it.
    - **Downgrade and freeze protection:** the signed manifest carries the
      version and publish time. The updater refuses a manifest older than
      the installed release unless the user is rolling back on purpose,
      so an old, validly signed manifest can't be replayed.
    - **Build provenance:** the release workflow also runs
      `actions/attest-build-provenance`, so anyone can check an artifact
      with `gh attestation verify`. The updater doesn't depend on it
      (sigstore-go is heavy and needs Sigstore's trust root).
    - **Approval:** the signing job runs in a protected GitHub environment
      (`release`) that waits for Drew's approval, so pushing a tag alone
      can't produce a signed release. The private key is a secret of that
      environment only.
15. **Update checks: at start and about daily, on by default (revised
    2026-12-04; first version: Settings open and the button only).**
    - **When:** the Update Service checks the manifest when it starts and
      then about every 24 hours, with ±2 hours of jitter so devices don't
      call in together. Settings → About's "Check for updates
      automatically" (`update_auto_check`; absent means on, read live at
      each check) turns it off. Opening Settings and the *Check for updates*
      button also check.
    - **Which manifest:** the automatic check is the same check a click
      makes. It uses whatever manifest URL is in force: the stored URL with
      the `developer` flag on, otherwise the stable default. So behaviour is
      identical with or without the flag; only the releases checked against
      differ.
    - **What a check does:** it records the newest known release, which
      keeps the paired-device badges current. A dev build checks too, so it
      can offer its peers the newest release, but never offers itself an
      update. A check only reads the manifest; downloading and switching
      start only from a click.
    - **How the UI shows it:** it re-reads the local `/update/status` when
      its window regains focus (no network call), and shows an available
      update as:
      - an info-blue dot on Settings;
      - a one-time-per-version toast (*Update*, *What's new*, *Later*);
      - expanded release notes in About;
      - a *What's new* action after updating.

      Other devices being behind never lights the dot; that stays in Paired
      devices. Built in `da19e998` and `c7bdf9b3`.
16. **Idle means no agent mid-turn and no pipeline task running.** Open
    sessions don't count: they resume after a restart. Until idle, the UI
    shows "mads vX ready, restarts when idle (N working)" with *Restart
    now* and *Later*.
17. **Stable releases only; prereleases by URL.** The check reads
    `releases/latest/download/manifest.json` (which never serves a
    prerelease). To try a release candidate, point the manifest URL setting
    at that release's own `manifest.json`.
18. **R4 updates the services layer only.** The Electron app (R4b, later)
    shows a "new app version" notice linking to the release when the
    manifest lists a newer app package. AppImage self-replacement and the
    deb's `pkexec apt` path come with R4b (built: see "As built (R4b)").

### Decisions for R4b, R5 and R6 (Drew, 2026-12-02/03)

19. **A separate Update Service (`services/update`) owns updates.** It
    checks and verifies manifests, downloads and stages releases, and
    writes switch requests. The Router keeps the public `/update/*` routes
    and passes them through, so it no longer links the trust code
    (`pkg/update`). `mads up` still does the switch. Reason: a clean
    separation of what routes and what installs, which agents working in
    the repo can see and keep. A spike on 2026-12-02 (branch
    `spike-update-svc`) measured the cost:
    - code: 18 files, +713/−189, and the Router lost 442 lines;
    - runtime: 10.5 MB RSS idle, 3.5 MB gzipped in the tarball, healthy in
      2–3 ms;
    - startup: `mads up` 0.21 s slower, only because the start is serial.

    It's accepted on three conditions:
    - the Update Service isn't critical: a crash restarts it with backoff
      and doesn't stop mads;
    - it starts in parallel with the other services;
    - test signing keys are injected only by a build tag, never by a
      runtime flag in a release binary.

    The busy count stays Router knowledge, read back through an internal,
    mesh-Deny route.
20. **One update covers both layers.** One *Update* stages the services and,
    when the manifest lists one for this platform, the app package.
    Services switch when idle; the app is replaced on disk and finishes on
    the next launch, with the previous app kept for rollback.
21. **App installs per platform.** Whatever the platform, success is
    judged by the version installed afterwards, never by an exit code.
    - AppImage: an atomic rename, with no prompt.
    - deb: an explicit *Install* button runs `pkexec` (polkit's standard
      admin prompt, which electron-updater's DebUpdater also uses):
      - asynchronously, never on quit;
      - judged by the installed version, not an exit code;
      - falling back to the download link when no polkit agent exists.
    - macOS: replace the bundle, and ask for an admin password through the
      system dialog only when the user can't write it. This is what
      Squirrel.Mac/ShipIt does. It's tested once R2c signing exists.
22. **`shell_api` is checked now.** It is the contract between the
    Electron shell (window, terminals, the `window.mads` bridge, token
    injection, service bootstrap) and the UI the Router serves. The shell
    reports its own value; a UI that needs a newer shell says "update the
    app".
23. **After every services switch the open UI reloads itself**, behind a
    banner that looks the same whether the update was local or remote.
    - Bug found on 2026-12-02: the open window kept running the old bundle
      after rc.2 to rc.3, and 16 of rc.2's 61 UI assets no longer exist in
      rc.3, so a lazy route could fail to load.
    - The banner, pending switch included, is app-wide, not only in
      Settings.
24. **R5:** "newest release known" is this device's own last verified
    check, kept on disk. The switch's health check requires the local Mesh
    Service to answer (else roll back); a peer hello that fails only warns.
25. **R6: one generic remote-action runner**, pulled out of sign-in from
    any device. It binds an action to the device that started it, records
    it in the activity log, and revokes it on a grant drop.
    - Sign-in moves onto it, and its tests are the regression suite.
    - The harness workstream's remote actions reuse it.
    - Remote updates are one request ("stage `{version}`, then switch when
      idle"), at admin level, for published releases only.
    - There's no remote *Restart now*. The host still decides when to
      switch.
26. **Progress is durable milestone events in the host's own log**,
    read by the requester through the host's event stream. The host never
    pushes to the requester:
    - mesh grants are one-way, so a push would need a reverse grant;
    - a requester may be asleep;
    - the host's Router (and any in-memory action state) restarts during
      the switch, but its events survive in its database.

    The milestones are `update.requested {version, by}`, `update.staged`,
    `update.waiting {busy}`, `update.switched {from, to}` and
    `update.rolled_back {from, to, reason}`. They're visible to whoever
    can view the host. The runner's starter-only long-poll remains for
    live detail that mustn't reach the log, such as sign-in prompts or a
    download percentage.

### Decisions for one-click updates (Drew, 2026-12-04)

Drew's goal, after updating pop-os, the Spark and the MacBook to v0.1.0
by hand: "What feels off in the update process: lots." The target flow:

1. A dot on Settings says an update exists.
2. A quick link, or About, is where you act on it.
3. About shows this version, the latest, and a preview of the notes.
4. One *Update* button.
5. Progress while it works, and a warning (a countdown) before the app
   restarts.
6. The app comes back saying it worked, a few seconds after the click.

Today, against that flow:
- the update is spread over *Download*, *Restart when idle*, *Restart
  now*, *Later* and, for an app, *Install*;
- it restarts twice (services, then the app);
- the multi-step banners can't all be dismissed.

Measured on pop-os, rc.16 to v0.1.0: the services were back 6 s after
the request, and the switch was marked done 27 s after it. In CI, with no
mesh network, the same switch takes about 2 s. The spike
(`docs/spikes/one-restart-update.md`) found the delay isn't the peer
hellos, which already run after ready. It's the wait for the *local* Mesh
Service to answer (`requireLocalMesh`): the Router caches the new Mesh
Service's first "listening nowhere" report for 10 s, and the Mesh Service
debounces its real report by 5 s. That is a steady 10 s on every switch
with a mesh network. The download, 40 MB of services plus about 165 MB of app, comes
before all of that.

27. **Updates download in the background, on by default.** When a check
    finds a newer release, the Update Service stages it (services, and the
    app for this platform) without a click. The dot appears once it's
    staged, so *Update* only has to switch. A setting beside "Check for
    updates automatically" turns this off, for metered connections. This
    revises decision 15's "downloading starts only from a click". Cost:
    about 200 MB of disk and bandwidth per release.
28. **One button: *Update to vX*.**
    - It replaces *Download*, *Restart when idle*, *Restart now*, *Later*
      and *Install*.
    - While still downloading, it's disabled under a progress bar.
    - With nothing to switch here (no `mads up`), it says why instead (see
      "No switch without `mads up`").
29. **An update always waits for running work.** It never interrupts an
    agent mid-turn or a running pipeline task; decision 16's idle rule
    stands.
    - After the click, About shows "Waiting for N sessions to finish…", with
      the count live and a *Cancel*.
    - There's no *Restart now*, locally or remotely. This replaces decision
      16's buttons.
30. **One restart for both layers, after a short countdown.**
    - Once idle, a small panel says "mads restarts in 3…" with *Cancel*.
    - Then the app file is replaced, the services switch, and the app
      relaunches once.
    - The window comes back on the new version with a dismissible "Updated
      to vX ✓ · What's new".
    - This replaces decision 20's "the app finishes on the next launch" and
      decision 23's reload banner. The reload is part of the relaunch.
31. **The health check that can roll back stays local and short.**
    - Before the switch is called done: the local services healthy and the
      local Mesh Service answering (decision 24).
    - Peer hellos are checked after the window is back, and only warn
      (in Paired devices, not in the update notice).
    - Target: under 10 s from the countdown's end to the window being back.
      The spike measured about 3.8 s on Linux with the mesh gate fixed:
      the Router must not cache a "listening nowhere" report, and the Mesh
      Service's first report at start must not be debounced.
32. **Notices are small and all dismissible.**
    - The dot and About are the only persistent signals; dismissing never
      loses the update.
    - The once-per-version toast, the countdown, "Updated ✓", the rollback
      notice and the remote-update notice all have an ×.
    - The multi-step update banner goes away.
    - A remote update shows on the host as "laptop is updating this device
      to vX · waits for N sessions", then the same countdown, which the
      host's user can cancel.

Open, to settle while building:
- **Where the single restart happens.** The spike recommends switching
  in place first and then relaunching the app (option A). Headless and
  remote hosts need that path anyway, and a failed switch leaves the old
  window working. Its conditions:
  - the relaunch waits until `update.switched` is in the log (relaunching
    on "done" lost the event in 3 of 3 runs);
  - the pkexec or macOS prompt comes at the *Update* click;
  - a watchdog restores the previous AppImage if the new app never opens.

  Switching at startup is kept only as a safety net. macOS timings are
  still to be measured on a Mac.
- **Platforms that need a prompt.** The deb install goes through `pkexec`,
  and macOS asks for a password when the bundle isn't writable. That
  prompt has to come before the countdown, not in the middle of it.
- **Copy for a dev machine** (a source checkout, no `mads up`): the button
  reads "Can't update here", with the reason.

Mockup: `docs/mockups/update-one-click.html`.

### As built (one-click mechanism, 2026-12-05)

The backend and the Electron main process, not the new React screens (the
Update card, the countdown panel and the "Updated" notice are the next step).
The existing About card and banner keep working, with "Restart now" gone.

- **Background download (decision 27).** `update_auto_download` (a `*bool`;
  absent means on; `UpdateAutoDownloadOn()`; not part of a profile) sits
  beside `update_auto_check`, with a "Download updates automatically" switch
  under it in About. After every check, scheduled or clicked, the Update
  Service stages what is left of the release (the services, and the package
  for the shell's kind) through the same `beginStage` that
  `POST /update/stage` uses, so "already staged" means one thing and nothing
  is fetched twice. (`services/update/internal/api/autostage.go`)
  - A dev build never stages: its check records no manifest.
  - **Decided: it stages only while a live `mads up` supervises the device.**
    Without one nothing could carry out the switch (the same device a remote
    request refuses as `not_supervised`), so about 200 MB would sit on disk
    for nothing. Staging by hand (`POST /update/stage`, `mads update stage`)
    still works there; only the switch is gated.
  - `mads up` writes `run/up.json` when it is ready, and the shell's identity
    is in it. The Update Service's first check can come before that, so its
    watcher looks again every tick (config read at most every 10 s while the
    switch is off): the offer is acted on once per (check, shell kind), and
    the shell's package is fetched when the shell shows up after the services
    were staged.
  - A failed download is not retried until the next check, a manual one
    included. The status says it failed.
  - A stage request that arrives while a download runs (the automatic one,
    when a paired device's request comes in) joins it: 200, not 409. A paired
    device that joined is named in `update.staged`.
  - `update.requested` moved from stage to apply: a background download has
    no requester yet. It is written once per pending request (a repeat of the
    same pending request says nothing; withdrawn and asked again is a new
    one). A paired device's was always the Router's runner's.
- **An update always waits (decision 29).** `POST /update/apply` takes
  `when_idle` only; `now` is a 400, for the UI and for a paired device. The
  busy count is in `GET /update/status` as `busy` (`turns`, `pipeline_tasks`)
  and, while waiting, `supervisor.switch.busy`, which is what "Waiting for N
  sessions" reads. `mads update apply` lost `--now`; `mads versions install
  DIR --apply --now` still works (it writes the request file itself, for a
  developer at a terminal), and `scripts/release-upgrade-test.sh` applies
  `when_idle` (its test device is idle). The UI's About and banner offer
  *Restart when idle* and *Later* only; `pending_request.mode == "now"` from
  that CLI still reads as "Restarting…".
- **The countdown (decisions 30 and 32).** With a shell attached
  (`up.json.app`), an idle device does not stop its services at once. `mads
  up` writes phase `countdown` (`deadline`, `countdown_seconds`: 3) and waits
  for the window's answer, then re-checks idle (work that started meanwhile
  puts it back to waiting) and switches. (`cmd/mads/up_countdown.go`)
  - The window answers `POST /update/countdown {"action":"proceed"|"cancel"}`
    (Router route, `Deny` over the mesh; `RouterClient.answerUpdateCountdown`).
    Proceed writes `run/update-proceed.json` naming the request, so a stale
    answer releases nothing. Cancel withdraws the request, as *Later* does.
  - **No answer is the bound:** `mads up` goes ahead at the deadline, 3 s plus
    4 s of grace for the window to notice (`MADS_UP_COUNTDOWN` and
    `MADS_UP_COUNTDOWN_GRACE` shorten it for tests). That covers a host nobody
    is looking at, a closed window, an older shell and a remote update. Headless
    (no shell) and a developer's `--now` skip it.
  - **Why the shell cannot quit early:** the shell acts only on `done`. A
    countdown that is cancelled never reaches `done`, and one nobody answers
    is released by `mads up` itself, so no separate "hold" IPC was needed in
    main. It blocks `mads up`'s loop for at most those 7 s.
- **One restart: option A, with the spike's conditions.** The order is: the
  click (prompts, below), *wait for idle*, countdown, `mads up` switches in
  place as before, the new `mads up` records the outcome, the shell puts the
  new app file in place and relaunches once.
  - **Decided: the AppImage is swapped after the services switch, not before
    it** (spike option D, "swap ordered after done"). Before it, a services
    rollback would leave the new app on disk over old services, and every later
    start would try the failed version again (the spike's B finding). The
    gate on an app that must come first is unchanged: a release that needs a
    newer shell is refused until its package is installed, which the existing
    auto-install does before the apply; at `done` the file is then already in
    place and the shell only relaunches. If the file can't be replaced the
    services stay switched and the old window reloads itself as today.
  - **The event ordering (spike finding b), fixed by the writer, not a timer.**
    Quitting clears `run/up.json` before the watcher's 2 s poll reads it, so
    a relaunch on `done` lost `update.switched` 3 of 3. Now the new `mads up`
    asks the Update Service to write the outcome's milestone
    (`POST /update/milestones/flush`, direct, not through the Router) the
    moment it is ready, retrying for up to 30 s, and marks the switch
    `recorded` in `up.json` once the Update Service says it is in the log.
    The shell relaunches on `done` and `recorded`, and goes on anyway after
    15 s (logging that it did). The flush and the watcher take one lock for
    check, append and marker, so the event is still written once however they
    race (tested with eight writers). Rejected: waiting a fixed time (guess),
    polling a milestones field in the status (the shell would need the token and
    a Router that is restarting). Known gap: if the Update Service is down for
    those 15 s the event can still be lost, as it could before.
  - `UpdateCoordinator` (`ui/electron/updateFlow.ts`) polls `up.json` every
    250 ms. A switch already finished when the shell started is not acted on.
    It acts only if the staged app is for the release the services just
    switched to (a developer's `versions install --apply` is not the app's
    moment), once per request.
- **Prompts at the click (task 4).** `window.mads.app.prepareUpdate()`
  (`app:prepare-update`): a deb runs `pkexec` now, a mac bundle the user can't
  write runs the admin dialog now; a cancelled prompt aborts the update and
  nothing has changed. An AppImage never prompts, a writable mac bundle
  doesn't either (both are replaced after the switch), and an AppImage in a
  read-only folder answers `blocked` up front (the services still update).
  After the countdown only unprivileged steps remain.
  - **Remote updates never prompt.** On a deb or an admin-only mac host the app
    update is left pending for the local user (logged); the services switch
    and the window reloads itself. An AppImage or writable mac host relaunches
    after a remote update, after the same countdown, which the host's user can
    cancel. This is the product call the spike asked for, made the cautious way.
  - For a deb, and a mac with the admin dialog, the new app is on disk while
    the old services run through the wait (the spike's catch). The startup
    safety net it asked for (back up and switch at app start) is not built.
- **The watchdog (task 5).** The AppImage relaunch helper
  (`ui/electron/relaunchWatch.ts`) stays alive after starting the new app in
  its own session. The new shell writes `run/shell-ready.json
  {version,pid,at}` after its window first loads the app. If a file newer than
  the helper's start naming the expected version doesn't appear in 30 s, or the
  app exits first, the helper kills the new app's session, renames
  `<app>.previous` over the AppImage, starts it with the same flags, and logs
  to `logs/relaunch.log`. Services, database and `current` are left on the new
  version; the old app never downgrades them. Tested with the helper script
  run for real against stand-in apps (ready, hung, crashed at once, stale file,
  wrong version, no `.previous`, plain `sh`).
  - **Deb and macOS (gap 2, built; `ui/electron/relaunchWatchPlatforms.ts`).**
    The same helper idea, with the recovery each kind can safely do. Both write
    `run/app-update-failed.json {version, at, reason}` when the new app does not
    report ready in 30 s, and remove it when it does. The next app to start
    reads it (`takeUpdateFailureNotice`): a marker naming the running version is
    cleared silently; one naming another version means this older app runs
    because the update didn't come up, and a dialog says so once.
    - **macOS.** The relaunch was `app.relaunch()` with no helper; it is now a
      detached shell that waits for the pid, starts the bundle with `open -n
      <bundle> --args <flags>` and watches the ready file (`open` returns at
      once, so there is no "exited early" signal, only the 30 s). On failure it
      kills what runs from `<bundle>/Contents/`, moves `<bundle>.previous` (kept
      by `planMacSwap`) back over the bundle (`mv`, and through the admin dialog
      with `osascript` if that fails: the install itself needed the same dialog,
      and a remote update never installs into a bundle the user can't write),
      and starts the old app. No `.previous`, or no way to move it: logged, a
      notification, marker left.
    - **deb: decided, recovery is "reinstall the previous .deb if we have one,
      else say so".** `apt` replaced the files, so there is nothing to rename
      back, and the previous package is not kept by apt or dpkg. The app can
      keep it for free in one case: the running version's own package is still
      under `staged/app/<version>/` when that version was itself installed by an
      earlier update (`pickPreviousDeb`; exactly the running version, never
      another). The helper then runs `pkexec /usr/lib/mads/install-update
      <prev.deb> <sha256>` (it asks for permission again, which is acceptable in
      a failure path because a deb is only ever installed with the person at the
      machine), checks `dpkg-query` says the previous version, and starts the
      old app. The root helper now passes `--allow-downgrades` for this (it still
      refuses anything but a hash-checked package named `mads`; the app never
      stages an older one). Without a kept package (a first install from a
      download), or if the reinstall is dismissed or fails: it logs to
      `logs/relaunch.log`, sends a `notify-send` notification, leaves the marker,
      and does not start anything (the new install stays: the services run the
      new version anyway).
    - **Tested** (`relaunchWatchPlatforms.test.ts`) with the real helper scripts
      run in a shell against stand-ins for the apps, `open`, `pkexec`,
      `dpkg-query`, `osascript` and `notify-send`: ready; never ready (killed,
      restored or reinstalled, old app started with the same flags); no previous;
      reinstall dismissed; a folder the user can't write (the admin fallback);
      the marker's decisions. **Not verified, needs a Mac:** `open -n` with
      `--args`, the pkill pattern against a real bundle's helpers, `osascript`'s
      admin dialog and quoting, a Gatekeeper/quarantine surprise on the restored
      bundle (it is the one moved aside, not downloaded, so it should keep its
      signature), `mv` over a bundle across volumes. **Needs a real .deb
      install:** `pkexec` with the polkit action, `apt-get install
      --allow-downgrades` of a lower local version, `notify-send` from a root-less
      detached helper, and `execPath` under /opt/mads relaunching after the
      package replaced it.
- **Remote updates (decisions 25 and 26).** The five milestones are still
  written once each. `requested` for a paired device is the Router's runner's,
  for a local one the apply's; `staged` the download's; `waiting` and
  `switched`/`rolled_back` from `up.json`, the last two now also by the flush.

End to end on Linux (`scripts/oneclickupdate`, `go test ./scripts/oneclickupdate`):
two real builds stamped v9.1.0 and v9.1.1, a real headless `mads up` in a temp
home on free ports, a signed release on 127.0.0.1, then the same with a shell
attached. On this machine (pop-os, 16 cores, warm cache, no sessions, no
mesh network, tiny database): the check 8 ms; the download 0.7 s after it with
no stage call; headless, apply to `done` and `recorded` 2.2 s (up to 2 s of
that is `mads up` picking the request up on its 2 s poll; the switch itself is
about 0.9 s); with a shell, the countdown (3 s) answered 4.3 s after the
click (the pick-up lag again, then the 3 s) and `done` 1.0 s after that, 5.3 s
from the click in all. The quit then takes 0.09 s, and the `update.switched` event is in
the log once after it. Not run: a real Electron relaunch (the coordinator needs
a packaged app; the AppImage is not built here, and a visible window would sit
on the live desktop), a deb, a Mac.

- **Pick-up is immediate (2026-12-05, gap 1).** `mads up` watches `run/` with
  fsnotify (`cmd/mads/up_watch.go`) and reads the request the moment
  `update-request.json` is created, replaced or removed; whoever writes it
  (the Update Service, `mads update apply`, a developer's `versions install
  --apply`) needs no change and no pid to signal. The 2 s poll stays as the
  fallback (no watch could be set up: logged once; or a missed event).
  Measured click (`POST /update/apply`) to `mads up` showing the request, in
  `scripts/oneclickupdate`: before, 506, 216, 972 and 217 ms (uniform in
  0 to 2 s by the poll's phase); after, 19, 8, 7 and 28 ms.
- **The relaunch is not held by the QuitGuard (gap 3).** `relaunchAfterUpdate`
  quits through `QuitGuard.quitUnattended()` (`ui/electron/pty/quitGuard.ts`)
  instead of `app.quit()`: no inspection, no dialog; it hangs up the dock
  shells (`killHost`, bounded by the host's own timeout), then quits. Decided:
  bypass, not an auto-proceed timeout. The countdown (cancellable) is the
  warning, the terminals would be lost with the app anyway, and a timeout would
  still leave an unattended relaunch idle for its length. A user's own Cmd+Q
  still asks. A dialog left open by an earlier quit does not hold it. The
  countdown panel now adds "N terminals with running commands will close."
  (`useBusyTerminals`: one `shell.inspect()` when the countdown starts, only
  when an app update will relaunch the window). Agent sessions and pipelines are
  still waited for by decision 29; only dock terminals are lost. Tested with
  fakes in `quitGuard.test.ts` (order killHost then quit, never inspects or
  asks, not held by an unanswered dialog, survives a failing host).

Not done:
- (the React UI landed: see "As built (one-click UI)" below);
- the startup safety net (option B's mechanism), clearing a consumed
  `<app>.previous`; the AppImage's watchdog doesn't write the failure marker
  (its restore starts the old app at once and the log says why);

### As built (one-click UI, 2026-12-05)

The screens of the mockup (`docs/mockups/update-one-click.html`), on top of the
mechanism above. The window's side of every state is a pure function with a
table of tests; the pieces are `features/settings/state/updateView.ts` (About),
`features/update/updateFlowState.ts` and `useUpdateFlow.ts` (app-wide) and
`UpdateNotices.tsx`.

- **About's update card (decisions 28, 29).** One primary button, *Update to
  vX*. Downloaded: "vX is ready to install", a *Downloaded* chip, a four-line
  notes preview with "+ N more" and "What's new in vX →" (the release page,
  when the manifest URL names one). Downloading: a progress bar and
  "Downloading vX… N% of M MB", the button there but disabled. After the click:
  a spinner row "Waiting for N sessions to finish…" with "mads updates as soon
  as they're idle." and a ghost *Cancel* (`DELETE /update/apply`); N is
  `supervisor.switch.busy`, polled every 2 s. A dev build, or no `mads up`,
  keeps its "can't update here" text and has no button. The two switches stay
  beneath it in the same card (a second card pushed the page 14 px taller and
  broke the geometry settings.spec "save bar" test relies on).
- **The click prompts first.** `useUpdateCheck.update()` calls
  `window.mads.app.prepareUpdate()` (deb pkexec, mac admin dialog), stops
  there on a cancelled prompt ("The install was cancelled; the app wasn't
  changed."), then `POST /update/apply {when_idle}`. A ready app package has no
  button of its own in About any more.
- **Automatic downloads off.** *Update to vX* downloads first (`POST
  /update/stage`) and applies once the stage is `staged`; the intent lives in
  the About view, so leaving About before the download ends drops it (the
  download itself carries on). A prompt at that point comes at the end of the
  download, not at the click.
- **The countdown panel (decisions 30, 32).** A persistent toast, top right,
  over any surface: "mads restarts in 3…" from `switch.deadline` (never more
  than `countdown_seconds`, whatever the clock says), *Cancel* =
  `POST /update/countdown {cancel}`. At 0 the window answers `{proceed}` once
  per request. The × only hides the panel: the request isn't withdrawn, so the
  countdown still runs out (`mads up` goes ahead at the deadline anyway).
- **Restarting.** A full-window "Updating to vX…" while the switch is
  `switching`, the Router is gone mid-switch, or the window is waiting to
  reload after the services changed (the reload-after-switch safety is
  unchanged: `reloadPolicy`, typing deferral, the stuck-reload key hint now on
  this screen). It replaces the banner's "Restarting…" step.
- **Outcomes, told once.** "Updated to vX ✓" (an 8 s auto-hiding toast with ×
  and *What's new* when the notes are known) and "Couldn't update to vX — mads
  went back to vY" (persistent, ×, *Details* opens About) come from
  `supervisor.switch` (`done` at the running version, `rolled_back`, `failed`)
  when it is under 30 minutes old, and are recorded in `localStorage`
  (`mads.update.outcome`) so a reload or the relaunched app doesn't tell them
  twice. This replaces the `mads.updatedTo` session flag, which a relaunch
  (a new process) could not carry. A window about to reload doesn't tell it:
  the new one does.
- **Remote target (decision 32).** `by` on the request or switch gives a
  dismissible "laptop is updating this device to vX · Waits for N sessions to
  finish." with *Cancel update*, then the same countdown titled "laptop is
  updating this device · restarts in 3…". The window rereads the local
  `/update/status` every 5 s while visible (every second while something is
  pending) so a request made from another device is noticed with no focus
  change.
- **Gone: the banner.** `UpdateBanner`, `updateBannerState` and
  `useUpdateBanner` are removed. The persistent signals are the Settings dot
  and About. The app's own half only gets a (dismissible) notice when it can't
  do its part alone: this mads needs a newer app, a relaunch the shell can't
  do, a failed install, a shell too old to update itself.
- **The once-per-version toast** ("mads vX is available") stays, with a ×; its
  *Update* now opens About, where the button is, instead of starting a
  download itself.
- `Toast` gained `persistent` (no timer, no timer bar) for notices about a
  state.
- Paired devices' confirm text says the host's user can cancel at the
  countdown (was "postpone it from the banner").

Tests: vitest per view-model (`updateView`, `updateFlowState`,
`updateNotes`), the hooks (`useUpdateCheck`, `useUpdateFlow`) and components
(`AboutSection`, `UpdateNotices`, `Toast`); Playwright
`update-flow.spec.ts` (ready, click, waiting count, countdown, cancel;
proceed, restarting, Updated; rolled back; remote target; no `mads up`),
`update-discoverability.spec.ts`, `update-reload.spec.ts`,
`settings-about-scroll.spec.ts`.

Not done:
- the pick-up lag and the other items listed above;
- the window doesn't show the countdown in a second app window separately
  (each window counts and answers on its own; the first answer wins, a stale
  one is ignored by `mads up`);
- nothing tells the user in the countdown panel that an app prompt was
  skipped for a remote update (host's user only sees the restart).

## The problem today

- **Every build reports `"dev"`** (`cmd/mads/version.go`). Two devices on
  different commits can't be told apart. The commit is embedded (Go's
  `vcs.revision`, and `/mesh/hello` sends it as `mads_commit`), but nothing
  compares it.
- **There are no releases.** No tags, no published files. The release gate
  (`scripts/release-gate.sh`) builds the platform matrix, but its program
  list leaves out `services/mesh`, `ui/dist` and Electron. CI on `main` has
  been failing since 2026-11-25 (`test`, `lint`, `ui-smoke`, `macos`).
- **An install is many files, but `pkg/update` swaps one.** A running mads
  is six Go binaries (`mads data router session pipeline mesh`), `ui/dist`
  (served by the Router from disk), and an Electron shell that loads the
  Router's URL (`ui/electron/main.ts:338`). `pkg/update.Apply` replaces only
  the `mads` binary and trusts a sha256 served next to it.
- **Swapping binaries in place mixes versions.** The Router starts `session`
  (and `madsbin` starts `mads`) by path, from the directory next to its own
  binary. A test (below) showed that after an in-place swap, an old parent
  starts new children. This already happens every time `make build` runs
  while mads is up, and is a likely cause of some "stale process" bugs.

## Evidence

### E1. In-place swap vs a versioned directory (Linux, Go)

The parent starts the binary next to it by path, the way the Router starts
`session`.

```
### A: in-place rename over running binary (flat bin/ dir, like today)
parent v1 tick 0 -> sibling .../A/svc:  child spawned: v2      ← mixed versions
### B: versions/<v>/ + current symlink
parent v1 up; os.Executable=.../B/versions/v1/svc
  [flipped current -> v2 while parent running]
parent v1 tick 0 -> sibling .../B/versions/v1/svc:  child spawned: v1   ← stays consistent
### after restart via symlink:
parent v2 up
### writing into the running binary in place:
cp: cannot create regular file 'A/svc': Text file busy
```

`os.Executable()` resolves the symlink, so a process keeps starting children
from its own version's directory until it restarts. On macOS, writing over a
running signed binary in place gets it killed by the kernel (the code
signature check fails); a rename onto it is safe.

### E2. Electron + Go packaged as an AppImage (electron-builder 26.18, Electron 44)

The Go binary was shipped under `extraResources` → `resources/bin/`.

```
AppImage:  {"resourcesPath":"/tmp/.mount_madspon4cNG6/resources",
            "spawn":"svc v0.1.0 at /tmp/.mount_madspon4cNG6/resources/bin/svc",
            "binDir":"NOT writable: EROFS"}
unpacked:  {"resourcesPath":".../out/linux-unpacked/resources", "binDir":"writable"}
```

A detached child started from the mount, with the app then quit:

```
app returned rc=0
3893431  00:02 ./out/madspoc-0.1.0.AppImage --no-sandbox   ← runtime lingers
3893475  00:02 sh -c sleep 12; ... /tmp/.mount_madspoWgxRzt/resources/bin/svc
after quit: exists=yes
```

What this means:

- Inside an AppImage, the service binaries live on a **read-only mount whose
  path changes every launch.**
- The AppImage runtime **keeps running for as long as any service started
  from the mount is alive.**
- So services can't be updated in place inside the app, their paths can't
  be recorded across launches (pid files, `app.sh`-style "is this the same
  install?" checks), and long-lived services would keep the app's runtime
  pinned open.

A macOS `.app` has a fixed, writable path, but changing anything inside it
breaks its signature (see the self-update research below). Both platforms
point the same way: **ship the services inside the app, but run them from
outside it.**

### E3. How comparable tools update themselves (web research, cited)

- **Desktop apps** (Electron autoUpdater, Sparkle, VS Code) download in the
  background, verify, stage, and apply on a restart the user chooses.
- **CLIs and daemons** (Claude Code's `~/.local/share/claude/versions`,
  Chrome's version folders, Codex's `packages/standalone/current`) install
  into versioned directories and switch a pointer, keeping the old version
  for rollback.
- **Trust** comes from a public key built into the app (Ed25519/minisign;
  Sparkle's `SUPublicEDKey`), not from a checksum served next to the
  download. Check the signature before parsing the manifest, and refuse
  downgrades.
- **Electron on macOS:** the `zip` target is needed for updates, and the
  update must be signed with the same Developer ID. Nested Go binaries each
  need hardened runtime plus a timestamp, and electron-builder may not sign
  `extraResources` on its own, so sign them in `afterPack`.
- **Agent work doesn't survive a restart**, so socket handoff (tableflip,
  systemd socket activation) doesn't help. The pattern that fits is Chrome's
  "relaunch to update": stage now, switch when idle or when the user says.

Sources: <https://goreleaser.com/customization/builds/go/>,
<https://goreleaser.com/customization/sign/sign/>,
<https://goreleaser.com/customization/sign/notarize/>,
<https://www.electron.build/docs/notarization/>,
<https://sparkle-project.org/documentation/>,
<https://pkg.go.dev/github.com/minio/selfupdate>,
<https://github.com/cloudflare/tableflip>,
<https://chromium.googlesource.com/chromium/src/+/HEAD/docs/updater/design_doc.md>,
<https://developer.apple.com/programs/>,
<https://developer.apple.com/forums/thread/746992>.

## Proposed design

### Two layers that update separately

| Layer | Contents | How often it changes | How it updates |
|---|---|---|---|
| **Shell** | Electron app: window, pty host (node-pty), token injection, link handling | Rarely | electron-updater: replace the whole app on restart (keeps the macOS signature valid) |
| **Services** | Six Go binaries plus `ui/dist` | Every release | Versioned directories plus a `current` pointer, managed by mads itself |

- The web UI updates with the services, because the Router serves it.
- Every app release **bundles** the matching services, so a fresh install
  works offline.
- On launch, the shell installs its bundled services into
  `~/.mads/versions/<v>/` if that version is missing, then starts
  `~/.mads/current/bin/mads up`. It never runs services from inside the app.
- **Shell–services contract:** a small integer `shell_api`, like
  `mesh_api`. The Router reports it; the shell checks it and shows "update
  the app" if it's too old.
- **O1, settled (decision 8):** services can run ahead of the shell and of
  each other. That puts two requirements on the layout:
  - A `versions/<v>/` directory can be *composed*: a debugging build of one
    service is a new directory holding that binary plus the other services
    copied or hard-linked from `current`. Each directory stays consistent
    with itself, and switching and rollback still work on whole
    directories.
  - Versions are reported **per service**, not one version per install.
    `VERSION.json` lists each binary's own version, and the mesh shows the
    services' versions when they differ.

### Install layout

```
~/.mads/
  versions/
    0.3.1/       bin/{mads,data,router,session,pipeline,mesh}  ui/  VERSION.json
    0.4.0/       ...
    dev-0.4.0-12-g561a23b-dirty/   ...      ← make install-local
  current -> versions/0.4.0                 ← switched only by `mads up` / the updater
  previous -> versions/0.3.1                ← rollback target
  staged/                                   ← downloads being verified
```

- `VERSION.json` records version, commit, dirty flag, build time, `mesh_api`,
  `shell_api`, and the data schema version.
- Garbage collection keeps `current`, `previous` and anything a running
  process still uses (same rule as Claude Code).
- **Windows:** symlinks need privileges, so `current` becomes a pointer file
  read by a small launcher. Windows isn't a launch platform; the design just
  avoids blocking it.

### A supervisor: `mads up`

- Today, `scripts/app.sh` starts data, router and mesh and decides whether to
  reuse ones already running.
- **Proposal:** move that logic into a `mads up` command, run from `current`.
  It owns starting and stopping the services, checking their health, and
  switching versions.
- Both the Electron shell and `app.sh` would call it.
- Why the switch belongs here, not in the Router: a process can't reliably
  replace and restart itself, nor the mesh service through which a remote
  request would arrive.

### R1: version stamping (no releases needed)

- **New `pkg/buildinfo`:**
  - `Version` is set through ldflags from `git describe --tags --dirty`.
    Before the first tag, use the form `v0.0.0-<n>-g<sha>[-dirty]`.
  - `Commit` and `Time` come from `debug.ReadBuildInfo`. `Dirty` comes
    from the `-dirty` suffix, not from Go's `vcs.modified` (decision 7).
  - Every program, and the Makefile, use the same ldflags.
- **Reported in:**
  - `/version`: version, commit, commit time, dirty and stamped. As built,
    there is no build time: builds carry none, so the same commit builds the
    same binary. Each service's `/health` also reports its own version
    (decision 8).
  - `/mesh/hello`, which gains `mads_version` alongside the existing
    `mads_commit`.
  - The Paired devices view: each device's version. A different clean
    version warns (decision 5); a dirty build reads as "active work" and
    never matches anything (decision 7).
  - `clientInfo.version` sent to harnesses. That change is in the harness
    workstream's code; this doc only supplies the value.

### R2: release pipeline

Pushing a `v*` tag runs one workflow:

1. Gate: the release gate (with `mesh` and the UI added to its lists).
2. Build the Go binaries for linux/darwin × amd64/arm64, stamped from the tag.
3. `vite build` → `ui/dist`.
4. Per platform: the services tarball
   `mads-services_<v>_<os>_<arch>.tar.gz` (the binaries, `ui/`,
   `VERSION.json`).
5. electron-builder per platform, with the matching services tarball in
   `extraResources`:
   - Linux: AppImage and deb (decision 13); the services tarball doubles as
     the headless CLI install.
   - macOS: dmg plus zip, built on a macOS runner.
   - On macOS, the Go binaries are signed with hardened runtime in
     `afterPack`, then the app is signed and notarized.
6. `manifest.json` (version, publish time, notes, `shell_api`, `mesh_api`,
   and per platform the URLs, sha256 and size of the services tarball and
   app), then `manifest.json.sig`, a raw Ed25519 signature (decision 14).
   The signing key is a secret of the protected `release` environment; the
   public keys are built into `pkg/update`. electron-builder signs its own
   `latest*.yml` with the same kind of key.
7. Attest build provenance for every artifact
   (`actions/attest-build-provenance`).
8. Publish a GitHub Release, as a draft until checked. The manifest is at
   the stable `releases/latest/download/manifest.json`.

**Settled (decision 12): scripts. The comparison as it stood:**

| | GoReleaser (OSS) | Extend `release-gate.sh` |
|---|---|---|
| Good | Multi-binary builds, archives, checksums, signing hooks and the GitHub upload out of the box. Can notarize bare Mach-O from Linux (quill). | No new tool; the gate already cross-builds. |
| Bad | A second build definition alongside the Makefile. Taking in prebuilt binaries (`prebuilt`) needs Pro. Electron stays a separate step either way. | Reinvents archiving and uploading. |

Either way, electron-builder is a separate step, and one tag drives both.

#### As built (R2a)

The Go services layer only. Not built: electron-builder (R2b), macOS signing
and notarization (R2c), the signing key itself.

- **`scripts/build-release.sh [-o OUTDIR] [--skip-gate] [--notes FILE]`**
  stamps the version from `scripts/version.sh`, refuses a `-dirty` one, and
  refuses anything but an exact tag unless `MADS_RELEASE_ALLOW_UNTAGGED=1`.
  It runs the gate, runs `vite build` (not `npm run build`, which also
  type-checks and compiles the Electron shell), cross-builds the six
  programs (`RELEASE_PKGS`, which now includes `services/mesh`) for
  linux/darwin x amd64/arm64 with `CGO_ENABLED=0`, and writes
  `mads-services_<v>_<os>_<arch>.tar.gz` (`bin/`, `ui/`, `VERSION.json`),
  `manifest.json` and `SHA256SUMS`. Tarballs are deterministic (sorted
  entries, root owner, the commit time as mtime).
- **No `-trimpath`.** With it Go leaves `-ldflags` out of the binary's build
  info, and `installdir` reads each program's version from there, so every
  program would read as `unstamped`. `versionjson -expect` fails the build if
  any program's version isn't the release's.
- **Stripped (`-s -w`):** no symbol table or DWARF. That halves each gzipped
  binary (router: 14.2 MB to 7.3 MB on 2026-12-02); panics still print full
  stack traces, and the build info with the stamp survives.
- **Dry runs never enter the `release` environment.** A manual
  (`workflow_dispatch`) run signs with a throwaway key in its own job, so it
  needs no approval and never sees the real key; only a tag push reaches
  the signing job.
- **A tag with a `-` (`v0.1.0-rc.1`) drafts a prerelease**, so publishing it
  never makes it GitHub's "latest", which is what
  `releases/latest/download/manifest.json` serves to updaters.
- **First run, 2026-12-02:** `v0.1.0-rc.1` built, waited for approval,
  signed, attested and drafted. Downloaded from the draft: the signature
  verifies against the built-in key, the checksums match, both the tarball
  and the manifest carry SLSA v1 provenance, and the linux/amd64 tarball
  installs with every program at `v0.1.0-rc.1`. (The first attempt failed
  closed on a wrong secret value; re-setting it with `gh secret set` from
  the PEM file fixed it.)
- **`tools/release`** (dev-only tree, never linked by a release program):
  `versionjson` (`installdir.Describe`, without `installed_at`), `pack`,
  `manifest` and `verify`. `mesh_api` in the manifest is read from the mesh
  server's `MeshAPI` constant; `shell_api` is 1 until the shell contract
  exists.
- **`pkg/update`** gains `Manifest`/`Artifact` (the old single-binary feed
  type is now `FeedManifest`), `Verify` (raw Ed25519 over the exact manifest
  bytes; JSON is parsed only after the signature checks; no trusted keys
  fails closed), `ParsePublicKeys`, `TrustedKeys` (every `keys/*.pem`,
  embedded) and `CheckNotOlder` (refuses an older manifest unless rollback is
  allowed, and refuses to update from or to a dirty or unstamped version).
  `pkg/update/keys/` holds no key yet: until one is added `Verify` refuses
  everything, and `sign-release.sh` fails its own check.
- **`scripts/sign-release.sh OUTDIR`** signs with `openssl pkeyutl -sign
  -rawin` using `MADS_RELEASE_SIGNING_KEY` (base64 of the PEM) or
  `MADS_RELEASE_SIGNING_KEY_FILE`, from a 0700 temp dir removed on exit, then
  verifies with `tools/release verify` against `MADS_RELEASE_PUBLIC_KEYS` or
  the embedded keys, and deletes the signature if that fails.
- **`.github/workflows/release.yml`**: a `v*` tag runs `build` (gate, build,
  upload) then `sign-publish` (environment `release`: sign, attest
  provenance, `gh release create --draft --verify-tag`). A manual run is a
  dry run: throwaway key, no attestation, no release. Unrun until a tag or a
  dispatch exists.
- **`make release-dry-run`** does the build, signs with a throwaway key,
  verifies, and shows that a manifest with a changed byte is rejected.

#### As built (R2b)

Linux only: AppImage and deb for amd64 and arm64. Not built: macOS (R2c),
update checks in the app (R4), the signed `latest-linux.yml` (below).

- **`ui/electron-builder.yml`**, `npm --prefix ui run dist:linux`, driven by
  **`scripts/build-app.sh -s mads-services_<v>_linux_<arch>.tar.gz [-o OUT]`**.
  The script extracts the tarball to `dist/app-services/`, which
  `extraResources` copies to `resources/services/` (bin/, ui/, VERSION.json,
  executable bits kept), sets the package version from the tarball's, and
  writes `OUT/mads-app_<v>_linux_<arch>.{AppImage,deb}` (arch spelled amd64 /
  arm64 like the tarballs; electron-builder would say x64 in one and amd64 in
  the other). It builds natively only: node-pty is rebuilt for Electron's ABI
  on the packaging machine, and the script refuses a tarball of another arch.
  `make app-linux` builds the services tarball for this machine, then the
  packages, into `dist/app-out/`.
- **What is in the app:** `dist-electron/`, the icon, and node-pty (its
  `build/Release/pty.node` is unpacked from the asar, as is the rest of the
  package). Main imports nothing else from `node_modules`, so the renderer's
  dependencies are left out; the window loads the UI from the Router, which
  serves `services/ui`. First local build, amd64, 2026-12-02: AppImage 160 MB,
  deb 129 MB; `resources/services` is 80 MB of that.
- **deb:** package name `mads` (the npm name `mads-ui` stays, since it
  pins the user-data directory), installs to `/opt/mads`, depends on
  electron-builder's defaults for Electron 44 (gtk3, nss, libnotify4, ...).
  Its postinst does the chrome-sandbox fix itself: setuid root where user
  namespaces are unavailable, plain 0755 otherwise, plus an AppArmor profile
  on Ubuntu 24+.
- **AppImage needs FUSE 2 on the host** (`libfuse2`, `libfuse2t64` on Ubuntu
  24.04). Not solved here: without it, `--appimage-extract-and-run` works. Its
  AppRun adds `--no-sandbox` by itself when unprivileged user namespaces are
  unavailable.
- **Shell bootstrap, `ui/electron/services.ts`** (packaged only;
  `MADS_APP_NO_SERVICES=1` skips it, dev is untouched). On launch:
  1. read `resources/services/VERSION.json`;
  2. `mads versions list --json`, decide, then `mads versions install
     <resources>/services [--switch]` with the bundled `mads`. It switches
     only when there is no `current`, or `current` is a clean release older
     (semver, prereleases ordered) than the bundled one. A dirty, dev-named or
     unreadable `current` is never switched away from (decision 7), and an app
     never downgrades;
  3. spawn `$MADS_HOME/current/bin/mads up --exit-on-stdin-close` with stdin
     kept open, wait up to 60 s for `mads up: ready <url>`, and use that URL
     as the Router base (window, bearer injector, link opener);
  4. on failure, a plain window names the reason (including the child's
     stderr) and `$MADS_HOME/logs`;
  5. on quit, after the QuitGuard flow: close the child's stdin, SIGTERM after
     5 s, give up 2 s later.
  Both `mads` calls get a cleaned environment: `APPDIR`, `APPIMAGE`,
  `ARGV0`, `OWD`, `ELECTRON_RUN_AS_NODE`, `ELECTRON_NO_ATTACH_CONSOLE`,
  `CHROME_DESKTOP` and `GDK_BACKEND` are dropped, and entries under the
  AppImage mount or `resources/` are removed from `PATH`, `LD_LIBRARY_PATH`,
  `LD_PRELOAD`, `XDG_DATA_DIRS` and `GSETTINGS_SCHEMA_DIR`, because `mads up`
  hands its environment on to every agent CLI.
- **Workflow:** `build` (tarballs) -> `app-linux` (matrix `ubuntu-latest` /
  `ubuntu-24.04-arm`: `build-app.sh` on the matching tarball) -> `manifest`
  (`tools/release manifest` over tarballs and app packages, so `manifest.json`
  and `SHA256SUMS` list Kind `app` entries) -> `dry-run` or `sign-publish`,
  which now read the `release-final` artifact and attest and upload the app
  packages too. `tools/release manifest` takes `mads-app_<v>_<os>_<arch>.AppImage|deb`
  and rejects any other `mads-app_*` file, or one of another version.
  `build-release.sh` is still services-only.
- **Signing `latest-linux.yml`:** not needed until R4, and not possible with
  the pinned electron-builder. Signed update manifests
  (`ELECTRON_BUILDER_UPDATE_SIGN_KEY`, `electron-builder sign-update-manifest`)
  exist only in v27, which is at 27.0.0-alpha.15; 26.18.0 contains none of it
  (checked in `node_modules`). In v27 the signature is an Ed25519 value inside
  the yml, and `sign-update-manifest latest-linux.yml` re-signs a finished
  manifest in a later job, with the key from env or config only, from a
  project directory (or a documented standalone script on
  `builder-util-runtime`). So `sign-publish` could do it, with the key base64
  as already stored (the same PKCS#8 Ed25519 PEM). Recommendation: do not
  adopt `electron-updater` manifests at all. R4 already checks our own signed
  `manifest.json`, which lists the app packages with hashes, and the
  services layer updates on its own; the app shell itself updating is the
  rarer case. If R4 wants electron-updater anyway, wait for v27 and sign in
  `sign-publish`.

Launch test (2026-12-02, x64 AppImage, fresh `HOME`/`MADS_HOME`, Router and
Data on 27473/27474, driven over Chrome DevTools): the shell installed the
bundled services and switched `current`, `mads up` started all three, the
window loaded the Router's UI and showed the first-run wizard, an
authenticated `/version` call worked, a terminal ran from the packed
node-pty (starting in `$HOME`), and closing the window stopped every
service and the AppImage mount. It found two bugs, both fixed: the asar
lacked the shell host's `@xterm/headless` and `@xterm/addon-serialize`
(`scripts/check-app-modules.mjs` now fails the build on any module main
needs but the asar lacks), and production UI builds called
`localhost:17373` instead of their own origin.

Not verified: the AppImage on a host without FUSE 2; the arm64 package
running (CI builds it); the deb installed (it was inspected only).
The `desktopName` / WM_CLASS association electron-builder warns
about is not set.

### R3: installer and dev-layout adoption

- **Release users:** the app package is the installer. On first launch it
  sets up `~/.mads/versions/<v>/` and `current`. `scripts/install.sh`
  becomes a CLI-only path (downloads the services tarball and verifies its
  signature) for headless machines such as the Spark box.
- **Dev checkouts (decision 4):** `make install-local` builds into
  `~/.mads/versions/dev-<describe>/`, then asks `mads up` to switch over.
  `make build` keeps writing `bin/` for tests but stops being what you run.
  Syncing one of your devices then becomes `git fetch && git checkout <sha>
  && make install-local`; the remote version of that is R6.

#### As built (R3a)

- **`pkg/installdir`** owns the layout: `versions/<name>/{bin,ui,VERSION.json}`
  plus relative `current` and `previous` symlinks. `VERSION.json` holds
  `version`, `dirty`, `commit`, `installed_at` and a per-program `services`
  map, each read from the binary's own `-ldflags` stamp with
  `debug/buildinfo` (nothing is executed). The top-level version is
  `mads`'s own.
- **Names:** a clean version is its own name and installing it again is a
  no-op (`--force` replaces it). A dirty, unstamped or composed version
  (some program's version differs from `mads`'s, decision 8) gets `+` and
  the first 8 hex characters of a sha256 over the installed `bin/`, so two
  dirty builds of one commit are two directories and identical bytes are
  "already installed".
- **Composition:** programs or `ui/` missing from the source are
  hard-linked (else copied) from `current`; no `current` is an error.
  Install stages in `versions/.staging-*` and renames into place.
- **`mads versions list [--json] | current | install DIR [--switch]
  [--force] | switch NAME | gc [--keep N]`.** `gc` keeps `current`,
  `previous`, the N newest by `installed_at` (default 3) and any version a
  running process executes from (`/proc/*/exe` on Linux, `ps -axo pid=,comm=` on
  macOS; the `mads` process asking is left out); if it can't list
  processes it deletes nothing. Directories
  without a readable `VERSION.json` are never deleted.
- **`make install-local`** builds all six programs and the UI into
  `dist/local`, then runs `dist/local/bin/mads versions install dist/local
  --switch` against `$MADS_HOME`. It names the version by the stamp, not
  `dev-<describe>`.
- **`scripts/app.sh --installed`** runs data, router and mesh from the
  *resolved* `current` directory (so their executable paths are the real
  `versions/<name>/bin`), passing `-session-cmd` and `-ui-dist` as absolute
  paths and leaving the cwd at the checkout. A running service is reused
  only if its `/health` version is the install's (a dirty one must also run
  from that directory); the mesh service only if it runs from it.
  Switching `current` never touches running services: restart with
  `scripts/app.sh --installed --restart`.
- **Not built (R3b/R4):** `mads up`, and switching only when idle. The
  Electron app still launches from the checkout, and the shell doesn't yet
  install bundled services.

### R4: self-update

1. **Check** (the user starts it; spec §14.3): fetch the manifest, verify
   the signature, compare versions, refuse downgrades.
2. **Stage** in the background: download, verify sha256 against the signed
   manifest, unpack to `versions/<v>/`. Live sessions are unaffected.
3. **Switch over**, when `mads up` sees no live sessions or pipelines, or the
   user clicks "Restart now":
   - stop the services in the order `app.sh --restart` already uses
     (mesh → router → children → data);
   - switch `current` (and set `previous`);
   - start the new version, run data migrations, then check health (Router
     `/health`, mesh hello, one session started on the fake provider);
   - on failure, switch back to `previous` and restart.
   - Sessions resume afterwards (existing behaviour).
4. **The shell layer:** electron-updater stages the app and applies it on the
   next app restart. It's a separate prompt, and only when the manifest's
   `shell_api` requires it, or as a "new app version" notice.
5. **Data migrations only go forward.** Rollback is only safe before the new
   version writes the database. Decision 9: rollback across a schema change is
   allowed, with a warning that the database was migrated. Backing up the
   data directory before migrating stays a good idea, so the operator has
   something to roll back to.

**Idle-aware UI:** a "mads 0.4.0 ready, restarts when idle (2 live sessions)"
badge, with *Restart now* and *Later*, the same as Chrome's "relaunch to
update".

#### R4 build plan (2026-12-02)

- **Staging (built, `fb76db35`):** `update.FetchManifest`, `PickServices`
  and `Stage` download, verify and install a release into `versions/`
  without switching, keeping the signed manifest beside it.
- **The Router/`mads up` contract (`pkg/upctl`):** the Router can't restart
  itself, so it only writes `$MADS_HOME/run/update-request.json` (`name`,
  `mode`: `when_idle` or `now`). `mads up` writes `run/up.json` (its pid,
  install, version, and the switch phase: `waiting_idle` with the busy
  counts, `switching`, `done`, `rolled_back`, `failed`). With no live
  `mads up` (a dev run through `scripts/app.sh`), the UI says the switch
  needs a manual restart.
- **Router:** `GET /update/status`, `POST /update/check`, `POST
  /update/stage`, `POST /update/apply`; it counts busy turns and pipeline
  tasks for decision 16.
- **`mads up`:** polls for a request; when idle (or "now") stops the
  services, backs up the data directory, switches `current`, and execs the
  new version's `mads up` (keeping the app's stdin pipe), which rolls back
  to `previous` if the new services don't come up healthy.

#### As built (R4: Router, CLI, UI)

- **Router** (`services/router/internal/api/update.go`): `POST /update/check`,
  `GET /update/status`, `POST /update/stage`, `POST /update/apply`,
  `DELETE /update/apply`. A check fetches and verifies the manifest
  (`update.FetchManifest`), then compares with the Router's own version. A
  dev, unstamped or dirty Router gets `dev_build` and a plain "updates are
  for releases" detail; network and signature failures are `detail` too,
  never a 500. The last check and the one download in flight live in memory.
  *Staged* is read off disk (the checked version if installed, else the
  newest installed release newer than the running one), so it survives a
  Router restart. The manifest URL is `Config.UpdateFeedURL` (stored name
  kept, no migration; Settings labels it "Update manifest URL"), else the
  default `releases/latest/download/manifest.json`.
- **Idle (`busy`)**: `turns` is the sessions whose child process is alive and
  whose record says the agent is working (one Data Service list call, no
  per-session fan-out); `pipeline_tasks` is the live pipeline children, each
  existing only while a run executes. Open idle sessions count for nothing.
  Not counted: background processes an idle agent started, delegates of an
  idle session, sessions on other devices, and a run waiting on a person
  while its child is still alive (that counts as running). If the count can't
  be read, `/update/status` answers 502 so `mads up` never mistakes an error
  for idle.
- **App notice (decision 18)**: the Router doesn't know the app's own
  version, so `app_update_available` means "an update is available and its
  manifest lists an app package for this platform", not a version compare.
- **CLI**: `mads update check | stage | apply [--now] | cancel | status`,
  thin clients with the install token (`-router`, `MADS_ROUTER_URL`). `stage`
  follows the download to the end. The old in-place `apply`, the feed types
  and `Check`/`Apply` are gone.
- **UI**: Settings → About checks once when it opens (and on the button),
  shows the state (up to date, available with collapsible notes, downloading,
  ready, restarts when idle (N working), no `mads up`, updated, rolled back,
  dev build), and polls `/update/status` every 2s only during a download or a
  pending switch; a failed poll during a switch reads as "restarting". The
  Settings rail item gets a dot while an update is staged or pending, from
  one local status read at load, then whatever Settings learns. The copy is
  a pure function (`updateView.ts`) so each state is a test row.
- **Tests**: Router handler tests use `pkg/update/updatetest` (a signed
  release served by httptest, with a real stamped binary); `TestUpdateSmoke`
  runs the real `mads update` CLI against a real Router and is the W7.5 gate
  in `scripts/release-gate.sh`.

#### Release test (2026-12-02)

`v0.1.0-rc.2` (main with the device-identity merge 4643b2ba reverted, on the
tag only) and `v0.1.0-rc.3` (main, 704c3fed) were built, signed after
approval and published as prereleases (`latest` untouched).

- **Isolated** (rc.2 AppImage, fresh `HOME`/`MADS_HOME`, Router and Data on
  27473/27474, driven through the Router API the Settings buttons call):
  signature and sha256 verified; manifest URL pointed at rc.3's; check found
  rc.3 with notes and the app notice; stage installed `versions/v0.1.0-rc.3`
  with `current` unchanged. With rc.3's `data` replaced by a script that
  exits 1, *Restart now* rolled back to rc.2 in the same `mads up` process,
  recording the reason and the backup path; a when-idle retry of rc.3 was
  refused until *Restart now*. With `data` restored, *Restart now* switched:
  `current` rc.3, `previous` rc.2, second backup, the same window served by
  rc.3, and closing it stopped every rc.3 service.
- **By eye on Drew's own install** (real `~/.mads` and paired devices): the
  Settings flow updated rc.2 to rc.3 and the device-identity UI appeared.
- Not covered: the isolated run went through the API, not the Settings UI
  (a fresh home sat on the first-run wizard even after `onboarding_complete`
  was set; not yet understood).

### R4b: the app updates itself (decisions 20–23)

Planned on top of the Update Service (decision 19): app-package staging in
the Update Service, per-platform install in the shell (decision 21), the
`shell_api` check, and the app-wide banner with automatic reload after a
switch. The path of a remote update through the mesh is drawn under R6.

#### As built (R4b, 2026-12-03)

- **The shell says what it is.** Packaged, the shell works out its kind
  (`ui/electron/appUpdate.ts` `detectApp`): `appimage` when `$APPIMAGE` is
  set, `deb` when it runs from `/opt/mads/`, `mac` from a `.app` bundle,
  `none` otherwise (dev, unpacked). It starts `mads up` with
  `MADS_APP_KIND`, `MADS_APP_VERSION`, `MADS_SHELL_API` and `MADS_APP_PATH`
  (`$APPIMAGE` or the bundle). `mads up` records them in `run/up.json` as
  `app` (`pkg/upctl` `AppInfo`; optional, so an older file reads fine), then
  unsets them: they never reach the services or an agent CLI (`childEnv`).
  A switch re-adds them to the environment of the `mads up` it execs, and
  the new process also falls back to its own previous `up.json` entry.
  No `app` in `up.json` (a plain `mads up`, or a pre-R4b shell) means no
  shell is known, and nothing about the app is staged or gated.
- **`shell_api`.** The shell's value is `SHELL_API` in `ui/electron/shellApi.ts`
  (2: 2 added `window.mads.background`, Settings › General's Start on login
  and Quit to tray, which the UI does without on a shell at 1), offered to
  the window as `window.mads.app.info()`. What the services
  need is `pkg/shellapi.Required` (1): `tools/release` writes it into the
  manifest as `shell_api` and the Router reports it on `GET /version`. The UI
  compares the two (`appUpdateView.ts`): a window whose shell is older than
  what the running services require shows "This version of mads needs a newer
  app". The Update Service enforces the same before a switch: `POST
  /update/apply` answers 409 when the staged release's `shell_api` (read
  from the signed manifest kept beside it, verified again) exceeds the
  running shell's, unless the app package is already installed on disk. No
  shell, or one that didn't report its API, never blocks.
- **Staging the app.** `POST /update/stage` downloads the app package that
  matches the shell's kind (`.AppImage` for appimage, `.deb` for deb, `.zip`
  for mac) after the services, into `$MADS_HOME/staged/app/<version>/`,
  verified for size and sha256 against the signed manifest, with an
  `app.json` sidecar written last (`pkg/update/app.go`). An app failure
  doesn't fail the services' stage: `status.app` says `failed` with the
  release link. If the services already run the release but the app lags it
  (they were switched without it), the app package alone is an update.
  `GET /update/status` gains `app` (`kind`, `current_version`, `shell_api`,
  `shell_api_required`, `needs_newer_app`, `target_version`,
  `staged_version`, `staged_path`, `action`, `failed`, `detail`,
  `release_url`) and `stage.part` (`services` or `app`). `action` is
  `download` (a package exists, not downloaded), `install` (downloaded) or
  `relaunch` (installed on disk, the running app is the old one).
- **How "installed" is known** (the move from `install` to `relaunch`) is
  from the disk, never from the new app running, and the new app is never
  executed to find out. AppImage: the sha256 of the file at `$APPIMAGE`
  equals the manifest's (cached by size and mtime). deb: `dpkg-query -W -f
  '${Version}' mads` equals the staged version (`~` and `-` and a leading `v`
  are one spelling). mac: the bundle's `CFBundleShortVersionString`. A zero
  exit status is never taken as success.
- **Installing** (main process, `appUpdate.ts`; the page can only ask for
  `installStaged()` and `relaunch()`, takes no path, and main checks the
  caller is the app's own page):
  - **AppImage**: copies the staged file to a temp name beside `$APPIMAGE`
    (re-hashing both), mode 0755, keeps the current one as `<name>.previous`
    (hard link; one copy), and renames the temp over it. Automatic once the
    services run the new version, or at once if the services need a newer
    shell; once per version per window. The running instance is untouched:
    its mount holds the old inode.
  - **deb**: an explicit button, `pkexec /usr/lib/mads/install-update <pkg>
    <sha256>`: a root-owned helper the deb ships (`ui/packaging/deb`), with
    the polkit action `com.drewkidwell.mads.install-update` (`exec.path` =
    the helper, `auth_admin`, so each install asks) so the prompt reads
    "Authentication is required to install a mads update". The helper
    checks its two arguments (64 hex, absolute regular file), copies the
    package into a root-made temp directory, checks the sha256 there as
    root, refuses anything whose `Package` isn't `mads` (it is not a way to
    install other packages), then `apt-get install -y
    --no-install-recommends` (`dpkg -i` where apt-get is missing). `apt-get`
    over `dpkg -i` so a new Electron's new dependencies resolve and it
    upgrades in place; the copy-and-hash as root because the staged file sits
    in the user's home, where another process of theirs could swap it
    between our check and root reading it. The app runs the helper only when
    it is a regular file owned by root and writable by no one else; an
    install that predates the helper falls back to
    `pkexec /bin/sh -c <script>` (whose prompt names `/bin/sh`). Both files
    are added by `deb.fpm` in electron-builder.yml, so the package's postinst
    stays electron-builder's. Spawned asynchronously, never on quit. The
    result is judged by dpkg's version; the exit code only picks the words
    (126: cancelled, 127: no polkit agent, ENOENT: no pkexec). Each failure
    offers the release page.
  - **macOS**: unzips with `ditto -x -k`, checks the unpacked bundle's
    version, then swaps in a script (`ditto` to a temp name beside the
    bundle, old bundle to `<name>.previous`, temp into place, old one
    restored if that last move fails), run directly when the bundle and its
    folder are writable, else through `osascript -e 'do shell script "..."
    with administrator privileges'` (each argument single-quoted for sh, then
    escaped for AppleScript). Judged by the new bundle's version. **Not run
    on a Mac**: it needs R2c's signed zip (the manifest has none yet, which
    the status reports as "no app package").
  - **Relaunch**: `app.relaunch()` then `app.quit()`; quitting stops the
    services as always, and relaunch starts after the process exits. An
    AppImage relaunches with `execPath: $APPIMAGE`, since the mount it is
    running from is gone by then.
- **UI.** `appUpdateView.ts` is the one copy source: the app-wide banner
  (`updateBanner.ts`, `withAppUpdate`) and Settings → About (`AboutSection`)
  both render it. A services switch (pending, restarting, switched, rolled
  back) outranks the app states, except "needs a newer app", which shows
  over everything but a restart in progress. The banner is the same for a
  local and a remote update. In a browser tab (no `window.mads.app`) no app
  state is shown and the old release link stays.
- **Not verified**: a real AppImage or deb install, a polkit prompt, any
  macOS step, and the packaged rc-to-rc run (needs real signed releases).

#### Release test (rc.4 to rc.5, 2026-12-03)

The rc.4 AppImage ran isolated:
- a fresh `HOME`/`MADS_HOME`;
- services on 274xx ports;
- a virtual display;
- driven over DevTools;
- the user's processes checked unchanged afterwards.

What worked:
- **Download:** check and download of the services and the 163 MB app
  package, verified against the signed manifest, took about 6 s.
- **Switch:** a switch when idle took about 1.5 s. `current` became rc.5
  and `previous` rc.4, there was a database backup, and the
  `update.requested`, `staged` and `switched` events were written.
- **App swap:** the AppImage was swapped. The file's hash equals rc.5's,
  and exactly one `.previous` holds rc.4's bytes. The Relaunch banner
  showed.

Three bugs were found and fixed:
- **The window didn't reload itself.** In Electron 44 a page's
  `location.reload()` goes through `will-navigate`, which the shell
  blocked. The shell now lets a same-URL reload through, and
  `window.mads.app.reload()` was added. On older shells the banner falls
  back to "press Ctrl+R". (`ed79e3a7`)
- **Relaunch quit without starting the new app.** Electron's relauncher
  runs from inside the AppImage mount, which is gone at exit; the same
  file relaunches fine with no mount. A detached helper outside the mount
  now waits for the old pid, then execs the AppImage (or `/opt/mads/mads`
  for the deb). It closes inherited descriptors so the old mount can
  unmount. (`ed79e3a7`, `89a787a3`)
- **Leaked descriptors.** Chromium's DevTools socket was inherited by
  `mads up`, the services and an agent CLI. `mads up` now marks inherited
  descriptors close-on-exec (`pkg/fdhygiene`, `1f773e8d`).

Separate, on the harness branch: model discovery ran the Goose desktop
launcher and orphaned it. It is fixed by the desktop-app guard and a
process-group kill.

These fixes run in the old shell, so proving them from published releases
takes two releases that both carry them: rc.6 to rc.7.

#### Release tests (rc.6 to rc.7, rc.7 to rc.8, 2026-12-03)

Both ran isolated, like the rc.4 test.

- **rc.6 to rc.7.** These all passed:
  - A reload from inside the page works.
  - No service holds the shell's DevTools socket.
  - The services switched in about 1.6 s.
  - The AppImage was swapped 2.7 s after the click.
  - Relaunch from the UI started the new app the same second, with its
    services up about 1.3 s later.
  - The old app, its services and its mount were gone, with no orphans.

  It found two more bugs:
  - **The window never noticed the switch.** The switch fit between two
    2 s status polls, so no poll failed. The UI now re-checks the version
    on any status read from services of another version (`dd0afb5b`).
  - **Killing the app orphaned its services.** `mads up` died of SIGPIPE
    writing to the dead app's pipe before stopping anything. `mads up` now
    turns SIGPIPE into EPIPE, and on Linux its services get Pdeathsig,
    started from one locked thread (`c7659d55`). On macOS a SIGKILLed
    `mads up` can still leave services behind.
- **rc.7 to rc.8: every step passed.**
  - **Reload:** the window reloaded by itself about 7 s after the click,
    with no focus event. It was running rc.7's bundle, so the reload came
    from the old poll path (the poll caught the 2 s outage), not from
    `dd0afb5b`. That fix can only be shown from a release that has it
    (rc.8 on).
  - **App swap and relaunch:** the swap and Relaunch worked, and About
    showed App 0.1.0-rc.8.
  - **Kill tests:** SIGTERM to Electron and the AppImage runtime, SIGKILL
    of Electron alone, and SIGKILL of `mads up` alone each left no service
    running within 0.26 s.
  - **Smaller findings:**
    - After the reload the Relaunch banner outranks the "Updated to vX"
      confirmation, which still shows in About.
    - With `mads up` killed, the shell stays open with no services and
      needed two SIGTERMs to exit.
    - There is no single-instance guard: a second AppImage launch runs
      beside the first.

#### On Drew's devices (2026-12-03 to 12-04)

The workstation ran an rc.2 AppImage shell with rc.3 services. The laptop
is a MacBook on a dev checkout with an admin grant on the workstation.

- **rc.3 to rc.8, local, through the workstation's API.** rc.3's installer
  copies only the six programs it knew, so rc.8 arrived without
  `bin/update`, and rc.8's `mads up` would have refused it. It was
  reinstalled from the verified tarball with rc.8's own installer. Since
  `d2d0c51c`, `mads up` starts such an install without updates.
- **rc.8 to rc.9, remote, from the laptop.**
  - The laptop showed no Update button at first: a dev build never ran the
    check, so it never knew the newest release.
  - Drew's model, now built (`f7dc003d`): compare every device with the
    latest release, checked when Settings opens. A dev build fetches and
    records it, while still never updating itself (decision 7).
  - The update then worked. The events `requested`, `staged` and
    `switched` all name Drews-MacBook-Air.
- **rc.9 to rc.10, remote.** It worked, with UX fixes (`5a77aaa7`,
  `814b2f84`, `39ca8f1b`):
  - release notes wrap;
  - the badge fits its row and opens it;
  - one version row: "Update vA → vB / Last checked", or "Custom build";
  - one two-step banner.

  rc.10 brought a new bug: a shell too old to report its API was read as
  API 0, so it got an undismissable "needs a newer app". It is fixed in
  `42fa1218`: such a shell implements API 1.
- **rc.10 to rc.11, local at the workstation.** It worked, and the laptop
  then had nothing to offer for it.

Open:
- The experience is still choppy with an old shell: no reload by itself,
  and no relaunch.
- Replacing the rc.2 AppImage on the workstation is the real fix there.
- macOS packaging waits for R2c.

#### December 4 additions

- **`developer` feature flag.** It sits in Settings → Experimental. The
  update manifest URL field shows only with the flag on, and the Update
  Service uses a stored URL only while the flag is on. So every stable
  device follows `releases/latest`, and devices pinned to an rc manifest
  during testing un-pin themselves with no migration (`8a8db28f`).
- **macOS doesn't block a release.** `manifest` runs once `build` and
  `app-linux` pass. For each mac arch whose job succeeded, the release gets
  its app and signed, notarized services tarball; any other arch keeps the
  unsigned tarball and has no app. The run summary says which. The
  repository variable `RELEASE_SKIP_MAC=true` skips macOS entirely
  (`6254192e`).
- **A tag releases only a commit whose CI passed.** `ci-green` waits for
  ci.yml's run on the tagged commit, and fails, naming the jobs, unless
  every job passed. A dry run passes it without checking (`c60da441`,
  `0baa635b`). Before this, rc.11–rc.14 had gone out on commits with red CI.
- **Shells from before the update bridge** (the rc.2 and rc.3 AppImages).
  - **Discovery:** `mads up` finds the AppImage that launched it, through
    `pkg/appdiscover`. It reads the Electron parent's `APPIMAGE` and
    `APPDIR` and the FUSE mount named for the file, takes the version from
    the mount's desktop file, and accepts the file only if all of these
    agree. It records `installer: "services"` in `up.json`.
  - **Install:** the Update Service installs the staged AppImage on a click
    (`POST /update/app/install`, Deny over the mesh). It does the same
    atomic swap as the shell, keeps one `.previous` and verifies the
    sha256. The UI then says "Quit and reopen mads to finish".
  - **Proof and limits:** proven with the published rc.2 AppImage
    (`d18790da`). Old debs keep the download link.
- **`make install-local` applies through a running `mads up`**
  (`versions install --apply`, `4d7c053e`). It switches when idle, with the
  backup, the health check and rollback. With no `mads up` running it
  switches `current` and says to restart mads. A dirty build is installed
  but never switched to automatically.
- **Shell.** The app notices when `mads up` dies, and shows a "services
  stopped" page with *Start mads again*. A dead child quits on one signal.
  A packaged app takes a single-instance lock (`3db66240`, `b1902b50`).
- **No switch without `mads up`.** A device whose services a source
  checkout's `scripts/app.sh` started has nothing to carry out a switch.
  Its request used to be written and never acted on, so the Spark sat at
  "v0.1.0-rc.16 is ready" while it still ran rc.14-7. Now a remote request
  to such a host is refused before anything downloads (`not_supervised`,
  409, after the dev-build refusal). Locally, a staged release offers no
  Restart buttons, and both places say to open the installed app.
- **A release is promoted only after an upgrade test.** `sign-publish` now
  publishes a non-draft prerelease, so its assets are public. The
  `upgrade-test` job (ubuntu-latest amd64, macos-latest arm64) runs
  `scripts/release-upgrade-test.sh`: it installs the newest earlier
  release's services tarball into a temp `MADS_HOME` (`mads versions
  install --switch`), starts it with `mads up` on random free ports with no
  `MADS_APP_*` set (no shell, so the switch gate lets a services-only update
  through), sets the `developer` flag and this tag's `manifest.json` URL
  with `PUT /config`, then drives `/update/check`, `stage` and `apply`
  (`now`). It asserts `current_version`, healthy services, and `current`
  and `previous` pointing at the new and old versions, and prints the
  status, `up.json` and service logs on failure. Only the old release's API
  is used. The `promote` job then runs `gh release edit --prerelease=false
  --latest`, only for tags without `-`; a semver prerelease runs the test
  but stays a prerelease. A failed test leaves the prerelease up, never
  latest.
- **The upgrade test also updates the app (Linux, 2026-12-05).**
  `scripts/release-upgrade-test-app.sh`, a second step of the Linux
  `upgrade-test` job (after `apt-get install xvfb libfuse2t64`; a failure
  fails the job and so blocks `promote`). It downloads the previous
  release's AppImage (checked against `SHA256SUMS`), starts it under Xvfb
  with a temp `HOME`, `MADS_HOME`, `MADS_USER_DATA_DIR` (no single-instance
  lock) and free ports, as `mads-app --no-sandbox --ozone-platform=x11`
  (Ubuntu 24.04 restricts the user namespaces Chromium's sandbox needs; the
  relaunch carries the argv). It waits for the real app's `run/shell-ready.json`,
  sets the feed with `PUT /config`, checks, waits for the stage, then does
  what the window's buttons do over the Router's API with `local.token`:
  `POST /update/apply {when_idle}` and `POST /update/countdown {proceed}`.
  Asserts: services at the tag and healthy; the AppImage on disk has the
  sha256 in the tag's `SHA256SUMS`; `<app>.previous` has the old one's; a new
  `shell-ready.json` names the tag from a different pid and the old process is
  gone; `update.switched` is in `GET /events` exactly once; no
  `app-update-failed.json` and nothing restored in `logs/relaunch.log`.
  Cleanup kills only this run's processes (the temp `--user-data-dir` and
  `MADS_HOME`, plus the pid in `shell-ready.json`; Chromium rewrites its
  environment, so `environ` alone misses the app).
  - **Skips, loudly, exit 0:** no earlier release, an earlier release below
    v0.1.2 (`MADS_APP_UPGRADE_MIN_PREV`; the manifest's `shell_api` is 1 for
    v0.1.0 to v0.1.2 and can't tell them apart), or no AppImage for the
    arch. v0.1.1 to v0.1.2 is that skip; the first real run is the release
    after v0.1.2.
  - **FUSE:** with `libfuse.so.2` missing the script exports
    `APPIMAGE_EXTRACT_AND_RUN=1`, which the relaunch keeps (`cleanChildEnv`
    drops only `APPIMAGE`/`APPDIR`); both modes were run locally and pass.
    Extract-and-run leaves `/tmp/appimage_extracted_<hash>` behind if the app
    is killed rather than quit.
  - **Local runs** use `--prev-dir`, `--new-dir`, `--manifest-url` and
    `--test-keys` with two `scripts/build-app.sh` builds stamped differently
    (e.g. v9.2.0 and v9.2.1) whose Go programs were built with `-tags
    updatetest`, and a manifest from `tools/release manifest` with its URLs
    rewritten to 127.0.0.1 and signed by a throwaway key. A release build
    embeds only the real key, so the real-release path can't be exercised
    off CI; the app and relaunch code is the same either way. Here: 12 to
    15 s end to end (about 6 s from the click to the relaunched app's
    `shell-ready.json`), three passes (FUSE, extract-and-run, FUSE again), a
    wrong expected hash fails with diagnostics, and the real v0.1.2 AppImage
    starts under Xvfb the same way and takes its feed setting (it can't
    then trust the local key, as expected).
  - **Not run until a release does:** the whole path against published
    files (real key, `github.com` downloads of ~160 MB, the runner's
    Xvfb and `libfuse2t64`, `--no-sandbox` under its AppArmor policy).
  - **macOS: not built.** The step needs a mac run of the bundle under a
    window server and nobody here could confirm it: whether `macos-latest`
    gives the detached relaunch helper an Aqua session for `open -n`;
    whether the extracted zip (curl and `gh` set no quarantine flag, so
    Gatekeeper should stay out) can replace itself in a temp directory; and
    `hdiutil`/`unzip` of a notarized app in CI. The services-only test
    still covers macOS; the app swap there is covered only by
    `relaunchWatchPlatforms.test.ts` against stand-ins.

#### As built (R2c, 2026-12-04)

- **Packaging.** `scripts/build-app-mac.sh` builds per arch on native
  runners (`macos-latest` arm64, `macos-15-intel` amd64):
  - the dmg is for first install;
  - the zip is what updates use;
  - entitlements are `allow-jit` only.

  The Go programs are signed once, with the hardened runtime and a
  timestamp, before the tarball is repacked. The app carries those exact
  bytes (`signIgnore` on `services/`).
- **Signing and notarization.** A certificate from the release environment
  goes into a throwaway keychain (`scripts/mac-keychain.sh`). Notarization
  uses the Apple ID route (`APPLE_ID`, `APPLE_APP_SPECIFIC_PASSWORD`,
  `APPLE_TEAM_ID`). An individual account's API key has no issuer ID, which
  `@electron/notarize` requires. `bin/*` is submitted first and collected
  after the app is built, so the two Apple waits overlap.
- **Credentials check.** `app-mac` starts with
  `scripts/mac-credentials-check.sh`. It checks the certificate, a test
  signature and the notary login, each by secret name, in seconds; set
  `MADS_CREDCHECK_NOTARIZE=1` for the full test notarization.
- **First runs (2026-12-04).** rc.12 found an Apple Development
  certificate in place of a Developer ID one. rc.13 found the check's own
  keychain bugs. Apple then held the new team's first submissions 20–90
  minutes. rc.14 signed and notarized both arches. It was not published,
  because it was tagged on a red commit.
- **Not verified yet:** Gatekeeper on a downloaded dmg, the first launch,
  and the mac update path (zip swap, plus the admin prompt when the app
  can't be written).

### R5: version checks across the mesh

- The viewer already probes each peer's `/mesh/hello`. Add a comparison of
  `mads_version`.
  - A difference shows a warning badge on the device, plus "update
    available" if the peer's version is behind the newest the viewer knows
    of.
  - A `mesh_api` mismatch still marks the peer `version_mismatch` and
    disables it (unchanged).
- Rolling back can break pairings made over a LAN (MESH-NETWORK-DESIGN). The
  switch-over's health check should cover a mesh hello to at least one known
  peer when there is one.

#### As built (R5, 2026-12-03)

- **Newest known release:** the Update Service keeps the last verified check
  in `run/update-check.json` (0600, atomic). A failed check never replaces
  it, a dev build never writes it, and a different manifest URL hides it.
  `GET /update/status` reports it as `newest_known`.
- **Who is behind:** `GET /update/behind?v=...` (Update Service, through the
  Router, Deny over the mesh) returns which of the given versions are clean
  releases older than the newest known one. The ordering rules stay in
  `pkg/update`, not copied into the UI or the Router.
  - Paired Devices shows "Update available vX" beside the existing version
    note, with the check's date in the details. The same note appears next
    to "This device".
  - A dev, dirty or unstamped device never gets the badge.
- **Mesh in the switch's health:**
  - Before stopping, `mads up` records whether the local mesh answered
    (`/devices/self` `service_answering`) and which peers had answered. It
    hands this to the new process in `MADS_UP_MESH_BEFORE`.
  - If the mesh answered before and doesn't answer within 20 s after the
    switch, the switch rolls back.
  - Each recorded peer is redialled (10 s in total), and a failure is only
    a warning in `up.json`'s switch state, which About shows.
  - Commits: `7ffea84e`, `c6bfc3e1`, `ee9b9f93`.

### R6: an admin device stages an update on a host

- Reuse the sign-in-from-any-device host-runner pattern:
  `POST /update/stage {version}`.
  - Needs the **admin** level.
  - Recorded in the host's device activity log.
  - Only the requesting device can see the progress.
- The host's own `mads up` still decides when to switch over (the idle rule).
  "Restart now" from a remote device would be a separate, explicit action.
- Today `/update/check` is blocked from peers
  (`services/mesh/internal/authz/routes.go`, the `/update/*` entries). This changes that to admin
  for check and stage. Spec §14.3 "the user decides" is read as "an admin
  device the user owns counts as the user".
- Published releases only (decision 10): there is no `{commit}` form, and
  no remote build from source. Syncing dev checkouts stays a local
  `make install-local` on each device.
- Revised by decisions 25 and 26. The path of one remote update:

```
A's UI -> A's Router /peers/B/update {version}
  -> B's Mesh Service: route class Admin, A's grant checked, identity headers stamped
  -> B's Router: remote-action runner (starter A, activity log, one at a time)
  -> B's Update Service: verify manifest, download, check sha256, unpack versions/<v>
     -> events update.requested, update.staged
  -> writes run/update-request.json (when_idle)
  -> B's mads up: waits for idle (busy from B's Router) -> update.waiting
     -> stop, back up, switch, exec the new mads up, health (local mesh required)
     -> update.switched or update.rolled_back
  -> B's window: banner, then it reloads itself
A reads B's events through /peers/B/events, catching up after B restarts
or A wakes; B's hello then reports the new version (R5).
```

#### As built (R6, 2026-12-03)

- **The runner:** `services/router/internal/hostaction` (`a0cf5efe`) handles
  what every remote action shares:
  - binding an action to the device that started it (404 for anyone else);
  - private live state behind a long-poll;
  - one action at a time per key;
  - durable milestones written under the device actor (session-less events
    are fine);
  - grant following;
  - request identity.

  Sign-in from any device runs on it (`0d9fdddd`) with its tests unchanged.
  The harness workstream was told the contract (`doc.go`, "Writing a kind").
- **Remote update** (`f1297af1`, `2a72b622`, `cc136b9e`): kind
  `internal/hostupdate`, admin level, key `host`.
  - Routes: `POST /update/remote {version}`, `GET /update/remote/{id}?after=`
    and `DELETE /update/remote/{id}`, Admin at the mesh gate and re-checked by
    the Router.
  - Refusals (409): `not_offered` (not what the host's own check offers),
    `dev_build`, `update_in_progress`.
  - It stages and then applies `when_idle`. There is no remote Restart now.
  - A grant drop cancels it until the switch is requested.
- **Events:**
  - `update.requested` (from the runner, or the Update Service for a local
    stage), then `update.staged`.
  - `update.waiting`, `update.switched` and `update.rolled_back` come from
    an Update Service watcher on `up.json`. The `failed` phase is also
    reported as `rolled_back`.
  - They are written once per request; keys already written are kept in
    `run/update-events.json`.
  - `by` (device fingerprint and name) travels in the update request and is
    hidden from viewers below admin on `/events`.
- **UI:**
  - Paired Devices shows "Update to vX" when there's an offer and this
    device holds admin there.
  - Progress comes from the long-poll, then the host's `update.*` events,
    then its hello version.
  - The host's banner says who staged the update.
- **Verified:** through the real Mesh Service gate with the real Update
  Service handler. An admin device's request stages, the request file names
  it, and the event's actor is that device; a control-level device gets 403.
- **Not verified:** a real two-device run, with a Router restart mid-request.

### Note from the harness workstream (2026-12-02): harness versions on paired devices

Left here because the harness session couldn't message this one directly.
No reply is needed unless something below conflicts.

- **Decision (Drew): no harness data on `/mesh/hello`.** Checking and
  updating harness versions on a paired device is on demand, so hello stays
  as R5 describes it.
- **Reading already works.** A paired device reads another's harness
  inventory through the existing peer forward:
  `/peers/{peer}/harnesses` → the host's `GET /harnesses`. That route
  lists every installed copy, its version, its install channel and the copy
  mads drives (`docs/HARNESS-DETECTION-DESIGN.md`). It is classified
  **Control** in `services/mesh/internal/authz/routes.go`, like
  `/preflight`.
- **Acting remotely rides R6.** Remote harness actions reuse R6's admin-level
  host-runner pattern, not a second mechanism. They are changing which copy
  the host runs (`PUT`/`DELETE /harnesses/{id}/pin`, **Deny** over the mesh
  for now) and, later, triggering a harness update. The harness side will
  propose its routes against R6 when it designs harness updates. If R6's
  shape changes, the harness side needs to know.

## Phases

| # | Phase | Depends on | Done when |
|---|---|---|---|
| R0 | CI green on `main`; release gate lists include `mesh` and `ui/dist` | – | Last 3 runs on `main` green; the gate fails on a broken mesh binary |
| R1 | `pkg/buildinfo`; `/version`, `/mesh/hello`, device list | – | Two devices on different commits show different versions and a warning |
| R2 | Tag → signed manifest + services tarballs + app packages on GitHub Releases | R0, R1 | `v0.1.0` published; manifest signature verifies with the built-in key; the Linux AppImage starts from a clean `$HOME` |
| R3 | `~/.mads/versions` + `current`; `mads up`; `make install-local`; shell installs its bundled services | R1 | Rebuilding while mads runs never mixes versions (test E1 as a regression test) |
| R4 | Check / stage / switch when idle / health / rollback | R2, R3 | Forced health failure rolls back cleanly with no session data lost (W7.5's done-when) |
| R5 | Mismatch warning and "update available" per device | R1 (warning), R4 (action) | – |
| R6 | Admin-initiated remote staging of published releases | R4, R5 | – |

R1 and R3 don't need releases. They fix the dev-sync and mixed-version
problems on Drew's own devices first.

## Open questions

- ~~**O1**~~ – settled: decision 8.
- ~~**O2**~~ – settled: see decision 7.
- ~~**O3**~~ – settled: decision 12.
- ~~**O4**~~ – settled: decision 9.
- ~~**O5**~~ – settled: decision 10.
- ~~**O6**~~ – settled: decision 11.
- ~~**O7**~~ – settled: decision 13.

## Not yet tested

- **electron-builder's signed update manifests:** which electron-builder /
  electron-updater versions first shipped them (one report says 6.8.2
  didn't; current is 26.18.0 / 6.8.11). Confirm with a dry run that signs
  `latest-linux.yml` and then tampers with it.

- **macOS packaging:** signing nested Go binaries, notarization, and
  Gatekeeper with a curl-installed CLI.
- **electron-builder with this repo's real `ui/`:** node-pty is a native
  module and needs rebuilding for Electron's ABI.
- **electron-updater** with GitHub Releases on Linux (AppImage only; deb
  can't self-update).
- **`mads up` taking over from `app.sh`** while the user's live dogfooding
  session is running. Restarting the Router cuts off the session that's
  talking to the user.
