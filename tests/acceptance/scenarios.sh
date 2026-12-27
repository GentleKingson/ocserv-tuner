#!/bin/bash
# Sourced by vm.sh, running in a private temporary directory.
tuner=/usr/local/sbin/ocserv-tuner
client_bin=$out/../build/ocserv-tuner-client-linux-$ARCH
server_bin=$out/../build/ocserv-tuner
echo "$current" | sha256sum | cut -d' ' -f1 > "$out/boot.before"
probe_session() {
    local ip=$1 iface=$2 path=$3 label=$4 endpoint pid
    local path_flags=()
    if [[ $path == A ]]; then path_flags+=(--direct); fi
    remote "$tuner" benchmark serve --path "$path" --bind "$ip" --credential-file /run/test-pair --yes --json "${path_flags[@]}" >"$label.server" 2>"$label.endpoint" &
    pid=$!
    for _ in {1..60}; do
        if grep -q '^Listening ' "$label.endpoint"; then break; fi
        kill -0 "$pid" || { cat "$label.endpoint"; return 1; }
        sleep 1
    done
    endpoint=$(awk '/^Listening /{print $2}' "$label.endpoint")
    [[ $endpoint == "$ip":* ]]
    (umask 077; remote cat /run/test-pair >pair)
    if [[ $path == B ]]; then path_flags+=(--outer DTLS); fi
    client c1 "$client_bin" connect "$endpoint" --credential-file pair --interface "$iface" --samples 5 --yes "${path_flags[@]}" > "$label.client"
    wait "$pid"
    python3 - "$label.client" "$label.server" >"$out/$label.json" <<'PY'
import json,sys
a,b=[json.load(open(x)) for x in sys.argv[1:]]
if not a["Complete"] or a["BPS"] <= 0 or b["data"]["Before"]["BPS"]!=a["BPS"]:
    sys.exit("missing goodput evidence")
result={key:a[key] for key in ("Path","Outer","Budget","BPS","Complete")}
result["Server"]=b["data"]["Before"]["Server"]
result["Client"]=a["Samples"][0]["Client"]
print(json.dumps(result))
PY
    passed "$path"
}
check_runner() {
    ip -4 route show default | sha256sum | cut -d' ' -f1 > "$out/route.$1"
    sha256sum /etc/resolv.conf | cut -d' ' -f1 > "$out/dns.$1"
    cmp "$out/route.before" "$out/route.$1"
    cmp "$out/dns.before" "$out/dns.$1"
}
phase paths
start c1 dtls
ip -n c1 route get 192.0.2.1 | grep 'dev eth0'
ip -n c1 route get 10.78.0.1 | grep 'dev tun0'
ip -n c1 route get 198.51.100.2 | grep 'dev tun0'
check_runner during
probe_session 192.0.2.1 eth0 A direct
probe_session 10.78.0.1 tun0 B baseline
phase tunnel-queue
peer=$(ip -n c1 -o -4 addr show tun0 | awk '{print $4}')
[[ $peer =~ ^10\.77\.0\.[0-9]+/32$ ]]
tun=$(remote ip -j route get "${peer%/*}" | python3 -c 'import json,sys; print(json.load(sys.stdin)[0]["dev"])')
[[ $tun =~ ^[a-zA-Z0-9_.-]+$ ]]
remote test -f "/sys/class/net/$tun/tun_flags"
queue_snapshot() {
    remote cat "/sys/class/net/$tun/ifindex" "/sys/class/net/$tun/mtu" >"$out/link.$1"
    cmp "$out/link.before" "$out/link.$1"
    remote tc -j -d qdisc show dev "$tun" >"$out/tun-$1.json"
    python3 - "$out" "$1" <<'PY'
import json, sys
out, phase = sys.argv[1:]
def root(stage):
    q, = json.load(open(f"{out}/tun-{stage}.json"))
    if not q["root"]:
        sys.exit("expected a single TUN root")
    return q
q = root(phase)
opts = q["options"]
mtu = int(open(f"{out}/link.before").read().split()[1])
if phase == "before":
    if q["kind"] != "fq_codel" or q["handle"] != "0:" or opts["quantum"] != 1500 or not 0 < mtu < 1500:
        sys.exit(f"expected default fq_codel quantum 1500 above negotiated MTU {mtu}")
elif phase == "trial":
    if q["kind"] != "fq" or q["handle"] != "7f01:" or opts.get("maxrate", 0xffffffff) != 0xffffffff:
        sys.exit("expected unlimited fq")
else:
    # The kernel recreates the implicit root using the negotiated MTU.
    expected = dict(root("before")["options"], quantum=mtu)
    if q["kind"] != "fq_codel" or q["handle"] != "0:" or opts != expected:
        sys.exit("restored fq_codel parameters changed")
    trial = json.load(open("trial"))["data"]
    rollback = json.load(open("rollback"))["data"]
    if not trial["temporary"] or rollback["id"] != trial["id"] or rollback["state"] != "ROLLED_BACK":
        sys.exit("missing temporary queue rollback")
PY
}
queue_snapshot before
printf '{"dedicated_host":true,"device":"%s","queue_peak_bytes":67108864}\n' "$tun" | remote tee /run/test-queue.json >/dev/null
rc=0
remote "$tuner" apply --module queue --set qdisc=fq --policy /run/test-queue.json \
    --temporary --alternate-access --yes --json >trial || rc=$?
