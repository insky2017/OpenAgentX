# 从外部应用指挥 OpenAgentX

具备远程 MCP 能力的应用可以和内置总指挥平级工作。授权前请确认信任该应用。唯一范围 `oax.full` 能读取整个组织的任务与结果，也能直接向各领域下达真实变更、追问、取消和验收。仅拥有完整指挥权限的 `owner`、`operator` 可授权。`caller`、`viewer` 继续使用原有入口。高风险审批、账号管理和宿主运维留在原入口。

## 启用与连接

1. MCP 默认关闭。在已有 `openagentx serve` 的 Web 监听参数上加 `--mcp-issuer https://agentx.example.org`。也可仅对中枢设置环境变量 `OPENAGENTX_MCP_ISSUER=https://agentx.example.org`，显式参数优先。该参数只接受规范 HTTPS 源，含非默认端口时须一致，无路径和末尾斜线。复用控制中枢的 SQLite 和 Web 登录。源码使用 schema v8，v7 实例请先看[停机迁移](deploy.md#从-schema-v7-升级到-v8)。不需要另装身份服务。
2. HTTP 监听限受信网络，例如 `--http-addr 127.0.0.1:18100`。在同一个 HTTPS 域名转发 Web、`/mcp`、`/oauth/` 和 `/.well-known/`，保留外部 Host、Origin、Authorization 和 MCP 协议头，关闭缓存，避免访问日志记录查询串、请求体和认证头。不要转发本机控制套接字。
3. 在外部应用填写 `https://agentx.example.org/mcp`。使用 [Streamable HTTP](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports) 无状态 JSON POST，协商 `2025-11-25`，兼容 `2025-06-18` 和 `2025-03-26`。服务不提供独立 GET 事件流。
4. 通过浏览器在 OpenAgentX 登录，核对应用名称、回调地址、组织和授权范围后选择允许或拒绝。动态注册的名称由应用自报。访问 `/oauth/grants` 可单独撤销授权。撤销后原令牌与续期失效，已派单的任务继续运行。

[资源与授权服务发现](https://modelcontextprotocol.io/specification/2025-11-25/basic/authorization) 位于 `/.well-known/oauth-protected-resource/mcp`（亦可去掉末尾 `/mcp`）及 `/.well-known/oauth-authorization-server`。客户端用 `/oauth/register` 动态注册，公共客户端显式指定 `token_endpoint_auth_method=none`。授权和兑换采用 `/oauth/authorize`、`/oauth/token`、授权码、PKCE S256 与精确匹配的回调地址。授权、兑换及刷新均携带完整 `resource=https://agentx.example.org/mcp`。访问令牌有效 15 分钟，允许刷新时刷新令牌有效 30 天并随使用轮换。客户端串行刷新并原子保存新令牌，撤销用 `/oauth/revoke`。不要把令牌传给模型或放进 URL。

也可用 `--mcp-clients /absolute/private/clients.json` 预注册。文件由服务用户持有，权限 `0600`，相同登记可重载。机密客户端可用 `client_secret_basic` 或 `client_secret_post` 并在私有文件内提供 `client_secret`。暂不解析 CIMD。

```json
[{"client_id":"desk","client_name":"工作台","redirect_uris":["https://client.example.org/callback"],"token_endpoint_auth_method":"none"}]
```

## 在 Gemini 中使用

在 [Gemini 网页版](https://gemini.google.com/) 的 Connected Apps 里找到 Custom apps，选择 Add a custom app。已有 GemBridge 时可在同一页面另加 OpenAgentX。填写服务自己的 MCP 地址，例如 `https://agentx.oneaxe.cn/mcp`。选择 Next，使用动态客户端注册，在 OpenAgentX 页面登录并核对回调地址和权限。连接会授予整个组织的指挥权限。只在信任该应用时允许。

连接后在对话中键入 `@` 选择 OpenAgentX，首次可以说「只调用 oax_list_maintainers，列出负责人和就绪状态，不派单」。确认返回的名单与 Web 一致后再尝试指定目标派单。未启用路由模型时请明确指定负责人。网页版完成连接后可在手机端使用。账号、语言及地区限制以 [Google 的自定义应用说明](https://support.google.com/gemini/answer/17209137?hl=en) 为准。仅发现端点或 SDK 验收成功还需要通过 Gemini 的真实授权和首次调用确认客户端兼容性。

### 从 Gemini 新增领域负责人

在已连接 OpenAgentX 的 Gemini 里说「请总指挥把卢麒元研究项目加入 OAX，生成待确认草案，已登记就只查状态」。无需说明工程路径。客户端用 `oax_dispatch` 直派给 `orchestrator`，保存草案时选择 `intent=mutation` 和独立幂等键。仅询问建议用 `query`。收到任务 ID 后用 `oax_wait_task` 或 `oax_get_task` 读取回复。候选不明确时用 `oax_reply` 补充项目线索。

总指挥返回项目简称、职责建议和草案编号。若任务状态为 `uncertain` 且已有编号，先在本机按编号独立核对文件，保留原任务状态，不重复投递。[本机确认](codex-agent-entry.md#一份草案两种入口)后，Gemini 再调 `oax_list_maintainers` 或 `oax_get_maintainer` 检查就绪，按稳定 ID 派单。没有新增创建工具，无需开启自动路由。`oax_review_task` 只用于验收任务，不能批准身份注册。

## 派单与跨应用接力

| 工具 | 操作 |
| --- | --- |
| `oax_list_maintainers`、`oax_get_maintainer` | 查看职责和就绪状态。详情传 `agent_id`。忙碌可排队，离线或暂停不能接单。 |
| `oax_dispatch` | 明确传 `target`、`content`、`intent`（`query` 或 `mutation`）和 `idempotency_key`。指定负责人直接派单。两种意图都会创建真实任务，查询意图不提供系统级只读隔离。 |
| `oax_list_tasks` | 可按 `target`、`status` 和 `source`（`local` 非 MCP、`mcp` 全部 MCP、或应用 ID）过滤。两个列表均用 `limit` 和 `cursor` 翻页，下一页取 `next_cursor`。 |
| `oax_get_task`、`oax_wait_task` | 传 `task_id`，返回版本、进度、关联项、结果和完成依据。等待默认 10 秒，`timeout_seconds` 上限 30。需补充、需审批、终态或到期即返回，也可按进度游标提前返回。断开等待不取消工作。 |
| `oax_reply` | 传 `content` 向原目标补充。若原任务已结束，创建关联任务，查看 `new_task` 和新 ID。 |
| `oax_cancel_task` | 请求取消。以实际状态为准，运行中可能先返回 `cancel_requested`，不会撤销既有副作用。 |
| `oax_review_task` | 另传 `run_id`、`run_version` 和 `decision`（`accepted` 或 `rejected`），可加 `note`。仅验收结果。 |

后面三项均须传 `task_id`、最新 `expected_version` 和独立的 `idempotency_key`。写入回执按授权记录与操作隔离。响应丢失时在原授权下原样重发，同键改内容报冲突。换应用请按任务编号或来源找回原任务，重新读取版本后再决定下一步。不要在另一授权下重发原派单。

受理回执仅表示已入账。结合任务 `status`、`completion_basis`、`outcome_state` 与 `review` 核实执行及验收。即使 Run 正常结束，业务效果缺少独立证据时仍可能是 `uncertain`。先核对实际结果，避免自动重做。

### 判断是否已开始、是否交付

`oax_list_tasks`、`oax_get_task` 和 `oax_wait_task` 都返回同一套进度和交付信息。列表省略结果正文。请按以下顺序判断。

1. 看 `status` 和 `run_status`。前者是整个任务的状态，后者是最近一次执行的状态，尚未创建执行记录时为 `null`。例如任务已经 `running`、执行仍为 `starting` 时，后台已接单，尚无执行确认。
2. 看 `execution`。任务执行中，`phase` 取最近一次执行阶段。排队、等待输入或审批、请求取消和终态均显示任务状态。`execution_confirmed` 只依据本次执行的 `run_attempt.running` 事件。未记录该事件的历史任务仍保留原状态、结果和完成依据。`activity_count` 包含一次执行确认及其后有效的 `runtime.turn.output` 或 `runtime.agy.step_update`。AGY 明确报告执行中的步骤时，即使没有公开正文也计入。心跳、续租和空更新不计。`last_activity_at` 和 `activity_sequence` 是最后一条有效事件的入账时间和序号，没有时为 `null` 和 `0`。`summary` 仅概括活动类别。已确认运行且连续 120 秒没有新活动时，`stale=true` 提示检查，无法据此判定卡死或失败。
3. 看 `delivery`。`has_result` 和 `has_error` 分别表示有结果正文和有错误记录，可能同时为真。`final_reply_received` 需要本次执行有完整的最终回复证据。`result_truncated` 同时检查截断标志及正文末尾的 `[TRUNCATED]`，截断时不确认完整回复。新一轮执行不会把上一轮留存的正文算成本轮交付。变更任务即使收到完整回复，业务效果仍可能为 `uncertain`。
4. 遇到异常，查看 `error_detail.code` 和 `error_detail.message`。如 `QUERY_RESULT_UNVERIFIED` 表示查询回复未获完整确认，`BUSINESS_EFFECT_UNVERIFIED` 表示业务效果待核实。仅返回固定原因和说明，不回传原始执行诊断。
5. 有结构化终止证据时，`termination` 提供 `kind`、`origin`、`actor_known`、`observed_at` 和 `evidence`。`native_interrupt` 仅确认原生执行中断，无法识别操作者。`control_cancel` 表示控制中枢的取消已经生效。`cancel_requested` 只表示收到请求。其他原因有执行超时、后台退出、租约过期、执行连接断开、运行错误及 `unknown`。没有记录时省略此字段，不能从错误文本推断是谁终止了工作。

**已截断的回复怎么查？** 控制中枢接收的最终回复正文上限为 32 KiB，事件文本和诊断摘要上限为 4 KiB。写入前被截去的部分无法通过 MCP、指挥台或事件记录拼回。若原生 Codex 会话还保留对应轮次，本机管理员可通过[原生窗口](codex-agent-entry.md)核对该轮的原文。也可查验已交付的文件。确需分段补述时，经授权另行追问，明确要求只补述缺失内容，不重复原操作。新回复独立记录。

### 等待下一条活动

先用 `oax_get_task` 取出 `execution.activity_sequence`，再将该值作为 `after_activity_sequence` 传给 `oax_wait_task`。例如上次读到序号 87，可以传入以下参数。

```json
{"task_id":"task-example","timeout_seconds":20,"after_activity_sequence":87,"return_on_progress":true}
```

- 仅传游标也会启用进度等待。显式设为 `false` 可关闭。开启但不传游标时从 0 起算。序号大于游标才会提前返回。再次等待时使用新返回的游标。
- `wait_reason` 按优先级为 `terminal`、`action_required`、`progress` 或 `timeout`。仅最后一种返回 `timed_out=true`。超时或断开都不会取消工作。等待期间撤销授权会停止返回任务数据。
- 自动分发的路由编号使用顶层 `activity_sequence`，取各已派发子任务的最新活动序号最大值。具体执行和交付信息分列于 `children`。

### 追问与续办

运行中追问返回 `new_task=false` 和 `message_id`。对终态任务追问会沿用原负责人和意图，返回 `new_task=true`、`continue_context=true`、`parent_task_id` 和新 `task_id`。请跟踪新编号，旧任务、验收与终止记录保持原样。重复提交同一请求时复用原幂等键。

任务详情的 `child_task_ids` 保留全部直接关联类型。`continuations` 单独列出同组织、同一负责人、明确使用 `continue_context` 的直接续办任务及其来源、版本和状态。两组各最多 100 条，分别由 `more_children`、`more_continuations` 提示是否还有记录。其他入口的明确续办同样可见。历史 MCP 终态追问可由原创建回执核实。仅有父子关系、共用原生会话、原生窗口另开的对话或正文相似，都不足以认定续办。

## 咨询和自动分发

在启用 MCP 的同时指定 `--router-config /absolute/private/router.json`。参见[独立角色和模型配置](../../agents/router/README.md)。配置文件不合规时启动报错。未配置时只公布上述九个工具，`target=auto` 明确返回不可用。配置后直派、查询和等待仍不调用模型。

- **只咨询**时使用 `oax_route`，传入 `content`，可选 `intent`，默认 `query`。查看 `candidates` 中的 `target`、`reason`、`assignment` 和顶层 `clarification`。咨询会把选定内容与实时职责摘要、能力和就绪情况提交给指定模型，不创建业务任务。存在依赖、共用约束、领域归属不清时，先由编排者确认。
- **授权自动分发**时使用 `oax_dispatch`，传 `target=auto`。先得到 `status=routing` 和 `route_id`，用同值的 `task_id` 调用 `oax_get_task` 或 `oax_wait_task`。路由编号只用于跟踪。进一步追问、取消或验收，请对 `children` 中具体的任务编号和当前版本操作。
- **跨域分工**限最多四项相互独立的工作，每项一行，覆盖原文全部非空行。多域变更逐行标明归属，例如 `pay-service: 更新支付示例`，下一行 `rhythm: 更新权益示例`。相同事项不得改写后重复提交。服务检查逐行原文、目标唯一性、变更归属以及忽略大小写、标点和空白后的重复内容。涉及语义相近的指令、共同前置条件或执行顺序时，请先咨询再按目标直派。
- **查看结果**时，`clarification_required` 表示尚未派单，先处理澄清问题。`partial` 表示分发或结果不一致，应逐项查看状态、拒绝原因、任务 ID 与完成依据。模型调用失败不会自动转交总指挥。其他已授权应用可用同一路由编号接力，或从真实子任务的 `route_id` 找回分工。

只有经过授权的外部用户能发起根路由。模型没有派单工具，客户端也不能指定内部来源、祖先或投递键。路由者、总指挥、系统看护和自动选路入口不作为路由子项。目录以现有 Agent 的 `summary` 和 `capabilities` 表达专业分工，依赖关系随职责说明和用户文本提供。未建独立的依赖图库。

控制中枢先保存请求、再固化决定和逐项幂等键，投递时重新核验授权、身份和职责版本及目标就绪情况。每个业务任务与其回执在同一事务提交。运行中断后，按原配置启动时只恢复待选路或尚未提交的子项。已提交的子任务按原编号读回，明确拒绝的项不自动重投。撤销后未投递项无法再通过授权检查。路由者不等待业务执行，进度按业务账本实时读取。

授权事件和任务操作记录在事件账本。专用 SQLite 表保存授权摘要、应用归属与操作回执、路由原文和分工、工具访问记录。请按业务数据库同等标准保护备份。预注册登记持久化，移除客户端配置不等于撤销授权。可在授权管理页显式撤销。
