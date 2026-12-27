# 跨平台 VPN 测速

服务端支持 Linux x64 和 ARM64。运行 `make clients` 构建 Linux 和 macOS 的 x64、ARM64 客户端，以及 Windows x64 客户端。Linux ARM64 客户端位于 `build/ocserv-tuner-client-linux-arm64`。先用 OpenConnect 连接 VPN。测速工具不接收 VPN 登录密码，也不会改路由或 DNS。

## 在受控网络测试

```sh
ocserv-tuner benchmark serve --bind 10.78.0.1 --credential-file /run/tuner-pair --yes
```

服务端向标准错误显示监听地址和动态端口。通过独立可信通道将临时文件复制给客户端，限制为当前用户可读。将示例端口替换为实际端口，指定到目标的真实 VPN 接口。

```sh
ocserv-tuner-client connect 10.78.0.1:43210 --credential-file ./pair --interface tun0 --yes
```

凭据五分钟内一次兑换。客户端副本用完立即删除。默认 Quick 5 MiB，Standard 256 MiB，Full 1 GiB，Stability 64 KiB（空闲后测试恢复时延和小流量传输）。服务端 --preset 使用小写，客户端 --max-bytes 默认 5242880。更大额度须在客户端显式提高。限额是测试载荷，不含握手和隧道开销。--rate 为 bit/s，Full 使用该上限测试 UDP Echo。--outer TLS 或 DTLS 用于记录已由 OpenConnect 核对的协议，默认为 unknown。

默认 B 走隧道。A 公网直连要求服务端 --path A --direct，客户端也须 --direct。C 和 D 分别在 VPN 端与服务器对同一个受控目标运行 benchmark --target IP:PORT --yes，C 另加 --path C --interface tun0。无目标时仅被动观测。diagnose --deep 要求指定目标并用 --yes 同意。Quick 按剩余时间缩短采样，报告记录实际次数。Full 深度诊断在 Linux 上会额外发送小包 ICMP 和两次大包 DF 探测，指定速率时跳过无法限速的探测。iperf3 仅用于已隔离端点，通过 --engine iperf3 --direction download 或 upload 选择。

## 分开测短传与持续吞吐

默认原生测试按字节预算分配每轮载荷，等所有流完成。报告将不足 1 秒的 TCP 样本标为 `Short`，保留速度和耗时。单条流重传就可能拖慢整轮，比较长时间下载时请另跑持续模式。跨模式比较返回 `Inconclusive`。

两端使用支持持续模式的版本。下面是一次四流下载，双方分别授权最多 1280 MiB 测试载荷。实际用量随速度变化，需留出握手、预热、收尾和回执时间。按实际地址替换示例地址和端口。

```sh
ocserv-tuner benchmark serve --bind 10.78.0.1 --credential-file /run/tuner-pair --yes --interface vpns0 --preset standard --direction download --flows 4 --rounds 1 --sustained --duration 30s --bytes 1342177280
ocserv-tuner-client connect 10.78.0.1:43210 --interface tun0 --credential-file ./pair --outer DTLS --max-bytes 1342177280 --samples 20 --yes
```

`--sustained` 每轮只测指定的 TCP 方向和并发数。单流与四流分别运行。接收端用同一计时起点预热 1 秒，之后 4 秒累计各流读取的字节。双向传输由双方各自的接收时钟计量。每次读取按返回时刻归入窗口。报告中的 `WindowBytes` 用于计算吞吐，`Bytes` 包含预热和尾部，`Round.Bytes` 是授权上限。各流均分预算，某条流提前耗尽预算或在整个计量窗口内没有收到字节，会使这一轮失败。可在双方同意后提高预算或减少轮数。持续模式不发送 UDP 探测，不适用于 Stability。

持续下载单独记录 `StartupBytes`，即所有流完成 TCP/TLS 握手、客户端统一发出开始信号后第一秒读取的载荷。它包含等待首批数据的往返时间，排除握手和收尾。报告的 `First second (Mbps)` 显示首秒速率；零表示首秒没收到数据，未知表示未测。首秒慢还可能受丢包和调度影响，不能单凭这个数推断初始拥塞窗口。

服务端的 `--interface vpns0` 指向本次客户端使用的 TUN。准备[按流限速](tuning.md)时，请保留原始服务端报告及 ID。

