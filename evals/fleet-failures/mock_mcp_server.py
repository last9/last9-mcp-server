#!/usr/bin/env python3
"""Minimal stdio MCP server (JSON-RPC 2.0) for fleet-failure tool-selection evals."""

from __future__ import annotations

import json
import os
import sys


def send(msg: dict) -> None:
    sys.stdout.write(json.dumps(msg) + "\n")
    sys.stdout.flush()


def load_scenario() -> dict:
    path = os.environ.get("MOCK_MCP_SCENARIO", "")
    if not path or not os.path.exists(path):
        return {"instructions": "", "tools": [], "responses": {}}
    with open(path) as fh:
        return json.load(fh)


def log_call(name: str, arguments: dict) -> None:
    log_path = os.environ.get("MOCK_MCP_LOG", "")
    if not log_path:
        return
    with open(log_path, "a") as fh:
        fh.write(json.dumps({"name": name, "arguments": arguments}) + "\n")


def main() -> int:
    scenario = load_scenario()
    instructions = scenario.get("instructions", "")
    tools = scenario.get("tools", [])
    responses = scenario.get("responses", {})

    for line in sys.stdin:
        line = line.strip()
        if not line:
            continue
        try:
            req = json.loads(line)
        except json.JSONDecodeError:
            continue

        method = req.get("method")
        req_id = req.get("id")
        params = req.get("params") or {}

        if method == "initialize":
            proto = params.get("protocolVersion", "2024-11-05")
            send({
                "jsonrpc": "2.0",
                "id": req_id,
                "result": {
                    "protocolVersion": proto,
                    "capabilities": {"tools": {}},
                    "serverInfo": {"name": "mock-last9-mcp", "version": "1.0.0"},
                    "instructions": instructions,
                },
            })
        elif method == "notifications/initialized":
            continue
        elif method == "tools/list":
            send({
                "jsonrpc": "2.0",
                "id": req_id,
                "result": {"tools": tools},
            })
        elif method == "tools/call":
            name = params.get("name", "")
            arguments = params.get("arguments") or {}
            log_call(name, arguments)
            resp = responses.get(name, {"ok": True, "tool": name})
            text = resp if isinstance(resp, str) else json.dumps(resp)
            send({
                "jsonrpc": "2.0",
                "id": req_id,
                "result": {
                    "content": [{"type": "text", "text": text}],
                    "isError": False,
                },
            })
        elif method == "ping":
            send({"jsonrpc": "2.0", "id": req_id, "result": {}})
        elif req_id is not None:
            send({
                "jsonrpc": "2.0",
                "id": req_id,
                "error": {"code": -32601, "message": f"Method not found: {method}"},
            })

    return 0


if __name__ == "__main__":
    raise SystemExit(main())
