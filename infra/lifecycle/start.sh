#!/usr/bin/env bash
# T-039 — start an existing profile (container + veth pair + ruleset).
# Usage: start.sh <profile-id> <android-version> <N>
set -euo pipefail

PROFILE_ID="${1:?profile id required}"
ANDROID="${2:-14}"
N="${3:?device subnet index N required}"
COMPOSE_ROOT="$(cd "$(dirname "$0")/.." && pwd)"

PROFILE_ID="${PROFILE_ID}" docker compose -f "${COMPOSE_ROOT}/compose/redroid-${ANDROID}.yml" -p "profile-${PROFILE_ID}" up -d

GATEWAY_PID="$(docker inspect -f '{{.State.Pid}}' gateway)"
PHONE_PID="$(docker inspect -f '{{.State.Pid}}' "profile-${PROFILE_ID}-redroid-${ANDROID}-1")"

# Re-establish the veth pair if it was torn down (idempotent: destroy first).
"${COMPOSE_ROOT}/network/veth-pair.sh" destroy "${N}" || true
"${COMPOSE_ROOT}/network/veth-pair.sh" create "${N}" "${GATEWAY_PID}" "${PHONE_PID}"
nsenter -t "${PHONE_PID}" -n "${COMPOSE_ROOT}/network/phone-iptables.sh" "${N}" || true
nsenter -t "${PHONE_PID}" -n "${COMPOSE_ROOT}/network/dns.sh" "${N}"

echo "profile ${PROFILE_ID} started"