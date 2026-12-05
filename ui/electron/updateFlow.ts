import { constants as fsc, promises as fsp } from "node:fs";
import { dirname, join } from "node:path";
import { normalizeVersion, sameVersion, type AppIdentity, type InstallFailure, type InstallOutcome, type StagedApp } from "./appUpdate";
import { readyFileBody } from "./relaunchWatch";
import { decideFailureNotice, parseUpdateFailure } from "./relaunchWatchPlatforms";

/**
 * The shell's half of the one-click update (docs/RELEASES-DESIGN.md decisions
 * 27 to 32; "As built (one-click mechanism)"). Two pieces, both pure of
 * Electron so ui/electron/updateFlow.test.ts drives them with fakes:
 *
 *  - prepareUpdate: what has to happen at the Update click, before the wait for
 *    idle and the countdown, because it may prompt (the deb's pkexec, the
 *    macOS admin dialog). Nothing may prompt during or after the countdown.
 *  - UpdateCoordinator: watches `mads up`'s run/up.json. When a switch is
 *    done and its milestone event is recorded, it puts the staged app file in
 *    place (the AppImage swap, or a writable mac bundle: no prompt) and
 *    relaunches the app ONCE. The services switch itself, the countdown and
 *    its deadline are `mads up`'s; the shell only ever acts on "done", so it
 *    can't quit before a countdown finished or was cancelled (a cancelled one
 *    never reaches done), and a request nobody answers is released by
 *    `mads up` at its deadline.
 */

/** run/shell-ready.json: the new shell writes it once its window has loaded the app; the relaunch helper's watchdog waits for it. */
export function shellReadyPath(home: string): string {
  return join(home, "run", "shell-ready.json");
}

/** Where the watchdog says what it did. */
export function relaunchLogPath(home: string): string {
  return join(home, "logs", "relaunch.log");
}

/** run/app-update-failed.json: the watchdog's note that an updated app did not come up (relaunchWatchPlatforms.ts). */
export function updateFailurePath(home: string): string {
  return join(home, "run", "app-update-failed.json");
}

/**
 * At start: reads the watchdog's failure marker, clears it, and returns the
 * message to tell the person when it names another version than this one (the
 * update didn't come up and this older app is what runs). Best effort.
 */
export async function takeUpdateFailureNotice(home: string, runningVersion: string): Promise<string | null> {
  const path = updateFailurePath(home);
  const text = await fsp.readFile(path, "utf8").catch(() => "");
  const notice = decideFailureNotice(parseUpdateFailure(text), runningVersion, normalizeVersion);
  if (!notice) return null;
  await fsp.rm(path, { force: true }).catch(() => {});
  return notice.action === "tell" ? notice.message : null;
}

/** Writes the ready file (temp + rename), best effort: a failure only means the watchdog restores the old app. */
export async function writeShellReady(home: string, version: string, pid: number, now: () => Date = () => new Date()): Promise<boolean> {
  const path = shellReadyPath(home);
  const tmp = `${path}.${pid}.tmp`;
  try {
    await fsp.mkdir(dirname(path), { recursive: true, mode: 0o700 });
    await fsp.writeFile(tmp, readyFileBody(version, pid, now()), { mode: 0o600 });
    await fsp.rename(tmp, path);
    return true;
  } catch {
    await fsp.rm(tmp, { force: true }).catch(() => {});
    return false;
  }
}

// ---- reading `mads up`'s state ----

/** The part of run/up.json (pkg/upctl State) the shell reads. */
export interface UpSwitch {
  phase: string;
  to: string;
  from?: string;
  requested_at?: string;
  by?: { device: string; name?: string };
  /** `mads up` has asked the Update Service to write this outcome's milestone, and it is in the log. */
  recorded?: boolean;
  deadline?: string;
}
export interface UpState {
  pid?: number;
  switch?: UpSwitch | null;
}

/** null for a missing, empty or half-written file: the next read will do. */
export function parseUpState(text: string): UpState | null {
  try {
    const j = JSON.parse(text) as UpState;
    return j && typeof j === "object" ? j : null;
  } catch {
    return null;
  }
}

export function switchKey(sw: UpSwitch): string {
  return `${sw.requested_at ?? ""}|${sw.to}`;
}

// ---- what is on disk ----

/** The probes behind "is the staged package what is installed": real ones in main, fakes in the tests. */
export interface DiskProbes {
  sha256: (path: string) => Promise<string>;
  realpath: (path: string) => Promise<string>;
  dpkgVersion: () => Promise<string>;
  bundleVersion: (bundle: string) => Promise<string>;
  /** access(2) for write on a path. */
  canWrite: (path: string) => Promise<boolean>;
}

