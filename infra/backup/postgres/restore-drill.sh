#!/usr/bin/env bash
# Phase 9 Step 10 — restore drill into a disposable database.
# Usage: restore-drill.sh <dump-file> <drill-db-name> [pg-connection-uri-base]
# Verifies the sidecar hash, restores into a fresh database, checks the schema
# version and reports elapsed seconds (the measured restore RTO sample).
set -euo pipefail

DUMP="${1:?dump file required}"
DRILL_DB="${2:?drill database name required}"
BASE="${3:-postgres://zelo@127.0.0.1:55432}"
case "$DRILL_DB" in *_drill) ;; *) echo "drill database must end in _drill" >&2; exit 1;; esac

sha256sum -c "$DUMP.sha256"
START="$(date +%s)"
psql "$BASE/postgres" -v ON_ERROR_STOP=1 -c "DROP DATABASE IF EXISTS $DRILL_DB" -c "CREATE DATABASE $DRILL_DB"
pg_restore --no-owner --no-privileges -d "$BASE/$DRILL_DB" "$DUMP"
VERSION="$(psql "$BASE/$DRILL_DB" -tAc "SELECT version_id FROM goose_db_version ORDER BY id DESC LIMIT 1")"
TABLES="$(psql "$BASE/$DRILL_DB" -tAc "SELECT count(*) FROM information_schema.tables WHERE table_schema='public'")"
psql "$BASE/postgres" -v ON_ERROR_STOP=1 -c "DROP DATABASE $DRILL_DB"
END="$(date +%s)"
echo "{\"restored\":true,\"schema_version\":$VERSION,\"tables\":$TABLES,\"elapsed_seconds\":$((END-START))}"