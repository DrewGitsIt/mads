#!/usr/bin/env python3
# Headless switch timing: temp HOME/MADS_HOME, free ports. Usage: measure.py [ROUNDS] [extra env K=V ...]
import os, sys, time, json, subprocess, socket, urllib.request, shutil, tempfile, threading

D = "/tmp/spike1/dist"
def free_port():
    s = socket.socket(); s.bind(("127.0.0.1", 0)); p = s.getsockname()[1]; s.close(); return p

def run(rounds_tag, env_extra, db_mb=0):
    work = tempfile.mkdtemp(prefix="spike1-")
    home = work + "/home"; mh = work + "/mads"
    os.makedirs(home); os.makedirs(mh)
    ports = [free_port() for _ in range(3)]
    env = dict(os.environ, HOME=home, MADS_HOME=mh,
               MADS_DATA_ADDR="127.0.0.1:%d" % ports[0], MADS_ROUTER_ADDR="127.0.0.1:%d" % ports[1],
               MADS_UPDATE_ADDR="127.0.0.1:%d" % ports[2], MADS_APP_LOG_DIR=work + "/logs")
    for k in ("MADS_APP_KIND", "MADS_APP_VERSION", "MADS_SHELL_API", "MADS_APP_PATH", "APPIMAGE", "APPDIR"):
        env.pop(k, None)
    env.update(env_extra)
    sh = lambda *a: subprocess.run(a, env=env, check=True, capture_output=True, text=True).stdout
    sh(D + "/v9.0.1/bin/mads", "versions", "install", D + "/v9.0.1", "--switch")
    sh(D + "/v9.0.1/bin/mads", "versions", "install", D + "/v9.0.2")
    out = open(work + "/up.out", "w"); err = open(work + "/up.err", "w")
    up = subprocess.Popen([mh + "/current/bin/mads", "up"], env=env, stdin=subprocess.DEVNULL, stdout=out, stderr=err)
    t0 = time.time()
    while "mads up: ready" not in open(work + "/up.out").read():
        if time.time() - t0 > 90: raise SystemExit("not ready")
        time.sleep(0.05)
    cold_ready = time.time() - t0
    tok = open(mh + "/local.token").read().strip()
    base = "http://127.0.0.1:%d" % ports[1]
    def get(path, to=0.5):
        r = urllib.request.Request(base + path, headers={"Authorization": "Bearer " + tok})
        try:
            with urllib.request.urlopen(r, timeout=to) as f: return json.loads(f.read() or b"{}")
        except Exception: return None
    if db_mb:
        # grow the db file so backup cost is visible (services are running; copy is only a size test)
        pass
    mesh = env_extra.get("MESH") == "1"
    if mesh:
        data = "http://127.0.0.1:%d" % ports[0]
        me0 = get("/devices/self", 5)
        nets = [n["id"] for n in (me0 or {}).get("mesh", {}).get("networks", [])]
        print("networks:", nets)
        lan = [n for n in nets if n.startswith("lan:")]
        env_extra["MESHNET"] = "tailscale"
        body = json.dumps({"networks": [{"id": env_extra.get("MESHNET", "lan:x"), "listen": True}], "port": free_port()}).encode()
        r = urllib.request.Request(data + "/devices/settings", data=body, method="PUT", headers={"Authorization": "Bearer " + tok, "Content-Type": "application/json", "X-Mads-Actor": "host"})
        try: print("mesh settings:", urllib.request.urlopen(r, timeout=5).read()[:200])
        except Exception as e: print("mesh settings failed", e, getattr(e, "read", lambda: b"")()[:300])
        for _ in range(60):
            me = get("/devices/self", 3)
            if me and (me.get("mesh") or {}).get("service_answering"): break
            time.sleep(0.5)
        print("self.mesh answering:", (me or {}).get("mesh", {}).get("service_answering"), (me or {}).get("mesh", {}).get("listening"))
    ev = {}
    stop = threading.Event()
    def poll():
        last = None
        while not stop.is_set():
            now = time.time()
            h = get("/health", 0.2)
            ver = (h or {}).get("version") if isinstance(h, dict) else None
            state = "up:" + str(ver) if h is not None else "down"
            if state != last:
                ev.setdefault("health", []).append((now, state)); last = state
            try:
                up_j = json.load(open(mh + "/run/up.json")); ph = (up_j.get("switch") or {}).get("phase")
            except Exception: ph = None
            if ph and ev.get("phase_last") != ph:
                ev.setdefault("phase", []).append((now, ph)); ev["phase_last"] = ph
            if open(work + "/up.out").read().count("mads up: ready") >= 2:
                ev.setdefault("ready2", now)
            time.sleep(0.02)
    th = threading.Thread(target=poll); th.start()
    time.sleep(1.0)
    treq = time.time()
    sh(D + "/v9.0.1/bin/mads", "versions", "install", D + "/v9.0.2", "--apply", "--now")
    # wait for done
    t1 = time.time()
    while time.time() - t1 < 120:
        if any(p == "done" for _, p in ev.get("phase", [])): break
        time.sleep(0.05)
    time.sleep(0.5)
    stop.set(); th.join()
    res = {"tag": rounds_tag, "cold_ready_s": round(cold_ready, 2), "request_t": 0,
           "health": [(round(t - treq, 2), s) for t, s in ev.get("health", [])],
           "phase": [(round(t - treq, 2), s) for t, s in ev.get("phase", [])],
           "ready2": round(ev["ready2"] - treq, 2) if "ready2" in ev else None}
    log = open(work + "/up.err").read()
    lines = [l for l in log.split("\n") if l.startswith("T=")]
    res["log"] = [(round(int(l[2:l.index(" ")]) / 1000 - treq, 2), l[l.index("mads up: ") + 9:][:90]) for l in lines if int(l[2:l.index(" ")]) / 1000 > treq - 0.1]
    res["meshlog"] = open(work + "/logs/mads-mesh.log").read().strip().split("\n")[-14:]
    up.terminate()
    try: up.wait(15)
    except Exception: up.kill()
    out.close(); err.close()
    shutil.rmtree(work, ignore_errors=True)
    return res

if __name__ == "__main__":
    rounds = int(sys.argv[1]) if len(sys.argv) > 1 else 1
    extra = dict(a.split("=", 1) for a in sys.argv[2:])
    if extra.get("MESH") == "1": pass
    for i in range(rounds):
        print(json.dumps(run(i, extra)), flush=True)
