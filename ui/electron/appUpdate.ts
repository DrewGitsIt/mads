import { spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { createReadStream, constants as fsc, promises as fsp, statSync } from "node:fs";
import { basename, dirname, join } from "node:path";
import { compareSemver, parseSemver } from "./services";
import { SHELL_API } from "./shellApi";

/**
 * The app installing its own update (docs/RELEASES-DESIGN.md decisions
 * 20-22, R4b). The Update Service downloads the package that matches this
 * shell into $MADS_HOME/staged/app/<version>/ (a verified file plus an
 * app.json sidecar naming its sha256 from the signed manifest); this module
 * puts it in place, per platform. It never runs the new app, and it judges
 * every install by what is on disk afterwards, never by an exit code.
 *
 * Decisions are pure functions; the file and process work takes its
 * dependencies as parameters so the tests run against a temp dir and fakes.
 */

export type AppKind = "appimage" | "deb" | "mac" | "none";

/** What this shell is, as it tells `mads up` (MADS_APP_*) and the window. */
export interface AppIdentity {
  kind: AppKind;
  /** Electron's app.getVersion(), e.g. 0.1.0-rc.3. */
  version: string;
  shellApi: number;
  /** $APPIMAGE, or the .app bundle's path; empty for deb and none. */
  path: string;
}

/** The packaged deb installs to /opt/mads (electron-builder: /opt/<productName>). */
export const DEB_INSTALL_PREFIX = "/opt/mads/";

/**
 * Which kind of install is running. Dev runs and unpackaged apps are `none`:
 * there is nothing of ours to replace.
 */
export function detectApp(i: {
  platform: NodeJS.Platform;
  packaged: boolean;
  env: NodeJS.ProcessEnv;
  execPath: string;
  version: string;
}): AppIdentity {
  const base = { version: i.version, shellApi: SHELL_API };
  if (!i.packaged) return { ...base, kind: "none", path: "" };
  if (i.platform === "darwin") {
    // <bundle>.app/Contents/MacOS/<exe>
    const m = /^(.*\.app)\/Contents\/MacOS\//.exec(i.execPath);
    return m ? { ...base, kind: "mac", path: m[1] } : { ...base, kind: "none", path: "" };
  }
  if (i.platform === "linux") {
    if (i.env.APPIMAGE) return { ...base, kind: "appimage", path: i.env.APPIMAGE };
    if (i.execPath.startsWith(DEB_INSTALL_PREFIX)) return { ...base, kind: "deb", path: "" };
  }
  return { ...base, kind: "none", path: "" };
}

/** The MADS_APP_* variables for `mads up` (pkg/upctl's AppFromEnv reads them). */
export function appEnvVars(app: AppIdentity): NodeJS.ProcessEnv {
  const env: NodeJS.ProcessEnv = {
    MADS_APP_KIND: app.kind,
    MADS_APP_VERSION: app.version,
    MADS_SHELL_API: String(app.shellApi),
  };
  if (app.path) env.MADS_APP_PATH = app.path;
  return env;
}

/** v0.1.0-rc.3, 0.1.0-rc.3 and dpkg's 0.1.0~rc.3 are one version. */
export function normalizeVersion(v: string): string {
  return v.trim().replace(/^v/, "").replace(/~/g, "-");
}

export function sameVersion(a: string, b: string): boolean {
  return normalizeVersion(a) !== "" && normalizeVersion(a) === normalizeVersion(b);
}

// ---- what the Update Service staged ----

/** The sidecar the Update Service writes beside a staged package (pkg/update StagedApp). */
export interface StagedApp {
  version: string;
  kind: string;
  name: string;
  sha256: string;
  size: number;
  /** The directory it lives in. */
  dir: string;
  path: string;
}

export function stagedAppRoot(home: string): string {
  return join(home, "staged", "app");
}

/** Reads every intact staged package under home; damaged or half-written ones are skipped. */
export async function listStagedApps(home: string): Promise<StagedApp[]> {
  const root = stagedAppRoot(home);
  let names: string[];
  try {
    names = await fsp.readdir(root);
  } catch {
    return [];
  }
  const out: StagedApp[] = [];
  for (const n of names) {
    const dir = join(root, n);
    try {
      const j = JSON.parse(await fsp.readFile(join(dir, "app.json"), "utf8")) as Partial<StagedApp>;
      if (typeof j.name !== "string" || basename(j.name) !== j.name || !j.name) continue;
      if (typeof j.version !== "string" || typeof j.sha256 !== "string" || typeof j.kind !== "string") continue;
      if (!/^[0-9a-f]{64}$/.test(j.sha256)) continue;
      const st = await fsp.stat(join(dir, j.name));
      if (!st.isFile() || st.size !== j.size) continue;
      out.push({ version: j.version, kind: j.kind, name: j.name, sha256: j.sha256, size: j.size ?? st.size, dir, path: join(dir, j.name) });
    } catch {
      /* not a staged package */
    }
  }
  return out;
}

/**
 * The staged package to install: this shell's kind, newer than the running
 * app (an app never downgrades), the newest if several. null when none.
 */
export function pickStaged(staged: StagedApp[], kind: AppKind, currentVersion: string): StagedApp | null {
  let best: StagedApp | null = null;
  for (const s of staged) {
    if (s.kind !== kind || !parseSemver(normalizeVersion(s.version))) continue;
    if (parseSemver(normalizeVersion(currentVersion)) && compareSemver(normalizeVersion(s.version), normalizeVersion(currentVersion)) <= 0) continue;
    if (!best || compareSemver(normalizeVersion(s.version), normalizeVersion(best.version)) > 0) best = s;
  }
  return best;
}

/**
 * The .deb of the version that is running now, if it is still staged (it is
 * when that version was itself installed by an earlier update): what a failed
 * update's watchdog reinstalls. null for a first install from a download, or
 * when it was cleaned up. Exactly this version, never another.
 */
export function pickPreviousDeb(staged: StagedApp[], currentVersion: string): StagedApp | null {
  return staged.find((s) => s.kind === "deb" && sameVersion(s.version, currentVersion)) ?? null;
}

export function sha256File(path: string): Promise<string> {
  return new Promise((resolve, reject) => {
    const h = createHash("sha256");
    const s = createReadStream(path);
    s.on("error", reject);
    s.on("data", (d) => h.update(d));
    s.on("end", () => resolve(h.digest("hex")));
  });
}

// ---- the outcome ----

export type InstallFailure =
  | "nothing_staged" // no package for this app
  | "unsupported" // this kind of app can't install itself
  | "damaged" // the staged file doesn't match its hash
  | "not_writable" // can't write next to the app
  | "no_helper" // no pkexec / no way to ask for administrator rights
  | "no_agent" // pkexec couldn't reach a polkit agent to ask
  | "cancelled" // the user dismissed the password prompt
  | "unverified" // the installer finished but the new version isn't there
  | "failed";

export type InstallOutcome =
  | { ok: true; version: string }
  | { ok: false; reason: InstallFailure; message: string };

const fail = (reason: InstallFailure, message: string): InstallOutcome => ({ ok: false, reason, message });

/** Where a person can get the package by hand. */
export const RELEASE_PAGE = "https://github.com/DrewGitsIt/mads/releases/tag/";

// ---- AppImage ----

export interface AppImageInstallOptions {
  /** The staged, signed-manifest-hashed package. */
  src: string;
  sha256: string;
  /** $APPIMAGE. */
  dest: string;
}

/**
 * Replaces the AppImage file in place:
 *
 *  1. the staged file is hashed against the manifest's sha256;
 *  2. it is copied next to dest as a temp file (same directory, so the final
 *     rename is atomic and on one filesystem), mode 0755, and hashed again;
 *  3. the current file is kept as `<name>.previous` (one copy: a hard link,
 *     a copy where links aren't allowed), then replaced by renaming the temp
 *     file over dest.
 *
 * The running app keeps working: its squashfs mount holds the old inode open.
 * Verification is the file's sha256 against the signed manifest, never the
 * new AppImage's own output: it is not executed, not even for
 * `--appimage-version`.
 */
export async function installAppImage(o: AppImageInstallOptions): Promise<InstallOutcome> {
  let dest = o.dest;
  try {
    dest = await fsp.realpath(o.dest);
  } catch {
    return fail("failed", `The app file ${o.dest} isn't there any more.`);
  }
  const dir = dirname(dest);
  try {
    await fsp.access(dir, fsc.W_OK);
  } catch {
    return fail("not_writable", `mads can't write to ${dir}, where the app lives.`);
  }
  if ((await sha256File(o.src).catch(() => "")) !== o.sha256) {
    return fail("damaged", "The downloaded app update doesn't match its checksum; download it again.");
  }
  const tmp = join(dir, `.${basename(dest)}.new-${process.pid}`);
  const prev = `${dest}.previous`;
  try {
    await fsp.copyFile(o.src, tmp, fsc.COPYFILE_EXCL);
    await fsp.chmod(tmp, 0o755);
    if ((await sha256File(tmp)) !== o.sha256) throw new Error("the copy next to the app doesn't match (disk full?)");
    // One previous copy: replace any older one.
    await fsp.rm(prev, { force: true });
    try {
      await fsp.link(dest, prev);
    } catch {
      await fsp.copyFile(dest, prev);
    }
    await fsp.rename(tmp, dest);
  } catch (e) {
    await fsp.rm(tmp, { force: true }).catch(() => {});
    return fail("failed", `Couldn't replace the app: ${(e as Error).message}`);
  }
  // Judged by what is on disk now.
  if ((await sha256File(dest).catch(() => "")) !== o.sha256) {
    await fsp.rename(prev, dest).catch(() => {});
    return fail("unverified", "The app file doesn't match the release after replacing it; the previous one was put back.");
  }
  return { ok: true, version: "" };
}

// ---- deb ----

/** The root-side script of a deb install; its arguments are $1 package path, $2 sha256. */
export const DEB_SCRIPT = [
  "set -eu",
  'd=$(mktemp -d)',
  "trap 'rm -rf \"$d\"' EXIT",
  'cp -- "$1" "$d/mads.deb"',
  'echo "$2  $d/mads.deb" | sha256sum -c --status -',
  'chmod 755 "$d"',
  'chmod 644 "$d/mads.deb"',
  "if command -v apt-get >/dev/null 2>&1; then",
  '  DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends "$d/mads.deb"',
  "else",
  '  dpkg -i "$d/mads.deb"',
  "fi",
].join("\n");

/**
 * Where the deb ships its root-owned install helper (ui/packaging/deb), and
 * the polkit action naming it, so pkexec's prompt says "install a mads
 * update". Installs that predate the helper fall back to DEB_SCRIPT.
 */
export const DEB_HELPER_PATH = "/usr/lib/mads/install-update";

/** What a stat says: just the fields the helper check reads. */
export interface HelperStat {
  isFile(): boolean;
  uid: number;
  mode: number;
}

/**
 * The helper runs as root, so it is only used when nobody else could have
 * replaced it: a regular file, owned by root, writable by no one else.
 */
export function helperTrusted(path: string, stat: (p: string) => HelperStat | null = statOrNull): boolean {
  const st = stat(path);
  return st !== null && st.isFile() && st.uid === 0 && (st.mode & 0o022) === 0;
}

function statOrNull(p: string): HelperStat | null {
  try {
    return statSync(p);
  } catch {
    return null;
  }
}

/** The root-owned helper if this install has a trustworthy one. */
export const debHelperTrusted = (): boolean => helperTrusted(DEB_HELPER_PATH);

/**
 * The argv for the deb install: the helper under its polkit action when it
 * is installed (`helper`), else the older `/bin/sh -c` form. Either way the
 * package is copied into a root-owned
 * directory and hashed there, as root, before apt looks at it: the staged
 * file sits in the user's home, where any process of theirs could swap it
 * between our check and root's read. apt-get install (not `dpkg -i`) so a
 * new Electron's new dependencies resolve; it upgrades in place.
 */
export function debInstallCommand(pkg: string, sha256: string, helper = false): { file: string; args: string[] } {
  if (helper) return { file: "pkexec", args: [DEB_HELPER_PATH, pkg, sha256] };
  return { file: "pkexec", args: ["/bin/sh", "-c", DEB_SCRIPT, "sh", pkg, sha256] };
}

/** pkexec's own exit codes: 126 the user dismissed or isn't authorized, 127 no agent/authority. */
export function classifyPkexecExit(code: number | null): "cancelled" | "no_agent" | "other" {
  if (code === 126) return "cancelled";
  if (code === 127) return "no_agent";
  return "other";
}

export type RunProcess = (
  file: string,
  args: string[],
  opts: { timeoutMs: number },
) => Promise<{ code: number | null; stderr: string; spawnError?: NodeJS.ErrnoException }>;

/** spawn, asynchronously, with its stderr tail; never throws. */
export const runProcess: RunProcess = (file, args, opts) =>
  new Promise((resolve) => {
    let stderr = "";
    let settled = false;
    const done = (r: { code: number | null; spawnError?: NodeJS.ErrnoException }) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      resolve({ ...r, stderr: stderr.slice(-2000) });
    };
    const child = spawn(file, args, { stdio: ["ignore", "ignore", "pipe"] });
    const timer = setTimeout(() => {
      child.kill("SIGTERM");
      done({ code: null });
    }, opts.timeoutMs);
    child.stderr?.setEncoding("utf8");
    child.stderr?.on("data", (d: string) => {
      stderr = (stderr + d).slice(-2000);
    });
    child.on("error", (e) => done({ code: null, spawnError: e as NodeJS.ErrnoException }));
    child.on("close", (code) => done({ code }));
  });

