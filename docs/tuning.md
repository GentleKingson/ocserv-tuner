# 调优计划

在项目根目录运行以下示例。macOS 仅用于回放，Linux x64 可去掉 --replay 采样。

```sh
go run ./cmd/ocserv-tuner plan --mode auto --replay internal/system/testdata/limited.json
go run ./cmd/ocserv-tuner apply --dry-run --bandwidth 500Mbps --upload 100Mbps --rtt 160ms --clients 4 --memory-budget 48MiB --replay internal/system/testdata/limited.json --json
```

plan 和 apply --dry-run 不创建事务。默认 balanced，其他模式有 throughput、latency、stability。auto 优先考虑断流，再考虑排队和吞吐。--clients 仅估算成本。--module 可选 ocserv、transport、resource、queue 或只读 path。--exclude 接受逗号分隔的模块或完整键。重复 --set 指定不同的键。--policy 读取 JSON，例如 `{"mode":"stability","module":"ocserv","set":{"dpd":"30"}}`。JSON 的速率、内存和 RTT 单位分别为 bit/s、字节和纳秒。

查看 decisions 的 before、candidate、target 和 reason。recommend 是待校准的实验建议，只有 operations 列出的显式变更才会执行。未知成本和缺失证据会限制可用操作。隧道按流限速需要显式选择和近期配对证据。keepalive、net.ipv4.udp_rmem_min、net.ipv4.tcp_slow_start_after_idle 和 fs.file-max 必须显式选模块，试用后人工确认。

## 资源边界

在隔离测试机使用正常采样窗口。--quick 缺少 CPU 差分会阻止资源型变更。仅当主管理员已确认整台主机及其他服务的影响范围，才可在策略 JSON 中声明 `"dedicated_host":true`。--clients 须包含资源预算覆盖的所有并发。策略中的 bytes_per_unit 按完整参数名给出每个额外单位的峰值字节数，缺测时保留原值。内存压力或 CPU 余量无法判定时也会阻止扩容。

队列试用额外要求 device、queue_peak_bytes、独占设备及可完整解析的 tc 结构。CAKE 还要求 controlled_egress_bps 指定经过验证的稳定出口速率。例如 `"set":{"qdisc":"cake 90000000"}` 表示 90 Mbps。设备由其他工具管理、出口不稳定、存在过滤器或设备身份变化时不要试用。参见[恢复手册](recovery.md)。

## 在独占 TUN 上自动选择 fq

此策略仅适合由本机发送 TCP 数据的 DTLS 下载。先用[持续测速](benchmark.md)采集 B 路径的服务端基线。核实 OpenConnect 已建立 DTLS，记录服务端报告 ID。确认内核路由经过指定的独占 TUN。转发源的重传发生在另一台机器上，需要单独测量。

以下示例假定该机专用、隧道有四条活跃下载流，已用独立测试验证可用聚合容量为 300 Mbps，且为队列预留了 64 MiB。请按实际测量填写 policy.json。客户端数不能替代活跃流数，也不要拿本轮已退化的吞吐估算容量。

```json
{"dedicated_host":true,"device":"vpns0","controlled_egress_bps":300000000,"active_flows":4,"queue_peak_bytes":67108864}
```

```sh
ocserv-tuner plan --module queue --mode throughput --policy policy.json --set qdisc=fq-auto --baseline "$ID" --json
```

选择当前启动、当前网络命名空间和同一接口生命周期内的服务端配对报告。从配对开始计算，有效期为 5 分钟。报告目录和原始文件应由运行命令的用户独占，默认路径为 `/var/lib/ocserv-tuner/reports`。使用 `--reports` 时提供绝对路径，避免符号链接和其他用户可改写的父目录。最后一轮匹配的下载须未设置测速限速且时长至少 1 秒。重连、流数变化或容量变化后重新采集。

容量取 `--download` 与稳定出口速率中已提供的较小值。空闲 RTT ≥ 50 ms、每流带宽时延积（BDP）≥ 64 KiB 且下载不到容量的 85%，或多流 Jain 公平指数低于 0.85，均可试用无限速 `fq`。已有限速策略、任一端末轮 CPU ≥ 90%、主机资源检查失败时跳过。

