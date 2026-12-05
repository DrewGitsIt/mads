import type { RelaunchPlan } from "./relaunch";
import { cleanChildEnv } from "./services";

/**
 * The watchdog for the two kinds of app relaunchWatch.ts does not cover: a
 * deb and a macOS bundle (docs/RELEASES-DESIGN.md "As built (one-click
 * mechanism)", gap 2). Same idea as the AppImage's: a helper outside the app
 * waits for the old process to exit, starts the new app, and watches for
 * run/shell-ready.json naming the expected version. What it can do when the
 * app doesn't come up differs:
 *
 *  - macOS: `<bundle>.previous` (kept by the swap, planMacSwap) is moved back
 *    over the bundle, through the admin dialog if the user can't write there,
 *    and the old app is started.
 *  - deb: `apt` replaced the files, so there is nothing to rename back. If the
 *    app kept the previous .deb (it is still under staged/app/ when the
 *    running version came from an earlier update), the helper reinstalls it
 *    through the same root helper, which asks for permission again: this is a
 *    failure path with the person at the machine (a deb is never installed by
 *    a remote update). Without one, it says what happened (a marker file
 *    the next start tells, a desktop notification when there is a way to show
 *    one, the log) and leaves the app alone.
 *
 * Both write run/app-update-failed.json when the new app did not come up.
 * `decideFailureNotice` is what the next app to start does with it.
 */

/** The common head: close inherited descriptors, wait for the old process, log helper. */
const HEAD = [
  'if [ -n "$BASH_VERSION" ]; then',
  '  for f in /proc/self/fd/*; do n=${f##*/}; [ "$n" -gt 2 ] && eval "exec $n>&-"; done',
  "fi",
];

const SAY = "say() { mkdir -p \"$(dirname \"$log\")\" 2>/dev/null; printf '%s mads relaunch: %s\\n' \"$(date -u +%Y-%m-%dT%H:%M:%SZ)\" \"$*\" >>\"$log\" 2>/dev/null; }";

const WAIT_OLD = [
  "n=0",
  'while kill -0 "$pid" 2>/dev/null; do',
  "  n=$((n+1)); [ $n -gt 600 ] && exit 1",
  "  sleep 0.2",
  "done",
];

/** The ready check: a file newer than the stamp, naming the version. Sets `up=1`. */
const WATCH_LOOP = (childCheck: boolean): string[] => [
  "up=0; i=0; max=$((secs*5))",
  'while [ "$i" -lt "$max" ]; do',
  '  if [ -n "$stamp" ] && [ "$ready" -nt "$stamp" ] && grep -qF "\\"version\\":\\"$ver\\"" "$ready" 2>/dev/null; then up=1; break; fi',
  ...(childCheck ? ['  if ! kill -0 "$child" 2>/dev/null; then say "the new app exited before it came up"; break; fi'] : []),
  "  i=$((i+1)); sleep 0.2",
  "done",
  '[ "$up" = 0 ] && [ "$i" -ge "$max" ] && say "the new app did not come up in ${secs}s"',
];

/** Writes the failure marker the next start reads. $1 is the reason. */
const WRITE_MARKER = [
  "mark() {",
  '  mkdir -p "$(dirname "$marker")" 2>/dev/null',
  '  printf \'{"version":"%s","at":"%s","reason":"%s"}\\n\' "$ver" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$1" >"$marker" 2>/dev/null',
  "}",
];

/**
 * deb. Arguments: $1 old pid, $2 ready file, $3 expected version, $4 log
 * file, $5 seconds, $6 marker file, $7 previous .deb ("" for none), $8 its
 * sha256, $9 its version, $10 the root install helper, then the app to start
 * and its arguments.
 */
