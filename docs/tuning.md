# 服务端调优计划

在项目根目录运行以下示例。非 Linux 环境仅用于 `--replay` 回放，Linux x64 和 ARM64 可去掉 `--replay` 直接采样：

```sh
go run ./cmd/ocserv-tuner plan --mode auto --replay internal/system/testdata/limited.json
go run ./cmd/ocserv-tuner apply --dry-run --mode balanced --bandwidth 500Mbps --upload 100Mbps --rtt 160ms --clients 4 --memory-budget 48MiB --replay internal/system/testdata/tuning.json --recommended --json
```

`plan` 和 `apply --dry-run` 不创建事务。默认模式为 `balanced`，另支持 `throughput`、`latency`、`stability` 和 `auto`（根据服务端诊断问题自动选择策略）。`--module` 可限定 `ocserv`、`transport`、`queue` 或 `resource`。`--exclude` 接受逗号分隔的模块名或完整参数键。`--set key=value` 可重复传入以显式指定单项变更，`--policy` 读取 JSON 策略文件（速率单位 bit/s、内存字节、RTT 纳秒）。

默认 `plan` 仅在 `decisions` 中展示每项参数的 `before`、`candidate`、`state` 和原因，`operations` 为空；加上 `--recommended` 会将通过资源预算与前置校验的建议提升为可执行 `operations`；需要手动单项试用时用 `--set`。`mtu`、`no-udp`、`keepalive`、`net.ipv4.udp_rmem_min`、`net.ipv4.tcp_slow_start_after_idle` 和 `fs.file-max` 始终要求显式指定所属 `--module` 和 `--set` 值。

## 服务端驱动的推荐依据

- **ocserv 配置**：按模式给出 `dpd`、`mobile-dpd`、`switch-to-tcp-timeout` 推荐值；当 `dpd > 0` 时推荐开启 `try-mtu-discovery = true`；提供 `--bandwidth`/`--download` 时按 `download × 队列时间 / MTU` 估算 `output-buffer`。
- **Linux 传输层**：检测到内核支持 BBR 时推荐 `net.ipv4.tcp_congestion_control = bbr`；`tcp_mtu_probing` 为 `0` 时推荐 `1`；提供带宽与 `--rtt` 时按 BDP 公式推荐 `tcp_rmem`/`tcp_wmem` 上限（已有上限更大时保留不缩容），并按 DTLS 突发窗口或服务端 `Udp.RcvbufErrors` 丢包推荐 `rmem_max`/`wmem_max`。
- **队列与资源**：验证专用设备且 `tc` 可恢复时按模式推荐 `fq` / `fq_codel` / `cake`；观测到 `nf_conntrack` 占比 ≥ 75% 时推荐扩容 `nf_conntrack_max`，观测到 `softnet.dropped > 0` 时推荐扩容 `netdev_max_backlog`，提供 `--clients` 时估算 `LimitNOFILE`。

## 资源边界与安全护栏

在隔离测试机上使用正常采样窗口。`--quick` 缺少 CPU 差分会阻止资源型变更。仅当管理员确认整台主机及其他服务的影响范围后，才传入 `--dedicated-host` 或在策略 JSON 中声明 `"dedicated_host": true` 以放行主机级 `sysctl` 变更。`--clients` 须覆盖资源预算内的并发连接数；`nf_conntrack_max`（320 B）、`netdev_max_backlog`（2048 B）和 `LimitNOFILE`（1024 B）内置保守默认单价，可用策略中的 `bytes_per_unit` 覆盖，其余计数项未声明 `bytes_per_unit` 时保留原值。内存压力或 CPU 余量无法判定时阻止扩容。

队列变更额外要求在策略 JSON 中声明 `device`、`queue_peak_bytes`、`dedicated_host: true` 且 `tc` 结构可完整解析。设置 `cake <bps>` 时须同时声明经核实的 `controlled_egress_bps`，速率须为 8 的倍数且不超过出口速率。临时 TUN 队列试用仅支持 `apply --temporary`，不持久化。参见[恢复手册](recovery.md)。

## 按账号在服务端试用 TLS 与 BBR

当公网 UDP 丢包严重时，可在服务端按单个账号关闭 UDP（`no-udp = true`）并搭配 BBR，无需修改客户端配置：

1. 主配置已有唯一的绝对路径 `config-per-user`，且目标账号独立文件中已有 `no-udp = false` 行。工具不创建账号文件，也不修改主配置：

```sh
ocserv-tuner plan --service ocserv.service --module ocserv --vpn-user lab --set no-udp=true
sudo ocserv-tuner apply --service ocserv.service --module ocserv --vpn-user lab --set no-udp=true --temporary --alternate-access --yes --rollback-timeout 300s
```

2. 专用主机可用 `ocserv-tuner plan --dedicated-host --module transport --set net.ipv4.tcp_congestion_control=bbr` 预览 BBR 变更。`ocserv-tuner status --service ocserv.service --json` 的 `outer_tcp_all_bbr` 字段用于核对 `ocserv-worker` 已建立外层 TCP 连接是否全部使用 BBR。

## 在非 Linux 主机上回放预览

```sh
go run ./cmd/ocserv-tuner plan --replay internal/system/testdata/tuning.json --mode stability --recommended --lang zh-CN
```

真实 `apply` 拒绝回放输入。回滚计时器、开机恢复与启动检查须按[恢复手册](recovery.md)在隔离的 Linux 环境中验证。
