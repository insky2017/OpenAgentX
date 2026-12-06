# W1：既有安装工件的私有权限边界

- 实现提交 `46953f031ee42de77a76428db86e5d8c9d927b45`，工具SHA256 `f5f591cc10b68343122879baa11f78890d64121f1390f1e53a926e3bd6997b47`。根代理正式check05在Web修复后定位到另一文件：现存CLI为0775、UID/GID1000、nlink1、无symlink，位于owned `.local`0700/bin0755下，字节仍为9a8994b0开头。证据为本批 `host-check05/permission-diagnostic.json`；旧摘要0755不当作当前事实。本次未执行host命令、未改宿主权限或服务。
- 提炼 `secure_existing_artifact`，仅供既有Web/CLI/rollout/verifier的读取、备份和替换/恢复目标使用：完整父链安全且有当前UID0700祖先，才允许当前UID组可写节点；world-write、symlink（含dangling）、foreign owner、未隔离祖先、可写多硬链接仍拒绝。没有旧兼容层或新增CLI参数。
- preflight、backup与restore删除入口使用同一窄校验；atomic_file的source始终严格，只有明确installed_artifact标记的工件target启用例外。候选、快照、DB、凭据及通用secure/RequirePrivate不放宽。新备份工具副本0700并严格校验，新安装/恢复CLI、rollout、verifier仍0755。
- umask0002下11项私有定向一次全过（62.36秒），开始/结束源码哈希一致。覆盖0700祖先/bin0755/CLI+rollout+verifier0775的完整check，全部文件mtime/mode/size零变化；backup源哈希/权限/mtime不变；apply→rollback成功，工件原SHA恢复并为0755，原离线Worker不启。缺私有屏障、候选/DB/快照组写仍拒绝。
- 同轮回归既有Web私有权限、Web切换/恢复、compact失败数据库恢复及原权限边界。foreign owner仅替换lstat UID元数据，其他路径、模式、symlink/hardlink均为真实隔离文件；未提权chown。此前真实mini不重跑、不冒充最终新SHA真实E2E，manager自动Restart/activating未覆盖边界仍有效。

证据目录 `/home/sky/.local/state/openagentx/validation/2026-12-06-rollout-dynamic-agents/w1/existing-installed-artifacts-fix`。最终文件共42项用例；本提交仅声明上述11项私有定向通过，正式candidate06原样主机check及V的新权限真实fixture仍待独立执行。冻结ADR、旧候选、历史报告原字节保留。

## 下一步

- 根代理合流并冻结candidate06，对原样主机做一次纯只读check。
- V按existing-permissions fixture核验最终候选，结合此前全模式/大库证据收口。
