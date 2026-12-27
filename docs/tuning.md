# 调优计划

在项目根目录运行以下示例。macOS 仅用于回放，Linux x64 和 ARM64 可去掉 --replay 采样。

```sh
go run ./cmd/ocserv-tuner plan --mode auto --replay internal/system/testdata/limited.json
go run ./cmd/ocserv-tuner apply --dry-run --bandwidth 500Mbps --upload 100Mbps --rtt 160ms --clients 4 --memory-budget 48MiB --replay internal/system/testdata/limited.json --json
```

plan 和 apply --dry-run 不创建事务。默认 balanced，其他模式有 throughput、latency、stability。auto 优先考虑断流，再考虑排队和吞吐。--clients 仅估算成本。--module 可选 ocserv、transport、resource、queue 或只读 path。--exclude 接受逗号分隔的模块或完整键。重复 --set 指定不同的键。--policy 读取 JSON，例如 `{"mode":"stability","module":"ocserv","set":{"dpd":"30"}}`。JSON 的速率、内存和 RTT 单位分别为 bit/s、字节和纳秒。

查看 decisions 的 before、candidate、target 和 reason。recommend 是待校准的实验建议，只有 operations 列出的显式变更才会执行。未知成本和缺失证据会限制可用操作。隧道按流限速需要显式选择和近期配对证据。keepalive、net.ipv4.udp_rmem_min、net.ipv4.tcp_slow_start_after_idle 和 fs.file-max 必须显式选模块，试用后人工确认。

## 资源边界

在隔离测试机使用正常采样窗口。--quick 缺少 CPU 差分会阻止资源型变更。仅当主管理员已确认整台主机及其他服务的影响范围，才可在策略 JSON 中声明 `"dedicated_host":true`。--clients 须包含资源预算覆盖的所有并发。策略中的 bytes_per_unit 按完整参数名给出每个额外单位的峰值字节数，缺测时保留原值。内存压力或 CPU 余量无法判定时也会阻止扩容。

队列试用额外要求 device、queue_peak_bytes、独占设备及可完整解析的 tc 结构。CAKE 还要求 controlled_egress_bps 指定经过验证的稳定出口速率。例如 `"set":{"qdisc":"cake 90000000"}` 表示 90 Mbps。设备由其他工具管理、出口不稳定、存在过滤器或设备身份变化时不要试用。参见[恢复手册](recovery.md)。

## 仅在服务端试用 TLS、BBR 和 TUN 总限速

当服务端到客户端的公网 UDP 持续丢包时，先保留 DTLS 基线，再按账号试用 TLS。TCP 重传可能让同一隧道里的所有流一起等待，因此要同时比较单流、四流下载和负载下的 RTT。不要按云主机标称带宽直接启用限速，也不要全局关闭 DTLS。

1. 先按[恢复手册](recovery.md)准备独立管理入口和启动保护。主配置必须已有唯一的绝对路径 `config-per-user`，示例账号 `lab` 的独立文件中须已有一行 `no-udp = false`。工具不创建账号文件，不修改主配置或共享的默认文件。先预览，再单独试用：

```sh
ocserv-tuner plan --service ocserv.service --module ocserv --vpn-user lab --set no-udp=true
ocserv-tuner apply --service ocserv.service --module ocserv --vpn-user lab --set no-udp=true --temporary --alternate-access --yes --rollback-timeout 300s
```

2. 等该账号正常重连，用 `occtl show users` 核实数据走 TLS。无需改客户端参数。`ocserv-tuner rollback` 恢复文件，已建立的 TLS 会话会继续使用 TLS，下一次登录才重新允许 DTLS。一次只允许一个活动事务。需要保留账号设置时，另行执行非临时事务并人工确认。

3. BBR 需要作用在服务端发往客户端的**外层 TCP**。专用主机可用 `ocserv-tuner plan --module transport --set net.ipv4.tcp_congestion_control=bbr` 预览，注意该设置影响整个网络命名空间，已有监听套接字可能仍用原算法。共享主机应由管理员用策略路由限定客户端地址和 VPN TCP 源端口，在重连前指定 `congctl lock bbr`。工具不自动改路由。`ocserv-tuner status --service ocserv.service --json` 的 `outer_tcp_all_bbr` 检查 `ss` 中该服务端口、systemd cgroup 下可识别的 ocserv-worker 已连接 TCP 套接字。没有可归属的连接时结果为未知。DTLS 也有 TCP 控制连接，此项不能判断数据协议。

