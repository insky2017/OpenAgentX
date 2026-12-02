# 总指挥接入与验收

- 通过正式同 UID owner 查看 orchestrator 全部任务并核实唯一历史队列项、目标、版本、零 Run。只对指定的 queued 项执行一次带预期版本的 cancel，再核对投递、审计和零执行。
- 保留正式 v6 身份、登记工作目录、既有六域与独立 oaxops 会话。为总指挥建立独立 Codex 状态，写明六域职责、横向只读 ask 与纵向 Task 派单/观察/取消边界。
- 调度 CLI 复用本机认证和既有 Control/Console API，隔离 v6 daemon 验证真实派单、读取、等待、超时及取消。显式保存幂等键，使用任务版本防止陈旧取消。
- 单独启用总指挥。以真实手机浏览器默认频道提交跨仓 query，核对来源审计、各仓路径、最终答复、Task/Run 和 Worker 就绪；核对其他 Worker 与 oaxops 连续性。
