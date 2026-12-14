#!/usr/bin/env bash
# T-034 — Docker CE install and daemon configuration.
# Hardware-pending. Idempotent.
set -euo pipefail

DOCKER_USER="${DOCKER_USER:-zelodroid}"

if [[ $EUID -ne 0 ]]; then
  echo "run as root" >&2
  exit 1
fi

echo "== install docker ce =="
if ! command -v docker >/dev/null 2>&1; then
  export DEBIAN_FRONTEND=noninteractive
  install -m 0755 -d /etc/apt/keyrings
  curl -fsSL https://download.docker.com/linux/ubuntu/gpg -o /etc/apt/keyrings/docker.asc
  chmod a+r /etc/apt/keyrings/docker.asc
  echo "deb [arch=$(dpkg --print-architecture) signed-by=/etc/apt/keyrings/docker.asc] https://download.docker.com/linux/ubuntu $(. /etc/os-release && echo "$VERSION_CODENAME") stable" \
    >/etc/apt/sources.list.d/docker.list
  apt-get update -y
  apt-get install -y --no-install-recommends docker-ce docker-ce-cli containerd.io docker-buildx-plugin docker-compose-plugin
fi

echo "== configure daemon =="
# Default-address-pools keeps per-profile subnets out of the host's routing
# table; the veth pairs are created manually and never bridged.
install -d -m 755 /etc/docker
cat >/etc/docker/daemon.json <<'EOF'
{
  "log-driver": "json-file",
  "log-opts": { "max-size": "10m", "max-file": "3" },
  "default-address-pools": [
    { "base": "172.30.0.0/16", "size": 24 }
  ]
}
EOF

echo "== add worker user to docker group =="
if id -u "${DOCKER_USER}" >/dev/null 2>&1; then
  usermod -aG docker "${DOCKER_USER}"
fi

systemctl enable --now docker

echo "== acceptance =="
docker run --rm hello-world >/dev/null
echo "docker.sh complete"