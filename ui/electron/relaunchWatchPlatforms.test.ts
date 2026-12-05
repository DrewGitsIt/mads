import { spawn } from "node:child_process";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { normalizeVersion } from "./appUpdate";
import {
  DEB_RELAUNCH_WATCH_SCRIPT,
  decideFailureNotice,
  MAC_RELAUNCH_WATCH_SCRIPT,
  parseUpdateFailure,
  planWatchedDebRelaunch,
  planWatchedMacRelaunch,
} from "./relaunchWatchPlatforms";

const common = {
  pid: 4242,
  argv: ["--remote-debugging-port=9222"],
  env: { PATH: "/usr/bin", APPDIR: "/tmp/.mount_x", HOME: "/h" } as NodeJS.ProcessEnv,
  resourcesPath: "/tmp/.mount_x/resources",
  shell: "/bin/bash",
  readyFile: "/h/.mads/run/shell-ready.json",
  expectVersion: "0.2.0",
  logFile: "/h/.mads/logs/relaunch.log",
  timeoutSecs: 30,
  markerFile: "/h/.mads/run/app-update-failed.json",
};

describe("planWatchedDebRelaunch", () => {
  it("passes the ready file, the marker, the previous package and the helper, then the app with its flags", () => {
    const prev = { path: "/h/.mads/staged/app/0.1.0/mads.deb", sha256: "a".repeat(64), version: "0.1.0" };
    const p = planWatchedDebRelaunch({ ...common, execPath: "/opt/mads/mads", previous: prev, helperPath: "/usr/lib/mads/install-update" })!;
    expect(p.args.slice(0, 3)).toEqual(["-c", DEB_RELAUNCH_WATCH_SCRIPT, "mads-relaunch"]);
    expect(p.args.slice(3)).toEqual([
      "4242",
      common.readyFile,
      "0.2.0",
      common.logFile,
      "30",
      common.markerFile,
      prev.path,
      prev.sha256,
      "0.1.0",
      "/usr/lib/mads/install-update",
      "/opt/mads/mads",
      "--remote-debugging-port=9222",
    ]);
    expect(p.env).toEqual({ PATH: "/usr/bin", HOME: "/h" });
  });

  it("leaves the previous package's slots empty when there is none, and needs an executable", () => {
    const p = planWatchedDebRelaunch({ ...common, execPath: "/opt/mads/mads", previous: null, helperPath: "/h" })!;
    expect(p.args.slice(9, 12)).toEqual(["", "", ""]);
    expect(planWatchedDebRelaunch({ ...common, execPath: "", helperPath: "/h" })).toBeNull();
  });
});

describe("planWatchedMacRelaunch", () => {
  it("starts the bundle with open -n and the flags after --args", () => {
    const p = planWatchedMacRelaunch({ ...common, bundle: "/Applications/mads.app" })!;
    expect(p.args.slice(3)).toEqual([
      "4242",
      common.readyFile,
      "0.2.0",
      common.logFile,
      "30",
      common.markerFile,
      "/Applications/mads.app",
      "/usr/bin/open",
      "-n",
      "/Applications/mads.app",
      "--args",
      "--remote-debugging-port=9222",
    ]);
    expect(planWatchedMacRelaunch({ ...common, bundle: "", argv: [] })).toBeNull();
    expect(planWatchedMacRelaunch({ ...common, bundle: "/A/m.app", argv: [] })!.args.slice(-3)).toEqual(["/usr/bin/open", "-n", "/A/m.app"]);
  });
});

