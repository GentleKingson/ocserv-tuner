# ocserv-tuner

[English](README.en.md) · [最新版本](https://github.com/GentleKingson/ocserv-tuner/releases/latest) · [调优指南](docs/tuning.md) · [事务与恢复](docs/recovery.md) · [构建与发布](MAINTAINING.md)

`ocserv-tuner` 是运行在 Linux 服务端上的 `ocserv` 诊断与网络调优工具。它不需要客户端配合，也不接管系统包管理器对 `ocserv` 的安装与升级，只做三件事：读取当前主机与 `ocserv` 状态、按预算算出安全的参数方案、通过带自动回滚的事务把改动安全落地。

## 为什么用它

手工改 `/etc/ocserv/ocserv.conf` 和 `sysctl` 很容易遇到两个麻烦：一是拍脑袋调大缓冲区导致小内存 VPS OOM，二是改错配置后把远程连接踢断。

`ocserv-tuner` 在写入前先按内存余量和并发数核算峰值开销，用 `ocserv --test-config` 校验语法，并通过 systemd 独立计时器保护每一次改动。如果在确认窗口内没有手动确认，系统会自动回退到修改前的状态。

## 快速上手

### 1. 一键安装

在运行 `ocserv` 的 Linux 主机上执行以下命令，默认安装最新正式版。支持 `amd64` 和 `arm64`，需要 systemd、Bash、curl、系统 CA 证书和 OpenSSL 3：

```sh
curl -fsSL https://raw.githubusercontent.com/GentleKingson/ocserv-tuner/main/install.sh | sudo bash
```

[安装脚本](install.sh) 自动识别架构，验证 Ed25519 签名、SHA-256 和版本后，将程序安装到 `/usr/local/sbin/ocserv-tuner`。脚本会启用开机恢复和队列恢复，并为 `ocserv.service` 添加启动检查，不改 `ocserv.conf`，也不重启 VPN。

指定版本时，将命令末尾换成 `sudo bash -s -- --version 0.2.1`。重跑同一版本可补齐恢复保护，升级请用 `sudo ocserv-tuner update --yes`。

如果不想直接执行 `main` 分支的远程脚本，可从独立可信渠道取得脚本和公钥，在本地运行 `sudo bash install.sh v0.2.1 /path/to/trusted.pem`。

### 2. 先做只读检查

以下命令不会修改任何文件或内核参数，随时可以直接跑：

```sh
ocserv-tuner status
ocserv-tuner diagnose --quick
```

如果需要完整的 CPU、TCP 重传和软中断统计，去掉 `--quick` 即可，工具会默认采样 20 秒。

### 3. 预览调优计划

告诉工具这台机器的带宽、大致 RTT 和预计并发连接数，它会列出每项参数的当前值、建议值、状态和内存开销：

```sh
ocserv-tuner plan --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20
```

默认 `plan` 只给建议，不会生成可执行操作列表。确认建议符合预期后，按需加上两个开关预览最终要落地的改动：

- `--recommended`：把通过资源预算校验的建议项纳入执行清单。
- `--dedicated-host`：允许修改整机级 `sysctl`（如果这台机器还跑着其他业务、只想改 `ocserv` 自身配置，去掉它即可）。

```sh
ocserv-tuner plan --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 --dedicated-host --recommended
```

### 4. 应用并确认

> [!WARNING]
> 执行正式 `apply` 前，请保留一条不经过 VPN 的独立 SSH 或控制台通道。如果使用自定义服务名或多个实例，请先按[事务与恢复](docs/recovery.md#准备恢复保护)为目标实例配置启动检查。

```sh
sudo ocserv-tuner apply --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 \
  --dedicated-host --recommended --alternate-access --yes
```

`apply` 会先热重载配置并启动 120 秒倒计时（退出码 `16` 表示等待确认）。验证 VPN 正常后执行确认，改动才会写入 `/etc/sysctl.d/90-ocserv-tuner.conf` 并留存基线快照：

```sh
sudo ocserv-tuner transaction status --json
sudo ocserv-tuner confirm <事务ID>
```

如果不满意或想撤销，直接运行 `sudo ocserv-tuner rollback`；哪怕断网失联，倒计时结束也会自动回滚。

> [!TIP]
> 只是想先试试效果、不打算持久化，给 `apply` 加上 `--temporary`。临时试用无法 `confirm`，到期或手动 `rollback` 后会自动恢复原值。

## 命令速查

| 分类 | 常用命令 | 说明 |
| --- | --- | --- |
| 检查诊断 | `status`、`diagnose` | 查看实例、连接、内核与接口状态；支持 `--quick`、`--watch`、`--module`、`--check dtls`、`--format`、`--redact` |
| 规划应用 | `plan`、`apply` | 计算或执行调优；支持 `--mode`、`--recommended`、`--dedicated-host`、`--set`、`--exclude`、`--policy`、`--dry-run`、`--temporary` |
| 事务恢复 | `confirm`、`rollback`、`restore`、`recover`、`transaction`、`snapshot`、`history`、`drift` | 确认、延期、回滚、基线还原、快照比对与漂移检查；支持前置或尾部 `--json` |
| 工具维护 | `version`、`update`、`uninstall` | 查看版本、验签自更新或卸载工具（卸载默认保留 `ocserv`、用户与已确认配置） |

## 延伸阅读

- [调优指南](docs/tuning.md)：5 种模式的区别、受控参数清单、预算规则与按账号试用 `no-udp` + BBR。
- [事务与恢复](docs/recovery.md)：systemd 恢复单元配置、事务状态机、异常排障与退出码说明。
- [受管事务](docs/managed.md)：v0.3.0 候选接口，按审批指纹应用、用原请求 UUID 核实状态、恢复和读取脱敏回执。安装不会授予远程写权限。
- [构建与发布](MAINTAINING.md)：从源码编译、本地检查、打包签名与发布流程。

## 从源码构建

安装 Make 与 [go.mod](go.mod) 中指定的 Go 版本：

```sh
make check
make build
```

编译产物位于 `build/ocserv-tuner`。交叉编译 ARM64 服务端可执行 `make build GOARCH=arm64`。本仓库采用 [Apache-2.0](LICENSE) 协议。
