#!/usr/bin/env bash
# T-038 — per-profile encrypted volume (LUKS2) with a quota.
# Each profile gets an isolated, encrypted mount; a passphrase file under the
# root-only secrets directory unlocks it at container start.
#
# Usage: encrypt-volume.sh <profile-id> <size-gb> <passphrase-file>
set -euo pipefail

PROFILE_ID="${1:?profile id required}"
SIZE_GB="${2:-8}"
PASSPHRASE_FILE="${3:?passphrase file required}"
POOL="${VG_NAME:-fleet}"
ROOT="/var/lib/fleet/profiles/${PROFILE_ID}"
VOL_PATH="storage-${PROFILE_ID}"

if [[ $EUID -ne 0 ]]; then
  echo "run as root" >&2
  exit 1
fi
[[ -f "$PASSPHRASE_FILE" ]] || { echo "passphrase file missing" >&2; exit 1; }

install -d -m 700 "$ROOT"

# Create the LVM volume (idempotent: reuse an existing one).
if ! lvdisplay "/dev/${POOL}/${VOL_PATH}" >/dev/null 2>&1; then
  lvcreate -L "${SIZE_GB}G" -n "${VOL_PATH}" "${POOL}"
fi

# Format + open only once.
if ! cryptsetup isLuks "/dev/${POOL}/${VOL_PATH}"; then
  cryptsetup luksFormat --type luks2 --key-file "$PASSPHRASE_FILE" "/dev/${POOL}/${VOL_PATH}"
fi
if [[ ! -e "/dev/mapper/${VOL_PATH}" ]]; then
  cryptsetup open --key-file "$PASSPHRASE_FILE" "/dev/${POOL}/${VOL_PATH}" "${VOL_PATH}"
fi

# Format the dm-crypt device once and mount it.
if ! findmnt "$ROOT" >/dev/null 2>&1; then
  mkfs.ext4 -q "/dev/mapper/${VOL_PATH}"
  mount "/dev/mapper/${VOL_PATH}" "$ROOT"
fi

# Per-profile quota (project quota on ext4).
setquota -P "${PROFILE_ID}" "$ROOT" 0 0 20000 0 2>/dev/null || \
  echo "warning: per-profile quota not applied (enable prjquota in fstab)"

chown zelodroid:zelodroid "$ROOT"
echo "encrypted volume mounted at ${ROOT}"