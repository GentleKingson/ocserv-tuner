#!/bin/bash
# Isolated real-kernel autotune evaluation driver.
# Runs real systemd-supervised ocserv.service + ocserv-tuner-autotune.service
# inside a private network namespace (eval_srv) with impaired client (eval_c1),
# healthy control client (eval_c2), and origin server (eval_target).
#
# Usage:
#   sudo bash tests/acceptance/autotune-driver.sh <OUT_DIR> [SCENARIO]
#
# Scenarios:
#   steady-10m-150ms        10 Mbps, 150 ms RTT, 0% loss, 120s
#   narrow-3m-220ms         3 Mbps, 220 ms RTT, 0% loss, 120s
#   dynamic-20m-10m-20m     20 -> 10 -> 20 Mbps step, 150 ms RTT, 180s
#   loss-10m-180ms-0.8pct   10 Mbps, 180 ms RTT, 0.8% loss, 120s
#   default-fq-10m-150ms    10 Mbps, 150 ms RTT, default_qdisc=fq, 120s
set -euo pipefail

[[ $EUID == 0 ]] || { echo "must run as root" >&2; exit 2; }
[[ $# -ge 1 && $# -le 2 ]] || { echo "usage: $0 OUT_DIR [SCENARIO]" >&2; exit 2; }

OUT_DIR=$(realpath -m "$1")
SCENARIO=${2:-steady-10m-150ms}
REPO=$(realpath "$(dirname "$0")/../..")
HERE="$REPO/tests/acceptance"
BIN="$REPO/build"
WORK=/var/tmp/autotune-eval

RATE_KBIT=${RATE_KBIT:-10000}
DELAY_MS=${DELAY_MS:-150}
LOSS_PERMILLE=${LOSS_PERMILLE:-0}
DURATION=${DURATION:-120}
STREAMS=${STREAMS:-8}
DEFAULT_QDISC=${DEFAULT_QDISC:-fq_codel}
STEP_RATE_KBIT=${STEP_RATE_KBIT:-0}
STEP_AT_SEC=${STEP_AT_SEC:-0}
RECOVER_AT_SEC=${RECOVER_AT_SEC:-0}
SEED=${SEED:-42}
ECHO_PHASE_MS=${ECHO_PHASE_MS:-50}

case "$SCENARIO" in
    steady-10m-150ms)
        RATE_KBIT=10000 DELAY_MS=150 LOSS_PERMILLE=0 DURATION=${DURATION:-120}
        ;;
    narrow-3m-220ms)
        RATE_KBIT=3000 DELAY_MS=220 LOSS_PERMILLE=0 DURATION=${DURATION:-120}
        ;;
    dynamic-20m-10m-20m)
        RATE_KBIT=20000 DELAY_MS=150 LOSS_PERMILLE=0 DURATION=180
        STEP_RATE_KBIT=10000 STEP_AT_SEC=70 RECOVER_AT_SEC=125
        ;;
    loss-10m-180ms-0.8pct)
        RATE_KBIT=10000 DELAY_MS=180 LOSS_PERMILLE=8 DURATION=${DURATION:-120}
        ;;
    default-fq-10m-150ms)
        RATE_KBIT=10000 DELAY_MS=150 LOSS_PERMILLE=0 DEFAULT_QDISC=fq DURATION=${DURATION:-120}
        ;;
    custom)
        ;;
    *)
        echo "unknown scenario: $SCENARIO" >&2
        exit 2
        ;;
esac

mkdir -p "$OUT_DIR"

ensure_binaries() {
    mkdir -p "$BIN"
    if [[ ! -x $BIN/ocserv-tuner ]]; then
        (cd "$REPO" && go build -o "$BIN/ocserv-tuner" ./cmd/ocserv-tuner)
    fi
    for tool in autoload autoecho autostats autoreplay; do
        if [[ ! -x $BIN/$tool ]]; then
            (cd "$REPO" && go build -o "$BIN/$tool" "./tests/acceptance/$tool")
        fi
    done
    install -m 755 "$BIN/ocserv-tuner" /usr/local/sbin/ocserv-tuner
    install -m 644 "$REPO/packaging/systemd/ocserv-tuner-autotune.service" /etc/systemd/system/ocserv-tuner-autotune.service
}

