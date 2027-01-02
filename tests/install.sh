#!/bin/bash
set -euo pipefail
cd "$(dirname "$0")/.."
export installer=$PWD/install.sh
fixture=$(mktemp -d)
export fixture
trap 'rm -rf -- "$fixture"' EXIT

arch=$(go env GOHOSTARCH)
asset=ocserv-tuner-v1.2.3-linux-$arch.tar.gz
CGO_ENABLED=0 go build -trimpath -ldflags '-X github.com/GentleKingson/ocserv-tuner/internal/report.Version=v1.2.3' \
    -o "$fixture/ocserv-tuner" ./cmd/ocserv-tuner
cp packaging/systemd/*.service "$fixture/"
cd "$fixture"
printf '1 v1.2.3 linux %s\n' "$arch" >SCHEMA
tar czf "$asset" ocserv-tuner SCHEMA *.service
sha256sum "$asset" >SHA256SUMS
key=$(openssl genpkey -algorithm Ed25519)
openssl pkey -pubout -out trusted.pem <<<"$key"
openssl pkeyutl -sign -rawin -inkey <(printf '%s\n' "$key") -in SHA256SUMS -out SHA256SUMS.sig
unset key

# The real startup check opens absolute paths and needs uid 0. Keep all writes
# inside private mounts and hide the host systemd socket before testing as root.
sudo -n unshare -m --propagation private bash -s -- "$installer" "$fixture" "$arch" "$asset" <<'TEST'
set -euo pipefail
export installer=$1 fixture=$2
arch=$3 asset=$4
for path in /usr/local /etc/systemd/system /var/lib /run; do
    mount -t tmpfs -o mode=755 tmpfs "$path"
done
mkdir /usr/local/sbin

# Require the resolved tag on every asset request.
curl() {
    local url=${!#} base=https://github.com/GentleKingson/ocserv-tuner/releases
    case $url in
        "$base/latest") printf '%s/tag/%s' "$base" "${latest_tag:-v1.2.3}" ;;
        "$base/download/v1.2.3/"*) cp "$fixture/${url##*/}" . ;;
        *) return 1 ;;
    esac
}
# Exercise real enablement in an offline root without contacting the host manager.
systemctl() {
    case $* in
        'show -p LoadState --value ocserv.service') echo not-found ;;
        'daemon-reload') [[ ! -e $fixture/fail-reload ]] ;;
        '--no-reload enable '*|'is-enabled '*)
            if [[ -f $fixture/interrupt && $1 == --no-reload ]]; then kill -KILL "$BASHPID"; fi
            command systemctl --root=/ "$@" ;;
        *) echo "Unexpected systemctl: $*" >&2; return 1 ;;
    esac
}
export -f curl systemctl

# A separate Bash keeps errexit active even for expected failures.
run() {
    bash -c 'source "$installer"; release_key=$(<trusted.pem); install_tuner "$@"' bash "$@" </dev/null
}
reject() {
    local expected=$1
    shift
    if run "$@" >log 2>&1; then echo "Unexpected install: $*" >&2; exit 1; fi
    grep -Fq "$expected" log || { cat log >&2; exit 1; }
}

bin=/usr/local/sbin/ocserv-tuner
units=/etc/systemd/system
guard=$units/ocserv.service.d/80-ocserv-tuner-guard.conf
mkdir -p "$units/ocserv.service.d"
printf 'custom\n' >"$guard"
reject '拒绝覆盖'
[[ $(<"$guard") == custom && ! -e $bin && ! -e $units/ocserv-tuner-recovery.service ]]
rm "$guard"

# Do not attach a failing ExecStartPre to an otherwise working service.
mkdir -m 0755 /var/lib/ocserv-tuner
reject 'expected private directory /var/lib/ocserv-tuner'
[[ ! -e $guard && ! -e $bin && ! -e $units/ocserv-tuner-recovery.service ]]
chmod 0700 /var/lib/ocserv-tuner

# Identical bytes do not make a user-controlled executable safe for systemd.
install -o 1000 -m 0755 ocserv-tuner "$bin"
reject '权限不安全'
[[ $(stat -c %u "$bin") == 1000 && ! -e $guard ]]
rm "$bin"

# Interrupt after publication, where EXIT traps cannot remove staging files.
touch interrupt
rc=0
run >log 2>&1 || rc=$?
[[ $rc == 137 && -x $bin && ! -e $guard ]]
rm interrupt
run
cmp ocserv-tuner "$bin"
[[ $(stat -c %h "$bin") == 1 ]]
[[ -z $(find "$units" -name '.ocserv-tuner.*' -print -quit) ]]
[[ $("$bin" version) == "ocserv-tuner v1.2.3 linux/$arch" ]]
"$bin" recover --startup-check ocserv.service
for unit in *.service; do cmp "$unit" "$units/$unit"; done
[[ $(systemctl is-enabled ocserv-tuner-recovery.service) == enabled ]]
[[ $(systemctl is-enabled ocserv-tuner-qdisc.service) == enabled ]]
grep -Fxq 'After=ocserv-tuner-recovery.service' "$guard"
grep -Fxq 'ExecStartPre=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service' "$guard"

# An older interrupted install left a hard link and copies of the units.
old_bin=$(mktemp -d /usr/local/sbin/.ocserv-tuner.XXXXXXXX)
old_units=$(mktemp -d "$units/.ocserv-tuner.XXXXXXXX")
ln "$bin" "$old_bin/ocserv-tuner"
cp ocserv-tuner-recovery.service "$old_units/"
printf 'custom\n' >"$old_units/ocserv-tuner-qdisc.service"
printf 'keep\n' >"$old_units/notes"
run
[[ $(stat -c %h "$bin") == 1 && ! -e $old_bin ]]
[[ ! -e $old_units/ocserv-tuner-recovery.service ]]
[[ $(<"$old_units/ocserv-tuner-qdisc.service") == custom && $(<"$old_units/notes") == keep ]]

for file in "$bin" "$units/ocserv-tuner-recovery.service" "$guard"; do
    mode=$(stat -c %a "$file")
    chmod g+w "$file"
    reject '权限不安全'
    chmod "$mode" "$file"
done
rm "$guard" "$units/multi-user.target.wants/ocserv-tuner-qdisc.service"
export latest_tag=v1.2.4-rc.1
reject '正式版'
reject '正式版' --version '../1.2.3'
reject 'Usage' server
touch fail-reload
reject '重载 systemd 失败' --version 1.2.3
rm fail-reload
run --version 1.2.3
[[ -f $guard && $(systemctl is-enabled ocserv-tuner-qdisc.service) == enabled ]]
cmp ocserv-tuner "$bin"
printf 'different' >"$bin"
reject 'ocserv-tuner update' --version 1.2.3
[[ $(<"$bin") == different ]]
rm "$bin"
installer=${installer%/*}/scripts/install.sh run v1.2.3 trusted.pem
cmp ocserv-tuner "$bin"
rm "$bin"
printf 'tampered' >>"$asset"
reject 'SHA-256' --version v1.2.3
printf 'tampered' >>SHA256SUMS
reject '签名' --version 1.2.3
[[ -z $(ls -A /usr/local/sbin) ]]
TEST