/** dpkg's installed version of mads, or "" when unknown. */
export type DebVersion = () => Promise<string>;

export const dpkgVersion: DebVersion = async () => {
  const r = await runOutput("dpkg-query", ["-W", "-f=${Version}", "mads"]);
  return r.trim();
};

/** stdout of a short command, "" on any failure. */
function runOutput(file: string, args: string[]): Promise<string> {
  return new Promise((resolve) => {
    let out = "";
    const child = spawn(file, args, { stdio: ["ignore", "pipe", "ignore"] });
    child.stdout?.setEncoding("utf8");
    child.stdout?.on("data", (d: string) => (out += d));
    child.on("error", () => resolve(""));
    child.on("close", (code) => resolve(code === 0 ? out : ""));
  });
}

export const DEB_INSTALL_TIMEOUT_MS = 15 * 60_000;

export interface DebInstallDeps {
  run: RunProcess;
  installedVersion: DebVersion;
  /** Is the root-owned install helper present and safe to run? Default: no. */
  helperTrusted?: () => boolean;
}

/**
 * pkexec + apt, off the main thread's back (spawn, awaited), judged by
 * dpkg's version afterwards. The exit code only picks the words for a
 * failure; a nonzero exit with the target version installed is a success
 * (and a zero exit without it is not).
 */
