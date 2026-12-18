#!/usr/bin/env bash
# Allocates the per-instance number. The country is never a manual choice:
# it comes from network.proxy.country_code, then location.country_code.
set -euo pipefail

PROFILE=""
OUT=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --profile) PROFILE="${2:?--profile needs a file}"; shift 2 ;;
    --out) OUT="${2:?--out needs a file}"; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
[[ -n "$PROFILE" && -n "$OUT" ]] || { echo "usage: allocate.sh --profile PROFILE --out FILE" >&2; exit 2; }
command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }

filter='if .profile then .profile else . end'
MODE="$(jq -r "$filter | .telephony.sms.mode // \"auto\"" "$PROFILE")"
ROTATE="$(jq -r "$filter | .telephony.sms.rotate // \"session\"" "$PROFILE")"
if [[ "$MODE" != "auto" ]]; then
  echo "manual number selection is not supported; sms.mode must be auto" >&2
  exit 1
fi

COUNTRY="$(jq -r "$filter | .network.proxy.country_code // .location.country_code // \"US\"" "$PROFILE")"
COUNTRY="$(printf '%s' "$COUNTRY" | tr '[:lower:]' '[:upper:]')"
PROVIDER="${SMS_PROVIDER:-mock}"
BASE="${SMS_BASE_URL:-http://127.0.0.1:8899}"

case "$PROVIDER" in
  mock)
    RESPONSE="$(curl -fsS "$BASE/allocate?country=${COUNTRY}")"
    ID="$(printf '%s' "$RESPONSE" | jq -r '.id // empty')"
    NUMBER="$(printf '%s' "$RESPONSE" | jq -r '.number // empty')"
    ;;
  sms-activate)
    : "${SMS_API_KEY:?SMS_API_KEY is required for the sms-activate provider}"
    : "${SMS_COUNTRY_ID:?SMS_COUNTRY_ID is required for the sms-activate provider}"
    RESPONSE="$(curl -fsS "https://api.sms-activate.org/stubs/handler_api.php?api_key=${SMS_API_KEY}&action=getNumber&service=${SMS_SERVICE:-othere}&country=${SMS_COUNTRY_ID}")"
    if [[ "$RESPONSE" != ACCESS_NUMBER:* ]]; then
      echo "provider error: $RESPONSE" >&2
      exit 1
    fi
    ID="$(printf '%s' "$RESPONSE" | cut -d: -f2)"
    NUMBER="$(printf '%s' "$RESPONSE" | cut -d: -f3)"
    ;;
  *)
    echo "unknown provider: $PROVIDER" >&2
    exit 2
    ;;
esac

[[ -n "$ID" && -n "$NUMBER" ]] || { echo "allocation returned no number" >&2; exit 1; }

cat > "$OUT" <<EOF
SMS_PROVIDER=$PROVIDER
SMS_ID=$ID
SMS_NUMBER=$NUMBER
SMS_COUNTRY=$COUNTRY
SMS_ROTATE=$ROTATE
EOF
echo "allocated ${NUMBER} (${COUNTRY}, id=${ID}, rotate=${ROTATE})"