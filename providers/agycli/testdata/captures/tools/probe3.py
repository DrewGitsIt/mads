#!/usr/bin/env python3
"""agy ACP spike, round 3: persona across load, fork, cwd change on load.

  probe3.py <tools-dir> <scenario> <abs-cwd> <out.jsonl> [--cwd2 DIR]

  persona-load  new(+append) -> prompt -> close; fresh process: load WITHOUT _meta -> prompt;
                load WITH a different append -> prompt
  fork          new -> prompt "remember ALPHA" -> fork -> prompt in fork "remember BETA";
                prompt original "what did I ask you to remember?"
  reroot        new in cwd -> prompt (pwd) -> close; fresh process: load with --cwd2 -> prompt (pwd + write)
"""
import argparse
import json
import sys
import time

TOOLS = sys.argv.pop(1)
sys.path.insert(0, TOOLS)
import capture_acp_agent as cap  # noqa: E402

INIT = {"protocolVersion": 1, "clientCapabilities": {"fs": {"readTextFile": False, "writeTextFile": False}, "terminal": False}}


def allow(self, msg):
    opts = msg["params"].get("options", [])
    ch = next((o for o in opts if o.get("kind") == "allow_once"), None)
    res = {"outcome": {"outcome": "selected", "optionId": ch["optionId"]}} if ch else {"outcome": {"outcome": "cancelled"}}
    self._send({"jsonrpc": "2.0", "id": msg["id"], "result": res})


cap.AcpClient._handle_server_request = allow


def client(cwd, out):
    c = cap.AcpClient(["agy", "acp"], cwd, out, [])
    c.request("initialize", INIT)
    return c


def prompt(c, sid, text):
    r = c.request_async("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": text}]}).get(timeout=300)
    print("  prompt ->", r.get("result", {}).get("stopReason"), r.get("error"))


def meta(tok):
    return {"antigravity": {"systemPrompt": {"append": "Persona rule: end every reply with the exact token %s." % tok}}}


def close(c, sid):
    c.request("session/close", {"sessionId": sid})
    c.proc.stdin.close()
    c.proc.wait(timeout=30)


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("scenario")
    ap.add_argument("cwd")
    ap.add_argument("out")
    ap.add_argument("--cwd2")
    a = ap.parse_args()
    if a.scenario == "persona-load":
        c = client(a.cwd, a.out + ".1")
        sid = c.request("session/new", {"cwd": a.cwd, "mcpServers": [], "_meta": meta("TOKEN-ONE")})["result"]["sessionId"]
        prompt(c, sid, "Say hello in three words.")
        close(c, sid)
        c = client(a.cwd, a.out + ".2")
        print("  load bare", c.request("session/load", {"sessionId": sid, "cwd": a.cwd, "mcpServers": []}).get("error"))
        time.sleep(1)
        prompt(c, sid, "Say goodbye in three words.")
        close(c, sid)
        c = client(a.cwd, a.out + ".3")
        print("  load meta", c.request("session/load", {"sessionId": sid, "cwd": a.cwd, "mcpServers": [], "_meta": meta("TOKEN-TWO")}).get("error"))
        time.sleep(1)
        prompt(c, sid, "Say thanks in three words.")
        close(c, sid)
    elif a.scenario == "fork":
        c = client(a.cwd, a.out)
        sid = c.request("session/new", {"cwd": a.cwd, "mcpServers": []})["result"]["sessionId"]
        prompt(c, sid, "Remember the word ALPHA. Reply only ok.")
        r = c.request("session/fork", {"sessionId": sid, "cwd": a.cwd, "mcpServers": []})
        print("  fork ->", json.dumps(r)[:300])
        fid = r.get("result", {}).get("sessionId")
        if fid:
            prompt(c, fid, "Also remember the word BETA. Then list every word I asked you to remember.")
            prompt(c, sid, "List every word I asked you to remember.")
        close(c, sid)
    elif a.scenario == "reroot":
        c = client(a.cwd, a.out + ".1")
        sid = c.request("session/new", {"cwd": a.cwd, "mcpServers": []})["result"]["sessionId"]
        c.request("session/set_mode", {"sessionId": sid, "modeId": "default"})
        prompt(c, sid, "Run the shell command pwd and tell me its output.")
        close(c, sid)
        c = client(a.cwd2, a.out + ".2")
        print("  load in cwd2", c.request("session/load", {"sessionId": sid, "cwd": a.cwd2, "mcpServers": []}).get("error"))
        time.sleep(1)
        c.request("session/set_mode", {"sessionId": sid, "modeId": "default"})
        prompt(c, sid, "Run pwd again, then create here.txt in the current directory containing moved. Report both.")
        close(c, sid)
    print("  done")


if __name__ == "__main__":
    main()
