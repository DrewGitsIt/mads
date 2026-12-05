// Cold start of the dev Electron shell against a temp MADS_HOME, headless ozone.
// usage: node electron-cold.mjs VERSION_DIR_NAME [keep=0|1]
import { spawn } from "node:child_process";
import { mkdtempSync, mkdirSync, rmSync, readFileSync } from "node:fs";
import { createServer } from "node:net";
import { tmpdir } from "node:os";
import { join } from "node:path";

const WT = "/home/drew/repo/mads/.claude/worktrees/agent-a384c4c401b979616/ui";
const ELECTRON = "/home/drew/repo/mads/ui/node_modules/electron/dist/electron";
const ver = process.argv[2] ?? "v9.0.2";
const freePort = () => new Promise((r) => { const s = createServer().listen(0, "127.0.0.1", () => { const p = s.address().port; s.close(() => r(p)); }); });

const work = mkdtempSync(join(tmpdir(), "spike1-el-"));
const home = join(work, "home"); mkdirSync(home);
const [d, r, u, cdp] = [await freePort(), await freePort(), await freePort(), await freePort()];
const env = {
  PATH: process.env.PATH, HOME: home, MADS_HOME: join(work, "mads"), MADS_USER_DATA_DIR: join(work, "ud"),
  MADS_SERVICES_DIR: `/tmp/spike1/dist/${ver}`, MADS_DATA_ADDR: `127.0.0.1:${d}`, MADS_ROUTER_ADDR: `127.0.0.1:${r}`,
  MADS_UPDATE_ADDR: `127.0.0.1:${u}`, MADS_APP_LOG_DIR: join(work, "logs"),
  XDG_CONFIG_HOME: join(work, "xdg-config"), XDG_CACHE_HOME: join(work, "xdg-cache"), XDG_RUNTIME_DIR: process.env.XDG_RUNTIME_DIR, DBUS_SESSION_BUS_ADDRESS: "disabled:", WAYLAND_DISPLAY: process.env.WAYLAND_DISPLAY, DISPLAY: process.env.DISPLAY, MADS_SPIKE_HIDDEN: "1",
  VITE_ROUTER_URL: `http://127.0.0.1:${r}`,
};
const t0 = Date.now();
const marks = {};
const mark = (k) => { if (!(k in marks)) marks[k] = Date.now() - t0; };
const child = spawn(ELECTRON, [WT, "--no-sandbox", ...(process.env.FLAGS ?? "").split(" ").filter(Boolean), `--remote-debugging-port=${cdp}`], { env, stdio: ["ignore", "pipe", "pipe"] });
child.stdout.on("data", (b) => { const s = b.toString(); if (process.env.SHOW) process.stderr.write("OUT " + s); if (s.includes("services:")) mark("bootstrap_installed"); if (s.includes("mads up: mads up: ready") || s.includes("ready http")) mark("up_ready_line"); });
child.stderr.on("data", (b) => { const s = b.toString(); if (process.env.SHOW) process.stderr.write(s); });
mark("spawned"); child.on("exit", (c, s) => { mark("electron_exit"); console.log("electron exit", c, s, Date.now() - t0); });

async function cdpPage() {
  for (let i = 0; i < 600; i++) {
    try {
      const j = await (await fetch(`http://127.0.0.1:${cdp}/json`)).json();
      const p = j.find((x) => x.type === "page" && x.url.startsWith(`http://127.0.0.1:${r}`));
      if (p) { mark("page_target_with_router_url"); return p; }
    } catch {}
    await new Promise((r) => setTimeout(r, 20));
  }
}
const page = await cdpPage();
if (!page) { try { console.log("targets", JSON.stringify(await (await fetch(`http://127.0.0.1:${cdp}/json`)).json())); } catch (e) { console.log("no cdp", String(e)); } }
let fcp = null;
if (page) {
  const ws = new WebSocket(page.webSocketDebuggerUrl);
  await new Promise((r) => (ws.onopen = r));
  let id = 0; const pend = new Map();
  ws.onmessage = (m) => { const o = JSON.parse(m.data); if (o.id && pend.has(o.id)) pend.get(o.id)(o); };
  const call = (method, params) => new Promise((res) => { const i = ++id; pend.set(i, res); ws.send(JSON.stringify({ id: i, method, params })); });
  for (let i = 0; i < 500; i++) {
    const o = await call("Runtime.evaluate", { expression: "JSON.stringify({o: performance.timeOrigin, nav: performance.getEntriesByType('navigation')[0], rs: document.readyState, kids: (document.getElementById('root')||{childElementCount:-1}).childElementCount, len: document.body ? document.body.innerText.length : -1})", returnByValue: true });
    try {
      const v = JSON.parse(o.result.result.value);
      if (v.kids > 0 && v.len > 20) { fcp = { len: v.len, kids: v.kids }; mark("react_root_rendered"); marks.nav_start_abs = Math.round(v.o - t0); marks.dcl_abs = Math.round(v.o + v.nav.domContentLoadedEventEnd - t0); marks.load_abs = Math.round(v.o + v.nav.loadEventEnd - t0); break; }
    } catch {}
    await new Promise((r) => setTimeout(r, 30));
  }
  ws.close();
}
console.log(JSON.stringify({ ver, marks, fcp }));
child.kill("SIGTERM");
await new Promise((r) => { const t = setTimeout(() => { child.kill("SIGKILL"); r(); }, 12000); child.on("exit", () => { clearTimeout(t); r(); }); });
mark("exited");
console.log("exit_after_ms", marks.exited);
rmSync(work, { recursive: true, force: true });
