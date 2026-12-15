# 离线事件账本维护

`openagentx admin compact-journal` 只回收可证明重复的旧式 `worker.heartbeat`，不清理任务历史。新版本的纯续租心跳只更新状态表；状态、健康或网络变化继续记账。当前命令要求 schema v8。旧库请先按[部署说明](deploy.md)单独升级。

## 使用

先备份并核对独立副本，再在获得维护授权、控制中枢已离线时操作目标库。本批仅隔离验证，以下示例不指向正式库：

```sh
# 默认仅预览，但仍要求可靠的离线独占条件。
openagentx admin compact-journal --db /absolute/private-copy/openagentx.db --json
# 确认删除；可选回收空闲页。
openagentx admin compact-journal --db /absolute/private-copy/openagentx.db --confirm --vacuum --json
```

命令要求现存 schema v8、数据库及目录由当前有效 UID 控制、存在有效本机 owner；不创建库、不迁移、不停止服务、不删锁。生命周期锁与 SQLite 原生持续独占锁共同排除新旧控制中枢或并发维护；无法取得锁即拒绝。`--vacuum` 必须同时指定 `--confirm`。若删除已提交而磁盘回收失败，退出非零并明确标注已提交阶段，不能当作完全回滚。

预览不改变持久业务行或日志行，但可能建立私有 `.lifecycle.lock` 及 SQLite WAL/SHM 旁文件；不是文件系统零写入检查。数据库须为单硬链接普通文件，拒绝符号链接。锁文件会保留，不能通过删除它来绕过维护门禁。

## 保留边界

- 只识别旧正式协议中完整的 `status` / `backend_health` 两字段心跳；须匹配已登记实例、主体和后端。未知格式、缺字段或异常时间原样保留。
- 新版本带 `heartbeat_format=2` 的有意义心跳不参与旧格式去重。
- 同实例连续同状态心跳仅删除中间重复项，首末、注册、状态变化及全局最高序号保留。任何非心跳或未知格式事件都形成保留屏障；短时间间隔只是额外保守条件，不据此推断历史租约长度。
- 所有非心跳事件，包括 Task、Run、Runtime、Mailbox、审批、会话、网络和权限事件，原字节保留。不会重排序号，也不会重置自增计数；已有 SSE `after_sequence` 水位可继续使用。
- 删除与 append-only trigger 的恢复在同一事务中完成，失败回滚；独占锁持续覆盖提交和 `VACUUM`。命令输出行数、最高序号、非心跳摘要及回收结果，不输出事件正文或凭据。

预览结果为零也可能表示旧数据不满足保守识别条件，不应放宽规则强行清空。完整设计与验证范围见[对话载入与账本方案](../plans/2026-12-06-dialogue-loading.md)。正式维护需另行核对备份、空闲排空、重启恢复与在线就绪，源码提交不代表已清理正式库。
