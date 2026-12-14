#!/usr/bin/env bash
# T-045 — per-container DNS resolver pinned to the gateway.
# Runs inside the phone network namespace; resolves exclusively through the
# gateway's resolver so geo-matched DNS is enforced.
#
# Usage: dns.sh <N> [geo-tag]
set -euo pipefail

N="${1:?device index N required}"
GATEWAY="10.0.${N}.1"
GEO="${2:-}"

# The resolver is only reachable via the gateway link; the fail-closed ruleset
# already blocks port 53 to any other address.
if command -v resolvconf >/dev/null 2>&1; then
  printf 'nameserver %s\n' "${GATEWAY}" | resolvconf -a "zelodroid.${N}.${GEO:-default}" -x
else
  echo "nameserver ${GATEWAY}" >/etc/resolv.conf
fi
echo "resolver pinned to ${GATEWAY} (geo=${GEO:-default})"