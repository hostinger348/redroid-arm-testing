#!/bin/sh
# Run by the host Docker helper before the gateway opens its listeners.
set -eu
slot="$1"
gateway_pid="$2"
phone_pid="$3"
gw="10.0.$slot.1"
phone="10.0.$slot.2"
g="zelo${slot}g"
p="zelo${slot}p"
trap 'ip link del "$g" 2>/dev/null || true; ip link del "$p" 2>/dev/null || true' EXIT
ip link add "$g" type veth peer name "$p"
ip link set "$g" netns "$gateway_pid"
ip link set "$p" netns "$phone_pid"
nsenter -t "$gateway_pid" -n ip addr add "$gw/30" dev "$g"
nsenter -t "$gateway_pid" -n ip link set "$g" up
nsenter -t "$phone_pid" -n ip link set "$p" name eth0
nsenter -t "$phone_pid" -n ip addr add "$phone/30" dev eth0
nsenter -t "$phone_pid" -n ip link set eth0 up
nsenter -t "$phone_pid" -n ip route replace default via "$gw" dev eth0
# The phone has no other network interface. Deny IPv6 and direct DNS before
# allowing IPv4 TCP, which the gateway redirects to its SOCKS transport.
nsenter -t "$phone_pid" -n ip6tables -P OUTPUT DROP
nsenter -t "$phone_pid" -n ip6tables -P INPUT DROP
nsenter -t "$phone_pid" -n ip6tables -P FORWARD DROP
nsenter -t "$phone_pid" -n sysctl -w net.ipv6.conf.all.disable_ipv6=1
nsenter -t "$phone_pid" -n iptables -P FORWARD DROP
nsenter -t "$phone_pid" -n iptables -I OUTPUT 1 -o eth0 -p tcp --dport 53 ! -d "$gw" -j DROP
nsenter -t "$phone_pid" -n iptables -I OUTPUT 1 -o eth0 -p udp --dport 53 ! -d "$gw" -j DROP
nsenter -t "$phone_pid" -n iptables -I OUTPUT 1 -o eth0 -p udp ! --dport 53 -j DROP
nsenter -t "$phone_pid" -n iptables -I OUTPUT 1 -o eth0 -p udp --sport 68 --dport 67 -j ACCEPT
