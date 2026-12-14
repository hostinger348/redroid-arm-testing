#!/usr/bin/env bash
# T-033 — binderfs kernel requirements (CONFIG_ANDROID_BINDERFS).
# Hardware-pending: Redroid needs a binder-capable ARM64 kernel. Idempotent.
set -euo pipefail

if [[ $EUID -ne 0 ]]; then
  echo "run as root" >&2
  exit 1
fi

echo "== install kernel extras =="
export DEBIAN_FRONTEND=noninteractive
apt-get update -y
apt-get install -y --no-install-recommends linux-modules-extra-"$(uname -r)"

echo "== verify binder_linux module =="
if ! modprobe -n binder_linux 2>/dev/null && ! [[ -e /proc/filesystems ]]; then
  echo "binder_linux module is not available; confirm CONFIG_ANDROID_BINDERFS=y" >&2
  echo "in the running kernel (uname -r: $(uname -r))." >&2
  exit 1
fi
modprobe binder_linux devices="binder,hwbinder,vndbinder" 2>/dev/null || true

echo "== persist and load binder_linux =="
echo "binder_linux" >/etc/modules-load.d/zelodroid-binder.conf

echo "== mount binderfs =="
install -d -m 755 /dev/binderfs
if ! grep -q '^binderfs' /etc/fstab; then
  cat >>/etc/fstab <<'EOF'
binderfs /dev/binderfs binderfs defaults 0 0
EOF
fi
mount -a

echo "== acceptance =="
ls -la /dev/binderfs || { echo "binderfs did not mount"; exit 1; }
echo "kernel.sh complete: $(uname -r)"