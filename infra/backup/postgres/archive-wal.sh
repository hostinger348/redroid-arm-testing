#!/usr/bin/env bash
# Phase 9 Step 10 — continuous WAL archiving setup and verification.
# Usage: archive-wal.sh <archive-dir> <pg-data-dir> [port]
# Enables archive_mode with a copy-based archive_command, restarts the
# cluster, forces a WAL switch and verifies a segment landed in the archive.
set -euo pipefail

ARCHIVE_DIR="${1:?archive directory required}"
PGDATA="${2:?postgres data directory required}"
PORT="${3:-55432}"
PGCTL="$(command -v pg_ctl)"
PSQL="$(command -v psql)"
mkdir -p "$ARCHIVE_DIR"

"$PSQL" -h 127.0.0.1 -p "$PORT" -U zelo -d postgres -v ON_ERROR_STOP=1 \
  -c "ALTER SYSTEM SET wal_level = 'replica'" \
  -c "ALTER SYSTEM SET archive_mode = 'on'" \
  -c "ALTER SYSTEM SET archive_command = 'test ! -f \"$ARCHIVE_DIR/%f\" && cp \"%p\" \"$ARCHIVE_DIR/%f\"'"

"$PGCTL" -D "$PGDATA" -o "-p $PORT" restart -w -t 60

"$PSQL" -h 127.0.0.1 -p "$PORT" -U zelo -d postgres -v ON_ERROR_STOP=1 \
  -c "SELECT pg_switch_wal()" >/dev/null

for _ in $(seq 1 30); do
  if find "$ARCHIVE_DIR" -type f | grep -q .; then
    echo "{\"archived\":true,\"segments\":$(find "$ARCHIVE_DIR" -type f | wc -l)}"
    exit 0
  fi
  sleep 1
done
echo "no WAL segment archived within 30s" >&2
exit 1