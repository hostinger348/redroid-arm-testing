#!/usr/bin/env bash
# Allocates the per-instance number. The country is never a manual choice:
# it comes from network.proxy.country_code, then location.country_code.
#
# The rotation policy comes from telephony.sms.rotate:
#   session  new number every start; the previous one is released
#   daily    the same number is reused while the UTC date does not change
#   never    the same number is reused until the country or provider changes
#
# With --state the caller gets a durable record of the current lease, so a
# later start can decide whether to reuse or rotate. Without it the script
# behaves as before: a fresh allocation on every call.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"

PROFILE=""
OUT=""
STATE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --profile) PROFILE="${2:?--profile needs a file}"; shift 2 ;;
    --out) OUT="${2:?--out needs a file}"; shift 2 ;;
    --state) STATE="${2:?--state needs a file}"; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
[[ -n "$PROFILE" && -n "$OUT" ]] || { echo "usage: allocate.sh --profile PROFILE --out FILE [--state FILE]" >&2; exit 2; }
command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }

filter='if .profile then .profile else . end'
MODE="$(jq -r "$filter | .telephony.sms.mode // \"auto\"" "$PROFILE")"
ROTATE="$(jq -r "$filter | .telephony.sms.rotate // \"session\"" "$PROFILE")"
if [[ "$MODE" != "auto" ]]; then
  echo "manual number selection is not supported; sms.mode must be auto" >&2
  exit 1
fi
case "$ROTATE" in
  session|daily|never) ;;
  *) echo "unknown sms.rotate: $ROTATE (expected session, daily or never)" >&2; exit 2 ;;
esac

COUNTRY="$(jq -r "$filter | .network.proxy.country_code // .location.country_code // \"US\"" "$PROFILE")"
COUNTRY="$(printf '%s' "$COUNTRY" | tr '[:lower:]' '[:upper:]')"
PROVIDER="${SMS_PROVIDER:-mock}"
BASE="${SMS_BASE_URL:-http://127.0.0.1:8899}"
TODAY="$(date -u +%F)"

STATE_PROVIDER=""
STATE_ID=""
STATE_NUMBER=""
STATE_COUNTRY=""
STATE_DATE=""
if [[ -n "$STATE" && -f "$STATE" ]]; then
  # shellcheck disable=SC1090
  . "$STATE"
  STATE_PROVIDER="${SMS_PROVIDER:-}"
  STATE_ID="${SMS_ID:-}"
  STATE_NUMBER="${SMS_NUMBER:-}"
  STATE_COUNTRY="${SMS_COUNTRY:-}"
  STATE_DATE="${SMS_DATE:-}"
fi

REUSE=0
case "$ROTATE" in
  session) REUSE=0 ;;
  daily)
    [[ -n "$STATE_NUMBER" && "$STATE_PROVIDER" == "$PROVIDER" \
      && "$STATE_COUNTRY" == "$COUNTRY" && "$STATE_DATE" == "$TODAY" ]] && REUSE=1
    ;;
  never)
    [[ -n "$STATE_NUMBER" && "$STATE_PROVIDER" == "$PROVIDER" \
      && "$STATE_COUNTRY" == "$COUNTRY" ]] && REUSE=1
    ;;
esac

write_conf() {
  local id="$1" number="$2" country="$3"
  cat > "$OUT" <<EOF
SMS_PROVIDER=$PROVIDER
SMS_ID=$id
SMS_NUMBER=$number
SMS_COUNTRY=$country
SMS_ROTATE=$ROTATE
EOF
}

if [[ "$REUSE" == "1" ]]; then
  write_conf "$STATE_ID" "$STATE_NUMBER" "$STATE_COUNTRY"
  echo "reused ${STATE_NUMBER} (${STATE_COUNTRY}, id=${STATE_ID}, rotate=${ROTATE})"
  exit 0
fi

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

# A rotated or expired lease is returned to the provider before the new one is
# recorded, so a number is never silently abandoned.
if [[ -n "$STATE_ID" && "$STATE_ID" != "$ID" ]]; then
  OLD_STATE="${STATE}.old"
  {
    printf 'SMS_PROVIDER=%s\n' "$STATE_PROVIDER"
    printf 'SMS_ID=%s\n' "$STATE_ID"
    printf 'SMS_NUMBER=%s\n' "$STATE_NUMBER"
  } > "$OLD_STATE"
  "${HERE}/release.sh" --conf "$OLD_STATE" || echo "warning: could not release the previous number" >&2
  rm -f "$OLD_STATE"
fi

write_conf "$ID" "$NUMBER" "$COUNTRY"

if [[ -n "$STATE" ]]; then
  cp "$OUT" "$STATE"
  {
    echo "SMS_DATE=$TODAY"
    echo "SMS_ALLOCATED_AT=$(date -u +%FT%TZ)"
  } >> "$STATE"
fi

echo "allocated ${NUMBER} (${COUNTRY}, id=${ID}, rotate=${ROTATE})"