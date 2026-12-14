#!/usr/bin/env bash
# T-032 — Ubuntu 24.04 LTS base provisioning.
# Hardware-pending: runs on an ARM64 bare-metal host, not the x86 Windows dev
# machine. Idempotent; safe to re-run.
set -euo pipefail

# --- Config (override via environment) ---------------------------------------
ADMIN_USER="${ADMIN_USER:-zelodroid}"
ADMIN_KEY_FILE="${ADMIN_KEY_FILE:-}"
HOSTNAME_NAME="${HOSTNAME_NAME:-zelodroid-worker}"
SSH_PORT="${SSH_PORT:-22}"

if [[ $EUID -ne 0 ]]; then
  echo "run as root" >&2
  exit 1
fi

echo "== hostname =="
hostnamectl set-hostname "${HOSTNAME_NAME}"

echo "== base packages =="
export DEBIAN_FRONTEND=noninteractive
apt-get update -y
apt-get upgrade -y
apt-get install -y --no-install-recommends \
  ca-certificates curl gnupg lsb-release ufw unattended-upgrades update-notifier-common \
  lvm2 cryptsetup e2fsprogs iptables iproute2 tcpdump conntrack jq

echo "== non-root admin user =="
if ! id -u "${ADMIN_USER}" >/dev/null 2>&1; then
  useradd --create-home --shell /bin/bash --groups sudo "${ADMIN_USER}"
fi

# SSH key-only auth for the admin user.
if [[ -n "${ADMIN_KEY_FILE}" ]]; then
  install -d -m 700 -o "${ADMIN_USER}" -g "${ADMIN_USER}" "/home/${ADMIN_USER}/.ssh"
  install -m 600 -o "${ADMIN_USER}" -g "${ADMIN_USER}" "${ADMIN_KEY_FILE}" "/home/${ADMIN_USER}/.ssh/authorized_keys"
fi

echo "== SSH hardening =="
sed -i -E 's/^#?PasswordAuthentication .*/PasswordAuthentication no/' /etc/ssh/sshd_config
sed -i -E 's/^#?PermitRootLogin .*/PermitRootLogin no/' /etc/ssh/sshd_config
sed -i -E "s/^#?Port .*/Port ${SSH_PORT}/" /etc/ssh/sshd_config
systemctl enable --now ssh
systemctl reload ssh

echo "== firewall: only approved ports =="
ufw default deny incoming
ufw default allow outgoing
ufw allow "${SSH_PORT}/tcp" comment 'SSH'
# The worker agent's mTLS listener is only reachable from the control plane's
# private subnet; adjust the source CIDR to the deployment's reality.
ufw allow from "${CONTROL_PLANE_CIDR:-10.0.0.0/8}" to any port "${WORKER_MTLS_PORT:-8443}" proto tcp comment 'worker agent mTLS'
ufw --force enable

echo "== unattended upgrades =="
cat >/etc/apt/apt.conf.d/20auto-upgrades <<'EOF'
APT::Periodic::Update-Package-Lists "1";
APT::Periodic::Unattended-Upgrade "1";
APT::Periodic::AutocleanInterval "7";
EOF

echo "host.sh complete; reboot recommended before continuing."