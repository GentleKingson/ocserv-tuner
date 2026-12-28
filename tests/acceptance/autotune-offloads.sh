#!/bin/bash
# Run before starting the VPN, only on disposable test veth pairs.
set -euo pipefail
export LC_ALL=C
[[ $# == 3 && $1 =~ ^[[:alnum:]_-]+$ && $2 =~ ^[[:alnum:]_-]+$ && $3 =~ ^[[:alnum:]_-]+$ ]] || exit 2
[[ ! /proc/self/ns/net -ef /proc/1/ns/net ]]
ns=$1 tx=$2 rx=$3
receiver=(ip netns exec "$ns")
"${receiver[@]}" test ! /proc/self/ns/net -ef /proc/1/ns/net
disable() {
    local dev=$1 features name
    shift
    "$@" ethtool -i "$dev" | grep -Fx 'driver: veth'
    "$@" ethtool -K "$dev" gso off gro off tso off
    features=$("$@" ethtool -k "$dev")
    for name in generic-segmentation generic-receive tcp-segmentation; do
        grep -E "^${name}-offload: off( |$)" <<<"$features"
    done
}
disable "$tx"
disable "$rx" "${receiver[@]}"
