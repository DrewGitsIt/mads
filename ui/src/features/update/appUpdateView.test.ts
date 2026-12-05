import { describe, expect, it } from "vitest";
import type { AppInfo } from "../../platform/appBridge";
import type { UpdateAppStatus } from "../../router/types";
import {
  appUpdateText,
  deriveAppUpdate,
  describeAppUpdate,
  installFailureMessage,
  installMode,
  NO_LOCAL,
  RELEASES_URL,
  shouldAutoInstall,
  type AppLocal,
  type AppUpdateState,
} from "./appUpdateView";

const appimage: AppInfo = { kind: "appimage", version: "0.1.0", shellApi: 1, canInstall: true };
const deb: AppInfo = { ...appimage, kind: "deb" };
const mac: AppInfo = { ...appimage, kind: "mac" };
const app = (over: Partial<UpdateAppStatus> = {}): UpdateAppStatus => ({
  kind: "appimage",
  current_version: "0.1.0",
  shell_api: 1,
  target_version: "v0.2.0",
  action: "",
  release_url: "https://github.com/DrewGitsIt/mads/releases/tag/v0.2.0",
  ...over,
});
const local = (over: Partial<AppLocal> = {}): AppLocal => ({ ...NO_LOCAL, ...over });
const derive = (a: UpdateAppStatus | null, shell: AppInfo | null | undefined, over: { required?: number; local?: AppLocal } = {}) =>
  deriveAppUpdate({ app: a, shell, requiredShellApi: over.required ?? 0, local: over.local ?? NO_LOCAL });

