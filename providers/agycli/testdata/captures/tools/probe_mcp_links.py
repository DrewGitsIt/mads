#!/usr/bin/env python3
"""agy MCP naming probe (increment 4): a stdio server named mads-links, one prompt calling its echo tool.

  probe_mcp_links.py <tools-dir> <abs-cwd> <out.jsonl> [eager-server]

With eager-server set, session/new carries _meta.antigravity.eagerMcpServers: [eager-server].
Permission requests are answered allow_once, by kind. Raw logs go through sanitize.py before committing.
"""
import os, sys, time, json
TOOLS = sys.argv[1]
sys.path.insert(0, TOOLS)
import capture_acp_agent as cap

def handle(self, msg):
    if msg["method"] == "session/request_permission":
        opts = msg["params"]["options"]
        chosen = next((o for o in opts if o.get("kind") in ("allow_once",)), None)
        res = {"outcome": {"outcome": "selected", "optionId": chosen["optionId"]}} if chosen else {"outcome": {"outcome": "cancelled"}}
        self._send({"jsonrpc": "2.0", "id": msg["id"], "result": res})
    else:
        self._send({"jsonrpc": "2.0", "id": msg["id"], "error": {"code": -32601, "message": "method not found"}})
cap.AcpClient._handle_server_request = handle

cwd, out = sys.argv[2], sys.argv[3]
eager = sys.argv[4] if len(sys.argv) > 4 else ""
c = cap.AcpClient([os.path.expanduser("~/.local/bin/agy"), "acp"], cwd, out, [])
c.request("initialize", {"protocolVersion": 1, "clientCapabilities": {"fs": {"readTextFile": False, "writeTextFile": False}, "terminal": False}})
server = os.path.join(TOOLS, "tiny_mcp.py")
p = {"cwd": cwd, "mcpServers": [{"name": "mads-links", "command": sys.executable, "args": ["-I", server], "env": []}]}
if eager:
    p["_meta"] = {"antigravity": {"eagerMcpServers": [eager]}}
r = c.request("session/new", p)
print("new:", "error" in r and r["error"])
sid = r["result"]["sessionId"]
print("set_model", c.request("session/set_model", {"sessionId": sid, "modelId": "gemini-4-hydrogen-low"}).get("error"))
q = c.request_async("session/prompt", {"sessionId": sid, "prompt": [{"type": "text", "text": "Call the MCP tool named echo on the mads-links server with text \"hi-there\" and tell me exactly what it returned."}]})
print("stop:", q.get(timeout=300).get("result"))
time.sleep(1)
try:
    c.close(sid)
except Exception as e:
    print("close", e)
print("done")
