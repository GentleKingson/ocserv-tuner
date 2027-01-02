# ocserv-tuner

[English](README.en.md) · [下载最新版](https://github.com/GentleKingson/ocserv-tuner/releases/latest) · [调优选项](docs/tuning.md) · [故障恢复](docs/recovery.md) · [Apache-2.0](LICENSE)

ocserv-tuner 是纯服务端运行的 OpenConnect（ocserv）配置检查与 Linux 网络调优工具。无需客户端参与，也不替代发行版包管理器安装 ocserv，专注于服务端诊断、参数规划、安全事务落盘与自动回滚保护。

## 快速开始

先在已安装 `ocserv` 的 Linux 服务器上运行两条只读命令，检查当前状态并预览调优建议：

```sh
ocserv-tuner diagnose --quick
ocserv-tuner plan --mode balanced
```

传入带宽、RTT 与并发预算即可计算内核 TCP/UDP 缓冲区与 ocserv 参数建议；加上 `--recommended` 可预览将会生成的全部可执行变更，专用主机同时加上 `--dedicated-host` 以放行整机 `sysctl` 调优（只改 `ocserv` 配置无需此项）。应用变更前，请按[恢复手册](docs/recovery.md)部署回滚保护服务，并保留一条不依赖 VPN 的独立 SSH/控制台通道。

```sh
ocserv-tuner plan --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 --dedicated-host --recommended
sudo ocserv-tuner apply --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 --dedicated-host --recommended --alternate-access --yes
```

查看[调优选项](docs/tuning.md)了解各模式与受控参数。

## 安装、更新与卸载工具

服务端支持 Linux x64 和 ARM64（任意 systemd 发行版）。首次安装时，从独立可信渠道取得[安装脚本](scripts/install.sh)和 Ed25519 公钥，将 `vX.Y.Z` 换成版本标签：

```sh
sudo bash scripts/install.sh vX.Y.Z /path/to/trusted.pem
```

脚本按本机架构下载并验签，将二进制安装至 `/usr/local/sbin/ocserv-tuner`。工具自身维护命令：

- 检查更新：`sudo ocserv-tuner update --check`
- 执行更新：`sudo ocserv-tuner update --yes`
- 卸载工具：`sudo ocserv-tuner uninstall --yes`（保留 `ocserv`、账户、配置和已确认的调优；卸载前自动检查 systemd 恢复单元依赖）

## 核心命令

- **状态与诊断**：`status`、`diagnose`（支持 `--quick`、`--watch`、`--module ocserv|host|transport|queue`、`--replay`、`--json`、`--redact`）
- **规划与应用**：`plan`、`apply`（支持 `--mode auto|balanced|throughput|latency|stability`、`--recommended`、`--dedicated-host`、`--set key=value`、`--exclude`、`--policy`、`--dry-run`、`--temporary`）
- **事务与恢复**：`confirm`、`transaction status|extend`、`rollback`、`restore`、`recover`、`snapshot list|create|show|diff`、`history`、`drift`
- **工具维护**：`version`、`update`、`uninstall`

## 从源码构建

安装 Make 和 [go.mod](go.mod) 指定的 Go 版本，在仓库根目录运行：

```sh
make check
make build
```

产物在 `build/ocserv-tuner`。交叉编译 ARM64 服务端用 `make build GOARCH=arm64`。打包和签名见[维护手册](MAINTAINING.md)。
