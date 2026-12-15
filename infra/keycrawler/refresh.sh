#!/usr/bin/env bash
# T-054 — install an owner-provisioned keybox into a profile, idempotently.
#
# Usage: refresh.sh --keybox FILE [--profile DIR] [--p256 FILE] [--dry-run]
#
# The tool never downloads anything. It validates the source list first (which
# must keep live_crawl=false), checks the supplied keybox looks like XML with a
# keybox root, and then copies it only when the content actually changed, so a
# repeated run is a no-op.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
KEYBOX=""
P256=""
PROFILE=""
DRY_RUN=0

usage() { sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//'; }

while [[ $# -gt 0 ]]; do
  case "$1" in
    --keybox) KEYBOX="${2:?--keybox needs a file}"; shift 2 ;;
    --p256) P256="${2:?--p256 needs a file}"; shift 2 ;;
    --profile) PROFILE="${2:?--profile needs a directory}"; shift 2 ;;
    --dry-run) DRY_RUN=1; shift ;;
    -h|--help) usage; exit 0 ;;
    *) echo "unknown argument: $1" >&2; usage >&2; exit 2 ;;
  esac
done

die() { printf 'error: %s\n' "$*" >&2; exit 1; }

[[ -n "$KEYBOX" ]] || die "--keybox is required"
[[ -f "$KEYBOX" ]] || die "keybox not found: ${KEYBOX}"
[[ -s "$KEYBOX" ]] || die "keybox is empty: ${KEYBOX}"
grep -qi '<keybox' "$KEYBOX" || die "keybox does not look like XML with a <keybox> root"
[[ -n "$P256" && -f "$P256" ]] || P256=""

"${HERE}/validate-sources.sh" >/dev/null

if [[ -z "$PROFILE" ]]; then
  printf 'keybox: %s (%s bytes, valid XML root)\n' "$KEYBOX" "$(wc -c < "$KEYBOX" | tr -d ' ')"
  printf 'no --profile given; nothing copied\n'
  exit 0
fi

mkdir -p "$PROFILE"
copy_if_changed() {
  local src="$1" dest="$2" label="$3"
  if [[ -f "$dest" ]] && cmp -s "$src" "$dest"; then
    printf '%s: unchanged (%s)\n' "$label" "$dest"
    return 0
  fi
  if [[ "$DRY_RUN" == "1" ]]; then
    printf '%s: would update %s\n' "$label" "$dest"
    return 0
  fi
  cp "$src" "$dest"
  chmod 600 "$dest" 2>/dev/null || true
  printf '%s: updated %s\n' "$label" "$dest"
}

copy_if_changed "$KEYBOX" "${PROFILE}/keybox.xml" "keybox"
if [[ -n "$P256" ]]; then
  copy_if_changed "$P256" "${PROFILE}/p256.key" "p256"
fi

if [[ "$DRY_RUN" == "1" ]]; then
  printf 'dry run: no files were written\n'
fi