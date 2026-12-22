#!/usr/bin/env bash
# Phase 9 Step 10 — tenant-artifact replication between S3-compatible stores.
# Usage: artifact-replicate.sh <src-endpoint> <src-bucket> <dst-endpoint> <dst-bucket>
# Credentials: SRC_ACCESS_KEY/SRC_SECRET_KEY and DST_ACCESS_KEY/DST_SECRET_KEY.
# The lab fixture stages through a local directory; production deployments may
# substitute native cross-region replication or rclone server-side transfer.
set -euo pipefail

# SeaweedFS-class fixtures reject AWS CLI v2 default flexible checksums.
export AWS_REQUEST_CHECKSUM_CALCULATION=when_required
export AWS_RESPONSE_CHECKSUM_VALIDATION=when_required

SRC_ENDPOINT="${1:?source endpoint required}"
SRC_BUCKET="${2:?source bucket required}"
DST_ENDPOINT="${3:?replica endpoint required}"
DST_BUCKET="${4:?replica bucket required}"
: "${SRC_ACCESS_KEY:?}" "${SRC_SECRET_KEY:?}" "${DST_ACCESS_KEY:?}" "${DST_SECRET_KEY:?}"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

if command -v aws >/dev/null 2>&1; then
  SRC_ACCESS_KEY_ID="$SRC_ACCESS_KEY" AWS_ACCESS_KEY_ID="$SRC_ACCESS_KEY" AWS_SECRET_ACCESS_KEY="$SRC_SECRET_KEY" \
    aws --endpoint-url "$SRC_ENDPOINT" s3 sync "s3://$SRC_BUCKET" "$STAGE" --only-show-errors
  AWS_ACCESS_KEY_ID="$DST_ACCESS_KEY" AWS_SECRET_ACCESS_KEY="$DST_SECRET_KEY" \
    aws --endpoint-url "$DST_ENDPOINT" s3 sync "$STAGE" "s3://$DST_BUCKET" --only-show-errors
  SRC_COUNT="$(AWS_ACCESS_KEY_ID="$SRC_ACCESS_KEY" AWS_SECRET_ACCESS_KEY="$SRC_SECRET_KEY" aws --endpoint-url "$SRC_ENDPOINT" s3 ls "s3://$SRC_BUCKET" --recursive | wc -l)"
  DST_COUNT="$(AWS_ACCESS_KEY_ID="$DST_ACCESS_KEY" AWS_SECRET_ACCESS_KEY="$DST_SECRET_KEY" aws --endpoint-url "$DST_ENDPOINT" s3 ls "s3://$DST_BUCKET" --recursive | wc -l)"
else
  # Operator hosts without the AWS CLI (e.g. the owner PC) use rclone.
  command -v rclone >/dev/null 2>&1 || { echo "artifact replication requires aws or rclone" >&2; exit 1; }
  SRC_FLAGS=(--s3-provider Other --s3-endpoint "$SRC_ENDPOINT" --s3-access-key-id "$SRC_ACCESS_KEY" --s3-secret-access-key "$SRC_SECRET_KEY" --s3-force-path-style)
  DST_FLAGS=(--s3-provider Other --s3-endpoint "$DST_ENDPOINT" --s3-access-key-id "$DST_ACCESS_KEY" --s3-secret-access-key "$DST_SECRET_KEY" --s3-force-path-style)
  rclone mkdir "${SRC_FLAGS[@]}" ":s3:$SRC_BUCKET"
  rclone mkdir "${DST_FLAGS[@]}" ":s3:$DST_BUCKET"
  rclone sync "${SRC_FLAGS[@]}" ":s3:$SRC_BUCKET" "$STAGE"
  rclone sync "${DST_FLAGS[@]}" "$STAGE" ":s3:$DST_BUCKET"
  SRC_COUNT="$(rclone lsjson "${SRC_FLAGS[@]}" ":s3:$SRC_BUCKET" --recursive --files-only | grep -c '"Path":')"
  DST_COUNT="$(rclone lsjson "${DST_FLAGS[@]}" ":s3:$DST_BUCKET" --recursive --files-only | grep -c '"Path":')"
fi
if [ "$SRC_COUNT" != "$DST_COUNT" ] || [ "$SRC_COUNT" -eq 0 ]; then
  echo "replication count mismatch: source=$SRC_COUNT replica=$DST_COUNT" >&2
  exit 1
fi
echo "{\"replicated\":true,\"objects\":$DST_COUNT}"