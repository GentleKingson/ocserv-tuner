# 事务与故障恢复

本阶段用于开发和隔离验收。服务端支持 Linux x64 和 ARM64。保留独立控制台和恢复路径，勿直接在唯一管理通道所在的生产 VPS 试用。

## 准备隔离来宾

保留独立 SSH 或虚拟机控制台。将二进制固定在 /usr/local/sbin/ocserv-tuner，将 packaging/systemd 中的单元放到 /etc/systemd/system，启用 ocserv-tuner-recovery.service。队列持久化还需要启用 ocserv-tuner-qdisc.service。回滚计时器由 systemd-run 动态创建。每个允许修改的实例单独安装以下 drop-in，示例路径为 /etc/systemd/system/ocserv.service.d/80-ocserv-tuner-guard.conf。其他实例和 SSH 不依赖此检查。

```ini
[Unit]
After=ocserv-tuner-recovery.service

[Service]
ExecStartPre=/usr/local/sbin/ocserv-tuner recover --startup-check ocserv.service
```

用实际服务名替换示例中的 ocserv.service。执行 systemctl daemon-reload 后检查 systemctl show 的 After、ExecStartPre 和启动依赖。恢复服务不主动启动 VPN。未完成恢复的实例会拒绝加载受影响的配置。当前实现遇到日志或状态损坏时可能无法区分受影响实例，须从控制台检查记录。

## 试用与确认

先检查计划和在线用户。下例假定所选实例已有唯一的 dpd 字段且其当前值与 30 不同。--alternate-access 表示管理员已核实存在可用的独立管理入口。--yes 仅跳过执行前询问，重启另需 --allow-restart。

```sh
ocserv-tuner plan --service ocserv.service --module ocserv --set dpd=30
ocserv-tuner apply --service ocserv.service --module ocserv --set dpd=30 --alternate-access --temporary --yes --json
ocserv-tuner transaction status
ocserv-tuner rollback
```

去掉 --temporary 后才能人工确认。执行和验证保护默认各 60 秒，待确认窗口默认 120 秒，可用 --rollback-timeout 修改。退出 16 表示仍待处理，JSON data.id 和 data.expires 分别标识事务和预计截止时间。请从独立 SSH 检查服务、端口、客户端重连和实际业务。在期限内使用 transaction extend 120s 延期，或用 confirm 加完整事务 ID 确认。试用专用事务始终回滚。当前注册项均需人工确认。断开 SSH 不会取消独立保护。

## 发生异常

1. 在独立终端运行 `ocserv-tuner recover --check` 和 `ocserv-tuner transaction status`。检查 systemd 计时器和 /var/lib/ocserv-tuner/transactions 下对应目录。快照和日志可能含私有配置，禁止整份公开。
2. 使用 `ocserv-tuner rollback` 撤销当前事务。若进程中断，使用 `ocserv-tuner recover`。已提交的事务不因迟到的回调撤销。返回 9 表示执行失败且已恢复，10 表示仍有恢复问题，8 表示有其他执行者。
3. 发生冲突时保留现场，核对 journal 下的 prepared、conflict、failed 和对应资源。检查符号链接、配置字段、设备、服务、内核值与快照完整性。修复冲突后重跑 recover。切勿删除锁、状态文件或手工伪造提交。确认配置通过 ocserv --test-config 后再恢复相关实例。
4. 用 history、drift、snapshot list、snapshot show ID 和 snapshot diff ID 检查历史。snapshot create 备份已纳入基线的资源。无活动事务时 rollback 预览最近一次提交的逆变更，restore 默认预览基线，也接受快照 ID。审核后将 --yes --alternate-access 放在 ID 前执行新事务。跨启动身份无法核实时拒绝历史覆盖。

开机恢复不复制旧启动的内核运行值。若无法确定启动定义、设备未就绪或证据缺失，请从控制台处理并复查。队列内已消费的数据包和断开连接无法恢复。

## 包操作与恢复

安装维护与调优共用互斥锁。包管理器中断后先检查 dpkg、APT 子进程和锁，确认操作已结束再运行 dpkg --audit。保留 /var/lib/ocserv-tuner/installation 下的 pending.json、apt.log、previous.conf、previous.json 和 previous-source.json。核对 ocserv.service 是否仍被本次安装临时屏蔽。不要删除 APT 锁或直接替换包管理的二进制。pending.json 存在时，工具拒绝后续调优和维护。人工核实包状态、配置、来源与服务，排除残留操作后，将该文件改名归档再继续。

upgrade --restore --dry-run 预演旧包恢复。仅在可信旧包仍有缓存、所需依赖已安装且配置可用时，才执行 upgrade --restore --yes --allow-restart。降级保留现有 conffile，手工对照 previous.conf 和 .dpkg-dist。没有可信旧包时检查配置备份并选择兼容包。维护脚本和其他依赖的变化需要单独核实。

uninstall --restore --alternate-access --yes 会尝试恢复调优基线。先核实备用管理通道。出现待确认事务时，验证服务并 confirm 后重新运行卸载。保留队列时使用 --retain-components 保留程序和单元。工具自更新前的副本位于 /usr/local/sbin/ocserv-tuner.previous，手工恢复前检查版本及文件权限。
