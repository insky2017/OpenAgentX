# 常驻会话 ask：实现与隔离验收

- 当前状态：实现与定向验收完成，**最终工件完整路径验收受阻，未部署、不可交 oaxops 上线**。三次全新夹具的失败 turn 均观察到 Runtime 模型请求 HTTP 429 后未在验收预算内完成，不能以延长等待或旧工件证据记为 PASS。schema v7 无迁移；正式 daemon、Worker、前台、配置和单元均未变更。
- 来源：基线 `9929794fa7a01056d425d76a175d008157a4af3d` 加当前工作区产品改动，尚未提交。候选构建时工作树尚未提交，内嵌 VCS 信息不是最终提交号；204 项实际编译输入的 SHA 清单见私有 `build-manifest.json`，已逐项与交付源码匹配。
- 最终候选：`~/.local/state/openagentx/validation/2026-12-04-resident-ask/openagentx-candidate`。
- 最终 SHA-256：`10bbbea841b733b219a8cac2d12cadc915ea0f9584bec819045fa712f7d40787`。
- 本次任务 `task-4a92cf78-fe63-4fd9-a033-443bf03ee29c` 及总指挥父任务 `task-075a00dd-2d4e-4c7b-9b7d-814566d4c72e` 已经正式 `task show` 只读核对；保存快照时两者均为 running，未新派正式行动任务。

## 改动与安全边界

| 位置 | 实际效果 |
| --- | --- |
| [CLI](../../../../internal/cli/fleet/ask.go)、[控制面](../../../../internal/controlplane/command_service.go) | 正式 Task API 提交 `intent=query` 并同步等待完整终态答案。保留输入、`--from`、时限、JSON 和 stdout/stderr 契约；没有临时 Runtime 或旁路 fallback。 |
| [准入事务](../../../../internal/persistence/sqlite/inquiry_repository.go)、[Task 写入](../../../../internal/persistence/sqlite/task_repository.go) | 同一事务核验有效目标、当前 Worker/lease、online、暂停命令、Backend/网络、主会话；忙时排队，拒绝时不留 Task/Mailbox/事件。复用 `readAgentSession` 的 managed/历史绑定回退，`agent_sessions` 无行且 version=0 也可正常执行。 |
| [Runtime 环境](../../../../internal/runtime/codex/adapter.go)、[Worker 接入](../../../../internal/cli/worker/command.go) | 实际工具环境携带来源、控制 socket 和实时上下文路径。每次 ask 读取已有原子 `state.json` 的当前 Task/Run；服务端再次核实，旧 parent/Run 拒绝。逐轮环境不能靠启动时固定 Task ID。 |
| [取消事务](../../../../internal/persistence/sqlite/control_input_repository.go)、[HTTP 路由](../../../../internal/api/panel/handler.go) | 自问及完整活跃祖先链环路 HTTP 409。仅同 UID local-peer owner 可用 inquiry；Web owner 也不能使用此标记。超时仅按 queued+版本+无活跃 Run 三重条件撤单，running 不被中断。 |
| [总指挥职责](../../../../agents/orchestrator/ROLE.md)、[Skill](../../../../skills/oax-ask/SKILL.md)、[方案](../../../plans/2026-12-04-resident-ask.md) | 明确常驻会话、离线拒绝、忙时排队、循环等待保护和超时查询方式。移除源码中的 codexask/ask service 旁路及旧单元模板；线上旧单元未动。 |

只读是标准提示词的软约束，**不提供 OS 级写入阻断**。目标使用其现有工作区、角色、模型和常驻 thread；原生前台需已打开才能实时显示。普通派单和原有续办语义保持。

## 工件与真实验收一一对应

原始证据根目录：`~/.local/state/openagentx/validation/2026-12-04-resident-ask/`。以下均为隔离 daemon、两个真实常驻 Codex Worker 和官方 TUI，不是正式业务域。

