#!/usr/bin/env python3
# Author: Patrick Munis at newwave
"""CEZE test receiver for the appeals end-to-end harness (scripts/dast/appeals-e2e.sh).

Stands in for the external CEZE review system: accepts the worker's multipart
packet POST, persists the raw body under $CEZE_STORE (default
<tmpdir>/appeals-e2e/ceze), and answers with the receipt contract
({"receipt": "CZ-..."}). Not platform code — a disposable verification fixture.
"""
import json
import os
import tempfile
import time
from http.server import BaseHTTPRequestHandler, HTTPServer

PORT = int(os.environ.get("CEZE_PORT", "8099"))
STORE = os.environ.get("CEZE_STORE") or os.path.join(
    tempfile.gettempdir(), "appeals-e2e", "ceze")


class Handler(BaseHTTPRequestHandler):
    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(length)
        stamp = time.strftime("%Y%m%d-%H%M%S")
        name = f"packet-{stamp}-{int(time.time() * 1000) % 1000}.bin"
        with open(os.path.join(STORE, name), "wb") as fh:
            fh.write(body)
        receipt = f"CZ-{stamp}"
        with open(os.path.join(STORE, "receipts.log"), "a") as fh:
            fh.write(json.dumps({
                "path": self.path, "receipt": receipt, "bytes": length,
                "ctype": self.headers.get("Content-Type", ""),
            }) + "\n")
        payload = json.dumps({"receipt": receipt, "status": "accepted"}).encode()
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(payload)))
        self.end_headers()
        self.wfile.write(payload)

    def log_message(self, *args):
        pass


if __name__ == "__main__":
    os.makedirs(STORE, exist_ok=True)
    print(f"ceze-receiver listening on 127.0.0.1:{PORT}, store {STORE}", flush=True)
    HTTPServer(("127.0.0.1", PORT), Handler).serve_forever()
