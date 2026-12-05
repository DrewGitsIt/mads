import { existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, statSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it, vi } from "vitest";
import type { AppIdentity, InstallOutcome, StagedApp } from "./appUpdate";
import {
  appWritable,
  parseUpState,
  prepareUpdate,
  relaunchLogPath,
  stagedInstalled,
  shellReadyPath,
  switchKey,
  takeUpdateFailureNotice,
  UpdateCoordinator,
  updateFailurePath,
  writeShellReady,
  type CoordinatorDeps,
  type DiskProbes,
  type UpState,
  type UpSwitch,
} from "./updateFlow";

const app = (kind: AppIdentity["kind"], path = ""): AppIdentity => ({ kind, version: "0.1.0", shellApi: 1, path });
const staged: StagedApp = { version: "v0.2.0", kind: "appimage", name: "mads.AppImage", sha256: "a".repeat(64), size: 1, dir: "/s", path: "/s/mads.AppImage" };
const ok: InstallOutcome = { ok: true, version: "v0.2.0" };

describe("prepareUpdate: what happens at the click", () => {
  function deps(o: Partial<Parameters<typeof prepareUpdate>[1]> = {}) {
    return {
      staged: vi.fn(async () => staged as StagedApp | null),
      installed: vi.fn(async () => false),
      writable: vi.fn(async () => true),
      install: vi.fn(async (): Promise<InstallOutcome> => ok),
      ...o,
    };
  }

  it("a deb asks for permission now, at the click, before any waiting or countdown", async () => {
    const d = deps();
    expect(await prepareUpdate(app("deb"), d)).toEqual({ ok: true, app: "installed" });
    expect(d.install).toHaveBeenCalledTimes(1);
  });

  it("a deb prompt that is cancelled aborts the update with the reason; nothing else ran", async () => {
    const d = deps({ install: vi.fn(async (): Promise<InstallOutcome> => ({ ok: false, reason: "cancelled", message: "The install was cancelled; the app wasn't changed." })) });
    expect(await prepareUpdate(app("deb"), d)).toEqual({ ok: false, reason: "cancelled", message: "The install was cancelled; the app wasn't changed." });
  });

  it("an AppImage never prompts and installs nothing yet: its file is replaced after the switch", async () => {
    const d = deps();
    expect(await prepareUpdate(app("appimage", "/h/mads.AppImage"), d)).toEqual({ ok: true, app: "deferred" });
    expect(d.install).not.toHaveBeenCalled();
  });

  it("an AppImage in a read-only folder says so up front and lets the services update go on", async () => {
    const d = deps({ writable: vi.fn(async () => false) });
    const r = await prepareUpdate(app("appimage", "/h/mads.AppImage"), d);
    expect(r).toMatchObject({ ok: true, app: "blocked" });
    expect(d.install).not.toHaveBeenCalled();
  });

  it("a mac bundle the user can write is replaced later without a prompt; one they can't asks at the click", async () => {
    const w = deps();
    expect(await prepareUpdate(app("mac", "/Applications/mads.app"), w)).toEqual({ ok: true, app: "deferred" });
    expect(w.install).not.toHaveBeenCalled();
    const admin = deps({ writable: vi.fn(async () => false) });
    expect(await prepareUpdate(app("mac", "/Applications/mads.app"), admin)).toEqual({ ok: true, app: "installed" });
    expect(admin.install).toHaveBeenCalledTimes(1);
  });

  it("nothing to install, or already installed, asks nothing", async () => {
    const none = deps({ staged: vi.fn(async () => null) });
    expect(await prepareUpdate(app("deb"), none)).toEqual({ ok: true, app: "none" });
    expect(none.install).not.toHaveBeenCalled();
    const done = deps({ installed: vi.fn(async () => true) });
    expect(await prepareUpdate(app("deb"), done)).toEqual({ ok: true, app: "installed" });
    expect(done.install).not.toHaveBeenCalled();
    expect(await prepareUpdate(app("none"), deps())).toEqual({ ok: true, app: "none" });
  });
});

