# AGY 会话初始化失败与 Worker 网络降级

2026-12-16，北京时间。**隔离验收通过，正式恢复和发布未完成。** 核对现场截至 10:25:27。产品提交 `b4e86d5ff1dd212b916d9e93c1815508667006f9`，树 `7e9709ce195133cc5ef16b6b3d6b370555b18476`，schema 8。

## 两个故障的时间线

- 12 月 15 日 23:01:18–19，七个 Codex Worker 重新登记后分别记录了 `network_binding.inherit_revalidated.failed`。旧发布工具等到 online 才能进入网络恢复，但网络校验失败已使这些进程降级，七域全部超时。此事早于两位新负责人加入和次日早上发问。隔离环境复现了地址变化导致指纹变化，现场缺少逐字段证据，无法确定最初变化项。
- 12 月 16 日 08:35:20–25，职业规划负责人的 AGY 1.5.31 连接成功，随后在初始化执行器时无法解析 `IdentitySection`、`UserInformationSection`、`UserRulesSection`。ACP 以消息文本返回警告并发出 `end_turn`，旧版将其当作答复，Run 显示成功，写任务保留 uncertain。未得到有效答案。08:00–10:00 控制中枢只查到一条对应指令，无法据此统计原生终端中的提问。
- 09:02:41 启动的目标 tmux 前台持有另一会话的锁。独占原会话副本、普通派生、恢复较早历史和批处理模式均能复现失败。BWG 独立出口排除连接重置后仍复现。未调整全局代理，未要求重新登录。
- 09:38 对 Identity 单次执行原地恢复。旧版网络测试通过，原策略修订号 13 → 14，实际应用报 `RUNTIME_HEALTH_FAILED`，75 秒后命令退出 1。已登记 Codex 0.177.4 与凌晨更新后的 0.178.0 不一致，构成后续恢复障碍，不能解释前夜的首次失败。未重试其他域。

## 修改与验证

| 提交 | 真实行为及验证边界 |
| --- | --- |
| `611d954` | 仅完整匹配 AGY 初始化诊断。无工具调用时失败，已有工具调用时保留效果待核对，禁止重放。`TestACPExecutorWarningIsNotAnAnswer` 覆盖分块警告和正常引用。 |
| `6768d93` | 恢复阶段允许核实仍有租约的降级进程，检查实例、代次、原会话、空闲状态和绑定版本，仍须通过完整就绪检查。版本变化在测试和应用前拒绝。`TestInheritNetworkRejectsReplacedCodexBeforeTestAndApply`、`test_degraded_network_recovery_precedes_readiness`、`test_local_network_failure_preserves_other_recovered_workers` 等通过。 |
| `b4e86d5` | 指挥台区分离线、网络待核验、运行受限和忙碌，识别历史 AGY 警告，不改账本。隔离 HTTPS + Chromium 153，390×844 和 1280×800 共 20 项检查通过。受控 ACP 进程用于浏览器测试，补充频道与历史告警使用浏览器夹具。 |

同一候选经隔离控制中枢、Worker、真实 AGY ACP 与 BWG 出口验证，仅用 `gemini-4-hydrogen-low` 和新测试输入。两份副本均通过历史查验。

- `check06/report.json` 原样副本在首次发问时复现故障。任务 `910a8422…` 与运行 `22739e9c…` 均失败，答复为空，只有一次 prompt。
- `check07/report.json` 仅从一次性对照副本的执行器配置移除三条旧引用，保留会话 ID、父子关系与原 82 步历史。任务 `c3645083…`、`8c122c38…` 在同一 Worker 连续正确作答，两次均为 `query_result_delivered`。该差异说明故障触发条件，不构成修改正式 AGY 存储的操作方案。
- 全仓 `go test -count=1 ./...` 44 个包通过，`go vet ./...`、旧路径发布检查、部署测试 52 项、前端 26 + 7 项及 PWA 检查、构建通过。首次网络夹具缺少模式字段，补齐后复验。首轮隔离验证遇到 UDS 路径、场景缓存及浏览器未生成回执，修正夹具与临时路径后以 `check05` 至 `check07` 验收。

## 工件与剩余门槛

私有目录 `~/.local/state/openagentx/validation/2026-12-16-agy-network-recovery/`。以 `observations02.json`、`check-only01.json`、`check05/browser.json`、`check06`、`check07` 与测试日志复核。目录内运行 `sha256sum -c SNAPSHOT.SHA256SUMS` 可核对 73 个文件。

| 文件 | SHA-256 |
| --- | --- |
| `SNAPSHOT.SHA256SUMS` | `f268d99a43ff9167e55ef53a88f636cf5e74282d0178ea75a255f7f2525f67e7` |
| `release/manifest.json` | `c595d681613a9b5091358f07ef58a78002650ad37bff428dd42bb2194387b8fc` |
| `release/openagentx` | `44fcf4a7b836e8815be7fc8fad758a64c10ffc74f80cf4b30026526fcc20f3a3` |
| `release/oax-deploy` | `3d67aba78e1ebbc42f5381717e2565ca0bd091a1da7a075dcce37223a7c5d1d6` |
| `release/web/assets/app.js` | `ff9c45f35d750bc9f38b198d688d91dd24bb195b64bf99f5adb86e32067c2be2` |

正式只读预检退出 1，`safe_to_apply=false`。七个 Worker 仍在降级状态。控制中枢、Worker 进程身份、正式工件及 AGY 原会话保持不变，未重启、未部署、未重放业务。经用户确认后，先选择一个空闲域重新登记并核对原会话、绑定与就绪状态，再逐域处理。活跃前台暂缓。AGY 正式会话迁移需另行确认与验证，普通派生仍会继承故障。
