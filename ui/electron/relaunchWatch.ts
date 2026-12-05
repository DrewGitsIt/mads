import type { AppIdentity } from "./appUpdate";
import type { RelaunchPlan } from "./relaunch";
import { cleanChildEnv } from "./services";

/**
 * The relaunch that ends an app update, with a watchdog (docs/RELEASES-DESIGN.md
 * "As built (one-click mechanism)"). Linux AppImage only: the previous file is
 * the one installAppImage kept as `<app>.previous`. What a deb or a mac bundle
 * would need is in the design doc; neither is built.
 */

export interface WatchSpec {
  /** run/shell-ready.json, written by the new shell once its window has loaded the app. */
  readyFile: string;
  /** The version the new app must report in that file. */
  expectVersion: string;
  /** The AppImage file (resolved), and its `.previous` beside it. */
  appPath: string;
  /** Where the helper writes what it did. */
  logFile: string;
  /** How long to wait for the ready file. */
  timeoutSecs: number;
}

/** What the new shell writes to the ready file, and the helper greps for. */
export function readyFileBody(version: string, pid: number, at: Date): string {
  return JSON.stringify({ version, pid, at: at.toISOString() });
}

/**
 * Like RELAUNCH_SCRIPT, but the helper stays alive after starting the new app
 * and watches it. Arguments: $1 old pid, $2 ready file, $3 expected version,
 * $4 the AppImage path, $5 log file, $6 seconds, $7 the app to start, then its
 * arguments.
 *
 *  - The new app is started in its own session (setsid), as a child.
 *  - "Up" is the ready file newer than a stamp taken just before the start
 *    and naming the expected version. An old file, or a different version's,
 *    doesn't count.
 *  - The app dying before then, or the seconds running out, is "didn't come
 *    up": the new app's session is killed, `<app>.previous` is renamed over
 *    the AppImage, and the previous app is exec'd. Everything is logged.
 *  - Nothing else is touched: the services, the database and `current` are
 *    already on the new version, and the previous app (older than them) never
 *    downgrades them (decideSwitch).
 */
export const RELAUNCH_WATCH_SCRIPT = [
  'if [ -n "$BASH_VERSION" ]; then',
  '  for f in /proc/self/fd/*; do n=${f##*/}; [ "$n" -gt 2 ] && eval "exec $n>&-"; done',
  "fi",
  "pid=$1; ready=$2; ver=$3; dest=$4; log=$5; secs=$6; shift 6",
  "say() { mkdir -p \"$(dirname \"$log\")\" 2>/dev/null; printf '%s mads relaunch: %s\\n' \"$(date -u +%Y-%m-%dT%H:%M:%SZ)\" \"$*\" >>\"$log\" 2>/dev/null; }",
  "n=0",
  'while kill -0 "$pid" 2>/dev/null; do',
  "  n=$((n+1)); [ $n -gt 600 ] && exit 1",
  "  sleep 0.2",
  "done",
  'stamp=$(mktemp 2>/dev/null) || stamp=""',
  'say "starting $1 (expecting version $ver)"',
  'setsid "$@" &',
  "child=$!",
  "i=0; max=$((secs*5))",
  'while [ "$i" -lt "$max" ]; do',
  '  if [ -n "$stamp" ] && [ "$ready" -nt "$stamp" ] && grep -qF "\\"version\\":\\"$ver\\"" "$ready" 2>/dev/null; then',
  '    say "the new app is up"; rm -f "$stamp"; exit 0',
  "  fi",
  '  if ! kill -0 "$child" 2>/dev/null; then say "the new app exited before it came up"; break; fi',
  "  i=$((i+1)); sleep 0.2",
  "done",
  '[ "$i" -ge "$max" ] && say "the new app did not come up in ${secs}s"',
  'kill -TERM -- "-$child" 2>/dev/null; sleep 1; kill -KILL -- "-$child" 2>/dev/null',
  'rm -f "$stamp"',
  'prev="$dest.previous"',
  'if [ -f "$prev" ] && mv -f "$prev" "$dest"; then say "put the previous app back: $dest"; else say "no previous app to put back at $prev"; fi',
  "shift",
  'exec "$dest" "$@"',
].join("\n");

/**
 * The watched relaunch of an AppImage: null for every other kind and for an
 * AppImage without a path.
 */
export function planWatchedRelaunch(i: {
  app: AppIdentity;
  pid: number;
  argv: string[];
  env: NodeJS.ProcessEnv;
  resourcesPath: string;
  /** The shell to run the helper in: /bin/bash when it exists, else /bin/sh. */
  shell: string;
  watch: WatchSpec;
}): RelaunchPlan | null {
  if (i.app.kind !== "appimage" || !i.app.path) return null;
  const w = i.watch;
  return {
    command: i.shell,
    args: [
      "-c",
      RELAUNCH_WATCH_SCRIPT,
      "mads-relaunch",
      String(i.pid),
      w.readyFile,
      w.expectVersion,
      w.appPath,
      w.logFile,
      String(w.timeoutSecs),
      w.appPath,
      ...i.argv,
    ],
    env: cleanChildEnv(i.env, i.resourcesPath),
  };
}
