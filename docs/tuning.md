# 调优指南

`ocserv-tuner` 根据本机实时采样数据和你提供的容量预算计算参数建议。`plan` 和 `apply --dry-run` 都是纯只读操作，不会修改任何文件，也不会创建事务。

## 从一次预览开始

在 Linux 服务器上直接运行：

```sh
ocserv-tuner plan --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20
```

默认情况下，`plan` 只在 `decisions` 里列出每一项参数的 `before`、`candidate`、`state` 和理由，`operations` 为空。把建议真正变成可执行变更，需要按场景加上对应开关：

```sh
# 只放行 ocserv 自身与单服务资源建议（不动整机 sysctl）
ocserv-tuner plan --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 --recommended

# 专用主机，同时放行整机 sysctl 建议
ocserv-tuner plan --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 --dedicated-host --recommended

# 干跑验证 JSON 输出，与正式 apply 的计划完全一致
ocserv-tuner apply --dry-run --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 \
  --dedicated-host --recommended --json
```

> [!TIP]
> 如果机器上下行带宽不对称，可以用 `--download 500Mbps --upload 100Mbps` 代替 `--bandwidth`。想跳过某类或某项参数，用 `--exclude transport,dpd`；只想看某一层，用 `--module ocserv|transport|queue|resource`。

## 五种调优模式

| 模式 | 适用场景 | 内存预算上限 | `dpd` / `mobile-dpd` / `switch-to-tcp-timeout` | TCP BDP 系数 | UDP 突发窗口 |
| --- | --- | --- | --- | --- | --- |
| `balanced`（默认） | 多数公网 VPS 日常使用 | 可用内存的 15% | `90` / `1800` / `25` | 1.5× | 20 ms |
| `throughput` | 高延迟大带宽、追求单流/多流吞吐 | 可用内存的 25% | `90` / `1800` / `25` | 2.0× | 40 ms |
| `latency` | 交互、游戏或语音，优先压低排队延迟 | 可用内存的 10% | `60` / `600` / `20` | 1.0× | 5 ms |
| `stability` | 弱网或易掉线环境，优先快速重连和稳态 | 可用内存的 15% | `30` / `300` / `15` | 1.5× | 30 ms |
| `auto` | 根据实时诊断结果自动选模 | 跟随选中模式 | 跟随选中模式 | 跟随选中模式 | 跟随选中模式 |

`--mode auto` 按以下优先级选择策略，没有触发高置信度问题时回落到 `balanced`：

1. 存在配置异常（`CFG-002`）或连接跟踪表接近满载（`CT-001`）→ `stability`
2. 存在明显软中断丢包（`NIC-001`：`softnet.dropped >= 10` 且 CPU steal `< 10%`）→ `latency`
3. 存在持续高重传（`TCP-001`：重传率 `>= 10%` 且发包数 `>= 1000`）或 UDP 接收缓冲溢出（`UDP-001`）→ `throughput`

## 推荐规则与受控参数

### `ocserv` 层

- 按所选模式给出 `dpd`、`mobile-dpd` 和 `switch-to-tcp-timeout`。
- 只要 `dpd > 0`，推荐开启 `try-mtu-discovery = true`。
- 提供带宽参数且配置文件中已有 `output-buffer` 时，按 `download × 队列时间 / MTU` 计算包数上限。
- 涉及认证、加密套件与限速策略的字段（`auth`、`compression`、`tls-priorities`、`rx-data-per-sec`、`tx-data-per-sec`、`dtls-legacy`）始终受保护，工具不会修改。

### `transport` 传输层

- 内核支持 BBR 时推荐 `net.ipv4.tcp_congestion_control = bbr`。
- `net.ipv4.tcp_mtu_probing` 为 `0` 时推荐开启为 `1`。
- 提供带宽和 `--rtt` 时，按每流 BDP 推荐 `tcp_rmem` 和 `tcp_wmem` 上限（已有上限更大时保持不变，不主动缩容）。
- 根据带宽突发窗口或观测到的 `Udp.RcvbufErrors` 推荐 `net.core.rmem_max` 和 `net.core.wmem_max`（单向上限 16 MiB）。

### `queue` 与 `resource` 资源层

