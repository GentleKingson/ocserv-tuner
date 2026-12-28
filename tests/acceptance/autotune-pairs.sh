#!/bin/bash
# The driver must create a fresh isolated test instance per run, print its log,
# and exit nonzero on failure. Never reuse an output directory or drop a run.
set -euo pipefail
[[ $# == 4 || ( $# == 5 && $5 == --blocks ) ]] || { echo 'usage: autotune-pairs.sh OUTPUT PAIRS SECONDS DRIVER [--blocks]' >&2; exit 2; }
out=$1 pairs=$2 duration=$3 driver=$4
[[ $pairs =~ ^[1-9][0-9]?$ && $duration =~ ^[1-9][0-9]{0,3}$ && -x $driver && -f $driver ]] || exit 2
mkdir -m 700 -- "$out"
for ((id=1; id<=pairs; id++)); do
    order=(off on)
    if [[ ${5:-} == --blocks ]]; then
        order=(off observe prepare on)
        # One reproducible phase per block, independent of treatment order.
        export ECHO_PHASE_MS=$((RANDOM % 200))
        printf '%s %s\n' "$id" "$ECHO_PHASE_MS" >>"$out/phases"
    fi
    for ((i=${#order[@]}-1; i>0; i--)); do
        j=$((RANDOM % (i+1)))
        tmp=${order[i]}; order[i]=${order[j]}; order[j]=$tmp
    done
    printf '%s %s %s\n' "$id" "$duration" "${order[*]}" >>"$out/order"
    for mode in "${order[@]}"; do
        echo "pair=$id mode=$mode seconds=$duration"
        "$driver" "$mode" "$duration" >"$out/$id-$mode.log" 2>"$out/$id-$mode.err"
    done
done