stop_services() {
    systemctl stop ocserv-tuner-autotune.service 2>/dev/null || true
    systemctl stop ocserv.service 2>/dev/null || true
    rm -rf /run/systemd/system/ocserv.service \
           /run/systemd/system/ocserv.service.d/eval.conf \
           /run/systemd/system/ocserv-tuner-autotune.service.d/eval.conf
    systemctl unmask --runtime ocserv.socket 2>/dev/null || true
    systemctl daemon-reload 2>/dev/null || true
}

ORIG_DEFAULT_QDISC=$(sysctl -n net.core.default_qdisc 2>/dev/null || echo fq_codel)

cleanup_netns() {
    local rc=$?
    if (( rc != 0 )); then
        echo "=== ERROR DIAGNOSTICS (rc=$rc) ===" >&2
        journalctl -u ocserv.service -n 40 --no-pager >&2 2>/dev/null || true
        journalctl -u ocserv-tuner-autotune.service -n 60 --no-pager >&2 2>/dev/null || true
        [[ -f /run/ocserv-tuner/autotune.json ]] && cat /run/ocserv-tuner/autotune.json >&2 || true
    fi
    for p in "${BG_PIDS[@]:-}"; do
        [[ -n $p ]] && kill "$p" 2>/dev/null || true
        [[ -n $p ]] && wait "$p" 2>/dev/null || true
    done
    BG_PIDS=()
    stop_services
    for ns in eval_c1 eval_c2 eval_target eval_srv; do
        ip netns pids "$ns" 2>/dev/null | xargs -r kill -9 2>/dev/null || true
        ip netns del "$ns" 2>/dev/null || true
    done
    sysctl -qw "net.core.default_qdisc=$ORIG_DEFAULT_QDISC" 2>/dev/null || true
    rm -rf "$WORK" /var/lib/ocserv-tuner /run/ocserv-tuner /run/ocserv-socket /run/occtl.socket
}

BG_PIDS=()
trap cleanup_netns EXIT

apply_link() {
    local rate=$1 delay=$2 loss=$3 action=${4:-add}
    local packet_bytes=1500
    local packet_bits=$((8 * packet_bytes))
    local extra_pkts=$(( (rate * delay * 3 + packet_bits - 1) / packet_bits ))
    (( extra_pkts < 40 )) && extra_pkts=40
    local limit=$(( (rate * delay + packet_bits - 1) / packet_bits + 1 + extra_pkts ))
    local has_seed=0
    if tc qdisc help netem 2>&1 | grep -q '\bseed\b'; then
        has_seed=1
    fi
    local netem_args=(limit "$limit" delay "${delay}ms" rate "${rate}kbit")
    if (( loss > 0 )); then
        netem_args+=(loss random "$((loss / 10)).$((loss % 10))%")
    fi
    if (( has_seed == 1 )); then
        netem_args+=(seed "$SEED")
    fi
    if [[ $action == add ]]; then
        if (( has_seed == 1 )); then
            ip netns exec eval_srv bash "$HERE/autotune-link.sh" eval_c1 eth0 "$rate" "$delay" "$loss" "$SEED" "$packet_bytes" "$extra_pkts"
        else
            ip -n eval_c1 link add v3ifb type ifb
            ip -n eval_c1 link set v3ifb up
            ip netns exec eval_c1 tc qdisc add dev v3ifb root netem "${netem_args[@]}"
            ip netns exec eval_c1 tc qdisc add dev eth0 ingress
            ip netns exec eval_c1 tc filter add dev eth0 ingress protocol ip matchall action mirred egress redirect dev v3ifb
            ip netns exec eval_c1 tc -s qdisc show dev v3ifb
        fi
    else
        ip netns exec eval_c1 tc qdisc change dev v3ifb root netem "${netem_args[@]}"
    fi
}

