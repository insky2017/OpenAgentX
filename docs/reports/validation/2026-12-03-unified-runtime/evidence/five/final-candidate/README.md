# 修正工件的五域上线与实际发布问答

正式 schema 7 与 SHA-256 `5c086066c89f4104357bd7b9b784625f0bcf493472e40f404f67df5d30b77452` 上验证了普通 Worker 重启后的实际接单、原 thread 执行、跨仓子咨询与最终答复。

| 领域 | 滚动前 → 发布验收代次 | 原 pane | 结果 |
|---|---|---|---|
| Identity | 25 → 26 | @30/%103，%170 原进程保留 | 原 thread 直连，可接单 |
| Voice | 25 → 26 | @52/%172，%173 原进程保留 | 原 thread 直连，可接单 |
| Rhythm | 23 → 24 | @28/%164 | 原 thread 直连，可接单 |
| Pay | 27 → 28 | @27/%154 | 原 thread 直连，可接单 |
| 总指挥 | 39 → 40 → 41 | 继续无专属 pane | 普通重启后在原 thread 执行发布查询 |

- 五域在各自原生前台、队列、后台终端和 Task/Run 空闲时逐个排空。五个正式 stop 回执均只应用一次。重开后逐个核对了实际可执行文件 SHA、权威 session、worker/网络绑定、独占 writer 和真实前台。Identity 初次观察发生在新代次启动过渡期，随后在同一实例重新读到 online/healthy。[逐域操作](operations.json)
- 总指挥 G40 具备已登记的网络基准，普通 systemd restart 后 G41 自动就绪。期间没有调用 owner resume。Journal 3089115 关联了 G40、G41 的工作实例；正式 CLI 与 Attach 均回报「可开始工作」。20:59:49 与 21:01:01 的两个样本相隔 72 秒，五域原 thread 与前台进程、兄弟 pane、内核 writer 保持一致。[重启回执](normal-restart.json) · [正式双采与门禁](readback.json)
- Pay 独立 ask 的 request ID 为 `73686d32-0967-4e0b-b579-05114ef90819`。总指挥另行发起的发布查询 `task-67f232bd-93a4-401d-a8ec-800dd35c75d7` 只有一个 Run `run-19c26956-18c2-4632-aa5d-9591c5e28d3a`。G41 在原 thread 生成新 turn，其工具 stdout 实际包含成功的 Pay、Rhythm 两个 request ID 和各自 answer，最终正式 Run 正文与原生答复一致。独立源码验证了 Pay 的 InboxEvent 字段及 ReceivedAt 类型、Rhythm 的 event_id 查询键、payload_hash 比对列和 SHA-256 计算。上一工件的 uncertain 仍保留原 Task、原单 Run 和版本。五域历史集合仅增加了本次验收的单 Task/Run。[正式问答与源码核对](release-queries.json)
- 21:03:59 的六域门禁按独立母体交接时点记录。此时上表五域均在线可接单，母体 OpenAgentX 和 Quote 离线，六域门禁返回 1。母体交接完成后的核验由发布总报告接续。[现场状态](readback.json)

[私有原始文件哈希](raw-sha256.json)可按批次目录反查，公开文件可通过 `sha256sum -c SHA256SUMS` 复核。
