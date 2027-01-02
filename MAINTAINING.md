# 构建与发布

推送到 `main` 和提交 PR 时，**Build** 在 Linux `amd64` 和 `arm64` 上编译 `ocserv-tuner` 并执行非 root 快速诊断检查。手动运行 Build 或推送 `v*` 标签时，另跑全量测试、竞态检测、调优预览和服务端打包验证。

`make check` 执行格式、`go vet` 和测试。另跑 `go test -race -timeout 120s ./...`。`make dist VERSION=v0.1.2` 在 `dist/` 生成两份 Linux 服务端归档（`amd64`、`arm64`，内置二进制、`SCHEMA` 和 3 个 systemd 单元）和 `SHA256SUMS`，并用临时 Ed25519 密钥验证两份归档且拒绝篡改副本。项目采用 [Apache-2.0](LICENSE)。

## 首次发布配置清单

- [ ] 在 GitHub **Rulesets** 新建 Tag ruleset，启用 Active，匹配 `v*`，勾选 Restrict updates 和 Restrict deletions。
- [ ] 在 GitHub **Environments** 新建 `release`，仅允许 Tag `v*`，配置 Required reviewers，关闭管理员绕过选项。
- [ ] 复查上述规则生效后生成 Ed25519 生产密钥：私钥 PEM 写入 `release` 环境的 `ED25519_PRIVATE_PEM` Secret，公钥 DER 的 Base64 写入同环境的 `PUBLIC_KEY_DER` Variable。独立保存并分发公钥 PEM 与 `scripts/install.sh`。

## 每次发布前

- [ ] 确认待发布版本标签、草稿和正式版本均不存在。
- [ ] 确认 `ED25519_PRIVATE_PEM` 与 `PUBLIC_KEY_DER` 保持不变。
- [ ] 推送版本标签并在 `release` 环境审批；工作流自动打包、签名、创建草稿、回读校验后公开版本。

## 隔离验收

在 Actions 手动运行 **Acceptance**（只读仓库，不参与发布），`architecture` 可选 `amd64`、`arm64` 或 `all`。工作流在原生 Linux Runner 的隔离网络命名空间内启动真实 `ocserv` 与 OpenConnect，验证 TCP/DTLS/DNS/NAT/并发重连，以及 `ocserv-tuner diagnose` 和 `plan` 的端到端运行结果。独立内核与整机重启恢复请按[恢复手册](docs/recovery.md)在隔离虚拟机中另行验证。
