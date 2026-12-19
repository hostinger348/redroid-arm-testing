#!/usr/bin/env bash
# Provision independent binderfs superblocks before starting an isolated worker.
set -euo pipefail

capacity="${1:?usage: runtime-slots.sh CAPACITY [BINDER_ROOT]}"
root="${2:-/var/lib/fleet/binderfs}"
if [[ $EUID != 0 || ! $capacity =~ ^[1-9][0-9]*$ || $capacity -gt 100 || $root != /* ]]; then
  echo 'Run as root with a capacity between 1 and 100 and an absolute binder root.' >&2
  exit 1
fi

modprobe binder_linux devices=binder,hwbinder,vndbinder
install -d -m 0755 "$root"
declare -A superblocks=()
for ((slot=1; slot<=capacity; slot++)); do
  directory="$root/$slot"
  install -d -m 0755 "$directory"
  if ! mountpoint -q "$directory"; then
    mount -t binder binder "$directory"
  fi
  if [[ $(findmnt -n -o FSTYPE --mountpoint "$directory") != binder ]]; then
    echo "Slot $slot is not a binderfs mount." >&2
    exit 1
  fi
  for node in binder hwbinder vndbinder; do
    [[ -c "$directory/$node" ]] || { echo "Missing binder device $directory/$node" >&2; exit 1; }
    chmod 0666 "$directory/$node"
  done
  device=$(stat -c '%d' "$directory")
  if [[ -n ${superblocks[$device]:-} ]]; then
    echo "Slot $slot shares a binderfs superblock with slot ${superblocks[$device]}." >&2
    exit 1
  fi
  superblocks[$device]=$slot
done
printf 'Provisioned %s independent binderfs runtime slots under %s\n' "$capacity" "$root"
