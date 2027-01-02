#!/bin/bash
# Sourced only in vpn.sh's disposable PID, mount and network namespaces.
[[ $$ == 1 && $work == /run/vpn.* && $(readlink /proc/self/ns/net) != "$1" ]] || exit 1
mount -t tmpfs tmpfs /var/lib
mount -t tmpfs tmpfs /usr/local
mkdir /usr/local/sbin
export PATH=/usr/local/sbin:$PATH
cp /etc/group group
if ! grep -q '^ocservpilot:' group; then echo 'ocservpilot:x:55555:' >>group; fi
mount --bind "$work/group" /etc/group
agent_gid=$(awk -F: '$1=="ocservpilot" {print $3}' group)
cp "$bin/ocserv-tuner" /usr/local/sbin/
printf '%s\n' "$pid" >/run/mainpid
printf '%s\n' "$work" >/run/configdir
# PID 1 is bash, so model only manager queries and timer registration. The
# daemon, socket, validation, reload, client and configuration are real.
cat >/usr/local/sbin/systemctl <<'MANAGER'
#!/bin/bash
set -eu
case "$*" in
  'list-units --all --plain --no-legend ocserv*.service') echo ocserv.service ;;
  'show -p LoadState,ActiveState,MainPID,ExecStart,EnvironmentFiles -- ocserv.service')
    state=active
    [[ $(</run/mainpid) != 0 ]] || state=inactive
    printf 'LoadState=loaded\nActiveState=%s\nMainPID=%s\nExecStart=/usr/sbin/ocserv -c %s/ocserv.conf\n' "$state" "$(</run/mainpid)" "$(</run/configdir)" ;;
  'show -p LoadState,ActiveState,SubState,MainPID,ControlPID -- ocserv.service')
    [[ $(</run/mainpid) == 0 ]]
    printf 'LoadState=loaded\nActiveState=inactive\nSubState=dead\nMainPID=0\nControlPID=0\n' ;;
  'is-active --quiet ocserv.service') [[ $(</run/mainpid) != 0 ]] ;;
  'is-enabled --quiet ocserv-tuner-recovery.service'|'show -p After --value ocserv-tuner-recovery.service') exit 0 ;;
  'show -p After --value ocserv.service') echo ocserv-tuner-recovery.service ;;
  'show -p ExecStartPre --value ocserv.service') echo 'argv[]=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service ; ignore_errors=no' ;;
  'is-active ocserv-tuner-rollback-'*.timer) test -f "/run/$2" && echo active ;;
  'stop ocserv-tuner-rollback-'*.timer) rm "/run/$2" ;;
  reload*|restart*) touch /run/unexpected-reload; exit 1 ;;
  *) exit 1 ;;
esac
MANAGER
cat >/usr/local/sbin/systemd-run <<'TIMER'
#!/bin/bash
set -eu
[[ $1 == --unit=ocserv-tuner-rollback-tx-* ]]
touch "/run/${1#--unit=}.timer"
TIMER
real_occtl=$(command -v occtl)
cat >/usr/local/sbin/occtl <<EOF
#!/bin/bash
if [[ \$* == reload ]]; then echo reload >>/run/reloads; fi
exec "$real_occtl" "\$@"
EOF
chmod 755 /usr/local/sbin/{occtl,systemctl,systemd-run}
cp ocserv.conf original
request=$(cat /proc/sys/kernel/random/uuid)
input=(apply --recommended --module ocserv --mode stability --service ocserv.service
       --download 500Mbps --upload 100Mbps --rtt 160ms --clients 4 --reload-via occtl --json)
ocserv-tuner "${input[@]}" --dry-run >preview.json
cmp original ocserv.conf
approval=$(python3 -c 'import json; p=json.load(open("preview.json"))["data"]; assert p["operations"] and len(p["approval_digest"])==64; print(p["approval_digest"])')
apply=("${input[@]}" --request-id "$request" --expect-approval "$approval" --yes --alternate-access --rollback-timeout 120s)
# The sole action disappeared after approval. This must fail before Claim,
# rather than falling through the ordinary CLI's successful empty plan.
sed 's/^dpd = 90$/dpd = 30/' original >changed
cp changed ocserv.conf
rc=0
ocserv-tuner "${apply[@]}" >rejected.json 2>rejected.log || rc=$?
[[ $rc == 7 && ! -e /run/reloads ]]
cmp changed ocserv.conf
[[ -z $(ls -A /var/lib/ocserv-tuner/transactions) ]]
cp original ocserv.conf
rc=0
ocserv-tuner "${apply[@]}" >pending.json || rc=$?
[[ $rc == 16 ]]
tx=$(python3 - "$request" "$approval" <<'PY'
import json,sys
env=json.load(open('pending.json')); r=env['data']
assert env['status']=='pending' and r['state']=='AWAITING_CONFIRM'
assert r['request_id']==sys.argv[1] and r['approval_digest']==sys.argv[2]
assert 0<r['remaining_seconds']<=120 and not r['executor_active']
print(r['id'])
PY
)
grep -Eq '^dpd *= *30$' ocserv.conf
start c1 dtls
stop c1
ocserv-tuner recover "$tx" --request-id "$request" --json >result.json
cmp original ocserv.conf
[[ $(wc -l </run/reloads) == 2 && ! -e /run/unexpected-reload ]]
start c1 tcp
stop c1
receipt=/var/lib/ocserv-tuner-receipts/$request.json
cp "$receipt" saved
rm "$receipt"
ocserv-tuner transaction status --request-id "$request" --json >query.json
[[ ! -e $receipt ]]
ocserv-tuner recover --boot --json >/dev/null
cmp saved "$receipt"
[[ $(stat -c '%u:%g:%a' "$receipt") == "0:$agent_gid:640" ]]
setpriv --reuid=65534 --regid="$agent_gid" --clear-groups cat "$receipt" >agent.json
setpriv --reuid=65534 --regid="$agent_gid" --clear-groups sh -ec '
    test ! -w "$1" && test ! -w "$(dirname "$1")" && test ! -x /var/lib/ocserv-tuner
