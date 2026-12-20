#!/usr/bin/env bash
# Run during a registry maintenance window, after snapshot workers are drained.
# Registry manifest deletion is automatic; offline GC reclaims orphan blobs.
set -euo pipefail
name=zelodroid-snapshot-registry
image=$(docker inspect --format '{{.Config.Image}}' "$name")
config=$(docker inspect --format '{{index .Config.Cmd 0}}' "$name")
[[ $config == /* ]] || { echo 'Unable to locate registry configuration' >&2; exit 1; }
docker stop "$name" >/dev/null
trap 'docker start "$name" >/dev/null' EXIT
docker run --rm --network none --entrypoint registry \
  -v zelodroid-snapshot-registry-data:/var/lib/registry \
  "$image" garbage-collect --delete-untagged "$config"
