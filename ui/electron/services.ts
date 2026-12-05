import { execFile, spawn, type ChildProcess } from "node:child_process";
import { readFileSync } from "node:fs";
import { homedir } from "node:os";
import { dirname, join } from "node:path";

/**
 * The packaged app's service bootstrap (docs/RELEASES-DESIGN.md, R2b).
 *
 * The app ships a services tree (bin/, ui/, VERSION.json) in its resources.
 * On launch the shell installs it into $MADS_HOME/versions with the bundled
 * `mads`, then runs `mads up` from the installed copy. The services never run
 * from inside the app: an AppImage's mount path changes on every launch and
 * is read-only, and the AppImage runtime lingers while any child lives.
 *
 * Everything that decides something is a pure function here (and tested);
 * the process work takes its spawn/exec as parameters.
 */

/** How long `mads up` gets to print its ready line. */
export const READY_TIMEOUT_MS = 60_000;
/** After closing its stdin, how long `mads up` gets before SIGTERM. */
export const STOP_GRACE_MS = 5_000;
/** After SIGTERM, how long quit waits before giving up on it. */
export const STOP_KILL_WAIT_MS = 2_000;
/** `versions install` copies a few tens of MB; this is only a hang guard. */
export const INSTALL_TIMEOUT_MS = 120_000;

/** Where mads keeps its state; the same rule as the Go side and localToken.ts. */
export function madsHome(env: NodeJS.ProcessEnv = process.env): string {
  return env.MADS_HOME || join(homedir(), ".mads");
}

/** Failure with a reason fit for the error page. */
export class ServicesError extends Error {}

// ---- versions ----

interface Semver {
  core: [number, number, number];
  pre: string[];
}

/** "v1.2.3", "1.2.3-rc.1": a release version. Anything else (dev-..., unstamped) is null. */
export function parseSemver(v: string): Semver | null {
  const m = /^v?(\d+)\.(\d+)\.(\d+)(?:-([0-9A-Za-z-]+(?:\.[0-9A-Za-z-]+)*))?(?:\+[0-9A-Za-z.-]+)?$/.exec(v.trim());
  if (!m) return null;
  return { core: [Number(m[1]), Number(m[2]), Number(m[3])], pre: m[4] ? m[4].split(".") : [] };
}

/** `git describe` past a tag: v0.1.0-5-gabc1234 (scripts/version.sh). */
export function isDescribeBuild(v: string): boolean {
  return /-\d+-g[0-9a-f]{7,}(-dirty)?$/.test(v.trim());
}

/** Semver precedence: negative when a < b. Unparseable input throws. */
export function compareSemver(a: string, b: string): number {
  const x = parseSemver(a);
  const y = parseSemver(b);
  if (!x || !y) throw new Error(`not a release version: ${x ? b : a}`);
  for (let i = 0; i < 3; i++) if (x.core[i] !== y.core[i]) return x.core[i] < y.core[i] ? -1 : 1;
  // A version with a prerelease sorts before the same without one.
  if (!x.pre.length || !y.pre.length) return x.pre.length === y.pre.length ? 0 : x.pre.length ? -1 : 1;
  for (let i = 0; i < Math.max(x.pre.length, y.pre.length); i++) {
    const p = x.pre[i];
    const q = y.pre[i];
    if (p === undefined) return -1;
    if (q === undefined) return 1;
    if (p === q) continue;
    const pn = /^\d+$/.test(p);
    const qn = /^\d+$/.test(q);
    if (pn && qn) return Number(p) < Number(q) ? -1 : 1;
    if (pn !== qn) return pn ? -1 : 1; // numeric identifiers sort before alphanumeric
    return p < q ? -1 : 1;
  }
  return 0;
}

/** The fields of VERSION.json the shell reads. */
export interface BundledVersion {
  version: string;
  dirty: boolean;
}

export function readBundledVersion(servicesDir: string): BundledVersion {
  const path = join(servicesDir, "VERSION.json");
  let raw: unknown;
  try {
    raw = JSON.parse(readFileSync(path, "utf8"));
  } catch (e) {
    throw new ServicesError(`can't read ${path}: ${(e as Error).message}`);
  }
  const o = raw as { version?: unknown; dirty?: unknown };
  if (typeof o?.version !== "string" || !o.version) throw new ServicesError(`${path} has no version`);
  return { version: o.version, dirty: o.dirty === true };
}

/** One entry of `mads versions list --json` (pkg/installdir.Version), as far as the shell cares. */
export interface ListedVersion {
  name: string;
  current: boolean;
  info: { version: string; dirty: boolean };
  error?: string;
}

