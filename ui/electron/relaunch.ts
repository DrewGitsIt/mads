import { spawn, type SpawnOptions } from "node:child_process";
import type { AppIdentity } from "./appUpdate";
import { cleanChildEnv } from "./services";

/**
 * Starting the app again after it quits (Settings > About "Relaunch").
 *
 * Electron's app.relaunch() is not enough for the AppImage. It runs the
 * relaunch at exit from a "relauncher" copy of process.execPath, and for an
 * AppImage that binary lives inside the FUSE mount, which the AppImage
 * runtime unmounts the moment the main process exits. The relauncher never
 * gets to exec anything: the app stops and nothing starts (measured with the
 * same AppImage mounted and with APPIMAGE_EXTRACT_AND_RUN=1, where it works).
 * So for an AppImage the app hands the restart to a small shell that lives
 * outside the mount. The deb uses the same helper: its binary doesn't vanish
 * at exit, but an update may have just replaced /opt/mads under a relauncher
 * running from it, and one code path is easier to trust (not verified on a
 * real deb yet). macOS bundles and unpackaged runs keep app.relaunch().
 *
 * Decisions are pure (planRelaunch); spawning takes the spawn function as a
 * parameter so the tests don't start anything.
 */

export interface RelaunchPlan {
  command: string;
  args: string[];
  env: NodeJS.ProcessEnv;
}

/**
 * Polls the old process every 0.2 s, for at most 2 minutes, then execs the
 * new app. First it closes every inherited descriptor above stderr: Chromium
 * leaves app.asar, the .pak files and the like open in its processes, and a
 * helper that kept them would hold the old AppImage mount busy, so the
 * runtime could not unmount it (a leaked FUSE process and mount per relaunch,
 * and the new app's services inheriting the same files). Multi-digit
 * descriptors can only be closed from bash; under a plain sh the leak
 * remains, which is why planRelaunch is given the shell to use.
 */
export const RELAUNCH_SCRIPT = [
  'if [ -n "$BASH_VERSION" ]; then',
  "  for f in /proc/self/fd/*; do n=${f##*/}; [ \"$n\" -gt 2 ] && eval \"exec $n>&-\"; done",
  "fi",
  "pid=$1; shift",
  "n=0",
  'while kill -0 "$pid" 2>/dev/null; do',
  "  n=$((n+1)); [ $n -gt 600 ] && exit 1",
  "  sleep 0.2",
  "done",
  'exec "$@"',
].join("\n");

/**
 * What to run once the app's services are stopped, or null when
 * app.relaunch() is the right tool (mac, unpackaged).
 *
 * `argv` is process.argv without the executable: the flags this run was
 * started with (including a --remote-debugging-port, if any) are carried
 * over unchanged. `env` is cleaned of the AppImage runtime (APPDIR,
 * APPIMAGE, anything under the mount) so the new app starts as if from the
 * user's shell; the runtime sets its own again.
 */
export function planRelaunch(i: {
  app: AppIdentity;
  pid: number;
  execPath: string;
  argv: string[];
  env: NodeJS.ProcessEnv;
  resourcesPath: string;
  /** The shell to run the helper in: /bin/bash when it exists, else /bin/sh. */
  shell: string;
}): RelaunchPlan | null {
  let target: string;
  if (i.app.kind === "appimage" && i.app.path) target = i.app.path;
  else if (i.app.kind === "deb" && i.execPath) target = i.execPath;
  else return null;
  return {
    command: i.shell,
    args: ["-c", RELAUNCH_SCRIPT, "mads-relaunch", String(i.pid), target, ...i.argv],
    env: cleanChildEnv(i.env, i.resourcesPath),
  };
}

export type SpawnFn = (command: string, args: string[], opts: SpawnOptions) => { unref(): void; on(event: "error", cb: (e: Error) => void): unknown };

/** Starts the plan detached from this process, with no stdio; true if it was started. */
export function startRelaunch(plan: RelaunchPlan, run: SpawnFn = spawn as unknown as SpawnFn, log: (m: string) => void = () => {}): boolean {
  try {
    const child = run(plan.command, plan.args, { env: plan.env, detached: true, stdio: "ignore" });
    child.on("error", (e) => log(`relaunch helper failed: ${e.message}`));
    child.unref();
    return true;
  } catch (e) {
    log(`relaunch helper failed: ${e instanceof Error ? e.message : String(e)}`);
    return false;
  }
}
