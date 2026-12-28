# ocserv-tuner

[English](README.en.md) · [下载最新版](https://github.com/GentleKingson/ocserv-tuner/releases/latest) · [客户端测速](docs/benchmark.md) · [故障恢复](docs/recovery.md) · [Apache-2.0](LICENSE)

ocserv-tuner 是管理 OpenConnect VPN 服务器的命令行工具。可以用它安装和升级 ocserv、检查 Linux 网络配置，也可以配合测速客户端比较调优前后的吞吐和延迟。

## 已经在用 ocserv？

先在服务器上运行这两条命令。第一条检查当前配置，第二条列出建议和原因，都不会修改系统。

```sh
ocserv-tuner diagnose --quick
ocserv-tuner plan --mode balanced
```

查看[调优选项](docs/tuning.md)。应用变更前，按[恢复手册](docs/recovery.md)配置回滚服务，并保留一条不依赖 VPN 的管理通道。

## 安装工具

服务端支持 Debian 12/13 和 Ubuntu 22.04/24.04/26.04（x64、ARM64）。测速客户端支持 Linux 和 macOS（x64、ARM64），以及 Windows x64。

首次安装时，从独立可信渠道取得[安装脚本](scripts/install.sh)和 Ed25519 公钥。将 `vX.Y.Z` 换成下载页上的版本标签，公钥路径换成本机路径：

```sh
sudo bash scripts/install.sh vX.Y.Z /path/to/trusted.pem
```

脚本按本机架构下载并验签，只安装 `ocserv-tuner`。已安装的工具用 `sudo ocserv-tuner update --check` 检查更新，确认后运行 `sudo ocserv-tuner update --yes`。

## 安装和升级 ocserv

```sh
sudo ocserv-tuner install --lang zh-CN
```

向导默认从 [ocserv-pkg](https://github.com/GentleKingson/ocserv-pkg) 下载正式包。要使用系统软件源，加 `--source apt`。已有实例时，`install` 默认只列出受影响的配置。工具不会改动转发、NAT 或防火墙规则。

升级 ocserv 用 `upgrade`，升级工具本身用 `update`。先检查可用版本，安排好停机时间后再允许重启：

```sh
sudo ocserv-tuner upgrade --check
sudo ocserv-tuner upgrade --allow-restart --yes
```

<details>
<summary>离线安装、认证和已有实例</summary>

- 离线安装前先装好依赖。下列命令会以 root 身份执行包内的维护脚本，只用于可信的本地包：

  ```sh
  sudo ocserv-tuner install --file /srv/ocserv.deb --trust-local --offline --yes
  ```

- 默认使用 `plain` 认证。用 `--account` 指定首个用户名，`ocpasswd` 在终端读取密码。已有账户文件会保留。
- 使用证书认证时，`--ca` 指定客户端 CA。服务器证书默认用系统根证书验证，私有 CA 用 `--server-ca` 指定。其他认证方式可用 `--ca` 指定服务器 CA。
- 缺少域名、证书或 DNS 时，安装停在 `CONFIG_PENDING`。补齐参数后用 `install --resume` 继续。`--start` 启动服务，`--enable` 设置开机启动。启动失败后重试时，要再次传入原来的选项和 `--yes`。
- 用 `install --manage --service ocserv.service --yes` 保存现有实例的配置基线。升级沿用原渠道；切换前可用 `migrate --to ocserv-pkg --dry-run` 预览。升级本地包需重新指定 `--file` 和 `--trust-local`。
- `uninstall --yes` 保留 ocserv、账户、配置和已确认的调优。卸载前检查是否还有服务依赖工具的执行文件。

</details>

## 服务端自动调流（实验性）

默认关闭。服务端根据隧道的实际流量判断是否需要限速，不主动测速，无需填写出口带宽或修改客户端。以下命令只观察，不改队列：

```sh
sudo ocserv-tuner autotune observe --watch 8s
```

仅在隔离环境试用自动限速。启动 [ocserv-tuner-autotune.service](packaging/systemd/ocserv-tuner-autotune.service) 即授权服务修改队列。在 ocserv 的 `connect-script` 中保留原有访问检查，只在允许连接的分支末尾执行 `exec /usr/local/sbin/ocserv-tuner autotune connect`。服务会尝试为新隧道安装 CAKE，未成功安装的隧道只做观察。

用 `sudo ocserv-tuner autotune status` 查看状态。停止服务会解除工具设置的限速，保留 CAKE 队列。

## 从源码构建

安装 Make 和 [go.mod](go.mod) 指定的 Go 版本，在仓库根目录运行：

```sh
make check
make build clients
```

产物在 `build/` 下。交叉编译 ARM64 服务端用 `make build GOARCH=arm64`。打包和签名见[维护手册](MAINTAINING.md)。
