#!/bin/bash
# One diagnostic block, not a controller acceptance run. The external driver
# owns the disposable namespaces, fixed-rate override and cleanup on timeout.
set -euo pipefail
[[ $# == 5 ]] || { echo 'usage: autotune-rates.sh OUTPUT DRIVER bbr|cubic STREAMS REFERENCE_BPS' >&2; exit 2; }
out=$1 driver=$2 algo=$3 streams=$4 ref=$5
[[ -f $driver && -x $driver && $algo =~ ^(bbr|cubic)$ &&
   $streams =~ ^[1-9][0-9]{0,3}$ && $streams -le 1024 &&
   $ref =~ ^[1-9][0-9]{0,14}$ && $ref -ge 8 ]] || exit 2
mkdir -m 700 -- "$out"
order=(0 98 95 90)
for ((i=3; i>0; i--)); do
    j=$((RANDOM % (i+1)))
    tmp=${order[i]}; order[i]=${order[j]}; order[j]=$tmp
done
export ECHO_PHASE_MS=$((RANDOM % 200))
printf '%s %s %s %s\n' "$algo" "$streams" "$ref" "$ECHO_PHASE_MS" >"$out/settings"
for pct in "${order[@]}"; do
    # Round upwards to whole bytes/s, like comparison.rate in control.go.
    cap=$(((ref * pct + 799) / 800 * 8))
    printf '%s %s\n' "$pct" "$cap" >>"$out/order"
    ALGO=$algo STREAMS=$streams CAP=$cap LOWAT=0 timeout -k 35 135 "$driver" on 65 \
        >"$out/$pct.log" 2>"$out/$pct.err"
done
