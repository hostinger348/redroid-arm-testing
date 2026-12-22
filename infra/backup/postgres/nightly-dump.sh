#!/usr/bin/env bash
# Phase 9 Step 10 — nightly full PostgreSQL dump.
# Usage: nightly-dump.sh <dump-dir> [pg-connection-uri]
# Produces a timestamped custom-format dump plus a SHA-256 sidecar.
set -euo pipefail

DUMP_DIR="${1:?dump directory required}"
PGURI="${2:-${ZELODROID_DATABASE_URL:?ZELODROID_DATABASE_URL or URI argument required}}"
mkdir -p "$DUMP_DIR"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="$DUMP_DIR/zelodroid-$STAMP.dump"

pg_dump --format=custom --no-owner --no-privileges "$PGURI" > "$OUT"
sha256sum "$OUT" > "$OUT.sha256"

# Retain 14 nightly generations.
find "$DUMP_DIR" -name 'zelodroid-*.dump' -mtime +14 -delete
find "$DUMP_DIR" -name 'zelodroid-*.dump.sha256' -mtime +14 -delete
echo "{\"dump\":\"$OUT\",\"bytes\":$(stat -c '%s' "$OUT")}"