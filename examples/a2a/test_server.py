import unittest

from starlette.testclient import TestClient

from server import app


class TextStatsTest(unittest.TestCase):
    def test_discover_and_send(self):
        with TestClient(app) as client:
            response = client.get("/.well-known/agent-card.json")
            response.raise_for_status()
            card = response.json()
            self.assertEqual(card["skills"][0]["id"], "text-stats")
            interface = card["supportedInterfaces"][0]
            self.assertEqual(interface["protocolBinding"], "JSONRPC")
            self.assertEqual(interface["protocolVersion"], "1.0")
            response = client.post(
                interface["url"],
                headers={"A2A-Version": interface["protocolVersion"]},
                json={
                    "jsonrpc": "2.0",
                    "method": "SendMessage",
                    "id": "test",
                    "params": {"message": {
                        "role": "ROLE_USER",
                        "messageId": "test-message",
                        "parts": [{"text": "hello  世界"}],
                    }},
                },
            )
            response.raise_for_status()
            result = response.json()
            self.assertIn("result", result)
            message = result["result"]["message"]
            self.assertEqual(message["role"], "ROLE_AGENT")
            self.assertEqual(message["parts"][0]["text"], "Words: 2. Characters: 9.")
