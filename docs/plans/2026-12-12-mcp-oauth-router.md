# 多编排者、内置 OAuth 与智能路由

2026-12-12 · OpenAgentX 实施方案 · 源码基线 `6a9034b`

## 目标与使用方式

用户可以在 Gemini、Claude、ChatGPT 等具备远程 MCP 能力的界面里讨论方案，形成结论后再把目标、约束和验收要求交给 OpenAgentX。外部应用只提交选定的内容。用户可以关掉聊天窗口，稍后从另一款已授权应用或 Web 指挥台继续同一项工作。

首版面向同一位用户信任的多个编排者。所有入口共用组织、领域负责人和任务账本。OpenAgentX 独立提供 MCP 和 OAuth 服务，安装仍以一个 Go 二进制、一个控制服务和本机 SQLite 为目标，无需 Authentik 或其他独立身份、数据库及队列服务。

## 谁来决定做什么、交给谁

| 角色 | 负责的决定 | 实现位置 |
| --- | --- | --- |
| 用户 | 确定目标、授权范围和验收要求 | 任一指挥入口 |
| 编排者 Orchestrator | 讨论、规划、拆解、确定依赖、跟进任务、综合结果 | 外部 AI 与内置 `orchestrator` 平级。Web 指挥台继续使用内置编排者 |
| 路由者 Router | 理解组织分工，匹配负责人，返回推荐依据或按授权分发 | 独立的 `router` 角色和模型。仅在咨询或自动选路时运行 |
| 领域负责人 Domain Maintainer | 依据本域知识、职责和授权执行，提交可核验结果 | 已登记的长期身份和各自的 Worker |
| 控制中枢 Control Plane | 授权、目录、寻址校验、投递、幂等、状态和审计 | `openagentx serve` |
| 系统看护 Guardian | 独立承担 OpenAgentX 自身运维 | 现有 `oaxops` |

沿用[术语表](../GLOSSARY.md)中的现有身份与协议。保留总指挥的 `agent_id=orchestrator`、原会话、Web 默认入口和原有能力。新增 `router` 有独立职责与运行配置。编排者已经明确分工时，控制中枢直接投递，避免重复规划。路由者不修改业务代码，不代替编排者改写目标或扩大授权。

## 三种协作方式

1. **直接派单**。编排者查询目录后提交 `target="pay-service"`。控制中枢校验当前组织、目标和可接单状态，直接创建目标 Task。无需唤醒内置编排者或路由模型。
2. **咨询路由**。编排者调用 `oax_route` 获取一个或多个候选、推荐理由、职责分工和需要澄清的内容。可以记录路由请求和模型运行，不创建业务执行任务。编排者可以据此继续讨论。
3. **自动路由**。编排者提交 `target="auto"`。控制中枢持久化请求并返回可追踪的编号。路由者选择目标，控制中枢复核并投递，返回目标与子任务编号。多域任务只分发清晰且互不重复的工作，职责冲突、依赖不清或无匹配时交回编排者确认。

例如排查“付款成功但会员权益没有生效”，支付负责人核对支付与通知事实，Rhythm 负责人核对权益消费。编排者可分别直派，也可先请路由者推荐分工。另一入口按任务编号查看两边结果，继续追问并汇总，不再提交同一批工作。

## 第一阶段 · 内置 OAuth、MCP 与直接派单

先完成登录授权、查询目录、直派、追问、跨入口读回和任务控制。直派独立可用。第二阶段完成前不发布 `oax_route` 工具，明确拒绝尚未支持的 `auto`，不把请求悄悄改投给内置编排者。

### 协议与登录

