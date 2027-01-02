# 受管事务（v0.3.0 候选接口）

本接口供节点上的受限执行入口调用。安装 Tuner 不会创建 Agent、修改 sudoers 或开放远程写入。双仓故障验收通过前，Pilot 保持只读。不要把任意 `ocserv-tuner` 命令授权给 Agent。

要求 Linux amd64 或 arm64、[恢复保护](recovery.md#准备恢复保护)、独立于 VPN 的管理通道，以及唯一活动的标准 `ocserv.service`。启用默认控制套接字，确保 `occtl --json show status` 的 `Server PID` 与 systemd `MainPID` 一致。在线应用与撤销只执行 `occtl reload`，失败不改用 `systemctl reload`。本机须保留 `ocservpilot` 组供回执读取，撤销写权限时也保留该组。

## 预览与应用

以下为 Bash 示例。每次只选 `--module ocserv` 或 `--module transport --dedicated-host`；后者只适用于专用主机。模式选 `balanced`、`throughput`、`latency` 或 `stability`。下载和上传各为 1 至 1000000 整数 Mbps，RTT 为 1 至 60000 整数毫秒，客户端数为 1 至 1000000。

```bash
input=(apply --recommended --module ocserv --service ocserv.service --mode stability
       --download 500Mbps --upload 100Mbps --rtt 160ms --clients 4 --reload-via occtl --json --lang en)
sudo ocserv-tuner "${input[@]}" --dry-run
```

检查 `data.operations` 的顺序、原值、目标、风险、生效与恢复方式。空计划只能查看。保存审批通过的 `data.approval_digest` 和输入；原 `digest` 仍用于完整计划校验。审批指纹绑定工具、规则、启动 ID、实例、作用域、输入、模式、操作、必要检查和重载方式。可用内存变化不直接改变指纹，执行前仍重新采样并计算预算。

每项受管操作的 `control` 记录主进程 PID、进程启动时刻（内核时钟滴答）、配置路径及其符号链接解析结果。部分 ocserv 版本会清空命令行，需在 `ocserv.service` 的 `ExecStart` 中明确指定配置绝对路径。Tuner 无法确定路径或命令行与服务配置冲突时拒绝执行。即使新进程也使用默认套接字，旧审批仍然失效。

对 `sysctl`，`before` 是运行值，`boot_before` 另记目标文件、当前生效的启动定义来源和原值，`source` 为空表示该键没有启动定义。换来源、增删该键或改变原值都需重新审批。共享文件中其他键的修改会保留。升级前生成的候选审批请重新预览；本机旧计划和日志仍按原格式读取。

调用方在下发前持久化原应用 UUID（小写、非零、带连字符）为 `request`，以及获批的 64 位小写十六进制指纹为 `approval`。确认独立管理通道可用后，使用相同输入：

```bash
sudo ocserv-tuner "${input[@]}" --request-id "$request" --expect-approval "$approval" \
  --yes --alternate-access --rollback-timeout 120s
```

只有退出码 `16`、`status=pending`、`data.state=AWAITING_CONFIRM`、请求和指纹匹配、事务 ID 有效时，才进入试用。保留 `data.id` 为 `tx`。不要把退出码 `0` 单独解释成已提交。同 UUID 同指纹只返回原事务，包括终态；换指纹会被拒绝。禁用临时模式、自动确认、延时、重启、队列、回放、自定义参数与历史恢复。

## 断线后先查询，再按原事务处理

```bash
sudo ocserv-tuner transaction status --request-id "$request" --json
```

查询只读。`data` 返回 `owner=ocservpilot`、`request_id`、`id`、`approval_digest`、`state`、`generation`、`executor_active` 和 `remaining_seconds`。代次属于节点的回滚计时器；Pilot 另行绑定节点与原世代。剩余时间按节点本次启动的单调时钟计算。输出丢失时不要重发应用。未找到（退出码 `6`）、读取失败、执行者仍持锁或倒计时归零时继续核实，不据此解除维护互斥。

在 120 秒窗口内验证 VPN 重连和业务流量后，**只选一个**操作。两个命令均传原应用 UUID，不能换成确认或撤销命令自己的 UUID。

```bash
# 保留
sudo ocserv-tuner confirm "$tx" --request-id "$request" --json
# 或立即撤销
sudo ocserv-tuner recover "$tx" --request-id "$request" --json
```

执行锁内重新核对归属、状态与期限。过期、终态或不匹配时不能发起新动作。禁止调用 `rollback`，它在没有活动事务时可能转入历史还原。以回读的 `COMMITTED` 或 `ROLLED_BACK` 为准；`RECOVERY_REQUIRED` 会阻止新事务，按[排障步骤](recovery.md#发生异常怎么排查)人工恢复。

写入、在线重载和确认时都会复核进程身份。试用后若进程已消失或换用另一份配置，在线撤销会在无文件冲突时先恢复原文件，拒绝向替换进程发送重载，并保留 `RECOVERY_REQUIRED`。本机管理员可在维护窗口按[同次启动恢复步骤](recovery.md#受管服务换进程后如何在本次启动内恢复)恢复服务，无需重启主机。不要删除事务或绕过启动保护。

若执行进程异常退出，本机特权入口或仍获授权的 Agent 在重启或心跳时发现 `CREATED` / `PREPARING` 且 `generation=0`，可定向清理：

```bash
sudo ocserv-tuner recover "$tx" --request-id "$request" --unarmed-only --json
```

锁忙（退出码 `8`）就稍后再查。只有取得锁、复核零代次且没有写入证据，才释放快照保护并返回 `ROLLED_BACK`、`not_executed=true`。有矛盾或损坏时保留现场，禁止按 PID 或经过时间猜测。已设防事务由本机定时器或启动恢复接管。撤权后仅由本机管理员处理。

## 撤权后读取回执

提交、回滚、恢复失败和人工修复后，Tuner 按事务状态原子写入 `/var/lib/ocserv-tuner-receipts/<原应用 UUID>.json`。目录由 root 所有，权限 `0711`；文件为 `root:ocservpilot`、`0640`。文件是独立 JSON 对象，只含上述前六个字段，无 PID、路径、配置、诊断或日志。Agent 无需 sudo，只读已绑定 UUID，核对归属、事务、指纹和代次。缺失、错配或陈旧时继续待核实。

回执发布失败不会改变已经落盘的事务结果。修复权限或存储后，启动恢复、该事务的定时器或本机管理员运行 `sudo ocserv-tuner recover "$tx"` 可为已提交或已回滚的事务补发回执。若终态落盘后清理中断，这些入口还会补齐历史并释放快照保护，不会重新操作资源、刷新历史时间或重建已裁剪的记录。`RECOVERY_REQUIRED` 的回执补发保留快照保护。

**本机 `recover` 会撤销指定的活动事务，不带参数时会先恢复当前活动事务。** 仅补发时先查询并核对终态和事务 ID。查询本身不写回执。中心收到可信结果后还须排除其他活动事务，才能恢复维护操作。
