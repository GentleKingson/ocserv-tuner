#!/bin/bash
set -euo pipefail
case $DIST in
    bookworm) image=debian:bookworm target=deb12 ;;
    trixie) image=debian:trixie target=deb13 ;;
    jammy) image=ubuntu:22.04 target=ubuntu22.04 ;;
    noble) image=ubuntu:24.04 target=ubuntu24.04 ;;
    resolute) image=ubuntu:26.04 target=ubuntu26.04 ;;
    *) exit 2 ;;
esac
arch=$(dpkg --print-architecture)
tag=1.6.1
file="ocserv_$tag-1.${target}_${arch}.deb"
mkdir build/pkg
gh release download "$tag" -R GentleKingson/ocserv-pkg -D build/pkg -p SHA256SUMS -p "$file"
(
    cd build/pkg
    awk -v f="$file" '$2==f {print $1 "  " f; n++} END{if(n!=1)exit 1}' SHA256SUMS | sha256sum -c -
    [[ $(dpkg-deb -f "$file" Architecture) == "$arch" ]]
    [[ $(dpkg-deb -f "$file" Version) == "$tag-1~$target" ]]
    mv "$file" package.deb
)
# Docker only supplies the root filesystem. Both boots use disposable copies.
root=$(sudo mktemp -d)
trap 'sudo rm -rf "$root"; if [[ -n ${container:-} ]]; then docker rm "$container"; fi' EXIT
sudo mkdir -m 755 "$root/fs"
container=$(docker create --platform "linux/$arch" "$image" /bin/bash)
docker export "$container" | sudo tar -xpf - -C "$root/fs"
sudo timeout 900 bash tests/acceptance/packages.sh "$root/fs" "$tag"
