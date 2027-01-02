# 事务与故障恢复

`ocserv-tuner` 的每一次实机变更都在受保护的事务里执行。改动先以临时态生效，同时由 systemd 挂起独立的倒计时回滚任务；只有你在窗口内手动确认，变更才会写入持久化配置。

> [!WARNING]
> 执行任何会修改配置的 `apply` 前，务必保留一条**不经过 VPN 的独立 SSH 或云厂商控制台通道**，不要在唯一管理入口上盲目改动网络参数。

## 准备恢复保护

正式运行 `apply` 需要满足三项前置条件（工具在执行前会自动校验，不满足会直接拒绝）：

1. 二进制固定安装在 `/usr/local/sbin/ocserv-tuner`。
2. 将 `packaging/systemd/ocserv-tuner-recovery.service` 安装到 `/etc/systemd/system/` 并启用（如需持久化队列规则，一并启用 `ocserv-tuner-qdisc.service`）。
3. 如果本次变更会修改某个 `ocserv` 实例的配置，为该服务安装启动保护 drop-in（以 `ocserv.service` 为例）：

```ini
# /etc/systemd/system/ocserv.service.d/80-ocserv-tuner-guard.conf
[Unit]
After=ocserv-tuner-recovery.service

[Service]
ExecStartPre=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service
```

写入后重载 systemd 并启用恢复服务（不会重启 `ocserv`）：

```sh
sudo systemctl daemon-reload
sudo systemctl enable ocserv-tuner-recovery.service
```

这套机制的作用很直接：如果机器在事务中途断电或重启，开机时 `ocserv-tuner-recovery.service` 会先于 `ocserv.service` 执行恢复，未完成恢复前 `ocserv.service` 的 `ExecStartPre` 会阻止它加载半成品配置。

## 一次标准的调优流程

### 1. 先做临时试用（可选）

不确定改动效果时，加上 `--temporary` 做一次只生效、不落盘的试用。试用事务无法 `confirm`，到期或手动执行 `rollback` 都会还原：

```sh
sudo ocserv-tuner apply --module transport --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 \
  --dedicated-host --recommended --temporary --alternate-access --yes --rollback-timeout 120s
```

### 2. 正式应用并确认

去掉 `--temporary` 执行正式调优：

```sh
sudo ocserv-tuner apply --mode balanced --bandwidth 500Mbps --rtt 160ms --clients 20 \
  --dedicated-host --recommended --alternate-access --yes --rollback-timeout 120s --json
```

几个关键参数的作用：

- `--alternate-access`：确认你已准备好独立于 VPN 的管理通道。
- `--yes`：跳过交互式确认提示（如果改动需要重启服务，例如 `LimitNOFILE`，还必须额外传入 `--allow-restart`）。
- `--rollback-timeout`：等待手动确认的倒计时，默认 `120s`。

`apply` 成功进入待确认状态后会返回退出码 `16`，输出中的 `data.id` 是本次事务 ID。此时你可以检查状态、延长窗口、确认持久化或直接撤销：

```sh
# 查看当前活动事务（--json 放在命令前或末尾均可）
sudo ocserv-tuner transaction status --json

# 需要更多时间验证业务时延长窗口
sudo ocserv-tuner transaction extend 120s --json

# 验证通过后提交持久化（写入 /etc/sysctl.d/90-ocserv-tuner.conf 并保存 baseline 快照）
sudo ocserv-tuner confirm <事务ID> --json

# 发现异常时立即回滚
sudo ocserv-tuner rollback --json
```

> [!NOTE]
> `ocserv` 的 `dpd`、`mobile-dpd`、`switch-to-tcp-timeout`、`try-mtu-discovery` 等改动会先跑 `ocserv --test-config`，通过后以 `systemctl reload`（`SIGHUP`）热重载，不会重启进程或踢断在线会话。持久化 `sysctl` 写入 `/etc/sysctl.d/90-ocserv-tuner.conf`；如果已有优先级更高的文件（例如 `90-ocserv.conf` 或 `99-*.conf`）定义了同一键，工具会拒绝覆盖并自动回退。

## 历史、漂移与基线还原

