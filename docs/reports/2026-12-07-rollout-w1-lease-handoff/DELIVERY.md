# W1：租约交接与网络重核前置条件修复

- 实现提交 `59ff40a33068931a49aadf12f3f990c80c986e6c`，工具 SHA256 `bcd139c204684928254f914ed4a6600862fbd3811a8f48c40e8fb4d1a0514f08`。V `final-rollout04` 首失已定位：旧 Worker EOF 退出但有效租约仍阻止注册，立即启动的新 Worker 收到409；随后恢复代的原始 Runtime healthy，但 Console 因网络绑定尚未应用当前代投影 unavailable，工具的 healthy 前置形成循环依赖。
- 每个原在线 Worker 改为 stop→同旧 instance/generation 正式 offline 且服务 inactive→单次 start。等待有界，保留所有任务与存活 Runtime 排空门禁；有效租约超时、身份并发改变或服务自行恢复均拒绝启动，不强制回收、不伪造 release/fencing、不重试未知注册。apply、失败回滚与 compact 恢复共用交接函数，收据逐阶段保留原身份和时间。
- 新代须正式 online、instance 改变、generation 递增，实际官方 Runtime 必须空闲；随后由正式网络 test 验证原始健康，完成 publish/applied 后仍要求 Console healthy/readiness。隔离夹具现准确模拟网络未 applied 时 health=unavailable，避免以错误投影掩盖循环依赖。
- 最小真实链通过，139.80 秒：真实旧 daemon/Worker→候选03 Go 二进制及最终新工具，只做一次 apply。旧代17:44:13进入等待，租约17:44:33到期，17:44:43经正式 API 确认 offline 后只 start 一次；17:45:06新第2代就绪。正式网络 test/publish 生成 revision2/policy2 并 applied 第2代；原 thread、Task/Run 全表哈希保持，随后真实 Task 正确完成，原离线领域未启。旧代 released 事件为0，未伪造正常释放证据。上述时间为收据 UTC。
- 最终生产源码冻结后8项定向验收在 umask0002 全过（146.61秒、开始/结束哈希一致），覆盖只读、租约延迟/超时零start、首次升级、坏候选恢复、未知网络POST/并发CAS、压缩失败回库与历史回滚不退DB。随后仅新增并通过“等待期旧身份被替换，零start”故障测试；生产工具未再变，字节与真实链使用副本完全相同。最终测试文件共32项，未宣称本提交完整32项矩阵已通过。

## 证据与边界

证据根：`/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w1/lease-handoff-fix`。`real-mini01/evidence/mini-apply-suite.json`、脱敏收据、`real-proof-summary.json` 和测试日志分别保存实际效果、租约/网络阶段及定向回归。真实依赖包括 daemon、Worker、SQLite、正式 API、官方 Codex app-server 与真实 `/proc` 运行工件；模型上游和进程服务管理器为隔离夹具。真实链只覆盖一次旧→新 apply 与后续任务，未代替所有模式、坏候选真实回滚或1.25GB维护。候选03只复制到本批私有目录并替换工具/更新其哈希，未覆盖冻结候选。

最小链 cleanup 的 Worker、daemon stop 均退出0；清理后两代 Worker 正式状态均 offline。无正式环境写、无Go/RBAC/fencing改动、无冻结ADR或历史报告修改。独立 V 的最终 candidate04 完整模式/大库门禁仍待完成。

## 下一步

- 根代理合流实现，冻结 candidate04，保留旧候选。
- V 完成最终32项矩阵、真实全模式/失败恢复与大库验证，再据证据收口。
