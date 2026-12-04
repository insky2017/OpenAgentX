# oaxops：Guardian（系统看护）

`oaxops` 向 `/home/sky/docs` 已登记的 Guardian 会话发送授权维护消息。前台与事件共用官方 Codex app-server 和原 thread，消息、过程与结果在原生窗口中可见；它独立于 OAX daemon/Worker，不自动接收 OAX Mailbox。

## 安装与使用

入口为 `~/.local/bin/oaxops`，依赖 Python 3、`websockets` 15.x 和支持 `thread/queue/add` 的 Codex（实测 0.174.0）。从仓库根更新：

```sh
install -Dm755 scripts/operations/oaxops "$HOME/.local/bin/.oaxops.new"
mv -f "$HOME/.local/bin/.oaxops.new" "$HOME/.local/bin/oaxops"
export PATH="$HOME/.local/bin:$PATH"
```

状态保存在 `${XDG_STATE_HOME:-$HOME/.local/state}/oaxops/`；`session.json` 保存原 thread，`events/<key>/` 保存事件及回执。`writer.lock` 只串行化 oaxops 维护事件，前台无需占用它；Codex 原生锁由同一个 app-server 持有。

```sh
oaxops status
oaxops open
oaxops send --key <稳定事件ID> --prompt <绝对路径文件>
oaxops send --maintenance --key <稳定事件ID> --prompt <已授权维护交接文件>
```

先在官方 Codex 中打开原 Guardian 会话，或在目标 shell 手动运行 `oaxops open`。程序根据 `session.json` 的 thread、工作区和 socket 提示，结合默认控制 socket 与当前 Codex 私有 Unix 监听地址发现服务器；核验 socket 所有权、内核 `SO_PEERCRED` 同 UID、服务器 `CODEX_HOME`、准确 thread/工作区及实际加载状态。已加载该 thread 的唯一服务器优先，旧地址不会压过新的加载者；多处加载或原生 writer 占用但无法找到加载者时拒绝，不接管或删除锁。

`send` 预检及事件订阅后均检查状态：发现 busy 立即拒绝，不投递、不排队。idle 才通过官方 `thread/queue/add` 启动独立一轮。用户已确认采用这条规则：若前台恰好在最后一次 idle 检查之后开始工作，消息只会等下一轮，不会插入既有轮。Codex 0.174 的 `turn/start` 缺少原子空闲前置条件，会隐式 steer，故此处使用安全队列；不宣称检查和提交之间完全没有竞态。

没有可用服务器且原生锁空闲时，首次 `send/event/open` 可启动独立用户单元 `oaxops-runtime-<状态目录哈希>.service`，监听私有短 socket，仍使用同一 `CODEX_HOME` 与原 thread。该服务器独立于 OAX daemon/Worker 和单次事件，在重启后可重新发现或按需启动；已提交消息的响应不确定时绝不走此路径重试。`status` 只读，不启动服务器，分别报告 `can_send` 与 `can_bootstrap`。这里没有 tmux 注入或自动关闭窗口；shell 状态的 pane 需用 `oaxops open` 恢复官方界面。

事件沿用该会话的模型、推理强度、网络环境和权限；发送端不覆盖这些设置。普通事件前置只读提示词，`--maintenance` 只承接正文的具体授权，提示词不等同 OS 沙箱。启动专属服务器或显式首次 `init` 时保留已有代理设置，未设置时读取本机 Mihomo 回环端口；专属单元通过临时 0600 `EnvironmentFile` 获取代理，不把值放进参数，启动后删除该临时文件。

`send` 成功只表示临时 systemd 单元已提交，完成情况查回执。只有收到与本次消息 ID、正文和独立 turn ID 对应的成功终态及非空最终答复才记为 `completed`。断线、回执不符、空答复保留 `uncertain`，不自动重发；安静执行的长任务没有人为总时限。

## 结果与排障

将 `YOUR_EVENT_ID` 换成提交时的 key：

```sh
oaxops_key=YOUR_EVENT_ID
oaxops_state="${XDG_STATE_HOME:-$HOME/.local/state}/oaxops"
cat "$oaxops_state/events/$oaxops_key/result.json"
journalctl --user -u "oaxops-event-$oaxops_key.service" -n 50 --no-pager
```

- `status` 分别显示 `event_busy`（oaxops 事件）、`native_writer_busy`（Codex 原生锁）、`thread_status`、`endpoint`、内核 peer PID 和 `can_send`。`writer_busy` 是两把锁的并集；同服务器持有原生 writer 且 thread idle 时仍可投递，不必关闭前台；thread active 时 `can_send=false`。无法验证加载者且锁已占用时返回非零；没有服务器也没有锁则报告 `can_bootstrap=true`，不把它冒充已连接。
- `can_send=true` 表示可以通过已验证服务器恢复并投递，不代表 tmux 前台已经打开；`notLoaded`、窗口内 shell 和已打开的官方界面是不同状态。
- 缺少结果回执或 `status=uncertain`：先核对该事件的 `started.json`、`events.jsonl` 和日志，不换 key 重跑。临时单元结束后可能已被回收，结果以持久回执为准。
- 同 key、同正文返回原回执；改正文会被拒绝，失败或不确定回执返回非零。该轮 `completed` 不代替业务效果核验。

已有会话无需 `init`。只有明确授权新建且没有活动会话时才使用 `init --key ... --prompt ...`；保留原 thread 和历史回执。角色与交接见状态目录中的 `ROLE.md`、`organization-handoff.md`。

## 2026-12-05 验收与版本边界

本次 busy 准入与动态发现补丁在独立分支 `fix/guardian-idle-delivery-20261205` 交付，承接 `4b18a0f`，不修改 main 指针或替换已批准的正式上线目标 `e53f73a`（产品源码 `a366f2d`）。只原子安装独立 `oaxops` 入口，正式上线事件由总指挥另行投递。

复查入口：`python3 tests/operations/test_oaxops.py` 与 `python3 scripts/validation/oaxops_native_event_e2e.py --out <新的私有目录>`。完整证据放在 `~/.local/state/openagentx/validation/2026-12-05-oaxops-admission/`：真实 Codex 0.174、官方 PTY 与 user systemd，仅模型上游为确定性夹具；覆盖 busy 拒绝、相同原 thread/前台收信、幂等/SHA、两把锁、错误 UID 拒绝、错误/失效 socket、服务器换地址与无前台兜底。正式 `%111` 的实际 shell/UI 状态另记，不把隔离前台验证当成已恢复正式窗口。
