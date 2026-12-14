#!/usr/bin/env bash
# T-039 — stop a profile (tear down the veth pair, which destroys the phone's
# only interface, then stop both containers).
# Usage: stop.sh <profile-id> <android-version> <N>
set -euo pipefail

PROFILE_ID="${1:?profile id required}"
ANDROID="${2:-14}"
N="${3:?device subnet index N required}"
COMPOSE_ROOT="$(cd "$(dirname "$0")/.." && pwd)"

# Fail closed first: the veth destruction removes the phone's only interface.
"${COMPOSE_ROOT}/network/veth-pair.sh" destroy "${N}" || true

PROFILE_ID="${PROFILE_ID}" docker compose -f "${COMPOSE_ROOT}/compose/redroid-${ANDROID}.yml" -p "profile-${PROFILE_ID}" stop
docker compose -f "${COMPOSE_ROOT}/compose/gateway.yml" stop gateway 2>/dev/null || true
echo "profile ${PROFILE_ID} stopped"