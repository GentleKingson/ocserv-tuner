# 构建与发布

推送到 `main` 和提交 PR 时，**Build** 只检查程序能否运行：Linux amd64 和 arm64 服务端执行非 root 快速诊断，Linux 双架构、macOS 和 Windows 客户端检查启动提示并在本机回环配对。手动运行 Build 或推送 `v*` 标签时，另跑全量测试、竞态检测、调优预览和跨平台打包。

make check 执行格式、vet 和测试。另跑 go test -race -timeout 120s ./...。make dist VERSION=v0.1.2 在 dist 生成两份 Linux 服务端归档、五份客户端归档和 SHA256SUMS，用临时密钥分别验证 amd64 和 arm64 服务端归档并拒绝损坏的副本。本地示例版本仅用于构建。项目采用 [Apache-2.0](LICENSE)。

## 首次发布配置清单

- [ ] 在 [Rulesets](https://github.com/GentleKingson/ocserv-tuner/settings/rules) 新建 **Tag ruleset**，启用 Active，包含标签模式 `v*`，勾选 Restrict updates 和 Restrict deletions。检查绕过名单，确保发布人仍能创建新标签。参见 [GitHub 标签规则](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-rulesets/creating-rulesets-for-a-repository)。
- [ ] 在 [Environments](https://github.com/GentleKingson/ocserv-tuner/settings/environments) 新建 `release`，选择 Selected branches and tags，仅添加类型为 Tag 的 `v*`。Required reviewers 选择 GentleKingson。若同一人负责推送和审批，保留自审能力。关闭管理员绕过保护的选项。参见 [GitHub 环境配置](https://docs.github.com/en/actions/how-tos/deploy/configure-and-manage-deployments/manage-environments)。
- [ ] 复查上述规则已生效后再生成生产密钥。将 Ed25519 私钥 PEM 仅写入 `release` 的环境 Secret，将公钥 DER 的 Base64 写入同环境变量，名称见下节。单独保存公钥 PEM 和指纹，经独立可信渠道分发公钥与安装脚本。私钥无本地备份时，删除环境或覆盖 Secret 会失去旧密钥的签名能力。

## 每次发布前

- [ ] 对照 [v0.1.2 版本说明](docs/v0.1.2.md) 检查待发布提交、构建和验收记录。确认同名标签、草稿和正式版本均不存在。工作流使用自动生成的说明，仓库中的版本说明需单独链接或引用。
- [ ] 沿用已有的签名密钥。核对标签规则、审批人及环境中的密钥和变量名称，无需重复首次配置。
- [ ] 获得正式发布确认后再推送版本标签。批准 `release` 前复核标签指向的提交和工作流内容。审批通过后，工作流会签名、上传、回读校验并自动公开版本。

## 发布密钥

只在受保护的 release 环境配置 ED25519_PRIVATE_PEM 密钥和 PUBLIC_KEY_DER 变量。后者是 openssl pkey -pubin -in trusted.pem -outform DER | openssl base64 -A 的输出。独立分发固定公钥和安装脚本。无公钥的开发构建拒绝自更新。轮换先用旧密钥签署内置新公钥的过渡版本，在切换前分发验证渠道及旧版本离线升级说明。旧密钥泄露时停止自动升级，重新线下建立信任。

普通 push、PR 和手动运行只有只读权限。仅受保护 vX.Y.Z 标签通过三系统测试后构建签名包。签名只覆盖原始 SHA256SUMS。草稿附件重新下载并验证后才公开。已有版本或残留草稿需要人工核实。不要覆盖已发布资产。

## 隔离验收

在 Actions 手动运行 **Acceptance**。它只读仓库，不参与发布。`architecture` 可选 `amd64`、`arm64` 或 `all`。`suite` 默认 `all`，双架构共 12 个任务：

- `vpn`：每种架构在原生 Linux Runner 的网络命名空间内启动 ocserv 和 OpenConnect，验证错误密码、TCP、DTLS 数据包、DNS、NAT、并发、重连及直连和隧道测速。共享 Runner 的速率不用于校准调优规则。
- `packages`：每种架构分别验证 Debian 12/13 和 Ubuntu 22.04/24.04/26.04。Docker 只提供官方根文件系统，systemd-nspawn 分别从干净副本验证全新安装、接管、启停、卸载工具保留服务和配置，以及从发行版包迁移到 ocserv-pkg 1.6.0 再升级到 1.6.1。也可单选 `bookworm`、`trixie`、`jammy`、`noble` 或 `resolute`。

只跑 ARM64 五组软件包验收时选 `architecture=arm64`、`suite=packages`。容器共享 Runner 内核，各发行版不重复跑 VPN。独立内核、整机重启恢复和非 Linux 客户端实测请按[恢复手册](docs/recovery.md)和[测速说明](docs/benchmark.md)另行验证。脚本来源见 [NOTICE](tests/acceptance/NOTICE)。