describe("decideFailureNotice", () => {
  const n = normalizeVersion;
  it("says nothing without a marker, and clears one naming the running version", () => {
    expect(decideFailureNotice(null, "0.1.0", n)).toBeNull();
    expect(decideFailureNotice({ version: "v0.2.0" }, "0.2.0", n)).toEqual({ action: "clear" });
  });
  it("tells the person when a different version's update did not come up", () => {
    const r = decideFailureNotice({ version: "0.2.0" }, "0.1.0", n);
    expect(r).toMatchObject({ action: "tell" });
    expect(r && r.action === "tell" && r.message).toContain("mads 0.2.0 didn't start");
    expect(r && r.action === "tell" && r.message).toContain("mads 0.1.0 is running");
  });
  it("parses what the helper writes, and refuses garbage", () => {
    expect(parseUpdateFailure('{"version":"0.2.0","at":"x","reason":"y"}')).toEqual({ version: "0.2.0", at: "x", reason: "y" });
    expect(parseUpdateFailure("")).toBeNull();
    expect(parseUpdateFailure('{"version":""}')).toBeNull();
  });
});

// The helpers for real, with shell scripts standing in for the apps, `open`,
// pkexec, dpkg-query, osascript and notify-send.
const haveShell = existsSync("/bin/bash") && existsSync("/usr/bin/setsid") && process.platform === "linux";

interface Rig {
  dir: string;
  bin: string;
  ready: string;
  log: string;
  marker: string;
  ran: string;
  calls: string;
}

function mkRig(): Rig {
  const dir = mkdtempSync(join(tmpdir(), "relaunch-platforms-"));
  const bin = join(dir, "bin");
  mkdirSync(bin);
  mkdirSync(join(dir, "run"));
  return { dir, bin, ready: join(dir, "run", "shell-ready.json"), log: join(dir, "logs", "relaunch.log"), marker: join(dir, "run", "app-update-failed.json"), ran: join(dir, "ran.txt"), calls: join(dir, "calls.txt") };
}

function script(path: string, body: string): void {
  writeFileSync(path, `#!/bin/sh\n${body}\n`);
  chmodSync(path, 0o755);
}

function exec(args: string[], r: Rig): Promise<number | null> {
  return new Promise((resolve, reject) => {
    const sh = spawn("/bin/bash", ["-c", ...args], { stdio: "ignore", env: { ...process.env, PATH: `${r.bin}:${process.env.PATH}` } });
    sh.on("error", reject);
    sh.on("exit", (code) => resolve(code));
  });
}

const readIf = (p: string): string => (existsSync(p) ? readFileSync(p, "utf8") : "");

