#!/usr/bin/env bash
# T-061 — emit the locale, language and timezone commands for a profile.
#
# Usage: locale.sh --profile PROFILE.json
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

LANGUAGE="$(get '.locale.language')"
REGION="$(get '.locale.region')"
TIMEZONE="$(get '.locale.timezone')"

cat <<EOF
resetprop -n persist.sys.locale "${LANGUAGE}-${REGION}"
resetprop -n persist.sys.timezone "${TIMEZONE}"
resetprop -n ro.product.locale "${LANGUAGE}-${REGION}"
resetprop -n ro.product.locale.language "${LANGUAGE}"
resetprop -n ro.product.locale.region "${REGION}"
setprop persist.sys.locale "${LANGUAGE}-${REGION}"
setprop persist.sys.timezone "${TIMEZONE}"
EOF