export function parseVersionsList(stdout: string): ListedVersion[] {
  let raw: unknown;
  try {
    raw = JSON.parse(stdout);
  } catch {
    throw new ServicesError("`mads versions list --json` did not print JSON");
  }
  if (!Array.isArray(raw)) throw new ServicesError("`mads versions list --json` did not print a list");
  return raw.map((v) => ({
    name: String(v?.name ?? ""),
    current: v?.current === true,
    info: { version: String(v?.info?.version ?? ""), dirty: v?.info?.dirty === true },
    error: typeof v?.error === "string" && v.error ? v.error : undefined,
  }));
}

export interface SwitchDecision {
  switchToBundled: boolean;
  /** Plain words for the log. */
  why: string;
}

/**
 * Whether launching the app should make the bundled version `current`
 * (decision 7: active work is never switched away from).
 *
 *   no current                                  switch
 *   current dirty, unstamped or unreadable      keep: someone's dev build
 *   current a clean release, older than bundled switch
 *   current the same or newer                   keep (an app never downgrades)
 *   bundled itself dirty or not a release       keep
 */
export function decideSwitch(bundled: BundledVersion, versions: ListedVersion[]): SwitchDecision {
  const cur = versions.find((v) => v.current);
  if (!cur) return { switchToBundled: true, why: "no current version" };
  if (cur.error || cur.info.dirty || !parseSemver(cur.info.version)) {
    return { switchToBundled: false, why: `current ${cur.name} is not a clean release; leaving it (active work)` };
  }
  // A build past a tag (`git describe`: v0.1.0-5-gabc1234) is a dev build,
  // newer than its tag, not a prerelease of it; semver would sort it before
  // v0.1.0 and the app would replace a `make install-local` with itself.
  if (isDescribeBuild(cur.info.version)) {
    return { switchToBundled: false, why: `current ${cur.name} is a dev build; leaving it` };
  }
  if (bundled.dirty || !parseSemver(bundled.version) || isDescribeBuild(bundled.version)) {
    return { switchToBundled: false, why: `bundled ${bundled.version} is not a clean release; keeping ${cur.name}` };
  }
  const c = compareSemver(cur.info.version, bundled.version);
  if (c < 0) return { switchToBundled: true, why: `current ${cur.name} is older than bundled ${bundled.version}` };
  return { switchToBundled: false, why: `current ${cur.name} is ${c === 0 ? "the same as" : "newer than"} bundled ${bundled.version}` };
}

// ---- the services' environment ----

const DROPPED_VARS = [
  // Set by the AppImage runtime and AppRun.
  "APPDIR",
  "APPIMAGE",
  "ARGV0",
  "OWD",
  // Make an Electron binary behave as plain node, or tune its console.
  "ELECTRON_RUN_AS_NODE",
  "ELECTRON_NO_ATTACH_CONSOLE",
  // Electron/GTK window plumbing for this app's own windows.
  "CHROME_DESKTOP",
  "GDK_BACKEND",
];

/** Lists AppRun prepends its own directories to; they are filtered, not dropped. */
const PATH_LIST_VARS = ["PATH", "LD_LIBRARY_PATH", "LD_PRELOAD", "XDG_DATA_DIRS", "GSETTINGS_SCHEMA_DIR"];

/**
 * The environment `mads up` gets. It hands its environment to data, router
 * and mesh, and from there to every agent CLI a session starts, so it must
 * not carry the AppImage runtime or Electron: a CLI that loaded our
 * LD_LIBRARY_PATH would pick up the app's bundled libraries, and a mount path
 * under /tmp/.mount_* is gone when the app exits. Everything else, MADS_*
 * included, passes through.
 */
export function cleanChildEnv(env: NodeJS.ProcessEnv, resourcesPath: string): NodeJS.ProcessEnv {
  const roots = [env.APPDIR, resourcesPath].filter((r): r is string => !!r).map((r) => r.replace(/\/+$/, ""));
  const inside = (entry: string) => roots.some((r) => entry === r || entry.startsWith(`${r}/`));
  const out: NodeJS.ProcessEnv = { ...env };
  for (const k of DROPPED_VARS) delete out[k];
  for (const k of PATH_LIST_VARS) {
    const v = out[k];
    if (v === undefined) continue;
    const kept = v.split(":").filter((e) => e !== "" && !inside(e));
    if (kept.length) out[k] = kept.join(":");
    else delete out[k];
  }
  return out;
}

