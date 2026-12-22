"""Per-profile gateway. SOCKS5 is the only external transport, including DNS."""
import ipaddress
import http.client
import json
import os
import select
import socket
import socketserver
import ssl
import re
import struct
import subprocess
import sys
import threading
import time
from datetime import datetime, timezone


_REDACT_PATTERNS = [
    (re.compile(r"(?i)bearer\s+[A-Za-z0-9._\-]+"), "Bearer [REDACTED]"),
    (re.compile(r"fleet_sa_[A-Za-z0-9]+"), "[REDACTED]"),
    (re.compile(r"(?i)(password|passwd|secret|token|api_key|proxy_password)\s*[=:]\s*[^ \t\r\n,;]+"), r"\1=[REDACTED]"),
]
_SENSITIVE_KEYS = {"password", "passwd", "secret", "token", "api_key", "proxy_password", "username", "credential", "authorization"}


def _redact(text):
    for pattern, replacement in _REDACT_PATTERNS:
        text = pattern.sub(replacement, text)
    return text


def _redact_value(value):
    if isinstance(value, dict):
        return {key: ("[REDACTED]" if str(key).lower() in _SENSITIVE_KEYS else _redact_value(item))
                for key, item in value.items()}
    if isinstance(value, (list, tuple)):
        return [_redact_value(item) for item in value]
    if isinstance(value, str):
        return _redact(value)
    return value


def log_event(level, message, **context):
    print(json.dumps({"timestamp": datetime.now(timezone.utc).isoformat(), "level": level,
                      "component": "gateway", "device_id": os.environ.get("PROFILE_ID", ""),
                      "message": _redact(str(message)), "context": _redact_value(context)}), file=sys.stderr, flush=True)


def read_exact(sock, size):
    result = bytearray()
    while len(result) < size:
        chunk = sock.recv(size - len(result))
        if not chunk:
            raise OSError("connection closed")
        result.extend(chunk)
    return bytes(result)


class IdentityMismatch(OSError):
    def __init__(self, observed_ip):
        super().__init__("egress identity verification rejected")
        self.observed_ip = observed_ip


