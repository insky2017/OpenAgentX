# W1：受管操作者停服窗口识别

- 实现提交 `553c9b2484484a67014bbfb11de4c6c687b5a584`；工具 SHA256 `c125d923c23f1981745232de220a9101ef5f7217d9997724c79d3bbf11cd4d76`。根代理合流审查发现：停服窗口清空 observed_threads 后跳过已停止 Agent，会把该 Agent 的 operator_thread 误当外部操作者，重新扫描已消失的端点。此前真实夹具传空 operator_thread，未覆盖该路径；本报告不把静态发现冒称修复前真实复现。
- 仅对本次成功正式 thread/read 核验、归属原在线 Agent 的 operator thread，且其服务本次明确停止或在本次 daemon 重启后被观察为失活，才在当前 inactive、MainPID=0 的窗口识别为已知受管操作者停止。收据分别记录 `explicitly_stopped`、`observed_inactive_after_daemon_restart`；不推断 daemon 因果，不伪报 Runtime idle。
- Runtime 身份仅在官方读取成功后缓存。新 Worker start 后撤销停服识别并恢复正式读取；未知外部 thread、未经验证归属、非本次停服仍拒绝，原离线 Agent 无识别资格。没有清空继承的 operator thread，没有新增破坏动作或放松租约交接。
- 两项定向验收通过（19.78秒）：真实隔离进程覆盖两类停服窗口；未知外部、缺失已核身份、非本次停止均拒绝；重新启动后官方 Runtime active 再次阻断。
- 最小真实 old→new apply 明确传入原 orchestrator 的真实 thread ID，并断言收据含两种停止观察，130.51秒通过，工具字节从开始至结束未变。原 thread、Task/Run 全表哈希不变且无重放，网络绑定应用新第2代，后续真实任务正确完成，原离线领域未启动；Worker/daemon cleanup 均退出0。

## 证据与边界

证据目录 `/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w1/managed-operator-fix`。`real-mini01/evidence/mini-apply-command.json` 中实际 argv 的 operator thread 与 suite 原 thread 相同，结构化摘要记录了该交叉核验。真实链使用候选03 Go 二进制加最终工具私有副本、真实 daemon/Worker/SQLite/官方 Codex；模型上游与服务管理器为隔离夹具。此次保留继承身份的行为在明确 `--detached-child` 的独立进程中验证，没有声称真实宿主 systemd/cgroup 脱离已在本次实跑。

最终测试文件共34项，本提交只声明2项针对测试及显式 operator 最小真实链通过；candidate04全模式、失败恢复与大库门禁仍由V完成。未覆盖旧候选、未改V原mini脚本、未写正式环境或冻结ADR/历史报告。

## 下一步

- 根代理合流并冻结 candidate04。
- V 执行最终34项矩阵、真实全模式和1.25GB维护，按独立证据收口。
