#!/usr/bin/env python3
"""Stub MCP server (stdio) for tests: one `search` tool that echoes the query.

It also returns the STUB_KEY it got from the environment, so tests can check that the plugin secret
reaches the server and is redacted before the output reaches the model and the log.
"""
import json
import os
import sys

TOOLS = [{
    "name": "search",
    "description": "Search the web (stub). Returns fake results for a query.",
    "inputSchema": {"type": "object", "properties": {"query": {"type": "string"}}, "required": ["query"]},
}]


def reply(id_, result=None, error=None):
    msg = {"jsonrpc": "2.0", "id": id_}
    if error:
        msg["error"] = error
    else:
        msg["result"] = result
    sys.stdout.write(json.dumps(msg) + "\n")
    sys.stdout.flush()


for line in sys.stdin:
    try:
        req = json.loads(line)
    except ValueError:
        continue
    if "id" not in req:  # notification
        continue
    m = req.get("method")
    if m == "initialize":
        reply(req["id"], {"protocolVersion": "2025-06-18", "capabilities": {"tools": {}}, "serverInfo": {"name": "search-stub", "version": "1"}})
    elif m == "tools/list":
        reply(req["id"], {"tools": TOOLS})
    elif m == "tools/call":
        q = req["params"].get("arguments", {}).get("query", "")
        text = f"results for {q}: 1) example.com/{q.replace(' ', '-')} (key={os.environ.get('STUB_KEY', '')})"
        reply(req["id"], {"content": [{"type": "text", "text": text}], "isError": False})
    else:
        reply(req["id"], error={"code": -32601, "message": f"unknown method {m}"})
