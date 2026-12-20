import { promises as fs } from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";
import type { AppIdentity } from "./appUpdate";

/**
 * Settings › General: Start on login and Quit to tray, two settings of this
 * device's app shell. They never go to the Router, so no other device can
 * read or change them (the mesh has no route to them at all).
 *
 * - Start on login opens the app at login as if the user had launched it,
 *   with no window when Quit to tray is on. The OS holds the truth (macOS
 *   Login Items, an XDG autostart entry on Linux): removing mads there shows
 *   here as off. Only an installed app can start at login; a dev run from a
 *   checkout has no fixed path to launch.
 * - Quit to tray keeps the app, and the services it runs, going after the
 *   window closes, behind a tray (menu bar) icon. The window is destroyed, not
 *   hidden, so its renderer's memory goes with it; on macOS the Dock icon goes
 *   too until a window opens again. Quit (the tray's, ⌘Q, the menu's) still
 *   quits everything through the QuitGuard.
 *
 * Both default to on. Start on login's default is applied once, the first
 * time an installed app runs; after that only the user changes it.
 *
 * Everything that decides something is a pure function here (and tested);
 * the file and OS work takes its effects as parameters.
 */

/** Launched by the login entry: start with no window when Quit to tray is on. */
export const BACKGROUND_ARG = "--background";

/** The file in the app's data directory: Quit to tray, and what has happened once. */
export const PREFS_FILE = "background.json";

export interface BackgroundPrefs {
  /** Absent until the user changes it: on. */
  quitToTray?: boolean;
  /** Start on login's default was applied (it is, once, on an installed app's first run). */
  loginDefaultApplied?: boolean;
  /** The "still running in the tray" notice was shown (once). */
  trayNoticeShown?: boolean;
}

export function quitToTrayOn(prefs: BackgroundPrefs): boolean {
  return prefs.quitToTray ?? true;
}

export async function readPrefs(file: string): Promise<BackgroundPrefs> {
  try {
    const raw: unknown = JSON.parse(await fs.readFile(file, "utf8"));
    if (!raw || typeof raw !== "object") return {};
    const r = raw as Record<string, unknown>;
    const out: BackgroundPrefs = {};
    if (typeof r.quitToTray === "boolean") out.quitToTray = r.quitToTray;
    if (typeof r.loginDefaultApplied === "boolean") out.loginDefaultApplied = r.loginDefaultApplied;
    if (typeof r.trayNoticeShown === "boolean") out.trayNoticeShown = r.trayNoticeShown;
    return out;
  } catch {
    // First run, or an unreadable file: the defaults.
    return {};
  }
}

export async function writePrefs(file: string, prefs: BackgroundPrefs): Promise<void> {
  await fs.mkdir(dirname(file), { recursive: true });
  await fs.writeFile(file, JSON.stringify(prefs), { encoding: "utf8", mode: 0o600 });
}

// ---- Start on login ----

/** How this app starts at login, or why it can't. */
export type LoginSupport =
  | { kind: "mac" }
  /** exec: what the autostart entry runs (the AppImage, or the deb's binary). */
  | { kind: "xdg"; exec: string }
  | { kind: "none"; reason: string };

export const NOT_INSTALLED_REASON = "Only the installed mads app can start at login.";

export function loginSupport(app: AppIdentity, platform: NodeJS.Platform, execPath: string): LoginSupport {
  if (app.kind === "mac" && platform === "darwin") return { kind: "mac" };
  if (app.kind === "appimage" && app.path) return { kind: "xdg", exec: app.path };
  if (app.kind === "deb") return { kind: "xdg", exec: execPath };
  return { kind: "none", reason: NOT_INSTALLED_REASON };
}

/** $XDG_CONFIG_HOME/autostart/mads.desktop (default ~/.config). */
export function autostartPath(env: NodeJS.ProcessEnv, home: string = homedir()): string {
  const config = env.XDG_CONFIG_HOME && env.XDG_CONFIG_HOME.startsWith("/") ? env.XDG_CONFIG_HOME : join(home, ".config");
  return join(config, "autostart", "mads.desktop");
}

