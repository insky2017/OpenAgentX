# 4090 的六个 Codex Worker 共用官方 app-server

2026-12-12，北京时间。21:53:59 复核时，OpenAgentX 控制中枢与原有六个 Worker 在线，Quote 维持离线。六个 Worker 都保留原会话，共用已开启手机远控的 Codex 0.177.3 daemon（PID 4177892）。每个 Worker 持有自己的客户端连接。控制中枢仍是独立的 OpenAgentX 服务（PID 223586）。

## 连接与验收

- 宿主的 `~/.config/systemd/user/openagentx-worker@.service.d/50-shared-codex.conf` 设置 `OPENAGENTX_CODEX_SHARED_DAEMON=1`。仅 Codex 适配器使用 `unix:///home/sky/.codex/app-server-control/app-server-control.sock`。沿用官方 Unix WebSocket，没有新增 TCP 监听。共享模式只支持 `inherit`，连接失败时不会另起私有服务。未设置开关的隔离环境仍可使用原有私有模式。
- 用 `verify_agent_readiness.py`、CLI、正式 attach、运行工件、套接字对端和内核写锁交叉确认。六个实例、代际及 fencing 摘要均已更新。网络绑定均为新一代 applied。核验覆盖 Worker 的网络探测和官方服务的连接健康，daemon 自行管理对外网络。
- 在独立 tmux 测试会话中逐个运行 `openagentx agent open <agent> --native`。确认原生界面渲染和实际连接。另一客户端同时执行 `thread/resume`，六次均返回原 thread，写锁始终归上述 daemon。测试前端均正常退出，六个 Worker 复验可接单。未发送模型任务，未实测手机 UI、双端发言或审批。
- `remoteControl/status/read` 返回 `connected`。21:45:18 至 21:53:59 的远控日志共 4 行，未见 409 Conflict 或 already online。全员就绪后的 83 秒内没有新增远控日志。切换期间 OpenAgentX 本地的租约注册冲突另计。

## 发布与恢复记录

- 主线实现 `c5e0008`、`7b01714`。在原生产版本 `001009f` 上单独应用本次改动得到 `c1c2527`、`e520d02`，Web 资源字节不变。Go 1.22.4，`go build -trimpath -buildvcs=false`，Fleet v1，schema v7。控制中枢、六个 Worker 和安装件的 SHA-256 均为 `5f3e4604502c51b1d211e12b5c9074f2273975c0bbce253a351264e245657c64`。
- 根分区无可用空间时，临时迁移一份已停止的测试插件缓存，空间恢复后校验并还原。为通过共享套接字路径检查，将 `~/.codex` 从 0775 收紧到 0755，未递归。当前操作会话属于独立 daemon。用独立 systemd 发布单元运行 `oax-rollout`，未使用 `--force`。
- 首次发布 `20261212T134518Z-97f9cd65b646` 完成备份、安装和中枢重启。五个 Worker 自动重启期间，脚本报 FileNotFoundError，自动回滚因服务状态未知失败。旧租约存续时出现本地注册重试。systemd 下读取独立 daemon 的进程环境被拒绝，Rhythm 网络应用等待超时。修正后取消对该环境的读取，分开核对 Worker 网络和共享端点。
- 用正式 `agent pause` 排空六个 Worker。首次离线检查遇到服务退出尚未完成，待 API 和 systemd 均离线后再检查通过。第二次 `oax-rollout --apply`（`20261212T135037Z-2fe0bbe63d15`）完成中枢发布。逐个指定原在线名单执行 `agent resume <agent> --no-open --wait 3m`，随后核验六个 Worker 和 `oax-rollout --check`。未删锁、未改库、未重启 Codex daemon。
- 首次测试因长临时目录导致测试套接字未创建，改用 `/tmp` 后通过。新建空会话需先用 `thread/name/set` 持久化才能恢复。修正夹具后两份代码均通过真实隔离 daemon 测试、六个相关 Go 包和旧控制路径发布门禁。
- 共享 daemon 是共同依赖。维护前应确认各会话、任务和后台终端空闲。今后同类发布可先保留原在线名单并正常暂停 Worker，发布后按名单恢复。若需回到私有模式，先确保共享端已释放目标 thread 的写锁，再移除上述 drop-in、重载用户服务并恢复原名单。首次发布前的工件备份在 `~/.openagentx/rollback/20261212T134518Z-97f9cd65b646/`，第二份备份是中间版本。未做回退演练。

[结构化摘要与证据哈希](summary.json) · 原始记录位于 `~/.local/state/openagentx/validation/2026-12-12-codex-shared/`。本目录执行 `sha256sum -c SHA256SUMS` 可校验交付文件。
