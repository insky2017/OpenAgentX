# 普通 Worker 重启后 inherit 真实执行独立验收

- **结论：本轮 R 级真实隔离验收通过。** 指定主线候选 `b71803e12651497f63d3f2181c6cc8f9642cdc1a` 的同一二进制 SHA-256 为 `5c086066c89f4104357bd7b9b784625f0bcf493472e40f404f67df5d30b77452`。2026-12-03 12:53:25–12:54:20 UTC，在全新私有 schema v7 profile 中以正式 CLI 建立网络基准，再普通停止/启动 Worker 到下一代，单次 CLI 只读问答成功。此次结果补足此前“只证明 ready、真实执行仍 pre-turn uncertain”的缺口。
- **G1 → G2 没有重新 resume。** `worker-ced1b8e3-e0e8-49b7-b5f0-7f1644e8d9e9` / generation 1 正式 `agent resume --no-open` 一次建立 inherit 基准；SIGTERM 正常退出后，以原配置与环境启动 `worker-031af7fa-0612-4b17-833f-2a58dc8aeab6` / generation 2。binding version、policy_version 均保持 1，manifest_digest、runtime_identity、inherit_policy 原值相同，applied ownership 更新至 G2。两个安全快照中的本机 proof 仅保留存在性与 SHA-256 摘要；G2 registration 的 proof 也相同。见 [G1](evidence/g1.json)、[G2](evidence/g2.json)、[注册策略](evidence/g2-registration-network.json)。
- **真实 Task、Run、答复与 Journal 一致。** CLI 仅创建 Task `task-6d1a29e8-bf95-4d3a-9b65-3ad37847e203` 和一个 Run `run-0f78b4c3-f713-445d-8e53-a3cfb34ec43b`；两者 `succeeded`，Run 属于 G2，Codex `gpt-6-astra` 返回准确的 `INHERIT_RESTART_cb906290c562=408`。正式 Journal 包含 `task.created`、`task.running`、`run_attempt.started`、`runtime.session.bound`、`runtime.turn.output`、`run_attempt.finished`、`task.settled`。见 [CLI dispatch](evidence/05-dispatch.json)、[CLI wait](evidence/06-task-wait.json)、[Task 与 Journal](evidence/task-detail.json)、[Run](evidence/run-detail.json)。
- **修复消费边界已实际经过。** 只读查询本隔离库中的冻结执行策略，确认 `Spec.Network` 不含 `inherit_evidence`，但 mode、policy_version、binding_revision、manifest_digest、runtime_identity 与已发布绑定一致。运行时 executable SHA 为 `fd23df981d9e8453e0ce40dd40017ea0d171bc46d78e47dde3ce793ee31d9d63`；实际 provider session 为 `01a23bf8-3b12-7763-856d-185e7c0a9426`。见 [冻结策略](evidence/frozen-network.json)。数据库仅做只读证明，不用于修改或构造状态。
- **网络不一致仍拒绝：复用已验真实失败，不冒充本工件重跑。** [真实环境改变后的 attach](evidence/reused-network-rejection/changed-environment-attach.json) 显示 generation 4 `ready=false`、Codex `unavailable`；[原报告及审计](evidence/reused-network-rejection/readiness-only-result.json) 记录 `network_binding.inherit_revalidated.failed`、零模型 Task；[真实本地模式改变测试](evidence/reused-network-rejection/local-mode-real.log) 通过。该批原二进制为 `9402bd46…5056ac`，仅证明当时的重验拒绝，本轮未重复负向模型。当前修复仅调整 StartTurn 的执行等价比较，签名与实际网络重验路径未改变；当前候选对不同 proof/mode/version/revision/manifest 的 provider RPC 前拒绝另由实现批次集成回归证明，不据此声称新一轮全部网络矩阵已验。
- **安全收尾通过。** 本轮仅有一个受控算术问题，实际 Codex rollout 的工具调用数为 0；workspace 仍仅 `ROLE.md` 且内容保持。daemon、G1、G2 根进程全部 exit 0，对应自有进程组已无存活进程，临时 auth 副本已删除。未调用生产服务管理、tmux 或原生 PTY，也未切换正式 daemon/Worker。见 [总回执](evidence/result.json)、[只读收尾核对](evidence/postcheck.json)。

## 可复核材料与边界

原始私有场地为 `/home/sky/.local/state/openagentx/validation/2026-12-03-inherit-query/profile-01`，原始 daemon/Worker 日志与 Codex rollout 留存该处；不将未脱敏日志或账号材料入 Git。本目录仅保存安全读模型、命令回执、proof 摘要、收尾记录和原样验收脚本。[SHA256SUMS](SHA256SUMS) 覆盖全部入库证据。复用失败证据按原字节复制，历史原件未改。

[验收脚本](evidence/acceptance.py) 的参数要求全新 `--profile`、独立 `--evidence`、授权候选 `--binary/--sha256/--commit`、当前仓库 `--repo`、静态目录 `--web` 与私有 `--codex-auth`。脚本核实工件摘要，使用仓库 `codex_local_setup.py` 的正式接入准备流程；原始参数路径和候选来源在总回执、CLI 回执中留存。此脚本每次都会创建一个真实模型 Task，本次已执行一次，不应为获取相同证据再次运行。

未覆盖生产已绑定业务会话、生产服务重启、既有 thread 的继续问答、长期空闲、原生 TUI 或网络配置全矩阵；这些不属于本轮独立补验。模型答复成功不等同业务写入成功，本轮输入不要求写入。正式部署和生产问答由主代理另行核验。

## 下一步

1. 主代理将本回执与指定主线工件的交付记录关联；本批无需更多模型请求。
2. 如实际部署工件或网络/Runtime 输入再变化，按对应影响决定是否补验，不将本隔离结果直接写成生产已通过。