/**
 * One Exec argument, quoted per the Desktop Entry spec: inside double quotes,
 * `"`, `` ` ``, `$` and `\` are escaped with a backslash.
 */
export function quoteExecArg(arg: string): string {
  return `"${arg.replace(/(["`$\\])/g, "\\$1")}"`;
}

export function autostartEntry(exec: string): string {
  return [
    "[Desktop Entry]",
    "Type=Application",
    "Name=mads",
    "Comment=Start mads at login (Settings › General)",
    `Exec=${quoteExecArg(exec)} ${BACKGROUND_ARG}`,
    "Terminal=false",
    "X-GNOME-Autostart-enabled=true",
    "",
  ].join("\n");
}

/**
 * What an autostart entry says: whether it starts mads at login, and the
 * program it runs. A desktop that "disables" a login app writes Hidden=true
 * or X-GNOME-Autostart-enabled=false into the file rather than deleting it.
 */
export function parseAutostart(text: string): { enabled: boolean; exec: string } {
  let hidden = false;
  let gnomeOff = false;
  let exec = "";
  let inEntry = false;
  for (const line of text.split(/\r?\n/)) {
    const t = line.trim();
    if (t.startsWith("[")) {
      inEntry = t === "[Desktop Entry]";
      continue;
    }
    if (!inEntry) continue;
    const eq = t.indexOf("=");
    if (eq < 0) continue;
    const key = t.slice(0, eq).trim();
    const value = t.slice(eq + 1).trim();
    if (key === "Hidden") hidden = value.toLowerCase() === "true";
    else if (key === "X-GNOME-Autostart-enabled") gnomeOff = value.toLowerCase() === "false";
    else if (key === "Exec") exec = firstExecArg(value);
  }
  return { enabled: !hidden && !gnomeOff && exec !== "", exec };
}

/** The program an Exec line runs: its first argument, unquoted. */
function firstExecArg(value: string): string {
  if (!value.startsWith('"')) return value.split(/\s+/)[0] ?? "";
  let out = "";
  for (let i = 1; i < value.length; i++) {
    const c = value[i];
    if (c === "\\" && i + 1 < value.length) {
      out += value[++i];
    } else if (c === '"') {
      return out;
    } else {
      out += c;
    }
  }
  return out;
}

/** Start on login as the Settings row shows it. */
export interface LoginState {
  on: boolean;
  available: boolean;
  /** Why it can't be turned on here (when !available). */
  reason?: string;
  /** macOS: registered, but the user has to allow it in System Settings › Login Items. */
  needsApproval?: boolean;
}

/** The platform side of a login item, passed in so the logic is tested with fakes. */
export interface LoginDeps {
  /** macOS: app.getLoginItemSettings(). */
  macGet: () => { openAtLogin: boolean; status?: string };
  /** macOS: app.setLoginItemSettings({ openAtLogin }). */
  macSet: (on: boolean) => void;
  readFile: (path: string) => Promise<string>;
  writeFile: (path: string, text: string) => Promise<void>;
  removeFile: (path: string) => Promise<void>;
  autostartFile: string;
}

/** LoginDeps' file side, on the real file system. */
export function fileLoginDeps(env: NodeJS.ProcessEnv): Pick<LoginDeps, "readFile" | "writeFile" | "removeFile" | "autostartFile"> {
  return {
    readFile: (path) => fs.readFile(path, "utf8"),
    writeFile: async (path, text) => {
      await fs.mkdir(dirname(path), { recursive: true });
      await fs.writeFile(path, text, { encoding: "utf8", mode: 0o644 });
    },
    removeFile: (path) => fs.rm(path, { force: true }),
    autostartFile: autostartPath(env),
  };
}

