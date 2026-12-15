# AGY 已有会话接管与发布前验收

产品提交 `87d7b36ae816feefa96c88f2d7fcb281e63fb81c`，树 `446b18e77988748673eac69aa8012278bc24a303`。延续 [ACP 执行底座](../2026-12-15-agy-acp/DELIVERY.md)，新增[本机管理员接管命令](../../../operations/agy-daily-workflow.md)。本报告覆盖候选和发布前检查，正式结果以独立运行收据为准。

## 操作范围

- 仅限本机同 UID 管理员使用控制中枢的 Unix Socket。预览时核对会话与两个目录，确认时核验当前版本、Worker 实例与代次、租约、网络、空闲和归属。远端入口、普通负责人和其他账号无此操作权。
- Worker 通过 AGY 1.5.31 的 `session/list`、`session/load` 和 `session/close` 核对历史问答与可用模型，不创建对话、不发问题。控制中枢再核验一次，以 SQLite 事务更新默认会话并记录接管事件。登记工作区、历史任务绑定及两段原对话各自保留。无数据库升级。
- AGY 的加载成功不能证明没有其他写入者。正式操作须先确认原会话已退出。本批另核对原生锁、进程打开的文件、会话哈希、步骤数及 WAL。官方列表刷新会重建摘要，实测可令两条摘要的状态变为空，时间变为末步时间，并出现 SQLite 辅助文件。两份历史主体 SHA-256 均与初查相同。未在真实业务会话内试发消息。

## 证据

私有目录为 `~/.local/state/openagentx/validation/2026-12-15-agy-acp-release/`。在此执行 `sha256sum -c proof.sha256` 可核对发布前快照。Go 1.22.4 构建，内嵌提交与产品提交相同，工作树标记为干净。

| 核验范围 | 结果和证据 |
| --- | --- |
| 候选 | `candidate/openagentx` SHA-256 为 `23a9751de407619070946add964bd112dbe1f2a7cf9618f7a6d8adb2eb27e133`，`candidate/oax-deploy` 为 `ac5bd3ca52e20b32331a7688c0ad09c5c799975c24840d306b7c70e7760048d5`。清单含 Web 与就绪检查器。 |
| 真实低价模型 | `l01/report.json`。隔离控制中枢和 Worker 通过官方 AGY ACP 使用 `gemini-4-hydrogen-low`。从另一目录的试验会话继续，首轮读取登记目录的随机标记，下一轮不使用工具准确回忆。两次均为 `resume` 和 `query_result_delivered`。 |
| 真实历史副本 | `h01/report.json`。仅在内存盘副本验证两次加载、回放与确认，模型请求和业务任务均为零。核对后清理临时副本。 |
| 真实 CLI 与协议夹具 | `f02/report.json` 验收错误目录、错误版本、错误前序会话和幂等。另在 `v02/report.json` 从已有任务绑定、无默认会话行的版本 0 切换到版本 1，再由 CLI 询问。前后两次任务各自成功，绑定指向不同会话，接管事件仅一条。 |
| 回滚与拒绝 | `TestAdoptAGYSessionFencesProofAndAtomicPublication` 和 `TestInspectAGYConversationNeverPrompts` 覆盖并发、授权、协议错误与事务回滚。发布协调脚本另用隔离模拟演练 6 条路径，含确认丢失后的只读核对和不重投，见 `rehearsal-02.json`。 |

## 复验与边界

- `go test -count=1 ./...` 通过 44 个有测试的包。新增并发回归后定向复测 SQLite 与 AGY 包通过。Go vet、旧路径发布门禁、Web 31 项及构建通过。9 份冻结 ADR 通过哈希核对。
- 开发中曾有未接好 CLI 入口的编译失败。双会话试验夹具首次用错关闭 ID，隔离任务返回 `uncertain`，修正夹具后在新库重测。原生锁探针先拒绝了空 WAL，后发现比对变量被覆盖，分开原件与副本字段后在有锁和无锁两种情况下均确认原件不变，见 `lock-*-03.json`。
- 发布工具首轮达到外层 360 秒超时，第二轮 51 项中 1 项受隔离环境 Go 依赖下载超时影响。显式使用本机 Go 缓存离线复测，5 项 schema 用例通过。完整复验 51 项通过（435.627 秒，退出码 0），见 `test-deploy4.log`。
- 只读预检核实 schema 8、8 个在线负责人和 1 个离线负责人。检查时唯一在途项为操作会话本身。按[受控发布流程](../../../operations/deploy.md)排空并验证候选后，仅为职业规划负责人更换适配器，检查模型、历史、网络和全员就绪。若接管回执不明，先查绑定与事件，禁止盲目重投。最终收据在私有目录的 `result.json`，其中 `deploy_receipt` 指向基础发布收据。仅 `status=verified` 表示两阶段完成。
