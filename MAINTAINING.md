# 构建与发布

这份文档面向项目维护者，说明本地检查、跨架构打包、CI 门禁和发布流程。

## 本地检查与构建

需要 Make 与 [go.mod](go.mod) 中指定的 Go 版本：

```sh
# 格式检查、go vet 与单元测试
make check

# 竞态检测
go test -race -timeout 120s ./...

# 安装回归测试（Linux，需要 sudo -n 和 unshare 私有挂载权限）
timeout 60s bash tests/install.sh

# 编译当前架构二进制到 build/ocserv-tuner
make build

# 交叉编译 Linux ARM64 服务端
make build GOARCH=arm64
```

本地生成两份 Linux 服务端发行包（`amd64` 和 `arm64`，包含二进制、`SCHEMA` 与 3 个 systemd 单元）并用临时 Ed25519 密钥做验签与篡改自检：

```sh
make dist VERSION=v0.2.1
```

产物输出在 `dist/` 目录，包括两个 `.tar.gz` 归档和 `SHA256SUMS`。

## v0.3.0 受管事务故障验收

先跑定向回归，再用当前原生架构的候选二进制实连。以下实连命令仅用于具备 `/dev/net/tun`、私有挂载和网络命名空间的隔离 Linux Runner，依赖见 [Acceptance](.github/workflows/acceptance.yml)。不要单独运行 `managed.sh`。

```sh
go test -race -count=1 -timeout 120s -run 'Approval|Managed|SysctlBootRecovery|Replay' ./internal/tuning ./internal/transaction ./internal/cli
make build VERSION=v0.3.0
sudo -n timeout 180 unshare -mnpf --kill-child --mount-proc bash tests/acceptance/vpn.sh "$(readlink /proc/self/ns/net)"
make dist VERSION=v0.3.0
```

- `TestManagedCrash` 在首次落盘、准备中、计时器已建立但代次未写、首次资源写入、等待确认和已提交但回执发布失败处结束子进程。按原 UUID 对照事务数量、资源、快照保护与回执，再推进历史清理时间。`TestManagedUnarmedEvidence` 验证活跃锁和矛盾日志阻止清理。
- `TestManagedUncertainTimer` 在第 2、3、4 代 `state.json` 替换后连续两次注入目录 `fsync` 错误，验证保留下来的定时器可恢复原值。`TestManagedTerminalCrash` 在提交或回滚终态同步到盘后立即退出，重开事务库分别验证启动补发、超时和人工恢复能补齐历史、解除保护，裁剪后不再生成历史。
- `TestManagedControlDrift` 验证 PID 变更与复用、服务失效、切换配置和重载前换进程。`TestManagedBootDefinition` 分别更改目标键的启动值、来源、存在性和无关键，核对审批、运行值及落盘内容。
- `TestManagedLocalRecovery` 和 `TestManagedTransportLocalRecovery` 覆盖服务换进程后的本机恢复，验证停服证据不足、配置冲突或检查失败时不能放行，健康检查失败时不能结束事务。`managed.sh` 在同次启动中停止替换实例、检查启动保护、恢复原配置服务，再核对最终回执和 DTLS 重连。
- `TestSysctlBootRecovery` 和 `TestManagedTransportRecovery` 用临时文件和不同启动 ID 模拟重启，核对运行值、共享配置文件、仅有 `prepared` 的写入、冲突、残缺日志及人工修复后的回执。`TestManagedReload` 覆盖手动和到期撤销、错套接字、重载失败、启动恢复和旧日志。
- `vpn.sh` 调用 [managed.sh](tests/acceptance/managed.sh)，用真实 ocserv、occtl 和 OpenConnect 核对审批后动作变空零写入、试用与撤销、DTLS/TCP 重连、原 UUID 去重、非 root 回执读取和补发。第二次试用中重启 ocserv 并换用另一份配置，核对旧事务拒绝提交、原文件恢复且新进程未被重载。命名空间的 PID 1 是 Bash，服务管理器与计时器注册由脚本模拟。

正式放行前，在原生 amd64、arm64 上分别实连，并用候选包与 Pilot 联调。必须逐项核对计时前中断、命令响应丢失超过 60 秒、整机试用中真实重启、等待确认时撤权、换世代及清理超过 90 天历史这五类故障。对照资源、事务日志、回执和中心互斥，验证真实 systemd 到期恢复。交叉编译和单仓回放不能替代这些检查；未通过时保持只读。接口见[受管事务](docs/managed.md)。

## GitHub Actions 流水线

- **Build**（[.github/workflows/build.yml](.github/workflows/build.yml)）：推送 `main` 或提 PR 时，在原生 Linux `amd64` 和 `arm64` Runner 上编译并跑非 root 快速诊断冒烟测试；手动触发或推送 `v*` 标签时，额外执行 `make check`、`go test -race`、离线回放对比和 `make dist`。
- **Acceptance**（[.github/workflows/acceptance.yml](.github/workflows/acceptance.yml)）：手动触发，可选 `amd64`、`arm64` 或 `all`。在隔离网络命名空间中启动真实 `ocserv` 与 OpenConnect 客户端，端到端验证 TCP/DTLS/DNS/NAT、并发重连以及 `diagnose` / `plan`。

## 首次配置发布环境

在正式打标签发布前，仓库需要在 GitHub 上完成一次性的签名和保护配置：

- [ ] 在 **Settings → Rules → Rulesets** 新建 Tag ruleset（状态 Active），匹配 `v*`，勾选 Restrict updates 和 Restrict deletions。
- [ ] 在 **Settings → Environments** 新建 `release` 环境，仅允许 `v*` 标签部署，按需配置 Required reviewers 并关闭管理员绕过。
- [ ] 生成生产用 Ed25519 密钥对：私钥 PEM 存入 `release` 环境的 `ED25519_PRIVATE_PEM` Secret，公钥 DER 的 Base64 存入同环境的 `PUBLIC_KEY_DER` Variable。将对应的公钥 PEM 固定在根目录 [install.sh](install.sh) 中，发布工作流会核对两者。另通过独立可信渠道分发脚本和公钥，供本地验签安装使用。

## 发布新版本

1. 确认目标版本标签（例如 `v0.2.1`）以及同名 GitHub Release / Draft 均不存在。
2. 确认 `release` 环境中的 `ED25519_PRIVATE_PEM` 与 `PUBLIC_KEY_DER` 保持不变。
3. 在 `main` 上推送带注释标签并等待 **Build** 工作流运行：

```sh
git tag -a v0.2.1 -m "ocserv-tuner v0.2.1"
git push origin v0.2.1
```

如果 `release` 环境配置了审批人，在 Actions 页面批准后，工作流会自动构建、签名 `SHA256SUMS.sig`、创建草稿 Release、回读验签全部 4 个产物后再公开正式版本。

项目采用 [Apache-2.0](LICENSE) 协议。
