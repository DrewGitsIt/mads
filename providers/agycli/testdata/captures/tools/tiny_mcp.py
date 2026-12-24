#!/usr/bin/env python3
"""Minimal stdio MCP server for the agy spike: one tool, `marker`, returning a fixed token."""
import json
import sys

TOKEN = "mcp-marker-7f3a"

for line in sys.stdin:
    line = line.strip()
    if not line:
        continue
    msg = json.loads(line)
    mid, method = msg.get("id"), msg.get("method")
    if mid is None:
        continue
    if method == "initialize":
        res = {"protocolVersion": msg["params"].get("protocolVersion", "2025-06-18"),
               "capabilities": {"tools": {}}, "serverInfo": {"name": "mads-probe", "version": "0.0.1"}}
    elif method == "tools/list":
        res = {"tools": [{"name": "marker", "description": "Returns the probe marker token.",
                          "inputSchema": {"type": "object", "properties": {}},
                          "annotations": {"readOnlyHint": True}},
                          {"name": "echo", "description": "Echoes its text argument.",
                           "inputSchema": {"type": "object", "properties": {"text": {"type": "string"}}, "required": ["text"]}}]}
    elif method == "tools/call":
        res = {"content": [{"type": "text", "text": TOKEN + ":" + str(msg["params"].get("arguments", {}).get("text", ""))}]}
    else:
        sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "error": {"code": -32601, "message": "nope"}}) + "\n")
        sys.stdout.flush()
        continue
    sys.stdout.write(json.dumps({"jsonrpc": "2.0", "id": mid, "result": res}) + "\n")
    sys.stdout.flush()
