#!/bin/sh
# Android's netd can reconfigure the interface while booting. Apply the
# network guard after the framework is ready, using the actual interface.
set -eu
pid="$1"
slot="$2"
gw="10.0.$slot.1"
in_phone() { nsenter -t "$pid" -n "$@"; }
iface="$(in_phone ip -o link show | awk -F': ' '$2 != "lo" { sub(/@.*/, "", $2); print $2; exit }')"
test -n "$iface"
in_phone ip6tables -P INPUT DROP
in_phone ip6tables -P OUTPUT DROP
in_phone ip6tables -P FORWARD DROP
# Apply per-link as well as all/default; netd manages per-link IPv6 state.
in_phone sysctl -w net.ipv6.conf.default.disable_ipv6=1
in_phone sysctl -w net.ipv6.conf.all.disable_ipv6=1
in_phone sysctl -w "net.ipv6.conf.$iface.disable_ipv6=1"
in_phone ip -6 route flush table main
for protocol in tcp udp; do
    if ! in_phone iptables -C OUTPUT -o "$iface" -p "$protocol" --dport 53 ! -d "$gw" -j DROP 2>/dev/null; then
        in_phone iptables -I OUTPUT 1 -o "$iface" -p "$protocol" --dport 53 ! -d "$gw" -j DROP
    fi
done
