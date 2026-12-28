# autostats：比较开启和关闭调流时的表现

在仓库根目录运行。工具只读取接收端记录，不发送流量。

```sh
go run ./tests/acceptance/autostats < tests/acceptance/autostats/example.json
go test -timeout 120s ./tests/acceptance/autostats
```

输入是一个不超过 8 MiB 的 JSON 对象，字段见[示例](example.json)。每组 `id` 唯一。`off` 和 `on` 分别表示关闭和开启，与执行顺序无关。业务、负载或时间窗口不一致时填 `comparable: false`，该组不参与汇总。

| 字段 | 含义 |
| --- | --- |
| `interval_ms`、`timeout_ms`、`window_ms` | 采样间隔、超时、预定窗口，单位为毫秒 |
| `received_bytes`、`duration_ms` | 应用实际收到的字节数和测量时长 |
| `idle_ms`、`loaded_ms` | 按发送顺序记录的空载和负载 RTT，单位为毫秒。超时填 `null`，没有样本填 `[]` |

## 快速对照

需要自备可执行的 `driver`。每次调用 `driver off 120` 或 `driver on 120` 时，驱动在独立的 Linux 网络命名空间内启动 ocserv 和客户端，运行 120 秒，保存测量记录并清理资源。仅 `on` 启动调流服务。两次使用相同的负载、网络参数和回显偏移。

```bash
export ECHO_PHASE_MS=$((RANDOM % 200))
bash tests/acceptance/autotune-pairs.sh quick 1 120 ./driver &&
    printf '1 %s\n' "$ECHO_PHASE_MS" >quick/phases
```

`quick/order` 记录随机顺序，`.log` 和 `.err` 分别保存标准输出和错误。`--blocks` 还会运行 `observe`（只观察）和 `prepare`（只预装 CAKE）。每次冷启动前检查上轮队列是否已恢复。

每端采集至少 100 个空载回显。负载期间每 200 ms 发送一次，超时 5 秒。用同一宿主时钟，从首次验证成功的 `AppliedAt` 之后第一个完整业务秒开始取连续 60 秒。关闭组取相同业务秒号。按各自的[回显发送时间](../autoecho/README.md)选样，含起点、不含终点。120 秒全程另算，不足 60 秒时不要改用末尾 60 秒。

需要评分时，在主端配对中加入 `"quick":{"state":"verified","controlled_queue":true,"safe":true}`。根据服务端记录填写，不能只看 RTT：

- `state`：未试调 `no_trial`、未验证 `unverified`、时间不足 `short`、缺记录 `missing`、异常撤销 `withdrawn`、已验证 `verified`。
- `controlled_queue`：是否持续存在服务端可控的积压。`safe`：是否通过设备丢包、误限、策略、主动探测和恢复检查。未知填 `null`。

## 读结果

`retention` 是开启与关闭的接收吞吐之比。`all_p95_ms` 将超时排在所有成功值之后；P95 落在超时区时返回 `null`，状态为 `timeout`。`all_delta_ms` 是负载 P95 减空载 P95。`diff` 均为开启减关闭。

60 秒窗口的 `quick_grade` 要求吞吐保留至少 90%，额外延迟降低至少 20%，超时率不升，且安全检查通过。关闭组的额外延迟须超过 `max(5 ms, 负载 P95 × 5%)`。证据不足记 `insufficient`，全程无可控积压且未介入记 `observed`。`throughput_pass_rate` 单独统计吞吐保留至少 95% 的组数占比。

健康端单独计算。`health_margin_ms` 为两组额外延迟之差减去 `max(5 ms, 关闭组负载 P95 × 5%)`。至少六组独立配对才能计算中位数的 95% 置信区间。上界不大于零为 `pass`，下界大于零为 `fail`，其余为 `inconclusive`。任一可比组缺少足够的空载样本或有限 P95 时，汇总结论也为 `inconclusive`。

## 配置隔离链路

仅在可销毁的接收端命名空间运行。需要 `ip`、支持 `seed` 的 `tc netem`、`ethtool`、Python 3 和内核 IFB、mirred、matchall 支持。

```sh
# 命名空间、接口、kbit/s、单向延迟 ms、丢包率 ‰、种子、包长 B、额外缓存包数
bash tests/acceptance/autotune-link.sh rx eth0 2000 80 0 1 1500 40
```

包长和额外缓存默认分别为 1500 B 和 1000 包。队列上限为 `ceil(KBIT × DELAY_MS / (8 × PACKET_BYTES)) + 1 + EXTRA_PACKETS`。包长只参与估算。脚本拒绝已有 ingress 的接口；销毁测试命名空间即可清理。

在 `tests/acceptance` 目录校准无 VPN 的 IPv4 链路：

```sh
sudo unshare -mn --propagation private bash autotune-calibrate.sh > calibration.jsonl
```

检查末行的 `event=complete`。用 `frozen_rtt_us` 指定缓存大小，例如 `one:80563` 表示一倍带宽时延积。另可选 `quarter` 和 `three`。比较各组时使用同一空载 RTT。连接 VPN 前，在隔离服务端运行 `bash autotune-offloads.sh c1 wan1 eth0` 关闭两端 veth 的 GSO、GRO 和 TSO。

## 生成 TCP 负载

在仓库根目录运行 `go build -o build/autoload ./tests/acceptance/autoload`。隔离服务端需配置 `198.51.100.2`，客户端通过隧道访问该地址。

```sh
# 服务端：在两个终端分别运行
AUTOLOAD_CC=cubic build/autoload                     # 主端，端口 7777
AUTOLOAD_HEALTHY=1 AUTOLOAD_CC=bbr build/autoload    # 健康端，端口 7778

# 客户端：分别在对应的网络命名空间运行
build/autoload 120 12 >c1.bytes 2>c1.flows
AUTOLOAD_HEALTHY=1 build/autoload 120 1 >c2.bytes 2>c2.flows
```

`.bytes` 每行记录业务秒号、接收字节和起止时间（Unix 微秒）。`.flows` 另含流号。逐秒检查各流字节之和是否等于总量。显式设置 `AUTOLOAD_CC` 时，监听器把 `TCP_NOTSENT_LOWAT` 设为 `UINT_MAX`，以免服务端低水位实验同时影响负载发生器。

固定速率诊断使用 `bash tests/acceptance/autotune-rates.sh OUTPUT DRIVER bbr 12 REFERENCE_BPS`。参考速率取自不限速时稳定的 TUN 交付量。脚本随机安排不限速、98%、95%、90% 四轮，每轮调用 `DRIVER on 65`。驱动须读取 `ALGO`、`STREAMS`、`ECHO_PHASE_MS`、`LOWAT` 和 `CAP`，只在第 15～55 秒施加非零 `CAP`。固定速率结果不能用于自动调流评分。
