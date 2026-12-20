import { mkdtempSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { afterEach, describe, expect, it } from "vitest";
import type { AppIdentity } from "./appUpdate";
import {
  autostartEntry,
  autostartPath,
  BACKGROUND_ARG,
  getLoginState,
  loginSupport,
  NOT_INSTALLED_REASON,
  onLastWindowClosed,
  parseAutostart,
  quitToTrayOn,
  quoteExecArg,
  readPrefs,
  reconcileLogin,
  relaunchArgs,
  setLogin,
  startsHidden,
  trayNotice,
  writePrefs,
  type LoginDeps,
  type LoginSupport,
} from "./background";

const identity = (kind: AppIdentity["kind"], path = ""): AppIdentity => ({ kind, path, version: "0.1.2", shellApi: 2 });

/** A login item in memory: macOS's settings and a fake file system. */
function fakeLogin(init: { mac?: { openAtLogin: boolean; status?: string }; files?: Record<string, string> } = {}) {
  const files = new Map(Object.entries(init.files ?? {}));
  let mac = init.mac ?? { openAtLogin: false, status: "not-registered" };
  const macSets: boolean[] = [];
  const deps: LoginDeps = {
    macGet: () => mac,
    macSet: (on) => {
      macSets.push(on);
      mac = { openAtLogin: on, status: on ? "enabled" : "not-registered" };
    },
    readFile: async (p) => {
      const t = files.get(p);
      if (t === undefined) throw Object.assign(new Error("ENOENT"), { code: "ENOENT" });
      return t;
    },
    writeFile: async (p, t) => void files.set(p, t),
    removeFile: async (p) => void files.delete(p),
    autostartFile: "/home/u/.config/autostart/mads.desktop",
  };
  return { deps, files, macSets };
}

const XDG: LoginSupport = { kind: "xdg", exec: "/home/u/Apps/mads.AppImage" };
const MAC: LoginSupport = { kind: "mac" };

describe("prefs", () => {
  let dir = "";
  afterEach(() => {
    if (dir) rmSync(dir, { recursive: true, force: true });
  });

  it("defaults Quit to tray on", () => {
    expect(quitToTrayOn({})).toBe(true);
    expect(quitToTrayOn({ quitToTray: false })).toBe(false);
  });

  it("reads nothing as the defaults, and keeps only known booleans", async () => {
    dir = mkdtempSync(join(tmpdir(), "mads-bg-"));
    const file = join(dir, "background.json");
    expect(await readPrefs(file)).toEqual({});
    writeFileSync(file, "{not json");
    expect(await readPrefs(file)).toEqual({});
    writeFileSync(file, JSON.stringify({ quitToTray: "no", loginDefaultApplied: true, other: 1 }));
    expect(await readPrefs(file)).toEqual({ loginDefaultApplied: true });
  });

  it("writes what it reads back, owner-only", async () => {
    dir = mkdtempSync(join(tmpdir(), "mads-bg-"));
    const file = join(dir, "nested", "background.json");
    await writePrefs(file, { quitToTray: false, trayNoticeShown: true });
    expect(await readPrefs(file)).toEqual({ quitToTray: false, trayNoticeShown: true });
    expect(statSync(file).mode & 0o777).toBe(0o600);
  });
});

describe("loginSupport", () => {
  it("is the mac login item for the mac bundle", () => {
    expect(loginSupport(identity("mac", "/Applications/mads.app"), "darwin", "/x")).toEqual({ kind: "mac" });
  });

  it("runs the AppImage itself, never its mount", () => {
    expect(loginSupport(identity("appimage", "/home/u/Apps/mads.AppImage"), "linux", "/tmp/.mount_x/mads")).toEqual(XDG);
  });

  it("runs the deb's binary", () => {
    expect(loginSupport(identity("deb"), "linux", "/opt/mads/mads")).toEqual({ kind: "xdg", exec: "/opt/mads/mads" });
  });

  it("isn't offered to a dev run from a checkout", () => {
    expect(loginSupport(identity("none"), "darwin", "/x/Electron")).toEqual({ kind: "none", reason: NOT_INSTALLED_REASON });
    expect(loginSupport(identity("appimage", ""), "linux", "/x")).toEqual({ kind: "none", reason: NOT_INSTALLED_REASON });
  });
});

describe("autostart entry", () => {
  it("lives under XDG_CONFIG_HOME, or ~/.config", () => {
    expect(autostartPath({ XDG_CONFIG_HOME: "/cfg" }, "/home/u")).toBe("/cfg/autostart/mads.desktop");
    expect(autostartPath({}, "/home/u")).toBe("/home/u/.config/autostart/mads.desktop");
    // The spec ignores a relative value.
    expect(autostartPath({ XDG_CONFIG_HOME: "cfg" }, "/home/u")).toBe("/home/u/.config/autostart/mads.desktop");
  });

  it("quotes the program per the Desktop Entry spec", () => {
    expect(quoteExecArg('/a b/$x"`\\.AppImage')).toBe('"/a b/\\$x\\"\\`\\\\.AppImage"');
  });

  it("starts the app in the background", () => {
    const text = autostartEntry("/home/u/My Apps/mads.AppImage");
    expect(text).toContain(`Exec="/home/u/My Apps/mads.AppImage" ${BACKGROUND_ARG}\n`);
    expect(parseAutostart(text)).toEqual({ enabled: true, exec: "/home/u/My Apps/mads.AppImage" });
  });

  it("round-trips a program with characters the spec escapes", () => {
    const exec = '/x/$weird "name"`\\.AppImage';
    expect(parseAutostart(autostartEntry(exec)).exec).toBe(exec);
  });

  it("reads a desktop's disabled entry as off", () => {
    expect(parseAutostart(autostartEntry("/a") + "Hidden=true\n").enabled).toBe(false);
    expect(parseAutostart(autostartEntry("/a").replace("X-GNOME-Autostart-enabled=true", "X-GNOME-Autostart-enabled=false")).enabled).toBe(false);
  });

  it("only reads the [Desktop Entry] group", () => {
    const text = "[Desktop Action x]\nExec=/other\n[Desktop Entry]\nExec=/a/mads --background\n";
    expect(parseAutostart(text)).toEqual({ enabled: true, exec: "/a/mads" });
  });
});

describe("login state", () => {
  it("can't be turned on in a dev run, and says why", async () => {
    const { deps } = fakeLogin();
    const none: LoginSupport = { kind: "none", reason: NOT_INSTALLED_REASON };
    expect(await getLoginState(none, deps)).toEqual({ on: false, available: false, reason: NOT_INSTALLED_REASON });
    await expect(setLogin(none, true, deps)).rejects.toThrow(NOT_INSTALLED_REASON);
  });

  it("reads macOS's login item, and its pending approval as on", async () => {
    expect(await getLoginState(MAC, fakeLogin({ mac: { openAtLogin: true, status: "enabled" } }).deps)).toEqual({ on: true, available: true });
    expect(await getLoginState(MAC, fakeLogin({ mac: { openAtLogin: false, status: "requires-approval" } }).deps)).toEqual({
      on: true,
      available: true,
      needsApproval: true,
    });
    expect(await getLoginState(MAC, fakeLogin().deps)).toEqual({ on: false, available: true });
  });

  it("sets macOS's login item", async () => {
    const f = fakeLogin();
    await setLogin(MAC, true, f.deps);
    await setLogin(MAC, false, f.deps);
    expect(f.macSets).toEqual([true, false]);
  });

  it("writes and removes the autostart entry on Linux", async () => {
    const f = fakeLogin();
    expect(await getLoginState(XDG, f.deps)).toEqual({ on: false, available: true });
    await setLogin(XDG, true, f.deps);
    expect(await getLoginState(XDG, f.deps)).toEqual({ on: true, available: true });
    await setLogin(XDG, false, f.deps);
    expect(f.files.size).toBe(0);
  });
});

describe("reconcileLogin", () => {
  it("applies the default once, on an installed app's first run", async () => {
    const f = fakeLogin();
    expect(await reconcileLogin(XDG, {}, f.deps)).toBe("applied-default");
    expect(parseAutostart(f.files.get(f.deps.autostartFile)!).exec).toBe(XDG.kind === "xdg" ? XDG.exec : "");
    const m = fakeLogin();
    expect(await reconcileLogin(MAC, {}, m.deps)).toBe("applied-default");
    expect(m.macSets).toEqual([true]);
  });

  it("leaves a login item the user turned off alone", async () => {
    const f = fakeLogin();
    expect(await reconcileLogin(XDG, { loginDefaultApplied: true }, f.deps)).toBe("nothing");
    expect(f.files.size).toBe(0);
    const m = fakeLogin();
    expect(await reconcileLogin(MAC, { loginDefaultApplied: true }, m.deps)).toBe("nothing");
    expect(m.macSets).toEqual([]);
  });

  it("points an entry at a moved AppImage", async () => {
    const f = fakeLogin({ files: { "/home/u/.config/autostart/mads.desktop": autostartEntry("/old/mads.AppImage") } });
    expect(await reconcileLogin(XDG, { loginDefaultApplied: true }, f.deps)).toBe("repaired");
    expect(parseAutostart(f.files.get(f.deps.autostartFile)!).exec).toBe("/home/u/Apps/mads.AppImage");
  });

  it("doesn't re-enable an entry a desktop disabled", async () => {
    const off = autostartEntry("/old/mads.AppImage") + "Hidden=true\n";
    const f = fakeLogin({ files: { "/home/u/.config/autostart/mads.desktop": off } });
    expect(await reconcileLogin(XDG, { loginDefaultApplied: true }, f.deps)).toBe("nothing");
    expect(f.files.get(f.deps.autostartFile)).toBe(off);
  });

  it("does nothing in a dev run", async () => {
    const f = fakeLogin();
    expect(await reconcileLogin({ kind: "none", reason: "x" }, {}, f.deps)).toBe("nothing");
    expect(f.files.size).toBe(0);
  });
});

describe("windows and quitting", () => {
  it("starts hidden only from the login entry, with Quit to tray on", () => {
    expect(startsHidden({ argv: [BACKGROUND_ARG], wasOpenedAtLogin: false, quitToTray: true })).toBe(true);
    expect(startsHidden({ argv: [], wasOpenedAtLogin: true, quitToTray: true })).toBe(true);
    expect(startsHidden({ argv: [], wasOpenedAtLogin: false, quitToTray: true })).toBe(false);
    // Quit to tray off: a login launch opens the window, as the user's would.
    expect(startsHidden({ argv: [BACKGROUND_ARG], wasOpenedAtLogin: true, quitToTray: false })).toBe(false);
  });

  it("relaunches an app started at login with its window", () => {
    expect(relaunchArgs(["/x/app", BACKGROUND_ARG, "--other"])).toEqual(["/x/app", "--other"]);
  });

  it("keeps running in the tray, else follows the platform", () => {
    expect(onLastWindowClosed("darwin", true)).toBe("tray");
    expect(onLastWindowClosed("linux", true)).toBe("tray");
    expect(onLastWindowClosed("darwin", false)).toBe("stay");
    expect(onLastWindowClosed("linux", false)).toBe("quit");
  });

  it("names the platform's tray and quit key in the notice", () => {
    expect(trayNotice("darwin").body).toContain("menu bar icon");
    expect(trayNotice("darwin").body).toContain("⌘Q");
    expect(trayNotice("linux").body).toContain("tray icon");
    expect(trayNotice("linux").body).toContain("Ctrl+Q");
  });
});