- 计划对外地址为 `https://agentx.oneaxe.cn/mcp`。使用可配置的规范 HTTPS 地址作为资源标识，支持 Streamable HTTP 和 MCP `2025-11-25` 协商。真实入口以部署配置为准。
- 在[现有 Web 路由](../../cmd/openagentx/main.go)明确挂载 MCP、资源发现、授权服务发现和 OAuth 端点。缺少授权时返回带资源元数据地址的 401。支持 `/.well-known/oauth-protected-resource/mcp`、根路径兼容发现和 `/.well-known/oauth-authorization-server`。
- 使用授权码、PKCE S256、精确回调地址匹配、一次性授权码及资源绑定。实现 `/oauth/authorize`、`/oauth/token`、`/oauth/revoke`，并为目标客户端提供 `/oauth/register` 动态注册及预注册兼容。登记客户端本身不授予访问权限。为客户端元数据文档（CIMD）保留扩展位置。
- 复用[现有 Web 登录](../../internal/auth/web/auth.go)。由用户在自己的 OpenAgentX 页面确认应用、目标组织和全量指挥能力，保护确认操作的 CSRF 边界。已登录可直接确认。一次性配对码可后续增加。
- 短期 Access Token、可轮换的 Refresh Token、授权记录及客户端登记由本地 SQLite 持久化。每次请求核验资源、有效期、授权与账户状态。单独撤销后拒绝旧访问和续期，其他入口继续使用。撤权不隐式取消已经受理的任务。授权码兑换、刷新竞争和撤权在事务内处理。本地只保存校验不透明令牌所需的不可逆摘要。访问令牌和刷新令牌不得进入 URL、命令参数、日志或验收材料。

### 一个权限档位

首版只提供 `oax.full`。各应用独立授权、独立撤销，享有相同的完整任务指挥能力。可查看全部任务及业务结果、直派到任一领域、提交 `query` 与 `mutation`、跨入口补充、取消、验收。授权页明确告知应用可见其他入口的任务，并能发起真实业务变更。记录授权人、应用、授权记录、操作和任务关联。首版不做按客户端分区的任务列表或逐项授权开关。

