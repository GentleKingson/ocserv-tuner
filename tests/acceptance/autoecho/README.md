# autoecho（仅 Linux 隔离诊断）

需要 `CAP_NET_RAW`。在测试客户端网络命名空间内运行
`autoecho COUNT INTERVAL_MS PHASE_MS [IPv4] >rtt 2>timing`，默认目标
`198.51.100.2`。本地检查：`go test ./tests/acceptance/autoecho`；有权限时加
`AUTOECHO_LOOPBACK=1` 和 `-count=1`，只测 `127.0.0.1`。

stdout 保留 `seq sent_unix_us rtt_us rtt_ns`，最后一列 `-1` 表示无回包或超过
5 秒（微秒列按旧约定为 0）。RTT 是写入前到读回后的 Go 单调时钟差；stderr
按序号附带表头，`send_late_ns` 是相对固定发送计划的单调时钟偏差。
其余时间戳与四段差值均为本机 CLOCK_REALTIME 纳秒：写前 → TX_SCHED →
TX_SOFTWARE → RX_SOFTWARE → 读回。最后一段含内核处理和用户态调度，
中间的 TX→RX 也不是纯链路延迟。缺测或负差标 `NA`；设备可能不提供全部事件，
实时时钟跳变也会影响这些差值。不要跨虚机减时间戳或用分段和替代 RTT。
