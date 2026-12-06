# ask 进入常驻会话

> 状态说明（2026-12-06）：本方案已随产品 `a366f2d` 纳入宿主 schema v7 基线，见[发布流水](../reports/RELEASE-HISTORY.md)。下方“不安装”范围、退役顺序与门禁保留 12 月 4 日实施时的约定，不表示当前仍未上线；后续能力与运行边界见[现行架构](../ARCHITECTURE.md)。

范围：以持久 `intent=query` Task 取代临时 `codex exec` 询问。schema v7 无迁移；本批仅源码、隔离验收和候选构建，不安装、不改正式配置、不重启正式服务。

## 契约

- `openagentx ask AGENT QUESTION` 保留 `--from`、`--timeout`、`--json`、stdin 和 `@文件`。成功只向 stdout 输出答案；回执、排队和错误写 stderr。JSON 保留 request_id/target/answer，增加 task_id。
- 经同 UID 本机 owner 的正式 `/api/control/v1/tasks` 提交 `inquiry`；远程 Cookie/CLI token 不得使用该入口标记。服务端生成只读提示词，复用原 Worker、工作区、模型和主 thread。**只读为软约束，不是 OS 沙箱。**
- 入队事务核对有效身份、当前 Worker generation/lease、online、停机命令及已应用网络/Backend 健康；未就绪时不创建 Task、Mailbox 或日志事件。正常忙碌仍排原 Mailbox。
- 主会话选择复用 `readAgentSession`：显式 `agent_sessions` 优先，表无行时按既有 managed binding/已执行 session binding 回退，version=0 合法。在同一事务为新 Task 固定该 thread，不创建新会话。
- 来源来自 Worker 工具环境或 `--from`。控制面从当前活跃 Run 确定 parent，并拒绝旧 Task/Run 提示；完整回溯祖先任务，仅活跃祖先构成等待环路，目标命中返回 409。该约束在正式询问入队事务执行，不改变普通派单的续办语义。
- 等待截止/取消时，有限时回读并发出 `only_queued` CAS 撤单。事务同时核验 queued、版本和无活跃 Run。若已 running，只停止本地等待并返回 task_id，绝不强杀或重放。

## 常驻 Runtime 上下文

本机协议探测：`codex-cli 0.174.0` 的 `thread/queue/add` 与 `thread/queue/start` 没有逐轮环境参数；`thread/settings/update` 也没有 shell 环境参数。不能把首次 Task ID 固定进 app-server 进程环境。

Worker 在实际 app-server 与 shell tool 环境中提供 `OPENAGENTX_AGENT_ID`、`OPENAGENTX_SOCKET_PATH` 和 `OPENAGENTX_TASK_CONTEXT`。后者指向已有原子更新的 Worker `state.json`，每轮记录当前 task_id/run_id/state。每次 ask 重新读取，结束态不继承旧 Task；显式旧 `OPENAGENTX_ACTIVE_TASK_ID` 与当前状态不符时拒绝。服务端仍在入队事务核实当前 Run，省略 parent 也不能绕过解析。该信息不是权限凭证。

## 当批退役与上线门禁（历史步骤）

1. 用户另行确认后，由 oaxops 记录安装件 SHA、schema、原 thread/pane、当前任务与在途 ask。先停止旁路 socket 接收新询问；等已有 `openagentx-orchestrator-ask@*.service` 完成，不重放 uncertain 请求。
2. 六域安全排空后备份 DB/工件/配置，再统一安装候选 daemon/CLI/Worker，恢复原 thread/pane。当前 Worker 不保证 daemon 断连时进程内重连，因此不能声称仅换 daemon 即无中断。
3. 去掉旧环境 `OPENAGENTX_ASK_TRANSPORT`；旧值仍走同一正式 API，不访问旧 socket。同步部署本批 ROLE 与 Skill 后，禁用并移除旧 ask socket/service，保留历史 journal/验收证据。
4. 核验六在线域就绪（Quote 保持其原状态）、真实 ask 的 Task/Run/thread、嵌套 parent、原前台可见及失败不重发，再确认退役完成。

回退点：停止新接单，保留已经产生的 Task/Run，等运行任务结束再换回旧工件和对应配置。schema 不变，不回滚账本、不恢复旧快照覆盖新任务；若临时恢复旧旁路，明确它是旧独立沙箱语义，不能继续宣称常驻 ask 已上线。本批不执行这些操作。

## 验收边界

事务集成覆盖会话表空行回退、在线/离线/排空、祖先环路、缺省及旧 parent、busy Mailbox、幂等、回滚及 queued-only 竞态。真实隔离 daemon + Worker + 官方 Codex + PTY 另记录 task/run/thread/turn、工具环境和前台显示；以交付记录的实际结果为准，不以模拟测试替代 Runtime 证据。

## 与四项 UX 合流的收口约束

- `only_queued` 撤单与已 claim、尚未 Begin 的窗口必须安全交错。只有通过完整 Worker 凭据、租约、代次、归属核验，且审计证明该 Worker 的确领过这条现已取消的任务，才返回独立已处置结果；后台跳过该条继续接单，其他冲突仍拒绝。
- 准入时间在取得 SQLite 写事务后重新取值，避免等待写锁跨过租期。询问的 Backend、原 thread、resume 模式在 Begin 事务再次核验，不允许规划器降级到其他 Backend 的新会话。
- 询问提交与 queued-only 撤单保留持久幂等键，但关闭 HTTP 请求体重放和重定向。连接在提交后丢失回执必须返回不确定诊断，不自动重复写请求。
- 可用 `resident_ask_e2e.py --model-fixture` 将不稳定模型上游替换为本机确定性 Responses 服务。CLI、daemon、两个常驻 Worker、官方 Codex app-server、实际文件读取/嵌套 CLI/sleep 工具与 PTY 全部真实执行；该模式不证明公网模型质量或稳定性。每次使用全新目录和任务，按实际二进制 SHA 记录 queued、同一 Run 的超时前后状态及最终答案。