export async function installDeb(staged: StagedApp, deps: DebInstallDeps): Promise<InstallOutcome> {
  const cmd = debInstallCommand(staged.path, staged.sha256, deps.helperTrusted?.() ?? false);
  const r = await deps.run(cmd.file, cmd.args, { timeoutMs: DEB_INSTALL_TIMEOUT_MS });
  if (r.spawnError?.code === "ENOENT") {
    return fail("no_helper", "mads can't ask for administrator permission here (pkexec isn't installed).");
  }
  const now = await deps.installedVersion();
  if (sameVersion(now, staged.version)) return { ok: true, version: staged.version };
  if (r.spawnError) return fail("failed", `Couldn't start the installer: ${r.spawnError.message}`);
  switch (classifyPkexecExit(r.code)) {
    case "cancelled":
      return fail("cancelled", "The install was cancelled; the app wasn't changed.");
    case "no_agent":
      return fail("no_agent", "mads couldn't show the administrator password prompt (no polkit agent is running).");
  }
  const tail = r.stderr.trim().split("\n").slice(-3).join(" ").trim();
  if (r.code === 0) return fail("unverified", `The installer finished but mads ${staged.version} isn't installed (dpkg says ${now || "nothing"}).`);
  return fail("failed", `The installer failed${r.code === null ? "" : ` (exit ${r.code})`}${tail ? `: ${tail}` : ""}.`);
}

