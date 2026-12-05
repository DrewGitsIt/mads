import { spawn } from "node:child_process";
import { chmodSync, existsSync, mkdtempSync, readFileSync, rmSync, utimesSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import type { AppIdentity } from "./appUpdate";
import { planWatchedRelaunch, readyFileBody, RELAUNCH_WATCH_SCRIPT } from "./relaunchWatch";

const id = (kind: AppIdentity["kind"], path = ""): AppIdentity => ({ kind, version: "0.1.0", shellApi: 1, path });
const watch = { readyFile: "/h/.mads/run/shell-ready.json", expectVersion: "0.2.0", appPath: "/h/mads.AppImage", logFile: "/h/.mads/logs/relaunch.log", timeoutSecs: 30 };
const base = {
  pid: 4242,
  argv: ["--remote-debugging-port=9222"],
  env: { PATH: "/usr/bin", APPDIR: "/tmp/.mount_x", HOME: "/h" } as NodeJS.ProcessEnv,
  resourcesPath: "/tmp/.mount_x/resources",
  shell: "/bin/bash",
  watch,
};

describe("planWatchedRelaunch", () => {
  it("hands the helper the old pid, what to wait for, what to restore and the app with its flags", () => {
    const p = planWatchedRelaunch({ ...base, app: id("appimage", "/h/mads.AppImage") })!;
    expect(p.command).toBe("/bin/bash");
    expect(p.args).toEqual([
      "-c",
      RELAUNCH_WATCH_SCRIPT,
      "mads-relaunch",
      "4242",
      watch.readyFile,
      "0.2.0",
      "/h/mads.AppImage",
      watch.logFile,
      "30",
      "/h/mads.AppImage",
      "--remote-debugging-port=9222",
    ]);
    expect(p.env).toEqual({ PATH: "/usr/bin", HOME: "/h" }); // the old mount is gone from it
  });

  it("is for an AppImage only: a deb, a bundle, or an AppImage with no path has none", () => {
    expect(planWatchedRelaunch({ ...base, app: id("deb") })).toBeNull();
    expect(planWatchedRelaunch({ ...base, app: id("mac", "/Applications/mads.app") })).toBeNull();
    expect(planWatchedRelaunch({ ...base, app: id("appimage", "") })).toBeNull();
  });
});

describe("readyFileBody", () => {
  it("carries the version the helper greps for", () => {
    const b = readyFileBody("0.2.0", 77, new Date("2026-12-05T10:00:00Z"));
    expect(b).toContain('"version":"0.2.0"');
    expect(JSON.parse(b)).toEqual({ version: "0.2.0", pid: 77, at: "2026-12-05T10:00:00.000Z" });
  });
});

// The helper for real, with shell scripts standing in for the two apps.
describe.runIf(existsSync("/bin/bash") && existsSync("/usr/bin/setsid") && process.platform === "linux")("RELAUNCH_WATCH_SCRIPT (real shell)", () => {
  interface Rig {
    dir: string;
    dest: string;
    prev: string;
    ready: string;
    log: string;
    ran: string;
  }
  function rig(newApp: (r: Rig) => string): Rig {
    const dir = mkdtempSync(join(tmpdir(), "relaunch-watch-"));
    const r: Rig = { dir, dest: join(dir, "mads.AppImage"), prev: join(dir, "mads.AppImage.previous"), ready: join(dir, "run", "shell-ready.json"), log: join(dir, "logs", "relaunch.log"), ran: join(dir, "ran.txt") };
    writeFileSync(r.dest, newApp(r));
    chmodSync(r.dest, 0o755);
    // The kept previous app: it only says that it ran, with its arguments.
    writeFileSync(r.prev, `#!/bin/sh\necho "old $*" >> "${r.ran}"\n`);
    chmodSync(r.prev, 0o755);
    return r;
  }
  function run(r: Rig, secs: number, shell = "/bin/bash"): Promise<number | null> {
    return new Promise((resolve, reject) => {
      const sh = spawn(shell, ["-c", RELAUNCH_WATCH_SCRIPT, "mads-relaunch", "2147483646", r.ready, "0.2.0", r.dest, r.log, String(secs), r.dest, "--flag", "a b"], { stdio: "ignore" });
      sh.on("error", reject);
      sh.on("exit", (code) => resolve(code));
    });
  }
  const logOf = (r: Rig) => readFileSync(r.log, "utf8");
  const mk = (r: Rig) => `mkdir -p "${join(r.dir, "run")}"`;

  it("a new app that reports ready is left alone, and the previous one stays kept", async () => {
    const r = rig((r) => `#!/bin/sh\n${mk(r)}\nsleep 0.4\nprintf '{"version":"0.2.0","pid":1}' > "${r.ready}"\nsleep 1\n`);
    try {
      expect(await run(r, 10)).toBe(0);
      expect(logOf(r)).toContain("the new app is up");
      expect(existsSync(r.prev)).toBe(true);
      expect(existsSync(r.ran)).toBe(false); // the old app never started
    } finally {
      rmSync(r.dir, { recursive: true, force: true });
    }
  });

  it("a new app that never reports ready is killed, the previous one is put back and started with the same flags", async () => {
    const pidFile = (r: Rig) => join(r.dir, "new.pid");
    const r = rig((r) => `#!/bin/sh\necho $$ > "${pidFile(r)}"\nexec sleep 60\n`);
    try {
      expect(await run(r, 1)).toBe(0);
      const log = logOf(r);
      expect(log).toContain("did not come up in 1s");
      expect(log).toContain("put the previous app back");
      expect(readFileSync(r.ran, "utf8").trim()).toBe("old --flag a b");
      expect(existsSync(r.prev)).toBe(false); // renamed over the AppImage
      expect(readFileSync(r.dest, "utf8")).toContain('echo "old');
      const newPid = Number(readFileSync(pidFile(r), "utf8"));
      await new Promise((res) => setTimeout(res, 100));
      expect(() => process.kill(newPid, 0)).toThrow(); // the hung new app is gone
    } finally {
      rmSync(r.dir, { recursive: true, force: true });
    }
  }, 20_000);

  it("a new app that dies at once is replaced without waiting out the timeout", async () => {
    const r = rig(() => "#!/bin/sh\nexit 1\n");
    try {
      const t0 = Date.now();
      expect(await run(r, 30)).toBe(0);
      expect(Date.now() - t0).toBeLessThan(10_000);
      expect(logOf(r)).toContain("exited before it came up");
      expect(readFileSync(r.ran, "utf8").trim()).toBe("old --flag a b");
    } finally {
      rmSync(r.dir, { recursive: true, force: true });
    }
  }, 20_000);

  it("neither an old ready file nor another version's counts as up", async () => {
    // The new app never writes; the file that is there was written before the helper started.
    const r = rig(() => "#!/bin/sh\nexec sleep 60\n");
    try {
      const { mkdirSync } = await import("node:fs");
      mkdirSync(join(r.dir, "run"), { recursive: true });
      writeFileSync(r.ready, '{"version":"0.2.0","pid":1}');
      utimesSync(r.ready, new Date(Date.now() - 60_000), new Date(Date.now() - 60_000));
      expect(await run(r, 1)).toBe(0);
      expect(logOf(r)).toContain("did not come up");
    } finally {
      rmSync(r.dir, { recursive: true, force: true });
    }
    const w = rig((r) => `#!/bin/sh\n${mk(r)}\nprintf '{"version":"0.1.9","pid":1}' > "${r.ready}"\nexec sleep 60\n`);
    try {
      expect(await run(w, 1)).toBe(0);
      expect(logOf(w)).toContain("did not come up");
    } finally {
      rmSync(w.dir, { recursive: true, force: true });
    }
  }, 30_000);

  it("with no previous app to restore it says so and still leaves a running app to try", async () => {
    const r = rig(() => "#!/bin/sh\nexit 1\n");
    try {
      rmSync(r.prev);
      await run(r, 5);
      expect(logOf(r)).toContain("no previous app to put back");
    } finally {
      rmSync(r.dir, { recursive: true, force: true });
    }
  }, 20_000);

  it("works under a plain sh as well", async () => {
    const r = rig((r) => `#!/bin/sh\n${mk(r)}\nprintf '{"version":"0.2.0","pid":1}' > "${r.ready}"\nsleep 1\n`);
    try {
      expect(await run(r, 10, "/bin/sh")).toBe(0);
      expect(logOf(r)).toContain("the new app is up");
    } finally {
      rmSync(r.dir, { recursive: true, force: true });
    }
  });
});