describe("deriveAppUpdate", () => {
  it("is nothing without a shell: a browser tab, a headless or dev run", () => {
    expect(derive(app({ action: "install", staged_version: "v0.2.0" }), null).kind).toBe("none");
    expect(derive(app({ action: "install" }), undefined).kind).toBe("none");
    expect(derive(app({ action: "install" }), { ...appimage, kind: "none" }).kind).toBe("none");
    expect(derive(null, appimage).kind).toBe("none");
    expect(derive(app(), appimage).kind).toBe("none");
  });
  it("an AppImage that is downloaded installs by itself, a deb and a mac wait for a click", () => {
    const a = app({ action: "install", staged_version: "v0.2.0" });
    expect(derive(a, appimage)).toMatchObject({ kind: "ready", mode: "auto", version: "v0.2.0" });
    expect(derive({ ...a, kind: "deb" }, deb)).toMatchObject({ kind: "ready", mode: "button", platform: "deb" });
    expect(derive({ ...a, kind: "mac" }, mac)).toMatchObject({ kind: "ready", mode: "button", platform: "mac" });
  });
  it("walks the install through installing, relaunch and failure", () => {
    const staged = app({ action: "install", staged_version: "v0.2.0" });
    expect(derive(staged, deb, { local: local({ installing: true }) }).kind).toBe("installing");
    expect(derive(app({ action: "relaunch", staged_version: "v0.2.0" }), deb)).toEqual({ kind: "relaunch", version: "v0.2.0" });
    expect(derive(app({ action: "relaunch", staged_version: "v0.2.0" }), deb, { local: local({ relaunching: true }) }).kind).toBe("relaunching");
    const failed = derive(staged, deb, { local: local({ error: { reason: "cancelled", message: "cancelled", version: "v0.2.0" } }) });
    expect(failed).toMatchObject({ kind: "failed", message: "cancelled", releaseUrl: staged.release_url });
  });
  it("the service's own failures and a missing package are failures with the release link", () => {
    expect(derive(app({ failed: true, detail: "sha256 mismatch" }), appimage)).toMatchObject({ kind: "failed", message: "sha256 mismatch" });
    expect(derive(app({ failed: true }), mac)).toMatchObject({ kind: "failed", releaseUrl: expect.stringContaining("v0.2.0") });
  });
  it("a package not yet downloaded is available", () => {
    expect(derive(app({ action: "download" }), deb)).toEqual({ kind: "available", version: "v0.2.0" });
  });
  it("needs a newer app when the release says so or when the running services require more than this shell", () => {
    const staged = app({ action: "install", staged_version: "v0.2.0", needs_newer_app: true });
    expect(derive(staged, deb)).toMatchObject({ kind: "needs_newer", step: "install", mode: "button" });
    expect(derive(app({ action: "download", needs_newer_app: true }), deb)).toMatchObject({ kind: "needs_newer", step: "download" });
    expect(derive(app({ needs_newer_app: true, failed: true, detail: "no package" }), deb)).toMatchObject({ kind: "needs_newer", step: "manual", detail: "no package" });
    // The running services (not the release being staged) are ahead of this shell.
    expect(derive(app(), appimage, { required: 2 })).toMatchObject({ kind: "needs_newer", step: "manual" });
    expect(derive(null, appimage, { required: 2 })).toMatchObject({ kind: "needs_newer", step: "manual", releaseUrl: RELEASES_URL });
    expect(derive(app(), appimage, { required: 1 }).kind).toBe("none");
    expect(derive(app(), appimage, { required: 0 }).kind).toBe("none");
    // An install that failed for a needed app keeps offering the install.
    expect(derive(staged, deb, { local: local({ error: { reason: "no_agent", message: "m", version: "v0.2.0" } }) })).toMatchObject({ kind: "needs_newer", step: "install", detail: "m" });
    // Installed on disk: relaunch, not "needs newer".
    expect(derive({ ...staged, action: "relaunch" }, deb).kind).toBe("relaunch");
  });
  it("a shell with no update bridge can only be replaced by hand: a link, never an error", () => {
    const d = (required: number, release: { url: string } | null) =>
      deriveAppUpdate({ app: null, shell: null, requiredShellApi: required, local: NO_LOCAL, legacyShell: true, appRelease: release });
    expect(d(0, null)).toEqual({ kind: "none" });
    expect(d(0, { url: "https://r" })).toEqual({ kind: "legacy", needed: false, releaseUrl: "https://r" });
    // Services that need API 1 (every release so far) work with a legacy shell:
    // it implements the original contract (rc.2's app under rc.10, 2026-12-04).
    expect(d(1, { url: "https://r" })).toEqual({ kind: "legacy", needed: false, releaseUrl: "https://r" });
    expect(d(1, null)).toEqual({ kind: "none" });
    expect(d(2, null)).toEqual({ kind: "legacy", needed: true, releaseUrl: RELEASES_URL });
    // A browser tab (not a shell at all) hears nothing.
    expect(deriveAppUpdate({ app: null, shell: null, requiredShellApi: 2, local: NO_LOCAL, appRelease: { url: "u" } })).toEqual({ kind: "none" });
  });
  it("a shell with no bridge whose app file the services found: they install it on a click, then the person reopens", () => {
    const app = (action: UpdateAppStatus["action"], extra: Partial<UpdateAppStatus> = {}): UpdateAppStatus => ({
      kind: "appimage", installer: "services", current_version: "0.1.0-rc.2", shell_api: 1, target_version: "v0.2.0", staged_version: "v0.2.0", action, ...extra,
    });
    const d = (a: UpdateAppStatus | null, o: { required?: number; installing?: boolean } = {}) =>
      deriveAppUpdate({ app: a, shell: null, requiredShellApi: o.required ?? 1, local: { ...NO_LOCAL, installing: Boolean(o.installing) }, legacyShell: true, appRelease: { url: "u" } });
    expect(d(app("download"))).toEqual({ kind: "available", version: "v0.2.0" });
    // Never "install automatically": that is the bridge's, and there is none.
    expect(d(app("install"))).toEqual({ kind: "ready", version: "v0.2.0", mode: "button", platform: "appimage" });
    expect(d(app("install"), { installing: true })).toEqual({ kind: "installing", version: "v0.2.0" });
    expect(d(app("relaunch"))).toEqual({ kind: "reopen", version: "v0.2.0" });
    // Services that need a newer shell than API 1 offer the install as the way forward.
    expect(d(app("install"), { required: 2 })).toMatchObject({ kind: "needs_newer", step: "install", mode: "button", platform: "appimage" });
    // Up to date, or no file found (no installer): nothing, or the old link.
    expect(d(app("", { target_version: "", staged_version: "" }))).toEqual({ kind: "none" });
    expect(d({ ...app("install"), installer: undefined })).toEqual({ kind: "legacy", needed: false, releaseUrl: "u" });
    expect(d(null)).toEqual({ kind: "legacy", needed: false, releaseUrl: "u" });
  });
  it("installMode", () => {
    expect([installMode("appimage"), installMode("deb"), installMode("mac")]).toEqual(["auto", "button", "button"]);
  });
});

