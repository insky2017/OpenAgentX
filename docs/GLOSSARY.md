# OpenAgentX 术语表

本表仅统一文档和沟通术语。代码中的包名、CLI 子命令及协议字段（如 `agent_id`、`worker`、`runtime`）保持向后兼容，不作破坏性重命名；术语调整不改变权限或已实现的适配能力。

## 架构全景

**1 个 Guardian（系统看护） + 1 个 Control Plane（控制中枢） + 1 个 Orchestrator（总指挥） + N 个 Domain Maintainer（领域负责人）**

每位 **Domain Maintainer（领域负责人）** 是一个固定的逻辑身份（含职责、工作区与持久记忆），落地时由 **Worker（后台） + Harness（执行底座） + Native Terminal（原生窗口 / 前台）** 三层组成。

领域负责人的身份不随前台窗口开关而改变；原生窗口是可按需打开的交互界面。

上图描述内置组织。[外部应用](operations/mcp.md)经授权后可与内置总指挥平级承担编排工作。可选的 Router（路由者）是独立的模型角色，负责匹配领域负责人和提出分工建议，派单由控制中枢核验并执行。

## 角色与组件

| 中文术语 | 英文术语 | 实现定位 | 职责 |
| --- | --- | --- | --- |
| 系统看护 | Guardian | [oaxops](../scripts/operations/oaxops)，独立于主系统之外 | 旁路运维手，专管 OpenAgentX 自身的升级、备份、重启与跨重启核验，避免自我升级自锁。 |
| 控制中枢 | Control Plane | `openagentx serve` / daemon | 持久化组织、身份、Task/Run 账本、Mailbox 与事件日志，对外提供 UDS/HTTPS API 与 SSE 实时流。 |
| 总指挥 | Orchestrator | [agents/orchestrator](../agents/orchestrator) | 面向用户的默认总入口，持有全局领域地图，拆解跨仓意图、派单协调并汇总结果，不直接改他域代码。 |
| 领域负责人 | Domain Maintainer | 逻辑 `agent_id`、`identity.yaml`、`ROLE.md` | 长期驻守单一业务仓的固定逻辑身份、职责边界与持久会话记忆；`agent_id` 是系统内业务寻址的唯一标识。 |
| Worker（后台） | Worker | `openagentx worker run`、[internal/worker](../internal/worker) | 24 小时常驻后台托管进程，替对应领域负责人守邮箱、接单排队、续约 lease 与转达中途插话。 |
| 执行底座 | Harness | [internal/runtime/](../internal/runtime/)（Codex / Claude Code / AGY / ACP） | 套在大模型外部、真正执行工具调用、沙箱读写与循环推理的底层 Agent 程序本体，可按领域插拔替换；具体接入能力见下方说明。 |
| 原生窗口（前台） | Native Terminal | `openagentx agent open <id>`（符合交互条件时默认）、`--native`、[internal/nativeterminal](../internal/nativeterminal) | 电脑端 tmux 中直连该负责人 Harness 的官方交互界面；本机 owner 具备 `console.control` 且配置本机 Codex 时，交互式 `agent open` 默认进入，`--web` 明确打开工作台。仅为目标 Agent 创建缺失窗口；退出只关前台，不影响后台 Worker 运行。 |
| 指挥台 | Command Center | [web/](../web/)（Web PWA） | 手机与桌面浏览器图形入口，用于随时找总指挥派单、查看全局进度、插话、审批与验收；操作受账号权限约束。 |
| 指挥台 CLI | Control CLI | [clients/oaxctl](../clients/oaxctl) | 与 Web 指挥台共用同一套 HTTPS API 与 RBAC 的命令行客户端（零依赖 Python 单文件），用于远端机器、Termux、脚本或外部 AI 查状态、派单与追问。 |

这里的 Harness 是执行底座的通称，ACP 是接入协议，不是大模型或独立执行程序。当前 [Worker 装配入口](../internal/cli/worker/command.go)接通 Codex、AGY 与 CodeBuddy，fake 仅用于测试；Claude Code 的描述符与 ACP 适配代码不代表已装配到当前 Worker。原生前台当前适用于 Codex，其他后端不能据此推定支持相同窗口、审批或沙箱能力；是否可用以实际装配、能力声明及验收为准。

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