run_one_mode() {
    local mode=$1
    local dir="$OUT_DIR/$mode"
    mkdir -p "$dir"
    cleanup_netns
    mkdir -p "$WORK"
    install -d -m 700 /var/lib/ocserv-tuner /run/ocserv-tuner
    # default_qdisc is global (init_net only in Linux procfs); set on host and restore on exit.
    sysctl -qw "net.core.default_qdisc=$DEFAULT_QDISC"

    # 1. Build 4 isolated namespaces
    for ns in eval_srv eval_c1 eval_c2 eval_target; do
        ip netns add "$ns"
        ip -n "$ns" link set lo up
    done

    ip -n eval_srv link add wan1 type veth peer name eth0 netns eval_c1
    ip -n eval_srv link add wan2 type veth peer name eth0 netns eval_c2
    ip -n eval_srv link add peertarget type veth peer name eth0 netns eval_target

    ip -n eval_srv addr add 192.0.2.1/30 dev wan1
    ip -n eval_srv addr add 192.0.2.5/30 dev wan2
    ip -n eval_srv addr add 198.51.100.1/24 dev peertarget
    ip -n eval_srv link set wan1 up
    ip -n eval_srv link set wan2 up
    ip -n eval_srv link set peertarget up

    ip -n eval_c1 addr add 192.0.2.2/30 dev eth0
    ip -n eval_c1 link set eth0 up
    ip -n eval_c2 addr add 192.0.2.6/30 dev eth0
    ip -n eval_c2 link set eth0 up
    ip -n eval_target addr add 198.51.100.2/24 dev eth0
    ip -n eval_target link set eth0 up
    ip -n eval_target route add default via 198.51.100.1

    # Disable veth offloads on both client outer links
    ip netns exec eval_srv bash "$HERE/autotune-offloads.sh" eval_c1 wan1 eth0 >/dev/null
    ip netns exec eval_srv bash "$HERE/autotune-offloads.sh" eval_c2 wan2 eth0 >/dev/null

    # Server sysctls & NAT inside eval_srv (disable IPv6 to match --disable-ipv6 and avoid unsolicited RS on TUN bringup)
    ip netns exec eval_srv sysctl -qw \
        net.ipv4.ip_forward=1 \
        net.ipv4.tcp_congestion_control=bbr \
        net.ipv6.conf.all.disable_ipv6=1 \
        net.ipv6.conf.default.disable_ipv6=1
    ip netns exec eval_srv nft -f - <<'RULES'
table ip evalnat {
 chain postrouting {
  type nat hook postrouting priority srcnat; policy accept;
  ip saddr 10.77.0.0/24 oifname "peertarget" masquerade
 }
}
RULES

    # Impair c1 downlink via autotune-link.sh
    apply_link "$RATE_KBIT" "$DELAY_MS" "$LOSS_PERMILLE" add >"$dir/link.log"

    # 2. Prepare ocserv identity & config (include both wan1 and wan2 IPs in SAN)
    (
        cd "$WORK"
        source "$HERE/identity.sh"
        openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=192.0.2.1 \
            -addext subjectAltName=IP:192.0.2.1,IP:192.0.2.5 -keyout test.key -out test.crt 2>/dev/null
    )
    cat >"$WORK/connect.sh" <<'EOF'
#!/bin/sh
exec /usr/local/sbin/ocserv-tuner autotune connect
EOF
    chmod 755 "$WORK/connect.sh"

    cat >"$WORK/tunnel.sh" <<'EOF'
#!/bin/bash
set -eu
[[ ${reason:-} == connect ]] || exit 0
ip addr add "$INTERNAL_IP4_ADDRESS/32" dev "$TUNDEV"
ip link set "$TUNDEV" mtu 1300 up
ip route replace "$VPNGATEWAY/32" dev eth0
ip route replace 198.51.100.0/24 dev "$TUNDEV"
EOF
    chmod 755 "$WORK/tunnel.sh"

    cat >"$WORK/ocserv.conf" <<EOF
auth = "plain[passwd=$WORK/passwd]"
tcp-port = 443
run-as-user = nobody
run-as-group = nogroup
socket-file = /run/ocserv-socket
use-occtl = true
occtl-socket-file = /run/occtl.socket
server-cert = $WORK/test.crt
server-key = $WORK/test.key
device = vpns
ipv4-network = 10.77.0.0
ipv4-netmask = 255.255.255.0
dns = 198.51.100.2
route = 198.51.100.0/24
cisco-client-compat = true
try-mtu-discovery = false
EOF
    if [[ $mode == on ]]; then
        echo "connect-script = $WORK/connect.sh" >>"$WORK/ocserv.conf"
    fi

    # 3. Run real systemd ocserv.service (and autotune service in 'on' mode) inside eval_srv
    local ocserv_bin
    ocserv_bin=$(command -v ocserv)
    systemctl mask --runtime ocserv.socket 2>/dev/null || true
    mkdir -p /run/systemd/system /run/systemd/system/ocserv-tuner-autotune.service.d
    cat >/run/systemd/system/ocserv.service <<EOF
[Unit]
Description=Isolated ocserv evaluation instance

[Service]
Type=simple
ExecStart=$ocserv_bin --foreground --config $WORK/ocserv.conf
NetworkNamespacePath=/run/netns/eval_srv
EOF
    cat >/run/systemd/system/ocserv-tuner-autotune.service.d/eval.conf <<EOF
[Service]
ExecStart=
ExecStart=/usr/local/sbin/ocserv-tuner autotune run --authorize --service ocserv.service --socket /run/occtl.socket
NetworkNamespacePath=/run/netns/eval_srv
EOF
    systemctl daemon-reload
    systemctl start ocserv.service
    for _ in {1..30}; do
        if ip netns exec eval_srv ss -H -lnt 'sport = :443' | grep -q . && [[ -S /run/occtl.socket ]]; then break; fi
        sleep 0.5
    done
    ip netns exec eval_srv ss -H -lnt 'sport = :443' | grep -q .
    occtl --socket-file /run/occtl.socket --json show users >/dev/null

    if [[ $mode == on ]]; then
        systemctl start ocserv-tuner-autotune.service
        # Wait until connect socket is ready AND resource monitor (PSI/CPU) has warmed up.
        for _ in {1..40}; do
            if [[ -S /run/ocserv-tuner/connect.sock ]] && [[ -f /run/ocserv-tuner/autotune.json ]] &&
               systemctl is-active --quiet ocserv-tuner-autotune.service &&
               python3 -c 'import json; d=json.load(open("/run/ocserv-tuner/autotune.json")); exit(0 if d.get("Resources",{}).get("Reason","") == "" else 1)' 2>/dev/null; then
                break
            fi
            sleep 0.5
        done
        systemctl is-active --quiet ocserv-tuner-autotune.service
    fi

    # 4. Start autoload origin servers in eval_target
    ip netns exec eval_target env AUTOLOAD_CC=cubic "$BIN/autoload" >"$dir/srv-c1.log" 2>&1 &
    BG_PIDS+=($!)
    ip netns exec eval_target env AUTOLOAD_HEALTHY=1 AUTOLOAD_CC=bbr "$BIN/autoload" >"$dir/srv-c2.log" 2>&1 &
    BG_PIDS+=($!)
    sleep 0.5

    # 5. Connect c1 (constrained) and c2 (healthy control) via OpenConnect TLS (--no-dtls)
    local common=(--non-inter --passwd-on-stdin --no-proxy --disable-ipv6 --no-dtls
        --interface=tun0 --cafile="$WORK/test.crt" --no-system-trust --script="$WORK/tunnel.sh")
    ip netns exec eval_c1 openconnect "${common[@]}" --user=c1 192.0.2.1 <"$WORK/c1.secret" >"$dir/c1-oc.log" 2>&1 &
    BG_PIDS+=($!)
    ip netns exec eval_c2 openconnect "${common[@]}" --user=c2 192.0.2.5 <"$WORK/c2.secret" >"$dir/c2-oc.log" 2>&1 &
    BG_PIDS+=($!)

    for ns in eval_c1 eval_c2; do
        for _ in {1..40}; do
            if ip -n "$ns" route get 198.51.100.2 2>/dev/null | grep -q 'dev tun0'; then break; fi
            sleep 0.5
        done
        ip -n "$ns" route get 198.51.100.2 | grep -q 'dev tun0'
    done

    ip netns exec eval_srv tc -s -d qdisc show >"$dir/qdisc-before.log"
    if [[ $mode == on ]]; then
        grep -q 'qdisc cake 7f01:' "$dir/qdisc-before.log" || {
            echo "ERROR: expected prepared cake 7f01: on TUN" >&2
            cat "$dir/qdisc-before.log" >&2
            journalctl -u ocserv-tuner-autotune.service -n 50 --no-pager >&2 || true
            exit 1
        }
    fi

    # 6. Measure idle RTT (100 probes @ 30ms = 3s)
    ip netns exec eval_c1 "$BIN/autoecho" 100 30 "$ECHO_PHASE_MS" 198.51.100.2 >"$dir/c1.idle.rtt" 2>"$dir/c1.idle.timing" &
    local p_i1=$!
    ip netns exec eval_c2 "$BIN/autoecho" 100 30 "$ECHO_PHASE_MS" 198.51.100.2 >"$dir/c2.idle.rtt" 2>"$dir/c2.idle.timing" &
    local p_i2=$!
    wait "$p_i1" "$p_i2"

    # 7. Start 1s autotune.json trace sampler in 'on' mode
    local p_trace=""
    if [[ $mode == on ]]; then
        python3 - "$dir/trace.jsonl" "$((DURATION + 15))" <<'PY' &
import json, sys, time
out_path, secs = sys.argv[1], int(sys.argv[2])
last_at = None
end = time.monotonic() + secs
with open(out_path, "w") as out:
    while time.monotonic() < end:
        try:
            raw = open("/run/ocserv-tuner/autotune.json").read()
            obj = json.loads(raw)
            at = obj.get("At")
            if at and at != last_at:
                out.write(raw.strip() + "\n")
                out.flush()
                last_at = at
        except Exception:
            pass
        time.sleep(0.25)
PY
        p_trace=$!
        BG_PIDS+=($p_trace)
    fi

    # 8. Optional dynamic bandwidth step driver
    local p_step=""
    if (( STEP_RATE_KBIT > 0 && STEP_AT_SEC > 0 )); then
        (
            sleep "$STEP_AT_SEC"
            echo "$(date -u +%s.%N) STEP_DOWN rate=${STEP_RATE_KBIT}kbit" >>"$dir/events.log"
            apply_link "$STEP_RATE_KBIT" "$DELAY_MS" "$LOSS_PERMILLE" change
            if (( RECOVER_AT_SEC > STEP_AT_SEC )); then
                sleep "$((RECOVER_AT_SEC - STEP_AT_SEC))"
                echo "$(date -u +%s.%N) STEP_UP rate=${RATE_KBIT}kbit" >>"$dir/events.log"
                apply_link "$RATE_KBIT" "$DELAY_MS" "$LOSS_PERMILLE" change
            fi
        ) &
        p_step=$!
        BG_PIDS+=($p_step)
    fi

    # 9. Run simultaneous load + 200ms loaded RTT probes for DURATION seconds
    date -u +%s%6N >"$dir/load_start_us"
    local echo_count=$((DURATION * 5))
    ip netns exec eval_c1 "$BIN/autoload" "$DURATION" "$STREAMS" >"$dir/c1.bytes" 2>"$dir/c1.flows" &
    local p_l1=$!
    ip netns exec eval_c1 "$BIN/autoecho" "$echo_count" 200 "$ECHO_PHASE_MS" 198.51.100.2 >"$dir/c1.loaded.rtt" 2>"$dir/c1.loaded.timing" &
    local p_e1=$!
    ip netns exec eval_c2 env AUTOLOAD_HEALTHY=1 "$BIN/autoload" "$DURATION" 1 >"$dir/c2.bytes" 2>"$dir/c2.flows" &
    local p_l2=$!
    ip netns exec eval_c2 "$BIN/autoecho" "$echo_count" 200 "$ECHO_PHASE_MS" 198.51.100.2 >"$dir/c2.loaded.rtt" 2>"$dir/c2.loaded.timing" &
    local p_e2=$!

    wait "$p_l1" "$p_e1" "$p_l2" "$p_e2"
    [[ -n $p_step ]] && wait "$p_step" || true
    date -u +%s%6N >"$dir/load_end_us"

    ip netns exec eval_srv tc -s -d qdisc show >"$dir/qdisc-after.log"
    if [[ $mode == on ]]; then
        [[ -n $p_trace ]] && { kill "$p_trace" 2>/dev/null || true; wait "$p_trace" 2>/dev/null || true; }
        systemctl is-active --quiet ocserv-tuner-autotune.service || {
            echo "ERROR: autotune service crashed during run!" >&2
            journalctl -u ocserv-tuner-autotune.service -n 100 --no-pager >"$dir/autotune.journal" || true
            exit 1
        }
        journalctl -u ocserv-tuner-autotune.service --since "10 minutes ago" --no-pager >"$dir/autotune.journal" || true
        systemctl stop ocserv-tuner-autotune.service
        ip netns exec eval_srv tc -s -d qdisc show >"$dir/qdisc-stopped.log"
    fi
}

