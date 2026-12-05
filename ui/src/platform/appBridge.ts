/**
 * Renderer-side accessor for the Electron shell's own identity and the two
 * things a window may ask of it for an app update (ui/electron/appUpdate.ts,
 * docs/RELEASES-DESIGN.md R4b). Mirrors the preload's `app` namespace;
 * undefined outside Electron (a plain browser tab, vitest), where the app
 * can't be updated from the page and nothing about it is shown.
 */
export interface AppInfo {
  kind: "appimage" | "deb" | "mac" | "none";
  /** The app's own version (Electron's), e.g. 0.1.0-rc.3. */
  version: string;
  /** The shell API this shell implements (ui/electron/shellApi.ts). */
  shellApi: number;
  canInstall: boolean;
}

export type AppInstallFailure =
  | "nothing_staged"
  | "unsupported"
  | "damaged"
  | "not_writable"
  | "no_helper"
  | "no_agent"
  | "cancelled"
  | "unverified"
  | "failed";

export type AppInstallOutcome = { ok: true; version: string } | { ok: false; reason: AppInstallFailure; message: string };

/**
 * What the shell did at the Update click (ui/electron/updateFlow.ts
 * prepareUpdate). ok: false aborts the update (a cancelled prompt); the
 * `app` of an ok one says where the app file stands: none (nothing to
 * install), installed (on disk, after the prompt if there is one), deferred
 * (replaced after the services switch, no prompt), blocked (can't be replaced
 * here; the services still update).
 */
export type AppPrepareResult =
  | { ok: true; app: "none" | "installed" | "deferred" | "blocked"; message?: string }
  | { ok: false; reason: AppInstallFailure; message: string };

export interface AppBridge {
  /** null when the calling page isn't the app's own. */
  info(): Promise<AppInfo | null>;
  /** Installs what the Update Service staged for this app; takes no arguments. */
  installStaged(): Promise<AppInstallOutcome>;
  /**
   * Runs what may prompt for permission, before the wait for idle and the
   * countdown (the deb's pkexec, a mac bundle that needs the admin dialog).
   * Absent in shells from before the one-click flow.
   */
  prepareUpdate?(): Promise<AppPrepareResult>;
  /** Quits (stopping the services) and starts the app again. */
  relaunch(): Promise<void>;
  /** Reloads this window from the shell. Absent in shells from before the will-navigate fix, whose page can't reload itself. */
  reload?(): Promise<void>;
}

export function getAppBridge(): AppBridge | undefined {
  return typeof window !== "undefined" ? window.mads?.app : undefined;
}

/**
 * Whether this window runs inside an app shell at all. A shell from before
 * the update bridge has `window.mads` but no `app` on it: it can't say what
 * it is or install anything, so the app update becomes a link to the release.
 */
export function inAppShell(): boolean {
  return typeof window !== "undefined" && window.mads !== undefined;
}
