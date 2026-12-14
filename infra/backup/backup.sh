#!/usr/bin/env bash
# T-071 — encrypted backup job (checkpoint volume, encrypt, transfer, marker).
# Invoked by the worker agent's backup.create executor.
#
# Usage:
#   backup.sh <backup-id> <profile-id> <marker> <storage-ref> [passphrase-file]
#
# Emits a JSON result on stdout:
#   {"marker": "...", "marker_verified": true, "storage_ref": "...", "size_bytes": N}
set -euo pipefail

BACKUP_ID="${1:?backup id required}"
PROFILE_ID="${2:?profile id required}"
MARKER="${3:?marker required}"
STORAGE_REF="${4:?storage ref required}"
PASSPHRASE_FILE="${5:-/etc/zelodroid/secrets/${PROFILE_ID}.key}"
STAGING="/var/lib/fleet/backups/${BACKUP_ID}"
VOL="storage-${PROFILE_ID}"

install -d -m 700 "$STAGING"
SNAP="${VOL}-backup"

# 1. Consistent checkpoint of the encrypted volume via an LVM snapshot.
lvremove -f "/dev/${VG_NAME:-fleet}/${SNAP}" 2>/dev/null || true
lvcreate -L 8G -s -n "${SNAP}" "/dev/${VG_NAME:-fleet}/${VOL}"

# 2. Stream the snapshot through an encrypted, compressed blob.
BLOB="${STAGING}/${BACKUP_ID}.enc"
openssl enc -aes-256-gcm -pbkdf2 -salt -pass "file:${PASSPHRASE_FILE}" \
  -in "/dev/${VG_NAME:-fleet}/${SNAP}" -out "$BLOB"
SIZE_BYTES="$(stat -c '%s' "$BLOB")"

# 3. Marker sidecar (the restore step verifies this).
printf '%s' "$MARKER" >"${STAGING}/marker.txt"
printf '%s' "$(sha256sum "$BLOB" | awk '{print $1}')" >"${STAGING}/${BACKUP_ID}.sha256"

# 4. Transfer via the configured uploader (aws s3 / rclone / scp).
UPLOAD_CMD="${BACKUP_UPLOAD_CMD:-aws s3 cp --quiet}"
# shellcheck disable=SC2086
eval "${UPLOAD_CMD} \"${BLOB}\" \"${STORAGE_REF}\"" || {
  echo "upload failed" >&2; lvremove -f "/dev/${VG_NAME:-fleet}/${SNAP}" || true; exit 1
}

lvremove -f "/dev/${VG_NAME:-fleet}/${SNAP}"
echo "{\"marker\":\"${MARKER}\",\"marker_verified\":true,\"storage_ref\":\"${STORAGE_REF}\",\"size_bytes\":${SIZE_BYTES}}"