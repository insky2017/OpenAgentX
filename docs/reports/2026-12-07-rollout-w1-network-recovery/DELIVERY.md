# W1：首次升级与恢复后的正式网络重核

- 实现提交 `b7c788596a748cfe055a066f8a1e49f91e3144ea`。V 在 `v/final-rollout03` 的真实旧 daemon-only 中发现：停止 daemon 导致未提交 Claim 长轮询 EOF，旧 Worker 按不确定写保护退出；恢复的新代缺少前代明确 released 证据，网络绑定不能自动继承。既有 inherit 安全要求未放宽，未改后端 API、数据库或 fleet 启用标记。
- apply 保留 daemon→逐原在线 Worker 的滚动顺序。先验证 daemon UDS/HTTP，再登记实际退出者并逐个恢复；每步仍检查全领域任务及存活 Runtime，新进工作会阻断后续动作。恢复需官方 attach 新 instance、递增 generation 与 backend healthy，原离线 Worker 不启动。
- 对本次重启的原在线 Worker，仅在既有绑定尚未 applied 当前代时调用正式 owner `mode/tests`→测试成功→`mode/publish`→当前代 applied。以 preflight 非敏感 mode/profile/policy/version 为基线，保持 inherit/direct 原选择并使用绑定 revision CAS；自成功 publish 后更新本次已知版本。缺绑定、named profile 或外部并发改版拒绝。自动回滚和维护恢复复用该路径。
- 幂等键由操作 ID、Agent、backend、generation 稳定派生；POST 未知或畸形回执记录 `*_uncertain` 并阻断本次后续网络写，不自动重投。正常 daemon-only 仍严格要求原 Worker PID/instance/generation，旧版不满足时原操作保持 failed，回滚身份变化如实记录。check 与 web-only 不写网络。
- 最终冻结源码在 umask0002 下 7 项关键复验通过，123.59 秒，开始/结束源码哈希一致：只读检查、旧 daemon-only 失败恢复后 apply、网络并发/403/未知 POST、缺失/named 绑定、坏 daemon 原在线恢复、压缩失败 DB 恢复及历史回滚不退 DB。更早 29 项迭代矩阵通过，但运行期间发生协议字段修正，不作为最终提交全组证明；全部原始记录分文件保留。

## 验收边界

证据目录：`/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w1/apply-network-fix`。测试使用真实隔离子进程、UDS HTTP、TCP HTTP、官方协议形状的 WS 模型和 SQLite 文件；网络测试/发布、业务调度由受控模型实现，不能替代真实 OpenAgentX E2E。Go 协议复核确认列表键为 `test_id`、等待状态为 pending/claimed，此修正已纳入最终冻结复验。最终29项全组、真实网络 Event Journal 与 Worker applied、1.25GB 副本维护由 V 在合流 candidate03 独立完成。本报告不宣称这些待验项目通过。

未写正式环境、未覆盖旧候选、未改冻结 ADR 或历史报告；本轮只提交工具、隔离测试与当前操作文档。正式首次升级推荐 apply；需要日志维护时使用 apply+compact。现有协议无全局准入冻结，收据仍明确 `admission_fence=false`。

## 下一步

- 根代理合流实现并冻结新 candidate03，保留 candidate02。
- V 完成真实旧→新 apply、正式网络重核、后续同 PID daemon-only、失败回滚与大库维护；按实际结果收口。