export const realProbes = (bundleVersion: DiskProbes["bundleVersion"], dpkgVersion: DiskProbes["dpkgVersion"], sha256: DiskProbes["sha256"]): DiskProbes => ({
  sha256,
  realpath: (p) => fsp.realpath(p),
  dpkgVersion,
  bundleVersion,
  canWrite: (p) =>
    fsp.access(p, fsc.W_OK).then(
      () => true,
      () => false,
    ),
});

/**
 * Whether the staged package is what is installed now, judged from disk as the
 * Update Service does (appimage: the file's sha256; deb: dpkg's version; mac:
 * the bundle's version), never from an exit code.
 */
export async function stagedInstalled(app: AppIdentity, staged: StagedApp, p: DiskProbes): Promise<boolean> {
  try {
    switch (app.kind) {
      case "appimage":
        return (await p.sha256(await p.realpath(app.path))) === staged.sha256;
      case "deb":
        return sameVersion(await p.dpkgVersion(), staged.version);
      case "mac":
        return sameVersion(await p.bundleVersion(app.path), staged.version);
      default:
        return false;
    }
  } catch {
    return false;
  }
}

/** Whether this user can replace the app without a prompt: the AppImage's folder, or the mac bundle and its folder. */
export async function appWritable(app: AppIdentity, p: DiskProbes): Promise<boolean> {
  try {
    if (app.kind === "appimage") return await p.canWrite(dirname(await p.realpath(app.path)));
    if (app.kind === "mac") return (await p.canWrite(app.path)) && (await p.canWrite(dirname(app.path)));
  } catch {
    /* unreadable: not writable */
  }
  return false;
}

// ---- at the click ----

export type PrepareResult =
  | {
      ok: true;
      /**
       * none: no app package to install for this shell. installed: it is on
       * disk (installed now, with the prompt if there is one, or already was).
       * deferred: it is put in place after the services switch, with no prompt.
       * blocked: it can't be installed here (the app's folder is read-only);
       * the services update goes ahead and the app stays as it is.
       */
      app: "none" | "installed" | "deferred" | "blocked";
      message?: string;
    }
  | { ok: false; reason: InstallFailure; message: string };

export interface PrepareDeps {
  /** The newest staged package for this shell, newer than the running app; null when none. */
  staged: () => Promise<StagedApp | null>;
  /** Is the staged package what is installed on disk now? */
  installed: (s: StagedApp) => Promise<boolean>;
  /** Whether this user can replace the app (AppImage: its folder; mac: the bundle and its folder). Not asked for a deb. */
  writable: () => Promise<boolean>;
  /** The install, with whatever prompt it needs. */
  install: () => Promise<InstallOutcome>;
  log?: (m: string) => void;
}

/**
 * What to do at the Update click. A deb always prompts (pkexec), and a mac
 * bundle the user can't write does (the admin dialog): both run now, so the
 * password prompt comes before "Waiting for N sessions" and before the
 * countdown, never in the middle of it. An AppImage never prompts: its file is
 * replaced after the services switch. A cancelled prompt aborts the whole
 * update (`ok: false`): nothing has changed.
 */
export async function prepareUpdate(app: AppIdentity, d: PrepareDeps): Promise<PrepareResult> {
  if (app.kind === "none") return { ok: true, app: "none" };
  const staged = await d.staged();
  if (!staged) return { ok: true, app: "none" };
  if (await d.installed(staged)) return { ok: true, app: "installed" };
  let prompts: boolean;
  switch (app.kind) {
    case "deb":
      prompts = true;
      break;
    case "mac":
      prompts = !(await d.writable());
      break;
    default: // appimage
      prompts = false;
      if (!(await d.writable())) {
        return { ok: true, app: "blocked", message: "mads can't write to the folder the app lives in, so the app itself stays as it is; the services will still update." };
      }
  }
  if (!prompts) return { ok: true, app: "deferred" };
  d.log?.(`app update: installing ${staged.name} at the click (${app.kind} asks for permission)`);
  const out = await d.install();
  if (out.ok) return { ok: true, app: "installed" };
  return { ok: false, reason: out.reason, message: out.message };
}

// ---- after the switch ----

export type CoordinatorAction =
  | "idle" // nothing to act on
  | "ignored" // a switch already dealt with, or one that isn't ours to act on
  | "no_app_update" // a services-only switch: the open window reloads itself as before
  | "waiting_record" // done, but its event isn't in the log yet
  | "pending_prompt" // the app needs a prompt and none was taken at the click: left for the user
  | "install_failed" // the services switched, the app file could not be replaced: the old app reloads
  | "relaunched";

