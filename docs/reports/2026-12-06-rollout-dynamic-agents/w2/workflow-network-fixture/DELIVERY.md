# Console 生命周期测试网络上游隔离

- 基于完整集成 `c979575d50dcb0722a069dfcfae34b480b2f8453`，仅修改 `TestLocalPeerDailyCLIAndConsoleWorkflow` 的 localOnly 夹具：启动真实 loopback HTTP 上游，严格拒绝非 HEAD 请求，并通过 `OPENAI_BASE_URL` 交给真实 curl 探测。保留官方 Codex、Daemon、Worker、CLI、PTY、暂停/恢复和 Fleet 重启及零 Task 断言，生产代码与网络权限/超时未改。
- 首次网络失败：V `guard-target02` 的模式测试成功（847 ms），发布约 6 秒后绑定失败；该夹具未设置 OPENAI_BASE_URL，在隔离去代理环境下默认访问 chatgpt.com。W2 用相同 curl 探测参数、无凭据无代理环境只读实测连接超时（exit 28，5.001840 秒）。该外网观察支持不稳定上游诊断，不冒充已获取此前 Worker 的内部错误。
- 修复后第一次 `0002` 运行中模式测试和绑定应用已成功，但后续生命周期阶段 180 秒超时；记录于 `workflow-loopback01`，其唯一自有 tmux 服务已用 V guard 回收。暂停/恢复退出竞态或 PTY 清理的具体原因尚未确定，不能写成已根治。主代理判定保留观察项，若 V 最终全量复现再精准定位。
- 同代码复验 `0002` 50.60 秒、`0077` 50.31 秒，完整目标测试均退出 0（`go test -timeout=90s -count=1 -run '^TestLocalPeerDailyCLIAndConsoleWorkflow$' ./internal/cli/console -v`）。保留原有断言，无 skip、延时扩宽或等待重试。V host guard 负责所有 tmux/systemd 边界；测试使用短临时根防止 Unix Socket 路径超长。
- `workflow-loopback02` 的诊断 wrapper 末尾沿用了“两轮完成”条件，但该次只计划执行 0002，所以 wrapper 退出 1；记录中的 Go 子进程退出 0 和完整 PASS 有据。0077 wrapper 使用单轮条件并退出 0。最终 V 的完整双环境全 Go 必须实际退出 0，仍待其独立报告。
- 三轮隔离路径的进程扫查剩余匹配数为 0；首次超时有单独 guard cleanup 记录，正常两轮由测试清理。未接触正式服务、默认 tmux 服务、正式 Worker 或业务任务。冻结 ADR 和历史报告未改。

证据根：`/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w2/`。新清单仅锁定已结束运行的静态日志、runner 快照和本报告。模型配置 gpt-6-astra，官方 codex-cli 0.174.0；本测试零模型任务。下一步由 V 在最终合流提交执行完整双 umask Go 并核验 PTY 及子进程清理。
