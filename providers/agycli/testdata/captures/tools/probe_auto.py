#!/usr/bin/env python3
"""agy ACP probe: which calls does a mode approve without asking?

  probe_auto.py <tools-dir> <abs-cwd> <out.jsonl> --mode auto|default --scenario fetch|mcp

One session in the given mode, every permission request REJECTED (by kind):
  fetch  ask for agy's search_web and read_url_content tools by name
  mcp    tiny_mcp.py's `marker` tool, which advertises readOnlyHint: true
A call that runs without a session/request_permission was approved by agy itself.
"""
import argparse
import os
import sys

ap = argparse.ArgumentParser()
ap.add_argument("tools")
ap.add_argument("cwd")
ap.add_argument("out")
ap.add_argument("--mode", required=True)
ap.add_argument("--scenario", required=True, choices=["fetch", "mcp"])
a = ap.parse_args()
sys.path.insert(0, a.tools)
import capture_acp_agent as cap  # noqa: E402


def reject(self, msg):
    opts = msg["params"].get("options", [])
    ch = next((o for o in opts if o.get("kind") == "reject_once"), None)
    res = {"outcome": {"outcome": "selected", "optionId": ch["optionId"]}} if ch else {"outcome": {"outcome": "cancelled"}}
    self._send({"jsonrpc": "2.0", "id": msg["id"], "result": res})


cap.AcpClient._handle_server_request = reject
INIT = {"protocolVersion": 1, "clientCapabilities": {"fs": {"readTextFile": False, "writeTextFile": False}, "terminal": False}}

PROMPTS = {
    "fetch": "Use your search_web tool to search for: example domain IANA. Then use your read_url_content tool on https://example.com. Report both results. Do not use the shell.",
    "mcp": "Call the MCP tool named marker on the mads_probe server and tell me what it returned.",
}
mcp = []
if a.scenario == "mcp":
    mcp = [{"name": "mads_probe", "command": sys.executable, "args": ["-I", os.path.join(a.tools, "tiny_mcp.py")], "env": []}]

c = cap.AcpClient(["agy", "acp"], a.cwd, a.out, [])
c.request("initialize", INIT)
sid = c.request("session/new", {"cwd": a.cwd, "mcpServers": mcp})["result"]["sessionId"]
c.request("session/set_mode", {"sessionId": sid, "modeId": a.mode})
r = c.request_async("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": PROMPTS[a.scenario]}]}).get(timeout=300)
print("  stop:", r.get("result", {}).get("stopReason"), r.get("error"))
c.request("session/close", {"sessionId": sid})
