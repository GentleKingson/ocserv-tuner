#!/bin/bash
# OpenConnect hook runs inside a dedicated namespace.
set -eu
[[ ${reason:-} == connect ]] || exit 0
[[ $INTERNAL_IP4_ADDRESS == 10.77.0.* && $INTERNAL_IP4_DNS == 198.51.100.2 ]]
[[ $CISCO_SPLIT_INC_0_ADDR == 198.51.100.0 && $CISCO_SPLIT_INC_0_MASKLEN == 24 ]]
ip addr add "$INTERNAL_IP4_ADDRESS/32" dev "$TUNDEV"
ip link set "$TUNDEV" mtu 1300 up
ip route replace 192.0.2.1/32 dev eth0
ip route replace default dev "$TUNDEV"
