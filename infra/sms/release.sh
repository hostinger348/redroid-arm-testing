#!/usr/bin/env bash
# Releases an allocated number so the provider can recycle it.
set -euo pipefail

CONF=""
STATE=""
while [[ $# -gt 0 ]]; do
  case "$1" in
    --conf) CONF="${2:?--conf needs a file}"; shift 2 ;;
    --state) STATE="${2:?--state needs a file}"; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
[[ -n "$CONF" && -f "$CONF" ]] || { echo "usage: release.sh --conf FILE [--state FILE]" >&2; exit 2; }
# shellcheck disable=SC1090
. "$CONF"

BASE="${SMS_BASE_URL:-http://127.0.0.1:8899}"
case "${SMS_PROVIDER:-mock}" in
  mock)
    curl -fsS "$BASE/release?id=${SMS_ID}" >/dev/null
    ;;
  sms-activate)
    : "${SMS_API_KEY:?SMS_API_KEY is required for the sms-activate provider}"
    curl -fsS "https://api.sms-activate.org/stubs/handler_api.php?api_key=${SMS_API_KEY}&action=setStatus&status=8&id=${SMS_ID}" >/dev/null
    ;;
  *)
    echo "unknown provider: ${SMS_PROVIDER:-}" >&2
    exit 2
    ;;
esac
# A released lease must not be reused by a later start.
if [[ -n "$STATE" ]]; then
  rm -f "$STATE"
fi
echo "released ${SMS_NUMBER:-unknown} (id=${SMS_ID:-unknown})"