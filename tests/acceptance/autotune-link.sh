#!/bin/bash
# Apply a one-way impairment inside a disposable receiver namespace.
# The namespace owns the IFB and ingress hook; destroying it removes both.
set -euo pipefail
usage() {
    echo 'usage: autotune-link.sh NETNS DEV KBIT DELAY_MS LOSS_PERMILLE SEED [PACKET_BYTES [EXTRA_PACKETS|quarter:RTT_US|one:RTT_US|three:RTT_US]]' >&2
    exit 2
}
[[ $# -ge 6 && $# -le 8 ]] || usage
ns=$1 dev=$2 rate=$3 delay=$4 loss=$5 seed=$6
packet_bytes=${7-1500} extra_packets=${8-1000}
[[ $ns =~ ^[a-zA-Z0-9_][a-zA-Z0-9_-]*$ && $dev =~ ^[a-zA-Z0-9_][a-zA-Z0-9_-]*$ &&
   $seed =~ ^[1-9][0-9]{0,8}$ &&
   $rate =~ ^[1-9][0-9]{0,6}$ && $delay =~ ^(0|[1-9][0-9]{0,2})$ && $loss =~ ^(0|[1-9][0-9]?)$ &&
   $packet_bytes =~ ^[1-9][0-9]{0,4}$ && $packet_bytes -le 65535 &&
   $rate -ge 256 && $rate -le 1000000 && $delay -le 500 && $loss -le 20 ]] || usage
packet_bits=$((8 * packet_bytes))
# Round once, after scaling the frozen idle RTT BDP (kbit/s × us / 1000).
if [[ $extra_packets =~ ^(quarter|one|three):([1-9][0-9]{0,8})$ ]]; then
    bits=$((rate * BASH_REMATCH[2]))
    unit=$((1000 * packet_bits))
    case ${BASH_REMATCH[1]} in
        quarter) unit=$((unit * 4)) ;;
        three) bits=$((bits * 3)) ;;
    esac
    extra_packets=$(((bits + unit - 1) / unit))
else
    [[ $extra_packets =~ ^(0|[1-9][0-9]{0,6})$ && $extra_packets -le 1000000 ]] || usage
fi
# Delay-pipeline BDP in packets, rounded up, plus one serialization slot and
# the requested burst/queue allowance. Bound both packet count and estimated
# memory (512 bytes of accounting overhead per packet); never silently clamp.
limit=$(((rate * delay + packet_bits - 1) / packet_bits + 1 + extra_packets))
if ((limit > 1000000 || limit * (packet_bytes + 512) > 268435456)); then
    echo 'netem limit exceeds 1000000 packets or 256 MiB estimated memory; reduce rate, delay or extra cache' >&2
    exit 2
fi
receiver() { ip netns exec "$ns" "$@"; }
current=$(readlink /proc/self/ns/net)
target=$(receiver readlink /proc/self/ns/net)
[[ $current != "$target" ]]
receiver ip link add v3ifb type ifb
trap 'receiver ip link del v3ifb' EXIT
receiver ip link set v3ifb up
# Do not replace an existing hook. Attach the redirect only after setup succeeds.
receiver tc qdisc add dev v3ifb root netem limit "$limit" delay "${delay}ms" rate "${rate}kbit" loss random "$((loss / 10)).$((loss % 10))%" seed "$seed"
receiver tc qdisc add dev "$dev" ingress
trap 'receiver tc qdisc del dev "$dev" ingress; receiver ip link del v3ifb' EXIT
receiver tc filter add dev "$dev" ingress protocol ip matchall action mirred egress redirect dev v3ifb
receiver tc -s qdisc show dev v3ifb
trap - EXIT
