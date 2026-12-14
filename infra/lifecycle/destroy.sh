#!/usr/bin/env bash
# T-039 — destroy a profile: stop, remove containers, tear down the veth pair,
# and close/remove the encrypted volume.
# Usage: destroy.sh <profile-id> <android-version> <N> [passphrase-file]
set -euo pipefail

PROFILE_ID="${1:?profile id required}"
ANDROID="${2:-14}"
N="${3:?device subnet index N required}"
PASSPHRASE_FILE="${4:-/etc/zelodroid/secrets/${PROFILE_ID}.key}"
COMPOSE_ROOT="$(cd "$(dirname "$0")/.." && pwd)"

"${COMPOSE_ROOT}/lifecycle/stop.sh" "${PROFILE_ID}" "${ANDROID}" "${N}" || true

PROFILE_ID="${PROFILE_ID}" docker compose -f "${COMPOSE_ROOT}/compose/redroid-${ANDROID}.yml" -p "profile-${PROFILE_ID}" rm -f
docker compose -f "${COMPOSE_ROOT}/compose/gateway.yml" rm -f gateway 2>/dev/null || true

# Close and optionally wipe the encrypted volume.
if [[ -e "/dev/mapper/storage-${PROFILE_ID}" ]]; then
  cryptsetup close "storage-${PROFILE_ID}"
fi
lvremove -f "/dev/${VG_NAME:-fleet}/storage-${PROFILE_ID}" 2>/dev/null || true
rm -f "${PASSPHRASE_FILE}"

echo "profile ${PROFILE_ID} destroyed"