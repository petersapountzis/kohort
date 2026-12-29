"""Exercise discovery and JSON-RPC over the example's in-cluster Service."""

import json
from urllib.request import Request, urlopen
from uuid import uuid4

base = "http://text-stats.default.svc.cluster.local/"
with urlopen(base + ".well-known/agent-card.json", timeout=5) as response:
    card = json.load(response)
if "text-stats" not in {s["id"] for s in card["skills"]}:
    raise RuntimeError("Missing text-stats skill")
interface = next(i for i in card["supportedInterfaces"] if i["protocolBinding"] == "JSONRPC")
if interface["url"] != base or interface["protocolVersion"] != "1.0":
    raise RuntimeError(f"Unexpected interface: {interface}")
print(card["name"], interface)
payload = {
    "jsonrpc": "2.0",
    "id": "kohort-check",
    "method": "SendMessage",
    "params": {
        "message": {
            "messageId": str(uuid4()),
            "role": "ROLE_USER",
            "parts": [{"text": "hello kohort"}],
        }
    },
}
request = Request(
    interface["url"],
    data=json.dumps(payload).encode(),
    headers={"Content-Type": "application/json", "A2A-Version": interface["protocolVersion"]},
)
with urlopen(request, timeout=5) as response:
    result = json.load(response)
if "error" in result:
    raise RuntimeError(result["error"])
message = result["result"]["message"]
print(message)
if message["role"] != "ROLE_AGENT" or message["parts"][0]["text"] != "Words: 2. Characters: 12.":
    raise RuntimeError("Unexpected agent response")