// ---- macOS ----

/** A string for sh, in single quotes. */
export function shellQuote(s: string): string {
  return `'${s.replace(/'/g, `'\\''`)}'`;
}

/** The inside of an AppleScript double-quoted string. */
export function appleScriptEscape(s: string): string {
  return s.replace(/\\/g, "\\\\").replace(/"/g, '\\"');
}

/**
 * Arguments: $1 the new bundle, $2 the installed bundle, $3 its `.previous`,
 * $4 a temp bundle next to $2. One line, so it sits safely inside an
 * AppleScript string.
 */
export const MAC_SWAP_SCRIPT = [
  "set -e",
  'rm -rf "$3" "$4"',
  '/usr/bin/ditto "$1" "$4"',
  'mv "$2" "$3"',
  'if ! mv "$4" "$2"; then mv "$3" "$2"; exit 1; fi',
].join("; ");

export interface MacSwapPlan {
  /** A command line for the user's own shell, or for osascript. */
  file: string;
  args: string[];
  asAdmin: boolean;
}

/**
 * The bundle swap: the installed .app becomes `<name>.previous` (one copy)
 * and the new one takes its place, copied with ditto (which keeps the code
 * signature and extended attributes) to a temp name beside it first. When
 * the bundle or its folder isn't writable by the user, the same script runs
 * through osascript's "with administrator privileges", which shows the
 * system password dialog. Not verified on a real Mac yet (needs R2c's signed
 * macOS build).
 */
export function planMacSwap(o: { newBundle: string; bundle: string; writable: boolean; pid?: number }): MacSwapPlan {
  const prev = `${o.bundle}.previous`;
  const tmp = join(dirname(o.bundle), `.${basename(o.bundle)}.new-${o.pid ?? process.pid}`);
  const argv = ["/bin/sh", "-c", MAC_SWAP_SCRIPT, "sh", o.newBundle, o.bundle, prev, tmp];
  if (o.writable) return { file: argv[0], args: argv.slice(1), asAdmin: false };
  const line = argv.map(shellQuote).join(" ");
  return { file: "osascript", args: ["-e", `do shell script "${appleScriptEscape(line)}" with administrator privileges`], asAdmin: true };
}

/** `ditto -x -k` of the staged zip into dir. */
export function macUnzipCommand(zip: string, dir: string): { file: string; args: string[] } {
  return { file: "/usr/bin/ditto", args: ["-x", "-k", zip, dir] };
}

export interface MacInstallDeps {
  run: RunProcess;
  /** CFBundleShortVersionString of the bundle at path, "" if unreadable. */
  bundleVersion: (bundle: string) => Promise<string>;
  /** Whether the user can replace the bundle (it and its folder are writable). */
  writable: (bundle: string) => Promise<boolean>;
  /** A fresh empty temp directory, removed by the caller. */
  mkTemp: () => Promise<string>;
}

/** The real macOS dependencies: PlistBuddy for the bundle's version, access(2) for writability. */
export function defaultMacDeps(tmpRoot: string): MacInstallDeps {
  return {
    run: runProcess,
    bundleVersion: async (bundle) =>
      (await runOutput("/usr/libexec/PlistBuddy", ["-c", "Print :CFBundleShortVersionString", join(bundle, "Contents", "Info.plist")])).trim(),
    writable: async (bundle) => {
      try {
        await fsp.access(bundle, fsc.W_OK);
        await fsp.access(dirname(bundle), fsc.W_OK);
        return true;
      } catch {
        return false;
      }
    },
    mkTemp: async () => {
      await fsp.mkdir(tmpRoot, { recursive: true, mode: 0o700 });
      return fsp.mkdtemp(join(tmpRoot, "unpack-"));
    },
  };
}

export async function installMac(staged: StagedApp, bundle: string, deps: MacInstallDeps): Promise<InstallOutcome> {
  if ((await sha256File(staged.path).catch(() => "")) !== staged.sha256) {
    return fail("damaged", "The downloaded app update doesn't match its checksum; download it again.");
  }
  const tmp = await deps.mkTemp();
  try {
    const unzip = macUnzipCommand(staged.path, tmp);
    const u = await deps.run(unzip.file, unzip.args, { timeoutMs: 5 * 60_000 });
    if (u.code !== 0) return fail("failed", `Couldn't unpack the app update${u.stderr ? `: ${u.stderr.trim()}` : ""}.`);
    const newBundle = join(tmp, basename(bundle));
    const unpacked = await deps.bundleVersion(newBundle);
    if (!sameVersion(unpacked, staged.version)) {
      return fail("damaged", `The app update unpacked as ${unpacked || "something unreadable"}, not ${staged.version}.`);
    }
    const plan = planMacSwap({ newBundle, bundle, writable: await deps.writable(bundle) });
    const r = await deps.run(plan.file, plan.args, { timeoutMs: 5 * 60_000 });
    // Judged by the bundle that is there now.
    if (sameVersion(await deps.bundleVersion(bundle), staged.version)) return { ok: true, version: staged.version };
    if (plan.asAdmin && /User canceled|-128/.test(r.stderr)) return fail("cancelled", "The install was cancelled; the app wasn't changed.");
    return fail("failed", `Couldn't replace the app${r.stderr.trim() ? `: ${r.stderr.trim()}` : ""}.`);
  } finally {
    await fsp.rm(tmp, { recursive: true, force: true }).catch(() => {});
  }
}

