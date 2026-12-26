# 跨平台 VPN 测速

服务端仅支持 Linux x64。运行 make clients 构建 Linux x64、Windows x64、macOS x64 和 ARM64 客户端。先用 OpenConnect 连接 VPN。测速工具不接收 VPN 登录密码，也不会改路由或 DNS。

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

服务端的 `--interface vpns0` 指向本次客户端使用的 TUN。准备[按流限速](tuning.md)时，请保留原始服务端报告及 ID。

## 逐轮诊断

Linux 服务端保存的 `Samples[].Client` 和 `Samples[].Server` 分别记录该组传输两端的计数增量。顶层 `Server` 仍覆盖整个会话。CPU 是主机忙碌时间占比。网络指标取自各端的网络命名空间，包含同一时段的其他业务。计数缺失、重置或旧端无法确认收齐时，相关字段可能为空或省略。

同一轮下载中，客户端 `UDPOverflows` 增长且服务端 `Retrans` 或 `Timeouts` 增长，报告就会标出接收溢出与重传或超时同时发生。只有 TCP 发送端在 VPN 服务器本机时，才能用该机的计数解释下载。转发流量还需在真实发送端采样。

## 对比和报告

比较 B 路径时，两次连接都要核实并传入 --outer。协议未知，或延迟模式缺少足够的 P95 样本时，结果为 Inconclusive。

benchmark history、benchmark show ID、benchmark compare ID1 ID2 和 benchmark export ID 默认使用 /var/lib/ocserv-tuner/reports，可在 ID 前用 --reports 指定目录。只分享 export 的摘要，原始报告包含路径信息。

benchmark --compare 同时需要 --bind、--credential-file、明确的调优参数、--alternate-access 和 --yes。两次配对使用不同凭据和动态端口，各占总载荷一半。复测按预设时限执行，结束或中断均恢复。apply --compare 默认保留人工确认，附加 --temporary 时也会恢复。仅在有独立管理通道且安装了恢复单元的隔离来宾试用。

使用 `benchmark --compare` 和 `--module queue --set qdisc=fq-auto --policy policy.json` 时，先测基线，再按该会话的下载证据决定是否启动事务。省略 `--baseline`。未触发时返回 `Skipped` 和原因，只需一次配对。通过 `apply --compare` 试用 TUN 时必须加 `--temporary`。

真实 macOS 和 Windows 验收应核对连接前后的网卡、分流路由、DNS、协议和重连。Windows 凭据文件须用本机 ACL 限制读取。原生回环和交叉编译不能替代真实 VPN 测试。

升级或迁移后重新检查进程版本、连接协议和路径，再建立新基线。
