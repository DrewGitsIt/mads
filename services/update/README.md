# Update Service

The self-update flow's check, stage and apply requests
([docs/RELEASES-DESIGN.md](../../docs/RELEASES-DESIGN.md), R4), as its own
long-lived process, so the Router doesn't link the release-trust code.

It owns:
- **The manifest check**: fetches the release manifest (the Settings update feed
  URL, else the `-manifest-url` flag, else the stable channel's latest) and its
  signature, and says whether a newer version is available. A failed check is
  data in a 200 answer, not an HTTP error.
- **Signature verification**: a manifest is trusted only if an Ed25519 key built
  into this binary (`pkg/update/keys/*.pem`) signed it, and each download only if
  it matches the manifest's checksum. A release build trusts nothing else. Only a
  binary built with `-tags updatetest` also trusts the key file
  `$MADS_UPDATE_TEST_KEYS` names (`pkg/update/keys_testtag.go`); that is for
  `scripts/updatesmoke` and never ships.
- **Download and staging**: one download at a time, verified and unpacked as a new
  tree under `$MADS_HOME/versions/` (`pkg/installdir`). A staged version survives a
  restart: it is derived from disk, not remembered.
- **The app package** (R4b): when the Electron shell that started `mads up` is
  known (`run/up.json`'s `app`), `POST /update/stage` also downloads the package
  matching it (AppImage, deb) into `$MADS_HOME/staged/app/<version>/`, verified
  against the signed manifest, and `GET /update/status`'s `app` says what the
  shell should do (`download`, `install`, `relaunch`). The shell installs it;
  this service never does. `POST /update/apply` is refused (409) while the
  staged release's `shell_api` exceeds the running shell's, until the app
  package is installed. See `app.go`.
- **Apps from before the update bridge** (rc.3 and earlier AppImages): they
  can't introduce themselves or install anything. `mads up` finds the AppImage
  file from outside (`pkg/appdiscover`: the parent's `APPIMAGE`/`APPDIR`, the
  FUSE mount, the AppImage magic, ownership, a writable folder) and records it in
  `up.json`'s `app` with `installer: "services"`. Staging is unchanged; on the
  person's click `POST /update/app/install` (here, `appinstall.go`) replaces the
  file like the shell would (temp file beside it, one `.previous`, success by
  sha256) and `app.action` becomes `relaunch`; the window then says to quit and
  reopen mads, since such an app can't relaunch itself. Linux AppImage only.
- **Apply requests**: `POST /update/apply` writes the request file
  (`pkg/upctl`: switch to this version, now or when idle); `DELETE /update/apply`
  withdraws it. It also reports the switch's progress and `mads up`'s state in
  `GET /update/status`.
- **The newest known release** (docs/RELEASES-DESIGN.md decision 24): each check whose
  manifest verified is kept in `$MADS_HOME/run/update-check.json` (0600) and loaded at
  start; a failed check never replaces it, and a different manifest URL ignores it.
  `GET /update/status` reports it as `newest_known`, and `GET /update/behind?v=<version>…`
  says which of those versions are clean releases older than it (the Paired devices view's
  "Update available"). Only this service orders versions; local, no network.

- **A paired device's request** (R6): `POST /update/stage` and `POST /update/apply` take an
  optional body from the Router: `{"version", "by":{"device","name"}}` on stage, `{"mode",
  "version", "by"}` on apply. A named version is only ever what this service's own verified
  check offers (409 otherwise, and 409 on a dev, dirty or unstamped build); `by` goes into
  `update-request.json` (`upctl.Request.By`) and on to `mads up`'s switch state, so the status,
  `mads update status` and the app-wide banner can name the device. Only the install token's
  holder reaches this service and the mesh denies `/update/*`, so `by` is the Router's word.
- **Milestone events** (decision 26): durable, session-less `update.*` events in the host's log, for
  a local update as for a remote one (`by` omitted). This service writes `update.requested` (a
  local `POST /update/stage` that starts a download; a paired device's is written by the
  Router's runner, as that device), `update.staged` (the release is installed), and from
  `run/up.json`: `update.waiting` (once per request's waiting), `update.switched` and
  `update.rolled_back` (also for a switch `mads up` refused or couldn't make, which ends
  the asker's wait the same way). The switch restarts every service, so the watcher
  (`events.go`, every 2 s, a local file read) writes each outcome from the state `mads up`
  leaves, once: the state names its request (`SwitchState.RequestedAt`), and
  `run/update-events.json` remembers the keys already written, saved after the event is
  appended (a crash between the two repeats an event; it never loses one). A Data
  Service that is down is retried on the next pass.

It does **not**:
- Make the switch. That is `mads up` (`cmd/mads/up_switch.go`): it reads the
  request file, waits for idle if asked, backs up the database, repoints
  `current` and execs the new version. This service only writes the request.
- Know what is busy. Only the Router knows which sessions and pipeline runs have
  a live child, so the idle test asks it (`GET /update/internal/busy`). If it cannot
  find out, `GET /update/status` fails with 502; not knowing is never "idle".
- Own state. There is no database; the Settings feed URL is read from the Data
  Service on each request, and everything else is files under `$MADS_HOME`.

Its only caller is the **Router**, which keeps the public `/update/*` routes and
reverse-proxies them here as the install token's holder (the browser's own
credentials stop at the Router). The service listens on loopback behind the
install token (`localauth`), like the Data Service and the Router; nothing else
reaches it, and the mesh denies every `/update/*` route. The CLI (`mads update`)
and the UI both go through the Router.

## Running

`mads up` starts it alongside the Data Service and waits for its `/health`
before it prints the ready line. It is **not critical**: if it dies, `mads up`
logs that, restarts it with a growing pause (1 s, 2 s, 4 s ... 30 s), and goes on;
the Router answers 502 on `/update/*` until it is back. The Data Service, Router
and Mesh Service dying still stops everything.

    update -addr localhost:17376 -data-url http://localhost:17374 \
           -router-url http://localhost:17373

`scripts/app.sh` starts it too (and a crash there leaves the rest running). The UI
e2e and `scripts/e2esmoke` harnesses start only the Router and Data Service, so
`/update/*` answers 503 there ("the Update Service is not configured").

## Layout

- `main.go`: flags, the front door, the busy callback to the Router.
- `internal/api/app.go`: the app layer's policy (`decideApp`, `shellGate`) and its disk probes.
- `internal/api`: the handlers and their tests (check, stage, status, apply, cancel).
- The end-to-end gate (real CLI, Router, this service, a signed test release) is
  `scripts/updatesmoke`, run by `scripts/release-gate.sh`.