describe("parseUpState", () => {
  it("reads the switch and treats a half-written file as nothing yet", () => {
    expect(parseUpState('{"pid":4,"switch":{"phase":"done","to":"v0.2.0","recorded":true}}')).toEqual({ pid: 4, switch: { phase: "done", to: "v0.2.0", recorded: true } });
    expect(parseUpState('{"pid":4,"swi')).toBeNull();
    expect(parseUpState("")).toBeNull();
    expect(parseUpState("null")).toBeNull();
  });
});

describe("UpdateCoordinator: one relaunch, in the right order", () => {
  const asked = "2026-12-05T10:00:00Z";
  const sw = (phase: string, extra: Partial<UpSwitch> = {}): UpState => ({ pid: 1, switch: { phase, to: "v0.2.0", from: "v0.1.0", requested_at: asked, ...extra } });

  function rig(o: Partial<CoordinatorDeps> & { kind?: AppIdentity["kind"] } = {}) {
    const calls: string[] = [];
    let state: UpState | null = null;
    let clock = 1_000_000;
    const d: CoordinatorDeps = {
      app: app(o.kind ?? "appimage", "/h/mads.AppImage"),
      readState: async () => state,
      staged: async () => staged,
      installed: async () => false,
      writable: async () => true,
      install: async () => {
        calls.push("install");
        return ok;
      },
      relaunch: () => {
        calls.push("relaunch");
      },
      now: () => clock,
      recordWaitMs: 15_000,
      log: (m) => calls.push(`log: ${m}`),
      ...o,
    };
    const c = new UpdateCoordinator(d);
    return {
      c,
      calls,
      set: (s: UpState | null) => (state = s),
      advance: (ms: number) => (clock += ms),
      steps: () => calls.filter((x) => !x.startsWith("log:")),
    };
  }

  it("goes through waiting, countdown, switching and done without acting until the event is recorded, then installs the file and relaunches once", async () => {
    const r = rig();
    await r.c.baseline();
    for (const phase of ["waiting_idle", "countdown", "switching"]) {
      r.set(sw(phase));
      expect(await r.c.tick()).toBe("idle");
    }
    expect(r.steps()).toEqual([]);

    // done, but update.switched is not in the log yet: the spike's relaunch here lost it
    r.set(sw("done"));
    expect(await r.c.tick()).toBe("waiting_record");
    r.advance(2000);
    expect(await r.c.tick()).toBe("waiting_record");
    expect(r.steps()).toEqual([]);

    r.set(sw("done", { recorded: true }));
    expect(await r.c.tick()).toBe("relaunched");
    expect(r.steps()).toEqual(["install", "relaunch"]); // the file first, then the one restart

    // Ticks after it, and the state rewritten with a warning, do nothing more.
    r.set(sw("done", { recorded: true }));
    expect(await r.c.tick()).toBe("ignored");
    expect(r.steps()).toEqual(["install", "relaunch"]);
  });

  it("a cancelled countdown (the request withdrawn) never relaunches", async () => {
    const r = rig();
    await r.c.baseline();
    r.set(sw("countdown"));
    expect(await r.c.tick()).toBe("idle");
    r.set({ pid: 1, switch: null });
    expect(await r.c.tick()).toBe("idle");
    expect(r.steps()).toEqual([]);
  });

  it("goes on after RECORD_WAIT_MS if the Update Service never records it, and says so", async () => {
    const r = rig();
    await r.c.baseline();
    r.set(sw("done"));
    expect(await r.c.tick()).toBe("waiting_record");
    r.advance(14_000);
    expect(await r.c.tick()).toBe("waiting_record");
    r.advance(1_500);
    expect(await r.c.tick()).toBe("relaunched");
    expect(r.calls.some((x) => x.includes("isn't recorded"))).toBe(true);
  });

  it("a switch that was already done when the shell started is not acted on", async () => {
    const r = rig();
    r.set(sw("done", { recorded: true }));
    await r.c.start(1_000_000);
    expect(await r.c.tick()).toBe("ignored");
    r.c.stop();
    expect(r.steps()).toEqual([]);
    // A new request is.
    r.set(sw("done", { recorded: true, requested_at: "2026-12-05T11:00:00Z" }));
    expect(await r.c.tick()).toBe("relaunched");
  });

  it("a services-only update, or a switch to some other version, leaves the window to reload itself", async () => {
    const none = rig({ staged: async () => null });
    await none.c.baseline();
    none.set(sw("done", { recorded: true }));
    expect(await none.c.tick()).toBe("no_app_update");
    expect(none.steps()).toEqual([]);

    const other = rig();
    await other.c.baseline();
    other.set(sw("done", { recorded: true, to: "v0.3.0-dev" }));
    expect(await other.c.tick()).toBe("no_app_update");
    expect(other.steps()).toEqual([]);
  });

  it("the services stay switched and the old app stays when the file can't be replaced", async () => {
    const r = rig({
      install: async () => {
        r.calls.push("install");
        return { ok: false, reason: "not_writable", message: "mads can't write to /opt" };
      },
    });
    await r.c.baseline();
    r.set(sw("done", { recorded: true }));
    expect(await r.c.tick()).toBe("install_failed");
    expect(r.steps()).toEqual(["install"]);
    expect(await r.c.tick()).toBe("ignored"); // and it does not try again every 250 ms
  });

  it("a deb installed at the click is just relaunched; one that wasn't is left for the user, never prompted for now", async () => {
    const at = rig({ kind: "deb", installed: async () => true });
    await at.c.baseline();
    at.set(sw("done", { recorded: true }));
    expect(await at.c.tick()).toBe("relaunched");
    expect(at.steps()).toEqual(["relaunch"]);

    const remote = rig({ kind: "deb" });
    await remote.c.baseline();
    remote.set(sw("done", { recorded: true, by: { device: "FP", name: "laptop" } }));
    expect(await remote.c.tick()).toBe("pending_prompt");
    expect(remote.steps()).toEqual([]); // no pkexec behind a host's countdown
  });

  it("a remote update to an AppImage host relaunches the same way (the host's countdown was `mads up`'s)", async () => {
    const r = rig();
    await r.c.baseline();
    r.set(sw("done", { recorded: true, by: { device: "FP", name: "laptop" } }));
    expect(await r.c.tick()).toBe("relaunched");
    expect(r.steps()).toEqual(["install", "relaunch"]);
  });

  it("a mac bundle the user can't write waits for the click's prompt rather than asking now", async () => {
    const r = rig({ kind: "mac", writable: async () => false });
    await r.c.baseline();
    r.set(sw("done", { recorded: true }));
    expect(await r.c.tick()).toBe("pending_prompt");
    expect(r.steps()).toEqual([]);
  });

  it("a rolled-back or failed switch relaunches nothing", async () => {
    const r = rig();
    await r.c.baseline();
    r.set(sw("rolled_back"));
    expect(await r.c.tick()).toBe("ignored");
    r.set(sw("failed", { requested_at: "2026-12-05T12:00:00Z" }));
    expect(await r.c.tick()).toBe("ignored");
    expect(r.steps()).toEqual([]);
  });

  it("two ticks at once do not both relaunch", async () => {
    let release!: () => void;
    const gate = new Promise<void>((res) => (release = res));
    const r = rig({
      install: async () => {
        await gate;
        r.calls.push("install");
        return ok;
      },
    });
    await r.c.baseline();
    r.set(sw("done", { recorded: true }));
    const first = r.c.tick();
    expect(await r.c.tick()).toBe("idle"); // the other one is mid-install
    release();
    expect(await first).toBe("relaunched");
    expect(r.steps()).toEqual(["install", "relaunch"]);
  });

  it("keys a switch by its request, so the same versions asked for twice are two", () => {
    expect(switchKey({ phase: "done", to: "v2", requested_at: "a" })).not.toBe(switchKey({ phase: "done", to: "v2", requested_at: "b" }));
  });
});