' sh "$receipt"
python3 - <<'PY'
import json
receipt=json.load(open('agent.json'))
assert set(receipt)=={'owner','request_id','approval_digest','id','state','generation'}
assert receipt['state']=='ROLLED_BACK' and receipt['owner']=='ocservpilot'
for file in ('result.json','query.json'):
    data=json.load(open(file))['data']
    assert all(data[k]==v for k,v in receipt.items())
PY
ocserv-tuner "${apply[@]}" >duplicate.json
python3 -c 'import json; assert json.load(open("duplicate.json"))["data"]==json.load(open("query.json"))["data"]'
cmp original ocserv.conf
echo 'Managed occtl trial, DTLS/TCP reconnect, rollback and receipt recovery passed'

# Change both PID and config during a second trial. The new daemon legitimately
# owns the default socket, but must never receive the old transaction's reload.
request=$(cat /proc/sys/kernel/random/uuid)
rc=0
ocserv-tuner "${input[@]}" --request-id "$request" --expect-approval "$approval" \
    --yes --alternate-access --rollback-timeout 120s >second.json || rc=$?
[[ $rc == 16 && $(wc -l </run/reloads) == 3 ]]
tx=$(python3 -c 'import json; print(json.load(open("second.json"))["data"]["id"])')
grep -Eq '^dpd *= *30$' ocserv.conf
mkdir other
sed 's/^dpd = 90$/dpd = 75/' original >expected
cp expected other/ocserv.conf
kill -TERM "$pid"
wait "$pid" || [[ $? == 143 ]]
start_server() {
    ocserv -f -c "$1/ocserv.conf" >"$1/restart.log" 2>&1 &
    pid=$!
    printf '%s\n' "$pid" >/run/mainpid
    printf '%s\n' "$1" >/run/configdir
    local deadline=$((SECONDS+15))
    until occtl --json show status >status.json 2>/dev/null; do
        kill -0 "$pid"
        (( SECONDS < deadline )) || exit 1
        sleep 1
    done
    python3 -c 'import json,sys; assert json.load(open("status.json"))["Server PID"]==int(sys.argv[1])' "$pid"
}
start_server "$work/other"
rc=0
ocserv-tuner confirm "$tx" --request-id "$request" --json >refused.json 2>refused.log || rc=$?
[[ $rc == 10 && $(wc -l </run/reloads) == 3 && ! -e /run/unexpected-reload ]]
cmp original ocserv.conf
cmp expected other/ocserv.conf
python3 - "$request" "$tx" <<'PY'
import json,sys
r=json.load(open('/var/lib/ocserv-tuner-receipts/'+sys.argv[1]+'.json'))
assert r['id']==sys.argv[2] and r['state']=='RECOVERY_REQUIRED'
assert json.load(open('refused.json'))['data']['state']==r['state']
PY
echo 'Replacement ocserv kept dpd=75 without reload; original file restored to dpd=90'

rc=0
ocserv-tuner recover "$tx" --json >online.json 2>online.log || rc=$?
[[ $rc == 10 ]]
rc=0
ocserv-tuner recover --startup-check ocserv.service >blocked.json 2>blocked.log || rc=$?
[[ $rc == 10 ]]
kill -TERM "$pid"
wait "$pid" || [[ $? == 143 ]]
echo 0 >/run/mainpid
printf '%s\n' "$work" >/run/configdir
rc=0
ocserv-tuner recover "$tx" --json >offline.json 2>offline.log || rc=$?
[[ $rc == 10 ]]
receipt=/var/lib/ocserv-tuner-receipts/$request.json
python3 -c 'import json,sys; assert json.load(open(sys.argv[1]))["state"]=="RECOVERY_REQUIRED"' "$receipt"
ocserv-tuner recover --startup-check ocserv.service >/dev/null
start_server "$work"
ocserv-tuner recover "$tx" --json >repaired.json
ocserv-tuner transaction status --request-id "$request" --json >confirmed.json
python3 - "$receipt" "$tx" <<'PY'
import json,sys
for row in (json.load(open(sys.argv[1])), json.load(open('repaired.json'))['data'], json.load(open('confirmed.json'))['data']):
    assert row['id']==sys.argv[2] and row['state']=='ROLLED_BACK'
PY
cmp original ocserv.conf
cmp expected other/ocserv.conf
[[ $(wc -l </run/reloads) == 3 && ! -e /run/unexpected-reload ]]
start c1 dtls
stop c1
echo 'Same-boot local recovery unblocked startup, verified the restarted service and reconnected via DTLS'
