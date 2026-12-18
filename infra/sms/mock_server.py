#!/usr/bin/env python3
"""Local SMS provider stub for CI.

It issues country-matched numbers, keeps one code per allocation, and lets the
workflow read the code back and release the number. A real provider
(sms-activate) is selected by SMS_PROVIDER=real and is not used here.
"""
import argparse
import json
import random
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from urllib.parse import parse_qs, urlparse

PREFIXES = {
    "US": "+1206",
    "GB": "+4477",
    "DE": "+4915",
    "CA": "+1437",
    "AU": "+6149",
    "PK": "+9230",
}

lock = threading.Lock()
allocations = {}
used_numbers = set()


def new_number(country):
    prefix = PREFIXES.get(country, "+1206")
    while True:
        digits = "".join(str(random.randint(0, 9)) for _ in range(7))
        number = prefix + digits
        if number not in used_numbers:
            used_numbers.add(number)
            return number


class Handler(BaseHTTPRequestHandler):
    def reply(self, payload, status=200):
        body = json.dumps(payload).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        parsed = urlparse(self.path)
        query = parse_qs(parsed.query)
        if parsed.path == "/health":
            self.reply({"ok": True})
            return
        if parsed.path == "/allocate":
            country = (query.get("country", ["US"])[0] or "US").upper()
            with lock:
                allocation_id = str(random.randint(100000, 999999))
                allocations[allocation_id] = {
                    "number": new_number(country),
                    "country": country,
                    "code": "".join(str(random.randint(0, 9)) for _ in range(6)),
                    "at": time.time(),
                }
                record = allocations[allocation_id]
            self.reply({"id": allocation_id, "number": record["number"], "country": country})
            return
        if parsed.path == "/inbox":
            allocation_id = query.get("id", [""])[0]
            record = allocations.get(allocation_id)
            if not record:
                self.reply({"error": "unknown id"}, 404)
                return
            self.reply({"id": allocation_id, "code": record["code"], "country": record["country"]})
            return
        if parsed.path == "/release":
            allocation_id = query.get("id", [""])[0]
            with lock:
                allocations.pop(allocation_id, None)
            self.reply({"released": allocation_id})
            return
        self.reply({"error": "not found"}, 404)

    def log_message(self, fmt, *args):
        print("%s %s" % (self.address_string(), fmt % args), flush=True)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--port", type=int, default=8899)
    args = parser.parse_args()
    server = ThreadingHTTPServer(("0.0.0.0", args.port), Handler)
    print("sms stub listening on %d" % args.port, flush=True)
    server.serve_forever()


if __name__ == "__main__":
    main()