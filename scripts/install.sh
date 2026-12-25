#!/bin/bash
# Run a trusted local copy with an independently obtained Ed25519 public key.
set -euo pipefail
[[ $(uname -sm) == "Linux x86_64" && $EUID == 0 ]]
tag=${1:?version required}
pub=${2:?trusted PEM public key required}
[[ $tag =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ && -f $pub ]]
pub=$(realpath "$pub")
dest=/usr/local/sbin/ocserv-tuner
if [[ -e $dest || -L $dest ]]; then echo "Use ocserv-tuner update for existing installations" >&2; exit 1; fi
for tool in openssl curl tar sha256sum; do command -v "$tool" >/dev/null; done
openssl pkey -pubin -in "$pub" -noout -text | grep -i ED25519 >/dev/null
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
cd "$work"
asset="ocserv-tuner-$tag-linux-amd64.tar.gz"
get() { curl -fsSL --proto '=https' --proto-redir '=https' --max-time 180 --max-filesize "$2" -o "$1" "https://github.com/GentleKingson/ocserv-tuner/releases/download/$tag/$1"; }
get SHA256SUMS 1048576
get SHA256SUMS.sig 64
openssl pkeyutl -verify -pubin -inkey "$pub" -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig
awk -v f="$asset" '$2==f {print $1 "  " f; n++} END{if(n!=1)exit 1}' SHA256SUMS >selected
get "$asset" 134217728
sha256sum -c selected
tar xzf "$asset" ocserv-tuner SCHEMA
grep -Fx "1 $tag linux amd64" SCHEMA
install -d /usr/local/sbin
install -m 755 ocserv-tuner "$dest"
"$dest" version
