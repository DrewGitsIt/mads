import type { AppInfo } from "../../platform/appBridge";
import type { UpdateAppStatus } from "../../router/types";
import { showVersion } from "../settings/state/updateView";

/**
 * The app half of an update (docs/RELEASES-DESIGN.md R4b): what the Electron
 * shell itself needs, as a pure state and one copy source for the app-wide
 * banner and Settings → About. The services half is updateBanner.ts and
 * updateView.ts.
 *
 * Inputs are what the Update Service says (`status.app`), what the shell is
 * (the preload bridge's `info`), what the running services require of a shell
 * (GET /version's `shell_api`), and what this window has done about it so far
 * (the install under way, a failed install, a relaunch). Nothing here is
 * remote: every one is a local read.
 */

export const RELEASES_URL = "https://github.com/DrewGitsIt/mads/releases/latest";

/** What this window itself has been doing about the app update. */
export interface AppLocal {
  installing: boolean;
  relaunching: boolean;
  /** The last install attempt failed; the reason keys the copy. */
  error: { reason: string; message: string; version: string } | null;
}

export const NO_LOCAL: AppLocal = { installing: false, relaunching: false, error: null };

export interface AppUpdateInput {
  app: UpdateAppStatus | null | undefined;
  /** The shell this window runs in; null/undefined in a plain browser, or when the bridge isn't there. */
  shell: AppInfo | null | undefined;
  /** GET /version's shell_api: the lowest shell these services work with. 0 when unknown. */
  requiredShellApi: number;
  local: AppLocal;
  /** An app shell too old to have the update bridge: it can't install, only be replaced by hand. */
  legacyShell?: boolean;
  /** The release's app page, when the last check says a newer app exists. */
  appRelease?: { url: string } | null;
}

/** How a package gets installed: by itself, or when the person clicks. */
export type InstallMode = "auto" | "button";

export type NeededStep = "install" | "download" | "manual";

export type AppUpdateState =
  | { kind: "none" }
  /** A newer app exists in the release and isn't downloaded yet. */
  | { kind: "available"; version: string }
  /** Downloaded. `mode` says whether it installs without a click. */
  | { kind: "ready"; version: string; mode: InstallMode; platform: string }
  | { kind: "installing"; version: string }
  /** Installed on disk; the running app is the old one. */
  | { kind: "relaunch"; version: string }
  | { kind: "relaunching" }
  /** Installed on disk by the Update Service for an app that can't relaunch itself: the person quits and reopens it. */
  | { kind: "reopen"; version: string }
  | { kind: "failed"; version: string; message: string; releaseUrl: string }
  /** A shell that can't update itself (no bridge): the way out is the release page. `needed` when the services can't work without it. */
  | { kind: "legacy"; needed: boolean; releaseUrl: string }
  /** The services want a newer app than this one (decision 22). */
  | { kind: "needs_newer"; step: NeededStep; version: string; mode: InstallMode; platform: string; releaseUrl: string; detail?: string };

/** AppImages replace themselves quietly; deb and macOS wait for a click (they may ask for a password). */
/** The shell API an app implements when it is too old to say (v0.1.0-rc.3 and before). */
export const LEGACY_SHELL_API = 1;

export function installMode(kind: string): InstallMode {
  return kind === "appimage" ? "auto" : "button";
}

export function deriveAppUpdate(i: AppUpdateInput): AppUpdateState {
  const { app, local } = i;
  // An app from before the bridge that `mads up` found the file of: the
  // Update Service installs for it (status.app.installer), on a click.
  const viaServices = !i.shell && Boolean(i.legacyShell) && app?.installer === "services";
  const shell: AppInfo | null | undefined = viaServices
    ? { kind: (app?.kind as AppInfo["kind"]) || "appimage", version: app?.current_version ?? "", shellApi: app?.shell_api || LEGACY_SHELL_API, canInstall: true }
    : i.shell;
  if (!shell && i.legacyShell) {
    // A shell from before the bridge reported its API still implements the
    // original contract (API 1): it is "too old" only for services that need
    // more than that.
    const needed = i.requiredShellApi > LEGACY_SHELL_API;
    return needed || i.appRelease ? { kind: "legacy", needed, releaseUrl: i.appRelease?.url || RELEASES_URL } : { kind: "none" };
  }
  // In a browser tab there is no shell to update from here.
  if (!shell || shell.kind === "none") return { kind: "none" };
  if (local.relaunching) return { kind: "relaunching" };
  const version = app?.staged_version || app?.target_version || "";
  const releaseUrl = app?.release_url || RELEASES_URL;
  const platform = shell.kind;
  const mode = viaServices ? "button" : installMode(shell.kind);

  if (app?.action === "relaunch") return viaServices ? { kind: "reopen", version } : { kind: "relaunch", version };
  if (local.installing) return { kind: "installing", version };

  const needsNewer = Boolean(app?.needs_newer_app) || (i.requiredShellApi > 0 && i.requiredShellApi > shell.shellApi);
  if (needsNewer) {
    let step: NeededStep = "manual";
    if (local.error) step = "install";
    else if (app?.action === "install") step = "install";
    else if (app?.action === "download") step = "download";
    return { kind: "needs_newer", step, version, mode, platform, releaseUrl, detail: local.error?.message ?? app?.detail };
  }
  if (local.error) return { kind: "failed", version: local.error.version || version, message: local.error.message, releaseUrl };
  if (app?.action === "install") return { kind: "ready", version, mode, platform };
  if (app?.failed) return { kind: "failed", version, message: app.detail || "The app update isn't available.", releaseUrl };
  if (app?.action === "download") return { kind: "available", version };
  return { kind: "none" };
}

