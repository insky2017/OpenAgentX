# daemon 停机确定结束空闲 Claim

- 根因：daemon 的 UDS HTTP 优雅停机预算为 5 秒，Mailbox 与 Worker Command 长轮询可等待 30 秒，原实现没有订阅 daemon 停止信号。V `final-rollout03` 的旧 42765c3 daemon 在 12 秒轮询期间退出，原 Worker 收到 EOF 后按未知写结果保护退出；该拒绝重放行为正确。
- 最小产品修复：`WorkerServiceOptions.StopClaims` 由 main 注入 daemon 信号 context。先完成原有认证/代际/fencing校验，再阻止新的存储 claim；空闲轮询收到停止信号返回正式 200 空回执。已进入存储调用的 claim 不取消，也不改为空结果，等待实际事务结果正常响应。Mailbox 与 Worker Command 同时处理。Worker/client 对 EOF、畸形响应与未知写的 fail-closed 完全未改，停机期限未延长。
- 确定性真实 SQLite + UDS 集成通过：同步确认两类 30 秒轮询已订阅后停止，收到确定空回执；同步阻塞在两类 claim 已提交、响应前，再停止，仍取得原条目 ID。停止后新增 Mailbox 保持 pending，错误 fencing 仍被拒。race 检查和六个受影响包 tests/vet 通过。
- 最终真实进程验收 `daemon-drain-real05`：官方 codex-cli 0.174.0；原 Worker PID 1437458、instance `worker-6e278240-e441-4aed-a18f-bd2090d89d3e`、generation 1，在两次 daemon 重启中均保持。每次 daemon 约 0.032 秒退出，故意保持 2 秒无 daemon，覆盖多个 500 ms 心跳周期；启动新 daemon 后均观察到新心跳。重启后 Task `task-d001d07d-bd38-44bc-9f7d-aaf5e51f011d` / Run `run-069fa61b-2184-41c6-b3ef-2e8eccb0ace8` 由同实例/代际经官方 Codex 执行真实文件读取工具，终态 succeeded，结果 `RESIDENT_INQUIRY_OK`。仅模型使用既有确定性 loopback fixture；无正式服务、tmux、宿主凭据或业务调用。
- 首次记录保留：real01 使用批次私密路径作为 workspace 被护栏拒绝，real02 的测试客户端漏发 Idempotency-Key 被 400 拒绝，均在重启链前；修正夹具后 real03/04 已完成两次快速重启与任务，real03 测试清理先停 daemon 导致 Worker 最后 release 失败退出 1，real04 起修正为先停 Worker。最终 real05 全部 daemon/Worker 清理退出 0。官方临时 CODEX_HOME 的 helper alias warning 不影响本次真实工具执行。
- 部署边界：本修复只在新 daemon 已运行后提供该优雅停机能力，不能让旧正在运行的 daemon 因磁盘二进制替换而获得能力。首次旧版本升级应完整 apply；之后再验 daemon-only 保持 Worker PID。V 的完整 rollout03 复验及最终候选全量由主代理统一安排；本提交未部署。强杀、超过租约/正常事务完成期限、未知提交仍继续 fail closed。

基线 `db6b71a2edcd0c12196c68dd1a90345155dd0c2a`。源码树（报告前）`7483ff3b2a5011105c6133533d6ca8673d0bda8f`，候选 `openagentx-daemon-drain` SHA-256 `33eacb0b028c7e46d4594de2185a6dd3f12675336ce1c67e7ea6b3eccda4ffb0`。隔离模型 gpt-6-astra/high、fixture权限 never/danger-full-access；生产执行策略未改。

```sh
go test ./internal/controlplane -run '^TestDaemonShutdown' -v -count=1
go test -race ./internal/controlplane -run '^TestDaemonShutdown' -count=1
go test ./internal/controlplane ./internal/client/worker ./internal/api/workerapi ./internal/transport/unixhttp ./internal/worker ./cmd/openagentx
go vet ./internal/controlplane ./internal/client/worker ./internal/api/workerapi ./internal/transport/unixhttp ./internal/worker ./cmd/openagentx
python3 scripts/validation/daemon_restart_e2e.py --binary <candidate> --root <new-private-/tmp-root>
```

证据根 `/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w2/`。real02–05 的已结束私有目录已复制为不可变证据快照，包含数据库/Runtime/模型日志；Git 只保存本轻量报告、结构化摘要及清单。冻结 ADR 与历史报告未改。
