#!/bin/bash
set -euo pipefail
root=$(realpath "$1")
[[ $root != / && -f $root/etc/os-release ]]
here=$(dirname "$(realpath "$0")")
machine=tuner-$$
ip netns add "$machine"
cleanup() {
    if [[ -n ${boot:-} ]]; then
        machinectl terminate "$machine" || :
        wait "$boot" || :
    fi
    if [[ -n ${net:-} ]]; then
        kill "$net" || :
        wait "$net" || :
    fi
    ip netns del "$machine"
}
trap cleanup EXIT
namespace=/run/netns/$machine
slirp4netns --configure --disable-host-loopback --netns-type=path "$namespace" tap0 &
net=$!
for _ in {1..20}; do
    if ip -n "$machine" route show default | grep -q tap0; then break; fi
    kill -0 "$net"
    sleep 1
done
ip -n "$machine" route show default | grep tap0
configure_dns() {
    rm -f "$root/etc/resolv.conf"
    echo 'nameserver 10.0.2.3' >"$root/etc/resolv.conf"
}
configure_dns
spawn=(systemd-nspawn -D "$root" -M "$machine" --network-namespace-path="$namespace" --resolv-conf=off)
"${spawn[@]}" --register=no /bin/bash -ec '
    export DEBIAN_FRONTEND=noninteractive
    apt-get update -o APT::Update::Error-Mode=any
    apt-get install -y --no-install-recommends systemd-sysv dbus iproute2 util-linux openssl ca-certificates procps
    rm -f /usr/sbin/policy-rc.d
    systemctl mask apt-daily.timer apt-daily-upgrade.timer
'
# Jammy's systemd postinst replaces resolv.conf with a link into transient /run.
configure_dns
dir=$root/home/tester
mkdir -m 700 "$dir"
cp build/ocserv-tuner packaging/systemd/*.service "$here/guest.sh" build/pkg/package.deb "$dir/"
(
    cd "$dir"
    source "$here/identity.sh"
)
guest() {
    systemd-run -M "$machine" --quiet --wait --pipe /bin/bash /home/tester/guest.sh "$@"
}
for scenario in install migration; do
    echo "Starting $scenario"
    "${spawn[@]}" --ephemeral --boot --bind=/dev/net/tun --console=pipe &
    boot=$!
    for _ in {1..60}; do
        if systemctl -M "$machine" is-active --quiet multi-user.target 2>/dev/null; then break; fi
        kill -0 "$boot"
        sleep 1
    done
    systemctl -M "$machine" is-active multi-user.target
    if [[ $scenario == install ]]; then
        guest install "$(dpkg-deb -f build/pkg/package.deb Version)"
        guest setup
        guest uninstall
    else
        guest migration "$2"
    fi
    machinectl poweroff "$machine"
    wait "$boot"
    unset boot
done