// ---- mads versions install ----

export type Exec = (file: string, args: string[], opts: { env: NodeJS.ProcessEnv; timeout: number }) => Promise<{ stdout: string; stderr: string }>;

/** execFile as a promise; a failure carries the program's stderr. */
export const execFileP: Exec = (file, args, opts) =>
  new Promise((resolve, reject) => {
    execFile(file, args, { ...opts, maxBuffer: 4 << 20 }, (err, stdout, stderr) => {
      if (err) {
        const detail = String(stderr || stdout || err.message).trim();
        reject(new ServicesError(`${file} ${args.slice(0, 2).join(" ")} failed: ${detail}`));
      } else resolve({ stdout: String(stdout), stderr: String(stderr) });
    });
  });

/**
 * Installs the bundled services into $MADS_HOME/versions (a no-op when that
 * clean version is already there) and makes them current when decideSwitch
 * says so. Returns the decision, for the log.
 */
export async function installBundled(servicesDir: string, env: NodeJS.ProcessEnv, exec: Exec = execFileP): Promise<SwitchDecision> {
  const bundled = readBundledVersion(servicesDir);
  const mads = join(servicesDir, "bin", "mads");
  const opts = { env, timeout: INSTALL_TIMEOUT_MS };
  const listed = await exec(mads, ["versions", "list", "--json"], opts);
  const decision = decideSwitch(bundled, parseVersionsList(listed.stdout));
  await exec(mads, ["versions", "install", servicesDir, ...(decision.switchToBundled ? ["--switch"] : [])], opts);
  return decision;
}

// ---- mads up ----

const READY_LINE = /^mads up: ready (https?:\/\/\S+)\s*$/;

/** The router URL on a `mads up: ready <url>` line, or undefined for any other line. */
export function parseReadyLine(line: string): string | undefined {
  const m = READY_LINE.exec(line);
  if (!m) return undefined;
  try {
    return new URL(m[1]).origin;
  } catch {
    return undefined;
  }
}

/** Feeds stdout chunks in, finds the ready line however the chunks split it. */
export class ReadyWatcher {
  private buf = "";
  feed(chunk: string): string | undefined {
    this.buf += chunk;
    const lines = this.buf.split("\n");
    this.buf = lines.pop() ?? "";
    for (const line of lines) {
      const url = parseReadyLine(line);
      if (url) return url;
    }
    return undefined;
  }
}

export type Spawn = (file: string, args: string[], opts: { env: NodeJS.ProcessEnv }) => ChildProcess;

const defaultSpawn: Spawn = (file, args, opts) => spawn(file, args, { env: opts.env, stdio: ["pipe", "pipe", "pipe"] });

export interface UpHandle {
  url: string;
  child: ChildProcess;
}

const STDERR_TAIL = 2000;

/**
 * Runs `<madsHome>/current/bin/mads up --exit-on-stdin-close` and resolves
 * with its router URL once it prints the ready line. Its stdin stays open: that
 * is how it knows the app is alive. Rejects, with the reason, if it exits
 * first or says nothing for timeoutMs (then the child is stopped).
 */
export function startUp(
  home: string,
  env: NodeJS.ProcessEnv,
  opts: { timeoutMs?: number; spawnFn?: Spawn; log?: (msg: string) => void } = {},
): Promise<UpHandle> {
  const timeoutMs = opts.timeoutMs ?? READY_TIMEOUT_MS;
  const log = opts.log ?? (() => {});
  const bin = join(home, "current", "bin", "mads");
  return new Promise((resolve, reject) => {
    const child = (opts.spawnFn ?? defaultSpawn)(bin, ["up", "--exit-on-stdin-close"], { env });
    const watcher = new ReadyWatcher();
    let stderrTail = "";
    let settled = false;
    const settle = (fn: () => void) => {
      if (settled) return;
      settled = true;
      clearTimeout(timer);
      fn();
    };
    const timer = setTimeout(() => {
      settle(() => {
        child.stdin?.end();
        child.kill("SIGTERM");
        reject(new ServicesError(`mads up did not report ready within ${Math.round(timeoutMs / 1000)}s${tail(stderrTail)}`));
      });
    }, timeoutMs);

    child.on("error", (e) => settle(() => reject(new ServicesError(`can't run ${bin}: ${e.message}`))));
    child.on("exit", (code, signal) => {
      if (!settled) {
        settle(() => reject(new ServicesError(`mads up exited (${signal ?? `code ${code}`}) before it was ready${tail(stderrTail)}`)));
      } else {
        log(`mads up exited (${signal ?? `code ${code}`})`);
      }
    });
    // Both streams are always drained: a full pipe would stall the services.
    child.stderr?.setEncoding("utf8");
    child.stderr?.on("data", (d: string) => {
      stderrTail = (stderrTail + d).slice(-STDERR_TAIL);
      log(`mads up: ${d.trimEnd()}`);
    });
    child.stdout?.setEncoding("utf8");
    child.stdout?.on("data", (d: string) => {
      const url = watcher.feed(d);
      if (url) settle(() => resolve({ url, child }));
    });
  });
}