export const DEB_RELAUNCH_WATCH_SCRIPT = [
  ...HEAD,
  "pid=$1; ready=$2; ver=$3; log=$4; secs=$5; marker=$6; pdeb=$7; psha=$8; pver=$9; shift 9; helper=$1; shift",
  SAY,
  ...WRITE_MARKER,
  ...WAIT_OLD,
  'stamp=$(mktemp 2>/dev/null) || stamp=""',
  'say "starting $1 (expecting version $ver)"',
  'setsid "$@" &',
  "child=$!",
  ...WATCH_LOOP(true),
  'if [ "$up" = 1 ]; then say "the new app is up"; rm -f "$stamp" "$marker"; exit 0; fi',
  'kill -TERM -- "-$child" 2>/dev/null; sleep 1; kill -KILL -- "-$child" 2>/dev/null',
  'rm -f "$stamp"',
  'mark "the new app did not start"',
  // Reinstall the previous package, if the app kept one, through the root helper (it asks again).
  'if [ -n "$pdeb" ] && [ -f "$pdeb" ] && [ -x "$helper" ] && command -v pkexec >/dev/null 2>&1; then',
  '  say "reinstalling the previous mads $pver from $pdeb (asks for permission)"',
  '  if command -v timeout >/dev/null 2>&1; then timeout 300 pkexec "$helper" "$pdeb" "$psha" >>"$log" 2>&1; else pkexec "$helper" "$pdeb" "$psha" >>"$log" 2>&1; fi',
  '  now=$(dpkg-query -W -f=\'${Version}\' mads 2>/dev/null | tr "~" "-"); want=$(printf %s "$pver" | sed "s/^v//" | tr "~" "-")',
  '  if [ -n "$now" ] && [ "$now" = "$want" ]; then say "the previous mads $pver is back; starting it"; exec "$@"; fi',
  '  say "could not put the previous mads back (dpkg says ${now:-nothing})"',
  "else",
  '  say "no previous package to put back: the new mads $ver stays installed but did not start"',
  "fi",
  'if command -v notify-send >/dev/null 2>&1; then notify-send "mads $ver did not start after updating" "The services run the new version. See $log, or reinstall mads from the release page." >/dev/null 2>&1; fi',
  "exit 1",
].join("\n");

/**
 * macOS. Arguments: $1 old pid, $2 ready file, $3 expected version, $4 log
 * file, $5 seconds, $6 marker file, $7 the .app bundle, then the command that
 * starts it (open -n <bundle> --args ...). `open` returns at once, so only the
 * ready file or the timeout decides. A failure kills what runs from the
 * bundle, moves `<bundle>.previous` back (plain, then through the admin
 * dialog), and starts the old app.
 */
export const MAC_RELAUNCH_WATCH_SCRIPT = [
  ...HEAD,
  "pid=$1; ready=$2; ver=$3; log=$4; secs=$5; marker=$6; bundle=$7; shift 7",
  SAY,
  ...WRITE_MARKER,
  ...WAIT_OLD,
  'stamp=$(mktemp 2>/dev/null) || stamp=""',
  'say "starting $bundle (expecting version $ver)"',
  '"$@" >/dev/null 2>&1 &',
  ...WATCH_LOOP(false),
  'if [ "$up" = 1 ]; then say "the new app is up"; rm -f "$stamp" "$marker"; exit 0; fi',
  'rm -f "$stamp"',
  'pat=$(printf %s "$bundle/Contents/" | sed \'s/[][\\.*^$+?(){}|]/\\\\&/g\')',
  'pkill -TERM -f -- "$pat" 2>/dev/null; sleep 1; pkill -KILL -f -- "$pat" 2>/dev/null',
  'mark "the new app did not start"',
  'prev="$bundle.previous"',
  "swap='rm -rf \"$1.failed\"; mv \"$1\" \"$1.failed\" && mv \"$2\" \"$1\" && rm -rf \"$1.failed\"'",
  'if [ ! -d "$prev" ]; then',
  '  say "no previous app to put back at $prev"',
  'elif /bin/sh -c "$swap" sh "$bundle" "$prev" >>"$log" 2>&1; then',
  '  say "put the previous app back: $bundle"; restored=1',
  'elif command -v osascript >/dev/null 2>&1 && osascript -e \'on run argv\' -e \'do shell script "/bin/sh -c " & quoted form of (item 1 of argv) & " sh " & quoted form of (item 2 of argv) & " " & quoted form of (item 3 of argv) with administrator privileges\' -e \'end run\' "$swap" "$bundle" "$prev" >>"$log" 2>&1; then',
  '  say "put the previous app back, with administrator permission: $bundle"; restored=1',
  "else",
  '  say "could not put the previous app back (it is at $prev)"',
  "fi",
  'if [ "${restored:-0}" = 1 ]; then exec "$@"; fi',
  'if command -v osascript >/dev/null 2>&1; then osascript -e \'on run argv\' -e \'display notification (item 1 of argv) with title "mads"\' -e \'end run\' "mads $ver did not start after updating. The previous app is at $prev." >/dev/null 2>&1; fi',
  "exit 1",
].join("\n");

