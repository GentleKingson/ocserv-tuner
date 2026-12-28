#!/bin/bash
# Run as root. The only interface in this temporary namespace is loopback.
set -euo pipefail
[[ $# == 1 && -x $1 ]] || { echo 'usage: clock.sh /path/to/autoecho' >&2; exit 2; }
echo "kernel=$(uname -mr) cpus=$(nproc) qdisc=$(cat /proc/sys/net/core/default_qdisc) cc=$(cat /proc/sys/net/ipv4/tcp_congestion_control)"
timeout 45 unshare -n bash -eu -c '
    ip link set lo up
    for round in 1 2 3; do
        echo "round=$round"
        for resource in cpu memory; do
            if [[ -r /proc/pressure/$resource ]]; then
                echo "$resource $(head -1 /proc/pressure/"$resource")"
            else
                echo "$resource unavailable"
            fi
        done
        "$1" 100 50 0 127.0.0.1 2>&1
    done
' clock "$1"
