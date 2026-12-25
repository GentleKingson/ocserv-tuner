#!/bin/bash
set -euo pipefail
[[ $GITHUB_ACTIONS == true && $RUNNER_ENVIRONMENT == github-hosted && $(uname -sm) == "Linux x86_64" ]]
[[ $DIST =~ ^(bookworm|trixie|jammy|noble|resolute)$ ]]
mkdir results pkg
echo INFRA_ERROR >results/status
test -c /dev/net/tun
read -r _ _ target digest url < <(grep "^$DIST amd64 " tests/acceptance/images)
repo=GentleKingson/ocserv-pkg
tag=$RELEASE
if [[ $tag == latest ]]; then tag=$(gh release view -R "$repo" --json tagName -q .tagName); fi
[[ $tag =~ ^([0-9]+\.[0-9]+\.[0-9]+)(-([1-9][0-9]*))?$ ]]
base=${BASH_REMATCH[1]} rev=${BASH_REMATCH[3]:-1}
file="ocserv_$base-$rev.${target}_amd64.deb"
gh release download "$tag" -R "$repo" -D pkg -p SHA256SUMS -p "$file"
(
    cd pkg
    awk -v f="$file" '$2==f {print $1 "  " f; n++} END{if(n!=1)exit 1}' SHA256SUMS | sha256sum -c -
    mv "$file" package.deb
    echo "$base-$rev~$target" >version
)
printf '%s\n' "$GITHUB_SHA" "$tag" "$digest" >results/inputs
sudo apt-get update -o APT::Update::Error-Mode=any
sudo apt-get install -y --no-install-recommends qemu-system-x86 qemu-utils cloud-image-utils openconnect dnsmasq-base dnsutils tcpdump
curl --retry 3 -fsSL --max-time 420 "$url" -o base.img
echo "$digest  base.img" | sha256sum -c -
snapshot() {
    ip -4 route show default | sha256sum | cut -d' ' -f1 >"results/route.$1"
    sha256sum /etc/resolv.conf | cut -d' ' -f1 >"results/dns.$1"
}
export ARCH=amd64
snapshot before
trap 'snapshot after' EXIT
for SCENARIO in migration vpn; do
    export SCENARIO
    sudo --preserve-env=DIST,ARCH,SCENARIO,GITHUB_ACTIONS,RUNNER_ENVIRONMENT bash tests/acceptance/vm.sh
done
snapshot after
go run ./tests/acceptance results
echo PASSED >results/status
