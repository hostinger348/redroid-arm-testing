#!/usr/bin/env bash
# Part 3.4 — point-to-point veth pair between the gateway and phone containers.
# No bridge, no host route: the phone's ONLY interface is one end of the veth
# pair; the other end lives in the gateway's network namespace.
#
# Usage:
#   veth-pair.sh create <N> <gateway-pid|netns> <phone-pid|netns>
#   veth-pair.sh destroy <N>
#
# Subnet per device: 10.0.N.0/30 (gateway .1, phone .2).
set -euo pipefail

action="${1:-}"
N="${2:-}"
GATEWAY_NS="${3:-}"
PHONE_NS="${4:-}"

if [[ "$action" != "create" && "$action" != "destroy" ]]; then
  echo "usage: veth-pair.sh <create|destroy> <N> [gateway-ns] [phone-ns]" >&2
  exit 2
fi

GATEWAY_VETH="veth${N}g"
PHONE_VETH="veth${N}p"

case "$action" in
create)
  if [[ -z "$GATEWAY_NS" || -z "$PHONE_NS" ]]; then
    echo "create requires a gateway and a phone network namespace" >&2
    exit 2
  fi
  ip link add "${GATEWAY_VETH}" type veth peer name "${PHONE_VETH}"

  # Gateway side (.1), phone side (.2), /30 point-to-point.
  ip link set "${GATEWAY_VETH}" netns "${GATEWAY_NS}"
  ip -n "${GATEWAY_NS}" link set lo up
  ip -n "${GATEWAY_NS}" addr add "10.0.${N}.1/30" dev "${GATEWAY_VETH}"
  ip -n "${GATEWAY_NS}" link set "${GATEWAY_VETH}" up

  ip link set "${PHONE_VETH}" netns "${PHONE_NS}"
  ip -n "${PHONE_NS}" link set "${PHONE_VETH}" name eth0
  # Set the injected MAC (Layer 4 of the identity schema) BEFORE the link is up.
  ip -n "${PHONE_NS}" link set eth0 address "${PHONE_MAC:-02:00:00:00:00:0${N}}"
  ip -n "${PHONE_NS}" addr add "10.0.${N}.2/30" dev eth0
  ip -n "${PHONE_NS}" link set eth0 mtu "${PHONE_MTU:-1500}" up
  ip -n "${PHONE_NS}" link set lo up
  # `onlink` keeps the point-to-point /30 default route valid even when the
  # kernel cannot prove the nexthop as on-link from the interface prefix.
  ip -n "${PHONE_NS}" route add default via "10.0.${N}.1" dev eth0 onlink
  echo "created veth pair ${GATEWAY_VETH}<->${PHONE_VETH} on 10.0.${N}.0/30"
  ;;
destroy)
  # Removing one end destroys the pair; both ends disappear from their netns.
  ip -n "${GATEWAY_NS:-}" link del "${GATEWAY_VETH}" 2>/dev/null || \
    ip link del "${GATEWAY_VETH}" 2>/dev/null || \
    echo "veth pair already gone"
  ;;
esac