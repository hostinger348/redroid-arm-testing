#!/usr/bin/env bash
# T-062 — emit the SIM/carrier commands for a profile.
#
# Usage: carrier.sh --profile PROFILE.json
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

MCC="$(get '.telephony.carrier_mcc')"
MNC="$(get '.telephony.carrier_mnc')"
NAME="$(get '.telephony.carrier_name')"
STATE="$(get '.telephony.sim_state')"
IMEI="$(get '.telephony.imei')"
MEID="$(get '.telephony.meid')"
ISO="$(get '.locale.region')"

Numeric="${MCC}${MNC}"

cat <<EOF
resetprop -n gsm.sim.state "${STATE}"
resetprop -n gsm.operator.alpha "${NAME}"
resetprop -n gsm.sim.operator.alpha "${NAME}"
resetprop -n gsm.operator.numeric "${Numeric}"
resetprop -n gsm.sim.operator.numeric "${Numeric}"
resetprop -n gsm.operator.iso-country "${ISO}"
resetprop -n gsm.sim.operator.iso-country "${ISO}"
resetprop -n ro.telephony.imei "${IMEI}"
resetprop -n ro.telephony.meid "${MEID}"
EOF