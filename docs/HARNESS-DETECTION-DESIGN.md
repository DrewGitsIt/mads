# Harness detection — design (agreed 2026-12-01)

First increment of the Provider story: **how mads knows which agent
harnesses are on a device, and that the one it drives is the one the user
actually uses.** Version tracking, the local update experience and the
remote (mesh) update experience build on the inventory defined here; they
are previewed at the end and designed next.

Evidence base:
- `docs/research/harness-install-landscape.md`: install channels, paths,
  version output, config/auth homes and self-update mechanisms for 15
  harnesses, every fact marked sourced, inferred or observed locally.
- `tools/harnessscan` (spike): lists every copy of every catalog harness on
  this device. It compares the copy the user's login shell runs with the
  copy `pkg/binlocate` picks, under both a terminal environment and a
  desktop-launch one (`env -i HOME=… PATH=/usr/bin:/bin…`).

Boundary: the "Mesh sync and updates" session owns mads's *own* version,
`pkg/buildinfo`, `/version`, `/mesh/hello` and the install layout
(`docs/RELEASES-DESIGN.md`). This design owns harnesses. Where it touches
`/mesh/hello`, the change is proposed to that session, not made unilaterally.

## The user story

> I have ChatGPT (or Claude Code, or goose…) installed and signed in. I
> install mads. mads drives *that* agent, the same copy, version, settings
> and sign-in I use, with no extra setup. mads also shows me every other
> agent on this machine, including ones it can't drive yet.

"Matches the user's experience" means four things line up between what
mads spawns and what the user runs:

| Axis | What must match | How it goes wrong today |
|---|---|---|
| Binary | the same file the user's terminal or app runs | mads's PATH differs from the login shell's; several copies exist |
| Version | follows from the binary | stale CLI on PATH while the app's bundled copy auto-updates |
| Config home | `CODEX_HOME`, `CLAUDE_CONFIG_DIR`, `GOOSE_CONFIG_DIR`, `HERMES_HOME`… | relocation vars set in the shell rc, not in mads's env |
| Sign-in | the auth that home holds | Claude Desktop's bundled claude has a separate sign-in from the CLI |

## What the spike found (this machine, 2026-12-01)

Desktop-launch environment, before the quick wins:

1. **Claude Code not found at all.** `~/.local/bin` isn't on a
   GUI-launched PATH, and binlocate had no fallback for `claude`.
2. **goose resolved to the Goose Desktop Electron app.** The Goose Desktop
   deb installs `/usr/bin/goose → /usr/lib/goose/Goose`. Running it opens
   a window. The Desktop app's real CLI, `/usr/lib/goose/resources/bin/goose`
   1.57.1, was in no known location.
3. **npm/nvm installs can be found but not run.** `#!/usr/bin/env node`
   needs `node` on the *spawn* PATH, not just a resolved binary path.

In any environment:

