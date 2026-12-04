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

先在官方 Codex 中打开原 Guardian 会话，或用 `oaxops open` 进入。`send` 通过 `${CODEX_HOME:-$HOME/.codex}/app-server-control/app-server-control.sock` 向同一会话排队；忙时等下一轮，不 steer 合并、不启动第二个 `codex exec resume`。服务器不可达、身份不符或 writer 属于其他服务器时拒绝发送，不自动接管或删除锁。

事件沿用该会话的模型、推理强度、网络环境和权限；发送端不覆盖这些设置。普通事件前置只读提示词，`--maintenance` 只承接正文的具体授权，提示词不等同 OS 沙箱。显式首次 `init` 才运行独立 Codex；它保留已有代理设置，未设置时读取本机 Mihomo 回环端口。

`send` 成功只表示临时 systemd 单元已提交，完成情况查回执。只有收到与本次消息 ID、正文和独立 turn ID 对应的成功终态及非空最终答复才记为 `completed`。断线、回执不符、空答复保留 `uncertain`，不自动重发；安静执行的长任务没有人为总时限。

## 结果与排障

将 `YOUR_EVENT_ID` 换成提交时的 key：

```sh
oaxops_key=YOUR_EVENT_ID
oaxops_state="${XDG_STATE_HOME:-$HOME/.local/state}/oaxops"
cat "$oaxops_state/events/$oaxops_key/result.json"
journalctl --user -u "oaxops-event-$oaxops_key.service" -n 50 --no-pager
```

- `status` 分别显示 `event_busy`（oaxops 事件）、`native_writer_busy`（Codex 原生锁）、`thread_status` 和 `can_send`。`writer_busy` 是两把锁的并集；同服务器的原生 writer 存在时仍可 `can_send=true`，不必关闭前台。探测失败返回非零、`can_send=false`，不猜测空闲。
- 缺少结果回执或 `status=uncertain`：先核对该事件的 `started.json`、`events.jsonl` 和日志，不换 key 重跑。临时单元结束后可能已被回收，结果以持久回执为准。
- 同 key、同正文返回原回执；改正文会被拒绝，失败或不确定回执返回非零。该轮 `completed` 不代替业务效果核验。

已有会话无需 `init`。只有明确授权新建且没有活动会话时才使用 `init --key ... --prompt ...`；保留原 thread 和历史回执。角色与交接见状态目录中的 `ROLE.md`、`organization-handoff.md`。
