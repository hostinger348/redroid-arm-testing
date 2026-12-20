#!/usr/bin/env bash
# Host-local OCI registry for isolated snapshot workers. Its named data volume
# persists across service restarts; no public registry listener is published.
set -euo pipefail
port="${1:-5000}"
[[ $port =~ ^[0-9]+$ && $port -ge 1 && $port -le 65535 ]] || { echo 'Invalid registry port' >&2; exit 1; }
name=zelodroid-snapshot-registry
if docker container inspect "$name" >/dev/null 2>&1; then
  docker start "$name" >/dev/null
else
  docker run -d --name "$name" --restart unless-stopped \
    -p "127.0.0.1:${port}:5000" \
    -e REGISTRY_STORAGE_DELETE_ENABLED=true \
    -v zelodroid-snapshot-registry-data:/var/lib/registry \
    "${ZELODROID_REGISTRY_IMAGE:-registry:2}" >/dev/null
fi
[[ $(docker port "$name" 5000/tcp) == "127.0.0.1:$port" ]] || { echo 'Registry is not bound to its configured loopback port' >&2; exit 1; }
for ((attempt=1; attempt<=30; attempt++)); do
  if curl -fsS "http://127.0.0.1:$port/v2/" >/dev/null; then exit 0; fi
  sleep 1
done
echo 'Snapshot registry is not ready' >&2
exit 1