4. 确认出口和 TUN 独占、内核支持 `sch_cake`，且 TUN 为无过滤器的默认 `fq_codel 0:`。以下 `policy.json` 以 3 Mbps 出口、16 MiB 队列预算为例。按实际设备名和实测速率修改，所有流**合计**上限为 2.4 Mbps，速率须为 8 的倍数（bit/s）。

```json
{"module":"queue","device":"vpns0","dedicated_host":true,"controlled_egress_bps":3000000,"queue_peak_bytes":16777216,"set":{"qdisc":"cake 2400000"}}
```

```sh
ocserv-tuner plan --policy policy.json
ocserv-tuner apply --policy policy.json --temporary --alternate-access --yes --rollback-timeout 300s
tc -s qdisc show dev vpns0
ocserv-tuner rollback
```

固定参数为 `besteffort flows rtt 100ms`。只试用当前 TUN，不持久化，不随重连重新挂载。核实回滚恢复 `fq_codel 0:`。若负载 RTT 仍高且外层重传多，降低试验速率并复测；若吞吐损失不可接受或延迟没有改善，保留原队列。这里控制的是进入隧道的流量，无法修复公网丢包。

## 根据外层 TCP 积压动态调整 CAKE

当固定限速在高峰期仍有明显延迟、低峰期又浪费带宽时，可在上述 TLS + BBR 会话上设置 `adaptive_floor_bps`。以下 `adaptive.json` 在 3 Mbps 出口上从 1.2 至 3 Mbps 之间调速。下限过低会延长拥塞后的恢复时间，过高则可能无法排空积压。下限只约束整形速率，不保证实际吞吐。

`cake` 后的数值是起始速率和上限，不得超过已核实的稳定出口。下限必须小于上限，二者都须为 8 的倍数。省略下限或设为 0 仍使用固定限速。

```json
{"module":"queue","device":"vpns0","dedicated_host":true,"controlled_egress_bps":3000000,"queue_peak_bytes":16777216,"adaptive_floor_bps":1200000,"set":{"qdisc":"cake 3000000"}}
```

```sh
ocserv-tuner plan --service ocserv.service --policy adaptive.json
ocserv-tuner apply --service ocserv.service --policy adaptive.json --temporary --alternate-access --yes --rollback-timeout 300s
```

工具在前台运行，标准错误记录每次调速。请保持独立管理入口。试验窗口为 10 秒至 15 分钟，预留最后 2 秒开始恢复；中断、采样失败或连接更换也会尝试恢复，异常退出仍由 systemd 定时器保护。只支持实时 `apply --temporary`，不支持 `--compare`、持久化或跨重连。结束后核对 `transaction status` 和 `tc qdisc show dev vpns0`。

每秒读取一次服务端 `ss`，按服务 cgroup、TCP 端口和 `/proc` 中 worker 打开的 TUN 设备匹配连接。需要可见的 BBR 套接字、连接标识及 `bytes_acked` 计数器。检测到 worker 的 UDP 套接字时停止。先独立核实 TLS，不能用 TCP 控制连接推断实际传输协议。

连续两次采样的 `notsent` 都超过 4 KiB 且超过约 200 ms 的确认量时，工具按最近确认速率的 90% 降速，每步降幅限制在约 12.5% 至 50%。积压比上次减少超过四分之一时暂停降速。

积压回落到约 50 ms 或一个报文以内、确认速率达到当前限速的三分之一时，低于上限 75% 的阶段连续两次后上调 25%，接近上限时连续三次后上调 12.5%。空闲时不探速。该策略只观测外层 TCP 发送积压，不能识别所有公网拥塞。

验证转发时，从客户端经 VPN 下载独立源站的数据，并在服务端核对双向转发计数。先后比较默认队列、固定 CAKE 和自适应 CAKE，同时采集负载 RTT 和吞吐。若日志没有调速，结果只说明起始限速的表现；不要把它算作动态调速的收益。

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

GitHub Actions 的 VPN acceptance 仅手动触发。默认用 trixie 和最新正式 ocserv-pkg 验收 amd64 和 arm64，可按[维护手册](../MAINTAINING.md#隔离验收)单选系统和架构。OpenConnect 在 Runner 的网络命名空间内连接同架构 QEMU 来宾。结果见 `evidence-<发行代号>-<架构>` 归档。镜像校验或来宾启动失败按基础设施错误处理。共享 Runner 的速率仅供排查，规则校准须另行核对。参见[测速说明](benchmark.md)。

安装、接管和升级均不会自动执行调优。使用 install --manage 保存的配置副本独立于首次调优的事务基线。