function tail(stderr: string): string {
  const t = stderr.trim();
  return t ? `: ${t}` : "";
}

/**
 * Ends `mads up` the way it expects: closes its stdin, and SIGTERMs it if it
 * hasn't gone after graceMs. Resolves once it has exited, or killWaitMs after
 * the SIGTERM.
 */
export function stopUp(child: ChildProcess, graceMs = STOP_GRACE_MS, killWaitMs = STOP_KILL_WAIT_MS): Promise<void> {
  if (child.exitCode !== null || child.signalCode !== null) return Promise.resolve();
  return new Promise((resolve) => {
    let giveUp: NodeJS.Timeout | undefined;
    const done = () => {
      clearTimeout(term);
      clearTimeout(giveUp);
      resolve();
    };
    child.once("exit", done);
    const term = setTimeout(() => {
      child.kill("SIGTERM");
      giveUp = setTimeout(done, killWaitMs);
    }, graceMs);
    child.stdin?.end();
  });
}

// ---- the whole bootstrap ----

/**
 * Install, switch if due, start. `servicesDir` is <resources>/services.
 * Throws ServicesError with a reason for the error page.
 */
export async function bootstrapServices(
  servicesDir: string,
  env: NodeJS.ProcessEnv = process.env,
  log: (msg: string) => void = () => {},
  /** What the shell tells `mads up` about itself (appUpdate.appEnvVars); never reaches an agent. */
  shellEnv: NodeJS.ProcessEnv = {},
): Promise<UpHandle> {
  // The bundled mads runs from the app, so it too gets the cleaned
  // environment; the app's own libraries are not for it either. The shell's
  // identity is added after the cleaning (cleanChildEnv drops APPIMAGE, which
  // is where it came from), and `mads up` keeps it out of its services' own.
  env = { ...cleanChildEnv(env, dirname(servicesDir)), ...shellEnv };
  const decision = await installBundled(servicesDir, env);
  log(`services: ${decision.why}${decision.switchToBundled ? "; switched" : ""}`);
  return startUp(madsHome(env), env, { log });
}

const esc = (s: string) => s.replace(/[&<>"']/g, (c) => `&#${c.charCodeAt(0)};`);

const PAGE_HEAD = `<!doctype html><meta charset="utf-8"><title>mads</title>
<body style="font:15px system-ui,sans-serif;background:#1A1713;color:#e8e2d8;max-width:42rem;margin:4rem auto;padding:0 1rem">`;

/** The page shown when the services won't start. */
export function errorPageHtml(reason: string, logDir: string): string {
  return `${PAGE_HEAD}
<h1 style="font-size:1.3rem">mads couldn't start its services</h1>
<pre style="white-space:pre-wrap;background:#0003;padding:.8rem;border-radius:6px">${esc(reason)}</pre>
<p>Logs are in <code>${esc(logDir)}</code>. Close this window and start mads again once that is fixed.</p>
</body>`;
}

/** What the "Start mads again" button on the stopped page navigates to; main intercepts it. */
export const RESTART_HREF = "mads-shell:restart-services";

/** The page shown when `mads up` has gone away while the app was running. */
export function stoppedPageHtml(reason: string, logDir: string): string {
  return `${PAGE_HEAD}
<h1 style="font-size:1.3rem">mads's services stopped</h1>
<pre style="white-space:pre-wrap;background:#0003;padding:.8rem;border-radius:6px">${esc(reason)}</pre>
<p>Logs are in <code>${esc(logDir)}</code>.</p>
<p><a href="${RESTART_HREF}" data-restart style="display:inline-block;padding:.5rem 1rem;border-radius:6px;background:#e8e2d8;color:#1A1713;text-decoration:none;font-weight:600">Start mads again</a></p>
</body>`;
}

/** The page shown while the services are starting again. */
export function startingPageHtml(): string {
  return `${PAGE_HEAD}
<h1 style="font-size:1.3rem">Starting mads's services\u2026</h1>
</body>`;
}
