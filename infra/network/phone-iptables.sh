#!/usr/bin/env bash
# Part 3.4 — fail-closed iptables ruleset for the phone container.
# Runs INSIDE the phone network namespace. All egress is dropped except the
# gateway link and DNS to the gateway; IPv6 is disabled.
#
# Usage: phone-iptables.sh <N>   # N = device subnet index (gateway 10.0.N.1)
set -euo pipefail

N="${1:?device index N required}"
GATEWAY="10.0.${N}.1"

# Discover the actual interface name — Android may rename eth0 at boot. The
# `@ifN` peer-index suffix that `ip -o link show` appends to veth peers is
# stripped, otherwise the iptables interface match would never fire.
IFACE="$(ip -o link show | awk -F': ' '$2 != "lo" {name=$2; sub(/@.*/, "", name); print name; exit}')"
[[ -n "$IFACE" ]] || { echo "no non-loopback interface found" >&2; exit 1; }
echo "applying fail-closed rules to ${IFACE} (gateway ${GATEWAY})"

# STEP 1: flush
iptables -F
iptables -X
iptables -t nat -F
iptables -t nat -X

# STEP 2: default deny
iptables -P INPUT DROP
iptables -P FORWARD DROP
iptables -P OUTPUT DROP

# STEP 3: loopback
iptables -A INPUT -i lo -j ACCEPT
iptables -A OUTPUT -o lo -j ACCEPT

# STEP 4: the phone's only legitimate inbound peer is the gateway. Accept its
# traffic without depending on per-netns conntrack, which some runtimes do not
# track; the gateway is the sole other end of the point-to-point link anyway.
iptables -A INPUT -i "${IFACE}" -s "${GATEWAY}" -j ACCEPT
iptables -A OUTPUT -o "${IFACE}" -d "${GATEWAY}" -j ACCEPT

# STEP 5: DNS only to the gateway
iptables -A OUTPUT -o "${IFACE}" -d "${GATEWAY}" -p udp --dport 53 -j ACCEPT
iptables -A OUTPUT -o "${IFACE}" -d "${GATEWAY}" -p tcp --dport 53 -j ACCEPT

# STEP 6: block any other DNS (after the ACCEPT rules above)
iptables -A OUTPUT -o "${IFACE}" -p udp --dport 53 -j DROP
iptables -A OUTPUT -o "${IFACE}" -p tcp --dport 53 -j DROP

# STEP 7: disable IPv6
ip6tables -P INPUT DROP
ip6tables -P FORWARD DROP
ip6tables -P OUTPUT DROP
sysctl -w net.ipv6.conf.all.disable_ipv6=1

echo "fail-closed ruleset applied"