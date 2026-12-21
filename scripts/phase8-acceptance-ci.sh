#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$ZELODROID_ACCEPTANCE_EVIDENCE"
cleanup() {
  docker unpause "$ZELODROID_ACCEPTANCE_POSTGRES_CONTAINER" >/dev/null 2>&1 || true
  docker ps -a --filter name=acceptance-probe- --format '{{.Names}}' | while read -r c; do docker rm -f "$c" || true; done
  docker ps -a --filter label=com.zelodroid.gateway-profile --format '{{.Names}}' | while read -r c; do docker rm -f "$c" || true; done
  docker ps -a --filter label=com.zelodroid.runtime-slot --format '{{.Names}}' | while read -r c; do docker rm -f "$c" || true; done
  docker rm -f zelodroid-snapshot-registry acceptance-s3 >/dev/null 2>&1 || true
  docker volume ls --filter name=zelodroid- --format '{{.Name}}' | while read -r v; do docker volume rm "$v" || true; done
  for slot in $(seq 1 5); do sudo umount "$ZELODROID_E2E_BINDER_ROOT/$slot" || true; done
}
trap cleanup EXIT
sudo apt-get update -qq
sudo apt-get install -y adb
sudo bash infra/provision/runtime-slots.sh 5 "$ZELODROID_E2E_BINDER_ROOT"
docker pull redroid/redroid@sha256:a6c464bbedcf1dcb67dbf91f329fbb19bee5b50631f0ca6bda6ed7c41b0e64e2
docker build -t "$ZELODROID_E2E_GATEWAY_IMAGE" infra/gateway/fleet
export ZELODROID_E2E_WORKER_BINARY="$RUNNER_TEMP/acceptance-worker"
(cd worker-agent && go build -o "$ZELODROID_E2E_WORKER_BINARY" ./cmd/agent)
if [[ "$ZELODROID_ACCEPTANCE_MODE" == snapshots || "$ZELODROID_ACCEPTANCE_MODE" == smoke || "$ZELODROID_ACCEPTANCE_MODE" == load ]]; then
  bash infra/provision/snapshot-registry.sh 5000
  docker pull ubuntu:24.04
  printf '{"identities":[{"name":"lab","credentials":[{"accessKey":"phase8lab","secretKey":"phase8lab-fixture-only"}],"actions":["Admin","Read","Write","List","Tagging"]}]}' > "$RUNNER_TEMP/s3.json"
  docker run -d --name acceptance-s3 -p 127.0.0.1:9000:9000 -v "$RUNNER_TEMP/s3.json:/etc/seaweedfs/s3.json:ro" chrislusf/seaweedfs@sha256:e4e570cd727558979068815dab8ab2a21c125d7f84aa5c90500f279735ee0674 server -s3 -filer -s3.port=9000 -ip.bind=0.0.0.0 -dir=/data -s3.config=/etc/seaweedfs/s3.json
  for attempt in $(seq 1 30); do if curl -sS http://127.0.0.1:9000/ >/dev/null; then break; fi; sleep 2; done
  curl -sS http://127.0.0.1:9000/ >/dev/null
  export ZELODROID_ARTIFACT_S3_ENDPOINT=http://127.0.0.1:9000 ZELODROID_ARTIFACT_S3_BUCKET=phase8-acceptance ZELODROID_ARTIFACT_S3_ACCESS_KEY=phase8lab ZELODROID_ARTIFACT_S3_SECRET_KEY=phase8lab-fixture-only
fi
cd control-plane
go test ./internal/httpapi -run '^TestPhase8Acceptance$' -timeout 110m -count=1 -json | tee "$ZELODROID_ACCEPTANCE_EVIDENCE/test.jsonl"
