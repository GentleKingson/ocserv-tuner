#!/bin/bash
set -euo pipefail
export PATH=/usr/sbin:/usr/bin:/sbin:/bin
umask 022

repo=https://github.com/GentleKingson/ocserv-tuner
release_key='-----BEGIN PUBLIC KEY-----
MCowBQYDK2VwAyEA8K58qRSUNmvRA9bLLtQW+xAAvciZlv8nDOa4TUmL8Ys=
-----END PUBLIC KEY-----'

die() { echo "[失败] $*" >&2; exit 1; }

get() {
    curl -q -fsSL --proto '=https' --proto-redir '=https' --max-time 180 --max-filesize "$2" \
        -o "$1" "$repo/releases/download/$tag/$1"
}

require_secure() {
    local mode
    mode=$(stat -c %a -- "$1")
    [[ ! -L $1 && -O $1 ]] && (( (8#$mode & 0022) == 0 )) ||
        die "权限不安全：$1 必须归 root 所有，不能是符号链接或允许组和其他用户写入"
}

publish() {
    if [[ ! -e $2 ]]; then
        # GNU mv -n can return success when it skipped an existing destination.
        mv -nT -- "$1" "$2"
        [[ ! -e $1 ]] || die "安装期间目标文件已变化：$2"
    fi
}

install_tuner() (
    local dir=/usr/local/sbin units=/etc/systemd/system
    local dest=$dir/ocserv-tuner tag='' pub='' arch tool latest work asset
    local recovery=ocserv-tuner-recovery.service queue=ocserv-tuner-qdisc.service
    local guard=ocserv.service.d/80-ocserv-tuner-guard.conf state user file stage old state_enabled
    local services=("$recovery" "$queue" ocserv-tuner-rollback@.service)
    if [[ $# == 2 && $1 == --version ]]; then
        tag=v${2#v}
    elif [[ $# == 2 && $1 == v* ]]; then
        # Preserve the trusted local script + independent PEM invocation.
        tag=$1
        [[ -f $2 ]] || die 'trusted PEM public key required'
        pub=$(realpath -- "$2")
    elif (( $# )); then
        die 'Usage: install.sh [--version X.Y.Z] | install.sh vX.Y.Z trusted.pem'
    fi

    [[ $(uname -s) == Linux ]] || die 'Requires Linux amd64 or arm64'
    case $(uname -m) in
        x86_64) arch=amd64 ;;
        aarch64|arm64) arch=arm64 ;;
        *) die 'Requires Linux amd64 or arm64' ;;
    esac
    for tool in openssl curl tar gzip sha256sum awk cmp systemctl flock stat mv; do
        command -v "$tool" >/dev/null || die "请先安装 $tool"
    done
    mkdir -p /usr/local
    require_secure /usr/local
    mkdir -p "$dir" "$units"
    require_secure "$dir"
    require_secure "$units"
    state=$(systemctl show -p LoadState --value ocserv.service) || die '无法连接 systemd'
    case $state in
        loaded)
            user=$(systemctl show -p User --value ocserv.service)
            [[ -z $user || $user == root || $user == 0 ]] || die '启动检查需要 ocserv.service 以 root 运行' ;;
        not-found) echo '[注意] 未找到 ocserv.service，将为该服务预装启动保护。自定义实例需单独配置。' >&2 ;;
        *) die "ocserv.service 无法加载：$state" ;;
    esac
    if [[ -z $tag ]]; then
        latest=$(curl -q -fsSL --proto '=https' --proto-redir '=https' --max-time 30 \
            -o /dev/null -w '%{url_effective}' "$repo/releases/latest")
        tag=${latest#"$repo/releases/tag/"}
    fi
    [[ $tag =~ ^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)$ ]] || die '需要正式版标签 vX.Y.Z'
    asset="ocserv-tuner-$tag-linux-$arch.tar.gz"
    echo "[下载] $asset" >&2
    work=$(mktemp -d "$dir/.ocserv-tuner.XXXXXXXX")
    trap 'rm -rf -- "$work"' EXIT
    cd "$work"
    if [[ -z $pub ]]; then
        pub=release.pem
        printf '%s\n' "$release_key" >"$pub"
    fi
    openssl pkey -pubin -in "$pub" -noout -text | grep -i ED25519 >/dev/null || die '需要 Ed25519 公钥'
    get SHA256SUMS 1048576
    get SHA256SUMS.sig 64
    openssl pkeyutl -verify -pubin -inkey "$pub" -rawin -in SHA256SUMS -sigfile SHA256SUMS.sig || die '清单签名验证失败'
    awk -v f="$asset" '$2 == f {
        if (++n != 1 || NF != 2 || length($1) != 64 || $1 ~ /[^0-9a-fA-F]/) exit 1
        print $1 "  " f
    } END {if (n != 1) exit 1}' SHA256SUMS >selected || die '发布清单中的安装包记录无效'
    get "$asset" 134217728
    sha256sum -c selected || die 'SHA-256 校验失败'
    tar --no-same-owner -xzf "$asset" ocserv-tuner SCHEMA "${services[@]}"
    printf '1 %s linux %s\n' "$tag" "$arch" | cmp - SCHEMA || die '安装包版本或架构不匹配'
    chmod 755 ocserv-tuner
    [[ $(./ocserv-tuner version) == "ocserv-tuner $tag linux/$arch" ]] || die '二进制版本或架构不匹配'

    # Serialize publication with update/uninstall, after all downloads have finished.
    mkdir -p -m 700 /run/ocserv-tuner
    require_secure /run/ocserv-tuner
    exec 9>>/run/ocserv-tuner/tuner.lock
    flock -n 9 || die '另一个维护操作正在运行，请稍后重试'
    if [[ -e $dest || -L $dest ]]; then
        require_secure "$dest"
        [[ -f $dest && -x $dest ]] && cmp -s ocserv-tuner "$dest" ||
            die 'Use ocserv-tuner update for existing installations'
    fi
    stage=$(mktemp -d "$units/.ocserv-tuner.XXXXXXXX")
    trap 'rm -rf -- "$work" "$stage"' EXIT
    install -m 644 "${services[@]}" "$stage/"
    mkdir "$stage/ocserv.service.d"
    cat >"$stage/$guard" <<'EOF'
[Unit]
After=ocserv-tuner-recovery.service

[Service]
ExecStartPre=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service
EOF
    mkdir -p "$units/ocserv.service.d"
    require_secure "$units/ocserv.service.d"
    for file in "${services[@]}" "$guard"; do
        if [[ -e $units/$file || -L $units/$file ]]; then
            require_secure "$units/$file"
            [[ -f $units/$file ]] && cmp -s "$stage/$file" "$units/$file" ||
                die "已有不同配置，拒绝覆盖 $units/$file"
        fi
    done
    ./ocserv-tuner recover --startup-check ocserv.service >/dev/null ||
        die '启动检查失败，请先修复上方错误；未安装新的启动保护'

    # A killed installer cannot run its EXIT trap. Only remove verified remnants:
    # the old hard link to this binary and identical copies of our systemd files.
    for old in "$dir"/.ocserv-tuner.????????; do
        [[ -d $old && ! -L $old && ! -L $old/ocserv-tuner && $old/ocserv-tuner -ef $dest ]] || continue
        [[ $(stat -c %u:%a "$old") == 0:700 ]] || continue
        rm -- "$old/ocserv-tuner"
        rmdir --ignore-fail-on-non-empty "$old"
    done
    for old in "$units"/.ocserv-tuner.????????; do
        [[ $old != "$stage" && -d $old && ! -L $old && ! -L $old/ocserv.service.d ]] || continue
        [[ $(stat -c %u:%a "$old") == 0:700 ]] || continue
        for file in "${services[@]}" "$guard"; do
            if [[ -f $old/$file && ! -L $old/$file ]] && cmp -s "$stage/$file" "$old/$file"; then
                rm -- "$old/$file"
            fi
        done
        if [[ -d $old/ocserv.service.d ]]; then rmdir --ignore-fail-on-non-empty "$old/ocserv.service.d"; fi
        rmdir --ignore-fail-on-non-empty "$old"
    done

    publish ocserv-tuner "$dest"
    for file in "${services[@]}"; do
        publish "$stage/$file" "$units/$file"
    done
    cd /
    rm -rf -- "$work"
    trap 'rm -rf -- "$stage"' EXIT
    systemctl --no-reload enable "$recovery" "$queue" || die "启用恢复服务失败，修复后请重跑 --version $tag"
    publish "$stage/$guard" "$units/$guard"
    systemctl daemon-reload || die "重载 systemd 失败，修复后请重跑 --version $tag"
    for file in "$recovery" "$queue"; do
        state_enabled=$(systemctl is-enabled "$file") || die "$file 未启用"
        [[ $state_enabled == enabled ]] || die "$file 未持久启用"
    done
    if [[ $state == loaded ]]; then
        local pre after
        after=$(systemctl show -p After --value "$recovery")
        [[ " $after " != *' ocserv.service '* ]] || die '恢复服务不能排在 ocserv.service 之后'
        pre=$(systemctl show -p ExecStartPre --value ocserv.service)
        after=$(systemctl show -p After --value ocserv.service)
        [[ $pre == *'argv[]=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service ; ignore_errors=no'* &&
           " $after " == *" $recovery "* ]] || die 'ocserv.service 启动保护未生效，请检查其他 drop-in'
    fi
    echo "[完成] ocserv-tuner $tag linux/$arch 已安装到 $dest，已启用 systemd 恢复保护"
)

if [[ -z ${BASH_SOURCE[0]:-} || ${BASH_SOURCE[0]} == "$0" ]]; then
    (( EUID == 0 )) || die '请使用 sudo 或 root 运行'
    install_tuner "$@"
fi
