#!/usr/bin/env bash
# T-054 — validate the keybox source list without touching the network.
#
# Usage: validate-sources.sh [sources.json]
#
# Fails closed. A source is accepted only when it carries an id, a provenance
# reference, an authorised_by field and authorised=true. If an archive is
# referenced, its SHA256 must match the recorded digest. Live crawling is
# rejected outright: the pinned KeyCrawler tool is a validator, not a fetcher.
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
SOURCES="${1:-${HERE}/sources.json}"

die() { printf 'error: %s\n' "$*" >&2; exit 1; }
command -v jq >/dev/null || die "jq is required"
[[ -f "$SOURCES" ]] || die "sources file not found: ${SOURCES}"
jq -e . "$SOURCES" >/dev/null || die "sources file is not valid JSON: ${SOURCES}"

live="$(jq -r '.live_crawl // false' "$SOURCES")"
[[ "$live" == "false" ]] || die "live_crawl must be false; this pipeline never crawls for keyboxes"

count="$(jq -r '.sources | length' "$SOURCES")"
printf 'sources: %s\n' "$count"

i=0
while [[ "$i" -lt "$count" ]]; do
  entry="$(jq -c ".sources[$i]" "$SOURCES")"
  id="$(printf '%s' "$entry" | jq -r '.id // empty')"
  provenance="$(printf '%s' "$entry" | jq -r '.provenance // empty')"
  authorised_by="$(printf '%s' "$entry" | jq -r '.authorised_by // empty')"
  authorised="$(printf '%s' "$entry" | jq -r '.authorised // false')"

  [[ -n "$id" ]] || die "source ${i} has no id"
  [[ -n "$provenance" ]] || die "${id}: missing provenance"
  [[ -n "$authorised_by" ]] || die "${id}: missing authorised_by"
  [[ "$authorised" == "true" ]] || die "${id}: not authorised"

  archive="$(printf '%s' "$entry" | jq -r '.archive.path // empty')"
  if [[ -n "$archive" ]]; then
    expected="$(printf '%s' "$entry" | jq -r '.archive.sha256 // empty')"
    [[ -n "$expected" ]] || die "${id}: archive has no sha256"
    [[ -f "$archive" ]] || die "${id}: archive not found: ${archive}"
    actual="$(sha256sum "$archive" | awk '{print $1}')"
    [[ "$actual" == "$expected" ]] || die "${id}: sha256 mismatch (${actual})"
    printf 'ok   %s (archive verified)\n' "$id"
  else
    printf 'ok   %s (declaration only)\n' "$id"
  fi
  i=$((i + 1))
done

printf 'keycrawler sources validated; live crawling stays disabled\n'