高 RTT 下，TCP/TLS 建连、配对响应和单次控制回显各最多等待 12 秒，持续模式在计量结束后最多再等 12 秒收尾，UDP 验证和每级回显收集最多等待 3 秒。配对后的所有等待都受总时限约束，收尾不会延长计量窗口或增加授权字节。若链路较慢，请减少测试量或在服务端明确增加总时限。

## 逐轮诊断

Linux 服务端保存的 `Samples[].Client` 和 `Samples[].Server` 分别记录该组传输两端的计数增量。顶层 `Server` 仍覆盖整个会话。CPU 是主机忙碌时间占比。网络指标取自各端的网络命名空间，包含同一时段的其他业务。计数缺失、重置或旧端无法确认收齐时，相关字段可能为空或省略。

同一轮下载中，客户端 `UDPOverflows` 增长且服务端 `Retrans` 或 `Timeouts` 增长，报告就会标出接收溢出与重传或超时同时发生。只有 TCP 发送端在 VPN 服务器本机时，才能用该机的计数解释下载。转发流量还需在真实发送端采样。

下载重传率为服务端 `Retrans / TCPOut`，接收溢出率为客户端 `UDPOverflows / (UDPIn + UDPOverflows)`。分母为零或计数缺失时对应比率未知，不按零计算。多流 TCP 的 `Fairness` 是各流有效速率的 Jain 指数，越接近 1 越均匀。短传按各流实际完成时间计算，持续模式只看计量窗口；双向分别计算取较低值，单流、未知或旧版报告不提供该值。

## 对比和报告

比较 B 路径时，两次连接都要核实并传入 --outer。协议未知，或延迟模式缺少足够的 P95 样本时，结果为 Inconclusive。

建议前后各测至少 3 轮。按方向、流数和轮号配对，单流与多流分别判断。每项变化按其阈值折算，至少 3 对有效数据、过半同向达到阈值且变化中位数的绝对值超过两倍中位绝对偏差，才认定收益或代价。单轮明显变化不足以判定改善或回退。顶层吞吐变化仅是总览；没有原始轮次的旧摘要沿用汇总比较。

- `throughput` 看 TCP 吞吐（5%）；`latency` 看 P95（10%）、抖动（15%，两者至少 1 ms）和负载额外时延（负载与空闲 P50 之差，10% 且至少 5 ms）。空闲需采样至少 20 次；负载需 20 次，固定 4 秒的持续窗口仅计算中位数时接受至少 5 次。
- `stability` 看恢复时延（10% 且至少 5 ms）、丢包率、下载重传率和接收溢出率（各 0.2 个百分点）。`balanced` 综合以上指标和多流公平性（0.05）。
- 主要指标改善时，若另一组或其他指标明显变差，或 CPU 占用增加至少 5 个百分点，判为 `Trade-off`，不以总吞吐抵消代价。持续下载首秒接收量下降至少 15% 且至少 32 KiB 时，按上述配对规则判断代价；仅首秒变快不会判为持续吞吐改善。

benchmark history、benchmark show ID、benchmark compare ID1 ID2 和 benchmark export ID 默认使用 /var/lib/ocserv-tuner/reports，可在 ID 前用 --reports 指定目录。只分享 export 的摘要，原始报告包含路径信息。

benchmark --compare 同时需要 --bind、--credential-file、明确的调优参数、--alternate-access 和 --yes。两次配对使用不同凭据和动态端口，各占总载荷一半。复测保护计时器额外预留 30 秒给配对和检查，测速时限不变。临时试用结束或中断均恢复。`apply --compare` 仅在结果为 `Improved` 且未指定 `--temporary` 时等待人工确认，其余结果自动恢复。仅在有独立管理通道且安装了恢复单元的隔离来宾试用。

使用 `benchmark --compare` 和 `--module queue --set qdisc=fq-auto --policy policy.json` 时，先测基线，再按该会话的下载证据决定是否启动事务。省略 `--baseline`。未触发时返回 `Skipped` 和原因，只需一次配对。通过 `apply --compare` 试用 TUN 时必须加 `--temporary`。

真实 macOS 和 Windows 验收应核对连接前后的网卡、分流路由、DNS、协议和重连。Windows 凭据文件须用本机 ACL 限制读取。原生回环和交叉编译不能替代真实 VPN 测试。

升级或迁移后重新检查进程版本、连接协议和路径，再建立新基线。
