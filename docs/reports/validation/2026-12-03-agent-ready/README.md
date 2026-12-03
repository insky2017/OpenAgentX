# 五域恢复正式接单与 Pay 直连

2026 年 12 月 3 日晚，正式 schema 6 与已安装直接版本 `15e65135…` 上的五域均通过 `agent resume --no-open`、CLI「可开始工作」及两次同 UID 正式 Attach 的 ready 核验。此记录对应后续统一 schema 7 切换之前的现场。[正式操作、绑定与前台两次采样](operations.json)

| 域 | Worker 代次 | 原生前台 |
|---|---|---|
| 总指挥 | 37 | 原无 pane，沿用原 thread |
| Identity | 24 | @30/%103 |
| Voice | 24 | @52/%172 |
| Rhythm | 22 | @28/%164 |
| Pay | 25 → 26 | @27/%154 |

Pay 的九项环境字段按显式授权取自原 oneaxe-pay.env，与当前 Rhythm 登记文件逐字节相同。核对代理为无凭据回环地址及账户 Codex 目录后，以 0600 原子替换空文件。确认两端空闲，正式暂停 G25、精确释放原共享宿主的目标 thread、还原其原归档状态，随后撤除上批仅 Pay 的回退实例覆盖。G26 使用上述已安装工件恢复原 thread 并取得独占 writer，原 %154 通过私有 socket 接回。其余四域执行 resume 后均保持代次和原前台。两项旧 ask 实例的 failed 记录通过精确 unit 名清除。[操作回执](operations.json)

单独的 Pay 问询返回了源码中 InboxEvent 的三个字段。另一次总指挥 query 生成一个成功 Run，同一 turn 的工具 stdout 中包含 Pay 和 Rhythm 两个成功 request ID 及领域答复。最终正式 Run 正文与原生 turn 的最终答复一致。按独立源码读回，Pay 的 InboxEvent 字段为 ID、RequestHash、ReceivedAt，Rhythm 在 service334_events 中用 event_id 查询并比对 payload_hash。证据只公开路径、字段、标识和内容哈希。[同一 Run 的调用、stdout 和答复核对](acceptance.json)