interface Common {
  pid: number;
  argv: string[];
  env: NodeJS.ProcessEnv;
  resourcesPath: string;
  /** The shell to run the helper in. */
  shell: string;
  readyFile: string;
  expectVersion: string;
  logFile: string;
  timeoutSecs: number;
  /** run/app-update-failed.json */
  markerFile: string;
}

/** A previous deb the app kept, and the root helper that can reinstall it. */
export interface PreviousDeb {
  path: string;
  sha256: string;
  version: string;
}

export function planWatchedDebRelaunch(i: Common & { execPath: string; previous?: PreviousDeb | null; helperPath: string }): RelaunchPlan | null {
  if (!i.execPath) return null;
  return {
    command: i.shell,
    args: [
      "-c",
      DEB_RELAUNCH_WATCH_SCRIPT,
      "mads-relaunch",
      String(i.pid),
      i.readyFile,
      i.expectVersion,
      i.logFile,
      String(i.timeoutSecs),
      i.markerFile,
      i.previous?.path ?? "",
      i.previous?.sha256 ?? "",
      i.previous?.version ?? "",
      i.helperPath,
      i.execPath,
      ...i.argv,
    ],
    env: cleanChildEnv(i.env, i.resourcesPath),
  };
}

export function planWatchedMacRelaunch(i: Common & { bundle: string; openPath?: string }): RelaunchPlan | null {
  if (!i.bundle) return null;
  return {
    command: i.shell,
    args: [
      "-c",
      MAC_RELAUNCH_WATCH_SCRIPT,
      "mads-relaunch",
      String(i.pid),
      i.readyFile,
      i.expectVersion,
      i.logFile,
      String(i.timeoutSecs),
      i.markerFile,
      i.bundle,
      i.openPath ?? "/usr/bin/open",
      "-n",
      i.bundle,
      ...(i.argv.length > 0 ? ["--args", ...i.argv] : []),
    ],
    env: cleanChildEnv(i.env, i.resourcesPath),
  };
}

// ---- the next start ----

/** run/app-update-failed.json, as the helper writes it. */
export interface UpdateFailure {
  version: string;
  at?: string;
  reason?: string;
}

export function parseUpdateFailure(text: string): UpdateFailure | null {
  try {
    const j = JSON.parse(text) as Partial<UpdateFailure>;
    return j && typeof j.version === "string" && j.version ? (j as UpdateFailure) : null;
  } catch {
    return null;
  }
}

export type FailureNotice = { action: "clear" } | { action: "tell"; message: string };

/**
 * What an app that has just started does with a failure marker. The marker
 * naming the version that is running now is stale (the failed start, or a
 * later one, worked): clear it, say nothing. Any other version means the
 * update to it did not come up and this older app is running instead: tell
 * the person once, then clear it.
 */
export function decideFailureNotice(marker: UpdateFailure | null, runningVersion: string, normalize: (v: string) => string): FailureNotice | null {
  if (!marker) return null;
  if (normalize(marker.version) === normalize(runningVersion)) return { action: "clear" };
  return {
    action: "tell",
    message: `mads ${normalize(marker.version)} didn't start after updating, so mads ${normalize(runningVersion)} is running. The services stay on the new version; details are in logs/relaunch.log. You can download the app again from the release page.`,
  };
}