ensure_binaries

echo "=== Running scenario=$SCENARIO (rate=${RATE_KBIT}kbit delay=${DELAY_MS}ms loss=${LOSS_PERMILLE}‰ duration=${DURATION}s qdisc=${DEFAULT_QDISC}) ==="
run_one_mode off
run_one_mode on

# 10. Summarize off vs on + run autostats + run autoreplay on c1 trace
python3 - "$OUT_DIR" "$SCENARIO" "$DURATION" "$BIN/autostats" "$BIN/autoreplay" "$STEP_AT_SEC" "$RECOVER_AT_SEC" <<'PY'
import datetime, json, math, os, subprocess, sys

out_dir, scenario, duration, autostats_bin, autoreplay_bin, step_at, rec_at = (
    sys.argv[1], sys.argv[2], int(sys.argv[3]), sys.argv[4], sys.argv[5], int(sys.argv[6]), int(sys.argv[7])
)

def read_bytes(path):
    rows = []
    for line in open(path):
        f = line.split()
        if len(f) >= 4:
            rows.append((int(f[0]), int(f[1]), int(f[2]), int(f[3])))
    return rows

def read_rtt(path):
    rows = []
    for line in open(path):
        f = line.split()
        if len(f) >= 4:
            seq, sent_us, rtt_us, rtt_ns = int(f[0]), int(f[1]), int(f[2]), int(f[3])
            val = None if rtt_ns < 0 else rtt_ns / 1e6
            rows.append((seq, sent_us, val))
    return rows

