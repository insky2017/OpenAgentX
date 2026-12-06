# 首次前台空会话持久化修复

- 修复前真实 `create --open` 已发布 Session，但官方 `thread/resume` 返回 `no rollout found`，导致 409。V 首次失败保留于本批 `v/dynamic-prep03/evidence/first-open-pty.json`；W2 复现为 `initial-real-01.log`。根因是 Codex 0.174.0 的零 turn `thread/start` 尚未落盘。
- 使用官方 `thread/name/set` 为新 thread 设置 `OpenAgentX <agent_id>` 名称，然后 `thread/resume` 校验同一 ID 和 idle，最后才执行正式 Session CAS。候选 ID 持久保存；中途失败不新建替代 thread，不发 `turn/start` 或队列任务。
- 官方真实 Runtime 测试通过首次初始化、零 turn 历史、关闭 app-server 后重启、恢复同 ID、仍零 turn 与 ready。真实 WebSocket 状态机验证发布前命名和 resume、CAS 响应未知重放、pending/candidate 阻止当前及重启后任务绕过。相关四包测试和 vet 通过。
- 官方探索同时验证：单独 metadata/update 和 historyMode=paginated 无法解决该版本空会话落盘。探索日志的整体 PASS 只表示探测完成，不能解读为这两个路径可用。
- 旧失败夹具若 provider 已退出且从未有 rollout，无法安全恢复其原 ID；保留原权威指针和失败证据，不自动换 ID、修改 provider 文件或造模型轮次。此候选仅源码与隔离验证，未部署。独立 V 的真实 PTY、首个任务工具与 Worker 重启验收另报。

## 复现与证据

源码基于 `e8dae034c4d1729382b27531e5f99afedcb75d0a`，本修复源码树（报告前）`0e4d5758edf60ef3bfa9d6f0fc49a2ae586bd29d`。候选二进制 `openagentx-native-fix` SHA-256 为 `cd37ec29145c353783932c6ee95554990c7dbec59114c742a7bbc156514b074d`。

```sh
OAX_CODEX_BOOTSTRAP_BINARY=/home/sky/.local/bin/codex \
OAX_CODEX_BOOTSTRAP_ROOT=<不存在的私有证据目录> \
go test ./internal/runtime/codex -run 'TestRealCodexInitialSessionNoModel|TestInitialSessionNoTurn|TestUncertainInitial' -v -count=1
go test ./internal/runtime/codex ./internal/worker ./internal/nativeterminal ./internal/cli/fleet
go vet ./internal/runtime/codex ./internal/worker ./internal/nativeterminal ./internal/cli/fleet
```

真实集成使用独立 CODEX_HOME/workspace、30 秒超时、模型配置 `gpt-6-astra`、默认推理强度、测试配置 approval_policy=never/sandbox_mode=danger-full-access，模型地址为不可用 loopback。初始化无模型请求、无 Task/Run；出版回执在该 Adapter 集成中由隔离 callback 提供，正式事务在前批热注册/初始化集成测试及 V 端到端覆盖。生产初始化沿官方现有权限配置，不硬编码测试 sandbox。

证据根：`/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w2/`。下列清单仅锁定本批已结束的静态日志、版本/help、探索脚本和本报告；历史报告字节未改。
