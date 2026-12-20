#!/usr/bin/env bash
# Runs on a disposable ARM64 GitHub-hosted runner, never a private server.
set -euo pipefail
umask 077
[[ ${GITHUB_ACTIONS:-} == true && $(uname -m) == aarch64 ]]
[[ ${ZELODROID_PROVIDER_SESSION_ID:-} =~ ^[0-9a-f-]{36}$ && ${GITHUB_RUN_ID:-} =~ ^[0-9]+$ ]]
[[ ${ZELODROID_WORKER_URL:-} == https://* && ${#ZELODROID_PROVIDER_CALLBACK_TOKEN} -ge 32 ]]
[[ ${ZELODROID_PROVIDER_IMAGE:-} =~ @sha256:[a-f0-9]{64}$ ]]
work=$(mktemp -d)
profile=''
registry="zelodroid-provider-registry-${GITHUB_RUN_ID}"
cleanup() {
  if [[ $profile =~ ^[0-9a-f-]{36}$ ]]; then
    docker rm -f "zelodroid-$profile" "zelodroid-$profile-gateway" >/dev/null 2>&1 || true
    while IFS= read -r volume; do
      if [[ $volume == "zelodroid-$profile-data" || $volume == "zelodroid-$profile-data-"* ]]; then
        docker volume rm "$volume" >/dev/null 2>&1 || true
      fi
    done < <(docker volume ls --format '{{.Name}}')
  fi
  docker rm -f "$registry" >/dev/null 2>&1 || true
  rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

printf '%s\n' "$ZELODROID_WORKER_CA" > "$work/ca.pem"
mkdir -p "$work/config" "$work/state"
sudo apt-get update -qq
sudo apt-get install -y adb aapt apksigner android-sdk jq
sudo bash infra/provision/runtime-slots.sh 1 /var/lib/fleet/binderfs
export ANDROID_HOME=/usr/lib/android-sdk ANDROID_SDK_ROOT=/usr/lib/android-sdk
npm install -g appium@2.19.0
appium driver install uiautomator2@4.2.1
docker pull "$ZELODROID_PROVIDER_IMAGE"
template_args=()
if [[ -n ${ZELODROID_PROVIDER_TEMPLATE_URL:-} || -n ${ZELODROID_PROVIDER_TEMPLATE_SHA256:-} ]]; then
  [[ ${ZELODROID_PROVIDER_TEMPLATE_URL:-} == https://* && ${ZELODROID_PROVIDER_TEMPLATE_SHA256:-} =~ ^[a-fA-F0-9]{64}$ ]]
  curl --silent --show-error --fail --proto '=https' --max-time 300 "$ZELODROID_PROVIDER_TEMPLATE_URL" -o "$work/data-template.tar"
  printf '%s  %s\n' "$ZELODROID_PROVIDER_TEMPLATE_SHA256" "$work/data-template.tar" | sha256sum --check --status
  template_args=(--data-template "$work/data-template.tar" --data-template-sha256 "$ZELODROID_PROVIDER_TEMPLATE_SHA256")
fi
docker build -t zelodroid-provider-gateway:session infra/gateway/fleet
docker run -d --name "$registry" -p 127.0.0.1:5000:5000 registry:2 >/dev/null
worker_dir=worker-agent
[[ -d $worker_dir ]] || worker_dir=android-fleet-worker
(cd "$worker_dir" && go build -o "$work/worker" ./cmd/agent)

# Only after provisioning does the backend accept the fifteen-minute lease.
# The callback secret is available only as an operator-managed GitHub secret.
for attempt in $(seq 1 15); do
  status=$(curl --silent --show-error --max-time 15 --cacert "$work/ca.pem" \
    -o "$work/claim.json" -w '%{http_code}' \
    -H "Authorization: Bearer $ZELODROID_PROVIDER_CALLBACK_TOKEN" \
    -H 'Content-Type: application/json' \
    --data "{\"run_id\":$GITHUB_RUN_ID}" \
    "$ZELODROID_WORKER_URL/v1/providers/github/$ZELODROID_PROVIDER_SESSION_ID/claim")
  [[ $status == 200 ]] && break
  [[ $status == 409 ]] || exit 1
  sleep 2
done
[[ $status == 200 ]]
profile=$(jq -er '.profile_id' "$work/claim.json")
[[ $profile =~ ^[0-9a-f-]{36}$ ]]
code=$(jq -er '.enrollment_code' "$work/claim.json")
printf '::add-mask::%s\n' "$code"
deadline=$(jq -er '.expires_at' "$work/claim.json")
printf '%s' "$ZELODROID_PROVIDER_GATEWAY_CONFIG" | jq -e --arg profile "$profile" '.profiles[$profile].primary | select(.proxy_ip and .proxy_port and .dns_ip and .country_code and .egress_ip and .verification_ip and .verification_host and .verification_path)' > "$work/config/$profile.json"
if printf '%s' "$ZELODROID_PROVIDER_GATEWAY_CONFIG" | jq -e --arg profile "$profile" '.profiles[$profile].retry' > "$work/config/$profile.retry.json"; then :; else rm -f "$work/config/$profile.retry.json"; fi
chmod 0600 "$work/config/"*.json
unset ZELODROID_PROVIDER_CALLBACK_TOKEN ZELODROID_PROVIDER_GATEWAY_CONFIG ZELODROID_PROVIDER_TEMPLATE_URL ZELODROID_WORKER_CA
seconds=$(( $(date -u -d "$deadline" +%s) - $(date -u +%s) ))
(( seconds > 0 && seconds <= 900 ))

# A local hard deadline protects the session even if the backend disconnects.
timeout --signal=TERM --kill-after=5s "${seconds}s" "$work/worker" \
  --control-plane "$ZELODROID_WORKER_URL" --ca-cert "$work/ca.pem" \
  --enroll-code "$code" --state-dir "$work/state" --heartbeat-interval 1s \
  --runtime-slots 1 --binder-root /var/lib/fleet/binderfs \
  --redroid-image "$ZELODROID_PROVIDER_IMAGE" --snapshot-registry 127.0.0.1:5000 \
  --gateway-image zelodroid-provider-gateway:session --gateway-config-dir "$work/config" "${template_args[@]}"