export type AppUpdateAction = "install_app" | "relaunch" | "download_app" | "release_page" | "get_app";

/** The button for each action, for the banner and the About card alike. */
export const APP_ACTION_LABELS: Record<AppUpdateAction, string> = {
  install_app: "Install app update",
  relaunch: "Relaunch",
  download_app: "Download app update",
  release_page: "Open release page",
  get_app: "Download the new app",
};

export interface AppUpdateView {
  tone: "ok" | "warn" | "bad" | "info";
  title: string;
  description?: string;
  actions: AppUpdateAction[];
  /** Whether it deserves the app-wide banner, not just the About card. */
  banner: boolean;
  /** Where "release_page" goes. */
  releaseUrl?: string;
}

/** The one place the app update's words live. Every state is a test row. */
export function describeAppUpdate(state: AppUpdateState): AppUpdateView | null {
  switch (state.kind) {
    case "none":
      return null;
    case "available":
      return { tone: "warn", title: `A newer mads app is available${state.version ? ` (${showVersion(state.version)})` : ""}`, actions: ["download_app"], banner: false };
    case "ready":
      if (state.mode === "auto") {
        return { tone: "info", title: `mads app ${showVersion(state.version)} is downloaded`, description: "It installs once mads has updated.", actions: [], banner: false };
      }
      return {
        tone: "warn",
        title: `mads app ${showVersion(state.version)} is ready to install`,
        description:
          state.platform === "appimage"
            ? "This app can't update itself, so mads replaces its file. Quit and reopen mads afterwards."
            : state.platform === "deb"
              ? "Installing asks for your administrator password."
              : "Installing may ask for your administrator password.",
        actions: ["install_app"],
        banner: true,
      };
    case "legacy":
      return {
        tone: "warn",
        title: state.needed ? "This version of mads needs a newer app" : "A newer mads app is available",
        description: "This app can't update itself. Download the new one and install it over this one.",
        actions: ["get_app"],
        banner: state.needed,
        releaseUrl: state.releaseUrl,
      };
    case "installing":
      return { tone: "info", title: "Installing the app update…", actions: [], banner: true };
    case "relaunch":
      return {
        tone: "ok",
        title: "Restart mads to finish updating the app",
        description: state.version ? `${showVersion(state.version)} is installed.` : undefined,
        actions: ["relaunch"],
        banner: true,
      };
    case "relaunching":
      return { tone: "info", title: "Restarting mads…", actions: [], banner: true };
    case "reopen":
      return {
        tone: "ok",
        title: "Quit and reopen mads to finish updating the app",
        description: `${state.version ? `${showVersion(state.version)} is installed. ` : ""}This app can't restart itself: close it, then open mads again.`,
        actions: [],
        banner: true,
      };
    case "failed":
      return {
        tone: "bad",
        title: `The app update ${state.version ? `${showVersion(state.version)} ` : ""}didn't install`,
        description: state.message,
        actions: ["release_page"],
        banner: true,
        releaseUrl: state.releaseUrl,
      };
    case "needs_newer": {
      const title = "This version of mads needs a newer app";
      switch (state.step) {
        case "install":
          return {
            tone: "warn",
            title,
            description: [
              state.detail,
              state.mode === "auto" ? "The app update is downloaded; installing it now." : "Install the app update to continue.",
            ]
              .filter(Boolean)
              .join(" "),
            actions: ["install_app"],
            banner: true,
          };
        case "download":
          return { tone: "warn", title, description: "Download the app update to continue.", actions: ["download_app"], banner: true };
        case "manual":
          return {
            tone: "warn",
            title,
            description: state.detail || "Get the newer app from the release page.",
            actions: ["release_page"],
            banner: true,
            releaseUrl: state.releaseUrl,
          };
      }
    }
  }
}

/**
 * Whether to install without a click: an AppImage that is downloaded and
 * either the services already run its version (the switch happened, decision
 * 20) or the services can't work without it (decision 22). Once per version
 * per window: a failure is shown, not retried in a loop.
 */
export function shouldAutoInstall(i: {
  state: AppUpdateState;
  app: UpdateAppStatus | null | undefined;
  servicesVersion: string;
  alreadyTried: boolean;
}): boolean {
  if (i.alreadyTried || !i.app) return false;
  const { state } = i;
  const installable = (state.kind === "ready" && state.mode === "auto") || (state.kind === "needs_newer" && state.step === "install" && state.mode === "auto");
  if (!installable) return false;
  if (state.kind === "needs_newer") return true;
  const sameVersion = (a: string, b: string) => a !== "" && a.replace(/^v/, "") === b.replace(/^v/, "");
  return sameVersion(i.servicesVersion, i.app.staged_version ?? "");
}

/** The words for a failed install, from the shell's reason. */
export function installFailureMessage(reason: string, message: string): string {
  switch (reason) {
    case "cancelled":
      return "The install was cancelled; the app wasn't changed.";
    case "no_helper":
    case "no_agent":
      return `${message} Download the package from the release page and install it yourself.`;
    default:
      return message;
  }
}

/** The view as one line of text (the About card): the title, a full stop if it has none, then the description. */
export function appUpdateText(v: AppUpdateView): string {
  const title = /[.…!?]$/.test(v.title) ? v.title : `${v.title}.`;
  return v.description ? `${title} ${v.description}` : title;
}
