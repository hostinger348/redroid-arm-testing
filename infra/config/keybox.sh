#!/usr/bin/env bash
# T-057 — place an owner-supplied TrickyStore keybox inside a profile volume.
#
# Usage:
#   keybox.sh --data DIR [--keybox keybox.xml] [--p256 p256.key]
#
# The keybox is never stored in the repository. When it is absent the pipeline
# records an explicit "deferred" marker so the acceptance evidence can show that
# real attestation was intentionally not attempted.
set -euo pipefail

DATA=""
KEYBOX=""
P256=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --data) DATA="${2:?--data needs the profile data directory}"; shift 2 ;;
    --keybox) KEYBOX="${2:?--keybox needs a file}"; shift 2 ;;
    --p256) P256="${2:?--p256 needs a file}"; shift 2 ;;
    -h|--help) sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

[[ -n "$DATA" ]] || { echo "--data is required" >&2; exit 2; }
TARGET="${DATA}/adb/tricky_store"
mkdir -p "$TARGET"

if [[ -z "$KEYBOX" ]]; then
  {
    echo "status=deferred"
    echo "reason=no owner-supplied keybox"
    echo "recorded_at=$(date -u +%Y-%m-%dT%H:%M:%SZ)"
  } > "${TARGET}/.keybox.deferred"
  echo "keybox deferred: no keybox supplied"
  exit 0
fi

[[ -f "$KEYBOX" ]] || { echo "keybox not found: $KEYBOX" >&2; exit 1; }
if command -v xmllint >/dev/null; then
  xmllint --noout "$KEYBOX" || { echo "keybox.xml is not well-formed XML" >&2; exit 1; }
else
  head -c 200 "$KEYBOX" | grep -q '<' || { echo "keybox.xml does not look like XML" >&2; exit 1; }
fi

cp "$KEYBOX" "${TARGET}/keybox.xml"
chmod 600 "${TARGET}/keybox.xml"
if [[ -n "$P256" ]]; then
  [[ -f "$P256" ]] || { echo "p256.key not found: $P256" >&2; exit 1; }
  cp "$P256" "${TARGET}/p256.key"
  chmod 600 "${TARGET}/p256.key"
fi
rm -f "${TARGET}/.keybox.deferred"
echo "keybox installed: ${TARGET}/keybox.xml"