// ---- the whole install ----

export interface InstallDeps {
  home: string;
  mac?: MacInstallDeps;
  deb?: DebInstallDeps;
  log?: (m: string) => void;
}

/** What the window may know about the app (the preload's `app.info`). */
export interface AppInfoDto {
  kind: AppKind;
  version: string;
  shellApi: number;
  /** This kind can install a staged package itself. */
  canInstall: boolean;
}

export function appInfoDto(app: AppIdentity): AppInfoDto {
  return { kind: app.kind, version: app.version, shellApi: app.shellApi, canInstall: app.kind !== "none" };
}

/**
 * Installs the newest staged package for this app. Takes nothing from the
 * window: what to install is whatever the Update Service staged for this
 * kind, and every path re-checks its hash.
 */
export async function installStagedApp(app: AppIdentity, deps: InstallDeps): Promise<InstallOutcome> {
  if (app.kind === "none") return fail("unsupported", "This copy of mads can't update itself.");
  const staged = pickStaged(await listStagedApps(deps.home), app.kind, app.version);
  if (!staged) return fail("nothing_staged", "There is no downloaded app update to install.");
  deps.log?.(`app update: installing ${staged.name} (${app.kind})`);
  let out: InstallOutcome;
  switch (app.kind) {
    case "appimage": {
      out = await installAppImage({ src: staged.path, sha256: staged.sha256, dest: app.path });
      if (out.ok) out = { ok: true, version: staged.version };
      break;
    }
    case "deb":
      out = deps.deb ? await installDeb(staged, deps.deb) : fail("unsupported", "no installer");
      break;
    case "mac":
      out = deps.mac ? await installMac(staged, app.path, deps.mac) : fail("unsupported", "no installer");
      break;
  }
  deps.log?.(`app update: ${out.ok ? `installed ${out.version}` : `${out.reason}: ${out.message}`}`);
  return out;
}