describe.runIf(haveShell)("DEB_RELAUNCH_WATCH_SCRIPT (real shell)", () => {
  const OLD_PID = "2147483646";
  const HELPER = "/bin/true";
  function rigDeb(newApp: (r: Rig) => string) {
    const r = mkRig();
    const app = join(r.dir, "mads-app");
    // The app records each start; its behaviour is the test's.
    script(app, `echo "start $*" >> "${r.ran}"\n${newApp(r)}`);
    script(join(r.bin, "notify-send"), `echo "$*" >> "${r.calls}.notify"`);
    return { r, app };
  }
  const run = (r: Rig, app: string, over: { pdeb?: string; psha?: string; pver?: string; secs?: number } = {}) =>
    exec(
      ["--", DEB_RELAUNCH_WATCH_SCRIPT, "mads-relaunch", OLD_PID, r.ready, "0.2.0", r.log, String(over.secs ?? 1), r.marker, over.pdeb ?? "", over.psha ?? "", over.pver ?? "", HELPER, app, "--flag", "a b"],
      r,
    );
  const done = (r: Rig) => rmSync(r.dir, { recursive: true, force: true });

  it("an app that reports ready is left alone and leaves no marker", async () => {
    const { r, app } = rigDeb((r) => `printf '{"version":"0.2.0","pid":1}' > "${r.ready}"\nsleep 1`);
    try {
      writeFileSync(r.marker, '{"version":"0.2.0"}'); // an older failure of the same version
      expect(await run(r, app, { secs: 10 })).toBe(0);
      expect(readIf(r.log)).toContain("the new app is up");
      expect(existsSync(r.marker)).toBe(false);
      expect(readIf(r.ran).trim().split("\n")).toEqual(["start --flag a b"]);
    } finally {
      done(r);
    }
  }, 20_000);

  it("with no previous package: writes the marker, notifies, logs, and does not start anything else", async () => {
    const { r, app } = rigDeb(() => "exit 1");
    try {
      expect(await run(r, app, { secs: 5 })).toBe(1);
      const log = readIf(r.log);
      expect(log).toContain("exited before it came up");
      expect(log).toContain("no previous package to put back");
      expect(JSON.parse(readFileSync(r.marker, "utf8")).version).toBe("0.2.0");
      expect(readIf(`${r.calls}.notify`)).toContain("mads 0.2.0 did not start after updating");
      expect(readIf(r.ran).trim().split("\n")).toHaveLength(1);
    } finally {
      done(r);
    }
  }, 20_000);

  it("with the previous package kept: reinstalls it through the helper (asking again) and starts the old app", async () => {
    const { r, app } = rigDeb((r) => `if [ "$(wc -l < "${r.ran}")" -gt 1 ]; then exit 0; fi\nwhile :; do sleep 1; done`); // the second start (the old app) just returns
    try {
      const pdeb = join(r.dir, "mads_0.1.0.deb");
      writeFileSync(pdeb, "deb");
      // pkexec runs the helper (here a no-op) and "installs": dpkg then reports the old version.
      script(join(r.bin, "pkexec"), `echo "pkexec $*" >> "${r.calls}"\necho 0.1.0 > "${r.dir}/dpkg-version"`);
      script(join(r.bin, "dpkg-query"), `cat "${r.dir}/dpkg-version" 2>/dev/null || echo 0.2.0`);
      expect(await run(r, app, { secs: 1, pdeb, psha: "f".repeat(64), pver: "v0.1.0" })).toBeDefined();
      const log = readIf(r.log);
      expect(log).toContain("did not come up in 1s");
      expect(log).toContain("reinstalling the previous mads v0.1.0");
      expect(log).toContain("the previous mads v0.1.0 is back; starting it");
      expect(readIf(r.calls)).toContain(`pkexec ${HELPER} ${pdeb} ${"f".repeat(64)}`);
      expect(readIf(r.ran).trim().split("\n")).toEqual(["start --flag a b", "start --flag a b"]);
      expect(existsSync(r.marker)).toBe(true); // the old app that starts tells the person, then clears it
    } finally {
      done(r);
    }
  }, 30_000);

  it("a reinstall that did not take leaves the new app and says so", async () => {
    const { r, app } = rigDeb(() => "exit 1");
    try {
      const pdeb = join(r.dir, "mads_0.1.0.deb");
      writeFileSync(pdeb, "deb");
      script(join(r.bin, "pkexec"), `echo "pkexec $*" >> "${r.calls}"\nexit 126`); // the person dismissed the prompt
      script(join(r.bin, "dpkg-query"), "echo 0.2.0");
      expect(await run(r, app, { secs: 5, pdeb, psha: "f".repeat(64), pver: "0.1.0" })).toBe(1);
      const log = readIf(r.log);
      expect(log).toContain("could not put the previous mads back (dpkg says 0.2.0)");
      expect(readIf(`${r.calls}.notify`)).toContain("did not start");
      expect(readIf(r.ran).trim().split("\n")).toHaveLength(1);
    } finally {
      done(r);
    }
  }, 20_000);
});

