#!/usr/bin/env bash
# Reads the one-time code for an allocated number and prints it.
set -euo pipefail

CONF=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --conf) CONF="${2:?--conf needs a file}"; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
[[ -n "$CONF" && -f "$CONF" ]] || { echo "usage: inbox.sh --conf FILE" >&2; exit 2; }
# shellcheck disable=SC1090
. "$CONF"

BASE="${SMS_BASE_URL:-http://127.0.0.1:8899}"
case "${SMS_PROVIDER:-mock}" in
  mock)
    curl -fsS "$BASE/inbox?id=${SMS_ID}" | jq -r '.code // empty'
    ;;
  sms-activate)
    : "${SMS_API_KEY:?SMS_API_KEY is required for the sms-activate provider}"
    for _ in $(seq 1 30); do
      RESPONSE="$(curl -fsS "https://api.sms-activate.org/stubs/handler_api.php?api_key=${SMS_API_KEY}&action=getStatus&id=${SMS_ID}")"
      case "$RESPONSE" in
        STATUS_OK:*) printf '%s\n' "${RESPONSE#STATUS_OK:}"; exit 0 ;;
        STATUS_WAIT_CODE) sleep 2 ;;
        *) echo "$RESPONSE" >&2; exit 1 ;;
      esac
    done
    echo "no code within the wait window" >&2
    exit 1
    ;;
  *)
    echo "unknown provider: ${SMS_PROVIDER:-}" >&2
    exit 2
    ;;
esac