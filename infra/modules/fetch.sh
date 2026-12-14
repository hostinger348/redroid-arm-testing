#!/usr/bin/env bash
# Phase 6 — download every pinned module asset and verify its SHA256.
#
# Usage:
#   fetch.sh --android 14 [--out DIR] [--module NAME] [--list]
#
# The lock file is the single source of truth. Nothing is installed here; the
# output directory is a cache that package.sh/install.sh consume.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
LOCK="${HERE}/modules.lock.json"
OUT="${HERE}/cache"
ANDROID=""
ONLY=""
LIST=0

usage() {
  sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//'
}

while [[ $# -gt 0 ]]; do
  case "$1" in
    --android) ANDROID="${2:?--android needs 12 or 14}"; shift 2 ;;
    --out)     OUT="${2:?--out needs a directory}"; shift 2 ;;
    --module)  ONLY="${2:?--module needs a name}"; shift 2 ;;
    --list)    LIST=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }
command -v curl >/dev/null || { echo "curl is required" >&2; exit 1; }
command -v sha256sum >/dev/null || { echo "sha256sum is required" >&2; exit 1; }

if [[ "$LIST" == "1" ]]; then
  jq -r '.modules | to_entries[] | "\(.key)\t\(.value.kind)\t\(.value.status // "pinned")"' "$LOCK"
  exit 0
fi

if [[ -z "$ANDROID" ]]; then
  echo "--android is required (12 or 14)" >&2
  exit 2
fi
case "$ANDROID" in
  12|14) ;;
  *) echo "unsupported Android version: $ANDROID (Phase 6 targets 12 and 14)" >&2; exit 2 ;;
esac

mkdir -p "$OUT"

download_one() {
  local name="$1" url="$2" sha="$3" file
  file="${OUT}/${name}-$(basename "$url")"
  if [[ -f "$file" ]] && echo "${sha}  ${file}" | sha256sum -c --status -; then
    echo "cached  ${name}"
    return 0
  fi
  echo "fetch   ${name} -> $(basename "$url")"
  curl -fL --retry 3 --retry-delay 2 -o "${file}.part" "$url"
  echo "${sha}  ${file}.part" | sha256sum -c --status -
  mv "${file}.part" "$file"
  echo "ok      ${name} sha256=${sha}"
}

# LiteGapps has one asset per Android version.
if [[ -z "$ONLY" || "$ONLY" == "litegapps" ]]; then
  url="$(jq -r --arg v "$ANDROID" '.modules.litegapps.assets[$v].url // empty' "$LOCK")"
  sha="$(jq -r --arg v "$ANDROID" '.modules.litegapps.assets[$v].sha256 // empty' "$LOCK")"
  [[ -n "$url" && -n "$sha" ]] || { echo "no litegapps asset for Android ${ANDROID}" >&2; exit 1; }
  download_one "litegapps-${ANDROID}" "$url" "$sha"
fi

# Every other installable asset is a single pinned URL.
while IFS=$'\t' read -r name url sha; do
  [[ -n "$name" ]] || continue
  [[ -z "$ONLY" || "$ONLY" == "$name" ]] || continue
  [[ "$name" == "litegapps" ]] && continue
  download_one "$name" "$url" "$sha"
done < <(jq -r '
  .modules | to_entries[]
  | select(.value.kind == "magisk-module" or .value.kind == "xposed-apk" or .value.kind == "runtime" or .value.kind == "tool")
  | select(.value.url != null)
  | [.key, .value.url, .value.sha256] | @tsv
' "$LOCK")

echo
echo "cache: ${OUT}"