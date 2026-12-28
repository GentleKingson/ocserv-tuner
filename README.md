# ocserv-tuner

[English](README.en.md) · [v0.1.2 版本说明](docs/v0.1.2.md) · [v0.1.1 版本说明](docs/v0.1.1.md) · [v0.1.0 版本说明](docs/v0.1.0.md) · [Apache-2.0 许可证](LICENSE)

通过一个 Go CLI 检查 ocserv、Linux 网络和 VPN 实际表现。先诊断、预览，再明确授权变更。服务端面向 Debian 12/13、Ubuntu 22.04/24.04/26.04 的 x64 和 ARM64。客户端支持 Linux 和 macOS 的 x64、ARM64，以及 Windows x64。

## 本地构建

使用 go.mod 指定的 Go 版本和 Make。构建不安装系统依赖。

```sh
make check
make build clients
build/ocserv-tuner diagnose --quick
build/ocserv-tuner plan --mode balanced
```

`make build` 默认按本机架构构建 Linux 服务端，也可用 `make build GOARCH=arm64` 交叉编译。末两条在 Linux x64 或 ARM64 运行。

从签名版本首次安装工具时，先从独立可信渠道获取安装脚本和 Ed25519 公钥，再执行 `sudo bash scripts/install.sh vX.Y.Z /path/to/trusted.pem`。脚本自动选择本机架构，仅安装工具。需要受保护调优时，按[恢复手册](docs/recovery.md)部署服务单元。

## 服务端自动调流（实验性）

默认关闭。服务端根据现有流量判断哪些隧道需要限速，不主动测速，也不用填写出口带宽。先在运行 ocserv 的主机上查看判断结果，以下命令不会修改队列：

```sh
sudo ocserv-tuner autotune observe --watch 8s
```

仅在隔离环境试用自动限速。启动 [ocserv-tuner-autotune.service](packaging/systemd/ocserv-tuner-autotune.service) 后，服务就有权修改队列。在 ocserv 的 `connect-script` 中保留原有访问检查，只在允许连接的分支末尾执行 `exec /usr/local/sbin/ocserv-tuner autotune connect`。服务会在新连接建立时尝试安装 CAKE，对未安装 CAKE 的隧道只做观察。

用 `sudo ocserv-tuner autotune status` 查看当前状态。停止服务时，工具会解除自己设置的限速，保留 CAKE 队列。

## 安装或接管 ocserv

在有独立管理通道的主机上操作。使用现有系统 APT 索引和软件源。默认下载 [ocserv-pkg](https://github.com/GentleKingson/ocserv-pkg) 正式包，用同一版本清单校验完整性。发行版包使用 --source apt。不会添加 APT 源。

```sh
sudo ocserv-tuner install --lang zh-CN --advanced
sudo ocserv-tuner install --dry-run --version 1.6.1
sudo ocserv-tuner install --file /srv/ocserv.deb --trust-local --offline --yes
sudo ocserv-tuner install --resume --domain vpn.example.org --cert /etc/vpn/fullchain.pem --key /etc/vpn/key.pem --auth pam --pool 10.77.0.0/24 --dns 10.1.0.53 --routes 10.1.0.0/16 --start --yes
```

以上为不同入口。向导默认快速模式，--advanced 增加端口和 IPv6 提示。无人值守时使用 --non-interactive 或 --json，写入需要 --yes。离线模式需要事先安装依赖，第三方 deb 的维护脚本仍拥有主机权限。证书、域名或 DNS 未齐时保持 CONFIG_PENDING。默认 plain，首账户通过 --account 指定，由 ocpasswd 在终端读取密码。已有账户文件保留。证书认证时，--ca 指定客户端 CA，服务器证书默认使用系统根，可用 --server-ca 指定服务器私有 CA。其他认证方式仍支持 --ca 作为服务器私有 CA。写入后启动或自启失败时，用 install --resume --yes 重复原先授权的 --start 或 --enable。--enable 独立授权开机启动。先用真实客户端验证分流或全隧道目标，--network-verified 仅记录操作者确认。工具不会配置 NAT、转发或防火墙。

已有实例运行 install 只读列出影响范围。安装记录与当前版本匹配时标记 verified，外部重装相同版本仍需人工核实。使用 `install --manage --service ocserv.service --yes` 保存所选配置基线。升级和迁移都需要单独授权。

```sh
sudo ocserv-tuner upgrade --check
sudo ocserv-tuner upgrade --version 1.6.1 --download-only
sudo ocserv-tuner migrate --to ocserv-pkg --dry-run
sudo ocserv-tuner upgrade --allow-restart --yes
```

升级保持原渠道。本地包需重新指定 --file 和 --trust-local。共享包或自定义实例先人工处理。--allow-dependencies 允许预演中额外的依赖升级。工具自身通过 update --check 和 update --yes 验签更新。uninstall --yes 保留 ocserv、账户、配置、已确认调优和历史。仍依赖工具的服务需保留执行组件或先恢复。见[恢复手册](docs/recovery.md)。

## 后续操作

- [调优策略和资源限制](docs/tuning.md)
- [客户端测速及结果比较](docs/benchmark.md)
- [构建、验收和签名](MAINTAINING.md)
