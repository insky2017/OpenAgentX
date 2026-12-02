# Codex 原生终端直连与故障恢复

`openagentx agent open <id> --native` 在本机核对 owner、Worker、Unix 对端和原 thread，再启动官方 Codex。人在终端输入的内容直接进入 Codex；Web、API 和 `dispatch` 创建的工作仍走 Task/Run 与 Mailbox。需要旧版受管视图时可显式使用 `--bridge-legacy`。[操作指南](../../../operations/codex-agent-entry.md) · [方案](../../../plans/2026-12-03-native-direct.md)

## 隔离验收

- 在正式 v6 daemon 工件和官方 Codex 0.173.0 下，真实 PTY 的前台任务持锁 12.004 秒，期间后台保持 queued、零 Run。释放后，前后台分别拿到独立 turn，各执行一次。前台模型设置通知经正式 API 按版本写回。[11 项门禁、原生回执与复核命令](evidence/pty/README.md)
- 空的官方队列有时会在 `queue/add` 时直接消费。Worker 将 Run ID 与新 turn 首条用户消息的 client ID 和完整输入比对；身份不明时保留不确定结果。官方接口无法把模型、权限配置与排队合成同一事务。适配器在入队前检查冻结设置，并在观测到影响派单的竞态时保留不确定结果。[真实队列协议与复现](evidence/admission/)
- 隔离故障共 4 个 Task、4 个 Run。旧执行保留 uncertain；忙时恢复被拒，writer 释放后，确认与重复确认返回同一回执。新 app-server 使用原 socket 地址，重新打开官方 PTY 能在原 thread 实答，新派任务也成功。本次重连验证使用重新打开的 TUI。[PTY 及任务证据](evidence/pty/observations.json) · [Linux 进程锁和并发确认](evidence/recovery-os.log)

## 工件与检查

正式 CLI 和本批切换的 Worker 使用 `9a5121c` 的 schema v6 构建，SHA-256 为 `15e651355fc8ce970f655aa5e5540781b549ca3944d3b4696a9b7fd0c785e534`。从记录的 360 份源文件独立重建并比对了安装字节。正式 daemon 保持原进程、schema 6 与 `ba9f0b6f…` 工件。[源码清单](evidence/release/source.json) · [重建命令](evidence/release/rebuild-v6.py)

发布门禁、相关 Go 包和全仓 vet 通过。全仓 Go 测试仍有此前登记的 Console 刷新失败 `review detail did not refresh`。首次隔离候选未识别官方 socket 别名，下一版 main Worker 与 v6 注册格式不同；两次均在创建任何 Task 之前退出。正式验收使用 v6 候选。v6 定向测试首次缺少测试用 YAML，补齐仓库夹具后通过。[检查和已知失败](evidence/release/verification.json) · [隔离首次失败](evidence/pty/observations.json)

`main` 的 `3b76472` 另行验证了 schema v7 的会话交接兼容性。打开的直连终端持有原会话读锁，Worker 在新 thread 正式发布后切换订阅。真实 SQLite、Worker HTTP 接口和并发测试通过。本机安装仍采用上述 schema v6 工件。[v7 源码验证](evidence/v7-session-publication/)

## 正式切换

本机 `openagentx status` 返回 0。7 个登记 Agent 中 6 个在线，Quote 保持离线。正式 daemon 仍为 PID 989491，Web 匿名读取总览返回 401。

- Identity G24、Voice G24、Rhythm G22 在原 pane 直连官方 Codex。总指挥 G37 在上一代成功问答的原 thread 上常驻，手机端默认进入总指挥频道。Identity 与 Voice 的窗口名随绑定调整为领域 ID，原 pane 及同窗其他 pane 保留。相隔 105 秒的两次正式采样核对了进程、writer、thread 和历史 Task/Run。[逐域工件与窗口](evidence/rollout/README.md) · [两域源码问答与手机读回](../2026-12-03-step3-orchestrator/DELIVERY.md)
- Pay 的专属 app-server 在 `account/read` 超时，两个直连终端及一次旧 Bridge 都在恢复 thread 前退出。相同版本、账户和配置的隔离对照中，使用原终端回环代理才取得账户。现按原网络配置回退，G25 运行固定的旧工件 `ba9f0b6f…`，原 `@27/%154` 通过官方 Codex 接回原共享宿主，5 个 Task、5 个 Run 的状态和版本一致。后续切换须先解决 Pay 登记网络到 Codex 账户的连通性。[隔离网络对照](evidence/rollout/account-network-comparison.json) · [回退与持久配置](evidence/rollout/operations.json)
- 本次操作本身正在 OpenAgentX 的原 thread 执行。已启动独立用户服务 `oax-native-self-20261203.service` 等待指定 turn 正常结束。只有再次确认空闲、零队列、准确 writer 与原 `@8/%83` 后，才会把单域维护事件交给 `oaxops`。挂单时母体 Worker 仍为 G23，实际切换结果以本机交接目录中的 `maintenance-result.json` 和 `result.json` 为准。[挂单时的系统回执和目录](evidence/rollout/self-handoff-armed.json)

排查终端网络时，一次范围过宽的本机 shell 配置搜索让无关别名中的疑似凭据出现在私有工具输出。已停止该搜索。仓库证据只收录筛选后的字段及哈希。
