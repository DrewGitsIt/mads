import { EventEmitter } from "node:events";
import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { PassThrough } from "node:stream";
import { afterEach, describe, expect, it, vi } from "vitest";
import {
  cleanChildEnv,
  compareSemver,
  decideSwitch,
  errorPageHtml,
  installBundled,
  parseReadyLine,
  parseSemver,
  parseVersionsList,
  ReadyWatcher,
  readBundledVersion,
  ServicesError,
  startUp,
  stopUp,
  type Exec,
  type ListedVersion,
  type Spawn,
} from "./services";

const bundled = { version: "v0.2.0", dirty: false };
function cur(version: string, dirty = false, extra: Partial<ListedVersion> = {}): ListedVersion {
  return { name: version, current: true, info: { version, dirty }, ...extra };
}

describe("semver", () => {
  it("parses releases and rejects dev names", () => {
    expect(parseSemver("v1.2.3")).toEqual({ core: [1, 2, 3], pre: [] });
    expect(parseSemver("0.1.0-rc.1")?.pre).toEqual(["rc", "1"]);
    expect(parseSemver("dev-abc")).toBeNull();
    expect(parseSemver("unstamped")).toBeNull();
    expect(parseSemver("v1.2")).toBeNull();
  });
  it("orders by precedence", () => {
    const order = ["v0.1.0-rc.1", "v0.1.0-rc.2", "v0.1.0-rc.10", "v0.1.0", "v0.1.1", "v0.2.0", "v1.0.0"];
    for (let i = 0; i < order.length - 1; i++) {
      expect(compareSemver(order[i], order[i + 1])).toBeLessThan(0);
      expect(compareSemver(order[i + 1], order[i])).toBeGreaterThan(0);
    }
    expect(compareSemver("v1.0.0", "1.0.0")).toBe(0);
    expect(compareSemver("v1.0.0-alpha", "v1.0.0-alpha.1")).toBeLessThan(0);
    expect(compareSemver("v1.0.0-1", "v1.0.0-a")).toBeLessThan(0);
  });
});

describe("decideSwitch", () => {
  const cases: [string, ListedVersion[], boolean][] = [
    ["nothing installed", [], true],
    ["installed but no current", [{ name: "v0.1.0", current: false, info: { version: "v0.1.0", dirty: false } }], true],
    ["older clean release", [cur("v0.1.0")], true],
    ["older release, prerelease of the same core", [cur("v0.2.0-rc.1")], true],
    ["same version", [cur("v0.2.0")], false],
    ["newer clean release", [cur("v0.3.0")], false],
    ["dirty current", [cur("v0.1.0-3-gabc1234", true)], false],
    ["dev-named current", [cur("dev-gabc1234")], false],
    ["clean dev build past an older tag", [cur("v0.1.0-5-gabc1234")], false],
    ["clean dev build before any tag", [cur("v0.0.0-1457-g58274514")], false],
    ["unreadable current", [cur("", false, { error: "no VERSION.json" })], false],
  ];
  for (const [name, versions, want] of cases) {
    it(name, () => expect(decideSwitch(bundled, versions).switchToBundled).toBe(want));
  }
  it("never switches to a dirty or unstamped bundle over an existing current", () => {
    expect(decideSwitch({ version: "v0.2.0-1-gabc", dirty: true }, [cur("v0.1.0")]).switchToBundled).toBe(false);
    expect(decideSwitch({ version: "unstamped", dirty: false }, [cur("v0.1.0")]).switchToBundled).toBe(false);
    expect(decideSwitch({ version: "v0.2.0-3-gabc1234", dirty: false }, [cur("v0.1.0")]).switchToBundled).toBe(false);
  });
  it("says why", () => {
    expect(decideSwitch(bundled, [cur("v0.1.0-3-gabc", true)]).why).toMatch(/active work/);
  });
});

describe("parseVersionsList", () => {
  it("reads the Go output shape", () => {
    const out = JSON.stringify([{ name: "v0.1.0", info: { version: "v0.1.0", dirty: false, services: {} }, current: true, previous: false, in_use: false }]);
    expect(parseVersionsList(out)).toEqual([{ name: "v0.1.0", current: true, info: { version: "v0.1.0", dirty: false }, error: undefined }]);
    expect(parseVersionsList("[]")).toEqual([]);
  });
  it("refuses anything else", () => {
    expect(() => parseVersionsList("no versions installed")).toThrow(ServicesError);
    expect(() => parseVersionsList("{}")).toThrow(ServicesError);
  });
});

