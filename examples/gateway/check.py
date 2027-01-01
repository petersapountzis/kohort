"""Run inside the example Planner Pod. Pass --invoke to start one offline PR check."""

import argparse
import json
from pathlib import Path
import ssl
from urllib.request import Request, urlopen

BASE = "https://gateway.kohort-gateway-system.svc"
FILES = Path("/var/run/kohort")
TLS = ssl.create_default_context(cafile=str(FILES / "ca.crt"))
VERSION = "2025-11-25"


def request(path, body=None):
    headers = {
        "Authorization": "Bearer " + (FILES / "token").read_text().strip(),
        "Accept": "application/json, text/event-stream",
    }
    if body is not None:
        headers["Content-Type"] = "application/json"
        headers["MCP-Protocol-Version"] = VERSION
    data = json.dumps(body).encode() if body is not None else None
    with urlopen(Request(BASE + path, data=data, headers=headers), context=TLS, timeout=20) as reply:
        return json.loads(reply.read()) if reply.status != 202 else None


def rpc(method, params, request_id):
    message = {"jsonrpc": "2.0", "method": method, "params": params}
    if request_id is not None:
        message["id"] = request_id
    reply = request("/mcp", message)
    if request_id is None:
        return None
    if not reply or reply.get("id") != request_id or "error" in reply:
        raise RuntimeError(f"{method} failed")
    return reply["result"]


def call(name, arguments, request_id):
    result = rpc("tools/call", {"name": name, "arguments": arguments}, request_id)
    if result.get("isError"):
        raise RuntimeError(result["content"][0]["text"])
    output = result["structuredContent"]
    print(name, json.dumps(output))
    return output


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--invoke", action="store_true", help="submit one new run")
    args = parser.parse_args()
    info = rpc("initialize", {
        "protocolVersion": VERSION,
        "capabilities": {},
        "clientInfo": {"name": "planner", "version": "1"},
    }, 1)
    if info["protocolVersion"] != VERSION:
        raise RuntimeError("Unexpected protocol version")
    rpc("notifications/initialized", {}, None)
    tools = rpc("tools/list", {}, 2)
    print("Tools", [tool["name"] for tool in tools["tools"]])

    result = call("search_agents", {"skill": "check-pr-size", "tag": "review"}, 3)
    if result != request("/v1/agents?skill=check-pr-size&tag=review"):
        raise RuntimeError("HTTP and MCP searches differ")
    matches = [item for item in result["agents"] if item["name"] == "pr-size"]
    if len(matches) != 1:
        raise RuntimeError("Expected permission to invoke pr-size")
    name = matches[0]["name"]
    agent = call("describe_agent", {"name": name}, 4)
    if args.invoke:
        if not agent["available"] or agent["executionMode"] != "OnDemand":
            raise RuntimeError("Agent is unavailable for a run")
        call("invoke_agent", {"name": name, "parameters": {"pullRequest": "kohort#42"}}, 5)


if __name__ == "__main__":
    main()