describe("describeAppUpdate", () => {
  const rows: [string, AppUpdateState, Record<string, unknown> | null][] = [
    ["none", { kind: "none" }, null],
    ["available", { kind: "available", version: "0.2.0" }, { tone: "warn", title: "A newer mads app is available (v0.2.0)", actions: ["download_app"], banner: false }],
    ["ready, auto", { kind: "ready", version: "v0.2.0", mode: "auto", platform: "appimage" }, { tone: "info", title: "mads app v0.2.0 is downloaded", description: "It installs once mads has updated.", actions: [], banner: false }],
    ["ready, deb", { kind: "ready", version: "v0.2.0", mode: "button", platform: "deb" }, { tone: "warn", title: "mads app v0.2.0 is ready to install", description: "Installing asks for your administrator password.", actions: ["install_app"], banner: true }],
    ["ready, mac", { kind: "ready", version: "v0.2.0", mode: "button", platform: "mac" }, { tone: "warn", title: "mads app v0.2.0 is ready to install", description: "Installing may ask for your administrator password.", actions: ["install_app"], banner: true }],
    ["installing", { kind: "installing", version: "v0.2.0" }, { tone: "info", title: "Installing the app update…", actions: [], banner: true }],
    ["relaunch", { kind: "relaunch", version: "v0.2.0" }, { tone: "ok", title: "Restart mads to finish updating the app", description: "v0.2.0 is installed.", actions: ["relaunch"], banner: true }],
    ["ready, appimage installed by the services", { kind: "ready", version: "v0.2.0", mode: "button", platform: "appimage" }, { tone: "warn", title: "mads app v0.2.0 is ready to install", description: "This app can't update itself, so mads replaces its file. Quit and reopen mads afterwards.", actions: ["install_app"], banner: true }],
    ["reopen", { kind: "reopen", version: "v0.2.0" }, { tone: "ok", title: "Quit and reopen mads to finish updating the app", description: "v0.2.0 is installed. This app can't restart itself: close it, then open mads again.", actions: [], banner: true }],
    ["relaunching", { kind: "relaunching" }, { tone: "info", title: "Restarting mads…", actions: [], banner: true }],
    ["failed", { kind: "failed", version: "v0.2.0", message: "cancelled", releaseUrl: "u" }, { tone: "bad", title: "The app update v0.2.0 didn't install", description: "cancelled", actions: ["release_page"], banner: true, releaseUrl: "u" }],
    ["needs newer, install (deb)", { kind: "needs_newer", step: "install", version: "v0.2.0", mode: "button", platform: "deb", releaseUrl: "u" }, { tone: "warn", title: "This version of mads needs a newer app", description: "Install the app update to continue.", actions: ["install_app"], banner: true }],
    ["needs newer, install (appimage)", { kind: "needs_newer", step: "install", version: "v0.2.0", mode: "auto", platform: "appimage", releaseUrl: "u" }, { tone: "warn", title: "This version of mads needs a newer app", description: "The app update is downloaded; installing it now.", actions: ["install_app"], banner: true }],
    ["needs newer, after a failed install", { kind: "needs_newer", step: "install", version: "v0.2.0", mode: "button", platform: "deb", releaseUrl: "u", detail: "cancelled" }, { tone: "warn", title: "This version of mads needs a newer app", description: "cancelled Install the app update to continue.", actions: ["install_app"], banner: true }],
    ["needs newer, download", { kind: "needs_newer", step: "download", version: "", mode: "button", platform: "deb", releaseUrl: "u" }, { tone: "warn", title: "This version of mads needs a newer app", description: "Download the app update to continue.", actions: ["download_app"], banner: true }],
    ["legacy shell, a newer app exists", { kind: "legacy", needed: false, releaseUrl: "u" }, { tone: "warn", title: "A newer mads app is available", description: "This app can't update itself. Download the new one and install it over this one.", actions: ["get_app"], banner: false, releaseUrl: "u" }],
    ["legacy shell, the services need it", { kind: "legacy", needed: true, releaseUrl: "u" }, { tone: "warn", title: "This version of mads needs a newer app", description: "This app can't update itself. Download the new one and install it over this one.", actions: ["get_app"], banner: true, releaseUrl: "u" }],
    ["needs newer, manual", { kind: "needs_newer", step: "manual", version: "", mode: "button", platform: "mac", releaseUrl: "u" }, { tone: "warn", title: "This version of mads needs a newer app", description: "Get the newer app from the release page.", actions: ["release_page"], banner: true, releaseUrl: "u" }],
  ];
  it.each(rows)("%s", (_n, state, want) => {
    const got = describeAppUpdate(state);
    if (want === null) expect(got).toBeNull();
    else expect(got).toEqual({ description: undefined, releaseUrl: undefined, ...want });
  });
  it("one line of text for the About card", () => {
    expect(appUpdateText({ tone: "ok", title: "Restart mads to finish updating the app", description: "v0.2.0 is installed.", actions: [], banner: true })).toBe(
      "Restart mads to finish updating the app. v0.2.0 is installed.",
    );
    expect(appUpdateText({ tone: "info", title: "Installing the app update…", actions: [], banner: true })).toBe("Installing the app update…");
  });
});

