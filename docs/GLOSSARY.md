# OpenAgentX 术语表

本表仅统一文档和沟通术语。代码中的包名、CLI 子命令及协议字段（如 `agent_id`、`worker`、`runtime`）保持向后兼容，不作破坏性重命名；术语调整不改变权限或已实现的适配能力。

## 架构全景

**1 个 Guardian（系统看护） + 1 个 Control Plane（控制中枢） + 1 个 Orchestrator（总指挥） + N 个 Domain Maintainer（领域负责人）**

组织成员按职责分工，用 `agent_id` 联系彼此。控制中枢核验权限，把消息存入收件方的邮箱。**Worker（后台）替绑定的 Agent 领取消息，交给 Harness（执行底座）处理，再向控制中枢回报结果。** 如何调用不同的 Harness，由 Worker 内的 Adapter（适配器）处理。

领域负责人是组织成员，Worker 是为其收发消息的常驻程序。重启或迁移 Worker 不改变负责人的身份和职责。Native Terminal（原生窗口 / 前台）供人按需打开，关闭窗口后后台仍能接单。

[外部应用](operations/mcp.md)经授权后可与内置总指挥平级承担编排工作。可选的 Router（路由者）是独立的模型角色，负责匹配领域负责人和提出分工建议，派单由控制中枢核验并执行。

## 角色与组件

| 中文术语 | 英文术语 | 实现定位 | 职责 |
| --- | --- | --- | --- |
| 系统看护 | Guardian | [oaxops](../scripts/operations/oaxops)，独立于主系统之外 | 旁路运维手，专管 OpenAgentX 自身的升级、备份、重启与跨重启核验，避免自我升级自锁。 |
| 控制中枢 | Control Plane | `openagentx serve` / daemon | 维护组织关系和成员目录，核验谁可以向谁发消息，保存各成员的邮箱（Mailbox）、任务状态、结果和事件记录。 |
| 总指挥 | Orchestrator | [agents/orchestrator](../agents/orchestrator) | 面向用户的默认总入口，持有全局领域地图，拆解跨仓意图、派单协调并汇总结果，不直接改他域代码。 |
| 领域负责人 | Domain Maintainer | 逻辑 `agent_id`、`identity.yaml`、`ROLE.md` | 长期驻守单一业务仓的固定逻辑身份、职责边界与持久会话记忆；`agent_id` 是系统内业务寻址的唯一标识。 |
| Worker（后台） | Worker | `openagentx worker run`、[internal/worker](../internal/worker) | 领取绑定 Agent 的消息，按任务和会话归属转交给执行底座，回报结果或无法完成的原因。空闲时由程序等待，无需唤醒模型。 |
| 适配器 | Runtime Adapter | Worker 内的 [AgentRuntimeAdapter](../internal/runtime/contract.go) | 把统一的执行请求转换为具体底座的调用，按其能力启动或续接会话、传递输入、处理取消和审批，再把事件与结果转换回来。 |
| 执行底座 | Harness | Codex、AGY、CodeBuddy 等 | 在工作区内调用模型和工具完成实际工作，管理自身的会话与执行过程。 |
| 原生窗口（前台） | Native Terminal | `openagentx agent open <id>`（符合交互条件时默认）、`--native`、[internal/nativeterminal](../internal/nativeterminal) | 电脑端 tmux 中直连该负责人 Harness 的官方交互界面；本机 owner 具备 `console.control` 且配置本机 Codex 时，交互式 `agent open` 默认进入，`--web` 明确打开工作台。仅为目标 Agent 创建缺失窗口；退出只关前台，不影响后台 Worker 运行。 |
| 指挥台 | Command Center | [web/](../web/)（Web PWA） | 手机与桌面浏览器图形入口，用于随时找总指挥派单、查看全局进度、插话、审批与验收；操作受账号权限约束。 |
| 指挥台 CLI | Control CLI | [clients/oaxctl](../clients/oaxctl) | 与 Web 指挥台共用同一套 HTTPS API 与 RBAC 的命令行客户端（零依赖 Python 单文件），用于远端机器、Termux、脚本或外部 AI 查状态、派单与追问。 |

当前 [Worker 装配入口](../internal/cli/worker/command.go)接通 Codex、AGY 与 CodeBuddy，fake 仅用于测试。ACP 是接入协议，AGY 可通过 `agy-acp` 使用它。通用 ACP 适配器与 Claude Code 描述符尚未接通当前 Worker。原生窗口目前适用于 Codex，审批、取消和沙箱能力以各底座的实际支持情况为准。详见[消息如何交给执行底座](ARCHITECTURE.md#执行与显示)。

## 人类与外部调用角色（RBAC）

以下是账号权限角色，与上面的组织职责、运行组件分别定义；命名本身不会赋予额外权限。

| 协议角色 | 中文名称 | 权限边界 |
| --- | --- | --- |
| `owner` | 管理员 | 管理账号、身份与系统配置，具备管理、观察和任务控制权限；具体操作仍须通过正式鉴权入口。 |
| `operator` | 操作员 | 可观察、派单、追问、取消任务、作审批决定及结果验收；不具有 `owner` 专属管理权限。 |
| `caller` | 指挥调用者 | 具有 `viewer` 的只读观察权限，且仅能向 `orchestrator` 派单或向其任务追问，派单不得带 `new_session`；不具有通用 `operator` 权限，不能取消、审批、验收或管理模型、网络及其他 `owner` 接口。 |
| `viewer` | 只读观察者 | 查看身份、专家和任务状态、任务结果及普通 SSE 事件流；不具有任务控制或管理写权限。 |

权限由服务端 RBAC 与目标归属校验执行。指挥台和指挥台 CLI 共用该边界，不能通过换入口绕过。

使用入口见[仓库首页](../README.md)，架构资料见[文档索引](design/README.md)。
