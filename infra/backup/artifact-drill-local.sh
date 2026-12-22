#!/usr/bin/env bash
# Phase 10 Step 8 — local artifact DR drill against a pinned SeaweedFS pair.
# Usage: artifact-drill-local.sh <tools-dir> <work-dir>
# Launches source (9000) and replica (9001) S3 fixtures, seeds two objects,
# runs artifact-replicate.sh, restores from the replica and compares bytes.
# Production artifact stores remain operator-supplied; this is a fixture drill.
set -euo pipefail
TOOLS="${1:?tools dir required}"
WORK="${2:?work dir required}"
PROD="${ZELODROID_PRODUCT_DIR:-C:/Users/pc/Downloads/new}"
WEED="$TOOLS/seaweedfs/weed.exe"
RCLONE_DIR="$(ls -d "$TOOLS"/rclone-*-windows-amd64 | head -1)"
export PATH="$RCLONE_DIR:$PATH"
mkdir -p "$WORK/src" "$WORK/dst" "$WORK/seed" "$WORK/restore"
printf '{"identities":[{"name":"src","credentials":[{"accessKey":"phase10src","secretKey":"phase10src-fixture"}],"actions":["Admin","Read","Write","List"]}]}' > "$WORK/src.json"
printf '{"identities":[{"name":"dst","credentials":[{"accessKey":"phase10dst","secretKey":"phase10dst-fixture"}],"actions":["Admin","Read","Write","List"]}]}' > "$WORK/dst.json"
printf '{"drill":"phase10-step8","object":1}' > "$WORK/seed/report.json"
head -c 4096 /dev/urandom > "$WORK/seed/marker.bin"

"$WEED" server -s3 -filer -ip=127.0.0.1 -ip.bind=127.0.0.1 -dir="$WORK/src" -s3.config="$WORK/src.json" \
  -master.port=9333 -volume.port=8081 -filer.port=8888 -s3.port=9000 > "$WORK/src.log" 2>&1 &
SRC_PID=$!
"$WEED" server -s3 -filer -ip=127.0.0.1 -ip.bind=127.0.0.1 -dir="$WORK/dst" -s3.config="$WORK/dst.json" \
  -master.port=9334 -volume.port=8082 -filer.port=8889 -s3.port=9001 > "$WORK/dst.log" 2>&1 &
DST_PID=$!
trap 'kill $SRC_PID $DST_PID 2>/dev/null || true' EXIT
for port in 9000 9001; do
  for attempt in $(seq 1 60); do
    curl -s -o /dev/null "http://127.0.0.1:$port/" && break
    sleep 2
  done
  curl -s -o /dev/null "http://127.0.0.1:$port/"
done

SRC_FLAGS=(--s3-provider Other --s3-endpoint http://127.0.0.1:9000 --s3-access-key-id phase10src --s3-secret-access-key phase10src-fixture --s3-force-path-style)
DST_FLAGS=(--s3-provider Other --s3-endpoint http://127.0.0.1:9001 --s3-access-key-id phase10dst --s3-secret-access-key phase10dst-fixture --s3-force-path-style)
rclone mkdir "${SRC_FLAGS[@]}" ":s3:phase10-src"
rclone copy "${SRC_FLAGS[@]}" "$WORK/seed" ":s3:phase10-src"
if [ "${ZELODROID_DRILL_DEBUG:-}" = "1" ]; then
  rclone lsjson "${SRC_FLAGS[@]}" ":s3:phase10-src" --recursive
fi

SRC_ACCESS_KEY=phase10src SRC_SECRET_KEY=phase10src-fixture \
DST_ACCESS_KEY=phase10dst DST_SECRET_KEY=phase10dst-fixture \
  bash "$PROD/infra/backup/artifact-replicate.sh" http://127.0.0.1:9000 phase10-src http://127.0.0.1:9001 phase10-dst

rclone sync "${DST_FLAGS[@]}" ":s3:phase10-dst" "$WORK/restore"
for f in report.json marker.bin; do
  a="$(sha256sum "$WORK/seed/$f" | cut -d' ' -f1)"
  b="$(sha256sum "$WORK/restore/$f" | cut -d' ' -f1)"
  [ "$a" = "$b" ] || { echo "restore mismatch: $f" >&2; exit 1; }
done
echo "{\"artifact_drill\":\"ok\",\"objects\":2,\"byte_identical\":true}"