describe("shouldAutoInstall", () => {
  const ready: AppUpdateState = { kind: "ready", version: "v0.2.0", mode: "auto", platform: "appimage" };
  const a = app({ action: "install", staged_version: "v0.2.0" });
  const base = { state: ready, app: a, servicesVersion: "v0.2.0", alreadyTried: false };
  it("installs an AppImage once the services run its version", () => {
    expect(shouldAutoInstall(base)).toBe(true);
    expect(shouldAutoInstall({ ...base, servicesVersion: "0.2.0" })).toBe(true);
  });
  it("waits while the services are still on the old version", () => {
    expect(shouldAutoInstall({ ...base, servicesVersion: "v0.1.0" })).toBe(false);
    expect(shouldAutoInstall({ ...base, servicesVersion: "" })).toBe(false);
  });
  it("installs at once when the services can't work without the newer app", () => {
    const needed: AppUpdateState = { kind: "needs_newer", step: "install", version: "v0.2.0", mode: "auto", platform: "appimage", releaseUrl: "u" };
    expect(shouldAutoInstall({ ...base, state: needed, servicesVersion: "v0.1.0" })).toBe(true);
  });
  it("never installs a deb or a mac by itself, never twice, never nothing", () => {
    expect(shouldAutoInstall({ ...base, state: { ...ready, mode: "button", platform: "deb" } })).toBe(false);
    expect(shouldAutoInstall({ ...base, state: { kind: "needs_newer", step: "install", version: "v", mode: "button", platform: "deb", releaseUrl: "u" } })).toBe(false);
    expect(shouldAutoInstall({ ...base, alreadyTried: true })).toBe(false);
    expect(shouldAutoInstall({ ...base, state: { kind: "none" } })).toBe(false);
    expect(shouldAutoInstall({ ...base, app: null })).toBe(false);
    expect(shouldAutoInstall({ ...base, state: { kind: "relaunch", version: "v0.2.0" } })).toBe(false);
  });
});

describe("installFailureMessage", () => {
  it("names the way out", () => {
    expect(installFailureMessage("cancelled", "x")).toBe("The install was cancelled; the app wasn't changed.");
    expect(installFailureMessage("no_helper", "mads can't ask for administrator permission here (pkexec isn't installed).")).toMatch(/release page/);
    expect(installFailureMessage("no_agent", "no polkit")).toMatch(/release page/);
    expect(installFailureMessage("failed", "boom")).toBe("boom");
  });
});
