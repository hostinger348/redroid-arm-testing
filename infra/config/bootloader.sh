#!/usr/bin/env bash
# T-059 — emit the bootloader/verified-boot property commands for a profile.
#
# Usage: bootloader.sh --profile PROFILE.json
set -euo pipefail

PROFILE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --profile) PROFILE="${2:?--profile needs a file}"; shift 2 ;;
    -h|--help) sed -n '2,4p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

[[ -n "$PROFILE" ]] || { echo "--profile is required" >&2; exit 2; }
command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }

get() { jq -r "if .profile then .profile else . end | $1 // empty" "$PROFILE"; }

LOCKED="$(get '.security.bootloader_locked')"
SELINUX="$(get '.security.selinux')"

if [[ "$LOCKED" == "true" ]]; then
  VERIFIED="green"
  FLASH_LOCKED="1"
  VBMETA="locked"
else
  VERIFIED="orange"
  FLASH_LOCKED="0"
  VBMETA="unlocked"
fi

cat <<EOF
resetprop -n ro.boot.verifiedbootstate ${VERIFIED}
resetprop -n ro.boot.flash.locked ${FLASH_LOCKED}
resetprop -n ro.boot.vbmeta.device_state ${VBMETA}
resetprop -n ro.boot.veritymode enforcing
resetprop -n ro.build.selinux ${SELINUX}
resetprop -n ro.secure 0
EOF