#!/bin/bash
# Run beside autotune-link.sh and autotune-calibrate.py:
# sudo unshare -mn --propagation private bash autotune-calibrate.sh > calibration.jsonl
set -euo pipefail
export LC_ALL=C
die() { echo "$*" >&2; exit 2; }
[[ $# == 0 && $EUID == 0 ]] || die 'use: sudo unshare -mn --propagation private bash autotune-calibrate.sh'
for ns in net mnt; do
    host=$(readlink "/proc/1/ns/$ns")
    here=$(readlink "/proc/self/ns/$ns")
    [[ $here != "$host" ]] || die "refusing PID 1's $ns namespace"
done
links=$(ip -o link show)
[[ $links == '1: lo: '* && $links != *$'\n'* ]] || die 'expected a fresh network namespace with only lo'
for tool in python3 tc ethtool; do
    command -v "$tool" >/dev/null || die "missing $tool"
done

# Even mkdir /run/netns must not touch the host. The private mount and both
# network namespaces disappear with this unshare invocation, including on error.
mount --make-rprivate /
mount -t tmpfs -o mode=755,size=1m tmpfs /run
mkdir /run/netns
ip netns add v3cal
# Keep locally generated control frames off each fresh IFB. The ingress
# filter alone only restricts traffic redirected from the peer.
ip netns exec v3cal sysctl -qw net.ipv6.conf.default.disable_ipv6=1
ip link add dev v3tx address 02:00:00:03:00:01 type veth peer name v3rx address 02:00:00:03:00:02 netns v3cal
ip link set dev v3tx addrgenmode none mtu 1500 up
ip -n v3cal link set dev v3rx addrgenmode none mtu 1500 up
ip addr add 192.0.2.1/30 dev v3tx
ip -n v3cal addr add 192.0.2.2/30 dev v3rx
# Keep ARP out of the IFB packet counters, including the very first probe.
ip neigh add 192.0.2.2 lladdr 02:00:00:03:00:02 nud permanent dev v3tx
ip -n v3cal neigh add 192.0.2.1 lladdr 02:00:00:03:00:01 nud permanent dev v3rx
exec python3 -I autotune-calibrate.py
