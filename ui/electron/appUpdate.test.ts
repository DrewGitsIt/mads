import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { chmodSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, statSync, symlinkSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import {
  appEnvVars,
  appInfoDto,
  appleScriptEscape,
  classifyPkexecExit,
  DEB_HELPER_PATH,
  DEB_SCRIPT,
  debInstallCommand,
  detectApp,
  helperTrusted,
  installAppImage,
  installDeb,
  installMac,
  installStagedApp,
  listStagedApps,
  MAC_SWAP_SCRIPT,
  normalizeVersion,
  pickPreviousDeb,
  pickStaged,
  planMacSwap,
  sameVersion,
  shellQuote,
  type AppIdentity,
  type MacInstallDeps,
  type RunProcess,
  type StagedApp,
} from "./appUpdate";
import { SHELL_API } from "./shellApi";

const sha = (b: string | Buffer) => createHash("sha256").update(b).digest("hex");
const tmp = () => mkdtempSync(join(tmpdir(), "mads-appupdate-"));

describe("detectApp", () => {
  const base = { packaged: true, env: {}, execPath: "/tmp/.mount_x/mads", version: "0.1.0" };
  it("tells the install kinds apart", () => {
    expect(detectApp({ ...base, platform: "linux", env: { APPIMAGE: "/home/u/mads.AppImage" } })).toEqual({
      kind: "appimage",
      version: "0.1.0",
      shellApi: SHELL_API,
      path: "/home/u/mads.AppImage",
    });
    expect(detectApp({ ...base, platform: "linux", execPath: "/opt/mads/mads" }).kind).toBe("deb");
    expect(detectApp({ ...base, platform: "darwin", execPath: "/Applications/mads.app/Contents/MacOS/mads" })).toMatchObject({
      kind: "mac",
      path: "/Applications/mads.app",
    });
  });
  it("is none for dev, unknown layouts and other platforms", () => {
    expect(detectApp({ ...base, platform: "linux", packaged: false, env: { APPIMAGE: "/x" } }).kind).toBe("none");
    expect(detectApp({ ...base, platform: "linux" }).kind).toBe("none"); // unpacked tarball, not /opt/mads
    expect(detectApp({ ...base, platform: "darwin", execPath: "/usr/local/bin/electron" }).kind).toBe("none");
    expect(detectApp({ ...base, platform: "win32" }).kind).toBe("none");
  });
  it("hands mads up its identity as MADS_* variables", () => {
    const app: AppIdentity = { kind: "appimage", version: "0.1.0-rc.3", shellApi: 1, path: "/x/mads.AppImage" };
    expect(appEnvVars(app)).toEqual({ MADS_APP_KIND: "appimage", MADS_APP_VERSION: "0.1.0-rc.3", MADS_SHELL_API: "1", MADS_APP_PATH: "/x/mads.AppImage" });
    expect(appEnvVars({ ...app, kind: "deb", path: "" })).not.toHaveProperty("MADS_APP_PATH");
    expect(appInfoDto(app)).toEqual({ kind: "appimage", version: "0.1.0-rc.3", shellApi: 1, canInstall: true });
    expect(appInfoDto({ ...app, kind: "none" }).canInstall).toBe(false);
  });
});

describe("versions", () => {
  it("treats the manifest's, electron's and dpkg's spellings as one", () => {
    expect(normalizeVersion("v0.1.0-rc.3")).toBe("0.1.0-rc.3");
    expect(sameVersion("0.1.0~rc.3", "v0.1.0-rc.3")).toBe(true);
    expect(sameVersion("0.1.0", "0.1.1")).toBe(false);
    expect(sameVersion("", "")).toBe(false);
  });
});

function stage(home: string, version: string, kind: string, body: string, name = `mads-app_${version}_linux_amd64.AppImage`): StagedApp {
  const dir = join(home, "staged", "app", version);
  mkdirSync(dir, { recursive: true });
  writeFileSync(join(dir, name), body);
  const s = { version, kind, name, sha256: sha(body), size: Buffer.byteLength(body) };
  writeFileSync(join(dir, "app.json"), JSON.stringify(s));
  return { ...s, dir, path: join(dir, name) };
}

describe("staged packages", () => {
  it("lists intact ones and skips damaged ones", async () => {
    const home = tmp();
    const ok = stage(home, "v1.1.0", "appimage", "new");
    const bad = stage(home, "v1.2.0", "appimage", "newer");
    writeFileSync(bad.path, "truncated!"); // wrong size
    mkdirSync(join(home, "staged", "app", "v1.3.0")); // no sidecar
    const evil = stage(home, "v1.4.0", "appimage", "x");
    writeFileSync(join(evil.dir, "app.json"), JSON.stringify({ ...evil, name: "../escape", dir: undefined, path: undefined }));
    expect((await listStagedApps(home)).map((s) => s.version)).toEqual([ok.version]);
    expect(await listStagedApps(join(home, "none"))).toEqual([]);
  });
  it("finds the running version's own .deb for a watchdog reinstall, and nothing else", () => {
    const mk = (version: string, kind: string): StagedApp => ({ version, kind, name: "n", sha256: "", size: 0, dir: "", path: "" });
    const all = [mk("v0.1.0", "appimage"), mk("v0.1.0", "deb"), mk("v0.2.0", "deb")];
    expect(pickPreviousDeb(all, "0.1.0")?.kind).toBe("deb");
    expect(pickPreviousDeb(all, "0.1.0")?.version).toBe("v0.1.0");
    expect(pickPreviousDeb(all, "0.3.0")).toBeNull();
    expect(pickPreviousDeb([], "0.1.0")).toBeNull();
  });
  it("picks the newest package of this kind that is newer than the running app", () => {
    const mk = (version: string, kind: string): StagedApp => ({ version, kind, name: "n", sha256: "", size: 0, dir: "", path: "" });
    const all = [mk("v1.1.0", "appimage"), mk("v1.2.0", "appimage"), mk("v1.3.0", "deb"), mk("v0.9.0", "appimage")];
    expect(pickStaged(all, "appimage", "1.0.0")?.version).toBe("v1.2.0");
    expect(pickStaged(all, "deb", "1.0.0")?.version).toBe("v1.3.0");
    expect(pickStaged(all, "appimage", "1.2.0")).toBeNull(); // already there: never a downgrade or reinstall
    expect(pickStaged(all, "mac", "1.0.0")).toBeNull();
    expect(pickStaged(all, "appimage", "0.1.0-rc.2")?.version).toBe("v1.2.0");
  });
});

describe("installAppImage", () => {
  function setup() {
    const home = tmp();
    const dir = join(tmp(), "apps");
    mkdirSync(dir);
    const dest = join(dir, "mads.AppImage");
    writeFileSync(dest, "OLD");
    chmodSync(dest, 0o755);
    const staged = stage(home, "v1.1.0", "appimage", "NEW appimage bytes");
    return { home, dir, dest, staged };
  }

  it("swaps the file atomically, keeps one .previous, leaves nothing else", async () => {
    const { dir, dest, staged } = setup();
    const out = await installAppImage({ src: staged.path, sha256: staged.sha256, dest });
    expect(out.ok).toBe(true);
    expect(readFileSync(dest, "utf8")).toBe("NEW appimage bytes");
    expect(statSync(dest).mode & 0o777).toBe(0o755);
    expect(readFileSync(`${dest}.previous`, "utf8")).toBe("OLD");
    expect(readdirSync(dir).sort()).toEqual(["mads.AppImage", "mads.AppImage.previous"]);
    expect(sha(readFileSync(dest))).toBe(staged.sha256);
  });

  it("keeps only one previous copy across two updates", async () => {
    const { home, dir, dest, staged } = setup();
    await installAppImage({ src: staged.path, sha256: staged.sha256, dest });
    const second = stage(home, "v1.2.0", "appimage", "NEWER");
    await installAppImage({ src: second.path, sha256: second.sha256, dest });
    expect(readFileSync(dest, "utf8")).toBe("NEWER");
    expect(readFileSync(`${dest}.previous`, "utf8")).toBe("NEW appimage bytes");
    expect(readdirSync(dir)).toHaveLength(2);
  });

  it("the running file is not touched in place: its old inode survives the swap", async () => {
    const { dest, staged } = setup();
    const before = statSync(dest).ino;
    await installAppImage({ src: staged.path, sha256: staged.sha256, dest });
    expect(statSync(dest).ino).not.toBe(before);
    expect(statSync(`${dest}.previous`).ino).toBe(before);
  });

  it("refuses a staged file that doesn't match the manifest's hash, and changes nothing", async () => {
    const { dir, dest, staged } = setup();
    writeFileSync(staged.path, "TAMPERED bytes!!!");
    const out = await installAppImage({ src: staged.path, sha256: staged.sha256, dest });
    expect(out).toMatchObject({ ok: false, reason: "damaged" });
    expect(readFileSync(dest, "utf8")).toBe("OLD");
    expect(readdirSync(dir)).toEqual(["mads.AppImage"]);
  });

  it("follows a symlinked APPIMAGE to the real file", async () => {
    const { dir, dest, staged } = setup();
    const link = join(dir, "link.AppImage");
    symlinkSync(dest, link);
    const out = await installAppImage({ src: staged.path, sha256: staged.sha256, dest: link });
    expect(out.ok).toBe(true);
    expect(readFileSync(dest, "utf8")).toBe("NEW appimage bytes");
    expect(statSync(link).isFile()).toBe(true);
  });

  it.skipIf(process.getuid?.() === 0)("says so when it can't write next to the app", async () => {
    const { dir, dest, staged } = setup();
    chmodSync(dir, 0o555);
    try {
      expect(await installAppImage({ src: staged.path, sha256: staged.sha256, dest })).toMatchObject({ ok: false, reason: "not_writable" });
    } finally {
      chmodSync(dir, 0o755);
    }
    expect(readFileSync(dest, "utf8")).toBe("OLD");
  });

  it("fails when the app file is gone", async () => {
    const { dir, staged } = setup();
    expect(await installAppImage({ src: staged.path, sha256: staged.sha256, dest: join(dir, "missing") })).toMatchObject({ ok: false, reason: "failed" });
  });
});

describe("deb", () => {
  const staged: StagedApp = { version: "v1.1.0", kind: "deb", name: "mads.deb", sha256: sha("deb"), size: 3, dir: "/s", path: "/s/mads.deb" };

  it("builds pkexec with the package and hash as arguments, never in the script text", () => {
    const c = debInstallCommand("/home/u/it's a dir/mads.deb", staged.sha256);
    expect(c.file).toBe("pkexec");
    expect(c.args.slice(0, 2)).toEqual(["/bin/sh", "-c"]);
    expect(c.args[2]).toBe(DEB_SCRIPT);
    expect(c.args.slice(3)).toEqual(["sh", "/home/u/it's a dir/mads.deb", staged.sha256]);
    expect(DEB_SCRIPT).not.toContain("it's");
    expect(DEB_SCRIPT).toContain("apt-get install -y");
  });

  it("the root script copies, verifies as root, then hands apt a root-owned file (run here with stubs)", () => {
    const work = tmp();
    const bin = join(work, "bin");
    mkdirSync(bin);
    const log = join(work, "apt.log");
    writeFileSync(join(bin, "apt-get"), `#!/bin/sh\necho "$@" > ${log}\ncat "$4" >> ${log}\n`, { mode: 0o755 });
    const pkg = join(work, "a pkg's name.deb");
    writeFileSync(pkg, "deb");
    const env = { ...process.env, PATH: `${bin}:${process.env.PATH}` };
    execFileSync("/bin/sh", ["-c", DEB_SCRIPT, "sh", pkg, sha("deb")], { env });
    const seen = readFileSync(log, "utf8");
    expect(seen).toMatch(/^install -y --no-install-recommends \/.*\/mads\.deb\ndeb$/m);
    // A package that changed after the check is refused before apt runs.
    writeFileSync(log, "");
    expect(() => execFileSync("/bin/sh", ["-c", DEB_SCRIPT, "sh", pkg, sha("other")], { env, stdio: "ignore" })).toThrow();
    expect(readFileSync(log, "utf8")).toBe("");
  });

  it("runs the named helper when it is trusted, with the package and hash as its only arguments", () => {
    const c = debInstallCommand("/home/u/it's a dir/mads.deb", staged.sha256, true);
    expect(c).toEqual({ file: "pkexec", args: [DEB_HELPER_PATH, "/home/u/it's a dir/mads.deb", staged.sha256] });
    expect(DEB_HELPER_PATH).toBe("/usr/lib/mads/install-update");
  });

  it("installDeb picks the helper form only when helperTrusted says so", async () => {
    const seen: string[][] = [];
    const rec: RunProcess = async (_f, args) => (seen.push(args), { code: 0, stderr: "" });
    const v = async () => "1.1.0";
    await installDeb(staged, { run: rec, installedVersion: v, helperTrusted: () => true });
    await installDeb(staged, { run: rec, installedVersion: v, helperTrusted: () => false });
    await installDeb(staged, { run: rec, installedVersion: v });
    expect(seen[0]).toEqual([DEB_HELPER_PATH, staged.path, staged.sha256]);
    expect(seen[1].slice(0, 2)).toEqual(["/bin/sh", "-c"]);
    expect(seen[2].slice(0, 2)).toEqual(["/bin/sh", "-c"]);
  });

  it("trusts the helper only as a regular, root-owned file nobody else can write", () => {
    const st = (o: { file?: boolean; uid?: number; mode?: number }) => () => ({ isFile: () => o.file ?? true, uid: o.uid ?? 0, mode: o.mode ?? 0o100755 });
    expect(helperTrusted("/h", st({}))).toBe(true);
    expect(helperTrusted("/h", st({ mode: 0o100700 }))).toBe(true);
    expect(helperTrusted("/h", () => null)).toBe(false); // missing
    expect(helperTrusted("/h", st({ file: false }))).toBe(false);
    expect(helperTrusted("/h", st({ uid: 1000 }))).toBe(false);
    expect(helperTrusted("/h", st({ mode: 0o100775 }))).toBe(false); // group-writable
    expect(helperTrusted("/h", st({ mode: 0o100757 }))).toBe(false); // world-writable
    expect(helperTrusted("/definitely/not/here")).toBe(false);
  });

  describe("the shipped helper script (run here with stubs, as a normal user)", () => {
    const helper = join(__dirname, "..", "packaging", "deb", "mads-install-update");
    const setup = (pkgName: string) => {
      const work = tmp();
      const bin = join(work, "bin");
      mkdirSync(bin);
      const log = join(work, "apt.log");
      writeFileSync(join(bin, "apt-get"), `#!/bin/sh\necho "$@" > ${log}\n`, { mode: 0o755 });
      writeFileSync(join(bin, "dpkg-deb"), `#!/bin/sh\necho ${pkgName}\n`, { mode: 0o755 });
      const pkg = join(work, "a pkg's name.deb");
      writeFileSync(pkg, "deb");
      return { work, bin, log, pkg };
    };
    // The helper pins PATH, so the stubs are reached through a copy that
    // keeps the stub directory first.
    const runHelper = (t: { bin: string; work: string }, args: string[]) => {
      const copy = join(t.work, "helper");
      writeFileSync(copy, readFileSync(helper, "utf8").replace(/^PATH=.*$/m, `PATH=${t.bin}:/usr/bin:/bin`), { mode: 0o755 });
      return execFileSync("/bin/sh", [copy, ...args], { stdio: "pipe" });
    };

    it("installs a hash-checked package named mads", () => {
      const t = setup("mads");
      runHelper(t, [t.pkg, sha("deb")]);
      expect(readFileSync(t.log, "utf8")).toMatch(/^install -y --allow-downgrades --no-install-recommends \/.*\/mads\.deb$/m);
    });

    it("refuses a package that is not mads, a wrong hash and bad arguments before apt runs", () => {
      const t = setup("openssh-server");
      const bad: string[][] = [
        [t.pkg, sha("deb")], // wrong Package
        [],
        [t.pkg],
        [t.pkg, sha("deb"), "extra"],
        [t.pkg, "abc"], // short hash
        [t.pkg, "z".repeat(64)], // not hex
        ["relative.deb", sha("deb")],
        [join(t.work, "missing.deb"), sha("deb")],
        [t.work, sha("deb")], // a directory
      ];
      for (const a of bad) expect(() => runHelper(t, a), a.join(" ")).toThrow();
      const ok = setup("mads");
      expect(() => runHelper(ok, [ok.pkg, sha("other")])).toThrow(); // wrong hash
      symlinkSync(ok.pkg, join(ok.work, "link.deb"));
      expect(() => runHelper(ok, [join(ok.work, "link.deb"), sha("deb")])).toThrow();
      expect(existsSync(t.log) || existsSync(ok.log)).toBe(false);
    });
  });

  const run = (code: number | null, extra: { spawnError?: NodeJS.ErrnoException; stderr?: string } = {}): RunProcess => async () => ({ code, stderr: extra.stderr ?? "", spawnError: extra.spawnError });

  it("judges by the installed version, not the exit code", async () => {
    expect(await installDeb(staged, { run: run(1), installedVersion: async () => "1.1.0" })).toEqual({ ok: true, version: "v1.1.0" });
    expect(await installDeb(staged, { run: run(0), installedVersion: async () => "1.0.0" })).toMatchObject({ ok: false, reason: "unverified" });
    expect(await installDeb(staged, { run: run(1, { stderr: "E: dependency\nE: broken" }), installedVersion: async () => "1.0.0" })).toMatchObject({
      ok: false,
      reason: "failed",
      message: expect.stringContaining("broken"),
    });
  });

  it("a prerelease installed by dpkg as 0.1.0~rc.3 is the staged v0.1.0-rc.3", async () => {
    const rc = { ...staged, version: "v0.1.0-rc.3" };
    expect(await installDeb(rc, { run: run(0), installedVersion: async () => "0.1.0~rc.3" })).toMatchObject({ ok: true });
  });

  it("names the cancelled, no-agent and no-pkexec cases", async () => {
    const old = async () => "1.0.0";
    expect(await installDeb(staged, { run: run(126), installedVersion: old })).toMatchObject({ reason: "cancelled" });
    expect(await installDeb(staged, { run: run(127), installedVersion: old })).toMatchObject({ reason: "no_agent" });
    const enoent = Object.assign(new Error("spawn pkexec ENOENT"), { code: "ENOENT" }) as NodeJS.ErrnoException;
    expect(await installDeb(staged, { run: run(null, { spawnError: enoent }), installedVersion: old })).toMatchObject({ reason: "no_helper" });
    expect(classifyPkexecExit(0)).toBe("other");
  });
});

describe("macOS", () => {
  it("quotes for sh and for AppleScript", () => {
    const nasty = `/Apps/it's "mads" $HOME \`x\` \\ app`;
    // sh gets back exactly what went in.
    expect(execFileSync("/bin/sh", ["-c", `printf %s ${shellQuote(nasty)}`]).toString()).toBe(nasty);
    expect(appleScriptEscape(`a"b\\c`)).toBe(`a\\"b\\\\c`);
  });

  it("swaps directly when the user can write, through osascript when not", () => {
    const direct = planMacSwap({ newBundle: "/t/mads.app", bundle: "/Applications/mads.app", writable: true, pid: 7 });
    expect(direct).toMatchObject({ file: "/bin/sh", asAdmin: false });
    expect(direct.args).toEqual(["-c", MAC_SWAP_SCRIPT, "sh", "/t/mads.app", "/Applications/mads.app", "/Applications/mads.app.previous", "/Applications/.mads.app.new-7"]);
    const admin = planMacSwap({ newBundle: `/t/it's/mads.app`, bundle: "/Applications/mads.app", writable: false, pid: 7 });
    expect(admin.file).toBe("osascript");
    expect(admin.asAdmin).toBe(true);
    expect(admin.args[0]).toBe("-e");
    const script = admin.args[1];
    expect(script).toMatch(/^do shell script ".*" with administrator privileges$/);
    // Undo the AppleScript layer and the sh layer reads back the argv.
    const inner = script.slice('do shell script "'.length, -'" with administrator privileges'.length).replace(/\\(["\\])/g, "$1");
    expect(inner.startsWith("'/bin/sh' '-c' ")).toBe(true);
    expect(inner).toContain(`'/t/it'\\''s/mads.app'`);
  });

  it("the swap script moves the old bundle aside and puts the new one in place (run here with cp for ditto)", () => {
    const root = tmp();
    const bundle = join(root, "Apps", "mads.app");
    const fresh = join(root, "unpacked", "mads.app");
    for (const [d, v] of [[bundle, "old"], [fresh, "new"]] as const) {
      mkdirSync(join(d, "Contents"), { recursive: true });
      writeFileSync(join(d, "Contents", "v"), v);
    }
    const script = MAC_SWAP_SCRIPT.replace("/usr/bin/ditto", "cp -R");
    const prev = `${bundle}.previous`;
    execFileSync("/bin/sh", ["-c", script, "sh", fresh, bundle, prev, join(root, "Apps", ".new")]);
    expect(readFileSync(join(bundle, "Contents", "v"), "utf8")).toBe("new");
    expect(readFileSync(join(prev, "Contents", "v"), "utf8")).toBe("old");
    expect(existsSync(join(root, "Apps", ".new"))).toBe(false);
  });

  function macDeps(over: Partial<MacInstallDeps> & { versions: string[]; calls?: string[][] }): MacInstallDeps {
    const versions = [...over.versions];
    return {
      run: async (file, args) => {
        over.calls?.push([file, ...args]);
        return { code: 0, stderr: "" };
      },
      bundleVersion: async () => versions.shift() ?? "",
      writable: async () => true,
      mkTemp: async () => tmp(),
      ...over,
    };
  }

  it("judges by the new bundle's CFBundleShortVersionString", async () => {
    const home = tmp();
    const staged = stage(home, "v1.1.0", "mac", "zip", "mads-app_v1.1.0_darwin_arm64.zip");
    const calls: string[][] = [];
    // unpacked says 1.1.0, then the installed bundle after the swap says 1.1.0
    expect(await installMac(staged, "/Applications/mads.app", macDeps({ versions: ["1.1.0", "1.1.0"], calls }))).toEqual({ ok: true, version: "v1.1.0" });
    expect(calls[0][0]).toBe("/usr/bin/ditto");
    expect(calls[1][1]).toBe("-c"); // the direct sh swap
    // The swap "succeeded" but the bundle is still the old version.
    expect(await installMac(staged, "/Applications/mads.app", macDeps({ versions: ["1.1.0", "1.0.0"] }))).toMatchObject({ ok: false, reason: "failed" });
    // The zip held another version than the manifest said.
    expect(await installMac(staged, "/Applications/mads.app", macDeps({ versions: ["0.9.0"] }))).toMatchObject({ ok: false, reason: "damaged" });
    // Not writable: osascript.
    const adminCalls: string[][] = [];
    await installMac(staged, "/Applications/mads.app", macDeps({ versions: ["1.1.0", "1.1.0"], calls: adminCalls, writable: async () => false }));
    expect(adminCalls[1][0]).toBe("osascript");
    // Dismissing the dialog.
    expect(
      await installMac(
        staged,
        "/Applications/mads.app",
        macDeps({ versions: ["1.1.0", "1.0.0"], writable: async () => false, run: async (f) => (f === "osascript" ? { code: 1, stderr: "execution error: User canceled. (-128)" } : { code: 0, stderr: "" }) }),
      ),
    ).toMatchObject({ ok: false, reason: "cancelled" });
  });

  it("refuses a zip that doesn't match its hash before unpacking anything", async () => {
    const home = tmp();
    const staged = stage(home, "v1.1.0", "mac", "zip", "mads-app_v1.1.0_darwin_arm64.zip");
    writeFileSync(staged.path, "ZIP");
    const calls: string[][] = [];
    expect(await installMac(staged, "/Applications/mads.app", macDeps({ versions: [], calls }))).toMatchObject({ reason: "damaged" });
    expect(calls).toEqual([]);
  });
});

describe("installStagedApp", () => {
  it("installs an AppImage end to end from the staged dir", async () => {
    const home = tmp();
    const dir = tmp();
    const dest = join(dir, "mads.AppImage");
    writeFileSync(dest, "OLD");
    stage(home, "v1.1.0", "appimage", "NEW");
    stage(home, "v0.5.0", "appimage", "ANCIENT");
    const app: AppIdentity = { kind: "appimage", version: "1.0.0", shellApi: 1, path: dest };
    expect(await installStagedApp(app, { home })).toEqual({ ok: true, version: "v1.1.0" });
    expect(readFileSync(dest, "utf8")).toBe("NEW");
  });
  it("says what is wrong when there is nothing to do", async () => {
    const home = tmp();
    expect(await installStagedApp({ kind: "none", version: "1", shellApi: 1, path: "" }, { home })).toMatchObject({ reason: "unsupported" });
    expect(await installStagedApp({ kind: "deb", version: "1.0.0", shellApi: 1, path: "" }, { home })).toMatchObject({ reason: "nothing_staged" });
    stage(home, "v1.1.0", "appimage", "x");
    // A deb app never installs an AppImage package.
    expect(await installStagedApp({ kind: "deb", version: "1.0.0", shellApi: 1, path: "" }, { home })).toMatchObject({ reason: "nothing_staged" });
  });
});