export async function getLoginState(support: LoginSupport, deps: LoginDeps): Promise<LoginState> {
  if (support.kind === "none") return { on: false, available: false, reason: support.reason };
  if (support.kind === "mac") {
    const s = deps.macGet();
    const needsApproval = s.status === "requires-approval";
    return { on: s.openAtLogin || needsApproval, available: true, ...(needsApproval ? { needsApproval } : {}) };
  }
  try {
    return { on: parseAutostart(await deps.readFile(deps.autostartFile)).enabled, available: true };
  } catch {
    return { on: false, available: true };
  }
}

export async function setLogin(support: LoginSupport, on: boolean, deps: LoginDeps): Promise<void> {
  if (support.kind === "none") throw new Error(support.reason);
  if (support.kind === "mac") {
    deps.macSet(on);
    return;
  }
  if (on) await deps.writeFile(deps.autostartFile, autostartEntry(support.exec));
  else await deps.removeFile(deps.autostartFile);
}

/**
 * At startup: what to do about the login entry. Apply the default (on) once
 * on an installed app's first run; and when an entry of ours is on but runs
 * another program (the AppImage moved), point it back at this one.
 */
export async function reconcileLogin(
  support: LoginSupport,
  prefs: BackgroundPrefs,
  deps: LoginDeps,
): Promise<"applied-default" | "repaired" | "nothing"> {
  if (support.kind === "none") return "nothing";
  if (!prefs.loginDefaultApplied) {
    await setLogin(support, true, deps);
    return "applied-default";
  }
  if (support.kind === "xdg") {
    let text: string;
    try {
      text = await deps.readFile(deps.autostartFile);
    } catch {
      return "nothing";
    }
    const entry = parseAutostart(text);
    if (entry.enabled && entry.exec !== support.exec) {
      await setLogin(support, true, deps);
      return "repaired";
    }
  }
  return "nothing";
}

// ---- Windows, the tray and quitting ----

/**
 * Start with no window: launched by the login entry (macOS says so; on Linux
 * the entry passes BACKGROUND_ARG) while Quit to tray is on. With Quit to
 * tray off a login launch opens the window, as a user's launch would.
 */
export function startsHidden(i: { argv: string[]; wasOpenedAtLogin: boolean; quitToTray: boolean }): boolean {
  return i.quitToTray && (i.wasOpenedAtLogin || i.argv.includes(BACKGROUND_ARG));
}

/**
 * The arguments a Relaunch (an app update's Restart) starts the app with: its
 * own, less BACKGROUND_ARG. The user asked for the window; an app that was
 * started at login must not come back without one.
 */
export function relaunchArgs(argv: string[]): string[] {
  return argv.filter((a) => a !== BACKGROUND_ARG);
}

/**
 * The last window closed:
 * - "tray": keep running behind the tray icon (macOS also drops the Dock icon);
 * - "stay": macOS's own convention, the app stays in the Dock;
 * - "quit": Linux without Quit to tray, as before.
 */
export function onLastWindowClosed(platform: NodeJS.Platform, quitToTray: boolean): "tray" | "stay" | "quit" {
  if (quitToTray) return "tray";
  return platform === "darwin" ? "stay" : "quit";
}

/** Where the tray icon lives, in the platform's words. */
export function trayPlace(platform: NodeJS.Platform): "menu bar" | "tray" {
  return platform === "darwin" ? "menu bar" : "tray";
}

/** The one-time notice the first time the window closes into the tray. */
export function trayNotice(platform: NodeJS.Platform): { title: string; body: string } {
  const quit = platform === "darwin" ? "⌘Q" : "Ctrl+Q";
  return {
    title: "mads is still running",
    body: `Open it again from the ${trayPlace(platform)} icon. Quit from there, or with ${quit}. Settings › General turns this off.`,
  };
}

/** What Settings › General reads (background:get), and every set answers with. */
export interface BackgroundState {
  startOnLogin: LoginState;
  quitToTray: boolean;
  trayPlace: "menu bar" | "tray";
}