def pct(vals, p):
    clean = sorted(v for v in vals if v is not None)
    if not clean:
        return None
    idx = max(0, min(len(clean) - 1, math.ceil(p / 100.0 * len(clean)) - 1))
    return clean[idx]

# Analyze autotune trace
trace_path = os.path.join(out_dir, "on", "trace.jsonl")
frames = [json.loads(line) for line in open(trace_path) if line.strip()]
load_start_us = int(open(os.path.join(out_dir, "on", "load_start_us")).read().strip())

# Pick constrained session (the one with higher RTT or Trial activity)
dev_counts = {}
for fr in frames:
    for s in fr.get("Sessions") or []:
        dev = s["Device"]
        dev_counts.setdefault(dev, []).append(s)

c1_dev = None
if dev_counts:
    c1_dev = max(dev_counts.keys(), key=lambda d: max((s.get("RTTUS", 0) for s in dev_counts[d]), default=0))

first_trial_s = None
first_verify_s = None
verify_applied_us = None
withdraws = {}
prev_path = 0
hold_ticks = 0
shaped_ticks = 0
active_ticks = 0
single_session_trace = []

for fr in frames:
    at_dt = datetime.datetime.fromisoformat(fr["At"].replace("Z", "+00:00"))
    at_us = int(at_dt.timestamp() * 1e6)
    rel_s = (at_us - load_start_us) / 1e6
    for s in fr.get("Sessions") or []:
        if s["Device"] != c1_dev:
            continue
        single_session_trace.append({**fr, "Sessions": [s]})
        if rel_s < 0:
            continue
        active_ticks += 1
        path = s.get("PathBPS", 0)
        if path > 0:
            shaped_ticks += 1
            if first_trial_s is None:
                first_trial_s = round(rel_s, 1)
        if s.get("Phase") == "hold":
            hold_ticks += 1
            if first_verify_s is None:
                first_verify_s = round(rel_s, 1)
                app_dt = datetime.datetime.fromisoformat(fr.get("AppliedAt", fr["At"]).replace("Z", "+00:00"))
                verify_applied_us = int(app_dt.timestamp() * 1e6)
        if prev_path > 0 and path == 0:
            r = s.get("Reason", "unknown")
            withdraws[r] = withdraws.get(r, 0) + 1
        prev_path = path

