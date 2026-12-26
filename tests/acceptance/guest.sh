#!/bin/bash
set -euo pipefail
cd /home/tester
export DEBIAN_FRONTEND=noninteractive NEEDRESTART_MODE=l
conf=/etc/ocserv/ocserv.conf
install=(apt-get install -y --no-remove --no-install-recommends)
network() {
    for dev in /sys/class/net/*; do
        case $(cat "$dev/address") in
            52:54:00:01:00:02) addr=192.0.2.1 wan=${dev##*/} ;;
            52:54:00:01:00:03) addr=198.51.100.1 lan=${dev##*/} ;;
            *) continue ;;
        esac
        ip link set "${dev##*/}" up
        ip addr replace "$addr/24" dev "${dev##*/}"
    done
    : "$wan" "$lan"
    ip address replace 10.78.0.1/32 dev lo
    echo "$wan" > /run/test-wan
    sysctl -qw net.ipv4.ip_forward=1
    nft -f - <<RULES
table ip acceptance {
 chain postrouting {
  type nat hook postrouting priority srcnat; policy accept;
  ip saddr 10.77.0.0/24 oifname "$lan" masquerade
 }
}
RULES
}
configure() {
    sed -E -i '/^dpd =/d' "$conf"
    echo "dpd = 90" >> "$conf"
    ocserv --test-config --config "$conf"
}
case $1 in
    prepare)
        apt-get update -o APT::Update::Error-Mode=any
        ;;
    migration)
        set -x
        tool=./ocserv-tuner
        "$tool" install --source apt --yes --json
        test "$(systemctl is-active ocserv)" = inactive
        # Distribution packages may ship a template without a server identity.
        # Require a valid source before measuring preservation across migration.
        if ! ocserv --test-config --config "$conf"; then
            previous=$(dpkg-query -W -f='${Version}' ocserv)
            if "$tool" migrate --to ocserv-pkg --version 1.6.0 --yes --allow-restart --allow-dependencies >invalid 2>&1; then exit 1; fi
            grep -F CONFIG_PENDING invalid
            test "$(dpkg-query -W -f='${Version}' ocserv)" = "$previous"
            test ! -e /var/lib/ocserv-tuner/installation/pending.json
            install -m 600 test.key /etc/ocserv/vpn.key
            install -m 644 test.crt /etc/ocserv/vpn.crt
            install -m 600 passwd /etc/ocserv/
            "$tool" install --resume --yes --json --domain 192.0.2.1 \
                --cert /etc/ocserv/vpn.crt --key /etc/ocserv/vpn.key --ca /etc/ocserv/vpn.crt \
                --pool 10.77.0.0/24 --dns 198.51.100.2 --routes 198.51.100.0/24 \
                --auth plain | grep -F CONFIG_VALID
            ocserv --test-config --config "$conf"
            test "$(systemctl is-active ocserv)" = inactive
        fi
        echo '# retained by migration' >>"$conf"
        sha256sum "$conf" >original
        cat >/run/systemd/system/ocserv-other.service <<'UNIT'
