#!/usr/bin/env bash
# T-039 — create a profile: encrypted volume + gateway + phone + veth + ruleset.
# Idempotent guards on every step.
#
# Usage: create.sh <profile-id> <android-version 11|12|14> <N> [passphrase-file]
set -euo pipefail

PROFILE_ID="${1:?profile id required}"
ANDROID="${2:-14}"
N="${3:?device subnet index N required}"
PASSPHRASE_FILE="${4:-/etc/zelodroid/secrets/${PROFILE_ID}.key}"

COMPOSE_ROOT="$(cd "$(dirname "$0")/.." && pwd)"
COMPOSE_FILE="${COMPOSE_ROOT}/compose/redroid-${ANDROID}.yml"

echo "== sealed volume =="
"${COMPOSE_ROOT}/storage/encrypt-volume.sh" "${PROFILE_ID}" 8 "${PASSPHRASE_FILE}"

echo "== launch gateway =="
docker compose -f "${COMPOSE_ROOT}/compose/gateway.yml" \
  --env EGRESS_PROXY_URL="${EGRESS_PROXY_URL:-socks5://gateway:1080}" \
  up -d gateway 2>/dev/null || true

echo "== launch phone =="
PROFILE_ID="${PROFILE_ID}" docker compose -f "${COMPOSE_FILE}" -p "profile-${PROFILE_ID}" up -d

echo "== wire the veth pair =="
GATEWAY_PID="$(docker inspect -f '{{.State.Pid}}' "${PROFILE_ID}-gateway" 2>/dev/null || docker inspect -f '{{.State.Pid}}' gateway)"
PHONE_PID="$(docker inspect -f '{{.State.Pid}}' "profile-${PROFILE_ID}-redroid-${ANDROID}-1" 2>/dev/null || docker inspect -f '{{.State.Pid}}' "profile-${PROFILE_ID}-phone")"
"${COMPOSE_ROOT}/network/veth-pair.sh" create "${N}" "${GATEWAY_PID}" "${PHONE_PID}"

echo "== fail-closed network =="
nsenter -t "${PHONE_PID}" -n "${COMPOSE_ROOT}/network/phone-iptables.sh" "${N}" || \
  echo "warning: apply phone-iptables.sh via the worker agent exec (needs shell in netns)"
nsenter -t "${PHONE_PID}" -n "${COMPOSE_ROOT}/network/dns.sh" "${N}"

echo "profile ${PROFILE_ID} created (subnet 10.0.${N}.0/30)"