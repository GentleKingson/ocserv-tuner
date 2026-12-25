# 调优计划

在项目根目录运行以下示例。macOS 仅用于回放，Linux x64 可去掉 --replay 采样。

```sh
go run ./cmd/ocserv-tuner plan --mode auto --replay internal/system/testdata/limited.json
go run ./cmd/ocserv-tuner apply --dry-run --bandwidth 500Mbps --upload 100Mbps --rtt 160ms --clients 4 --memory-budget 48MiB --replay internal/system/testdata/limited.json --json
```

plan 和 apply --dry-run 不创建事务。默认 balanced，其他模式有 throughput、latency、stability。auto 优先考虑断流，再考虑排队和吞吐。--clients 仅估算成本。--module 可选 ocserv、transport、resource、queue 或只读 path。--exclude 接受逗号分隔的模块或完整键。重复 --set 指定不同的键。--policy 读取 JSON，例如 `{"mode":"stability","module":"ocserv","set":{"dpd":"30"}}`。JSON 的速率、内存和 RTT 单位分别为 bit/s、字节和纳秒。

查看 decisions 的 before、candidate、target 和 reason。recommend 是待校准的实验建议，只有 operations 列出的显式变更才会执行。未知成本和缺失证据会限制可用操作。当前没有已通过真实隧道校准的自动规则。keepalive、net.ipv4.udp_rmem_min、net.ipv4.tcp_slow_start_after_idle 和 fs.file-max 必须显式选模块，试用后人工确认。

## 资源边界

在隔离测试机使用正常采样窗口。--quick 缺少 CPU 差分会阻止资源型变更。仅当主管理员已确认整台主机及其他服务的影响范围，才可在策略 JSON 中声明 `"dedicated_host":true`。--clients 须包含资源预算覆盖的所有并发。策略中的 bytes_per_unit 按完整参数名给出每个额外单位的峰值字节数，缺测时保留原值。内存压力或 CPU 余量无法判定时也会阻止扩容。

队列试用额外要求 device、queue_peak_bytes、独占设备及可完整解析的 tc 结构。CAKE 还要求 controlled_egress_bps 指定经过验证的稳定出口速率。例如 `"set":{"qdisc":"cake 90000000"}` 表示 90 Mbps。设备由其他工具管理、出口不稳定、存在过滤器或设备身份变化时不要试用。阶段三须校准实际 tc 输出、设备恢复、路径 MTU、NAT 空闲失效和客户端重连。参见[恢复手册](recovery.md)。

## 在 macOS 上预览一项变更

```sh
go run ./cmd/ocserv-tuner plan --replay internal/system/testdata/tuning.json --mode stability --module ocserv --set dpd=30 --lang zh-CN
```

此样本将 dpd 从 90 秒调整到 30 秒，只展示计划。真实 apply 拒绝回放输入。计时器、开机恢复与服务保护须在 Linux 来宾中另行验证。

## 隔离验收

GitHub Actions 的 VPN acceptance 仅手动触发。默认选择 trixie 和最新正式 ocserv-pkg，按需选择五种系统或 all。每个 job 使用一个 x64 QEMU 来宾，OpenConnect 在网络命名空间内运行。结果见 evidence 归档。镜像校验或来宾启动失败按基础设施错误处理。共享 Runner 的速率仅供排查，规则校准须另行核对。参见[测速说明](benchmark.md)。

安装、接管和升级均不会自动执行调优。使用 install --manage 保存的配置副本独立于首次调优的事务基线。
