import { execFileSync, spawn } from "node:child_process";
import { chmodSync, existsSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it, vi } from "vitest";
import type { AppIdentity } from "./appUpdate";
import { planRelaunch, RELAUNCH_SCRIPT, startRelaunch } from "./relaunch";

const id = (kind: AppIdentity["kind"], path = ""): AppIdentity => ({ kind, version: "0.1.0", shellApi: 1, path });
const base = {
  pid: 4242,
  execPath: "/tmp/.mount_madsAbC/mads",
  argv: ["--remote-debugging-port=9222"],
  env: {
    PATH: "/tmp/.mount_madsAbC/usr/bin:/usr/bin",
    LD_LIBRARY_PATH: "/tmp/.mount_madsAbC/usr/lib",
    APPDIR: "/tmp/.mount_madsAbC",
    APPIMAGE: "/home/u/mads.AppImage",
    MADS_HOME: "/home/u/.mads",
    HOME: "/home/u",
  } as NodeJS.ProcessEnv,
  resourcesPath: "/tmp/.mount_madsAbC/resources",
  shell: "/bin/bash",
};

describe("planRelaunch", () => {
  it("starts an AppImage from its own file, never from the mount, through a shell outside it", () => {
    const p = planRelaunch({ ...base, app: id("appimage", "/home/u/mads.AppImage") })!;
    expect(p.command).toBe("/bin/bash");
    expect(p.args).toEqual(["-c", RELAUNCH_SCRIPT, "mads-relaunch", "4242", "/home/u/mads.AppImage", "--remote-debugging-port=9222"]);
    expect(p.args.join(" ")).not.toContain(".mount_");
  });

  it("drops the old mount and runtime from the environment, keeps the rest", () => {
    const p = planRelaunch({ ...base, app: id("appimage", "/home/u/mads.AppImage") })!;
    expect(p.env).toEqual({ PATH: "/usr/bin", MADS_HOME: "/home/u/.mads", HOME: "/home/u" });
  });

  it("starts a deb from its installed binary", () => {
    const p = planRelaunch({ ...base, execPath: "/opt/mads/mads", env: { HOME: "/home/u" }, resourcesPath: "/opt/mads/resources", app: id("deb") })!;
    expect(p.args.slice(2)).toEqual(["mads-relaunch", "4242", "/opt/mads/mads", "--remote-debugging-port=9222"]);
  });

  it("leaves mac bundles, unpackaged runs and an AppImage without a path to app.relaunch()", () => {
    expect(planRelaunch({ ...base, app: id("mac", "/Applications/mads.app") })).toBeNull();
    expect(planRelaunch({ ...base, app: id("none") })).toBeNull();
    expect(planRelaunch({ ...base, app: id("appimage", "") })).toBeNull();
  });
});

describe("startRelaunch", () => {
  const plan = planRelaunch({ ...base, app: id("appimage", "/home/u/mads.AppImage") })!;

  it("spawns detached with no stdio and lets go of the child", () => {
    const unref = vi.fn();
    const run = vi.fn(() => ({ unref, on: vi.fn() }));
    expect(startRelaunch(plan, run)).toBe(true);
    expect(run).toHaveBeenCalledWith("/bin/bash", plan.args, { env: plan.env, detached: true, stdio: "ignore" });
    expect(unref).toHaveBeenCalled();
  });

  it("reports a spawn that throws instead of throwing", () => {
    const log = vi.fn();
    const run = vi.fn(() => {
      throw new Error("EAGAIN");
    });
    expect(startRelaunch(plan, run, log)).toBe(false);
    expect(log).toHaveBeenCalledWith(expect.stringContaining("EAGAIN"));
  });
});

describe("RELAUNCH_SCRIPT", () => {
  it("runs under the shell it was given", () => {
    expect(planRelaunch({ ...base, shell: "/bin/sh", app: id("appimage", "/home/u/mads.AppImage") })!.command).toBe("/bin/sh");
  });

  it.runIf(existsSync("/bin/bash") && existsSync("/proc/self/fd"))("closes inherited descriptors before it execs, so the old mount can be unmounted", () => {
    const dir = mkdtempSync(join(tmpdir(), "relaunch-test-"));
    try {
      const out = join(dir, "out.txt");
      const target = join(dir, "app.sh");
      writeFileSync(target, `#!/bin/sh\ncd /proc/self/fd && ls > "${out}"\n`);
      chmodSync(target, 0o755);
      // Hold the file open as fd 30 (multi-digit, inherited, as Chromium's files are).
      execFileSync("/bin/bash", ["-c", `exec 30<"${target}"; exec /bin/bash -c "$0" "$@"`, RELAUNCH_SCRIPT, "mads-relaunch", "2147483646", target]);
      const seen = readFileSync(out, "utf8").split(/\s+/).filter(Boolean);
      expect(seen).not.toContain("30");
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe("RELAUNCH_SCRIPT (real /bin/sh)", () => {
  it("waits for the old pid to exit, then execs the target with its arguments", async () => {
    const dir = mkdtempSync(join(tmpdir(), "relaunch-test-"));
    try {
      const out = join(dir, "out.txt");
      const target = join(dir, "app.sh");
      writeFileSync(target, `#!/bin/sh\necho "$@" > "${out}"\n`);
      chmodSync(target, 0o755);
      // A process that lives ~0.6 s stands in for the old app.
      const old = spawn("sleep", ["0.6"], { stdio: "ignore" });
      const started = Date.now();
      await new Promise<void>((resolve, reject) => {
        const sh = spawn("/bin/sh", ["-c", RELAUNCH_SCRIPT, "mads-relaunch", String(old.pid), target, "--a", "b c"], { stdio: "ignore" });
        sh.on("error", reject);
        sh.on("exit", () => resolve());
      });
      expect(readFileSync(out, "utf8").trim()).toBe("--a b c");
      expect(Date.now() - started).toBeGreaterThanOrEqual(300);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  it("starts at once when the old pid is already gone", () => {
    const dir = mkdtempSync(join(tmpdir(), "relaunch-test-"));
    try {
      const out = join(dir, "out.txt");
      const target = join(dir, "app.sh");
      writeFileSync(target, `#!/bin/sh\necho ok > "${out}"\n`);
      chmodSync(target, 0o755);
      execFileSync("/bin/sh", ["-c", RELAUNCH_SCRIPT, "mads-relaunch", "2147483646", target]);
      expect(readFileSync(out, "utf8").trim()).toBe("ok");
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
