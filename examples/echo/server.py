"""Small HTTP echo server for local Kohort deployments."""

import json
import socket
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class EchoHandler(BaseHTTPRequestHandler):
    def do_GET(self):
        self.respond("")

    def do_POST(self):
        try:
            length = int(self.headers.get("Content-Length", ""))
        except ValueError:
            self.send_error(411)
            return
        if not 0 <= length <= 65536:
            self.send_error(413)
            return
        self.respond(self.rfile.read(length).decode("utf-8", errors="replace"))

    def respond(self, body):
        data = json.dumps({
            "pod": socket.gethostname(),
            "version": "v2",
            "method": self.command,
            "path": self.path,
            "body": body,
        }).encode() + b"\n"
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)


if __name__ == "__main__":
    ThreadingHTTPServer(("0.0.0.0", 8080), EchoHandler).serve_forever()