class Gateway:
    def __init__(self, slot, config):
        self.address = f"10.0.{slot}.1"
        self.phone = f"10.0.{slot}.2"
        self.interface = f"zelo{slot}g"
        self.proxy = (str(ipaddress.IPv4Address(config["proxy_ip"])), int(config["proxy_port"]))
        self.dns = str(ipaddress.IPv4Address(config["dns_ip"]))
        self.username = config.get("username", "").encode()
        self.password = config.get("password", "").encode()
        if not 1 <= self.proxy[1] <= 65535 or len(self.username) > 255 or len(self.password) > 255:
            raise ValueError("invalid gateway configuration")
        if bool(self.username) != bool(self.password):
            raise ValueError("incomplete SOCKS authentication")
        self.healthy = threading.Event()
        self.last_healthy = 0.0
        self.last_latency_ms = 0.0
        self.verifier = config if os.environ.get("VERIFY_EGRESS") == "1" or config.get("verification_ip") else None
        self.ever_healthy = False
        self.last_verification = 0.0
        self.identity_leak = False
        self.observed_egress_ip = ""
        self.worker_liveness_file = os.environ.get("WORKER_LIVENESS_FILE")
        self.worker_liveness_ttl = int(os.environ.get("WORKER_LIVENESS_TTL", "15"))
        self.worker_liveness_lost = False

    def worker_alive(self):
        if not self.worker_liveness_file:
            return True
        if self.worker_liveness_lost:
            return False
        try:
            age = time.time() - os.stat(self.worker_liveness_file).st_mtime
            alive = 0 <= age <= self.worker_liveness_ttl
        except OSError:
            alive = False
        if not alive and self.ever_healthy:
            # A runtime that lost its backend lease channel needs teardown;
            # a later worker restart must not silently reopen its egress.
            self.worker_liveness_lost = True
            self.healthy.clear()
        return alive

    def is_healthy(self):
        return self.worker_alive() and self.healthy.is_set() and time.monotonic() - self.last_healthy <= 10

    def verify_egress(self):
        config = self.verifier
        host = config["verification_host"]
        path = config["verification_path"]
        ip = str(ipaddress.IPv4Address(config["verification_ip"]))
        if not re.fullmatch(r"[A-Za-z0-9.-]+", host) or not path.startswith("/") or any(c.isspace() for c in path):
            raise OSError("invalid egress verifier")
        context = ssl.create_default_context(cadata=config.get("verification_ca_pem"))
        try:
            with self.connect(ip, 443) as sock:
                with context.wrap_socket(sock, server_hostname=host) as secure:
                    secure.sendall(f"GET {path} HTTP/1.1\r\nHost: {host}\r\nAccept: application/json\r\nConnection: close\r\n\r\n".encode("ascii"))
                    response = http.client.HTTPResponse(secure)
                    response.begin()
                    body = response.read(8193)
                    if response.status != 200 or len(body) > 8192:
                        raise OSError("egress verifier response invalid")
                    observed = json.loads(body)
                    if not isinstance(observed, dict):
                        raise OSError("egress verifier response invalid")
                    observed_ip = str(ipaddress.IPv4Address(observed.get("egress_ip", "")))
                    if (observed_ip != config["egress_ip"] or observed.get("country_code") != config["country_code"] or
                            observed.get("dns_country_code") != config["country_code"]):
                        raise IdentityMismatch(observed_ip)
                    for optional_layer in ("gps_country_code", "timezone_country_code", "locale_country_code"):
                        if optional_layer in observed and observed[optional_layer] != config["country_code"]:
                            raise IdentityMismatch(observed_ip)
        except IdentityMismatch:
            raise
        except (ValueError, http.client.HTTPException, OSError) as error:
            log_event("warn", "gateway HTTPS egress verification failed")
            raise OSError("egress identity could not be verified") from error

    def connect(self, address, port):
        sock = socket.create_connection(self.proxy, timeout=3)
        try:
            method = 2 if self.username else 0
            sock.sendall(bytes([5, 1, method]))
            if read_exact(sock, 2) != bytes([5, method]):
                raise OSError("SOCKS negotiation failed")
            if method == 2:
                sock.sendall(bytes([1, len(self.username)]) + self.username + bytes([len(self.password)]) + self.password)
                if read_exact(sock, 2) != b"\x01\x00":
                    raise OSError("SOCKS authentication failed")
            sock.sendall(b"\x05\x01\x00\x01" + socket.inet_aton(address) + struct.pack("!H", port))
            header = read_exact(sock, 4)
            if header[:3] != b"\x05\x00\x00":
                raise OSError("SOCKS connection refused")
            if header[3] == 1:
                read_exact(sock, 4)
            elif header[3] == 4:
                read_exact(sock, 16)
            elif header[3] == 3:
                read_exact(sock, read_exact(sock, 1)[0])
            else:
                raise OSError("invalid SOCKS reply")
            read_exact(sock, 2)
            return sock
        except Exception:
            sock.close()
            raise

    def resolve(self, query):
        with self.connect(self.dns, 53) as sock:
            sock.sendall(struct.pack("!H", len(query)) + query)
            reply = read_exact(sock, struct.unpack("!H", read_exact(sock, 2))[0])
            if len(reply) < 12 or reply[:2] != query[:2] or not reply[2] & 128:
                raise OSError("invalid DNS response")
            return reply

    def update_health(self):
        # Query through the same SOCKS and resolver used by application DNS.
        query = b"\x01\x00\x01\x00\x00\x01\x00\x00\x00\x00\x00\x00\x07example\x03com\x00\x00\x01\x00\x01"
        last_failure = None
        while True:
            try:
                if not self.worker_alive():
                    raise OSError("worker backend heartbeat unavailable")
                started = time.monotonic()
                reply = self.resolve(query)
                latency_ms = (time.monotonic() - started) * 1000
                if reply[3] & 15 or reply[6:8] == b"\x00\x00":
                    raise OSError("DNS canary failed")
                if self.verifier and (not self.is_healthy() or time.monotonic() - self.last_verification >= 10):
                    self.verify_egress()
                    self.last_verification = time.monotonic()
                self.last_healthy = time.monotonic()
                self.last_latency_ms = latency_ms
                self.healthy.set()
                self.ever_healthy = True
                if last_failure is not None:
                    log_event("info", "gateway upstream DNS canary recovered")
                last_failure = None
            except IdentityMismatch as error:
                self.healthy.clear()
                if self.ever_healthy:
                    self.observed_egress_ip = error.observed_ip
                    self.identity_leak = True
                    log_event("error", "verified identity mismatch; egress disabled")
                    return
                log_event("warn", "gateway identity rejected before readiness")
            except OSError as error:
                self.healthy.clear()
                failure = type(error).__name__ + ":" + str(getattr(error, "errno", None))
                if failure != last_failure:
                    log_event("warn", "gateway upstream DNS canary failure", reason=failure)
                last_failure = failure
            time.sleep(2)

    def firewall(self):
        def ipt(*args):
            subprocess.run(["iptables", *args], check=True)

        # Never forward packets. All external connections originate from the
        # gateway process and are restricted to the approved SOCKS endpoint.
        for chain in ("INPUT", "OUTPUT", "FORWARD"):
            ipt("-P", chain, "DROP")
            subprocess.run(["ip6tables", "-P", chain, "DROP"], check=True)
        for chain, interface in (("INPUT", "-i"), ("OUTPUT", "-o")):
            ipt("-A", chain, interface, "lo", "-j", "ACCEPT")
        ipt("-A", "OUTPUT", "-d", self.proxy[0], "-p", "tcp", "--dport", str(self.proxy[1]), "-j", "ACCEPT")
        ipt("-A", "INPUT", "-i", "eth0", "-s", self.proxy[0], "-p", "tcp", "--sport", str(self.proxy[1]), "-j", "ACCEPT")
        ipt("-A", "OUTPUT", "-o", self.interface, "-d", self.phone, "-p", "tcp", "-j", "ACCEPT")
        ipt("-A", "OUTPUT", "-o", self.interface, "-d", self.phone, "-p", "udp", "--sport", "53", "-j", "ACCEPT")
        ipt("-A", "INPUT", "-i", self.interface, "-s", self.phone, "-p", "tcp", "--sport", "5555", "-j", "ACCEPT")
        ipt("-A", "INPUT", "-i", self.interface, "-p", "udp", "--sport", "68", "--dport", "67", "-j", "ACCEPT")
        ipt("-A", "OUTPUT", "-o", self.interface, "-p", "udp", "--sport", "67", "--dport", "68", "-j", "ACCEPT")
        for protocol, port in (("udp", "53"), ("tcp", "53"), ("tcp", "12345"), ("tcp", "8080")):
            ipt("-A", "INPUT", "-i", self.interface, "-s", self.phone, "-p", protocol, "--dport", port, "-j", "ACCEPT")
        bridge_host = subprocess.check_output(["ip", "route", "show", "default"], text=True).split()[2]
        ipt("-A", "INPUT", "-i", "eth0", "-s", bridge_host, "-p", "tcp", "--dport", "5555", "-j", "ACCEPT")
        ipt("-A", "OUTPUT", "-o", "eth0", "-d", bridge_host, "-p", "tcp", "--sport", "5555", "-j", "ACCEPT")
        # DNAT to our own cable address preserves the original destination in
        # conntrack, using the same kernel target required by Docker itself.
        ipt("-t", "nat", "-A", "PREROUTING", "-i", self.interface, "-s", self.phone, "!", "-d", self.address, "-p", "tcp", "!", "--dport", "53", "-j", "DNAT", "--to-destination", self.address + ":12345")

    def relay(self, left, right, require_healthy=True):
        with right:
            left.settimeout(3)
            right.settimeout(3)
            while not require_healthy or self.is_healthy():
                readable, _, _ = select.select([left, right], [], [], 1)
                for source in readable:
                    data = source.recv(65536)
                    if not data:
                        return
                    (right if source is left else left).sendall(data)

    def serve(self):
        # The helper creates the phone-facing veth after Docker starts us.
        deadline = time.monotonic() + 30
        while not os.path.exists(f"/sys/class/net/{self.interface}"):
            if time.monotonic() >= deadline:
                raise OSError("gateway cable missing")
            time.sleep(0.1)
        self.firewall()
        # Ethernet's DHCP client receives the same address and gateway DNS
        # that the host provisioned, including after Android restarts netd.
        dhcp = subprocess.Popen(["dnsmasq", "--no-daemon", "--port=0", "--bind-interfaces",
                                 "--interface=" + self.interface, "--dhcp-authoritative",
                                 "--dhcp-range=" + self.phone + "," + self.phone + ",255.255.255.252,1h",
                                 "--dhcp-option=3," + self.address, "--dhcp-option=6," + self.address])
        gateway = self

        class DNSUDP(socketserver.BaseRequestHandler):
            def handle(self):
                query, listener = self.request
                if gateway.is_healthy() and 12 <= len(query) <= 4096:
                    try:
                        reply = gateway.resolve(query)
                        if gateway.is_healthy():
                            listener.sendto(reply, self.client_address)
                    except OSError:
                        pass

        class DNSTCP(socketserver.BaseRequestHandler):
            def handle(self):
                self.request.settimeout(3)
                if gateway.is_healthy():
                    try:
                        query = read_exact(self.request, struct.unpack("!H", read_exact(self.request, 2))[0])
                        reply = gateway.resolve(query)
                        if gateway.is_healthy():
                            self.request.sendall(struct.pack("!H", len(reply)) + reply)
                    except OSError:
                        pass

        class Transparent(socketserver.BaseRequestHandler):
            def handle(self):
                if gateway.is_healthy():
                    try:
                        original = self.request.getsockopt(socket.SOL_IP, 80, 16)
                        port = struct.unpack("!H", original[2:4])[0]
                        addr = socket.inet_ntoa(original[4:8])
                        # Never expose gateway, host-local or private services
                        # through the application transport.
                        if ipaddress.IPv4Address(addr).is_global and port != 53:
                            gateway.relay(self.request, gateway.connect(addr, port))
                    except OSError:
                        pass

        class ADB(socketserver.BaseRequestHandler):
            def handle(self):
                try:
                    gateway.relay(self.request, socket.create_connection((gateway.phone, 5555), timeout=3), False)
                except OSError:
                    pass

        class Health(socketserver.BaseRequestHandler):
            def handle(self):
                self.request.settimeout(1)
                try:
                    self.request.recv(1024)
                    status = b"200 OK" if gateway.is_healthy() else b"503 Unavailable"
                    body = json.dumps({"latency_ms": gateway.last_latency_ms, "identity_leak": gateway.identity_leak,
                                       "egress_ip": gateway.observed_egress_ip}).encode("ascii")
                    self.request.sendall(b"HTTP/1.1 " + status + b"\r\nContent-Type: application/json\r\nContent-Length: " + str(len(body)).encode("ascii") + b"\r\nConnection: close\r\n\r\n" + body)
                except OSError:
                    pass

        class TCP(socketserver.ThreadingTCPServer):
            allow_reuse_address = True
            daemon_threads = True

        class UDP(socketserver.ThreadingUDPServer):
            daemon_threads = True

        servers = [UDP((self.address, 53), DNSUDP), TCP((self.address, 53), DNSTCP),
                   TCP((self.address, 12345), Transparent), TCP(("0.0.0.0", 5555), ADB),
                   TCP((self.address, 8080), Health)]
        for server in servers:
            threading.Thread(target=server.serve_forever, daemon=True).start()
        threading.Thread(target=self.update_health, daemon=True).start()
        # A lost DHCP service also invalidates the gateway heartbeat.
        dhcp.wait()
        self.healthy.clear()
        raise OSError("gateway DHCP service stopped")


if __name__ == "__main__":
    with open("/run/gateway/config.json", encoding="utf-8") as file:
        Gateway(int(os.environ["SLOT"]), json.load(file)).serve()
