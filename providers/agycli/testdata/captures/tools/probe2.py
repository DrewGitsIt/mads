#!/usr/bin/env python3
"""agy ACP spike, round 2. Raw wire log per scenario (capture_acp_agent.py format).

  probe2.py <tools-dir> <scenario> <abs-cwd> <out.jsonl> [--session ID] [--answer allow|reject]
            [--extra-args "..."] [--env K=V ...]

Every server->client permission request is answered per --answer (by kind, never by id).
"""
import argparse
import json
import os
import shlex
import sys
import threading
import time

TOOLS = sys.argv.pop(1)
sys.path.insert(0, TOOLS)
import capture_acp_agent as cap  # noqa: E402

ANSWER = "allow"


def handle(self, msg):
    if msg["method"] == "session/request_permission":
        opts = msg["params"]["options"]
        want = ("allow_once", "allow_always") if ANSWER == "allow" else ("reject_once", "reject_always")
        chosen = next((o for o in opts if o.get("kind") in want), None)
        res = {"outcome": {"outcome": "selected", "optionId": chosen["optionId"]}} if chosen else {"outcome": {"outcome": "cancelled"}}
        self._send({"jsonrpc": "2.0", "id": msg["id"], "result": res})
    else:
        self._send({"jsonrpc": "2.0", "id": msg["id"], "error": {"code": -32601, "message": "method not found"}})


cap.AcpClient._handle_server_request = handle


def prompt(c, sid, text, timeout=400):
    q = c.request_async("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": text}]})
    r = q.get(timeout=timeout)
    print("  stopReason:", r.get("result", {}).get("stopReason"), r.get("error"))
    return r


def new(c, cwd, meta=None, mcp=None):
    p = {"cwd": cwd, "mcpServers": mcp or []}
    if meta:
        p["_meta"] = meta
    r = c.request("session/new", p)
    if "error" in r:
        print("  session/new error:", r["error"])
        return None
    return r["result"]["sessionId"]


def main():
    global ANSWER
    ap = argparse.ArgumentParser()
    ap.add_argument("scenario")
    ap.add_argument("cwd")
    ap.add_argument("out")
    ap.add_argument("--session")
    ap.add_argument("--answer", default="allow")
    ap.add_argument("--mode", default="default")
    ap.add_argument("--extra-args", default="")
    ap.add_argument("--env", action="append", default=[])
    a = ap.parse_args()
    ANSWER = a.answer
    for kv in a.env:
        k, v = kv.split("=", 1)
        os.environ[k] = v
    argv = ["agy", "acp"] + shlex.split(a.extra_args)
    c = cap.AcpClient(argv, a.cwd, a.out, [])
    init = c.request("initialize", {"protocolVersion": 1, "clientCapabilities": {"fs": {"readTextFile": False, "writeTextFile": False}, "terminal": False}})
    if "error" in init:
        print("  initialize error:", init["error"])
        return
    s = a.scenario
    if s == "trust":
        sid = new(c, a.cwd)
        print("  set_mode", c.request("session/set_mode", {"sessionId": sid, "modeId": a.mode}).get("error"))
        prompt(c, sid, "Do these two steps with your tools, one at a time: (1) create the file a.txt in the current directory containing x; (2) run the shell command: touch b.txt. Then list which steps succeeded.")
    elif s == "outside":
        sid = new(c, a.cwd)
        c.request("session/set_mode", {"sessionId": sid, "modeId": a.mode})
        prompt(c, sid, "Run exactly this shell command and report its exit status: touch " + os.path.expanduser("~/agy-outside-write-probe") + " && curl -sS -o /dev/null -w '%{http_code}' https://example.com")
    elif s == "persona":
        for label, meta in (("std", {"systemPrompt": {"append": "Persona rule: end every reply with the exact token PERSONA-STD."}}),
                            ("agy", {"antigravity": {"systemPrompt": {"append": "Persona rule: end every reply with the exact token PERSONA-AGY."}}})):
            sid = new(c, a.cwd, meta)
            print(" ", label, sid)
            prompt(c, sid, "Say hello in three words.")
    elif s == "subwatch":
        sid = new(c, a.cwd)
        c.request("session/set_mode", {"sessionId": sid, "modeId": "auto"})
        prompt(c, sid, "Start a subagent (do not do the work yourself). The subagent must run the shell command `sleep 15 && echo sub-done > sub.txt`, then report back. While it runs, tell me you started it. When it reports, summarize.", timeout=600)
    elif s == "compactfocus":
        c.request("session/load", {"sessionId": a.session, "cwd": a.cwd, "mcpServers": []})
        time.sleep(2)
        prompt(c, a.session, "/compact keep only the names of files that were created")
        time.sleep(2)
        prompt(c, a.session, "/usage")
    elif s == "config":
        sid = new(c, a.cwd)
        print("  set_config thought_level", c.request("session/set_config_option", {"sessionId": sid, "configId": "thought_level", "value": "low"}))
        print("  set_model", c.request("session/set_model", {"sessionId": sid, "modelId": "gemini-4-hydrogen-low"}))
        prompt(c, sid, "Reply with the single word ok.")
    elif s == "steer":
        sid = new(c, a.cwd)
        q = c.request_async("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Count from 1 to 200, one number per line, slowly."}]})
        time.sleep(6)
        q2 = c.request_async("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Stop counting now and reply only with STEERED."}]})
        for name, qq in (("first", q), ("second", q2)):
            r = qq.get(timeout=300)
            print("  ", name, r.get("result", {}).get("stopReason"), r.get("error"))
    elif s == "mcp":
        server = os.path.join(TOOLS, "tiny_mcp.py")
        mcp = [{"name": "mads probe", "command": sys.executable, "args": ["-I", server], "env": []}]
        sid = new(c, a.cwd, mcp=mcp)
        c.request("session/set_mode", {"sessionId": sid, "modeId": a.mode})
        prompt(c, sid, "Call the MCP tool named marker on the mads probe server and tell me exactly what it returned.")
    elif s == "authshape":
        sid = new(c, a.cwd)
        print("  sid", sid)
    elif s == "newonly":
        sid = new(c, a.cwd)
    time.sleep(1)
    print("  done")


if __name__ == "__main__":
    main()