| 实际工件 SHA 前缀 | 对应记录 | 已证明范围 |
| --- | --- | --- |
| `b6129b6b…`，保留为 `openagentx-e2e01` | `real01/evidence-recheck/result.json`、各 Task 快照及 PTY | 原 thread 上读取事实及旧上下文；实际工具内 A→B 嵌套；busy 排队执行；queued 超时撤单且零 Run；running 超时后原 Run 正常完成；未知目标/自问非零且 stdout 空。 |
| **`10bbbea8…`，最终候选** | **`real01/evidence-final/result.json`、`nested.json`、`nested-chain.json`、`native.pty.txt`** | 用最终候选新建隔离测试，实际 A→B 嵌套返回 `FINAL_CONTEXT_OK RESIDENT_INQUIRY_OK OAX_RESIDENT_MEMORY`；第二轮准确关联新父任务；stdin、JSON、旧 orchestrator 环境值均走正式控制面；已打开 TUI 实时显示新回复。 |
| **同一 `10bbbea8…`，三次全新完整夹具** | **`real02`、`real03`、`real04` 的 `evidence/result.json`；`runtime-trace-full-attempts.json`** | 正常问答、嵌套、忙提示及 queued 超时撤单有真实证据；后续模型 turn 未完成，完整流程失败。三次均未走到独立 running-timeout 用例，不得视为最终工件完整 PASS。 |

最终候选相对上一份 `b6129b6b…` 补齐**排队 stderr 提示与幂等 busy 回执**，并收窄 HTTP 错误码变更范围，前两项正是用户点名的验收项。最终源码的事务/CAS/HTTP 回归通过；最终 SHA 的定向真实补验通过，完整路径尝试及缺口单列如下，不借用旧 SHA 的完整 PASS。

最终真实父子链：

- 父 Task `task-d021fd80-10a8-4315-bd68-c713b3b74680`，Run `run-00f8ac79-021c-4e11-912d-76fb0874a56d`，原 A thread `01a23ffb-81a8-7311-b495-4b5b57521431`，turn `01a24009-9a5a-74f2-a5a7-163e1df52c86`。
- 子 Task `task-8ee2e6c4-2078-4a1d-a66b-1e5e229899f6`，Run `run-90a77d8e-9a2d-4aee-a5f5-502227995a93`，原 B thread `01a23ffb-f649-73a1-8b78-912fbd8f6cc5`，turn `01a24009-b903-7122-b4da-57dabd5d834d`。
- 两者 succeeded。隔离库始终 schema 7，`agent_sessions` 仍 0 行；已有事实文件未改变，所有自建进程已退出，私有认证副本已删除。

Codex 实测 `0.174.0`，模型 `gpt-6-astra/high`，`approval_policy=never`、`danger-full-access`。协议探针确认 queue/start 和 settings/update 未提供逐轮 shell 环境参数，因此采用已有原子状态文件的动态上下文；不是修改正式 Codex 配置。

## 最终工件完整路径补验

三次均使用仓内 [resident_ask_e2e.py](../../../../scripts/validation/resident_ask_e2e.py)、同一最终二进制、全新独立 DB/工作区/thread，没有重放前次任务：

| 夹具 | 实际结果与退出原因 |
| --- | --- |
| `real02`，正向 180 秒 | busy 主任务完成，后续排队询问取得独立 Run/turn；该 turn 无最终答复，CLI 到期只停止等待，未取消 running。夹具退出清理才中断它，保留 uncertain。 |
| `real03`，正向 180 秒 | busy 主任务未完成；后续正向询问一直 queued，到期 CAS 撤单，零 Run、stdout 空。独立 2 秒 queued 负向同样正确撤单。 |
| `real04`，正向 480 秒 | busy 主任务仍未完成；2 秒负向和 480 秒正向询问均输出“目标正忙，排队等待中”，到期正确撤单且零 Run。没有继续执行 running-timeout 用例。 |

`real04` busy Task 为 `task-e120f9ba-01b3-4f21-bb42-7e8f7d117d99`，Run `run-91f3dcb1-e0c9-4167-837b-447cb6420dda`，原 B thread `01a24025-6773-7881-884d-ee79de7e515f`，turn `01a24026-13ff-7d31-abe4-10a077deb4cb`。08:22:47 UTC 的官方 `codex_core::responses_retry` 日志记录 HTTP 429 与流断开重试；截至 08:30:48 UTC，rollout 仍只有输入，未见 assistant、工具调用或完成。因此不是已执行 `sleep 15` 耗时过长。随后隔离夹具退出才发出中断并留下 uncertain。