# Build single-session JSONL and verify with autoreplay
c1_trace_path = os.path.join(out_dir, "on", "c1-trace.jsonl")
with open(c1_trace_path, "w") as f:
    for fr in single_session_trace:
        f.write(json.dumps(fr, separators=(",", ":")) + "\n")

# Filter contiguous post-connect frames where Device matches for autoreplay check
replay_res = subprocess.run([autoreplay_bin], stdin=open(c1_trace_path, "rb"), capture_output=True, text=True)

def window_stats(mode, client, start_sec, end_sec):
    b_rows = read_bytes(os.path.join(out_dir, mode, f"{client}.bytes"))
    idle = [v for _, _, v in read_rtt(os.path.join(out_dir, mode, f"{client}.idle.rtt"))]
    loaded_rows = read_rtt(os.path.join(out_dir, mode, f"{client}.loaded.rtt"))
    sel_b = [r for r in b_rows if start_sec <= r[0] < end_sec]
    if not sel_b:
        return None
    t0, t1 = sel_b[0][2], sel_b[-1][3]
    total_bytes = sum(r[1] for r in sel_b)
    dur_ms = max(1, (t1 - t0) // 1000)
    sel_rtt = [v for _, sent, v in loaded_rows if t0 <= sent < t1]
    return {
        "received_bytes": total_bytes,
        "duration_ms": dur_ms,
        "mbps": total_bytes * 8.0 / (dur_ms * 1000.0),
        "idle_ms": idle,
        "loaded_ms": sel_rtt,
        "idle_p95": pct(idle, 95),
        "loaded_p50": pct(sel_rtt, 50),
        "loaded_p95": pct(sel_rtt, 95),
        "timeouts": sum(1 for v in sel_rtt if v is None),
    }

# Full-run window (skip 1st second startup)
off_full = window_stats("off", "c1", 2, duration)
on_full = window_stats("on", "c1", 2, duration)
off_h = window_stats("off", "c2", 2, duration)
on_h = window_stats("on", "c2", 2, duration)

# Autostats 60s steady window (starting after first verified, or last 60s if unverified)
win_start = max(2, min(duration - 60, int(first_verify_s or (duration - 60)) + 1))
win_end = min(duration, win_start + 60)
off_w = window_stats("off", "c1", win_start, win_end)
on_w = window_stats("on", "c1", win_start, win_end)

autostats_in = {
    "interval_ms": 200,
    "timeout_ms": 5000,
    "window_ms": (win_end - win_start) * 1000,
    "pairs": [{
        "id": scenario,
        "comparable": True,
        "quick": {
            "state": "verified" if first_verify_s is not None else ("withdrawn" if withdraws else "no_trial"),
            "controlled_queue": True,
            "safe": True,
        },
        "off": {k: off_w[k] for k in ("received_bytes", "duration_ms", "idle_ms", "loaded_ms")},
        "on": {k: on_w[k] for k in ("received_bytes", "duration_ms", "idle_ms", "loaded_ms")},
    }],
}
as_in_path = os.path.join(out_dir, "autostats-input.json")
with open(as_in_path, "w") as f:
    json.dump(autostats_in, f)
as_res = subprocess.run([autostats_bin], stdin=open(as_in_path, "rb"), capture_output=True, text=True)
with open(os.path.join(out_dir, "autostats-report.json"), "w") as f:
    f.write(as_res.stdout or as_res.stderr)

summary = {
    "scenario": scenario,
    "c1_device": c1_dev,
    "first_trial_sec": first_trial_s,
    "first_verify_sec": first_verify_s,
    "shaped_pct": round(100.0 * shaped_ticks / max(1, active_ticks), 1),
    "hold_pct": round(100.0 * hold_ticks / max(1, active_ticks), 1),
    "withdraws": withdraws,
    "full_window": {
        "off_mbps": round(off_full["mbps"], 2),
        "on_mbps": round(on_full["mbps"], 2),
        "retention_pct": round(100.0 * on_full["mbps"] / max(1e-9, off_full["mbps"]), 1),
        "off_p50_ms": round(off_full["loaded_p50"] or -1, 1),
        "on_p50_ms": round(on_full["loaded_p50"] or -1, 1),
        "off_p95_ms": round(off_full["loaded_p95"] or -1, 1),
        "on_p95_ms": round(on_full["loaded_p95"] or -1, 1),
        "off_timeouts": off_full["timeouts"],
        "on_timeouts": on_full["timeouts"],
        "off_idle_p95_ms": round(off_full["idle_p95"] or -1, 1),
        "on_idle_p95_ms": round(on_full["idle_p95"] or -1, 1),
    },
    "steady_window": {
        "range_sec": [win_start, win_end],
        "off_mbps": round(off_w["mbps"], 2),
        "on_mbps": round(on_w["mbps"], 2),
        "retention_pct": round(100.0 * on_w["mbps"] / max(1e-9, off_w["mbps"]), 1),
        "off_p50_ms": round(off_w["loaded_p50"] or -1, 1),
        "on_p50_ms": round(on_w["loaded_p50"] or -1, 1),
        "off_p95_ms": round(off_w["loaded_p95"] or -1, 1),
        "on_p95_ms": round(on_w["loaded_p95"] or -1, 1),
        "off_timeouts": off_w["timeouts"],
        "on_timeouts": on_w["timeouts"],
    },
    "healthy_peer": {
        "off_mbps": round(off_h["mbps"], 2),
        "on_mbps": round(on_h["mbps"], 2),
        "off_p95_ms": round(off_h["loaded_p95"] or -1, 1),
        "on_p95_ms": round(on_h["loaded_p95"] or -1, 1),
    },
    "autoreplay_rc": replay_res.returncode,
    "autoreplay_out": (replay_res.stdout + replay_res.stderr).strip(),
    "autostats_rc": as_res.returncode,
}

if step_at > 0:
    post_down_off = window_stats("off", "c1", step_at, rec_at if rec_at > step_at else duration)
    post_down_on = window_stats("on", "c1", step_at, rec_at if rec_at > step_at else duration)
    summary["post_step_down"] = {
        "off_mbps": round(post_down_off["mbps"], 2),
        "on_mbps": round(post_down_on["mbps"], 2),
        "off_p95_ms": round(post_down_off["loaded_p95"] or -1, 1),
        "on_p95_ms": round(post_down_on["loaded_p95"] or -1, 1),
    }
if rec_at > 0:
    post_up_off = window_stats("off", "c1", rec_at, duration)
    post_up_on = window_stats("on", "c1", rec_at, duration)
    summary["post_step_up"] = {
        "off_mbps": round(post_up_off["mbps"], 2),
        "on_mbps": round(post_up_on["mbps"], 2),
        "retention_pct": round(100.0 * post_up_on["mbps"] / max(1e-9, post_up_off["mbps"]), 1),
    }

with open(os.path.join(out_dir, "summary.json"), "w") as f:
    json.dump(summary, f, indent=2)
print(json.dumps(summary, indent=2))
PY