事务提交后，你可以随时查看历史、比对配置漂移，或把机器恢复到首次调优前的原始状态：

```sh
# 查看事务历史与快照列表
sudo ocserv-tuner history --json
sudo ocserv-tuner snapshot list --json
sudo ocserv-tuner snapshot show <快照ID> --json

# 检查当前系统是否偏离最近一次提交
sudo ocserv-tuner drift --json

# 预览还原到初始基线需要执行的逆向变更（只读）
sudo ocserv-tuner restore baseline --json

# 执行基线还原（同样走待确认事务，验证后需 confirm）
sudo ocserv-tuner restore baseline --yes --alternate-access --json
sudo ocserv-tuner confirm <新事务ID> --json
```

当没有进行中的事务时，直接运行 `sudo ocserv-tuner rollback` 会预览最近一次提交的逆向变更，核对后再加 `--yes --alternate-access` 执行。

## 发生异常怎么排查

1. 通过独立 SSH 或控制台查看事务和定时器状态：

```sh
sudo ocserv-tuner recover --check --json
sudo ocserv-tuner transaction status --json
systemctl list-timers --all 'ocserv-tuner-rollback-*'
```

2. 进程意外中断或处于待恢复状态时，运行 `sudo ocserv-tuner recover` 触发幂等恢复。已经 `COMMITTED` 的事务不会被迟到的定时器撤销。
3. 遇到外部手工修改导致的冲突（`ErrDrift`）或返回退出码 `10`（部分恢复）时，先保留 `/var/lib/ocserv-tuner/transactions/<id>` 下的现场记录，不要手动删除锁文件 `/run/ocserv-tuner/tuner.lock` 或伪造状态文件。核对冲突文件和内核值、确保 `ocserv --test-config` 通过后，再重新执行 `sudo ocserv-tuner recover`。

> [!TIP]
> `/var/lib/ocserv-tuner/` 下的快照和日志可能包含你的主机配置内容，排查时请勿整份公开贴到外部渠道。

## 退出码速查

| 退出码 | 含义 | 常见原因 |
| --- | --- | --- |
| `0` | 成功 | 只读检查、预览、确认或回滚完成 |
| `1` | 一般错误 | 命令执行失败或前置 systemd 检查未通过 |
| `2` | 参数无效 | 未知子命令、非法参数值或缺少必填开关 |
| `3` | 权限不足 | 写操作未使用 root，或缺少 `--yes` / `--alternate-access` / `--allow-restart` |
| `8` | 事务忙 | 已有活动事务，或试图对 `--temporary` 试用执行 `confirm` |
| `9` | 已自动回退 | 应用阶段出错（如 `sysctl.d` 键冲突）且已自动恢复原值 |
| `10` | 恢复未完成 | 回滚时遇到外部修改冲突，需人工核查后再跑 `recover` |
| `11` | 诊断不健康 | `diagnose --fail-on` 命中了达到阈值的问题 |
| `14` | 校验失败 | 状态文件或计划摘要完整性校验不通过 |
| `15` | 超时 | 事务窗口过期或采样超时 |
| `16` | 等待确认 | `apply` 或 `restore` 已临时生效，需在超时前 `confirm` 或 `rollback` |

## 更新与卸载工具

`ocserv-tuner` 自身提供两个维护命令，均与调优事务共用互斥锁，不会触碰你系统里的 `ocserv` 软件包、VPN 账号或历史记录：

```sh
# 检查新版本（校验 Ed25519 签名与 SHA-256）
sudo ocserv-tuner update --check

# 更新二进制（旧版备份为 /usr/local/sbin/ocserv-tuner.previous）
sudo ocserv-tuner update --yes

# 卸载工具（保留 ocserv 与已确认的调优配置）
sudo ocserv-tuner uninstall --yes

# 先还原基线再卸载（会发起一次 restore 事务，confirm 后再执行 uninstall）
sudo ocserv-tuner uninstall --restore --yes
```

如果主机上仍启用了自定义的 systemd 单元引用 `/usr/local/sbin/ocserv-tuner`，或保留了持久化队列配置，`uninstall` 会阻止直接删除二进制；此时可按提示先还原，或使用 `--retain-components` 仅做保留检查。