[Service]
Type=oneshot
RemainAfterExit=yes
ExecStart=/bin/true
UNIT
        systemctl daemon-reload
        systemctl start ocserv-other.service
        if "$tool" migrate --to ocserv-pkg --version 1.6.0 --dry-run >shared 2>&1; then cat shared; exit 1; fi
        grep -F 'shared installation' shared || { cat shared; exit 1; }
        systemctl is-active ocserv-other.service
        systemctl stop ocserv-other.service
        rm /run/systemd/system/ocserv-other.service
        systemctl daemon-reload
        "$tool" migrate --to ocserv-pkg --version 1.6.0 --yes --allow-restart --allow-dependencies --json || {
            rc=$?
            ocserv --test-config --config "$conf" || echo "Target configuration rejected" >&2
            exit "$rc"
        }
        sha256sum -c original
        "$tool" upgrade --version "$2" --allow-restart --yes --json
        sha256sum -c original
        grep -F '"Channel":"ocserv-pkg"' /var/lib/ocserv-tuner/installation/source.json
        dpkg-query -W -f='${Version}' ocserv | grep -F "${2%%-*}-"
        ;;
    uninstall)
        sha256sum "$conf" /etc/ocserv/passwd >retained
        /usr/local/sbin/ocserv-tuner uninstall --yes --json
        test ! -e /usr/local/sbin/ocserv-tuner
        sha256sum -c retained
        systemctl is-active ocserv
        ocserv --test-config --config "$conf"
        ;;
    install)
        ! dpkg-query -W ocserv >/dev/null 2>&1 || exit 1
        ./ocserv-tuner install --file ./package.deb --trust-local --yes --json | grep -F CONFIG_PENDING
        apt-get check
        dpkg-query -W -f='${Version}' ocserv | grep -Fx "$2"
        getent passwd ocserv
        for cmd in occtl ocpasswd ocserv; do command -v "$cmd"; done
        test -f /etc/pam.d/ocserv
        test -d /var/lib/ocserv/run
        test "$(stat -c %u:%g:%a "$conf")" = 0:0:644
        test "$(systemctl show -p LoadState --value ocserv)" = loaded
        test "$(systemctl is-enabled ocserv)" = disabled
        test "$(systemctl is-active ocserv)" = inactive
        ocserv --test-config --config "$conf"
        sha256sum "$conf" >original
        ./ocserv-tuner install --yes --json | grep -F observe
        ./ocserv-tuner install --resume --yes --json | grep -F CONFIG_PENDING
        ./ocserv-tuner install --manage --service ocserv.service --yes --json | grep -F manage
        sha256sum -c original
        test "$(systemctl is-active ocserv)" = inactive
        ;;
    tools)
        "${install[@]}" nftables iproute2 kmod
        # Some Ubuntu cloud kernels split queue disciplines into modules-extra.
        if ! modprobe sch_fq || ! modprobe sch_fq_codel; then
            "${install[@]}" "linux-modules-extra-$(uname -r)"
            modprobe sch_fq
            modprobe sch_fq_codel
        fi
        # Only the disposable guest, before ocserv creates any client TUN.
        sysctl -qw net.core.default_qdisc=fq_codel
        ;;
    setup)
        network
        install -m 600 test.key /etc/ocserv/vpn.key
        install -m 644 test.crt /etc/ocserv/vpn.crt
        install -m 600 passwd /etc/ocserv/
        sha256sum /etc/ocserv/passwd >accounts
        ./ocserv-tuner install --resume --yes --json --domain 192.0.2.1 \
            --cert /etc/ocserv/vpn.crt --key /etc/ocserv/vpn.key --ca /etc/ocserv/vpn.crt \
            --pool 10.77.0.0/24 --dns 198.51.100.2 --routes 198.51.100.0/24 \
            --auth plain --start | grep -F NETWORK_PENDING || {
                systemctl show ocserv.service -p ActiveState,SubState,Result,MainPID
                ss -H -lnptu 'sport = :443'
                exit 1
            }
        sha256sum -c accounts
        systemctl is-active ocserv
        systemctl stop ocserv
        configure
        sha256sum "$conf" >configured
        configure
        sha256sum -c configured
        install -m755 ocserv-tuner /usr/local/sbin/
        install -m644 ocserv-tuner-*.service /etc/systemd/system/
        mkdir -p /etc/systemd/system/ocserv.service.d
        cat >/etc/systemd/system/ocserv.service.d/80-ocserv-tuner-guard.conf <<'UNIT'
[Unit]
After=ocserv-tuner-recovery.service
[Service]
ExecStartPre=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service
UNIT
        systemctl daemon-reload
        systemctl enable ocserv-tuner-recovery.service
        systemctl enable --now ocserv
        systemctl is-active ocserv
        systemctl stop ocserv
        test "$(systemctl is-active ocserv)" = inactive
        systemctl start ocserv
        old=$(systemctl show -p MainPID --value ocserv)
        systemctl restart ocserv
        test "$old" != "$(systemctl show -p MainPID --value ocserv)"
        ;;
    boot)
        systemctl is-enabled ocserv
        systemctl is-active ocserv
        network
        ;;
esac