describe.runIf(haveShell)("MAC_RELAUNCH_WATCH_SCRIPT (real shell)", () => {
  const OLD_PID = "2147483646";
  interface MacRig extends Rig {
    bundle: string;
    prev: string;
    open: string;
  }
  function rigMac(newApp: (r: Rig) => string): MacRig {
    const r = mkRig();
    const bundle = join(r.dir, "apps", "mads.app");
    const prev = `${bundle}.previous`;
    for (const [b, body] of [
      [bundle, newApp(r)],
      [prev, `echo "old $*" >> "${r.ran}"`],
    ] as const) {
      mkdirSync(join(b, "Contents", "MacOS"), { recursive: true });
      script(join(b, "Contents", "MacOS", "app"), body.startsWith("echo") ? body : `echo "new $*" >> "${r.ran}"\n${body}`);
    }
    // A stand-in for `open -n <bundle> --args ...`: starts the bundle's app and returns.
    const open = join(r.bin, "open");
    script(open, `shift\nb=$1; shift; [ "$1" = "--args" ] && shift\n"$b/Contents/MacOS/app" "$@" &`);
    return { ...r, bundle, prev, open };
  }
  const run = (r: MacRig, secs = 1) =>
    exec(["--", MAC_RELAUNCH_WATCH_SCRIPT, "mads-relaunch", OLD_PID, r.ready, "0.2.0", r.log, String(secs), r.marker, r.bundle, r.open, "-n", r.bundle, "--args", "--flag"], r);
  const done = (r: Rig) => rmSync(r.dir, { recursive: true, force: true });

  it("a new bundle that reports ready is left alone and the previous one stays kept", async () => {
    const r = rigMac((r) => `printf '{"version":"0.2.0","pid":1}' > "${r.ready}"`);
    try {
      expect(await run(r, 10)).toBe(0);
      expect(readIf(r.log)).toContain("the new app is up");
      expect(existsSync(r.prev)).toBe(true);
      expect(readIf(r.ran).trim()).toBe("new --flag");
    } finally {
      done(r);
    }
  }, 20_000);

  it("a bundle that never reports ready is killed, the previous one is moved back and started", async () => {
    const r = rigMac(() => "while :; do sleep 1; done");
    try {
      expect(await run(r, 1)).toBeDefined();
      const log = readIf(r.log);
      expect(log).toContain("did not come up in 1s");
      expect(log).toContain("put the previous app back");
      expect(existsSync(r.prev)).toBe(false);
      expect(existsSync(`${r.bundle}.failed`)).toBe(false);
      // the old app now lives at the bundle path; it was started with the same flag
      await new Promise((res) => setTimeout(res, 300));
      expect(readIf(r.ran).trim().split("\n")).toEqual(["new --flag", "old --flag"]);
      expect(readFileSync(join(r.bundle, "Contents", "MacOS", "app"), "utf8")).toContain('echo "old');
      expect(JSON.parse(readFileSync(r.marker, "utf8")).version).toBe("0.2.0");
    } finally {
      done(r);
    }
  }, 30_000);

  it("asks for administrator permission when the folder can't be written, and says so", async () => {
    const r = rigMac(() => "while :; do sleep 1; done");
    const apps = join(r.dir, "apps");
    try {
      // `osascript` stands in for the admin dialog: it runs the swap as the folder's owner would.
      script(
        join(r.bin, "osascript"),
        `echo "osascript" >> "${r.calls}"\nwhile [ $# -gt 3 ]; do shift; done\nchmod u+w "${apps}"\n/bin/sh -c "$1" sh "$2" "$3"`,
      );
      chmodSync(apps, 0o555);
      // As root, mv succeeds without it: nothing to prove.
      if (process.getuid?.() === 0) return;
      expect(await run(r, 1)).toBeDefined();
      expect(readIf(r.log)).toContain("with administrator permission");
      expect(readIf(r.calls)).toContain("osascript");
      expect(existsSync(r.prev)).toBe(false);
    } finally {
      chmodSync(apps, 0o755);
      done(r);
    }
  }, 30_000);

  it("with no previous bundle it says so, writes the marker and exits", async () => {
    const r = rigMac(() => "exit 1");
    try {
      rmSync(r.prev, { recursive: true });
      expect(await run(r, 1)).toBe(1);
      expect(readIf(r.log)).toContain("no previous app to put back");
      expect(existsSync(r.marker)).toBe(true);
      expect(readIf(r.ran).trim().split("\n")).toEqual(["new --flag"]);
    } finally {
      done(r);
    }
  }, 20_000);
});
