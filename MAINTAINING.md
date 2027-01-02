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
