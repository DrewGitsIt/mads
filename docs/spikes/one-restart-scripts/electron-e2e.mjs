// End-to-end with the real dev Electron shell (hidden window), temp HOME/MADS_HOME.
// usage: node electron-e2e.mjs A|B [MESH=1]
//  A: switch in place (mads up), then the shell relaunches itself once (app:relaunch).
//  B: the shell quits (stops services), the new shell starts; its bootstrap flips `current` (decideSwitch -> versions install --switch)
//     and `mads up` starts with MADS_UP_SWITCHED_FROM set (so the post-switch health gate + rollback path runs).
//     The DB backup (0.2 s measured separately) is not in this number.
import { spawn, execFileSync } from "node:child_process";
import { mkdtempSync, mkdirSync, rmSync, readFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";

const mode = process.argv[2] ?? "A"; const T = process.env.TARGET ?? "v9.0.2"; const RB = process.env.ROLLBACK === "1";
const WT = "/home/drew/repo/mads/.claude/worktrees/agent-a384c4c401b979616/ui";
const ELECTRON = "/home/drew/repo/mads/ui/node_modules/electron/dist/electron";
const D = "/tmp/spike1/dist";
const freePort = () => new Promise((r) => { const s = createServer().listen(0, "127.0.0.1", () => { const p = s.address().port; s.close(() => r(p)); }); });
const sleep = (ms) => new Promise((r) => setTimeout(r, ms));

const work = mkdtempSync(join(tmpdir(), "spike1-e2e-"));
const home = join(work, "home"); mkdirSync(home);
const [dp, rp, up, cdp] = [await freePort(), await freePort(), await freePort(), await freePort()];
const baseEnv = {
  PATH: process.env.PATH, HOME: home, MADS_HOME: join(work, "mads"), MADS_USER_DATA_DIR: join(work, "ud"),
  MADS_DATA_ADDR: `127.0.0.1:${dp}`, MADS_ROUTER_ADDR: `127.0.0.1:${rp}`, MADS_UPDATE_ADDR: `127.0.0.1:${up}`, MADS_APP_LOG_DIR: join(work, "logs"),
  XDG_CONFIG_HOME: join(work, "xc"), XDG_CACHE_HOME: join(work, "xk"), XDG_RUNTIME_DIR: process.env.XDG_RUNTIME_DIR, DBUS_SESSION_BUS_ADDRESS: "disabled:",
  WAYLAND_DISPLAY: process.env.WAYLAND_DISPLAY, DISPLAY: process.env.DISPLAY, MADS_SPIKE_HIDDEN: "1", VITE_ROUTER_URL: `http://127.0.0.1:${rp}`,
};
const launch = (env) => spawn(ELECTRON, [WT, "--no-sandbox", `--remote-debugging-port=${cdp}`], { env: { ...baseEnv, ...env }, stdio: ["ignore", "ignore", "ignore"] });

async function cdpConn() {
  for (let i = 0; i < 1500; i++) {
    try {
      const j = await (await fetch(`http://127.0.0.1:${cdp}/json`, { signal: AbortSignal.timeout(300) })).json();
      const p = j.find((x) => x.type === "page" && x.url.startsWith(`http://127.0.0.1:${rp}`));
      if (p) {
        const ws = new WebSocket(p.webSocketDebuggerUrl);
        await new Promise((r, e) => { ws.onopen = r; ws.onerror = e; });
        let id = 0; const pend = new Map();
        ws.onmessage = (m) => { const o = JSON.parse(m.data); if (o.id && pend.has(o.id)) pend.get(o.id)(o); };
        const call = (method, params) => new Promise((res) => { const i = ++id; pend.set(i, res); ws.send(JSON.stringify({ id: i, method, params })); });
        return { ws, call };
      }
    } catch {}
    await sleep(20);
  }
  throw new Error("no page");
}
async function waitRendered() {
  const { ws, call } = await cdpConn();
  for (let i = 0; i < 1500; i++) {
    try {
      const o = await call("Runtime.evaluate", { expression: "JSON.stringify({k:(document.getElementById('root')||{childElementCount:-1}).childElementCount,l:document.body?document.body.innerText.length:-1})", returnByValue: true });
      const v = JSON.parse(o.result.result.value);
      if (v.k > 0 && v.l > 20) return { ws, call, at: Date.now() };
    } catch {}
    await sleep(20);
  }
  throw new Error("not rendered");
}
const upJson = () => { try { return JSON.parse(readFileSync(join(baseEnv.MADS_HOME, "run", "up.json"), "utf8")); } catch { return null; } };
const mads = (v, ...a) => execFileSync(`${D}/${v}/bin/mads`, a, { env: baseEnv, encoding: "utf8" });

let child = launch({ MADS_SERVICES_DIR: `${D}/v9.0.1`, ...(process.env.MESH ? {} : {}) });
const first = await waitRendered();
if (process.env.MESH === "1") {
  const tok = readFileSync(join(baseEnv.MADS_HOME, "local.token"), "utf8").trim();
  await fetch(`http://127.0.0.1:${dp}/devices/settings`, { method: "PUT", headers: { Authorization: `Bearer ${tok}`, "Content-Type": "application/json" }, body: JSON.stringify({ networks: [{ id: "tailscale", listen: true }], port: 20000 + Math.floor(Math.random() * 20000) }) });
  for (let i = 0; i < 60; i++) { const r = await (await fetch(`http://127.0.0.1:${rp}/devices/self`, { headers: { Authorization: `Bearer ${tok}` } })).json(); if (r.mesh?.service_answering) break; await sleep(500); }
}
await sleep(800);
const res = { mode, mesh: process.env.MESH === "1" };
const T0 = Date.now();
const rel = (t) => Math.round(t - T0);

if (mode === "A") {
  mads("v9.0.2", "versions", "install", `${D}/${T}`, "--apply", "--now");
  let doneAt = 0, downAt = 0;
  for (let i = 0; i < 3000; i++) {
    const s = upJson();
    if (s?.switch?.phase === "switching" && !downAt) downAt = Date.now();
    if (s?.switch?.phase === "done" || s?.switch?.phase === "rolled_back") { doneAt = Date.now(); res.final_phase = s.switch.phase; break; }
    await sleep(20);
  }
  res.switch_picked_up = rel(downAt); res.switch_done = rel(doneAt);
  if (res.final_phase === "rolled_back") {
    // the old window is still there: is it alive?
    const o = await first.call("Runtime.evaluate", { expression: "JSON.stringify({k:(document.getElementById('root')||{childElementCount:-1}).childElementCount})", returnByValue: true });
    res.old_window_alive_after_rollback = o.result.result.value;
    const tok = readFileSync(join(baseEnv.MADS_HOME, "local.token"), "utf8").trim();
    let h = {};
    for (let i = 0; i < 1000; i++) { try { h = await (await fetch(`http://127.0.0.1:${rp}/health`, { headers: { Authorization: `Bearer ${tok}` }, signal: AbortSignal.timeout(300) })).json(); res.old_services_back = rel(Date.now()); break; } catch { await sleep(20); } }
    res.services_after = h.version ?? JSON.stringify(h).slice(0, 80);
    res.detail = (upJson()?.switch?.detail ?? "").slice(0, 160);
    console.log(JSON.stringify(res));
    first.ws.close(); child.kill("SIGTERM");
    await new Promise((r) => { const t = setTimeout(() => { child.kill("SIGKILL"); r(); }, 15000); child.on("exit", () => { clearTimeout(t); r(); }); });
    await sleep(500); rmSync(work, { recursive: true, force: true });
    process.exit(0);
  }
  // the shell relaunches itself once the switch is done
  const quitAt = Date.now();
  first.call("Runtime.evaluate", { expression: "window.mads.app.relaunch()", awaitPromise: false }).catch(() => {});
  first.ws.close();
  // old process exits, new one starts; wait for a rendered page again (new process = same cdp port)
  await sleep(150);
  const second = await waitRendered();
  res.relaunch_to_rendered = second.at - quitAt;
  res.window_back = rel(second.at);
  res.version_after = JSON.parse(readFileSync(join(baseEnv.MADS_HOME, "versions", "v9.0.2", "VERSION.json"), "utf8")).version;
} else {
  // B: the old shell quits, a new shell with the new bundle starts
  first.ws.close();
  child.kill("SIGTERM");
  await new Promise((r) => child.on("exit", r));
  res.old_shell_exit = rel(Date.now());
  const s = upJson();
  res.up_json_left_after_quit = !!s;
  child = launch({ MADS_SERVICES_DIR: `${D}/${T}`, MADS_UP_SWITCHED_FROM: "v9.0.1", ...(process.env.MESH === "1" ? { MADS_UP_MESH_BEFORE: JSON.stringify({ answering: true }) } : {}) });
  const second = await waitRendered();
  res.window_back = rel(second.at);
}
if (mode === "A") {
  await sleep(6000);
  const tok = readFileSync(join(baseEnv.MADS_HOME, "local.token"), "utf8").trim();
  const evs = await (await fetch(`http://127.0.0.1:${dp}/events?since=0&types=update.switched`, { headers: { Authorization: `Bearer ${tok}` } })).json();
  res.update_switched_events = evs.length;
}
console.log(JSON.stringify(res));
child.kill("SIGTERM");
await new Promise((r) => { const t = setTimeout(() => { child.kill("SIGKILL"); r(); }, 15000); child.on("exit", () => { clearTimeout(t); r(); }); });
await sleep(500);
// A's relaunched process is not our child: stop whatever listens on our cdp port
try { const pids = execFileSync("lsof", ["-t", `-iTCP:${cdp}`, "-sTCP:LISTEN"], { encoding: "utf8" }).split("\n").filter(Boolean); for (const p of pids) process.kill(Number(p), "SIGTERM"); } catch {}
await sleep(3000);
rmSync(work, { recursive: true, force: true });
