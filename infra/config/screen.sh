#!/usr/bin/env bash
# T-063 — emit the screen size/density commands for a profile.
#
# Usage: screen.sh --profile PROFILE.json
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
WIDTH="$(get '.display.width_px')"
HEIGHT="$(get '.display.height_px')"
DENSITY="$(get '.display.density_dpi')"

[[ "$WIDTH" =~ ^[0-9]+$ && "$HEIGHT" =~ ^[0-9]+$ && "$DENSITY" =~ ^[0-9]+$ ]] || {
  echo "profile is missing a numeric display size/density" >&2
  exit 1
}

cat <<EOF
wm size ${WIDTH}x${HEIGHT}
wm density ${DENSITY}
resetprop -n ro.sf.lcd_density ${DENSITY}
EOF