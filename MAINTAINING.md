# 构建与发布

make check 执行格式、vet 和测试。另跑 go test -race -timeout 120s ./...。make dist VERSION=v0.1.2 在 dist 生成两份 Linux 服务端归档、五份客户端归档和 SHA256SUMS，用临时密钥分别验证 amd64 和 arm64 服务端归档并拒绝损坏的副本。本地示例版本仅用于构建。项目采用 [Apache-2.0](LICENSE)，验收代码保留[上游声明](tests/acceptance/NOTICE)和[上游许可证](tests/acceptance/LICENSE.ocserv-pkg)。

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

在 Actions 手动运行 **VPN acceptance**。默认用 trixie 验收 amd64 和 arm64。单测 ARM64 时选 `architecture=arm64`；再选 `distribution=all` 可覆盖五个发行版。两项都选 `all` 时共运行 10 个任务，分别归档为 `evidence-<发行代号>-<架构>`。

仅在一次性 GitHub 托管 Linux Runner 上运行 `make acceptance DIST=trixie RELEASE=latest`。客户端在原生架构的网络命名空间内运行，服务端使用同架构的 QEMU 来宾，优先使用 KVM，不可用时使用 TCG。两个独立的 qcow2 临时层分别验证发行版包迁移至 1.6.0 再升级至目标版本，以及全新安装后的真实 VPN 连接。目标版本须高于 1.6.0 且提供对应发行版和架构的包。macOS 和 Windows 的真实 VPN 仍需联调。

首版代码提交 `a1dac7a` 的[五发行版 KVM 复验](https://github.com/GentleKingson/ocserv-tuner/actions/runs/51877783936)使用 ocserv-pkg 1.6.1。每次验收均需逐个检查当次归档。网络条件用 ping 检查，CPU 配额下另测 B 路径。单次结果不用于自动启用调优规则。检查 results 中的 status、lifecycle、inputs、package.log、passed 与路由、DNS、boot 摘要。基础设施故障应重建来宾再测。缺少证据不能通过验收。
