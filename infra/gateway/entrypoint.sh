#!/bin/sh
# Fail-closed gateway entrypoint. If the upstream proxy is unreachable, the
# phone's only path (this container) stops forwarding — egress fails closed.
set -eu

: "${PROFILE_ID:?PROFILE_ID required}"
: "${EGRESS_PROXY_URL:?EGRESS_PROXY_URL required}"

# The veth endpoint is moved into this netns by network/veth-pair.sh at
# 10.0.N.1/30; discover N from the assigned address.
N="$(ip -4 -o addr show 2>/dev/null | awk '{print $4}' | grep -E '^10\.0\.[0-9]+\.1/' | head -1 | cut -d. -f3)"
N="${N:-0}"
PHONE_IP="10.0.${N}.2"

# --- redsocks: transparent TCP → upstream SOCKS5 ---------------------------------
PROXY_HOST="${EGRESS_PROXY_URL#*://}"
PROXY_HOST="${PROXY_HOST%%/*}"
PROXY_PORT="1080"
case "$EGRESS_PROXY_URL" in
  *://*:*) PROXY_PORT="${EGRESS_PROXY_URL##*:}" ;;
esac
cat >/etc/redsocks.conf <<EOF
base {
  log_debug = off;
  log_info = on;
  daemon = on;
  redirector = iptables;
}
redsocks {
  local_ip = 0.0.0.0;
  local_port = 12345;
  ip = ${PROXY_HOST};
  port = ${PROXY_PORT};
  type = socks5;
}
EOF

# --- dnsmasq: resolves upstream; the phone is forced here by phone-iptables.sh ---
cat >/etc/dnsmasq.conf <<EOF
no-resolv
server="${UPSTREAM_DNS:-8.8.8.8}"
listen-address=10.0.${N}.1
bind-interfaces
no-hosts
EOF

# --- iptables: REDIRECT the phone's TCP to redsocks -----------------------------
iptables -t nat -A PREROUTING -s "${PHONE_IP}" -p tcp --dport 53 -j REDIRECT --to-ports 53
iptables -t nat -A PREROUTING -s "${PHONE_IP}" -p tcp -j REDIRECT --to-ports 12345
iptables -t nat -A OUTPUT -p tcp -m owner ! --uid-owner root -j REDIRECT --to-ports 12345

# --- health endpoint ------------------------------------------------------------
# A loopback-only HTTP responder so the session-start verification can probe
# `curl http://10.0.N.1:8080/health` and fail closed when this container is down.
(
  while true; do
    { printf 'HTTP/1.1 200 OK\r\nContent-Length: 2\r\n\r\nok'; } | \
      socat - TCP-LISTEN:8080,reuseaddr,fork,bind=10.0.${N}.1,crlf 2>/dev/null || true
  done
) &

# --- run ------------------------------------------------------------------------
redsocks -c /etc/redsocks.conf
dnsmasq --no-daemon