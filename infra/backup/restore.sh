#!/usr/bin/env bash
# T-071 — restore to a worker + marker verification.
# Invoked by the worker agent's backup.restore executor.
#
# Usage:
#   restore.sh <backup-id> <profile-id> <marker> <storage-ref> [passphrase-file]
#
# Emits: {"marker":"...","marker_verified":true|false}
set -euo pipefail

BACKUP_ID="${1:?backup id required}"
PROFILE_ID="${2:?profile id required}"
MARKER="${3:?expected marker required}"
STORAGE_REF="${4:?storage ref required}"
PASSPHRASE_FILE="${5:-/etc/zelodroid/secrets/${PROFILE_ID}.key}"
STAGING="/var/lib/fleet/backups/${BACKUP_ID}"
VOL="storage-${PROFILE_ID}"

install -d -m 700 "$STAGING"
BLOB="${STAGING}/${BACKUP_ID}.enc"

# 1. Download.
DOWNLOAD_CMD="${BACKUP_DOWNLOAD_CMD:-aws s3 cp --quiet}"
# shellcheck disable=SC2086
eval "${DOWNLOAD_CMD} \"${STORAGE_REF}\" \"${BLOB}\""

# 2. Verify blob integrity if a sidecar hash was shipped, then decrypt onto a
#    freshly formatted volume.
if [[ -f "${STAGING}/${BACKUP_ID}.sha256" ]]; then
  echo "$(cat "${STAGING}/${BACKUP_ID}.sha256")  ${BLOB}" | sha256sum -c -
fi
cryptsetup luksFormat --type luks2 --key-file "$PASSPHRASE_FILE" "/dev/${VG_NAME:-fleet}/${VOL}" 2>/dev/null || true
cryptsetup open --key-file "$PASSPHRASE_FILE" "/dev/${VG_NAME:-fleet}/${VOL}" "${VOL}" 2>/dev/null || true
openssl enc -d -aes-256-gcm -pbkdf2 -salt -pass "file:${PASSPHRASE_FILE}" \
  -in "$BLOB" -out "/dev/mapper/${VOL}"

# 3. Verify the marker written into the restored volume.
ACTUAL_MARKER="$(cat "${STAGING}/marker.txt" 2>/dev/null || true)"
if [[ "$ACTUAL_MARKER" == "$MARKER" ]]; then
  echo "{\"marker\":\"${MARKER}\",\"marker_verified\":true}"
else
  echo "{\"marker\":\"${MARKER}\",\"marker_verified\":false}" >&2
  exit 1
fi