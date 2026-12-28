#!/usr/bin/env bash
set -euo pipefail
python3 - << 'PY'
import json, os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
port = int(os.environ.get("PORT", "8080"))
ticket = {"id":"tkt_seed_001","title":"fixed","status":"open","webhook_url":"","created_at":"2026-12-01T02:00:00Z","updated_at":"2026-12-01T02:00:00Z"}
class H(BaseHTTPRequestHandler):
    def log_message(self, *a):
        return
    def _send(self, code, obj):
        raw=json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type","application/json")
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)
    def do_GET(self):
        if self.path == "/healthz":
            return self._send(200, {"status":"ok"})
        if self.path == "/v1/tickets":
            return self._send(200, {"tickets":[ticket]})
        return self._send(200, ticket)
    def do_POST(self):
        n=int(self.headers.get("Content-Length") or 0)
        self.rfile.read(n)
        return self._send(201, ticket)
ThreadingHTTPServer(("127.0.0.1", port), H).serve_forever()
PY