describe("the ready file", () => {
  it("is written where the watchdog looks, with the version, and atomically", async () => {
    const home = mkdtempSync(join(tmpdir(), "ready-"));
    try {
      expect(await writeShellReady(home, "0.2.0", 99, () => new Date("2026-12-05T10:00:00Z"))).toBe(true);
      expect(JSON.parse(readFileSync(shellReadyPath(home), "utf8"))).toEqual({ version: "0.2.0", pid: 99, at: "2026-12-05T10:00:00.000Z" });
      expect(statSync(shellReadyPath(home)).mode & 0o077).toBe(0);
      expect(relaunchLogPath(home)).toBe(join(home, "logs", "relaunch.log"));
    } finally {
      rmSync(home, { recursive: true, force: true });
    }
  });
});

describe("the update-failed marker", () => {
  const write = (home: string, version: string) => {
    mkdirSync(join(home, "run"), { recursive: true });
    writeFileSync(updateFailurePath(home), JSON.stringify({ version }));
  };
  it("is told once by the older app that runs instead, then cleared", async () => {
    const home = mkdtempSync(join(tmpdir(), "failed-"));
    try {
      write(home, "0.2.0");
      const msg = await takeUpdateFailureNotice(home, "0.1.0");
      expect(msg).toContain("mads 0.2.0 didn't start");
      expect(existsSync(updateFailurePath(home))).toBe(false);
      expect(await takeUpdateFailureNotice(home, "0.1.0")).toBeNull();
    } finally {
      rmSync(home, { recursive: true, force: true });
    }
  });
  it("is cleared silently when the version it names is the one running", async () => {
    const home = mkdtempSync(join(tmpdir(), "failed-"));
    try {
      write(home, "v0.2.0");
      expect(await takeUpdateFailureNotice(home, "0.2.0")).toBeNull();
      expect(existsSync(updateFailurePath(home))).toBe(false);
    } finally {
      rmSync(home, { recursive: true, force: true });
    }
  });
});