这是对首版 MCP 工具集合的全量授权。账号管理、系统运维及代替用户作高风险审批仍由原有入口承担，是否增加相应工具单独决定。复用现有操作权限检查，保留既有 Web 和 CLI 的 [caller 目标约束](../../internal/api/panel/handler.go#L1649)。MCP 使用独立授权适配，不放宽其他账号，不向模型转交用户会话或本机 owner 凭据。

### 工具契约

| 工具 | 输入与效果 |
| --- | --- |
| `oax_list_maintainers` | 分页返回稳定 ID、名称、职责摘要、能力及 `ready`、`can_start_now`。查询不启动模型 |
| `oax_get_maintainer` | 根据 ID 查看职责、适用范围与当前可用性。隐藏本机路径、内部角色原文和运行凭据 |
| `oax_dispatch` | `target`、`intent`、`content`、`idempotency_key`。返回任务 ID、版本、实际状态与目标。第二阶段增加 `auto` |
| `oax_reply` | 按任务 ID、预期版本和幂等键向原目标补充。终态后明确新建关联任务，不重开旧任务 |
| `oax_list_tasks` | 分页查询全局任务，可按目标、来源和状态筛选 |
| `oax_get_task` | 查看状态、版本、进展、关联任务、最终答复及完成依据。仅投影可对外展示的内容 |
| `oax_wait_task` | 建议默认 10 秒、上限 30 秒。出现需输入、需审批、终态或等待到期即返回。断开只停止等待 |
| `oax_cancel_task` | 按任务 ID、预期版本和幂等键请求取消。区分请求已提交与实际取消 |
| `oax_review_task` | 按现有验收契约提交验收结论，保留操作者与版本。验收和运行中审批分别处理 |
| `oax_route` | 第二阶段提供。输入需求，返回候选、理由及待澄清项。仅咨询 |

### 实现不变量

- MCP 工具使用明确字段白名单，通过 [Command Service](../../internal/controlplane/command_service.go) 和正式读模型访问同一账本，遵守 [ADR-001](../decisions/ADR-001-resident-agent-worker-runtime-observability.md#L1075)。调用身份来自已核验授权。禁止任意路径转发、任意命令执行、伪造发送方和客户端指定内部会话。
- 每个写操作使用稳定幂等键，按授权来源与操作隔离。相同请求重放返回原结果，同键不同内容报冲突。并发修改按预期版本校验。任务、消息、Mailbox、来源及事件一致提交或回滚。跨入口接力使用原任务 ID 和最新版本。
- 复用[动态职责目录](../../internal/api/panel/readiness.go)和[就绪判定](../../internal/api/readiness.go)。忙碌可排队，离线、暂停、排空或未知时明确告知，不能伪报执行。目录查询、状态查询和等待不启动模型。
- 受理、开始执行、完成、验收分别呈现。按 [ADR-006](../decisions/ADR-006-task-intent-and-verifiable-terminal-semantics.md#L37) 保留 `completion_basis`、失败及 `uncertain`。派单即使为 `query` 也会创建任务，不能标为纯读取。查询意图不提供系统级只读隔离。

## 第二阶段 · 独立 Router 与自动分发

1. 独立注册路由者并配置角色、模型和运行环境。内部使用实时目录、职责摘要、标签、领域依赖及就绪状态，不把全部 `ROLE.md` 注入每次请求。已有负责人变化后自动反映。必要时按现有 `ask` 契约核实事实。
2. 路由模型输出结构化候选和分工，由控制中枢校验目标、授权和父子关系。排除自环、活跃祖先及无效目标。模型不可用时明确报告，直接派单仍可独立工作。
3. 为每次自动分发保存路由决定及各子项的稳定幂等键。重连、重启或回执丢失后找回原任务。部分投递成功时逐项返回结果，禁止整批盲重试。不得将同一项变更发给多个负责人重复执行。
4. 控制中枢依据任务事件跟进进度，等待期间释放路由模型。编排者查看各子任务、处理异常和综合结论。外部编排者离线时任务继续执行，结果保留供其他入口接力。已有内置编排者仍能接受用户委托，负责持续协调。

## 验收与交付

- 隔离环境完成 HTTPS 浏览器授权和真实 MCP 客户端调用，覆盖发现、注册、登录、拒绝或允许、工具发现、目录、直派、追问、等待、取消和验收。使用真实 Worker 核对 Task、RunAttempt、Mailbox、Journal、最终内容和独立业务效果。
- 两个独立授权的客户端验证跨入口接力、同键隔离、响应丢失重放、过期版本冲突、服务重启后续期、单客户端撤销和在途等待撤权。核对旧 Web、CLI 和 `caller` 行为不变。
- 第二阶段分别验证明确寻址不调用路由模型、咨询零业务派单、歧义澄清、多域自动分发、失效目录、部分失败恢复，以及另一项工作无需等待长任务结束即可选路。
- 每批独立提交。按仓库约定保存脱敏证据、首次失败和未覆盖项。真实 Gemini 或 Claude 账号未完成连接时，单列客户端待验，不用 SDK 测试替代。交付代码与安装上线分开，本次仅在隔离环境实施验证。

## 技术参考

优先评估 [MCP 官方 Go SDK](https://github.com/modelcontextprotocol/go-sdk) 配合嵌入式 OAuth 库，参考 [go-oauth2](https://github.com/go-oauth2/oauth2)、[Fosite](https://github.com/ory/fosite)、[mcpoauth](https://pkg.go.dev/github.com/ajent-social/go/mcpoauth) 以及 [CenterAuth 的单进程示例](https://github.com/CenterMCP/CenterAuth)。GemBridge 的授权持久化、单独撤销及 Coding Tools MCP 的轻量接入可作为对照。实现时核实所选版本的客户端兼容性、SQLite 事务和 Go 工具链要求，记录取舍。

协议参考 [Google 接入规范](https://developers.google.com/connected-apps/mcp/server-optimization)、[Google OAuth 指南](https://developers.google.com/connected-apps/mcp/oauth)、[MCP 授权规范](https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization)和[后续注册机制演进](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization)。
