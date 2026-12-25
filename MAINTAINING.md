# 构建与发布

make check 执行格式、vet 和测试。另跑 go test -race -timeout 120s ./...。make dist VERSION=v0.1.0 在 dist 生成五份归档和 SHA256SUMS，用临时密钥验证并拒绝损坏的服务端副本。本地示例版本仅用于构建。发布前确认项目许可证、上游许可声明、公钥分发、GitHub 标签保护和 release 环境的审批权限。

## 发布密钥

只在受保护的 release 环境配置 ED25519_PRIVATE_PEM 密钥和 PUBLIC_KEY_DER 变量。后者是 openssl pkey -pubin -in trusted.pem -outform DER | openssl base64 -A 的输出。独立分发固定公钥和安装脚本。无公钥的开发构建拒绝自更新。轮换先用旧密钥签署内置新公钥的过渡版本，在切换前分发验证渠道及旧版本离线升级说明。旧密钥泄露时停止自动升级，重新线下建立信任。

普通 push、PR 和手动运行只有只读权限。仅受保护 vX.Y.Z 标签通过三系统测试后构建签名包。签名只覆盖原始 SHA256SUMS。草稿附件重新下载并验证后才公开。已有版本或残留草稿需要人工核实。不要覆盖已发布资产。

## 隔离验收

在 Actions 的 VPN acceptance 选择发行代号或 all，默认 trixie。仅在一次性 GitHub Linux Runner 上使用 make acceptance DIST=trixie RELEASE=latest。使用独立 qcow2 临时层验证官方包迁移至 1.6.0 再升级至更高目标版本，以及全新安装和网络命名空间内的真实连接。目标发布须提供该系统包。Linux x64 客户端走真实隧道。Windows x64 和 macOS 的原生回环与四客户端交叉构建另由 Build 检查。macOS 两架构与 Windows 的真实 VPN 仍需联调。

阶段三 Debian 13 KVM 验收记录见 [Actions](https://github.com/GentleKingson/ocserv-tuner/actions/runs/51831550313)。Debian 12、Ubuntu 22.04、24.04、26.04 需逐个检查当次归档。网络条件用 ping 检查，CPU 配额下另测 B 路径。单次结果不用于自动启用调优规则。检查 results 中的 status、lifecycle、inputs、package.log、passed 与路由、DNS、boot 摘要。基础设施故障应重建来宾再测。缺少证据不能通过验收。
