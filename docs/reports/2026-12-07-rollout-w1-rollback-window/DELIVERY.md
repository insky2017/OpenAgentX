# W1：坏候选恢复中的 Runtime 退出窗口

- 实现提交 `0525a67df8c60afe6bf9c6d42e5912b69ac48a91`，工具 SHA256 `ad09d2677cde33e20f212ac03a7da9384fe0df0b4e9a5a3e423c5c24288c0f99`。V `final-rollout05` 首失为坏 candidate 启动返回7后，旧 Worker 正在关闭官方 Runtime socket，回滚在0.29秒内遇到 FileNotFoundError，尚未还原工件；与Web叶权限问题分开处理，旧证据不改。
- daemon restart 的收据先记尝试与原服务，结束时分别记录 `command_succeeded` 和只读观察到的服务变化。失败命令若已停止旧 daemon，不伪标为成功；已验证受管操作者停服窗口只基于实际观察变化识别。
- daemon离线时的回滚门禁同时比较原MainPID与启动时间；端点未知只做有界只读等待，直到同一原服务inactive/MainPID0且启动时间未变，或原官方端点恢复idle。active立即阻断，PID/启动时间替换、持续未知均拒绝；不杀进程、不重放、不跳过随后正式offline租约交接。收据保存等待状态、原/观察身份和未知读取次数。
- 首轮3项定向中，两个短延迟子场景的回滚成功，但测试未命中已消失端点的窗口，覆盖断言失败；不重复拉长sleep碰运气，改为真实socket读取确实FileNotFound后才通知真实夹具进程退出或恢复。确定性复验3项全过（39.01秒），两种允许恢复路径都记录unknown_reads=1；另验证持续未知超时零还原/零Worker重启，以及同PID启动时间变化在active/inactive状态均拒绝。
- 单次真实旧基线→坏候选mini通过（130.97秒），显式原operator thread，最终工具从开始至结束字节不变。原发布保持exit1、error=`subprocess failed (exit 7)`、status=failed；rollback另记succeeded。实际/proc旧基线工件恢复为 `0a38235e97a39be6ccb887bfccc0acced59c365a8e0ba0f4bef50661c72c607e`，原thread、Task/Run全表哈希不变；新第2代完成正式网络test/publish/applied，后续真实Task仅1个RunAttempt，原离线领域未启。cleanup的Worker、daemon均退出0。

## 证据与验证边界

证据目录 `/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w1/rollback-runtime-window-fix`。真实mini使用有效manifest但二进制确定exit67的私有坏包，服务adapter返回7；未覆盖冻结candidate04。该次真实门禁读取时旧Worker已inactive，unknown_reads=0，不能冒称实际恰好复现了socket先消失的短窗口；该窗口由确定性真实进程/真实socket故障夹具证明。真实链包括隔离daemon、Worker、SQLite、正式API、官方Codex及/proc工件；模型上游和进程服务管理器仍为隔离夹具。

正式unit模板为Restart=on-failure/3s，private adapter不模拟manager自动重启或activating状态；本次不宣称覆盖该全过程，不引入服务策略改造，未知状态继续拒绝。首次正式上线需要Guardian人工兜底。这是未覆盖的manager边界，不作为通过项。

最终测试文件共40项，本提交仅声明3项确定性复验与单次真实坏候选mini通过；最终candidate05全矩阵由V执行。无正式环境写、无Go/RBAC/fencing修改、无冻结ADR或历史报告修改。

## 下一步

- 根代理合流实现并冻结最终candidate05，只做一次正式纯只读check。
- V执行最终矩阵并核对既有全模式/大库证据的适用边界，按独立结果收口。