常规限速要求末轮和过半匹配轮次（至少两轮）存在压力，且末轮吞吐达到容量的 75%。压力指负载 P50 增量至少达到 15 ms 和空闲 RTT 的 25%，或同轮客户端 UDP 溢出与服务端重传或超时同时出现，且重传率 ≥ 1% 或溢出率 ≥ 0.5%。

高延迟下，外层队列丢包时客户端 UDP 溢出可能仍为零。若末轮 RTT ≥ 100 ms、每流 BDP ≥ 64 KiB、吞吐达到容量的 50%，且出现上述吞吐不足、公平性差或持续压力之一，四种模式都优先检查持续重传。末轮和过半匹配轮次（至少两轮）必须是未限速的 `--sustained` 下载，每轮服务端至少发送 1000 个 TCP 段且重传率 ≥ 0.5%。满足时按可信容量的 94% 均分试用，为 DTLS 封装留出空间。计数覆盖整个网络命名空间，单轮尖峰不会触发这条规则。

| 模式 | 持续压力下的候选 |
|---|---|
| throughput | 无限速 `fq`，优先保留突发吞吐 |
| latency | 容量的 96% 均分给活跃流 |
| stability | 末轮有相关丢包时用 97%，否则无限速 |
| balanced | 通常用 99%，负载增量 ≥ 30 ms 或溢出率 ≥ 1% 时用 98% |

`auto` 先参考诊断，再根据配对结果选择稳定、延迟或吞吐模式。每流速率向下对齐到 8 bit/s；合计不足末轮实测速率的 95% 时改用无限速。由默认队列换到限速 `fq` 时，每流包数上限按 4 倍每流 BDP 除以 MTU 向上取整，限制在 100 至 1024 包，队列总上限保持 10000 包。`maxrate` 限制每条流，无法约束总出口。上述阈值用于选择试验，实际收益看复测。

默认根队列 `fq_codel 0:` 要求 `net.core.default_qdisc` 可读且仍为 `fq_codel`，其余选项符合内核默认值，`quantum` 等于当前 MTU 或初始值 1500。删除试用队列后，工具按当前 MTU 核验内核重建的默认 `quantum`。例如 1500 → 1334 时不会修改接口 MTU。默认句柄 `0:` 的 `fq` 仍跳过。带非零句柄的简单 `fq` 仅接受可恢复的参数。

核对操作后，仅在具备独立管理通道、已安装恢复服务且 TUN 与 PID 1 位于同一网络命名空间的主机上，将上面的 `plan` 换成 `apply`，附加 `--temporary --alternate-access --yes`。重连后需重新采集。临时 TUN 禁止持久化。手动对照可把自动选择与基线参数换成 `--set 'qdisc=fq maxrate 67500000'`，仍需通过设备和资源检查。恢复时先验证身份及当前队列，设备已更换时拒绝写回。

## 在 macOS 上预览一项变更

```sh
go run ./cmd/ocserv-tuner plan --replay internal/system/testdata/tuning.json --mode stability --module ocserv --set dpd=30 --lang zh-CN
```

此样本将 dpd 从 90 秒调整到 30 秒，只展示计划。真实 apply 拒绝回放输入。计时器、开机恢复与服务保护须在 Linux 来宾中另行验证。

## 隔离验收

GitHub Actions 的 VPN acceptance 仅手动触发。默认选择 trixie 和最新正式 ocserv-pkg，按需选择五种系统或 all。每个 job 使用一个 x64 QEMU 来宾，OpenConnect 在网络命名空间内运行。结果见 evidence 归档。镜像校验或来宾启动失败按基础设施错误处理。共享 Runner 的速率仅供排查，规则校准须另行核对。参见[测速说明](benchmark.md)。

安装、接管和升级均不会自动执行调优。使用 install --manage 保存的配置副本独立于首次调优的事务基线。