export interface CoordinatorDeps {
  app: AppIdentity;
  readState: () => Promise<UpState | null>;
  staged: () => Promise<StagedApp | null>;
  installed: (s: StagedApp) => Promise<boolean>;
  writable: () => Promise<boolean>;
  install: () => Promise<InstallOutcome>;
  /** Quit and start the new app: the watched relaunch where there is one. Called once per switch. */
  relaunch: (staged: StagedApp) => void | Promise<void>;
  now?: () => number;
  /** How long a done switch may wait for its event to be recorded before the shell goes on without it. */
  recordWaitMs?: number;
  log?: (m: string) => void;
}

/** The record is normally there within a second of done; this is the most the shell gives it. */
export const RECORD_WAIT_MS = 15_000;

/**
 * One relaunch per finished switch, and only after:
 *  1. `mads up` says done (the services run the new version and are healthy);
 *  2. the outcome's milestone event is recorded, or RECORD_WAIT_MS passed
 *     (quitting clears up.json, and the Update Service's watcher would never
 *     have seen it: the spike relaunched on done and lost update.switched 3
 *     times of 3);
 *  3. the app file is in place: installed at the click (deb, an admin mac), or
 *     replaced now without a prompt (AppImage, a writable mac bundle).
 * A services-only update does nothing here. An app that can't be put in place
 * leaves the services switched and the window as it is, and the existing
 * banner reloads it.
 */
export class UpdateCoordinator {
  private handled = new Set<string>();
  private doneSince = new Map<string, number>();
  private running = false;
  private timer: ReturnType<typeof setInterval> | undefined;
  private baselined = false;

  constructor(private readonly d: CoordinatorDeps) {}

  private now(): number {
    return this.d.now ? this.d.now() : Date.now();
  }

  /** Marks a switch already finished when the shell started as not ours to act on, then ticks every `everyMs`. */
  async start(everyMs = 250): Promise<void> {
    await this.baseline();
    this.timer = setInterval(() => void this.tick(), everyMs);
    this.timer.unref?.();
  }

  stop(): void {
    if (this.timer) clearInterval(this.timer);
    this.timer = undefined;
  }

  async baseline(): Promise<void> {
    const sw = (await this.d.readState())?.switch;
    if (sw && (sw.phase === "done" || sw.phase === "rolled_back" || sw.phase === "failed")) this.handled.add(switchKey(sw));
    this.baselined = true;
  }

  async tick(): Promise<CoordinatorAction> {
    if (this.running) return "idle";
    this.running = true;
    try {
      if (!this.baselined) await this.baseline();
      return await this.step();
    } finally {
      this.running = false;
    }
  }

  private async step(): Promise<CoordinatorAction> {
    const sw = (await this.d.readState())?.switch;
    if (!sw) return "idle";
    const key = switchKey(sw);
    if (sw.phase === "rolled_back" || sw.phase === "failed") {
      this.handled.add(key);
      return "ignored";
    }
    if (sw.phase !== "done") return "idle";
    if (this.handled.has(key)) return "ignored";

    const staged = await this.d.staged();
    // Only the app of the release the services just switched to: a switch to
    // anything else (a developer's `mads versions install --apply`) is not
    // the staged app's moment.
    if (!staged || !sameVersion(staged.version, sw.to)) {
      this.handled.add(key);
      return "no_app_update";
    }
    if (!sw.recorded) {
      const since = this.doneSince.get(key) ?? this.now();
      this.doneSince.set(key, since);
      if (this.now() - since < (this.d.recordWaitMs ?? RECORD_WAIT_MS)) return "waiting_record";
      this.d.log?.(`update: the switch to ${sw.to} is done but its event isn't recorded after ${this.d.recordWaitMs ?? RECORD_WAIT_MS} ms; relaunching anyway`);
    }
    this.handled.add(key); // from here, once
    if (!(await this.d.installed(staged))) {
      const prompts = this.d.app.kind === "deb" || (this.d.app.kind === "mac" && !(await this.d.writable()));
      if (prompts) {
        this.d.log?.(`update: the app update ${staged.version} needs permission and none was asked for at the click; leaving it for the user`);
        return "pending_prompt";
      }
      const out = await this.d.install();
      if (!out.ok) {
        this.d.log?.(`update: the app update ${staged.version} could not be installed (${out.reason}: ${out.message}); the services switched and the old app stays`);
        return "install_failed";
      }
    }
    this.d.log?.(`update: the services run ${sw.to} and the app ${staged.version} is in place; relaunching once`);
    await this.d.relaunch(staged);
    return "relaunched";
  }
}