三次失败 turn 都有同类 429 记录，脱敏提取及原日志哈希见 `runtime-upstream-diagnostics.json`。证据只确认上游请求被拒和未及时完成，**不推断限流来源、配额或全部后续请求状态**。已停止盲目增加预算/重跑；24 条新测试 Task 的 Run/thread/turn 关联见 `runtime-trace-full-attempts.json`，每次失败保留。自建 daemon/Worker/app-server 均已退出，认证副本均已删除，见 `fixture-cleanup-final.json`。

### 等待时限的边界

当前冻结候选仍保留 CLI 默认 `3m`，本次只是将最后一次夹具的正向等待显式设为 `480s`，负向 `2s/4s` 不变，没有修改任务执行截止。CLI 到期仅撤销尚 queued 的本次询问，已 running 的任务继续执行。

针对用户关于等待时限的问题，建议后续让日常 CLI 默认等待终态，仅显式 `--timeout` 限制观察；网络请求保留短超时和有界重连，进度用正式事件或状态显示。测试则保留有限预算，失败就留证，不能无限等到一次成功。此处是建议，**未加入当前候选**；去掉等待上限也不能解决本次 429 阻塞。

## 自动检查、首次失败与未覆盖

- 七相关包 Go 测试通过：`internal/cli/fleet`、`internal/persistence/sqlite`、`internal/api/panel`、`internal/controlplane`、`internal/runtime/codex`、`internal/cli/worker`、`cmd/openagentx`。新 SQLite 集成另覆盖空会话表的 managed 绑定执行、停止命令、事务回滚、忙回执幂等和 queued→starting 撤单竞态；真实 UDS HTTP 测试覆盖自环/两层/三层 409 且零入队，Web owner 403、匿名 401。
- `go vet ./...`、`check-legacy-control-paths.sh --release`、systemd 模板检查通过；冻结 ADR-001..009 的九个文件字节未变。未修改 schema、Web 或其他仓库；未重跑全仓无关长测试。
- 最初编译/回归暴露过误改普通 CreateMessage 返回字段、普通续办被过宽祖先检查拦截、HTTP 错误码范围以及 umask 导致的旧夹具失效，均已收回或定向修正。最终新增撤单竞态夹具曾缺 `requested_by`，补齐后 SQLite 全包复验通过。原日志保留 `initial-tests.log`、`regression01..03.log`、`regression-final.log`；最后 SQLite 与检查回执见 `sqlite-final02.log`、`checks-final02.json`。
- 首次真实前台卡在 Codex 的 Hooks 确认界面而超时。原 Task 已成功，未重跑；只重开隔离 view 并选择不信任 Hooks，核实原回复，随后新建后续测试。首次失败保留 `real01/evidence/result.json`；协议无模型探针的 resume 因尚未产生 rollout 失败亦原样保留，不记作通过。
- 最终 SHA 尚缺完整路径通过及其独立 running-timeout 的真实成功回执；旧 `b6129b6b…` 的该用例通过，不能覆盖最终候选。尚未验证正式部署、正式六域切换、正式旧旁路退役及正式已安装 Skill 的新行为。安装件仍为 `6bb7dfd1…`；受限 `/proc` 导致部分正式进程 SHA 不可读，未宣称它们已升级。

## 待上线

1. **先解除完整真实验收阻塞，再申请正式切换。** 当前仅交付源码、冻结候选和失败证据，不发送维护行动。后续用户另行确认后由 oaxops 按[方案](../../../plans/2026-12-04-resident-ask.md)排空在途工作与旧 ask 连接，备份账本及工件，再统一切换 CLI、daemon、Worker；不能假定 daemon 重启时 Worker 进程自动保持。
2. 保持原 thread/pane，核对正式就绪、真实父子 Task/Run 和原生前台，再安装新 ROLE/Skill、撤销旧 ask socket/service。回退仅换工件与配置，不覆盖新账本，不重放 uncertain 工作。

完整结构化定位见 [summary.json](summary.json)，轻量报告和私有原始证据哈希见 [SHA256SUMS](SHA256SUMS)。
