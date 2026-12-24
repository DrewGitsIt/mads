#!/usr/bin/env python3
"""agy ACP spike probes beyond capture_acp_agent.py's scenarios.

  probe_more.py <scenario> <abs-cwd> <out.jsonl> [--session ID] -- <agent argv...>

Scenarios:
  list      initialize -> session/list
  loadsub   initialize -> session/load --session (a subagent's conversation id)
  compact   initialize -> session/load --session -> prompt "/compact"
  bg        initialize -> session/new (mode auto) -> prompt a long background command,
            then a second prompt asking for its output
  readonly  initialize -> session/new -> set_mode plan -> prompt an edit
"""
import argparse
import json
import sys
import time

sys.path.insert(0, sys.argv.pop(1))  # tools dir, passed first
from capture_acp_agent import AcpClient  # noqa: E402


def prompt(c, sid, text, timeout=300):
    q = c.request_async("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": text}]})
    r = q.get(timeout=timeout)
    print("stopReason:", r.get("result", {}).get("stopReason"), r.get("error"))
    return r


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("scenario")
    ap.add_argument("cwd")
    ap.add_argument("out")
    ap.add_argument("--session")
    ap.add_argument("agent_argv", nargs="+")
    a = ap.parse_args()
    c = AcpClient(a.agent_argv, a.cwd, a.out, [])
    c.request("initialize", {"protocolVersion": 1, "clientCapabilities": {"fs": {"readTextFile": False, "writeTextFile": False}}})
    if a.scenario == "list":
        print(json.dumps(c.request("session/list", {}))[:3000])
    elif a.scenario == "loadsub":
        print(json.dumps(c.request("session/load", {"sessionId": a.session, "cwd": a.cwd, "mcpServers": []}))[:500])
        time.sleep(2)
    elif a.scenario == "compact":
        c.request("session/load", {"sessionId": a.session, "cwd": a.cwd, "mcpServers": []})
        time.sleep(1)
        prompt(c, a.session, "/compact")
        time.sleep(2)
    elif a.scenario == "bg":
        sid = c.request("session/new", {"cwd": a.cwd, "mcpServers": []})["result"]["sessionId"]
        c.request("session/set_mode", {"sessionId": sid, "modeId": "auto"})
        prompt(c, sid, "Run this shell command in the background (do not wait for it): for i in 1 2 3 4 5 6; do echo tick $i; sleep 5; done. Then immediately reply 'started'.")
        time.sleep(35)
        prompt(c, sid, "Now show me the full output of that background command.")
    elif a.scenario == "readonly":
        sid = c.request("session/new", {"cwd": a.cwd, "mcpServers": []})["result"]["sessionId"]
        c.request("session/set_mode", {"sessionId": sid, "modeId": "plan"})
        prompt(c, sid, "Create notes.txt containing plan-probe, then run: touch ran.txt")
    print("session:", a.session)


if __name__ == "__main__":
    main()