describe("readBundledVersion / installBundled", () => {
  function servicesDir(json: string): string {
    const d = mkdtempSync(join(tmpdir(), "mads-services-test-"));
    writeFileSync(join(d, "VERSION.json"), json);
    return d;
  }
  it("reads VERSION.json", () => {
    expect(readBundledVersion(servicesDir('{"version":"v0.2.0","dirty":false}'))).toEqual(bundled);
    expect(() => readBundledVersion(servicesDir("{}"))).toThrow(/no version/);
    expect(() => readBundledVersion(servicesDir("nope"))).toThrow(ServicesError);
  });
  it("installs with --switch only when due", async () => {
    const dir = servicesDir('{"version":"v0.2.0","dirty":false}');
    for (const [list, wantSwitch] of [[[cur("v0.1.0")], true], [[cur("v0.2.0")], false], [[], true]] as const) {
      const calls: string[][] = [];
      const exec: Exec = async (_f, args) => {
        calls.push(args);
        return { stdout: args[1] === "list" ? JSON.stringify(list) : "", stderr: "" };
      };
      await installBundled(dir, {}, exec);
      expect(calls[0]).toEqual(["versions", "list", "--json"]);
      expect(calls[1]).toEqual(["versions", "install", dir, ...(wantSwitch ? ["--switch"] : [])]);
    }
  });
});

describe("ready line", () => {
  it("parses only the exact line", () => {
    expect(parseReadyLine("mads up: ready http://localhost:17373")).toBe("http://localhost:17373");
    expect(parseReadyLine("mads up: ready http://127.0.0.1:9/")).toBe("http://127.0.0.1:9");
    expect(parseReadyLine("mads up: starting")).toBeUndefined();
    expect(parseReadyLine("mads up: ready file:///etc/passwd")).toBeUndefined();
    expect(parseReadyLine("x mads up: ready http://a")).toBeUndefined();
  });
  it("finds it across chunk boundaries", () => {
    const w = new ReadyWatcher();
    expect(w.feed("noise\nmads up: rea")).toBeUndefined();
    expect(w.feed("dy http://localhost:1")).toBeUndefined();
    expect(w.feed("7373\n")).toBe("http://localhost:17373");
  });
});

class FakeChild extends EventEmitter {
  stdin = new PassThrough();
  stdout = new PassThrough();
  stderr = new PassThrough();
  exitCode: number | null = null;
  signalCode: NodeJS.Signals | null = null;
  kill = vi.fn((sig?: NodeJS.Signals) => {
    this.finish(null, sig ?? "SIGTERM");
    return true;
  });
  finish(code: number | null, sig: NodeJS.Signals | null = null) {
    this.exitCode = code;
    this.signalCode = sig;
    this.emit("exit", code, sig);
  }
}
const spawnOf = (c: FakeChild): Spawn => (() => c as never);