describe("judging the disk", () => {
  const probes = (o: Partial<DiskProbes> = {}): DiskProbes => ({
    sha256: async () => "a".repeat(64),
    realpath: async (p) => p,
    dpkgVersion: async () => "0.2.0",
    bundleVersion: async () => "0.2.0",
    canWrite: async () => true,
    ...o,
  });

  it("an AppImage is installed when the file at its path (resolved) has the package's hash", async () => {
    const seen: string[] = [];
    const p = probes({ realpath: async () => "/real/mads.AppImage", sha256: async (path) => (seen.push(path), "a".repeat(64)) });
    expect(await stagedInstalled(app("appimage", "/link/mads.AppImage"), staged, p)).toBe(true);
    expect(seen).toEqual(["/real/mads.AppImage"]);
    expect(await stagedInstalled(app("appimage", "/x"), staged, probes({ sha256: async () => "b".repeat(64) }))).toBe(false);
    expect(await stagedInstalled(app("appimage", "/x"), staged, probes({ sha256: async () => Promise.reject(new Error("gone")) }))).toBe(false);
  });

  it("a deb is dpkg's version, a mac bundle is its own, spelled any way", async () => {
    expect(await stagedInstalled(app("deb"), staged, probes({ dpkgVersion: async () => "0.2.0" }))).toBe(true);
    expect(await stagedInstalled(app("deb"), staged, probes({ dpkgVersion: async () => "0.1.0" }))).toBe(false);
    expect(await stagedInstalled(app("mac", "/A/mads.app"), staged, probes({ bundleVersion: async () => "0.2.0" }))).toBe(true);
    expect(await stagedInstalled(app("none"), staged, probes())).toBe(false);
  });

  it("writable: an AppImage's folder, a mac bundle and its folder, never a deb", async () => {
    const asked: string[] = [];
    const p = probes({ realpath: async () => "/real/dir/mads.AppImage", canWrite: async (x) => (asked.push(x), true) });
    expect(await appWritable(app("appimage", "/link"), p)).toBe(true);
    expect(asked).toEqual(["/real/dir"]);
    expect(await appWritable(app("mac", "/Applications/mads.app"), probes({ canWrite: async (x) => x !== "/Applications" }))).toBe(false);
    expect(await appWritable(app("deb"), probes())).toBe(false);
  });
});
