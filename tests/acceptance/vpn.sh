#!/bin/bash
set -euo pipefail
# Run as PID 1 inside unshare. All descendants and network devices die on exit.
[[ $$ == 1 && $(readlink /proc/self/ns/net) != "$1" ]]
here=$(dirname "$(realpath "$0")")
bin=$PWD/build
mount -t tmpfs tmpfs /run
mkdir /run/netns
work=$(mktemp -d /run/vpn.XXXXXX)
cd "$work"
trap 'if (( $? )); then tail -n 30 *.log *.endpoint capture 2>/dev/null || :; fi' EXIT
connect=45
server=192.0.2.1
dest=198.51.100.2
ip link set lo up
ip addr add 10.78.0.1/32 dev lo
ip link add wan type bridge
ip link set wan up
ip addr add "$server/24" dev wan
for ns in target c1 c2 c3; do
    ip netns add "$ns"
    ip link add "peer$ns" type veth peer name eth0 netns "$ns"
    if [[ $ns == target ]]; then
        ip addr add 198.51.100.1/24 dev peertarget
        addr=$dest
    else
        ip link set "peer$ns" master wan
        addr=192.0.2.1${ns#c}
    fi
    ip link set "peer$ns" up
    ip -n "$ns" link set lo up
    ip -n "$ns" link set eth0 up
    ip -n "$ns" addr add "$addr/24" dev eth0
done
sysctl -qw net.ipv4.ip_forward=1
nft -f - <<'RULES'
table ip acceptance {
 chain postrouting {
  type nat hook postrouting priority srcnat; policy accept;
  ip saddr 10.77.0.0/24 oifname "peertarget" masquerade
 }
}
RULES
mkdir www
echo acceptance >www/index.html
ip netns exec target python3 -m http.server 80 --directory www >http.log 2>&1 &
ip netns exec target dnsmasq -k --pid-file= --conf-file=/dev/null --no-resolv --no-hosts --address=/test.invalid/198.51.100.2 >dns.log 2>&1 &
source "$here/identity.sh"
openssl rand -hex 16 >wrong
cat >ocserv.conf <<EOF
auth = "plain[passwd=$work/passwd]"
tcp-port = 443
udp-port = 443
run-as-user = nobody
run-as-group = nogroup
socket-file = /run/ocserv-socket
server-cert = $work/test.crt
server-key = $work/test.key
device = vpns
ipv4-network = 10.77.0.0
ipv4-netmask = 255.255.255.0
dns = $dest
route = 198.51.100.0/24
cisco-client-compat = true
EOF
ocserv -f -c "$work/ocserv.conf" >server.log 2>&1 &
pid=$!
until ss -H -lnt 'sport = :443' | grep -q .; do
    kill -0 "$pid"
    (( SECONDS < 30 )) || exit 1
    sleep 1
done
client() { ip netns exec "$1" "${@:2}"; }
offline() {
    if ip -n "$1" route get "$dest" 2>/dev/null; then return 1; fi
}
online() {
    client "$1" ping -c 1 -W 5 -s 900 "$dest"
    [[ $(client "$1" curl --noproxy '*' -fsS --max-time 10 "http://$dest/") == acceptance ]]
}
declare -A pids
start() {
    local ns=$1 mode=$2 end=$((SECONDS+connect))
    local args=()
    if [[ $mode == tcp ]]; then args+=(--no-dtls); fi
    offline "$ns"
    ip netns exec "$ns" openconnect "${common[@]}" "${args[@]}" --user="$ns" "$server" \
        <"$ns.secret" >"$ns.log" 2>&1 &
    pids[$ns]=$!
    until ip -n "$ns" route get "$dest" 2>/dev/null | grep -q 'dev tun0' &&
        { [[ $mode == tcp ]] || grep -Eq 'Established DTLS|DTLS connected' "$ns.log"; }; do
        if ! kill -0 "${pids[$ns]}" 2>/dev/null; then
            local rc=0
            wait "${pids[$ns]}" || rc=$?
            echo "OpenConnect $ns ($mode) exited with status $rc before tunnel setup" >&2
            return 1
        fi
        (( SECONDS < end )) || return 1
        sleep 1
    done
    online "$ns"
    grep -F '198.51.100.1 - -' http.log
}
stop() {
    kill -TERM "${pids[$1]}"
    wait "${pids[$1]}" || true
    offline "$1"
}
common=(--non-inter --passwd-on-stdin --no-proxy --disable-ipv6 --interface=tun0
    --cafile="$work/test.crt" --no-system-trust --script="$here/tunnel.sh")
if [[ ${DEBUG:-false} == true ]]; then common+=(-v); fi
check_vpn() {
    if timeout "$connect" ip netns exec c1 openconnect "${common[@]}" --user=c1 "$server" \
        <wrong >reject.log 2>&1; then return 1; fi
    grep -Eiq 'authentication failed|login failed|401 Unauthorized|password is incorrect' reject.log
    start c1 tcp
    [[ $(client c1 dig +short +tries=1 +time=5 "@$dest" test.invalid A) == "$dest" ]]
    stop c1
    start c1 dtls
    # Require an encrypted data-sized UDP packet, excluding keepalives.
    timeout 15 tcpdump -ni peerc1 -c 1 'udp dst port 443 and greater 850' >capture 2>&1 &
    local capture_pid=$!
    sleep 1
    online c1
    wait "$capture_pid"
    start c2 tcp
    start c3 tcp
    for ns in c1 c2 c3; do
        online "$ns"
        ip -n "$ns" -o -4 addr show tun0 | awk '{print $4}' >>addresses
    done
    [[ $(sort -u addresses | wc -l) == 3 ]]
    stop c2
    online c1
    online c3
    stop c1
    stop c3
}
probe_session() {
    local ip=$1 iface=$2 path=$3 endpoint pid
    local flags=()
    if [[ $path == A ]]; then flags+=(--direct); fi
    "$bin/ocserv-tuner" benchmark serve --path "$path" --bind "$ip" --reports "$work/reports" \
        --credential-file "$work/$path.pair" --yes --json "${flags[@]}" >"$path.server" 2>"$path.endpoint" &
    pid=$!
    for _ in {1..30}; do
        if grep -q '^Listening ' "$path.endpoint"; then break; fi
        kill -0 "$pid"
        sleep 1
    done
    endpoint=$(awk '/^Listening /{print $2}' "$path.endpoint")
    [[ $endpoint == "$ip":* ]]
    if [[ $path == B ]]; then flags+=(--outer DTLS); fi
    client c1 "$bin/ocserv-tuner-client" connect "$endpoint" --credential-file "$work/$path.pair" \
        --interface "$iface" --samples 5 --yes "${flags[@]}" >"$path.client"
    wait "$pid"
    python3 - "$path" <<'PY'
import json, sys
path = sys.argv[1]
a, b = [json.load(open(path + suffix)) for suffix in ('.client', '.server')]
if a['Path'] != path or not a['Complete'] or a['BPS'] <= 0 or b['data']['Before']['BPS'] != a['BPS']:
    sys.exit('incomplete or inconsistent benchmark')
print(path, a['BPS'], 'bps')
PY
}
check_vpn
start c1 dtls
ip -n c1 route get "$server" | grep 'dev eth0'
ip -n c1 route get 10.78.0.1 | grep 'dev tun0'
probe_session "$server" eth0 A
probe_session 10.78.0.1 tun0 B
stop c1