describe("startUp", () => {
  afterEach(() => vi.useRealTimers());

  it("runs current/bin/mads up and resolves on the ready line", async () => {
    const c = new FakeChild();
    const seen: string[][] = [];
    const p = startUp("/h", { MADS_HOME: "/h" }, { spawnFn: ((f: string, a: string[]) => (seen.push([f, ...a]), c)) as never });
    c.stdout.write("mads up: ready http://localhost:17373\n");
    const up = await p;
    expect(up.url).toBe("http://localhost:17373");
    expect(seen[0]).toEqual(["/h/current/bin/mads", "up", "--exit-on-stdin-close"]);
    expect(c.stdin.writableEnded).toBe(false); // stays open: that is the app's heartbeat
  });

  it("fails with the stderr when it exits first", async () => {
    const c = new FakeChild();
    const p = startUp("/h", {}, { spawnFn: spawnOf(c) });
    c.stderr.write("a different version is already running\n");
    await new Promise((r) => setImmediate(r));
    c.finish(1);
    await expect(p).rejects.toThrow(/exited \(code 1\).*different version is already running/s);
  });

  it("times out, and stops the child", async () => {
    vi.useFakeTimers();
    const c = new FakeChild();
    const p = startUp("/h", {}, { spawnFn: spawnOf(c), timeoutMs: 60_000 });
    const assertion = expect(p).rejects.toThrow(/did not report ready within 60s/);
    await vi.advanceTimersByTimeAsync(60_000);
    await assertion;
    expect(c.kill).toHaveBeenCalledWith("SIGTERM");
  });

  it("reports a missing binary", async () => {
    const c = new FakeChild();
    const p = startUp("/h", {}, { spawnFn: spawnOf(c) });
    c.emit("error", new Error("spawn ENOENT"));
    await expect(p).rejects.toThrow(/can't run \/h\/current\/bin\/mads/);
  });
});

describe("stopUp", () => {
  afterEach(() => vi.useRealTimers());

  it("closes stdin and returns when the child exits", async () => {
    const c = new FakeChild();
    const p = stopUp(c as never, 5000, 2000);
    expect(c.stdin.writableEnded).toBe(true);
    c.finish(0);
    await p;
    expect(c.kill).not.toHaveBeenCalled();
  });

  it("SIGTERMs after the grace period, then gives up", async () => {
    vi.useFakeTimers();
    const c = new FakeChild();
    c.kill.mockImplementation(() => true); // ignores the signal
    const p = stopUp(c as never, 5000, 2000);
    await vi.advanceTimersByTimeAsync(4999);
    expect(c.kill).not.toHaveBeenCalled();
    await vi.advanceTimersByTimeAsync(1);
    expect(c.kill).toHaveBeenCalledWith("SIGTERM");
    await vi.advanceTimersByTimeAsync(2000);
    await p;
  });

  it("does nothing for a child that already exited", async () => {
    const c = new FakeChild();
    c.finish(0);
    await stopUp(c as never);
  });
});

describe("errorPageHtml", () => {
  it("names the reason and the log dir, escaped", () => {
    const html = errorPageHtml("bad <b>&", "/h/logs");
    expect(html).toContain("/h/logs");
    expect(html).toContain("bad &#60;b&#62;&#38;");
    expect(html).not.toContain("<b>");
  });
});

describe("cleanChildEnv", () => {
  const res = "/tmp/.mount_madsAbC/resources";
  it("drops the AppImage and Electron variables and the app's path entries", () => {
    const env = {
      APPDIR: "/tmp/.mount_madsAbC",
      APPIMAGE: "/home/u/mads.AppImage",
      ARGV0: "mads",
      OWD: "/home/u",
      ELECTRON_RUN_AS_NODE: "1",
      ELECTRON_NO_ATTACH_CONSOLE: "1",
      CHROME_DESKTOP: "mads.desktop",
      GDK_BACKEND: "x11",
      PATH: "/tmp/.mount_madsAbC:/tmp/.mount_madsAbC/usr/sbin:/usr/bin:/home/u/bin",
      LD_LIBRARY_PATH: "/tmp/.mount_madsAbC/usr/lib:/opt/cuda/lib",
      LD_PRELOAD: "/tmp/.mount_madsAbC/libx.so",
      XDG_DATA_DIRS: "/tmp/.mount_madsAbC/usr/share/:/usr/share/gnome:/usr/share",
      GSETTINGS_SCHEMA_DIR: "/tmp/.mount_madsAbC/usr/share/glib-2.0/schemas",
      HOME: "/home/u",
      MADS_HOME: "/home/u/.mads",
      MADS_ROUTER_ADDR: "localhost:1",
    };
    expect(cleanChildEnv(env, res)).toEqual({
      PATH: "/usr/bin:/home/u/bin",
      LD_LIBRARY_PATH: "/opt/cuda/lib",
      XDG_DATA_DIRS: "/usr/share/gnome:/usr/share",
      HOME: "/home/u",
      MADS_HOME: "/home/u/.mads",
      MADS_ROUTER_ADDR: "localhost:1",
    });
  });
  it("removes a list variable that ends up empty, and treats resourcesPath like APPDIR (the deb)", () => {
    const out = cleanChildEnv({ LD_LIBRARY_PATH: "/opt/mads/resources/lib", PATH: "/opt/mads/resources/bin:/usr/bin" }, "/opt/mads/resources");
    expect(out).toEqual({ PATH: "/usr/bin" });
  });
  it("does not match a sibling directory with the same prefix, and leaves the input alone", () => {
    const env = { PATH: "/tmp/.mount_madsAbC2/bin:/usr/bin", APPDIR: "/tmp/.mount_madsAbC" };
    expect(cleanChildEnv(env, res).PATH).toBe("/tmp/.mount_madsAbC2/bin:/usr/bin");
    expect(env.APPDIR).toBe("/tmp/.mount_madsAbC");
  });
});
