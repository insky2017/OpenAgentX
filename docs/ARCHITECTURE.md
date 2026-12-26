# OpenAgentX 现行架构

本页描述当前源码，术语见[术语表](GLOSSARY.md)。控制中枢、Worker 和 CLI 配套使用 schema v8。[发布流水](reports/RELEASE-HISTORY.md)记录各批次的安装事实。现有 v7 实例须经[显式离线迁移](operations/deploy.md#从-schema-v7-升级到-v8)才能切换。

## 组织与入口

**1 个 Guardian（系统看护） + 1 个 Control Plane（控制中枢） + 1 个 Orchestrator（总指挥） + N 个 Domain Maintainer（领域负责人）**

以上为内置组织。启用 [MCP 与内置 OAuth](operations/mcp.md) 后，已授权的外部编排者与内置总指挥平级，通过同一控制中枢跨入口接力。直接指定目标沿用 Command Service。可选的[路由者](../agents/router/README.md)仅提供建议，或为 `target=auto` 选择分工。控制中枢固化决定，逐项核验授权和目录，按任务回执恢复未完成的投递。业务执行和结果核验仍以原有 Task/Run 为准。

领域负责人由稳定的 `agent_id`、职责、工作区和持久会话标识。总指挥以 `openagentx agent list --json` 的实时目录为领域地图，按职责摘要、工作区、能力和 readiness 路由，常见六域表仅为参考；查事实用 `openagentx ask`，派发行动用 `openagentx dispatch`，汇总结果而不直接改他域仓库。机器通信通过结构化 API/RPC，不向 tmux 注入输入或读取屏幕来驱动任务。

| 入口 | 职责与边界 |
| --- | --- |
| `openagentx` | 本机日常使用、组织与后台管理、任务控制及原生窗口入口 |
| 外部编排者 / `/mcp` | 目录、直派、接力与结果验收。可选咨询和自动路由。账号管理、运维和高风险审批继续使用原入口 |
| Web 指挥台 / `oaxctl` | 共用 HTTPS API 与账号权限；查询、派单、插话、审批和验收按角色放行 |
| `oax-deploy` | 确定性的日常预检、升级、回滚与账本维护，记录结构化收据并核对运行工件 |
| `oaxops` / Guardian | 独立于控制中枢与 Worker 的旁路维护，处理需判断的疑难诊断、异常恢复与跨重启协助 |

## 动态目录与登记

本机 human owner 经 UDS 的正式 `agents/register` 接口热注册，CLI `openagentx agent create` 准备私有配置后调用该入口。Web/TCP、Agent Principal 和非 owner 角色不能调用这个入口，错误显式凭据不降级为本机免登。相同定义幂等返回，冲突不覆盖既有身份。新增负责人由用户审定后交本机 owner 执行，总指挥不自行创建身份或服务。

保留 Codex 原会话时，本机确认草案仅生成准备回执。初始管理员可在[指挥台](operations/codex-agent-entry.md#在指挥台确认)核对并交接这一份回执。控制中枢从本机读取定义，校验登录会话、本机身份、原写者和会话归属，登记事务内复核权限与唯一归属。登记和后台启动分步进行，启动失败后可沿用同一登记继续。密码恢复只允许[本机独立终端](../README.md#忘记初始管理员密码)执行。

`overview.agents`、Observe agents 和 `agent list --json` 在既有身份与 readiness 上附加安全目录信息：`summary`、`workspace_root`、`capabilities`。已提交的 `agent.created` / `agent.updated` 经 normal SSE 发布安全 agent 对象，指挥台即时合并并按 version 防止旧总览覆盖新目录。新频道的权限、排序、所选 URL 与草稿行为沿用现有契约；空态显示职责摘要。元数据事件不推定后台就绪，readiness 继续来自正式总览投影，断线通过总览和事件游标恢复。

## 执行与显示

**为什么保留 Worker？** 即使执行底座有发送消息的 API，系统仍需判断会话何时能接单、补充消息该交给哪一轮、答复对应哪项任务。Worker 在能访问工作区的主机上常驻，负责这些工作。控制中枢统一管理组织关系、权限和邮箱，发送方始终按 `agent_id` 联系负责人。

以总指挥通过 `openagentx ask` 向 `pay-service` 询问付款通知为例。

1. 控制中枢核验权限和目标状态，在同一事务中保存问题、任务和邮箱待办。此时只确认问题已入队。
2. 支付负责人的 Worker 领取问题，通过适配器交给该负责人的主会话。若 Codex 前台正在工作，新问题排队等待。
3. Worker 把答复或失败原因报给控制中枢，`ask` 将结果返回给总指挥。若断线后无法确认是否执行，保留 `uncertain`，避免重复投递。

使用 Codex 时，Worker 和原生窗口可以连接同一个会话。

```mermaid
flowchart TB
  UI[指挥台 Web / oaxctl] -->|HTTPS Session / CSRF| CP[控制中枢 daemon]
  CLI[本机 openagentx] -->|Unix Socket| CP
  CP --> DB[(SQLite 状态 / Task / Run / Mailbox / Journal)]
  W[领域 Worker] <-->|领取消息 / 回报结果| CP
  W <-->|内置 Codex Adapter 调用官方 RPC| H[Codex app-server]
  NT[Codex 原生窗口] <-->|官方 resume --remote| H
  CP -->|快照 / SSE| UI
  G[独立 Guardian / oaxops] -. 授权维护 .-> CP
  G -. 授权维护 .-> W
```

**哪些职责可以随底座变化？** Worker 统一处理消息归属和结果回报，调用方式留给[适配器](../internal/runtime/contract.go)。Codex 默认由适配器启动专属 app-server，通过固定的私有 Unix socket 跨轮复用。若多个 Worker 共用一个 app-server，仍需验证身份隔离、会话归属和断线恢复。

[AGY](operations/agy-daily-workflow.md) 可用逐轮启动的 `agy-batch`，也可用 `agy-acp` 经 stdio JSON-RPC 交互。ACP 按控制中枢指定的会话新建或恢复，核对模型和推理档位，确认会话绑定后才提交问题。历史回放不计入本轮，首个有效执行事件推动 Run 进入 `running`。最终答复须来自本轮匹配的请求和会话，且收到 `end_turn` 并完成会话关闭。连接中断时不重复提交。保持会话历史依靠持久绑定，空闲子进程可以退出。

OpenAgentX 用 Task 标识一项工作，用 RunAttempt 标识一次执行尝试。Codex 用 thread 保存会话历史，用 turn 标识一轮执行。Worker 要把每次答复对应到原任务，不能把同一会话中另一轮的答复算作自己的结果。

原生输入直接进入 Codex thread，**不会自动登记为 OAX Task**。Web、`dispatch`、常驻 `ask` 等控制面入口才有对应的 Task/Run 账本。Worker 订阅官方 thread 状态与模型设置事件，前台忙时后台任务等待空闲，通过官方队列启动独立轮，避免把派单隐式插入前台当前轮。需要在指挥台追踪的工作应经正式任务入口提交。

原生打开前核对 owner 权限、配置、Worker、endpoint 与原 thread；已有窗口按受管身份、精确 pane 和进程来源核验。当前源码在交互条件满足时可默认原生打开并为目标创建缺失窗口，其他窗口不被接管；安装版本差异及操作步骤见[Codex 接入指南](operations/codex-agent-entry.md)。

## 任务、询问与一致性

- **纵向派单**：控制中枢持久化 Task、Mailbox、RunAttempt 与事件；Worker 领取并执行。单个领域 Worker 不隐式并发写同一主会话，不同领域可并行。
- **同步询问**：`openagentx ask <agent> <question>` 经本机正式控制面提交 `intent=query`，复用目标常驻 Worker、工作区、模型和实际主 thread，等待答案写 stdout。目标离线、暂停、排空或未就绪时拒绝且不入队；正常忙碌进入原 Mailbox。
- **嵌套与超时**：Worker 提供每轮更新的任务上下文，服务端在入队事务核对活跃来源和完整祖先链，拒绝自环或多层等待环路。等待超时只以 CAS 撤销仍 queued 且未运行的本次任务；已 running 则返回 task_id 停止本地等待，原 Run 不被强杀或重放。详见[常驻询问契约](plans/2026-12-04-resident-ask.md)。
- **只读边界**：常驻 `ask` 的只读是提示词软约束，不是独立 OS 沙箱。旧 `collaborate` / `external` 异步消息协议仍可用，其 roles、peers、凭据与结果续办不属于同步 `ask` 的前置条件，见[协作指南](operations/managed-collaboration.md)。

**记录服务于消息交付和追溯。** 经 OpenAgentX 传递的工作要能查明谁发给谁、是否已领取、执行结果如何，便于去重和故障恢复。过程展示和额外诊断按需提供，Worker 无需复制原生终端的全部对话或工具输出。

SQLite 状态表是权威读取源，Event Journal 用于审计和 SSE 回放。相关状态、Mailbox、RunAttempt、WorkerCommand 与事件在事务中保持一致，唤醒通知只加速读取持久待办。Worker 的身份、generation、lease、fencing 与任务归属共同约束写入；对提交结果不确定的请求不能因断线自动重放。

Worker 的纯常规续租在同一事务更新心跳和租约时间，不追加重复的 `worker.heartbeat`；状态、健康、网络绑定等变化仍留事件。Web/Console 低频读取权威投影更新租约显示，不把“未收到心跳事件”判为掉线。历史心跳回收只由[离线维护命令](operations/journal-maintenance.md)显式执行，保留状态锚点、全部非心跳事件与最高序号；日常服务不自动清理账本。

取消与审批绑定具体任务版本、Run 和有效期，失效的控制消息不能转用到下一轮；取消不撤销已经发生的文件或外部副作用。`uncertain` 保留待核验事实，执行成功也不替代独立业务验收。

### 如何确认运行和交付

- Worker 领取后，Run 可暂处 `starting`。执行底座给出属于本轮的可信证据后，控制中枢才把 Run 改为 `running`，同时写入 `run_attempt.running`。心跳、收到提示词、仅有连接成功均不算执行证据。
- Worker 的关键写请求和回执同事务提交。丢失响应时按当前实例、代次、操作类型、序号和正文摘要核对。核对期间暂停接单，继续在原租约内续租。控制中枢可在事务中封住迟到的原写请求。核对失败须保留不确定性。
- 本机 Worker 换代后自动按已生效的 `inherit` 或 `direct` 策略复验当前执行底座与网络。控制中枢按租约、实例、代次和绑定版本确认结果。复验期间暂停领取业务任务，控制指令仍可接收。失败时退避重试。命名网络配置仍须按原授权流程应用。
- [MCP 任务查询](operations/mcp.md#判断是否已开始是否交付)分别报告运行阶段、终止证据、完整答复和业务效果。原生中断后，显式续办产生新任务，原终态保持不变。[实施与恢复边界](plans/2026-12-15-reliability.md)

## 认证与权限

| 通道 | 认证与有效期 |
| --- | --- |
| 默认本机 CLI / overview | 经私有 UDS，内核 `SO_PEERCRED` 证明与 daemon 同 UID 后取得本机 owner；无需 `credentials.json`。跨 UID、取证失败和 TCP 不适用；显式错误凭据不会降级免登 |
| 显式 CLI 凭据 | 保留 installation-bound token、scope 与期限检查；与默认同 UID 免登分开 |
| MCP | 仅接受绑定规范资源的 OAuth Bearer。owner 或 operator 通过 Web 登录后逐应用授权 `oax.full`。访问令牌 15 分钟，轮换刷新令牌 30 天，支持单独撤销 |
| Web / `oaxctl` | 密码登录、Session Cookie、RBAC、写请求 CSRF 与幂等；滑动窗口 14 天（336h），剩余不足 12 天（288h）时经 `POST /api/auth/v1/session` 续期。SSE、健康检查和普通只读请求自身不续期；logout/撤销立即失效 |
| Worker | 本机私有 UDS 或远程 mTLS，加 Worker 凭据、代次、租约及 fencing；不能仅凭端口可达认定就绪 |
| 异步协作绑定 | 新签发 `managed` 凭据有效至撤销；`external` 默认 30 天。旧有限期限凭据不自动延长，轮换仍核验绑定代次 |

账号角色为 `owner`、`operator`、`caller`、`viewer`。`caller` 只具有观察能力和向 `orchestrator` 派单/追问的特例，不满足通用 operator 写权限，不能新建会话、取消、审批、验收或管理设置；完整边界见[RBAC 对照](GLOSSARY.md#人类与外部调用角色rbac)。PWA 离线禁写、不自动重放，静态缓存不保存敏感 API 或 SSE 响应。

指挥台在会话和频道就绪后读取最新 4 条对话，不等待 SSE 握手；总览摘要先显示，详情逐条补齐。频道缓存仅驻留当前页面内存，按登录主体隔离；登出、主体切换或 401 清空并阻止旧请求回写。终态且未变化的任务复用详情，执行步骤展开后再加载事件；增量观察和历史分页各自保存游标。Observe JSON 可协商 Gzip，SSE 保持无缓冲推送。协议详见[HTTP 契约](api/http-client.md)，本批源码与未部署边界见[优化方案](plans/2026-12-06-dialogue-loading.md)。

## Harness 与 Guardian 边界

当前 [Worker 装配入口](../internal/cli/worker/command.go)接通 Codex、AGY 与 CodeBuddy，fake 仅用于测试。AGY 的 ACP 支持限于已验证的 AGY 协议，通用 ACP 适配器与 Claude Code 描述符尚未接通。Backend、模型、网络及权限按登记配置和实际能力执行。[任务 API](../internal/api/control.go)拒绝尚不支持的单 Task `execution` 覆盖。

日常运维由 [oax-deploy](operations/deploy.md) 执行。默认从工作树构建，排空并备份后先暂停全部原在线 Worker，再停止中枢，清场后全量安装。先恢复中枢，再按原名单恢复 Worker。它核对候选 manifest 与实际工件，记录每阶段收据；检查仍有活跃任务时等待或拒绝。当前没有全组织的原子维护冻结，破坏动作前复查与新任务之间的并发边界需按收据说明，不把预检成功当作可立即停服。受服务 cgroup 托管的维护由独立 systemd-run 单元完成，不能让前台任务等待自身排空。

Guardian 与领域 Worker 分离，负责需人工式判断的疑难排障、异常恢复与发布协助。`oaxops` 发现并核对 Guardian 的官方 app-server、原 thread 与两把锁（事件锁、Codex 原生 writer 锁）；状态 busy 立即拒绝。idle 才提交官方独立队列项，检查后若前台并发启动，只等待下一轮，不插话。同 key 与正文哈希防重放，提交回执不代表完成，断线或结果不符保留 `uncertain`；详见[Guardian 运维指南](operations/oaxops.md)。

## 阅读与验收

- 操作：[Codex 登记与原生窗口](operations/codex-agent-entry.md) · [总览](operations/overview.md) · [指挥台 CLI](operations/oaxctl.md)。
- 源码核对：[Codex Adapter](../internal/runtime/codex/adapter.go) · [原生直连](../internal/nativeterminal/direct.go) · [询问入队事务](../internal/persistence/sqlite/inquiry_repository.go) · [Web 会话](../internal/auth/web/auth.go)。
- 状态：[发布流水与宿主基线](reports/RELEASE-HISTORY.md) · [方案演进](plans/README.md) · [隔离验收入口](../scripts/validation/README.md)。构建、提交推送、安装和服务实际运行分别验收。
- [2026 年 10 月图册](design/README.md#历史设计与验收)保留当时 Bridge、schema 与部署事实；冻结 ADR、历史 DELIVERY、证据和校验单不回写为当前状态。