- `nf_conntrack` 使用率达到 75% 及以上时，推荐扩容 `net.netfilter.nf_conntrack_max`。
- 采样窗口内观测到 `softnet.dropped > 0` 时，推荐扩容 `net.core.netdev_max_backlog`。
- 提供 `--clients` 时，按 `max(4096, clients × 4 + 1024)` 估算 `LimitNOFILE`（上限 `1048576`）。
- 仅当策略 JSON 中声明了专用网卡 `device`、`queue_peak_bytes`、`dedicated_host: true` 且现有 `tc` 队列树可完整还原时，才会按模式推荐 `fq`、`fq_codel` 或 `cake`。

### 必须显式指定的参数

以下参数不会由 `--recommended` 自动触发，必须同时指定 `--module` 和 `--set key=value`：

- `ocserv`：`mtu`、`no-udp`、`keepalive`
- `transport`：`net.ipv4.udp_rmem_min`、`net.ipv4.tcp_slow_start_after_idle`
- `resource`：`fs.file-max`

## 安全护栏与策略文件

工具默认宁可跳过也不冒进，下面几条限制在排查 `blocked` 项时最常遇到：

- **专用主机门控**：所有 `sysctl` 改动都会影响整台机器。只有传入 `--dedicated-host` 或在策略 JSON 中设置 `"dedicated_host": true` 时才会放行；否则 `ocserv` 自身配置仍可正常调整，但 `sysctl` 项会明确提示 `requires --dedicated-host or dedicated_host policy`。
- **完整采样窗口**：`--quick` 跳过了 20 秒时间窗口，缺少 CPU 差分数据，会阻止所有资源消耗型变更。正式规划请去掉 `--quick`（或用 `--watch` 指定采样时长）。
- **单价估算与内存上限**：`nf_conntrack_max`（320 B）、`netdev_max_backlog`（2048 B）和 `LimitNOFILE`（1024 B）内置保守默认单价；其他计数型参数（如 `net.core.somaxconn`）必须在策略 JSON 中通过 `bytes_per_unit` 给出单价，否则保持阻断。内存 PSI 有压力或可用 CPU 余量不足时也会阻止扩容。
- **队列与 TUN 限制**：设置 `cake <bps>` 时须在策略中声明经核实的 `controlled_egress_bps`，且速率必须为 8 的倍数并不超过出口带宽。针对 TUN 接口的队列试用只允许 `apply --temporary`，不持久化。

需要反复复用参数，或要配置队列与自定义单价时，可以使用 `--policy policy.json`（速率单位为 bit/s，内存为字节，RTT 为纳秒）：

```json
{
  "mode": "balanced",
  "dedicated_host": true,
  "download": 500000000,
  "upload": 100000000,
  "rtt": 160000000,
  "clients": 20,
  "memory_budget": 134217728,
  "bytes_per_unit": {
    "LimitNOFILE": 1024,
    "net.core.somaxconn": 512
  }
}
```

## 按账号试用纯 TLS + BBR

当公网 UDP 丢包严重但又不想影响其他用户时，可以只针对单个账号关闭 UDP（`no-udp = true`），并搭配 BBR 在服务端验证 TCP 通道效果，客户端无需任何改动。

前提是主配置中已有唯一的绝对路径 `config-per-user`，且该账号对应的独立文件中已存在 `no-udp = false` 行（工具不会新建账号文件，也不会改动主配置）：

```sh
# 1. 预览单账号关闭 UDP
ocserv-tuner plan --service ocserv.service --module ocserv --vpn-user lab --set no-udp=true

# 2. 临时试用 5 分钟，到期自动恢复
sudo ocserv-tuner apply --service ocserv.service --module ocserv --vpn-user lab \
  --set no-udp=true --temporary --alternate-access --yes --rollback-timeout 300s

# 3. 如主机尚未开启 BBR，可在专用主机上预览并开启
ocserv-tuner plan --dedicated-host --module transport --set net.ipv4.tcp_congestion_control=bbr
```

验证外层 TCP 连接是否已全部走 BBR，可以查看 `status --json` 中的 `outer_tcp_all_bbr` 字段：

```sh
ocserv-tuner status --service ocserv.service --json
```

## 离线回放预览

在 macOS、Windows 或其他开发机上，可以用 `--replay` 回放 Linux 主机导出的诊断快照来演练计划，无需连接线上服务器：

```sh
ocserv-tuner plan --replay internal/system/testdata/tuning.json --mode stability --recommended
```

`apply`（不带 `--dry-run`）始终拒绝 `--replay` 输入，防止误操作。