4. **Several copies of one harness is the normal case.**
   - claude: 2.1.322 (native installer) and 2.1.215 (Claude Desktop's
     bundled copy, separate sign-in).
   - codex: 0.172.0 (standalone install) and 0.173.0 (app-server daemon
     copy, which updated itself *during the spike session*).
   - goose: 1.45.0 (old CLI install, below mads's compat floor) and 1.57.1
     (Desktop's bundled CLI).
5. **The user's shell wraps the name:** `alias claude='claude
   --dangerously-skip-permissions'`. mads must not adopt alias flags,
   since trust is mads's own axis, but should show them.
6. **Config homes exist without binaries** (OpenCode, Copilot): uninstalled,
   or installed where the catalog doesn't look.

ChatGPT specifically (research §ChatGPT): Codex.app was renamed ChatGPT
(bundle id `com.openai.codex`). The app, CLI and IDE extension share
sign-in in `$CODEX_HOME` (default `~/.codex`), so **a user signed into the
ChatGPT app is already signed in for `codex app-server`**. The exceptions
are a custom `CODEX_HOME`, or `cli_auth_credentials_store=keyring`, whose
keyring account is hashed from the CODEX_HOME path (inferred). The app
bundles the CLI at `Contents/Resources/codex-cli/bin/codex` (builds since
~Sept 2026) and updates it itself (Sparkle; Store/MSIX on Windows).

## Quick wins (landed with this draft, `pkg/binlocate`)

- codex: the current ChatGPT.app path (`codex-cli/bin/codex`) and the
  `Codex.app` name; the app-server daemon's copy; Homebrew cask paths.
  `{CODEX_HOME}` in a location means `$CODEX_HOME`, else `~/.codex`.
- claude: the native installer's `~/.local/bin/claude`, the legacy
  `~/.claude/local/claude`, Homebrew. Claude Desktop's copy deliberately
  excluded (separate sign-in).
- goose: the Linux Desktop package's bundled CLI, `~/.local/bin`, Homebrew.
- kiro-cli: its installer's `~/.local/bin`.
- **Never exec a desktop app.** `Find` walks PATH itself and skips Electron
  executables. On Linux these sit next to `chrome-sandbox` or
  `resources/app.asar`; on macOS they are `X.app/Contents/MacOS/*` beside
  an `Electron Framework.framework`. Native CLIs packaged as an `.app`
  (codex's `CodexCLI.app`) stay eligible. When a desktop app is the only
  hit, `Find` returns a `DesktopAppError`, and `Resolve` returns a path
  that can't exist and says why, so exec fails instead of opening a window.

These fix the "not found" and "GUI app" bugs. They don't fix "mads picks a
different copy than the shell". Under a desktop launch, goose now resolves
to Desktop's 1.57.1 while the terminal runs 1.45.0. Fixing that needs the
design below.

## Design

### D1. Capture the user's environment, once, off the hot path

On router start, and on demand (Settings "Rescan"), run the user's login
shell non-interactively, the same technique VS Code uses:

```
$SHELL -ilc 'printf "\n<marker>%s<marker>\n" "$PATH"; env -0'   # stdin /dev/null, own pgid, 10 s timeout
```

- **Shell:** `$SHELL`, else the passwd entry, since a GUI launch can leave
  `$SHELL` unset.
- **What is kept:** `PATH` plus an allowlist of harness-relevant variables
  that the catalog declares (`CODEX_HOME`, `CLAUDE_CONFIG_DIR`,
  `GOOSE_*`, `HERMES_HOME`, `NVM_BIN`, `XDG_*_HOME`, …). The full
  environment is never adopted wholesale: rc files export secrets and
  junk, and the isolated-env rules in `pkg/agentenv` still govern spawns.
- **Cache:** `$MADS_HOME/shellenv.json`, with the shell, the time and a
  hash of the rc files' mtimes. It is re-captured when that hash changes
  or on Rescan.
- **Use 1, finding:** `binlocate` searches the captured PATH *before* the
  process's own PATH. With `$MADS_AGENT_BIN_DIR` set, capture is skipped
  entirely, so hermetic tests stay hermetic.
- **Use 2, spawning:** the adapter's child env gets the captured PATH
  (fixes the `env node` shebang) and the captured relocation vars (fixes
  config-home drift). This lives in `pkg/agentenv`, the one place that
  builds child envs.
- **Failure:** fall back to process PATH + known locations (today's
  behaviour) and show a warning row ("couldn't read your shell's PATH —
  using defaults").

This must not depend on how `mads up` launches the services. launchd,
systemd and `.desktop` launchers all give minimal PATHs, and the
supervisor belongs to the releases session.

### D2. A harness catalog, including harnesses mads can't drive

One entry per known harness, embedded in the binary. Fields come from the
research tables:

```yaml
id: codex
display_name: Codex (ChatGPT)
registry_id: …                # ACP registry link, for latest-version + ACP launch data
supported_by: codexcli        # adapter package, or empty = detect-only
bins: [codex]
locations:                    # tried after shell PATH and process PATH, in order
  - ~/.local/bin/codex
  - "{CODEX_HOME}/packages/standalone/current/bin/codex"
  - /Applications/ChatGPT.app/Contents/Resources/codex-cli/bin/codex
  - …
copies:                       # copies to *report* but never pick by default
  - { glob: "{CODEX_HOME}/packages/app-server-daemon/releases/*/bin/codex", role: daemon }
version:
  args: [--version]           # or file: codex-package.json — no exec needed
  parse: semverish
config:
  env: CODEX_HOME
  default: ~/.codex
auth:                         # file-only probes; never a network call
  - { file: auth.json, means: signed_in }
channels:                     # realpath pattern → install channel (drives updates later)
  - { match: "/packages/standalone/", channel: codex-standalone }
  - { match: "ChatGPT.app/", channel: chatgpt-app }
  - { match: "/node_modules/@openai/codex/", channel: npm }
  - { match: "/Caskroom/codex/", channel: homebrew-cask }
```

- This is the `detect:` half of the descriptor in
  `docs/DECLARATIVE-PROVIDERS-DESIGN.md`, landed first. When `providers/load`
  is built, these fields move into the descriptor unchanged.
  `knownProviderBinaries` (preflight) and `knownLocations` (binlocate)
  are folded into the catalog, giving one source of truth.
- **Detect-only entries** (OpenCode, Cursor, Copilot, Amp, Qwen, droid,
  Cline, Crush, aider, the ACP adapters) are what lets mads
  show "every other harness on this device".
- **The ACP registry cannot seed this catalog.** It has no binary names,
  paths, version commands or config homes. It is linked by `registry_id`
  only, for latest-version and ACP launch data.

### D3. The inventory: every copy, then one choice

For each catalog entry, `pkg/harnessinv` (spike: `tools/harnessscan`):

1. **Collect** candidates from the captured shell PATH, the process PATH,
   `locations` and `copies`, all deduped by realpath.
2. **Classify** each copy:
   - channel, from the realpath patterns;
   - desktop-app guard (binlocate's `isDesktopApp`);
   - fingerprint: realpath + size + mtime.
3. **Version** each non-GUI copy whose fingerprint changed since the last
   scan. The probe is the catalog's command, run with a timeout and in its
   own process group, or a file read where the catalog says so. Hermes
   keeps its `hermesinstall` readiness gate, and `hermes --version` is
   never run.
4. **Config/auth:** resolve the config home with the captured env, then
   check that it exists and which auth markers are present.
   - Files only, so mads never phones home.
   - macOS keychain items are checked by existence only
     (`security find-generic-password -s <service>` without `-w`, which
     doesn't prompt). The item names are unverified per the research.
5. **Shell wraps:** record any alias or function in front of the name (one
   `$SHELL -ic 'type …'` per scan), for display only.
6. **Choose the primary copy** (decision 1). This applies only to
   harnesses with a mads adapter; detect-only harnesses are listed, never
   chosen. Version plays no part:
   - a per-device user **pin**, if set and still present;
   - else the first non-GUI hit on the **captured shell PATH**, which is
     what the user's terminal runs;
   - else the first non-GUI `location`, which covers app-bundled CLIs
     (ChatGPT-only and Goose-Desktop-only users);
   - `copies` (Claude Desktop's claude, codex's daemon) are never chosen
     automatically.
7. **Flag ambiguity:** more than one non-GUI copy with *different*
   versions produces a notice, not an error. For example: "Your terminal's
   goose is 1.45.0, Goose Desktop's is 1.57.1. mads uses the terminal's ·
   Use Desktop's".

`binlocate.Find` becomes a thin read of the inventory's primary choice,
keeping its `$MADS_AGENT_BIN_DIR` contract. Preflight rows are generated
from inventory entries. The compat window check (`pkg/preflight/compat.go`)
is informational at most and never affects the choice (decision 5).

### D4. Surfaces

- **Preflight, the wizard and Settings → Providers** show, per harness:
  the primary copy (path, version, install channel, signed-in state), the
  other copies behind a disclosure, the ambiguity notice with a pin
  control, and any shell-wrap note.
- **A "Detected on this device" section** lists detect-only harnesses with
  their versions, and links to "attach via ACP" where the declarative
  providers work makes that possible.
- **API:** `GET /harnesses` (the inventory, which needs no new data store:
  in memory plus a cache file) and `POST /harnesses/rescan`. Pins are
  stored per device in `$MADS_HOME/harness-pins.json` (task 4).
- **Mesh:** each device's inventory summary (id, version, channel,
  signed-in) is what remote views and remote updates need.
  The proposal is a `harnesses` field on `/mesh/hello`, or a separate
  `/mesh/harnesses` if the releases session prefers to keep hello small.
  Their call.

## Preview: versions and updates (next increments)

The inventory provides what those need:

- **Change detection:** the fingerprint changes when a self-updater swaps
  the binary. Codex's daemon does this hourly; claude, goose, gemini,
  OpenCode, Copilot and Kiro update in place. A cheap stat on a timer, or
  before a session spawn, catches it without re-running `--version` each
  time.
- **Running sessions vs. installed copy:** a session keeps the binary it
  was spawned with. Recording the spawned copy's fingerprint on the
  session lets the UI say "this session runs codex 0.172.0; 0.173.0 is now
  installed" and offer a restart.
- **Update ownership follows the install channel.**
  - Self-updating channels (claude native, codex standalone and daemon,
    the ChatGPT app, Goose Desktop): mads observes and reports; it may
    trigger the harness's own `update` command but never overwrites files.
  - Package-manager channels (npm, brew, apt): mads runs the documented
    package-manager command with the user's consent.
  - The research flags that goose's self-updater overwrites
    Homebrew-owned and app-owned binaries, so mads must not cause that.
- **Compatibility:** not hand-maintained version windows (decision 5). If
  the versions increment needs a compatibility signal, it should come from
  evidence mads gathers itself, such as a session failing to start on a
  version, rather than from a table someone has to keep editing.
- **Remote:** a harness update on another device reuses the sign-in-
  anywhere host-runner pattern at admin level, as the releases session
  proposed for mads's own updates (their R6). One pattern, not two.

## Decisions (Drew, 2026-12-01)

1. **The choice follows what mads can talk to, and "can talk to" means
   mads has an adapter for the harness.** mads drives a CLI, never a
   desktop app. For a supported harness, the copy the user's terminal
   runs is the primary copy and the desktop app doesn't matter. A desktop
   app's bundled CLI is chosen only when no terminal copy exists (the
   ChatGPT-only or Goose-Desktop-only user). Version does not affect the
   choice. For goose here, the terminal's 1.45.0 is chosen, and Goose
   Desktop's 1.57.1 appears in the "other copies" notice with a pin
   option.
2. **Shell environment capture is silent** (D1), with a Settings line
   naming where PATH came from.
3. **The catalog is embedded YAML** (D2), detection fields only, validated
   at load.
4. **Windows is deferred indefinitely.** Recorded paths stay in the
   research doc.

## Tasks (proposed order)

1. ✅ binlocate quick wins + tests (this draft).
2. ✅ `pkg/shellenv`. As built:
   - `Apply` runs `$SHELL -i -l -c` once at router start and in
     `mads run`. Session and pipeline children inherit the router's
     environment, so they don't capture again.
   - It edits the process environment itself, so binlocate, preflight and
     every adapter's `agentenv.Build(…, os.Environ(), …)` pick it up with
     no per-adapter changes.
   - The variable list is `agentenv.HarnessHomeVars`. Isolated mode now
     lets those variables through too: without `CODEX_HOME`, an isolated
     codex would read `~/.codex` and look signed out.
   - Env is run as `/usr/bin/env`, so a mangled rc PATH can't break the
     capture.
   - New preflight row `shell_env`, which says where PATH came from; no row
     for hermetic runs. `MADS_SHELL_ENV=off` disables capture.
3. ✅ `pkg/harnesscatalog`. As built:
   - 17 YAML files in `pkg/harnesscatalog/harnesses/`: the 6 with adapters
     (agy added 2026-12-23) plus 11 detect-only (Qwen, OpenCode, Crush,
     Cline, Cursor, Copilot, Amp, droid, aider, and the two official ACP
     adapters). Gemini CLI's entry was dropped 2026-12-23: it stopped
     serving consumer accounts on 2026-06-18
     (`docs/ANTIGRAVITY-ADAPTER-DESIGN.md` decision 8).
   - Validated at load: unknown keys, schema version, path shape, binary
     names and duplicates are all refused. A test requires every variable
     an adapter's paths read to be in `agentenv.HarnessHomeVars`.
   - Paths use shell syntax, `${CODEX_HOME:-~/.codex}/…`, and replace the
     one-off `{CODEX_HOME}` from the quick wins.
   - binlocate's harness locations and preflight's `knownProviderBinaries`
     are now built from the catalog. The preflight table is unchanged
     field for field; only hermes's `Ready` hook stays in Go.
   - `tools/harnessscan` reads the catalog too.
   - `registry_id` is left empty everywhere: the research didn't record
     the ACP registry's ids, and guessed ones would be wrong data.
4. ✅ `pkg/harnessinv` + `pkg/harnesspin`. As built:
   - **One choice algorithm.** The chosen copy is `binlocate.Find`'s
     answer, reported rather than recomputed. Find gained the pin step
     (pin, then PATH, then catalog locations); a pin to a removed copy or
     to a desktop app is skipped.
   - **Pins live in `$MADS_HOME/harness-pins.json`, not the Data Service**
     (a change from D4). binlocate reads them in every process that
     spawns a harness, and some run without a Data Service. The router
     now exports its `-mads-home` as `MADS_HOME`, so children agree.
   - **Versions are probed only when a fingerprint changes** (realpath,
     size, mtime), at most 4 at a time, and cached in
     `$MADS_HOME/harness-versions.json`. A rescan of this machine takes
     ~150 ms.
   - **Notices:** `versions_differ` (candidates only; reported copies and
     desktop apps don't count), `pin_missing`, `only_desktop_app`,
     `config_without_binary`.
   - Harnesses with an adapter are always listed; detect-only ones only
     when something was found.
   - **Catalog change:** codex's app-server daemon copy moved from
     locations to copies (`codex-daemon`). It updates itself hourly,
     ahead of the user's CLI, so as a candidate it raised a permanent
     "different versions" notice.
   - Version parsing (`Version.ParseVersion`) and hermes's readiness gate
     (`harnessinv.ReadyChecks`) each have one home; preflight uses both.
   - `go run -tags perf ./tools/harnessscan -inventory` prints the inventory.
   - Shell alias/function detection (D3 step 5) is deferred to the UI
     task, which is where it's shown.
5. ✅ Router API. As built:
   - Routes: `GET /harnesses`, `POST /harnesses/rescan` (re-reads the shell
     first: shellenv `Force`), `PUT`/`DELETE /harnesses/{id}/pin`.
   - Every read scans afresh (a stat per copy; only version probes are
     cached, by fingerprint), so a harness installed while mads runs
     shows up without a rescan, as preflight always behaved. The version
     cache is warmed in the background at router start.
   - A pin is accepted only for a copy the scan found that isn't a desktop
     app or unusable. The API never takes an arbitrary path to run.
   - Preflight's provider rows read the inventory: same messages as
     before, plus the chosen copy's path. The `shell_env` row follows
     rescans.
   - claudecode and kirocli now resolve their binary at each spawn, as
     codex, goose and hermes already did, so a pin or a new install
     applies to the next spawn without a restart.
   - Mesh authz: read and rescan are Control (like `/preflight`); pin
     changes are Deny over the mesh until task 7 settles remote harness
     management.
6. ✅ UI. As built:
   - **Settings › Agents & models › Installed agents**
     (`HarnessesCard`). Per harness mads drives: version, sign-in state,
     the copy it runs (path and install channel) and notices.
     "N copies ▾" lists every copy with "Use this copy" (pin) on each
     runnable one, and "Use default" when pinned. Desktop apps and
     reported-only copies (Claude Desktop's, the codex daemon's) are
     labelled and not offered. Below that, "Also on this device" lists
     detect-only agents, plus a Rescan button.
   - The same card sits under the checks in the first-run wizard's
     preflight step: the "install mads, keep your agent" moment.
   - Preflight's `shell_env` row ("Shell environment") shows where PATH
     came from.
   - Tests: vitest (card, wizard step), e2e (`first-run.spec` asserts the
     card finds a harness dropped in after boot; `settings.spec` covers
     the card and Rescan). The pin flow was verified against this
     device's real installs in a scratch stack. e2e can't, since hermetic
     runs see one stand-in per harness.
   - Shell alias display (D3 step 5) is still not built: a nice-to-have,
     left for later.
7. ✅ Mesh: **decided (Drew, 2026-12-02): option (c).**
   - Nothing harness-related goes on `/mesh/hello`: checking and updating
     harness versions on a paired device is on demand.
   - A device reads another's inventory through the existing peer
     forward, `/peers/{peer}/harnesses` (authz Control).
   - Remote pin changes and harness updates will reuse the releases R6
     admin host-runner, designed with the remote-update increment. Until
     then, pin routes are Deny over the mesh.
   - Recorded for the releases workstream in `docs/RELEASES-DESIGN.md`
     ("Note from the harness workstream").

## Increment 2: version tracking (built 2026-12-02)

Goal: mads knows which version of each harness it runs, notices when that
changes (most harnesses update themselves), and tells a session whose
harness changed under it. Built on the inventory's fingerprints. Local only:
nothing here makes a network call, so it isn't an update check (spec §14.3).

- **V1: what each session runs.** When a session's harness is ready, the
  runner records the binary's path and version on the `provider_ready`
  provisioning event (`harness_path`, `harness_version`).
  `harnessinv.Scanner.Identify` reads the version from the probe cache
  by fingerprint, so it normally doesn't exec anything. Providers outside
  the catalog (fake) record nothing.
- **V2: change history.** The inventory service compares each scan's
  chosen copy, for harnesses mads drives, with the last seen state. That
  state is kept in `$MADS_HOME/harness-state.json`, so a change made while
  mads was stopped is still reported. The first scan ever is a silent
  baseline. Each change becomes a system-level `harness.changed` event:
  `installed`, `removed`, `updated` (same path, new version or resolved
  binary) or `switched` (another path: a pin, a PATH change). The router
  re-checks every 5 minutes (a stat per copy) to catch self-updaters while
  nobody has Settings open.
- **V3: a session told its harness changed.** The session workspace shows
  a banner when a `harness.changed` for its provider was logged after its
  latest `provider_ready`: "Codex (ChatGPT) was updated to 0.173.0 · This
  session started on … 0.172.0 and keeps running it until the agent
  restarts · Restart agent". Restart reuses the existing bounce. It's built
  from events only (history, then live), with no scan on open, and is off
  for sessions on another device. A removal is worded without a restart,
  since a restart would fail.
- Verified: Go tests (runner stamping, change kinds, restart persistence,
  the Data Service accepting the event); vitest (drift logic);
  `ui/e2e/harness-drift.spec.ts` (banner, then cleared by Restart agent);
  and a scratch stack on this device (baseline, then `switched` events
  from a real pin and unpin).

### Decisions (Drew, 2026-12-02)

6. **Compatibility is learned, not maintained (spec §14.9, option b).**
   - Every session start records (harness, version, outcome) on this
     device.
   - Warn when the version mads would run has never started a session
     here but an earlier one has, worded more strongly if it has failed.
   - The hand-kept windows in `pkg/preflight/compat.go` are removed.
7. **Update checks: Settings may check asynchronously; running an update
   is always explicit.** Opening Settings fetches the latest versions in
   the background (cached; no blocking). Nothing is ever installed without
   a click on Update.

## Increment 3: learned compatibility and local updates (built 2026-12-02)

### Evidence of what works (decision 6)

- **Recording.** The session runner appends one line per start to
  `$MADS_HOME/harness-starts.jsonl`: harness, version, ok or failed
  (with the error), time. A success is the `provider_ready` it already
  stamps. A failure is a provider Start error, identified the same way.
  Lines are small, appended (atomic for a local append), and written by
  whichever session process started.
- **Judging.** Only the chosen copy of a harness with an adapter is
  judged.
  - If this harness has a successful start at some version but none at
    the chosen version, there's a notice. `version_failing` when the
    chosen version has failures: "goose 1.58.0 failed to start 2 sessions
    on this device; 1.57.1 last worked on Dec 1". `version_untried`
    otherwise: "goose 1.58.0 hasn't started a session on this device yet;
    1.57.1 has".
  - No evidence at all (a fresh install) says nothing.
- **Shown** on the Installed agents card, and as preflight's provider row
  warning in place of the old compat window.

### Latest versions (decision 7)

- **Sources**, per catalog entry (`updates.latest`), all verified
  2026-12-02:
  - npm registry `dist-tags.latest`: claude (`@anthropic-ai/claude-code`),
    codex (`@openai/codex`);
  - GitHub releases, highest non-prerelease `vN.N.N` tag: goose
    (`aaif-goose/goose`), hermes (`NousResearch/hermes-agent`; its canary
    builds are prereleases);
  - kiro: no public source found, so "can't check".
- `GET /harnesses/updates` answers from a one-hour cache and refreshes in
  the background. The UI calls it when the card mounts: the async check
  on opening Settings. Anonymous requests that carry nothing about the
  device.

### Running an update (always explicit)

- **Per install channel** (catalog `updates.channels`): either the copy's
  own update command, another command, or a manual note. Never per
  harness:
  - claude: `claude update` on native and npm installs. On Homebrew,
    `brew upgrade --cask claude-code` (or `claude-code@latest`): there
    `claude update` only prints that command and exits 0 (increment 6).
  - codex: `codex update`, which detects its own install method. The
    ChatGPT app's copy is manual: the app updates it.
  - goose:
    - installer copy: `goose update`;
    - Homebrew: `brew upgrade block-goose-cli`;
    - Goose Desktop: manual. `goose update` would overwrite an app- or
      brew-owned binary (research §4).
  - kiro: installer copy `kiro-cli update`; the app and Homebrew copies
    are manual or brew.
  - hermes: `hermes update`, the sibling of `hermes-acp`.
  - A copy whose channel isn't known: manual ("update it the way you
    installed it").
- **Routes:** `POST /harnesses/{id}/update` starts it for the chosen
  copy, one at a time per harness. `GET /harnesses/{id}/update` reports
  state and an output tail. The command runs with the user's shell
  environment and stdin closed, in its own process group, with a
  10-minute limit and no sudo.
- **Afterwards:** a rescan, so the change lands as a `harness.changed`
  `updated` event, and any session still on the old version shows its
  banner.
- **The UI** shows "Update to X" only when a command exists. The confirm
  step names the exact command and how many running sessions use the
  harness (they keep the old version until restarted).

### As built (increment 3)

- **Evidence:** as designed (`harnessinv.RecordStart` / `LoadEvidence`,
  judged during each scan). Preflight's provider row takes its warning
  from the notice. `compat.go` and `semver.go` are gone.
- **Latest:** `harnessinv.LatestChecker`, with an hour's cache. A failed
  refresh keeps the last good version and notes the error. It makes no
  network calls under `$MADS_AGENT_BIN_DIR`, so CI and e2e never reach
  npm or GitHub. Verified against the real registries on this device:
  claude 2.1.334, codex 0.173.0, goose 1.61.1, hermes 0.23.6.
- **Update:** each harness carries its `update` plan (argv or note).
  `Service.StartUpdate` runs one job per harness, then rescans. An update
  that exits 0 without changing anything reads "The update ran; still
  vX".
- **UI:** a "vX available" tag; "Update to vX" only when there is a
  command; a confirm step showing the exact command and the count of
  running sessions on that harness; then "Updated to vY", or the failure
  with its output. Self-updating copies show their note instead of a
  button.
- **Not exercised for real:** no update was actually run on this
  device's harnesses, because that would change your installed tools.
  The job path is covered by tests with self-rewriting stand-ins.

## Increment 4: remote harness actions (built 2026-12-03, on the R6 runner)

Built on `services/router/internal/hostaction` (releases decisions 19–26,
a0cf5efe). New package `services/router/internal/harnessaction` holds two
kinds, `harness-update` and `harness-pin`, each with its own Runner. The
key is the harness id; the level is **admin**.

- **One path for everyone.** Local and relayed requests use the same
  routes and the same runner. The runner records milestones only for a
  device's actions, so the device activity log shows exactly what other
  devices did here.
- **Routes:**
  - `PUT`/`DELETE /harnesses/{id}/pin` and `POST /harnesses/{id}/update`:
    a relayed request must name its device and hold admin (403
    `no_device` / `needs_admin` otherwise).
  - `POST` update answers 202 with an action `{id, version, ended, job}`.
  - `GET /harnesses/{id}/update?action=ID&after=V` is the starter's
    long-poll. The update's output stays here, never in the log. Another
    starter gets 404.
  - `DELETE /harnesses/{id}/update?action=ID` lets the starter cancel.
  - Another device's live action on the same harness answers 409 `busy`,
    naming the holder.
- **Milestones** on the host's log, under the device's actor:
  - `harness.update_requested`, then `harness.update_done` or
    `harness.update_failed` (a cancellation reads "cancelled: <reason>");
  - `harness.pin_changed` when the pin ends.
  - The payload is `contracts.HarnessActionPayload`: harness, command,
    from/to version, error, pinned path. The requester reads them through
    `/peers/<host>/events`.
- **Grants:** both runners are on `hostaction.FollowGrants`. A device that
  drops below admin, or is unpaired, has its running update killed (the
  whole process group) and recorded as failed. Shutdown cancels too.
- **Mesh authz:** pin, update start and update cancel move from Deny to
  **Admin**; update status stays Control (the runner binds it to the
  starter anyway). `authz`'s admin-set test lists them.
- **harnessinv:** `StartUpdateNotify` (ends the action) and
  `CancelUpdate`.
- **Not built:** a UI for driving another device's agents. The local
  Installed agents card uses the new long-poll. A remote view (a peer's
  inventory and an Update button relayed through `/peers/<host>/…`) is the
  next UI step, if wanted.

## Increment 5: agents on all my devices (built 2026-12-03)

The screens for increment 4, per `docs/mockups/remote-agents-v2.html`
(Drew approved v2). Drew's use: "make sure the agents are updated on all
of my machines when I want them to be."

- **Device chips on Installed agents**, not a dropdown: **All devices**,
  This device, then each paired device that hosts sessions and lets this
  one control or administer it (`allDevices.gridDevices`). A chip's badge
  counts what this device may update there. No paired devices means no
  chips: the card is this device's, as before (the first-run wizard).
- **All devices is the default.** A grid of agents × devices:
  - each cell is the version that device runs, judged against the newest
    release from this device's own check (decision: one check for every
    device);
  - "Update N" per agent and "Update all (N)" count only what this device
    may update: behind, on a device it administers, with an update command
    for that copy's install channel;
  - view-only devices, copies that update themselves, and offline devices
    (last-known inventory from `localStorage`) are shown, never counted;
  - a device whose mads has no harness routes (404) says so in its column
    header.
- **Confirm, then run.** The dialog lists every update (from → to, the
  exact command, a checkbox each) and the running sessions they reach.
  Each item runs on its own device, all at once. Cells change in place
  (running → ✓ / ✗ with the error) and a summary line counts the results.
- **One device:** a chip opens the existing card for that device through
  `/peers/<device>/harnesses` (`router/harnessPeers.ts`). On a view-only
  device it is read-only.
- **The host names who asked** (Drew: use the paired device's name):
  - the device activity log words `harness.*` milestones ("spark updated
    goose 1.45.0 → 1.61.1");
  - the host's own card tags "updated by spark" while that version runs;
  - a running session's banner reads "goose was updated to 1.61.1 by
    spark".
- **Test hook:** `MADS_HARNESS_LATEST_URL` points latest-version checks at
  a stand-in registry, and works even in hermetic runs.
- **Tests:**
  - vitest: the grid model, the card across devices (chips, counts,
    confirm, run, untick, view-only, older mads), the activity wording,
    the drift banner's name.
  - e2e (`mesh-mode.spec.ts`): a real peer Router behind the stand-in Mesh
    Service, with admin granted; Update all runs the peer's `codex update`
    stand-in, the cell reads 0.173.0 ✓, and the peer's log records
    `harness.update_requested` / `_done` under `device:laptop`.
  - The mesh-network tests allow the 404 their stand-in devices give for
    `/harnesses`.

## Increment 6: Homebrew copies and slower channels (2026-12-24)

Drew's MacBook: Update ran `claude update` on a Homebrew Claude Code,
which installed nothing, exited 0, and read as "no new version". The
increment 3 claim that it routes through the package manager was wrong.

- **Tracks.** The catalog's `updates.tracks` name other places a newest
  version is read: a Homebrew cask or formula (formulae.brew.sh), or an npm
  dist-tag. A copy follows the track its install channel names, else the
  one the harness's own setting chooses (Claude Code's
  `autoUpdatesChannel: stable`; managed settings aren't read). The
  inventory's `update.track` says which. `GET /harnesses/updates` answers
  every track, so one device's check still judges all of them. A track
  that couldn't be read leaves the version unjudged.
- **brew** is the one beside the copy, else PATH's.
- **Nothing installed** while a newer version is known reads "The update
  command ran but didn't install vX", with the command's output.
- **Running sessions.** Tested with a real Homebrew (on Linux, 2.1.322 to
  2.1.352, a `claude mcp serve` running): the process survives, but brew
  deletes the version it runs. Claude Code's shell wrappers call that
  binary: `grep` and `find` fall back to the system's, `rg` fails unless
  installed separately. The confirm step says so (`removes_old`). The
  native installer keeps old versions, so its sessions are unaffected.
