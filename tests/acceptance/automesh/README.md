# 四台主机之间的 VPN 测速

## 原生计时基准（不需要 VPN）

在仓库根目录用 `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o build/autoecho ./tests/acceptance/autoecho` 构建，arm64 节点改用 `GOARCH=arm64`。在对应主机运行 `sudo bash clock.sh ./autoecho > clock.log`。脚本用独立网络命名空间，只启用回环接口。每次运行 3 轮，每轮 100 次，间隔 50 ms。按[计时说明](../autoecho/README.md)区分四列 RTT 与十一列内核时间戳；发送偏差是计划发送到实际发送的等待，不能直接从 RTT 中扣除。缺失的 PSI 记为 `unavailable`。

## VPN 单流互测

先在四台主机之间建立隔离的测试 VPN，再按 [example.txt](example.txt) 填写清单。每行先写服务端，再写客户端。两端各填 OpenSSH 别名、网络命名空间、TUN 设备名和设备上的私有 IPv4 地址。交换服务端和客户端后另写一行。请事先核验 SSH 主机密钥，认证信息放在 SSH 配置里。

本地需 Python 3.9+、OpenSSH；远端 Linux 需 Python 3.9+、iproute2、GNU timeout 和 root 权限（非 root 登录使用 `sudo -n`）。仅允许对应测试端互访 TCP/UDP 45201。每轮两端检查已连接的 TUN、地址及直连路由，并将套接字绑定到地址和设备；缺失即停，不建隧道、不改路由或服务。隔离性、实际 VPN 身份与 TLS/DTLS 通道须另行确认。

在本目录运行：

```sh
python3 -B test_mesh.py -v                  # 离线夹具和本地回环，不走 SSH
python3 mesh.py example.txt                 # 默认只输出 24 条计划，不联网
python3 mesh.py /path/to/mesh.txt --execute main > main.jsonl
# 单独测试清单中 holdout 指定的服务端
python3 mesh.py /path/to/mesh.txt --execute holdout > holdout.jsonl
```

一次只运行一份脚本。`main` 跑 18 轮，`holdout` 跑 6 轮。每轮按 2 MiB/s 发送单条 TCP 流，最多 8 MiB，8 秒后停止写入。UDP 回显最多 200 次，间隔至少 100 ms，超过 500 ms 记为 `null`。任一轮失败时脚本输出 `failed` 并以非零状态退出，不自动重试。

`measured` 表示采集完成。`goodput_bps` 按接收端的字节数和耗时计算，`rtt_ms` 按回显发出时的阶段分组。24 轮最多发送 192 MiB 的 TCP 有效载荷，另计回显、管理流量、封装和重传。脚本限制了发送速率，不能用结果推算线路容量。