if [[ $rc != 16 ]]; then
    cat trial
    remote cat /proc/self/cgroup /proc/pressure/memory /sys/fs/cgroup/cgroup.controllers
    remote grep MemAvailable /proc/meminfo
    remote 'find /sys/fs/cgroup/user.slice -name cgroup.controllers -print -exec cat {} \;'
    exit 1
fi
id=$(python3 -c 'import json; print(json.load(open("trial"))["data"]["id"])')
[[ $id =~ ^tx-[a-z0-9]+$ ]]
queue_snapshot trial
online c1
remote "$tuner" rollback --json "$id" >rollback
queue_snapshot restored
online c1
passed TUN-FQ-RESTORE
phase paths
# A TCP-only policy must not be authorized by the UDP default route.
ip -n c1 route add 198.51.100.2/32 dev eth0 table 123
ip -n c1 rule add pref 100 ipproto tcp dport 80 lookup 123
ip -n c1 route get 198.51.100.2 ipproto tcp dport 80 | grep 'dev eth0'
if client c1 "$server_bin" benchmark --path C --interface tun0 --target 198.51.100.2:80 --yes >policy.out 2>&1; then exit 1; fi
grep -F 'unexpected interface' policy.out
ip -n c1 rule del pref 100 ipproto tcp dport 80 lookup 123
ip -n c1 route del 198.51.100.2/32 dev eth0 table 123
client c1 "$server_bin" benchmark --path C --interface tun0 --target 198.51.100.2:80 --yes --json >client-target
passed C
remote "$tuner" benchmark --path D --target 198.51.100.2:80 --yes --json >server-target
passed D
remote true
passed SSH
phase conditions
wan=$(remote cat /run/test-wan)
[[ $wan =~ ^[a-zA-Z0-9_.-]+$ ]]
remote tc -j qdisc show dev "$wan" > "$out/queues.json"
for scenario in low normal regional long weak severe asymmetric; do
    case $scenario in
        low) effect="delay 1ms" ;;
        normal) effect="delay 10ms" ;;
        regional) effect="delay 45ms" ;;
        long) effect="delay 120ms" ;;
        weak) effect="delay 60ms 10ms loss 1%" ;;
        severe) effect="delay 100ms 20ms loss 3%" ;;
        asymmetric) effect="delay 15ms rate 5mbit" ;;
    esac
    # Only the isolated client egress, never the runner management interface.
    ip netns exec c1 tc qdisc replace dev eth0 root netem $effect
    client c1 ping -c 8 -i 0.2 -W 3 "$dest" > "$out/$scenario.log"
    ip netns exec c1 tc qdisc del dev eth0 root
    passed "$scenario"
done
phase cpu
remote systemctl set-property --runtime ocserv.service CPUQuota=25%
remote systemctl show ocserv.service -p CPUQuotaPerSecUSec > "$out/cpu.log"
probe_session 10.78.0.1 tun0 B constrained
remote systemctl set-property --runtime ocserv.service CPUQuota=
passed CPU
apply_dpd() {
    local value=$1 timeout=$2 rc=0
    remote "$tuner" apply --quick --module ocserv --service ocserv.service --set "dpd=$value" --rollback-timeout "$timeout" --yes --alternate-access --json >transaction || rc=$?
    if [[ $rc != 16 ]]; then cat transaction; return 1; fi
    remote grep -Fx "'dpd = $value'" /etc/ocserv/ocserv.conf
}
phase timeout
apply_dpd 60 12s
for _ in {1..60}; do
    if remote grep -Fx "'dpd = 90'" /etc/ocserv/ocserv.conf; then break; fi
    sleep 1
done
remote grep -Fx "'dpd = 90'" /etc/ocserv/ocserv.conf
passed TIMEOUT
phase reboot
stop c1
apply_dpd 45 120s
remote systemctl reboot || [[ $? == 255 ]]
ready "$current"
echo "$current" | sha256sum | cut -d' ' -f1 > "$out/boot.after"
guest boot
wait_service
remote grep -Fx "'dpd = 90'" /etc/ocserv/ocserv.conf
passed BOOT-RESTORE
phase commit
start c1 dtls
apply_dpd 60 120s
check_runner reconnect
probe_session 10.78.0.1 tun0 B after
remote "$tuner" confirm --json >commit
id=$(python3 -c 'import json; print(json.load(open("commit"))["data"]["id"])')
[[ $id =~ ^tx-[a-z0-9]+$ ]]
remote "$tuner" recover --timer "$id" --generation 3
remote grep -Fx "'dpd = 60'" /etc/ocserv/ocserv.conf
passed COMMIT
stop c1
start c1 tcp
online c1
stop c1
passed RECONNECT
phase verify
